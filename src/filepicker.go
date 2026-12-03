package main

import (
	"crypto/rand"
	"embed"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ncruces/zenity"
)

//go:generate goversioninfo -64 -icon=./resource/icon.ico -manifest=./resource/goversioninfo.exe.manifest -gofile=versioninfo.go

//go:embed resource/favicon.png
var iconPNG []byte

//go:embed resource/icon.ico
var iconICO []byte

//go:embed html
var embeddedHTML embed.FS

const (
	chunkSize   = 4 * 1024 * 1024
	defaultPort = 8080
	envFile     = ".env"
	logFile     = "logs.log"
	portEnvKey  = "PORT_FILEPICKER"
)

var (
	currentPort = defaultPort

	settingsMu sync.Mutex

	httpMu     sync.Mutex
	httpServer *http.Server

	pathData  string
	pathHTML  string
	secretKey []byte
)

// iconBytes возвращает байты иконки для systray в зависимости от ОС.
func iconBytes() []byte {
	if runtime.GOOS == "windows" {
		return iconICO
	}
	return iconPNG
}

// getExeDir возвращает каталог, в котором лежит исполняемый файл.
// Нужно, чтобы приложение не зависело от текущего рабочего каталога.
func getExeDir() string {
	// Если запущено в отладчике или явно указан режим разработки
	if os.Getenv("DEBUG_MODE") == "TRUE" {
		wd, _ := os.Getwd()
		return wd
	}

	exe, err := os.Executable()
	if err != nil {
		wd, _ := os.Getwd()
		return wd
	}
	return filepath.Dir(exe)
}

// resolvePath преобразует относительный путь в абсолютный относительно exe.
func resolvePath(p string) string {
	if p == "" {
		return ""
	}
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(getExeDir(), p)
}

// getSecretKey читает или генерирует SECRET_KEY для шифрования.
func getSecretKey() []byte {
	keyStr := os.Getenv("SECRET_KEY")
	if keyStr != "" {
		b, err := hex.DecodeString(keyStr)
		if err == nil && len(b) == 32 { // AES-256
			return b
		}
		log.Printf("WARNING: invalid SECRET_KEY in .env, generating a new one")
	}

	newKey := make([]byte, 32)
	if _, err := rand.Read(newKey); err != nil {
		log.Fatalf("cannot generate secret key: %v", err)
	}
	hexKey := hex.EncodeToString(newKey)
	_ = updateEnvFile("SECRET_KEY", hexKey)
	log.Printf("SECRET_KEY generated and saved to .env")
	return newKey
}

// ---------- main ----------

// (или без тега — просто уберите импорт systray из этого файла)

func main() {
	loadEnvFileIfExists()
	setupLogger()

	if runtime.GOOS == "linux" {
		_ = os.Setenv("GIO_USE_VFS", "local")
	}

	currentPort = getPort()
	pathData = resolvePath(getEnv("PATH_DATA", "data"))
	pathHTML = resolvePath(getEnv("PATH_HTML", "html"))
	secretKey = getSecretKey()

	_ = os.MkdirAll(pathData, 0755)
	loadConnect()
	applyAutostartFromEnv() // <-- новое

	if wd, err := os.Getwd(); err == nil {
		log.Printf("start: pid=%d cwd=%s", os.Getpid(), wd)
	}
	log.Printf("start: PORT=%d PATH_DATA=%s PATH_HTML=%s console=%v",
		currentPort, pathData, pathHTML, consoleOutput)

	checkZenityAtStartup()
	checkAppIndicatorAtStartup()

	if err := startAPI(currentPort); err != nil {
		log.Printf("startAPI: %v", err)
		_ = zenity.Error("Не удалось запустить сервер: "+err.Error(), zenity.Title("Менеджер загрузок"))
		return
	}

	// 7. Фоновый планировщик (не забыть!)
	StartScheduler()
	log.Printf("scheduler: started")

	// Блокирующий вызов (реализация зависит от тега)
	runUIMode()

	log.Printf("filepicker: exit")
}

// shutdown выполняется при выходе из приложения (трей или Ctrl+C)
func shutdown() {
	log.Printf("shutdown: begin")

	settingsBrowserMutex.Lock()
	if currentSettingsCfg != "" {
		_ = os.Remove(currentSettingsCfg)
		currentSettingsCfg = ""
	}
	settingsBrowserMutex.Unlock()

	BroadcastCloseSettings()
	time.Sleep(500 * time.Millisecond)

	settingsBrowserMutex.Lock()
	if settingsBrowserCmd != nil && settingsBrowserCmd.Process != nil {
		_ = settingsBrowserCmd.Process.Kill()
	}
	settingsBrowserMutex.Unlock()

	_ = stopAPI()
	log.Printf("shutdown: done")
}

