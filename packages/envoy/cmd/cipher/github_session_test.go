//go:build unix

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/testtmp"
)

// TestGitHubSessionRenewalTriesAgainThirtySecondsAfterAFailure drives the session's renewal with
// a fake clock and a fake broker. A request after the grant's half-life is served at once and
// starts one successor try; after a failed successor try, and after a failed fresh try once the
// grant has ended, no try of that kind starts until 30 s later, and requests after the end get no
// route meanwhile. Requests that need a fresh grant wait for the one try that runs.
func TestGitHubSessionRenewalTriesAgainThirtySecondsAfterAFailure(t *testing.T) {
	f := newGitHubSessionRenewalFake(t, "grant-1", 0, 1000)
	transient := errors.New("the broker is unreachable")

	f.advance(499)
	f.served("grant-1")
	f.noTry()
	f.advance(500)
	f.served("grant-1")
	next := f.nextTry()
	if next.replaces != "grant-1" || !next.deadline.Equal(f.second(520)) {
		t.Fatalf("the successor try named %q with deadline %s, want grant-1 and 20 s", next.replaces, next.deadline.Sub(f.start))
	}
	f.answer(next, f.grant("grant-early", 500, 400), nil)
	if !strings.Contains(f.stderr.String(), "could not renew the pilot grant; keeping the current grant until its deadline") {
		t.Fatalf("a successor that ends sooner was not reported as a failed renewal: %q", f.stderr.String())
	}
	f.advance(529)
	f.served("grant-1")
	f.noTry()
	f.advance(530)
	f.served("grant-1")
	if next = f.nextTry(); next.replaces != "grant-1" {
		t.Fatalf("the second successor try named %q, want grant-1", next.replaces)
	}
	f.answer(next, f.grant("grant-2", 530, 1000), nil)
	f.served("grant-2")
	if !f.routeClosed("grant-1") {
		t.Fatal("the replaced grant's route stayed open")
	}

	f.advance(1530)
	got := f.request()
	if next = f.nextTry(); next.replaces != "" || !next.deadline.Equal(f.second(1550)) {
		t.Fatalf("the try after the end named %q with deadline %s, want a fresh grant and 20 s", next.replaces, next.deadline.Sub(f.start))
	}
	f.answer(next, githubSessionGrant{}, transient)
	if route := <-got; route != nil {
		t.Fatal("a request got a route after the fresh try failed")
	}
	for _, second := range []int{1540, 1559} {
		f.advance(second)
		if route := f.renewal.current(context.Background()); route != nil {
			t.Fatalf("a request %d s after the failed fresh try got a route", second-1530)
		}
		f.noTry()
	}
	f.advance(1560)
	got = f.request()
	if next = f.nextTry(); next.replaces != "" {
		t.Fatalf("the fresh try 30 s after the failed one named %q", next.replaces)
	}
	gone, stop := context.WithCancel(context.Background())
	stop()
	if route := f.renewal.current(gone); route != nil || len(f.asked) != 0 {
		t.Fatal("a request that came while the fresh try ran did not wait for it")
	}
	f.answer(next, f.grant("grant-3", 1560, 1000), nil)
	if route := <-got; f.grantOf(route) != "grant-3" {
		t.Fatalf("the waiting request was served with %q, want grant-3", f.grantOf(route))
	}
	f.served("grant-3")

	f.advance(2060)
	f.served("grant-3")
	if next = f.nextTry(); next.replaces != "grant-3" {
		t.Fatalf("the successor try named %q, want grant-3", next.replaces)
	}
	f.answer(next, githubSessionGrant{}, pilotGrantDecisionError("the broker denied the pilot grant"))
	if err := f.refusal(); err == nil || !strings.Contains(err.Error(), "the broker refused the pilot grant successor") {
		t.Fatalf("a successor refused for good did not stop the session: %v", err)
	}

	forever := f.renewalOf(githubSessionGrant{id: "grant-endless", issued: f.start})
	f.advance(1 << 30)
	if got := f.grantOf(forever.current(context.Background())); got != "grant-endless" || forever.renewing || len(f.asked) != 0 {
		t.Fatal("a grant with no end was renewed")
	}
	forever.close()
}

