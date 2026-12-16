package bus

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// downSentQuietWhy is why a row of this file holds a request's answer quiet for heldMargin before
// it lets the request's own answer through: nothing in the bus records that a watch has chosen not
// to end a request, so the absence is all there is to read. A watch that followed the connection's
// life, its reconnect count or a count of its reports would end the request within microseconds of
// the report or the life's end the row has already waited for, and nothing the row does next would
// show that it did not.
const downSentQuietWhy = "no state of the bus, synctest.Wait or later action shows a watch that chose not to end the request; one that followed the life, the reconnect count or the reports ends it within microseconds of the event the row already waited for"

// downSentRefused is a request without admission (RequestOnConnectionWithoutWait) made while its
// connection is down, whose request records nats.go's answer (native) and then holds it until the
// row opens its gate (open): calls counts the request's starts, recorded is closed once native is
// written, and returned takes the read's answer.
type downSentRefused struct {
	calls    atomic.Int64
	recorded chan struct{}
	native   error
	open     func()
	returned chan error
}

// downSentStartRefused makes that read under ctx on r's client, through the client's JetStream
// context (a consumer info read of durable, on the subject r's relay counts), and returns once the
// read has read its connection down (downReadTaken) and its request has recorded nats.go's answer.
// The test's end opens the gate and waits for the read to return.
func downSentStartRefused(t *testing.T, ctx context.Context, r *downSentRig, durable string) *downSentRefused {
	t.Helper()
	read := &downSentRefused{recorded: make(chan struct{}), returned: make(chan error, 1)}
	gate := make(chan struct{})
	read.open = sync.OnceFunc(func() { close(gate) })
	reads := make(chan bool, 1)
	seam := func(down bool) {
		select {
		case reads <- down:
		default:
		}
	}
	r.client.downReadTaken.Store(&seam)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, err := RequestOnConnectionWithoutWait(ctx, r.client, func(call context.Context) (*nats.ConsumerInfo, error) {
			read.calls.Add(1)
			info, err := r.client.JS().ConsumerInfo(Stream, durable, nats.Context(call))
			read.native = err
			close(read.recorded)
			select {
			case <-gate:
			case <-ctx.Done():
			}
			return info, err
		})
		read.returned <- err
	}()
	t.Cleanup(func() {
		read.open()
		testwait.Receive(t, "the no-admission read's goroutine to finish", done)
	})
	if down := testwait.Receive(t, "the no-admission read's read of whether its connection is down", reads); !down {
		t.Fatal("control: the no-admission read read its connection up after the cut")
	}
	testwait.Receive(t, "the no-admission read's request to record nats.go's answer", read.recorded)
	return read
}

// downSentRequireRefusal opens read's gate and requires nats.go's refusal, unchanged, as the read's
// answer: once, nothing sent, no wait for the connection (reconnectWaits still waited), ctx live.
// what says what came between the read and its answer.
func downSentRequireRefusal(t *testing.T, ctx context.Context, r *downSentRig, read *downSentRefused, waited uint64, what string) {
	t.Helper()
	read.open()
	err := testwait.Receive(t, "the no-admission read's answer once its gate opened", read.returned)
	if err != read.native || !errors.Is(err, ErrReconnecting) || errors.Is(err, ErrRequestLostWithConnection) {
		t.Fatalf("the no-admission read made while its connection was down answered %v %s, nats.go's answer %v; want nats.go's refusal of a send while it reconnects, unchanged", err, what, read.native)
	}
	if ctx.Err() != nil {
		t.Fatalf("control: the read's caller ended (%v) before its answer", ctx.Err())
	}
	if got := read.calls.Load(); got != 1 {
		t.Fatalf("the no-admission read made its request %d times, want once", got)
	}
	if got := r.relay.Sent(); got != 0 {
		t.Fatalf("the no-admission read made while its connection was down sent %d requests, want none", got)
	}
	if got := r.client.reconnectWaits.Load(); got != waited {
		t.Fatalf("the no-admission read waited for the connection: reconnect wait count %d, was %d", got, waited)
	}
}

