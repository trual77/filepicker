package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Глобальное состояние планировщика
var (
	schedulerMutex      sync.RWMutex
	backAPIs            = make(map[string]*BackAPIState)
	periodStatesMutex   sync.Mutex
	periodStates        = make(map[int]*PeriodState) // ключ - ID Schedule
	scheduleErrorsMutex sync.RWMutex
	scheduleErrors      = make(map[int]string) // schedule_id -> error message
)

// TaskContext хранит состояние конкретного задания в очереди
type TaskContext struct {
	Schedule    TSchedule
	Status      string // waiting, upload, waiting_start, true, false, authenticate
	FileSending string
	FileCurrent int
	FileCount   int
	Error       string
	Logger      *ScheduleLogger // Логгер для записи в data/sch_<id>_<date>.log
}

// BackAPIState хранит состояние очереди для каждого backAPI
type BackAPIState struct {
	Connect         *TConnect
	ConnectMutex    sync.Mutex
	Queue           []*TaskContext // <--- Теперь храним контекст задачи
	QueueMutex      sync.Mutex
	IsWorkerRunning bool
}

// DTO для отправки в JSON
type TaskStatusDTO struct {
	ID             int    `json:"id"`
	FileSending    string `json:"file_sending,omitempty"`
	FileCurrent    int    `json:"file_current,omitempty"`
	FileCount      int    `json:"file_count,omitempty"`
	ExchangeStatus string `json:"exchange_status"`
	Error          string `json:"error,omitempty"` // <--- ДОБАВЛЕНО
}

// PeriodState хранит состояние для расписаний с типом "period"
type PeriodState struct {
	NextRun time.Time
	Index   int
}

// decryptConnect — вспомогательная функция для получения TConnect из зашифрованной строки
func decryptConnect(encStr string) (TConnect, error) {
	var c TConnect
	if encStr == "" {
		return c, fmt.Errorf("connect string is empty")
	}
	dec, err := decrypt(encStr, secretKey)
	if err != nil {
		return c, fmt.Errorf("decrypt error: %w", err)
	}
	if err := json.Unmarshal([]byte(dec), &c); err != nil {
		return c, fmt.Errorf("unmarshal error: %w", err)
	}
	return c, nil
}

// StartScheduler запускает главный цикл каждую минуту
func StartScheduler() {
	ticker := time.NewTicker(1 * time.Minute)
	go func() {
		for range ticker.C {
			processSchedules()
		}
	}()
}

// processSchedules перебирает все расписания, проверяет их и ставит в очередь
func processSchedules() {
	log.Println("scheduler: starting new iteration")

	list, err := loadSchedules()
	if err != nil {
		log.Printf("scheduler: failed to load schedules: %v", err)
		return
	}

	for _, sched := range list {
		if !sched.Autoload {
			continue
		}

		// Проверка расписания (cron, period, every_hour)
		if !shouldRun(sched) {
			continue
		}

		// Делегируем добавление в очередь
		if err := addScheduleToQueue(sched); err != nil {
			// Если ошибка не связана с авторизацией (она уже залогирована в addScheduleToQueue),
			// логируем её причину
			if err.Error() != "auth failed" {
				log.Printf("scheduler: cannot enqueue schedule %d: %v", sched.ID, err)
			}
		}
	}
}

