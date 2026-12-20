// packages/envoy/cmd/cipher/gh_test.go
//
// agent-secrets gh, the one step between an agent session's gh and cipher, run as the built binary
// against ghStandIn, a broker that grants each request at once and releases each grant behind the
// airlock, with a fake gh (newFakeGh) that records how it was run. Nothing here holds a credential:
// each placeholder is the stand-in's own, and every proxy URL is built from its parts, since the
// push leak check refuses a URL literal that carries a credential.
package main

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/net/http/httpproxy"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/helper"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/shellword"
	"github.com/sjawhar/envoy/internal/testwait"
)

// ghTestSession is the agent session every call here runs for (OMP_SESSION_ID).
const ghTestSession = "00000000-0000-4000-8000-000000000001"

// ghTestProfiles are the two routed profiles each call here holds one grant of, as
// CIPHER_GH_PROFILES names them on an agent machine, in an order that is not sorted.
var ghTestProfiles = []string{"GITHUB_ROUTED_TEST", "GITHUB_PUBLIC_TEST"}

// ghHeldFileOf is the file the held release of ghTestProfiles is kept in under the key dir for a
// session of enrollment: the sorted names joined by "+", and the first 6 bytes of the
// enrollment's SHA-256, as holdGhGrant names it.
func ghHeldFileOf(enrollment string) string {
	session := sha256.Sum256([]byte(enrollment))
	return "held/GITHUB_PUBLIC_TEST+GITHUB_ROUTED_TEST." + hex.EncodeToString(session[:6]) + ".json"
}

// ghTestHeldFile is that file for the enrollment newKeyDir writes.
var ghTestHeldFile = ghHeldFileOf(testEnrollmentID)

// ghTestProxyHost is the airlock proxy the stand-in names in each release.
const ghTestProxyHost = "airlock.gh-test.example:3128"

// ghTestBoundHosts are the hosts each routed profile's airlock entry binds.
var ghTestBoundHosts = []string{"api.github.com", "github.com", "uploads.github.com"}

// ghStandIn is the broker of these tests. It grants each POST /v1/requests at once, with grant
// grant-<n> of request req-<n>, its lifetime the one the request signed, and its end that lifetime
// from now or the next of lifetimes where a test set one; it refuses a successor of a grant it does
// not hold live NOT_FOUND, as the broker does. Each grant's release holds every name behind the
// airlock, each with a placeholder of its own, and the proxy password is the placeholder of the
// first name in sorted order (requests.proxyPassword). It records each call and each ask.
type ghStandIn struct {
	srv *httptest.Server

	mu        sync.Mutex
	proxyURL  string
	caPEM     string
	asks      []ghAsk
	calls     []string
	grants    map[string]*ghGrant
	lifetimes []time.Duration
	askDelay  time.Duration
	// successorAnswer is how the stand-in answers every successor ask: "" grants it,
	// ghSuccessorNotLater refuses it as a broker whose policy caps the grant's lifetime does,
	// ghSuccessorError fails it (500), and ghSuccessorPending leaves it waiting for a person.
	successorAnswer string
	// noPassword and noHosts take the proxy password, or every name's bound hosts, out of each
	// release.
	noPassword, noHosts bool
	// dormant are the enrollments whose grants the broker no longer lists as theirs, as a
	// dormant enrollment's are: its grants stay unrevoked, and the airlock refuses each call
	// under them.
	dormant map[string]bool
}

// The stand-in's answers to a successor ask, beside granting it (ghStandIn.successorAnswer).
const (
	ghSuccessorNotLater = "SUCCESSOR_NOT_LATER"
	ghSuccessorError    = "a broker error"
	ghSuccessorPending  = "a successor waiting for a person"
)

// ghAsk is one POST /v1/requests as the stand-in read it.
type ghAsk struct {
	names, locations []string
	lifetime         *int
	replaces         *string
}

// ghGrant is one grant the stand-in made.
type ghGrant struct {
	request, password string
	names, locations  []string
	expires           time.Time
	revoked           bool
	// enrollment is the session the grant was made for, as the ask's proof named it.
	enrollment string
}

func newGhStandIn(t *testing.T) *ghStandIn {
	t.Helper()
	s := &ghStandIn{proxyURL: "http://" + ghTestProxyHost, caPEM: testAirlockCertificate, grants: map[string]*ghGrant{}, dormant: map[string]bool{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/requests", s.ask)
	mux.HandleFunc("GET /v1/requests/{id}", s.status)
	mux.HandleFunc("POST /v1/grants/{id}/values", s.values)
	mux.HandleFunc("GET /v1/settings", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, fakeSettings) })
	mux.HandleFunc("GET /v1/enrollments/self", s.self)
	s.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.calls = append(s.calls, r.Method+" "+r.URL.Path)
		s.mu.Unlock()
		mux.ServeHTTP(w, r)
	}))
	s.srv.Start()
	t.Cleanup(s.srv.Close)
	return s
}

// URL is the stand-in's address, which a call names as AGENT_SECRETS_URL.
func (s *ghStandIn) URL() string { return s.srv.URL }

// ghPlaceholderOf is the placeholder grant number n holds for name.
func ghPlaceholderOf(n int, name string) string {
	return cipheraddr.PlaceholderPrefix + "gh-test-grant-" + strconv.Itoa(n) + "-" + strings.ToLower(name)
}

func (s *ghStandIn) ask(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Request  string  `json:"request"`
		Replaces *string `json:"replaces"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	object, err := record.VerifyRequestObject(body.Request, s.srv.URL, time.Minute, time.Now())
	if err != nil || len(object.Details) == 0 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	var names []string
	secrets := []map[string]string{}
	for _, detail := range object.Details {
		names = append(names, detail.Identifier)
		secrets = append(secrets, map[string]string{"name": detail.Identifier, "decision": "automatic"})
	}
	s.mu.Lock()
	delay := s.askDelay
	s.mu.Unlock()
	time.Sleep(delay)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asks = append(s.asks, ghAsk{names: names, locations: object.Details[0].Locations, lifetime: object.LifetimeSeconds, replaces: body.Replaces})
	if body.Replaces != nil && s.successorAnswer != "" {
		w.Header().Set("Content-Type", "application/json")
		switch s.successorAnswer {
		case ghSuccessorNotLater:
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"code":"SUCCESSOR_NOT_LATER","error":"no successor would end later than the grant it replaces"}`))
		case ghSuccessorError:
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"code":"INTERNAL","error":"the stand-in failed"}`))
		default:
			writeJSON(w, map[string]any{
				"request_id": "req-pending-" + strconv.Itoa(len(s.asks)), "state": "pending", "secrets": secrets, "grant_id": nil,
				"record_id": nil, "approver": nil, "lifetime_seconds": object.LifetimeSeconds,
			})
		}
		return
	}
	if body.Replaces != nil {
		if replaced := s.grants[*body.Replaces]; replaced == nil || replaced.revoked || !replaced.expires.After(time.Now()) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"NOT_FOUND","error":"no such grant"}`))
			return
		}
	}
	n := len(s.grants) + 1
	lifetime := 12 * time.Hour
	if object.LifetimeSeconds != nil {
		lifetime = time.Duration(*object.LifetimeSeconds) * time.Second
	}
	if len(s.lifetimes) > 0 {
		lifetime, s.lifetimes = s.lifetimes[0], s.lifetimes[1:]
	}
	sorted := slices.Sorted(slices.Values(names))
	id, request := "grant-"+strconv.Itoa(n), "req-"+strconv.Itoa(n)
	s.grants[id] = &ghGrant{request: request, password: ghPlaceholderOf(n, sorted[0]), names: sorted, locations: object.Details[0].Locations, expires: time.Now().Add(lifetime), enrollment: askingEnrollment(r)}
	writeJSON(w, map[string]any{
		"request_id": request, "state": "granted", "secrets": secrets, "grant_id": id,
		"record_id": nil, "approver": nil, "lifetime_seconds": object.LifetimeSeconds,
	})
}

// askingEnrollment is the enrollment the call's proof names (its eid claim), read without
// verifying the signature and without failing the test for a call that carries none: the stand-in
// verifies no proof, and this is how it tells one session from another.
func askingEnrollment(r *http.Request) string {
	parts := strings.Split(r.Header.Get("Proof"), ".")
	if len(parts) != 3 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		EnrollmentID string `json:"eid"`
	}
	if json.Unmarshal(payload, &claims) != nil {
		return ""
	}
	return claims.EnrollmentID
}

// self answers GET /v1/enrollments/self with the caller's own live grants: every grant this
// enrollment holds that is neither revoked nor ended, and none at all while the enrollment is
// dormant, as a broker answers one whose enrollment has ended.
func (s *ghStandIn) self(w http.ResponseWriter, r *http.Request) {
	enrollment := askingEnrollment(r)
	s.mu.Lock()
	defer s.mu.Unlock()
	grants := []map[string]any{}
	if !s.dormant[enrollment] {
		for id, grant := range s.grants {
			if grant.enrollment == enrollment && !grant.revoked && grant.expires.After(time.Now()) {
				grants = append(grants, map[string]any{"grant_id": id, "request_id": grant.request, "approver": nil, "expires_at": grant.expires})
			}
		}
	}
	writeJSON(w, map[string]any{
		"enrollment_id": enrollment, "kind": "session", "operator": nil,
		"lease_expires_at": time.Now().Add(time.Hour), "grants": grants, "projects": []string{},
	})
}

func (s *ghStandIn) status(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, grant := range s.grants {
		if grant.request != r.PathValue("id") {
			continue
		}
		var live any
		if !grant.revoked {
			live = id
		}
		writeJSON(w, map[string]any{"state": "granted", "grant_id": live, "record_id": nil, "approver": nil, "decided_at": nil, "decision": nil})
		return
	}
	w.WriteHeader(http.StatusNotFound)
}

