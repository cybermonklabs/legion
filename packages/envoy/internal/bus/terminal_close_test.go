package bus

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// These rows hold the running-client-close contract of a request made without admission
// (RequestOnConnectionWithoutWait): for a client whose owner has not called Close or Drain, every
// close of a connection the client installed is the loss of what the request carried
// (ErrRequestLostWithConnection, its send not known), the terminal closes nats.go makes while it
// reconnects among them, and only the owner's own Close answers nats.ErrConnectionClosed. Main
// follows nothing once its read finds the connection down (an empty watch), so it returns nats.go's
// close answer as it is, or, while the request's own answer is held, waits out the request's own
// deadline: the rows that fail on main fail there, in the way their comments name.
//
// Each request is a core request of the row's own (terminalCoreRequest) behind two gates
// (terminalAnswerer): one before its call of nats.go and one before it returns what nats.go
// answered. So a row decides which answer the wrapper meets first: the terminal observation, with
// nats.go's answer still held (terminalObservedFirst), or nats.go's answer, with the watch's end
// held at the life-end gate (withLifeEndGate) so it cannot win (terminalNativeFirst). Every wait is
// testwait's, and a request's own deadline (ownWait) ends 5 s before the row's waits give up: a
// slow machine makes a row slow, never wrong, and a wrapper that answers nothing until that
// deadline fails the row with the deadline's error and says that the deadline ended.

// terminalSocket is what a connection that is down and reconnecting holds as its socket when the
// row closes it (design R3.3): none (a), or the socket of a reconnect attempt whose handshake
// failed, which nats.go leaves installed until the next attempt's dial (b).
type terminalSocket int

const (
	// terminalNoSocket is (a): one server whose every dial is refused, so nats.go waits between
	// attempts with no socket (nc.conn nil), and a close of it closes no socket of the bus's.
	terminalNoSocket terminalSocket = iota
	// terminalFailedHandshake is (b): a held handshake, then cut, so processConnectInit fails and
	// nats.go sleeps before its next attempt with the failed attempt's socket still installed,
	// which a close then closes.
	terminalFailedHandshake
)

func (s terminalSocket) String() string {
	if s == terminalNoSocket {
		return "(a) no socket"
	}
	return "(b) a failed handshake's socket"
}

// terminalCloser is who closes the connection.
type terminalCloser int

const (
	// terminalRunningClose is a close of the running client's connection that is not the owner's
	// (conn.Close()): the loss.
	terminalRunningClose terminalCloser = iota
	// terminalOwnerClose is the owner's Close: nats.ErrConnectionClosed.
	terminalOwnerClose
)

func (c terminalCloser) String() string {
	if c == terminalRunningClose {
		return "conn.Close on the running client"
	}
	return "the owner's Close"
}

// terminalOrder is which of the two answers of a closed request the wrapper meets first.
type terminalOrder int

const (
	// terminalObservedFirst holds nats.go's answer past the close (the request's return gate), so
	// the wrapper can answer only from what it observes of the close: the epoch, the connection's
	// close for good (quit) or the client's stop.
	terminalObservedFirst terminalOrder = iota
	// terminalNativeFirst holds the watch's end at the life-end gate and lets the request call
	// nats.go only once the connection is closed, so nats.go's close answer is the first answer the
	// wrapper meets, and it classifies that answer.
	terminalNativeFirst
)

func (o terminalOrder) String() string {
	if o == terminalObservedFirst {
		return "the close observed first, nats.go's answer held"
	}
	return "nats.go's close answer first, the watch's end held"
}

// terminalAnswerer runs a request for RequestOnConnectionWithoutWait (terminalRequestOf) behind
// two gates the row opens: letCall lets it call nats.go, letReturn lets it return what nats.go
// answered. It records that answer (native) and the goroutine the wrapper runs it on, so a row can
// wait until the answer is in the wrapper's own channel (awaitHanded). Both gates open at the
// test's end.
type terminalAnswerer struct {
	call, ret         chan struct{}
	callOnce, retOnce sync.Once
	started           chan struct{}
	goroutine         atomic.Uint64
	native            chan error
	nativeOnce        sync.Once
	answer            error
}

