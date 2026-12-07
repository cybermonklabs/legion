// The publish route's window on the listener's clock (publishHandler, sendToRole): a row that
// drives a role send's window on a clocktest.Fake, and the helpers stored_copy_answer_test.go and
// publish_budget_clock_test.go share with it to hold a read the window or a budget bounds at its
// call and read the moment that read's deadline ends it.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// heldRouteRead holds a read at its call until the context the read was given ends: it reports
// that a read started (started, closed at the first call), keeps the first read's context (ctx),
// and records the error that context ended with; nothing else lets the read go on. A fake's
// context reports its parent's deadline and never its own (clock.WithShownDeadline), so a row
// reads the moment a deadline ends the read by moving the listener's fake to it (requireEndsAt).
type heldRouteRead struct {
	started chan struct{}
	once    sync.Once
	ctx     context.Context
	ended   chan error
}

func newHeldRouteRead() *heldRouteRead {
	return &heldRouteRead{started: make(chan struct{}), ended: make(chan error, 16)}
}

// hold blocks its caller until ctx ends, as a read the bus does not answer does.
func (h *heldRouteRead) hold(ctx context.Context) {
	h.once.Do(func() {
		h.ctx = ctx
		close(h.started)
	})
	<-ctx.Done()
	select {
	case h.ended <- ctx.Err():
	default:
	}
}

// awaitStarted waits until a held read has started, and fails t, naming the answer, when the
// request answered first: a read the code made under no context it was handed would never be held.
func (h *heldRouteRead) awaitStarted(t *testing.T, what string, answered <-chan *httptest.ResponseRecorder) {
	t.Helper()
	testwait.Until(t, what+" held at its call", func() (string, bool) {
		select {
		case <-h.started:
			return "started", true
		case recorder := <-answered:
			t.Fatalf("the request was answered %d %s before %s was held", recorder.Code, recorder.Body.String(), what)
		default:
		}
		return "not yet started", false
	})
}

// requireEndsAt fails t unless the first held read's deadline is at, on fake, and no other moment:
// it waits for a deadline armed on fake at at (deadline names it), moves fake to a nanosecond
// before at and requires the read's context still live, then moves fake to at and requires the
// read to end with context.DeadlineExceeded. A fake's deadline context ends at the move that
// reaches it, on the goroutine that moves the fake, so a deadline at an earlier moment has ended
// the read's context by the time the first move returns.
func (h *heldRouteRead) requireEndsAt(t *testing.T, fake *clocktest.Fake, what, deadline string, at time.Time) {
	t.Helper()
	fake.AwaitArmedAt(t, deadline, at)
	fake.Set(at.Add(-time.Nanosecond))
	if err := h.ctx.Err(); err != nil {
		t.Fatalf("%s ended with %v a nanosecond before %s, want it held until then", what, err, deadline)
	}
	fake.Set(at)
	if got := testwait.Receive(t, what+" to end with its context", h.ended); !errors.Is(got, context.DeadlineExceeded) {
		t.Fatalf("%s ended with %v at %s, want %v", what, got, deadline, context.DeadlineExceeded)
	}
}

// heldClaims is a role send's claim store (listenerDeps.claimStore) over claims: the reads from
// the from-th on, counted from 1, are held (heldRouteRead) and then made with the ended context,
// so the answer is the store's own.
type heldClaims struct {
	claims roles.ClaimStore
	from   int32
	reads  atomic.Int32
	held   *heldRouteRead
}

func (c *heldClaims) RoleClaim(ctx context.Context, role string) (store.RoleClaim, error) {
	if c.reads.Add(1) >= c.from {
		c.held.hold(ctx)
	}
	return c.claims.RoleClaim(ctx, role)
}

// heldStoredReader is a role send's reader of a stored forward (listenerDeps.storedCopyReader)
// over reader: each read is held (heldRouteRead) and then made with the ended context.
type heldStoredReader struct {
	reader storedReader
	held   *heldRouteRead
}

func (r heldStoredReader) NextStoredMessage(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error) {
	r.held.hold(ctx)
	return r.reader.NextStoredMessage(ctx, subject, seq)
}

// startServing serves request through handler on a goroutine of its own, and returns the channel
// its recorder is sent on once the handler returns.
func startServing(handler http.Handler, request *http.Request) <-chan *httptest.ResponseRecorder {
	served := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		served <- recorder
	}()
	return served
}

// pipedBody is a request body a row writes only once the handler has begun to read it: read is
// closed at the handler's first Read. publishHandler reads its arrival before its body, so a row
// that moves the listener's fake clock between the two moves it past the arrival and before
// every later step of the route.
type pipedBody struct {
	*io.PipeReader
	writer   *io.PipeWriter
	readOnce sync.Once
	read     chan struct{}
	sendOnce sync.Once
}

