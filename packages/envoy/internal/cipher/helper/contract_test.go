// packages/envoy/internal/cipher/helper/contract_test.go
//go:build linux

package helper

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// syncBuffer is a buffer plus a mutex: slog's own handler serializes its Write calls, but a
// test reading the buffer's text back out (String) is a second, unsynchronized accessor racing
// those writes from the Server's own background goroutines (enrollLoop, renewLoop) — a real race
// -race catches, not a flaky artifact to suppress.
type syncBuffer = logtest.Buffer

// contractRig is a real Server + Broker (this package's own production types) pointed at a real
// broker (ciphertest.Rig) over a real unix socket — the lesson test's own rig, distinct from
// server_test.go's newRig/startRig, which point the same Server/Broker types at a hand-rolled
// fake. Only this file (and ciphertest itself) drives a genuine end-to-end broker.
type contractRig struct {
	broker       *ciphertest.Rig
	srv          *Server
	sock         string
	sessionsPath string
	machineFile  string
	logBuf       *syncBuffer
	cancel       context.CancelFunc
	// clock is the fake the Server's own timers run on, for a rig built by newContractRigOn, and
	// nil for any other rig (heldContractRig's Server runs on its holdingTransport's clock).
	clock *clocktest.Fake
}

// newContractRig mounts a real broker (ciphertest.NewRig, with options) and serves a helper
// against it (startContractHelper) with a machine file of its own. Its Broker runs on a fake
// clock of its own that starts at the wall clock's now, which approve moves to a login's first
// poll; its Server keeps the wall clock.
func newContractRig(t *testing.T, options ...ciphertest.Option) *contractRig {
	t.Helper()
	return startContractHelper(t, ciphertest.NewRig(t, options...), machineFilePath(t), http.DefaultClient,
		func(s *Server) { s.Broker.Clock = clocktest.New(time.Now()) })
}

// newContractRigOn is newContractRig with the Server's own timers (a register's wait, the
// retries' backoff, the renew cadence) on a fake of the row's own, kept on the rig
// (contractRig.clock), as newRigOn does for the fake broker's rig, so a row fires them rather
// than waiting them out. Its Broker runs on a second fake, apart from the Server's, which approve
// moves to a login's first poll, so a row's moves of the Server's fake never fire a wait of the
// Broker's.
func newContractRigOn(t *testing.T, options ...ciphertest.Option) *contractRig {
	t.Helper()
	fake := clocktest.New(time.Now())
	cr := startContractHelper(t, ciphertest.NewRig(t, options...), machineFilePath(t), http.DefaultClient,
		func(s *Server) {
			s.Clock = fake
			s.Broker.Clock = clocktest.New(time.Now())
		})
	cr.clock = fake
	return cr
}

