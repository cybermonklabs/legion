package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/agenttoken"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Row 1, in one process: a message to S, whose record binds the agent token that registered it,
// is stored, the shared listener's relay sends it on the token's relay subject, the edge's socket
// forwards it to the session as a msg frame under the sid it subscribed with, carrying the frame's
// headers and its receipt subject, which is the shared listener's receipt of S under that token
// (bus.EdgeSessionReplySubject), the one family the session's connection may publish; the session
// answers done over the socket, the socket publishes it on that subject, and the owner's consumer
// acks the message. Control: the receipt not published; the message stays pending, and the row
// fails naming it.
func TestARelaySocketForwardsAFrameAndPublishesItsReceipt(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t)
	const session = "ses_edge_forward"
	credential := rig.credential(t, relaySocketPerson)
	rig.register(t, credential, session, "epoch-1")
	client := rig.openWith(t, session, credential)
	client.subscribeOwn(session)

	stored, seq := rig.owner.storeEvent(t, contracts.LegacyAgentSubject(session))
	frame := client.next(5 * time.Second)
	if frame.Op != "msg" || frame.sid(t) != 1 || frame.Subject != bus.DeliverSubject(session) {
		t.Fatalf("the socket sent %s, want a msg of sid 1 on %s", frame.raw, bus.DeliverSubject(session))
	}
	if !edgeReceiptOf(frame.Reply, credential.id, session) {
		t.Fatalf("the frame's receipt subject is %q, want the shared listener's receipt of %s under token %s: the session's connection publishes no other", frame.Reply, session, credential.id)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(frame.data(t), &item); err != nil || item.EventID != stored.EventID {
		t.Fatalf("the frame carries %q (%v), want the stored event %s", frame.data(t), err, stored.EventID)
	}
	if got := frame.Headers[relayHeaderSubject]; !slices.Equal(got, []string{contracts.LegacyAgentSubject(session)}) {
		t.Fatalf("the frame's %s header is %q, want the stored subject", relayHeaderSubject, got)
	}

	client.pub(frame.Reply, relayReplyReceived)
	client.pub(frame.Reply, relayReplyDone)
	awaitAcked(t, rig.owner.consumers, session, seq)
}

// A pub on a forwarded frame's receipt subject whose body is no reply word the relay reads
// (received, progress, done, nak) is refused publish_not_granted and published nothing, so a
// client publishes nothing on the receipt family but receipts a word long. Control, in the same
// row: the same subject with done is published, and the owner acks the message.
func TestARelaySocketPublishesOnlyAReceiptsWord(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t)
	const session = "ses_edge_receipt_body"
	credential := rig.credential(t, relaySocketPerson)
	rig.register(t, credential, session, "epoch-1")
	client := rig.openWith(t, session, credential)
	client.subscribeOwn(session)
	_, seq := rig.owner.storeEvent(t, contracts.LegacyAgentSubject(session))
	frame := client.next(5 * time.Second)
	if frame.Op != "msg" {
		t.Fatalf("the socket sent %s, want a msg", frame.raw)
	}
	watcher := testnats.Connect(t, rig.owner.url)
	heard, err := watcher.SubscribeSync(frame.Reply)
	if err != nil {
		t.Fatalf("watch %s: %v", frame.Reply, err)
	}
	if err := watcher.Flush(); err != nil {
		t.Fatalf("flush the watcher: %v", err)
	}
	client.pub(frame.Reply, strings.Repeat("not a receipt ", 4096))
	if got := client.next(5 * time.Second); got.Op != "err" || got.Code != relayErrPublishNotGranted {
		t.Fatalf("a pub of a body that is no reply word was answered %s, want err %s", got.raw, relayErrPublishNotGranted)
	}
	if msg, err := heard.NextMsg(500 * time.Millisecond); err == nil {
		t.Fatalf("the replica published %d bytes on %s, which is no receipt", len(msg.Data), frame.Reply)
	}
	client.pub(frame.Reply, relayReplyDone)
	awaitAcked(t, rig.owner.consumers, session, seq)
}

// Row 2, in one process: a sub to another session's relay subject and to the session's own
// agent-stream control subject is answered subject_not_granted under its sid, and the session's
// connection holds no subscription to either, so a frame published to the other session under the
// same token never reaches this socket; a pub to a receipt of the session the socket never
// forwarded is publish_not_granted, and nothing is published on it. Control: the subject check
// removed; the other session's frame reaches the socket and the row fails naming it.
func TestARelaySocketRefusesASubjectAndAReplyItWasNotGranted(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t)
	const session, other = "ses_edge_refused", "ses_someone_else"
	client, credential := rig.open(t, session)
	conn := rig.sessionConn(t, credential, session)
	held := conn.NumSubscriptions()

	// refused waits for sid's err, and answers whether one came: a sub answered nothing within the
	// wait is one the replica took, which the frame below then shows.
	refused := func(sid int, subject string) bool {
		t.Helper()
		select {
		case frame := <-client.frames:
			if frame.Op != "err" || frame.Code != "subject_not_granted" || frame.sid(t) != int64(sid) {
				t.Fatalf("a sub to %s was answered %s, want err subject_not_granted for sid %d", subject, frame.raw, sid)
			}
			return true
		case <-time.After(listenerWaitBound(t)):
			t.Errorf("a sub to %s was answered nothing in time, want err subject_not_granted for sid %d", subject, sid)
			return false
		}
	}
	client.sub(1, bus.DeliverSubject(other))
	refused(1, bus.DeliverSubject(other))
	client.sub(2, "agentstream."+session+".control")
	refused(2, "agentstream."+session+".control")
	if now := conn.NumSubscriptions(); now != held {
		t.Errorf("the session's connection holds %d subscriptions after two refused subs, want the %d it held before", now, held)
	}
	// The other session's frame under the same token is on the subject a sub of the other session
	// would have taken, so only the socket's subscriptions keep it away.
	publishRelayFrame(t, rig.owner.url, credential, other, natsgo.Header{})
	select {
	case frame := <-client.frames:
		t.Fatalf("the replica subscribed %s's relay subject for this socket: the other session's frame reached it as %s", other, frame.raw)
	case <-time.After(time.Second):
	}
	if t.Failed() {
		return
	}

	watcher := testnats.Connect(t, rig.owner.url)
	never := relayFrameReceipt(t, credential, session)
	heard, err := watcher.SubscribeSync(never)
	if err != nil {
		t.Fatalf("watch %s: %v", never, err)
	}
	if err := watcher.Flush(); err != nil {
		t.Fatalf("flush the watcher: %v", err)
	}
	client.pub(never, relayReplyDone)
	if frame := client.next(5 * time.Second); frame.Op != "err" || frame.Code != "publish_not_granted" || frame.SID != nil {
		t.Fatalf("a pub to a receipt never forwarded was answered %s, want err publish_not_granted naming no sid", frame.raw)
	}
	if msg, err := heard.NextMsg(500 * time.Millisecond); err == nil {
		t.Fatalf("the replica published %q on %s, which it never forwarded", msg.Data, never)
	}
}

