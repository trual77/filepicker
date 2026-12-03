package main

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// IdxRecord — запись в файле .idx (ровно 24 байта).
type IdxRecord struct {
	Timestamp int64  // Время запуска (Unix timestamp, 8 байт)
	StartPos  uint64 // Начальная позиция в файле .log (8 байт)
	EndPos    uint64 // Конечная позиция в файле .log (8 байт)
}

type ScheduleLogger struct {
	ID      int
	Date    string
	LogFile *os.File
	IdxFile *os.File
	mu      sync.Mutex
}

var (
	loggersMutex sync.Mutex
	loggers      = make(map[int]*ScheduleLogger)
)

// getScheduleLogger возвращает логгер для расписания. Если файл устарел (сменилась дата), создает новый.
func getScheduleLogger(id int) (*ScheduleLogger, error) {
	loggersMutex.Lock()
	defer loggersMutex.Unlock()

	date := time.Now().Format("060102") // yymmdd
	if l, exists := loggers[id]; exists {
		if l.Date == date {
			return l, nil
		}
		l.Close()
		delete(loggers, id)
	}

	logPath := filepath.Join(pathData, fmt.Sprintf("sch_%d_%s.log", id, date))
	idxPath := filepath.Join(pathData, fmt.Sprintf("sch_%d_%s.idx", id, date))

	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		return nil, err
	}

	idxFile, err := os.OpenFile(idxPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		logFile.Close()
		return nil, err
	}

	l := &ScheduleLogger{
		ID:      id,
		Date:    date,
		LogFile: logFile,
		IdxFile: idxFile,
	}
	loggers[id] = l
	return l, nil
}

func (l *ScheduleLogger) Write(msg string) {
	if l == nil || l.LogFile == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	timestamp := time.Now().Format("2006-01-02 15:04:05")
	line := fmt.Sprintf("[%s] %s\n", timestamp, msg)
	_, _ = l.LogFile.WriteString(line)
}

func (l *ScheduleLogger) Close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.LogFile != nil {
		l.LogFile.Close()
	}
	if l.IdxFile != nil {
		l.IdxFile.Close()
	}
}

// GetLogSize возвращает текущий размер файла .log в байтах
func (l *ScheduleLogger) GetLogSize() uint64 {
	if l == nil || l.LogFile == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	fi, err := l.LogFile.Stat()
	if err != nil {
		return 0
	}
	return uint64(fi.Size())
}

// WriteIdx записывает 24-байтовую структуру в .idx
func (l *ScheduleLogger) WriteIdx(startPos uint64) {
	if l == nil || l.IdxFile == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	fi, err := l.LogFile.Stat()
	if err != nil {
		return
	}
	endPos := uint64(fi.Size())

	rec := IdxRecord{
		Timestamp: time.Now().Unix(),
		StartPos:  startPos,
		EndPos:    endPos,
	}

	_ = binary.Write(l.IdxFile, binary.LittleEndian, rec)
}

// WriteRaw записывает строку без добавления временного префикса.
// Используется для логов, приходящих с бэкенда (там уже есть свой timestamp).
func (l *ScheduleLogger) WriteRaw(line string) {
	if l == nil || l.LogFile == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	_, _ = l.LogFile.WriteString(line + "\n")
}
