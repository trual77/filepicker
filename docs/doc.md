# Техническая документация: «Менеджер загрузок» (Filepicker / Biplane File Picker)

**Версия:** 4.10.14
**Платформы:** Windows x64, Linux x64 (Astra Linux)
**Язык:** Go (Golang)
**Дата документа:** декабрь 2026

---

## 1. Назначение и общие сведения

«Менеджер загрузок» — кроссплатформенный локальный сервис, работающий в фоне (в системном трее или консоли). Предназначен для:

- интеграции веб-приложений «Биплан» с локальной файловой системой пользователя (выбор файлов/папок, потоковая отправка файлов на бэкенд);
- работы в роли локального HTTP-сервера (только `127.0.0.1`) для раздачи статики и API управления расписаниями;
- автоматической отправки файлов по расписанию (cron, период, ежечасно) с блокировкой бэкенда на время обмена;
- ведения журналов загрузок (`.log` + `.idx`) с возможностью просмотра через веб-интерфейс.

**Ключевые ограничения:**
- сетевой доступ только к `127.0.0.1`;
- один `BackAPI` — одна активная загрузка + очередь кандидатов (макс. 4 задачи);
- чувствительные данные (пароли, токены) хранятся только в зашифрованном виде (AES-256-GCM).

---

## 2. Архитектура

### 2.1. Компоненты верхнего уровня

```
┌─────────────────────────────────────────────────────────────┐
│                    filepicker (main)                        │
│                                                             │
│  ┌──────────────┐   ┌──────────────┐   ┌────────────────┐   │
│  │  Tray/Console│   │  HTTP-сервер │   │  Планировщик   │   │
│  │  UI (run_*)  │   │  (filepicker)│   │  (scheduler)   │   │
│  └──────┬───────┘   └──────┬───────┘   └───────┬────────┘   │
│         │                  │                    │           │
│  ┌──────┴──────────────────┴────────────────────┴───────┐   │
│  │  Общий слой:                                        │   │
│  │  • settings (connect, schedules.json)               │   │
│  │  • шифрование (AES-GCM)                             │   │
│  │  • SSE Hub (уведомления в браузер)                  │   │
│  │  • автозапуск (Registry / .desktop)                 │   │
│  │  • нативные диалоги (walk / zenity / yad)           │   │
│  └─────────────────────────────────────────────────────┘   │
│                                                             │
│  ┌─────────────────────────────────────────────────────┐   │
│  │  Исполнитель обмена (exchange, logs_api, logger)    │   │
│  │  • воркеры по backAPI                               │   │
│  │  • очередь TaskContext                              │   │
│  │  • логирование .log/.idx                            │   │
│  └─────────────────────────────────────────────────────┘   │
└─────────────────────────────────────────────────────────────┘
```

### 2.2. Режимы сборки и работы

| Тег сборки | Поведение | Файлы |
|---|---|---|
| `console` | Работа в консоли, `Ctrl+C` → `shutdown()` | `run_console.go`, `console_on.go` |
| без тега (по умолчанию) | Иконка в системном трее, меню | `run_tray.go`, `console_off.go` |

Точки входа:
- `runUIMode()` — запуск соответствующего режима;
- `StartScheduler()` — запуск планировщика каждую минуту;
- HTTP-сервер слушает `127.0.0.1:<PORT_FILEPICKER>`.

---

## 3. Структура проекта

```
├── filepicker.go         — main, .env, HTTP-сервер, CORS, встраивание статики
├── run_tray.go           — системный трей (systray) + меню
├── run_console.go        — консольный режим
├── console_on.go         — const consoleOutput = true
├── console_off.go        — const consoleOutput = false
├── versioninfo.go        — метаданные Windows (goversioninfo)
│
├── schedules.go          — CRUD расписаний, connect, шифрование, open settings
├── scheduler.go          — планировщик, очереди, воркеры, авторизация, cron
├── exchange.go           — алгоритм tz_exchange (загрузка файлов, startexchange)
├── schedule_logger.go    — IdxRecord, ScheduleLogger (.log/.idx)
├── logs_api.go           — HTTP-эндпоинты для чтения логов
│
├── settings_api.go       — POST /api/settings/open, resolveConnect*
├── sse.go                — SSE Hub, TaskStatusDTO, broadcast, /api/queues
│
├── login_windows.go      — диалог входа (lxn/walk)
├── window_linux.go       — bringToFront/bringBrowserToFront (wmctrl/xdotool)
├── window_windows.go     — bringToFront/bringBrowserToFront (user32)
│
├── autostart_linux.go    — .desktop в ~/.config/autostart/
├── autostart_windows.go  — HKCU\...\Run
├── autostart_other.go    — заглушка
│
├── html/                 — статика веб-интерфейса (embed.FS)
├── resource/favicon.png  — иконка трея
├── resource/icon.ico     — иконка Windows
├── data/                 — schedules.json, connect, sch_*.log/.idx
├── logs.log              — общий лог приложения
└── .env                  — конфигурация
```

