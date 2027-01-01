package bus

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const heldRoleEndpoint = roleSendEndpoint + "held"

// reachedContext runs reached at the first read of Done. A request that found its connection
// confirmed reads Done first as its send begins, so reached runs between the two.
type reachedContext struct {
	context.Context
	once    sync.Once
	reached func()
}

func (c *reachedContext) Done() <-chan struct{} {
	c.once.Do(c.reached)
	return c.Context.Done()
}

func hearHeldRoles(t *testing.T, uri string) <-chan string {
	t.Helper()
	service := testnats.Connect(t, uri)
	heard := make(chan string, 256)
	if _, err := service.Subscribe(heldRoleEndpoint, func(request *nats.Msg) {
		if !strings.HasPrefix(string(request.Data), "silence") {
			_ = request.Respond([]byte("answer"))
		}
		heard <- string(request.Data)
	}); err != nil {
		t.Fatalf("subscribe the role service: %v", err)
	}
	if err := service.Flush(); err != nil {
		t.Fatalf("flush the role service's subscription: %v", err)
	}
	return heard
}

func connectHeldRoles(t *testing.T, hold *testnats.HandshakeHold, options ...DialOption) *EndpointRequester {
	t.Helper()
	requester, err := ConnectEndpointRequester(t.Name(), []string{hold.URL()}, func(string) (string, bool) { return "", false }, "_INBOX_held", options...)
	if err != nil {
		t.Fatalf("connect the requester: %v", err)
	}
	t.Cleanup(requester.Close)
	t.Cleanup(func() {
		hold.Release()
		hold.Restore()
	})
	return requester
}

func confirmedHeldRoles(t *testing.T, hold *testnats.HandshakeHold, options ...DialOption) *EndpointRequester {
	t.Helper()
	requester := connectHeldRoles(t, hold, options...)
	if err := requester.AwaitReplies(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the replies: %v", err)
	}
	if state, words := requester.ReplyState(); state != RepliesConfirmed {
		t.Fatalf("the replies are %s, %q; want them confirmed", state, words)
	}
	return requester
}

func awaitProbed(t *testing.T, requester *EndpointRequester) connWatch {
	t.Helper()
	return testwait.Until(t, "the requester to have probed its current connection", func() (connWatch, bool) {
		probed := requester.readReplies().probed
		return probed, probed.life == followedLife(probed.conn) && lifeCurrent(probed.life)
	})
}

func requireRoleRequestsEnded(t *testing.T, requester *EndpointRequester) {
	t.Helper()
	untilSubscriptions(t, requester.readReplies().probed.conn, 0, "the requests that had ended to leave no subscription")
	testwait.Eventually(t, "the requests that had ended to leave no goroutine", func() bool {
		return len(goroutinetest.Running("requestOnItsReply")) == 0
	})
}

func requireRoleAnswer(t *testing.T, requester *EndpointRequester, heard <-chan string, body string) {
	t.Helper()
	_, answer, err := requester.Request(testwait.Context(t), heldRoleEndpoint, []byte(body), nil)
	if err != nil || string(answer.Data) != "answer" {
		t.Fatalf("the request %q answered %v, %v; want an answer", body, answer, err)
	}
	if got := testwait.Receive(t, "the role service to hear the request "+body, heard); got != body {
		t.Fatalf("the role service heard %d bytes that begin %.40q before the request %q", len(got), got, body)
	}
}

