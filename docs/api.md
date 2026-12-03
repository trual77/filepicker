# Документация API: Сервис «Менеджер загрузок» (Filepicker)

## Общие сведения

Сервер работает локально и доступен по адресу `http://127.0.0.1:<PORT>` (порт по умолчанию — `8080`).
Все ответы API возвращаются в формате `application/json; charset=utf-8` (за исключением статических файлов и SSE).

**CORS-политика:**
Сервер разрешает кросс-доменные запросы с любых источников. В ответах всегда присутствуют заголовки:
*   `Access-Control-Allow-Origin: *`
*   `Access-Control-Allow-Headers: Authorization, Tenant, Lang, Content-Type, Accept, X-Requested-With`
*   `Access-Control-Expose-Headers: tenant, lang, authorization`

**Проброс заголовков на бэкенд:**
Для большинства эндпоинтов, требующих проверки авторизации на удаленном бэкенде (Биплан), клиент передает заголовки `Authorization`, `tenant`, `lang`. Они пробрасываются в запросе проверки `request`.

---

### Структура объекта `plan`
Объект `plan` описывает расписание запуска задачи. Он имеет следующие поля:
*   **`type`** (string) — тип расписания. Может принимать значения:
    *   `"schedule"` — запуск по cron-выражению.
    *   `"period"` — периодический запуск (отсчет от старта приложения).
    *   `"every_hour"` — каждый час в определенную минуту.
*   **`schedule`** (array of strings) — массив строк с cron-выражениями (или периодами).
    *   Формат: `минута час день_месяца месяц день_недели`.
    *   Примеры: `"30 3 * * *"` (каждый день в 03:30), `"0 8 * * 1-5"` (Пн–Пт в 08:00).
*   **`startTime`** (string) — время запуска в формате `HH:MM`. **Может отсутствовать**.

```json
"plan": {
  "type": "schedule",
  "schedule": [
    "30 3 * * *",
    "0 8 * * 1-5"
  ],
  "startTime": "12:00" 
}
```

---

### `GET /`
**Описание:** Отдает статические файлы (`index.html`, JS, CSS) из встроенной файловой системы или из директории `PATH_HTML` (если она существует на диске).

**Ответ (200 OK):** Файл с соответствующим `Content-Type`.

---

### `POST /api/settings/open`
**Описание:** Открывает окно настроек расписаний в браузере. Позволяет передать учетные данные напрямую. Если `backAPI` не передан, используется сохраненный в `data/connect` токен. В консольном режиме при отсутствии валидного токена возвращает ошибку без открытия формы.

**Заголовки (опционально):** `Authorization` (Bearer токен), `tenant`, `lang`.

**Тело запроса:**
```json
{
  "backAPI": "http://localhost:3441",
  "user": "admin",
  "password": "secret",
  "theme": "dark"
}
```
*Все поля необязательны.*

**Ответ (200 OK):**
```json
{
  "success": true
}
```
**Ошибки:** `400 Bad Request` (если не удалось получить валидное подключение), `500 Internal Server Error` (ошибка открытия браузера).

---

### `GET /api/events` (Server-Sent Events)
**Описание:** Открывает долгоживущее SSE-соединение для получения событий в реальном времени.

**Типы событий (в поле `type`):**
1.  **`queue_update`** — обновление состояния очередей.
    *   *Payload:* Объект, где ключи — это `backAPI`, а значения — массивы задач (`TaskStatusDTO`).
    *   *Специальное поле:* `authenticateError` (если задание не прошло авторизацию).
2.  **`exchange_log`** — новая строка лога обмена (приходит во время загрузки).
3.  **`token_updated`** — фоновый воркер обновил токен.
4.  **`close_settings`** — команда закрыть окно настроек (при выходе из программы).

**Пример `queue_update`:**
```json
{
  "type": "queue_update",
  "payload": {
    "http://localhost:3441": [
      {
        "id": 5,
        "exchange_status": "upload",
        "file_sending": "data.csv",
        "file_current": 2,
        "file_count": 5
      }
    ],
    "authenticateError": {
      "id": 6,
      "exchange_status": "authenticate",
      "error": "Ошибка аутентификации. Задание пропущено."
    }
  }
}
```

**Пример `exchange_log`:**
```json
{
  "type": "exchange_log",
  "payload": {
    "schedule_id": 5,
    "backAPI": "http://localhost:3441",
    "line_number": 26,
    "line": "База данных разблокирована"
  }
}
```

---

### `GET /api/queues`
**Описание:** Возвращает текущее состояние всех очередей (снапшот). Используется клиентом при открытии страницы, чтобы не ждать первого SSE-события.

**Ответ (200 OK):** Аналогичен `payload` события `queue_update`.

---

### `POST /api/file/select`
**Описание:** Предварительно проверяет авторизацию на бэкенде. Если проверка успешна, открывает нативный диалог выбора файла (таблицы, архивы, json).

**Заголовки (опционально):** `Authorization`, `tenant`, `lang`.

**Тело запроса:**
```json
{
  "request": "https://backend.example.com/api/check-auth"
}
```

**Ответ (200 OK, файл выбран):**
```json
{
  "success": true,
  "canceled": false,
  "path": "C:\\Users\\User\\Documents\\report.xlsx",
  "filename": "report.xlsx"
}
```

---

### `POST /api/folder/select`
**Описание:** Аналогично `/api/file/select`, но открывает диалог выбора папки.

**Тело запроса:**
```json
{
  "request": "https://backend.example.com/api/check-auth"
}
```

---

### `POST /api/file/send`
**Описание:** Запускает фоновую задачу по отправке файла на бэкенд (протокол `resumable.js`, чанки по 4 МБ).

