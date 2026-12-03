package main

import (
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/ncruces/zenity"
)

type settingsOpenReq struct {
	BackAPI  string `json:"backAPI"`
	User     string `json:"user"`
	Password string `json:"password"`
	Theme    string `json:"theme"`
}

// POST /api/settings/open
func settingsOpenHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req settingsOpenReq
	_ = json.NewDecoder(r.Body).Decode(&req) // тело может быть пустым

	// Заголовки
	authHeader := r.Header.Get("Authorization")
	tenant := r.Header.Get("tenant")
	lang := r.Header.Get("lang")

	// Извлекаем токен (если есть)
	var token string
	if authHeader != "" {
		lower := strings.ToLower(authHeader)
		if strings.HasPrefix(lower, "bearer ") {
			token = strings.TrimSpace(authHeader[7:])
		}
	}

	var conn TConnect
	var ok bool

	if req.BackAPI != "" && token != "" {
		// Прямой путь: backAPI и Authorization заданы
		conn, ok = resolveConnectDirect(req.BackAPI, req.User, req.Password, token)
	} else {
		// Фолбэк: backAPI или Authorization отсутствуют
		conn, ok = resolveConnectFallback(req.BackAPI, req.User, req.Password)
	}

	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "failed to obtain valid connection",
		})
		return
	}

	// Сохраняем в data/connect и в память
	globalConnect = conn
	saveConnect(conn)
	log.Printf("settings/open: connection established (backAPI=%s, user=%s)", conn.BackAPI, conn.User)

	// Открываем окно настроек
	if err := openScheduleSettingsWith(conn, req.Theme, tenant, lang); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{"success": true})
}

// resolveConnectDirect обрабатывает путь, когда клиент передал backAPI + токен
func resolveConnectDirect(backAPI, user, password, token string) (TConnect, bool) {
	conn := TConnect{
		BackAPI:    backAPI,
		User:       user,
		Password:   password,
		Token:      token,
		UpdateTime: time.Now().Format(time.RFC3339),
	}

	// Проверяем токен
	if checkBasesize(conn.BackAPI, conn.Token) {
		return conn, true
	}

	// Токен невалиден. Если переданы user/password — пробуем логин
	if user != "" && password != "" {
		newToken, ok := apiLogin(backAPI, user, password)
		if ok {
			conn.Token = newToken
			conn.UpdateTime = time.Now().Format(time.RFC3339)
			return conn, true
		}
	}

	log.Printf("settings/open: token for %s is invalid and no valid credentials to re-login", backAPI)
	return TConnect{}, false
}

// resolveConnectFallback обрабатывает случай, когда backAPI или токен не переданы
func resolveConnectFallback(bodyBackAPI, bodyUser, bodyPassword string) (TConnect, bool) {
	if consoleOutput {
		// Консольный режим: работаем только с data/connect
		loadConnect()
		if globalConnect.BackAPI == "" {
			log.Printf("settings/open: data/connect is missing or unreadable; cannot open settings in console mode")
			return TConnect{}, false
		}

		// Проверяем токен
		if globalConnect.Token != "" && checkBasesize(globalConnect.BackAPI, globalConnect.Token) {
			return globalConnect, true
		}

		// Токен невалиден, пробуем перелогин
		if globalConnect.User != "" && globalConnect.Password != "" {
			newToken, ok := apiLogin(globalConnect.BackAPI, globalConnect.User, globalConnect.Password)
			if ok {
				globalConnect.Token = newToken
				globalConnect.UpdateTime = time.Now().Format(time.RFC3339)
				return globalConnect, true
			}
		}

		log.Printf("settings/open: no valid credentials in data/connect; cannot open settings in console mode")
		return TConnect{}, false
	}

	// Не консольный режим: используем data/connect, при неудаче — диалог
	settingsMu.Lock()
	defer settingsMu.Unlock()

	// Попытка 1: текущий globalConnect с валидным токеном
	if globalConnect.BackAPI != "" && globalConnect.Token != "" && checkBasesize(globalConnect.BackAPI, globalConnect.Token) {
		return globalConnect, true
	}

	// Попытка 2: перелогин с сохранёнными данными
	if globalConnect.BackAPI != "" && globalConnect.User != "" && globalConnect.Password != "" {
		if newToken, ok := apiLogin(globalConnect.BackAPI, globalConnect.User, globalConnect.Password); ok {
			globalConnect.Token = newToken
			globalConnect.UpdateTime = time.Now().Format(time.RFC3339)
			return globalConnect, true
		}
	}

	// Попытка 3: диалог (передаём то, что пришло в теле, как предзаполнение)
	initAPI, initUser, initPass := globalConnect.BackAPI, globalConnect.User, globalConnect.Password
	if bodyBackAPI != "" {
		initAPI = bodyBackAPI
	}
	if bodyUser != "" {
		initUser = bodyUser
	}
	if bodyPassword != "" {
		initPass = bodyPassword
	}

	for {
		api, user, pass, submitted := showLoginDialog(initAPI, initUser, initPass)
		if !submitted {
			return TConnect{}, false
		}

		newToken, ok := apiLogin(api, user, pass)
		if ok {
			return TConnect{
				BackAPI:    api,
				User:       user,
				Password:   pass,
				Token:      newToken,
				UpdateTime: time.Now().Format(time.RFC3339),
			}, true
		}
		_ = zenity.Error("Не удалось подключиться. Проверьте введённые данные.", zenity.Title("Ошибка"))
	}
}
