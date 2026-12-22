// packages/envoy/internal/cipher/helper/server_test.go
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

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
)

type rig struct {
	fake   *fakeBroker
	srv    *Server
	sock   string
	cancel context.CancelFunc
	// clock is the fake the server's own timers run on, for a rig built by newRigOn, and nil
	// for one whose server keeps the wall clock. The Broker runs on a fake of its own apart from
	// this one (newLoggedRig), which rig.login moves to the login's first poll.
	clock *clocktest.Fake
	// served is closed once Serve has returned, so a test that stops the helper (cancel) can
	// order what Serve does before it returns against what the test reads.
	served <-chan struct{}
	// serving is the id of the goroutine Serve runs on (goroutinetest.ID), set before Serve
	// starts, so a row that must know what a stopping Serve waits on reads that goroutine's state.
	serving atomic.Uint64
	// callerPID is the pid PeerOf presents for the next connection; 0 means the real peer.
	// Atomic: the server goroutine reads it while the test goroutine writes it.
	callerPID atomic.Int64
	// parentOf, when set, is the parent lookup the registry's ancestry walks use; unset, /proc.
	parentOf atomic.Pointer[func(int) (int, error)]
}

// shortTempDir is a directory of the test's own, removed when the test ends, with room under it
// for the longest path these tests put there: the helper.sock their rigs bind (newLoggedRig,
// contract_test.go). TMPDIR places it, and the helper falls back to /tmp for that length alone,
// where t.TempDir()'s path carries the whole of the test's name and passes the limit
// testtmp.Dir holds a unix socket path to (docs/testing/unix-sockets-in-go-tests.md).
func shortTempDir(t *testing.T) string {
	t.Helper()
	return testtmp.Dir(t, "helper.sock")
}

// newRig builds and serves a rig whose Broker holds no machine credential yet: the caller must
// log it in (see rig.login) before any Enroll — machine session or box — can succeed, since Task
// 1's Broker fails closed until a human has run `agent-secrets machine login`. startRig below
// is newRig plus that login, for every test that doesn't care about the pre-login state itself.
func newRig(t *testing.T, statePath string) *rig {
	t.Helper()
	return newLoggedRig(t, statePath, slog.New(slog.NewTextHandler(os.Stderr, nil)))
}

// newRigOn is newRig with the server's own timers — a register's wait, the enroll retry's
// ladder, the first confirming renew's bound, the renew cadence — on a fake of the row's own,
// so a row fires them rather than waiting them out, and a wait the helper takes that the row
// never fires is a wait that never ends. The Broker runs on a fake of its own apart from the
// server's (newLoggedRig), which rig.login moves to the login's first poll, so a row's moves of
// the server's fake never fire a wait of the Broker's; the records it signs keep the wall clock's
// moments, since the fake broker verifies them against its own.
func newRigOn(t *testing.T, statePath string) *rig {
	t.Helper()
	return newLoggedRigOn(t, statePath, slog.New(slog.NewTextHandler(os.Stderr, nil)))
}

// newLoggedRigOn is newRigOn with log as the helper's logger, as newLoggedRig is newRig with it.
func newLoggedRigOn(t *testing.T, statePath string, log *slog.Logger) *rig {
	t.Helper()
	fake := clocktest.New(time.Now())
	r := newLoggedRig(t, statePath, log, func(s *Server) { s.Clock = fake })
	r.clock = fake
	return r
}

// newLoggedRig is newRig with log as both the Server's and the Broker's logger, as
// cmd/cipher-helper wires them, so a test can read every line the helper writes. The Broker runs
// on a fake of its own (Broker.Clock), which rig.login moves to the login's first poll. Each tune
// runs on the Server before it recovers or serves (serveBroker), so a field it sets is set before
// any goroutine of the server reads it.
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
		// A registered session's watchExit goroutine only ends when Registry.Remove closes its
		// stop channel — cancel(ctx) alone stops enrollLoop/renewLoop (they select on
		// ctx.Done()) but never watchExit. A test whose sleeper(t)-spawned child is killed by
		// ITS OWN t.Cleanup (which runs before this one, since t.Cleanup is LIFO and sleeper is
		// called after startRig returns) has usually already died by the time we get here, so
		// retire() has often already removed the session (and started an async
		// Registry.Save()) before this sweep even runs, and this Remove finds nothing. Either
		// way the session's watchExit closes its peer once its WaitExit returns (Peer.Close's
		// rule), so the sweep closes no peer itself.
		for _, sess := range r.srv.Registry.List() {
			r.srv.Registry.Remove(sess)
		}
		// Close lets a Save already in flight finish and makes every later one (a retire() that
		// removed its session above before this sweep saw it, or an enrollLoop between
		// setEnrolled and its own save()) write nothing, before the context is canceled and
		// TempDir's own cleanup can run. The Broker's Close does the same for its machine file,
		// which an approved login's poll may still be saving.
		r.srv.Registry.Close()
		r.srv.Broker.Close()
		cancel()
		// Serve's own ctx.Done() watcher goroutine closes (and so unlinks) the unix socket
		// asynchronously; wait for Serve itself to return — which only happens after that
		// Close — so the socket is gone before shortTempDir's cleanup removes the directory it
		// lives in.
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

