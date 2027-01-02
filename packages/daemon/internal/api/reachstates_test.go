package api

import (
	"io"
	"log/slog"

	"net/http"
	"net/http/httptest"
)

func refusalServer() *server {
	return &server{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func refusalRequest() *http.Request {
	return httptest.NewRequest(http.MethodPost, "/legion/v1/claims/compact", nil)
}