// Row 3, in one process: a send to S probes S's relay subject (probeSessionConnection), spelled
// with the token S's record binds, while the socket's connection subscribes it; the probe reads
// connected, since a subscriber that answers nothing reads connected, and the session's client
// receives no probe frame. A message carrying the probe's header with a receipt of S, which only
// the header's filter stops, is not forwarded either. Control: the header's filter removed, the
// second message is forwarded and the row fails naming it. The row's second half is its own
// control: the socket closed, its connection with it, and the same probe reads stopped.
func TestAProbeOfASocketIsNeitherForwardedNorAnswered(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t)
	const probed = "ses_edge_probed"
	client, credential := rig.open(t, probed)
	client.subscribeOwn(probed)
	// The probed session's record binds the socket's token, so it is probed on the token's
	// relay subject.
	bound := session.SessionEntry{SessionID: probed, Edge: edgeBindingOf(credential.caller(time.Now()))}

	prober := rig.owner.harness.client
	logger := logging.NewWithWriter("prober", &bytes.Buffer{})
	if !probeSessionConnection(t.Context(), clock.Real(), prober, probed, bound, logger) {
		t.Fatal("the probe of a session whose socket subscribes its relay subject read stopped, want connected")
	}
	client.none(500*time.Millisecond, "the connection probe")
	publishRelayFrame(t, rig.owner.url, credential, probed, natsgo.Header{bus.ConnectionProbeHeader: []string{"1"}})
	client.none(500*time.Millisecond, "a message carrying the probe's header under a receipt of the session")

	_ = client.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
	waitFor(t, "the replica to drop the socket and its connection, so the probe reads stopped", func() bool {
		return rig.holds(probed) == 0 && !probeSessionConnection(t.Context(), clock.Real(), prober, probed, bound, logger)
	})
}

// Rows 4, 5, 7, 8, 9 and 10, in one process, each on its own socket: what Dispatch answers for the
// socket's token, or the shared listener for its session's edge check, changes, and the socket
// closes with the code the wire gives that case within a second of the first check that reads it.
// A token Dispatch no longer accepts, one whose answer names another token, and the shared
// listener's 401 close 4403 credential_refused; the shared listener's 403 closes 4403
// session_not_bound; an ask that got no answer closes 1013 once the last answer that held the
// socket is agenttoken.AnswerLife old (the rig's clock moved past it). The last two cases are the
// negative controls of all of them: an answer that has not changed, and no answer while the last
// one is still young, keep the socket open. Each row's own control is the check of its case
// removed, and the socket stays open.
func TestAnOpenSocketClosesByTheAnswersOfItsChecks(t *testing.T) {
	// Not parallel: it requires each socket to close within 1 s (closeCode(time.Second)) of the
	// changed answer, and to stay open through quiet windows of 500 ms and 1 s.
	type outcome struct {
		code int
		text string
	}
	refused := outcome{relaySocketCloseRefused, relaySocketReasonRefused}
	for _, row := range []struct {
		name  string
		later func(t *testing.T, rig *relaySocketRig, session string, credential edgeAgentCredential)
		want  *outcome
	}{
		{name: "its token was revoked", want: &refused,
			later: func(_ *testing.T, rig *relaySocketRig, _ string, credential edgeAgentCredential) {
				rig.dispatch.revoke(credential)
			}},
		{name: "its token sees no project", want: &refused,
			later: func(t *testing.T, rig *relaySocketRig, _ string, credential edgeAgentCredential) {
				rig.dispatch.sees(t, credential)
			}},
		{name: "its token became read-only", want: &refused,
			later: func(t *testing.T, rig *relaySocketRig, _ string, credential edgeAgentCredential) {
				rig.dispatch.readOnly(t, credential)
			}},
		{name: "Dispatch names another token for it", want: &refused,
			later: func(t *testing.T, rig *relaySocketRig, _ string, credential edgeAgentCredential) {
				another := credential
				another.id = "tok_another"
				rig.dispatch.live(t, another)
			}},
		{name: "the shared listener refuses its token", want: &refused,
			later: func(_ *testing.T, rig *relaySocketRig, session string, _ edgeAgentCredential) {
				rig.upstream.refuse(session, http.StatusUnauthorized, `{"error":"unauthorized"}`)
			}},
		{name: "the shared listener holds its session bound to another token", want: &outcome{relaySocketCloseRefused, relaySocketReasonNotBound},
			later: func(_ *testing.T, rig *relaySocketRig, session string, _ edgeAgentCredential) {
				rig.upstream.refuse(session, http.StatusForbidden, relaySocketNotBoundBody)
			}},
		{name: "Dispatch gives no answer past the last answer's life", want: &outcome{websocket.CloseTryAgainLater, relaySocketReasonDispatchUnavailable},
			later: func(_ *testing.T, rig *relaySocketRig, _ string, credential edgeAgentCredential) {
				rig.dispatch.stopAnswering(credential)
				rig.clock.advance(agenttoken.AnswerLife)
			}},
		{name: "the shared listener gives no answer past the last answer's life", want: &outcome{websocket.CloseTryAgainLater, relaySocketReasonUpstreamUnavailable},
			later: func(_ *testing.T, rig *relaySocketRig, session string, _ edgeAgentCredential) {
				rig.upstream.refuse(session, http.StatusServiceUnavailable, `{"error":"the bus did not answer"}`)
				rig.clock.advance(agenttoken.AnswerLife)
			}},
		{name: "its answer stands",
			later: func(*testing.T, *relaySocketRig, string, edgeAgentCredential) {}},
		{name: "Dispatch gives no answer within the last answer's life",
			later: func(_ *testing.T, rig *relaySocketRig, _ string, credential edgeAgentCredential) {
				rig.dispatch.stopAnswering(credential)
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newRelaySocketRig(t)
			const session = "ses_edge_checked"
			client, credential := rig.open(t, session)
			client.stillOpen(5*relaySocketTestCheck, "before the answer changed")

			row.later(t, rig, session, credential)
			if row.want == nil {
				client.stillOpen(10*relaySocketTestCheck, "an answer that stands")
				return
			}
			code, text := client.closeCode(time.Second)
			if code != row.want.code || text != row.want.text {
				t.Fatalf("the socket closed %d %q, want %d %q\n%s", code, text, row.want.code, row.want.text, rig.logs.String())
			}
		})
	}
}