// downSentKeepsItsRefusal is the body of the rows whose no-admission read, made while its
// connection is down, keeps nats.go's refusal through failed accepted-socket handshakes, failed of
// them, one after another (downSentRig.failHandshake), with its refusal held at its gate meanwhile.
func downSentKeepsItsRefusal(t *testing.T, durable string, failed int) {
	t.Helper()
	r := newDownSentRig(t, consumerAPI("INFO", durable))
	r.relay.Arm(0)
	r.dropFirst(t)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	t.Cleanup(cancel)
	waited := r.client.reconnectWaits.Load()
	read := downSentStartRefused(t, ctx, r, durable)
	for n := 1; n <= failed; n++ {
		r.failHandshake(t, n)
		downSentNothingYet(t, read.returned, fmt.Sprintf("the no-admission read answered after failed handshake %d, while its request held nats.go's refusal; want no answer before the gate: a failed attempt closes no socket", n))
	}
	testwait.Quiet(t, fmt.Sprintf("the answer of the no-admission read whose request holds nats.go's refusal, after %d failed handshakes", failed), read.returned, heldMargin, downSentQuietWhy)
	downSentNothingYet(t, r.connected, "control: nats.go reported the connection CONNECTED during the failed handshakes")
	downSentRequireRefusal(t, ctx, r, read, waited, fmt.Sprintf("after %d failed handshakes", failed))
}

// A request without admission made while its connection is down answers nats.go's refusal of its
// send, unchanged, once, with nothing sent, however many reconnect attempts fail meanwhile, when no
// handshake succeeds (C6, strict: §R2.3). nats.go closes no socket for an attempt whose handshake
// fails (v1.55.0 doReconnect, the continue after a failed processConnectInit), so the loss epoch the
// request follows from after its down read never moves, and nothing ends the request.
//
// The connection is cut (downSentRig.dropFirst). The read reads it down and its request records
// nats.go's refusal, then holds it at a gate of the row's. Meanwhile the row drives one, then a
// second, reconnect attempt whose socket the proxy accepts and whose handshake it then drops
// (downSentRig.failHandshake), each reported RECONNECTING by nats.go, each counted as a reconnect by
// nats.go's Stats (it counts a dial that connected, before the handshake). The read gives no answer
// during them, nor in heldMargin after the second (downSentQuietWhy); nats.go reports no CONNECTED;
// and once the gate opens the answer is the refusal, the one request call, nothing sent, and no wait
// for the connection (reconnectWaits).
//
// It passes on main, which follows nothing after a down read: it is a preservation row. Mutation M3,
// whose down-start watch follows the drain's current life, read after the down read, ends the request
// at the first failed handshake's report, and mutation M4, which arms on the reconnect count moving,
// ends it at the first failed handshake's dial: each answers the loss before the gate opens.
func TestARequestWithoutAdmissionMadeWhileDownKeepsItsNativeRefusalThroughFailedHandshakes(t *testing.T) {
	t.Parallel()
	downSentKeepsItsRefusal(t, "downsent-n3", 2)
}

// The same as TestARequestWithoutAdmissionMadeWhileDownKeepsItsNativeRefusalThroughFailedHandshakes,
// with eleven failed accepted-socket handshakes in place of two (R13-2): more reports than a status
// listener's ten slots hold, so a watch that read a full listener as a report it may have dropped,
// and marked the connection up for it (§5.1's overflow rule), would end the request with no
// handshake ever succeeding. The loss epoch reads no listener, and no failed handshake moves it, so
// the answer is still nats.go's refusal, once, nothing sent, no CONNECTED reported.
//
// It passes on main (preservation). Mutation RM2, whose down-start watch also ends once a status
// listener of its own has counted ten RECONNECTING reports, ends the request at the tenth failed
// handshake and fails it; RM2 passes the two-handshake row.
func TestARequestWithoutAdmissionKeepsItsNativeRefusalThroughElevenFailedHandshakes(t *testing.T) {
	t.Parallel()
	downSentKeepsItsRefusal(t, "downsent-r13-2", 11)
}