// ---------- HTTP-сервер ----------

func startAPI(port int) error {
	httpMu.Lock()
	defer httpMu.Unlock()

	if httpServer != nil {
		return errors.New("HTTP server already running")
	}

	// Запускаем Hub в фоне (один раз, до регистрации маршрутов)
	go GlobalHub.Run()

	addr := fmt.Sprintf("127.0.0.1:%d", port)

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", addr, err)
	}

	mux := http.NewServeMux()

	// --- API маршруты для файлов ---
	mux.HandleFunc("/api/file/select", selectFileHandler)
	mux.HandleFunc("/api/folder/select", selectFolderHandler)
	mux.HandleFunc("/api/file/send", sendHandler)
	mux.HandleFunc("/api/file/progress", progressHandler)
	mux.HandleFunc("/api/file/result", resultHandler)

	// --- API маршруты для расписаний ---
	mux.HandleFunc("/api/schedules", getSchedulesHandler)
	mux.HandleFunc("/api/schedules/remove", removeSchedulesHandler)
	mux.HandleFunc("/api/schedules/patch", patchScheduleHandler)
	mux.HandleFunc("/api/schedules/run", runScheduleHandler)
	mux.HandleFunc("/api/schedules/error", getScheduleErrorHandler)
	mux.HandleFunc("/api/schedules/logs", getScheduleLogsHandler)
	mux.HandleFunc("/api/schedules/log", getScheduleLogHandler)
	mux.HandleFunc("/api/settings/open", settingsOpenHandler)

	// --- API маршруты для очередей и SSE ---
	mux.HandleFunc("/api/events", SSEHandler)
	mux.HandleFunc("/api/queues", getQueuesHandler)

	// --- Иконка для браузера ---
	mux.HandleFunc("/favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/x-icon")
		_, _ = w.Write(iconICO)
	})

	// --- Обработчик для получения конфигурации из памяти ---
	mux.HandleFunc("/config/", func(w http.ResponseWriter, r *http.Request) {
		// URL имеет вид /config/a1b2c3d4.json
		randStr := strings.TrimPrefix(r.URL.Path, "/config/")
		randStr = strings.TrimSuffix(randStr, ".json")

		settingsConfigsMutex.Lock()
		cfg, ok := settingsConfigs[randStr]
		if ok {
			delete(settingsConfigs, randStr) // Удаляем после первого прочтения
		}
		settingsConfigsMutex.Unlock()

		if !ok {
			http.NotFound(w, r)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(cfg))
	})

	// --- Раздача статики (с фолбэком на встроенную) ---
	// Пытаемся найти папку html на диске (режим разработки)
	if _, err := os.Stat(pathHTML); err == nil {
		log.Printf("HTML static serving enabled from disk: %s", pathHTML)
		mux.Handle("/", http.FileServer(http.Dir(pathHTML)))
	} else {
		// Если папки нет, используем встроенную в бинарник
		htmlFS, err := fs.Sub(embeddedHTML, "html")
		if err != nil {
			log.Printf("WARNING: embedded html folder not found: %v", err)
		} else {
			log.Printf("HTML static serving enabled from embedded filesystem")
			mux.Handle("/", http.FileServer(http.FS(htmlFS)))
		}
	}

	srv := &http.Server{
		Addr:    addr,
		Handler: corsMiddleware(mux),
	}
	httpServer = srv

	log.Printf("filepicker (Менеджер загрузок) запущен на %s", addr)

	go func() {
		err := srv.Serve(ln)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("HTTP server error on %s: %v", addr, err)
		}
	}()

	return nil
}

func stopAPI() error {
	httpMu.Lock()
	srv := httpServer
	httpServer = nil
	httpMu.Unlock()

	if srv == nil {
		return nil
	}

	// Принудительно закрываем сервер и все активные соединения (включая SSE)
	err := srv.Close()
	if err != nil {
		log.Printf("HTTP server close error: %v", err)
	} else {
		log.Printf("HTTP server остановлен (addr=%s)", srv.Addr)
	}

	return err
}

func restartAPI(newPort int) error {
	log.Printf("restart: stopping API on port %d", currentPort)
	if err := stopAPI(); err != nil {
		log.Printf("restart: stopAPI warning: %v", err)
	}

	_ = os.Setenv(portEnvKey, strconv.Itoa(newPort))
	currentPort = newPort

	if err := startAPI(newPort); err != nil {
		return fmt.Errorf("start on %d: %w", newPort, err)
	}

	log.Printf("restart: API успешно перезапущен на порту %d", newPort)
	return nil
}

