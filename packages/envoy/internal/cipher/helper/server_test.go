//go:build linux

package helper

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testtmp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type rig struct {
	fake      *fakeBroker
	srv       *Server
	sock      string
	cancel    context.CancelFunc
	clock     *clocktest.Fake
	served    <-chan struct{}
	serving   atomic.Uint64
	callerPID atomic.Int64
	parentOf  atomic.Pointer[func(int) (int, error)]
}

func shortTempDir(t *testing.T) string {
	t.Helper()
	return testtmp.Dir(t, "helper.sock")
}

func newRig(t *testing.T, statePath string) *rig {
	t.Helper()
	return newLoggedRig(t, statePath, slog.New(slog.NewTextHandler(os.Stderr, nil)))
}

func newRigOn(t *testing.T, statePath string) *rig {
	t.Helper()
	return newLoggedRigOn(t, statePath, slog.New(slog.NewTextHandler(os.Stderr, nil)))
}

func newLoggedRigOn(t *testing.T, statePath string, log *slog.Logger) *rig {
	t.Helper()
	fake := clocktest.New(time.Now())
	r := newLoggedRig(t, statePath, log, func(s *Server) { s.Clock = fake })
	r.clock = fake
	return r
}

func newLoggedRig(t *testing.T, statePath string, log *slog.Logger, tune ...func(*Server)) *rig {
	t.Helper()
	f := newFakeBroker(t)
	of := operatorFile(t, "ada@example.com")
	r := serveBroker(t, &Broker{URL: cipheraddr.New(f.srv.URL), OperatorFile: of, MachineFile: machineFilePath(t), HTTP: f.srv.Client(), Log: log, Clock: clocktest.New(time.Now())}, statePath, log, tune...)
	r.fake = f
	return r
}

