package bus

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// These rows hold that a lasting answer keeps its class through a request made without admission
// (RequestOnConnectionWithoutWait) while the closes of a running client's connection are the loss
// (design R3.1, R4.4, row R3-6): a server's refusal of the caller's publish (ErrPublishDenied) and
// of a consumer the grant does not name (ErrConsumerNotGranted) reach the caller as they are, also
// when the connection is lost while the answer waits in the wrapper's channel; the request an auth
// abort's close cuts off is the loss, since nats.go answers it with its close; the caller's
// cancellation answers ctx's error and the owner's Close nats.ErrConnectionClosed.

// terminalLastingCall is a request whose answer is a lasting one on a user whose grant lets it
// publish to _INBOX.> alone (terminalGrantedClient).
type terminalLastingCall struct {
	name string
	want error
	call func(client *Client) func(context.Context) (any, error)
}

// terminalLastingCalls are a JetStream request through the bus's real refusal wrapper (the
// client's own JetStream context, readsRefusals), which answers the server's refusal of its
// publish at once (refusedBy), and a consumer call (SessionConsumers.Info), whose refusal is
// ErrConsumerNotGranted wrapping it (consumerRequest).
var terminalLastingCalls = []terminalLastingCall{
	{"a grant-denied JetStream request through the refusal wrapper", ErrPublishDenied, func(client *Client) func(context.Context) (any, error) {
		return func(ctx context.Context) (any, error) {
			info, err := client.JS().ConsumerInfo(Stream, "terminal-lasting", nats.Context(ctx))
			return info, err
		}
	}},
	{"a consumer call on a user the consumer grant does not name", ErrConsumerNotGranted, func(client *Client) func(context.Context) (any, error) {
		return func(ctx context.Context) (any, error) {
			info, err := sessionConsumersOn(client, 0, nil).Info(ctx, "ses_terminal_lasting")
			return info, err
		}
	}},
}

// terminalGrantedClient is a foreground client, through a proxy, of a server whose one user may
// publish to _INBOX.> alone, the user's seed handed to the client alone (WithEnvironment).
func terminalGrantedClient(t *testing.T) (*Client, *testnats.Proxy) {
	t.Helper()
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, "_INBOX.>")
	proxy := testnats.StartProxy(t, grant.URL)
	return terminalConnect(t, proxy.URL(), WithEnvironment(testnats.SeedOnly(seed))), proxy
}

// TestALastingAnswerOfALiveConnectionKeepsItsClass holds row R3-6 (1): with the connection live
// (the request's read finds it up), each lasting answer reaches the caller of a request made
// without admission as the request answered it, the same error: the refusal wrapper's
// ErrPublishDenied, and a consumer call's ErrConsumerNotGranted.
//
// Preservation: it passes on main. It is the answer R3-6 (2) requires once the connection is lost
// beside it. The mutant that names every error of a closed connection the loss leaves it passing,
// since nothing here is closed: a wrapper that renamed a lasting answer of a live connection would
// fail it.
func TestALastingAnswerOfALiveConnectionKeepsItsClass(t *testing.T) {
	t.Parallel()
	for _, row := range terminalLastingCalls {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client, _ := terminalGrantedClient(t)
			request := newTerminalAnswerer(t)
			call := newTerminalCall(t, request)
			request.letCall()
			request.letReturn()
			terminalStart(t, call, client, terminalRequestOf(request, row.call(client)))
			terminalRequireDownRead(t, call, false)
			err := testwait.Receive(t, row.name+", to answer", call.answers)
			native := request.awaitNative(t)
			if err != native || !errors.Is(err, row.want) || errors.Is(err, ErrRequestLostWithConnection) {
				t.Fatalf("%s answered %v, the request %v; want the request's own %v, as it is", row.name, err, native, row.want)
			}
		})
	}
}

// TestALastingAnswerInHandWhenTheConnectionIsLostKeepsItsClass holds row R3-6 (2): a lasting
// answer already in the wrapper's channel when the connection's loss becomes ready beside it is
// the answer, not the loss.
//
// The wrapper's look at the request's answer is held (answerWaitBegins). The request answers its
// lasting error, and the row waits until that answer is in the wrapper's channel (the request's
// goroutine handed it over and ended). Then the connection is lost: the proxy cuts it, which moves
// the epoch, or the running client's connection is closed (conn.Close()), which moves the epoch and
// closes the connection for good. The row waits until the request's bound is loss-cancelled
// (context.Cause is ErrRequestLostWithConnection), and only then lets the wrapper look: both the
// answer and the loss are ready, and whichever its select takes, it classifies the answer
// (lossOf), whose lasting step returns it as it is before it reads the bound's cause.
//
// Fails on main, whose lossOf reads the bound's cause before anything else and names the answer the
// loss; and on the mutant that deletes lossOf's lasting step.
func TestALastingAnswerInHandWhenTheConnectionIsLostKeepsItsClass(t *testing.T) {
	t.Parallel()
	losses := []struct {
		name string
		lose func(*testnats.Proxy, *nats.Conn)
	}{
		{"the drop moves the epoch", func(proxy *testnats.Proxy, _ *nats.Conn) { proxy.Cut() }},
		{"the running client's close", func(_ *testnats.Proxy, conn *nats.Conn) { conn.Close() }},
	}
	for _, row := range terminalLastingCalls {
		for _, loss := range losses {
			t.Run(fmt.Sprintf("%s, %s", row.name, loss.name), func(t *testing.T) {
				t.Parallel()
				client, proxy := terminalGrantedClient(t)
				conn := client.Connection()
				request := newTerminalAnswerer(t)
				call := newTerminalCall(t, request)
				look := terminalHoldLook(t, client)
				request.letCall()
				request.letReturn()
				terminalStart(t, call, client, terminalRequestOf(request, row.call(client)))
				terminalRequireDownRead(t, call, false)
				requestCtx := testwait.Receive(t, "the wrapper to reach its look at the request's answer", look.reached)
				native := request.awaitHanded(t)
				if !errors.Is(native, row.want) {
					t.Fatalf("precondition: %s answered %v, want %v", row.name, native, row.want)
				}
				if cause := context.Cause(requestCtx); cause != nil {
					t.Fatalf("precondition: the request's bound ended (%v) before the row lost the connection", cause)
				}
				loss.lose(proxy, conn)
				testwait.Until(t, "the request's bound to end at the connection's loss", func() (string, bool) {
					cause := context.Cause(requestCtx)
					return fmt.Sprint(cause), errors.Is(cause, ErrRequestLostWithConnection)
				})
				look.release()
				what := fmt.Sprintf("%s in hand when %s ended its bound", row.name, loss.name)
				err := testwait.Receive(t, what+", to answer", call.answers)
				if err != native || errors.Is(err, ErrRequestLostWithConnection) {
					t.Fatalf("%s answered %v; want the request's own lasting %v, as it is, and not the loss", what, err, native)
				}
			})
		}
	}
}