// TestGitHubSessionRenewalTakesAnUnknownGrantNearItsEndAsItsEnd drives the session's renewal with
// a fake clock and a fake broker that refuses successor tries as for a grant it does not know, the
// answer the broker gives for a grant that has ended. A try begun more than githubSessionTry
// before the grant's end stops the session. A try begun later counts as a failed try: the grant
// serves until its end, and the first request after the end takes a fresh grant.
func TestGitHubSessionRenewalTakesAnUnknownGrantNearItsEndAsItsEnd(t *testing.T) {
	f := newGitHubSessionRenewalFake(t, "grant-1", 0, 1000)
	unknown := &apiError{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "no such grant"}

	f.advance(979)
	f.served("grant-1")
	next := f.nextTry()
	if next.replaces != "grant-1" || !next.deadline.Equal(f.second(999)) {
		t.Fatalf("the successor try 21 s before the end named %q with deadline %s, want grant-1 and 20 s", next.replaces, next.deadline.Sub(f.start))
	}
	f.answer(next, githubSessionGrant{}, unknown)
	if err := f.refusal(); err == nil || !strings.Contains(err.Error(), "the broker refused the pilot grant successor") {
		t.Fatalf("a successor try begun 21 s before the grant's end and refused as unknown did not stop the session: %v", err)
	}
	f.advance(980)
	f.served("grant-1")
	if next = f.nextTry(); next.replaces != "grant-1" || !next.deadline.Equal(f.second(1000)) {
		t.Fatalf("the successor try 20 s before the end named %q with deadline %s, want grant-1 and the grant's end", next.replaces, next.deadline.Sub(f.start))
	}
	f.answer(next, githubSessionGrant{}, unknown)
	if err := f.refusal(); err != nil {
		t.Fatalf("a successor try begun 20 s before the grant's end and refused as unknown stopped the session: %v", err)
	}
	if !strings.Contains(f.stderr.String(), "could not renew the pilot grant; keeping the current grant until its deadline") {
		t.Fatalf("the refused try near the end was not reported as a failed renewal: %q", f.stderr.String())
	}
	f.advance(999)
	f.served("grant-1")
	f.noTry()
	f.advance(1000)
	got := f.request()
	if next = f.nextTry(); next.replaces != "" {
		t.Fatalf("the try after the end named %q, want a fresh grant", next.replaces)
	}
	f.answer(next, f.grant("grant-2", 1000, 1000), nil)
	if route := <-got; f.grantOf(route) != "grant-2" {
		t.Fatalf("the first request after the end was served with %q, want the fresh grant-2", f.grantOf(route))
	}
}

// TestGitHubSessionRenewalDropsTheAnswerForAReplacedGrant drives the session's renewal with a fake
// clock and a fake broker. A successor try of a grant answers after a fresh grant replaced the
// grant at its end. A refusal of the grant and a transient failure are dropped: neither stops the
// session or holds back the renewal of the fresh grant. A refusal of the enrollment holds for every
// grant and stops the session.
func TestGitHubSessionRenewalDropsTheAnswerForAReplacedGrant(t *testing.T) {
	for _, late := range []struct {
		name  string
		err   error
		stops bool
	}{
		{"unknown grant", &apiError{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "no such grant"}, false},
		{"transient failure", errors.New("the broker is unreachable"), false},
		{"ended enrollment", &apiError{Status: http.StatusForbidden, Code: enrollmentEndedCode, Message: "the enrollment ended"}, true},
	} {
		t.Run(late.name, func(t *testing.T) {
			f := newGitHubSessionRenewalFake(t, "grant-1", 0, 1000)
			f.advance(900)
			f.served("grant-1")
			stale := f.nextTry()
			f.advance(1000)
			got := f.request()
			fresh := f.nextTry()
			if stale.replaces != "grant-1" || fresh.replaces != "" {
				t.Fatalf("the tries named %q and %q, want a successor of grant-1 and a fresh grant", stale.replaces, fresh.replaces)
			}
			fresh.answer <- githubSessionFakeAnswer{grant: f.grant("grant-2", 1000, 1000)}
			if route := <-got; f.grantOf(route) != "grant-2" {
				t.Fatalf("the first request after the end was served with %q, want the fresh grant-2", f.grantOf(route))
			}
			f.answer(stale, githubSessionGrant{}, late.err)
			err, held := f.refusal(), f.renewFailed()
			if late.stops != (err != nil) || !held.IsZero() {
				t.Fatalf("a late %s for the replaced grant: refusal %v, renewal of grant-2 held back %t; want a refusal %t and no hold", late.name, err, !held.IsZero(), late.stops)
			}
			f.served("grant-2")
		})
	}
}