// The upgrade's refusals, each with its control: a request of another method at the socket's
// path is answered 404, as every path the edge serves nothing at; an upgrade presenting no token
// is refused 401 by the gate, before the subprotocol's 400, which only serve's own check of the
// caller does; an upgrade of a session the shared listener holds bound to another token is
// refused with the shared listener's own 403 session_not_bound, with its line (control: the token's
// own session opens); a client that offers no envoy-relay.v1 is refused 400; an upgrade whose
// Origin is another host's is refused 403, as a page of another origin would send (control: an
// Origin of the listener's own host opens); a fifth socket of one pair of a token and a session
// is refused 429 (control: the fourth opens); and a socket the listener closes at its stop is
// closed 1012, and an upgrade after the stop is refused 503 by serve.
func TestARelaySocketUpgradeIsRefusedAsTheWireSays(t *testing.T) {
	// Not parallel: it requires each socket the listener's stop closed to show its 1012 close
	// within 2 s (closeCode(2 * time.Second)).
	rig := newRelaySocketRig(t)
	const session, other = "ses_edge_upgrade", "ses_another_tokens"
	credential := rig.credential(t, relaySocketPerson)

	request, err := http.NewRequest(http.MethodPost, rig.server.URL+relaySocketPath(session), nil)
	if err != nil {
		t.Fatalf("make a POST of %s: %v", relaySocketPath(session), err)
	}
	request.Header = upgradeHeader(credential)
	posted, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("POST %s: %v", relaySocketPath(session), err)
	}
	_ = posted.Body.Close()
	if posted.StatusCode != http.StatusNotFound {
		t.Fatalf("POST %s = %d, want 404", relaySocketPath(session), posted.StatusCode)
	}
	if _, response, err := rig.dialAs(t, session, http.Header{}); err == nil || response == nil || response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("an upgrade presenting no token = %v (%s), want 401", err, describeUpgrade(response))
	}

	rig.upstream.refuse(other, http.StatusForbidden, relaySocketNotBoundBody)
	_, response, err := rig.dialAs(t, other, upgradeHeader(credential), relaySubprotocol)
	if err == nil || response == nil || response.StatusCode != http.StatusForbidden {
		t.Fatalf("an upgrade of %s, bound to another token = %v (%s), want 403", other, err, describeUpgrade(response))
	}
	if body := describeUpgrade(response); !strings.Contains(body, "session_not_bound") {
		t.Fatalf("the upgrade of %s was refused %s, want the shared listener's session_not_bound", other, body)
	}
	if logged := rig.logs.String(); !strings.Contains(logged, "edge: the listener it forwards to refused the relay socket's edge check") || !strings.Contains(logged, other) {
		t.Fatalf("the refusal wrote no line naming %s:\n%s", other, logged)
	}

	if _, response, err := rig.dialAs(t, session, upgradeHeader(credential)); err == nil || response == nil || response.StatusCode != http.StatusBadRequest {
		t.Fatalf("an upgrade offering no subprotocol = %v (%s), want 400", err, describeUpgrade(response))
	}

	foreign := upgradeHeader(credential)
	foreign.Set("Origin", "https://elsewhere.example")
	if _, response, err := rig.dialAs(t, session, foreign, relaySubprotocol); err == nil || response == nil || response.StatusCode != http.StatusForbidden {
		t.Fatalf("an upgrade whose Origin is another host's = %v (%s), want 403", err, describeUpgrade(response))
	}
	own := upgradeHeader(credential)
	own.Set("Origin", rig.server.URL)
	first, response, err := rig.dialAs(t, session, own, relaySubprotocol)
	if err != nil {
		t.Fatalf("an upgrade whose Origin is the listener's own host = %v (%s), want it opened", err, describeUpgrade(response))
	}
	open := []*relaySocketClient{first}
	for range relaySocketMaxPerPair - 1 {
		open = append(open, rig.openWith(t, session, credential))
	}
	if _, response, err := rig.dialAs(t, session, upgradeHeader(credential), relaySubprotocol); err == nil || response == nil || response.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("a fifth socket of %s = %v (%s), want 429", session, err, describeUpgrade(response))
	}

	rig.sockets.stop()
	for _, client := range open {
		if code, text := client.closeCode(2 * time.Second); code != websocket.CloseServiceRestart || text != relaySocketReasonStopping {
			t.Fatalf("a socket the listener's stop closed got %d %q, want %d %q", code, text, websocket.CloseServiceRestart, relaySocketReasonStopping)
		}
	}
	if _, response, err := rig.dialAs(t, session, upgradeHeader(credential), relaySubprotocol); err == nil || response == nil || response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("an upgrade after the listener's stop = %v (%s), want 503", err, describeUpgrade(response))
	}
}

// A session that is not one NATS subject token is refused 400 before the upgrade, whatever token
// opens it: its relay subject would be a wildcard or reach under another session's, so a socket of
// the session * would receive every session's relay frames that its connection may subscribe. The
// token of each row is accepted, so only the path's own rule refuses it. Control: the rule
// removed; the socket of * opens, and the row fails naming it.
func TestARelaySocketRefusesASessionThatIsNotOneSubjectToken(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t)
	credential := rig.credential(t, relaySocketPerson)
	for _, session := range []string{"*", ">", "ses_edge.dotted"} {
		t.Run(session, func(t *testing.T) {
			_, response, err := rig.dialAs(t, session, upgradeHeader(credential), relaySubprotocol)
			if err == nil {
				t.Fatalf("the socket of the session %q was opened; want 400 before the upgrade", session)
			}
			if response == nil || response.StatusCode != http.StatusBadRequest {
				t.Fatalf("an upgrade of the session %q = %v (%s), want 400", session, err, describeUpgrade(response))
			}
		})
	}
	// Control of the rule's reach: a session that is one subject token, on the same rig, opens.
	rig.openWith(t, "ses_edge_one_token", credential)
}

// A socket whose client reads nothing, with a data frame's write blocked on it, is closed within
// relaySocketCloseGrace of the close's start: after a revoke, its connection is dropped within one
// check and the grace of Dispatch's answer changing, and the listener's stop returns within the
// grace. A write blocked on such a client holds the connection for up to relaySocketWriteWait, so
// neither the close nor the watch's ping may wait for it. Control: end taking the data writers'
// lock, or the watch writing its ping in line; the socket stays open until the blocked write's 10 s
// run out, and the row fails naming how long it took.
func TestARelaySocketWhoseClientReadsNothingClosesWithinTheGrace(t *testing.T) {
	// Not parallel: it requires the listener's stop to return within 2 s (relaySocketCloseGrace +
	// 1 s) and the socket to drop within 2.2 s of a revoke.
	for _, row := range []struct {
		name  string
		close func(t *testing.T, rig *relaySocketRig, credential edgeAgentCredential)
		// within is how long after close the connection must be dropped.
		within time.Duration
	}{
		{name: "a revoke", within: 2*relaySocketTestCheck + relaySocketCloseGrace + time.Second,
			close: func(_ *testing.T, rig *relaySocketRig, credential edgeAgentCredential) {
				rig.dispatch.revoke(credential)
			}},
		{name: "the listener's stop", within: relaySocketCloseGrace + time.Second,
			close: func(t *testing.T, rig *relaySocketRig, _ edgeAgentCredential) {
				started := time.Now()
				rig.sockets.stop()
				if took := time.Since(started); took > relaySocketCloseGrace+time.Second {
					t.Errorf("the listener's stop took %s with a write blocked on a client that reads nothing, want it within %s", took.Round(time.Millisecond), relaySocketCloseGrace)
				}
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			// Limits that hold every frame, so no slow consumer closes the socket first.
			rig := newRelaySocketRig(t, withPendingLimits(1<<16, 1<<30))
			const session = "ses_edge_reads_nothing"
			credential := rig.credential(t, relaySocketPerson)
			// The client sends its sub and reads nothing from here on, and far more than the
			// connection's buffers hold is published: the socket's write blocks, and the rest wait
			// in its queue.
			_, socket := rig.dialStalled(t, session, credential)
			flood(t, rig.owner.url, credential, session, 60)
			awaitBlockedWrite(t, socket)

			started := time.Now()
			row.close(t, rig, credential)
			if !testwait.Holds(row.within, 10*time.Millisecond, func() bool { return rig.holds(session) == 0 }) {
				t.Fatalf("the socket was still open %s after %s, want it dropped within %s", time.Since(started).Round(time.Millisecond), row.name, row.within)
			}
			t.Logf("the socket was dropped %s after %s", time.Since(started).Round(time.Millisecond), row.name)
		})
	}
}

// A data write that fails - one that ran out its relaySocketWriteWait on a client whose window
// stayed shut - ends the socket and drops its connection at once, though the client goes on
// sending frames that would keep its read deadline from running out. The rig checks once an hour,
// so no check and no ping closes the socket meanwhile, and its limits hold every frame, so no slow
// consumer does. Control: end of code 0 closing nothing; the connection stays as long as the
// client sends, and the row fails naming how long it waited.
func TestARelaySocketWhoseWriteFailsIsDroppedAtOnce(t *testing.T) {
	// Not parallel: it requires the socket to drop within 12 s (relaySocketWriteWait +
	// relaySocketCloseGrace + 1 s) of its write blocking, a write whose own deadline is 10 s.
	rig := newRelaySocketRig(t, withCheckEvery(time.Hour), withPendingLimits(1<<16, 1<<30))
	const session = "ses_edge_write_fails"
	credential := rig.credential(t, relaySocketPerson)
	conn, socket := rig.dialStalled(t, session, credential)
	// The client reads nothing and keeps its read deadline alive: an unsub of a sid it never
	// subscribed is nothing to the socket.
	sending := make(chan struct{})
	t.Cleanup(func() { close(sending) })
	go func() {
		ticker := time.NewTicker(200 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-sending:
				return
			case <-ticker.C:
				if conn.WriteJSON(map[string]any{"op": "unsub", "sid": 99}) != nil {
					return
				}
			}
		}
	}()
	flood(t, rig.owner.url, credential, session, 60)
	awaitBlockedWrite(t, socket)
	blocked := time.Now()
	within := relaySocketWriteWait + relaySocketCloseGrace + time.Second
	if !testwait.Holds(within, 10*time.Millisecond, func() bool { return rig.holds(session) == 0 }) {
		t.Fatalf("the socket was still open %s after its write blocked, want it dropped within %s of the write's deadline", time.Since(blocked).Round(time.Millisecond), relaySocketCloseGrace)
	}
	t.Logf("the socket was dropped %s after its write blocked", time.Since(blocked).Round(time.Millisecond))
}