func (s *ghStandIn) values(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := r.PathValue("id")
	grant := s.grants[id]
	if grant == nil || grant.revoked {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":"NOT_FOUND","error":"no such grant"}`))
		return
	}
	n, _ := strconv.Atoi(strings.TrimPrefix(id, "grant-"))
	hosts, password := ghTestBoundHosts, grant.password
	if s.noHosts {
		hosts = nil
	}
	if s.noPassword {
		password = ""
	}
	names := map[string]any{}
	for _, name := range grant.names {
		placeholder := ghPlaceholderOf(n, name)
		names[name] = map[string]any{"value": placeholder, "slots": map[string]string{"value": placeholder}, "hosts": hosts}
	}
	writeJSON(w, map[string]any{
		"values": map[string]string{}, "expires_at": grant.expires, "locations": grant.locations,
		"airlock": map[string]any{"proxy_url": s.proxyURL, "ca_certificate": s.caPEM, "proxy_password": password, "names": names},
	})
}

// revoke ends grant id, as a person or the broker ending it does.
func (s *ghStandIn) revoke(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.grants[id].revoked = true
}

// set runs change on s under its lock, which each handler reads s's settings under: the server
// takes calls from newGhStandIn on, so a test sets them through set.
func (s *ghStandIn) set(change func(s *ghStandIn)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(s)
}

// passwordOf is the proxy password of grant id: the placeholder the step gives gh as GH_TOKEN.
func (s *ghStandIn) passwordOf(t *testing.T, id string) string {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	grant := s.grants[id]
	if grant == nil {
		t.Fatalf("the stand-in made no grant %s", id)
	}
	return grant.password
}

// recorded is every ask and every call the stand-in took so far.
func (s *ghStandIn) recorded() ([]ghAsk, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.asks), slices.Clone(s.calls)
}

// fakeGh is a gh that records each run of it: a directory under dir per run, holding the run's
// arguments and environment, NUL-separated, and its pid, and the run's directory as one line of
// dir/log, in the order the runs started. It answers `auth token` and `auth git-credential` as gh
// does under GH_TOKEN or GITHUB_TOKEN, printing that token, and runs FAKE_GH_MODE's behaviour
// (fakeGhScript).
type fakeGh struct {
	path, dir string
}

// fakeGhScript is the fake gh. Its modes:
//   - proxyconnect: the first run fails as gh does when the proxy refuses its connection, writing
//     nothing to stdout; a later run prints a repository.
//   - written-then-proxyconnect: as proxyconnect, but the first run writes to stdout first.
//   - other-failure: every run fails with an answer of GitHub's, not a proxy's refusal.
//   - sleep: records that it started, and sleeps on as gh itself, ending as a signal ends it.
//   - trap: records that it started, and on SIGTERM records the signal and exits 7.
//   - git-credential: runs git's credential fill with gh's own helper, `"$GH_PATH" auth
//     git-credential`, as gh does for the git it starts, and git's read of the proxy git sends
//     github.com's requests through, recording each one's output and exit.
//   - git-reads: the git reads gh makes of the checked-out branch, and one git call the jj step's
//     git wrapper passes through, each one's output recorded.
const fakeGhScript = `#!/bin/sh
run=$(mktemp -d "$FAKE_GH_DIR/run.XXXXXX") || exit 99
printf '%s\n' "$$" > "$run/pid"
for arg in "$@"; do printf '%s\0' "$arg"; done > "$run/args"
env -0 > "$run/env"
printf '%s\n' "$run" >> "$FAKE_GH_DIR/log"
n=$(wc -l < "$FAKE_GH_DIR/log")
case "$1 $2" in
'auth token') printf '%s\n' "${GH_TOKEN:-$GITHUB_TOKEN}"; exit 0 ;;
'auth git-credential') cat > /dev/null; printf 'protocol=https\nhost=github.com\nusername=x-access-token\npassword=%s\n' "${GH_TOKEN:-$GITHUB_TOKEN}"; exit 0 ;;
esac
case "$FAKE_GH_MODE" in
proxyconnect)
	if [ "$n" -eq 1 ]; then
		echo 'Get "https://api.github.com/repos/acme/a": proxyconnect tcp: dial tcp 127.0.0.1:1: connect: connection refused' >&2
		exit 1
	fi
	echo '{"full_name":"acme/a"}' ;;
written-then-proxyconnect)
	if [ "$n" -eq 1 ]; then
		echo partial
		echo 'Get "https://api.github.com/repos/acme/a": proxyconnect tcp: read tcp 127.0.0.1:2->127.0.0.1:1: read: connection reset by peer' >&2
		exit 1
	fi
	echo second ;;
other-failure)
	echo 'HTTP 502: Bad Gateway (https://api.github.com/repos/acme/a)' >&2
	exit 1 ;;
sleep)
	echo started >> "$FAKE_GH_DIR/signals"
	exec sleep 300 ;;
trap)
	trap 'kill "$child" 2>/dev/null; echo term >> "$FAKE_GH_DIR/signals"; exit 7' TERM
	sleep 300 &
	child=$!
	echo started >> "$FAKE_GH_DIR/signals"
	wait ;;
git-credential)
	printf 'protocol=https\nhost=github.com\n\n' | git -c credential.helper= -c 'credential.helper=!"$GH_PATH" auth git-credential' credential fill > "$FAKE_GH_DIR/git-credential.out" 2> "$FAKE_GH_DIR/git-credential.err"
	echo "$?" > "$FAKE_GH_DIR/git-credential.exit"
	git config --get-urlmatch http.proxy https://github.com/ > "$FAKE_GH_DIR/git-proxy.out" 2> "$FAKE_GH_DIR/git-proxy.err"
	echo "$?" > "$FAKE_GH_DIR/git-proxy.exit" ;;
git-reads)
	for read in 'symbolic-ref HEAD' 'symbolic-ref --short HEAD' 'rev-parse --abbrev-ref HEAD' 'branch --show-current' 'rev-parse --is-inside-work-tree'; do
		printf '%s=%s\n' "$read" "$(git $read 2>&1)" >> "$FAKE_GH_DIR/git-reads"
	done ;;
esac
exit 0
`

func newFakeGh(t *testing.T) *fakeGh {
	t.Helper()
	f := &fakeGh{path: filepath.Join(t.TempDir(), "gh"), dir: t.TempDir()}
	if err := os.WriteFile(f.path, []byte(fakeGhScript), 0o755); err != nil {
		t.Fatal(err)
	}
	return f
}

// ghRun is one run of the fake gh.
type ghRun struct {
	args []string
	env  map[string]string
	pid  int
}

