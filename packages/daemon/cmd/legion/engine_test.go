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
	"testing"

	"github.com/sjawhar/envoy/engineevent"
)

func TestEngineEventsCommand(t *testing.T) {
	t.Parallel()
	const valid = `{"event_id":"dispatch-9","event_seq":9,"type":"issue.status_changed","issue_key":"RIG-1","project":"RIG","revision":6,"run_epoch":2,"mode":"a2","mode_epoch":1,"committed_at":"2026-01-01T00:00:00Z","payload":{"old_status":"backlog","new_status":"todo","writer_kind":"person","reason":"direct","request_id":null,"previous_run_epoch":2}}`
	for _, tc := range []struct {
		name string
		wire string
		code int
	}{
		{"valid", valid, 0},
		{"missing epoch after a valid row", valid + "," + strings.Replace(valid, `"run_epoch":2,`, "", 1), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			served := make(chan struct{}, 2)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/api/v2/engine/events" || r.URL.Query().Get("project") != "RIG" || r.URL.Query().Get("after") != "0" || r.Header.Get("Authorization") != "Bearer fixture-daemon" {
					http.Error(w, "wrong event request", http.StatusBadRequest)
					return
				}
				served <- struct{}{}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"events":[%s],"next_after":9}`, tc.wire)
			}))
			defer server.Close()
			file := filepath.Join(t.TempDir(), "dispatch-token")
			if err := os.WriteFile(file, []byte("fixture-daemon\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"legion", "engine", "events", "--project", "RIG", "--after", "0", "--dispatch-url", server.URL, "--dispatch-token-file", file}, &stdout, &stderr)
			if code != tc.code || len(served) != 1 {
				t.Fatalf("exit %d, served %d; want %d and one Dispatch read; stdout %q stderr %q", code, len(served), tc.code, &stdout, &stderr)
			}
			if tc.code != 0 {
				if stdout.Len() != 0 || !strings.Contains(stderr.String(), "run_epoch") {
					t.Fatalf("malformed event printed %q with diagnostic %q", &stdout, &stderr)
				}
				return
			}
			var event engineevent.IssueStatusChangedEngine
			if err := json.Unmarshal(stdout.Bytes(), &event); err != nil {
				t.Fatalf("read output %q: %v", &stdout, err)
			}
			if event.Type != "issue.status_changed" || event.Revision != 6 || event.RunEpoch != 2 || event.Payload.NewStatus != "todo" {
				t.Fatalf("unexpected status event: %+v", event)
			}
		})
	}
}
