package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
)

func anthropicStandIn(t *testing.T, answer func(body []byte) (string, int, int)) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		text, input, output := answer(body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write(anthropicSSE(text, input, output))
	}))
	t.Cleanup(server.Close)
	return server
}

func standInModel(server *httptest.Server) agentloop.Model {
	return agentloop.Model{
		Endpoint: agentloop.Endpoint{Kind: agentloop.AnthropicMessages, BaseURL: server.URL,
			Token: func(context.Context) (string, error) { return "stand-in", nil }},
		ID: "claude-stand-in",
	}
}

func writeFile(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