---

## 4. Конфигурация (`.env`)

Файл `.env` читается из каталога рядом с исполняемым файлом.

| Переменная | Обязательно | Описание |
|---|---|---|
| `PORT_FILEPICKER` | нет | Порт локального HTTP-сервера (по умолчанию `8080`). |
| `PATH_DATA` | нет | Каталог данных (`schedules.json`, `connect`, `sch_*.log/.idx`). Абсолютный или относительный от exe. |
| `PATH_HTML` | нет | Каталог со статикой веб-интерфейса. Если задан — используется вместо встроенного `embed.FS`. |
| `SECRET_KEY` | нет | 32-байтовый ключ в hex для AES-256-GCM. Если нет — генерируется и сохраняется при первом запуске. |
| `AUTOSTART` | нет | `TRUE`/`FALSE` — синхронизируется треем при переключении. |

**Важно:** при изменении `SECRET_KEY` все ранее зашифрованные данные (`connect`, поле `connect` в расписаниях) станут нечитаемыми.

---

## 5. HTTP-сервер и API

Сервер слушает только `127.0.0.1`. Middleware CORS добавляет заголовки:

```
Access-Control-Allow-Origin: *
Access-Control-Allow-Headers: Authorization, Tenant, Lang, Content-Type, Accept, X-Requested-With
Access-Control-Expose-Headers: tenant, lang, authorization
```

`OPTIONS` → `204 No Content`.

### 5.1. Карта эндпоинтов

| Метод | Путь | Назначение | Файл |
|---|---|---|---|
| GET | `/` | Статика веб-интерфейса | `filepicker.go` |
| POST | `/api/file/select` | Нативный диалог выбора файла (с проверкой авторизации на бэкенде) | `filepicker.go` |
| POST | `/api/folder/select` | Нативный диалог выбора папки | `filepicker.go` |
| POST | `/api/file/send` | Потоковая отправка файла (Resumable.js, чанки 4 МБ) | `filepicker.go` |
| GET | `/api/file/progress?task_id=` | Long-polling прогресса (0–100%) | `filepicker.go` |
| GET | `/api/file/result?task_id=` | Финальный результат отправки | `filepicker.go` |
| GET | `/api/schedules` | Список расписаний (connect расшифрован, без пароля) | `schedules.go` |
| POST | `/api/schedules` | Создать расписание | `schedules.go` |
| POST | `/api/schedules/remove` | Удалить по массиву `ids` | `schedules.go` |
| POST | `/api/schedules/patch` | Частичное обновление (указатели для null) | `schedules.go` |
| POST | `/api/schedules/run` | Ручной запуск расписания по ID | `scheduler.go` |
| GET | `/api/schedules/error?id=` | Последняя ошибка расписания | `scheduler.go` |
| GET | `/api/schedules/logs?id=&limit=` | Список загрузок (обратный хронологический) | `logs_api.go` |
| GET | `/api/schedules/log?id=&date=&time=` | Полный текст лога конкретной загрузки | `logs_api.go` |
| POST | `/api/settings/open` | Открыть окно настроек (с авторизацией) | `settings_api.go` |
| GET | `/api/queues` | Снимок всех очередей (для фронта) | `sse.go` |
| GET | `/api/events` (SSE) | Server-Sent Events | `sse.go` |

### 5.2. Соглашение об авторизации запросов

Все POST-запросы расписаний и file/folder/send содержат поле `request` — URL для проверки авторизации на бэкенде. Проверка выполняется через `checkBackendAuth(reqURL, authHeader, tenant, lang)`:

- если бэкенд вернул `200` — запрос обрабатывается локально;
- иначе — ответ бэкенда (статус + тело + `Content-Type`) пробрасывается клиенту как есть.

