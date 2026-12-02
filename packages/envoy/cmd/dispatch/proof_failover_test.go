//go:build failover

// The failover drill of R4 of dispatch://INFRA-7327/spec, the surface check c-c-proof-spend drives:
// each broker-token proof is spent once across a failover of Dispatch's database, and a proof store
// that does not answer refuses with a code and a log line of its own. It runs in a Job, never in a
// pod beside other agents, with
//
//	go test -tags failover -count=1 -v -run '^(TestAProofSpentBeforeAFailoverIsRefusedAfterIt|TestARequestWhileTheProofStoreIsStoppedGets503FromTheProofStore|TestAMemoryProofStoreAcceptsTheReplayAfterARestart)$' ./cmd/dispatch
//
// from packages/envoy. The two drills start Postgres servers of their own with initdb and pg_ctl
// of Postgres 18 (failoverPostgresBin) and pg_basebackup from the PATH: Dispatch's database, as a
// primary with a synchronous standby where the drill fails one over, and a separate server for the
// secrets broker (ciphertest.NewRig), so the broker outlives the failover. A program that is
// missing, or a test run as root, which initdb and pg_ctl refuse, fails the drill: it never skips,
// since a skip would read as a pass in the Job's log. Every data directory is under t.TempDir() and
// every socket in a directory of testtmp's, and a cleanup stops each server with pg_ctl. A test
// binary killed before its cleanups leaves its servers running: pg_ctl -D <data> -m immediate stop
// ends one.
//
// Each verdict goes into the log as a line that starts "failover verdict:", which the Job copies
// out as it is produced. The drill's own judgment of the replay is failoverReplayProblems, and its
// control, TestAMemoryProofStoreAcceptsTheReplayAfterARestart, holds that judgment to failing a
// spend store that keeps its spends in process memory, as check c-c-proof-spend's negative control
// asks.

package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	dispatchcipher "github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dpopproof"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
)

// failoverPostgresBin is where the Legion worker image keeps Postgres 18's server programs, initdb
// and pg_ctl among them, off the PATH as Debian keeps them; pg_basebackup is on the PATH.
const failoverPostgresBin = "/usr/lib/postgresql/18/bin"

// failoverPort is the port every server of the drill is told. It binds no TCP port, since each
// server listens on no TCP address: it names the server's socket file, .s.PGSQL.5432, in a
// directory no other server uses, so every server can have the same one.
const failoverPort = "5432"

// failoverOrigin is Dispatch's origin in the drill (DISPATCH_SERVER_URL), which each proof names in
// its htu and the verifier checks it against.
const failoverOrigin = "http://127.0.0.1"

// failoverRoute is the route each presentation calls: a read that resolves its caller and writes
// nothing, so its answer is the credential's check and no more.
const failoverRoute = "/api/v1/whoami"

// failoverWindow is how long after its 'iat' a proof is accepted (ciphertoken.ProofClockSkew and
// ciphertoken.ProofLifespan): a replay answered later is refused for its age, whatever the store
// holds, so its refusal proves nothing about the spend.
const failoverWindow = ciphertoken.ProofLifespan + ciphertoken.ProofClockSkew

// Dispatch's two log lines of a broker-token presentation it could not judge (api's
// brokerTokenActor): its own proof store's, and the secrets broker's.
const (
	failoverProofStoreLine = "dispatch: the DPoP proof store could not record a proof"
	failoverBrokerLine     = "dispatch: the secrets broker could not be reached to check an access token"
)

// failoverServer is one Postgres server of the drill's own: its data directory, the directory of
// its one unix socket, and the file pg_ctl writes the server's output to.
type failoverServer struct {
	name    string
	data    string
	sockets string
	log     string
}

// failoverProgram is the path of the Postgres program name: in failoverPostgresBin, or on the PATH
// for pg_basebackup. A program that is missing fails t.
func failoverProgram(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(failoverPostgresBin, name)
	if name == "pg_basebackup" {
		found, err := exec.LookPath(name)
		if err != nil {
			t.Fatalf("the failover drill needs %s on the PATH: %v", name, err)
		}
		path = found
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the failover drill needs Postgres 18's %s: %v", name, err)
	}
	return path
}

