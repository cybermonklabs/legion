package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/sjawhar/envoy/internal/bodybudget"
)

const apiBodyLimit = 4 << 20

var apiBodyTooLarge = bodybudget.BodyTooLarge(apiBodyLimit)

func readAPIBody(w http.ResponseWriter, r *http.Request, into any) (status int, message string) {
	if r.ContentLength > apiBodyLimit {
		return http.StatusRequestEntityTooLarge, apiBodyTooLarge
	}
	body := http.MaxBytesReader(nativeWriter(w), r.Body, apiBodyLimit)
	decodeErr := json.NewDecoder(body).Decode(into)
	_, drainErr := io.Copy(io.Discard, body)
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(decodeErr, &tooLarge), errors.As(drainErr, &tooLarge):
		return http.StatusRequestEntityTooLarge, apiBodyTooLarge
	case decodeErr != nil, drainErr != nil:
		return http.StatusBadRequest, "invalid json"
	}
	return 0, ""
}

func decodeAPIBody(w http.ResponseWriter, r *http.Request, into any) bool {
	status, message := readAPIBody(w, r, into)
	if status != 0 {
		writeJSONError(w, status, message)
		return false
	}
	return true
}

// nativeWriter is the server's own writer under every wrapper: http.MaxBytesReader closes the
// connection of a body over the limit through that writer alone.
func nativeWriter(w http.ResponseWriter) http.ResponseWriter {
	for {
		wrapped, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return w
		}
		next := wrapped.Unwrap()
		if next == nil {
			return w
		}
		w = next
	}
}