func (b *pipedBody) Read(p []byte) (int, error) {
	b.readOnce.Do(func() { close(b.read) })
	return b.PipeReader.Read(p)
}

// send writes body down the pipe and closes it, from a goroutine of its own; only the first send
// writes.
func (b *pipedBody) send(body string) {
	b.sendOnce.Do(func() {
		go func() {
			_, err := io.WriteString(b.writer, body)
			_ = b.writer.CloseWithError(err)
		}()
	})
}

// end closes the pipe with nothing written, if nothing was sent: a row that ended before it wrote
// the body hands it to startPublish as a release.
func (b *pipedBody) end() { b.send("") }

// pipedPublish is a publish request whose body is a pipe (pipedBody).
func pipedPublish() (*http.Request, *pipedBody) {
	reader, writer := io.Pipe()
	piped := &pipedBody{PipeReader: reader, writer: writer, read: make(chan struct{})}
	request := httptest.NewRequest(http.MethodPost, "/v1/messages/publish", piped)
	request.Header.Set("Content-Type", "application/json")
	return request, piped
}

// onFakeClock puts rig's listener on a clocktest.Fake standing at start until the row moves it
// (putOnFakeClock), and puts back its clock and delivery handler when the row ends.
func (rig *senderLimitRig) onFakeClock(t *testing.T, start time.Time) *clocktest.Fake {
	t.Helper()
	fake := clocktest.New(start)
	clock, delivery := rig.deps.clock, rig.deps.delivery
	putOnFakeClock(rig.deps, fake)
	t.Cleanup(func() { rig.deps.clock, rig.deps.delivery = clock, delivery })
	return fake
}

// putOnFakeClock hands deps' listener fake as its clock (listenerDeps.clock) and as its delivery
// handler's now, which the role send's resolution age and forward fence read.
func putOnFakeClock(deps *listenerDeps, fake *clocktest.Fake) {
	onFake := *deps.delivery
	onFake.now = fake.Now
	deps.clock, deps.delivery = fake, &onFake
}

// forwardGate stands in for the stream's answer to every role forward the rig's routes make: each
// forward reports itself on calls and is answered by answer, called on the send's goroutine.
type forwardGate struct {
	calls chan struct{}
	made  atomic.Int32
}

// gateForwards has every role forward of the rig's routes go through a forwardGate answered by
// answer, on the delivery config onFakeClock set, which the row's end puts back.
func (rig *senderLimitRig) gateForwards(answer func() (bus.StoredAck, error)) *forwardGate {
	gate := &forwardGate{calls: make(chan struct{}, 1024)}
	delivery := *rig.deps.delivery
	delivery.forwardRole = func(string, contracts.Envelope, string, time.Duration) (func() (bus.StoredAck, error), error) {
		gate.made.Add(1)
		select {
		case gate.calls <- struct{}{}:
		default:
		}
		return answer, nil
	}
	rig.deps.delivery = &delivery
	return gate
}

// next waits for the next forward the route made.
func (g *forwardGate) next(t *testing.T, what string) {
	t.Helper()
	testwait.Receive(t, what, g.calls)
}

// startedPublish is a publish through a senderLimitRig's routes served on a goroutine of its own,
// while the row moves the listener's fake clock and answers what the route holds.
type startedPublish struct {
	rig      *senderLimitRig
	before   int
	served   <-chan *httptest.ResponseRecorder
	answered *httptest.ResponseRecorder
}

// startPublish serves request through rig's routes on a goroutine of its own. A row that ends
// before the publish is answered runs releases, which let go what the row holds, moves fake an
// hour on, past every deadline the route set on it, and waits for the answer, so no publish
// outlives the row whose seams it reads.
func (rig *senderLimitRig) startPublish(t *testing.T, fake *clocktest.Fake, request *http.Request, releases ...func()) *startedPublish {
	t.Helper()
	publish := &startedPublish{rig: rig, before: len(rig.harness.logs.String()), served: startServing(rig.mux, request)}
	t.Cleanup(func() {
		if publish.answered == nil {
			for _, release := range releases {
				release()
			}
			fake.Advance(time.Hour)
			publish.answered = testwait.Receive(t, "the publish the row left to be answered", publish.served)
		}
	})
	return publish
}

