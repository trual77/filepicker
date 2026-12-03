package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ncruces/zenity"
)

// ---------- Вспомогательные функции ----------

func findInPath(name string) string {
	path, err := exec.LookPath(name)
	if err != nil {
		return ""
	}
	return path
}

func execCommand(name string, args ...string) *exec.Cmd {
	return exec.Command(name, args...)
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// ---------- Модель задачи отправки ----------

type Task struct {
	mu               sync.Mutex
	cond             *sync.Cond
	ID               string
	Progress         int // 0..100
	LastSentProgress int
	Done             bool
	Deleted          bool
	StartTime        time.Time
	EndTime          time.Time
	Result           UploadResult
}

type UploadResult struct {
	Success bool   `json:"success"`
	Path    string `json:"path,omitempty"`
	Name    string `json:"name,omitempty"`
	Error   string `json:"error,omitempty"`
	Message string `json:"message,omitempty"`
}

var (
	tasks   = map[string]*Task{}
	tasksMu sync.RWMutex
)

func newTaskID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func addTask(t *Task) {
	tasksMu.Lock()
	tasks[t.ID] = t
	tasksMu.Unlock()
	log.Printf("[TASK %s] created (started at %s)", t.ID, t.StartTime.Format(time.RFC3339))
}

func getTask(id string) *Task {
	tasksMu.RLock()
	defer tasksMu.RUnlock()
	return tasks[id]
}

func deleteTask(id, reason string) {
	tasksMu.Lock()
	t, ok := tasks[id]
	if ok {
		delete(tasks, id)
	}
	tasksMu.Unlock()
	if !ok {
		return
	}
	t.mu.Lock()
	t.Deleted = true
	if t.cond != nil {
		t.cond.Broadcast()
	}
	t.mu.Unlock()
	log.Printf("[TASK %s] deleted (%s)", id, reason)
}

func scheduleDelete(t *Task, d time.Duration, reason string) {
	id := t.ID
	time.AfterFunc(d, func() { deleteTask(id, reason) })
}

func setProgress(t *Task, p int) {
	t.mu.Lock()
	if p > t.Progress {
		t.Progress = p
	}
	t.cond.Broadcast()
	t.mu.Unlock()
}

// ---------- Авторизация бэкенда ----------

// checkBackendAuth делает GET на указанный URL с заголовками клиента.
func checkBackendAuth(rawurl, authHeader, tenant, lang string) *http.Response {
	httpReq, err := http.NewRequest(http.MethodGet, rawurl, nil)
	if err != nil {
		log.Printf("auth check: invalid request URL %q: %v", rawurl, err)
		return nil
	}
	httpReq.Header.Set("Accept", "application/json")
	if authHeader != "" {
		httpReq.Header.Set("Authorization", authHeader)
	}
	if tenant != "" {
		httpReq.Header.Set("tenant", tenant)
	}
	if lang != "" {
		httpReq.Header.Set("lang", lang)
	}

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(httpReq)
	if err != nil {
		log.Printf("auth check: backend request failed: %v", err)
		return nil
	}
	return resp
}

// ---------- Выбор файла ----------

type selectFileReq struct {
	Request string `json:"request"`
}

func selectFileHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req selectFileReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad body"})
		return
	}
	if req.Request == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "request is required"})
		return
	}

	authHeader := r.Header.Get("Authorization")
	tenant := r.Header.Get("tenant")
	lang := r.Header.Get("lang")

	// Проверка на бэкенде
	resp := checkBackendAuth(req.Request, authHeader, tenant, lang)
	if resp == nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "backend request failed"})
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		ct := resp.Header.Get("Content-Type")
		if ct == "" {
			ct = "application/json; charset=utf-8"
		}
		w.Header().Set("Content-Type", ct)
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(body)
		return
	}

	go bringToFront("Выберите файл для загрузки")

	// Открываем диалог выбора файла
	path, err := zenity.SelectFile(
		zenity.Title("Выберите файл для загрузки"),
		zenity.FileFilters{{
			Name: "Таблицы, архивы и JSON",
			Patterns: []string{
				"*.csv", "*.et", "*.ett", "*.fods", "*.ods", "*.ots",
				"*.xls", "*.xlsx", "*.xla", "*.xlam", "*.xlsb", "*.xlsm",
				"*.xlt", "*.xltm", "*.xltx", "*.xml", "*.zip", "*.json",
			},
			CaseFold: true,
		}},
	)
	switch err {
	case nil:
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"success": true, "canceled": false,
			"path": path, "filename": filepath.Base(path),
		})
	case zenity.ErrCanceled:
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"success": false, "canceled": true,
			"error": "Выбор файла отменён пользователем",
		})
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]interface{}{
			"success": false, "canceled": false, "error": err.Error(),
		})
	}
}

