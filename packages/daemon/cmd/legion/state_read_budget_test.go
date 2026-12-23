package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const slowStateAnswer = 6 * time.Second

// TestStateReadsADaemonSlowerThanTheOldBudget holds `legion state` to the one thing its reader
// needs of it: a daemon that is slow to build its state is read, not given up on. The body is
// the fixture the daemon's own golden test writes, so the command parses what the daemon
// serves, and the handler waits slowStateAnswer before it answers, which is less than a live
// INFRA read takes and more than the command allowed when this test was written.
func TestStateReadsADaemonSlowerThanTheOldBudget(t *testing.T) {
	t.Parallel()
	body, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "daemon-api", "state.json"))
	if err != nil {
		t.Fatalf("read the state fixture: %v", err)
	}
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/legion/v1/state" {
			http.NotFound(w, r)
			return
		}
		time.Sleep(slowStateAnswer)
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write(body); err != nil {
			t.Errorf("write the state: %v", err)
		}
	}))
	defer daemon.Close()

	code, printed, stderr := legionIn(t, t.TempDir(), map[string]string{"LEGION_DAEMON_URL": daemon.URL}, "", "state")
	if code != 0 {
		t.Fatalf("legion state = %d, want 0; stderr %s", code, strings.TrimSpace(stderr))
	}
	for _, want := range []string{"admission: ", "waiting line: "} {
		if !strings.Contains(printed, want) {
			t.Errorf("legion state printed %q, want a line holding %q", printed, want)
		}
	}
}