// A socket whose client reads its frames slower than they come falls past what one socket may
// hold for its client (relaySocketPendingMsgs, relaySocketPendingBytes): the frame that would pass
// them closes the socket 1013 slow_consumer, on which its client opens it again and the shared
// listener's relay sends the frames it held again, since it heard no receipt for them. The row
// holds the socket's pump from writing (its write lock), so every frame the socket takes stays
// held, and raises nats.go's own pending limits on the socket's subscription above the flood, so
// nats.go drops none ahead of the queue: of 80 frames of 512 KiB, the one past the socket's 16 MiB
// closes it, however fast they come. The socket checks its token once an hour, so no ping and no
// read deadline ends it first, and the grace its close is written in is raised to an hour
// (withCloseGrace), so no clock decides the row; it waits for the client's read to end, bounded
// only by the test binary's deadline. Control: the socket's own check of what it holds removed
// (enqueue); the replica's budget is far past the flood, so nothing closes the socket, and the row
// fails at the deadline naming the wait.
func TestARelaySocketWhoseSubscriptionFallsBehindClosesSlowConsumer(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t, withCheckEvery(time.Hour), withCloseGrace(time.Hour))
	const session = "ses_edge_slow_consumer"
	credential := rig.credential(t, relaySocketPerson)
	conn, socket := rig.dialStalled(t, session, credential)
	if err := socket.awaitSubscription(t).SetPendingLimits(1<<16, 1<<30); err != nil {
		t.Fatalf("raise the subscription's pending limits: %v", err)
	}
	socket.writeMu.Lock()
	t.Cleanup(sync.OnceFunc(socket.writeMu.Unlock))
	client := startRelaySocketClient(t, conn)
	flood(t, rig.owner.url, credential, session, 80)
	err := testwait.Receive(t, "the socket whose pump is held to end, after 80 frames of 512 KiB came at once", client.closed)
	var closed *websocket.CloseError
	if !errors.As(err, &closed) || closed.Code != websocket.CloseTryAgainLater || closed.Text != relaySocketReasonSlowConsumer {
		heldMsgs, heldBytes := socket.held()
		t.Fatalf("the socket that fell behind ended with %v, want a close %d %q (it holds %d frames, %d bytes)", err, websocket.CloseTryAgainLater, relaySocketReasonSlowConsumer, heldMsgs, heldBytes)
	}
}

// relaySocketFrameWire is about what one flood frame (512 KiB of data, base64 inside its JSON)
// takes on the wire; the order rows below call a control frame behind half of it, or more, one
// that waited for the frame's data.
const relaySocketFrameWire = 700 << 10

// A socket that closes 1013 slow_consumer while a data frame is being written to its client
// writes the close in the middle of that frame, behind one fragment of its data rather than all
// of it: write hands gorilla/websocket each frame in pieces of relaySocketWriteFragment, which it
// sends as fragments of that size, and a control frame may go between two fragments (RFC 6455,
// section 5.4). A close behind all of a frame's data waits as long as the client takes to read it,
// and past relaySocketCloseGrace the connection is dropped with no close frame: a client that
// reads slowly read 1006. The row holds the socket's writer inside its write of the first fragment
// of a frame of 512 KiB (heldWrites), as a client that reads nothing holds it, so that write holds
// the connection's write lock; 2 frames more come, and the second of them closes the socket, which
// holds at most 2. The row waits until the close waits for the connection's write lock
// (awaitControlWriteWaiting), so it is handed the lock the moment the write holding it lets go, and
// only then lets the write through. The writer is held at the gate rather than by a client that
// reads nothing through the least buffers the kernel allows: there a write holds the lock only
// while the kernel blocks it, and a close that came while the writer was between two fragments
// took the free lock at once and waited for it never, so the row waited for it until the test
// binary's deadline. The grace and the write deadline are raised to an hour and the socket checks
// its token once an hour, so no clock decides the row; it reads the order on the wire: the client
// has read less than half the frame (relaySocketFrameWire) when the close comes, and it waits on
// the client's own reads, bounded only by the test binary's deadline. Control: write handing
// gorilla each frame whole (WriteJSON), which writes a frame past twice its buffer as one fragment
// under its connection's write lock, and the frame's empty last fragment after it; the close waits
// for all of the frame's data, which the client reads first, and the row names it.
func TestARelaySocketsCloseGoesBetweenTheFragmentsOfAFrame(t *testing.T) {
	// Not parallel: it reads every goroutine's stack (runtime.Stack in awaitControlWriteWaiting)
	// for a close waiting in WriteControl, which another test's socket would also match.
	held := &heldWrites{}
	rig := newRelaySocketRig(t, withCheckEvery(time.Hour), withPendingLimits(2, 1<<30), withCloseGrace(time.Hour), withWriteWait(time.Hour), withHeldWrites(held))
	const session = "ses_edge_held_writer"
	credential := rig.credential(t, relaySocketPerson)
	conn, counted, socket := rig.dialCounted(t, session, credential)
	// nats.go's own pending limits on the subscription are the socket's 2 frames; a frame counts
	// there until enqueue returns, so they are raised above the 3 frames the row sends, leaving the
	// socket's own limit of 2 the one that closes it.
	if err := socket.awaitSubscription(t).SetPendingLimits(1<<16, 1<<30); err != nil {
		t.Fatalf("raise the subscription's pending limits: %v", err)
	}
	client := startRelaySocketClient(t, conn)
	before := counted.read.Load()
	held.hold(t)
	flood(t, rig.owner.url, credential, session, 1)
	held.waitHeld(t, "the socket's write of the first frame to wait at the gate")
	flood(t, rig.owner.url, credential, session, 2)
	awaitControlWriteWaiting(t, "the socket's close to wait for its connection's write lock")
	held.release()
	err := testwait.Receive(t, "the socket to end, after 2 frames more of 512 KiB came", client.closed)
	if read := counted.read.Load() - before; read >= relaySocketFrameWire/2 {
		t.Fatalf("the client read %d bytes of the first frame before the socket's close, half the frame's %d or more: the close waited for the frame's data being written", read, relaySocketFrameWire)
	}
	var closed *websocket.CloseError
	if !errors.As(err, &closed) || closed.Code != websocket.CloseTryAgainLater || closed.Text != relaySocketReasonSlowConsumer {
		heldMsgs, heldBytes := socket.held()
		t.Fatalf("the client read %v after %d bytes, want the close %d %q in the middle of the first frame (the socket ended %v, holding %d frames, %d bytes)", err, counted.read.Load()-before, websocket.CloseTryAgainLater, relaySocketReasonSlowConsumer, socket.ended.Load(), heldMsgs, heldBytes)
	}
}

