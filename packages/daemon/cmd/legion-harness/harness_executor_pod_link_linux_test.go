package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/net/http2"

	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/terminationlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/tunnel"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

const (
	podTestClaim      = "claim-a"
	podTestGeneration = 3
	podTestBroker     = "https://broker.test"
	podTestUID        = "pod-uid-1"
	podTestEnrolment  = "enrolment-1"
)

// fakeSigner is the broker client's signer as the contract states it: it signs only its own
// broker's enrolment URL for the claim and the nonce of the exporter it is given.
type fakeSigner struct{}

func (fakeSigner) HarnessEnrollmentExporter(state tls.ConnectionState, claim string) ([]byte, error) {
	return tunnel.Exporter(state, claim)
}

func (fakeSigner) HarnessEnrollmentNonce(exporter []byte) string {
	return base64.RawURLEncoding.EncodeToString(exporter)
}

func (fakeSigner) SignHarnessEnrollmentProof(key *ecdsa.PrivateKey, enrollmentID, broker, claim, target string, exporter []byte, _ time.Time) (string, error) {
	want, err := url.JoinPath(broker, "v1", "harness-enrollments", claim, base64.RawURLEncoding.EncodeToString(exporter))
	if err != nil || target != want || key == nil || len(exporter) != 32 {
		return "", fmt.Errorf("refuse to sign %q", target)
	}
	return "signed " + enrollmentID + " " + target, nil
}

// podRegistration is a registration as the fake harness got it, with the executor's termination
// message as it was at that moment.
type podRegistration struct {
	registration sessionlog.Registration
	termination  string
}

// podHarness is the central harness as a pod's executor meets it: tunnel.Accept with a verifier
// that relays the enrolment and checks the signer's proof, and tunnel.LogHandler over a log that
// records renewals.
type podHarness struct {
	addr        string
	clientTLS   *tls.Config
	termination string

	mu         sync.Mutex
	enrols     []tunnel.Enrol
	admitted   []tunnel.Peer
	registered []podRegistration
	refuse     error
	hold       chan struct{}
	live       uuid.UUID
	renewed    int
	conns      []net.Conn
	serve      chan *http2.ClientConn
}

func newPodHarness(t *testing.T, termination string) *podHarness {
	t.Helper()
	serverTLS, clientTLS := podTestTLS(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	h := &podHarness{addr: ln.Addr().String(), clientTLS: clientTLS, termination: termination, serve: make(chan *http2.ClientConn, 8)}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go h.accept(tls.Server(conn, serverTLS))
		}
	}()
	t.Cleanup(h.drop)
	return h
}

func (h *podHarness) accept(conn *tls.Conn) {
	peer, err := tunnel.Accept(context.Background(), conn, h)
	if err != nil {
		return
	}
	h.mu.Lock()
	h.conns = append(h.conns, peer.Conn)
	h.mu.Unlock()
	switch peer.Link {
	case tunnel.LinkLog:
		(&http2.Server{}).ServeConn(peer.Conn, &http2.ServeConnOpts{Handler: tunnel.LogHandler(podLog{h: h}, h, peer, nil)})
	case tunnel.LinkServe:
		cc, err := (&http2.Transport{}).NewClientConn(peer.Conn)
		if err != nil {
			_ = peer.Conn.Close()
			return
		}
		h.serve <- cc
	}
}

// drop closes every link the harness holds, as a harness restart would.
func (h *podHarness) drop() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, conn := range h.conns {
		_ = conn.Close()
	}
	h.conns = nil
}

func (h *podHarness) Enrol(_ context.Context, claim string, generation uint64, thumbprint, podToken string) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.enrols = append(h.enrols, tunnel.Enrol{Thumbprint: thumbprint, PodToken: podToken})
	return podTestEnrolment, nil
}

func (h *podHarness) ProofURL(claim, nonce string) (string, error) {
	return url.JoinPath(podTestBroker, "v1", "harness-enrollments", claim, nonce)
}

