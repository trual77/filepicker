package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// executeExchange реализует алгоритм tz_exchange.md
func executeExchange(tc *TaskContext, state *BackAPIState) {
	sched := tc.Schedule

	state.ConnectMutex.Lock()
	backAPI := state.Connect.BackAPI
	authHeader := "Bearer " + state.Connect.Token
	state.ConnectMutex.Unlock()

	// Фиксируем стартовую позицию для .idx
	startPos := tc.Logger.GetLogSize()
	// По завершении функции записываем конечную позицию
	defer tc.Logger.WriteIdx(startPos)

	tc.Logger.Write("Начало процесса обмена")
	log.Printf("exchange: [%s] starting exchange for schedule %d (profile: %d)", backAPI, sched.ID, sched.ProfileID)

	// 1. Получение профиля
	tc.Logger.Write("Получение профиля загрузки...")
	profile, err := getProfile(backAPI, authHeader, sched.ProfileID)
	if err != nil {
		tc.SetError(fmt.Sprintf("Ошибка получения профиля: %v", err))
		tc.Status = "false"
		scheduleBroadcast()
		log.Printf("exchange: [%s] %v. Exiting task.", backAPI, tc.Error)
		return
	}
	tc.Logger.Write("Профиль успешно получен")

	var uploadedNames []string
	var uploadedLocalPaths []string
	var exchangePath string

	var sourceType string
	if srcMap, ok := profile["source"].(map[string]interface{}); ok {
		sourceType, _ = srcMap["type"].(string)
	}

	if sourceType != "disk" {
		tc.Logger.Write(fmt.Sprintf("Тип источника '%s' не 'disk'. Отправка файлов пропущена.", sourceType))
		log.Printf("exchange: [%s] source.type is not 'disk' (got '%s'), skipping files upload", backAPI, sourceType)
	} else {
		// 2 и 3. Поиск и отправка файлов
		var errFiles error
		uploadedNames, exchangePath, uploadedLocalPaths, errFiles = handleFiles(tc, profile, backAPI, authHeader)

		if errFiles != nil {
			tc.SetError(fmt.Sprintf("%v", errFiles))
			tc.Status = "false"
			scheduleBroadcast()
			log.Printf("exchange: [%s] %v. Exiting task.", backAPI, tc.Error)
			return
		}

		// 4. Корректировка Profile
		if len(uploadedNames) > 0 {
			profile["exchange_path"] = exchangePath
			if srcMap, ok := profile["source"].(map[string]interface{}); ok {
				srcMap["path"] = exchangePath
				srcMap["pullfiles"] = "pullfiles"
			}
			profile["source_data_is_folder"] = false
			tc.Logger.Write("Профиль скорректирован для отправленных файлов")
			log.Printf("exchange: [%s] Profile corrected (exchange_path: %s)", backAPI, exchangePath)
		}
	}

	// 5. Отправляем запрос setoption (блокировка бэкенда)
	tc.Status = "waiting_start"
	tc.Error = ""
	tc.Logger.Write("Блокировка бэкенда (setoption: waiting_start)")
	scheduleBroadcast()

	if ok, errMsg := setOptionWaitingStart(backAPI, authHeader); !ok {
		tc.SetError("Не удалось заблокировать бэкенд: " + errMsg)
		tc.Status = "false"
		scheduleBroadcast()
		log.Printf("exchange: [%s] %v. Exiting task.", backAPI, tc.Error)
		return
	}
	tc.Logger.Write("Бэкенд успешно заблокирован")

	// 6. Запуск загрузки
	tc.Logger.Write("Запуск загрузки на бэкенде (startexchange)")
	if ok, errMsg := startExchange(sched, profile, uploadedNames, backAPI, authHeader); !ok {
		tc.SetError("Не удалось запустить загрузку: " + errMsg)
		tc.Status = "false"
		scheduleBroadcast()
		log.Printf("exchange: [%s] %v. Exiting task.", backAPI, tc.Error)
		return
	}
	tc.Logger.Write("Загрузка успешно запущена на бэкенде")

	// 7. Ожидание завершения
	tc.Logger.Write("Ожидание завершения обмена...")
	waitForCompletion(state, tc)

	// Если при ожидании произошла ошибка — выходим.
	// Ошибка уже записана в лог через tc.SetError() и будет последней строкой.
	if tc.Error != "" {
		log.Printf("exchange: [%s] task for schedule %d finished with error", backAPI, sched.ID)
		return
	}

	// 8. Удаление файлов (autoremove)
	if sched.Autoremove && len(uploadedLocalPaths) > 0 {
		log.Printf("exchange: [%s] autoremove is enabled, deleting %d files", backAPI, len(uploadedLocalPaths))
		for _, filePath := range uploadedLocalPaths {
			if err := os.Remove(filePath); err != nil {
				// Пишем только в общий лог, не трогая лог автозагрузчика
				log.Printf("exchange: [%s] failed to delete file %s: %v", backAPI, filePath, err)
			} else {
				log.Printf("exchange: [%s] deleted file %s", backAPI, filePath)
			}
		}
	}

	// Финальная запись в общий лог (в лог автозагрузчика ничего не пишем)
	log.Printf("exchange: [%s] task for schedule %d completed", backAPI, sched.ID)
}

