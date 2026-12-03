//go:build windows

package main

import (
	"log"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32 = windows.NewLazySystemDLL("user32.dll")
	//procFindWindow               = user32.NewProc("FindWindowW")
	procShowWindow = user32.NewProc("ShowWindow")
	//procSetForeground            = user32.NewProc("SetForegroundWindow")
	//procBringWindowToTop         = user32.NewProc("BringWindowToTop")
	//procKeybdEvent               = user32.NewProc("keybd_event")
	procEnumWindows              = user32.NewProc("EnumWindows")
	procGetWindowThreadProcessId = user32.NewProc("GetWindowThreadProcessId")
	procSetForegroundWindow      = user32.NewProc("SetForegroundWindow")
	procGetWindowTextW           = user32.NewProc("GetWindowTextW")
	procIsWindowVisible          = user32.NewProc("IsWindowVisible")
)

// bringToFront ищет окно по подстроке в заголовке и выводит его на передний план.
// Делает несколько попыток, так как окно (например, zenity) может создаваться
// не мгновенно после вызова.
func bringToFront(titleSubstring string) {
	targetTitle := strings.ToLower(titleSubstring)

	// Пробуем 15 раз с интервалом 200 мс = до 3 секунд
	for attempt := 1; attempt <= 15; attempt++ {
		time.Sleep(200 * time.Millisecond)

		found := false
		cb := syscall.NewCallback(func(hwnd syscall.Handle, lparam uintptr) uintptr {
			// Пропускаем невидимые окна
			visible, _, _ := procIsWindowVisible.Call(uintptr(hwnd))
			if visible == 0 {
				return 1
			}

			buf := make([]uint16, 512)
			procGetWindowTextW.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
			windowTitle := strings.ToLower(syscall.UTF16ToString(buf))

			if strings.Contains(windowTitle, targetTitle) {
				procShowWindow.Call(uintptr(hwnd), 9) // SW_RESTORE
				procSetForegroundWindow.Call(uintptr(hwnd))
				found = true
				return 0 // останавливаем перебор
			}
			return 1
		})

		procEnumWindows.Call(cb, 0)

		if found {
			log.Printf("window: activated %q (attempt %d)", titleSubstring, attempt)
			return
		}
	}

	log.Printf("window: failed to find window with title containing %q after 15 attempts", titleSubstring)
}

// bringBrowserToFrontWindows находит окно по PID и выводит его на передний план.
func bringBrowserToFront(pid int) {
	// Колбэк для EnumWindows
	cb := syscall.NewCallback(func(hwnd syscall.Handle, lparam uintptr) uintptr {
		var windowPID uint32
		procGetWindowThreadProcessId.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&windowPID)))

		if int(windowPID) == pid {
			// Нашли окно, принадлежащее нашему процессу
			// SW_RESTORE = 9 (восстанавливает окно, если оно свернуто)
			procShowWindow.Call(uintptr(hwnd), 9)
			procSetForegroundWindow.Call(uintptr(hwnd))
			log.Printf("foreground: activated window for pid %d", pid)
			return 0 // Останавливаем перебор
		}
		return 1 // Продолжаем перебор
	})

	procEnumWindows.Call(cb, 0)
}
