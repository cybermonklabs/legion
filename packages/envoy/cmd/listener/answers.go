package main

import (
	"encoding/json"
	"net/http"

	"github.com/sjawhar/envoy/listenerwire"
)

func writeJSON(w http.ResponseWriter, status int, value any) {
	if status == http.StatusServiceUnavailable && !refusalCodesChecked(w) {
		requireRefusalCode(value)
	}
	encodeJSON(w, status, value)
}

func encodeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeJSONError(w http.ResponseWriter, status int, message string, expected ...string) {
	writeJSON(w, status, listenerwire.APIError{Error: message, Expected: expected})
}

func writeOutage(w http.ResponseWriter, code, message string) {
	writeJSON(w, http.StatusServiceUnavailable, listenerwire.APIError{Code: code, Error: message})
}