// A request without admission that reads its connection down while the drain of the connection's
// lives still holds the drop's report keeps nats.go's refusal (C6). This is the a3b56947 failure
// (the design's §T, row 5) made certain: a watch that read the drain's current life without a lock
// took the life from before the drop, which the drain had not ended yet, and the drain's end of it a
// moment later ended a request nats.go had refused, as the loss. The loss epoch is moved by nats.go's
// close of the dropped socket, in the hold of its RECONNECTING report, and the down read waits for
// that hold, so the epoch loaded after the read is a later one, whatever the drain does.
//
// The drain is held at the drop's report (BeforeReportEndsLife) before the cut. With the life from
// before the drop still current, the read reads the connection down and its request records nats.go's
// refusal and holds it at a gate of the row's. Then the row releases the drain and waits for it to
// end that life. The read gives no answer in heldMargin after (downSentQuietWhy), and once the gate
// opens the answer is the refusal, unchanged, once, nothing sent, no wait for the connection.
//
// It passes on main, which follows nothing after a down read (preservation). Mutation M2, whose
// down-start watch follows followedLife (the lock-free read of the drain's current life), and
// mutation M3, which follows the life read after the down read, each take the life from before the
// drop and end the request at the drain's release: the loss, before the gate opens.
func TestARequestWithoutAdmissionReadDownWhileTheDrainLagsKeepsItsNativeRefusal(t *testing.T) {
	t.Parallel()
	const durable = "downsent-n4"
	r := newDownSentRig(t, consumerAPI("INFO", durable))
	r.relay.Arm(0)
	life := followedLife(r.conn)
	entered, release := downSentHoldDrain(t, r.conn)
	r.drop(t, "the drop")
	testwait.Receive(t, "the drain to hold the drop's report", entered)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	t.Cleanup(cancel)
	waited := r.client.reconnectWaits.Load()
	read := downSentStartRefused(t, ctx, r, durable)
	if !lifeCurrent(life) {
		t.Fatal("control: the drain ended the life from before the drop before the row released it: the read did not run while the drain lagged")
	}
	release()
	testwait.Receive(t, "the drain to end the life from before the drop once released", life)
	testwait.Quiet(t, "the answer of the no-admission read whose request holds nats.go's refusal, after the drain ended the life from before the drop", read.returned, heldMargin, downSentQuietWhy)
	downSentRequireRefusal(t, ctx, r, read, waited, "after the drain ended the life from before the drop")
}

// The twin of TestARequestWithoutAdmissionReadDownWhileTheDrainLagsKeepsItsNativeRefusal for a
// generic legacy JetStream read (N4b), which is TestALegacyJetStreamReadNamesItsContextEndDuringAHeldHandshake
// (C5) with the drain of the connection's lives lagging: a read whose context ends while nats.go
// holds its lock through a reconnect's handshake answers `bus: NATS is reconnecting`, ErrReconnecting
// with its context's deadline, within heldBound and heldMargin, and never the loss, also when the
// drain has not yet ended the life from before the drop as the read begins. A read that begins
// after the drop takes the loss epoch the drop's close of the socket has already moved, so it
// follows a later epoch, which no held or failed handshake moves.
//
// The drain is held at the drop's report (BeforeReportEndsLife). The row drops the connection and
// has nats.go make one reconnect attempt, whose handshake the hold keeps, nats.go's lock held
// through it. Then two reads start at once, through a named legacy context and through the client's
// own refusal-reading one, each under a context bounded at heldBound (atBound). Once both reads have
// taken what they follow before their calls (the seam of the watch beside each call runs after
// that), the row releases the drain, which ends the life from before the drop while the reads wait.
// Each read must answer C5's text within heldBound and heldMargin, within the held attempt, the lock
// still held (answerByName).
//
// It passes on main: main's watch beside the call waits for nats.go's lock and reads nothing until
// the read's context has ended (preservation). Its control is the generic half of the design's
// mutation M2 (a lock-free read of the drain's life in place of the capture), M2b: the read's early
// signal is followedLife's life in place of the loss epoch. The drain's release ends that life, and
// each read answers the loss before its bound. M2 itself, whose down-start watch follows that life,
// changes nothing this read reaches.
func TestALegacyJetStreamReadNamesItsContextEndDuringAHeldHandshakeWhileTheDrainLags(t *testing.T) {
	// Not parallel: the answers must fit within heldBound and heldMargin while nats.go's lock is held.
	client, hold := heldHandshakeClient(t, WithReconnectWait(time.Hour), WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour))
	conn := client.Connection()
	testnats.OwnConnectTimeout(t, conn)
	js, err := JetStreamOn(conn)
	if err != nil {
		t.Fatal(err)
	}
	life := CurrentLife(conn)
	reconnecting := conn.StatusChanged(nats.RECONNECTING)
	t.Cleanup(func() {
		hold.Release()
		hold.Restore()
		conn.RemoveStatusListener(reconnecting)
	})
	entered, release := downSentHoldDrain(t, conn)
	before := hold.Attempts()
	hold.Hold()
	testwait.Receive(t, "nats.go's RECONNECTING report of the drop", reconnecting)
	testwait.Receive(t, "the drain to hold the drop's report", entered)
	if err := conn.ForceReconnect(); err != nil {
		t.Fatalf("make the held reconnect attempt: %v", err)
	}
	hold.AwaitAttempt(t, conn, before)
	if !lifeCurrent(life) {
		t.Fatal("control: the drain ended the life from before the drop before the reads began")
	}
	var began atomic.Int32
	begins := func() {
		if began.Add(1) == 2 {
			release()
		}
	}
	client.besideWatchBegins.Store(&begins)
	named := "bus: " + ErrReconnecting.Error()
	answerByName(t, hold, conn, []heldRow{
		atBound("named request", named, func(ctx context.Context) error {
			_, err := js.StreamInfo(Stream, nats.Context(ctx))
			return err
		}),
		atBound("refusal-reading request", named, func(ctx context.Context) error {
			_, err := client.JS().StreamInfo(Stream, nats.Context(ctx))
			return err
		}),
	})
	client.besideWatchBegins.Store(nil)
	if got := began.Load(); got != 2 {
		t.Fatalf("control: %d watches began beside the reads, want 2: the drain was not released while both reads waited", got)
	}
	testwait.Receive(t, "the drain to end the life from before the drop, released while the reads waited", life)
	releaseUntilConnected(t, hold, conn)
}