// exchangeUntilGiveUp gives a wall-clock rig the shared test give-up span for each exchange.
// Counted from each handler's start, it ends after the rig's client calls, so a client held
// between connect and write does not lose its call. A fake-clock rig keeps the five-second
// default, whose deadlines only a move of the fake can end (registerWaits).
func exchangeUntilGiveUp(t *testing.T, srv *Server) {
	if srv.Clock == nil {
		srv.ExchangeBound = testwait.UntilGiveUp(t)
	}
}

// startRig is newRig plus an immediate machine login, so the returned rig's Broker already
// holds a credential and ordinary session enrollment (Enroll) can succeed. Tests exercising the
// pre-login state itself (TestLoginOverTheSocketReturnsTheCodeAndEnrollSessionKeyWorksAfterIssue,
// TestSignStillRequiresDescendancyButEnrollSessionKeyDoesNot) call newRig directly instead.
func startRig(t *testing.T, statePath string) *rig {
	t.Helper()
	r := newRig(t, statePath)
	r.login(t)
	return r
}

// login logs r's Broker in against its own fake, moves the Broker's fake clock to the login's
// first poll once the login has armed it (fireFirstPoll), and waits for the login to read "issued".
// Broker.installCredential publishes the credential, issued state and new wake channel together.
// Once LoginStatus reads "issued", CredentialInstalled returns a channel the same install does
// not close.
func (r *rig) login(t *testing.T) {
	t.Helper()
	if _, err := r.srv.Broker.Login(context.Background(), r.srv.Hostname); err != nil {
		t.Fatalf("rig login: %v", err)
	}
	fireFirstPoll(t, r.srv.Broker)
	waitFor(t, func() bool { return r.srv.Broker.LoginStatus().State == "issued" })
}

// call sends req on the rig's socket and returns the helper's answer, failing t on a transport
// error. The call runs on a goroutine of its own (sendCall) and the test waits for its answer
// through testwait.Receive, so an op the helper never answers fails its row naming the op, at
// testwait's margin before the test binary's deadline, and the package's later tests still run;
// a wait_seconds the helper honours, never a span of the test's own, bounds an answer it gives.
func (r *rig) call(t *testing.T, req Request) Response {
	t.Helper()
	return replyOf(t, sendCall(t, r.sock, req), "the helper's answer to "+strconv.Quote(req.Op))
}

// callAnswer is a helper call's reply, or the error that ended the call.
type callAnswer struct {
	resp Response
	err  error
}

// sendCall sends req to the helper at sock on a goroutine of its own and returns the channel its
// one answer comes on. The channel holds that answer until it is received (a buffer of one), so a
// row that waits for something else reads whether the answer has come from the channel's length
// and leaves the answer for replyOf. The call's own deadline is the moment the shared wait gives
// up (testwait.GiveUpAt, read here on the test's goroutine), and under -timeout 0, where no wait
// has an end, it has none, so no span of the test's ends it; its caller waits for the answer with
// testwait.Receive, which gives up at that same moment, naming what it waited for. A call the
// helper never answers ends there on that goroutine.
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

// replyOf waits for the answer on replies (sendCall), and fails the row when the call ended in
// an error.
func replyOf(t *testing.T, replies <-chan callAnswer, what string) Response {
	t.Helper()
	reply := testwait.Receive(t, what, replies)
	if reply.err != nil {
		t.Fatalf("%s: %v", what, reply.err)
	}
	return reply.resp
}

// registerWaits accepts the deadlines of a register's own waits on the server's clock, for a
// register with a wait of wait sent when that clock stood at start, on a fake-clock rig:
// handle's first connDeadline.set, 5 s on; the register's wait (waitForRegister); and handle's
// post-register connDeadline.set, the wait and 5 s on. A row fires none of them: the register
// answers once its session enrolls. The literals keep the production default independently checked.
func registerWaits(start time.Time, wait time.Duration) func(at time.Time) bool {
	waits := []time.Time{start.Add(5 * time.Second), start.Add(wait), start.Add(wait + 5*time.Second)}
	return func(at time.Time) bool { return slices.ContainsFunc(waits, at.Equal) }
}

// goroutineState is the trace of the goroutine whose id is id (goroutinetest.ID), read from one
// dump of every goroutine, and the state its header names ("chan receive", "sync.Mutex.Lock", …)
// without how long it has been in it; both are empty once that goroutine has returned. A row reads
// it to know that a goroutine waits where nothing but the row's own next action can wake it.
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

