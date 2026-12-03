//go:build !windows

package main

// showLoginDialogWindows — это заглушка для Linux и macOS.
// Настоящая реализация находится в файле login_windows.go и компилируется только под Windows.
// Этот код никогда не вызовется на Linux, так как в showLoginDialog стоит проверка runtime.GOOS.
func showLoginDialogWindows(api, user, pass string) (string, string, string, bool) {
	return "", "", "", false
}