// downSentDropOnce is the pre-send hook (withBeforeRequestSend) of a row whose request without
// admission must find its connection dropped after RequestOnConnection's admission: the first time
// it runs once armed, it cuts rig's connection and waits for nats.go's RECONNECTING report of the
// cut, or for ctx. It runs on the request's goroutine, which has no t.
func downSentDropOnce(ctx context.Context, rig *atomic.Pointer[downSentRig], armed *atomic.Bool) func() {
	return func() {
		r := rig.Load()
		if r == nil || !armed.CompareAndSwap(true, false) {
			return
		}
		r.hold.Cut()
		select {
		case <-r.reconnecting:
		case <-ctx.Done():
		}
	}
}

// downSentHeldRefusal is a RequestOnConnection whose first request records nats.go's answer
// (native) and holds it until gate opens; a later request is sent at once. calls counts the
// requests, recorded is closed once native is written, and answers takes RequestOnConnection's
// answer.
type downSentHeldRefusal struct {
	calls    atomic.Int64
	recorded chan struct{}
	native   error
	open     func()
	answers  chan downSentAnswer
}

// downSentStartHeldRefusal makes that request under ctx on r's client, a core request on r's
// subject, with the pre-send hook armed, so the connection drops after the admission and before the
// request's down read. The test's end cancels stop, opens the gate and waits for the call.
func downSentStartHeldRefusal(t *testing.T, ctx context.Context, stop context.CancelFunc, r *downSentRig, armed *atomic.Bool) *downSentHeldRefusal {
	t.Helper()
	held := &downSentHeldRefusal{recorded: make(chan struct{}), answers: make(chan downSentAnswer, 1)}
	gate := make(chan struct{})
	held.open = sync.OnceFunc(func() { close(gate) })
	done := make(chan struct{})
	armed.Store(true)
	go func() {
		defer close(done)
		msg, err := RequestOnConnection(ctx, r.client, func(call context.Context) (*nats.Msg, error) {
			if held.calls.Add(1) > 1 {
				return r.conn.RequestWithContext(call, r.subject, nil)
			}
			msg, err := r.conn.RequestWithContext(call, r.subject, nil)
			held.native = err
			close(held.recorded)
			select {
			case <-gate:
			case <-ctx.Done():
			}
			return msg, err
		})
		var reply string
		if msg != nil {
			reply = string(msg.Data)
		}
		held.answers <- downSentAnswer{reply: reply, err: err}
	}()
	t.Cleanup(func() {
		stop()
		held.open()
		testwait.Receive(t, "RequestOnConnection's goroutine to finish", done)
	})
	testwait.Receive(t, "the request to record nats.go's answer", held.recorded)
	return held
}

