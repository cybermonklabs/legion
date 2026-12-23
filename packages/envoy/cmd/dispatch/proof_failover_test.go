//go:build failover

package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	dispatchcipher "github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
)

const failoverPostgresBin = "/usr/lib/postgresql/18/bin"

const failoverPort = "5432"

const failoverLockFile = ".s.PGSQL." + failoverPort + ".lock"

const failoverRoute = "/api/v1/whoami"

const failoverWindow = ciphertoken.ProofLifespan + ciphertoken.ProofClockSkew

const (
	failoverProofStoreLine = "dispatch: the DPoP proof store could not record a proof"
	failoverBrokerLine     = "dispatch: the secrets broker could not be reached to check an access token"
)

type failoverServer struct {
	name    string
	data    string
	sockets string
	log     string
}

func failoverProgram(name string) (string, error) {
	if name == "pg_basebackup" {
		found, err := exec.LookPath(name)
		if err != nil {
			return "", fmt.Errorf("the failover drill needs %s on the PATH: %w", name, err)
		}
		return found, nil
	}
	path := filepath.Join(failoverPostgresBin, name)
	if _, err := os.Stat(path); err != nil {
		return "", fmt.Errorf("the failover drill needs Postgres 18's %s: %w", name, err)
	}
	return path, nil
}

func failoverCommand(program string, args ...string) error {
	path, err := failoverProgram(program)
	if err != nil {
		return err
	}
	command := exec.Command(path, args...)
	for _, variable := range os.Environ() {
		if !strings.HasPrefix(variable, "PG") {
			command.Env = append(command.Env, variable)
		}
	}
	if out, err := command.CombinedOutput(); err != nil {
		return fmt.Errorf("%s %s: %w\n%s", program, strings.Join(args, " "), err, out)
	}
	return nil
}

func failoverRun(t *testing.T, program string, args ...string) {
	t.Helper()
	if err := failoverCommand(program, args...); err != nil {
		t.Fatal(err)
	}
}

func newFailoverServer(t *testing.T, name string, extra ...string) *failoverServer {
	t.Helper()
	server := &failoverServer{
		name:    name,
		data:    filepath.Join(t.TempDir(), "data"),
		sockets: testtmp.Dir(t, failoverLockFile),
	}
	server.log = filepath.Join(filepath.Dir(server.data), "server.log")
	if err := server.initdb(extra...); err != nil {
		t.Fatal(err)
	}
	return server
}

func (s *failoverServer) initdb(extra ...string) error {
	if os.Geteuid() == 0 {
		return errors.New("the failover drill runs as root, and initdb and pg_ctl refuse to run as root")
	}
	if err := failoverCommand("initdb", "-D", s.data, "-U", "postgres", "--auth=trust", "-E", "UTF8", "--no-locale", "--no-instructions"); err != nil {
		return err
	}
	return s.configure(append([]string{
		"listen_addresses = ''",
		"port = " + failoverPort,
		"max_connections = 300",
		"shared_buffers = 32MB",
		"jit = off",
	}, extra...)...)
}

func (s *failoverServer) configure(settings ...string) error {
	settings = append(settings, "unix_socket_directories = '"+s.sockets+"'")
	conf, err := os.OpenFile(filepath.Join(s.data, "postgresql.conf"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return fmt.Errorf("open %s's postgresql.conf: %w", s.name, err)
	}
	_, err = conf.WriteString("\n" + strings.Join(settings, "\n") + "\n")
	if closeErr := conf.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("write %s's settings: %w", s.name, err)
	}
	return nil
}

func (s *failoverServer) start(t *testing.T) {
	t.Helper()
	if err := s.launch(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.stopIfRunning(); err != nil {
			t.Fatal(err)
		}
		s.logIfFailed(t)
	})
}

func (s *failoverServer) launch() error {
	return failoverCommand("pg_ctl", "-D", s.data, "-l", s.log, "-w", "-t", "120", "start")
}

func (s *failoverServer) stopImmediately(t *testing.T) {
	t.Helper()
	if err := s.halt(); err != nil {
		t.Fatal(err)
	}
}

func (s *failoverServer) halt() error {
	return failoverCommand("pg_ctl", "-D", s.data, "-m", "immediate", "-w", "stop")
}

func (s *failoverServer) stopIfRunning() error {
	if _, err := os.Stat(filepath.Join(s.data, "postmaster.pid")); err != nil {
		return nil
	}
	return s.halt()
}

