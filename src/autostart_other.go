//go:build !windows && !linux

package main

import "errors"

func isAutostartEnabled() bool { return false }
func enableAutostart() error   { return errors.New("autostart is not supported on this platform") }
func disableAutostart() error  { return nil }
