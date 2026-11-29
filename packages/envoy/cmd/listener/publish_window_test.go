// The publish route's window on the listener's clock (publishHandler, sendToRole): the rows that
// drive a role send's window on a clocktest.Fake with the reads it bounds held at their calls, and
// the helpers stored_copy_answer_test.go and publish_budget_clock_test.go share with them.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// heldRead holds a read at its call until the context the read was given ends: it reports that a
// read started (started, closed at the first call) and records the cause that context ended with
// (context.Cause), and nothing else lets the read go on. A row reads that cause to tell the
// deadline that ended the read: the route's window and budgets each carry a cause of their own,
// where a bound of the read's own ends it with context.DeadlineExceeded.
type heldRead struct {
	started chan struct{}
	once    sync.Once
	ended   chan error
}

func newHeldRead() *heldRead {
	return &heldRead{started: make(chan struct{}), ended: make(chan error, 16)}
}

// hold blocks its caller until ctx ends, as a read the bus does not answer does.
func (h *heldRead) hold(ctx context.Context) {
	h.once.Do(func() { close(h.started) })
	<-ctx.Done()
	select {
	case h.ended <- context.Cause(ctx):
	default:
	}
}

// awaitStarted waits until a held read has started, and fails t, naming the answer, when the
// request answered first: a read the code made under no context it was handed would never be held.
func (h *heldRead) awaitStarted(t *testing.T, what string, answered <-chan *httptest.ResponseRecorder) {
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

// requireEndedWith waits for the first held read to end and fails t unless its context ended with
// want.
func (h *heldRead) requireEndedWith(t *testing.T, what string, want error) {
	t.Helper()
	if got := testwait.Receive(t, what+" to end with its context", h.ended); !errors.Is(got, want) {
		t.Fatalf("%s ended with %v, want %v", what, got, want)
	}
}

// heldClaims is a role send's claim store (listenerDeps.claimStore) over claims: the reads from
// the from-th on, counted from 1, are held (heldRead) and then made with the ended context, so
// the answer is the store's own.
type heldClaims struct {
	claims roles.ClaimStore
	from   int32
	reads  atomic.Int32
	held   *heldRead
}

func (c *heldClaims) RoleClaim(ctx context.Context, role string) (store.RoleClaim, error) {
	if c.reads.Add(1) >= c.from {
		c.held.hold(ctx)
	}
	return c.claims.RoleClaim(ctx, role)
}

// heldStoredReader is a role send's reader of a stored forward (listenerDeps.storedCopyReader)
// over reader: each read is held (heldRead) and then made with the ended context.
type heldStoredReader struct {
	reader storedReader
	held   *heldRead
}

func (r heldStoredReader) NextStoredMessage(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error) {
	r.held.hold(ctx)
	return r.reader.NextStoredMessage(ctx, subject, seq)
}

// heldLeaderRead is a role send's reader of its leader-read confirmations
// (listenerDeps.confirmReader) over the session registry: its leader read of session
// (StoredByWriter) is held (heldRead) and then made with the ended context, and every other read
// is the registry's own.
type heldLeaderRead struct {
	edgeSessionReader
	session string
	held    *heldRead
}

func (r heldLeaderRead) StoredByWriter(ctx context.Context, sessionID string) (session.SessionEntry, bool, error) {
	if sessionID == r.session {
		r.held.hold(ctx)
	}
	return r.edgeSessionReader.StoredByWriter(ctx, sessionID)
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

// forwardCall is one role forward the rig's routes made: the timeout the route handed it.
type forwardCall struct {
	timeout time.Duration
}

// forwardGate stands in for the stream's answer to every role forward the rig's routes make: each
// forward reports itself on calls and is answered by answer, called on the send's goroutine, so an
// answer that blocks holds the forward there.
type forwardGate struct {
	calls chan forwardCall
	made  atomic.Int32
}

// gateForwards has every role forward of the rig's routes go through a forwardGate answered by
// answer, on the delivery config onFakeClock set, which the row's end puts back.
func (rig *senderLimitRig) gateForwards(answer func(forwardCall) (bus.StoredAck, error)) *forwardGate {
	gate := &forwardGate{calls: make(chan forwardCall, 1024)}
	delivery := *rig.deps.delivery
	delivery.forwardRole = func(_ string, _ contracts.Envelope, _ string, timeout time.Duration) (func() (bus.StoredAck, error), error) {
		gate.made.Add(1)
		call := forwardCall{timeout: timeout}
		select {
		case gate.calls <- call:
		default:
		}
		return func() (bus.StoredAck, error) { return answer(call) }, nil
	}
	rig.deps.delivery = &delivery
	return gate
}

// next waits for the next forward the route made.
func (g *forwardGate) next(t *testing.T, what string) forwardCall {
	t.Helper()
	return testwait.Receive(t, what, g.calls)
}

// heldForwards is a forwardGate whose every forward waits for the row's answer (answer), or for
// release, which answers it unstored.
type heldForwards struct {
	*forwardGate
	answers chan forwardAnswer
	ended   chan struct{}
	once    sync.Once
}

// forwardAnswer is the stream's answer a row gives a held forward.
type forwardAnswer struct {
	ack bus.StoredAck
	err error
}

// holdForwards has every role forward of the rig's routes wait for the row's answer. The row
// hands release to startPublish, whose end lets a forward still held go.
func (rig *senderLimitRig) holdForwards() *heldForwards {
	held := &heldForwards{answers: make(chan forwardAnswer, 1), ended: make(chan struct{})}
	held.forwardGate = rig.gateForwards(func(forwardCall) (bus.StoredAck, error) {
		select {
		case answer := <-held.answers:
			return answer.ack, answer.err
		case <-held.ended:
			return bus.StoredAck{}, bus.ErrForwardNotStored
		}
	})
	return held
}

// answer answers the forward that waits with ack and err.
func (h *heldForwards) answer(ack bus.StoredAck, err error) { h.answers <- forwardAnswer{ack, err} }

// release answers every forward held now or later unstored.
func (h *heldForwards) release() { h.once.Do(func() { close(h.ended) }) }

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
// answered by what its withdrawal finds. One fake is the listener's clock (the window) and its
// delivery handler's now (the fence): the route resolves A, its forward waits inside the
// listener's forward (holdForward) before its acknowledgement returns, B takes the role, and the
// fake moves 56 minutes, past the fence (roles.ForwardStoredTooLate) and so past the send's 4 s
// window, which ends the send's context. Released, the forward runs on a deadline of its own and
// its acknowledgement returns; the withdrawal reads the claim and publishes its mark detached
// from that ended context (withdrawLateForward), so the send is answered 504 naming A and
// roles.ErrForwardStoredTooLate and the mark is on the kept lane, as the real-clock rows of
// TestAPublishForwardStoredPastItsFenceIsAnsweredByWhatItsWithdrawalFinds specify. A withdrawal
// that read the send's context instead would answer the 503 maybe_stored here.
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
	putOnFakeClock(rig.deps, fake)
	var withdrawals atomic.Int32
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{beforeWithdraw: func(string, uint64) { withdrawals.Add(1) }})

	held, release := rig.holdForward(message)
	request := httptest.NewRequest(http.MethodPost, "/v1/messages/publish", strings.NewReader(string(body)))
	request.Header.Set("Content-Type", "application/json")
	answered := startServing(rig.mux, request)
	testwait.Receive(t, "the publish's forward to "+a+" waiting inside the listener's forward", held)
	rig.claim(rig.mux, b, role)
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
		if item := frame.envelope(); item.EventID == failure.EventID && isWithdrawnFrame(item, stored.MsgID, role) {
			marks++
		}
	}
	if marks != 1 {
		t.Fatalf("the kept lane holds %d withdrawal marks of %s, want 1", marks, failure.EventID)
	}
}

