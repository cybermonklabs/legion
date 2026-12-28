package main

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFetchWritesCopyAndSource(t *testing.T) {
	const commit = "0ce6afc4de2ad288389b1b8f842c1b1f7dbc036f"
	const data = "{\n  \"pull_requests\": {\"permissions\": [{\"verb\":\"get\", \"requestPath\":\"/repos/{owner}/{repo}/pulls\", \"access\":\"read\", \"server-to-server\":true}]}\n}\n"
	const path = "/github/docs/" + commit + "/src/github-apps/data/fpt-2022-11-28/server-to-server-permissions.json"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != path {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, data)
	}))
	t.Cleanup(server.Close)

	dir := t.TempDir()
	readAt := time.Date(2025, time.January, 2, 23, 0, 0, 0, time.UTC)
	if err := run(t.Context(), []string{"--commit", commit}, server.Client(), server.URL, dir, func() time.Time { return readAt }); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "server-to-server-permissions.json")); err != nil || string(got) != data {
		t.Fatalf("permission copy = %q, %v; want %q", got, err, data)
	}
	source, err := os.ReadFile(filepath.Join(dir, "SOURCE.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{server.URL + path, commit, "2025-01-02", "CC-BY-4.0", "GitHub", fmt.Sprintf("SHA-256: `%x`.", sha256.Sum256([]byte(data)))} {
		if !strings.Contains(string(source), want) {
			t.Errorf("source attribution missing %q: %s", want, source)
		}
	}
}

func TestFetchFailureKeepsCopy(t *testing.T) {
	for _, tt := range []struct {
		name   string
		status int
		body   string
	}{
		{"missing commit", http.StatusNotFound, "not found"},
		{"invalid JSON", http.StatusOK, "not JSON"},
		{"no permission data", http.StatusOK, "{}"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				fmt.Fprint(w, tt.body)
			}))
			t.Cleanup(server.Close)
			dir := t.TempDir()
			files := map[string]string{"server-to-server-permissions.json": "previous copy", "SOURCE.md": "previous source"}
			for name, content := range files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			args := []string{"--commit", "0ce6afc4de2ad288389b1b8f842c1b1f7dbc036f"}
			if err := run(t.Context(), args, server.Client(), server.URL, dir, time.Now); err == nil {
				t.Fatal("fetch unexpectedly succeeded")
			}
			for name, want := range files {
				if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != want {
					t.Errorf("%s = %q, %v; want %q", name, got, err, want)
				}
			}
		})
	}
}
