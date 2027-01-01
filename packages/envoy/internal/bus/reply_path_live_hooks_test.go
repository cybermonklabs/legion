//go:build testhooks

package bus

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestARedialedConnectionUnderARefusingGrantReadsRefused(t *testing.T) {
	t.Parallel()
	server, seed, regrant := replyPathServer(t)
	held := make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	t.Cleanup(release)
	rp := dialReplyPathAs(t, server.URL(), seed, WithReplyPathHooks(ReplyPathHooks{RefusalsHeld: held}))
	requireConfirmed(t, rp, "once DialReplyPath returned")

	regrant(false)
	closed := rp.client.Connection()
	closed.Close()
	status := testwait.UntilChanged(t, "the redialed connection's first confirmation to settle", func() (ReplyPathStatus, bool, <-chan struct{}) {
		changed := rp.ConnectionChanged()
		redialed := rp.client.Connection() != closed
		status := rp.Status()
		return status, redialed && status.Up && (status.State == ReplyConfirmed || status.State == ReplyRefused), changed
	})
	if status.State != ReplyRefused || !isRefused(status.Settled) || rp.Connected() {
		t.Fatalf("while the refusal callbacks are held, the redialed connection under a grant without the inbox reads %+v, fence %t; want ReplyRefused, RefusedOutcome and the fence shut from the probe's own record", status, rp.Connected())
	}
	release()
	if status := rp.Status(); !isRefused(status.Settled) || rp.Connected() {
		t.Fatalf("after the held refusals were applied the reply path reads %+v, fence %t; want RefusedOutcome and the fence shut", status, rp.Connected())
	}
}

// TestAnInboxTheServersRefusalWouldQuoteIsRefusedBeforeAnyDial dials the reply path under a grant
// without the inbox's row, with every refusal callback held, for the inboxes of three machine ids.
// The server names a refused subscription with %q, and nats.go compares that text with the
// subscription's subject as it is, so the probe of an inbox that strconv.Quote changes, by a double
// quote or by a rune it escapes such as U+200B, would never read its refusal from its own record.
// DialReplyPath refuses such an inbox with an error naming it, and the server takes no connection.
// The control, host-1, is dialed and reads its refusal from the probe's own record.
func TestAnInboxTheServersRefusalWouldQuoteIsRefusedBeforeAnyDial(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, machine string
		refused       bool
	}{
		{"a double quote", `host"1`, true},
		{"U+200B, a rune strconv.Quote escapes", "host\u200b1", true},
		{"control: no rune strconv.Quote changes", "host-1", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			inbox := "_INBOX_envoy.dispatch." + ListenerSpelling(row.machine) + ".outbox"
			seed, public := testnats.User(t)
			server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
				Publish:   testnats.GrantRules{Allow: []string{"notifications.>", "$JS.API.>"}},
				Subscribe: testnats.GrantRules{Allow: []string{"notifications.reply-path.unused"}},
			}})
			before := len(server.Connections(t))
			held := make(chan struct{})
			t.Cleanup(func() { close(held) })
			rp, err := DialReplyPath([]string{server.URL()}, inbox, nil, WithEnvironment(testnats.SeedOnly(seed)), WithName(t.Name()),
				WithConnectInBackground(), WithReplyPathHooks(ReplyPathHooks{RefusalsHeld: held}))
			if err == nil {
				t.Cleanup(rp.Close)
			}
			if !row.refused {
				if err != nil {
					t.Fatalf("dial the reply path under inbox %q: %v", inbox, err)
				}
				if status := rp.Status(); !isRefused(status.Settled) || rp.Connected() || status.Ready() {
					t.Fatalf("control: inbox %q under a grant without its row reads %+v, fence %t, ready %t; want RefusedOutcome, the fence shut and not ready", inbox, status, rp.Connected(), status.Ready())
				}
				return
			}
			if err == nil {
				t.Fatalf("DialReplyPath under inbox %q answered no error and reads %+v, fence %t; want it refused before any dial", inbox, rp.Status(), rp.Connected())
			}
			if !strings.Contains(err.Error(), fmt.Sprintf("%q", inbox)) {
				t.Fatalf("DialReplyPath's refusal of inbox %q is %q, want it to name the inbox", inbox, err)
			}
			if after := len(server.Connections(t)); after != before {
				t.Fatalf("DialReplyPath refused inbox %q after the server took %d connections, want none", inbox, after-before)
			}
		})
	}
}