// TestGitHubSessionRenewalStartsNoTryOnceClosed drives the session's renewal with a fake clock and
// a fake broker: once close has begun, or the renewal's context has ended, a request after the
// grant's half-life or after its end starts no try, so none starts while close waits for the tries
// that run.
func TestGitHubSessionRenewalStartsNoTryOnceClosed(t *testing.T) {
	for _, stopped := range []struct {
		name string
		stop func(*githubSessionRenewalFake)
	}{
		{"closed", func(f *githubSessionRenewalFake) { f.renewal.close() }},
		{"context ended", func(f *githubSessionRenewalFake) { f.cancel() }},
	} {
		t.Run(stopped.name, func(t *testing.T) {
			f := newGitHubSessionRenewalFake(t, "grant-1", 0, 1000)
			stopped.stop(f)
			f.advance(500)
			f.renewal.current(context.Background())
			f.noTry()
			f.advance(1000)
			if route := f.renewal.current(context.Background()); route != nil {
				t.Fatal("a request after the grant's end got a route once the renewal stopped")
			}
			f.noTry()
		})
	}
}

// githubSessionRenewalFake runs a githubSessionRenewal on a fake clock against a fake broker. Each
// try for a grant waits until the test answers it, and each route records its grant and whether it
// was closed.
type githubSessionRenewalFake struct {
	t       *testing.T
	start   time.Time
	ctx     context.Context
	cancel  context.CancelFunc
	renewal *githubSessionRenewal
	stderr  bytes.Buffer
	asked   chan githubSessionFakeTry

	clockMu sync.Mutex
	now     time.Time

	routesMu sync.Mutex
	routes   map[*githubSessionRoute]string
	closed   map[string]bool
}

// githubSessionFakeTry is one try for a grant that reached the fake broker: the grant it replaces
// ("" for a fresh grant), its deadline, and where the test sends its answer.
type githubSessionFakeTry struct {
	replaces string
	deadline time.Time
	answer   chan githubSessionFakeAnswer
}

// githubSessionFakeAnswer is the fake broker's answer to one try: a grant or an error.
type githubSessionFakeAnswer struct {
	grant githubSessionGrant
	err   error
}

// newGitHubSessionRenewalFake starts the fake's clock and a renewal holding grant id, issued at
// second issued of the clock, with life seconds to its end.
func newGitHubSessionRenewalFake(t *testing.T, id string, issued, life int) *githubSessionRenewalFake {
	start := time.Now()
	f := &githubSessionRenewalFake{t: t, start: start, now: start, asked: make(chan githubSessionFakeTry, 4),
		routes: make(map[*githubSessionRoute]string), closed: make(map[string]bool)}
	f.ctx, f.cancel = context.WithCancel(context.Background())
	f.renewal = f.renewalOf(f.grant(id, issued, life))
	t.Cleanup(func() {
		f.cancel()
		f.renewal.close()
	})
	return f
}

// renewalOf answers a renewal holding g on the fake's clock, broker and routes.
func (f *githubSessionRenewalFake) renewalOf(g githubSessionGrant) *githubSessionRenewal {
	route, _ := f.open(g)
	return newGitHubSessionRenewal(f.ctx, f.clock, g, route, f.acquire, f.open, &f.stderr)
}

// second is the time n seconds after the fake's clock started.
func (f *githubSessionRenewalFake) second(n int) time.Time {
	return f.start.Add(time.Duration(n) * time.Second)
}

// clock reads the fake's clock.
func (f *githubSessionRenewalFake) clock() time.Time {
	f.clockMu.Lock()
	defer f.clockMu.Unlock()
	return f.now
}

// advance sets the fake's clock to n seconds after its start.
func (f *githubSessionRenewalFake) advance(n int) {
	f.clockMu.Lock()
	defer f.clockMu.Unlock()
	f.now = f.second(n)
}

// grant answers a grant id issued at second issued of the clock, with life seconds to its end.
func (f *githubSessionRenewalFake) grant(id string, issued, life int) githubSessionGrant {
	expires := f.second(issued + life)
	return githubSessionGrant{id: id, issued: f.second(issued), expires: &expires}
}

// acquire hands the try to the test and waits for its answer or for ctx to end.
func (f *githubSessionRenewalFake) acquire(ctx context.Context, replaces string) (githubSessionGrant, error) {
	deadline, _ := ctx.Deadline()
	answer := make(chan githubSessionFakeAnswer, 1)
	f.asked <- githubSessionFakeTry{replaces: replaces, deadline: deadline, answer: answer}
	select {
	case got := <-answer:
		return got.grant, got.err
	case <-ctx.Done():
		return githubSessionGrant{}, ctx.Err()
	}
}

