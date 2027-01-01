//go:build unix

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testtmp"
)

// TestGitHubSessionRenewalTriesAgainThirtySecondsAfterAFailure drives the session's renewal with
// a fake clock and a fake broker. A request after the grant's half-life is served at once and
// starts one successor try; after a failed successor try, and after a failed fresh try once the
// grant has ended, no try of that kind starts until 30 s later, and requests after the end get no
// route meanwhile. Requests that need a fresh grant wait for the one try that runs.
func TestGitHubSessionRenewalTriesAgainThirtySecondsAfterAFailure(t *testing.T) {
	start := time.Now()
	var clockMu sync.Mutex
	at := start
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return at
	}
	advance := func(seconds int) {
		clockMu.Lock()
		defer clockMu.Unlock()
		at = start.Add(time.Duration(seconds) * time.Second)
	}
	type try struct {
		replaces string
		deadline time.Time
	}
	type reply struct {
		grant githubSessionGrant
		err   error
	}
	asked, replies := make(chan try, 4), make(chan reply)
	acquire := func(ctx context.Context, replaces string) (githubSessionGrant, error) {
		deadline, _ := ctx.Deadline()
		asked <- try{replaces, deadline}
		select {
		case answer := <-replies:
			return answer.grant, answer.err
		case <-ctx.Done():
			return githubSessionGrant{}, ctx.Err()
		}
	}
	var routesMu sync.Mutex
	routes, closed := make(map[*githubSessionRoute]string), make(map[string]bool)
	open := func(g githubSessionGrant) (*githubSessionRoute, error) {
		route := &githubSessionRoute{Handler: http.NotFoundHandler(), close: func() {
			routesMu.Lock()
			defer routesMu.Unlock()
			closed[g.id] = true
		}}
		routesMu.Lock()
		defer routesMu.Unlock()
		routes[route] = g.id
		return route, nil
	}
	grantOf := func(route *githubSessionRoute) string {
		routesMu.Lock()
		defer routesMu.Unlock()
		return routes[route]
	}
	grant := func(id string, issued, life int) githubSessionGrant {
		expires := start.Add(time.Duration(issued+life) * time.Second)
		return githubSessionGrant{id: id, issued: start.Add(time.Duration(issued) * time.Second), expires: &expires}
	}
	ctx, cancel := context.WithCancel(context.Background())
	var stderr bytes.Buffer
	first := grant("grant-1", 0, 1000)
	route, _ := open(first)
	renewal := newGitHubSessionRenewal(ctx, clock, first, route, acquire, open, &stderr)
	t.Cleanup(func() {
		cancel()
		renewal.close()
	})
	served := func(want string) {
		t.Helper()
		if got := grantOf(renewal.current(context.Background())); got != want {
			t.Fatalf("a request was served with %q, want %q", got, want)
		}
	}
	noTry := func() {
		t.Helper()
		renewal.mu.Lock()
		running := renewal.renewing || renewal.fresh != nil
		renewal.mu.Unlock()
		if running || len(asked) != 0 {
			t.Fatal("a request started a try for a grant")
		}
	}
	nextTry := func() try {
		t.Helper()
		select {
		case next := <-asked:
			return next
		case <-time.After(5 * time.Second):
			t.Fatal("no try for a grant started")
			return try{}
		}
	}
	answer := func(g githubSessionGrant, err error) {
		replies <- reply{g, err}
		renewal.tries.Wait()
	}
	transient := errors.New("the broker is unreachable")

	advance(499)
	served("grant-1")
	noTry()
	advance(500)
	served("grant-1")
	if next := nextTry(); next.replaces != "grant-1" || !next.deadline.Equal(start.Add(520*time.Second)) {
		t.Fatalf("the successor try named %q with deadline %s, want grant-1 and 20 s", next.replaces, next.deadline.Sub(start))
	}
	answer(grant("grant-early", 500, 400), nil)
	if !strings.Contains(stderr.String(), "could not renew the pilot grant; keeping the current grant until its deadline") {
		t.Fatalf("a successor that ends sooner was not reported as a failed renewal: %q", stderr.String())
	}
	advance(529)
	served("grant-1")
	noTry()
	advance(530)
	served("grant-1")
	if next := nextTry(); next.replaces != "grant-1" {
		t.Fatalf("the second successor try named %q, want grant-1", next.replaces)
	}
	answer(grant("grant-2", 530, 1000), nil)
	served("grant-2")
	routesMu.Lock()
	replaced := closed["grant-1"]
	routesMu.Unlock()
	if !replaced {
		t.Fatal("the replaced grant's route stayed open")
	}

	advance(1530)
	got := make(chan *githubSessionRoute, 1)
	go func() { got <- renewal.current(context.Background()) }()
	if next := nextTry(); next.replaces != "" || !next.deadline.Equal(start.Add(1550*time.Second)) {
		t.Fatalf("the try after the end named %q with deadline %s, want a fresh grant and 20 s", next.replaces, next.deadline.Sub(start))
	}
	answer(githubSessionGrant{}, transient)
	if route := <-got; route != nil {
		t.Fatal("a request got a route after the fresh try failed")
	}
	for _, second := range []int{1540, 1559} {
		advance(second)
		if route := renewal.current(context.Background()); route != nil {
			t.Fatalf("a request %d s after the failed fresh try got a route", second-1530)
		}
		noTry()
	}
	advance(1560)
	go func() { got <- renewal.current(context.Background()) }()
	if next := nextTry(); next.replaces != "" {
		t.Fatalf("the fresh try 30 s after the failed one named %q", next.replaces)
	}
	gone, stop := context.WithCancel(context.Background())
	stop()
	if route := renewal.current(gone); route != nil || len(asked) != 0 {
		t.Fatal("a request that came while the fresh try ran did not wait for it")
	}
	answer(grant("grant-3", 1560, 1000), nil)
	if route := <-got; grantOf(route) != "grant-3" {
		t.Fatalf("the waiting request was served with %q, want grant-3", grantOf(route))
	}
	served("grant-3")

	advance(2060)
	served("grant-3")
	if next := nextTry(); next.replaces != "grant-3" {
		t.Fatalf("the successor try named %q, want grant-3", next.replaces)
	}
	answer(githubSessionGrant{}, pilotGrantDecisionError("the broker denied the pilot grant"))
	select {
	case err := <-renewal.refused:
		if !strings.Contains(err.Error(), "the broker refused the pilot grant successor") {
			t.Fatalf("the refusal was reported as %q", err)
		}
	default:
		t.Fatal("a successor refused for good did not stop the session")
	}

	endless := githubSessionGrant{id: "grant-endless", issued: start}
	route, _ = open(endless)
	forever := newGitHubSessionRenewal(ctx, clock, endless, route, acquire, open, &stderr)
	advance(1 << 30)
	if got := grantOf(forever.current(context.Background())); got != "grant-endless" || forever.renewing || len(asked) != 0 {
		t.Fatal("a grant with no end was renewed")
	}
	forever.close()
}

