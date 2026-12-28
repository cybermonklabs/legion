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

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type syncBuffer = logtest.Buffer

type contractRig struct {
	broker       *ciphertest.Rig
	srv          *Server
	sock         string
	sessionsPath string
	machineFile  string
	logBuf       *syncBuffer
	cancel       context.CancelFunc
	clock        *clocktest.Fake
}

func newContractRig(t *testing.T, options ...ciphertest.Option) *contractRig {
	t.Helper()
	return startContractHelper(t, ciphertest.NewRig(t, options...), machineFilePath(t), http.DefaultClient,
		func(s *Server) { s.Broker.Clock = clocktest.New(time.Now()) })
}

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
	exchangeUntilGiveUp(t, cr.srv)
	if err := cr.srv.Broker.Start(ctx); err != nil {
		t.Fatal(err)
	}
	cr.srv.Recover(ctx)
	go func() { defer close(served); _ = cr.srv.Serve(ctx, ln) }()
	return cr
}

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

const contractBrokerPollInterval = 5 * time.Second

func (cr *contractRig) approve(t *testing.T, code string) string {
	t.Helper()
	credentialID := cr.broker.DecideMachineLogin(t, code, true)
	fireFirstPollAfter(t, cr.srv.Broker, contractBrokerPollInterval)
	return credentialID
}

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

func (cr *contractRig) call(t *testing.T, req Request) Response {
	t.Helper()
	return replyOf(t, sendCall(t, cr.sock, req), "the helper's answer to "+strconv.Quote(req.Op))
}

func waitForIssued(t *testing.T, b *Broker) {
	t.Helper()
	testwait.Until(t, "the machine login to reach issued", func() (loginState, bool) {
		ls := b.LoginStatus()
		return ls, ls.State == "issued"
	})
}

func awaitLogLine(t *testing.T, buf *syncBuffer, line, what string) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		log := buf.String()
		return "log:\n" + log, strings.Contains(log, line)
	})
}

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

func TestContractLoginApprovalEnrollSignAndExpiry(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv).
	home := t.TempDir()
	t.Setenv("HOME", home)

	cr := newContractRig(t)
	b := cr.srv.Broker

	code, err := b.Login(context.Background(), cr.srv.Hostname)
	if err != nil {
		t.Fatalf("Broker.Login: %v", err)
	}
	if code == "" {
		t.Fatal("Login returned no confirmation code")
	}

	credentialID := cr.approve(t, code)

	waitForIssued(t, b)
	cred := b.cred.Load()
	if cred == nil || cred.id != credentialID {
		t.Fatalf("installed credential id %v, want %s", cred, credentialID)
	}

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

	reg := cr.call(t, Request{Op: "register", WaitSeconds: 10})
	if !reg.OK || reg.State != "enrolled" || reg.EnrollmentID == "" || reg.Operator != cr.broker.Operator {
		t.Fatalf("register: %+v", reg)
	}
	want := "contract-test-host:" + strconv.Itoa(os.Getpid()) + ":"
	if len(reg.RuntimeID) <= len(want) || reg.RuntimeID[:len(want)] != want {
		t.Fatalf("runtime_id %q must be <hostname>:<pid>:<ticks>", reg.RuntimeID)
	}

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

	if _, err := cr.broker.Store.Pool.Exec(context.Background(),
		`update launcher_credentials set expires_at = now() - interval '1 minute' where id = $1::uuid`, credentialID); err != nil {
		t.Fatalf("expire launcher credential: %v", err)
	}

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

// If this test fails because it is brittle, delete it.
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
	before := cr.fireFirstRenew(t)

	refused := `level=ERROR msg="the broker refused the launcher credential (expired or revoked, or a proof it could not verify, such as clock skew or an AGENT_SECRETS_URL mismatch); cleared: no session can enroll under this machine's credential; run: agent-secrets machine login, and have a human approve it" credential_id=` + credentialID + " code=LAUNCHER_INVALID"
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