// open answers a route that records g and, when closed, that g's route was closed.
func (f *githubSessionRenewalFake) open(g githubSessionGrant) (*githubSessionRoute, error) {
	route := &githubSessionRoute{Handler: http.NotFoundHandler(), close: func() {
		f.routesMu.Lock()
		defer f.routesMu.Unlock()
		f.closed[g.id] = true
	}}
	f.routesMu.Lock()
	defer f.routesMu.Unlock()
	f.routes[route] = g.id
	return route, nil
}

// grantOf is the id of the grant route serves, "" for no route.
func (f *githubSessionRenewalFake) grantOf(route *githubSessionRoute) string {
	f.routesMu.Lock()
	defer f.routesMu.Unlock()
	return f.routes[route]
}

// routeClosed reports whether the route of grant id was closed.
func (f *githubSessionRenewalFake) routeClosed(id string) bool {
	f.routesMu.Lock()
	defer f.routesMu.Unlock()
	return f.closed[id]
}

// served makes one request and fails the test unless it is served with grant want.
func (f *githubSessionRenewalFake) served(want string) {
	f.t.Helper()
	if got := f.grantOf(f.renewal.current(context.Background())); got != want {
		f.t.Fatalf("a request was served with %q, want %q", got, want)
	}
}

// request makes one request in the background and answers where its route arrives.
func (f *githubSessionRenewalFake) request() <-chan *githubSessionRoute {
	got := make(chan *githubSessionRoute, 1)
	go func() { got <- f.renewal.current(context.Background()) }()
	return got
}

// noTry fails the test if a try for a grant runs or reached the fake broker.
func (f *githubSessionRenewalFake) noTry() {
	f.t.Helper()
	f.renewal.mu.Lock()
	running := f.renewal.renewing || f.renewal.fresh != nil
	f.renewal.mu.Unlock()
	if running || len(f.asked) != 0 {
		f.t.Fatal("a request started a try for a grant")
	}
}

// nextTry waits up to 5 s for the next try that reaches the fake broker.
func (f *githubSessionRenewalFake) nextTry() githubSessionFakeTry {
	f.t.Helper()
	select {
	case next := <-f.asked:
		return next
	case <-time.After(5 * time.Second):
		f.t.Fatal("no try for a grant started")
		return githubSessionFakeTry{}
	}
}

// answer answers next with g or err and waits until no try runs.
func (f *githubSessionRenewalFake) answer(next githubSessionFakeTry, g githubSessionGrant, err error) {
	next.answer <- githubSessionFakeAnswer{grant: g, err: err}
	f.renewal.tries.Wait()
}

// refusal answers the refusal the renewal sent to stop the session, or nil for none.
func (f *githubSessionRenewalFake) refusal() error {
	select {
	case err := <-f.renewal.refused:
		return err
	default:
		return nil
	}
}

// renewFailed answers when the renewal last counted a successor try of its grant as failed.
func (f *githubSessionRenewalFake) renewFailed() time.Time {
	f.renewal.mu.Lock()
	defer f.renewal.mu.Unlock()
	return f.renewal.renewFailed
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
	return startGitHubSessionWith(t, false, broker, keyDir, fixture, dir, profile, extraEnv...)
}

func startGitHubSessionWith(t *testing.T, underOmp bool, broker, keyDir, fixture, dir, profile string, extraEnv ...string) (*exec.Cmd, *os.File, *os.File, *bytes.Buffer) {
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
	var program string
	var words []string
	if githubSessionTestAncestorOwner(fixture) != nil {
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		program, words = self, append([]string{githubSessionSandboxChild, fixture}, args...)
	} else {
		program, words = buildAgentSecrets(t), append([]string{"github-session"}, args...)
	}
	if underOmp {
		program, words = ompShell(t), append([]string{"-c", githubSessionUnderOmp, "omp", program}, words...)
	}
	cmd := exec.CommandContext(ctx, program, words...)
	if underOmp {
		cmd.WaitDelay = 5 * time.Second
	}
	cmd.Env = append(cmd.Environ(), "HOME="+t.TempDir(), "AGENT_SECRETS_URL="+broker, "AGENT_SECRETS_KEY_DIR="+keyDir)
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

// githubSessionUnderOmp is the script the shell named omp runs: it starts the relay as its child
// with its own standard input, closes its copy of the ready descriptor so that the relay alone
// holds it, and waits for the relay and exits with its status.
const githubSessionUnderOmp = `exec 4<&0; "$@" <&4 4<&- & exec 3>&- 4<&-; wait $!`

func socketGitHubSessionClient(dir string) *http.Client {
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(dir, "github.sock"))
		},
	}}
}