// ---------- Выбор папки ----------

type selectFolderReq struct {
	Request string `json:"request"`
}

func selectFolderHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req selectFolderReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad body"})
		return
	}
	if req.Request == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "request is required"})
		return
	}

	authHeader := r.Header.Get("Authorization")
	tenant := r.Header.Get("tenant")
	lang := r.Header.Get("lang")

	resp := checkBackendAuth(req.Request, authHeader, tenant, lang)
	if resp == nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "backend request failed"})
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		ct := resp.Header.Get("Content-Type")
		if ct == "" {
			ct = "application/json; charset=utf-8"
		}
		w.Header().Set("Content-Type", ct)
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(body)
		return
	}

	go bringToFront("Выберите папку для загрузки")

	path, err := zenity.SelectFile(
		zenity.Title("Выберите папку для загрузки"),
		zenity.Directory(),
	)

	switch err {
	case nil:
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"success": true, "canceled": false,
			"path": path, "foldername": filepath.Base(path),
		})
	case zenity.ErrCanceled:
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"success": false, "canceled": true,
			"error": "Выбор папки отменён пользователем",
		})
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]interface{}{
			"success": false, "canceled": false, "error": err.Error(),
		})
	}
}

// ---------- Отправка файла ----------

type sendRequest struct {
	Filepath string `json:"filepath"`
	Request  string `json:"request"` // полный URL бэкенда
}

func sendHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req sendRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad body"})
		return
	}
	if req.Filepath == "" || req.Request == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "filepath and request are required"})
		return
	}

	authHeader := r.Header.Get("Authorization")
	tenant := r.Header.Get("tenant")
	lang := r.Header.Get("lang")

	task := &Task{
		ID:        newTaskID(),
		StartTime: time.Now(),
	}
	task.cond = sync.NewCond(&task.mu)
	addTask(task)

	go func() {
		// Вызываем функцию потоковой отправки
		res, err := uploadFileChunked(req.Filepath, req.Request, authHeader, tenant, lang, "", func(p int) {
			setProgress(task, p)
		})

		task.mu.Lock()
		task.Progress = 100
		task.Done = true
		task.EndTime = time.Now()
		if err != nil {
			task.Result = UploadResult{Success: false, Error: err.Error()}
		} else {
			task.Result = res
		}
		task.cond.Broadcast()
		task.mu.Unlock()

		log.Printf("[TASK %s] finished: success=%v elapsed=%s",
			task.ID, task.Result.Success, task.EndTime.Sub(task.StartTime))

		scheduleDelete(task, 5*time.Minute, "completed (5m after finish)")
	}()

	writeJSON(w, http.StatusOK, map[string]string{"task_id": task.ID})
}

// ---------- Прогресс и результат ----------

func progressHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	id := r.URL.Query().Get("task_id")
	if id == "" {
		http.Error(w, "task_id is required", http.StatusBadRequest)
		return
	}
	t := getTask(id)
	if t == nil {
		http.Error(w, "task not found", http.StatusNotFound)
		return
	}
	if err := r.Context().Err(); err != nil {
		return
	}

	stopWatch := make(chan struct{})
	defer close(stopWatch)
	go func() {
		select {
		case <-r.Context().Done():
			t.mu.Lock()
			t.cond.Broadcast()
			t.mu.Unlock()
		case <-stopWatch:
		}
	}()

	t.mu.Lock()
	for !t.Deleted &&
		t.Progress < 100 &&
		(t.Progress-t.LastSentProgress) <= 1 &&
		r.Context().Err() == nil {
		t.cond.Wait()
	}
	if err := r.Context().Err(); err != nil {
		t.mu.Unlock()
		return
	}
	progress := t.Progress
	if progress > t.LastSentProgress {
		t.LastSentProgress = progress
	}
	done := t.Done
	result := t.Result
	t.mu.Unlock()

	resp := map[string]interface{}{
		"task_id":  id,
		"progress": progress,
		"done":     done,
	}
	if progress >= 100 {
		resp["success"] = result.Success
		if result.Error != "" {
			resp["error"] = result.Error
		}
		if result.Message != "" {
			resp["message"] = result.Message
		}
		if result.Path != "" {
			resp["path"] = result.Path
		}
		if result.Name != "" {
			resp["name"] = result.Name
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func resultHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	id := r.URL.Query().Get("task_id")
	if id == "" {
		http.Error(w, "task_id is required", http.StatusBadRequest)
		return
	}
	t := getTask(id)
	if t == nil {
		http.Error(w, "task not found", http.StatusNotFound)
		return
	}

	t.mu.Lock()
	elapsed := time.Since(t.StartTime)
	if !t.EndTime.IsZero() {
		elapsed = t.EndTime.Sub(t.StartTime)
	}
	resp := map[string]interface{}{
		"task_id":    id,
		"done":       t.Done,
		"success":    t.Result.Success,
		"elapsed_ms": elapsed.Milliseconds(),
		"elapsed":    elapsed.String(),
	}
	if t.Result.Error != "" {
		resp["error"] = t.Result.Error
	}
	if t.Result.Message != "" {
		resp["message"] = t.Result.Message
	}
	if t.Result.Path != "" {
		resp["path"] = t.Result.Path
	}
	if t.Result.Name != "" {
		resp["name"] = t.Result.Name
	}
	t.mu.Unlock()

	scheduleDelete(t, time.Minute, "result handler (1m after result)")
	writeJSON(w, http.StatusOK, resp)
}

// ---------- Ядро отправки файла (Resumable.js) ----------

var unsafeRe = regexp.MustCompile(`[^0-9a-zA-Z_-]`)

func makeIdentifier(filename string, size int64) string {
	return fmt.Sprintf("%d-%s", size, unsafeRe.ReplaceAllString(filename, ""))
}

func guessMime(filename string) string {
	switch strings.ToLower(filepath.Ext(filename)) {
	case ".xlsx":
		return "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	case ".xlsb":
		return "application/vnd.ms-excel.sheet.binary.macroEnabled.12"
	case ".csv":
		return "text/csv"
	}
	if t := mime.TypeByExtension(filepath.Ext(filename)); t != "" {
		return t
	}
	return "application/octet-stream"
}

// uploadFileChunked отправляет файл чанками по 4 МБ и возвращает результат.
// customName позволяет задать имя файла на сервере (например, с префиксом).
func uploadFileChunked(
	filePath string,
	targetURL string,
	authHeader, tenant, lang string,
	customName string,
	onProgress func(int),
) (UploadResult, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return UploadResult{}, fmt.Errorf("open file: %w", err)
	}
	defer f.Close()

	stat, err := f.Stat()
	if err != nil {
		return UploadResult{}, fmt.Errorf("stat file: %w", err)
	}
	totalSize := stat.Size()
	totalChunks := int((totalSize + chunkSize - 1) / chunkSize)
	if totalChunks == 0 {
		totalChunks = 1
	}

	filename := customName
	if filename == "" {
		filename = filepath.Base(filePath)
	}

	identifier := makeIdentifier(filename, totalSize)
	mimeType := guessMime(filename)

	client := &http.Client{Timeout: 30 * time.Second}
	result := UploadResult{Success: false}

	// Максимальное количество попыток при обрыве связи или ошибке сервера
	const maxRetries = 30

	for chunkNumber := 1; chunkNumber <= totalChunks; chunkNumber++ {
		offset := int64(chunkNumber-1) * chunkSize
		currentSize := int64(chunkSize)
		if offset+currentSize > totalSize {
			currentSize = totalSize - offset
		}

		chunkData := make([]byte, currentSize)
		if _, err := f.ReadAt(chunkData, offset); err != nil && err != io.EOF {
			return result, fmt.Errorf("read chunk %d: %w", chunkNumber, err)
		}

		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		fields := []struct{ k, v string }{
			{"resumableChunkNumber", fmt.Sprintf("%d", chunkNumber)},
			{"resumableChunkSize", fmt.Sprintf("%d", chunkSize)},
			{"resumableCurrentChunkSize", fmt.Sprintf("%d", currentSize)},
			{"resumableTotalSize", fmt.Sprintf("%d", totalSize)},
			{"resumableType", mimeType},
			{"resumableIdentifier", identifier},
			{"resumableFilename", filename},
			{"resumableRelativePath", filename},
			{"resumableTotalChunks", fmt.Sprintf("%d", totalChunks)},
		}
		for _, fld := range fields {
			if err := mw.WriteField(fld.k, fld.v); err != nil {
				return result, fmt.Errorf("write field %s: %w", fld.k, err)
			}
		}
		fw, err := mw.CreateFormFile("file", filename)
		if err != nil {
			return result, fmt.Errorf("create form file: %w", err)
		}
		if _, err := fw.Write(chunkData); err != nil {
			return result, fmt.Errorf("write chunk body: %w", err)
		}
		_ = mw.Close()

		// --- БЛОК RETRIES ---
		var finalResp *http.Response

		for attempt := 1; attempt <= maxRetries; attempt++ {
			// Создаем новый запрос с "чистым" буфером при каждой попытке
			httpReq, reqErr := http.NewRequest(http.MethodPost, targetURL, bytes.NewReader(buf.Bytes()))
			if reqErr != nil {
				return result, fmt.Errorf("new request: %w", reqErr)
			}
			httpReq.Header.Set("Content-Type", mw.FormDataContentType())
			httpReq.Header.Set("Accept", "application/json")
			if authHeader != "" {
				httpReq.Header.Set("Authorization", authHeader)
			}
			if tenant != "" {
				httpReq.Header.Set("tenant", tenant)
			}
			if lang != "" {
				httpReq.Header.Set("lang", lang)
			}

			resp, doErr := client.Do(httpReq)

			// Обработка сетевой ошибки
			if doErr != nil {
				if attempt == maxRetries {
					return result, fmt.Errorf("chunk %d failed after %d attempts (network): %w", chunkNumber, maxRetries, doErr)
				}
				backoff := time.Duration(1<<uint(attempt)) * time.Second
				if backoff > 30*time.Second {
					backoff = 30 * time.Second
				}
				log.Printf("uploadFileChunked: [%s] chunk %d network error (attempt %d/%d): %v. Retrying in %v...", filename, chunkNumber, attempt, maxRetries, doErr, backoff)
				time.Sleep(backoff)
				continue
			}

			// Обработка 5xx ошибок сервера (обычно это временные проблемы)
			if resp.StatusCode >= 500 {
				resp.Body.Close()
				if attempt == maxRetries {
					return result, fmt.Errorf("chunk %d failed after %d attempts (server error %d)", chunkNumber, maxRetries, resp.StatusCode)
				}
				backoff := time.Duration(1<<uint(attempt)) * time.Second
				if backoff > 30*time.Second {
					backoff = 30 * time.Second
				}
				log.Printf("uploadFileChunked: [%s] chunk %d server error %d (attempt %d/%d). Retrying in %v...", filename, chunkNumber, resp.StatusCode, attempt, maxRetries, backoff)
				time.Sleep(backoff)
				continue
			}

			// Если мы дошли сюда, значит ошибки нет (2xx, 4xx).
			// 4xx (например, 401 или 400) мы не ретраим, т.к. это логическая ошибка.
			finalResp = resp
			break
		}
		// --- КОНЕЦ БЛОКА RETRIES ---

		if finalResp == nil {
			return result, fmt.Errorf("chunk %d: empty response after retries", chunkNumber)
		}

		respBody, _ := io.ReadAll(finalResp.Body)
		finalResp.Body.Close()

		if finalResp.StatusCode < 200 || finalResp.StatusCode >= 300 {
			return result, fmt.Errorf("chunk %d: HTTP %d: %s",
				chunkNumber, finalResp.StatusCode, strings.TrimSpace(string(respBody)))
		}

		if onProgress != nil {
			p := int(float64(chunkNumber) / float64(totalChunks) * 100)
			if p > 100 {
				p = 100
			}
			onProgress(p)
		}

		// Парсим ответ на последнем чанке
		if chunkNumber == totalChunks {
			var backendResp map[string]interface{}
			if err := json.Unmarshal(respBody, &backendResp); err == nil {
				if v, ok := backendResp["upload-file"].(string); ok && v == "deny" {
					result.Success = false
					if m, ok := backendResp["message"].(string); ok {
						result.Message = m
						result.Error = m
					} else {
						result.Error = "backend denied upload"
					}
				} else if p, ok := backendResp["path"].(string); ok {
					result.Success = true
					result.Path = p
					if n, ok := backendResp["name"].(string); ok {
						result.Name = n
					} else {
						result.Name = filename
					}
				} else {
					result.Success = true
				}
			} else {
				result.Success = true
			}
		}
	}

	return result, nil
}