func getProfile(backAPI, authHeader string, profileID int) (map[string]interface{}, error) {
	url := fmt.Sprintf("%s/api/exchange-profiles/%d", strings.TrimRight(backAPI, "/"), profileID)

	resp, err := requestGET(url, authHeader)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var res struct {
		Data map[string]interface{} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		return nil, err
	}
	return res.Data, nil
}

// handleFiles ищет файлы по маске, проверяет расширения и отправляет их.
func handleFiles(tc *TaskContext, profile map[string]interface{}, backAPI, authHeader string) ([]string, string, []string, error) {
	sched := tc.Schedule
	if sched.Path == "" {
		return nil, "", nil, nil
	}

	info, err := os.Stat(sched.Path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, "", nil, fmt.Errorf("Папка не найдена: %s", sched.Path)
		}
		return nil, "", nil, fmt.Errorf("ошибка доступа к папке %s: %v", sched.Path, err)
	}
	if !info.IsDir() {
		return nil, "", nil, fmt.Errorf("указанный путь не является папкой: %s", sched.Path)
	}

	files, _ := filepath.Glob(filepath.Join(sched.Path, sched.File))
	var dataFiles []string
	var zipFiles []string

	for _, f := range files {
		ext := strings.ToLower(filepath.Ext(f))
		switch ext {
		case ".json", ".csv", ".et", ".ett", ".fods", ".ods", ".ots", ".xls", ".xlsx", ".xla", ".xlam", ".xlsb", ".xlsm", ".xlt", ".xltm", ".xltx", ".xml":
			dataFiles = append(dataFiles, f)
		case ".zip":
			zipFiles = append(zipFiles, f)
		}
	}

	toUpload := dataFiles
	if len(dataFiles) == 0 {
		toUpload = zipFiles
	}

	if len(toUpload) == 0 {
		if len(files) == 0 {
			tc.Logger.Write(fmt.Sprintf("Файлы не найдены по маске %q в папке %q", sched.File, sched.Path))
			log.Printf("exchange: [%s] файлы не найдены по маске %q в папке %q", backAPI, sched.File, sched.Path)
		} else {
			tc.Logger.Write(fmt.Sprintf("В папке %q найдено %d файлов, но ни один не соответствует разрешенным расширениям", sched.Path, len(files)))
			log.Printf("exchange: [%s] в папке %q найдено %d файлов, но ни один не соответствует разрешенным расширениям", backAPI, sched.Path, len(files))
		}
		return nil, "", nil, nil
	}

	var uploadedNames []string
	var uploadedLocalPaths []string
	var exchangePath string

	tc.Status = "upload"
	tc.FileCount = len(toUpload)
	tc.FileCurrent = 0
	tc.FileSending = ""
	scheduleBroadcast()

	tc.Logger.Write(fmt.Sprintf("Начало загрузки файлов (всего %d)", len(toUpload)))

	for _, file := range toUpload {
		tc.FileCurrent++
		tc.FileSending = filepath.Base(file)
		scheduleBroadcast()

		tc.Logger.Write(fmt.Sprintf("Загрузка файла %s (%d из %d)...", tc.FileSending, tc.FileCurrent, tc.FileCount))

		info1, _ := os.Stat(file)

		path, name, err := uploadFileToBackend(file, backAPI, authHeader, profile)
		if err != nil {
			log.Printf("exchange: failed to upload %s: %v", file, err)
			tc.SetError(fmt.Sprintf("Ошибка загрузки файла %s: %v", tc.FileSending, err))
			scheduleBroadcast()
			continue
		}

		info2, _ := os.Stat(file)
		if info1.ModTime() != info2.ModTime() || info1.Size() != info2.Size() {
			log.Printf("exchange: file %s changed during upload, skipping", file)
			tc.SetError(fmt.Sprintf("Файл %s изменился во время загрузки", tc.FileSending))
			scheduleBroadcast()
			continue
		}

		uploadedNames = append(uploadedNames, name)
		uploadedLocalPaths = append(uploadedLocalPaths, file)
		if path != "" {
			exchangePath = path
		}

		tc.Logger.Write(fmt.Sprintf("Файл %s успешно загружен", tc.FileSending))
	}

	tc.FileSending = ""
	tc.FileCurrent = 0
	tc.FileCount = 0
	scheduleBroadcast()

	tc.Logger.Write("Завершение загрузки файлов")

	return uploadedNames, exchangePath, uploadedLocalPaths, nil
}