// startContractHelper serves this package's own Server on a real unix socket, its Broker pointed
// at broker's URL and OperatorFile, keeping its login at machineFile and sending its broker calls
// through client, both logging to logBuf through one logger, and starts it as
// cmd/cipher-helper does: the Broker resumes any login machineFile holds, then the Server
// recovers its sessions and listens. Every registry/operator artifact lives under its own TempDir
// and the socket under a short temporary directory of its own, never under $HOME — the caller is
// expected to have set HOME to a separate, otherwise-untouched TempDir of its own so it can later
// assert nothing wrote there. Each tune runs on the Server, its Broker among it, before the
// Broker starts and the Server recovers or serves, so a field it sets (a Clock, for one) is set
// before any goroutine of either reads it.
func startContractHelper(t *testing.T, broker *ciphertest.Rig, machineFile string, client *http.Client, tune ...func(*Server)) *contractRig {
	t.Helper()
	artifacts := t.TempDir()
	logBuf := &syncBuffer{}
	sessionsPath := filepath.Join(artifacts, "sessions.json")
	cr := &contractRig{broker: broker, sessionsPath: sessionsPath, machineFile: machineFile, logBuf: logBuf}
	log := slog.New(slog.NewTextHandler(logBuf, nil))
	cr.srv = &Server{
		Registry: NewRegistry(sessionsPath),
		Broker:   &Broker{URL: cipheraddr.New(broker.URL), OperatorFile: broker.OperatorFile, MachineFile: machineFile, HTTP: client, Log: log},
		Hostname: "contract-test-host",
		PeerOf:   PeerOf,
		Log:      log,
		MinRenew: 50 * time.Millisecond,
	}
	cr.sock = filepath.Join(shortTempDir(t), "helper.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: cr.sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cr.cancel = cancel
	served := make(chan struct{})
	t.Cleanup(func() {
		// Remove closes each session's stop channel and ends watchExit, which closes the peer.
		for _, sess := range cr.srv.Registry.List() {
			cr.srv.Registry.Remove(sess)
		}
		cr.srv.Registry.Close()
		cancel()
		<-served
		cr.srv.Broker.Close()
	})
	for _, apply := range tune {
		apply(cr.srv)
	}
	if cr.srv.Clock == nil {
		// The moment the test's waits give up: a call the rig's client makes is not dropped
		// because the machine held it between its connect and its write. A rig on a fake keeps
		// DefaultExchangeBound, which only a move of the fake ends (registerWaits).
		cr.srv.ExchangeBound = testwait.UntilGiveUp(t)
	}
	if err := cr.srv.Broker.Start(ctx); err != nil {
		t.Fatal(err)
	}
	cr.srv.Recover(ctx)
	go func() { defer close(served); _ = cr.srv.Serve(ctx, ln) }()
	return cr
}

// login logs cr's helper in, has the rig's operator approve it and fires its first poll
// (approve), and waits for the credential.
func (cr *contractRig) login(t *testing.T) string {
	t.Helper()
	code, err := cr.srv.Broker.Login(context.Background(), cr.srv.Hostname)
	if err != nil {
		t.Fatalf("Broker.Login: %v", err)
	}
	credentialID := cr.approve(t, code)
	waitForIssued(t, cr.srv.Broker)
	return credentialID
}

// contractBrokerPollInterval is the device authorization's interval the real broker names: its
// OAuth provider's RFC8628TokenPollingInterval (internal/cipher/oauth/provider.go:294), 5 s, which
// ciphertest.Rig serves. It is the wait before each token poll of a contract rig's login
// (loginWait), which contractRig.approve fires.
const contractBrokerPollInterval = 5 * time.Second

// approve has the rig's operator approve code, the code of the login cr's helper has begun
// (Broker.Login), and only then moves the Broker's fake to that login's first token poll, the
// real broker's interval after the moment the fake stands at (fireFirstPollAfter), and returns
// the approved credential's id. The fire waits for the decision: the real broker answers a poll
// before it with authorization_pending (internal/cipher/api/refusal_record_test.go, the
// authorization_pending row), the helper then waits its interval again, and the next poll, fired
// at once and so inside the interval the broker counts on the wall clock, is answered slow_down
// (the slow_down row), which adds 5 s to the helper's interval (pollLogin, deviceIntervalStep).
func (cr *contractRig) approve(t *testing.T, code string) string {
	t.Helper()
	credentialID := cr.broker.DecideMachineLogin(t, code, true)
	fireFirstPollAfter(t, cr.srv.Broker, contractBrokerPollInterval)
	return credentialID
}

// fireFirstRenew fires the first renew of cr's session, for a rig built by newContractRigOn whose
// Server's fake nothing has moved, and returns the deadlines the move left pending (moveTo), which
// the row's wait for what the renew does compares with (awaitOnFake). The session's first renew
// waits a third of what is left of its hour's lease on the Server's fake (renewLoop), the one
// timer armed there more than a minute past the fake's start: the register's wait and a
// connection's deadline stand seconds out. Nothing has moved the fake, so its moment is its start.
func (cr *contractRig) fireFirstRenew(t *testing.T) []time.Time {
	t.Helper()
	start := cr.clock.Now()
	renew := testwait.Until(t, "the session's first renew, armed on the Server's fake more than a minute past its start", func() ([]time.Time, bool) {
		var late []time.Time
		for _, at := range cr.clock.Armed() {
			if at.Sub(start) > time.Minute {
				late = append(late, at)
			}
		}
		return late, len(late) == 1
	})
	return moveTo(cr.clock, renew[0])
}

// registerOnFake sends a register that waits up to wait seconds, for a rig built by
// newContractRigOn whose Server's fake the row does not move while the register waits, and
// returns its answer (replyOf). The session's enroll retries on that fake: an enroll that fails
// waits a second there before the next (enrollLoop's retryUntilStop, server.go:1516, 1405), which
// nothing in the row fires, and the register then waits its whole wait on the same fake
// (waitForRegister, server.go:849-854, 894). So the row waits until the register has answered or
// a session reads enrolled (awaitOnFake), and fails at once on any other wait the code arms on the
// fake than the register's own (registerWaits), each counted from the moment the register was
// sent.
func (cr *contractRig) registerOnFake(t *testing.T, wait int) Response {
	t.Helper()
	start := cr.clock.Now()
	before := cr.clock.Armed()
	replies := sendCall(t, cr.sock, Request{Op: "register", WaitSeconds: wait})
	awaitOnFake(t, cr.clock, "the register's answer, or its session enrolled", before, registerWaits(start, time.Duration(wait)*time.Second), func() (string, bool) {
		if len(replies) > 0 {
			return "the register has answered", true
		}
		var states []string
		for _, sess := range cr.srv.Registry.List() {
			st := sess.snapshot()
			if st.State == "enrolled" {
				return "a session reads enrolled", true
			}
			states = append(states, fmt.Sprintf("%s (last error %q)", st.State, st.LastError))
		}
		return fmt.Sprintf("no answer yet; the sessions read %v", states), false
	})
	return replyOf(t, replies, `the helper's answer to "register"`)
}

// call is rig.call for cr's helper: it sends one request (sendCall) and waits for its answer
// (replyOf), failing t on a transport error.
func (cr *contractRig) call(t *testing.T, req Request) Response {
	t.Helper()
	return replyOf(t, sendCall(t, cr.sock, req), "the helper's answer to "+strconv.Quote(req.Op))
}

// waitForIssued blocks until b's login reads issued, which for a login under way is when the
// background login poller installs the machine credential. That poll (pollLogin) waits the
// broker's interval on the Broker's clock (loginWait), a contract rig's fake, and so comes when
// the row fires it (approve).
func waitForIssued(t *testing.T, b *Broker) {
	t.Helper()
	testwait.Until(t, "the machine login to reach issued", func() (loginState, bool) {
		ls := b.LoginStatus()
		return ls, ls.State == "issued"
	})
}

// awaitLogLine waits until the helper's log in buf holds line, and fails saying what, with the
// log as it stands, when it never does.
func awaitLogLine(t *testing.T, buf *syncBuffer, line, what string) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		log := buf.String()
		return "log:\n" + log, strings.Contains(log, line)
	})
}