// RequestOnConnection sends again a request nats.go refused while it reconnects, once the
// connection is back, when the connection drops after its admission and before the request's down
// read, however many reconnect attempts fail before the connection is back (C11): the request
// without admission it makes is never ended while no handshake succeeds, so its answer is the
// refusal, which RequestOnConnection's loop reads as nothing sent (sentNothingWhileDown).
//
// The pre-send hook (withBeforeRequestSend), which runs after the admission and before the down
// read, cuts the connection and waits for nats.go's report. The request records nats.go's refusal and
// holds it at a gate of the row's. Meanwhile one, then a second, accepted-socket handshake fails
// (downSentRig.failHandshake): no answer during them, nor in heldMargin after (downSentQuietWhy),
// and no CONNECTED report. Then the gate opens, RequestOnConnection waits for the connection
// (reconnectWaits rises) with nothing sent, and the row lets the connection come back. Its answer is
// the responder's reply, from two request calls and exactly one send, made after the reconnect.
//
// It passes on main (preservation). The control is a mutation that turns the refusal into the loss:
// the down-start watch following the loss epoch loaded before the pre-send hook, which the hook's
// drop has already moved, in place of one loaded after the down read. Its request is ended at once,
// its answer is the loss, and RequestOnConnection returns it while the refusal is still held.
func TestARequestOnConnectionRetriesARefusalThroughFailedHandshakes(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	t.Cleanup(cancel)
	var rig atomic.Pointer[downSentRig]
	var armed atomic.Bool
	r := newDownSentRig(t, "bus.downsent.n5", withBeforeRequestSend(downSentDropOnce(ctx, &rig, &armed)))
	rig.Store(r)
	r.relay.Arm(0)
	waited := r.client.reconnectWaits.Load()
	held := downSentStartHeldRefusal(t, ctx, cancel, r, &armed)
	for n := 1; n <= 2; n++ {
		r.failHandshake(t, n)
		downSentNothingYet(t, held.answers, fmt.Sprintf("RequestOnConnection answered after failed handshake %d, while its request held nats.go's refusal; want no answer before the gate", n))
	}
	testwait.Quiet(t, "RequestOnConnection's answer, while its request holds nats.go's refusal, after 2 failed handshakes", held.answers, heldMargin, downSentQuietWhy)
	downSentNothingYet(t, r.connected, "control: nats.go reported the connection CONNECTED during the failed handshakes")
	if !errors.Is(held.native, nats.ErrReconnectBufExceeded) && !errors.Is(held.native, nats.ErrConnectionReconnecting) {
		t.Fatalf("control: nats.go answered the request made after the drop %v, not its refusal of a send while it reconnects", held.native)
	}
	held.open()
	testwait.Until(t, "RequestOnConnection to wait for the connection after nats.go's refusal", func() (uint64, bool) {
		downSentNothingYet(t, held.answers, "RequestOnConnection answered nats.go's refusal while its connection was still down; want it to wait for the connection and send again")
		waits := r.client.reconnectWaits.Load()
		return waits, waits > waited
	})
	if sent := r.relay.Sent(); sent != 0 {
		t.Fatalf("the relay counted %d sends while the connection was down, want none", sent)
	}
	r.reconnect(t)
	got := testwait.Receive(t, "RequestOnConnection's answer once the connection was back", held.answers)
	if got.err != nil || got.reply != downSentReply {
		t.Fatalf("RequestOnConnection answered %q, %v once the connection was back; want %q, nil: the refusal sent again", got.reply, got.err, downSentReply)
	}
	if calls := held.calls.Load(); calls != 2 {
		t.Fatalf("RequestOnConnection made its request %d times, want 2: the refused one and the one sent again", calls)
	}
	if sent := r.relay.Sent(); sent != 1 {
		t.Fatalf("the relay counted %d sends, want exactly one, after the reconnect", sent)
	}
}