// uploadFileToBackend отправляет файл на бэкенд и возвращает (ExchangePath, UploadedName, error)
func uploadFileToBackend(localPath, backAPI, authHeader string, profile map[string]interface{}) (string, string, error) {
	// 1. Вычисляем правильное имя файла с учетом префиксов
	ext := strings.ToLower(filepath.Ext(localPath))
	originalName := filepath.Base(localPath)
	targetName := originalName

	nameAnalytic, _ := profile["name_analytic"].(string)
	nameFact, _ := profile["name_fact"].(string)

	if ext == ".json" {
		// Если name_analytic != "", то все файлы (в т.ч. json) должны начинаться на него
		if nameAnalytic != "" && !strings.HasPrefix(strings.ToLower(targetName), strings.ToLower(nameAnalytic)) {
			targetName = nameAnalytic + "_" + targetName
		}
	} else {
		// Для остальных файлов приоритет у name_fact
		if nameFact != "" {
			if !strings.HasPrefix(strings.ToLower(targetName), strings.ToLower(nameFact)) {
				targetName = nameFact + "_" + targetName
			}
		} else if nameAnalytic != "" {
			if !strings.HasPrefix(strings.ToLower(targetName), strings.ToLower(nameAnalytic)) {
				targetName = nameAnalytic + "_" + targetName
			}
		}
	}

	// 2. Формируем URL для загрузки (Resumable.js)
	baseURL := strings.TrimRight(ensureScheme(backAPI), "/")
	targetURL := baseURL + "/api/pullfiles/upload-file"

	// 3. Отправляем файл (передаем targetName в customName)
	res, err := uploadFileChunked(localPath, targetURL, authHeader, "", "", targetName, nil)
	if err != nil {
		return "", "", err
	}
	if !res.Success {
		return "", "", fmt.Errorf("upload denied: %s", res.Error)
	}

	// 4. Извлекаем ExchangePath из ответа
	// Пример res.Path: "C:\\back1\\back\\storage\\pullfiles\\"
	exchangePath := res.Path
	exchangePath = strings.ReplaceAll(exchangePath, "\\", "/") // Приводим к linux-слешам
	exchangePath = strings.TrimRight(exchangePath, "/")        // Убираем слеш в конце

	// Отбрасываем последнюю папку "pullfiles"
	parts := strings.Split(exchangePath, "/")
	if len(parts) > 1 {
		exchangePath = strings.Join(parts[:len(parts)-1], "/")
	}

	return exchangePath, targetName, nil
}