// runs is each run of the fake gh so far, in the order they started.
func (f *fakeGh) runs(t *testing.T) []ghRun {
	t.Helper()
	log, err := os.ReadFile(filepath.Join(f.dir, "log"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var runs []ghRun
	for dir := range strings.Lines(string(log)) {
		dir = strings.TrimSuffix(dir, "\n")
		args, _ := os.ReadFile(filepath.Join(dir, "args"))
		env, _ := os.ReadFile(filepath.Join(dir, "env"))
		pid, _ := os.ReadFile(filepath.Join(dir, "pid"))
		run := ghRun{env: map[string]string{}}
		if len(args) > 0 {
			run.args = strings.Split(strings.TrimSuffix(string(args), "\x00"), "\x00")
		}
		for entry := range strings.SplitSeq(string(env), "\x00") {
			if key, value, ok := strings.Cut(entry, "="); ok {
				run.env[key] = value
			}
		}
		run.pid, _ = strconv.Atoi(strings.TrimSpace(string(pid)))
		runs = append(runs, run)
	}
	return runs
}

// file is the text the fake gh wrote to name under its directory, "" where it wrote none.
func (f *fakeGh) file(name string) string {
	data, _ := os.ReadFile(filepath.Join(f.dir, name))
	return string(data)
}

// ghStepArgs is `agent-secrets gh` with f as the real gh, ghPath as --gh-path and profiles as
// --profiles where any are given, running gh with words.
func ghStepArgs(f *fakeGh, ghPath string, profiles []string, words ...string) []string {
	args := []string{"gh"}
	if len(profiles) > 0 {
		args = append(args, "--profiles", strings.Join(profiles, ","))
	}
	return append(append(args, "--real-gh", f.path, "--gh-path", ghPath, "--"), words...)
}

// ghStepEnv is the environment every call here adds: the fake gh's directory and mode, the session
// it runs for, and none of the variables a step reads from the machine running the tests, which a
// row sets where it needs one.
func ghStepEnv(f *fakeGh, mode string, extra ...string) []string {
	return append([]string{
		"FAKE_GH_DIR=" + f.dir, "FAKE_GH_MODE=" + mode,
		"OMP_SESSION_ID=" + ghTestSession, "ENVOY_SESSION_ID=", "CLAUDE_CODE_SESSION_ID=", "CODEX_THREAD_ID=",
		"GH_TOKEN=", "GITHUB_TOKEN=", "CIPHER_GH_PROFILES=", "CIPHER_GH_TARGETS=",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0",
	}, extra...)
}

// ghShellOwn are the variables the comparison below leaves out: those a shell sets for itself,
// which the fake gh's record holds whatever the step gave it, and the step's own depth count,
// which every call adds to the gh it runs and which each test that cares asserts by name
// (requireGhDepth).
var ghShellOwn = map[string]bool{"PWD": true, "OLDPWD": true, "SHLVL": true, "_": true, ghDepthVar: true}

// requireGhDepth fails t unless the run was told it is depth deep.
func requireGhDepth(t *testing.T, run ghRun, depth string) {
	t.Helper()
	if got := run.env[ghDepthVar]; got != depth {
		t.Errorf("gh was told %s=%q, want %q", ghDepthVar, got, depth)
	}
}

// shellName is the shape of a variable's name a shell keeps in the environment it hands on. The
// fake gh, a shell script, records no other: Bazel's test environment exports a bash function as
// BASH_FUNC_rlocation%%, which reaches gh but never the fake gh's record.
var shellName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// envOf is the environment a process started with env holds: the last entry of each name wins, as
// execve's reading does.
func envOf(env []string) map[string]string {
	held := map[string]string{}
	for _, entry := range env {
		if key, value, ok := strings.Cut(entry, "="); ok {
			held[key] = value
		}
	}
	return held
}

// envChanges is each variable whose value differs between given, the environment the step was
// started with, and got, gh's, or that one of them lacks, as "NAME: given -> got", with "unset"
// for a variable one lacks; the shell's own are left out.
func envChanges(given []string, got map[string]string) []string {
	want := envOf(given)
	var changes []string
	keys := map[string]bool{}
	for key := range want {
		keys[key] = true
	}
	for key := range got {
		keys[key] = true
	}
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		if ghShellOwn[key] || !shellName.MatchString(key) {
			continue
		}
		before, had := want[key]
		after, has := got[key]
		if had == has && before == after {
			continue
		}
		show := func(value string, set bool) string {
			if !set {
				return "unset"
			}
			return strconv.Quote(value)
		}
		changes = append(changes, key+": "+show(before, had)+" -> "+show(after, has))
	}
	return changes
}

// airlockProxyOf is a proxy URL to the stand-in's proxy whose user is user and whose password is
// password.
func airlockProxyOf(user, password string) string {
	return (&url.URL{Scheme: "http", Host: ghTestProxyHost, User: url.UserPassword(user, password)}).String()
}

// invocationShape is the invocation part of a proxy user the step writes: 16 lowercase hex.
var invocationShape = regexp.MustCompile(`^[0-9a-f]{16}$`)

// requireStepProxyUser fails t unless proxy names the stand-in's proxy with password and the user
// the step writes for this session and machine, and answers its invocation part.
func requireStepProxyUser(t *testing.T, proxy, password string) string {
	t.Helper()
	parsed, err := url.Parse(proxy)
	if err != nil || parsed.User == nil {
		t.Fatalf("the proxy %q is no URL with a credential: %v", proxy, err)
	}
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	got, _ := parsed.User.Password()
	parts := strings.Split(parsed.User.Username(), "+")
	if parsed.Host != ghTestProxyHost || got != password || len(parts) != 4 || parts[0] != cipheraddr.AirlockProxyUser ||
		parts[1] != ghTestSession || parts[2] != host || !invocationShape.MatchString(parts[3]) {
		t.Fatalf("the proxy's host is %q, its user %q and its password the right one: %v; want %s, %s+%s+%s+<16 hex> and the grant's placeholder",
			parsed.Host, parsed.User.Username(), got == password, ghTestProxyHost, cipheraddr.AirlockProxyUser, ghTestSession, host)
	}
	return parts[3]
}

// asksOnly is the asks the stand-in took, failing t unless it took n.
func (s *ghStandIn) asksOnly(t *testing.T, n int) []ghAsk {
	t.Helper()
	asks, calls := s.recorded()
	if len(asks) != n {
		t.Fatalf("the broker took %d asks (calls %q), want %d", len(asks), calls, n)
	}
	return asks
}

// runGhStep runs `agent-secrets gh` with args against broker from keyDir, failing t unless it
// exits want, and answers its stdout and stderr.
func runGhStep(t *testing.T, binary, broker, keyDir string, env []string, want int, args ...string) (string, string) {
	t.Helper()
	stdout, stderr, exit := runAgentSecrets(t, binary, broker, keyDir, env, args...)
	if exit != want {
		t.Fatalf("agent-secrets %q: exit %d, stdout %q, stderr %q; want exit %d", args, exit, stdout, stderr, want)
	}
	return stdout, stderr
}

// TestFirstCallReleasesOnceAndLaterCallsReadTheHeldRelease: three calls of one session hold one
// grant: the first asks the broker for the profiles, sorted, for 12 hours, and the next two read
// the held release from the key dir, mode 0600, and ask nothing; each runs gh with GH_TOKEN the
// grant's placeholder, which is its proxy password.
func TestFirstCallReleasesOnceAndLaterCallsReadTheHeldRelease(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	for range 3 {
		runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, ""), 0, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
	}
	asks := broker.asksOnly(t, 1)
	if want := slices.Sorted(slices.Values(ghTestProfiles)); !slices.Equal(asks[0].names, want) || asks[0].lifetime == nil || *asks[0].lifetime != 12*3600 || asks[0].replaces != nil {
		t.Errorf("the ask named %q for %v seconds, replacing %v; want %q for 43200 seconds, replacing nothing", asks[0].names, asks[0].lifetime, asks[0].replaces, want)
	}
	placeholder := broker.passwordOf(t, "grant-1")
	runs := gh.runs(t)
	if len(runs) != 3 {
		t.Fatalf("gh ran %d times, want 3", len(runs))
	}
	for i, run := range runs {
		if run.env["GH_TOKEN"] != placeholder {
			t.Errorf("run %d: GH_TOKEN is not the grant's placeholder", i+1)
		}
	}
	info, err := os.Stat(filepath.Join(keyDir, ghTestHeldFile))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the held release %s: %v, mode %v; want a file of mode 0600", ghTestHeldFile, err, info)
	}
}

// TestAuthVerbsRunUntouched: gh's auth verbs run with the caller's environment as it is, with no
// token and no proxy added, and the broker is asked nothing.
func TestAuthVerbsRunUntouched(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t)
	for _, words := range [][]string{{"auth", "token"}, {"auth", "status"}, {"auth", "git-credential", "get"}} {
		gh := newFakeGh(t)
		c := startAgentSecrets(t, binary, broker.URL(), keyDir, ghStepEnv(gh, ""), ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, words...)...)
		if exit := c.end(t); exit != 0 {
			t.Fatalf("%q: exit %d, stderr %q; want 0", words, exit, c.stderr.String())
		}
		runs := gh.runs(t)
		if len(runs) != 1 || !slices.Equal(runs[0].args, words) {
			var args [][]string
			for _, run := range runs {
				args = append(args, run.args)
			}
			t.Fatalf("%q: gh ran with %q; want once with the same words", words, args)
		}
		if changes := envChanges(c.cmd.Env, runs[0].env); len(changes) != 0 {
			t.Errorf("%q: gh's environment differs from the caller's: %q", words, changes)
		}
		requireGhDepth(t, runs[0], "1")
	}
	if _, calls := broker.recorded(); len(calls) != 0 {
		t.Errorf("the auth verbs asked the broker %q, want nothing", calls)
	}
}

// TestCallersPlaceholderIsKept: a caller inside its own agent-secrets run, whose GH_TOKEN is that
// run's placeholder and whose HTTPS_PROXY names the airlock with it as password, keeps its token,
// its grant and its proxy: gh gets the same token and proxy password, with the proxy's user naming
// the session, the machine and the invocation, and nothing else of the environment changes. The
// broker is asked nothing.
func TestCallersPlaceholderIsKept(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	const placeholder = cipheraddr.PlaceholderPrefix + "callers-own-run"
	proxy := airlockProxyOf(cipheraddr.AirlockProxyUser, placeholder)
	c := startAgentSecrets(t, binary, broker.URL(), keyDir,
		ghStepEnv(gh, "", "GH_TOKEN="+placeholder, "HTTPS_PROXY="+proxy, "https_proxy="+proxy, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=core.callers", "GIT_CONFIG_VALUE_0=own"),
		ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
	if exit := c.end(t); exit != 0 {
		t.Fatalf("exit %d, stderr %q; want 0", exit, c.stderr.String())
	}
	runs := gh.runs(t)
	if len(runs) != 1 {
		t.Fatalf("gh ran %d times, want once", len(runs))
	}
	env := runs[0].env
	if env["GH_TOKEN"] != placeholder {
		t.Errorf("gh's GH_TOKEN is not the caller's placeholder")
	}
	upper := requireStepProxyUser(t, env["HTTPS_PROXY"], placeholder)
	if lower := requireStepProxyUser(t, env["https_proxy"], placeholder); lower != upper {
		t.Errorf("HTTPS_PROXY's invocation %s and https_proxy's %s differ, want one invocation", upper, lower)
	}
	var others []string
	for _, change := range envChanges(c.cmd.Env, env) {
		if !strings.HasPrefix(change, "HTTPS_PROXY:") && !strings.HasPrefix(change, "https_proxy:") {
			others = append(others, change)
		}
	}
	if len(others) != 0 {
		t.Errorf("gh's environment changed beyond the proxy's user: %q", others)
	}
	requireGhDepth(t, runs[0], "1")
	if _, calls := broker.recorded(); len(calls) != 0 {
		t.Errorf("the step asked the broker %q, want nothing", calls)
	}
}

// TestCallersRealTokenIsLeftAlone: a caller whose GH_TOKEN is a GitHub token of its own runs gh
// with its environment as it is, and the broker is asked nothing.
func TestCallersRealTokenIsLeftAlone(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t)
	for _, token := range []string{"ghs_callersOwnInstallationToken", "ghp_callersOwnToken", "gho_callersOwnToken", "ghu_callersOwnToken", "github_pat_callersOwnToken"} {
		gh := newFakeGh(t)
		c := startAgentSecrets(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "", "GH_TOKEN="+token), ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
		if exit := c.end(t); exit != 0 {
			t.Fatalf("%s…: exit %d, stderr %q; want 0", token[:4], exit, c.stderr.String())
		}
		runs := gh.runs(t)
		if len(runs) != 1 {
			t.Fatalf("%s…: gh ran %d times, want once", token[:4], len(runs))
		}
		if changes := envChanges(c.cmd.Env, runs[0].env); len(changes) != 0 {
			t.Errorf("%s…: gh's environment differs from the caller's: %q", token[:4], changes)
		}
		requireGhDepth(t, runs[0], "1")
	}
	if _, calls := broker.recorded(); len(calls) != 0 {
		t.Errorf("the step asked the broker %q, want nothing", calls)
	}
}

// TestCallersGitHubTokenIsKept: a caller whose GITHUB_TOKEN is a GitHub token of its own, with no
// GH_TOKEN, runs gh with that token and its environment as it is, and the broker is asked nothing.
func TestCallersGitHubTokenIsKept(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	const token = "ghs_callersOwnGitHubToken"
	c := startAgentSecrets(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "", "GITHUB_TOKEN="+token), ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "auth", "token")...)
	if exit := c.end(t); exit != 0 {
		t.Fatalf("exit %d, stderr %q; want 0", exit, c.stderr.String())
	}
	if got := c.stdout.String(); got != token+"\n" {
		t.Errorf("gh auth token printed %d bytes, want the caller's GITHUB_TOKEN", len(got))
	}
	gh2 := newFakeGh(t)
	c = startAgentSecrets(t, binary, broker.URL(), keyDir, ghStepEnv(gh2, "", "GITHUB_TOKEN="+token), ghStepArgs(gh2, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
	if exit := c.end(t); exit != 0 {
		t.Fatalf("exit %d, stderr %q; want 0", exit, c.stderr.String())
	}
	runs := gh2.runs(t)
	if len(runs) != 1 || runs[0].env["GITHUB_TOKEN"] != token {
		t.Fatalf("gh ran %d times, the first with the caller's GITHUB_TOKEN: %v; want once, with it", len(runs), len(runs) > 0 && runs[0].env["GITHUB_TOKEN"] == token)
	}
	if changes := envChanges(c.cmd.Env, runs[0].env); len(changes) != 0 {
		t.Errorf("gh's environment differs from the caller's: %q", changes)
	}
	requireGhDepth(t, runs[0], "1")
	if _, calls := broker.recorded(); len(calls) != 0 {
		t.Errorf("the step asked the broker %q, want nothing", calls)
	}
}

// TestCallersUnknownTokenIsRefused: a GH_TOKEN or GITHUB_TOKEN that is neither the placeholder of
// the airlock proxy HTTPS_PROXY names nor a token of GitHub's shape says no identity the step can
// run gh as, so the step refuses it by its variable's name, exit 2, runs no gh and asks the broker
// nothing: a placeholder with no airlock proxy, one beside another grant's proxy, and a word of no
// shape at all.
func TestCallersUnknownTokenIsRefused(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t)
	const placeholder = cipheraddr.PlaceholderPrefix + "callers-own-run"
	for _, row := range []struct {
		name, variable string
		env            []string
	}{
		{"a placeholder with no airlock proxy", ghTokenVar, []string{ghTokenVar + "=" + placeholder}},
		{"a placeholder beside another grant's proxy", ghTokenVar, []string{ghTokenVar + "=" + placeholder, "HTTPS_PROXY=" + airlockProxyOf(cipheraddr.AirlockProxyUser, placeholder+"-other")}},
		{"a word of no token's shape", "GITHUB_TOKEN", []string{"GITHUB_TOKEN" + "=" + "not-a-token"}},
	} {
		gh := newFakeGh(t)
		_, stderr := runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "", row.env...), exitUsageError, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
		if !strings.Contains(stderr, "agent-secrets gh: "+row.variable+" holds neither") || strings.Contains(stderr, placeholder) {
			t.Errorf("%s: stderr %q; want the refusal naming %s, and never the token", row.name, stderr, row.variable)
		}
		if runs := gh.runs(t); len(runs) != 0 {
			t.Errorf("%s: gh ran %d times, want never", row.name, len(runs))
		}
	}
	if _, calls := broker.recorded(); len(calls) != 0 {
		t.Errorf("the step asked the broker %q, want nothing", calls)
	}
}

