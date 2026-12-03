package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"
)

// ---------- Модель события ----------

// Event — структура события, отправляемого в браузер
type Event struct {
	Type    string      `json:"type"`    // например, "queue_update"
	Payload interface{} `json:"payload"` // данные (снапшот очередей)
}

// ---------- Hub для управления SSE-подключениями ----------

// Hub управляет подключениями SSE
type Hub struct {
	clients    map[chan []byte]bool
	register   chan chan []byte
	unregister chan chan []byte
	broadcast  chan []byte
	mu         sync.RWMutex
}

// NewHub создает новый экземпляр Hub
func NewHub() *Hub {
	return &Hub{
		clients:    make(map[chan []byte]bool),
		register:   make(chan chan []byte),
		unregister: make(chan chan []byte),
		broadcast:  make(chan []byte, 100), // <--- ДОБАВЛЕН БУФЕР
	}
}

// Run запускает цикл обработки событий Hub'а (вызывается в отдельной горутине)
func (h *Hub) Run() {
	for {
		select {
		case client := <-h.register:
			h.mu.Lock()
			h.clients[client] = true
			h.mu.Unlock()
			log.Printf("sse: client connected (total: %d)", len(h.clients))

		case client := <-h.unregister:
			h.mu.Lock()
			if _, ok := h.clients[client]; ok {
				delete(h.clients, client)
				close(client)
			}
			h.mu.Unlock()
			log.Printf("sse: client disconnected (total: %d)", len(h.clients))

		case msg := <-h.broadcast:
			h.mu.RLock()
			for client := range h.clients {
				select {
				case client <- msg:
				default:
					// Если канал клиента переполнен, отключаем его, чтобы не блокировать сервер
					h.mu.RUnlock()
					h.mu.Lock()
					close(client)
					delete(h.clients, client)
					h.mu.Unlock()
					h.mu.RLock()
				}
			}
			h.mu.RUnlock()
		}
	}
}

// Broadcast отправляет событие всем подключенным клиентам
func (h *Hub) Broadcast(eventType string, payload interface{}) {
	evt := Event{Type: eventType, Payload: payload}
	b, err := json.Marshal(evt)
	if err != nil {
		log.Printf("sse: failed to marshal event: %v", err)
		return
	}

	// Ждем до 500 мс, чтобы не повесить приложение при выходе,
	// но даем время Hub.Run() принять сообщение в нормальном режиме.
	select {
	case h.broadcast <- b:
	case <-time.After(500 * time.Millisecond):
		log.Printf("sse: broadcast timeout (Hub is busy), message dropped")
	}
}

// Глобальный экземпляр Hub
var GlobalHub = NewHub()

// ---------- Отслеживание количества клиентов ----------

var (
	sseClientsMutex sync.Mutex
	sseClientsCount = 0
)

// IsSettingsWindowOpen проверяет, есть ли хотя бы одно живое SSE-соединение
func IsSettingsWindowOpen() bool {
	sseClientsMutex.Lock()
	defer sseClientsMutex.Unlock()
	return sseClientsCount > 0
}

// ---------- Троттлинг и сборка состояния ----------

var (
	broadcastMutex   sync.Mutex
	broadcastPending bool
)

// scheduleBroadcast планирует отправку обновления состояния очередей.
// Троттлинг: отправка происходит не чаще одного раза в 100 мс.
func scheduleBroadcast() {
	broadcastMutex.Lock()
	if broadcastPending {
		broadcastMutex.Unlock()
		return
	}
	broadcastPending = true
	broadcastMutex.Unlock()

	time.AfterFunc(100*time.Millisecond, func() {
		broadcastMutex.Lock()
		broadcastPending = false
		broadcastMutex.Unlock()

		broadcastQueuesNow()
	})
}