Заголовки, пробрасываемые на бэкенд: `Authorization`, `tenant`, `lang`.

---

## 6. Безопасность и шифрование

### 6.1. AES-256-GCM

- Ключ — 32 байта (hex в `.env`, `SECRET_KEY`).
- Nonce генерируется случайно (`crypto/rand`) и сохраняется в начале шифротекста.
- Формат хранения — Base64.
- Функции: `encrypt(text string, key []byte) (string, error)`, `decrypt(cryptoText string, key []byte) (string, error)` в `schedules.go`.

### 6.2. Что шифруется

| Объект | Где | Формат после расшифровки |
|---|---|---|
| Файл `data/connect` | `loadConnect`/`saveConnect` | JSON `TConnect` |
| Поле `connect` в `schedules.json` | `getSchedulesHandler`/`patchScheduleHandler` | JSON `TConnect` |

### 6.3. Структура `TConnect`

```go
type TConnect struct {
    BackAPI    string `json:"backAPI"`
    User       string `json:"user,omitempty"`
    Password   string `json:"password,omitempty"`
    Token      string `json:"token,omitempty"`
    UpdateTime string `json:"update_time,omitempty"` // RFC3339
}
```

`UpdateTime` используется для разрешения конфликтов: если в `schedules.json` время обновления новее, чем в памяти — данные в памяти перезаписываются (`addScheduleToQueue`).

### 6.4. Защита от path traversal

Все пути к `.log`/`.idx`/`schedules.json` формируются через `filepath.Join(pathData, ...)` из значений, вычисляемых приложением (`id`, `date`), а не из пользовательского ввода. `date` берётся из имени файла, найденного `filepath.Glob` по строгому шаблону `sch_%d_*.idx`.

---

## 7. Планировщик задач

### 7.1. Главный цикл (`StartScheduler`)

Тикер `1 минута` → `processSchedules()`:

1. Загрузить `schedules.json` (под `schedulesFileMutex`).
2. Для каждого `sched` с `Autoload == true`:
   - `shouldRun(sched)` — проверка типа плана;
   - `addScheduleToQueue(sched)` — подготовка и постановка в очередь.

### 7.2. Типы плана (`TPlan.Type`)

| Тип | Семантика | Реализация |
|---|---|---|
| `schedule` | Стандартный cron (минуты/часы) | `matchCron` |
| `every_hour` | Каждый час в минуту M из cron | `parseCronMinuteHour`, поле `parts[0]` |
| `period` | Через заданный интервал, циклический перебор массива | `PeriodState{NextRun, Index}` |

**Соглашение о cron:** только `\d+` или `*` в полях минут/часов. Диапазоны, шаги, перечисления не поддерживаются.

### 7.3. `addScheduleToQueue` — порядок действий

1. Расшифровать `sched.Connect` → `TConnect`.
2. Получить/создать `BackAPIState` в `backAPIs` (под `schedulerMutex`).
3. Синхронизировать креды из `schedules.json` в `state.Connect`, если `conn.UpdateTime` новее.
4. Проверить лимит очереди: `len(state.Queue) >= 4` → ошибка `queue full (max 4)`.
5. Инициализировать `ScheduleLogger` (`getScheduleLogger`).
6. Выполнить `authenticate(state)` (см. §8).
   - при неудаче: `tc.SetError("Ошибка аутентификации...")`, broadcast, `return "auth failed"`.
7. `ClearScheduleError`, `tc.Status = "waiting"`, добавить в `state.Queue`.
8. Запустить `startWorker(state)`, если не запущен.
9. `scheduleBroadcast()` — SSE.

### 7.4. `shouldRun` для `period`

```go
if !exists {
    dur := parsePeriodDuration(sched.Plan.Schedule[0])
    periodStates[sched.ID] = &PeriodState{NextRun: now.Add(dur), Index: 0}
    return false
}
if now.After(ps.NextRun) || now.Equal(ps.NextRun) {
    ps.Index = (ps.Index + 1) % len(sched.Plan.Schedule)
    nextCron := sched.Plan.Schedule[ps.Index]
    ps.NextRun = now.Add(parsePeriodDuration(nextCron))
    return true
}
```

**Замечание:** точка отсчёта — момент запуска приложения (первый вызов `shouldRun`). При перезапуске приложения таймеры периодов сбрасываются.

### 7.5. Потокобезопасность