//nolint:paralleltest // each answer has a wall-clock bound, heldBound and heldMargin.
func TestARoleRequestEndsAtItsDeadlineDuringAHeldHandshake(t *testing.T) {
	uri := testnats.URL(t)
	heard := hearHeldRoles(t, uri)
	hold := testnats.StartHandshakeHold(t, uri)
	requester := confirmedHeldRoles(t, hold)
	conn := requester.readReplies().probed.conn
	requireRoleAnswer(t, requester, heard, "before the hold")

	const past = time.Second
	testnats.AnswersWithin(t, past+heldMargin, "a request past its wait for the connection", func() error {
		bounded, cancel := context.WithTimeout(context.Background(), past)
		defer cancel()
		_, _, err := requester.Request(&reachedContext{Context: bounded, reached: func() {
			before := hold.Attempts()
			hold.Hold()
			_ = conn.ForceReconnect()
			hold.AwaitAttempt(t, conn, before)
		}}, heldRoleEndpoint, []byte("silence"), nil)
		return err
	})
	testnats.RequireLockHeld(t, conn)
	releaseUntilConnected(t, hold, conn)
	requireRoleRequestsEnded(t, requester)
	const fence = "after the held sends"
	if _, _, err := requester.Request(testwait.Context(t), heldRoleEndpoint, []byte(fence), nil); err != nil {
		t.Fatalf("the request after the held sends: %v", err)
	}
	for testwait.Receive(t, "the role service to hear the request after the held sends", heard) != fence {
	}

	hold.HoldReconnect(t, conn)
	calls := make([]func() error, 50)
	for i := range calls {
		calls[i] = func() error {
			ctx, cancel := context.WithTimeout(context.Background(), heldBound)
			defer cancel()
			_, _, err := requester.Request(ctx, heldRoleEndpoint, []byte("during the handshake"), nil)
			return err
		}
	}
	for _, err := range testnats.AnswersWithin(t, heldBound+heldMargin, "a request that begins during the handshake", calls...) {
		requireRoleKind(t, "a request that begins during the handshake", err, ErrReconnecting)
	}
	testnats.RequireLockHeld(t, conn)
	releaseUntilConnected(t, hold, conn)
	requireRoleRequestsEnded(t, requester)
	requireRoleAnswer(t, requester, heard, "once the hold was released")
}

// The caller reads that the request may have gone out, and it does, once.
//
//nolint:paralleltest // the answer has a wall-clock bound, heldBound and heldMargin.
func TestARoleRequestWhoseWriteStallsEndsAtItsDeadlineAsMaybeSent(t *testing.T) {
	uri := testnats.URL(t)
	heard := hearHeldRoles(t, uri)
	hold := testnats.StartHandshakeHold(t, uri)
	requester := confirmedHeldRoles(t, hold)
	conn := requester.readReplies().probed.conn
	stalled := hold.FreezeWrite(t, conn)
	stalled.Thaw()
	if err, _ := stalled.Ended(t); err != nil {
		t.Fatalf("the publishes that shrank the send buffer ended with %v", err)
	}
	requireRoleAnswer(t, requester, heard, "before the freeze")

	hold.Freeze()
	body := bytes.Repeat([]byte("s"), int(conn.MaxPayload()))
	answer := testnats.AnswersWithin(t, heldBound+heldMargin, "a request whose write stalls", func() error {
		ctx, cancel := context.WithTimeout(context.Background(), heldBound)
		defer cancel()
		_, _, err := requester.Request(ctx, heldRoleEndpoint, body, nil)
		return err
	})[0]
	testnats.RequireLockHeld(t, conn)
	requireRoleKind(t, "a request whose write stalls", answer, context.DeadlineExceeded)

	hold.Restore()
	if got := testwait.Receive(t, "the role service to hear the request whose write had stalled", heard); got != string(body) {
		t.Fatalf("the role service heard %d bytes that begin %.40q, want the stalled request's %d", len(got), got, len(body))
	}
	requireRoleRequestsEnded(t, requester)
	requireRoleAnswer(t, requester, heard, "after the thaw")
}