// TestGhStartedGitNeverSendsThePlaceholder: git that gh starts asks its credential of gh's own
// helper, `"$GH_PATH" auth git-credential get`, with gh's environment, whose GH_TOKEN is the
// step's placeholder and whose HTTPS_PROXY names the airlock with it. Where --gh-path leads back
// to the step, the step answers quit=1 and exits non-zero, so git gets no password and the real
// gh is never asked. The control: the same helper call with a token of the caller's own is run.
func TestGhStartedGitNeverSendsThePlaceholder(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	shim := filepath.Join(t.TempDir(), "gh-shim")
	script := "#!/bin/sh\nexec " + shellword.Word(binary) + " gh --real-gh " + shellword.Word(gh.path) + ` --gh-path "$0" -- "$@"` + "\n"
	if err := os.WriteFile(shim, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "git-credential"), 0, ghStepArgs(gh, shim, ghTestProfiles, "repo", "clone", "acme/a")...)
	if out := gh.file("git-credential.out"); strings.Contains(out, "password=") || gh.file("git-credential.exit") == "0\n" {
		t.Errorf("git's credential fill exited %q and printed a password: %v; want a failure and no password", gh.file("git-credential.exit"), strings.Contains(out, "password="))
	}
	if runs := gh.runs(t); len(runs) != 1 {
		t.Errorf("the real gh ran %d times, want once: the git-credential call must not reach it", len(runs))
	}

	// The control: a token of the caller's own is no placeholder, and its helper call runs.
	control := newFakeGh(t)
	stdout, _ := runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(control, "", ghTokenVar+"="+callersOwnToken), 0,
		ghStepArgs(control, shim, nil, "auth", "git-credential", "get")...)
	if !strings.Contains(stdout, "password="+callersOwnToken) {
		t.Errorf("the helper call under the caller's own token printed %q, want its password line", stdout)
	}
}

// TestGitCredentialAnswersNoPlaceholderWhateverTheProxy: `gh auth git-credential get` under a
// GH_TOKEN or GITHUB_TOKEN in the broker's placeholder shape answers quit=1 and exits 1 also where
// no airlock proxy is set, or another grant's is: git would send that placeholder, a grant's proxy
// password, to github.com. The real gh is never run.
func TestGitCredentialAnswersNoPlaceholderWhateverTheProxy(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t)
	const placeholder = cipheraddr.PlaceholderPrefix + "some-grant-of-another-run"
	for name, env := range map[string][]string{
		"no proxy":            {ghTokenVar + "=" + placeholder},
		"another grant proxy": {ghTokenVar + "=" + placeholder, "HTTPS_PROXY=" + airlockProxyOf(cipheraddr.AirlockProxyUser, placeholder+"-other")},
		"GITHUB_TOKEN":        {"GITHUB_TOKEN" + "=" + placeholder},
	} {
		gh := newFakeGh(t)
		stdout, _ := runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "", env...), 1, ghStepArgs(gh, "/invented/gh-shim", nil, "auth", "git-credential", "get")...)
		if stdout != "quit=1\n" {
			t.Errorf("%s: the helper call printed %q, want quit=1 alone", name, stdout)
		}
		if runs := gh.runs(t); len(runs) != 0 {
			t.Errorf("%s: the real gh ran %d times, want never", name, len(runs))
		}
	}
}

// ghTokenVar and callersOwnToken are a caller's own GitHub token and the variable it sets it in,
// written apart: the push leak check reads a token variable's assignment written whole as a
// credential.
const (
	ghTokenVar      = "GH_TOKEN"
	callersOwnToken = "ghs_callersOwn"
)

// TestAuthTokenUnderACallersGrantPrintsItsPlaceholder: `gh auth token` inside an explicit
// agent-secrets run prints that run's placeholder and exits 0: its caller already holds it.
func TestAuthTokenUnderACallersGrantPrintsItsPlaceholder(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	const placeholder = cipheraddr.PlaceholderPrefix + "callers-run-for-curl"
	proxy := airlockProxyOf(cipheraddr.AirlockProxyUser, placeholder)
	stdout, _ := runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "", "GH_TOKEN="+placeholder, "HTTPS_PROXY="+proxy, "https_proxy="+proxy), 0,
		ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "auth", "token")...)
	if stdout != placeholder+"\n" {
		t.Errorf("gh auth token printed %d bytes, want the run's placeholder", len(stdout))
	}
}

// TestReadIsRetriedOnceAfterARefusedProxyConnection: a read-only call whose gh failed on a refused
// or reset proxy connection before it wrote anything to stdout is run once more, under the same
// invocation, and the step exits with the second run's status and output. A failure that is
// GitHub's answer, not the proxy's refusal, is not run again.
func TestReadIsRetriedOnceAfterARefusedProxyConnection(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t)
	for _, words := range [][]string{
		{"api", "repos/acme/a"},
		{"api", "-X", "GET", "repos/acme/a"},
		{"api", "--method=get", "repos/acme/a", "--paginate"},
		{"pr", "view", "7", "-R", "acme/a"},
		{"pr", "checks", "7", "-R", "acme/a"},
		{"pr", "diff", "7", "-R", "acme/a"},
		{"run", "watch", "9", "-R", "acme/a"},
		{"issue", "list", "-R", "acme/a"},
		{"pr", "status"},
		{"status"},
	} {
		gh := newFakeGh(t)
		stdout, _ := runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "proxyconnect"), 0, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, words...)...)
		runs := gh.runs(t)
		if len(runs) != 2 || stdout != "{\"full_name\":\"acme/a\"}\n" {
			t.Errorf("%q: gh ran %d times and the step printed %q; want two runs and the second's output", words, len(runs), stdout)
			continue
		}
		if !slices.Equal(runs[0].args, words) || !slices.Equal(runs[1].args, words) || runs[0].env["HTTPS_PROXY"] != runs[1].env["HTTPS_PROXY"] {
			t.Errorf("%q: the two runs had args %q and %q and one proxy: %v; want the same call twice", words, runs[0].args, runs[1].args, runs[0].env["HTTPS_PROXY"] == runs[1].env["HTTPS_PROXY"])
		}
	}
	gh := newFakeGh(t)
	runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "other-failure"), 1, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
	if runs := gh.runs(t); len(runs) != 1 {
		t.Errorf("a read GitHub answered 502 ran %d times, want once", len(runs))
	}
}

// TestWriteIsNotRetried: the same refused proxy connection on a call that can write, or that
// writes files, is not run again, and the step exits with gh's status.
func TestWriteIsNotRetried(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t)
	for _, words := range [][]string{
		{"pr", "comment", "7", "-R", "acme/a", "-b", "hi"},
		{"api", "-X", "POST", "repos/acme/a/issues"},
		{"api", "-XPOST", "repos/acme/a/issues"},
		{"api", "--method=PATCH", "repos/acme/a"},
		{"api", "repos/acme/a/issues", "-f", "title=x"},
		{"api", "repos/acme/a/issues", "-Ftitle=x"},
		{"api", "repos/acme/a/issues", "--raw-field", "title=x"},
		{"api", "repos/acme/a/issues", "--input", "body.json"},
		{"api", "graphql", "-f", "query=query{viewer{login}}"},
		{"run", "download", "9", "-R", "acme/a"},
		{"workflow", "run", "ci.yaml", "-R", "acme/a"},
	} {
		gh := newFakeGh(t)
		_, stderr := runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "proxyconnect"), 1, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, words...)...)
		if runs := gh.runs(t); len(runs) != 1 || !strings.Contains(stderr, "proxyconnect") {
			t.Errorf("%q: gh ran %d times, and its error reached stderr: %v; want once, its error shown", words, len(runs), strings.Contains(stderr, "proxyconnect"))
		}
	}
}