func newTerminalAnswerer(t *testing.T) *terminalAnswerer {
	a := &terminalAnswerer{call: make(chan struct{}), ret: make(chan struct{}), started: make(chan struct{}), native: make(chan error, 1)}
	t.Cleanup(func() {
		a.letCall()
		a.letReturn()
	})
	return a
}

func (a *terminalAnswerer) letCall()   { a.callOnce.Do(func() { close(a.call) }) }
func (a *terminalAnswerer) letReturn() { a.retOnce.Do(func() { close(a.ret) }) }

// terminalRequestOf is call behind a's gates, for RequestOnConnectionWithoutWait, which runs it
// once, on a goroutine of its own whose next step after it returns is to hand its answer to the
// wrapper's channel.
func terminalRequestOf(a *terminalAnswerer, call func(context.Context) (any, error)) func(context.Context) (any, error) {
	return func(ctx context.Context) (any, error) {
		a.goroutine.Store(goroutinetest.ID())
		close(a.started)
		<-a.call
		value, err := call(ctx)
		a.native <- err
		<-a.ret
		return value, err
	}
}

// awaitNative waits for nats.go's answer to the request and returns it, the same one at each call.
func (a *terminalAnswerer) awaitNative(t *testing.T) error {
	t.Helper()
	a.nativeOnce.Do(func() { a.answer = testwait.Receive(t, "nats.go's answer to the row's request", a.native) })
	return a.answer
}

// awaitHanded waits until the request has returned and its goroutine has handed the answer to the
// wrapper's channel and ended, and returns nats.go's answer: the wrapper, once it looks, finds that
// answer in its channel. It reads the goroutine dump, filtered on the request's own goroutine, so
// a row that calls it runs beside the others.
func (a *terminalAnswerer) awaitHanded(t *testing.T) error {
	t.Helper()
	native := a.awaitNative(t)
	testwait.Receive(t, "the row's request to start", a.started)
	id := a.goroutine.Load()
	testwait.Until(t, "the request's goroutine to hand its answer to the wrapper and end", func() (string, bool) {
		if goroutinetest.Live(id) {
			return fmt.Sprintf("goroutine %d still running", id), false
		}
		return "ended", true
	})
	return native
}

// terminalCoreRequest is a core request on subject over conn, under the request's context.
func terminalCoreRequest(conn *nats.Conn, subject string) func(context.Context) (any, error) {
	return func(ctx context.Context) (any, error) {
		msg, err := conn.RequestWithContext(ctx, subject, nil)
		return msg, err
	}
}

// terminalCall is one RequestOnConnectionWithoutWait a row makes on a goroutine of its own, under
// a context of its own whose deadline is the row's own wait (ownWait): answers receives its answer,
// and reads what its read of whether the connection is down found (downReadTaken). Its cleanup opens
// the request's gates, ends the context and waits for the call to return; a row registers the seams
// it holds after newTerminalCall, so their cleanups, which let them go, run first.
type terminalCall struct {
	ctx     context.Context
	cancel  context.CancelFunc
	answers chan error
	reads   chan bool
	done    chan struct{}
	started bool
}

func newTerminalCall(t *testing.T, request *terminalAnswerer) *terminalCall {
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	c := &terminalCall{ctx: ctx, cancel: cancel, answers: make(chan error, 1), reads: make(chan bool, 1), done: make(chan struct{})}
	t.Cleanup(func() {
		request.letCall()
		request.letReturn()
		cancel()
		if c.started {
			testwait.Receive(t, "the row's request without admission to return once the row let everything go", c.done)
		}
	})
	return c
}

// terminalStart makes c's call of request on client.
func terminalStart(t *testing.T, c *terminalCall, client *Client, request func(context.Context) (any, error)) {
	t.Helper()
	taken := func(down bool) {
		select {
		case c.reads <- down:
		default:
		}
	}
	client.downReadTaken.Store(&taken)
	t.Cleanup(func() { client.downReadTaken.Store(nil) })
	c.started = true
	go func() {
		defer close(c.done)
		_, err := RequestOnConnectionWithoutWait(c.ctx, client, request)
		c.answers <- err
	}()
}