**Заголовки (опционально):** `Authorization`, `tenant`, `lang`.

**Тело запроса:**
```json
{
  "filepath": "C:\\data\\report.xlsx",
  "request": "https://backend.example.com/api/upload"
}
```

**Ответ (200 OK):**
```json
{
  "task_id": "3f1c9e2a8b0d4e6f9a1c7b2e5d8f4a3b"
}
```

---

### `GET /api/file/progress?task_id={task_id}`
**Описание:** Long-polling запрос для отслеживания прогресса отправки файла. Запрос «зависает», пока прогресс не изменится на +1% или не достигнет 100%.

**Ответ (200 OK):**
```json
{
  "task_id": "3f1c...",
  "progress": 45,
  "done": false
}
```
*При завершении (progress=100) добавляются `success`, `path`, `name` или `error`.*

---

### `GET /api/file/result?task_id={task_id}`
**Описание:** Возвращает итоговый результат отправки файла и время выполнения.

**Ответ (200 OK):**
```json
{
  "task_id": "3f1c...",
  "done": true,
  "success": true,
  "elapsed_ms": 1834,
  "elapsed": "1.834s",
  "path": "/uploads/",
  "name": "report.xlsx"
}
```

---

### `GET /api/schedules`
**Описание:** Возвращает список всех расписаний. Поле `connect` автоматически расшифровывается, и из него **удаляется пароль** перед отправкой клиенту.

**Ответ (200 OK):**
```json
[
  {
    "id": 1,
    "connect": {
      "backAPI": "https://api.example.com",
      "user": "admin"
    },
    "created": "2023-10-25T10:00:00Z",
    "last_load": "2023-10-25T10:05:00Z",
    "path": "/files",
    "file": "*.csv",
    "profile_id": 12,
    "autoload": true,
    "autoremove": true,
    "plan": {
      "type": "schedule",
      "schedule": ["30 3 * * *"],
      "startTime": "12:00"
    }
  }
]
```

---

### `POST /api/schedules`
**Описание:** Добавляет новое расписание. Сервер сам назначает `id` и `created`. Строка `connect` шифруется.

**Тело запроса:**
```json
{
  "request": "https://backend.example.com/api/check-auth",
  "schedule": {
    "connect": "{\"backAPI\": \"https://api.example.com\", \"user\": \"admin\", \"password\": \"secret\"}",
    "path": "/files",
    "file": "*.csv",
    "profile_id": 12,
    "autoload": true,
    "autoremove": true,
    "plan": { ... }
  }
}
```
*Примечание: если `connect` не содержит токен, сервер попытается подставить токен из `data/connect`, если `backAPI` совпадает.*

**Ответ (200 OK):** Возвращает созданный объект.

---

### `POST /api/schedules/remove`
**Описание:** Удаляет несколько расписаний по их ID.

**Тело запроса:**
```json
{
  "request": "https://backend.example.com/api/check-auth",
  "ids": [1, 3, 5]
}
```

**Ответ (200 OK):** `{"status": "ok"}`

---

### `POST /api/schedules/patch`
**Описание:** Частично обновляет расписание по его `id`. Поля `created`, `last_load` игнорируются. Если обновляется `connect`, сервер заново его шифрует.

**Тело запроса:**
```json
{
  "request": "https://backend.example.com/api/check-auth",
  "schedule": {
    "id": 2,
    "autoload": false,
    "plan": { ... }
  }
}
```

**Ответ (200 OK):** Возвращает обновленный объект.

---

### `POST /api/schedules/run`
**Описание:** Принудительно добавляет расписание в очередь на выполнение (ручной запуск).

**Тело запроса:**
```json
{
  "id": 5,
  "request": "https://backend.example.com/api/check-auth"
}
```

**Ответ (200 OK):** `{"success": true, "message": "Schedule added to queue"}`
**Ошибки:** `429 Too Many Requests` (очередь заполнена), `401 Unauthorized` (ошибка авторизации).

---

### `GET /api/schedules/error?id={id}`
**Описание:** Возвращает последнюю ошибку, зафиксированную для указанного `schedule_id` в текущей сессии.

**Ответ (200 OK):**
```json
{
  "id": 5,
  "error": "Ошибка загрузки файла data.csv: connection timeout"
}
```
*Если ошибок не было или они были сброшены, возвращается `{"id": 5, "error": "noerror"}`.*

---

### `GET /api/schedules/logs?id={id}&limit={limit}`
**Описание:** Возвращает список завершенных загрузок в обратном хронологическом порядке (сначала самые свежие). Читает файлы `.idx` и `.log` из папки `data`.

**Параметры URL:**
*   `id` (number) — **обязательно**.
*   `limit` (number) — *опционально*. Максимальное количество записей.

**Ответ (200 OK):**
```json
[
  {
    "date_time": "2023-11-02T15:04:05Z",
    "last_log": "[2023-11-02 15:04:05] Процесс обмена завершен"
  },
  {
    "date_time": "2023-11-02T14:30:00Z",
    "last_log": "error: Ошибка проверки статуса: HTTP 500"
  }
]
```

---

### `GET /api/schedules/log?id={id}&date={date}&time={time}`
**Описание:** Возвращает полный текст лога для конкретной загрузки.

**Параметры URL:**
*   `id` (number) — **обязательно**.
*   `date` (string) — **обязательно**. Формат `yymmdd` (например, `231102`).
*   `time` (number) — **обязательно**. Unix timestamp (из поля `date_time`).

**Ответ (200 OK):**
```json
[
  "[2023-11-02 15:00:01] Начало аутентификации",
  "[2023-11-02 15:00:02] Аутентификация успешна",
  "[2023-11-02 15:04:05] Процесс обмена завершен"
]
```