// TestOutputAlreadyWrittenIsNotRetried: a read whose gh wrote to stdout before its proxy
// connection was reset is not run again: what it wrote has reached the caller.
func TestOutputAlreadyWrittenIsNotRetried(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	stdout, _ := runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "written-then-proxyconnect"), 1, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
	if runs := gh.runs(t); len(runs) != 1 || stdout != "partial\n" {
		t.Errorf("gh ran %d times and the step printed %q; want once, and what it wrote", len(runs), stdout)
	}
}

// startGhStepWithDefaultSignals starts `agent-secrets gh` with args as startAgentSecrets does, its
// four forwarded signals at their default action whatever this test binary inherited (env
// --default-signal), so a signal the test sends acts as it would on an agent's call.
func startGhStepWithDefaultSignals(t *testing.T, binary, broker, keyDir string, env []string, args ...string) *call {
	t.Helper()
	cmd := exec.Command("env", append([]string{"--default-signal=HUP,INT,QUIT,TERM", binary}, args...)...)
	cmd.Env = append(append(append(os.Environ(), hostIsolation(t)...), "AGENT_SECRETS_URL="+broker, "AGENT_SECRETS_KEY_DIR="+keyDir), env...)
	return startCall(t, cmd)
}

// TestSignalReachesGhAndTheStatusIsGhs: with stdout and stderr not terminals, the step stays gh's
// parent. Each of SIGINT, SIGTERM, SIGHUP and SIGQUIT sent to the step reaches gh, and the step
// exits with gh's status: 128+n where gh died of signal n, and gh's own status where gh caught it.
func TestSignalReachesGhAndTheStatusIsGhs(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t)
	for _, row := range []struct {
		mode   string
		signal syscall.Signal
		exit   int
	}{
		{"sleep", syscall.SIGTERM, 143},
		{"sleep", syscall.SIGINT, 130},
		{"sleep", syscall.SIGHUP, 129},
		{"sleep", syscall.SIGQUIT, 131},
		{"trap", syscall.SIGTERM, 7},
	} {
		gh := newFakeGh(t)
		c := startGhStepWithDefaultSignals(t, binary, broker.URL(), keyDir, ghStepEnv(gh, row.mode), ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "run", "watch", "9")...)
		testwait.Until(t, "the fake gh to say it started (what it recorded so far)", func() (string, bool) {
			said := gh.file("signals")
			return said, strings.Contains(said, "started") || c.ended()
		})
		if c.ended() {
			t.Fatalf("%s %v: the step ended before gh started: stderr %q", row.mode, row.signal, c.stderr.String())
		}
		if err := c.cmd.Process.Signal(row.signal); err != nil {
			t.Fatal(err)
		}
		if exit := c.end(t); exit != row.exit {
			t.Errorf("%s %v: the step exited %d (%v), want %d", row.mode, row.signal, exit, c.cmd.ProcessState, row.exit)
		}
		if row.mode == "trap" && !strings.Contains(gh.file("signals"), "term") {
			t.Errorf("trap %v: gh recorded %q, want the signal it caught", row.signal, gh.file("signals"))
		}
	}
}

// TestGhPathThatIsTheRealGhIsRefused: a --gh-path that is the real gh, by the same path or by a
// link to it, is refused (exit 2) and nothing runs: git that gh starts asks --gh-path for its
// credential, and the real gh would answer this call's placeholder, which git sends to github.com.
// The control: a --gh-path that is another file runs.
func TestGhPathThatIsTheRealGhIsRefused(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	link := filepath.Join(t.TempDir(), "gh")
	if err := os.Symlink(gh.path, link); err != nil {
		t.Fatal(err)
	}
	for _, ghPath := range []string{gh.path, link} {
		_, stderr := runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, ""), exitUsageError, ghStepArgs(gh, ghPath, ghTestProfiles, "api", "repos/acme/a")...)
		if !strings.Contains(stderr, "--gh-path and --real-gh name one file") {
			t.Errorf("--gh-path %q: stderr %q; want the refusal of one file as both", ghPath, stderr)
		}
		if runs := gh.runs(t); len(runs) != 0 {
			t.Errorf("--gh-path %q: gh ran %d times, want never", ghPath, len(runs))
		}
	}
	runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, ""), 0, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
	if runs := gh.runs(t); len(runs) != 1 {
		t.Errorf("under a --gh-path of its own gh ran %d times, want once", len(runs))
	}
}

// TestAStepThatKeepsReEnteringIsRefused: each call tells the gh it runs how deep it is
// (CIPHER_GH_DEPTH), and a call already 8 deep is refused (exit 2) with nothing run and nothing
// asked: a --real-gh that runs the machine's gh again re-enters the step without end. The
// control: one step below that runs, and gh is told the next depth.
func TestAStepThatKeepsReEnteringIsRefused(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	_, stderr := runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "", "CIPHER_GH_DEPTH=8"), exitUsageError, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
	if !strings.Contains(stderr, "steps deep") || len(gh.runs(t)) != 0 {
		t.Errorf("at depth 8: stderr %q, gh ran %d times; want the refusal and no run", stderr, len(gh.runs(t)))
	}
	if _, calls := broker.recorded(); len(calls) != 0 {
		t.Errorf("the refused call asked the broker %q, want nothing", calls)
	}
	runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "", "CIPHER_GH_DEPTH=7"), 0, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
	runs := gh.runs(t)
	if len(runs) != 1 || runs[0].env["CIPHER_GH_DEPTH"] != "8" {
		t.Errorf("at depth 7: gh ran %d times, told depth %q; want once, told 8", len(runs), runs[0].env["CIPHER_GH_DEPTH"])
	}
}

// TestRealGhThatIsTheShimIsRefused: a --real-gh whose first 512 bytes hold the gh shim's marker is
// refused, and nothing runs and nothing is asked; the control, the marker past byte 512, runs.
func TestRealGhThatIsTheShimIsRefused(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	dir := t.TempDir()
	ran := filepath.Join(dir, "ran")
	shim := filepath.Join(dir, "shim-gh")
	if err := os.WriteFile(shim, []byte("#!/bin/sh\n# knives-gh-shim\ntouch "+shellword.Word(ran)+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	args := ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")
	realGh := slices.Index(args, "--real-gh") + 1
	args[realGh] = shim
	_, stderr := runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, ""), exitUsageError, args...)
	if _, err := os.Stat(ran); err == nil || !strings.Contains(stderr, "knives-gh-shim") {
		t.Errorf("the shim ran: %v, and the refusal named the marker: %v; want no run and the marker named", err == nil, strings.Contains(stderr, "knives-gh-shim"))
	}
	if _, calls := broker.recorded(); len(calls) != 0 {
		t.Errorf("the step asked the broker %q, want nothing", calls)
	}

	// A bare --real-gh is the first gh on PATH, which on an agent machine is the shim itself.
	onPath := t.TempDir()
	if err := os.Symlink(shim, filepath.Join(onPath, "gh")); err != nil {
		t.Fatal(err)
	}
	args[realGh] = "gh"
	_, stderr = runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "", "PATH="+onPath+":"+os.Getenv("PATH")), exitUsageError, args...)
	if _, err := os.Stat(ran); err == nil || !strings.Contains(stderr, "knives-gh-shim") {
		t.Errorf("--real-gh gh with the shim first on PATH: the shim ran: %v, and the refusal named the marker: %v; want no run and the marker named", err == nil, strings.Contains(stderr, "knives-gh-shim"))
	}

	late := filepath.Join(dir, "late-gh")
	if err := os.WriteFile(late, []byte("#!/bin/sh\n# "+strings.Repeat("x", 520)+"\n# knives-gh-shim\ntouch "+shellword.Word(ran)+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	args[realGh] = late
	runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, ""), 0, args...)
	if _, err := os.Stat(ran); err != nil {
		t.Errorf("a gh whose marker is past its first 512 bytes did not run: %v", err)
	}
}