//nolint:paralleltest // the abandoned request has a wall-clock bound, heldBound and heldMargin.
func TestACapturedRoleRequesterJoinsARequestThatIsHeldOnItsStalledConnection(t *testing.T) {
	testnats.RequireSocketQueues(t)
	hold := testnats.StartHandshakeHold(t, testnats.URL(t))
	requester := confirmedHeldRoles(t, hold, WithWriteDeadline(time.Hour))
	conn := requester.readReplies().probed.conn
	socket := recordExitCloseSocket(t, conn)
	thaw := hold.HoldStalledWrite(t, conn)
	defer thaw()
	if t.Failed() {
		return
	}
	testnats.AnswersWithin(t, heldBound+heldMargin, "a request beside the stalled write", func() error {
		ctx, cancel := context.WithTimeout(context.Background(), heldBound)
		defer cancel()
		_, _, err := requester.Request(ctx, heldRoleEndpoint, []byte("silence"), nil)
		return err
	})
	if len(goroutinetest.Running("requestOnItsReply")) == 0 {
		t.Fatal("control: the request that ended left no call on the stalled connection")
	}

	var closeIt, release, joinTransport func()
	testwait.Returns(t, "the capture to return while the connection's lock is held", func() {
		closeIt, release, joinTransport = requester.CaptureClose()
	})
	closing, closed := callExitClose(t, closeIt)
	joining, joined := callExitClose(t, joinTransport)
	awaitExitCloseFrame(t, closing, ".(*EndpointRequester).Close(", closed)
	awaitExitCloseFrame(t, joining, ".(*transportTails).join(", joined)
	if got := socket.closes.Load(); got != 0 {
		t.Fatalf("the capture closed its live socket %d times before the release", got)
	}
	testnats.RequireLockHeld(t, conn)
	testwait.Returns(t, "the release to return while the proxy stays frozen", release)
	if closes, lingers := socket.closes.Load(), socket.lingers.Load(); closes != 1 || lingers != 0 {
		t.Fatalf("the release closed the captured socket %d times and set its linger %d times, want once and never", closes, lingers)
	}
	testwait.Receive(t, "the close to return without a thaw", closed)
	testwait.Receive(t, "the join to return once the held request has", joined)
	if left := goroutinetest.Running("requestOnItsReply"); len(left) != 0 {
		t.Errorf("the transport join returned while %d calls were still on the connection", len(left))
	}
}

func TestACapturedRoleRequesterReleasesItsOwnDialUnderWay(t *testing.T) {
	t.Parallel()
	hold := testnats.StartHandshakeHold(t, testnats.URL(t))
	fake := clocktest.New(time.Now())
	requester := confirmedHeldRoles(t, hold, WithClock(fake))
	due := fake.Now().Add(connectRetryWait)
	requester.readReplies().probed.conn.Close()
	fake.AwaitArmedAt(t, "the requester's wait before its next dial", due)
	hold.Hold()
	before := hold.Attempts()
	fake.Set(due)
	testwait.Eventually(t, "the requester's own dial to reach the hold", func() bool { return hold.Attempts() > before })
	requester.admission.mu.Lock()
	dialling := requester.admission.pending[len(requester.admission.pending)-1].Value()
	requester.admission.mu.Unlock()
	socket := recordDialerSocket(t, dialling)
	dials := hold.Dials()

	closeIt, release, joinTransport := requester.CaptureClose()
	closing, closed := callExitClose(t, closeIt)
	awaitExitCloseFrame(t, closing, ".(*EndpointRequester).Close(", closed)
	release()
	if closes, lingers := socket.closes.Load(), socket.lingers.Load(); closes != 1 || lingers != 0 {
		t.Fatalf("the release closed the dial's socket %d times and set its linger %d times, want once and never", closes, lingers)
	}
	testwait.Receive(t, "the close to return while the proxy holds each handshake", closed)
	testwait.Returns(t, "the transport join", joinTransport)
	if more := hold.Dials() - dials; more != 0 {
		t.Errorf("the requester dialled %d more times after its capture, want none", more)
	}
	if _, _, err := requester.Request(testwait.Context(t), heldRoleEndpoint, []byte("after the close"), nil); !errors.Is(err, ErrRoomsClosed) {
		t.Errorf("a request after the captured close ended with %v, want %v", err, ErrRoomsClosed)
	}
}