// A socket's ping goes between two fragments of the data frame being written to its client,
// behind one fragment of its data rather than all of it, as the close does: the ping is not held
// behind a frame for up to relaySocketWriteWait, past which it would take a client that reads
// slowly for gone. The row holds the socket's writer inside its write of the first fragment of a
// frame of 512 KiB (heldWrites), as a client that reads nothing holds it, so that write holds the
// connection's write lock; it starts a ping (socket.ping), waits until the ping waits for that lock
// (awaitControlWriteWaiting), and only then lets the write through. The writer is held at the gate
// for the reason the close's row gives. The client's ping handler notes how many bytes it had read:
// under half the frame (relaySocketFrameWire). The frame then comes whole, its data intact across
// the fragments and the ping between them. The write deadline is raised to an hour and the socket
// checks its token once an hour, so no clock decides the row; it reads the order on the wire and
// waits on the client's own reads, bounded only by the test binary's deadline. Control: write
// handing gorilla each frame whole (WriteJSON); the ping waits for all of the frame's data, which
// the client reads first, and the row names it.
func TestARelaySocketsPingGoesBetweenTheFragmentsOfAFrame(t *testing.T) {
	// Not parallel: it reads every goroutine's stack (runtime.Stack in awaitControlWriteWaiting)
	// for a ping waiting in WriteControl, which another test's socket would also match.
	held := &heldWrites{}
	rig := newRelaySocketRig(t, withCheckEvery(time.Hour), withPendingLimits(1<<16, 1<<30), withWriteWait(time.Hour), withHeldWrites(held))
	const session = "ses_edge_held_ping"
	credential := rig.credential(t, relaySocketPerson)
	conn, counted, socket := rig.dialCounted(t, session, credential)
	// pinged carries how many bytes the client had read in all when the first ping came, or -1
	// when its read ended first (ended then holds why).
	pinged := make(chan int64, 1)
	conn.SetPingHandler(func(data string) error {
		select {
		case pinged <- counted.read.Load():
		default:
		}
		return conn.WriteControl(websocket.PongMessage, []byte(data), time.Time{})
	})
	messages := make(chan []byte, 1)
	ended := make(chan error, 1)
	go func() {
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				ended <- err
				select {
				case pinged <- -1:
				default:
				}
				return
			}
			select {
			case messages <- data:
			default:
			}
		}
	}()
	before := counted.read.Load()
	held.hold(t)
	flood(t, rig.owner.url, credential, session, 1)
	held.waitHeld(t, "the socket's write of the frame to wait at the gate")
	socket.ping()
	awaitControlWriteWaiting(t, "the socket's ping to wait for its connection's write lock")
	held.release()
	atPing := testwait.Receive(t, "the client's ping handler to run", pinged)
	if atPing < 0 {
		t.Fatalf("the client's read ended before any ping came: %v", <-ended)
	}
	if read := atPing - before; read >= relaySocketFrameWire/2 {
		t.Fatalf("the ping reached the client after %d bytes of the frame, half the frame's %d or more: the ping waited for the frame's data being written", read, relaySocketFrameWire)
	}
	var frame relayFrameRead
	if err := json.Unmarshal(testwait.Receive(t, "the frame the ping went into to come whole", messages), &frame); err != nil {
		t.Fatalf("the frame the ping went into is no JSON frame: %v", err)
	}
	data, err := base64.StdEncoding.DecodeString(frame.Data)
	if frame.Op != "msg" || err != nil || !bytes.Equal(data, bytes.Repeat([]byte("x"), 512<<10)) {
		t.Fatalf("the frame the ping went into came as op %q with %d bytes of data (%v), want the msg frame of 512 KiB of x the row sent", frame.Op, len(data), err)
	}
}

// A frame the NATS client drops ahead of the socket's queue, past nats.go's own pending limits on
// the subscription, closes nothing: the queue is the bound on what a socket holds, and the shared
// listener's relay sends that frame again, since it hears no receipt for it. The row holds the
// queue's lock, so the subscription's goroutine waits in enqueue with the first frame, lowers
// nats.go's limit on the socket's subscription to 2 frames and sends 6: nats.go keeps 2, that one
// among them, and drops 4. Once the lock is let go the client reads the 2 kept, and the socket
// stays open. Control: the socket closing 1013 slow_consumer once its subscription dropped a frame
// (forward reading Subscription.Dropped); the client reads the first frame and then that close,
// and the row fails naming it.
func TestARelaySocketStaysOpenWhenTheNATSClientDropsAFrameAheadOfItsQueue(t *testing.T) {
	// Not parallel: it requires the socket to stay open through a 1 s quiet window
	// (stillOpen(time.Second)) after nats.go dropped frames ahead of its queue.
	rig := newRelaySocketRig(t, withCheckEvery(time.Hour))
	const session, sent = "ses_edge_nats_drops", 6
	client, credential := rig.open(t, session)
	client.subscribeOwn(session)
	socket := rig.openSocket(t, session)
	sub := socket.awaitSubscription(t)
	if err := sub.SetPendingLimits(2, 1<<30); err != nil {
		t.Fatalf("lower the subscription's pending limits: %v", err)
	}
	unlock := sync.OnceFunc(socket.queueMu.Unlock)
	socket.queueMu.Lock()
	defer unlock()
	flood(t, rig.owner.url, credential, session, sent)
	var kept, dropped int
	accounted := testwait.Holds(5*time.Second, 10*time.Millisecond, func() bool {
		kept, _, _ = sub.Pending()
		dropped, _ = sub.Dropped()
		return kept+dropped == sent
	})
	unlock()
	if !accounted || dropped == 0 {
		t.Fatalf("nats.go kept %d and dropped %d of the %d frames sent, want all %d accounted for and some dropped", kept, dropped, sent, sent)
	}
	t.Logf("nats.go kept %d and dropped %d of the %d frames sent", kept, dropped, sent)
	for i := range kept {
		if frame := client.next(5 * time.Second); frame.Op != "msg" {
			t.Fatalf("frame %d of the %d nats.go kept reached the client as %s, want a msg", i+1, kept, frame.raw)
		}
	}
	client.stillOpen(time.Second, "frames nats.go dropped ahead of the queue")
}