// terminalRequireDownRead waits for c's read of whether its connection is down and fails the row
// when it found the connection otherwise than want: a precondition of the row.
func terminalRequireDownRead(t *testing.T, c *terminalCall, want bool) {
	t.Helper()
	if down := testwait.Receive(t, "the request's read of whether its connection is down", c.reads); down != want {
		t.Fatalf("precondition: the request read its connection down %t, want %t", down, want)
	}
}

// terminalRequireLoss fails the row unless err, the answer of what, is the loss of the running
// client's connection: ErrRequestLostWithConnection, its send not known (RequestUnsent false),
// never nats.ErrConnectionClosed, with the call's own deadline still running.
func terminalRequireLoss(t *testing.T, c *terminalCall, err error, what string) {
	t.Helper()
	if !errors.Is(err, ErrRequestLostWithConnection) || RequestUnsent(err) || errors.Is(err, nats.ErrConnectionClosed) || c.ctx.Err() != nil {
		t.Fatalf("%s answered %v (unsent %t, its own deadline ended %t); want ErrRequestLostWithConnection, its send not known, and never nats.ErrConnectionClosed, on a running client",
			what, err, RequestUnsent(err), c.ctx.Err() != nil)
	}
}

// terminalRequireClosed fails the row unless err, the answer of what, is the owner's close:
// nats.ErrConnectionClosed and not the loss, with the call's own deadline still running.
func terminalRequireClosed(t *testing.T, c *terminalCall, err error, what string) {
	t.Helper()
	if !errors.Is(err, nats.ErrConnectionClosed) || errors.Is(err, ErrRequestLostWithConnection) || c.ctx.Err() != nil {
		t.Fatalf("%s answered %v (its own deadline ended %t); want nats.ErrConnectionClosed, the owner's close, and not the loss",
			what, err, c.ctx.Err() != nil)
	}
}

// terminalLook holds RequestOnConnectionWithoutWait's look at its request's answer
// (answerWaitBegins) on the client's first call, so the row decides what is ready when the wrapper
// looks: reached receives that call's request context once it is held, and release lets it look.
// Its cleanup releases it, so a row makes it after newTerminalCall.
type terminalLook struct {
	reached chan context.Context
	letGo   chan struct{}
	once    sync.Once
}

func terminalHoldLook(t *testing.T, client *Client) *terminalLook {
	look := &terminalLook{reached: make(chan context.Context, 1), letGo: make(chan struct{})}
	var taken atomic.Bool
	hold := func(requestCtx context.Context) {
		if !taken.CompareAndSwap(false, true) {
			return
		}
		look.reached <- requestCtx
		<-look.letGo
	}
	client.answerWaitBegins.Store(&hold)
	t.Cleanup(func() {
		look.release()
		client.answerWaitBegins.Store(nil)
	})
	return look
}

func (l *terminalLook) release() { l.once.Do(func() { close(l.letGo) }) }

// terminalAwaitDelivered waits until held, a subscription of the request's subject on the
// request's own connection that never replies, has received the request: the server holds it, and
// the request waits for a reply that never comes.
func terminalAwaitDelivered(t *testing.T, held *nats.Subscription) {
	t.Helper()
	if _, err := held.NextMsgWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("precondition: the row's request never reached the server: %v", err)
	}
}

// terminalSubscribe subscribes conn to a subject of the row's own that nothing answers, and
// returns the subject and the subscription once the server has it.
func terminalSubscribe(t *testing.T, conn *nats.Conn) (string, *nats.Subscription) {
	t.Helper()
	subject := nats.NewInbox()
	held, err := conn.SubscribeSync(subject)
	if err != nil {
		t.Fatalf("subscribe the request's subject: %v", err)
	}
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the request's subscription: %v", err)
	}
	return subject, held
}