// A write of another request can hold nats.go's connection lock for up to roleWriteDeadline.
//
//nolint:paralleltest // the answer has a wall-clock bound, heldMargin.
func TestARoleRequestReturnsItsAnswerWhileAnotherWriteHoldsTheConnection(t *testing.T) {
	uri := testnats.URL(t)
	service := testnats.Connect(t, uri)
	asked := make(chan *nats.Msg, 1)
	if _, err := service.ChanSubscribe(heldRoleEndpoint, asked); err != nil {
		t.Fatalf("subscribe the role service: %v", err)
	}
	if err := service.Flush(); err != nil {
		t.Fatalf("flush the role service's subscription: %v", err)
	}
	hold := testnats.StartHandshakeHold(t, uri)
	requester := confirmedHeldRoles(t, hold)
	conn := requester.readReplies().probed.conn
	answered := make(chan error, 1)
	go func() {
		_, _, err := requester.Request(testwait.Context(t), heldRoleEndpoint, []byte("ask"), nil)
		answered <- err
	}()
	request := testwait.Receive(t, "the role service to hear the request", asked)
	testwait.Eventually(t, "the request's publish to be confirmed", func() bool {
		requester.sends.mu.Lock()
		defer requester.sends.mu.Unlock()
		return requester.sends.begun == 1 && requester.sends.onTheWay == 0
	})
	release := hold.HoldWriteLockUnfrozen(t, conn)
	if err := request.Respond([]byte("answer")); err != nil {
		t.Fatalf("answer the request: %v", err)
	}
	guard := time.NewTimer(heldMargin)
	defer guard.Stop()
	select {
	case err := <-answered:
		if err != nil {
			t.Fatalf("the answered request ended with %v", err)
		}
	case <-guard.C:
		t.Fatalf("the request held its answer back for %s while another write held the connection", heldMargin)
	}
	release()
	requireRoleRequestsEnded(t, requester)
}

func TestAStalledWriteEndsARoleRequestAsLostAtTheWriteDeadline(t *testing.T) {
	t.Parallel()
	const guard = 30 * time.Second
	hold := testnats.StartHandshakeHold(t, testnats.URL(t))
	requester := confirmedHeldRoles(t, hold)
	conn := requester.readReplies().probed.conn
	stalled := hold.FreezeWrite(t, conn)
	stalled.Thaw()
	if err, _ := stalled.Ended(t); err != nil {
		t.Fatalf("the publishes that shrank the send buffer ended with %v", err)
	}
	hold.Freeze()
	ctx, cancel := context.WithTimeout(context.Background(), 2*guard)
	defer cancel()
	began := time.Now()
	_, _, err := requester.Request(ctx, heldRoleEndpoint, bytes.Repeat([]byte("s"), int(conn.MaxPayload())), nil)
	if took := time.Since(began); took > guard {
		t.Errorf("the request ended after %s, want it ended at the write deadline of %s", took, roleWriteDeadline)
	}
	requireRoleKind(t, "a request whose write reached the write deadline", err, ErrRequestLostWithConnection)
}

func requireRoleKind(t *testing.T, what string, err, want error) {
	t.Helper()
	for _, kind := range []error{
		ErrPublishDenied, ErrTooLarge, ErrNobodyListens, ErrReconnecting, ErrRoomsClosed,
		ErrRequestLostWithConnection, context.DeadlineExceeded, context.Canceled,
	} {
		if errors.Is(err, kind) != (kind == want) {
			t.Errorf("%s answered %v: errors.Is of %q is %t; want %q alone", what, err, kind, errors.Is(err, kind), want)
		}
	}
}

func TestEachErrorOfARoleRequestHasOneKind(t *testing.T) {
	t.Parallel()
	running, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	cancelled, cancelNow := context.WithTimeout(context.Background(), time.Hour)
	cancelNow()
	past, cancelPast := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelPast()
	lagging := laggingContext{Context: running, deadline: time.Now().Add(-time.Millisecond)}
	refusal := deniedPublishError(heldRoleEndpoint, errors.New("the server's words"))
	writeTimeout := &net.OpError{Op: "write", Net: "tcp", Err: os.ErrDeadlineExceeded}
	for _, row := range []struct {
		what  string
		ctx   context.Context
		err   error
		doubt *error
		want  error
	}{
		{"a refusal", running, refusal, nil, ErrPublishDenied},
		{"a body past the max payload", running, pastMaxPayload(2, 1), nil, ErrTooLarge},
		{"nobody listens", running, ErrNobodyListens, nil, ErrNobodyListens},
		{"a wait for the connection that ctx ended", past, reconnectWaitEnded(past), nil, ErrReconnecting},
		{"a loss", running, closedUnsent(), nil, ErrRequestLostWithConnection},
		{"a close during the send", running, context.Canceled, nil, ErrRequestLostWithConnection},
		{"a close while the send waits for the connection", running, reconnectWaitEnded(cancelled), nil, ErrRequestLostWithConnection},
		{"a write that timed out", running, writeTimeout, nil, ErrRequestLostWithConnection},
		{"a write that timed out as ctx ended", past, writeTimeout, nil, context.DeadlineExceeded},
		{"a flush after the deadline, before ctx's timer ran", lagging, errWindowElapsed(heldRoleEndpoint), nil, context.DeadlineExceeded},
		{"the deadline", past, past.Err(), nil, context.DeadlineExceeded},
		{"the caller's cancel, with a refusal that may be another's", cancelled, cancelled.Err(), &refusal, context.Canceled},
	} {
		err := roleRequestError(row.ctx, heldRoleEndpoint, row.err, row.doubt)
		requireRoleKind(t, row.what, err, row.want)
		if row.doubt != nil && !strings.Contains(err.Error(), "the server's words") {
			t.Errorf("%s answered %v, without the server's words", row.what, err)
		}
	}
}