// TestDrainRefusesARegisterThatArrivesAfterIt: a drain that finds no sessions leaves a helper
// that refuses every later register and enroll-session-key, so none can lose its grants to the
// restart drain licensed.
func TestDrainRefusesARegisterThatArrivesAfterIt(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	// Pin the caller by pid: this tests the drain's refusal, not socket peer discovery,
	// which needs SO_PEERPIDFD and is unavailable on gVisor.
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

// TestUndrainTakesSessionsAgain: undrain, install's undo of a drain whose restart failed, leaves
// a helper that registers sessions again.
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

// TestRegisterRefusesAWaitOutOfRange: a register's wait_seconds takes 0 to MaxWaitSeconds. One
// outside it is answered BAD_REQUEST naming wait_seconds and the range and never the value, and
// registers nothing: 2^62 s wraps to a span of exactly 0, which an unchecked helper takes as no
// wait, registering the caller. A register with the longest wait in range registers the caller.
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
	r.callerPID.Store(0)
	if s := r.call(t, Request{Op: "sessions"}); len(s.Sessions) != 0 {
		t.Fatalf("sessions after registers with their waits out of range: %+v; want none", s.Sessions)
	}
	r.callerPID.Store(int64(child.Process.Pid))
	if resp := r.call(t, Request{Op: "register", WaitSeconds: int(longest)}); !resp.OK {
		t.Fatalf("register with wait_seconds %d = %+v; want the caller registered", longest, resp)
	}
	r.callerPID.Store(0)
	if s := r.call(t, Request{Op: "sessions"}); len(s.Sessions) != 1 {
		t.Fatalf("sessions after the register with the longest wait in range: %+v; want its one session", s.Sessions)
	}
}

// TestTheLongestWaitWithAnyExchangeBoundIsASpan: a register's deadline is its wait plus the
// exchange bound, so the longest wait plus the bound a server takes is a span longer than the wait,
// whatever its ExchangeBound: a wall-clock rig's give-up span is a day under -timeout 0.
func TestTheLongestWaitWithAnyExchangeBoundIsASpan(t *testing.T) {
	t.Parallel()
	longest := time.Duration(MaxWaitSeconds) * time.Second
	for _, bound := range []time.Duration{0, time.Second, time.Hour, 24 * time.Hour, math.MaxInt64} {
		s := &Server{ExchangeBound: bound}
		if span := longest + s.exchangeBound(); span <= longest {
			t.Errorf("the longest wait plus the exchange bound of a server whose ExchangeBound is %v wraps to %v", bound, span)
		}
	}
}

// TestADrainNoRestartFollowsEndsAtItsBound: a drain no restart follows — the install that sent it
// died, or its restart reached another process — ends by itself once its bound passes, and the
// helper logs that it did and takes registrations again. No clock decides the row. First,
// with the product's own timer, which runs on the server's clock, a fake the row moves: a drain
// of a 1 s bound arms that timer for
// exactly its bound, still holds a moment short of it, and ends by itself and logs so when the
// fake reaches it. A drain that ended early would let a session register in the gap before the
// install restarts the helper, and that session would lose its grants. Then the test holds the
// drain's timer itself (setDrainTimer), so both limits are the product's own: the drain arms one
// timer, of exactly its bound, and holds until that timer fires (the lower limit), and ends the
// moment it fires (the upper limit).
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
	// The drain arms its bound before it answers.
	if armed := r.clock.Armed(); !slices.ContainsFunc(armed, drained.Add(bound).Equal) {
		t.Fatalf("the server's clock holds %v after the drain; want its bound armed for %s, %s after it", armed, drained.Add(bound), bound)
	}
	// Nothing but the bound ends a drain no undrain follows, and a move of the fake returns once
	// every timer it fired has run (clocktest), so each read below is the drain's state then.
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

// armed is one call of a Server's timer seam (setDrainTimer): the bound the timer was armed with,
// and the function that ends it, which the row calls when it chooses.
type armed struct {
	bound time.Duration
	end   func()
}

// TestDrainWithSessionsSetsNothing: a drain that finds sessions answers them and leaves the
// helper taking registrations.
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
		Lookup: func(context.Context, string) (string, bool, error) { return sess.identity().Thumbprint, true, nil },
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
	// This test process is the child's PARENT: not a descendant, no proof.
	r.callerPID.Store(int64(0))
	resp := r.call(t, Request{Op: "sign", Method: "GET", URL: "https://secrets.test/v1/enrollments/self"})
	if resp.OK || resp.Code != CodeNotASession {
		t.Fatalf("a non-descendant must get NOT_A_SESSION: %+v", resp)
	}
	// pid 1 is nobody's descendant either.
	r.callerPID.Store(int64(1))
	resp = r.call(t, Request{Op: "sign", Method: "GET", URL: "https://secrets.test/v1/enrollments/self"})
	if resp.OK || resp.Code != CodeNotASession {
		t.Fatalf("pid 1 must get NOT_A_SESSION: %+v", resp)
	}
	// A register from a process INSIDE the child's session (the child itself again) returns it.
	r.callerPID.Store(int64(child.Process.Pid))
	again := r.call(t, Request{Op: "register"})
	if !again.OK || again.RuntimeID != reg.RuntimeID {
		t.Fatalf("register inside a session returns that session: %+v", again)
	}
}