// A request without admission that nats.go refused while its connection was down, whose refusal has
// not reached the wrapper when a handshake succeeds and that connection then drops, answers the loss
// with its send outcome unknown, and RequestOnConnection returns that loss without sending it again
// (C6b, §R.4 as §R2.3 restates it): the refusal and a request nats.go sent once the connection was
// back are told apart only by the request's own answer, and waiting for it after the loss would wait
// for nats.go's lock (the request's context cleanup). An answer the wrapper already holds wins.
//
//   - "the refusal held across the reconnect and the drop": through RequestOnConnection, the pre-send
//     hook drops the connection after the admission; the request records nats.go's refusal and holds
//     it at a gate of the row's. The row lets the connection come back (nats.go's CONNECTED report,
//     on a listener of the row's own) and drops it again. The answer is ErrRequestLostWithConnection,
//     RequestUnsent false, while the caller's deadline still runs and the connection is still down,
//     from one request call: RequestOnConnection did not send it again. It fails on main, whose
//     down-read request follows nothing: it answers only at its own deadline (ownWait).
//   - "the refusal handed back before the reconnect": a request without admission made while the
//     connection is down hands nats.go's refusal back before the reconnect, while the wrapper is held
//     before its wait for the answer (answerWaitBegins). The row lets the connection come back, drops
//     it again, waits for nats.go to let its lock go after the drop (which closed the socket the loss
//     epoch follows), and lets the wrapper go. The answer is the refusal, unchanged, once, nothing
//     sent. It passes on main and with the loss epoch alike.
func TestARequestWithoutAdmissionRefusedBeforeAReconnectAndADropAnswersTheLoss(t *testing.T) {
	t.Parallel()
	t.Run("the refusal held across the reconnect and the drop", func(t *testing.T) {
		t.Parallel()
		own, cancel := context.WithTimeout(context.Background(), ownWait(t))
		t.Cleanup(cancel)
		var rig atomic.Pointer[downSentRig]
		var armed atomic.Bool
		r := newDownSentRig(t, "bus.downsent.r13-8", withBeforeRequestSend(downSentDropOnce(own, &rig, &armed)))
		rig.Store(r)
		r.relay.Arm(0)
		held := downSentStartHeldRefusal(t, own, cancel, r, &armed)
		r.reconnect(t)
		downSentNothingYet(t, held.answers, "RequestOnConnection answered after the reconnect, before the drop, while its request held nats.go's refusal")
		r.drop(t, "the drop after the reconnect")
		got := testwait.Receive(t, "RequestOnConnection's answer after the drop", held.answers)
		if !errors.Is(got.err, ErrRequestLostWithConnection) || RequestUnsent(got.err) || own.Err() != nil {
			t.Fatalf("RequestOnConnection, whose request nats.go refused before a reconnect and whose connection then dropped, answered %q, %v, its own deadline ended: %t; want ErrRequestLostWithConnection, send outcome unknown (RequestUnsent false), at the drop, while its deadline still runs",
				got.reply, got.err, own.Err() != nil)
		}
		if calls := held.calls.Load(); calls != 1 {
			t.Fatalf("RequestOnConnection made its request %d times, want once: the loss is not a refusal it sends again", calls)
		}
		if sent := r.relay.Sent(); sent != 0 {
			t.Fatalf("the relay counted %d sends, want none", sent)
		}
		if !errors.Is(held.native, nats.ErrReconnectBufExceeded) && !errors.Is(held.native, nats.ErrConnectionReconnecting) {
			t.Fatalf("control: nats.go answered the request made after the drop %v, not its refusal of a send while it reconnects", held.native)
		}
		downSentRequireDown(t, r)
	})
	t.Run("the refusal handed back before the reconnect", func(t *testing.T) {
		t.Parallel()
		const durable = "downsent-r13-8"
		r := newDownSentRig(t, consumerAPI("INFO", durable))
		r.relay.Arm(0)
		r.dropFirst(t)
		ctx, cancel := context.WithCancel(testwait.Context(t))
		t.Cleanup(cancel)
		waiting, letGo := make(chan struct{}), make(chan struct{})
		var holdOnce sync.Once
		seam := func(context.Context) {
			holdOnce.Do(func() {
				close(waiting)
				<-letGo
			})
		}
		r.client.answerWaitBegins.Store(&seam)
		release := sync.OnceFunc(func() { close(letGo) })
		var calls atomic.Int64
		var native error
		handedBack := make(chan struct{})
		returned := make(chan error, 1)
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, err := RequestOnConnectionWithoutWait(ctx, r.client, func(call context.Context) (*nats.ConsumerInfo, error) {
				calls.Add(1)
				defer close(handedBack)
				info, err := r.client.JS().ConsumerInfo(Stream, durable, nats.Context(call))
				native = err
				return info, err
			})
			returned <- err
		}()
		t.Cleanup(func() {
			release()
			cancel()
			testwait.Receive(t, "the no-admission read's goroutine to finish", done)
		})
		testwait.Receive(t, "the no-admission read's wrapper to reach its wait for the answer", waiting)
		testwait.Receive(t, "the no-admission read's request to hand back nats.go's answer", handedBack)
		r.reconnect(t)
		r.drop(t, "the drop after the reconnect")
		downSentRequireDown(t, r)
		release()
		err := testwait.Receive(t, "the no-admission read's answer once its wrapper went on", returned)
		if err != native || !errors.Is(err, ErrReconnecting) || errors.Is(err, ErrRequestLostWithConnection) {
			t.Fatalf("the no-admission read whose request handed back nats.go's refusal before a reconnect and a drop answered %v, nats.go's answer %v; want the refusal, unchanged: an answer the wrapper holds wins over a later loss", err, native)
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("the no-admission read made its request %d times, want once", got)
		}
		if sent := r.relay.Sent(); sent != 0 {
			t.Fatalf("the relay counted %d sends, want none", sent)
		}
	})
}