// edgeWindowSend is a role send through an edge rig's whole stack, as token, on the listener's
// fake clock: its request carries a caller deadline 0.5 s past the arrival on that clock, a wall
// moment an hour away, so the window ends there on the fake (publishWindowEnd) and no timer of the
// request's own context fires during the row. The deadline comes before either inner bound of the
// reads the window ends, roleHolderReadTimeout among them, which are on the same fake. It returns
// the fake's start, the arrival, and the channel the answer is sent on.
func edgeWindowSend(t *testing.T, rig *edgeRig, fake *clocktest.Fake, token, body string) (time.Time, <-chan *httptest.ResponseRecorder) {
	t.Helper()
	arrival := fake.Now()
	ctx, cancel := context.WithDeadline(context.Background(), arrival.Add(500*time.Millisecond))
	t.Cleanup(cancel)
	request := brokerTokenRequest(t, rig.caller, http.MethodPost, "/v1/messages/publish", token, body).WithContext(ctx)
	return arrival, startServing(rig.handler, request)
}

// A sender's repeat after it took the role, an echo, answered from the forward the route stored
// for the role's earlier holder (roleSend.deliveredHeld), reads that holder's record from the
// stream's leader under the send's window when the stored copy cannot be read, as
// TestAnEdgeEchoJudgesAnUnreadStoredForwardByTheEarlierHolderItWentTo builds it, here through the
// route on the listener's fake clock. The earlier holder is one the edge's scope shows, in the
// cache under PRIV, so the confirmation reaches its leader read (edgeScope.showsConfirmed), which
// the row holds at its call (listenerDeps.confirmReader). Once the read has started, the fake
// moves to the window's end at the caller's deadline: the read's context ends with the window's
// cause, which roleHolderReadTimeout's own end, context.DeadlineExceeded, cannot give, and the
// send answers the 503 with Retry-After of a stored copy not read, naming no holder, with the read
// never released.
func TestAnEdgeEchosEarlierHolderReadEndsWithTheSendsWindow(t *testing.T) {
	t.Parallel()
	rig := newEdgeRigServing(t, []string{"PRIV"})
	const sender, earlier, role = "ses_window_echo_sender", "ses_window_echo_earlier", "legion-priv-priv-21-tester"
	token := rig.personToken(sender, "PRIV")
	requireStatus(t, rig.subscribe(t, token, sender), http.StatusOK, "the sender's registration")
	if _, err := rig.deps.registry.SetRole(sender, "test-machine", role, false); err != nil {
		t.Fatalf("claim %s for %s: %v", role, sender, err)
	}
	rig.placeElsewhere(t, earlier, "PRIV")
	topic, key := contracts.RoleTopicPrefix+"PRIV."+role, uuid.NewString()
	// The route's record names a forward of this very request stored for the earlier holder at
	// sequence 0, which no stored copy is read at (storedCopy).
	rig.deps.confirmed.RecordForward(forwardRequest(contracts.Envelope{Source: "agent", SourceSession: sender, Topic: topic, DedupeKey: bus.PublishDedupePrefix + key}), earlier, 0)
	fake := clocktest.New(time.Now().Add(time.Hour))
	read := newHeldRead()
	rig.deps.clock = fake
	rig.deps.confirmReader = heldLeaderRead{edgeSessionReader: rig.deps.sessions, session: earlier, held: read}

	arrival, answered := edgeWindowSend(t, rig, fake, token,
		fmt.Sprintf(`{"topic":%q,"source":"agent","source_session":%q,"message":"the echo","idempotency_key":%q}`, topic, sender, key))
	read.awaitStarted(t, "the earlier holder's leader read", answered)
	fake.AwaitArmedAt(t, "the end of the send's window at its caller's deadline", arrival.Add(500*time.Millisecond))
	fake.Set(arrival.Add(500 * time.Millisecond))
	read.requireEndedWith(t, "the earlier holder's leader read", errPublishDeliveryWindowEnded)
	recorder := testwait.Receive(t, "the echo's answer", answered)
	body := strings.TrimSpace(recorder.Body.String())
	var answer listenerwire.APIError
	_ = json.Unmarshal(recorder.Body.Bytes(), &answer)
	if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" || !strings.HasPrefix(answer.Error, storedCopyUnreadablePrefix) {
		t.Fatalf("the echo: status %d, Retry-After %q, %s; want the 503 with Retry-After: 1 of a stored copy not read", recorder.Code, recorder.Header().Get("Retry-After"), body)
	}
	requireNamesNone(t, "the echo whose earlier holder's read the window ended", body, earlier)
}