// terminalConnect is a foreground client of url, closed at the test's end.
func terminalConnect(t *testing.T, url string, options ...ConnectOption) *Client {
	t.Helper()
	client, err := Connect([]string{url}, answered(t, options...)...)
	if err != nil {
		t.Fatalf("connect the row's client: %v", err)
	}
	t.Cleanup(client.Close)
	return client
}

// terminalDownClient is a foreground client whose connection is down, nats.go reconnecting it with
// every attempt failing, in the socket state given (terminalSocket), and that connection.
//
// (a): the client reaches its server through a gate; the row closes the gate, so nothing listens
// at the address and every reconnect dial is refused, and then stops the server, which drops the
// connection. nats.go dials nothing that succeeds from then on, so it waits between attempts with
// no socket.
//
// (b): the client reaches its server through a handshake hold. The row drops the connection and
// holds the first reconnect attempt's handshake under nats.go's lock (HoldReconnectUntilEnded),
// then cuts the hold's proxy: the held attempt's read fails, processConnectInit fails, and nats.go
// reports RECONNECTING again (nats.go v1.55.0 :3587) and lets its lock go to sleep before the next
// attempt, the failed attempt's socket still installed; each attempt after it is accepted and cut
// by the proxy, a failed handshake too. The row sees both reports and the lock let go.
func terminalDownClient(t *testing.T, socket terminalSocket, options ...ConnectOption) (*Client, *nats.Conn) {
	t.Helper()
	if socket == terminalNoSocket {
		srv, _ := testnats.Start(t)
		gate := testnats.StartGate(t, srv)
		client := terminalConnect(t, gate.URL(), options...)
		conn := client.Connection()
		reconnecting := conn.StatusChanged(nats.RECONNECTING)
		gate.Close()
		srv.Stop(t)
		testwait.Receive(t, "the server's stop to drop the connection, reported RECONNECTING", reconnecting)
		conn.RemoveStatusListener(reconnecting)
		return client, conn
	}
	hold := testnats.StartHandshakeHold(t, testnats.URL(t))
	client := terminalConnect(t, hold.URL(), options...)
	conn := client.Connection()
	reports := conn.StatusChanged(nats.RECONNECTING)
	hold.HoldReconnectUntilEnded(t, conn)
	testwait.Receive(t, "the hold's drop of the connection, reported RECONNECTING", reports)
	hold.Cut()
	testwait.Receive(t, "the cut held handshake to fail, reported RECONNECTING again", reports)
	testnats.AwaitLockFree(t, conn)
	conn.RemoveStatusListener(reports)
	return client, conn
}

// terminalAuthServer is a foreground client whose server refuses its credential twice while it
// reconnects, so nats.go aborts the reconnect and closes the connection (nc.ar, nats.go v1.55.0
// :4217-4224, :3584, :6274-6276). The client reaches the server through a gate. refuse drops the
// connection with the gate closed and restarts the server admitting only another user; abort opens
// the gate, so the next attempt and the one after it meet the server's authorization violation,
// and waits for nats.go's CLOSED on a status listener of the row's own and its auth error in
// LastError.
type terminalAuthServer struct {
	srv     *testnats.Server
	gate    *testnats.Gate
	another string
	client  *Client
	conn    *nats.Conn
	closed  chan nats.Status
}

// startTerminalAuthServer starts the server and connects the client, the user's seed handed to the
// client alone. It requires the precondition the auth abort needs: a foreground client, whose
// IgnoreAuthErrorAbort is false (the background start and natscred's options set it true, and
// there nats.go counts every refusal as one more failed attempt).
func startTerminalAuthServer(t *testing.T, options ...ConnectOption) *terminalAuthServer {
	t.Helper()
	seed, public := testnats.User(t)
	_, another := testnats.User(t)
	srv, _ := testnats.StartNkeyAuthorizedServer(t, public)
	gate := testnats.StartGate(t, srv)
	client := terminalConnect(t, gate.URL(), append([]ConnectOption{WithEnvironment(testnats.SeedOnly(seed))}, options...)...)
	conn := client.Connection()
	if conn.Opts.IgnoreAuthErrorAbort {
		t.Fatal("precondition: the foreground client's connection ignores the auth abort (IgnoreAuthErrorAbort), so nats.go would never close it at a second refusal")
	}
	return &terminalAuthServer{srv: srv, gate: gate, another: another, client: client, conn: conn, closed: conn.StatusChanged(nats.CLOSED)}
}