// failoverRun runs a Postgres program and fails t with what it wrote when it fails. Its
// environment is the test's without any PG variable, so a PGHOST, PGUSER or PGPASSWORD of the pod
// it runs in reaches no server of the drill's.
func failoverRun(t *testing.T, program string, args ...string) {
	t.Helper()
	command := exec.Command(failoverProgram(t, program), args...)
	for _, variable := range os.Environ() {
		if !strings.HasPrefix(variable, "PG") {
			command.Env = append(command.Env, variable)
		}
	}
	if out, err := command.CombinedOutput(); err != nil {
		t.Fatalf("%s %s: %v\n%s", program, strings.Join(args, " "), err, out)
	}
}

// newFailoverServer makes the data directory of a server named name with initdb, with trust
// authentication, UTF8 and the C locale, and writes its settings: no TCP address, its one socket in
// a directory of its own, and JIT off, as Cloud SQL, which Dispatch runs on, has no JIT. extra are
// more settings, one "name = value" line each. It starts nothing.
func newFailoverServer(t *testing.T, name string, extra ...string) *failoverServer {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Fatal("the failover drill runs as root, and initdb and pg_ctl refuse to run as root")
	}
	server := &failoverServer{
		name:    name,
		data:    filepath.Join(t.TempDir(), "data"),
		sockets: testtmp.Dir(t, ".s.PGSQL."+failoverPort+".lock"),
	}
	server.log = filepath.Join(filepath.Dir(server.data), "server.log")
	failoverRun(t, "initdb", "-D", server.data, "-U", "postgres", "--auth=trust", "-E", "UTF8", "--no-locale", "--no-instructions")
	server.configure(t, append([]string{
		"listen_addresses = ''",
		"port = " + failoverPort,
		"max_connections = 300",
		"shared_buffers = 32MB",
		"jit = off",
	}, extra...)...)
	return server
}

// configure adds settings, one "name = value" line each, to the end of the server's
// postgresql.conf, where a later line of a name wins over an earlier one.
func (s *failoverServer) configure(t *testing.T, settings ...string) {
	t.Helper()
	settings = append(settings, "unix_socket_directories = '"+s.sockets+"'")
	conf, err := os.OpenFile(filepath.Join(s.data, "postgresql.conf"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("open %s's postgresql.conf: %v", s.name, err)
	}
	_, err = conf.WriteString("\n" + strings.Join(settings, "\n") + "\n")
	if closeErr := conf.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatalf("write %s's settings: %v", s.name, err)
	}
}

// start starts the server with pg_ctl and waits until it takes connections. A cleanup stops it
// with pg_ctl's immediate shutdown when the test ends, unless it is stopped already, and prints
// what it wrote when the test failed.
func (s *failoverServer) start(t *testing.T) {
	t.Helper()
	failoverRun(t, "pg_ctl", "-D", s.data, "-l", s.log, "-w", "-t", "120", "start")
	t.Cleanup(func() {
		if _, err := os.Stat(filepath.Join(s.data, "postmaster.pid")); err == nil {
			failoverRun(t, "pg_ctl", "-D", s.data, "-m", "immediate", "-w", "stop")
		}
		if t.Failed() {
			if written, err := os.ReadFile(s.log); err == nil {
				t.Logf("the %s server wrote:\n%s", s.name, written)
			}
		}
	})
}

// stopImmediately stops the server as a crash does: pg_ctl's immediate shutdown, which writes no
// shutdown checkpoint.
func (s *failoverServer) stopImmediately(t *testing.T) {
	t.Helper()
	failoverRun(t, "pg_ctl", "-D", s.data, "-m", "immediate", "-w", "stop")
}

// url is the URL of the server's postgres database as its superuser, postgres, over its socket:
// no host in its authority and the socket's directory in its host pair, which pgx reads as a unix
// socket's directory.
func (s *failoverServer) url() string {
	own := url.URL{
		Scheme: "postgres",
		User:   url.User("postgres"),
		Path:   "/postgres",
		// url.QueryEscape writes a space as a plus, which pgx, as libpq, reads as a plus.
		RawQuery: "host=" + strings.ReplaceAll(url.QueryEscape(s.sockets), "+", "%20") + "&port=" + failoverPort,
	}
	return own.String()
}

