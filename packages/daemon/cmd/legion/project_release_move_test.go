package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestProjectReleaseMoveJobContract(t *testing.T) {
	// Not parallel: it sets LEGION_DAEMON_URL for the command in this process.
	const route = "/legion/v1/operator/project/release"
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != route || r.Header.Get("Authorization") != "Bearer fixture-operator" {
			t.Errorf("unexpected release request: %s %s", r.Method, r.URL.Path)
			http.Error(w, "wrong request", http.StatusBadRequest)
			return
		}
		var request struct {
			DryRun bool `json:"dryRun"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || !request.DryRun {
			t.Errorf("expected a dry-run request: %+v, %v", request, err)
			http.Error(w, "not a dry run", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"dryRun":true,"result":{"sandboxes":[],"claims":[]}}`)
	}))
	t.Cleanup(server.Close)
	t.Setenv("LEGION_DAEMON_URL", server.URL)
	token := filepath.Join(t.TempDir(), "operator")
	if err := os.WriteFile(token, []byte("fixture-operator\n"), 0600); err != nil {
		t.Fatal(err)
	}
	invoke := func(args ...string) (int, string, string) {
		var out, stderr bytes.Buffer
		code := run(t.Context(), append([]string{"legion", "project", "release"}, args...), &out, &stderr)
		return code, out.String(), stderr.String()
	}
	t.Run("help", func(t *testing.T) {
		code, out, stderr := invoke("--help")
		if code != 0 {
			t.Fatalf("help: exit %d; stdout=%q stderr=%q", code, out, stderr)
		}
		for _, flag := range []string{"--bound", "--wait", "--dry-run", "--json", "--operator-token-file"} {
			if !strings.Contains(out, flag) {
				t.Errorf("release help omits %s", flag)
			}
		}
	})
	t.Run("missing token", func(t *testing.T) {
		code, _, stderr := invoke("--dry-run", "--json")
		if code != 2 || !strings.Contains(stderr, "--operator-token-file") || calls.Load() != 0 {
			t.Fatalf("missing operator token: exit %d, %d requests, stderr=%q", code, calls.Load(), stderr)
		}
	})
	t.Run("dry-run JSON", func(t *testing.T) {
		code, out, stderr := invoke("--dry-run", "--json", "--operator-token-file", token)
		var result struct {
			DryRun bool `json:"dryRun"`
		}
		if err := json.Unmarshal([]byte(out), &result); code != 0 || err != nil || !result.DryRun || calls.Load() != 1 {
			t.Fatalf("expected one dry-run JSON object and one request: exit %d, %d requests, stdout=%q stderr=%q", code, calls.Load(), out, stderr)
		}
	})
}