// What a replica's sockets hold for their clients together stays within its budget
// (relaySocketReplicaPendingBytes; here 8 MiB), whatever each socket may hold alone: four clients
// that read nothing are each sent 20 frames of 512 KiB at once, 10 MiB each and 40 MiB in all, and
// the frame that would take the replica past the budget closes its socket 1013 slow_consumer. Each
// socket's pump is held from writing (its write lock, which the row holds), so every frame a
// socket takes stays counted and none is written ahead of the close; each socket alone is sent
// more than the budget, so each closes, and its client reads the close first. The replica's count
// of the bytes held never passes the budget, and once the pumps are let go it is 0 again. Each
// socket's pair has its NATS connection of its own, which nats-server lets queue up to 64 MiB
// (max_pending) before it cuts it as a slow consumer, so the 10 MiB of each stay inside that.
// Control: the budget's check removed; the count passes the budget, and the row fails naming it.
func TestARelaySocketsReplicaHoldsNoMoreThanItsBudget(t *testing.T) {
	t.Parallel()
	const budget, frames = 8 << 20, 20
	rig := newRelaySocketRig(t, withCheckEvery(time.Hour), withPendingLimits(1<<16, 1<<30), withReplicaBudget(budget))
	sessions := []string{"ses_edge_budget_a", "ses_edge_budget_b", "ses_edge_budget_c", "ses_edge_budget_d"}
	credentials := make([]edgeAgentCredential, len(sessions))
	conns := make([]*websocket.Conn, len(sessions))
	sockets := make([]*relaySocket, len(sessions))
	unlocks := make([]func(), len(sessions))
	for i, session := range sessions {
		credentials[i] = rig.credential(t, relaySocketPerson)
		conns[i], sockets[i] = rig.dialStalled(t, session, credentials[i])
		sockets[i].writeMu.Lock()
		unlocks[i] = sync.OnceFunc(sockets[i].writeMu.Unlock)
		t.Cleanup(unlocks[i])
	}
	var most atomic.Int64
	watching := make(chan struct{})
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		for {
			if held := rig.sockets.buffered.Load(); held > most.Load() {
				most.Store(held)
			}
			select {
			case <-watching:
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
	stopWatching := sync.OnceFunc(func() {
		close(watching)
		<-watched
	})
	t.Cleanup(stopWatching)
	for i, session := range sessions {
		flood(t, rig.owner.url, credentials[i], session, frames)
	}
	// Each socket has either taken every frame sent to it or closed.
	testwait.Eventually(t, "each socket to take every frame sent to it or close", func() bool {
		for _, socket := range sockets {
			if held, _ := socket.held(); !socket.ended.Load() && held != frames {
				return false
			}
		}
		return true
	})
	stopWatching()
	if most.Load() > budget {
		t.Fatalf("the replica's sockets held %d bytes at once, past its budget of %d", most.Load(), budget)
	}
	for i, socket := range sockets {
		if !socket.ended.Load() {
			held, bytes := socket.held()
			t.Fatalf("the socket of %s holds %d frames, %d bytes, and is open, though it alone was sent %d frames of 512 KiB past the replica's budget of %d", sessions[i], held, bytes, frames, budget)
		}
		_ = conns[i].SetReadDeadline(time.Now().Add(listenerWaitBound(t)))
		_, _, err := conns[i].ReadMessage()
		var closed *websocket.CloseError
		if !errors.As(err, &closed) || closed.Code != websocket.CloseTryAgainLater || closed.Text != relaySocketReasonSlowConsumer {
			t.Fatalf("the client of %s read %v first, want the close %d %q", sessions[i], err, websocket.CloseTryAgainLater, relaySocketReasonSlowConsumer)
		}
	}
	for _, unlock := range unlocks {
		unlock()
	}
	testwait.Eventually(t, "the replica's count of the bytes its sockets hold to be 0 once their pumps are let go", func() bool {
		return rig.sockets.buffered.Load() == 0
	})
	t.Logf("the replica held at most %d of its %d bytes; %d of %d sockets closed %s", most.Load(), budget, len(sockets), len(sessions), relaySocketReasonSlowConsumer)
}

// A replica holds at most its cap of sockets, of every session: the next upgrade is refused 503,
// on which its client opens it on another replica. Control: once a socket closes, the same upgrade
// opens.
func TestARelaySocketPastTheListenersCapIsRefused503(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t, withMaxSockets(2))
	first, _ := rig.open(t, "ses_edge_cap_a")
	rig.open(t, "ses_edge_cap_b")
	const third = "ses_edge_cap_c"
	credential := rig.credential(t, relaySocketPerson)
	if _, response, err := rig.dialAs(t, third, upgradeHeader(credential), relaySubprotocol); err == nil || response == nil || response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("a socket past the replica's cap of 2 = %v (%s), want 503", err, describeUpgrade(response))
	}
	if err := first.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second)); err != nil {
		t.Fatalf("close the first socket: %v", err)
	}
	if !testwait.Holds(listenerWaitBound(t), 10*time.Millisecond, func() bool { return rig.holds("ses_edge_cap_a") == 0 }) {
		t.Fatal("the replica still holds the first socket the time this package gives a wait after its client closed it")
	}
	rig.openWith(t, third, credential)
}

// A binary frame closes the socket 1003 text_frames_only: the wire is text frames of JSON.
// Control: the binary frame's branch removed; the socket stays open, and the row fails naming it.
func TestARelaySocketClosesOnABinaryFrame(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t)
	const session = "ses_edge_binary"
	client, _ := rig.open(t, session)
	client.subscribeOwn(session)
	client.sendRaw(websocket.BinaryMessage, []byte(`{"op":"unsub","sid":1}`))
	if code, text := client.closeCode(5 * time.Second); code != websocket.CloseUnsupportedData || text != relaySocketReasonTextOnly {
		t.Fatalf("a binary frame closed the socket %d %q, want %d %q", code, text, websocket.CloseUnsupportedData, relaySocketReasonTextOnly)
	}
}

// A socket whose subscription its connection lost closes 1013 nats_unavailable at its next check,
// on which its client opens it again after 5 s, on whichever replica answers. Control: the
// subscription's check removed; the socket stays open, and the row fails naming it.
func TestARelaySocketClosesWhenItsSubscriptionIsLost(t *testing.T) {
	// Not parallel: it requires the socket to close within 2 s (closeCode(2 * time.Second)) of
	// its NATS connection's close, its check running every 100 ms (relaySocketTestCheck).
	rig := newRelaySocketRig(t)
	const session = "ses_edge_lost_subscription"
	client, credential := rig.open(t, session)
	client.subscribeOwn(session)
	rig.sessionConn(t, credential, session).Close()
	if code, text := client.closeCode(2 * time.Second); code != websocket.CloseTryAgainLater || text != relaySocketReasonNATSUnavailable {
		t.Fatalf("a socket whose subscription was lost closed %d %q, want %d %q", code, text, websocket.CloseTryAgainLater, relaySocketReasonNATSUnavailable)
	}
}

// An open socket asks Dispatch again once the answer that holds it open reaches
// agenttoken.AnswerLife, not at its next check, which here is an hour away, and closes 1013
// dispatch_unavailable when Dispatch then gives no answer: its client comes back after 5 s rather
// than discards a token that may be live. The socket reads an answer's age on the rig's clock,
// which stands 2 s short of an answer's life past the real one, so the answer the gate admitted
// each socket on ages 2 s after its open. Control, in the same row: a second socket, whose token
// Dispatch goes on answering, is held open by the answer that ask brings, through two of those
// ages.
func TestAnOpenSocketAsksAgainWhenItsAnswerAges(t *testing.T) {
	// Not parallel: it requires the socket to close within 5 s of its open (closeCode(5 *
	// time.Second)), and the other to stay open through a quiet window of 5 s.
	rig := newRelaySocketRig(t, withCheckEvery(time.Hour))
	rig.clock.advance(agenttoken.AnswerLife - 2*time.Second)
	aging, credential := rig.open(t, "ses_edge_aging")
	kept, _ := rig.open(t, "ses_edge_aging_kept")
	rig.dispatch.stopAnswering(credential)
	if code, text := aging.closeCode(5 * time.Second); code != websocket.CloseTryAgainLater || text != relaySocketReasonDispatchUnavailable {
		t.Fatalf("the socket whose answer aged closed %d %q, want %d %q\n%s", code, text, websocket.CloseTryAgainLater, relaySocketReasonDispatchUnavailable, rig.logs.String())
	}
	kept.stillOpen(5*time.Second, "a socket whose token Dispatch answers each time its answer ages")
}

// A socket the listener closes drops its connection as soon as the client answers the close
// frame, not when relaySocketCloseGrace runs out: a client that reopens once its connection ends
// (Bun's WebSocket fires close only then) reopens at once. Two closes the listener begins, each on
// its own socket: a 4403 the check writes (the token revoked) and a 1003 the reader writes (a
// binary frame). The client answers the close as gorilla/websocket does, and the row times the end
// of the connection from the close frame. Control: the reader leaving the connection to end's
// grace once end has run (read's conn.Close removed); each case's connection ends a whole grace
// after the close, and the row fails naming how long.
func TestARelaySocketDropsItsConnectionWhenTheClientAnswersTheClose(t *testing.T) {
	// Not parallel: it requires the connection to end within 250 ms (relaySocketCloseGrace/4) of
	// the client's answer to the close.
	for _, row := range []struct {
		name  string
		close func(rig *relaySocketRig, client *relaySocketClient, credential edgeAgentCredential)
		code  int
		text  string
	}{
		{name: "a 4403 the check writes", code: relaySocketCloseRefused, text: relaySocketReasonRefused,
			close: func(rig *relaySocketRig, _ *relaySocketClient, credential edgeAgentCredential) {
				rig.dispatch.revoke(credential)
			}},
		{name: "a 1003 the reader writes", code: websocket.CloseUnsupportedData, text: relaySocketReasonTextOnly,
			close: func(_ *relaySocketRig, client *relaySocketClient, _ edgeAgentCredential) {
				client.sendRaw(websocket.BinaryMessage, []byte(`{"op":"unsub","sid":1}`))
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newRelaySocketRig(t)
			client, credential := rig.open(t, "ses_edge_close_answered")
			row.close(rig, client, credential)
			if code, text := client.closeCode(5 * time.Second); code != row.code || text != row.text {
				t.Fatalf("the socket closed %d %q, want %d %q", code, text, row.code, row.text)
			}
			closed := time.Now()
			raw := client.conn.NetConn()
			if err := raw.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
				t.Fatalf("set the read deadline: %v", err)
			}
			_, err := raw.Read(make([]byte, 1))
			ended := time.Since(closed)
			if !errors.Is(err, io.EOF) {
				t.Fatalf("the connection after the answered close read %v, want the listener's end of it (EOF)", err)
			}
			if ended > relaySocketCloseGrace/4 {
				t.Fatalf("the connection ended %s after the answered close, want it dropped at the client's answer, well inside the %s grace", ended.Round(time.Millisecond), relaySocketCloseGrace)
			}
			t.Logf("the connection ended %s after the answered close", ended.Round(time.Millisecond))
		})
	}
}