// query runs sql with args on the server's postgres database, scanning its one row into into.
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

// startFailoverPair starts Dispatch's database as a primary with a synchronous standby: the primary
// waits for the standby's flush of every commit (synchronous_standby_names = '*', synchronous_commit
// = on), as Cloud SQL writes each commit to its standby's zone, and the standby is a base backup of
// it that streams its WAL (pg_basebackup -R -X stream). The standby's own synchronous_standby_names
// is empty, so once promoted it commits with no standby of its own. It returns once the primary
// reports the standby synchronous, and logs the settings the drill ran under.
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
		sockets: testtmp.Dir(t, ".s.PGSQL."+failoverPort+".lock"),
	}
	standby.log = filepath.Join(filepath.Dir(standby.data), "server.log")
	failoverRun(t, "pg_basebackup", "-D", standby.data, "-R", "-X", "stream", "--checkpoint=fast",
		"-h", primary.sockets, "-p", failoverPort, "-U", "postgres")
	standby.configure(t, "synchronous_standby_names = ''")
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

// startFailoverBroker starts the secrets broker on a Postgres server of its own, which outlives
// every stop of Dispatch's: ciphertest.NewRig reads BROKER_TEST_DATABASE_URL, which the drill sets
// to that server itself, so the rig never skips for the variable's absence.
func startFailoverBroker(t *testing.T) *ciphertest.Rig {
	t.Helper()
	server := newFailoverServer(t, "broker")
	server.start(t)
	t.Setenv("BROKER_TEST_DATABASE_URL", server.url())
	return ciphertest.NewRig(t)
}

// failoverDispatchOptions are the options of every Dispatch the drill starts: it checks broker
// tokens at rig's broker, presenting rig's own account token, and proofs against failoverOrigin.
func failoverDispatchOptions(t *testing.T, rig *ciphertest.Rig) dispatchOptions {
	t.Helper()
	return dispatchOptions{Env: map[string]string{
		"DISPATCH_SERVER_URL":                       failoverOrigin,
		"DISPATCH_AGENT_SECRETS_URL":                rig.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "dispatch-account-token", rig.UIToken),
	}}
}

