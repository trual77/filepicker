@echo off
setlocal
cd /d "%~dp0"

rem √енерируем versioninfo.go внутри src/
cd src
copy /Y resource\versioninfo.json versioninfo.json >nul
go generate
del /Q versioninfo.json >nul
cd ..

rem —борка пакета из src/ в корень
set CGO_ENABLED=0
set GOOS=windows
set GOARCH=amd64
go build -tags console -o filepicker-console.exe ./src

endlocal