func TestGitHubSessionRequiresAPrivateRuntimeDirectory(t *testing.T) {
	var callCount atomic.Int32
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount.Add(1)
		http.NotFound(w, r)
	}))
	defer broker.Close()
	keyDir := newKeyDir(t)
	parent := githubSessionTestDir(t)
	private := filepath.Join(parent, "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	unsafe := filepath.Join(parent, "unsafe")
	if err := os.Mkdir(unsafe, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(unsafe, "child"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(unsafe, 0777); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ name, path string }{
		{"symlink", filepath.Join(parent, "link")},
		{"occupied", private},
		{"missing", filepath.Join(parent, "missing")},
		{"unsafe ancestor", filepath.Join(unsafe, "child")},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.name == "symlink" {
				if err := os.Symlink(private, row.path); err != nil {
					t.Fatal(err)
				}
			}
			if row.name == "occupied" {
				if err := os.WriteFile(filepath.Join(private, "hosts.yml"), []byte("keep me"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			cmd, ready, stop, diagnostics := startGitHubSessionAt(t, broker.URL, keyDir, parent, row.path, "PILOT_READ")
			defer stop.Close()
			assertGitHubSessionRefused(t, cmd, ready, 2)
			assertOneGitHubSessionDiagnostic(t, diagnostics.String())
			if row.name == "unsafe ancestor" && !strings.Contains(diagnostics.String(), "an ancestor can be replaced") {
				t.Fatalf("did not report the unsafe ancestor: %s", diagnostics)
			}
			if calls := callCount.Load(); calls != 0 {
				t.Fatalf("invalid runtime directory reached the broker: %d calls", calls)
			}
		})
	}
	if data, err := os.ReadFile(filepath.Join(private, "hosts.yml")); err != nil || string(data) != "keep me" {
		t.Fatalf("occupied config was changed: %q, %v", data, err)
	}
}

func TestGitHubSessionDoesNotStartWithoutAnAirlockGrant(t *testing.T) {
	const grantID = "11111111-1111-4111-8111-111111111111"
	var callCount atomic.Int32
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount.Add(1)
		switch r.URL.Path {
		case "/v1/requests":
			writeJSON(w, map[string]any{"request_id": "pilot-request", "state": "granted", "grant_id": grantID})
		case "/v1/grants/" + grantID + "/values":
			writeJSON(w, map[string]any{"values": map[string]string{"PILOT_READ": "fixture-literal-not-an-airlock-credential"},
				"locations": []string{"https://github.com/example-org/example-repo"}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer broker.Close()
	dir := githubSessionTestDir(t)
	cmd, ready, stop, _ := startGitHubSession(t, broker.URL, newKeyDir(t), dir, "PILOT_READ")
	defer stop.Close()
	assertGitHubSessionRefused(t, cmd, ready, 1)
	if calls := callCount.Load(); calls != 2 {
		t.Fatalf("unusable-release case made %d broker calls, want request and release", calls)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatalf("unusable release left %d runtime entries: %v", len(files), err)
	}
}

func assertGitHubSessionRefused(t *testing.T, cmd *exec.Cmd, ready *os.File, exit int) {
	t.Helper()
	if line, err := io.ReadAll(ready); err != nil || len(line) != 0 {
		t.Fatalf("a refused relay signalled readiness: %q (%v)", line, err)
	}
	if err := cmd.Wait(); cmd.ProcessState.ExitCode() != exit {
		t.Fatalf("refused relay exit=%d, want %d: %v", cmd.ProcessState.ExitCode(), exit, err)
	}
}

func assertOneGitHubSessionDiagnostic(t *testing.T, text string) {
	t.Helper()
	if strings.Count(text, "\n") != 1 || !strings.HasSuffix(text, "\n") || strings.TrimSpace(text) == "" || len(text) >= 512 {
		t.Fatal("refusal did not produce one bounded diagnostic line")
	}
}

func TestGitHubSessionReportsUnreleasedGrantDecisions(t *testing.T) {
	const credential = "fixture-url-password-not-a-secret"
	const tail = "outside-the-diagnostic-bound"
	for _, row := range []struct {
		name         string
		state        string
		grantID      *string
		detail       *string
		dirtyAddress bool
		want         []string
		not          []string
	}{
		{name: "pending", state: "pending", grantID: new("do-not-release"), want: []string{"pending approval"}, not: []string{credential}},
		{name: "denied", state: "denied", detail: new("requester-not-listed"), want: []string{"denied", "requester-not-listed"}},
		{name: "denied dirty address", state: "denied", detail: new(credential), dirtyAddress: true, want: []string{"denied", "not printed"}, not: []string{credential}},
		{name: "denied bounded one-line reason", state: "denied", detail: new("requester-not-listed\n\x1b[31m" + strings.Repeat("x", 512) + tail), want: []string{"denied", "requester-not-listed"}, not: []string{"\x1b", tail}},
		{name: "granted without ID", state: "granted", want: []string{"grant ID"}},
		{name: "granted with malformed ID", state: "granted", grantID: new("not/an/id"), want: []string{"grant ID"}, not: []string{"not/an/id"}},
		{name: "granted with path-safe non-UUID", state: "granted", grantID: new("not-a-uuid"), want: []string{"grant ID"}, not: []string{"not-a-uuid"}},
		{name: "unrecognized state", state: credential, want: []string{"unexpected"}, not: []string{credential}},
	} {
		t.Run(row.name, func(t *testing.T) {
			var requests atomic.Int32
			broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.Method != http.MethodPost || r.URL.Path != "/v1/requests" {
					http.NotFound(w, r)
					return
				}
				writeJSON(w, RequestResult{RequestID: "pilot-request", State: row.state, GrantID: row.grantID, Detail: row.detail,
					ApproveURL: "https://approval.example/" + credential})
			}))
			defer broker.Close()
			address := broker.URL
			if row.dirtyAddress {
				address = strings.Replace(address, "://", "://fixture:"+credential+"@", 1)
			}
			dir := githubSessionTestDir(t)
			cmd, ready, stop, diagnostics := startGitHubSession(t, address, newKeyDir(t), dir, "PILOT_READ")
			defer stop.Close()
			assertGitHubSessionRefused(t, cmd, ready, 1)
			if n := requests.Load(); n != 1 {
				t.Fatalf("unreleased grant made %d broker calls, want the request alone", n)
			}
			if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
				t.Fatalf("unreleased grant created runtime files: %d, %v", len(files), err)
			}
			text := diagnostics.String()
			for _, fragment := range row.not {
				if strings.Contains(text, fragment) {
					t.Fatal("unsafe broker text reached stderr")
				}
			}
			assertOneGitHubSessionDiagnostic(t, text)
			for _, fragment := range row.want {
				if !strings.Contains(text, fragment) {
					t.Fatalf("diagnostic did not report %q: %s", fragment, text)
				}
			}
		})
	}
}

func TestGitHubSessionFixtureRejectsUnsafeTempBase(t *testing.T) {
	parent := githubSessionTestDirWithRoom(t, filepath.Join(strings.Repeat("x", 24), githubSessionSocket))
	t.Setenv("TMPDIR", parent)
	rejected := testtmp.Dir(t, githubSessionSocket)
	if filepath.Dir(rejected) != parent {
		t.Fatal("control: the short-socket directory helper did not select the planted parent")
	}
	logGitHubSessionFixtureModes(t, "same candidate before chmod", rejected)
	owner := githubSessionTestAncestorOwner(parent)
	if owner != nil {
		if root, err := openGitHubSessionDir(rejected, nil); err == nil {
			root.Close()
			t.Fatal("control: the production check accepted an untrusted ancestor owner")
		}
	}
	root, err := openGitHubSessionDir(rejected, owner)
	if err != nil {
		t.Fatalf("control: the candidate with a private parent must be accepted: %v", err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0775); err != nil {
		t.Fatal(err)
	}
	logGitHubSessionFixtureModes(t, "rejected candidate", rejected)
	if root, err := openGitHubSessionDir(rejected, owner); err == nil {
		root.Close()
		t.Fatal("control: the relay accepted a group-writable non-sticky ancestor")
	}

	selected := githubSessionTestDir(t)
	logGitHubSessionFixtureModes(t, "selected fixture", selected)
	root, err = openGitHubSessionDir(selected, githubSessionTestAncestorOwner(selected))
	if err != nil {
		t.Fatalf("the selected fixture cannot start a relay: %v", err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
}

func logGitHubSessionFixtureModes(t *testing.T, label, dir string) {
	t.Helper()
	for {
		info, err := os.Lstat(dir)
		if err != nil {
			t.Fatal(err)
		}
		uid, ok := fileOwner(info)
		if !ok {
			t.Fatal("the fixture path has no owner")
		}
		t.Logf("%s path=%q mode=%s uid=%d euid=%d", label, dir, info.Mode(), uid, os.Geteuid())
		parent := filepath.Dir(dir)
		if parent == dir {
			return
		}
		dir = parent
	}
}

func githubSessionTestDir(t *testing.T) string {
	t.Helper()
	return githubSessionTestDirWithRoom(t, githubSessionSocket)
}

func githubSessionTestDirWithRoom(t *testing.T, longest string) string {
	t.Helper()
	var canonical string
	testtmp.WithoutAccepting(t, longest, "", func(candidate string) error {
		dir, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			return err
		}
		if size := len(filepath.Join(dir, longest)); size > testtmp.MaxSocketPath {
			return fmt.Errorf("canonical socket path is %d bytes (limit %d)", size, testtmp.MaxSocketPath)
		}
		root, err := openGitHubSessionDir(dir, githubSessionTestAncestorOwner(dir))
		if err != nil {
			logGitHubSessionFixtureModes(t, "fixture candidate rejected", dir)
			return err
		}
		if err := root.Close(); err != nil {
			return err
		}
		canonical = dir
		return nil
	})
	return canonical
}

const (
	githubSessionBazelFixtureVar = "GITHUB_SESSION_BAZEL_FIXTURE"
	githubSessionSandboxChild    = "--github-session-sandbox-child"
)

func githubSessionTestAncestorOwner(fixture string) func(string, int) int {
	if !githubSessionBazelFixture() {
		return nil
	}
	base := filepath.Dir(fixture)
	euid := os.Geteuid()
	for path := base; ; path = filepath.Dir(path) {
		info, err := os.Lstat(path)
		if err != nil {
			return nil
		}
		if uid, ok := fileOwner(info); ok && uid != 0 && uid != euid {
			break
		}
		if path == filepath.Dir(path) {
			return nil
		}
	}
	return func(path string, uid int) int {
		if uid != euid && (path == "/" || path == base || strings.HasPrefix(base, path+"/")) {
			return 0
		}
		return uid
	}
}

func githubSessionBazelFixture() bool {
	return os.Getenv(githubSessionBazelFixtureVar) == "1"
}

func init() {
	if len(os.Args) >= 3 && os.Args[1] == githubSessionSandboxChild {
		recordTLSTimeouts()
		args := append([]string{githubSessionForm}, os.Args[3:]...)
		os.Exit(runWithSessionAncestors(args, os.Stdout, os.Stderr, githubSessionTestAncestorOwner(os.Args[2])))
	}
}

func startGitHubSession(t *testing.T, broker, keyDir, dir, profile string, extraEnv ...string) (*exec.Cmd, *os.File, *os.File, *bytes.Buffer) {
	t.Helper()
	return startGitHubSessionAt(t, broker, keyDir, dir, dir, profile, extraEnv...)
}

func startGitHubSessionAt(t *testing.T, broker, keyDir, fixture, dir, profile string, extraEnv ...string) (*exec.Cmd, *os.File, *os.File, *bytes.Buffer) {
	t.Helper()
	ready, readyWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer readyWriter.Close()
	t.Cleanup(func() { _ = ready.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	args := []string{"--runtime-dir", dir, "--profile", profile, "--target", "example-org/example-repo", "--ready-fd", "3"}
	var cmd *exec.Cmd
	if githubSessionTestAncestorOwner(fixture) != nil {
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd = exec.CommandContext(ctx, self, append([]string{githubSessionSandboxChild, fixture}, args...)...)
	} else {
		cmd = exec.CommandContext(ctx, buildAgentSecrets(t), append([]string{"github-session"}, args...)...)
	}
	cmd.Env = append(cmd.Environ(), "HOME="+t.TempDir(), "AGENT_SECRETS_URL="+broker, "AGENT_SECRETS_KEY_DIR="+keyDir, "OMP_SESSION_ID=receiver-test-session")
	cmd.Env = append(cmd.Env, extraEnv...)
	cmd.ExtraFiles = []*os.File{readyWriter}
	r, stop, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	t.Cleanup(func() { _ = stop.Close() })
	cmd.Stdin = r
	diagnostics := new(bytes.Buffer)
	cmd.Stderr = diagnostics
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return cmd, ready, stop, diagnostics
}

func socketGitHubSessionClient(dir string) *http.Client {
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(dir, "github.sock"))
		},
	}}
}