// addScheduleToQueue выполняет всю подготовку и добавляет расписание в очередь.
func addScheduleToQueue(sched TSchedule) error {
	// 1. Получаем расшифрованный Connect
	conn, err := decryptConnect(sched.Connect)
	if err != nil {
		return fmt.Errorf("failed to decrypt connect: %w", err)
	}

	backAPI := conn.BackAPI
	if backAPI == "" {
		return fmt.Errorf("empty backAPI")
	}

	// 2. Инициализация состояния для backAPI, если его нет в памяти
	schedulerMutex.Lock()
	state, exists := backAPIs[backAPI]
	if !exists {
		c := conn
		state = &BackAPIState{
			Connect: &c,
		}
		backAPIs[backAPI] = state
		log.Printf("scheduler: initialized state for backAPI %s", backAPI)
	}
	schedulerMutex.Unlock()

	// 3. Обновляем данные подключения, если они изменились в файле
	if exists {
		state.ConnectMutex.Lock()
		stateTime, err1 := time.Parse(time.RFC3339, state.Connect.UpdateTime)
		connTime, err2 := time.Parse(time.RFC3339, conn.UpdateTime)

		if err2 == nil && (err1 != nil || connTime.After(stateTime)) {
			state.Connect.User = conn.User
			state.Connect.Password = conn.Password
			state.Connect.Token = conn.Token
			state.Connect.UpdateTime = conn.UpdateTime
			log.Printf("scheduler: [%s] connection credentials updated from schedules.json", backAPI)
		}
		state.ConnectMutex.Unlock()
	}

	// 4. Проверка лимита очереди
	state.QueueMutex.Lock()
	if len(state.Queue) >= 4 {
		state.QueueMutex.Unlock()
		return fmt.Errorf("queue full (max 4)")
	}
	state.QueueMutex.Unlock()

	// Инициализируем логгер для этого расписания
	logger, err := getScheduleLogger(sched.ID)
	if err != nil {
		log.Printf("scheduler: failed to init logger for schedule %d: %v", sched.ID, err)
		logger = &ScheduleLogger{} // dummy logger
	}

	// Создаем TaskContext заранее
	tc := &TaskContext{
		Schedule: sched,
		Status:   "authenticate",
		Logger:   logger,
	}

	logger.Write("Начало аутентификации")

	// 5. Авторизация
	if !authenticate(state) {
		errMsg := "Ошибка аутентификации. Задание пропущено."
		log.Printf("scheduler: [%s] auth failed, skipping schedule %d", backAPI, sched.ID)

		// Используем SetError
		tc.SetError(errMsg)

		authErrPayload := map[string]interface{}{
			"authenticateError": TaskStatusDTO{
				ID:             sched.ID,
				ExchangeStatus: "authenticate",
				Error:          errMsg,
			},
		}
		GlobalHub.Broadcast("queue_update", authErrPayload)
		return fmt.Errorf("auth failed")
	}
	logger.Write("Аутентификация успешна")

	// Очищаем предыдущие ошибки, так как задание готово к запуску
	ClearScheduleError(sched.ID)
	tc.Error = ""

	// 6. Добавляем в очередь
	tc.Status = "waiting"
	state.QueueMutex.Lock()
	state.Queue = append(state.Queue, tc)
	queueSize := len(state.Queue)

	// Запускаем воркер, если он еще не запущен
	if !state.IsWorkerRunning {
		state.IsWorkerRunning = true
		go startWorker(state)
	}
	state.QueueMutex.Unlock()

	logger.Write("Задание добавлено в очередь (статус: waiting)")
	log.Printf("scheduler: [%s] added schedule %d to queue (size: %d)", backAPI, sched.ID, queueSize)

	// Триггер SSE
	scheduleBroadcast()
	return nil
}

// shouldRun проверяет, пора ли запускать задачу
func shouldRun(sched TSchedule) bool {
	now := time.Now()
	switch sched.Plan.Type {
	case "schedule":
		for _, cron := range sched.Plan.Schedule {
			if matchCron(cron, now) {
				return true
			}
		}
	case "every_hour":
		for _, cron := range sched.Plan.Schedule {
			parts := strings.Fields(cron)
			if len(parts) > 0 && parts[0] != "*" {
				if min, _ := strconv.Atoi(parts[0]); min == now.Minute() {
					return true
				}
			}
		}
	case "period":
		if len(sched.Plan.Schedule) == 0 {
			return false
		}

		periodStatesMutex.Lock()
		defer periodStatesMutex.Unlock()

		ps, exists := periodStates[sched.ID]
		if !exists {
			// Первый запуск: инициализируем таймер
			dur := parsePeriodDuration(sched.Plan.Schedule[0])
			periodStates[sched.ID] = &PeriodState{
				NextRun: now.Add(dur),
				Index:   0,
			}
			log.Printf("scheduler: [period] schedule %d initialized, next run in %v", sched.ID, dur)
			return false
		}

		// Проверяем, наступило ли время
		if now.After(ps.NextRun) || now.Equal(ps.NextRun) {
			// Переходим к следующему элементу массива (по кругу)
			ps.Index = (ps.Index + 1) % len(sched.Plan.Schedule)
			nextCron := sched.Plan.Schedule[ps.Index]

			dur := parsePeriodDuration(nextCron)
			ps.NextRun = now.Add(dur) // Отсчет от текущего момента

			log.Printf("scheduler: [period] schedule %d triggered. Next run in %v", sched.ID, dur)
			return true
		}
	}
	return false
}