// TestSignRequestBuildsAValidRequestObject covers signRequest's direct output: the compact JWS
// it returns must verify with Plan A's own request-object verifier (record.VerifyRequestObject),
// carry the calling session's own key as iss (never some other value), embed exactly the
// requested agent_secret details and reason, and — since RequestTyp is disjoint from proof's own
// typ header — must NOT verify as a per-call proof (record_test.go's
// TestVerifyRequestObjectAcceptsItsOwnSignAndRefusesTheProofTyp proves the converse: a proof
// refused as a request object).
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

// TestSignRequestOnlyForDescendantsOfARoot mirrors TestSignOnlyForDescendantsOfARoot: sign-request
// uses the exact same descendancy gate as sign (both now go through resolveDescendant), so a peer
// outside the session's process tree and a peer with no registered session at all must both be
// refused, never handed a signed request object.
func TestSignRequestOnlyForDescendantsOfARoot(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	child := sleeper(t)
	r.callerPID.Store(int64(child.Process.Pid))
	reg := r.call(t, Request{Op: "register", WaitSeconds: 5})
	if !reg.OK || reg.State != "enrolled" {
		t.Fatalf("register child: %+v", reg)
	}
	// This test process is the child's PARENT: not a descendant, no request object.
	r.callerPID.Store(int64(0))
	resp := r.call(t, Request{Op: "sign-request", Secrets: []string{"DEEL_API_KEY"}, Reason: "x"})
	if resp.OK || resp.Code != CodeNotASession {
		t.Fatalf("a non-descendant must get NOT_A_SESSION: %+v", resp)
	}
	// pid 1 is nobody's descendant either: unregistered, no session to sign for.
	r.callerPID.Store(int64(1))
	resp = r.call(t, Request{Op: "sign-request", Secrets: []string{"DEEL_API_KEY"}, Reason: "x"})
	if resp.OK || resp.Code != CodeNotASession {
		t.Fatalf("pid 1 must get NOT_A_SESSION: %+v", resp)
	}
}

func TestRegisterFromDescendantReturnsTheAncestorSession(t *testing.T) {
	t.Parallel()
	r := startRig(t, "")
	root := r.call(t, Request{Op: "register", WaitSeconds: 5}) // this test process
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
	// unregister answers before its revoke ends (retire fires the revoke off), so the DELETE is
	// waited for rather than read at once.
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
	signed := r.call(t, Request{Op: "sign", Method: "GET", URL: "https://x/v1/enrollments/self"})
	if signed.OK || signed.Code != CodeNotEnrolled {
		t.Fatalf("before enrollment: %+v", signed)
	}
	// Two 503s, each retried on the ladder's own wait — 1 s, then 2 s — armed on the server's
	// clock and fired here, and then the 201.
	for _, wait := range []time.Duration{time.Second, 2 * time.Second} {
		fireArmedAt(t, r.clock, r.clock.Now().Add(wait), fmt.Sprintf("the enroll retry's wait after a 503, %s from now", wait))
	}
	waitUpTo(t, func() bool { return r.srv.Registry.Get(os.Getpid()).snapshot().State == "enrolled" },
		"two 503s then a 201 must end enrolled (1 s + 2 s backoff)")
}

// TestRenewRunsAndARefusedRenewReenrolls: the helper renews a session's enrollment at a third
// of the lease the broker gave it, and a renew the broker refuses as not live has the helper
// enroll again, under a new enrollment for the same runtime id. The server's timers and the
// fake's leases run on the rig's one clock, which only the row moves: each renew comes when the
// row fires it, and no lease can end under the row, however slow the host is. The only refusal
// is the one the row makes, by having the fake forget the enrollment.
func TestRenewRunsAndARefusedRenewReenrolls(t *testing.T) {
	t.Parallel()
	r := newRigOn(t, "")
	r.fake.mu.Lock()
	r.fake.clock = r.clock.Now
	r.fake.lease = 900 * time.Second // the production lease: one renew per 300 s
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
	runtimeID := sess.RuntimeID()

	// fireRenew waits until the rig's clock holds one timer, the renew renewLoop arms for the
	// lease the fake last gave, which ends 900 s on, at a third of it, 300 s on, and fires it. The
	// deadline of the row's own register connection is no longer among them by then: its handler
	// disarms it once done.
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

	// The broker forgets the enrollment (its lease lapsed during an outage): the next renew is
	// refused 401 ENROLLMENT_NOT_LIVE, and the helper enrolls again.
	r.fake.mu.Lock()
	delete(r.fake.enrolled, id)
	delete(r.fake.byTP, sess.identity().Thumbprint)
	r.fake.mu.Unlock()
	fireRenew("the renew after the fake forgot the enrollment")
	next := testwait.Until(t, "the session to enroll again after its renew was refused", func() (string, bool) {
		next := sess.identity().EnrollmentID
		return next, next != "" && next != id
	})
	if renews() != 1 || sess.RuntimeID() != runtimeID {
		t.Fatalf("after the refused renew: %d renews, runtime id %q, enrollment %q; want the one renew, runtime id %q kept, an enrollment other than %q",
			renews(), sess.RuntimeID(), next, runtimeID, id)
	}
}

