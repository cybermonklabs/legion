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
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/execfile"
)

// Not parallel: sets the command's Envoy URL, PATH and GitHub CLI.
func TestGhWaitCIWaitsOutAFullListenersRetryAfterAndAsksGitHubNothing(t *testing.T) {
	const head = "1234567890abcdef1234567890abcdef12345678"
	settled := fmt.Sprintf(`{"kind":"checks","repo":"example/repo","number":"42","sha":%q,"check_runs":[{"name":"build","id":20,"conclusion":"success"}]}`, head)
	answers := []struct {
		status int
		code   string
	}{
		{http.StatusTooManyRequests, listenerwire.CodeCheckWaitsCallerFull},
		{http.StatusServiceUnavailable, listenerwire.CodeCheckWaitsFull},
		{http.StatusOK, ""},
	}
	var mu sync.Mutex
	var asked []time.Time
	var deadlines, timeouts []string
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		n := len(asked)
		asked = append(asked, time.Now())
		deadlines = append(deadlines, r.URL.Query().Get("deadline"))
		timeouts = append(timeouts, r.URL.Query().Get("timeout"))
		mu.Unlock()
		if n >= len(answers) {
			t.Errorf("listener request %d, want %d", n+1, len(answers))
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if answers[n].status == http.StatusOK {
			fmt.Fprint(w, settled)
			return
		}
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(answers[n].status)
		_ = json.NewEncoder(w).Encode(listenerwire.APIError{Code: answers[n].code, Error: "the listener holds the most check waits it serves"})
	}))
	t.Cleanup(listener.Close)
	credentials, ghCalled := ghWaitRetryCommands(t)
	t.Setenv("ENVOY_URL", listener.URL)

	var stdout, stderr bytes.Buffer
	code := runGh(t.Context(), []string{"wait-ci", "--repo", "example/repo", "--pr", "42", "--sha", head, "--timeout", "20s"}, &stdout, &stderr)
	if code != 0 || strings.TrimSpace(stdout.String()) != settled || strings.Count(stderr.String(), "asking Envoy again in 1s") != 2 {
		t.Fatalf("exit %d stdout %q stderr %q, want exit 0, the settlement and two lines that ask Envoy again in 1s", code, &stdout, &stderr)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(asked) != len(answers) {
		t.Fatalf("%d listener requests, want %d", len(asked), len(answers))
	}
	for i := 1; i < len(asked); i++ {
		if gap := asked[i].Sub(asked[i-1]); gap < time.Second {
			t.Errorf("request %d came %s after the refusal before it, want at least its Retry-After of 1s", i+1, gap)
		}
		if deadlines[i] != deadlines[0] || timeouts[i] == timeouts[0] {
			t.Errorf("request %d asked deadline %q, timeout %q after the first's %q and %q: want the wait's one deadline and the time left to it", i+1, deadlines[i], timeouts[i], deadlines[0], timeouts[0])
		}
	}
	if minted, err := os.ReadFile(credentials); err != nil || strings.Count(string(minted), "\n") != len(answers) {
		t.Errorf("dispatch envoy-credential ran %q (%v), want once for each of the %d requests", minted, err, len(answers))
	}
	if _, err := os.Stat(ghCalled); !os.IsNotExist(err) {
		t.Errorf("the wait ran the GitHub CLI, or its marker could not be read: %v", err)
	}
}

// Not parallel: sets the command's Envoy URL, PATH and GitHub CLI.
func TestGhWaitCIEndsAtItsDeadlineWhenEnvoysRetryAfterOutlastsIt(t *testing.T) {
	const head = "1234567890abcdef1234567890abcdef12345678"
	var mu sync.Mutex
	requests := 0
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests++
		mu.Unlock()
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusTooManyRequests)
		_ = json.NewEncoder(w).Encode(listenerwire.APIError{Code: listenerwire.CodeCheckWaitsCallerFull, Error: "this token's person already holds the most check waits"})
	}))
	t.Cleanup(listener.Close)
	_, ghCalled := ghWaitRetryCommands(t)
	t.Setenv("ENVOY_URL", listener.URL)

	var stdout, stderr bytes.Buffer
	start := time.Now()
	code := runGh(t.Context(), []string{"wait-ci", "--repo", "example/repo", "--pr", "42", "--sha", head, "--timeout", "1s"}, &stdout, &stderr)
	took := time.Since(start)
	mu.Lock()
	defer mu.Unlock()
	if code != 4 || !strings.Contains(stderr.String(), "timed out") || stdout.Len() != 0 || requests != 1 || took < 900*time.Millisecond || took >= 30*time.Second {
		t.Fatalf("exit %d after %s, stdout %q, stderr %q, %d listener requests; want exit 4 at the 1s deadline after one request", code, took, &stdout, &stderr, requests)
	}
	if _, err := os.Stat(ghCalled); !os.IsNotExist(err) {
		t.Errorf("the wait ran the GitHub CLI, or its marker could not be read: %v", err)
	}
}

// ghWaitRetryCommands puts a dispatch that counts the credentials it mints and a GitHub CLI that
// marks each run first on PATH, and returns the count's file and the mark's.
func ghWaitRetryCommands(t *testing.T) (credentials, ghCalled string) {
	t.Helper()
	dir := t.TempDir()
	credentials = filepath.Join(dir, "credentials")
	ghCalled = filepath.Join(dir, "gh-called")
	dispatch := "#!/bin/sh\necho minted >> \"$WAIT_CI_CREDENTIALS\"\nprintf 'Authorization: Bearer fixture\\n'\n"
	if err := execfile.Write(filepath.Join(dir, "dispatch"), []byte(dispatch), 0700); err != nil {
		t.Fatal(err)
	}
	gh := filepath.Join(dir, "gh")
	if err := execfile.Write(gh, []byte("#!/bin/sh\ntouch -- \"$WAIT_CI_GH_CALLED\"\nexit 99\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WAIT_CI_CREDENTIALS", credentials)
	t.Setenv("WAIT_CI_GH_CALLED", ghCalled)
	t.Setenv("LEGION_GH_PATH", gh)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return credentials, ghCalled
}