// A role send's confirmation of its holder (roleSend.shownHolder), the holder's record read from
// the stream's leader under the send's window, ends with that window. The holder is one the edge's
// scope shows, so the confirmation reaches its leader read (edgeScope.holderConfirmed), which the
// row holds at its call (listenerDeps.confirmReader). Once the read has started, the fake moves to
// the window's end at the caller's deadline: the read's context ends with the window's cause, not
// roleHolderReadTimeout's own end, and the send answers what a window that ended gives, the 504
// delivery_failed (timedOut: no forward has time left), naming no holder, with the read never
// released.
func TestAnEdgeRoleSendsHolderReadEndsWithTheSendsWindow(t *testing.T) {
	t.Parallel()
	rig := newEdgeRigServing(t, []string{"PRIV"})
	const reader, holder, role = "ses_window_holder_reader", "ses_window_holder_priv", "legion-priv-priv-22-tester"
	token := rig.personToken(reader, "PRIV")
	requireStatus(t, rig.subscribe(t, token, reader), http.StatusOK, "the reader's registration")
	rig.placeElsewhere(t, holder, "PRIV")
	if _, err := rig.deps.registry.SetRole(holder, "shared-listener", role, false); err != nil {
		t.Fatalf("claim %s for %s: %v", role, holder, err)
	}
	fake := clocktest.New(time.Now().Add(time.Hour))
	read := newHeldRead()
	rig.deps.clock = fake
	rig.deps.confirmReader = heldLeaderRead{edgeSessionReader: rig.deps.sessions, session: holder, held: read}

	arrival, answered := edgeWindowSend(t, rig, fake, token,
		fmt.Sprintf(`{"topic":%q,"source":"agent","source_session":%q,"message":"to the role"}`, contracts.RoleTopicPrefix+"PRIV."+role, reader))
	read.awaitStarted(t, "the holder's leader read", answered)
	fake.AwaitArmedAt(t, "the end of the send's window at its caller's deadline", arrival.Add(500*time.Millisecond))
	fake.Set(arrival.Add(500 * time.Millisecond))
	read.requireEndedWith(t, "the holder's leader read", errPublishDeliveryWindowEnded)
	recorder := testwait.Receive(t, "the role send's answer", answered)
	body := strings.TrimSpace(recorder.Body.String())
	var failure listenerwire.RoleSendFailure
	if err := json.Unmarshal(recorder.Body.Bytes(), &failure); err != nil || recorder.Code != http.StatusGatewayTimeout || failure.Reason != string(sendDeliveryFailed) {
		t.Fatalf("the role send answered %d %s, want the 504 delivery_failed of a window that ended", recorder.Code, body)
	}
	requireNamesNone(t, "the role send whose holder's read the window ended", body, holder)
}