// A client that reads promptly keeps its socket however large the session's backlog: the shared
// listener's relay holds at most relayEdgeInFlight of an edge-bound session's frames in flight
// (its consumer's MaxAckPending, sessionDelivery.maxAckPendingOf), within the socket's own limit
// of frames (relaySocketPendingMsgs), so a restart at the ack floor with a backlog past that limit
// waiting sends it as fast as the client answers it. The backlog is stored while no socket
// subscribes, and the session's next registration restarts the relay at the floor. Control: the
// edge-bound session's consumer given bus.SessionConsumerMaxAckPending (maxAckPendingOf answering
// 0); the row's wait for the window in flight finds the whole backlog there, and the restart sends
// more at once than the socket holds, which closes it 1013 slow_consumer.
func TestARelaySocketOfAPromptClientTakesABacklogPastItsPendingLimits(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t, withCheckEvery(time.Hour))
	const session = "ses_edge_backlog"
	backlog := relaySocketPendingMsgs + 100
	credential := rig.credential(t, relaySocketPerson)
	rig.register(t, credential, session, "epoch-1")
	stored := map[string]bool{}
	for range backlog {
		item, _ := rig.owner.storeEvent(t, contracts.LegacyAgentSubject(session))
		stored[item.EventID] = true
	}
	client := rig.openWith(t, session, credential)
	client.subscribeOwn(session)
	// The relay sent the first relayEdgeInFlight frames to no socket, and the registration below
	// restarts it at the floor, which deletes the consumer holding them and creates it again, so
	// the row waits for that many in flight and then for the consumer's stored state
	// (awaitSessionConsumerStored).
	awaitAckState(t, rig.owner.consumers, session, relayEdgeInFlight, 0)
	awaitSessionConsumerStored(t, rig.owner.harness.client.Conn, session)
	rig.register(t, credential, session, "epoch-2")
	seen := map[string]bool{}
	deadline := time.After(listenerWaitBound(t))
	for len(seen) < backlog {
		select {
		case frame := <-client.frames:
			if frame.Op != "msg" {
				t.Fatalf("the socket sent %s after %d of %d frames, want only msg frames", frame.raw, len(seen), backlog)
			}
			var item contracts.Envelope
			if err := json.Unmarshal(frame.data(t), &item); err != nil || !stored[item.EventID] {
				t.Fatalf("the socket sent %q (%v), which is none of the stored backlog", frame.data(t), err)
			}
			seen[item.EventID] = true
			client.pub(frame.Reply, relayReplyDone)
		case err := <-client.closed:
			t.Fatalf("the socket of a prompt client closed after %d of %d frames: %v\n%s", len(seen), backlog, err, rig.logs.String())
		case <-deadline:
			t.Fatalf("the socket of a prompt client was sent %d of %d frames within the time this package gives a wait", len(seen), backlog)
		}
	}
	client.stillOpen(time.Second, "after the backlog")
}

// A frame over 1 MiB closes the socket 1009 (control: a frame just under the bound is read and
// answered).
func TestARelaySocketClosesOnAFrameOverItsReadLimit(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t)
	const session = "ses_edge_oversized"
	client, _ := rig.open(t, session)
	// A pub of a reply never forwarded, padded to just under the bound, is read and refused.
	padding := strings.Repeat("a", relaySocketReadLimit-200)
	client.send(map[string]any{"op": "pub", "subject": "_INBOX.padded", "data": "", "padding": padding})
	if frame := client.next(5 * time.Second); frame.Code != "publish_not_granted" {
		t.Fatalf("a frame under the bound was answered %s, want it read and refused publish_not_granted", frame.raw)
	}
	client.send(map[string]any{"op": "pub", "subject": "_INBOX.padded", "data": "", "padding": padding + strings.Repeat("a", 400)})
	if code, _ := client.closeCode(5 * time.Second); code != websocket.CloseMessageTooBig {
		t.Fatalf("a frame over the bound closed the socket %d, want %d", code, websocket.CloseMessageTooBig)
	}
}