func TestServerRefusalReadsTheServersWordsAlone(t *testing.T) {
	t.Parallel()
	const words = "the server's words"
	past, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	denied := deniedPublishError(heldRoleEndpoint, errors.New(words))
	unconfirmed := fmt.Errorf("bus: %w: another error of the connection", ErrPublishUnconfirmed)
	for _, row := range []struct {
		what string
		err  error
		want string
	}{
		{"a refused send", denied, words},
		{"a refused reply subscription", &repliesRefused{errors.New(words)}, words},
		{"the deadline beside a refused send", roleRequestError(past, heldRoleEndpoint, past.Err(), &denied), words},
		{"the deadline beside an unconfirmed publish", roleRequestError(past, heldRoleEndpoint, past.Err(), &unconfirmed), ""},
		{"the deadline alone", roleRequestError(past, heldRoleEndpoint, past.Err(), nil), ""},
		{"a loss", closedUnsent(), ""},
	} {
		got, refused := ServerRefusal(fmt.Errorf("request: %w", row.err))
		if got != row.want || refused != (row.want != "") {
			t.Errorf("%s holds the refusal %q, %t; want %q", row.what, got, refused, row.want)
		}
	}
}

func TestARoleSendIsAloneOnlyOnceEveryEarlierVerdictIsRead(t *testing.T) {
	t.Parallel()
	var sends roleSends
	require := func(what string, alone, want bool) {
		t.Helper()
		if alone != want {
			t.Errorf("%s is alone: %t, want %t", what, alone, want)
		}
	}
	first := sends.begin()
	require("a send with no other", sends.end(first, true), true)

	first, second := sends.begin(), sends.begin()
	require("a send that another began beside", sends.end(first, true), false)
	require("a send that began beside another", sends.end(second, true), false)
	require("a send after both verdicts", sends.end(sends.begin(), true), true)

	require("a send whose verdict was not read", sends.end(sends.begin(), false), true)
	require("the send after it", sends.end(sends.begin(), true), false)
	require("the send after a later verdict", sends.end(sends.begin(), true), true)

	first, second = sends.begin(), sends.begin()
	sends.end(first, false)
	require("a send beside one whose verdict was not read", sends.end(second, true), false)
	require("a send after it, whose flush is the first after that send", sends.end(sends.begin(), true), false)
	require("a send after that flush", sends.end(sends.begin(), true), true)
}

type laggingContext struct {
	context.Context
	deadline time.Time
}

func (c laggingContext) Deadline() (time.Time, bool) { return c.deadline, true }

func TestARoleRequestThatMeetsAReconnectWaitsForTheNewProbe(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	heard := hearHeldRoles(t, uri)
	requester := confirmedHeldRoles(t, testnats.StartHandshakeHold(t, uri))
	for i := range 20 {
		body := fmt.Sprintf("met reconnect %d", i)
		probed := awaitProbed(t, requester)
		bounded, cancel := context.WithTimeout(testwait.Context(t), time.Minute)
		_, answer, err := requester.Request(&reachedContext{Context: bounded, reached: func() {
			if err := probed.conn.ForceReconnect(); err != nil {
				t.Errorf("force the reconnect: %v", err)
			}
			untilReconnected(t, probed.conn)
			testwait.Eventually(t, "the probed connection's life to end", func() bool { return !lifeCurrent(probed.life) })
		}}, heldRoleEndpoint, []byte(body), nil)
		cancel()
		if err != nil || string(answer.Data) != "answer" {
			t.Fatalf("the request %q answered %v, %v: it went out before the new connection's probe", body, answer, err)
		}
		if got := testwait.Receive(t, "the role service to hear "+body, heard); got != body {
			t.Fatalf("the role service heard %q, want %q once", got, body)
		}
	}
}