// corsMiddleware добавляет CORS-заголовки во все ответы.
func corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers",
			"Authorization, Tenant, Lang, Content-Type, Accept, X-Requested-With")
		w.Header().Set("Access-Control-Expose-Headers",
			"tenant, lang, authorization")

		if r.Method == http.MethodOptions {
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.WriteHeader(http.StatusNoContent)
			return
		}

		next.ServeHTTP(w, r)
	})
}

// ---------- Окружение ----------

func getEnv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func loadEnvFileIfExists() {
	envPath := filepath.Join(getExeDir(), envFile)
	if _, err := os.Stat(envPath); err != nil {
		return
	}
	data, err := os.ReadFile(envPath)
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.TrimSpace(parts[0])
		value := strings.Trim(strings.TrimSpace(parts[1]), `"'`)
		if _, exists := os.LookupEnv(key); !exists {
			_ = os.Setenv(key, value)
		}
	}
}

func getPort() int {
	s := os.Getenv(portEnvKey)
	if s == "" {
		return defaultPort
	}
	p, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || p < 1 || p > 65535 {
		return defaultPort
	}
	return p
}

func updateEnvFile(key, value string) error {
	envPath := filepath.Join(getExeDir(), envFile)

	var lines []string
	found := false

	if data, err := os.ReadFile(envPath); err == nil {
		for _, raw := range strings.Split(string(data), "\n") {
			trimmed := strings.TrimSpace(raw)
			if strings.HasPrefix(trimmed, key+"=") {
				lines = append(lines, key+"="+value)
				found = true
			} else {
				lines = append(lines, raw)
			}
		}
	}
	if !found {
		if len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) != "" {
			lines = append(lines, "")
		}
		lines = append(lines, key+"="+value)
	}

	content := strings.TrimRight(strings.Join(lines, "\n"), "\n") + "\n"
	return os.WriteFile(envPath, []byte(content), 0644)
}

// ---------- Логгер ----------

func setupLogger() {
	logPath := filepath.Join(getExeDir(), logFile)

	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cannot open "+logPath+":", err)
		os.Exit(1)
	}

	writers := []io.Writer{f}
	if consoleOutput {
		writers = append(writers, os.Stdout)
	}
	log.SetOutput(io.MultiWriter(writers...))
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
}

// ---------- Настройки порта ----------

func showPortSettings() {
	settingsMu.Lock()
	defer settingsMu.Unlock()

	oldPort := currentPort

	for {
		result, err := zenity.Entry(
			"Используемый порт:",
			zenity.Title("Настройка порта"),
			zenity.EntryText(strconv.Itoa(oldPort)),
		)
		if err != nil {
			if errors.Is(err, zenity.ErrCanceled) {
				log.Printf("port settings: canceled by user")
				return
			}
			log.Printf("port settings: entry error: %v", err)
			return
		}

		newPort, perr := strconv.Atoi(strings.TrimSpace(result))
		if perr != nil || newPort < 1 || newPort > 65535 {
			_ = zenity.Error("Порт должен быть числом от 1 до 65535",
				zenity.Title("Ошибка"))
			continue
		}

		if newPort == oldPort {
			log.Printf("port settings: port unchanged (%d)", oldPort)
			return
		}

		if !isPortFree(newPort) {
			_ = zenity.Error(fmt.Sprintf("Порт %d занят", newPort),
				zenity.Title("Ошибка"))
			continue
		}

		if err := updateEnvFile(portEnvKey, strconv.Itoa(newPort)); err != nil {
			_ = zenity.Error("Не удалось сохранить настройки: "+err.Error(),
				zenity.Title("Ошибка"))
			return
		}
		log.Printf("port settings: port changed %d -> %d, saved to %s",
			oldPort, newPort, envFile)

		if err := restartAPI(newPort); err != nil {
			_ = zenity.Error("Не удалось перезапустить сервер: "+err.Error(),
				zenity.Title("Ошибка"))
			return
		}

		_ = zenity.Info("Перезапуск Менеджера загрузок Биплана",
			zenity.Title("Настройка порта"))
		return
	}
}

func isPortFree(port int) bool {
	l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return false
	}
	_ = l.Close()
	return true
}

// ---------- Проверка zenity ----------

func zenityBinary() string {
	for _, name := range []string{"zenity", "qarma"} {
		if _, err := os.Stat("/usr/bin/" + name); err == nil {
			return name
		}
		if _, err := os.Stat("/usr/local/bin/" + name); err == nil {
			return name
		}
	}
	return ""
}

