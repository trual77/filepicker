@echo off
setlocal
cd /d "%~dp0"

rem Генерируем versioninfo.go внутри src/
cd src
copy /Y resource\versioninfo.json versioninfo.json >nul
go generate
del /Q versioninfo.json >nul
cd ..

rem Сборка пакета из src/ в корень
set CGO_ENABLED=0
set GOOS=windows
set GOARCH=amd64
go build -ldflags "-H=windowsgui" -o filepicker.exe ./src

endlocal