// A frame the socket cannot read as the wire's - one that is not JSON, one of an unknown op, a sub or
// unsub that names no sid, and a sub of a sid the socket already holds - is answered the err frame
// bad_frame, and the socket is closed 1008 with reason bad_frame. Each row reads the err frame only
// once the client's reader has read the close behind it (closeQueued), the state load puts a run
// in, where a read that took the close first would miss the frame that came before it. Its waits
// for the close, the frame and the close's code set no span of their own: each ends on its fact or
// 30 s before the test binary's deadline (testwait), so a loaded machine slows the row and does not
// fail it. Control: a well-formed sub on the same rig is taken and closes nothing.
func TestARelaySocketClosesOnAFrameItCannotRead(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t)
	const session = "ses_edge_bad_frames"
	for _, row := range []struct {
		name   string
		before []string
		frame  string
	}{
		{name: "not JSON", frame: `not json`},
		{name: "an unknown op", frame: `{"op":"publish","subject":"x"}`},
		{name: "a sub naming no sid", frame: `{"op":"sub","subject":"` + bus.DeliverSubject(session) + `"}`},
		{name: "an unsub naming no sid", frame: `{"op":"unsub"}`},
		{name: "a sub of a sid held", before: []string{`{"op":"sub","sid":1,"subject":"` + bus.DeliverSubject(session) + `"}`},
			frame: `{"op":"sub","sid":1,"subject":"` + bus.DeliverSubject(session) + `"}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			client, _ := rig.open(t, session)
			for _, frame := range append(row.before, row.frame) {
				client.sendRaw(websocket.TextMessage, []byte(frame))
			}
			client.closeQueued()
			bound := testwait.Remaining(t, 30*time.Second)
			if frame := client.next(bound); frame.Op != "err" || frame.Code != relayErrBadFrame {
				t.Fatalf("%s was answered %s, want err %s", row.frame, frame.raw, relayErrBadFrame)
			}
			if code, text := client.closeCode(bound); code != websocket.ClosePolicyViolation || text != relayErrBadFrame {
				t.Fatalf("%s closed the socket %d %q, want %d %q", row.frame, code, text, websocket.ClosePolicyViolation, relayErrBadFrame)
			}
		})
	}
	client, _ := rig.open(t, session)
	client.sub(1, bus.DeliverSubject(session))
	client.ping()
	select {
	case <-client.pongs:
	case err := <-client.closed:
		t.Fatalf("a well-formed sub closed the socket: %v", err)
	case <-time.After(listenerWaitBound(t)):
		t.Fatal("no pong within the time this package gives a wait, after a well-formed sub")
	}
}

// A socket holds one subscription: a second sub of its relay subject, under another sid, is
// answered that sid's err subscription_limit and takes no subscription, so every frame reaches the
// client once; the socket stays open and goes on forwarding under the sid it holds. Control: the
// first sub is taken.
func TestARelaySocketRefusesASubscriptionPastItsLimit(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t)
	const session = "ses_edge_many_subs"
	client, credential := rig.open(t, session)
	conn := rig.sessionConn(t, credential, session)
	held := conn.NumSubscriptions()
	client.sub(1, bus.DeliverSubject(session))
	client.sub(2, bus.DeliverSubject(session))
	frame := client.next(5 * time.Second)
	if frame.Op != "err" || frame.Code != relayErrSubscriptionLimit || frame.sid(t) != 2 {
		t.Fatalf("a second sub was answered %s, want err %s for sid 2", frame.raw, relayErrSubscriptionLimit)
	}
	if now := conn.NumSubscriptions(); now != held+1 {
		t.Fatalf("the session's connection holds %d subscriptions for the socket, want the one it took", now-held)
	}
	publishRelayFrame(t, rig.owner.url, credential, session, natsgo.Header{})
	if got := client.next(5 * time.Second); got.Op != "msg" || got.sid(t) != 1 {
		t.Fatalf("the socket sent %s, want a msg under sid 1", got.raw)
	}
	client.none(time.Second, "a frame sent once")
	client.stillOpen(time.Second, "a sub past the limit")
}

// Frames are handled in order: a socket's frames are read one at a time, and a sub is handled
// whole - its subscribe and the flush that makes the server hold it - before the next frame is
// read. The session's connection reaches NATS over a link with a 400 ms round trip, so a subscribe
// takes that long to be held. The row sends a sub of its own relay subject and, at once, a sub of
// another session's: the second's err is written only once the first is held, so a message
// published the moment that err arrives reaches the socket. Control: each frame handled on a
// goroutine of its own; the err arrives before the subscribe is held, the message is lost, and the
// row fails naming it.
func TestARelaySocketHandlesASubWholeBeforeItReadsTheNextFrame(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t, withSocketNATSLatency(400*time.Millisecond))
	const session = "ses_edge_in_order"
	client, credential := rig.open(t, session)
	client.sub(1, bus.DeliverSubject(session))
	client.sub(2, bus.DeliverSubject("ses_someone_else"))
	if frame := client.next(5 * time.Second); frame.Code != "subject_not_granted" || frame.sid(t) != 2 {
		t.Fatalf("the second sub was answered %s, want err subject_not_granted for sid 2", frame.raw)
	}
	sent := publishRelayFrame(t, rig.owner.url, credential, session, natsgo.Header{})
	select {
	case frame := <-client.frames:
		if frame.Op != "msg" || frame.sid(t) != 1 || frame.Reply != sent.Reply {
			t.Fatalf("the message published once the second sub was answered reached the socket as %s, want the msg %s under sid 1", frame.raw, sent.Reply)
		}
	case <-time.After(listenerWaitBound(t)):
		t.Fatalf("the message %s published once the second sub was answered never reached the socket: the second sub was answered before the first's subscribe was held", sent.Reply)
	}
}

// Row 10: the client's flush() is a ping, answered on the socket's one
// reader only after every frame read before it is handled, so a ping sent right after a sub gets
// its pong only once that sub's subscribe is held, and a message published the moment the pong
// arrives reaches the socket. The session's connection has a 400 ms round trip, as above. Control:
// a ping handler that answers at once, off the reader; the pong precedes the subscribe, the
// message is lost, and the row fails naming it.
func TestAPingAfterASubIsAnsweredAfterTheSubscribe(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t, withSocketNATSLatency(400*time.Millisecond))
	const session = "ses_edge_flush"
	client, credential := rig.open(t, session)
	client.sub(1, bus.DeliverSubject(session))
	client.ping()
	select {
	case <-client.pongs:
	case <-time.After(listenerWaitBound(t)):
		t.Fatal("no pong within the time this package gives a wait, after the ping")
	}
	sent := publishRelayFrame(t, rig.owner.url, credential, session, natsgo.Header{})
	select {
	case frame := <-client.frames:
		if frame.Op != "msg" || frame.Reply != sent.Reply {
			t.Fatalf("the socket sent %s, want the msg %s published the moment the pong arrived", frame.raw, sent.Reply)
		}
	case <-time.After(listenerWaitBound(t)):
		t.Fatalf("the message %s published the moment the pong arrived never reached the socket: the pong came before the subscribe was held", sent.Reply)
	}
}

// Headers: msg.headers is always present, a JSON object mapping each header name as
// NATS carries it, its case kept, to every one of its values in order, and the relay's
// Envoy-Subject alone when the message carries no header of its own. Control: the headers read one
// value per name (Header.Get); the repeated values are lost and the row fails naming them.
func TestARelaySocketCarriesEveryValueOfAHeaderInOrder(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t)
	const session = "ses_edge_headers"
	client, credential := rig.open(t, session)
	client.sub(7, bus.DeliverSubject(session))
	client.ping()
	<-client.pongs

	want := natsgo.Header{"X-Repeated": {"first", "second", "third"}, "lower-case-Name": {"kept"}}
	publishRelayFrame(t, rig.owner.url, credential, session, want)
	frame := client.next(5 * time.Second)
	if len(frame.Headers) != len(want) {
		t.Fatalf("the frame carries the headers %v, want exactly %v", frame.Headers, want)
	}
	for name, values := range want {
		if got := frame.Headers[name]; !slices.Equal(got, values) {
			t.Fatalf("the frame carries %s: %q, want %q in that order (all of %s)", name, got, values, frame.raw)
		}
	}

	bare := publishRelayFrame(t, rig.owner.url, credential, session, nil)
	frame = client.next(5 * time.Second)
	if subjects := frame.Headers[relayHeaderSubject]; len(frame.Headers) != 1 || !slices.Equal(subjects, bare.Header.Values(relayHeaderSubject)) {
		t.Fatalf("a frame of a message carrying only the relay's header is %s, want exactly %s %v", frame.raw, relayHeaderSubject, bare.Header.Values(relayHeaderSubject))
	}
}

// Row 9: a shared listener answers the relay socket's path 404 (relaySocketNotServed), an upgrade
// included, through the same /v1 a deployment mounts. Control: the same path on the edge rig is
// upgraded.
func TestANonEdgeListenerServesNoRelaySocket(t *testing.T) {
	t.Parallel()
	routes := http.NewServeMux()
	logger := logging.NewWithWriter("not-edge", &bytes.Buffer{})
	registerV1Routes(routes, &listenerDeps{delivery: allPublicDelivery()}, "not-edge", logger)
	server := httptest.NewServer(apiAuth(listenerAPIAuth{logger: logger}, routes))
	t.Cleanup(server.Close)
	const session = "ses_not_on_an_edge"

	plain, err := http.Get(server.URL + relaySocketPath(session))
	if err != nil {
		t.Fatalf("GET %s: %v", relaySocketPath(session), err)
	}
	_ = plain.Body.Close()
	if plain.StatusCode != http.StatusNotFound {
		t.Fatalf("GET %s on a listener that is not an edge = %d, want 404", relaySocketPath(session), plain.StatusCode)
	}
	dialer := websocket.Dialer{Subprotocols: []string{relaySubprotocol}, HandshakeTimeout: 5 * time.Second}
	if _, response, err := dialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+relaySocketPath(session), nil); err == nil || response == nil || response.StatusCode != http.StatusNotFound {
		t.Fatalf("an upgrade of %s on a listener that is not an edge = %v (%s), want 404", relaySocketPath(session), err, describeUpgrade(response))
	}

	rig := newRelaySocketRig(t)
	rig.open(t, session)
}
