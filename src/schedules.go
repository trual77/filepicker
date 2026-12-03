package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/ncruces/zenity"
)

// TConnect - структура для хранения данных подключения
type TConnect struct {
	BackAPI    string `json:"backAPI"`
	User       string `json:"user,omitempty"`
	Password   string `json:"password,omitempty"`
	Token      string `json:"token,omitempty"`
	UpdateTime string `json:"update_time,omitempty"` // <--- ДОБАВЛЕНО (RFC3339)
}

// TPlan - план загрузки
type TPlan struct {
	Schedule  []string `json:"schedule"`
	StartTime string   `json:"startTime"`
	Type      string   `json:"type"`
}

// TSchedule - основная структура расписания (хранится в файле)
type TSchedule struct {
	ID         int    `json:"id"`
	Connect    string `json:"connect"` // Зашифрованная строка
	Created    string `json:"created"`
	LastLoad   string `json:"last_load"`
	Path       string `json:"path"`
	File       string `json:"file"`
	ProfileID  int    `json:"profile_id"`
	Autoload   bool   `json:"autoload"`
	Autoremove bool   `json:"autoremove"`
	Plan       TPlan  `json:"plan"`
}

// ResponseSchedule - структура для отправки клиенту (connect расшифрован)
type ResponseSchedule struct {
	ID         int      `json:"id"`
	Connect    TConnect `json:"connect"` // Объект без пароля
	Created    string   `json:"created"`
	LastLoad   string   `json:"last_load"`
	Path       string   `json:"path"`
	File       string   `json:"file"`
	ProfileID  int      `json:"profile_id"`
	Autoload   bool     `json:"autoload"`
	Autoremove bool     `json:"autoremove"`
	Plan       TPlan    `json:"plan"`
}

// TSchedulePatch - структура для частичного обновления
type TSchedulePatch struct {
	ID         int     `json:"id"`
	Connect    *string `json:"connect"`
	Path       *string `json:"path"`
	File       *string `json:"file"`
	ProfileID  *int    `json:"profile_id"`
	Autoload   *bool   `json:"autoload"`
	Autoremove *bool   `json:"autoremove"`
	Plan       *TPlan  `json:"plan"`
	Created    *string `json:"created"`
	LastLoad   *string `json:"last_load"`
}

// Структуры запросов
type createScheduleReq struct {
	Request  string    `json:"request"`
	Schedule TSchedule `json:"schedule"`
}
type removeSchedulesReq struct {
	Request string `json:"request"`
	IDs     []int  `json:"ids"`
}
type patchScheduleReq struct {
	Request  string         `json:"request"`
	Schedule TSchedulePatch `json:"schedule"`
}

var (
	schedulesFileMutex   sync.Mutex
	globalConnect        TConnect
	settingsBrowserCmd   *exec.Cmd
	settingsBrowserMutex sync.Mutex
	currentSettingsCfg   string
	settingsConfigs      = make(map[string]string) // randStr -> JSON
	settingsConfigsMutex sync.Mutex
)

// ---------- Работа с файлом connect ----------

func loadConnect() {
	filePath := filepath.Join(pathData, "connect")
	data, err := os.ReadFile(filePath)
	if err != nil {
		log.Printf("connect: file not found or unreadable: %v", err)
		return
	}
	dec, err := decrypt(string(data), secretKey)
	if err != nil {
		log.Printf("connect: decrypt error: %v", err)
		return
	}
	var c TConnect
	if err := json.Unmarshal([]byte(dec), &c); err == nil {
		globalConnect = c
		log.Printf("connect: loaded successfully (backAPI=%s, token_set=%v)", c.BackAPI, c.Token != "")
	} else {
		log.Printf("connect: unmarshal error: %v", err)
	}
}

func saveConnect(c TConnect) {
	b, _ := json.Marshal(c)
	enc, _ := encrypt(string(b), secretKey)
	filePath := filepath.Join(pathData, "connect")
	if err := os.WriteFile(filePath, []byte(enc), 0644); err != nil {
		log.Printf("connect: save error: %v", err)
	} else {
		log.Printf("connect: saved successfully (token_set=%v)", c.Token != "")
	}
}

// ---------- Логика Настроек Расписаний (UI) ----------

func ensureScheme(api string) string {
	if !strings.HasPrefix(api, "http://") && !strings.HasPrefix(api, "https://") {
		return "http://" + api
	}
	return api
}