func (a *terminalAuthServer) refuse(t *testing.T) {
	t.Helper()
	reconnecting := a.conn.StatusChanged(nats.RECONNECTING)
	a.gate.Close()
	a.srv.Restart(t, fmt.Sprintf("jetstream {}\nauthorization {\n  users = [ { nkey: %q } ]\n}\n", a.another))
	testwait.Receive(t, "the server's restart to drop the connection, reported RECONNECTING", reconnecting)
	a.conn.RemoveStatusListener(reconnecting)
}

func (a *terminalAuthServer) abort(t *testing.T) {
	t.Helper()
	a.gate.Open()
	testwait.Receive(t, "nats.go to close the connection at the server's second refusal of its credential (CLOSED)", a.closed)
	if err := a.conn.LastError(); !errors.Is(err, nats.ErrAuthorization) {
		t.Fatalf("precondition: the connection closed with last error %v, want the server's authorization violation", err)
	}
}

// terminalLifeHold is a life-end gate for a client a row makes, when order holds the watch's end
// (terminalNativeFirst), and the options that install it; for any other order it holds nothing.
// The row registers its release once the client exists, so the release runs before the client's
// Close at the test's end.
func terminalLifeHold(order terminalOrder) (*lifeEndHold, []ConnectOption) {
	hold := newLifeEndHold()
	if order != terminalNativeFirst {
		return hold, nil
	}
	return hold, []ConnectOption{withLifeEndGate(hold.gate)}
}

// TestATerminalCloseMidReconnectIsTheLossForARunningClient holds that a request made without
// admission while its connection is down, nats.go reconnecting it with every attempt failing, is
// lost when nats.go closes that connection for good mid-reconnect on a running client
// (ErrRequestLostWithConnection, its send not known), and answers nats.ErrConnectionClosed when the
// owner's Close closes it (design R2-1, with R3.3's sub-rows (a) and (b)).
//
// Each row reads the connection down first (downReadTaken), a precondition, so the request follows
// the down-start watch: the epoch loaded after that read, the connection's close for good and the
// client's stop. Then, with nats.go's answer held past the close (terminalObservedFirst), or with
// the watch's end held at the life-end gate and the request calling nats.go only once the
// connection is closed (terminalNativeFirst), the connection closes:
//
//   - by an auth abort: the gate opens onto a server that refuses the client's credential, and
//     nats.go's second refusal closes the connection with the refused attempt's socket installed
//     (nc.ar), which moves the epoch. The row observes CLOSED on a listener of its own and reads
//     the authorization violation in LastError;
//   - by conn.Close() on the running client, (a) with no socket installed, which moves no epoch,
//     so only the connection's close for good (quit) and the normalization of nats.go's close
//     answer end the request, and (b) with a failed handshake's socket installed, whose close
//     moves the epoch;
//   - by the owner's Close, in (a) and (b): nats.ErrConnectionClosed, at once also while nats.go's
//     answer is still held.
//
// Fails on main in every running-client row: main's down read takes an empty watch, so with
// nats.go's answer held its wrapper answers only at the request's own deadline, and with nats.go's
// close answer first it returns that answer as nats.ErrConnectionClosed. The owner's Close with
// nats.go's answer first passes on main and here; with nats.go's answer held it fails on main too,
// which waits out the request's own deadline there: the closed answer at once is new. Mutation RM7
// (the down-start watch reads IsClosed at its epoch or quit and does not cancel a closed
// connection's request) fails the running-client rows that hold nats.go's answer; RM12 (no quit in
// the down-start watch) fails (a) with nats.go's answer held past the close, where nothing else can
// end the request.
func TestATerminalCloseMidReconnectIsTheLossForARunningClient(t *testing.T) {
	t.Parallel()
	for _, order := range []terminalOrder{terminalObservedFirst, terminalNativeFirst} {
		t.Run(fmt.Sprintf("an auth abort, %s", order), func(t *testing.T) {
			t.Parallel()
			terminalAuthAbortRow(t, order)
		})
	}
	for _, socket := range []terminalSocket{terminalNoSocket, terminalFailedHandshake} {
		for _, closer := range []terminalCloser{terminalRunningClose, terminalOwnerClose} {
			for _, order := range []terminalOrder{terminalObservedFirst, terminalNativeFirst} {
				t.Run(fmt.Sprintf("%s, %s, %s", socket, closer, order), func(t *testing.T) {
					t.Parallel()
					terminalDownStartRow(t, socket, closer, order)
				})
			}
		}
	}
}

