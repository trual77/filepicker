//go:build windows

package main

import (
	"log"
	"runtime"

	"github.com/lxn/walk"
	. "github.com/lxn/walk/declarative"
)

func showLoginDialogWindows(api, user, pass string) (string, string, string, bool) {
	// Блокируем поток ОС для работы GUI
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	var dlg *walk.Dialog
	var apiEdit, userEdit, passEdit *walk.LineEdit
	var acceptPB, cancelPB *walk.PushButton

	// Переменные для сохранения результата
	var resAPI, resUser, resPass string

	d := Dialog{
		AssignTo:      &dlg,
		Title:         "Нет подключения к Биплану",
		MinSize:       Size{Width: 450, Height: 280},
		Layout:        VBox{},
		DefaultButton: &acceptPB,
		CancelButton:  &cancelPB,
		Children: []Widget{
			Label{Text: "Введите пожалуйста учетные данные."},
			Composite{
				Layout: Grid{Columns: 2},
				Children: []Widget{
					Label{Text: "Ссылка API Биплана:"},
					LineEdit{
						AssignTo: &apiEdit,
						Text:     api,
					},
					Label{Text: "Имя пользователя Биплана:"},
					LineEdit{
						AssignTo: &userEdit,
						Text:     user,
					},
					Label{Text: "Пароль пользователя:"},
					LineEdit{
						AssignTo:     &passEdit,
						Text:         pass,
						PasswordMode: true,
					},
				},
			},
			Composite{
				Layout: HBox{},
				Children: []Widget{
					PushButton{
						AssignTo: &acceptPB,
						Text:     "Подключить",
						OnClicked: func() {
							// Считываем значения ДО закрытия окна
							resAPI = apiEdit.Text()
							resUser = userEdit.Text()
							resPass = passEdit.Text()
							dlg.Accept()
						},
					},
					PushButton{
						AssignTo:  &cancelPB,
						Text:      "Отмена",
						OnClicked: func() { dlg.Cancel() },
					},
				},
			},
		},
	}

	if err := d.Create(nil); err != nil {
		log.Printf("walk dialog create error: %v", err)
		return "", "", "", false
	}

	if dlg.Run() == walk.DlgCmdOK {
		return resAPI, resUser, resPass, true
	}
	return "", "", "", false
}