// --- wire-shape mirrors of the broker's HTTP API, for decoding the real broker's responses ---

type contractSelfResponse struct {
	EnrollmentID string `json:"enrollment_id"`
	Kind         string `json:"kind"`
	Operator     string `json:"operator"`
}

func contractDecode[T any](t *testing.T, body []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("decode response: %v (body: %s)", err, body)
	}
	return v
}

// TestContractLoginApprovalEnrollSignAndExpiry drives helper.Broker/Server against a real broker
// (ciphertest.NewRig) end to end: Broker.Login -> a human approves the pending machine login
// through the real UI routes, by its typed code and the operator's login -> LoginStatus reaches
// issued -> EnrollSessionKey mints a live enrollment -> a session register (the existing path)
// enrolls kind session -> sign produces a proof the real broker's own /v1/enrollments/self
// accepts -> the launcher credential is expired by direct SQL -> the next EnrollSessionKey names the login command
// again. It also proves the machine key, the session key, and every proof this test produced
// never reach a log line or the registry's own persisted sessions.json state file, and that
// nothing is written under $HOME but the machine file the Broker names (here outside it).
func TestContractLoginApprovalEnrollSignAndExpiry(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv).
	home := t.TempDir()
	t.Setenv("HOME", home)

	cr := newContractRig(t)
	b := cr.srv.Broker

	// --- Login (machine side) ---
	code, err := b.Login(context.Background(), cr.srv.Hostname)
	if err != nil {
		t.Fatalf("Broker.Login: %v", err)
	}
	if code == "" {
		t.Fatal("Login returned no confirmation code")
	}

	// --- approve (human/operator side, over the rig's own UI-bearer HTTP calls), then the poll ---
	credentialID := cr.approve(t, code)

	// --- LoginStatus reaches issued ---
	waitForIssued(t, b)
	cred := b.cred.Load()
	if cred == nil || cred.id != credentialID {
		t.Fatalf("installed credential id %v, want %s", cred, credentialID)
	}

	// --- EnrollSessionKey: a live enrollment ---
	boxKey, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	boxThumbprint, err := proof.Thumbprint(&boxKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	boxEnrollmentID, _, err := b.EnrollSessionKey(context.Background(), "box-"+t.Name(), boxThumbprint, nil, nil)
	if err != nil {
		t.Fatalf("EnrollSessionKey: %v", err)
	}
	if boxEnrollmentID == "" {
		t.Fatal("EnrollSessionKey returned no enrollment id")
	}

	// --- a session register (the existing path) enrolls kind session ---
	reg := cr.call(t, Request{Op: "register", WaitSeconds: 10})
	if !reg.OK || reg.State != "enrolled" || reg.EnrollmentID == "" || reg.Operator != cr.broker.Operator {
		t.Fatalf("register: %+v", reg)
	}
	want := "contract-test-host:" + strconv.Itoa(os.Getpid()) + ":"
	if len(reg.RuntimeID) <= len(want) || reg.RuntimeID[:len(want)] != want {
		t.Fatalf("runtime_id %q must be <hostname>:<pid>:<ticks>", reg.RuntimeID)
	}

	// --- sign produces a proof the real broker's /v1/enrollments/self accepts ---
	signed := cr.call(t, Request{Op: "sign", Method: http.MethodGet, URL: cr.broker.URL + "/v1/enrollments/self"})
	if !signed.OK || signed.Proof == "" || signed.EnrollmentID != reg.EnrollmentID {
		t.Fatalf("sign: %+v", signed)
	}
	status, body := cr.broker.Req(t, http.MethodGet, "/v1/enrollments/self", map[string]string{"Proof": signed.Proof}, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /v1/enrollments/self (real broker) = %d: %s", status, body)
	}
	self := contractDecode[contractSelfResponse](t, body)
	if self.EnrollmentID != reg.EnrollmentID || self.Kind != "session" || self.Operator != cr.broker.Operator {
		t.Fatalf("self = %+v, want enrollment_id=%s kind=session operator=%s", self, reg.EnrollmentID, cr.broker.Operator)
	}

	// --- expire the credential by direct SQL; the broker needs no restart: expiry is read from
	// the row on every AuthenticateLauncher call, never cached in memory ---
	if _, err := cr.broker.Store.Pool.Exec(context.Background(),
		`update launcher_credentials set expires_at = now() - interval '1 minute' where id = $1::uuid`, credentialID); err != nil {
		t.Fatalf("expire launcher credential: %v", err)
	}

	// --- the next EnrollSessionKey names the login command ---
	secondKey, err := proof.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	secondThumbprint, err := proof.Thumbprint(&secondKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	refused := cr.call(t, Request{Op: "enroll-session-key", RuntimeID: "box-2-" + t.Name(), Thumbprint: secondThumbprint})
	if refused.OK || refused.Code != CodeEnrollFailed || !strings.Contains(refused.Error, "agent-secrets machine login") {
		t.Fatalf("enroll-session-key after expiry: %+v, want %s naming the login command", refused, CodeEnrollFailed)
	}
	if b.cred.Load() != nil {
		t.Fatal("an expired credential (401 LAUNCHER_INVALID) must clear the in-memory credential")
	}
	if status := cr.call(t, Request{Op: "login-status"}); !status.OK || status.LoginState != "expired" || !status.LoginRefused {
		t.Fatalf("login-status after the broker refused the expired credential: %+v, want expired and refused", status)
	}

	// --- neither the machine key, the session key, nor any proof this test produced ever
	// touches disk or a log line; the credential id itself is not secret, so it is never
	// asserted absent ---
	sess := cr.srv.Registry.Get(os.Getpid())
	if sess == nil {
		t.Fatal("the registered session must still be resolvable by this test's own pid")
	}
	secrets := [][]byte{cred.key.D.Bytes(), sess.identity().Key.D.Bytes(), boxKey.D.Bytes(), secondKey.D.Bytes()}
	logText := cr.logBuf.String()
	for _, raw := range secrets {
		for _, encoded := range []string{hex.EncodeToString(raw), base64.StdEncoding.EncodeToString(raw)} {
			if strings.Contains(logText, encoded) {
				t.Fatalf("a private key's raw bytes appear in the log: %q", encoded)
			}
		}
	}
	for _, token := range []string{code, signed.Proof} {
		if token != "" && strings.Contains(logText, token) {
			t.Fatalf("a bearer-shaped token appears in the log verbatim: %q", token)
		}
	}
	if strings.Contains(logText, "Bearer") {
		t.Fatal("the log must never carry a bearer-shaped token (this design has none)")
	}

	// --- the persisted session-registry state file (sessions.json) must never carry key
	// material either: Record has no key field today, but a future regression that serialized
	// one in would land here, not just in the log. register already triggered a Save once this
	// session enrolled; call it again for a deterministic read of the current state. ---
	if err := cr.srv.Registry.Save(); err != nil {
		t.Fatalf("save session state file: %v", err)
	}
	stateBytes, err := os.ReadFile(cr.sessionsPath)
	if err != nil {
		t.Fatalf("read session state file: %v", err)
	}
	stateText := string(stateBytes)
	for _, raw := range secrets {
		for _, encoded := range []string{hex.EncodeToString(raw), base64.StdEncoding.EncodeToString(raw)} {
			if strings.Contains(stateText, encoded) {
				t.Fatalf("a private key's raw bytes appear in the persisted session state file: %q", encoded)
			}
		}
	}

	files := 0
	if err := filepath.WalkDir(home, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			files++
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if files != 0 {
		t.Fatalf("nothing must ever write under HOME; found %d file(s)", files)
	}
}

// TestContractARefusedLauncherCredentialIsAnErrorAndTheHelperKeepsServing reproduces a machine
// login dying under a running helper, against a real broker: the credential passes its expiry
// on the broker (direct SQL, as BROKER_LAUNCHER_CREDENTIAL_SECONDS elapsing would) and a session
// registers after it. The helper keeps serving — register, sessions and login-status all answer —
// but says at ERROR that the broker refused the credential and that the session cannot enroll and
// why, where a minute-by-minute stream of retry warnings once hid it for hours.
func TestContractARefusedLauncherCredentialIsAnErrorAndTheHelperKeepsServing(t *testing.T) {
	t.Parallel()
	cr := newContractRig(t)
	credentialID := cr.login(t)
	if _, err := cr.broker.Store.Pool.Exec(context.Background(),
		`update launcher_credentials set expires_at = now() - interval '1 minute' where id = $1::uuid`, credentialID); err != nil {
		t.Fatalf("expire launcher credential: %v", err)
	}

	if reg := cr.call(t, Request{Op: "register"}); !reg.OK || reg.EnrollmentID != "" {
		t.Fatalf("register after the credential expired: %+v; want OK and not enrolled", reg)
	}
	const cannotEnroll = `level=ERROR msg="session cannot enroll: the helper holds no launcher credential; run: agent-secrets machine login, and have a human approve it"`
	awaitLogLine(t, cr.logBuf, cannotEnroll, "no ERROR says the session cannot enroll")
	log := cr.logBuf.String()
	refused := `level=ERROR msg="the broker refused the launcher credential (expired or revoked, or a proof it could not verify, such as clock skew or an AGENT_SECRETS_URL mismatch); cleared: no session can enroll under this machine's credential; run: agent-secrets machine login, and have a human approve it" credential_id=` + credentialID + " code=LAUNCHER_INVALID"
	why := `why="the broker refused the launcher credential (expired or revoked, or a proof it could not verify, such as clock skew or an AGENT_SECRETS_URL mismatch)"`
	if !strings.Contains(log, refused) || !strings.Contains(log, why) {
		t.Fatalf("log:\n%s\nwant %s, and the session's error naming %s", log, refused, why)
	}
	if strings.Contains(log, `level=WARN msg="enroll failed; retrying"`) {
		t.Fatalf("a missing credential is an ERROR, never a retry warning; log:\n%s", log)
	}

	if sessions := cr.call(t, Request{Op: "sessions"}); !sessions.OK || len(sessions.Sessions) != 1 || sessions.Sessions[0].State != "enrolling" {
		t.Fatalf("sessions after the refusal: %+v; want the one session, still enrolling", sessions)
	}
	if status := cr.call(t, Request{Op: "login-status"}); !status.OK || status.LoginState != "expired" || !status.LoginRefused || status.CredentialDropped != dropRefused || status.CredentialHeld {
		t.Fatalf("login-status after the refusal: %+v; want expired, refused by the broker, none held", status)
	}
}

// TestContractLoginStatusNamesWhenTheLauncherCredentialExpires: the real broker's issued poll
// carries the minted credential's expiry, and login-status hands it on, so a human sees the
// deadline for the next machine login before the credential lapses.
func TestContractLoginStatusNamesWhenTheLauncherCredentialExpires(t *testing.T) {
	t.Parallel()
	cr := newContractRig(t)
	credentialID := cr.login(t)
	var minted time.Time
	if err := cr.broker.Store.Pool.QueryRow(context.Background(), `select expires_at from launcher_credentials where id = $1::uuid`, credentialID).Scan(&minted); err != nil {
		t.Fatalf("read the minted credential's expiry: %v", err)
	}
	status := cr.call(t, Request{Op: "login-status"})
	if want := minted.UTC().Format(time.RFC3339); !status.OK || !status.CredentialHeld || status.CredentialExpiresAt != want {
		t.Fatalf("login-status: %+v; want the credential held, expiring at %s", status, want)
	}
}

// TestContractRevokingTheMachineLoginEndsItsSessionsAndTheHelperDropsIt: the person who approved
// the machine login a running helper holds revokes it, as Dispatch's machine-login page does (the
// broker's UI route). Nothing tells the helper, and nothing needs to: the revoke ends the helper's
// session, so the session's next renew is refused; revoking that lapsed enrollment through the
// launcher route is refused 401 LAUNCHER_INVALID, so the helper drops the credential, says at
// ERROR that the broker refused it, and login-status reports no credential held.
func TestContractRevokingTheMachineLoginEndsItsSessionsAndTheHelperDropsIt(t *testing.T) {
	t.Parallel()
	cr := newContractRigOn(t, ciphertest.WithLease(time.Hour))
	credentialID := cr.login(t)
	reg := cr.registerOnFake(t, 10)
	if !reg.OK || reg.State != "enrolled" || reg.EnrollmentID == "" {
		t.Fatalf("register: %+v, want the session enrolled", reg)
	}

	status, body := cr.broker.UI(t, http.MethodPost, "/v1/launcher-credentials/"+credentialID+"/revoke-by-approver",
		map[string]any{"approver": cr.broker.Operator})
	if status != http.StatusOK {
		t.Fatalf("revoke the machine login = %d: %s", status, body)
	}
	// The row fires the session's first renew once the revoke has ended the session it renews.
	before := cr.fireFirstRenew(t)

	refused := `level=ERROR msg="the broker refused the launcher credential (expired or revoked, or a proof it could not verify, such as clock skew or an AGENT_SECRETS_URL mismatch); cleared: no session can enroll under this machine's credential; run: agent-secrets machine login, and have a human approve it" credential_id=` + credentialID + " code=LAUNCHER_INVALID"
	// The refused renew sends the session to revoke its lapsed enrollment, which the broker
	// refuses 401 LAUNCHER_INVALID. The helper logs that line as it drops the credential
	// (clearOnInvalid) and only then arms the revoke's retry on the
	// Server's fake (revokeLapsed, server.go:1815-1822, 1405), so the row expects no other wait on
	// that fake: a renew that fails another way arms a wait nothing fires, and fails the row.
	awaitOnFake(t, cr.clock, "the helper never logged its credential refused", before, nil, func() (string, bool) {
		log := cr.logBuf.String()
		return "log:\n" + log, strings.Contains(log, refused)
	})
	log := cr.logBuf.String()
	if !strings.Contains(log, `msg="renew refused; revoking the lapsed enrollment before enrolling again"`) ||
		!strings.Contains(log, "code=ENROLLMENT_NOT_LIVE enrollment_id="+reg.EnrollmentID) {
		t.Fatalf("log:\n%s\nwant the session's renew refused ENROLLMENT_NOT_LIVE for %s", log, reg.EnrollmentID)
	}
	if status := cr.call(t, Request{Op: "login-status"}); !status.OK || status.CredentialHeld || !status.LoginRefused || status.CredentialDropped != dropRefused || status.LoginState != "expired" {
		t.Fatalf("login-status after the revoke: %+v; want expired, refused by the broker, none held", status)
	}
	if sessions := cr.call(t, Request{Op: "sessions"}); !sessions.OK || len(sessions.Sessions) != 1 || sessions.Sessions[0].State != "enrolling" {
		t.Fatalf("sessions after the revoke: %+v; want the one session, no longer enrolled", sessions)
	}
}

// TestContractSignLauncherProvesTheOperatorRoutes: a launcher proof sign-launcher signs for the
// operator's shell is one the real broker's operator routes accept. GET /v1/operator/machines
// answers this machine's own login, the held credential on this helper's host; and since the proof
// names its method and URL, the broker refuses one replayed against another route.
func TestContractSignLauncherProvesTheOperatorRoutes(t *testing.T) {
	t.Parallel()
	cr := newContractRig(t)
	credentialID := cr.login(t)

	signed := cr.call(t, Request{Op: "sign-launcher", Method: http.MethodGet, URL: cr.broker.URL + "/v1/operator/machines"})
	if !signed.OK || signed.Proof == "" {
		t.Fatalf("sign-launcher: %+v", signed)
	}
	status, body := cr.broker.Req(t, http.MethodGet, "/v1/operator/machines", map[string]string{"Proof": signed.Proof}, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /v1/operator/machines (real broker) = %d: %s", status, body)
	}
	machines := contractDecode[struct {
		Credentials []struct {
			CredentialID string `json:"credential_id"`
			Host         string `json:"host"`
		} `json:"credentials"`
	}](t, body)
	if len(machines.Credentials) != 1 || machines.Credentials[0].CredentialID != credentialID || machines.Credentials[0].Host != cr.srv.Hostname {
		t.Fatalf("machines = %s, want this machine's login %s on %s alone", body, credentialID, cr.srv.Hostname)
	}

	grants := cr.call(t, Request{Op: "sign-launcher", Method: http.MethodGet, URL: cr.broker.URL + "/v1/operator/grants"})
	if status, body := cr.broker.Req(t, http.MethodGet, "/v1/operator/machines", map[string]string{"Proof": grants.Proof}, nil); status != http.StatusUnauthorized {
		t.Fatalf("a proof for /v1/operator/grants sent to /v1/operator/machines = %d: %s, want 401", status, body)
	}
}