func TestRecoverRepinsLiveSessionsWithFreshKeys(t *testing.T) {
	t.Parallel()
	state := filepath.Join(t.TempDir(), "sessions.json")
	r := startRig(t, state)
	child := sleeper(t)
	r.callerPID.Store(int64(child.Process.Pid))
	first := r.call(t, Request{Op: "register", WaitSeconds: 5})
	oldSess := r.srv.Registry.Get(child.Process.Pid)
	oldTP := oldSess.identity().Thumbprint
	// register()'s WaitSeconds only waits on sess.ready, which enrollLoop's setEnrolled closes
	// BEFORE the s.save() a few lines later in the same goroutine — so the call above returning
	// does not mean the enrolled record has actually reached disk yet. Wait for it explicitly:
	// srv2.Recover below reads only what's on disk, and quiescing the old session first (next)
	// removes it from the in-memory registry, so if s.save() runs after that Remove, it snapshots
	// an already-empty registry and overwrites the state file with nothing to recover.
	awaitSaved(t, state, child.Process.Pid, first.EnrollmentID)
	// Quiesce the old session's watchExit before simulating the helper's death: r.cancel() only
	// stops enrollLoop/renewLoop (they select on ctx.Done()), never watchExit, which ends only when
	// Registry.Remove closes sess.stop, and then closes the session's peer itself. Left running, it
	// would still be pinning the same child pid when srv2 recovers below, and both would race
	// retire/Save against each other — and against this test's own t.TempDir() cleanup — once the
	// child process is killed during test teardown. Remove (not retire): retire would also
	// delete/revoke the enrollment this test is about to recover from disk.
	r.srv.Registry.Remove(oldSess)
	r.cancel() // the helper dies; keys are gone with it
	// And it saves nothing more: a save the old helper still had in flight finishes, and any
	// later one writes nothing, so srv2 below reads the state the old helper left and no save
	// of the old one lands over it afterwards. Close is what guarantees that, not a pause.
	r.srv.Registry.Close()
	// A second helper on the same state and the same fake broker.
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
	// The recovered session's own goroutine revokes the old enrollment before its first enroll
	// call (Recover's ordering, from a review of the helper; enrollLoop revokes the session's
	// lapsed id first): by the time sess reads "enrolled" above, the old id must already be
	// revoked, so this poll should already find it on the first check.
	testwait.Until(t, "the old enrollment must be revoked", func() ([]string, bool) {
		_, deletes, _ := r.fake.snapshot()
		return deletes, slices.Contains(deletes, first.EnrollmentID)
	})
	// Quiesce srv2's own recovered session too, synchronously, before this test returns: its
	// watchExit is still pinning the same child pid and would otherwise still be live when
	// t.Cleanup kills the child and t.TempDir() removes this test's directories — an async
	// retire/Save racing the state directory's own removal, exactly like the old rig's session
	// above. Remove ends that watchExit, which closes the session's peer. All assertions are
	// already made; nothing further needs srv2's registry.
	if sess != nil {
		srv2.Registry.Remove(sess)
	}
	// srv2 isn't fenced by startRig's own t.Cleanup (it's a second, manually-constructed
	// server); apply the same fence directly here. Close waits for any of srv2's own Save calls
	// in flight and makes every later one (not yet started, e.g. an enrollLoop between
	// setEnrolled and its own save() a few lines later) write nothing, before this test returns
	// and t.TempDir() removes the state directory those writes go into. The Broker's Close does
	// the same for its machine file.
	srv2.Registry.Close()
	srv2.Broker.Close()
}