// TestGhEnvironment: gh runs with the grant's placeholder as GH_TOKEN; the airlock as HTTPS_PROXY,
// its user naming the session, this machine and an invocation of 16 hex that differs per call;
// SSL_CERT_FILE a bundle that exists; GH_PATH the --gh-path; no GITHUB_TOKEN, GH_ENTERPRISE_TOKEN,
// GH_HOST or ALL_PROXY; a NO_PROXY with no github.com entry, under which Go's proxy choice sends
// api.github.com and uploads.github.com to the airlock and codeload.github.com direct; and git's
// pairs as the caller gave them, with github.com's proxy set empty at the next index.
func TestGhEnvironment(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	env := ghStepEnv(gh, "", "GH_ENTERPRISE_TOKEN"+"="+"enterprise-callers", "GH_HOST=ghes.example", "ALL_PROXY=socks5://127.0.0.1:1", "all_proxy=socks5://127.0.0.1:2",
		"NO_PROXY=github.com,.github.com,intranet.example", "no_proxy=github.com,.github.com,intranet.example",
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=core.callers", "GIT_CONFIG_VALUE_0=own")
	for range 2 {
		runGhStep(t, binary, broker.URL(), keyDir, env, 0, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
	}
	runs := gh.runs(t)
	if len(runs) != 2 {
		t.Fatalf("gh ran %d times, want twice", len(runs))
	}
	placeholder := broker.passwordOf(t, "grant-1")
	var invocations []string
	for i, run := range runs {
		e := run.env
		if e["GH_TOKEN"] != placeholder {
			t.Errorf("run %d: GH_TOKEN is not the grant's placeholder", i+1)
		}
		invocation := requireStepProxyUser(t, e["HTTPS_PROXY"], placeholder)
		if e["https_proxy"] != e["HTTPS_PROXY"] {
			t.Errorf("run %d: https_proxy differs from HTTPS_PROXY", i+1)
		}
		invocations = append(invocations, invocation)
		if info, err := os.Stat(e["SSL_CERT_FILE"]); err != nil || !info.Mode().IsRegular() {
			t.Errorf("run %d: SSL_CERT_FILE %q: %v; want a bundle that exists", i+1, e["SSL_CERT_FILE"], err)
		}
		if e["GH_PATH"] != "/invented/gh-shim" {
			t.Errorf("run %d: GH_PATH %q, want the --gh-path", i+1, e["GH_PATH"])
		}
		for _, gone := range []string{"GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GH_HOST", "ALL_PROXY", "all_proxy"} {
			if value, set := e[gone]; set {
				t.Errorf("run %d: %s is set (%d bytes), want it unset", i+1, gone, len(value))
			}
		}
		for _, entry := range strings.Split(e["NO_PROXY"], ",") {
			if strings.EqualFold(strings.TrimPrefix(entry, "."), "github.com") {
				t.Errorf("run %d: NO_PROXY %q holds %q, which takes api.github.com past the airlock", i+1, e["NO_PROXY"], entry)
			}
		}
		if e["no_proxy"] != e["NO_PROXY"] || !slices.Contains(strings.Split(e["NO_PROXY"], ","), "intranet.example") {
			t.Errorf("run %d: NO_PROXY %q and no_proxy %q; want one list that keeps the caller's other entries", i+1, e["NO_PROXY"], e["no_proxy"])
		}
		choose := (&httpproxy.Config{HTTPSProxy: e["HTTPS_PROXY"], NoProxy: e["NO_PROXY"]}).ProxyFunc()
		for host, proxied := range map[string]bool{"api.github.com": true, "uploads.github.com": true, "codeload.github.com": false, "objects.githubusercontent.com": false} {
			through, err := choose(&url.URL{Scheme: "https", Host: host, Path: "/"})
			if err != nil || (through != nil) != proxied || (through != nil && through.Host != ghTestProxyHost) {
				t.Errorf("run %d: Go sends https://%s/ through %v (%v), want the airlock: %v", i+1, host, through, err, proxied)
			}
		}
		if e["GIT_CONFIG_COUNT"] != "2" || e["GIT_CONFIG_KEY_0"] != "core.callers" || e["GIT_CONFIG_VALUE_0"] != "own" ||
			e["GIT_CONFIG_KEY_1"] != "http.https://github.com/.proxy" || e["GIT_CONFIG_VALUE_1"] != "" {
			t.Errorf("run %d: git's pairs: count %q, 0 %q=%q, 1 %q=%q; want the caller's pair kept and github.com's proxy empty at 1",
				i+1, e["GIT_CONFIG_COUNT"], e["GIT_CONFIG_KEY_0"], e["GIT_CONFIG_VALUE_0"], e["GIT_CONFIG_KEY_1"], e["GIT_CONFIG_VALUE_1"])
		}
	}
	if invocations[0] == invocations[1] {
		t.Errorf("both calls named invocation %s, want one each", invocations[0])
	}
}

// TestGhStartedGitUsesTheShimsHelper: git that gh starts asks its credential of the --gh-path
// helper, which answers it, and git's own proxy setting for github.com is empty under gh's
// environment, so git reaches github.com directly with the helper's token.
func TestGhStartedGitUsesTheShimsHelper(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	shim := filepath.Join(t.TempDir(), "gh-shim")
	script := "#!/bin/sh\necho \"$*\" >> \"$FAKE_GH_DIR/shim-asked\"\ncat > /dev/null\nprintf 'username=x-access-token\\npassword=from-the-shims-helper\\n'\n"
	if err := os.WriteFile(shim, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "git-credential"), 0, ghStepArgs(gh, shim, ghTestProfiles, "repo", "clone", "acme/a")...)
	if asked := gh.file("shim-asked"); asked != "auth git-credential get\n" {
		t.Errorf("the shim was asked %q, want `auth git-credential get` once", asked)
	}
	if out := gh.file("git-credential.out"); !strings.Contains(out, "password=from-the-shims-helper\n") {
		t.Errorf("git's credential fill printed %q (exit %q), want the shim's password", out, gh.file("git-credential.exit"))
	}
	if exit, out := gh.file("git-proxy.exit"), gh.file("git-proxy.out"); exit != "0\n" || out != "\n" {
		t.Errorf("git config --get-urlmatch http.proxy https://github.com/ exited %q and printed %q (%q); want 0 and an empty value", exit, out, gh.file("git-proxy.err"))
	}
}

// heldOf is the held release of the key dir's own session in keyDir, as the file holds it.
func heldOf(t *testing.T, keyDir string) map[string]any {
	t.Helper()
	return heldAt(t, keyDir, ghTestHeldFile)
}

// heldAt is the held release at file under keyDir, as the file holds it.
func heldAt(t *testing.T, keyDir, file string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(keyDir, file))
	if err != nil {
		t.Fatal(err)
	}
	held := map[string]any{}
	if err := json.Unmarshal(data, &held); err != nil {
		t.Fatalf("the held release is no JSON object: %v", err)
	}
	return held
}

// rewriteHeld writes held as the held release of the key dir's own session in keyDir.
func rewriteHeld(t *testing.T, keyDir string, held map[string]any) {
	t.Helper()
	rewriteHeldAt(t, keyDir, ghTestHeldFile, held)
}

// rewriteHeldAt writes held as the held release at file under keyDir.
func rewriteHeldAt(t *testing.T, keyDir, file string, held map[string]any) {
	t.Helper()
	data, err := json.Marshal(held)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keyDir, file), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// signingHelper is an agent-secrets-helper for one session of enrollment at broker: it answers
// the sign op with a proof of a key of its own, naming that enrollment and a runtime id, and the
// sign-request op with a request object signed by the same key, as the real helper does for the
// session a caller is in. It answers whoever asks, since a test's calls are all that reach it.
func signingHelper(t *testing.T, enrollment, broker string) string {
	t.Helper()
	key, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	signer := &fileSigner{key: key, enrollmentID: enrollment}
	answer := func(req helper.Request) helper.Response {
		switch req.Op {
		case "sign":
			signed, err := signer.Sign(req.Method, req.URL)
			if err != nil {
				return helper.Response{Code: "SIGN_FAILED", Error: err.Error()}
			}
			return helper.Response{OK: true, Proof: signed, EnrollmentID: enrollment, RuntimeID: "runtime-" + enrollment}
		case "sign-request":
			object, err := signer.SignRequestObject(cipheraddr.New(broker), req.Secrets, req.Reason, req.LifetimeSeconds, req.Locations)
			if err != nil {
				return helper.Response{Code: "SIGN_FAILED", Error: err.Error()}
			}
			return helper.Response{OK: true, RequestObject: object}
		}
		return helper.Response{Code: helper.CodeBadRequest, Error: "this helper answers sign and sign-request alone"}
	}
	sock := filepath.Join(shortTempDir(t), "h.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.AcceptUnix()
			if err != nil {
				return
			}
			line, _ := bufio.NewReader(conn).ReadBytes('\n')
			var req helper.Request
			_ = json.Unmarshal(line, &req)
			data, _ := json.Marshal(answer(req))
			_, _ = conn.Write(append(data, '\n'))
			conn.Close()
		}
	}()
	return sock
}

// TestEachHelperSessionHoldsItsOwnGrant: two sessions of one machine that sign through the
// agent-secrets-helper share the key dir and hold one grant each, since a grant is its
// enrollment's and the airlock refuses a call under another enrollment's. When one enrollment goes
// dormant — the helper ended it, so its grants stay unrevoked and the broker no longer lists them
// as its own — that session's next call releases a new grant, and the other session's next call
// still runs under its own live grant and asks the broker nothing.
func TestEachHelperSessionHoldsItsOwnGrant(t *testing.T) {
	t.Parallel()
	binary, broker, gh := buildAgentSecrets(t), newGhStandIn(t), newFakeGh(t)
	keys := t.TempDir() // no key.pem: the chain falls through to the helper
	sessions := map[string]string{}
	for _, enrollment := range []string{"enrollment-a", "enrollment-b"} {
		sessions[enrollment] = signingHelper(t, enrollment, broker.URL())
	}
	call := func(enrollment string) {
		t.Helper()
		runGhStep(t, binary, broker.URL(), keys, ghStepEnv(gh, "", "AGENT_SECRETS_HELPER_SOCK="+sessions[enrollment]), 0,
			ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
	}
	call("enrollment-a")
	call("enrollment-b")
	asks := broker.asksOnly(t, 2)
	if asks[0].replaces != nil || asks[1].replaces != nil {
		t.Fatalf("the asks replaced %v and %v, want a request of each session's own", asks[0].replaces, asks[1].replaces)
	}
	first, second := broker.passwordOf(t, "grant-1"), broker.passwordOf(t, "grant-2")
	if runs := gh.runs(t); len(runs) != 2 || runs[0].env["GH_TOKEN"] != first || runs[1].env["GH_TOKEN"] != second {
		t.Fatalf("gh ran %d times; want twice, each session under a grant of its own", len(runs))
	}

	// Both releases are read live again, and enrollment-a's is dormant.
	for _, enrollment := range []string{"enrollment-a", "enrollment-b"} {
		file := ghHeldFileOf(enrollment)
		held := heldAt(t, keys, file)
		held["checked_at"] = time.Now().Add(-61 * time.Second).UTC().Format(time.RFC3339Nano)
		rewriteHeldAt(t, keys, file, held)
	}
	broker.set(func(s *ghStandIn) { s.dormant["enrollment-a"] = true })
	call("enrollment-a")
	asks = broker.asksOnly(t, 3)
	if asks[2].replaces != nil {
		t.Errorf("the dormant session's ask replaced %s, want a request of its own", *asks[2].replaces)
	}
	call("enrollment-b")
	broker.asksOnly(t, 3)
	runs := gh.runs(t)
	if len(runs) != 4 || runs[2].env["GH_TOKEN"] != broker.passwordOf(t, "grant-3") || runs[3].env["GH_TOKEN"] != second {
		t.Errorf("gh ran %d times; want four, the third under the new grant-3 and the fourth still under grant-2", len(runs))
	}
}

// TestAHelperSessionNotEnrolledIsRefusedWithTheHelpersReason: a session that signs through the
// agent-secrets-helper and is still enrolling, or is refused enrollment, gets the helper's own
// NOT_ENROLLED answer, its reason word for word, exit 1, and no gh run and no broker call. The
// refusal does not tell the agent to restart the helper: a restart enrolls nothing, and it ends
// the broker identity of the machine's other unnamed sessions.
func TestAHelperSessionNotEnrolledIsRefusedWithTheHelpersReason(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), t.TempDir(), newFakeGh(t)
	const reason = "this session is still enrolling; last attempt: 2026-12-20T16:00:00Z refused RESTRICTED_MEMBER_ENROLLS_NOTHING"
	sock, _ := fakeHelper(t, helper.Response{Code: helper.CodeNotEnrolled, Error: reason})
	_, stderr := runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "", "AGENT_SECRETS_HELPER_SOCK="+sock), 1,
		ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
	if !strings.Contains(stderr, helper.CodeNotEnrolled) || !strings.Contains(stderr, reason) {
		t.Errorf("stderr %q; want the helper's %s and its reason %q", stderr, helper.CodeNotEnrolled, reason)
	}
	if strings.Contains(stderr, "restart the helper") {
		t.Errorf("stderr %q tells the agent to restart the helper, which enrolls nothing", stderr)
	}
	if runs := gh.runs(t); len(runs) != 0 {
		t.Errorf("gh ran %d times, want never", len(runs))
	}
	if _, calls := broker.recorded(); len(calls) != 0 {
		t.Errorf("the step asked the broker %q, want nothing", calls)
	}
}