func matchCron(cron string, t time.Time) bool {
	min, hour, minWildcard, hourWildcard, ok := parseCronMinuteHour(cron)
	if !ok {
		return false // невалидный cron
	}

	if !minWildcard && min != t.Minute() {
		return false
	}
	if !hourWildcard && hour != t.Hour() {
		return false
	}
	return true
}

// authenticate проверяет и обновляет токен согласно алгоритму
func authenticate(state *BackAPIState) bool {
	state.ConnectMutex.Lock()
	defer state.ConnectMutex.Unlock()

	// 4.1) Если token отсутствует, переходим к логину
	if state.Connect.Token == "" {
		return doLogin(state)
	}

	baseURL := strings.TrimRight(ensureScheme(state.Connect.BackAPI), "/")

	// 4.2) Проверка жизни токена
	resp, err := requestGET(baseURL+"/api/token/lifetime", "Bearer "+state.Connect.Token)
	if err != nil {
		log.Printf("scheduler: [%s] lifetime request failed (network): %v", state.Connect.BackAPI, err)
		return doLogin(state)
	}
	defer resp.Body.Close()

	// 4.3) Если статус не 200, переходим к логину
	if resp.StatusCode != http.StatusOK {
		log.Printf("scheduler: [%s] lifetime request returned status %d, falling back to login", state.Connect.BackAPI, resp.StatusCode)
		return doLogin(state)
	}

	// 4.4) Парсим lifetime
	var lifeRes struct {
		Lifetime int `json:"lifetime"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&lifeRes); err != nil {
		log.Printf("scheduler: [%s] failed to parse lifetime response: %v", state.Connect.BackAPI, err)
		return doLogin(state)
	}

	// Если токен живет меньше суток (86400 секунд), пытаемся обновить
	if lifeRes.Lifetime < 86400 {
		log.Printf("scheduler: [%s] token expires soon (%d sec), updating...", state.Connect.BackAPI, lifeRes.Lifetime)

		// 4.4.1) Запрос на обновление токена
		updResp, err := requestPOST(baseURL+"/api/token/update", "Bearer "+state.Connect.Token, nil)
		if err != nil {
			log.Printf("scheduler: [%s] token update request failed (network): %v", state.Connect.BackAPI, err)
			return doLogin(state)
		}
		defer updResp.Body.Close()

		if updResp.StatusCode == http.StatusOK {
			var updRes struct {
				Update string `json:"update"`
			}
			if err := json.NewDecoder(updResp.Body).Decode(&updRes); err == nil && updRes.Update != "" {
				// Успешно обновили токен в state
				state.Connect.Token = updRes.Update
				state.Connect.UpdateTime = time.Now().Format(time.RFC3339)

				// СИНХРОНИЗАЦИЯ: Если это тот же backAPI, что и в globalConnect,
				// обновляем глобальный коннект и сохраняем на диск
				if globalConnect.BackAPI == state.Connect.BackAPI {
					globalConnect.Token = updRes.Update
					globalConnect.UpdateTime = state.Connect.UpdateTime
					saveConnect(globalConnect)
				}

				// Уведомляем браузер
				BroadcastTokenUpdate(state.Connect.BackAPI, state.Connect.User, updRes.Update)

				log.Printf("scheduler: [%s] token successfully updated", state.Connect.BackAPI)
				return true
			}
			log.Printf("scheduler: [%s] token update response is invalid or empty", state.Connect.BackAPI)
		} else {
			log.Printf("scheduler: [%s] token update failed (status %d), falling back to login", state.Connect.BackAPI, updResp.StatusCode)
		}

		// Если обновление не удалось, идем на полную авторизацию
		return doLogin(state)
	}

	// Токен жив, можно работать
	return true
}

// doLogin выполняет вход и сохраняет токен в state.Connect.
// ВАЖНО: Вызывающий код должен удерживать state.ConnectMutex!
func doLogin(state *BackAPIState) bool {
	token, ok := apiLogin(state.Connect.BackAPI, state.Connect.User, state.Connect.Password)
	if ok {
		state.Connect.Token = token
		state.Connect.UpdateTime = time.Now().Format(time.RFC3339)

		// Обновляем globalConnect и data/connect, если это тот же backAPI
		if globalConnect.BackAPI == state.Connect.BackAPI {
			globalConnect.Token = token
			globalConnect.UpdateTime = state.Connect.UpdateTime
			saveConnect(globalConnect)
		}

		BroadcastTokenUpdate(state.Connect.BackAPI, state.Connect.User, token)
		log.Printf("scheduler: [%s] successfully logged in, token updated", state.Connect.BackAPI)
		return true
	}

	state.Connect.Token = ""
	state.Connect.UpdateTime = ""
	if globalConnect.BackAPI == state.Connect.BackAPI {
		globalConnect.Token = ""
		globalConnect.UpdateTime = ""
		saveConnect(globalConnect)
	}
	log.Printf("scheduler: [%s] login failed for user %s, token and update_time reset", state.Connect.BackAPI, state.Connect.User)
	return false
}

// isBackendFree проверяет опцию startexchange.
// Возвращает (свободен_ли_бэкенд, текущий_статус_или_ошибка)
func isBackendFree(state *BackAPIState) (bool, string) {
	state.ConnectMutex.Lock()
	token := state.Connect.Token
	backAPI := state.Connect.BackAPI
	state.ConnectMutex.Unlock()

	if token == "" || backAPI == "" {
		return false, "no token or backAPI"
	}

	baseURL := strings.TrimRight(ensureScheme(backAPI), "/")
	reqURL := baseURL + "/api/options?key=startexchange"

	resp, err := requestGET(reqURL, "Bearer "+token)
	if err != nil {
		return false, fmt.Sprintf("network error: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return false, fmt.Sprintf("HTTP %d", resp.StatusCode)
	}

	var res struct {
		Options interface{} `json:"options"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		return false, "parse error"
	}

	if res.Options == nil {
		return true, "null" // Если null, считаем свободным
	}

	switch v := res.Options.(type) {
	case string:
		if strings.ToLower(v) == "false" {
			return true, "false"
		}
		return false, v
	case bool:
		if !v {
			return true, "false"
		}
		return false, "true"
	default:
		return false, fmt.Sprintf("%v", v)
	}
}