func checkZenityAtStartup() {
	if runtime.GOOS != "linux" {
		return
	}
	if bin := zenityBinary(); bin != "" {
		log.Printf("zenity check: found %q", bin)
		return
	}

	msg := `ВНИМАНИЕ: не найден пакет zenity (или qarma).
Он необходим для работы диалогов выбора файла (/api/file/select) 
и окна настроек в трее.

Установите его командой:

  Debian / Ubuntu / Mint:
      sudo apt install zenity

  Fedora:
      sudo dnf install zenity

  Arch Linux / Manjaro:
      sudo pacman -S zenity

  openSUSE:
      sudo zypper install zenity

После установки перезапустите приложение.
`

	log.Print(msg)
	fmt.Fprintln(os.Stderr, msg)
	showStartupDialog(msg)
}

func showStartupDialog(msg string) {
	type candidate struct {
		bin  string
		args []string
	}

	childEnv := append([]string{}, os.Environ()...)
	childEnv = filterEnvKeys(childEnv, "LANG", "LC_ALL", "LC_CTYPE", "LANGUAGE")
	childEnv = append(childEnv,
		"LANG=C.UTF-8",
		"LC_ALL=C.UTF-8",
		"LC_CTYPE=C.UTF-8",
	)

	candidates := []candidate{
		{"yad", []string{"--text=" + msg, "--title=Менеджер загрузок Биплана", "--button=OK:0", "--width=560", "--wrap"}},
		{"kdialog", []string{"--title", "Менеджер загрузок Биплана", "--msgbox", msg}},
		{"zenity", []string{"--info", "--title=Менеджер загрузок Биплана", "--text=" + msg, "--width=560"}},
		{"xmessage", []string{"-center", "-title", "Менеджер загрузок Биплана", msg}},
	}

	for _, c := range candidates {
		path := findInPath(c.bin)
		if path == "" {
			continue
		}
		cmd := execCommand(path, c.args...)
		cmd.Env = childEnv

		if err := cmd.Run(); err == nil {
			log.Printf("zenity check: fallback dialog shown via %q", c.bin)
			return
		} else {
			log.Printf("zenity check: %q failed: %v", c.bin, err)
		}
	}
	log.Printf("zenity check: no GTK fallback available")
}

func filterEnvKeys(env []string, keys ...string) []string {
	strip := make(map[string]bool, len(keys))
	for _, k := range keys {
		strip[strings.ToUpper(k)] = true
	}
	out := make([]string, 0, len(env))
	for _, kv := range env {
		eq := strings.IndexByte(kv, '=')
		if eq < 0 {
			out = append(out, kv)
			continue
		}
		if strip[strings.ToUpper(kv[:eq])] {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// ---------- Проверка AppIndicator ----------

func checkAppIndicatorAtStartup() {
	if runtime.GOOS != "linux" {
		return
	}
	if libraryExists("libayatana-appindicator3.so.1") {
		log.Printf("appindicator check: found libayatana-appindicator3.so.1")
		return
	}
	if libraryExists("libappindicator3.so.1") {
		log.Printf("appindicator check: found libappindicator3.so.1 (legacy)")
		return
	}
	log.Printf("appindicator check: libayatana-appindicator3.so.1 not found " +
		"(трей может не работать)")
}

func libraryExists(libName string) bool {
	candidates := []string{
		"/usr/lib/x86_64-linux-gnu/" + libName,
		"/usr/lib/aarch64-linux-gnu/" + libName,
		"/usr/lib/" + libName,
		"/usr/lib64/" + libName,
		"/lib/x86_64-linux-gnu/" + libName,
		"/lib64/" + libName,
	}
	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

func applyAutostartFromEnv() {
	val := strings.ToUpper(strings.TrimSpace(os.Getenv("AUTOSTART")))
	if val == "" {
		return
	}

	enabled := isAutostartEnabled()
	switch val {
	case "TRUE":
		if !enabled {
			if err := enableAutostart(); err != nil {
				log.Printf("autostart: failed to enable from .env: %v", err)
			} else {
				log.Printf("autostart: enabled from .env")
			}
		}
	case "FALSE":
		if enabled {
			if err := disableAutostart(); err != nil {
				log.Printf("autostart: failed to disable from .env: %v", err)
			} else {
				log.Printf("autostart: disabled from .env")
			}
		}
	default:
		log.Printf("autostart: invalid AUTOSTART value %q (expected TRUE or FALSE)", val)
	}
}