- `schedulerMutex` (RWMutex) — доступ к `backAPIs`.
- `periodStatesMutex` — доступ к `periodStates`.
- `scheduleErrorsMutex` — доступ к `scheduleErrors`.
- `BackAPIState.QueueMutex` — доступ к `state.Queue` и `IsWorkerRunning`.
- `BackAPIState.ConnectMutex` — доступ к `state.Connect`.
- `schedulesFileMutex` — сериализация чтения/записи `schedules.json`.
- `loggersMutex` — карта `loggers`.

---

## 8. Аутентификация на бэкенде (`authenticate`)

Вызывается под `state.ConnectMutex`.

```
                ┌──────────────────────────────┐
                │ token отсутствует?           │───yes──► doLogin
                └──────────────┬───────────────┘
                               │no
                ┌──────────────▼───────────────┐
                │ GET /api/token/lifetime      │──network err──► doLogin
                └──────────────┬───────────────┘
                               │200
                ┌──────────────▼───────────────┐
                │ lifetime < 86400?            │──no──► OK (токен жив)
                └──────────────┬───────────────┘
                               │yes
                ┌──────────────▼───────────────┐
                │ POST /api/token/update       │──200 + update──► OK
                └──────────────┬───────────────┘
                               │иначе
                               ▼
                            doLogin
```

`doLogin`:

- `POST /api/login` `{username, password}` → `{api_token}`;
- при успехе: обновить `state.Connect.Token`, `UpdateTime`, `globalConnect` (если совпадает `BackAPI`), `saveConnect`, `BroadcastTokenUpdate`;
- при неудаче: очистить `Token` и `UpdateTime`, сохранить, вернуть `false`.

---

## 9. Очереди и воркеры

### 9.1. `BackAPIState`

```go
type BackAPIState struct {
    Connect         *TConnect
    ConnectMutex    sync.Mutex
    Queue           []*TaskContext
    QueueMutex      sync.Mutex
    IsWorkerRunning bool
}
```

### 9.2. `TaskContext`

```go
type TaskContext struct {
    Schedule    TSchedule
    Status      string  // waiting | upload | waiting_start | true | false | authenticate
    FileSending string
    FileCurrent int
    FileCount   int
    Error       string
    Logger      *ScheduleLogger
}
```

Метод `SetError(errMsg)`:
- `tc.Error = errMsg`;
- `Logger.Write("error: " + errMsg)`;
- `SetScheduleError(tc.Schedule.ID, errMsg)`.

### 9.3. `startWorker`

```
defer: IsWorkerRunning=false; scheduleBroadcast()
loop:
  если очередь пуста → return
  tc := Queue[0]
  ─── ожидание свободного бэкенда ───
  loop:
    isFree, status := isBackendFree(state)
    if isFree → break
    if network/4xx/5xx → tc.SetError(...); tc.Status="false"; break
    sleep 3s
  if backendReady:
    executeExchange(tc, state)
  ─── удаление из очереди ───
  Queue = Queue[1:]
  updateLastLoad(tc.Schedule.ID, now)
  scheduleBroadcast()
```

`isBackendFree` — `GET /api/options?key=startexchange`:
- `null` / `false` / `"false"` → свободен;
- `"waiting start"` / `"true"` → занят.

---

## 10. Алгоритм обмена (`executeExchange`)

Реализует `tz_exchange.md`:

1. **Фиксация `startPos`** и `defer tc.Logger.WriteIdx(startPos)`.
2. **`getProfile(backAPI, token, profileID)`** — `GET /api/exchange-profiles/{id}` → `data` → `Profile` (`map[string]interface{}`).
3. **Источник файлов**:
   - если `Profile.source.type != "disk"` — файлы не отправляются, переход к п. 6;
   - иначе `handleFiles(...)`:
     - `os.Stat(Schedule.Path)` → ошибки «Папка не найдена» / «не является папкой»;
     - `filepath.Glob(Path/File)`;
     - фильтрация по расширениям: `json, csv, et, ett, fods, ods, ots, xls, xlsx, xla, xlam, xlsb, xlsm, xlt, xltm, xltx, xml, zip`;
     - приоритет data-файлов над `.zip` (если есть data — zip игнорируются);
     - последовательная потоковая отправка (`uploadFileToBackend`), проверка `ModTime`+`Size` до и после;
     - `FileSending`, `FileCurrent`, `FileCount` → SSE.