// terminalAuthAbortRow is R2-1's auth abort in order: the request made while the gate refuses
// every dial and the restarted server refuses the client's user, then the abort.
func terminalAuthAbortRow(t *testing.T, order terminalOrder) {
	life, options := terminalLifeHold(order)
	auth := startTerminalAuthServer(t, options...)
	t.Cleanup(life.release)
	auth.refuse(t)
	request := newTerminalAnswerer(t)
	call := newTerminalCall(t, request)
	if order == terminalObservedFirst {
		request.letCall()
	} else {
		request.letReturn()
	}
	terminalStart(t, call, auth.client, terminalRequestOf(request, terminalCoreRequest(auth.conn, nats.NewInbox())))
	terminalRequireDownRead(t, call, true)
	if order == terminalObservedFirst {
		if native := request.awaitNative(t); !errors.Is(native, nats.ErrReconnectBufExceeded) {
			t.Fatalf("precondition: nats.go answered the request made while down %v, want its refusal of a send while it reconnects", native)
		}
	}
	auth.abort(t)
	if order == terminalNativeFirst {
		request.letCall()
		if native := request.awaitNative(t); !errors.Is(native, nats.ErrConnectionClosed) {
			t.Fatalf("precondition: nats.go answered the request made after the abort %v, want its close answer", native)
		}
	}
	what := "the request made while down whose connection the auth abort closed, " + order.String()
	err := testwait.Receive(t, what+", to answer the loss", call.answers)
	terminalRequireLoss(t, call, err, what)
}

// terminalDownStartRow is one row of R2-1's (a) and (b), also R2-7's down-start form: a request
// made while the connection is down in socket's state, the connection then closed by closer, the
// two answers met in order.
func terminalDownStartRow(t *testing.T, socket terminalSocket, closer terminalCloser, order terminalOrder) {
	life, options := terminalLifeHold(order)
	client, conn := terminalDownClient(t, socket, options...)
	t.Cleanup(life.release)
	request := newTerminalAnswerer(t)
	call := newTerminalCall(t, request)
	if order == terminalObservedFirst {
		request.letCall()
	} else {
		request.letReturn()
	}
	terminalStart(t, call, client, terminalRequestOf(request, terminalCoreRequest(conn, nats.NewInbox())))
	terminalRequireDownRead(t, call, true)
	if order == terminalObservedFirst {
		if native := request.awaitNative(t); !errors.Is(native, nats.ErrReconnectBufExceeded) {
			t.Fatalf("precondition: nats.go answered the request made while down %v, want its refusal of a send while it reconnects", native)
		}
	}
	// The owner's Close runs on a goroutine of its own: with the watch's end held at the life-end
	// gate, nothing the row has not let go may hold the row behind it.
	closed := make(chan struct{})
	if closer == terminalRunningClose {
		conn.Close()
		close(closed)
	} else {
		go func() {
			defer close(closed)
			client.Close()
		}()
		testwait.Until(t, "the owner's Close to close the connection", func() (bool, bool) {
			isClosed := conn.IsClosed()
			return isClosed, isClosed
		})
	}
	if order == terminalNativeFirst {
		request.letCall()
		if native := request.awaitNative(t); !errors.Is(native, nats.ErrConnectionClosed) {
			t.Fatalf("precondition: nats.go answered the request made after the close %v, want its close answer", native)
		}
	}
	what := fmt.Sprintf("the request made while down, %s, closed by %s, %s", socket, closer, order)
	if closer == terminalRunningClose {
		err := testwait.Receive(t, what+", to answer the loss", call.answers)
		terminalRequireLoss(t, call, err, what)
	} else {
		err := testwait.Receive(t, what+", to answer the owner's close at once", call.answers)
		terminalRequireClosed(t, call, err, what)
	}
	request.letReturn()
	life.release()
	testwait.Receive(t, "the close to return", closed)
}