func (h *podHarness) Verify(_ context.Context, claim string, _ uint64, nonce, proof string) (string, error) {
	target, err := h.ProofURL(claim, nonce)
	if err != nil || proof != "signed "+podTestEnrolment+" "+target {
		return "", &tunnel.Refusal{Code: tunnel.CodeProof, Reason: "not the signer's proof for this connection"}
	}
	return podTestUID, nil
}

func (h *podHarness) Admit(_ context.Context, peer tunnel.Peer) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.admitted = append(h.admitted, tunnel.Peer{Link: peer.Link, Incarnation: peer.Incarnation, PodUID: peer.PodUID})
	if peer.Incarnation != uuid.Nil && peer.Incarnation != h.live {
		return &tunnel.Refusal{Code: tunnel.CodeIncarnation, Reason: "not the live registration"}
	}
	return nil
}

func (h *podHarness) Register(_ context.Context, peer tunnel.Peer, r sessionlog.Registration) (sessionlog.ExecutorCredential, error) {
	body, _ := os.ReadFile(h.termination)
	h.mu.Lock()
	hold := h.hold
	h.registered = append(h.registered, podRegistration{registration: r, termination: string(body)})
	refuse := h.refuse
	h.mu.Unlock()
	if hold != nil {
		<-hold
	}
	if refuse != nil {
		return sessionlog.ExecutorCredential{}, refuse
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.live = r.Incarnation
	return sessionlog.ExecutorCredential{ExecutorID: peer.ExecutorID, Incarnation: r.Incarnation, Token: "harness-token"}, nil
}

func (h *podHarness) Resume(_ context.Context, peer tunnel.Peer, incarnation uuid.UUID) (sessionlog.ExecutorCredential, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if incarnation != h.live {
		return sessionlog.ExecutorCredential{}, &tunnel.Refusal{Code: tunnel.CodeIncarnation, Reason: "replaced"}
	}
	return sessionlog.ExecutorCredential{ExecutorID: peer.ExecutorID, Incarnation: incarnation, Token: "harness-token"}, nil
}

func (h *podHarness) snapshot() (enrols []tunnel.Enrol, admitted []tunnel.Peer, registered []podRegistration, renewed int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]tunnel.Enrol(nil), h.enrols...), append([]tunnel.Peer(nil), h.admitted...), append([]podRegistration(nil), h.registered...), h.renewed
}

// podLog is the harness log behind the log link. A call the tests do not expect panics in the
// harness's handler and fails the call.
type podLog struct {
	executor.Log
	h *podHarness
}

func (l podLog) RenewExecutor(context.Context, string, uuid.UUID) error {
	l.h.mu.Lock()
	defer l.h.mu.Unlock()
	l.h.renewed++
	return nil
}

func (l podLog) ExecutorStops(context.Context, string, uuid.UUID) ([]sessionlog.ExecutorStop, error) {
	return nil, nil
}

func (l podLog) FinishExecutorStop(context.Context, sessionlog.ExecutorCredential, sessionlog.ExecutorStop) error {
	return nil
}

// podSetup is a pod executor's setup against this harness, with its directories in the test's
// temporary directory and the fake signer and agent-secrets.
func (h *podHarness) setup(t *testing.T, agentSecrets string) podSetup {
	t.Helper()
	root := t.TempDir()
	return podSetup{
		flags: podFlags{
			harnessAddress: h.addr, harnessServerName: podTestServerName, claim: podTestClaim, generation: podTestGeneration,
			podUID: podTestUID, brokerURL: podTestBroker, podTokenFile: writeFile(t, "pod-token", "pod-token-1\n"),
			enrollmentDir: filepath.Join(root, "enrolment"), savedDir: filepath.Join(root, "saved"),
			launcherSocketDir: filepath.Join(root, "sockets"), readyzListen: "127.0.0.1:0", terminationMessagePath: h.termination,
		},
		ef: executorFlags{
			recordDir: filepath.Join(root, "records"), outputDir: filepath.Join(root, "output"),
			toolwrap: testHelperBinary(t, "LEGION_TEST_TOOLWRAP", "legion-toolwrap"),
			toolreap: testHelperBinary(t, "LEGION_TEST_TOOLREAP", "legion-toolreap"),
		},
		tls:           h.clientTLS,
		signer:        fakeSigner{},
		agentSecrets:  agentSecrets,
		terminate:     func(incarnation uuid.UUID) error { return terminationlog.Append(h.termination, incarnation) },
		backoffBase:   10 * time.Millisecond,
		backoffMax:    100 * time.Millisecond,
		renewDelay:    10 * time.Millisecond,
		now:           time.Now,
		namespacesOff: true,
	}
}