func (s *failoverServer) logIfFailed(t *testing.T) {
	if !t.Failed() {
		return
	}
	if written, err := os.ReadFile(s.log); err == nil {
		t.Logf("the %s server wrote:\n%s", s.name, written)
	}
}

func (s *failoverServer) url() string {
	own := url.URL{
		Scheme:   "postgres",
		User:     url.User("postgres"),
		Path:     "/postgres",
		RawQuery: "host=" + strings.ReplaceAll(url.QueryEscape(s.sockets), "+", "%20") + "&port=" + failoverPort,
	}
	return own.String()
}

func (s *failoverServer) query(t *testing.T, into []any, sql string, args ...any) {
	t.Helper()
	ctx := testwait.Context(t)
	conn, err := pgx.Connect(ctx, s.url())
	if err != nil {
		t.Fatalf("connect to the %s server: %v", s.name, err)
	}
	defer conn.Close(ctx)
	if err := conn.QueryRow(ctx, sql, args...).Scan(into...); err != nil {
		t.Fatalf("%s on the %s server: %v", sql, s.name, err)
	}
}

func startFailoverPair(t *testing.T) (primary, standby *failoverServer) {
	t.Helper()
	primary = newFailoverServer(t, "primary",
		"wal_level = replica",
		"max_wal_senders = 4",
		"synchronous_standby_names = '*'",
		"synchronous_commit = on",
	)
	primary.start(t)
	standby = &failoverServer{
		name:    "standby",
		data:    filepath.Join(t.TempDir(), "data"),
		sockets: testtmp.Dir(t, failoverLockFile),
	}
	standby.log = filepath.Join(filepath.Dir(standby.data), "server.log")
	failoverRun(t, "pg_basebackup", "-D", standby.data, "-R", "-X", "stream", "--checkpoint=fast",
		"-h", primary.sockets, "-p", failoverPort, "-U", "postgres")
	if err := standby.configure("synchronous_standby_names = ''"); err != nil {
		t.Fatal(err)
	}
	standby.start(t)

	testwait.Until(t, "the primary to report its standby synchronous", func() (string, bool) {
		var state string
		ctx := testwait.Context(t)
		conn, err := pgx.Connect(ctx, primary.url())
		if err != nil {
			return err.Error(), false
		}
		defer conn.Close(ctx)
		err = conn.QueryRow(ctx, `select coalesce(string_agg(state || ' ' || sync_state, ', '), 'no standby') from pg_stat_replication`).Scan(&state)
		if err != nil {
			return err.Error(), false
		}
		return state, state == "streaming sync"
	})
	var version, names, commit string
	primary.query(t, []any{&version, &names, &commit}, `select current_setting('server_version'), current_setting('synchronous_standby_names'), current_setting('synchronous_commit')`)
	t.Logf("failover verdict: setup: Postgres %s primary with synchronous_standby_names=%q and synchronous_commit=%s, its standby streaming synchronously", version, names, commit)
	return primary, standby
}

var failoverBroker struct {
	once   sync.Once
	server *failoverServer
	err    error
}

func startFailoverBrokerServer() (*failoverServer, string, error) {
	placed, err := testtmp.Place(failoverLockFile)
	if err != nil {
		return nil, placed.Fallback, err
	}
	dir := placed.Dir
	server := &failoverServer{
		name:    "broker",
		data:    filepath.Join(dir, "data"),
		sockets: dir,
		log:     filepath.Join(dir, "server.log"),
	}
	stopFailoverBroker = func() error {
		err := server.stopIfRunning()
		if removeErr := os.RemoveAll(dir); err == nil {
			err = removeErr
		}
		return err
	}
	if err := server.initdb(); err != nil {
		return server, placed.Fallback, err
	}
	return server, placed.Fallback, server.launch()
}

func startFailoverBroker(t *testing.T) *ciphertest.Rig {
	t.Helper()
	first, fallback := false, ""
	failoverBroker.once.Do(func() {
		first = true
		failoverBroker.server, fallback, failoverBroker.err = startFailoverBrokerServer()
	})
	server, err := failoverBroker.server, failoverBroker.err
	if err != nil && !first {
		t.Fatalf("the broker server of this test binary failed to start in an earlier test: %v", err)
	}
	if fallback != "" {
		t.Log(fallback)
	}
	if server != nil {
		t.Cleanup(func() { server.logIfFailed(t) })
	}
	if err != nil {
		t.Fatalf("start the broker server of this test binary: %v", err)
	}
	if first {
		t.Logf("the broker server of this test binary runs from %s until TestMain stops it", server.data)
	}
	t.Setenv("BROKER_TEST_DATABASE_URL", server.url())
	return ciphertest.NewRig(t)
}

