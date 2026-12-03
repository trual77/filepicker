//go:build linux

package main

import (
	"log"
	"os/exec"
	"strconv"
	"time"
)

func bringToFront(titleSubstring string) {
	// Даём окну время на отрисовку
	time.Sleep(300 * time.Millisecond)

	for attempt := 1; attempt <= 15; attempt++ {
		// Пробуем wmctrl
		if err := exec.Command("wmctrl", "-a", titleSubstring).Run(); err == nil {
			log.Printf("window: activated %q via wmctrl (attempt %d)", titleSubstring, attempt)
			return
		}

		// Пробуем xdotool
		if err := exec.Command("xdotool", "search", "--name", titleSubstring, "windowactivate").Run(); err == nil {
			log.Printf("window: activated %q via xdotool (attempt %d)", titleSubstring, attempt)
			return
		}

		time.Sleep(200 * time.Millisecond)
	}

	log.Printf("window: failed to find window with title containing %q after 15 attempts", titleSubstring)
}

// bringBrowserToFrontLinux активирует окно с указанным PID.
func bringBrowserToFront(pid int) {
	// Пытаемся использовать xdotool (работает с PID напрямую)
	if path, err := exec.LookPath("xdotool"); err == nil {
		// Ищем окно по PID и активируем его
		// --sync ждет, пока окно появится (на случай, если браузер запускается медленно)
		cmd := exec.Command(path, "search", "--pid", strconv.Itoa(pid), "windowactivate", "--sync")
		if err := cmd.Run(); err == nil {
			log.Printf("foreground: activated window for pid %d via xdotool", pid)
			return
		}
		log.Printf("foreground: xdotool failed for pid %d, trying wmctrl", pid)
	}

	// Фолбэк на wmctrl (ищет по заголовку, поэтому нужен title)
	// Так как мы не передаем title в функцию, этот вариант оставлен как запасной,
	// но для его работы потребуется заголовок окна.
	log.Printf("foreground: could not activate window for pid %d (xdotool not found or failed)", pid)
}