func waitFor(t *testing.T, what string, within time.Duration, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("waited %s for %s", within, what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func readyzStatus(t *testing.T, addr string) int {
	t.Helper()
	resp, err := http.Get("http://" + addr + "/readyz")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// A pod's executor enrols its key once through the harness, registers on its log link with its
// incarnation already in its termination message, serves the executor protocol on its serve link
// under the token the harness issued, renews over the log link, and resumes its incarnation on each
// link it opens again.
func TestPodExecutorServesThroughTheHarness(t *testing.T) {
	t.Parallel()
	h := newPodHarness(t, writeFile(t, "termination-log", ""))
	h.hold = make(chan struct{})
	agentSecrets, runs := fakeAgentSecrets(t, -1)
	s := h.setup(t, agentSecrets)
	listening := make(chan string, 1)
	s.listening = func(addr string) { listening <- addr }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- runPodExecutor(ctx, s, slog.New(slog.DiscardHandler)) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("runPodExecutor = %v, want nil after its context ended", err)
		}
	}()
	readyz := <-listening

	waitFor(t, "the registration to reach the harness", 20*time.Second, func() bool {
		_, _, registered, _ := h.snapshot()
		return len(registered) == 1
	})
	if got := readyzStatus(t, readyz); got != http.StatusServiceUnavailable {
		t.Fatalf("/readyz before the first registration answered = %d, want 503", got)
	}
	close(h.hold)
	waitFor(t, "/readyz to answer 200", 10*time.Second, func() bool { return readyzStatus(t, readyz) == http.StatusOK })

	enrols, admitted, registered, _ := h.snapshot()
	if len(enrols) != 1 || enrols[0] != (tunnel.Enrol{Thumbprint: "thumb-1", PodToken: "pod-token-1"}) {
		t.Fatalf("enrolments relayed %+v, want one with keygen's thumbprint and the pod's token", enrols)
	}
	incarnation := registered[0].registration.Incarnation
	if registered[0].termination != incarnation.String()+"\n" {
		t.Fatalf("when the harness got the registration of %s the termination message held %q", incarnation, registered[0].termination)
	}
	if registered[0].registration.ID != tunnel.ExecutorID(podTestClaim, podTestGeneration) {
		t.Fatalf("registered executor %q, want %q", registered[0].registration.ID, tunnel.ExecutorID(podTestClaim, podTestGeneration))
	}
	if admitted[0].Link != tunnel.LinkLog || admitted[0].Incarnation != uuid.Nil || admitted[0].PodUID != podTestUID {
		t.Fatalf("the first link admitted %+v, want an unregistered log link of %s", admitted[0], podTestUID)
	}
	if body, err := os.ReadFile(filepath.Join(s.flags.enrollmentDir, enrolmentIDFile)); err != nil || string(body) != podTestEnrolment+"\n" {
		t.Fatalf("the enrolment file holds %q, %v; want %s", body, err, podTestEnrolment)
	}

	kill := func(cc *http2.ClientConn, token string) error {
		client := command.NewClient("https://executor", token, &http.Client{Transport: cc})
		return client.Kill(ctx, command.Kill{Session: uuid.New(), Call: "call-1", Epoch: 1})
	}
	var cc *http2.ClientConn
	select {
	case cc = <-h.serve:
	case <-time.After(20 * time.Second):
		t.Fatal("no serve link reached the harness")
	}
	if err := kill(cc, "not-the-token"); err == nil {
		t.Fatal("the executor ran a command with another token than the harness issued")
	}
	if err := kill(cc, "harness-token"); err != nil {
		t.Fatalf("a command over the serve link: %v", err)
	}

	waitFor(t, "a renewal over the log link", 2*sessionlog.ExecutorLease/6+5*time.Second, func() bool {
		_, _, _, renewed := h.snapshot()
		return renewed >= 1
	})
	if got := fakeRuns(t, runs); len(got) == 0 || got[0] != "keygen "+s.flags.enrollmentDir || !strings.Contains(strings.Join(got, "\n"), "renew renew --pod-token-file "+s.flags.podTokenFile+" key_dir="+s.flags.enrollmentDir+" url="+podTestBroker) {
		t.Fatalf("agent-secrets runs %q, want keygen, then the lease renewer with the key directory and the broker", got)
	}

	// The harness restarts: both links open again, resuming the registered incarnation.
	h.drop()
	select {
	case cc = <-h.serve:
	case <-time.After(20 * time.Second):
		t.Fatal("the serve link did not open again")
	}
	if err := kill(cc, "harness-token"); err != nil {
		t.Fatalf("a command over the reopened serve link: %v", err)
	}
	waitFor(t, "the log link to open again", 2*sessionlog.ExecutorLease/6+5*time.Second, func() bool {
		_, admitted, _, _ := h.snapshot()
		for _, p := range admitted[1:] {
			if p.Link == tunnel.LinkLog {
				return true
			}
		}
		return false
	})
	enrols, admitted, registered, _ = h.snapshot()
	for _, p := range admitted[1:] {
		if p.Incarnation != incarnation {
			t.Fatalf("a link opened after the registration named incarnation %s, want %s: %+v", p.Incarnation, incarnation, admitted)
		}
	}
	if len(enrols) != 1 || len(registered) != 1 {
		t.Fatalf("after the links opened again the harness relayed %d enrolments and got %d registrations, want 1 and 1", len(enrols), len(registered))
	}
}

// podRegistrarFor is a registrar on a log link to h, for a key that is enrolled already.
func podRegistrarFor(t *testing.T, h *podHarness, terminate func(uuid.UUID) error) *podRegistrar {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "key.pem"), podKeyPEM(t), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, enrolmentIDFile), []byte(podTestEnrolment+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	enrolment, err := openEnrolment(context.Background(), "/nonexistent/agent-secrets", dir, "/nonexistent/token")
	if err != nil {
		t.Fatal(err)
	}
	key, err := loadEnrolmentKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	client := &tunnel.Client{
		Address: h.addr, TLS: h.clientTLS, Claim: podTestClaim, Generation: podTestGeneration, Broker: podTestBroker,
		Prover:    &keyProver{signer: fakeSigner{}, broker: podTestBroker, key: key, enrolment: enrolment, now: time.Now},
		Enrolment: enrolment,
	}
	link := &logLink{opener: tunnelOpener{client}}
	t.Cleanup(link.close)
	log := &tunnel.LogClient{HTTP: &http.Client{Transport: link}}
	root := t.TempDir()
	ef := executorFlags{
		recordDir: filepath.Join(root, "records"), outputDir: filepath.Join(root, "output"),
		toolwrap: testHelperBinary(t, "LEGION_TEST_TOOLWRAP", "legion-toolwrap"),
		toolreap: testHelperBinary(t, "LEGION_TEST_TOOLREAP", "legion-toolreap"),
	}
	id := tunnel.ExecutorID(podTestClaim, podTestGeneration)
	cfg, err := ef.config(log, id, placeholderToken(), "", nil, slog.New(slog.DiscardHandler), nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg.EnableToolNamespaces = false
	prepared, err := executor.PrepareRegistration(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = prepared.Close() })
	return &podRegistrar{
		link: link, log: log, terminate: terminate, prepared: prepared, executorID: id,
		backoffBase: 10 * time.Millisecond, backoffMax: 50 * time.Millisecond, logger: slog.New(slog.DiscardHandler),
	}
}