const githubSessionStandInGrant = "22222222-2222-4222-8222-222222222222"

// githubSessionStandIn is a broker that grants the relay a release through an Airlock proxy
// stand-in, and that proxy, which refuses every CONNECT. It keeps the session_id of each request
// as its JSON bytes, and the Proxy-Authorization of each CONNECT.
type githubSessionStandIn struct {
	broker   *httptest.Server
	proxy    net.Listener
	password string

	mu       sync.Mutex
	calls    []string
	sessions []string
	auths    []string
}

func newGitHubSessionStandIn(t *testing.T) *githubSessionStandIn {
	t.Helper()
	authority, err := proxyrulestest.NewAuthority("stand-in airlock of github-session")
	if err != nil {
		t.Fatal(err)
	}
	locations, err := record.TargetLocations([]string{"PILOT_READ"}, []string{"example-org/example-repo"})
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proxy.Close() })
	s := &githubSessionStandIn{proxy: proxy, password: capturePlaceholder(1)}
	go func() {
		for {
			conn, err := proxy.Accept()
			if err != nil {
				return
			}
			request, err := http.ReadRequest(bufio.NewReader(conn))
			if err == nil {
				s.mu.Lock()
				s.auths = append(s.auths, request.Header.Get("Proxy-Authorization"))
				s.mu.Unlock()
			}
			_, _ = io.WriteString(conn, "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
			_ = conn.Close()
		}
	}()
	s.broker = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.calls = append(s.calls, r.Method+" "+r.URL.Path)
		s.mu.Unlock()
		switch r.Method + " " + r.URL.Path {
		case "POST /v1/requests":
			var body struct {
				SessionID json.RawMessage `json:"session_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			s.mu.Lock()
			s.sessions = append(s.sessions, string(body.SessionID))
			s.mu.Unlock()
			writeJSON(w, map[string]any{"request_id": "pilot-request", "state": "granted", "grant_id": githubSessionStandInGrant})
		case "POST /v1/grants/" + githubSessionStandInGrant + "/values":
			writeJSON(w, GrantValues{Values: map[string]string{}, Locations: locations, Airlock: &AirlockRelease{
				ProxyURL: "http://" + proxy.Addr().String(), CACertificate: string(authority.CertificatePEM()), ProxyPassword: s.password,
				Names: map[string]AirlockName{"PILOT_READ": {Value: s.password, Slots: map[string]string{"value": s.password}, Hosts: []string{githubSessionAPI}}},
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.broker.Close)
	return s
}

func (s *githubSessionStandIn) take() (calls, sessions, auths []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	calls, sessions, auths = s.calls, s.sessions, s.auths
	s.calls, s.sessions, s.auths = nil, nil, nil
	return calls, sessions, auths
}

// readThroughGitHubSession starts a relay with env, under a process named omp when underOmp,
// sends one read through its socket, which reaches the proxy stand-in, and stops it. It returns
// the session_id bytes of each broker request and the proxy user of each CONNECT.
func readThroughGitHubSession(t *testing.T, s *githubSessionStandIn, underOmp bool, env ...string) (sessions, users []string) {
	t.Helper()
	dir := githubSessionTestDir(t)
	cmd, ready, stop, diagnostics := startGitHubSessionWith(t, underOmp, s.broker.URL, newKeyDir(t), dir, dir, "PILOT_READ", env...)
	if line, err := io.ReadAll(ready); err != nil || string(line) != "ready\n" {
		_ = stop.Close()
		_ = cmd.Wait()
		t.Fatalf("not ready: %q, %v: %s", line, err, diagnostics)
	}
	hosts, err := os.ReadFile(filepath.Join(dir, "hosts.yml"))
	if err != nil {
		t.Fatal(err)
	}
	_, sentinel, ok := strings.Cut(string(hosts), "oauth_token: ")
	if !ok {
		t.Fatal("the CLI config has no sentinel")
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+githubSessionAPI+"/repos/example-org/example-repo", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "token "+strings.TrimSpace(sentinel))
	answer, err := socketGitHubSessionClient(dir).Do(request)
	if err != nil {
		t.Fatalf("read through the relay: %v", err)
	}
	answer.Body.Close()
	if answer.StatusCode != http.StatusBadGateway {
		t.Fatalf("a read the proxy refused: HTTP %d, want 502", answer.StatusCode)
	}
	if err := stop.Close(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("close the relay: %v: %s", err, diagnostics)
	}
	_, sessions, auths := s.take()
	for _, auth := range auths {
		encoded, basic := strings.CutPrefix(auth, "Basic ")
		credential, err := base64.StdEncoding.DecodeString(encoded)
		user, password, paired := strings.Cut(string(credential), ":")
		if !basic || err != nil || !paired || password != s.password {
			t.Fatal("a CONNECT did not carry the release's proxy password")
		}
		users = append(users, user)
	}
	return sessions, users
}

func TestGitHubSessionNamesThePredicatesSessionToTheBrokerAndTheProxy(t *testing.T) {
	if d := agentsession.Detect(func(string) (string, bool) { return "", false }, agentsession.ProcessAncestry); d.Harness != "" {
		t.Skipf("this test runs under %s (pid %d), so no child of it is outside every harness", d.Harness, d.HarnessPID)
	}
	inherited := []string{"OMP_SESSION_ID=" + sessionA, "DISPATCH_SESSION_ID=" + sessionB, "OMPCODE=1"}
	for _, c := range []struct {
		name          string
		underOmp      bool
		env           []string
		socketSession string
		want          string
	}{
		{name: "under a harness with a session", underOmp: true, env: inherited, want: sessionA},
		{name: "under a harness with no session variable", underOmp: true, env: []string{"OMPCODE=1"}},
		{name: "outside every harness with session variables", env: inherited},
		{name: "with a socket that names the session", underOmp: true, env: inherited, socketSession: sessionC, want: sessionC},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			env := c.env
			if c.socketSession != "" {
				socket := agentsockettest.New(t)
				socket.Script(http.MethodGet, "/session", agentsockettest.Session(c.socketSession, ""))
				env = append(slices.Clone(env), "ENVOY_AGENT_SOCKET="+socket.Path)
			}
			sessions, users := readThroughGitHubSession(t, newGitHubSessionStandIn(t), c.underOmp, env...)
			wantSession := "null"
			if c.want != "" {
				wantSession = `"` + c.want + `"`
			}
			if !slices.Equal(sessions, []string{wantSession}) {
				t.Errorf("the broker took requests whose session_id was %q, want one with %s", sessions, wantSession)
			}
			if len(users) != 1 {
				t.Fatalf("the proxy took %d CONNECTs, want one", len(users))
			}
			requireAirlockCaller(t, users[0], c.want)
		})
	}
}

// Spec R7: no case stops a cipher command. A socket that refuses with no_session, or answers a
// session that is not a UUID, names no session in the relay's broker request and at the proxy,
// and the relay goes on; no session variable stands in for the socket. The control: a socket
// that names session C gives C.
func TestGitHubSessionWithASocketThatNamesNoSessionGoesOnWithNoSession(t *testing.T) {
	t.Parallel()
	s := newGitHubSessionStandIn(t)
	for _, c := range []struct {
		name   string
		answer agentsockettest.Answer
		want   string
	}{
		{"a socket that refuses with no_session", agentsockettest.FirstBindingStarts()[0], ""},
		{"a socket whose session is not a UUID", agentsockettest.Session("bad-session", ""), ""},
		{"the control, a socket that names session C", agentsockettest.Session(sessionC, ""), sessionC},
	} {
		t.Run(c.name, func(t *testing.T) {
			socket := agentsockettest.New(t)
			socket.Script(http.MethodGet, "/session", c.answer)
			sessions, users := readThroughGitHubSession(t, s, true, "ENVOY_AGENT_SOCKET="+socket.Path, "OMP_SESSION_ID="+sessionA, "DISPATCH_SESSION_ID="+sessionB)
			wantSession := "null"
			if c.want != "" {
				wantSession = `"` + c.want + `"`
			}
			if !slices.Equal(sessions, []string{wantSession}) {
				t.Errorf("the broker took requests whose session_id was %q, want one with %s", sessions, wantSession)
			}
			if len(users) != 1 {
				t.Fatalf("the proxy took %d CONNECTs, want one", len(users))
			}
			requireAirlockCaller(t, users[0], c.want)
			if got := socket.Requests(); len(got) != 1 || got[0].Method != http.MethodGet || got[0].Path != "/session" {
				t.Errorf("socket requests %+v, want one GET /session", got)
			}
		})
	}
}