// TestAReconnectWhoseCallbacksLagOpensNoFenceOnTheOldLifesConfirmation reconnects the reply path's
// connection while nats.go's disconnect callback is held, so the reply path still reads the old life
// up and confirmed, and while the connection's drain holds the report of the drop, so the old life
// still reads current, with a window already pinned to that life. The window's send does not go out
// on the reconnected socket: the fence takes the drop's report first and refuses it with
// ErrReplyPathShut, and the stream holds nothing of it. Once the callbacks go on, the new life's
// confirmation is held, and no send goes until that confirmation opens the fence.
func TestAReconnectWhoseCallbacksLagOpensNoFenceOnTheOldLifesConfirmation(t *testing.T) {
	t.Parallel()
	server, seed, _ := replyPathServer(t)
	setStreamAllowsBatches(t, testnats.Connect(t, server.AdminURL), true)
	var armed atomic.Bool
	started, resume := make(chan struct{}), make(chan struct{})
	rp := dialReplyPathAs(t, server.URL(), seed, WithReplyPathHooks(ReplyPathHooks{ConfirmationStarts: func() {
		if armed.CompareAndSwap(true, false) {
			close(started)
			<-resume
		}
	}}))
	confirm := sync.OnceFunc(func() { close(resume) })
	t.Cleanup(confirm)
	requireConfirmed(t, rp, "once DialReplyPath returned")
	pinned := rp.WindowUntil(nil)
	if err := pinned.Probe(publishAcknowledgementTimeout); err != nil {
		t.Fatalf("pin the window to the first life: %v", err)
	}

	conn := rp.client.Connection()
	callbacks := make(chan struct{})
	letCallbacks := sync.OnceFunc(func() { close(callbacks) })
	t.Cleanup(letCallbacks)
	disconnected := conn.Opts.DisconnectedErrCB
	conn.SetDisconnectErrHandler(func(nc *nats.Conn, err error) {
		<-callbacks
		disconnected(nc, err)
	})
	armed.Store(true)
	_, letDrain := reconnectHoldingTheDropReport(t, conn, func() {})
	if status := rp.Status(); !status.Up || status.State != ReplyConfirmed {
		t.Fatalf("control: with the disconnect callback held, the reply path reads %+v, want the old life up and confirmed", status)
	}

	ids := make(chan uint64, 1)
	sent := make(chan (<-chan error), 1)
	go func() {
		ids <- goroutinetest.ID()
		sent <- pinned.PublishAsync(replyPathEnvelope(2))
	}()
	id := testwait.Receive(t, "the id of the goroutine sending on the pinned window", ids)
	var answer <-chan error
	testwait.Until(t, "the pinned window's send to return, or to wait for the drain to take the drop's report", func() (string, bool) {
		select {
		case answer = <-sent:
			return "the send returned", true
		default:
		}
		return "the send has neither returned nor parked in settle", waitsForTheDrain(id)
	})
	letDrain()
	if answer == nil {
		answer = testwait.Receive(t, "the pinned window's send to return once the drain took the drop's report", sent)
	}
	if err := testwait.Receive(t, "the pinned window's send's answer", answer); !errors.Is(err, ErrReplyPathShut) {
		t.Fatalf("the send of the window pinned to the old life, while that life's callbacks lag a reconnect, answered %v; want %v with nothing sent", err, ErrReplyPathShut)
	}
	if held := streamMessages(t, server); held != 0 {
		t.Fatalf("the stream holds %d messages after the send while the old life's callbacks lag, want none", held)
	}

	letCallbacks()
	testwait.Receive(t, "the new life's confirmation to start", started)
	if rp.Connected() {
		t.Fatal("the fence is open while the new life's confirmation is held")
	}
	if err := testwait.Receive(t, "a new window's send while the new life's confirmation is held", rp.WindowUntil(nil).PublishAsync(replyPathEnvelope(3))); !errors.Is(err, ErrReplyPathShut) {
		t.Fatalf("a new window's send while the new life's confirmation is held answered %v, want %v", err, ErrReplyPathShut)
	}
	batch := testwait.Receive(t, "a new window's batch while the new life's confirmation is held", rp.WindowUntil(nil).PublishBatchAsync(t.Context(), AsPublished(internalBatchItems()[:3])).Outcome)
	if !errors.Is(batch.Err, ErrReplyPathShut) || batch.Sent != 0 {
		t.Fatalf("a new window's batch while the new life's confirmation is held = %+v, want %v with nothing sent", batch, ErrReplyPathShut)
	}
	if err := testwait.Receive(t, "the pinned window's send on the new life", pinned.PublishAsync(replyPathEnvelope(4))); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("the send of the window pinned to the old life, once the new life began, answered %v, want %v", err, ErrUnavailable)
	}
	if held := streamMessages(t, server); held != 0 {
		t.Fatalf("the stream holds %d messages while the new life's confirmation is held, want none", held)
	}
	confirm()
	testwait.UntilChanged(t, "the fence to open on the new life's confirmation", func() (struct{}, bool, <-chan struct{}) {
		changed := rp.ConnectionChanged()
		return struct{}{}, rp.Connected(), changed
	})
	sendOnce(t, rp)
	if held := streamMessages(t, server); held != 1 {
		t.Fatalf("the stream holds %d messages once the new life is confirmed and a window sent, want 1", held)
	}
}

func TestDialReplyPathWaitsFiveSecondsAtMostForItsFirstProbe(t *testing.T) {
	t.Parallel()
	server, seed, _ := replyPathServer(t)
	clk := clocktest.New(time.Now())
	began := clk.Now()
	probing, held := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	t.Cleanup(release)
	probe := sync.OnceFunc(func() { close(probing); <-held })
	dialled := make(chan *ReplyPath, 1)
	go func() {
		rp, err := DialReplyPath([]string{server.URL()}, liveInbox, nil, WithEnvironment(testnats.SeedOnly(seed)), WithName(t.Name()),
			WithConnectInBackground(), WithClock(clk), WithReplyPathHooks(ReplyPathHooks{ConfirmationStarts: probe}))
		assert.NoError(t, err)
		dialled <- rp
	}()
	testwait.Receive(t, "the first probe", probing)
	clk.AwaitArmedAt(t, "the end of the dial's wait for its first probe", began.Add(5*time.Second))
	clk.Advance(5 * time.Second)
	rp := testwait.Receive(t, "the dial of the reply path", dialled)
	t.Cleanup(rp.Close)
	t.Cleanup(release)
	require.False(t, rp.Status().EverConfirmed, "the reply path was confirmed while its first probe was held")
}