// The harness never sees a registration whose incarnation is not yet a line of the termination
// message, and sees none at all when the line cannot be written.
func TestTerminationMessageBeforeRegistration(t *testing.T) {
	t.Parallel()
	t.Run("the line is in the file when the harness gets the registration", func(t *testing.T) {
		t.Parallel()
		path := writeFile(t, "termination-log", "")
		h := newPodHarness(t, path)
		r := podRegistrarFor(t, h, func(inc uuid.UUID) error { return terminationlog.Append(path, inc) })
		credential, err := r.register(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		_, _, registered, _ := h.snapshot()
		if len(registered) != 1 || registered[0].termination != credential.Incarnation.String()+"\n" {
			t.Fatalf("the harness got %+v, want one registration of %s with its line already written", registered, credential.Incarnation)
		}
	})
	for _, tc := range []struct {
		name  string
		write func(t *testing.T, path string) func(uuid.UUID) error
	}{
		{"an injected write failure", func(*testing.T, string) func(uuid.UUID) error {
			return func(uuid.UUID) error { return errors.New("injected: the disk refused the write") }
		}},
		{"a termination message that is not mounted", func(t *testing.T, _ string) func(uuid.UUID) error {
			missing := filepath.Join(t.TempDir(), "termination-log")
			return func(inc uuid.UUID) error { return terminationlog.Append(missing, inc) }
		}},
		{"a full termination message", func(t *testing.T, path string) func(uuid.UUID) error {
			if err := os.WriteFile(path, []byte(strings.Repeat("x", terminationlog.Limit-10)+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return func(inc uuid.UUID) error { return terminationlog.Append(path, inc) }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := writeFile(t, "termination-log", "")
			h := newPodHarness(t, path)
			r := podRegistrarFor(t, h, tc.write(t, path))
			_, err := r.register(context.Background())
			if !errors.Is(err, errTerminationMessage) {
				t.Fatalf("register = %v, want a refusal for the termination message", err)
			}
			if _, _, registered, _ := h.snapshot(); len(registered) != 0 {
				t.Fatalf("the harness got %d registrations although the incarnation was never written", len(registered))
			}
		})
	}
}

// Registrations that race each other take turns at the termination message, so the file stays a
// list of whole lines within its bound.
func TestConcurrentRegistrationsKeepTheTerminationMessageWhole(t *testing.T) {
	t.Parallel()
	path := writeFile(t, "termination-log", "")
	h := newPodHarness(t, path)
	h.refuse = fmt.Errorf("register: %w", sessionlog.ErrIncarnationTaken)
	var inside, most atomic.Int32
	var written atomic.Int32
	r := podRegistrarFor(t, h, func(inc uuid.UUID) error {
		n := inside.Add(1)
		defer inside.Add(-1)
		for {
			m := most.Load()
			if n <= m || most.CompareAndSwap(m, n) {
				break
			}
		}
		time.Sleep(5 * time.Millisecond)
		err := terminationlog.Append(path, inc)
		if err == nil {
			written.Add(1)
		}
		return err
	})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 5 {
				_, _ = r.registerOnce(context.Background())
			}
		})
	}
	wg.Wait()
	if got := most.Load(); got != 1 {
		t.Fatalf("%d registrations wrote the termination message at once, want one at a time", got)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(body) > terminationlog.Limit || len(body) == 0 || body[len(body)-1] != '\n' {
		t.Fatalf("the termination message is %d bytes ending %q, want whole lines within %d", len(body), body[max(0, len(body)-1):], terminationlog.Limit)
	}
	lines := strings.Split(strings.TrimSuffix(string(body), "\n"), "\n")
	for _, line := range lines {
		if _, err := uuid.Parse(line); err != nil || len(line) != 36 {
			t.Fatalf("the termination message has the line %q, want an incarnation", line)
		}
	}
	_, _, registered, _ := h.snapshot()
	if int32(len(lines)) != written.Load() || len(registered) != len(lines) {
		t.Fatalf("%d lines, %d writes, %d registrations; want the same number of each", len(lines), written.Load(), len(registered))
	}
}
