package legion

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion/statetoken"
)

// stateReaderDaemon serves the observed golden to a request presenting token as its bearer, and the
// daemon's 403 to every other, as a daemon's stateReader does (daemon API contract entry
// 20261130025255). It counts the requests it was sent.
func stateReaderDaemon(t *testing.T, token string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	body, err := os.ReadFile(daemonAPIFixture("observed-state.json"))
	if err != nil {
		t.Fatalf("read the observed golden: %v", err)
	}
	calls := &atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"Invalid state read credential"}`))
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(server.Close)
	return server, calls
}

// goldenProject is the project the observed golden's daemon serves.
func goldenProject(t *testing.T) string {
	t.Helper()
	body, err := os.ReadFile(daemonAPIFixture("observed-state.json"))
	if err != nil {
		t.Fatalf("read the observed golden: %v", err)
	}
	var state State
	if err := json.Unmarshal(body, &state); err != nil || state.Daemon == nil || state.Daemon.Project == "" {
		t.Fatalf("the observed golden names no project (%v)", err)
	}
	return state.Daemon.Project
}

// A whole read presents the read-only bearer Dispatch holds for the setting's project, the file of
// that project's key in DISPATCH_LEGION_STATE_TOKEN_DIR, read at the read, to the daemon URL
// DISPATCH_LEGION_STATE_TOKEN_URLS binds it to. A directory naming no file for the project, or no
// directory at all, presents nothing, which a daemon that requires a credential refuses: the read
// fails naming the 403. Another project's file is never presented. A token the daemon refuses
// fails the read the same way, and the failure never names the token.
func TestAWholeReadPresentsTheProjectsStateToken(t *testing.T) {
	t.Parallel()
	const token = "state-reader-bearer-for-dispatch-tests"
	project := goldenProject(t)
	server, _ := stateReaderDaemon(t, token)
	setting := Settings{Project: project, StateURL: server.URL}
	bound := map[string]string{project: server.URL}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, project), []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if read := fetchWhole(t.Context(), setting, StateReaders{TokenDir: dir, URLs: bound}, time.Now(), time.Now); read.failure != nil || !read.observed {
		t.Fatalf("a whole read with the project's token = failure %v, observed %v; want a good read", read.failure, read.observed)
	}

	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, "OTHER"), []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tokenDir := range map[string]string{"no directory": "", "no file for the project": other} {
		read := fetchWhole(t.Context(), setting, StateReaders{TokenDir: tokenDir, URLs: bound}, time.Now(), time.Now)
		if !errors.Is(read.failure, ErrUnavailable) || !strings.Contains(read.failure.Error(), "answered 403") {
			t.Errorf("%s: a whole read = failure %v, want the daemon's 403", name, read.failure)
		}
	}

	const refused = "refused-state-reader-bearer-7f3a9c"
	wrong := t.TempDir()
	if err := os.WriteFile(filepath.Join(wrong, project), []byte(refused+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	read := fetchWhole(t.Context(), setting, StateReaders{TokenDir: wrong, URLs: bound}, time.Now(), time.Now)
	if !errors.Is(read.failure, ErrUnavailable) || !strings.Contains(read.failure.Error(), "answered 403") {
		t.Errorf("a token the daemon refuses: a whole read = failure %v, want the daemon's 403", read.failure)
	}
	if read.failure != nil && strings.Contains(read.failure.Error(), refused) {
		t.Errorf("a token the daemon refuses: the failure %q names the token", read.failure)
	}
}

// headerRecorder is a host that is not the project's daemon: it answers every request 404 and
// keeps the Authorization header of each, "" for none.
func headerRecorder(t *testing.T) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Authorization"))
		mu.Unlock()
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)
	return server, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

// A project's read-only bearer reaches only the daemon URL DISPATCH_LEGION_STATE_TOKEN_URLS binds
// it to. A caller who may write the project's Legion setting but may not hold the bearer can point
// the setting at a host of its own, whose read the setting's write then calls for: that read fails
// before any request, and the other host is sent nothing. The failure's text, which
// legion_reads.error stores (recordRead) and the board serves as read_error to every reader of
// the board, names the project and the setting and no URL; the whole read's log line names both
// URLs; neither names the bearer. A bearer bound to no URL is presented to none. The controls: the
// bound URL is read with the bearer, and with no token directory the other host is read with no
// Authorization.
func TestAWholeReadPresentsTheStateTokenOnlyToTheDaemonItIsBoundTo(t *testing.T) {
	t.Parallel()
	const token = "bound-state-reader-bearer-5c2e81"
	project := goldenProject(t)
	daemon, daemonCalls := stateReaderDaemon(t, token)
	other, otherSaw := headerRecorder(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, project), []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bound := StateReaders{TokenDir: dir, URLs: map[string]string{project: daemon.URL}}
	urls := []string{daemon.URL, other.URL, strings.TrimPrefix(daemon.URL, "http://"), strings.TrimPrefix(other.URL, "http://")}

	setting := Settings{Project: project, StateURL: other.URL}
	read := fetchWhole(t.Context(), setting, bound, time.Now(), time.Now)
	if saw := otherSaw(); len(saw) != 0 {
		t.Fatalf("a setting naming another host: that host was sent %d requests (Authorization %q), want none: the project's read-only bearer must reach only its daemon", len(saw), saw)
	}
	if !errors.Is(read.failure, ErrUnavailable) {
		t.Fatalf("a setting naming another host: a whole read = failure %v, want one refusing to present the token", read.failure)
	}
	stored := read.failure.Error()
	for _, named := range []string{project, statetoken.URLsVariable} {
		if !strings.Contains(stored, named) {
			t.Errorf("a setting naming another host: the stored failure %q does not name %s", stored, named)
		}
	}
	for _, address := range append(urls, token) {
		if strings.Contains(stored, address) {
			t.Errorf("a setting naming another host: the stored failure %q names %s, which every reader of the board reads", stored, address)
		}
	}
	line := map[string]any{}
	attributes := wholeReadAttributes(readOf(setting, ReadReasonStart), read, 0)
	for i := 0; i+1 < len(attributes); i += 2 {
		line[attributes[i].(string)] = attributes[i+1]
	}
	if line["project"] != project || line["stateUrl"] != other.URL || line["boundUrl"] != daemon.URL {
		t.Errorf("a setting naming another host: the whole read line has project %v, stateUrl %v and boundUrl %v; want %s, %s and %s",
			line["project"], line["stateUrl"], line["boundUrl"], project, other.URL, daemon.URL)
	}
	if strings.Contains(fmt.Sprint(attributes...), token) {
		t.Errorf("a setting naming another host: the whole read line %v names the token", attributes)
	}

	unbound := fetchWhole(t.Context(), Settings{Project: project, StateURL: daemon.URL}, StateReaders{TokenDir: dir}, time.Now(), time.Now)
	if !errors.Is(unbound.failure, ErrUnavailable) || !strings.Contains(unbound.failure.Error(), statetoken.URLsVariable) || !strings.Contains(unbound.failure.Error(), project) {
		t.Errorf("a token bound to no URL: a whole read = failure %v, want one naming %s and %s", unbound.failure, statetoken.URLsVariable, project)
	}
	if n := daemonCalls.Load(); n != 0 {
		t.Errorf("the daemon was called %d times, want none before a read of its bound URL", n)
	}

	if read := fetchWhole(t.Context(), Settings{Project: project, StateURL: daemon.URL}, bound, time.Now(), time.Now); read.failure != nil || !read.observed {
		t.Errorf("the bound URL: a whole read = failure %v, observed %v; want a good read with the token", read.failure, read.observed)
	}
	fetchWhole(t.Context(), Settings{Project: project, StateURL: other.URL}, StateReaders{URLs: bound.URLs}, time.Now(), time.Now)
	if saw := otherSaw(); len(saw) != 1 || saw[0] != "" {
		t.Errorf("no token directory: the other host saw Authorization %q, want one request with none", saw)
	}
}

// A token file the read cannot use fails the read before the daemon is called, naming the setting
// and the project and never the file's contents: a file the process may not read holds a token
// the failure is searched for.
func TestAWholeReadRefusesAStateTokenItCannotRead(t *testing.T) {
	t.Parallel()
	const held = "unreadable-state-reader-bearer-4d81e2"
	project := goldenProject(t)
	server, calls := stateReaderDaemon(t, held)
	setting := Settings{Project: project, StateURL: server.URL}

	unreadable := t.TempDir()
	if err := os.Mkdir(filepath.Join(unreadable, project), 0o700); err != nil {
		t.Fatal(err)
	}
	blank := t.TempDir()
	if err := os.WriteFile(filepath.Join(blank, project), []byte(" \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dirs := map[string]string{"a directory in the file's place": unreadable, "a blank file": blank}
	if os.Geteuid() == 0 {
		// Root reads a file of mode 000, so that row cannot be made here; the CI job runs it.
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatal("the CI job runs every row, and root cannot make a file it may not read")
		}
	} else {
		denied := t.TempDir()
		if err := os.WriteFile(filepath.Join(denied, project), []byte(held+"\n"), 0o000); err != nil {
			t.Fatal(err)
		}
		dirs["a file holding a token the process may not read"] = denied
	}
	for name, dir := range dirs {
		read := fetchWhole(t.Context(), setting, StateReaders{TokenDir: dir, URLs: map[string]string{project: server.URL}}, time.Now(), time.Now)
		if read.failure == nil || !strings.Contains(read.failure.Error(), "DISPATCH_LEGION_STATE_TOKEN_DIR") || !strings.Contains(read.failure.Error(), project) {
			t.Errorf("%s: a whole read = failure %v, want one naming DISPATCH_LEGION_STATE_TOKEN_DIR and %s", name, read.failure, project)
		}
		if read.failure != nil && strings.Contains(read.failure.Error(), held) {
			t.Errorf("%s: the failure %q names the file's contents", name, read.failure)
		}
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("the daemon was called %d times, want none for a token the read cannot use", n)
	}
}