// startWorker обрабатывает очередь для одного backAPI
func startWorker(state *BackAPIState) {
	defer func() {
		state.QueueMutex.Lock()
		state.IsWorkerRunning = false
		state.QueueMutex.Unlock()
		scheduleBroadcast()
	}()

	for {
		state.QueueMutex.Lock()
		if len(state.Queue) == 0 {
			state.QueueMutex.Unlock()
			return
		}
		tc := state.Queue[0]
		state.QueueMutex.Unlock()

		// Ожидание освобождения бэка
		backendReady := false
		tc.Logger.Write("Ожидание освобождения бэкенда...")

		lastStatus := ""
		for {
			isFree, status := isBackendFree(state)
			if isFree {
				backendReady = true
				break
			}

			// Проверка фатальных ошибок (сеть или 4xx/5xx)
			if strings.Contains(status, "network error") || strings.HasPrefix(status, "HTTP 5") || strings.HasPrefix(status, "HTTP 4") {
				log.Printf("worker: [%s] error checking backend status: %s. Skipping task.", state.Connect.BackAPI, status)
				tc.SetError(fmt.Sprintf("Ошибка проверки статуса бэкенда: %s", status))
				tc.Status = "false"
				scheduleBroadcast()
				break
			}

			// Логируем только при смене статуса, чтобы не спамить
			if status != lastStatus {
				log.Printf("worker: [%s] backend busy (status: %s), waiting...", state.Connect.BackAPI, status)
				tc.Logger.Write(fmt.Sprintf("Ожидание бэкенда, текущий статус: %s", status))
				lastStatus = status
			}

			time.Sleep(3 * time.Second)
		}

		if backendReady {
			tc.Logger.Write("Бэкенд свободен. Запуск обмена.")
			log.Printf("worker: [%s] starting exchange for schedule %d", state.Connect.BackAPI, tc.Schedule.ID)
			executeExchange(tc, state)
		}

		// Удаление из очереди и обновление last_load
		state.QueueMutex.Lock()
		state.Queue = state.Queue[1:]
		state.QueueMutex.Unlock()

		updateLastLoad(tc.Schedule.ID, time.Now().Format(time.RFC3339))
		scheduleBroadcast()
	}
}

// parsePeriodDuration извлекает длительность из cron-строки.
// Например, "4 1 * * *" -> 1 час 4 минуты.
func parsePeriodDuration(cron string) time.Duration {
	min, hour, minWildcard, hourWildcard, ok := parseCronMinuteHour(cron)
	if !ok {
		return 1 * time.Minute // Безопасный fallback при ошибке
	}

	// Если для периода указана звездочка, считаем её за 0
	if minWildcard {
		min = 0
	}
	if hourWildcard {
		hour = 0
	}

	dur := time.Duration(hour)*time.Hour + time.Duration(min)*time.Minute

	// Если задали нулевой период (0 0 * * *), делаем минималку в 1 минуту
	if dur == 0 {
		dur = 1 * time.Minute
	}
	return dur
}

