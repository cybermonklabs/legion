package bus

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// downSentAnswer is what a downSent row's request answered: the reply's body, and its error.
type downSentAnswer struct {
	reply string
	err   error
}

// String is the answer as a failure text reads it: the reply's body and the error.
func (a downSentAnswer) String() string {
	return fmt.Sprintf("reply %q, error %v", a.reply, a.err)
}

// downSentForm is one way a request is made on a connection it reads down: name names it, downRead
// is the client's seam that reports the form's read of whether the connection is down, and ask makes
// the request under ctx on r's connection, as a request on r's subject that waits for gate to close
// before it sends.
type downSentForm struct {
	name     string
	downRead func(c *Client) *atomic.Pointer[func(down bool)]
	ask      func(ctx context.Context, r *downSentRig, gate <-chan struct{}) (*nats.Msg, error)
}

// downSentForms are the two places a request follows its connection after reading it down: a
// generic watched call (watchedRequest, which every bus JetStream and KV call waits through), whose
// watch beside the call reads the connection (besideWatchRead), and a request without admission
// (RequestOnConnectionWithoutWait, dispatch's lease-held reads), which reads it on its caller before
// the request starts (downReadTaken).
var downSentForms = []downSentForm{
	{
		name:     "watchedRequest",
		downRead: func(c *Client) *atomic.Pointer[func(down bool)] { return &c.besideWatchRead },
		ask: func(ctx context.Context, r *downSentRig, gate <-chan struct{}) (*nats.Msg, error) {
			js, err := JetStreamOn(r.conn)
			if err != nil {
				return nil, err
			}
			return watchedRequest(js.(namedRequests), ctx, func() (*nats.Msg, error) {
				select {
				case <-gate:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				return r.conn.RequestWithContext(ctx, r.subject, nil)
			})
		},
	},
	{
		name:     "RequestOnConnectionWithoutWait",
		downRead: func(c *Client) *atomic.Pointer[func(down bool)] { return &c.downReadTaken },
		ask: func(ctx context.Context, r *downSentRig, gate <-chan struct{}) (*nats.Msg, error) {
			return RequestOnConnectionWithoutWait(ctx, r.client, func(call context.Context) (*nats.Msg, error) {
				select {
				case <-gate:
				case <-call.Done():
					return nil, call.Err()
				}
				return r.conn.RequestWithContext(call, r.subject, nil)
			})
		},
	},
}

// downSentEnd is one sub-row of TestARequestMadeWhileDownAndSentAfterTheReconnectEndsAtTheNextDrop:
// replies says the relay holds the request's send and then lets it through to the responder,
// where otherwise it drops it; failed is how many accepted-socket failed handshakes come between
// the request's down read and the reconnect; and end does what comes once the send is counted.
type downSentEnd struct {
	name    string
	replies bool
	failed  int
	end     func(t *testing.T, r *downSentRig, own context.Context, answers <-chan downSentAnswer, letReply func())
}

// downSentEnds are the sub-rows (a) to (f).
var downSentEnds = []downSentEnd{
	{name: "a reply let through after the send", replies: true, end: downSentReplied},
	{name: "b lost while down", end: func(t *testing.T, r *downSentRig, own context.Context, answers <-chan downSentAnswer, _ func()) {
		r.drop(t, "the drop after the send")
		downSentRequireLost(t, own, answers, r, "the drop after the send")
		downSentRequireDown(t, r)
	}},
	{name: "c lost while the drain holds the drop's report", end: func(t *testing.T, r *downSentRig, own context.Context, answers <-chan downSentAnswer, _ func()) {
		entered, release := downSentHoldDrain(t, r.conn)
		life := followedLife(r.conn)
		r.drop(t, "the drop after the send")
		testwait.Receive(t, "the drain to hold the report of the drop after the send", entered)
		downSentRequireLost(t, own, answers, r, "the drop after the send, its report held by the drain")
		if !lifeCurrent(life) {
			t.Fatal("control: the drain ended the life before the row released it: the loss did not come while the drain lagged")
		}
		release()
		testwait.Receive(t, "the drain to end the life once released", life)
		downSentRequireDown(t, r)
	}},
	{name: "d lost while a reconnect attempt holds nats.go's lock", end: func(t *testing.T, r *downSentRig, own context.Context, answers <-chan downSentAnswer, _ func()) {
		attempts := r.hold.Attempts()
		r.dropUnderHeldReconnect(t)
		downSentRequireLost(t, own, answers, r, "the drop after the send, a reconnect attempt holding nats.go's lock")
		testnats.RequireLockHeld(t, r.conn)
		if got := r.hold.Attempts(); got != attempts+1 {
			t.Fatalf("control: %d handshake attempts reached the hold since the drop, want the one held attempt", got-attempts)
		}
	}},
	{name: "e lost while the client's disconnect callback is held", end: func(t *testing.T, r *downSentRig, own context.Context, answers <-chan downSentAnswer, _ func()) {
		holdCallbacks(t, r.conn)
		r.drop(t, "the drop after the send")
		downSentRequireLost(t, own, answers, r, "the drop after the send, the client's disconnect callback held")
		downSentRequireDown(t, r)
	}},
	{name: "f failed handshakes before the reconnect", replies: true, failed: 2, end: downSentReplied},
}

// downSentReplied lets the held send through to the responder and requires its reply, once the
// request has given no answer while its reply was held.
func downSentReplied(t *testing.T, _ *downSentRig, own context.Context, answers <-chan downSentAnswer, letReply func()) {
	t.Helper()
	downSentNothingYet(t, answers, "the request answered while the relay held its send, before any reply could come")
	letReply()
	got := testwait.Receive(t, "the request's reply once the relay let its send through", answers)
	if got.err != nil || got.reply != downSentReply {
		t.Fatalf("the request read down and sent after the reconnect answered %q, %v once its send reached the responder; want %q, nil", got.reply, got.err, downSentReply)
	}
	if own.Err() != nil {
		t.Fatalf("control: the request's own deadline ended (%v) before its reply", own.Err())
	}
}

// downSentRequireLost reads the request's answer after what, a drop of the connection its send went
// out on, and requires the loss: ErrRequestLostWithConnection, sent (RequestUnsent false), while the
// request's own deadline still runs, with no CONNECTED report from nats.go between the drop and the
// answer.
func downSentRequireLost(t *testing.T, own context.Context, answers <-chan downSentAnswer, r *downSentRig, what string) {
	t.Helper()
	got := testwait.Receive(t, "the request's answer after "+what, answers)
	if !errors.Is(got.err, ErrRequestLostWithConnection) || RequestUnsent(got.err) || own.Err() != nil {
		t.Fatalf("the request read down and sent after the reconnect answered %q, %v after %s, its own deadline ended: %v; want ErrRequestLostWithConnection, sent (RequestUnsent false), at the drop, while its own deadline still runs",
			got.reply, got.err, what, own.Err() != nil)
	}
	downSentNothingYet(t, r.connected, "control: nats.go reported the connection CONNECTED again before the request's answer")
}

// downSentRequireDown fails the row when nats.go reads its connection connected, a read the rig's
// client, which makes no reconnect attempt of its own, answers at once.
func downSentRequireDown(t *testing.T, r *downSentRig) {
	t.Helper()
	if status := r.conn.Status(); status == nats.CONNECTED {
		t.Fatalf("control: the connection reads %s after the loss; want it still down", status)
	}
}

// A request made while its connection is down, which nats.go sends after a reconnect, is answered
// by its reply, or as lost at the next drop of the connection it went out on, never by waiting out
// its own deadline (C9). Main has two places that follow nothing after a down read, and each row runs
// in both forms (downSentForms): a generic watched call (watchedRequest), whose watch beside the
// call returns the empty watch when it reads the connection down, and a request without admission
// (RequestOnConnectionWithoutWait), which sets its watch to the empty watch then. The empty watch
// ends nothing, so a request sent after a reconnect whose reply the next drop lost waits out its
// deadline.
//
// Each sub-row forces one interleaving with the rig of downSentRig, whose client makes no reconnect
// attempt the row does not ask for. The connection is cut, and the drain of its lives has ended the
// life the cut ended. The request starts and waits on a send gate of the row's; the row waits for
// the form's read of the connection, down (besideWatchRead, downReadTaken). Then the row lets the
// connection come back and waits for nats.go's CONNECTED report, opens the send gate, and sees the
// relay count the request's send on the new connection. Then:
//   - (a) the relay held the send; it lets it through and the reply is the answer, with no loss;
//   - (b) the row cuts the connection again: the answer is the loss while the connection is down
//     and the request's deadline runs;
//   - (c) as (b), with the drain of the connection's lives holding the second drop's report
//     (BeforeReportEndsLife): the loss comes while the drain still holds it, and only then does the
//     row release it. The design's first form had the request wait for the drain's turn, so its row
//     read "no answer before the release"; the loss epoch the request follows (§R.1) closes at
//     nats.go's close of the socket, in the hold of its drop, and needs neither the drain nor
//     nats.go's lock (§R.11, C2), so the row requires the stronger order;
//   - (d) the second drop comes as the hold takes the next reconnect attempt's handshake and keeps
//     it, nats.go's lock held through it: the loss comes with the lock still held;
//   - (e) the client's disconnect callback, and every callback of the connection behind it, is held
//     from the second drop on (holdCallbacks): the loss comes all the same;
//   - (f) as (a), with one, then a second, accepted-socket failed handshake between the down read and
//     the reconnect: nats.go closes no socket for a failed attempt, so the request gives no answer
//     during them, and its reply is its answer.
//
// It fails on main in (b) to (e): the empty watches end nothing, and the request answers only at its
// own deadline (ownWait), with its deadline's end. Mutation M1, which gives the generic call no
// early signals and the request without admission main's empty watch, fails them the same way. (a)
// and (f) pass on main and on M1: they are the preservation rows, the reply and the failed
// handshakes that must not end the request.
func TestARequestMadeWhileDownAndSentAfterTheReconnectEndsAtTheNextDrop(t *testing.T) {
	t.Parallel()
	for _, form := range downSentForms {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			for _, row := range downSentEnds {
				t.Run(row.name, func(t *testing.T) {
					t.Parallel()
					subject := "bus.downsent." + form.name + "." + row.name[:1]
					r := newDownSentRig(t, subject)
					replyHeld := make(chan struct{})
					letReply := sync.OnceFunc(func() { close(replyHeld) })
					t.Cleanup(letReply)
					if row.replies {
						r.relay.HoldNext(replyHeld)
					} else {
						r.relay.Arm(1)
					}
					r.dropFirst(t)

					own, cancel := context.WithTimeout(context.Background(), ownWait(t))
					t.Cleanup(cancel)
					reads := make(chan bool, 1)
					read := func(down bool) {
						select {
						case reads <- down:
						default:
						}
					}
					form.downRead(r.client).Store(&read)
					gate := make(chan struct{})
					openGate := sync.OnceFunc(func() { close(gate) })
					answers := make(chan downSentAnswer, 1)
					done := make(chan struct{})
					go func() {
						defer close(done)
						msg, err := form.ask(own, r, gate)
						var reply string
						if msg != nil {
							reply = string(msg.Data)
						}
						answers <- downSentAnswer{reply: reply, err: err}
					}()
					t.Cleanup(func() {
						cancel()
						openGate()
						testwait.Receive(t, "the request's goroutine to finish", done)
					})

					if down := testwait.Receive(t, "the request's read of whether its connection is down", reads); !down {
						t.Fatal("control: the request read its connection up after the cut, so it followed the connection it was sent on")
					}
					for n := 1; n <= row.failed; n++ {
						r.failHandshake(t, n)
						downSentNothingYet(t, answers, "the request answered during the failed handshakes, before its connection came back; want no answer: a failed attempt closes no socket")
					}
					r.reconnect(t)
					downSentNothingYet(t, answers, "the request answered before its send gate opened")
					openGate()
					testwait.Until(t, "the relay to count the request's send on the reconnected connection", func() (int, bool) {
						sent := r.relay.Sent()
						return sent, sent >= 1
					})
					if sent := r.relay.Sent(); sent != 1 {
						t.Fatalf("the relay counted %d sends of the request, want one, on the reconnected connection", sent)
					}
					row.end(t, r, own, answers, letReply)
				})
			}
		})
	}
}
