package bus

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A request the drop ended is sent again only once its connection is back. A request sent again
// while the server still held the one the drop cut off would draw the server's answer to both, and
// the server drops a connection's requests only with that connection. So the retry rule waits for
// the reconnect before it sends (Reconnected, then the helper's own wait for the connection,
// Client.ensureConnWithContext): by then the server has dropped the old connection and every
// request it held for it.
//
// The row is a session consumer's request (requestConfirmed) through the state table's relays
// (newStateRig): the reply hold withholds the request's reply, then drops the connection and
// refuses every reconnect (Cut), which ends the request with the loss. The proxy behind the hold
// withholds every send of the request's subject from then on (Withhold), and the relay nearest the
// server counts them. The retry, as a caller makes it, calls Reconnected with the loss and sends the
// request again when it reports true. While the retry waits for the connection (the client counts
// each such wait), nothing of it has reached the proxy or the server; once the hold lets the
// connection back, the proxy holds back its one send, and once that is let through the retry's
// answer is the reply, from the server's one send.
//
// The control is this row with the waits for the reconnect taken out (Reconnected answering true
// at once, and requestConfirmed sending with no wait for the connection): the send goes out while
// the connection is down, nats.go refuses it (the client keeps no reconnect buffer), and the retry
// answers that refusal and never sends once the connection is back.
func TestARequestTheDropEndedIsSentAgainOnlyOnceItsConnectionIsBack(t *testing.T) {
	t.Parallel()
	rig := newStateRig(t, testnats.URL(t))
	// No shared wait: the parent of the row's own deadline (ownWait), 5 s inside the shared give-up.
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	held := rig.hold.Hold(stateSubject)
	first := make(chan stateAnswer, 1)
	go func() {
		_, err := rig.client.requestConfirmed(ctx, stateSubject, nil)
		first <- stateAnswer{err: err}
	}()
	awaitBefore(t, first, held.Withheld(), "the hold to withhold the request's reply")
	awaitBefore(t, first, held.Flushed(), "the hold to forward the PONG of the request's flush")
	rig.hold.Cut()
	defer rig.hold.Restore()
	lost := testwait.Receive(t, "the answer of the request the drop ended", first).err
	if !errors.Is(lost, ErrRequestLostWithConnection) {
		t.Fatalf("the request the drop ended answered %v, want ErrRequestLostWithConnection", lost)
	}

	rig.sends.Arm(0)
	send := rig.proxy.Withhold(stateSubject, "")
	defer send.Release()
	waits := rig.client.reconnectWaits.Load()
	again := make(chan stateAnswer, 1)
	go func() {
		if !Reconnected(ctx, lost) {
			again <- stateAnswer{err: fmt.Errorf("Reconnected reported false for %w", lost)}
			return
		}
		reply, err := rig.client.requestConfirmed(ctx, stateSubject, nil)
		if err != nil {
			again <- stateAnswer{err: err}
			return
		}
		again <- stateAnswer{value: reply.Data}
	}()
	testwait.Until(t, "the retry to wait for the connection (the last read is the client's count of its waits)", func() (uint64, bool) {
		select {
		case got := <-again:
			t.Fatalf("the retry answered %q, %v while the connection was down, want it waiting for the connection", got.value, got.err)
		default:
		}
		count := rig.client.reconnectWaits.Load()
		return count, count > waits
	})
	select {
	case <-send.Held():
		t.Fatal("the retry's send reached the proxy while the connection was down, before the reconnect")
	default:
	}
	if sent := rig.sends.Sent(); sent != 0 {
		t.Fatalf("the server had %d sends of the retry while the connection was down, want none", sent)
	}

	rig.hold.Restore()
	awaitBefore(t, again, send.Held(), "the retry's send once the connection is back")
	send.Release()
	got := testwait.Receive(t, "the answer of the retry once the connection was back", again)
	if got.err != nil || string(got.value) != stateValue {
		t.Fatalf("the retry answered %q, %v once the connection was back, want the reply, %q", got.value, got.err, stateValue)
	}
	if sent := rig.sends.Sent(); sent != 1 {
		t.Fatalf("the server had %d sends of the retry once the connection was back, want one", sent)
	}
}