// TestAPendingRequestAnAuthAbortClosesIsTheLossForARunningClient holds row R3-6 (3): a request in
// flight whose connection nats.go closes at an auth abort is the loss on a running client, since
// nats.go answers the pending request with its close (clearPendingRequestCalls, nats.go v1.55.0
// :6265), not with the authorization error, which stays in LastError.
//
// The client is a foreground one, IgnoreAuthErrorAbort false (startTerminalAuthServer). The request
// is in flight, received by a subscription of its own connection that never replies, the
// connection up when its send was due. The watch's end is held at the life-end gate, so the drop
// that follows does not end the request: the row drops the connection with the gate closed and
// restarts the server admitting only another user, then opens the gate, and nats.go's second
// refusal of the credential closes the connection (CLOSED on the row's listener, the authorization
// violation in LastError). nats.go answers the pending request its close, which the row sees, and
// the wrapper classifies that answer.
//
// Preservation: it passes on main, whose closedUnder reads the connection's life ended and names
// the close answer the loss. A wrapper that returns nats.go's close answer as it is fails it.
func TestAPendingRequestAnAuthAbortClosesIsTheLossForARunningClient(t *testing.T) {
	t.Parallel()
	life := newLifeEndHold()
	auth := startTerminalAuthServer(t, withLifeEndGate(life.gate))
	t.Cleanup(life.release)
	subject, held := terminalSubscribe(t, auth.conn)
	request := newTerminalAnswerer(t)
	call := newTerminalCall(t, request)
	request.letCall()
	request.letReturn()
	terminalStart(t, call, auth.client, terminalRequestOf(request, terminalCoreRequest(auth.conn, subject)))
	terminalRequireDownRead(t, call, false)
	terminalAwaitDelivered(t, held)
	auth.refuse(t)
	auth.abort(t)
	if native := request.awaitNative(t); !errors.Is(native, nats.ErrConnectionClosed) {
		t.Fatalf("precondition: nats.go answered the request the auth abort cut off %v, want its close answer", native)
	}
	what := "the request in flight whose connection the auth abort closed"
	err := testwait.Receive(t, what+", to answer the loss", call.answers)
	terminalRequireLoss(t, call, err, what)
}

// TestACallersCancellationAndTheOwnersCloseKeepTheirAnswers holds row R3-6 (4): a request made
// without admission and in flight, received by a subscription of its own connection that never
// replies, answers ctx's error when its caller cancels ctx, and nats.ErrConnectionClosed when the
// owner's Close closes its connection, never the loss. nats.go's answer is held (the request's
// return gate), so the wrapper answers from what ended its wait alone: ctx's end, which wins over a
// loss seen with it, and the loss named by a stopped client (lostOrClosed).
//
// Preservation: both pass on main. The mutant that names every error of a closed connection the
// loss leaves them passing, since the wrapper classifies no answer here; a wrapper that names
// every end of its wait the loss fails both.
func TestACallersCancellationAndTheOwnersCloseKeepTheirAnswers(t *testing.T) {
	t.Parallel()
	for _, end := range []string{"the caller's cancellation", "the owner's Close"} {
		t.Run(end, func(t *testing.T) {
			t.Parallel()
			client := terminalConnect(t, testnats.URL(t))
			conn := client.Connection()
			subject, held := terminalSubscribe(t, conn)
			request := newTerminalAnswerer(t)
			call := newTerminalCall(t, request)
			request.letCall()
			terminalStart(t, call, client, terminalRequestOf(request, terminalCoreRequest(conn, subject)))
			terminalRequireDownRead(t, call, false)
			terminalAwaitDelivered(t, held)
			what := "the request in flight at " + end
			if end == "the caller's cancellation" {
				call.cancel()
				err := testwait.Receive(t, what+", to answer", call.answers)
				if !errors.Is(err, context.Canceled) || errors.Is(err, ErrRequestLostWithConnection) || errors.Is(err, nats.ErrConnectionClosed) {
					t.Fatalf("%s answered %v; want the caller's context.Canceled, and not the loss", what, err)
				}
				return
			}
			closed := make(chan struct{})
			go func() {
				defer close(closed)
				client.Close()
			}()
			err := testwait.Receive(t, what+", to answer", call.answers)
			terminalRequireClosed(t, call, err, what)
			request.letReturn()
			testwait.Receive(t, "the owner's Close to return", closed)
		})
	}
}