func checkBasesize(backAPI, token string) bool {
	// Правильное построение URL с сохранением базового пути
	baseURL := strings.TrimRight(ensureScheme(backAPI), "/")
	targetURL := baseURL + "/api/basesize"

	resp, err := requestGET(targetURL, "Bearer "+token)
	if err != nil {
		log.Printf("checkBasesize: network error: %v", err)
		return false
	}
	defer resp.Body.Close()

	return resp.StatusCode == http.StatusOK
}

func apiLogin(backAPI, user, pass string) (string, bool) {
	log.Printf("apiLogin: backAPI=%q, user=%q, pass_len=%d", backAPI, user, len(pass))

	// Правильное построение URL с сохранением базового пути
	baseURL := strings.TrimRight(ensureScheme(backAPI), "/")
	targetURL := baseURL + "/api/login"

	payload := map[string]string{"username": user, "password": pass}

	resp, err := requestPOST(targetURL, "", payload)
	if err != nil {
		log.Printf("apiLogin: network error: %v", err)
		return "", false
	}
	defer resp.Body.Close()

	if resp.StatusCode == 200 {
		var res struct {
			APIToken string `json:"api_token"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&res); err == nil && res.APIToken != "" {
			return res.APIToken, true
		}
		log.Printf("apiLogin: response 200 OK, but api_token is empty or invalid")
	} else {
		log.Printf("apiLogin: backend returned status %d", resp.StatusCode)
	}

	return "", false
}

func handleScheduleSettings() {
	settingsMu.Lock()
	defer settingsMu.Unlock()

	// 1. Проверка существующего токена
	if globalConnect.BackAPI != "" && globalConnect.Token != "" {
		if checkBasesize(globalConnect.BackAPI, globalConnect.Token) {
			openScheduleSettings()
			return
		}
		// Токен невалиден — сбрасываем
		globalConnect.Token = ""
		globalConnect.UpdateTime = ""
		saveConnect(globalConnect)
		SyncConnectToStates(globalConnect) // <--- СИНХРОНИЗАЦИЯ
		log.Printf("handleScheduleSettings: token is invalid, reset")
	}

	// 2. Попытка автоматического входа
	if globalConnect.BackAPI != "" && globalConnect.User != "" && globalConnect.Password != "" {
		token, ok := apiLogin(globalConnect.BackAPI, globalConnect.User, globalConnect.Password)
		if ok {
			globalConnect.Token = token
			globalConnect.UpdateTime = time.Now().Format(time.RFC3339)
			saveConnect(globalConnect)

			SyncConnectToStates(globalConnect) // <--- СИНХРОНИЗАЦИЯ
			BroadcastTokenUpdate(globalConnect.BackAPI, globalConnect.User, token)

			openScheduleSettings()
			return
		}
		// Автоматический вход не удался
		globalConnect.Token = ""
		globalConnect.UpdateTime = ""
		saveConnect(globalConnect)
		SyncConnectToStates(globalConnect) // <--- СИНХРОНИЗАЦИЯ
		log.Printf("handleScheduleSettings: auto-login failed, token reset")
	}

	// 3. Диалог ввода
	for {
		api, user, pass, ok := showLoginDialog(globalConnect.BackAPI, globalConnect.User, globalConnect.Password)
		if !ok {
			return
		}

		globalConnect.BackAPI = api
		globalConnect.User = user
		globalConnect.Password = pass
		globalConnect.Token = ""
		globalConnect.UpdateTime = ""

		token, success := apiLogin(api, user, pass)
		if success {
			globalConnect.Token = token
			globalConnect.UpdateTime = time.Now().Format(time.RFC3339)
			saveConnect(globalConnect)

			SyncConnectToStates(globalConnect) // <--- СИНХРОНИЗАЦИЯ
			BroadcastTokenUpdate(globalConnect.BackAPI, globalConnect.User, token)

			openScheduleSettings()
			return
		} else {
			saveConnect(globalConnect)
			SyncConnectToStates(globalConnect) // <--- СИНХРОНИЗАЦИЯ
			_ = zenity.Error("Не удалось подключиться к Биплану. Проверьте введенные данные.", zenity.Title("Ошибка подключения"))
		}
	}
}

func showLoginDialog(api, user, pass string) (string, string, string, bool) {
	log.Printf("showLoginDialog: passing api=%q, user=%q, pass_set=%v", api, user, pass != "")

	if runtime.GOOS == "windows" {
		return showLoginDialogWindows(api, user, pass)
	}

	if runtime.GOOS == "linux" && findInPath("yad") != "" {
		childEnv := append([]string{}, os.Environ()...)
		childEnv = append(childEnv, "LANG=C.UTF-8", "LC_ALL=C.UTF-8")

		cmd := exec.Command("yad",
			"--form",
			"--title=Нет подключения к Биплану",
			"--text=Введите пожалуйста учетные данные.",
			"--field=Ссылка API Биплана:",
			"--field=Имя пользователя Биплана:",
			"--field=Пароль пользователя:H",
			"--separator=|",
			"--button=Подключить:0",
			"--button=Отмена:1",
			api, user, pass,
		)
		cmd.Env = childEnv
		out, err := cmd.Output()
		if err != nil {
			return "", "", "", false
		}
		parts := strings.Split(strings.TrimSpace(string(out)), "|")
		if len(parts) == 3 {
			return parts[0], parts[1], parts[2], true
		}
	}

	resAPI, err := zenity.Entry("Ссылка API Биплана:", zenity.Title("Нет подключения к Биплану"), zenity.EntryText(api))
	if err != nil {
		return "", "", "", false
	}
	resUser, err := zenity.Entry("Имя пользователя Биплана:", zenity.Title("Нет подключения к Биплану"), zenity.EntryText(user))
	if err != nil {
		return "", "", "", false
	}
	resPass, err := zenity.Entry("Пароль пользователя:", zenity.Title("Нет подключения к Биплану"), zenity.EntryText(pass))
	if err != nil {
		return "", "", "", false
	}
	return resAPI, resUser, resPass, true
}

// openScheduleSettings — обёртка для меню трея (без доп. параметров)
func openScheduleSettings() {
	_ = openScheduleSettingsWith(globalConnect, "", "", "")
}

func openScheduleSettingsWith(conn TConnect, theme, tenant, lang string) error {
	if IsSettingsWindowOpen() {
		return fmt.Errorf("settings window is already open")
	}

	randBytes := make([]byte, 4)
	_, _ = rand.Read(randBytes)
	randStr := hex.EncodeToString(randBytes)

	cfg := map[string]string{
		"backAPI": conn.BackAPI,
		"user":    conn.User,
		"token":   conn.Token,
	}
	if theme != "" {
		cfg["theme"] = theme
	}
	if tenant != "" {
		cfg["tenant"] = tenant
	}
	if lang != "" {
		cfg["lang"] = lang
	}
	cfgBytes, _ := json.Marshal(cfg)

	settingsConfigsMutex.Lock()
	settingsConfigs[randStr] = string(cfgBytes)
	settingsConfigsMutex.Unlock()

	url := fmt.Sprintf("http://127.0.0.1:%d/?config=%s", currentPort, randStr)
	log.Printf("schedule settings: opening %s", url)

	cmd, err := openBrowser(url)
	if err != nil {
		settingsConfigsMutex.Lock()
		delete(settingsConfigs, randStr)
		settingsConfigsMutex.Unlock()
		return err
	}

	settingsBrowserMutex.Lock()
	settingsBrowserCmd = cmd
	settingsBrowserMutex.Unlock()

	// Планируем вывод браузера на передний план через 500 мс,
	// не блокируя текущую горутину (важно для HTTP-хендлера).
	time.AfterFunc(500*time.Millisecond, func() {
		bringBrowserToFront(cmd.Process.Pid)
	})

	time.AfterFunc(10*time.Second, func() {
		settingsConfigsMutex.Lock()
		delete(settingsConfigs, randStr)
		settingsConfigsMutex.Unlock()
	})
	return nil
}

// openBrowser открывает URL и возвращает запущенный процесс для возможности управления им
func openBrowser(url string) (*exec.Cmd, error) {
	var cmd *exec.Cmd

	if runtime.GOOS == "windows" {
		if findInPath("msedge") != "" {
			cmd = exec.Command("msedge", "--app="+url)
		} else if findInPath("chrome") != "" {
			cmd = exec.Command("chrome", "--app="+url)
		} else {
			cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
		}
	} else {
		found := false
		for _, b := range []string{"google-chrome", "chromium", "chromium-browser"} {
			if findInPath(b) != "" {
				cmd = exec.Command(b, "--app="+url)
				found = true
				break
			}
		}
		if !found {
			cmd = exec.Command("xdg-open", url)
		}
	}

	if cmd == nil {
		return nil, fmt.Errorf("browser executable not found")
	}

	if err := cmd.Start(); err != nil {
		return nil, err
	}

	return cmd, nil
}

// ---------- Шифрование ----------

func encrypt(text string, key []byte) (string, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	ciphertext := gcm.Seal(nonce, nonce, []byte(text), nil)
	return base64.StdEncoding.EncodeToString(ciphertext), nil
}

func decrypt(cryptoText string, key []byte) (string, error) {
	data, err := base64.StdEncoding.DecodeString(cryptoText)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonceSize := gcm.NonceSize()
	if len(data) < nonceSize {
		return "", fmt.Errorf("ciphertext too short")
	}
	nonce, ciphertext := data[:nonceSize], data[nonceSize:]
	plaintext, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return "", err
	}
	return string(plaintext), nil
}

// ---------- Работа с файлом schedules.json ----------

func getSchedulesFilePath() string {
	return filepath.Join(pathData, "schedules.json")
}

func loadSchedulesUnsafe() ([]TSchedule, error) {
	filePath := getSchedulesFilePath()
	data, err := os.ReadFile(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return []TSchedule{}, nil
		}
		return nil, err
	}
	var list []TSchedule
	if len(data) > 0 {
		if err := json.Unmarshal(data, &list); err != nil {
			return nil, err
		}
	}
	return list, nil
}

func saveSchedulesUnsafe(list []TSchedule) error {
	filePath := getSchedulesFilePath()
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filePath, data, 0644)
}

func loadSchedules() ([]TSchedule, error) {
	schedulesFileMutex.Lock()
	defer schedulesFileMutex.Unlock()
	return loadSchedulesUnsafe()
}

func saveSchedules(list []TSchedule) error {
	schedulesFileMutex.Lock()
	defer schedulesFileMutex.Unlock()
	return saveSchedulesUnsafe(list)
}

// updateLastLoad обновляет время последней загрузки для конкретного расписания
func updateLastLoad(scheduleID int, t string) {
	schedulesFileMutex.Lock()
	defer schedulesFileMutex.Unlock()

	list, err := loadSchedulesUnsafe()
	if err != nil {
		log.Printf("scheduler: failed to load schedules for last_load update: %v", err)
		return
	}
	for i := range list {
		if list[i].ID == scheduleID {
			list[i].LastLoad = t
			break
		}
	}
	if err := saveSchedulesUnsafe(list); err != nil {
		log.Printf("scheduler: failed to save last_load: %v", err)
	}
}

// formatForClient расшифровывает connect и убирает password
func formatForClient(s TSchedule) ResponseSchedule {
	resp := ResponseSchedule{
		ID:         s.ID,
		Created:    s.Created,
		LastLoad:   s.LastLoad,
		Path:       s.Path,
		File:       s.File,
		ProfileID:  s.ProfileID,
		Autoload:   s.Autoload,
		Autoremove: s.Autoremove,
		Plan:       s.Plan,
	}
	if s.Connect != "" {
		decrypted, err := decrypt(s.Connect, secretKey)
		if err == nil {
			var conn TConnect
			if json.Unmarshal([]byte(decrypted), &conn) == nil {
				conn.Password = ""
				resp.Connect = conn
			}
		}
	}
	return resp
}

// ---------- API Handlers ----------

func checkAuthOrError(w http.ResponseWriter, r *http.Request, reqURL string) bool {
	if reqURL == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "request is required"})
		return false
	}

	authHeader := r.Header.Get("Authorization")
	tenant := r.Header.Get("tenant")
	lang := r.Header.Get("lang")

	resp := checkBackendAuth(reqURL, authHeader, tenant, lang)
	if resp == nil {
		log.Printf("schedules: backend request failed (network)")
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "backend request failed"})
		return false
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		ct := resp.Header.Get("Content-Type")
		if ct == "" {
			ct = "application/json; charset=utf-8"
		}
		log.Printf("schedules: backend returned HTTP %d, propagating to client", resp.StatusCode)
		w.Header().Set("Content-Type", ct)
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(body)
		return false
	}

	return true
}

// GET /api/schedules, POST /api/schedules
func getSchedulesHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		list, err := loadSchedules()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}

		respList := make([]ResponseSchedule, 0, len(list))
		for _, s := range list {
			respList = append(respList, formatForClient(s))
		}
		writeJSON(w, http.StatusOK, respList)
		return
	}

	if r.Method == http.MethodPost {
		var req createScheduleReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad body"})
			return
		}

		if !checkAuthOrError(w, r, req.Request) {
			return
		}

		schedulesFileMutex.Lock()
		defer schedulesFileMutex.Unlock()

		list, err := loadSchedulesUnsafe()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}

		sched := req.Schedule
		maxID := 0
		for _, s := range list {
			if s.ID > maxID {
				maxID = s.ID
			}
		}
		sched.ID = maxID + 1
		sched.Created = time.Now().Format(time.RFC3339)
		sched.LastLoad = ""

		if sched.Connect != "" {
			var tempConn TConnect
			if err := json.Unmarshal([]byte(sched.Connect), &tempConn); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "connect must be a valid JSON string"})
				return
			}

			// АВТОПОДСТАНОВКА ТОКЕНА: если токена нет, а backAPI совпадает с глобальным
			if tempConn.Token == "" && tempConn.BackAPI == globalConnect.BackAPI && globalConnect.Token != "" {
				tempConn.Token = globalConnect.Token
			}

			// Проверка: должен быть либо токен, либо пара логин/пароль
			if tempConn.Token == "" && (tempConn.User == "" || tempConn.Password == "") {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "connect must contain either a token or user and password"})
				return
			}

			// УСТАНАВЛИВАЕМ ВРЕМЯ ОБНОВЛЕНИЯ
			tempConn.UpdateTime = time.Now().Format(time.RFC3339)

			// Сериализуем обратно в строку для шифрования
			updatedConnBytes, _ := json.Marshal(tempConn)
			connStr := string(updatedConnBytes)

			enc, err := encrypt(connStr, secretKey)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "encryption failed"})
				return
			}
			sched.Connect = enc
		}

		list = append(list, sched)
		if err := saveSchedulesUnsafe(list); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}

		writeJSON(w, http.StatusOK, formatForClient(sched))
		return
	}

	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
}

// POST /api/schedules/remove
func removeSchedulesHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req removeSchedulesReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad body"})
		return
	}

	if !checkAuthOrError(w, r, req.Request) {
		return
	}

	schedulesFileMutex.Lock()
	defer schedulesFileMutex.Unlock()

	list, err := loadSchedulesUnsafe()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	idMap := make(map[int]bool)
	for _, id := range req.IDs {
		idMap[id] = true
	}

	var newList []TSchedule
	for _, s := range list {
		if !idMap[s.ID] {
			newList = append(newList, s)
		}
	}

	if err := saveSchedulesUnsafe(newList); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// POST /api/schedules/patch
func patchScheduleHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req patchScheduleReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad body"})
		return
	}

	if !checkAuthOrError(w, r, req.Request) {
		return
	}

	if req.Schedule.ID == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "schedule.id is required"})
		return
	}

	schedulesFileMutex.Lock()
	defer schedulesFileMutex.Unlock()

	list, err := loadSchedulesUnsafe()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	found := false
	for i := range list {
		if list[i].ID == req.Schedule.ID {
			found = true
			s := &list[i]

			if req.Schedule.Connect != nil {
				var tempConn TConnect
				if err := json.Unmarshal([]byte(*req.Schedule.Connect), &tempConn); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]string{"error": "connect must be a valid JSON string"})
					return
				}

				// АВТОПОДСТАНОВКА ТОКЕНА
				if tempConn.Token == "" && tempConn.BackAPI == globalConnect.BackAPI && globalConnect.Token != "" {
					tempConn.Token = globalConnect.Token
				}

				// Проверка: должен быть либо токен, либо пара логин/пароль
				if tempConn.Token == "" && (tempConn.User == "" || tempConn.Password == "") {
					writeJSON(w, http.StatusBadRequest, map[string]string{"error": "connect must contain either a token or user and password"})
					return
				}

				// УСТАНАВЛИВАЕМ ВРЕМЯ ОБНОВЛЕНИЯ
				tempConn.UpdateTime = time.Now().Format(time.RFC3339)

				// Сериализуем обратно в строку для шифрования
				updatedConnBytes, _ := json.Marshal(tempConn)
				connStr := string(updatedConnBytes)

				enc, err := encrypt(connStr, secretKey)
				if err == nil {
					s.Connect = enc
				}
			}

			if req.Schedule.Path != nil {
				s.Path = *req.Schedule.Path
			}
			if req.Schedule.File != nil {
				s.File = *req.Schedule.File
			}
			if req.Schedule.ProfileID != nil {
				s.ProfileID = *req.Schedule.ProfileID
			}
			if req.Schedule.Autoload != nil {
				s.Autoload = *req.Schedule.Autoload
			}
			if req.Schedule.Autoremove != nil {
				s.Autoremove = *req.Schedule.Autoremove
			}
			if req.Schedule.Plan != nil {
				s.Plan = *req.Schedule.Plan
			}
			break
		}
	}

	if !found {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "schedule not found"})
		return
	}

	if err := saveSchedulesUnsafe(list); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	var updated TSchedule
	for _, s := range list {
		if s.ID == req.Schedule.ID {
			updated = s
			break
		}
	}
	writeJSON(w, http.StatusOK, formatForClient(updated))
}