4. **Корректировка `Profile`** (при наличии отправленных файлов):
   - `Profile.exchange_path = ExchangePath`;
   - `Profile.source.path = ExchangePath`;
   - `Profile.source.pullfiles = "pullfiles"`;
   - `Profile.source_data_is_folder = false`.
5. **`setOptionWaitingStart`** — `POST /api/setoption` `{key:"startexchange", value:"waiting start"}`. Строгая проверка: `setoption` должен быть объектом с точно такими полями; иначе — ошибка.
6. **`startExchange`** — `POST /api/startexchange`:
   - нет файлов → `{profileId}`;
   - zip → `{folder:"fact", profile}`;
   - data → `{folder:"fact", filenames:[...], profile}`.
   Проверка `startexchange == "success"`.
7. **`waitForCompletion`** — опрос `GET /api/options?key=startexchange` каждые 500 мс:
   - при статусе `"true"` — запустить `fetchExchangeLogs` (поллинг `/api/getlog` раз в 1 с, запись в `.log` через `WriteRaw`, broadcast последней очищенной строки в SSE);
   - при `isFree == true` — завершить, записать длительность;
   - при network/4xx/5xx — `tc.SetError(...)`, `cancel()`, выход.
8. **`autoremove`** — удаление отправленных локальных файлов (при ошибке удаления — лог, продолжаем удалять остальные).
9. **`defer WriteIdx(startPos)`** — запись `IdxRecord{Timestamp, StartPos, EndPos}`.

### 10.1. Именование файлов на сервере (`uploadFileToBackend`)

| Условие | Префикс имени на сервере |
|---|---|
| `.json` и `name_analytic != ""` | `name_analytic + "_"` |
| не `.json` и `name_fact != ""` | `name_fact + "_"` |
| не `.json`, `name_fact == ""`, `name_analytic != ""` | `name_analytic + "_"` |
| иначе | без изменений |

Проверка через `strings.HasPrefix(strings.ToLower(name), strings.ToLower(prefix))`.

### 10.2. Вычисление `ExchangePath`

Из ответа `/api/pullfiles/upload-file` (`res.Path`) отбрасывается последний сегмент (`pullfiles`), обратные слеши заменяются на `/`:

```
"C:\\back1\\back\\storage\\pullfiles\\" → "C:/back1/back/storage"
```

---

## 11. Логирование загрузок

### 11.1. Файлы

Для каждого `Schedule.ID` и текущей даты `yymmdd` (в локальной зоне):

- `data/sch_<id>_<yymmdd>.log` — текстовый лог;
- `data/sch_<id>_<yymmdd>.idx` — бинарный индекс.

Смена даты → `getScheduleLogger` закрывает старые файлы и создаёт новые.

### 11.2. Форматы

**`.log`** — построчно. Два режима:

- `Write(msg)` → `[YYYY-MM-DD HH:MM:SS] msg\n` (собственные события приложения);
- `WriteRaw(line)` → `line\n` (строки с бэкенда, уже со своим timestamp).

**`.idx`** — последовательность 24-байтовых записей `LittleEndian`:

```go
type IdxRecord struct {
    Timestamp int64   // Unix, 8 байт
    StartPos  uint64  // позиция в .log (8 байт)
    EndPos    uint64  // позиция в .log (8 байт)
}
```

### 11.3. API чтения логов

**`GET /api/schedules/logs?id=&limit=`**

- `filepath.Glob("sch_<id>_*.idx")`;
- сортировка по имени в обратном порядке (свежие даты первыми);
- чтение записей с конца к началу;
- для каждой записи — `extractLastLine(logFile, StartPos, EndPos)`;
- формат ответа: `[{"date_time": RFC3339, "last_log": "..."}]`.

**`GET /api/schedules/log?id=&date=&time=`**

- открывает `sch_<id>_<date>.idx`, ищет запись с `Timestamp == time`;
- `readLogBlock(logPath, StartPos, EndPos)` → `[]string` (пустые строки отброшены).

---

## 12. SSE и веб-интерфейс

### 12.1. Hub

```go
type Hub struct {
    clients    map[chan []byte]bool
    register   chan chan []byte
    unregister chan chan []byte
    broadcast  chan []byte  // буфер 100
    mu         sync.RWMutex
}
```