// TestRecoverRevokesThePriorEnrollmentBeforeReenrolling is the regression for the Important
// finding on Recover's ordering (a review's second pass over the helper): against the
// real broker, Recover's old enrollment id must be gone before the re-pinned session's first
// enroll call, because the real broker's idempotent-enroll conflict is keyed on
// (launcher_credential_id, runtime_id), not thumbprint — a fresh key for a runtime that still
// has a live row is refused outright (fakeBroker's runtimeIDToID models exactly that; byTP
// alone, keyed on the recovered session's brand-new thumbprint, cannot). fakeBroker's
// revokeFirstGate holds the old row "live" while the revoke waits, so a concurrent (buggy)
// enroll would hit that conflict if one were ever attempted; the fixed enrollLoop revokes
// synchronously before its first Broker.EnrollIdentity call, so no enroll is ever attempted
// while the gate holds and conflicts stays zero. The row reads that from the enrollLoop's own
// state: once the goroutine Recover started it on (adopt) is inside the held revoke, read from
// the goroutine dump, it can send no enroll until the row lets the revoke go.
func TestRecoverRevokesThePriorEnrollmentBeforeReenrolling(t *testing.T) {
	t.Parallel()
	state := filepath.Join(t.TempDir(), "sessions.json")
	r := startRig(t, state)
	child := sleeper(t)
	r.callerPID.Store(int64(child.Process.Pid))
	first := r.call(t, Request{Op: "register", WaitSeconds: 5})
	// Wait for the enrolled record to actually reach disk before quiescing the old session —
	// see TestRecoverRepinsLiveSessionsWithFreshKeys's identical wait for why this is needed.
	awaitSaved(t, state, child.Process.Pid, first.EnrollmentID)
	oldSess := r.srv.Registry.Get(child.Process.Pid)
	// Remove closes the session's stop channel and ends watchExit, which closes the peer.
	r.srv.Registry.Remove(oldSess)
	r.cancel()             // the helper dies; keys are gone with it
	r.srv.Registry.Close() // and saves nothing more (TestRecoverRepinsLiveSessionsWithFreshKeys)
	// Hold the old row "live" once srv2.Recover asks to revoke it: nothing has issued a DELETE
	// for this broker yet, so this is that first (and only) one.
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
	// Recover runs on this goroutine, so adopt starts the recovered session's loops from it.
	created := fmt.Sprintf(".(*Server).adopt in goroutine %d\n", goroutinetest.ID())
	srv2.Recover(ctx)
	// The revoke reaches the fake and waits at the gate, with the old row still live. The
	// session's enroll comes only from the enrollLoop adopt started for it, which revokes the
	// lapsed id before it enrolls: once that loop is inside the held revoke, it can send no enroll
	// until the row opens the gate. An enroll that arrives first, or a loop that goes on to enroll
	// without waiting for its revoke, fails the row by name.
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
	// Quiesce srv2's own recovered session, synchronously, before this test returns — see
	// TestRecoverRepinsLiveSessionsWithFreshKeys's identical teardown for why this is needed.
	srv2.Registry.Remove(sess)
	srv2.Registry.Close()
	srv2.Broker.Close()
}

// awaitSaved waits until the state file at state holds pid's record with enrollment id. A
// register's WaitSeconds waits only on the session's ready, which enrollLoop's setEnrolled closes
// BEFORE its s.save(), so a register returning does not mean the enrolled record is on disk.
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