// TestHeldReleaseRenewsBeforeAWatchCanOutliveIt: a held grant with under 4 hours left is replaced
// before a call runs: the step asks for a successor of it (--replaces), gh runs under the
// successor's placeholder, and the old grant is not ended, so a watch still running under it keeps
// its placeholder until that grant's own end. Under the successor, the next call asks nothing.
func TestHeldReleaseRenewsBeforeAWatchCanOutliveIt(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	broker.set(func(s *ghStandIn) { s.lifetimes = []time.Duration{3*time.Hour + 59*time.Minute} })
	for range 3 {
		runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, ""), 0, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "run", "view", "9")...)
	}
	asks := broker.asksOnly(t, 2)
	if asks[0].replaces != nil || asks[1].replaces == nil || *asks[1].replaces != "grant-1" || asks[1].lifetime == nil || *asks[1].lifetime != 12*3600 {
		t.Errorf("the asks replaced %v and %v, the second for %v seconds; want nothing, then grant-1 for 43200 seconds", asks[0].replaces, asks[1].replaces, asks[1].lifetime)
	}
	runs := gh.runs(t)
	first, second := broker.passwordOf(t, "grant-1"), broker.passwordOf(t, "grant-2")
	if len(runs) != 3 || runs[0].env["GH_TOKEN"] != first || runs[1].env["GH_TOKEN"] != second || runs[2].env["GH_TOKEN"] != second {
		t.Fatalf("gh ran %d times; want three, the first under grant-1 and the next two under its successor grant-2", len(runs))
	}
	if _, calls := broker.recorded(); slices.ContainsFunc(calls, func(call string) bool { return strings.HasSuffix(call, "/revoke") }) {
		t.Errorf("the step ended a grant: %q; the replaced grant must stay live", calls)
	}
}

// TestASuccessorTheBrokerGaveNoneIsAskedForAgainOnlyAfterFiveMinutes: where a held grant has under
// 4 hours left and the broker gives it no successor, the call runs under the held grant, and no
// call asks again for 5 minutes; the first call after them asks once more. The broker gives none
// three ways: it refuses one that would end no later (SUCCESSOR_NOT_LATER), as a policy that caps
// the grant's lifetime does; it fails (500); or the successor waits for a person.
func TestASuccessorTheBrokerGaveNoneIsAskedForAgainOnlyAfterFiveMinutes(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	for _, answer := range []string{ghSuccessorNotLater, ghSuccessorError, ghSuccessorPending} {
		broker, keyDir, gh := newGhStandIn(t), newKeyDir(t), newFakeGh(t)
		broker.set(func(s *ghStandIn) {
			s.lifetimes, s.successorAnswer = []time.Duration{3*time.Hour + 59*time.Minute}, answer
		})
		call := func() {
			runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, ""), 0, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "pr", "view", "7")...)
		}
		call()
		call()
		call()
		asks, calls := broker.recorded()
		if len(asks) != 2 || asks[1].replaces == nil || *asks[1].replaces != "grant-1" {
			t.Fatalf("%s: the broker took %d asks (calls %q); want 2, the second a successor of grant-1", answer, len(asks), calls)
		}
		held := heldOf(t, keyDir)
		missedAt, err := time.Parse(time.RFC3339Nano, fmt.Sprint(held["successor_missed_at"]))
		if err != nil {
			t.Fatalf("%s: the held release records the ask that got no successor at %v: %v; want a time", answer, held["successor_missed_at"], err)
		}
		held["successor_missed_at"] = missedAt.Add(-5*time.Minute - time.Second).Format(time.RFC3339Nano)
		rewriteHeld(t, keyDir, held)
		call()
		asks, calls = broker.recorded()
		if len(asks) != 3 || asks[2].replaces == nil || *asks[2].replaces != "grant-1" {
			t.Errorf("%s: after 5 minutes the broker took %d asks (calls %q); want a third, a successor of grant-1", answer, len(asks), calls)
		}
		placeholder := broker.passwordOf(t, "grant-1")
		for i, run := range gh.runs(t) {
			if run.env["GH_TOKEN"] != placeholder {
				t.Errorf("%s: run %d is not under grant-1, the grant the broker gave no successor", answer, i+1)
			}
		}
	}
}

// TestAnEndedHeldGrantIsNeverRunUnder: a held grant whose end has passed is not run under, even
// while the broker's last read of it and its last ask for a successor are recent: the call
// releases a new grant and runs gh under it.
func TestAnEndedHeldGrantIsNeverRunUnder(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	call := func() {
		runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, ""), 0, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "pr", "view", "7")...)
	}
	call()
	held := heldOf(t, keyDir)
	now := time.Now().UTC()
	held["expires_at"] = now.Add(-time.Second).Format(time.RFC3339Nano)
	held["checked_at"] = now.Format(time.RFC3339Nano)
	held["successor_missed_at"] = now.Format(time.RFC3339Nano)
	rewriteHeld(t, keyDir, held)
	call()
	asks := broker.asksOnly(t, 2)
	if asks[1].replaces != nil {
		t.Errorf("the second ask replaced %s, want a request of its own: the held grant has ended", *asks[1].replaces)
	}
	if runs := gh.runs(t); len(runs) != 2 || runs[1].env["GH_TOKEN"] != broker.passwordOf(t, "grant-2") {
		t.Errorf("gh ran %d times; want twice, the second under grant-2, not the ended grant-1", len(runs))
	}
}

// TestEachCallWritesTheTrustBundleItRuns: the trust bundle gh reads is written by each call under
// its own runtime directory, so a call whose runtime directory differs from the call that took the
// grant, or was emptied since (a container restart), still gets a bundle that exists.
func TestEachCallWritesTheTrustBundleItRuns(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	first, second := t.TempDir(), t.TempDir()
	runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "", "XDG_RUNTIME_DIR="+first), 0, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
	if err := os.RemoveAll(first); err != nil {
		t.Fatal(err)
	}
	runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "", "XDG_RUNTIME_DIR="+second), 0, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
	broker.asksOnly(t, 1)
	runs := gh.runs(t)
	if len(runs) != 2 {
		t.Fatalf("gh ran %d times, want twice", len(runs))
	}
	bundle := runs[1].env["SSL_CERT_FILE"]
	if info, err := os.Stat(bundle); err != nil || !info.Mode().IsRegular() || !strings.HasPrefix(bundle, second+"/") {
		t.Errorf("the second call's SSL_CERT_FILE %q: %v; want a bundle that exists under its own runtime directory %s", bundle, err, second)
	}
}

// TestAnIncompleteReleaseIsRefused: a release with no proxy password, or with no bound host, which
// gh cannot run under through the airlock, is refused with a line saying nothing ran, gh does not
// run, and nothing is held.
func TestAnIncompleteReleaseIsRefused(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	for name, change := range map[string]func(*ghStandIn){
		"no proxy password": func(s *ghStandIn) { s.noPassword = true },
		"no bound host":     func(s *ghStandIn) { s.noHosts = true },
	} {
		broker, keyDir, gh := newGhStandIn(t), newKeyDir(t), newFakeGh(t)
		broker.set(change)
		_, stderr := runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, ""), 1, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
		if !strings.Contains(stderr, "nothing ran") {
			t.Errorf("%s: stderr %q; want the refusal of an incomplete release", name, stderr)
		}
		if runs := gh.runs(t); len(runs) != 0 {
			t.Errorf("%s: gh ran %d times, want never", name, len(runs))
		}
		if _, err := os.Stat(filepath.Join(keyDir, ghTestHeldFile)); err == nil {
			t.Errorf("%s: the incomplete release was held", name)
		}
	}
}

// TestEndedGrantIsReleasedAnewWithinAMinute: once the broker ends the held grant, a call within a
// minute of the last read of it still runs under it, asking nothing; the first call after that
// minute reads the request, finds its grant ended, and releases a new grant, with no --replaces.
func TestEndedGrantIsReleasedAnewWithinAMinute(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	call := func() {
		runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, ""), 0, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "pr", "view", "7")...)
	}
	call()
	broker.revoke("grant-1")
	call()
	broker.asksOnly(t, 1)
	held := heldOf(t, keyDir)
	held["checked_at"] = time.Now().Add(-61 * time.Second).UTC().Format(time.RFC3339Nano)
	rewriteHeld(t, keyDir, held)
	call()
	asks := broker.asksOnly(t, 2)
	if asks[1].replaces != nil {
		t.Errorf("the new release replaced %s, want a request of its own", *asks[1].replaces)
	}
	runs := gh.runs(t)
	if len(runs) != 3 || runs[1].env["GH_TOKEN"] != broker.passwordOf(t, "grant-1") || runs[2].env["GH_TOKEN"] != broker.passwordOf(t, "grant-2") {
		t.Errorf("gh ran %d times; want three, the second still under grant-1 and the third under grant-2", len(runs))
	}
	if _, calls := broker.recorded(); !slices.Contains(calls, "GET /v1/enrollments/self") {
		t.Errorf("the broker took %q, want a read of the caller's own grants", calls)
	}
}