// TestAReconnectDropThenTerminalCloseIsTheLoss holds that a request made without admission while
// its connection is down, whose connection then reconnects, drops, and is closed for good on the
// running client before the wrapper looks at the request's answer, is lost: never
// nats.ErrConnectionClosed, and never a wait to the request's own deadline (design R2-2).
//
// The client reaches the server through a proxy. The row cuts it, so every reconnect attempt is a
// failed handshake, and the request reads its connection down (downReadTaken), a precondition, so
// it follows the down-start watch: the epoch loaded after that read. The wrapper's look at the
// request's answer is held (answerWaitBegins) through the rest: the row restores the proxy and
// sees CONNECTED on a listener of its own, cuts it again and sees the reconnected connection's drop
// reported, and closes the connection (conn.Close()). In the first form the request calls nats.go
// only after that close; in the second it is sent once the reconnect is reported, received by a
// subscription of the request's own connection that never replies, and so waits for its reply
// across the drop and the close. Only once the request has handed its answer to the wrapper does
// the row let the wrapper look. The drop closed the socket the reconnect established, which moves
// the epoch the request loaded, so the request is lost whatever nats.go answered it.
//
// Fails on main: main's down read takes an empty watch, so the wrapper finds nothing but nats.go's
// answer, its close answer once the request calls nats.go after the close and its clear of the
// pending requests at the close for the request sent after the reconnect, and returns it as
// nats.ErrConnectionClosed.
func TestAReconnectDropThenTerminalCloseIsTheLoss(t *testing.T) {
	t.Parallel()
	t.Run("the request calls nats.go after the close", func(t *testing.T) {
		t.Parallel()
		terminalReconnectDropRow(t, false)
	})
	t.Run("the request sent after the reconnect, its reply withheld", func(t *testing.T) {
		t.Parallel()
		terminalReconnectDropRow(t, true)
	})
}

func terminalReconnectDropRow(t *testing.T, sentAfterTheReconnect bool) {
	proxy := testnats.StartProxy(t, testnats.URL(t))
	client := terminalConnect(t, proxy.URL())
	conn := client.Connection()
	reconnecting := conn.StatusChanged(nats.RECONNECTING)
	connected := conn.StatusChanged(nats.CONNECTED)
	proxy.Cut()
	testwait.Receive(t, "the cut to drop the connection, reported RECONNECTING", reconnecting)
	conn.RemoveStatusListener(reconnecting)

	subject := nats.NewInbox()
	request := newTerminalAnswerer(t)
	call := newTerminalCall(t, request)
	look := terminalHoldLook(t, client)
	request.letReturn()
	terminalStart(t, call, client, terminalRequestOf(request, terminalCoreRequest(conn, subject)))
	terminalRequireDownRead(t, call, true)
	testwait.Receive(t, "the wrapper to reach its look at the request's answer", look.reached)

	proxy.Restore()
	testwait.Receive(t, "the reconnect to succeed, reported CONNECTED", connected)
	dropped := conn.StatusChanged(nats.RECONNECTING)
	if sentAfterTheReconnect {
		held, err := conn.SubscribeSync(subject)
		if err != nil {
			t.Fatalf("subscribe the request's subject: %v", err)
		}
		if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
			t.Fatalf("flush the request's subscription: %v", err)
		}
		request.letCall()
		terminalAwaitDelivered(t, held)
	}
	proxy.Cut()
	testwait.Receive(t, "the reconnected connection's drop, reported RECONNECTING", dropped)
	conn.Close()
	if !sentAfterTheReconnect {
		request.letCall()
	}
	native := request.awaitHanded(t)
	look.release()
	what := "the request made while down, reconnected, dropped and closed before the wrapper looked"
	if sentAfterTheReconnect {
		what = "the request sent after the reconnect, dropped and closed before the wrapper looked"
	}
	err := testwait.Receive(t, what+", to answer", call.answers)
	terminalRequireLoss(t, call, err, what)
	t.Logf("%s: nats.go answered %v, the wrapper %v", what, native, err)
}