- `GlobalHub` — глобальный экземпляр.
- `Broadcast(eventType, payload)` — маршалит в `Event{Type, Payload}`, отправляет в `broadcast` с таймаутом 500 мс.
- `SSEHandler` — при подключении: `Content-Type: text/event-stream`, ping каждые 15 с.
- `IsSettingsWindowOpen()` — проверка `sseClientsCount > 0`.

### 12.2. Типы событий

| Тип | Payload | Источник |
|---|---|---|
| `queue_update` | `map[backAPI][]TaskStatusDTO` | `broadcastQueuesNow` |
| `exchange_log` | `{schedule_id, backAPI, line_number, line}` | `fetchExchangeLogs` |
| `token_updated` | `{backAPI, user, token}` | `BroadcastTokenUpdate` |
| `close_settings` | `{action: "close"}` | `BroadcastCloseSettings` |

`TaskStatusDTO`:

```go
type TaskStatusDTO struct {
    ID             int    `json:"id"`
    FileSending    string `json:"file_sending,omitempty"`
    FileCurrent    int    `json:"file_current,omitempty"`
    FileCount      int    `json:"file_count,omitempty"`
    ExchangeStatus string `json:"exchange_status"`
    Error          string `json:"error,omitempty"`
}
```

### 12.3. Троттлинг

`scheduleBroadcast()` — не чаще одного раза в 100 мс (флаг `broadcastPending`). При отсутствии SSE-клиентов `broadcastQueuesNow` не собирает JSON.

### 12.4. Открытие окна настроек

`openScheduleSettingsWith(conn, theme, tenant, lang)`:

1. Проверка `IsSettingsWindowOpen()` → ошибка «settings window is already open».
2. Генерация `randStr = hex(4 bytes)`.
3. `settingsConfigs[randStr] = JSON{backAPI, user, token, theme?, tenant?, lang?}` (TTL 10 с).
4. URL: `http://127.0.0.1:<port>/?config=<randStr>`.
5. Запуск браузера в режиме app (`msedge --app=`, `chrome --app=`, `chromium --app=`), иначе `xdg-open` / `rundll32`.
6. Через 500 мс — `bringBrowserToFront(pid)` (xdotool / user32).

---

## 13. Интеграция с бэкендом «Биплан»

### 13.1. Используемые эндпоинты

| Метод | Путь | Назначение |
|---|---|---|
| POST | `/api/login` | Получение `api_token` |
| GET | `/api/basesize` | Проверка валидности токена |
| GET | `/api/token/lifetime` | Время жизни токена (сек) |
| POST | `/api/token/update` | Обновление токена |
| GET | `/api/options?key=startexchange` | Статус блокировки бэкенда |
| POST | `/api/setoption` | Установка `waiting start` |
| POST | `/api/startexchange` | Запуск обмена |
| GET | `/api/exchange-profiles/{id}` | Профиль загрузки |
| POST | `/api/pullfiles/upload-file` | Resumable.js-загрузка (чанки 4 МБ) |
| GET | `/api/getlog?id=` | Поллинг логов обмена |

### 13.2. Обработка `backAPI`

`ensureScheme(api)` — если нет `http://` или `https://`, добавляется `http://`.
`baseURL = strings.TrimRight(ensureScheme(backAPI), "/")` — далее пути приклеиваются через `/api/...`.

Поддерживается `backAPI` с базовым путём (например, `https://server.ru/back/silent`) — путь сохраняется.

### 13.3. Таймауты

- HTTP-клиент в `fetchExchangeLogs` — 5 с.
- `requestGET`/`requestPOST` (в `filepicker.go`) — 10 с (согласно ТЗ).
- `Broadcast` — 500 мс.
- Опрос `isBackendFree` в `startWorker` — 3 с.
- Опрос в `waitForCompletion` — 500 мс; поллинг `/api/getlog` — 1 с.

---

## 14. Автозапуск

| Платформа | Реализация | Условие включения |
|---|---|---|
| Windows | `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`, значение `Filepicker` = `"<exe>"` | `isAutostartEnabled` = наличие значения |
| Linux | `~/.config/autostart/filepicker.desktop` | `isAutostartEnabled` = наличие файла |
| Иные | заглушка (`errors.New`) | всегда `false` |

При переключении через трей (`showAutostartSettings`) также вызывается `updateEnvFile("AUTOSTART", "TRUE"|"FALSE")`.

---

## 15. Сборка