// answer waits for the publish's answer and reads it as serveLimited reads one, with the one
// record line the route wrote for it.
func (p *startedPublish) answer(t *testing.T) limitedAnswer {
	t.Helper()
	if p.answered == nil {
		p.answered = testwait.Receive(t, "the publish to be answered", p.served)
	}
	answer := limitedAnswer{status: p.answered.Code, retryAfter: p.answered.Header().Get("Retry-After"), raw: p.answered.Body.String()}
	if err := json.Unmarshal(p.answered.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the answer %s: %v", answer.raw, err)
	}
	written := p.rig.harness.logs.String()[p.before:]
	lines := linesIn(written, "listener publish", nil)
	if len(lines) != 1 {
		t.Fatalf("the publish wrote %d %q lines, want one:\n%s", len(lines), "listener publish", written)
	}
	answer.line = lines[0]
	return answer
}

// A forward stored past its fence after the send's window ended on the listener's clock is still
// answered by what its withdrawal finds. A fake is the listener's clock (listenerDeps.clock, the
// window), and the rig's own clock is its delivery handler's now (the fence) and the store time of
// its forwards (crashRig.storedAt): the route resolves A, its forward waits inside the listener's
// forward (holdForward) before its acknowledgement returns, B takes the role, and both clocks move
// 56 minutes, past the fence (roles.ForwardStoredTooLate) and so past the send's 4 s window, which
// ends the send's context. Released, the forward runs on a deadline of its own and its
// acknowledgement returns; the withdrawal reads the claim and publishes its mark detached from
// that ended context (withdrawLateForward), so the send is answered 504 naming A and
// roles.ErrForwardStoredTooLate and the mark is on the kept lane, as the rows of
// TestAPublishForwardStoredPastItsFenceIsAnsweredByWhatItsWithdrawalFinds, whose window does not
// end, specify. A withdrawal that read the send's context instead would answer the 503
// maybe_stored here.
func TestALateForwardPastTheSendsWindowOnTheListenersClockIsStillWithdrawn(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const a, b, role = "ses_pubwindow_a", "ses_pubwindow_b", "pubwindow"
	const message = "a publish whose forward waits past its window and its fence"
	rig.gone(a)
	rig.claim(rig.away, a, role)
	rig.relayed(b, answerDone)
	body, err := json.Marshal(map[string]any{
		"topic": contracts.RoleTopicPrefix + role, "source": "agent", "source_session": crashSender,
		"message": message, "idempotency_key": uuid.NewString(),
	})
	if err != nil {
		t.Fatal(err)
	}
	// The fake reads the wall clock plus what the row adds (clocktest.Held), as the rig's own
	// clock does, so the copies and records the claim's handover dates stand where they would.
	fake := clocktest.Held()
	rig.deps.clock = fake
	var withdrawals atomic.Int32
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{beforeWithdraw: func(string, uint64) { withdrawals.Add(1) }})

	held, release := rig.holdForward(message)
	request := httptest.NewRequest(http.MethodPost, "/v1/messages/publish", strings.NewReader(string(body)))
	request.Header.Set("Content-Type", "application/json")
	answered := startServing(rig.mux, request)
	testwait.Receive(t, "the publish's forward to "+a+" waiting inside the listener's forward", held)
	rig.claim(rig.mux, b, role)
	rig.clock.advance(56 * time.Minute)
	fake.Advance(56 * time.Minute)
	release()
	first := testwait.Receive(t, "the held publish's answer", answered)
	if got := withdrawals.Load(); got != 1 {
		t.Fatalf("the route withdrew the late forward %d times, want once: the row tests nothing", got)
	}
	var failure listenerwire.RoleSendFailure
	if err := json.Unmarshal(first.Body.Bytes(), &failure); err != nil || first.Code != http.StatusGatewayTimeout || failure.Reason != string(sendDeliveryFailed) ||
		failure.Holder != a || !strings.Contains(failure.Error, roles.ErrForwardStoredTooLate.Error()) {
		t.Fatalf("the held publish answered %d %s, want the 504 delivery_failed naming %s and %q", first.Code, first.Body.String(), a, roles.ErrForwardStoredTooLate)
	}
	marks := 0
	readCtx := testnats.Context(t)
	for next := uint64(1); ; {
		stored, err := rig.harness.client.NextStoredMessage(readCtx, bus.KeptRoleSubject(role), next)
		if err != nil {
			break
		}
		next = stored.Sequence + 1
		frame, err := readRoleFrame(stored.Data)
		if err != nil {
			continue
		}
		if item := frame.envelope(); item.EventID == failure.EventID && isWithdrawnFrame(item.DedupeKey, stored.MsgID, role) {
			marks++
		}
	}
	if marks != 1 {
		t.Fatalf("the kept lane holds %d withdrawal marks of %s, want 1", marks, failure.EventID)
	}
}