// TestARunningClientsCloseIsTheLossWhicheverAnswerComesFirst holds that a request made without
// admission, whose running client's connection is closed (conn.Close(), not the owner's), is lost
// whichever of nats.go's close answer (clearPendingRequestCalls, nats.go v1.55.0 :6265, or a
// publish refused on a closed connection) and the close's own observation (the epoch the deferred
// socket close moves, :6280, or the connection's close for good) reaches the wrapper first (design
// R2-7).
//
// The watched form: the request is in flight, received by a subscription of its own connection
// that never replies, its connection up when its send was due (downReadTaken), so it follows the
// connection's full watch. With the watch's end held at the life-end gate, nats.go's close answer
// reaches the wrapper first; with the request's return held, the close's observation does. Both
// pass on main (closedUnder reads the connection closed, and the life ends at the CLOSED report):
// this is preservation, and a mutant whose wrapper returns nats.go's close answer as it is fails
// its first order.
//
// The down-start form is R2-1's (a) and (b) on a running client in both orders: the request made
// while the connection is down, then the close. With nats.go's close answer first it fails on main,
// which returns that answer as nats.ErrConnectionClosed, and on a mutant that skips the down-start
// reading of a close answer in closedUnder; with the close observed first it fails on main, whose
// wrapper answers only at the request's own deadline, and in (a) on RM12, whose down-start watch
// takes no quit.
func TestARunningClientsCloseIsTheLossWhicheverAnswerComesFirst(t *testing.T) {
	t.Parallel()
	for _, order := range []terminalOrder{terminalNativeFirst, terminalObservedFirst} {
		t.Run(fmt.Sprintf("in flight, %s", order), func(t *testing.T) {
			t.Parallel()
			terminalInFlightRow(t, order)
		})
	}
	for _, socket := range []terminalSocket{terminalNoSocket, terminalFailedHandshake} {
		for _, order := range []terminalOrder{terminalNativeFirst, terminalObservedFirst} {
			t.Run(fmt.Sprintf("down at the send, %s, %s", socket, order), func(t *testing.T) {
				t.Parallel()
				terminalDownStartRow(t, socket, terminalRunningClose, order)
			})
		}
	}
}

func terminalInFlightRow(t *testing.T, order terminalOrder) {
	life, options := terminalLifeHold(order)
	client := terminalConnect(t, testnats.URL(t), options...)
	t.Cleanup(life.release)
	conn := client.Connection()
	subject, held := terminalSubscribe(t, conn)
	request := newTerminalAnswerer(t)
	call := newTerminalCall(t, request)
	request.letCall()
	if order == terminalNativeFirst {
		request.letReturn()
	}
	terminalStart(t, call, client, terminalRequestOf(request, terminalCoreRequest(conn, subject)))
	terminalRequireDownRead(t, call, false)
	terminalAwaitDelivered(t, held)
	conn.Close()
	if order == terminalNativeFirst {
		if native := request.awaitNative(t); !errors.Is(native, nats.ErrConnectionClosed) {
			t.Fatalf("precondition: nats.go answered the request in flight at the close %v, want its close answer", native)
		}
	}
	what := "the request in flight at the running client's close, " + order.String()
	err := testwait.Receive(t, what+", to answer the loss", call.answers)
	terminalRequireLoss(t, call, err, what)
}