### 15.1. Зависимости

- `github.com/lxn/walk` (Windows GUI, `login_windows.go`);
- `github.com/getlantern/systray` (трей);
- `github.com/ncruces/zenity` (нативные диалоги);
- `golang.org/x/sys/windows` (Registry, user32);
- `github.com/josephspurrier/goversioninfo` (метаданные Windows).

### 15.2. Команды

```bash
# Windows (трей)
GOOS=windows GOARCH=amd64 go build -ldflags "-H windowsgui" -o filepicker.exe .

# Windows (консоль, для отладки)
GOOS=windows GOARCH=amd64 go build -tags console -o filepicker_console.exe .

# Linux (трей)
GOOS=linux GOARCH=amd64 go build -o filepicker .

# Linux (консоль)
GOOS=linux GOARCH=amd64 go build -tags console -o filepicker_console .

# Генерация метаданных Windows
go generate
```

### 15.3. Встраивание ресурсов

- `//go:embed html` — статика (если `PATH_HTML` не задан);
- `//go:embed resource/favicon.png` — иконка трея;
- `//go:embed resource/icon.ico` — иконка Windows.

---

## 16. Обработка ошибок и логирование

### 16.1. Уровни

Единый `logs.log` (в корне приложения). При `console`-сборке — дублирование в stdout.

### 16.2. Ключевые сообщения

| Сообщение | Где | Причина |
|---|---|---|
| `queue full (max 4)` | `addScheduleToQueue` | Достигнут лимит очереди |
| `auth failed` | `addScheduleToQueue` | `authenticate` вернул `false` |
| `Ошибка аутентификации. Задание пропущено.` | `TaskContext.SetError` | То же |
| `Папка не найдена: <path>` | `handleFiles` | `os.Stat` → `IsNotExist` |
| `указанный путь не является папкой` | `handleFiles` | `!info.IsDir()` |
| `Файлы не найдены по маске ...` | `handleFiles` | `Glob` пуст |
| `Файл <name> изменился во время загрузки` | `handleFiles` | `ModTime`/`Size` изменились |
| `Файл заблокирован/изменяется` | (по ТЗ, 3 попытки) | Не реализовано в текущем коде — TODO |
| `Не удалось заблокировать бэкенд: ...` | `executeExchange` | `setOptionWaitingStart` |
| `Не удалось запустить загрузку: ...` | `executeExchange` | `startExchange` |
| `Ошибка проверки статуса: ...` | `waitForCompletion` | network/4xx/5xx |

### 16.3. Ошибки расписаний

`SetScheduleError(id, msg)` / `GetScheduleError(id)` / `ClearScheduleError(id)` — карта `scheduleErrors` под `scheduleErrorsMutex`. Доступна через `GET /api/schedules/error?id=` (значение `"noerror"` при отсутствии).

---

## 17. Приложение: карта соответствия ТЗ → код

| Требование ТЗ | Реализация |
|---|---|
| §2.1 `.env` | `filepicker.go` (`loadEnv`, `portEnv`, `pathData`, `pathHTML`, `secretKey`) |
| §3 Трей | `run_tray.go` (`onReady`, `showPortSettings`, `showAutostartSettings`, `handleScheduleSettings`) |
| §4 AES-GCM | `schedules.go` (`encrypt`, `decrypt`) |
| §5.2 Авторизация | `handleScheduleSettings`, `apiLogin`, `checkBasesize`, `showLoginDialog*` |
| §5.3 UI Настроек | `openScheduleSettingsWith`, `settingsConfigs` |
| §6 File API | `filepicker.go` (обработчики `/api/file/*`, `/api/folder/*`) |
| §7 CRUD расписаний | `schedules.go` (`getSchedulesHandler`, `removeSchedulesHandler`, `patchScheduleHandler`) |
| §8 CORS | `filepicker.go` (middleware) |
| `tz_tasks.md` планировщик | `scheduler.go` (`StartScheduler`, `processSchedules`, `addScheduleToQueue`, `shouldRun`, `authenticate`, `startWorker`) |
| `tz_exchange.md` обмен | `exchange.go` (`executeExchange`, `handleFiles`, `uploadFileToBackend`, `startExchange`, `setOptionWaitingStart`, `waitForCompletion`, `fetchExchangeLogs`) |
| Логи `.log`/`.idx` | `schedule_logger.go`, `logs_api.go` |

---
