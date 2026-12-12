package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"golang.org/x/sys/unix"
)

func ghBudgetRig(t *testing.T, limit int) (*ghBudget, *clocktest.Fake, *bytes.Buffer) {
	t.Helper()
	var stderr bytes.Buffer
	budget, err := newGhBudget(map[string]string{
		"DISPATCH_HOST": "omp", "DISPATCH_SESSION_ID": "budget-clock-session", "XDG_STATE_HOME": t.TempDir(),
		ghconfig.SessionRESTBudgetVariable: strconv.Itoa(limit),
	}, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	now := clocktest.New(time.Date(2026, 1, 2, 12, 59, 59, 0, time.UTC))
	budget.now = now.Now
	return budget, now, &stderr
}

func ghBudgetStored(t *testing.T, budget *ghBudget) ghBudgetState {
	t.Helper()
	var state ghBudgetState
	if err := budget.withLock(testwait.Context(t), func() error {
		var exists bool
		var err error
		state, exists, err = budget.read()
		if err == nil && !exists {
			return errors.New("missing session state")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return state
}

func TestTheSessionBudgetRollsAtTheUTCClockHour(t *testing.T) {
	t.Parallel()
	budget, now, _ := ghBudgetRig(t, 1)
	// The wall clock's location must not move the UTC hour boundary.
	now.Set(now.Now().In(time.FixedZone("offset", 90*60)))
	request := httptest.NewRequest(http.MethodPost, "https://api.github.com/repos/acme/widgets/issues", nil)
	first, err := budget.reserve(request)
	if err != nil || first == nil {
		t.Fatalf("reserve first hour: %v", err)
	}
	first.finish(http.StatusCreated)
	if _, err := budget.reserve(request); err == nil {
		t.Fatal("spent hour admitted another write")
	}
	oldHour := now.Now().UTC().Truncate(time.Hour)
	now.Advance(time.Second)
	second, err := budget.reserve(request)
	if err != nil || second == nil {
		t.Fatalf("new UTC hour refused: %v", err)
	}
	second.finish(http.StatusCreated)
	state := ghBudgetStored(t, budget)
	if !state.Hour.Equal(oldHour.Add(time.Hour)) || state.Count != 1 {
		t.Errorf("new hour state = %+v, want the next UTC hour and count 1", state)
	}
}

func TestAnOldHoursRefundNeverDecrementsTheNewHour(t *testing.T) {
	t.Parallel()
	for _, status := range []int{0, http.StatusNotModified} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			t.Parallel()
			budget, now, _ := ghBudgetRig(t, 1)
			request := httptest.NewRequest(http.MethodGet, "https://api.github.com/repos/acme/widgets", nil)
			old, err := budget.reserve(request)
			if err != nil {
				t.Fatal(err)
			}
			now.Advance(time.Second)
			current, err := budget.reserve(request)
			if err != nil {
				t.Fatal(err)
			}
			current.finish(http.StatusOK)
			old.finish(status)
			state := ghBudgetStored(t, budget)
			if state.Count != 1 || !state.Hour.Equal(now.Now().UTC().Truncate(time.Hour)) {
				t.Errorf("late status %d changed new hour to %+v", status, state)
			}
			if _, err := budget.reserve(request); err == nil {
				t.Error("old-hour refund reopened the spent new hour")
			}
		})
	}
}

func TestABudgetWriteClearsOnlySessionFilesUntouchedFor24Hours(t *testing.T) {
	t.Parallel()
	budget, now, _ := ghBudgetRig(t, 3)
	request := httptest.NewRequest(http.MethodGet, "https://api.github.com/repos/acme/widgets", nil)
	if _, err := budget.reserve(request); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(budget.dir, ".lock")
	before, err := os.Stat(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	for name, age := range map[string]time.Duration{
		"stale.json": 25 * time.Hour, "boundary.json": 24 * time.Hour,
		"recent.json": 24*time.Hour - time.Second, "not-session.txt": 25 * time.Hour,
		budget.session + ".json": 25 * time.Hour,
	} {
		path := filepath.Join(budget.dir, name)
		if name != budget.session+".json" {
			if err := os.WriteFile(path, []byte(`{"hour":"2026-01-01T00:00:00Z","count":1}`), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		at := now.Now().Add(-age)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	outside := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(outside, []byte("untouched"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := now.Now().Add(-25 * time.Hour)
	if err := os.Chtimes(outside, old, old); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(budget.dir, "linked.json")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if _, err := budget.reserve(request); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"stale.json", "boundary.json"} {
		if _, err := os.Lstat(filepath.Join(budget.dir, name)); !os.IsNotExist(err) {
			t.Errorf("old session %s survived: %v", name, err)
		}
	}
	for _, name := range []string{"recent.json", "not-session.txt", "linked.json", budget.session + ".json", ".lock"} {
		if _, err := os.Lstat(filepath.Join(budget.dir, name)); err != nil {
			t.Errorf("cleanup removed %s: %v", name, err)
		}
	}
	after, err := os.Stat(lockPath)
	if err != nil || !os.SameFile(before, after) {
		t.Errorf("a budget write replaced its stable lock: %v", err)
	}
	if data, err := os.ReadFile(outside); err != nil || string(data) != "untouched" {
		t.Errorf("cleanup followed a link: data %q, err %v", data, err)
	}
	if state := ghBudgetStored(t, budget); state.Count != 2 {
		t.Errorf("cleanup reset the active session: %+v", state)
	}
}

func TestABudgetWithInterruptedOrUnreadableStateNeverInventsAllowance(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"interrupted request", "truncated JSON", "missing count", "negative count", "future hour", "linked state", "linked lock", "linked directory", "non-private state", "foreign state"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			budget, now, _ := ghBudgetRig(t, 1)
			request := httptest.NewRequest(http.MethodGet, "https://api.github.com/repos/acme/widgets", nil)
			if _, err := budget.reserve(request); err != nil {
				t.Fatal(err)
			}
			// No finish simulates termination after persisting a reservation.
			path := filepath.Join(budget.dir, budget.session+".json")
			switch kind {
			case "non-private state":
				if err := os.Chmod(path, 0o644); err != nil {
					t.Fatal(err)
				}
			case "foreign state":
				if os.Geteuid() != 0 {
					t.Skip("changing a file's owner needs root")
				}
				if err := os.Chown(path, budget.uid+1, -1); err != nil {
					t.Fatal(err)
				}
			case "truncated JSON", "missing count", "negative count", "future hour":
				data := map[string]string{
					"truncated JSON": `{"hour":`, "missing count": `{"hour":"2026-01-02T12:00:00Z"}`,
					"negative count": `{"hour":"2026-01-02T12:00:00Z","count":-1}`,
					"future hour":    `{"hour":"2026-01-02T13:00:00Z","count":0}`,
				}[kind]
				if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			case "linked state", "linked lock", "linked directory":
				if kind == "linked lock" {
					path = filepath.Join(budget.dir, ".lock")
				} else if kind == "linked directory" {
					path = budget.dir
				}
				moved := path + "-original"
				if err := os.Rename(path, moved); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(moved, path); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.ReadFile(path)
			if kind != "linked directory" && err != nil {
				t.Fatal(err)
			}
			// A fresh process sees the same persisted state, not an in-memory allowance.
			reopened := &ghBudget{dir: budget.dir, session: budget.session, uid: budget.uid, limit: budget.limit, now: now.Now}
			if reservation, err := reopened.reserve(request); err == nil || reservation != nil {
				t.Errorf("%s admitted a request: reservation %v, err %v", kind, reservation, err)
			}
			if kind != "linked directory" {
				after, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(before, after) {
					t.Errorf("refusal changed existing state: before %q, after %q, err %v", before, after, err)
				}
			}
		})
	}
}

func TestAMalformedBudgetNamesItsFileAndRecoversWithoutFreeAllowance(t *testing.T) {
	t.Parallel()
	budget, now, stderr := ghBudgetRig(t, 1)
	request := httptest.NewRequest(http.MethodGet, "https://api.github.com/repos/acme/widgets", nil)
	if _, err := budget.reserve(request); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(budget.dir, budget.session+".json")
	const malformed = `{"hour":`
	if err := os.WriteFile(path, []byte(malformed), 0o600); err != nil {
		t.Fatal(err)
	}
	if reservation, err := budget.reserve(request); reservation != nil || !errors.Is(err, errGhBudgetState) {
		t.Fatalf("malformed budget admitted a request: reservation=%v error=%v", reservation, err)
	} else {
		response := httptest.NewRecorder()
		ghBudgetResponse(response, err)
		if !strings.Contains(err.Error(), path) {
			t.Errorf("state refusal did not identify its file: %v", err)
		}
		if want := "legion gh: " + err.Error() + "\n"; stderr.String() != want {
			t.Errorf("state refusal diagnostic changed the error: got %q, want %q", stderr.String(), want)
		}
		var answer struct {
			Message string `json:"message"`
		}
		if decodeErr := json.Unmarshal(response.Body.Bytes(), &answer); decodeErr != nil || answer.Message != err.Error() {
			t.Errorf("state refusal body changed the error: body=%q error=%v decode=%v", response.Body.String(), err, decodeErr)
		}
		if response.Code != http.StatusServiceUnavailable || response.Header().Get("X-RateLimit-Resource") != "" {
			t.Errorf("malformed state did not remain a state-error refusal: status=%d headers=%v", response.Code, response.Header())
		}
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != malformed {
		t.Fatalf("state refusal changed malformed state: %q, %v", data, err)
	}
	// Follow the diagnostic with all session requests stopped until the next UTC hour.
	now.Set(now.Now().UTC().Truncate(time.Hour).Add(time.Hour))
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || !ghPrivate(info, budget.uid) {
		t.Fatalf("recovery requires an owned private regular file: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if reservation, err := budget.reserve(request); err != nil || reservation == nil {
		t.Fatalf("documented recovery did not resume reservations: %v", err)
	}
	if state := ghBudgetStored(t, budget); state.Count != 1 || !state.Hour.Equal(now.Now()) {
		t.Errorf("recovery did not charge the new hour: %+v", state)
	}
	if _, err := budget.reserve(request); err == nil || errors.Is(err, errGhBudgetState) {
		t.Errorf("recovery did not exhaust the new hour's allowance: %v", err)
	} else {
		var spent *ghBudgetSpent
		if !errors.As(err, &spent) {
			t.Errorf("recovered budget returned no spent-allowance error: %v", err)
		}
	}
}

func TestTheBudgetDefaultComesFromGhconfigAndInvalidValuesRefuseWithoutASession(t *testing.T) {
	t.Parallel()
	budget, err := newGhBudget(map[string]string{"DISPATCH_HOST": "omp", "DISPATCH_SESSION_ID": "session"}, nil)
	if err != nil || budget == nil || budget.limit != ghconfig.DefaultSessionRESTBudget {
		t.Fatalf("unset budget = %+v, err %v; want ghconfig's default", budget, err)
	}
	for _, value := range []string{"", "0", "-1", "x", "1.5", "999999999999999999999999999"} {
		if _, err := newGhBudget(map[string]string{ghconfig.SessionRESTBudgetVariable: value}, nil); err == nil || !strings.Contains(err.Error(), ghconfig.SessionRESTBudgetVariable) {
			t.Errorf("invalid sessionless setting %q: %v", value, err)
		}
	}
}

func TestABudgetWithoutAStateLocationRefusesWithOneDiagnosticLine(t *testing.T) {
	t.Parallel()
	call := ghCallForTest(t, map[string]string{
		"DISPATCH_HOST": "omp", "DISPATCH_SESSION_ID": "no-state-location",
	})
	var stderr bytes.Buffer
	call.budget.stderr = &stderr
	finish, stateErr := call.curlRead(ghKindGuardRead)(testwait.Context(t), "repos/acme/widgets")
	if finish != nil || !errors.Is(stateErr, errGhBudgetState) || strings.ContainsAny(stateErr.Error(), "\r\n") {
		t.Fatalf("missing state location returned no single-line state error: completion=%v error=%v", finish != nil, stateErr)
	}
	if errors.Is(stateErr, os.ErrPermission) || strings.Contains(stateErr.Error(), os.ErrPermission.Error()) ||
		!strings.Contains(stateErr.Error(), "XDG_STATE_HOME") {
		t.Errorf("missing state location did not distinguish unset environment from filesystem refusal: %v", stateErr)
	}
	relay := &ghRelay{owner: call.relays}
	for range 2 {
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "https://api.github.com/repos/acme/widgets", nil)
		relay.ServeHTTP(response, request)
		if response.Code != http.StatusServiceUnavailable || response.Header().Get("X-RateLimit-Remaining") != "" ||
			response.Header().Get("X-RateLimit-Reset") != "" || response.Header().Get("X-RateLimit-Resource") != "" {
			t.Fatalf("missing state location did not refuse as a storage failure: status=%d headers=%v", response.Code, response.Header())
		}
		var answer struct {
			Message string `json:"message"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || answer.Message != stateErr.Error() {
			t.Errorf("storage refusal changed the state error: body=%q error=%v", response.Body.String(), err)
		}
	}
	if want := "legion gh: " + stateErr.Error() + "\n"; stderr.String() != want {
		t.Errorf("storage failure did not print its error exactly once: got %q, want %q", stderr.String(), want)
	}
	ghRelayWantTotals(t, []map[string]any{ghReportLine(t, call, true)}, 0, 0, 3)
}

func TestABudgetLockFailureRetainsItsOSCause(t *testing.T) {
	t.Parallel()
	budget, _, stderr := ghBudgetRig(t, 1)
	// The directory fits the OS path limit, but creating its .lock file does not.
	const maxDirLen = unix.PathMax - len("/.lock")
	for len(budget.dir) < maxDirLen {
		budget.dir = filepath.Join(budget.dir, strings.Repeat("d", min(200, maxDirLen-len(budget.dir))))
	}
	if err := os.MkdirAll(budget.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	call := ghCallForTest(t, nil)
	call.budget = budget
	finish, stateErr := call.curlRead(ghKindGuardRead)(testwait.Context(t), "repos/acme/widgets")
	if finish != nil || !errors.Is(stateErr, errGhBudgetState) || !errors.Is(stateErr, syscall.ENAMETOOLONG) {
		t.Fatalf("lock creation failure lost its classification or OS cause: completion=%v error=%v", finish != nil, stateErr)
	}
	var cause *os.PathError
	if !errors.As(stateErr, &cause) || cause.Path != filepath.Join(budget.dir, ".lock") ||
		!strings.Contains(stateErr.Error(), cause.Err.Error()) ||
		strings.ContainsAny(stateErr.Error(), "\r\n") {
		t.Fatalf("lock creation failure lost its lock path or single-line OS cause: %v", stateErr)
	}
	relay := &ghRelay{owner: call.relays}
	for range 2 {
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "https://api.github.com/repos/acme/widgets", nil)
		relay.ServeHTTP(response, request)
		if response.Code != http.StatusServiceUnavailable || response.Header().Get("X-RateLimit-Remaining") != "" ||
			response.Header().Get("X-RateLimit-Reset") != "" || response.Header().Get("X-RateLimit-Resource") != "" {
			t.Fatalf("lock creation failure did not refuse as a storage failure: status=%d headers=%v", response.Code, response.Header())
		}
		var answer struct {
			Message string `json:"message"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || answer.Message != stateErr.Error() {
			t.Errorf("lock creation refusal changed the state error: body=%q error=%v", response.Body.String(), err)
		}
	}
	if want := "legion gh: " + stateErr.Error() + "\n"; stderr.String() != want {
		t.Errorf("lock creation failure did not print its error exactly once: got %q, want %q", stderr.String(), want)
	}
	ghRelayWantTotals(t, []map[string]any{ghReportLine(t, call, true)}, 0, 0, 3)
}

func TestTheBudgetRefusalIsReportedOnceAndExemptRequestsNeverCreateState(t *testing.T) {
	t.Parallel()
	budget, now, stderr := ghBudgetRig(t, 1)
	for _, target := range []struct{ method, url string }{
		{http.MethodGet, "https://api.github.com/rate_limit"},
		{http.MethodPost, "https://api.github.com/graphql"},
		{http.MethodGet, "https://example.com/repos/acme/widgets"},
	} {
		reservation, err := budget.reserve(httptest.NewRequest(target.method, target.url, nil))
		if reservation != nil || err != nil {
			t.Errorf("exempt request got reservation %v, err %v", reservation, err)
		}
	}
	if _, err := os.Stat(budget.dir); !os.IsNotExist(err) {
		t.Fatalf("exempt requests created state: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, "https://api.github.com/rate_limit", nil)
	if _, err := budget.reserve(request); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		_, err := budget.reserve(request)
		var spent *ghBudgetSpent
		if !errors.As(err, &spent) {
			t.Fatalf("spent session did not refuse POST /rate_limit: %v", err)
		}
		response := httptest.NewRecorder()
		ghBudgetResponse(response, err)
		if response.Code != http.StatusTooManyRequests || response.Header().Get("X-RateLimit-Remaining") != "0" ||
			response.Header().Get("X-RateLimit-Reset") != strconv.FormatInt(now.Now().UTC().Truncate(time.Hour).Add(time.Hour).Unix(), 10) ||
			response.Header().Get("X-RateLimit-Resource") != "legion-session" || response.Header().Get("Retry-After") != "" {
			t.Errorf("budget refusal = %d, %v", response.Code, response.Header())
		}
		if want := "legion gh: " + err.Error() + "\n"; stderr.String() != want {
			t.Errorf("wrapper changed or repeated its refusal: got %q, want %q", stderr.String(), want)
		}
	}
}

func TestCurlBudgetRefundsOnlyActualUnchargedOutcomes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		response leakguard.CurlResponse
		err      error
		count    int
	}{
		{"answered", leakguard.CurlResponse{Stdout: "HTTP/2 200\r\n\r\n"}, nil, 1},
		{"cancel after answer", leakguard.CurlResponse{Exit: 143, Stdout: "HTTP/2 200\r\n\r\n"}, context.Canceled, 1},
		{"cancel after 304", leakguard.CurlResponse{Exit: 143, Stdout: "HTTP/2 304\r\n\r\n"}, context.Canceled, 0},
		{"no answer", leakguard.CurlResponse{Exit: 28}, nil, 0},
		{"never started", leakguard.CurlResponse{Exit: -1}, errors.New("start failed"), 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			budget, _, _ := ghBudgetRig(t, 1)
			call := ghCallForTest(t, nil)
			call.budget = budget
			finish, err := call.curlRead(ghKindGuardRead)(context.Background(), "repos/acme/widgets")
			if err != nil {
				t.Fatal(err)
			}
			finish(row.response, row.err)
			if state := ghBudgetStored(t, budget); state.Count != row.count {
				t.Errorf("curl status refunded incorrectly: %+v, want count %d", state, row.count)
			}
		})
	}
}

func TestAGitChildsDirectCredentialHelperCannotBypassTheConfiguredSessionBudget(t *testing.T) {
	t.Parallel()
	ghBudgetWithinOneHour(t, func() func() {
		env, proxy := ghRelayRig(t)
		env[ghconfig.SessionRESTBudgetVariable] = "1"
		env[testCurlEnv] = ghRelayCurlProgram(t, proxy)
		// Model the environment inherited by a git child of gh, then use the same shim to run
		// its !legion helper directly. Only the test's curl path is added back after filtering.
		environ := make([]string, 0, len(env))
		for name, value := range env {
			environ = append(environ, name+"="+value)
		}
		child := environmentOf(ghChildEnviron(environ, map[string]string{"GH_CONFIG_DIR": env["GH_CONFIG_DIR"]}))
		if child[ghconfig.SessionRESTBudgetVariable] != "1" {
			t.Fatal("gh did not retain the configured budget for its git child")
		}
		child[ghRoutedDirVar], child["GH_CONFIG_DIR"] = env["GH_CONFIG_DIR"], t.TempDir()
		child[testCurlEnv] = env[testCurlEnv]
		child["LEGION_TEST_SHIM_CREDENTIAL"] = "1"
		proxy.relayReplies("api.github.com", "GET", "/repos/outside-author/sample-project", ghRelayReply{Body: ghRelayForkBody})
		var runs []ghShimRun
		for i := range 2 {
			_, wait := ghShim(t, t.TempDir(), "", child, forkRequest("outside-author/sample-project.git"), "get")
			run := wait()
			if i == 0 && (run.code != 0 || run.stdout != "username=x-access-token\npassword=ghs_acme_write\n") {
				t.Fatalf("direct helper did not answer its first read: exit %d, stdout %q, stderr %q", run.code, run.stdout, run.stderr)
			}
			runs = append(runs, run)
		}
		return func() {
			for i, run := range runs {
				if i == 0 {
					ghRelayWantTotals(t, run.lines(t), 1, 0, 0)
				} else {
					if run.code == 0 || run.stdout != "" || !strings.Contains(run.stderr, "budget of 1") || strings.Contains(run.stderr, "ghs_acme_write") {
						t.Errorf("direct helper bypassed or leaked on refusal: exit %d, stdout %q, stderr %q", run.code, run.stdout, run.stderr)
					}
					ghRelayWantTotals(t, run.lines(t), 0, 0, 1)
				}
				credentialLines := 0
				for _, line := range run.lines(t) {
					if line["command"] == "git-credential" {
						credentialLines++
						if line["owner"] != "acme" || line["session"] != env["DISPATCH_SESSION_ID"] || line["repository"] != "outside-author/sample-project" {
							t.Errorf("direct helper lost its attribution: %v", line)
						}
					}
				}
				if credentialLines != 1 {
					t.Errorf("direct helper wrote %d credential lines, want exactly one", credentialLines)
				}
			}
			if requests := proxy.relayTake(); len(requests) != 1 {
				t.Errorf("direct helper sent %d requests, want one", len(requests))
			}
		}
	})
}

func TestRealGhRevalidatesWithoutChargeInTheNextBudgetHour(t *testing.T) {
	t.Parallel()
	candidates, _ := realGHCandidates()
	if len(candidates) == 0 {
		t.Skip("no real gh installed; injected-clock budget state tests still run")
	}
	env, proxy := ghRelayRig(t)
	budget, now, stderr := ghBudgetRig(t, 3)
	call := ghCallForTest(t, env)
	call.budget = budget
	relays := call.relays
	relays.stderr = stderr
	relays.cache.dir = env["XDG_CACHE_HOME"]
	child, err := relays.child([]string{
		"GH_CONFIG_DIR=" + env["GH_CONFIG_DIR"], "HOME=" + env["HOME"], "PATH=" + os.Getenv("PATH"),
		"HTTPS_PROXY=" + proxy.url, "SSL_CERT_FILE=" + proxy.caFile, "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1",
	}, ghKindRun)
	if err != nil {
		t.Fatal(err)
	}
	uri := "/repos/acme/widgets/commits/main"
	proxy.relayReplies("api.github.com", http.MethodGet, uri, ghRelayReply{Headers: http.Header{"Etag": {ghRelayETag}}, Body: `{}`})
	for i := range 4 {
		cmd := exec.CommandContext(testwait.Context(t), candidates[0], "api", strings.TrimPrefix(uri, "/"))
		cmd.Env = child
		output, err := cmd.CombinedOutput()
		if i < 3 && (err != nil || strings.TrimSpace(string(output)) != `{}`) {
			t.Fatalf("real gh charged call %d: %v, %s", i+1, err, output)
		}
		if i == 3 && (err == nil || !strings.Contains(string(output), "budget of 3")) {
			t.Fatalf("real gh fourth call: %v, %s", err, output)
		}
	}
	if got := len(proxy.relayTake()); got != 3 {
		t.Fatalf("spent window sent %d requests, want 3", got)
	}
	if state := ghBudgetStored(t, budget); state.Count != 3 {
		t.Fatalf("spent window has %+v", state)
	}
	now.Advance(time.Second)
	proxy.relayReplies("api.github.com", http.MethodGet, uri, ghRelayReply{Status: http.StatusNotModified})
	cmd := exec.CommandContext(testwait.Context(t), candidates[0], "api", strings.TrimPrefix(uri, "/"))
	cmd.Env = child
	if output, err := cmd.CombinedOutput(); err != nil || strings.TrimSpace(string(output)) != `{}` {
		t.Fatalf("real gh new-hour revalidation: %v, %s", err, output)
	}
	requests := proxy.relayTake()
	if len(requests) != 1 || requests[0].headers.Get("If-None-Match") != ghRelayETag {
		t.Errorf("new-hour call did not revalidate: %+v", requests)
	}
	if state := ghBudgetStored(t, budget); state.Count != 0 || !state.Hour.Equal(now.Now().UTC().Truncate(time.Hour)) {
		t.Errorf("new-hour 304 charged the session: %+v", state)
	}
	ghRelayWantTotals(t, []map[string]any{ghReportLine(t, call, true)}, 3, 1, 1)
}

func TestABudgetRefundPreservesUnreadableState(t *testing.T) {
	t.Parallel()
	for _, status := range []int{0, http.StatusNotModified} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			t.Parallel()
			budget, _, stderr := ghBudgetRig(t, 1)
			request := httptest.NewRequest(http.MethodGet, "https://api.github.com/repos/acme/widgets", nil)
			reservation, err := budget.reserve(request)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(budget.dir, budget.session+".json")
			const interrupted = `{"hour":`
			if err := os.WriteFile(path, []byte(interrupted), 0o600); err != nil {
				t.Fatal(err)
			}
			reservation.finish(status)
			refundDiagnostic := stderr.String()
			if data, err := os.ReadFile(path); err != nil || string(data) != interrupted {
				t.Errorf("refund replaced unreadable state with free allowance: %q, %v", data, err)
			}
			_, stateErr := budget.reserve(request)
			if !errors.Is(stateErr, errGhBudgetState) {
				t.Fatalf("unreadable state returned no state-error refusal after a failed refund: %v", stateErr)
			}
			if strings.Count(refundDiagnostic, "\n") != 1 || !strings.HasSuffix(refundDiagnostic, stateErr.Error()+"\n") {
				t.Errorf("refund diagnostic changed its state error: %q", refundDiagnostic)
			}
			if want := refundDiagnostic + "legion gh: " + stateErr.Error() + "\n"; stderr.String() != want {
				t.Errorf("refund failure consumed or changed the refusal diagnostic: got %q, want %q", stderr.String(), want)
			}
		})
	}
}