// broadcastQueuesNow собирает снапшот состояния очередей из backAPIs и отправляет его через SSE.
func broadcastQueuesNow() {
	// Если нет подключенных клиентов, не тратим ресурсы на сборку JSON
	if !IsSettingsWindowOpen() {
		return
	}

	snapshot := make(map[string][]TaskStatusDTO)

	schedulerMutex.RLock()
	for api, state := range backAPIs {
		state.QueueMutex.Lock()
		var tasks []TaskStatusDTO
		for _, tc := range state.Queue {
			dto := TaskStatusDTO{
				ID:             tc.Schedule.ID,
				ExchangeStatus: tc.Status,
				Error:          tc.Error, // <--- ДОБАВЛЕНО
			}
			// Добавляем информацию о файлах только если идет загрузка
			if tc.Status == "upload" {
				dto.FileSending = tc.FileSending
				dto.FileCurrent = tc.FileCurrent
				dto.FileCount = tc.FileCount
			}
			tasks = append(tasks, dto)
		}
		state.QueueMutex.Unlock()

		// Если очередь пуста, можно не отправлять ключ, чтобы не раздувать JSON
		if len(tasks) > 0 {
			snapshot[api] = tasks
		}
	}
	schedulerMutex.RUnlock()

	// Отправляем событие "queue_update"
	GlobalHub.Broadcast("queue_update", snapshot)
}

// ---------- HTTP Handler для SSE ----------

// SSEHandler обрабатывает подключение браузера по протоколу Server-Sent Events
func SSEHandler(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "Streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("Access-Control-Allow-Origin", "*")

	sseClientsMutex.Lock()
	sseClientsCount++
	count := sseClientsCount
	sseClientsMutex.Unlock()

	log.Printf("sse: handler client connected (total active: %d)", count)

	defer func() {
		sseClientsMutex.Lock()
		sseClientsCount--
		c := sseClientsCount
		sseClientsMutex.Unlock()
		log.Printf("sse: handler client disconnected (total active: %d)", c)
	}()

	clientChan := make(chan []byte, 10)
	GlobalHub.register <- clientChan
	defer func() {
		GlobalHub.unregister <- clientChan
	}()

	// Отправляем актуальное состояние очередей при подключении
	go func() {
		broadcastQueuesNow()
	}()

	for {
		select {
		case <-r.Context().Done():
			return

		case msg, ok := <-clientChan:
			if !ok {
				return
			}
			_, _ = fmt.Fprintf(w, "data: %s\n\n", msg)
			flusher.Flush()

		case <-time.After(15 * time.Second):
			_, _ = fmt.Fprintf(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}

// BroadcastTokenUpdate отправляет новый токен всем подключенным клиентам
func BroadcastTokenUpdate(backAPI, user, token string) {
	GlobalHub.Broadcast("token_updated", map[string]string{
		"backAPI": backAPI,
		"user":    user,
		"token":   token,
	})
}

// GET /api/queues
// Возвращает актуальное состояние всех очередей в том же формате, что и SSE.
func getQueuesHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	snapshot := make(map[string][]TaskStatusDTO)

	schedulerMutex.RLock()
	for api, state := range backAPIs {
		state.QueueMutex.Lock()
		var tasks []TaskStatusDTO
		for _, tc := range state.Queue {
			dto := TaskStatusDTO{
				ID:             tc.Schedule.ID,
				ExchangeStatus: tc.Status,
				Error:          tc.Error,
			}
			if tc.Status == "upload" {
				dto.FileSending = tc.FileSending
				dto.FileCurrent = tc.FileCurrent
				dto.FileCount = tc.FileCount
			}
			tasks = append(tasks, dto)
		}
		state.QueueMutex.Unlock()

		if len(tasks) > 0 {
			snapshot[api] = tasks
		}
	}
	schedulerMutex.RUnlock()

	writeJSON(w, http.StatusOK, snapshot)
}

// BroadcastCloseSettings отправляет команду закрыть окно настроек
func BroadcastCloseSettings() {
	GlobalHub.Broadcast("close_settings", map[string]string{
		"action": "close",
	})
}