//nolint:paralleltest // each waiting call has a wall-clock bound, heldMargin.
func TestCloseEndsEachWaitingRoleCallBeforeItHasNATSLock(t *testing.T) {
	endWithClose := func(t *testing.T, requester *EndpointRequester, release func(), answers <-chan error, calls int) {
		t.Helper()
		closed := make(chan struct{})
		go func() {
			defer close(closed)
			requester.Close()
		}()
		guard := time.NewTimer(heldMargin)
		defer guard.Stop()
		for range calls {
			select {
			case err := <-answers:
				requireRoleKind(t, "a call that waits when Close begins", err, ErrRequestLostWithConnection)
			case <-guard.C:
				t.Fatalf("a waiting call had not ended %s after Close began", heldMargin)
			}
		}
		select {
		case <-closed:
			t.Fatal("control: Close returned while NATS's lock was held")
		default:
		}
		release()
		testwait.Receive(t, "Close to return once NATS's lock was free", closed)
	}
	t.Run("before the first connection", func(t *testing.T) {
		hold := testnats.StartHandshakeHold(t, testnats.URL(t))
		hold.Cut()
		requester := connectHeldRoles(t, hold)
		testwait.Receive(t, "the first handshake to reach the hold", hold.Hold())
		answers := make(chan error, 2)
		go func() { answers <- requester.AwaitReplies(testwait.Context(t)) }()
		go func() {
			_, _, err := requester.Request(testwait.Context(t), heldRoleEndpoint, []byte("silence"), nil)
			answers <- err
		}()
		endWithClose(t, requester, hold.Release, answers, 2)
	})
	t.Run("before the answer", func(t *testing.T) {
		uri := testnats.URL(t)
		heard := hearHeldRoles(t, uri)
		hold := testnats.StartHandshakeHold(t, uri)
		requester := confirmedHeldRoles(t, hold)
		answers := make(chan error, 1)
		go func() {
			_, _, err := requester.Request(testwait.Context(t), heldRoleEndpoint, []byte("silence"), nil)
			answers <- err
		}()
		testwait.Receive(t, "the role service to hear the request", heard)
		endWithClose(t, requester, hold.HoldWriteLockUnfrozen(t, requester.readReplies().probed.conn), answers, 1)
	})
}

//nolint:paralleltest // each answer has a wall-clock bound, heldBound and heldMargin.
func TestTheRepliesOfARoleClientAnswerDuringItsFirstHeldHandshake(t *testing.T) {
	hold := testnats.StartHandshakeHold(t, testnats.URL(t))
	hold.Cut()
	requester := connectHeldRoles(t, hold)
	testwait.Receive(t, "the first handshake to reach the hold", hold.Hold())
	answers := testnats.AnswersWithin(t, heldBound+heldMargin, "a call during the first handshake",
		func() error {
			began := time.Now()
			if state, words := requester.ReplyState(); state != RepliesNotConnected || words != "" {
				return fmt.Errorf("the replies are %s, %q", state, words)
			}
			if took := time.Since(began); took > ConnLockWait {
				return fmt.Errorf("the state answered after %s", took)
			}
			return nil
		},
		func() error {
			ctx, cancel := context.WithTimeout(context.Background(), heldBound)
			defer cancel()
			return requester.AwaitReplies(ctx)
		})
	if answers[0] != nil {
		t.Errorf("ReplyState during the first handshake: %v, want not_connected at once", answers[0])
	}
	if !errors.Is(answers[1], context.DeadlineExceeded) {
		t.Errorf("AwaitReplies answered %v, want its context's end", answers[1])
	}
}