func serveBroker(t *testing.T, broker *Broker, statePath string, log *slog.Logger, tune ...func(*Server)) *rig {
	t.Helper()
	r := &rig{}
	if statePath == "" {
		statePath = filepath.Join(t.TempDir(), "sessions.json")
	}
	r.srv = &Server{
		Registry: NewRegistry(statePath),
		Broker:   broker,
		Hostname: "testhost",
		Log:      log,
		MinRenew: 50 * time.Millisecond,
	}
	r.srv.Registry.parent = func(pid int) (int, error) {
		if parent := r.parentOf.Load(); parent != nil {
			return (*parent)(pid)
		}
		return procParent(pid)
	}
	r.srv.PeerOf = func(conn *net.UnixConn) (*Peer, error) {
		if pid := r.callerPID.Load(); pid != 0 {
			return PinPID(int(pid))
		}
		return PeerOf(conn)
	}
	for _, apply := range tune {
		apply(r.srv)
	}
	exchangeUntilGiveUp(t, r.srv)
	r.sock = filepath.Join(shortTempDir(t), "helper.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: r.sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	served := make(chan struct{})
	r.served = served
	t.Cleanup(func() {
		for _, sess := range r.srv.Registry.List() {
			r.srv.Registry.Remove(sess)
		}
		r.srv.Registry.Close()
		r.srv.Broker.Close()
		cancel()
		<-served
	})
	r.srv.Recover(ctx)
	go func() {
		defer close(served)
		r.serving.Store(goroutinetest.ID())
		_ = r.srv.Serve(ctx, ln)
	}()
	return r
}

func exchangeUntilGiveUp(t *testing.T, srv *Server) {
	if srv.Clock == nil {
		srv.ExchangeBound = testwait.UntilGiveUp(t)
	}
}

func startRig(t *testing.T, statePath string) *rig {
	t.Helper()
	r := newRig(t, statePath)
	r.login(t)
	return r
}

func (r *rig) login(t *testing.T) {
	t.Helper()
	if _, err := r.srv.Broker.Login(context.Background(), r.srv.Hostname); err != nil {
		t.Fatalf("rig login: %v", err)
	}
	fireFirstPoll(t, r.srv.Broker)
	waitFor(t, func() bool { return r.srv.Broker.LoginStatus().State == "issued" })
}

func (r *rig) call(t *testing.T, req Request) Response {
	t.Helper()
	return replyOf(t, sendCall(t, r.sock, req), "the helper's answer to "+strconv.Quote(req.Op))
}

type callAnswer struct {
	resp Response
	err  error
}

func sendCall(t *testing.T, sock string, req Request) <-chan callAnswer {
	t.Helper()
	deadline := time.Duration(math.MaxInt64)
	if at, bounded := testwait.GiveUpAt(t); bounded {
		deadline = time.Until(at)
	}
	answers := make(chan callAnswer, 1)
	go func() {
		resp, err := Call(sock, req, deadline)
		answers <- callAnswer{resp, err}
	}()
	return answers
}

func replyOf(t *testing.T, replies <-chan callAnswer, what string) Response {
	t.Helper()
	reply := testwait.Receive(t, what, replies)
	if reply.err != nil {
		t.Fatalf("%s: %v", what, reply.err)
	}
	return reply.resp
}

func registerWaits(start time.Time, wait time.Duration) func(at time.Time) bool {
	waits := []time.Time{start.Add(5 * time.Second), start.Add(wait), start.Add(wait + 5*time.Second)}
	return func(at time.Time) bool { return slices.ContainsFunc(waits, at.Equal) }
}

func goroutineState(id uint64) (trace, state string) {
	header := fmt.Sprintf("goroutine %d [", id)
	for _, trace := range goroutinetest.Traces() {
		if rest, ok := strings.CutPrefix(trace, header); ok {
			state, _, _ = strings.Cut(rest, "]")
			state, _, _ = strings.Cut(state, ",")
			return trace, state
		}
	}
	return "", ""
}

func TestDrainRefusesARegisterThatArrivesAfterIt(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	r.callerPID.Store(int64(os.Getpid()))
	if d := r.call(t, Request{Op: "drain"}); !d.OK || len(d.Sessions) != 0 {
		t.Fatalf("drain: %+v", d)
	}
	for _, op := range []string{"register", "enroll-session-key"} {
		resp := r.call(t, Request{Op: op, RuntimeID: "rt", Thumbprint: "tp"})
		if resp.OK || resp.Code != CodeDraining || resp.Error != "the helper is restarting; retry" {
			t.Fatalf("%s after drain: %+v", op, resp)
		}
	}
	if s := r.call(t, Request{Op: "sessions"}); len(s.Sessions) != 0 {
		t.Fatalf("a session registered after drain: %+v", s)
	}
}

func TestUndrainTakesSessionsAgain(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	if d := r.call(t, Request{Op: "drain"}); !d.OK || !r.srv.Registry.Draining() {
		t.Fatalf("drain: %+v", d)
	}
	if u := r.call(t, Request{Op: "undrain"}); !u.OK {
		t.Fatalf("undrain: %+v", u)
	}
	if r.srv.Registry.Draining() {
		t.Fatal("the helper is still draining after undrain")
	}
	if resp := r.call(t, Request{Op: "register"}); resp.Code == CodeDraining {
		t.Fatalf("register after undrain: %+v", resp)
	}
}

func TestRegisterRefusesAWaitOutOfRange(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	child := sleeper(t)
	r.callerPID.Store(int64(child.Process.Pid))
	longest := MaxWaitSeconds
	inRange := "0 to " + strconv.FormatInt(longest, 10)
	for _, wait := range []int64{1 << 62, longest + 1, -1} {
		resp := r.call(t, Request{Op: "register", WaitSeconds: int(wait)})
		if resp.OK || resp.Code != CodeBadRequest || !strings.Contains(resp.Error, "wait_seconds") || !strings.Contains(resp.Error, inRange) ||
			strings.Contains(resp.Error, strconv.FormatInt(wait, 10)) {
			t.Errorf("register with wait_seconds %d = %+v; want BAD_REQUEST naming wait_seconds and the range %s, and not the value", wait, resp, inRange)
		}
	}
	if s := r.call(t, Request{Op: "sessions"}); len(s.Sessions) != 0 {
		t.Fatalf("sessions after registers with their waits out of range: %+v; want none", s.Sessions)
	}
	if resp := r.call(t, Request{Op: "register", WaitSeconds: int(longest)}); !resp.OK {
		t.Fatalf("register with wait_seconds %d = %+v; want the caller registered", longest, resp)
	}
	if s := r.call(t, Request{Op: "sessions"}); len(s.Sessions) != 1 {
		t.Fatalf("sessions after the register with the longest wait in range: %+v; want its one session", s.Sessions)
	}
}
func TestTheLongestWaitPlusAnExchangeBoundPastAnHourDoesNotWrap(t *testing.T) {
	t.Parallel()
	longest := time.Duration(MaxWaitSeconds) * time.Second
	for _, bound := range []time.Duration{24 * time.Hour, math.MaxInt64} {
		s := &Server{ExchangeBound: bound}
		if span := longest + s.exchangeBound(); span <= longest {
			t.Errorf("the longest wait plus the exchange bound of a server whose ExchangeBound is %v wraps to %v", bound, span)
		}
	}
}
func TestADrainNoRestartFollowsEndsAtItsBound(t *testing.T) {
	t.Parallel()
	logs := &logtest.Buffer{}
	r := newLoggedRigOn(t, "", slog.New(slog.NewTextHandler(logs, nil)))
	r.login(t)
	ended := func() int { return strings.Count(logs.Lines(DrainEndedMessage), "\n") }
	const bound = time.Second

	r.srv.SetDrainBound(bound)
	drained := r.clock.Now()
	if d := r.call(t, Request{Op: "drain"}); !d.OK || len(d.Sessions) != 0 || !strings.Contains(logs.Lines("draining: refusing new sessions until restart"), "bound=1s") {
		t.Fatalf("drain with the product's own timer: %+v; want it answered with no sessions, and the drain begun with its bound 1s in:\n%s", d, logs.String())
	}
	if armed := r.clock.Armed(); !slices.ContainsFunc(armed, drained.Add(bound).Equal) {
		t.Fatalf("the server's clock holds %v after the drain; want its bound armed for %s, %s after it", armed, drained.Add(bound), bound)
	}
	const short = time.Millisecond
	r.clock.Advance(bound - short)
	if !r.srv.Registry.Draining() || ended() != 0 {
		t.Fatalf("the drain ended %s after it began, before its bound of %s", bound-short, bound)
	}
	r.clock.Advance(short)
	if r.srv.Registry.Draining() {
		t.Fatalf("the drain still holds at its bound of %s", bound)
	}
	if line := logs.Lines(DrainEndedMessage); ended() != 1 || !strings.Contains(line, "level=WARN") || !strings.Contains(line, "bound=1s") {
		t.Fatalf("log line %q; want one WARN line %q naming the bound 1s", line, DrainEndedMessage)
	}

	timers := make(chan armed, 2)
	r.srv.setDrainTimer(func(d time.Duration, end func()) { timers <- armed{d, end} })
	if d := r.call(t, Request{Op: "drain"}); !d.OK || len(d.Sessions) != 0 || !r.srv.Registry.Draining() {
		t.Fatalf("drain: %+v", d)
	}
	timer := testwait.Receive(t, "the drain to arm the timer that ends it", timers)
	if timer.bound != bound || len(timers) != 0 {
		t.Fatalf("the drain armed a timer of %s (and %d more); want one, of its bound %s", timer.bound, len(timers), bound)
	}
	if resp := r.call(t, Request{Op: "register"}); resp.Code != CodeDraining || !r.srv.Registry.Draining() {
		t.Fatalf("register before the drain's timer fired: %+v; want DRAINING, the drain still holding", resp)
	}
	if n := ended(); n != 1 {
		t.Fatalf("the drain logged that it ended before its timer fired (%d lines %q in all)", n, DrainEndedMessage)
	}
	timer.end()
	if r.srv.Registry.Draining() {
		t.Fatal("the drain still holds after its bound's timer fired")
	}
	if resp := r.call(t, Request{Op: "register"}); resp.Code == CodeDraining {
		t.Fatalf("register after the drain's bound: %+v", resp)
	}
	lines := strings.Split(strings.TrimSuffix(logs.Lines(DrainEndedMessage), "\n"), "\n")
	if last := lines[len(lines)-1]; len(lines) != 2 || !strings.Contains(last, "level=WARN") || !strings.Contains(last, "bound=1s") {
		t.Fatalf("log lines %q; want a second WARN line %q naming the bound 1s in:\n%s", lines, DrainEndedMessage, logs.String())
	}
}

type armed struct {
	bound time.Duration
	end   func()
}

func TestDrainWithSessionsSetsNothing(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	if resp := r.call(t, Request{Op: "register"}); !resp.OK && resp.Code != CodeNoCredential {
		t.Fatalf("register: %+v", resp)
	}
	d := r.call(t, Request{Op: "drain"})
	if !d.OK || len(d.Sessions) != 1 {
		t.Fatalf("drain: %+v", d)
	}
	if r.srv.Registry.Draining() {
		t.Fatal("drain with a session marked the helper draining")
	}
	if resp := r.call(t, Request{Op: "register"}); resp.Code == CodeDraining {
		t.Fatalf("register after a drain with sessions: %+v", resp)
	}
}

func TestRegisterPinsCallerEnrollsAndSigns(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	resp := r.call(t, Request{Op: "register", WaitSeconds: 5})
	if !resp.OK || resp.State != "enrolled" || resp.EnrollmentID == "" || resp.Operator != "ada@example.com" {
		t.Fatalf("register: %+v", resp)
	}
	want := "testhost:" + strconv.Itoa(os.Getpid()) + ":"
	if len(resp.RuntimeID) <= len(want) || resp.RuntimeID[:len(want)] != want {
		t.Fatalf("runtime_id %q must be <hostname>:<pid>:<ticks>", resp.RuntimeID)
	}
	posts, _, _ := r.fake.snapshot()
	if posts[0]["kind"] != "session" {
		t.Fatalf("enrolled as %v", posts[0]["kind"])
	}
	url := "https://secrets.test/v1/requests"
	signed := r.call(t, Request{Op: "sign", Method: "POST", URL: url})
	if !signed.OK || signed.EnrollmentID != resp.EnrollmentID {
		t.Fatalf("sign: %+v", signed)
	}
	sess := r.srv.Registry.Get(os.Getpid())
	v := &proof.Verifier{Skew: time.Minute,
		Lookup: func(context.Context, string) (proof.Enrollment, bool, error) {
			return proof.Enrollment{Thumbprint: sess.identity().Thumbprint}, true, nil
		},
		Replay: func(context.Context, string, time.Time) (bool, error) { return true, nil }}
	if sub, err := v.Verify(context.Background(), signed.Proof, "POST", url, time.Now()); err != nil || sub.EnrollmentID != resp.EnrollmentID {
		t.Fatalf("the proof must verify with the session key for its enrollment: %q %v", sub.EnrollmentID, err)
	}
	again := r.call(t, Request{Op: "register"})
	posts, _, _ = r.fake.snapshot()
	if !again.OK || again.RuntimeID != resp.RuntimeID || len(posts) != 1 {
		t.Fatalf("a second register from the same pid is the same session and no new enrollment: %+v posts=%d", again, len(posts))
	}
}

func TestSignOnlyForDescendantsOfARoot(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	child := sleeper(t)
	r.callerPID.Store(int64(child.Process.Pid))
	reg := r.call(t, Request{Op: "register", WaitSeconds: 5})
	if !reg.OK || reg.State != "enrolled" {
		t.Fatalf("register child: %+v", reg)
	}
	r.callerPID.Store(int64(0))
	resp := r.call(t, Request{Op: "sign", Method: "GET", URL: "https://secrets.test/v1/enrollments/self"})
	if resp.OK || resp.Code != CodeNotASession {
		t.Fatalf("a non-descendant must get NOT_A_SESSION: %+v", resp)
	}
	r.callerPID.Store(int64(1))
	resp = r.call(t, Request{Op: "sign", Method: "GET", URL: "https://secrets.test/v1/enrollments/self"})
	if resp.OK || resp.Code != CodeNotASession {
		t.Fatalf("pid 1 must get NOT_A_SESSION: %+v", resp)
	}
	r.callerPID.Store(int64(child.Process.Pid))
	again := r.call(t, Request{Op: "register"})
	if !again.OK || again.RuntimeID != reg.RuntimeID {
		t.Fatalf("register inside a session returns that session: %+v", again)
	}
}

func TestSignRequestBuildsAValidRequestObject(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	reg := r.call(t, Request{Op: "register", WaitSeconds: 5})
	if !reg.OK || reg.State != "enrolled" {
		t.Fatalf("register: %+v", reg)
	}
	resp := r.call(t, Request{Op: "sign-request", Secrets: []string{"DEEL_API_KEY"}, Reason: "deel sync for ACME-1"})
	if !resp.OK || resp.RequestObject == "" {
		t.Fatalf("sign-request: %+v", resp)
	}
	ro, err := record.VerifyRequestObject(resp.RequestObject, r.srv.Broker.URL.Raw(), time.Minute, time.Now())
	if err != nil {
		t.Fatalf("the request object must verify with record.VerifyRequestObject: %v", err)
	}
	sess := r.srv.Registry.Get(os.Getpid())
	if ro.Thumbprint != sess.identity().Thumbprint {
		t.Fatalf("iss must be the calling session's own key thumbprint: got %q, want %q", ro.Thumbprint, sess.identity().Thumbprint)
	}
	if len(ro.Details) != 1 || ro.Details[0].Type != "agent_secret" || ro.Details[0].Identifier != "DEEL_API_KEY" || ro.Reason != "deel sync for ACME-1" {
		t.Fatalf("claims: %+v", ro.Details)
	}
	v := &proof.Verifier{Skew: time.Minute}
	if _, err := v.Verify(context.Background(), resp.RequestObject, "POST", r.srv.Broker.URL.Raw()+"/v1/requests", time.Now()); err == nil {
		t.Fatal("a request object must not verify as a per-call proof (typ agent-secrets-request+jwt must be refused)")
	}
}

func TestSignRequestOnlyForDescendantsOfARoot(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	child := sleeper(t)
	r.callerPID.Store(int64(child.Process.Pid))
	reg := r.call(t, Request{Op: "register", WaitSeconds: 5})
	if !reg.OK || reg.State != "enrolled" {
		t.Fatalf("register child: %+v", reg)
	}
	r.callerPID.Store(int64(0))
	resp := r.call(t, Request{Op: "sign-request", Secrets: []string{"DEEL_API_KEY"}, Reason: "x"})
	if resp.OK || resp.Code != CodeNotASession {
		t.Fatalf("a non-descendant must get NOT_A_SESSION: %+v", resp)
	}
	r.callerPID.Store(int64(1))
	resp = r.call(t, Request{Op: "sign-request", Secrets: []string{"DEEL_API_KEY"}, Reason: "x"})
	if resp.OK || resp.Code != CodeNotASession {
		t.Fatalf("pid 1 must get NOT_A_SESSION: %+v", resp)
	}
}

func TestRegisterFromDescendantReturnsTheAncestorSession(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	root := r.call(t, Request{Op: "register", WaitSeconds: 5})
	child := sleeper(t)
	r.callerPID.Store(int64(child.Process.Pid))
	got := r.call(t, Request{Op: "register"})
	if !got.OK || got.RuntimeID != root.RuntimeID || len(r.srv.Registry.List()) != 1 {
		t.Fatalf("a descendant registering must join the ancestor's session, not open its own: %+v", got)
	}
	signed := r.call(t, Request{Op: "sign", Method: "GET", URL: "https://x/v1/enrollments/self"})
	if !signed.OK || signed.EnrollmentID != root.EnrollmentID {
		t.Fatalf("the descendant signs as the root session: %+v", signed)
	}
}

func TestExitRevokesAndUnregisterRevokes(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	child := sleeper(t)
	r.callerPID.Store(int64(child.Process.Pid))
	reg := r.call(t, Request{Op: "register", WaitSeconds: 5})
	_ = child.Process.Kill()
	_ = child.Wait()
	waitFor(t, func() bool {
		r.fake.mu.Lock()
		defer r.fake.mu.Unlock()
		return len(r.fake.deletes) == 1
	})
	_, deletes, _ := r.fake.snapshot()
	if len(deletes) != 1 || deletes[0] != reg.EnrollmentID {
		t.Fatalf("the exit must revoke the enrollment: %v", deletes)
	}
	if len(r.srv.Registry.List()) != 0 {
		t.Fatal("a dead session is forgotten")
	}
	second := sleeper(t)
	r.callerPID.Store(int64(second.Process.Pid))
	reg2 := r.call(t, Request{Op: "register", WaitSeconds: 5})
	un := r.call(t, Request{Op: "unregister"})
	if !un.OK {
		t.Fatalf("unregister: %+v", un)
	}
	testwait.Until(t, "the DELETE of the revoke unregister fired off", func() ([]string, bool) {
		_, deletes, _ := r.fake.snapshot()
		return deletes, len(deletes) == 2
	})
	_, deletes, _ = r.fake.snapshot()
	if len(deletes) != 2 || deletes[1] != reg2.EnrollmentID {
		t.Fatalf("unregister must revoke: %+v %v", un, deletes)
	}
	r.callerPID.Store(int64(0))
	list := r.call(t, Request{Op: "sessions"})
	if !list.OK || len(list.Sessions) != 0 {
		t.Fatalf("sessions after both ended: %+v", list)
	}
}

func TestEnrollRetriesUntilTheBrokerAnswers(t *testing.T) {
	t.Parallel()
	r := newRigOn(t, "")
	r.login(t)
	r.fake.mu.Lock()
	r.fake.failFirst = 2
	r.fake.mu.Unlock()
	reg := r.call(t, Request{Op: "register"})
	if !reg.OK || reg.State != "enrolling" {
		t.Fatalf("register returns at once while enrolling: %+v", reg)
	}
	sign := Request{Op: "sign", Method: "GET", URL: "https://x/v1/enrollments/self"}
	signed := r.call(t, sign)
	if signed.OK || signed.Code != CodeNotEnrolled || signed.SignerBinding != "" {
		t.Fatalf("before enrollment: %+v", signed)
	}
	requestOp := Request{Op: "sign-request", Secrets: []string{"FIXTURE"}}
	pending := r.call(t, requestOp)
	if pending.OK || pending.Code != CodeNotEnrolled || pending.SignerBinding != "" {
		t.Fatal("the pending request reported a signer before there was an enrollment")
	}
	for _, wait := range []time.Duration{time.Second, 2 * time.Second} {
		fireArmedAt(t, r.clock, r.clock.Now().Add(wait), fmt.Sprintf("the enroll retry's wait after a 503, %s from now", wait))
	}
	waitUpTo(t, func() bool { return r.srv.Registry.Get(os.Getpid()).snapshot().State == "enrolled" },
		"two 503s then a 201 must end enrolled (1 s + 2 s backoff)")
	signedProof := r.call(t, sign)
	request := r.call(t, requestOp)
	if !signedProof.OK || !request.OK || signedProof.SignerBinding == "" || request.SignerBinding != signedProof.SignerBinding {
		t.Fatal("the enrollment did not identify the same signer for both calls")
	}
}

func TestRenewRunsAndARefusedRenewReenrolls(t *testing.T) {
	t.Parallel()
	r := newRigOn(t, "")
	r.fake.mu.Lock()
	r.fake.clock = r.clock.Now
	r.fake.lease = 900 * time.Second
	r.fake.mu.Unlock()
	r.login(t)
	if reg := r.call(t, Request{Op: "register"}); !reg.OK {
		t.Fatalf("register: %+v", reg)
	}
	sess := r.srv.Registry.Get(os.Getpid())
	id := testwait.Until(t, "the session to enroll", func() (string, bool) {
		id := sess.identity().EnrollmentID
		return id, id != ""
	})
	original := sess.identity()
	sign := Request{Op: "sign", Method: "GET", URL: "https://x/v1/enrollments/self"}
	oldBinding := r.call(t, sign)
	if !oldBinding.OK || oldBinding.SignerBinding == "" {
		t.Fatal("the original enrollment did not report a signer")
	}
	firstLauncher := r.fake.lastProofSubject(t).LauncherID

	fireRenew := func(what string) {
		t.Helper()
		want := r.clock.Now().Add(300 * time.Second)
		testwait.Until(t, fmt.Sprintf("%s: one timer on the rig's clock, the renew at %s, a third of the 900 s lease", what, want), func() ([]time.Time, bool) {
			armed := r.clock.Armed()
			return armed, len(armed) == 1 && armed[0].Equal(want)
		})
		r.clock.Set(want)
	}
	renews := func() int {
		r.fake.mu.Lock()
		defer r.fake.mu.Unlock()
		return r.fake.renews
	}

	fireRenew("the session's first renew")
	waitFor(t, func() bool { return renews() == 1 })
	renewedBinding := r.call(t, sign)
	if !renewedBinding.OK || renewedBinding.SignerBinding != oldBinding.SignerBinding {
		t.Fatal("renewing the same enrollment changed its signer binding")
	}

	if err := os.WriteFile(r.srv.Broker.OperatorFile, []byte("bea@example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.login(t)

	r.fake.mu.Lock()
	delete(r.fake.enrolled, id)
	delete(r.fake.byTP, sess.identity().Thumbprint)
	r.fake.mu.Unlock()
	fireRenew("the renew after the fake forgot the enrollment")
	next := testwait.Until(t, "the session to enroll again after its renew was refused", func() (string, bool) {
		next := sess.identity().EnrollmentID
		return next, next != "" && next != id
	})
	if renews() != 1 || sess.RuntimeID() != original.RuntimeID || sess.identity().Thumbprint != original.Thumbprint {
		t.Fatal("the refused renew did not keep the runtime and signing key while enrolling again")
	}
	posts, _, _ := r.fake.snapshot()
	if len(posts) != 2 || posts[0]["operator"] != "ada@example.com" || posts[1]["operator"] != "bea@example.com" {
		t.Fatal("the helper did not enroll under two different operators")
	}
	if nextLauncher := r.fake.lastProofSubject(t).LauncherID; nextLauncher == firstLauncher {
		t.Fatal("the replacement operator did not authenticate with a new launcher credential")
	}
	newBinding := r.call(t, sign)
	request := r.call(t, Request{Op: "sign-request", Secrets: []string{"FIXTURE"}})
	if !newBinding.OK || newBinding.EnrollmentID != next || newBinding.SignerBinding == "" ||
		newBinding.SignerBinding == oldBinding.SignerBinding || !request.OK || request.SignerBinding != newBinding.SignerBinding {
		t.Fatal("both signing operations must identify the replacement enrollment")
	}
}

func TestRecoverRepinsLiveSessionsWithFreshKeys(t *testing.T) {
	t.Parallel()
	state := filepath.Join(t.TempDir(), "sessions.json")
	r := startRig(t, state)
	child := sleeper(t)
	r.callerPID.Store(int64(child.Process.Pid))
	first := r.call(t, Request{Op: "register", WaitSeconds: 5})
	initialSigner := r.call(t, Request{Op: "sign", Method: "GET", URL: "https://x/v1/enrollments/self"})
	if !initialSigner.OK || initialSigner.SignerBinding == "" {
		t.Fatal("the original session did not report its signer")
	}
	oldSess := r.srv.Registry.Get(child.Process.Pid)
	oldTP := oldSess.identity().Thumbprint
	awaitSaved(t, state, child.Process.Pid, first.EnrollmentID)
	r.srv.Registry.Remove(oldSess)
	r.cancel()
	r.srv.Registry.Close()
	of := operatorFile(t, "ada@example.com")
	srv2 := &Server{Registry: NewRegistry(state), Broker: &Broker{URL: cipheraddr.New(r.fake.srv.URL), OperatorFile: of, MachineFile: machineFilePath(t), HTTP: r.fake.srv.Client(), Clock: clocktest.New(time.Now())},
		Hostname: "testhost", PeerOf: PeerOf, Log: slog.Default(), MinRenew: time.Second}
	if _, err := srv2.Broker.Login(context.Background(), "testhost"); err != nil {
		t.Fatalf("srv2 login: %v", err)
	}
	fireFirstPoll(t, srv2.Broker)
	waitFor(t, func() bool { return srv2.Broker.LoginStatus().State == "issued" })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv2.Recover(ctx)
	sess := testwait.Until(t, "the live session to be re-pinned and enrolled", func() (*Session, bool) {
		sess := srv2.Registry.Get(child.Process.Pid)
		return sess, sess != nil && sess.snapshot().State == "enrolled"
	})
	if sess.identity().Thumbprint == oldTP || sess.identity().EnrollmentID == first.EnrollmentID || sess.RuntimeID() != first.RuntimeID {
		t.Fatalf("recovery uses a fresh key and a new enrollment for the same runtime_id: %+v", sess.Info())
	}
	if replacement := srv2.signerBinding(sess.identity()); replacement == "" || replacement == initialSigner.SignerBinding {
		t.Fatal("the recovered session's fresh key did not change its signer binding")
	}
	testwait.Until(t, "the old enrollment must be revoked", func() ([]string, bool) {
		_, deletes, _ := r.fake.snapshot()
		return deletes, slices.Contains(deletes, first.EnrollmentID)
	})
	if sess != nil {
		srv2.Registry.Remove(sess)
	}
	srv2.Registry.Close()
	srv2.Broker.Close()
}

func TestRecoverRevokesThePriorEnrollmentBeforeReenrolling(t *testing.T) {
	t.Parallel()
	state := filepath.Join(t.TempDir(), "sessions.json")
	r := startRig(t, state)
	child := sleeper(t)
	r.callerPID.Store(int64(child.Process.Pid))
	first := r.call(t, Request{Op: "register", WaitSeconds: 5})
	awaitSaved(t, state, child.Process.Pid, first.EnrollmentID)
	oldSess := r.srv.Registry.Get(child.Process.Pid)
	r.srv.Registry.Remove(oldSess)
	r.cancel()
	r.srv.Registry.Close()
	gate, open := testGate(t)
	r.fake.mu.Lock()
	r.fake.revokeFirstGate = gate
	r.fake.mu.Unlock()
	of := operatorFile(t, "ada@example.com")
	srv2 := &Server{Registry: NewRegistry(state), Broker: &Broker{URL: cipheraddr.New(r.fake.srv.URL), OperatorFile: of, MachineFile: machineFilePath(t), HTTP: r.fake.srv.Client(), Clock: clocktest.New(time.Now())},
		Hostname: "testhost", PeerOf: PeerOf, Log: slog.Default(), MinRenew: time.Second}
	if _, err := srv2.Broker.Login(context.Background(), "testhost"); err != nil {
		t.Fatalf("srv2 login: %v", err)
	}
	fireFirstPoll(t, srv2.Broker)
	waitFor(t, func() bool { return srv2.Broker.LoginStatus().State == "issued" })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	enrolledBefore := func() int { posts, _, _ := r.fake.snapshot(); return len(posts) }()
	created := fmt.Sprintf(".(*Server).adopt in goroutine %d\n", goroutinetest.ID())
	srv2.Recover(ctx)
	testwait.Until(t, "the recovered session's enrollLoop to wait in the revoke of its prior enrollment, held at the fake's gate", func() (string, bool) {
		if posts, _, _ := r.fake.snapshot(); len(posts) != enrolledBefore {
			t.Fatalf("the helper sent %d enrolls while the revoke of the prior enrollment was still waiting; it must revoke first", len(posts)-enrolledBefore)
		}
		r.fake.mu.Lock()
		reached := r.fake.revokeAttempts >= 1
		r.fake.mu.Unlock()
		for _, trace := range goroutinetest.Traces() {
			if strings.Contains(trace, ".(*Server).enrollLoop(") && strings.Contains(trace, created) {
				return trace, reached && strings.Contains(trace, ".(*Server).revokeLapsed(")
			}
		}
		return "no enrollLoop adopt started from this row's goroutine", false
	})
	open()
	sess := testwait.Until(t, "the live session to be re-pinned and enrolled once the held revoke lands", func() (*Session, bool) {
		sess := srv2.Registry.Get(child.Process.Pid)
		return sess, sess != nil && sess.snapshot().State == "enrolled"
	})
	r.fake.mu.Lock()
	conflicts := r.fake.conflicts
	deletes := append([]string(nil), r.fake.deletes...)
	r.fake.mu.Unlock()
	if conflicts != 0 {
		t.Fatalf("enrollLoop must revoke the prior enrollment before its first enroll call, never race it: %d runtime_id-keyed conflicts", conflicts)
	}
	if !slices.Contains(deletes, first.EnrollmentID) {
		t.Fatalf("the old enrollment must be revoked: %v", deletes)
	}
	srv2.Registry.Remove(sess)
	srv2.Registry.Close()
	srv2.Broker.Close()
}

func awaitSaved(t *testing.T, state string, pid int, id string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the record of pid %d enrolled as %s to be saved to %s", pid, id, state), func() ([]Record, bool) {
		recs, err := LoadRecords(state)
		if err != nil {
			t.Fatal(err)
		}
		return recs, slices.ContainsFunc(recs, func(rec Record) bool { return rec.PID == pid && rec.EnrollmentID == id })
	})
}

func TestRecoverFallsBackToIndependentRevokeIfTheRepinnedSessionEndsMidBackoff(t *testing.T) {
	t.Parallel()
	state := filepath.Join(t.TempDir(), "sessions.json")
	r := startRig(t, state)
	child := sleeper(t)
	r.callerPID.Store(int64(child.Process.Pid))
	first := registerEnrolled(t, r)
	awaitSaved(t, state, child.Process.Pid, first.EnrollmentID)
	r.srv.Registry.Close()
	oldSess := r.srv.Registry.Get(child.Process.Pid)
	r.srv.Registry.Remove(oldSess)
	r.cancel()
	testwait.Receive(t, "the old helper's Serve to return", r.served)
	r.srv.waitRevokes(t)
	r.fake.mu.Lock()
	r.fake.revokeFailFirst = failAlways
	r.fake.mu.Unlock()
	of := operatorFile(t, "ada@example.com")
	fake2 := clocktest.New(time.Now())
	srv2 := &Server{Registry: NewRegistry(state), Broker: &Broker{URL: cipheraddr.New(r.fake.srv.URL), OperatorFile: of, MachineFile: machineFilePath(t), HTTP: r.fake.srv.Client(), Clock: clocktest.New(time.Now())},
		Hostname: "testhost", PeerOf: PeerOf, Log: slog.Default(), MinRenew: time.Second, Clock: fake2}
	if _, err := srv2.Broker.Login(context.Background(), "testhost"); err != nil {
		t.Fatalf("srv2 login: %v", err)
	}
	fireFirstPoll(t, srv2.Broker)
	waitFor(t, func() bool { return srv2.Broker.LoginStatus().State == "issued" })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv2.Recover(ctx)
	sess := srv2.Registry.Get(child.Process.Pid)
	if sess == nil {
		t.Fatal("the live process must be re-pinned")
	}
	testwait.Until(t, "the re-pinned session's first revoke attempt of the old enrollment", func() (int, bool) {
		r.fake.mu.Lock()
		defer r.fake.mu.Unlock()
		return r.fake.revokeAttempts, r.fake.revokeAttempts >= 1
	})
	if id := sess.identity().EnrollmentID; id != "" {
		t.Fatalf("the re-pinned session must not have reached its own first enroll yet: %q", id)
	}
	fake2.AwaitArmedAt(t, "the re-pinned session's revoke retry, a second after its first try failed", fake2.Now().Add(time.Second))
	endSessionThenReleaseRevokes(t, r, srv2, fake2, sess, first.EnrollmentID)
	srv2.Registry.Close()
	srv2.Broker.Close()
}

func TestRecoverDropsDeadRecords(t *testing.T) {
	t.Parallel()
	state := filepath.Join(t.TempDir(), "sessions.json")
	dead := exec.Command("true")
	_ = dead.Run()
	reg := NewRegistry(state)
	sess, _ := newSession(dead.ProcessState.Pid(), 1, "testhost:dead", "", nil, nil)
	sess.setEnrolledAt("enr-dead", sess.identity().Generation)
	reg.Add(sess)
	if err := reg.Save(); err != nil {
		t.Fatal(err)
	}
	r := newRigOn(t, state)
	retry := r.clock.Now().Add(2 * time.Second)
	r.clock.AwaitArmedAt(t, "the dead record's revoke retry, 2 s after its first try failed with no credential", retry)
	r.login(t)
	before := moveTo(r.clock, retry)
	awaitOnFake(t, r.clock, "the dead record's retried revoke to reach the broker", before, nil, func() (string, bool) {
		r.fake.mu.Lock()
		defer r.fake.mu.Unlock()
		return fmt.Sprintf("the broker's deletes: %v", r.fake.deletes), len(r.fake.deletes) == 1
	})
	_, deletes, _ := r.fake.snapshot()
	if len(deletes) != 1 || deletes[0] != "enr-dead" || len(r.srv.Registry.List()) != 0 {
		t.Fatalf("a recorded session whose process is gone is revoked and dropped: %v %d", deletes, len(r.srv.Registry.List()))
	}
}

func TestRenewRefusedRevokesTheLapsedEnrollmentBeforeReenrolling(t *testing.T) {
	t.Parallel()
	r := newRigOn(t, "")
	gate, open := testGate(t)
	r.fake.mu.Lock()
	r.fake.clock = r.clock.Now
	r.fake.renewGate = gate
	r.fake.mu.Unlock()
	r.login(t)
	reg := r.call(t, Request{Op: "register", WaitSeconds: 5})
	if !reg.OK || reg.State != "enrolled" {
		t.Fatalf("register: %+v", reg)
	}
	r.fake.mu.Lock()
	expiry := r.fake.leaseExpiry[reg.EnrollmentID]
	r.fake.mu.Unlock()
	r.clock.AwaitArmedAt(t, "the session's first renew, a third of the way into its lease", r.clock.Now().Add(expiry.Sub(r.clock.Now())/3))
	r.clock.Set(expiry)
	open()
	testwait.Until(t, "a renew refused because the lease lapsed to revoke the old id and re-enroll with a new one", func() (string, bool) {
		id := r.srv.Registry.Get(os.Getpid()).identity().EnrollmentID
		return id, id != "" && id != reg.EnrollmentID
	})
	if _, deletes, _ := r.fake.snapshot(); !slices.Contains(deletes, reg.EnrollmentID) {
		t.Fatalf("the lapsed enrollment must be explicitly revoked before re-enrolling: deletes=%v old=%q", deletes, reg.EnrollmentID)
	}
	r.fake.mu.Lock()
	_, oldRowStillLive := r.fake.enrolled[reg.EnrollmentID]
	r.fake.mu.Unlock()
	if oldRowStillLive {
		t.Fatalf("the old enrollment row must be gone once it is revoked: %q", reg.EnrollmentID)
	}
}

func TestRegisterRejectsAPeerWhosePIDChangedDuringTheAncestryWalk(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	root := r.call(t, Request{Op: "register", WaitSeconds: 5})
	if !root.OK {
		t.Fatalf("register root: %+v", root)
	}
	impostor := sleeper(t)
	peer, err := PinPID(impostor.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	resp := r.srv.register(context.Background(), peer, os.Getpid(), "", nil, false, 0, 0)
	if resp.OK || resp.Code != CodeUnidentified {
		t.Fatalf("a peer no longer matching the pid the ancestry walk resolved must be refused, not handed the root session: %+v", resp)
	}
}

func TestRegisterRejectsAPeerWhosePIDChangedBeforeAdopting(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	victim := sleeper(t)
	impostor := sleeper(t)
	peer, err := PinPID(impostor.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	resp := r.srv.register(context.Background(), peer, victim.Process.Pid, "", nil, false, 0, 0)
	if resp.OK || resp.Code != CodeUnidentified {
		t.Fatalf("a peer no longer matching an unclaimed pid must be refused, not adopted: %+v", resp)
	}
	if r.srv.Registry.Get(victim.Process.Pid) != nil {
		t.Fatal("a refused mismatch must not leave a ghost session in the registry")
	}
}

func TestSignRejectsAPeerWhosePIDChangedDuringTheAncestryWalk(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	root := r.call(t, Request{Op: "register", WaitSeconds: 5})
	if !root.OK || root.State != "enrolled" {
		t.Fatalf("register root: %+v", root)
	}
	impostor := sleeper(t)
	peer, err := PinPID(impostor.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	resp := r.srv.sign(peer, os.Getpid(), "GET", "https://secrets.test/v1/enrollments/self")
	if resp.OK || resp.Code != CodeUnidentified {
		t.Fatalf("a peer no longer matching the pid the ancestry walk resolved must be refused a proof, not signed as the root session: %+v", resp)
	}
}

func TestUnregisterRejectsAPeerWhosePIDChangedDuringTheAncestryWalk(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	root := r.call(t, Request{Op: "register", WaitSeconds: 5})
	if !root.OK {
		t.Fatalf("register root: %+v", root)
	}
	impostor := sleeper(t)
	peer, err := PinPID(impostor.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	resp := r.srv.unregister(context.Background(), peer, os.Getpid())
	if resp.OK || resp.Code != CodeUnidentified {
		t.Fatalf("a peer no longer matching the pid the ancestry walk resolved must be refused, not allowed to revoke that session: %+v", resp)
	}
	if r.srv.Registry.Get(os.Getpid()) == nil {
		t.Fatal("a refused unregister must not remove the real session")
	}
}

func TestLoginOverTheSocketReturnsTheCodeAndEnrollSessionKeyWorksAfterIssue(t *testing.T) {
	t.Parallel()
	r := newRig(t, "")
	before := r.call(t, Request{Op: "enroll-session-key", RuntimeID: "box-1", Thumbprint: "tp-1"})
	if before.OK || before.Code != CodeEnrollFailed || !strings.Contains(before.Error, "agent-secrets machine login") {
		t.Fatalf("enroll-session-key before any login must name the login command: %+v", before)
	}
	login1 := r.call(t, Request{Op: "login"})
	if !login1.OK || login1.Code == "" || login1.LoginState != "pending" {
		t.Fatalf("login: %+v", login1)
	}
	login2 := r.call(t, Request{Op: "login"})
	if !login2.OK || login2.Code != login1.Code || login2.LoginState != "pending" {
		t.Fatalf("a repeat login while pending must return the same code: %+v vs %+v", login1, login2)
	}
	fireFirstPoll(t, r.srv.Broker)
	waitFor(t, func() bool { return r.srv.Broker.LoginStatus().State == "issued" })
	status := r.call(t, Request{Op: "login-status"})
	if !status.OK || status.LoginState != "issued" {
		t.Fatalf("login-status: %+v", status)
	}
	enroll := r.call(t, Request{Op: "enroll-session-key", RuntimeID: "box-1", Thumbprint: "tp-1"})
	if !enroll.OK || enroll.EnrollmentID == "" || enroll.LeaseExpires == "" {
		t.Fatalf("enroll-session-key after issue: %+v", enroll)
	}
	un1 := r.call(t, Request{Op: "unenroll-session-key", EnrollmentID: enroll.EnrollmentID})
	if !un1.OK {
		t.Fatalf("unenroll-session-key: %+v", un1)
	}
	un2 := r.call(t, Request{Op: "unenroll-session-key", EnrollmentID: enroll.EnrollmentID})
	if !un2.OK {
		t.Fatalf("unenroll-session-key must be idempotent, like Revoke's 204/404-both-succeed contract: %+v", un2)
	}
}

func TestSignStillRequiresDescendancyButEnrollSessionKeyDoesNot(t *testing.T) {
	t.Parallel()
	r := newRig(t, "")
	child := sleeper(t)
	r.callerPID.Store(int64(child.Process.Pid))
	reg := r.call(t, Request{Op: "register"})
	if !reg.OK {
		t.Fatalf("register child: %+v", reg)
	}
	r.callerPID.Store(int64(0))
	signed := r.call(t, Request{Op: "sign", Method: "GET", URL: "https://secrets.test/v1/enrollments/self"})
	if signed.OK || signed.Code != CodeNotASession {
		t.Fatalf("a non-descendant must still be refused sign: %+v", signed)
	}
	login := r.call(t, Request{Op: "login"})
	if !login.OK {
		t.Fatalf("login: %+v", login)
	}
	fireFirstPoll(t, r.srv.Broker)
	waitFor(t, func() bool { return r.srv.Broker.LoginStatus().State == "issued" })
	enroll := r.call(t, Request{Op: "enroll-session-key", RuntimeID: "box-2", Thumbprint: "tp-2"})
	if !enroll.OK || enroll.EnrollmentID == "" {
		t.Fatalf("a non-descendant peer must still be able to enroll-session-key: %+v", enroll)
	}
}

func TestRegisterPinsTheNamedAncestor(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	omp, children := ompTree(t, 1)
	r.callerPID.Store(int64(children[0]))
	resp := r.call(t, Request{Op: "register", Attach: true, RootPID: omp, WaitSeconds: 5})
	if !resp.OK || resp.State != "enrolled" {
		t.Fatalf("register naming the launcher as the root: %+v", resp)
	}
	if resp.RootPID != omp {
		t.Fatalf("the answer's root_pid is %d, want the launcher %d", resp.RootPID, omp)
	}
	sessions := r.srv.Registry.List()
	if len(sessions) != 1 || sessions[0].PID != omp {
		t.Fatalf("the helper's sessions are %+v, want one rooted at the launcher %d", sessions, omp)
	}
	r.callerPID.Store(int64(omp))
	signed := r.call(t, Request{Op: "sign", Method: "GET", URL: "https://secrets.test/v1/enrollments/self"})
	if !signed.OK || signed.EnrollmentID != resp.EnrollmentID {
		t.Fatalf("the root signs inside the session it was pinned for: %+v", signed)
	}
}

func TestRegisterRefusesARootThatIsNotAnAncestor(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	caller := sleeper(t)
	sibling := sleeper(t)
	for _, tc := range []struct {
		name string
		root int
	}{
		{"a sibling", sibling.Process.Pid},
		{"the caller itself", caller.Process.Pid},
		{"pid 1", 1},
		{"a pid that is not there", 1 << 22},
		{"an ancestor that is no session launcher", os.Getpid()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r.callerPID.Store(int64(caller.Process.Pid))
			resp := r.call(t, Request{Op: "register", Attach: true, RootPID: tc.root})
			if resp.OK || resp.Code != CodeBadRequest {
				t.Fatalf("register naming %s as the root: %+v; want BAD_REQUEST", tc.name, resp)
			}
			if sessions := r.srv.Registry.List(); len(sessions) != 0 {
				t.Fatalf("a refused register registered %+v", sessions)
			}
		})
	}
}

func TestRegisterRefusesARootAboveLiveSessions(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	omp, children := ompTree(t, 3)
	before := map[int]Response{}
	for _, pid := range children[:2] {
		r.callerPID.Store(int64(pid))
		reg := r.call(t, Request{Op: "register", WaitSeconds: 5})
		if !reg.OK || reg.State != "enrolled" {
			t.Fatalf("register %d: %+v", pid, reg)
		}
		before[pid] = reg
	}
	r.callerPID.Store(int64(children[2]))
	resp := r.call(t, Request{Op: "register", Attach: true, RootPID: omp, WaitSeconds: 5})
	if resp.OK || resp.Code != CodeBadRequest || !strings.Contains(resp.Error, "live session") {
		t.Fatalf("register naming the launcher above two live sessions: %+v; want BAD_REQUEST naming the live session", resp)
	}
	sessions := r.srv.Registry.List()
	if len(sessions) != 2 {
		t.Fatalf("the helper's sessions are %+v, want the two below the launcher alone", sessions)
	}
	for _, pid := range children[:2] {
		if sess := r.srv.Registry.Get(pid); sess == nil || sess.RuntimeID() != before[pid].RuntimeID {
			t.Fatalf("the session rooted at %d is %+v, want its runtime id %s unchanged", pid, sess, before[pid].RuntimeID)
		}
		r.callerPID.Store(int64(pid))
		signed := r.call(t, Request{Op: "sign", Method: "GET", URL: "https://secrets.test/v1/enrollments/self"})
		if !signed.OK || signed.EnrollmentID != before[pid].EnrollmentID {
			t.Fatalf("a sign from %d: %+v; want its own session's enrollment %s", pid, signed, before[pid].EnrollmentID)
		}
	}
}

func TestRegisterAttachedWithNoRootOutsideASessionIsRefused(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	caller := sleeper(t)
	r.callerPID.Store(int64(caller.Process.Pid))
	id := "s-attach"
	resp := r.call(t, Request{Op: "register", Attach: true, SessionID: &id, WaitSeconds: 5})
	if resp.OK || resp.Code != CodeNotASession || !strings.Contains(resp.Error, "no session launcher (omp)") || !strings.Contains(resp.Error, "register --exec") {
		t.Fatalf("an attached register with no root outside a session: %+v; want NOT_A_SESSION naming the launcher and register --exec", resp)
	}
	if sessions := r.srv.Registry.List(); len(sessions) != 0 {
		t.Fatalf("a refused register registered %+v", sessions)
	}
}

func TestRegisterAttachedWithNoRootInsideASessionNamesIt(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	root := sleeper(t)
	r.callerPID.Store(int64(root.Process.Pid))
	if reg := r.call(t, Request{Op: "register", WaitSeconds: 5}); !reg.OK {
		t.Fatalf("register the session: %+v", reg)
	}
	id := "s-claude"
	resp := r.call(t, Request{Op: "register", Attach: true, SessionID: &id, WaitSeconds: 5})
	if !resp.OK || resp.RootPID != root.Process.Pid || resp.RuntimeID != SessionRuntimeID(id) {
		t.Fatalf("an attached register inside the session: %+v; want the session rooted at %d named %s", resp, root.Process.Pid, SessionRuntimeID(id))
	}
}

func TestRegisterWithoutARootKeepsTheCallersPid(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	child := sleeper(t)
	r.callerPID.Store(int64(child.Process.Pid))
	resp := r.call(t, Request{Op: "register", WaitSeconds: 5})
	if !resp.OK || resp.RootPID != child.Process.Pid {
		t.Fatalf("register with no root: %+v; want the caller %d as the root", resp, child.Process.Pid)
	}
	sessions := r.srv.Registry.List()
	if len(sessions) != 1 || sessions[0].PID != child.Process.Pid {
		t.Fatalf("the helper's sessions are %+v, want one rooted at the caller %d", sessions, child.Process.Pid)
	}
}