// parseCronMinuteHour разбирает первые два поля cron-выражения (минуты и часы).
// Возвращает: минуты, часы, флаг "звездочка" для минут, флаг "звездочка" для часов, флаг успеха.
func parseCronMinuteHour(cron string) (min int, hour int, minWildcard bool, hourWildcard bool, ok bool) {
	parts := strings.Fields(cron)
	if len(parts) < 2 {
		return 0, 0, false, false, false
	}

	minStr, hourStr := parts[0], parts[1]
	minWildcard = (minStr == "*")
	hourWildcard = (hourStr == "*")

	if !minWildcard {
		var err error
		min, err = strconv.Atoi(minStr)
		if err != nil {
			return 0, 0, false, false, false // невалидное число
		}
	}
	if !hourWildcard {
		var err error
		hour, err = strconv.Atoi(hourStr)
		if err != nil {
			return 0, 0, false, false, false // невалидное число
		}
	}
	return min, hour, minWildcard, hourWildcard, true
}

type runScheduleReq struct {
	ID      int    `json:"id"`
	Request string `json:"request"`
}

// POST /api/schedules/run
// Ручной запуск расписания по его ID
func runScheduleHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req runScheduleReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad body"})
		return
	}

	if !checkAuthOrError(w, r, req.Request) {
		return
	}

	if req.ID == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "schedule.id is required"})
		return
	}

	// 1. Находим расписание в файле
	list, err := loadSchedules()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to load schedules"})
		return
	}

	var sched *TSchedule
	for i := range list {
		if list[i].ID == req.ID {
			sched = &list[i]
			break
		}
	}

	if sched == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "schedule not found"})
		return
	}

	// 2. Делегируем добавление в очередь (без проверки shouldRun, так как это ручной запуск)
	err = addScheduleToQueue(*sched)
	if err != nil {
		if err.Error() == "queue full (max 4)" {
			writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Очередь заполнена (максимум 4 задачи). Дождитесь завершения текущих."})
		} else if err.Error() == "auth failed" {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Ошибка авторизации на бэкенде. Проверьте настройки подключения."})
		} else {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		}
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"success": true,
		"message": "Schedule added to queue",
	})
}

// SetScheduleError сохраняет последнюю ошибку для расписания
func SetScheduleError(id int, errMsg string) {
	scheduleErrorsMutex.Lock()
	scheduleErrors[id] = errMsg
	scheduleErrorsMutex.Unlock()
}

// ClearScheduleError удаляет ошибку (вызывается при добавлении в очередь)
func ClearScheduleError(id int) {
	scheduleErrorsMutex.Lock()
	delete(scheduleErrors, id)
	scheduleErrorsMutex.Unlock()
}

// GetScheduleError возвращает последнюю ошибку или пустую строку
func GetScheduleError(id int) string {
	scheduleErrorsMutex.RLock()
	defer scheduleErrorsMutex.RUnlock()
	return scheduleErrors[id]
}

// SetError — метод TaskContext для удобной фиксации ошибок
func (tc *TaskContext) SetError(errMsg string) {
	tc.Error = errMsg
	tc.Logger.Write("error: " + errMsg)
	SetScheduleError(tc.Schedule.ID, errMsg)
}

// GET /api/schedules/error?id=123
func getScheduleErrorHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	idStr := r.URL.Query().Get("id")
	if idStr == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "id is required"})
		return
	}
	id, err := strconv.Atoi(idStr)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid id"})
		return
	}

	errMsg := GetScheduleError(id)
	if errMsg == "" {
		errMsg = "noerror"
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"id":    id,
		"error": errMsg,
	})
}

// SyncConnectToStates обновляет активные воркеры при изменении globalConnect
func SyncConnectToStates(conn TConnect) {
	schedulerMutex.RLock()
	state, exists := backAPIs[conn.BackAPI]
	schedulerMutex.RUnlock()

	if exists {
		state.ConnectMutex.Lock()
		state.Connect.User = conn.User
		state.Connect.Password = conn.Password
		state.Connect.Token = conn.Token
		state.Connect.UpdateTime = conn.UpdateTime
		state.ConnectMutex.Unlock()
		log.Printf("scheduler: [%s] active state updated from global connect", conn.BackAPI)
	}
}