// TestRecoverFallsBackToIndependentRevokeIfTheRepinnedSessionEndsMidBackoff is the regression for
// this: enrollLoop's revoke-before-enroll guard calls revokeLapsed synchronously, and
// revokeLapsed retries indefinitely with backoff — so if the re-pinned session ends
// (Registry.Remove, exactly what retire/unregister would do) while that revoke is genuinely stuck
// retrying against a failing broker, the prior id would be abandoned: Registry.Remove is the
// registry step alone and revokes nothing, and once it drops the record a later restart's Recover
// has no way to find the prior id either. revokeLapsed therefore hands the id to the same
// bounded, independent s.revoke used elsewhere whenever it gives up because the session ended
// rather than because ctx was canceled. fakeBroker's revokeFailFirst answers every revoke with a
// 503 (an unreachable broker, not merely a slow one) until the session has ended and its own
// retry loop has handed the id on, so revokeLapsed is genuinely retrying when the session ends,
// however long the test takes to get there: no assertion here has to land inside a real backoff
// window, and every wait ends on its fact. Only then is the fault cleared, so only the handed-off
// revoke can land the prior id (endSessionThenReleaseRevokes).
func TestRecoverFallsBackToIndependentRevokeIfTheRepinnedSessionEndsMidBackoff(t *testing.T) {
	t.Parallel()
	state := filepath.Join(t.TempDir(), "sessions.json")
	r := startRig(t, state)
	child := sleeper(t)
	r.callerPID.Store(int64(child.Process.Pid))
	first := registerEnrolled(t, r)
	// Wait for the enrolled record to actually reach disk before quiescing the old session —
	// see TestRecoverRepinsLiveSessionsWithFreshKeys's identical wait for why this is needed.
	awaitSaved(t, state, child.Process.Pid, first.EnrollmentID)
	// The old helper writes the state file no more from here (Registry.Close lets a save in flight
	// finish first), so the record Recover reads below is the one just read, whatever the old
	// helper's goroutines do as they stop; then its session ends and it stops serving.
	r.srv.Registry.Close()
	oldSess := r.srv.Registry.Get(child.Process.Pid)
	// Remove closes the session's stop channel and ends watchExit, which closes the peer.
	r.srv.Registry.Remove(oldSess)
	r.cancel() // the helper dies; keys are gone with it
	testwait.Receive(t, "the old helper's Serve to return", r.served)
	r.srv.waitRevokes(t)
	// Fail every revoke of the old enrollment until the test clears it, after the session ends.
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
	// Wait for the first revoke attempt to arrive and for revokeLapsed to arm its retry.
	// End the re-pinned session while that retry is still pending.
	testwait.Until(t, "the re-pinned session's first revoke attempt of the old enrollment", func() (int, bool) {
		r.fake.mu.Lock()
		defer r.fake.mu.Unlock()
		return r.fake.revokeAttempts, r.fake.revokeAttempts >= 1
	})
	if id := sess.identity().EnrollmentID; id != "" {
		t.Fatalf("the re-pinned session must not have reached its own first enroll yet: %q", id)
	}
	fake2.AwaitArmedAt(t, "the re-pinned session's revoke retry, a second after its first try failed", fake2.Now().Add(time.Second))
	// The independent fallback must still revoke the old enrollment even though the session that
	// was supposed to revoke it is gone.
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
	// Recover sends the dead record's revoke on a goroutine of its own (goRevoke) before the
	// rig logs in, so its first try fails for want of a credential, and the bounded revoke
	// (Server.revoke) arms its retry 2 s later on the server's fake, which nothing has moved from
	// its start. The row waits for that retry before it logs in, since a first try that ran after
	// the install would succeed and arm none, and fires it once the login is in. A second try
	// that fails arms the third 2 s on (Server.revoke), which nothing in the row fires, and
	// fails the row at once.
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

// TestRenewRefusedRevokesTheLapsedEnrollmentBeforeReenrolling is the regression for the review's
// finding C2: the real broker's idempotent-enroll endpoint can answer a renew-refused ("your
// lease lapsed") enrollment id with itself forever, since a repeat enroll for the same
// thumbprint matches on the still-live row rather than minting a fresh one. The fake here models
// that faithfully — it keeps the enrollment row and its stale lease past expiry instead of
// deleting anything, refuses renew only because the lease has passed, and repeats the SAME id
// and SAME stale lease on the next enroll — so a fixed renewLoop must revoke the lapsed id
// before enrolling again, and this proves it does: within a bounded time the session ends up
// enrolled under a genuinely NEW id, having explicitly revoked the old one, never spinning.
//
// The lapse is the fake's genuine expiry path, with nothing timed against it: the fake's leases
// and the server's renew cadence run on the rig's one clock, which only the row moves. The row
// moves it to the end of the enrollment's stored lease, which fires the session's first renew, a
// third of the way in, and the fake holds that renew at its renew gate until the clock stands at
// the lease's end, so the renew is refused because the lease has passed however slow the host is.
// The fresh enrollment's lease runs from there, and the row moves the clock no further.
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
	// The renew is armed only once the enrollment has started its renew loop; a move made before
	// that would leave the loop's first wait armed past the clock's last move, never fired.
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

// TestRegisterRejectsAPeerWhosePIDChangedDuringTheAncestryWalk is the regression for the
// review's finding I1 on register's "existing session" path: Registry.Root's ancestry walk
// resolves pid to a session while the peer's pidfd stays open, but the pid number itself can be
// reused by the kernel meanwhile (Peer's doc comment), so the walk's result must be trusted only
// once peer.PID() is re-read and still names pid. Calling register() directly with a peer pinned
// to a DIFFERENT live process than the pid argument reproduces exactly that mismatch without
// needing to win a real kernel race.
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

// TestRegisterRejectsAPeerWhosePIDChangedBeforeAdopting covers the same finding on the "new
// session" path: a pid the ancestry walk finds unclaimed must not be adopted for a peer that no
// longer names it, and the registry must not keep a half-adopted entry for the pid either.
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

// TestSignRejectsAPeerWhosePIDChangedDuringTheAncestryWalk is the regression for finding 1 (HIGH,
// a review of the helper): sign() must keep the connecting peer's pidfd open through
// Registry.Root's ancestry walk and re-verify peer.PID() against pid before trusting a resolved
// session, exactly like register's "existing session" path — otherwise a pid the kernel reuses
// mid-walk could get a signed proof for another session's enrollment (full impersonation).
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

// TestUnregisterRejectsAPeerWhosePIDChangedDuringTheAncestryWalk is the same regression for
// unregister(): a peer that no longer names the resolved pid must not be trusted to force-revoke
// that session's enrollment (denial of service).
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

// TestLoginOverTheSocketReturnsTheCodeAndEnrollSessionKeyWorksAfterIssue drives the socket
// protocol end to end for the pass-through ops: enroll-session-key before any machine login names
// the login command (the same fail-closed error Broker.EnrollSessionKey's launcherProof call
// produces); login returns a human-facing code and a repeat while pending returns the SAME code;
// once the fake issues it, login-status reports "issued" and enroll-session-key succeeds;
// unenroll-session-key is idempotent (a second call for the same id is still OK, matching
// Broker.Revoke's 204/404-both-succeed contract). newRig, not startRig: this test needs the
// rig's OWN pre-login window, which startRig's automatic login would already have closed.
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
	// The login's first token poll waits on the Broker's fake, so both pending reads above came
	// before any poll. Moving the fake to that poll lets it run, and the fake issues the login.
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

// TestSignStillRequiresDescendancyButEnrollSessionKeyDoesNot pins the stated boundary:
// enroll-session-key is a pass-through broker call available to ANY peer, while sign still
// requires the caller to be a descendant of a registered session root. A peer that is refused sign
// as NOT_A_SESSION must still be able to log in and enroll-session-key, proving the delta did not
// widen sign's own check. newRig, not startRig: register (WaitSeconds omitted) only needs the child
// to be a registered session for the descendancy check below, never for it to finish enrolling.
func TestSignStillRequiresDescendancyButEnrollSessionKeyDoesNot(t *testing.T) {
	t.Parallel()
	r := newRig(t, "")
	child := sleeper(t)
	r.callerPID.Store(int64(child.Process.Pid))
	reg := r.call(t, Request{Op: "register"})
	if !reg.OK {
		t.Fatalf("register child: %+v", reg)
	}
	// This test process is the child's PARENT: not a descendant, refused sign.
	r.callerPID.Store(int64(0))
	signed := r.call(t, Request{Op: "sign", Method: "GET", URL: "https://secrets.test/v1/enrollments/self"})
	if signed.OK || signed.Code != CodeNotASession {
		t.Fatalf("a non-descendant must still be refused sign: %+v", signed)
	}
	// The SAME non-descendant peer may enroll-session-key: it is not a registry-session op.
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

// TestRegisterPinsTheNamedAncestor: a register that names its session launcher as its root makes
// THAT process the session root, not the caller. The caller here is a child of a launcher, which
// it names; the session's pid is the launcher's, every later request from the caller resolves to
// it, and the proof it signs is the session's — so a build that pinned the caller instead (the
// behaviour before this change) refuses the register outright, since the caller's pid is not the
// root it asked for.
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
	// The root outlives the caller, which is the whole point: a sign from the launcher itself
	// is inside the session, and so is one from any other child of it.
	r.callerPID.Store(int64(omp))
	signed := r.call(t, Request{Op: "sign", Method: "GET", URL: "https://secrets.test/v1/enrollments/self"})
	if !signed.OK || signed.EnrollmentID != resp.EnrollmentID {
		t.Fatalf("the root signs inside the session it was pinned for: %+v", signed)
	}
}

// TestRegisterRefusesARootThatIsNotAnAncestor: the root a register names must be a strict
// ancestor of the caller, and a session launcher. A sibling, the caller itself, pid 1, a pid that
// is not there and an ancestor that is no launcher (this test process, above the caller, as a
// tmux server or a login shell is) are each BAD_REQUEST with no session registered — otherwise
// any process could make a stranger's process, or the whole login's process tree and every
// session started in it later, one session of its own.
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

// TestRegisterRefusesARootAboveLiveSessions: a launcher with two live sessions below it cannot
// be named as a root by a third process under it, which is in neither session. Admitted, it
// would hold both sessions' processes in its own tree, and before the registry's lookup found
// the nearest root (it took the lowest pid, which an ancestor usually has) their sign calls and
// requests became the new session's. The register is BAD_REQUEST, and each session keeps its
// root, its runtime id and its own enrollment for its own processes' signs.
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

// TestRegisterAttachedWithNoRootOutsideASessionIsRefused: a register run without --exec that
// found no launcher above it (attach, no root_pid), from a process in no session, is refused
// NOT_A_SESSION, naming the relaunch under `register --exec`, and registers nothing: the
// caller's own process ends with the command, so a session rooted at it would be nobody's.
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

// TestRegisterAttachedWithNoRootInsideASessionNamesIt: a process inside a session that
// `register --exec` started for a command that is no launcher (`--exec -- claude`) has no `omp`
// above it, so its register --session-id names no root; the helper answers from the session the
// caller is in, names it, and gives that session's root as the answer's root_pid.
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

// TestRegisterWithoutARootKeepsTheCallersPid: a register that names no root — `--exec`, and
// every client from before this field — pins the caller exactly as it always did.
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
