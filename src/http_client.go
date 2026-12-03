package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"time"
)

// requestGET выполняет GET-запрос с заголовком Authorization
func requestGET(targetURL, authHeader string) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}

	req.Header.Set("Accept", "application/json")
	if authHeader != "" {
		req.Header.Set("Authorization", authHeader)
	}

	client := &http.Client{Timeout: 10 * time.Second}
	return client.Do(req)
}

// requestPOST выполняет POST-запрос с JSON-телом и заголовком Authorization
func requestPOST(targetURL, authHeader string, payload interface{}) (*http.Response, error) {
	var body io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}

	req, err := http.NewRequest(http.MethodPost, targetURL, body)
	if err != nil {
		return nil, err
	}

	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	if authHeader != "" {
		req.Header.Set("Authorization", authHeader)
	}

	client := &http.Client{Timeout: 10 * time.Second}
	return client.Do(req)
}
