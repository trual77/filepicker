//go:build console

package main

import (
	"log"
	"os"
	"os/signal"
	"syscall"
)

func runUIMode() {
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, os.Interrupt, syscall.SIGTERM)

	log.Printf("console mode: running. Press Ctrl+C to exit.")
	<-sigChan
	log.Printf("console mode: shutdown signal received")

	shutdown()
}