// TestConcurrentCallsRenewOnce: ten calls that start together while the held grant has under 4
// hours left ask the broker for one successor between them, and each runs gh under the grant the
// held release names when it reads it: the old grant or its successor, never a third.
func TestConcurrentCallsRenewOnce(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	broker.set(func(s *ghStandIn) { s.lifetimes = []time.Duration{3*time.Hour + 59*time.Minute} })
	runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, ""), 0, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
	broker.set(func(s *ghStandIn) { s.askDelay = 300 * time.Millisecond })
	var calls []*call
	for range 10 {
		calls = append(calls, startAgentSecrets(t, binary, broker.URL(), keyDir, ghStepEnv(gh, ""), ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...))
	}
	for i, c := range calls {
		if exit := c.end(t); exit != 0 {
			t.Errorf("call %d: exit %d, stderr %q", i, exit, c.stderr.String())
		}
	}
	asks := broker.asksOnly(t, 2)
	if asks[1].replaces == nil || *asks[1].replaces != "grant-1" {
		t.Errorf("the second ask replaced %v, want grant-1", asks[1].replaces)
	}
	first, second := broker.passwordOf(t, "grant-1"), broker.passwordOf(t, "grant-2")
	for i, run := range gh.runs(t) {
		if token := run.env["GH_TOKEN"]; token != first && token != second {
			t.Errorf("run %d is under neither grant-1 nor its successor", i+1)
		}
	}
}

// TestConcurrentFirstCallsReleaseOnce: ten calls that start together with no held release ask the
// broker once between them, and each runs gh under that one grant.
func TestConcurrentFirstCallsReleaseOnce(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	broker.set(func(s *ghStandIn) { s.askDelay = 300 * time.Millisecond })
	var calls []*call
	for range 10 {
		calls = append(calls, startAgentSecrets(t, binary, broker.URL(), keyDir, ghStepEnv(gh, ""), ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...))
	}
	for i, c := range calls {
		if exit := c.end(t); exit != 0 {
			t.Errorf("call %d: exit %d, stderr %q", i, exit, c.stderr.String())
		}
	}
	broker.asksOnly(t, 1)
	placeholder := broker.passwordOf(t, "grant-1")
	runs := gh.runs(t)
	if len(runs) != 10 {
		t.Fatalf("gh ran %d times, want 10", len(runs))
	}
	for i, run := range runs {
		if run.env["GH_TOKEN"] != placeholder {
			t.Errorf("run %d is not under grant-1", i+1)
		}
	}
}

// TestNoBrokerFailsWithItsError: with no held release and a broker that cannot be reached, the
// step exits non-zero naming the broker it could not reach, and gh never runs: there is no direct
// path.
func TestNoBrokerFailsWithItsError(t *testing.T) {
	t.Parallel()
	binary, keyDir, gh := buildAgentSecrets(t), newKeyDir(t), newFakeGh(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gone := "http://" + listener.Addr().String()
	listener.Close()
	stdout, stderr, exit := runAgentSecrets(t, binary, gone, keyDir, ghStepEnv(gh, ""), ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
	if exit == 0 || !strings.Contains(stderr, "AGENT_SECRETS_URL") {
		t.Errorf("exit %d, stdout %q, stderr %q; want a failure naming the broker AGENT_SECRETS_URL names", exit, stdout, stderr)
	}
	if runs := gh.runs(t); len(runs) != 0 {
		t.Errorf("gh ran %d times, want never", len(runs))
	}
}

// tunnelReplica is one replica of a CONNECT proxy: each tunnel it opens goes to upstream whatever
// host the CONNECT names, and down closes its listener and every tunnel it holds, as an airlock
// replica that ends closes its open tunnels.
type tunnelReplica struct {
	listener net.Listener
	upstream string

	mu      sync.Mutex
	conns   []net.Conn
	tunnels int
}

func newTunnelReplica(t *testing.T, upstream string) *tunnelReplica {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &tunnelReplica{listener: listener, upstream: upstream}
	go r.serve()
	t.Cleanup(r.down)
	return r
}

func (r *tunnelReplica) serve() {
	for {
		conn, err := r.listener.Accept()
		if err != nil {
			return
		}
		go r.tunnel(conn)
	}
}

// tunnel reads one CONNECT from conn and splices conn to upstream. The client sends nothing past
// its CONNECT until it reads the answer, so the request's reader holds no byte of the tunnel; the
// tunnel still reads through it, which hands on whatever it holds first.
func (r *tunnelReplica) tunnel(conn net.Conn) {
	reader := bufio.NewReader(conn)
	request, err := http.ReadRequest(reader)
	if err != nil || request.Method != http.MethodConnect {
		conn.Close()
		return
	}
	upstream, err := net.Dial("tcp", r.upstream)
	if err != nil {
		conn.Close()
		return
	}
	r.mu.Lock()
	r.conns = append(r.conns, conn, upstream)
	r.tunnels++
	r.mu.Unlock()
	_, _ = io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n")
	go func() { _, _ = io.Copy(upstream, reader); upstream.Close() }()
	_, _ = io.Copy(conn, upstream)
	conn.Close()
}

func (r *tunnelReplica) down() {
	r.listener.Close()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, conn := range r.conns {
		conn.Close()
	}
}

func (r *tunnelReplica) opened() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.tunnels
}

// frontDoor hands each connection it accepts to the first replica whose listener still takes one,
// as the Service in front of the broker's replicas does.
func frontDoor(t *testing.T, replicas ...*tunnelReplica) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				for _, replica := range replicas {
					backend, err := net.Dial("tcp", replica.listener.Addr().String())
					if err != nil {
						continue
					}
					go func() { _, _ = io.Copy(backend, conn); backend.Close() }()
					_, _ = io.Copy(conn, backend)
					conn.Close()
					return
				}
				conn.Close()
			}()
		}
	}()
	return listener.Addr().String()
}

// githubAuthority is a certificate for api.github.com that is its own authority, with its key: the
// release's ca_certificate and the upstream's certificate both.
func githubAuthority(t *testing.T) (tls.Certificate, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "api.github.com test authority"},
		DNSNames: []string{"api.github.com"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// tunnelHelperVar names the directory TestTunnelGhHelper coordinates through; set, the test binary
// run as gh is that helper.
const tunnelHelperVar = "AGENT_SECRETS_GH_TUNNEL_HELPER"

// TestTunnelGhHelper is gh in TestIdempotentGetSurvivesAClosedIdleTunnel: one Go http.Transport, as
// gh's own, choosing its proxy from the environment the step gave it, sends GET
// https://api.github.com/ twice, the second after the test says the first replica is down, and
// prints each answer's status.
func TestTunnelGhHelper(t *testing.T) {
	dir := os.Getenv(tunnelHelperVar)
	if dir == "" {
		t.Skip("run as gh by TestIdempotentGetSurvivesAClosedIdleTunnel")
	}
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment}}
	get := func() {
		response, err := client.Get("https://api.github.com/")
		if err != nil {
			fmt.Println("GET failed:", err)
			os.Exit(1)
		}
		_, _ = io.Copy(io.Discard, response.Body)
		response.Body.Close()
		fmt.Println("GET", response.StatusCode)
	}
	get()
	if err := os.WriteFile(filepath.Join(dir, "first"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := testwait.InHelper("TestTunnelGhHelper", "the test to take the first replica down", func() bool {
		_, err := os.Stat(filepath.Join(dir, "down"))
		return err == nil
	}); err != nil {
		t.Fatal(err)
	}
	get()
}

// TestIdempotentGetSurvivesAClosedIdleTunnel: gh's transport, under the environment the step gives
// it, sends a GET through one airlock replica, keeping the tunnel idle for its next request; that
// replica then ends, closing its tunnel; the second GET goes through the other replica and
// succeeds, and the step exits 0.
func TestIdempotentGetSurvivesAClosedIdleTunnel(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t)
	certificate, authority := githubAuthority(t)
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }))
	upstream.TLS = &tls.Config{Certificates: []tls.Certificate{certificate}}
	upstream.StartTLS()
	t.Cleanup(upstream.Close)
	first, second := newTunnelReplica(t, upstream.Listener.Addr().String()), newTunnelReplica(t, upstream.Listener.Addr().String())
	door := frontDoor(t, first, second)
	broker.set(func(s *ghStandIn) { s.proxyURL, s.caPEM = "http://"+door, authority })

	dir := t.TempDir()
	gh := &fakeGh{path: filepath.Join(t.TempDir(), "gh"), dir: dir}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nexec " + shellword.Word(self) + " -test.run='^TestTunnelGhHelper$' -test.count=1\n"
	if err := os.WriteFile(gh.path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	c := startAgentSecrets(t, binary, broker.URL(), keyDir, append(ghStepEnv(gh, ""), tunnelHelperVar+"="+dir),
		ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "/")...)
	testwait.Until(t, "the first GET to be answered (whether the step ended)", func() (bool, bool) {
		_, err := os.Stat(filepath.Join(dir, "first"))
		return c.ended(), err == nil || c.ended()
	})
	if c.ended() {
		t.Fatalf("the step ended before the first GET was answered: stdout %q, stderr %q", c.stdout.String(), c.stderr.String())
	}
	first.down()
	if err := os.WriteFile(filepath.Join(dir, "down"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if exit := c.end(t); exit != 0 || strings.Count(c.stdout.String(), "GET 200\n") != 2 {
		t.Fatalf("exit %d, stdout %q, stderr %q; want two answered GETs and exit 0", exit, c.stdout.String(), c.stderr.String())
	}
	if first.opened() != 1 || second.opened() != 1 {
		t.Errorf("the replicas opened %d and %d tunnels, want one each: the first GET's through the first, the second GET's through the other", first.opened(), second.opened())
	}
}
