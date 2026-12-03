//go:build !console

package main

import (
	"log"

	systray "github.com/getlantern/systray"
	"github.com/ncruces/zenity"
)

func onReady() {
	systray.SetIcon(iconBytes())
	systray.SetTitle("Менеджер загрузок")
	systray.SetTooltip("Менеджер загрузок")

	mPort := systray.AddMenuItem("Настройка порта", "Изменить порт")
	mAutostart := systray.AddMenuItem("Настройка автозапуска", "Включить/выключить автозапуск")
	mSchedules := systray.AddMenuItem("Настройка расписаний", "Открыть настройки")
	systray.AddSeparator()
	mQuit := systray.AddMenuItem("Выйти", "Завершить работу")

	go func() {
		for {
			select {
			case <-mPort.ClickedCh:
				go showPortSettings()
			case <-mAutostart.ClickedCh:
				go showAutostartSettings()
			case <-mSchedules.ClickedCh:
				go handleScheduleSettings()
			case <-mQuit.ClickedCh:
				log.Printf("tray: exit requested")
				systray.Quit()
				return
			}
		}
	}()
}

func onExit() {
	log.Printf("tray: shutting down")
	shutdown()
}

func runUIMode() {
	systray.Run(onReady, onExit)
}

func showAutostartSettings() {
	settingsMu.Lock()
	defer settingsMu.Unlock()

	enabled := isAutostartEnabled()
	var q string
	if enabled {
		q = "Автоматический запуск включён.\nОтключить?"
	} else {
		q = "Автоматический запуск выключен.\nВключить?"
	}

	err := zenity.Question(q,
		zenity.Title("Настройка автозапуска"),
		zenity.OKLabel("Да"), zenity.CancelLabel("Отмена"))
	if err != nil {
		return
	}

	if enabled {
		if err := disableAutostart(); err != nil {
			_ = zenity.Error("Не удалось отключить автозапуск: "+err.Error(), zenity.Title("Ошибка"))
			return
		}
		_ = updateEnvFile("AUTOSTART", "FALSE")
		log.Printf("autostart: disabled (env updated)")
	} else {
		if err := enableAutostart(); err != nil {
			_ = zenity.Error("Не удалось включить автозапуск: "+err.Error(), zenity.Title("Ошибка"))
			return
		}
		_ = updateEnvFile("AUTOSTART", "TRUE")
		log.Printf("autostart: enabled (env updated)")
	}
}
