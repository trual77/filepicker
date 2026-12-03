package main

import (
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// GET /api/schedules/logs?id=123&limit=10
// Возвращает список загрузок в обратном хронологическом порядке
func getScheduleLogsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	idStr := r.URL.Query().Get("id")
	limitStr := r.URL.Query().Get("limit")

	id, err := strconv.Atoi(idStr)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid id"})
		return
	}

	limit := 0
	if limitStr != "" {
		limit, _ = strconv.Atoi(limitStr)
	}

	// 1. Ищем все файлы .idx для этого id
	pattern := filepath.Join(pathData, fmt.Sprintf("sch_%d_*.idx", id))
	files, err := filepath.Glob(pattern)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to glob files"})
		return
	}

	// 2. Сортируем файлы в обратном порядке (по имени, т.е. по дате yymmdd)
	sort.Slice(files, func(i, j int) bool {
		return files[i] > files[j]
	})

	type LogEntry struct {
		DateTime string `json:"date_time"`
		LastLog  string `json:"last_log"`
	}
	var result []LogEntry

	// 3. Читаем файлы, пока не наберем limit
	for _, idxFile := range files {
		// Проверяем, что имя файла корректное (хотя glob гарантирует это)
		base := filepath.Base(idxFile)
		parts := strings.Split(base, "_")
		if len(parts) < 3 {
			continue
		}

		// dateStr больше не нужен, так как мы берем время из Timestamp
		// dateStr := strings.TrimSuffix(parts[2], ".idx")

		// Соответствующий .log файл
		logFile := strings.TrimSuffix(idxFile, ".idx") + ".log"

		records, err := readIdxFile(idxFile)
		if err != nil {
			log.Printf("api: failed to read idx file %s: %v", idxFile, err)
			continue
		}

		// Читаем записи из файла в обратном порядке (с конца к началу)
		for i := len(records) - 1; i >= 0; i-- {
			rec := records[i]

			// Формируем время в ISO8601
			t := time.Unix(rec.Timestamp, 0)
			dateTime := t.Format(time.RFC3339)

			// Извлекаем последнюю строку из .log
			lastLine := extractLastLine(logFile, rec.StartPos, rec.EndPos)

			result = append(result, LogEntry{
				DateTime: dateTime,
				LastLog:  lastLine,
			})

			if limit > 0 && len(result) >= limit {
				break
			}
		}

		if limit > 0 && len(result) >= limit {
			break
		}
	}

	writeJSON(w, http.StatusOK, result)
}

// GET /api/schedules/log?id=123&date=231102&time=1699000000
// Возвращает полный текст лога для конкретной загрузки
func getScheduleLogHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	id, _ := strconv.Atoi(r.URL.Query().Get("id"))
	dateStr := r.URL.Query().Get("date")
	timeStr := r.URL.Query().Get("time")

	if id == 0 || dateStr == "" || timeStr == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "id, date and time are required"})
		return
	}

	timestamp, _ := strconv.ParseInt(timeStr, 10, 64)

	idxPath := filepath.Join(pathData, fmt.Sprintf("sch_%d_%s.idx", id, dateStr))
	logPath := filepath.Join(pathData, fmt.Sprintf("sch_%d_%s.log", id, dateStr))

	records, err := readIdxFile(idxPath)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to read idx"})
		return
	}

	var targetRec *IdxRecord
	for _, rec := range records {
		if rec.Timestamp == timestamp {
			targetRec = &rec
			break
		}
	}

	if targetRec == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "log entry not found"})
		return
	}

	lines := readLogBlock(logPath, targetRec.StartPos, targetRec.EndPos)
	writeJSON(w, http.StatusOK, lines)
}

// --- Вспомогательные функции ---

func readIdxFile(path string) ([]IdxRecord, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var records []IdxRecord
	for {
		var rec IdxRecord
		err := binary.Read(f, binary.LittleEndian, &rec)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		records = append(records, rec)
	}
	return records, nil
}

// extractLastLine читает блок и достает последнюю непустую строку
func extractLastLine(logFile string, startPos, endPos uint64) string {
	lines := readLogBlock(logFile, startPos, endPos)
	if len(lines) == 0 {
		return ""
	}
	return lines[len(lines)-1]
}

// readLogBlock читает байты с startPos до endPos и разбивает на строки
func readLogBlock(logPath string, startPos, endPos uint64) []string {
	f, err := os.Open(logPath)
	if err != nil {
		return nil
	}
	defer f.Close()

	if endPos <= startPos {
		return nil
	}

	size := endPos - startPos
	buf := make([]byte, size)
	_, err = f.ReadAt(buf, int64(startPos))
	if err != nil && err != io.EOF {
		return nil
	}

	raw := string(buf)
	rawLines := strings.Split(raw, "\n")

	var lines []string
	for _, l := range rawLines {
		trimmed := strings.TrimSpace(l)
		if trimmed != "" {
			lines = append(lines, trimmed)
		}
	}
	return lines
}