// startExchange запускает процесс загрузки на бэкенде
func startExchange(sched TSchedule, profile map[string]interface{}, filenames []string, backAPI, authHeader string) (bool, string) {
	baseURL := strings.TrimRight(ensureScheme(backAPI), "/")
	targetURL := baseURL + "/api/startexchange"

	body := map[string]interface{}{}
	if len(filenames) == 0 {
		body["profileId"] = sched.ProfileID
	} else {
		body["folder"] = "fact"
		body["profile"] = profile
		if strings.ToLower(filepath.Ext(filenames[0])) != ".zip" {
			body["filenames"] = filenames
		}
	}

	resp, err := requestPOST(targetURL, authHeader, body)
	if err != nil {
		log.Printf("exchange: [%s] startexchange request failed (network): %v", backAPI, err)
		return false, fmt.Sprintf("network error: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		log.Printf("exchange: [%s] startexchange failed (status %d)", backAPI, resp.StatusCode)
		return false, fmt.Sprintf("HTTP %d", resp.StatusCode)
	}

	var res struct {
		Success       bool        `json:"success"`
		Status        int         `json:"status"`
		StartExchange interface{} `json:"startexchange"`
		Error         string      `json:"error,omitempty"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		log.Printf("exchange: [%s] failed to parse startexchange response: %v", backAPI, err)
		return false, fmt.Sprintf("parse error: %v", err)
	}

	if res.Error != "" {
		log.Printf("exchange: [%s] startexchange failed with error: %s", backAPI, res.Error)
		return false, res.Error
	}
	if !res.Success {
		log.Printf("exchange: [%s] startexchange returned success=false", backAPI)
		return false, "success=false"
	}

	val, ok := res.StartExchange.(string)
	if !ok || val != "success" {
		log.Printf("exchange: [%s] startexchange value is not 'success': %v", backAPI, res.StartExchange)
		return false, fmt.Sprintf("startexchange value: %v", res.StartExchange)
	}

	log.Printf("exchange: [%s] startexchange successfully initiated", backAPI)
	return true, ""
}

// waitForCompletion ожидает завершения загрузки, опрашивая статус раз в 3 секунды
func waitForCompletion(state *BackAPIState, tc *TaskContext) {
	startTime := time.Now()
	backAPI := state.Connect.BackAPI
	lastStatus := ""

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var pollerWG sync.WaitGroup
	pollerStarted := false

	log.Printf("exchange: [%s] ожидание завершения загрузки...", backAPI)

	for {
		select {
		case <-time.After(500 * time.Millisecond):
		}

		isFree, status := isBackendFree(state)

		if status != lastStatus {
			log.Printf("exchange: [%s] статус загрузки: %s", backAPI, status)
			lastStatus = status

			if status == "true" || status == "True" {
				tc.Status = "true"
				tc.Error = ""
				tc.Logger.Write("Статус: загрузка выполняется")
				scheduleBroadcast()

				if !pollerStarted {
					pollerStarted = true
					pollerWG.Add(1)
					go func() {
						defer pollerWG.Done()
						fetchExchangeLogs(ctx, tc, state)
					}()
				}
			} else if strings.Contains(status, "network error") || strings.HasPrefix(status, "HTTP 5") || strings.HasPrefix(status, "HTTP 4") {
				tc.SetError(fmt.Sprintf("Ошибка проверки статуса: %s", status))
				tc.Status = "false"
				scheduleBroadcast()
				log.Printf("exchange: [%s] %v. Exiting task.", backAPI, tc.Error)
				cancel()
				pollerWG.Wait()
				return
			}
		}

		if isFree {
			cancel()        // просим поллер остановиться
			pollerWG.Wait() // ждем, пока он сделает финальный запрос

			elapsed := time.Since(startTime)
			tc.Logger.Write(fmt.Sprintf("Статус: загрузка завершена. Затрачено времени: %s", elapsed.Round(time.Second)))
			log.Printf("exchange: [%s] загрузка закончилась. Затрачено времени: %s", backAPI, elapsed.Round(time.Second))
			tc.Status = "false"
			scheduleBroadcast()
			return
		}
	}
}

// setOptionWaitingStart блокирует бэкенд от других загрузок, отправляя опцию "waiting start".
// Возвращает true только в случае строгого соответствия ответа ТЗ.
func setOptionWaitingStart(backAPI, authHeader string) (bool, string) {
	baseURL := strings.TrimRight(ensureScheme(backAPI), "/")
	targetURL := baseURL + "/api/setoption"

	payload := map[string]string{
		"key":   "startexchange",
		"value": "waiting start",
	}

	resp, err := requestPOST(targetURL, authHeader, payload)
	if err != nil {
		log.Printf("exchange: [%s] setoption request failed (network): %v", backAPI, err)
		return false, fmt.Sprintf("network error: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		log.Printf("exchange: [%s] setoption failed (status %d)", backAPI, resp.StatusCode)
		return false, fmt.Sprintf("HTTP %d", resp.StatusCode)
	}

	var res struct {
		Success   bool        `json:"success"`
		Status    int         `json:"status"`
		SetOption interface{} `json:"setoption"`
		Error     string      `json:"error,omitempty"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		log.Printf("exchange: [%s] failed to parse setoption response: %v", backAPI, err)
		return false, fmt.Sprintf("parse error: %v", err)
	}

	if res.Error != "" {
		log.Printf("exchange: [%s] setoption failed with error: %s", backAPI, res.Error)
		return false, res.Error
	}

	if !res.Success {
		log.Printf("exchange: [%s] setoption returned success=false", backAPI)
		return false, "success=false"
	}

	if res.SetOption == nil {
		log.Printf("exchange: [%s] setoption response is missing 'setoption' field", backAPI)
		return false, "missing setoption field"
	}

	optMap, ok := res.SetOption.(map[string]interface{})
	if !ok {
		log.Printf("exchange: [%s] setoption is not an object: %v", backAPI, res.SetOption)
		return false, fmt.Sprintf("invalid setoption type: %v", res.SetOption)
	}

	key, _ := optMap["key"].(string)
	value, _ := optMap["value"].(string)
	if key != "startexchange" || value != "waiting start" {
		log.Printf("exchange: [%s] setoption mismatch: got {%s, %s}", backAPI, key, value)
		return false, fmt.Sprintf("setoption mismatch: got {%s, %s}", key, value)
	}

	log.Printf("exchange: [%s] setoption successfully set to waiting start", backAPI)
	return true, ""
}

// GetLogEntry — запись из ответа /api/getlog. Формат: [id, "line"]
type GetLogEntry struct {
	ID   int
	Line string
}

func (e *GetLogEntry) UnmarshalJSON(data []byte) error {
	var arr []json.RawMessage
	if err := json.Unmarshal(data, &arr); err != nil {
		return err
	}
	if len(arr) < 2 {
		return fmt.Errorf("getlog entry must have 2 elements, got %d", len(arr))
	}
	if err := json.Unmarshal(arr[0], &e.ID); err != nil {
		return fmt.Errorf("failed to parse id: %w", err)
	}
	if err := json.Unmarshal(arr[1], &e.Line); err != nil {
		return fmt.Errorf("failed to parse line: %w", err)
	}
	return nil
}

// fetchExchangeLogs поллит /api/getlog раз в секунду, пока выполняется обмен.
// Записывает все приходящие логи в .log файл и отправляет последнюю строку в SSE.
func fetchExchangeLogs(ctx context.Context, tc *TaskContext, state *BackAPIState) {
	state.ConnectMutex.Lock()
	backAPI := state.Connect.BackAPI
	token := state.Connect.Token
	state.ConnectMutex.Unlock()

	baseURL := strings.TrimRight(ensureScheme(backAPI), "/")
	lastID := 0
	client := &http.Client{Timeout: 5 * time.Second}

	doPoll := func() {
		url := fmt.Sprintf("%s/api/getlog?id=%d", baseURL, lastID)
		req, err := http.NewRequest("GET", url, nil)
		if err != nil {
			// Здесь оставляем лог, так как это реальная ошибка
			log.Printf("exchange: [%s] getlog invalid url: %v", backAPI, err)
			return
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/json")

		resp, err := client.Do(req)
		if err != nil {
			log.Printf("exchange: [%s] getlog request failed: %v", backAPI, err)
			return
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			log.Printf("exchange: [%s] getlog HTTP %d", backAPI, resp.StatusCode)
			return
		}

		var res struct {
			GetLog []GetLogEntry `json:"getlog"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
			log.Printf("exchange: [%s] getlog parse error: %v", backAPI, err)
			return
		}

		if len(res.GetLog) == 0 {
			return // ничего нового
		}

		// Пишем все строки в лог-файл КАК ЕСТЬ (с датой/временем, которое пришло с бэкенда)
		for _, entry := range res.GetLog {
			tc.Logger.WriteRaw(entry.Line)
			lastID = entry.ID + 1
		}

		// Отправляем в SSE только последнюю строку, ОЧИЩЕННУЮ от даты/времени
		lastEntry := res.GetLog[len(res.GetLog)-1]
		cleanLastLine := stripLogTimestamp(lastEntry.Line)

		GlobalHub.Broadcast("exchange_log", map[string]interface{}{
			"schedule_id": tc.Schedule.ID,
			"backAPI":     backAPI,
			"line_number": lastEntry.ID,
			"line":        cleanLastLine,
		})

		// Убрали log.Printf, который спамил в logs.log
	}

	// Первый запрос — сразу
	doPoll()

	for {
		select {
		case <-ctx.Done():
			// Даем бэкенду 300мс на запись финальных логов и делаем контрольный запрос
			time.Sleep(300 * time.Millisecond)
			doPoll()
			return
		case <-time.After(1 * time.Second):
			doPoll()
		}
	}
}

// Регулярное выражение для поиска даты/времени в начале строки.
// Например: "[03:11:2026 11:53:22]: " или "[03.11.2026 11:53:22] "
var logPrefixRegex = regexp.MustCompile(`^\[.*?\]:?\s*`)

// stripLogTimestamp удаляет дату и время из начала строки, если они там есть.
func stripLogTimestamp(line string) string {
	return logPrefixRegex.ReplaceAllString(line, "")
}