func failoverDispatchOptions(t *testing.T, rig *ciphertest.Rig) dispatchOptions {
	t.Helper()
	return dispatchOptions{Env: map[string]string{
		"DISPATCH_SERVER_URL":                       revokeOrigin,
		"DISPATCH_AGENT_SECRETS_URL":                rig.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "dispatch-account-token", rig.UIToken),
	}}
}

type failoverProof struct {
	header http.Header
	jti    string
	issued time.Time
}

func newFailoverProof(t *testing.T, key *ecdsa.PrivateKey, presented string) failoverProof {
	t.Helper()
	header := brokerHeaders(t, key, presented, http.MethodGet, failoverRoute)
	signed := failoverProof{header: header}
	signed.jti, signed.issued = failoverClaims(t, header.Get("Dpop"))
	return signed
}

func failoverClaims(t *testing.T, proof string) (string, time.Time) {
	t.Helper()
	parts := strings.Split(proof, ".")
	if len(parts) != 3 {
		t.Fatalf("the proof has %d parts, want a compact JWS's 3", len(parts))
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode the proof's payload: %v", err)
	}
	var claims struct {
		JTI string `json:"jti"`
		IAT int64  `json:"iat"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil || claims.JTI == "" || claims.IAT == 0 {
		t.Fatalf("read the proof's jti and iat: %v", err)
	}
	return claims.JTI, time.Unix(claims.IAT, 0)
}

type failoverAnswer struct {
	status      int
	code        string
	retryAfter  string
	sinceIssued time.Duration
}

func (a failoverAnswer) String() string {
	return fmt.Sprintf("%d %s (Retry-After %q, %s after the proof's iat)", a.status, a.code, a.retryAfter, a.sinceIssued.Round(time.Millisecond))
}

func presentFailoverProof(t *testing.T, process *dispatchProcess, proof failoverProof) failoverAnswer {
	t.Helper()
	answer := process.send(t, http.MethodGet, failoverRoute, "", proof.header)
	return failoverAnswer{
		status:      answer.status,
		code:        answer.code(),
		retryAfter:  answer.header.Get("Retry-After"),
		sinceIssued: time.Since(proof.issued),
	}
}

func failoverReplayProblems(replay failoverAnswer) []string {
	var problems []string
	switch {
	case replay.status >= 200 && replay.status < 300:
		problems = append(problems, fmt.Sprintf("the replay was accepted, %s: a proof spent before the restart was spent again after it", replay))
	case replay.status != http.StatusUnauthorized || replay.code != apicode.BrokerTokenProofInvalid.Name():
		problems = append(problems, fmt.Sprintf("the replay was answered %s, want 401 %s", replay, apicode.BrokerTokenProofInvalid.Name()))
	}
	if replay.sinceIssued >= failoverWindow {
		problems = append(problems, fmt.Sprintf("the replay was answered %s after its proof's iat, past the proof's window of %s: its age alone refuses it", replay.sinceIssued.Round(time.Millisecond), failoverWindow))
	}
	return problems
}

func failoverStoreProblems(answer failoverAnswer, logged string) []string {
	var problems []string
	if answer.status != http.StatusServiceUnavailable || answer.code != apicode.ProofStoreUnavailable.Name() {
		problems = append(problems, fmt.Sprintf("the presentation was answered %s, want 503 %s", answer, apicode.ProofStoreUnavailable.Name()))
	}
	if answer.retryAfter == "" {
		problems = append(problems, fmt.Sprintf("the presentation was answered %s, with no Retry-After", answer))
	}
	if !strings.Contains(logged, failoverProofStoreLine) {
		problems = append(problems, fmt.Sprintf("Dispatch logged no line %q", failoverProofStoreLine))
	}
	if strings.Contains(logged, failoverBrokerLine) {
		problems = append(problems, fmt.Sprintf("Dispatch logged %q, naming the secrets broker, which answered", failoverBrokerLine))
	}
	return problems
}

func reportFailover(t *testing.T, what string, answer failoverAnswer, problems []string) {
	t.Helper()
	if len(problems) == 0 {
		t.Logf("failover verdict: PASS: %s: %s", what, answer)
		return
	}
	for _, problem := range problems {
		t.Errorf("failover verdict: FAIL: %s: %s", what, problem)
	}
}

// Proof spend across a database failover: a proof spent on the primary of a synchronous pair is
// refused after the standby is promoted and Dispatch restarted on it, inside the proof's window.
// The broker runs on a server of its own, so the token is still live after the failover, and a
// fresh proof of it is served on the promoted standby: the refusal is the spend's, not the
// token's or the server's. Dispatch is stopped first, with SIGTERM as a deploy stops it, and
// waited for, so only one process serves the drill's database at a time; the primary then stops
// as a crash does.
func TestAProofSpentBeforeAFailoverIsRefusedAfterIt(t *testing.T) {
	// Not parallel: it sets BROKER_TEST_DATABASE_URL (t.Setenv) for ciphertest.NewRig.
	primary, standby := startFailoverPair(t)
	rig := startFailoverBroker(t)
	options := failoverDispatchOptions(t, rig)
	before := startDispatchProcessWith(t, primary.url(), options)
	before.waitHealthy(t)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("make the caller's key: %v", err)
	}
	presented := brokerToken(t, rig, key)

	spent := newFailoverProof(t, key, presented)
	if first := presentFailoverProof(t, before, spent); first.status != http.StatusOK {
		t.Fatalf("failover verdict: FAIL: the proof's first presentation on the primary was answered %s, want 200", first)
	}
	before.Terminate(t)
	before.WaitExit(t, "SIGTERM")
	primary.stopImmediately(t)
	failoverRun(t, "pg_ctl", "-D", standby.data, "-w", "-t", "120", "promote")
	var recovering bool
	standby.query(t, []any{&recovering}, `select pg_is_in_recovery()`)
	if recovering {
		t.Fatal("the standby is still in recovery after pg_ctl promote")
	}
	after := startDispatchProcessWith(t, standby.url(), options)
	after.waitHealthy(t)

	replay := presentFailoverProof(t, after, spent)
	reportFailover(t, "the proof spent on the primary, presented again on the promoted standby", replay, failoverReplayProblems(replay))
	var held int
	standby.query(t, []any{&held}, `select count(*) from dpop_proofs where jti = $1`, spent.jti)
	t.Logf("failover verdict: the promoted standby holds %d record(s) of the proof spent on the primary", held)
	if fresh := presentFailoverProof(t, after, newFailoverProof(t, key, presented)); fresh.status != http.StatusOK {
		t.Errorf("failover verdict: FAIL: a fresh proof of the same token on the promoted standby was answered %s, want 200: the replay's refusal may not be the spend's", fresh)
	}
}

// Proof spend with the proof store stopped: a fresh proof presented while Dispatch's database
// is down is refused 503 PROOF_STORE_UNAVAILABLE with Retry-After, and Dispatch's log line names
// its proof store and not the secrets broker, which runs on a server of its own and answered. A
// fresh proof before the stop is served, so the refusal is the stop's.
func TestARequestWhileTheProofStoreIsStoppedGets503FromTheProofStore(t *testing.T) {
	// Not parallel: it sets BROKER_TEST_DATABASE_URL (t.Setenv) for ciphertest.NewRig.
	database := newFailoverServer(t, "dispatch")
	database.start(t)
	rig := startFailoverBroker(t)
	process := startDispatchProcessWith(t, database.url(), failoverDispatchOptions(t, rig))
	process.waitHealthy(t)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("make the caller's key: %v", err)
	}
	presented := brokerToken(t, rig, key)
	if served := presentFailoverProof(t, process, newFailoverProof(t, key, presented)); served.status != http.StatusOK {
		t.Fatalf("failover verdict: FAIL: a fresh proof before the stop was answered %s, want 200", served)
	}

	database.stopImmediately(t)
	from := len(process.Output.String())
	refused := presentFailoverProof(t, process, newFailoverProof(t, key, presented))
	logged := process.Output.String()[from:]
	if refused.code == apicode.ProofStoreUnavailable.Name() {
		logged = testwait.Until(t, "Dispatch to log the proof store's line", func() (string, bool) {
			logged := process.Output.String()[from:]
			return logged, strings.Contains(logged, failoverProofStoreLine)
		})
	}
	reportFailover(t, "a fresh proof while Dispatch's database is stopped", refused, failoverStoreProblems(refused, logged))
}

type failoverMemorySpends struct {
	mu    sync.Mutex
	spent map[string]bool
}

func (s *failoverMemorySpends) CheckAndSetDPoPProofUsed(_ context.Context, jti, _, _, _, htu string, _ time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := jti + " " + htu
	used := s.spent[key]
	s.spent[key] = true
	return used, nil
}

func failoverMemoryServer(t *testing.T, broker *ciphertokentest.StubBroker) http.Handler {
	t.Helper()
	verifier, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL:         broker.Server.URL,
		Account:           ciphertoken.NewAccountToken(dispatchcipher.TokenFileSetting, writeFile(t, "dispatch-account-token", "the-control's-own-account-token")),
		Origins:           []string{revokeOrigin},
		Replay:            &failoverMemorySpends{spent: map[string]bool{}},
		Address:           auth.ForwardedAddress,
		ServesReadOnly:    true,
		ServesResults:     true,
		ServesApproveOnly: true,
	})
	if err != nil {
		t.Fatalf("build the control's verifier: %v", err)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := verifier.Verify(r.Context(), r)
		switch {
		case err == nil:
			w.WriteHeader(http.StatusOK)
		case errors.Is(err, ciphertoken.ErrProofInvalid):
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": apicode.BrokerTokenProofInvalid.Name()})
		default:
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": "INTERNAL", "error": err.Error()})
		}
	})
}

func presentInProcess(t *testing.T, server http.Handler, proof failoverProof) failoverAnswer {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, failoverRoute, nil)
	for name, values := range proof.header {
		request.Header[name] = values
	}
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	var coded struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(response.Body.Bytes(), &coded)
	return failoverAnswer{
		status:      response.Code,
		code:        coded.Code,
		retryAfter:  response.Header().Get("Retry-After"),
		sinceIssued: time.Since(proof.issued),
	}
}

// Negative control: the drill's sequence on an in-process server whose
// replay store keeps its spends in memory, restarted as a new server with a new store. The store
// forgets the spend with its process, so the replay is accepted, and the drill's own judgment
// (failoverReplayProblems) reports it as the failure. A server that keeps one store and is not
// restarted refuses the replay, so the control's acceptance is the restart's. It starts no
// Postgres: the broker is a stub.
func TestAMemoryProofStoreAcceptsTheReplayAfterARestart(t *testing.T) {
	t.Parallel()
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	const presented = "an-access-token-of-the-control"
	broker.Says(presented, ciphertoken.Introspection{
		Active:       true,
		Session:      "ses_failover_control",
		Person:       "alice",
		ProjectScope: ciphertoken.ProjectScopeNamed,
		Projects:     []string{"EXAMPLE"},
		Scope:        "dispatch.write",
		ExpiresAt:    time.Now().Add(time.Hour).Unix(),
		ClientID:     ciphertoken.ExchangeClientID,
		Thumbprint:   caller.JKT(),
	})
	signed := caller.Signed(t, http.MethodGet, revokeOrigin+failoverRoute, presented)
	proof := failoverProof{header: signed.Header.Clone()}
	proof.jti, proof.issued = failoverClaims(t, signed.Header.Get("DPoP"))

	before := failoverMemoryServer(t, broker)
	if first := presentInProcess(t, before, proof); first.status != http.StatusOK {
		t.Fatalf("the proof's first presentation was answered %s, want 200", first)
	}
	if again := presentInProcess(t, before, proof); len(failoverReplayProblems(again)) != 0 {
		t.Fatalf("the replay on the same server, before any restart, was answered %s: %v; want it refused, or the control's acceptance says nothing of the restart", again, failoverReplayProblems(again))
	}

	replay := presentInProcess(t, failoverMemoryServer(t, broker), proof)
	problems := failoverReplayProblems(replay)
	if len(problems) == 0 || !strings.Contains(problems[0], "the replay was accepted") {
		t.Fatalf("the drill's judgment of a replay a memory store accepted after a restart, %s, reports %q; want the acceptance named as the failure", replay, problems)
	}
	t.Logf("failover verdict: control: the drill's judgment fails a memory store after a restart: %s", problems[0])
}