// A pull the drop ended is sent again only once its connection is back, for the cost the request's
// row names (TestARequestTheDropEndedIsSentAgainOnlyOnceItsConnectionIsBack), which is a pull's
// most of all: a pull sent again while the server still held the one the drop cut off draws a
// message onto that lost pull, and the message then waits out the consumer's ack wait. A pull the
// drop ended answers ErrSessionPullReconnected, and its caller waits through Reconnected with
// nothing held before it starts a new pull (SessionConsumers.Pull). Pull itself answers an unsent
// loss at once while down. By the reconnect the server has dropped the old connection and the
// pull request it held.
//
// The row pulls an empty session consumer through a reply hold, a proxy and a relay nearest the
// server that counts the sends of the consumer's pull request subject; the stream's owner connects
// to the server directly. Once Next waits for the server, and the relay has had that first pull's
// request, so that none of it is still in flight to be counted as the new pull's, the hold drops
// the connection and refuses every reconnect (Cut), which ends the pull with
// ErrSessionPullReconnected. The proxy withholds every pull request from then on (Withhold), and
// the caller waits through Reconnected before it pulls again. While that caller waits, nothing has
// reached the proxy or the server. Once the hold lets the connection back, the proxy holds back the
// new pull's one request, and once that is let through the server has had that one request.
//
// The control removes only the caller's Reconnected wait. The new Pull then answers an unsent
// loss at once, before any request reaches the proxy, and nothing is sent after reconnect.
func TestAPullTheDropEndedIsSentAgainOnlyOnceItsConnectionIsBack(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	const sessionID = "ses_pull_sent_again"
	name, err := sessionConsumerNameOf(sessionID)
	if err != nil {
		t.Fatalf("the session's consumer name: %v", err)
	}
	next := consumerAPI("MSG.NEXT", name)
	sends := testnats.StartUnansweredRelayOn(t, url, next)
	proxy := testnats.StartProxy(t, sends.URL())
	hold := testnats.StartReplyHold(t, proxy.URL())
	owner, err := ConnectOwningStream([]string{url}, answered(t, WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	consumers, err := ConnectSessionConsumers([]string{hold.URL()}, 0, nil, answered(t)...)
	if err != nil {
		t.Fatalf("connect the session consumers through the relays: %v", err)
	}
	t.Cleanup(consumers.Close)
	// Cleanups run last-registered first, so a held link is let go before the clients close.
	t.Cleanup(proxy.Restore)
	t.Cleanup(hold.Restore)
	waits := newNextWaits()
	consumers.pullClock = waits
	// No shared wait: the parent of the row's own deadline (ownWait), 5 s inside the shared give-up.
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	if _, err := consumers.Ensure(ctx, sessionID, []string{contracts.AgentSubject(contracts.NoProject, sessionID)}, 0); err != nil {
		t.Fatalf("create the session's consumer: %v", err)
	}
	pull, err := consumers.Pull(ctx, sessionID, name)
	if err != nil {
		t.Fatalf("pull the session's consumer: %v", err)
	}
	t.Cleanup(pull.Stop)
	ended := make(chan error, 1)
	go func() {
		_, err := pull.Next(ctx)
		ended <- err
	}()
	testwait.Until(t, "Next to wait for the server", func() (string, bool) {
		select {
		case err := <-ended:
			t.Fatalf("the pull of an empty consumer answered %v before the drop", err)
		case <-waits.waiting:
			return "Next waits", true
		default:
		}
		return "Next does not wait yet", false
	})
	testwait.Until(t, "the relay nearest the server to have had the first pull's request", func() (int, bool) {
		select {
		case err := <-ended:
			t.Fatalf("the pull of an empty consumer answered %v before its request reached the server", err)
		default:
		}
		sent := sends.Sent()
		return sent, sent > 0
	})
	hold.Cut()
	defer hold.Restore()
	lost := testwait.Receive(t, "the end of the pull the drop ended", ended)
	if !errors.Is(lost, ErrSessionPullReconnected) {
		t.Fatalf("the pull the drop ended answered %v, want ErrSessionPullReconnected", lost)
	}

	sends.Arm(0)
	send := proxy.Withhold(next, "")
	defer send.Release()
	reconnectWaits := consumers.client.reconnectWaits.Load()
	type pulled struct {
		pull *SessionPull
		err  error
	}
	again := make(chan pulled, 1)
	go func() {
		if !Reconnected(ctx, lost) {
			again <- pulled{err: fmt.Errorf("Reconnected reported false for %w", lost)}
			return
		}
		pull, err := consumers.Pull(ctx, sessionID, name)
		again <- pulled{pull: pull, err: err}
	}()
	testwait.Until(t, "the new pull to wait for the connection (the last read is the client's count of its waits)", func() (uint64, bool) {
		select {
		case got := <-again:
			t.Fatalf("the new pull answered %v while the connection was down, want it waiting for the connection", got.err)
		default:
		}
		count := consumers.client.reconnectWaits.Load()
		return count, count > reconnectWaits
	})
	select {
	case <-send.Held():
		t.Fatal("the new pull's request reached the proxy while the connection was down, before the reconnect")
	default:
	}
	if sent := sends.Sent(); sent != 0 {
		t.Fatalf("the server had %d pull requests of the new pull while the connection was down, want none", sent)
	}

	hold.Restore()
	testwait.Receive(t, "the new pull's request once the connection is back", send.Held())
	send.Release()
	got := testwait.Receive(t, "the new pull once the connection was back", again)
	if got.err != nil {
		t.Fatalf("the new pull answered %v once the connection was back, want it pulling", got.err)
	}
	t.Cleanup(got.pull.Stop)
	if sent := testwait.Until(t, "the server to have the new pull's request (the last read is the relay's count)", func() (int, bool) {
		sent := sends.Sent()
		return sent, sent > 0
	}); sent != 1 {
		t.Fatalf("the server had %d pull requests of the new pull once the connection was back, want one", sent)
	}
}