// failoverBrokerToken trades a subject token of a pod of the rig's DaemonExchangeAccount for an
// access token at the rig's token endpoint, proved with key, and answers the access token: a
// session's token, legion-daemon:EXAMPLE of project EXAMPLE acting for the rig's Operator, bound
// to key.
func failoverBrokerToken(t *testing.T, rig *ciphertest.Rig, key *ecdsa.PrivateKey) string {
	t.Helper()
	form := url.Values{
		"grant_type":         {cipherclient.GrantTypeTokenExchange},
		"client_id":          {oauthwire.ExchangeClientID},
		"subject_token":      {rig.MintSubjectToken(t, ciphertest.DaemonExchangeAccount, uuid.NewString())},
		"subject_token_type": {oauthwire.SubjectTokenTypeKubernetes},
	}
	request, err := http.NewRequest(http.MethodPost, rig.URL+cipherclient.TokenPath, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := (&http.Client{Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}).Do(request)
	if err != nil {
		t.Fatalf("trade at the broker: %v", err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	var traded struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(body, &traded); err != nil || response.StatusCode != http.StatusOK || traded.AccessToken == "" {
		t.Fatalf("trade at the broker: %d %s, want 200 and an access token", response.StatusCode, body)
	}
	return traded.AccessToken
}

// failoverProof is one presentation of an access token with a fresh proof of its key for
// failoverRoute: its headers, and the proof's 'jti' and 'iat' as the proof carries them.
type failoverProof struct {
	header http.Header
	jti    string
	issued time.Time
}

// newFailoverProof signs a fresh proof of key for GET failoverRoute at failoverOrigin, bound to
// presented by its 'ath'.
func newFailoverProof(t *testing.T, key *ecdsa.PrivateKey, presented string) failoverProof {
	t.Helper()
	hash := sha256.Sum256([]byte(presented))
	proof, err := dpopproof.Sign(key, http.MethodGet, failoverOrigin+failoverRoute, "", base64.RawURLEncoding.EncodeToString(hash[:]))
	if err != nil {
		t.Fatalf("sign a proof: %v", err)
	}
	signed := failoverProof{header: http.Header{"Authorization": {"DPoP " + presented}, "Dpop": {proof}}}
	signed.jti, signed.issued = failoverClaims(t, proof)
	return signed
}

// failoverClaims are the 'jti' and 'iat' of proof, a compact JWS, read without checking its
// signature.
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

// failoverAnswer is what one presentation was answered: its status, its code, its Retry-After, and
// how long after its proof's 'iat' the answer came.
type failoverAnswer struct {
	status      int
	code        string
	retryAfter  string
	sinceIssued time.Duration
}

func (a failoverAnswer) String() string {
	return fmt.Sprintf("%d %s (Retry-After %q, %s after the proof's iat)", a.status, a.code, a.retryAfter, a.sinceIssued.Round(time.Millisecond))
}

// presentFailoverProof sends proof's presentation to process and answers what it was answered.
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

// failoverReplayProblems is the drill's judgment of a proof presented again after the restart, the
// same proof a server accepted before it: each way the answer breaks R4, none where it holds. A
// replay accepted is the failure the drill exists to find, a proof spent twice across the restart.
// A refusal of any other code, or one that came after the proof's window (failoverWindow), when its
// age alone would refuse it, proves nothing about the spend.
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

// failoverStoreProblems is the drill's judgment of a fresh proof presented while Dispatch's
// database is stopped, with logged the lines Dispatch wrote from the presentation on: each way it
// breaks R4, none where it holds. The answer is the proof store's own refusal, 503
// PROOF_STORE_UNAVAILABLE with Retry-After, and the log line names the proof store and not the
// secrets broker, which answered.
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

// reportFailover logs each problem as an error of t and a verdict line, or the one verdict line of
// a pass.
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

// c-c-proof-spend on a database failover: a proof spent on the primary of a synchronous pair is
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
	presented := failoverBrokerToken(t, rig, key)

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

// c-c-proof-spend with the proof store stopped: a fresh proof presented while Dispatch's database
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
	presented := failoverBrokerToken(t, rig, key)
	if served := presentFailoverProof(t, process, newFailoverProof(t, key, presented)); served.status != http.StatusOK {
		t.Fatalf("failover verdict: FAIL: a fresh proof before the stop was answered %s, want 200", served)
	}

	database.stopImmediately(t)
	from := len(process.Output.String())
	refused := presentFailoverProof(t, process, newFailoverProof(t, key, presented))
	logged := process.Output.String()[from:]
	if refused.code == apicode.ProofStoreUnavailable.Name() {
		// Dispatch writes the line before it answers, but the test reads it from the process's
		// output pipe, which can lag the answer: wait for it before judging what it says.
		logged = testwait.Until(t, "Dispatch to log the proof store's line", func() (string, bool) {
			logged := process.Output.String()[from:]
			return logged, strings.Contains(logged, failoverProofStoreLine)
		})
	}
	reportFailover(t, "a fresh proof while Dispatch's database is stopped", refused, failoverStoreProblems(refused, logged))
}

// failoverMemorySpends is a DPoP replay store that keeps its spends in process memory, as the
// negative control of c-c-proof-spend asks: what one holds is gone when its process is, so a new
// one is a restart.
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

// failoverMemoryServer is the control's in-process server: the verifier Dispatch builds
// (brokerTokenVerifier), asking broker, with a new failoverMemorySpends as its replay store, behind
// a handler that answers what Dispatch answers of the outcomes the control meets: 200 for a caller
// it admits, 401 BROKER_TOKEN_PROOF_INVALID for a proof that did not verify, and 500 naming any
// other outcome. Each call is a new process.
func failoverMemoryServer(t *testing.T, broker *ciphertokentest.StubBroker) http.Handler {
	t.Helper()
	verifier, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL:         broker.Server.URL,
		Account:           ciphertoken.NewAccountToken(dispatchcipher.TokenFileSetting, writeFile(t, "dispatch-account-token", "the-control's-own-account-token")),
		Origins:           []string{failoverOrigin},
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

// presentInProcess sends proof's presentation to server and answers what it was answered.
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

// The negative control of c-c-proof-spend: the drill's sequence on an in-process server whose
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
	signed := caller.Signed(t, http.MethodGet, failoverOrigin+failoverRoute, presented)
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
