package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
)

func relayWithNATSGrant(t *testing.T, change func(*natsgrant.Permissions), options ...bus.ConnectOption) (*relaySocketRig, *testnats.Granted, func()) {
	t.Helper()
	const machine = "edge-live-view"
	seed, public := testnats.User(t)
	user := func(change func(*natsgrant.Permissions)) testnats.GrantedUser {
		grant, err := natsgrant.Edge(machine, []string{relaySocketProject})
		if err != nil {
			t.Fatal(err)
		}
		if change != nil {
			change(&grant)
		}
		return testnats.GrantedUser{Public: public, Grant: testnats.Grant{
			Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
			Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
		}}
	}
	hub := testnats.StartGranted(t, user(change))
	return newRelaySocketReplica(t, hub.URL(), relaySocketRigConfig{
		checkEvery: time.Hour,
		connectOptions: append([]bus.ConnectOption{
			bus.WithEnvironment(testnats.SeedOnly(seed)),
			bus.WithInboxPrefix(natsgrant.EdgeInboxPrefix(machine)),
		}, options...),
	}), hub, func() { hub.Regrant(t, user(nil)) }
}

func TestARelaySocketAdvertisesItsLiveViewGrantOnAnAdmittedUpgrade(t *testing.T) {
	t.Parallel()
	const (
		session = "ses_edge_live_view"
		subject = "agentstream.ses_edge_live_view.frames"
		header  = "Envoy-Relay-Live-View"
	)
	for _, row := range []struct {
		name   string
		change func(*natsgrant.Permissions)
		want   []string
		cause  string
	}{
		{name: "granted", want: []string{"true"}},
		{name: "old login", change: func(grant *natsgrant.Permissions) {
			grant.Publish = slices.DeleteFunc(grant.Publish, func(subject string) bool {
				return subject == "$SYS.REQ.USER.INFO" || subject == "agentstream.*.frames"
			})
		}, cause: "login_info_refused"},
		{name: "denied despite allow", change: func(grant *natsgrant.Permissions) {
			grant.PublishDeny = append(grant.PublishDeny, subject)
		}, cause: "publish_not_granted"},
	} {
		t.Run(row.name, func(t *testing.T) {
			busLogs := &logtest.Buffer{}
			rig, _, restoreGrant := relayWithNATSGrant(t, row.change, bus.WithLogger(slog.New(slog.NewTextHandler(busLogs, &slog.HandlerOptions{Level: slog.LevelDebug}))))
			const token = "access-token-of-live-view"
			rig.broker.Says(token, relaySocketAnswer(session, rig.caller.JKT(), time.Hour, relaySocketProject))

			foreign := rig.upgradeHeader(t, session, token)
			foreign.Set("Origin", "https://elsewhere.example")
			_, refused, err := rig.dialAs(t, session, foreign, relaySubprotocol)
			if err == nil || refused == nil || refused.StatusCode != http.StatusForbidden || len(refused.Header.Values(header)) != 0 {
				t.Fatalf("a refused upgrade answered %s with %v, want 403 without %s", describeUpgrade(refused), err, header)
			}
			t.Logf("refused upgrade returned %d without %s", refused.StatusCode, header)

			client, response, err := rig.dialAs(t, session, rig.upgradeHeader(t, session, token), relaySubprotocol)
			if err != nil || response == nil || response.StatusCode != http.StatusSwitchingProtocols {
				t.Fatalf("an admitted upgrade answered %s with %v, want 101", describeUpgrade(response), err)
			}
			if got := response.Header.Values(header); !slices.Equal(got, row.want) {
				t.Fatalf("HTTP 101 %s = %q, want %q", header, got, row.want)
			}
			client.subscribeOwn(session)
			if len(row.want) == 0 {
				client.pub(subject, `{"v":1,"kind":"message","seq":1}`)
				if frame := client.next(testwait.UntilGiveUp(t)); frame.Op != "err" || frame.Code != "publish_not_granted" || frame.SID != nil {
					t.Fatalf("a publish without the grant was answered %s", frame.raw)
				}
			}
			t.Logf("admitted upgrade returned %d with %s = %q and kept its delivery subscription", response.StatusCode, header, response.Header.Values(header))
			if row.name == "old login" {
				const refusal = `Permissions Violation for Publish to \"$SYS.REQ.USER.INFO\"`
				testwait.Eventually(t, "both NATS login probe refusals to be logged", func() bool {
					return strings.Count(busLogs.String(), refusal) >= 2
				})
				lines := busLogs.Lines(refusal)
				t.Logf("NATS login probe refusals:\n%s", lines)
				if strings.Contains(lines, "level=ERROR") {
					t.Errorf("the old login's expected probe refusal was logged at ERROR:\n%s", lines)
				}
				conn := rig.client.Connection()
				reconnects := conn.Stats().Reconnects
				restoreGrant()
				_, reloaded, err := rig.dialAs(t, session, rig.upgradeHeader(t, session, token), relaySubprotocol)
				if err != nil || reloaded == nil || !slices.Equal(reloaded.Header.Values(header), []string{"true"}) {
					t.Fatalf("an upgrade after a NATS reload answered %s with %v, want 101 with %s", describeUpgrade(reloaded), err, header)
				}
				if conn.Stats().Reconnects != reconnects || rig.client.Connection() != conn {
					t.Fatal("the static login's NATS connection changed during the reload")
				}
				t.Log("a static grant reload enabled the header without reconnecting to NATS")
			}
			lines := strings.Count(rig.logs.String(), "relay live view disabled")
			if row.cause == "" {
				if lines != 0 {
					t.Errorf("a granted login logged that live view was disabled:\n%s", rig.logs)
				}
			} else if lines != 1 || !strings.Contains(rig.logs.String(), `"cause":"`+row.cause+`"`) {
				t.Errorf("want one live-view diagnostic with cause %q for two upgrades:\n%s", row.cause, rig.logs)
			} else {
				for _, line := range strings.Split(rig.logs.String(), "\n") {
					if strings.Contains(line, "relay live view disabled") {
						t.Log(line)
					}
				}
			}
		})
	}
}

func TestARelaySocketLogsEachFailedLiveViewProbeOnce(t *testing.T) {
	t.Parallel()
	_, uri := testnats.StartConfig(t, "no_system_account: true", nil, true)
	startStreamResponder(t, uri)
	responder, err := natsgo.Connect(uri)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(responder.Close)
	rig := newRelaySocketReplica(t, uri, relaySocketRigConfig{
		checkEvery: time.Hour,
		connectOptions: []bus.ConnectOption{bus.WithEnvironment(func(key string) (string, bool) {
			return "1", key == bus.StreamsOperatorMadeEnvVar
		})},
	})

	for _, row := range []struct {
		cause     string
		listen    bool
		replyBody string
	}{
		{cause: "login_info_no_responders"},
		{cause: "login_info_timeout", listen: true},
		{cause: "login_info_unreadable", listen: true, replyBody: "{"},
	} {
		t.Run(row.cause, func(t *testing.T) {
			session, token := "ses_"+row.cause, "token-"+row.cause
			rig.broker.Says(token, relaySocketAnswer(session, rig.caller.JKT(), time.Hour, relaySocketProject))
			if row.listen {
				sub, err := responder.Subscribe("$SYS.REQ.USER.INFO", func(msg *natsgo.Msg) {
					if row.replyBody != "" {
						_ = msg.Respond([]byte(row.replyBody))
					}
				})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := sub.Unsubscribe(); err != nil {
						t.Error(err)
					}
				})
				if err := responder.FlushWithContext(testnats.Context(t)); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				_, response, err := rig.dialAs(t, session, rig.upgradeHeader(t, session, token), relaySubprotocol)
				if err != nil || response == nil || response.StatusCode != http.StatusSwitchingProtocols || len(response.Header.Values("Envoy-Relay-Live-View")) != 0 {
					t.Fatalf("a failed probe led to %s with %v, want 101 without the live-view header", describeUpgrade(response), err)
				}
			}
			diagnostic := `"cause":"` + row.cause + `"`
			if strings.Count(rig.logs.String(), diagnostic) != 1 {
				t.Errorf("want one live-view diagnostic with cause %q for two upgrades:\n%s", row.cause, rig.logs)
			}
		})
	}
}

func TestARelaySocketPublishesOnlyItsSessionsLiveView(t *testing.T) {
	t.Parallel()
	rig, hub, _ := relayWithNATSGrant(t, nil)
	const (
		session = "ses_edge_live_view"
		own     = "agentstream.ses_edge_live_view.frames"
		body    = `{"v":1,"kind":"message","seq":1}`
	)
	watcher := testnats.Connect(t, hub.AdminURL)
	heard, err := watcher.SubscribeSync("agentstream.>")
	if err != nil {
		t.Fatal(err)
	}
	if err := watcher.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	client, _ := rig.open(t, session)
	for _, subject := range []string{"agentstream.ses_someone_else.frames", "agentstream.ses_edge_live_view.control", "notifications.example.unrelated"} {
		client.pub(subject, body)
		frame := client.next(testwait.UntilGiveUp(t))
		if frame.Op != "err" || frame.Code != "publish_not_granted" || frame.SID != nil {
			t.Fatalf("a pub to %s was answered %s, want err publish_not_granted naming no sid", subject, frame.raw)
		}
		t.Logf("a pub to %s was answered %s", subject, strings.TrimSpace(frame.raw))
	}
	client.pub(own, body)
	client.ping()
	testwait.Receive(t, "the replica's pong after the live-view publish", client.pongs)
	select {
	case frame := <-client.frames:
		t.Fatalf("a pub to %s was answered %s, want the frame on NATS", own, frame.raw)
	default:
	}
	msg, err := heard.NextMsgWithContext(testnats.Context(t))
	if err != nil {
		t.Fatalf("read %s from NATS: %v", own, err)
	}
	if msg.Subject != own || string(msg.Data) != body {
		t.Fatalf("NATS received %q on %s, want %q on %s", msg.Data, msg.Subject, body, own)
	}
	t.Logf("NATS received the frame on %s", msg.Subject)
}

func TestARelaySocketForwardsAFrameAndPublishesItsReceipt(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t)
	const session = "ses_edge_forward"
	rig.owner.subscribe(t, consumerRegistration(session, "epoch-1"))
	client, _ := rig.open(t, session)
	client.subscribeOwn(session)

	stored, seq := rig.owner.storeEvent(t, contracts.LegacyAgentSubject(session))
	frame := client.next(testwait.UntilGiveUp(t))
	if frame.Op != "msg" || frame.sid(t) != 1 || frame.Subject != bus.DeliverSubject(session) {
		t.Fatalf("the socket sent %s, want a msg of sid 1 on %s", frame.raw, bus.DeliverSubject(session))
	}
	if owned := natsgrant.EdgeRelayReplyPrefix(rig.owner.relays.machineID) + "."; !strings.HasPrefix(frame.Reply, owned) {
		t.Fatalf("the frame's receipt subject is %q, want one under the owning machine's %s: the edge's grant subscribes no other receipt family and no reply inbox", frame.Reply, owned)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(frame.data(t), &item); err != nil || item.EventID != stored.EventID {
		t.Fatalf("the frame carries %q (%v), want the stored event %s", frame.data(t), err, stored.EventID)
	}
	if got := frame.Headers[bus.RelayHeaderSubject]; !slices.Equal(got, []string{contracts.LegacyAgentSubject(session)}) {
		t.Fatalf("the frame's %s header is %q, want the stored subject", bus.RelayHeaderSubject, got)
	}

	client.pub(frame.Reply, bus.RelayReplyReceived)
	client.pub(frame.Reply, bus.RelayReplyDone)
	awaitAcked(t, rig.owner.consumers, session, seq)
}

func TestAReconnectedRelaySocketCarriesOnlyItsSessionsOutstandingFirstClaim(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t, withOwnerClient(eventPublisherBounds(t)...), withOwnerClock(clocktest.New(time.Unix(0, 0))))
	const alice, bob = "ses_socket_first_alice", "ses_socket_first_bob"
	const epoch = "receipt-v1-26e7bc18-8092-4c8f-aec8-25f9528cbe7e.09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	const key = "09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	const claim = relayFirstHandlingPrefix + key
	store := func(sessionID, message string) (*relaySocketClient, string, relayFrameRead, relayEnrolledSend) {
		t.Helper()
		rig.owner.subscribe(t, consumerRegistration(sessionID, epoch))
		socket, bearer := rig.open(t, sessionID)
		socket.subscribeOwn(sessionID)
		send := rig.owner.storeEnrolledSend(t, sessionID, epoch, message, contracts.LegacyAgentSubject(sessionID))
		frame := socket.next(untilGiveUp(t))
		var item contracts.Envelope
		if frame.Op != "msg" || frame.Subject != bus.DeliverSubject(sessionID) ||
			!slices.Equal(frame.Headers[relayHeaderFirstHandling], []string{epoch}) ||
			json.Unmarshal(frame.data(t), &item) != nil || item.EventID != send.item.EventID {
			t.Fatalf("the socket did not receive its enrolled Send at sequence %d", send.seq)
		}
		return socket, bearer, frame, send
	}
	old, bearer, frame, send := store(alice, "6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4a")
	_, _, other, _ := store(bob, "6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4b")
	proofOf := func(frame relayFrameRead, sessionID string) string {
		t.Helper()
		header := frame.Headers[relayHeaderFirstHandlingReply]
		if len(header) != 1 || !relayProofOf(header[0], sessionID) {
			t.Fatal("the enrolled frame did not name its session's proof subject")
		}
		return header[0]
	}
	proof, otherProof := proofOf(frame, alice), proofOf(other, bob)
	old.pub(frame.Reply, claim)
	if got := old.next(untilGiveUp(t)); got.Op != "err" || got.Code != relayErrPublishNotGranted {
		t.Fatal("the socket accepted a first claim on the forwarded transport reply")
	}
	before := rig.owner.sessionConsumer(t, alice)
	if err := old.conn.Close(); err != nil {
		t.Fatal(err)
	}
	socket := rig.openWith(t, alice, bearer)
	for _, denied := range []struct {
		subject, word, what string
	}{
		{frame.Reply, bus.RelayReplyDone, "ordinary reply on an unforwarded subject"},
		{proof, bus.RelayReplyDone, "ordinary reply on the proof subject"},
		{otherProof, claim, "another session's exact first claim"},
	} {
		socket.pub(denied.subject, denied.word)
		if got := socket.next(untilGiveUp(t)); got.Op != "err" || got.Code != relayErrPublishNotGranted {
			t.Fatalf("the socket did not deny %s", denied.what)
		}
	}
	socket.pub(proof, claim)
	socket.ping()
	testwait.Receive(t, "the socket to process the outstanding first claim", socket.pongs)
	select {
	case got := <-socket.frames:
		t.Fatalf("the new socket refused its own outstanding first claim: op %q, code %q", got.Op, got.Code)
	default:
	}
	token := replyLastToken(proof)
	at, event, err := rig.owner.harness.client.DirectSendReceivedAt(testwait.Context(t), alice, send.message, 1, key, token)
	if err != nil || at.IsZero() || event != send.item.EventID {
		t.Fatalf("the owning relay did not record the first claim from the new socket: event %q, error %v", event, err)
	}
	after := rig.owner.sessionConsumer(t, alice)
	requireSameConsumer(t, "the first claim from a new socket", before, after)
	if before.AckFloor.Stream != after.AckFloor.Stream || before.NumAckPending != after.NumAckPending {
		t.Fatal("the first claim from a new socket acknowledged the Send")
	}
}

func TestARelaySocketPublishesOnlyAReceiptsWord(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t)
	const session = "ses_edge_receipt_body"
	rig.owner.subscribe(t, consumerRegistration(session, "epoch-1"))
	client, _ := rig.open(t, session)
	client.subscribeOwn(session)
	_, seq := rig.owner.storeEvent(t, contracts.LegacyAgentSubject(session))
	frame := client.next(testwait.UntilGiveUp(t))
	if frame.Op != "msg" {
		t.Fatalf("the socket sent %s, want a msg", frame.raw)
	}
	watcher := testnats.Connect(t, rig.owner.url)
	t.Cleanup(watcher.Close)
	heard, err := watcher.SubscribeSync(frame.Reply)
	if err != nil {
		t.Fatalf("watch %s: %v", frame.Reply, err)
	}
	if err := watcher.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the watcher: %v", err)
	}
	client.pub(frame.Reply, strings.Repeat("not a receipt ", 4096))
	if got := client.next(testwait.UntilGiveUp(t)); got.Op != "err" || got.Code != relayErrPublishNotGranted {
		t.Fatalf("a pub of a body that is no reply word was answered %s, want err %s", got.raw, relayErrPublishNotGranted)
	}
	if msg, err := heard.NextMsg(500 * time.Millisecond); err == nil {
		t.Fatalf("the replica published %d bytes on %s, which is no receipt", len(msg.Data), frame.Reply)
	}
	client.pub(frame.Reply, bus.RelayReplyDone)
	awaitAcked(t, rig.owner.consumers, session, seq)
}

func TestARelaySocketCarriesRefusalMeasurementsToTheOwningRelay(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t)
	const session = "ses_edge_refusal_measure"
	rig.owner.subscribe(t, consumerRegistration(session, "epoch-1"))
	client, _ := rig.open(t, session)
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
	client.pub(frame.Reply, "refused:idle")
	if got := client.next(5 * time.Second); got.Op != "err" || got.Code != relayErrPublishNotGranted {
		t.Fatalf("a pub of a malformed refusal class was answered %s, want err %s", got.raw, relayErrPublishNotGranted)
	}
	if msg, err := heard.NextMsg(500 * time.Millisecond); err == nil {
		t.Fatalf("the replica published %q on %s, which is no receipt", msg.Data, frame.Reply)
	}

	client.pub(frame.Reply, bus.RelayReplyReceived)
	client.pub(frame.Reply, "refused:busy")
	client.pub(frame.Reply, bus.RelayReplyNak)
	again := client.next(30 * time.Second)
	if again.Op != "msg" || !slices.Equal(again.Headers[bus.RelayHeaderStreamSeq], []string{strconv.FormatUint(seq, 10)}) {
		t.Fatalf("the socket sent %s after the nak, want the refused message at %d again", again.raw, seq)
	}
	const summary = "refusal:taken:1234:0:1:busy"
	client.pub(again.Reply, bus.RelayReplyReceived)
	client.pub(again.Reply, summary)
	client.pub(again.Reply, bus.RelayReplyDone)
	awaitAcked(t, rig.owner.consumers, session, seq)

	summaries := awaitLines(t, rig.owner, "session relay heard how long the session's host could not take frames", session, 1)
	if len(summaries) != 1 || summaries[0]["refused_ms"] != float64(1234) || summaries[0]["classes"] != "busy" {
		t.Fatalf("the owner logged the summaries %v, want the one the socket carried, %s", summaries, summary)
	}
	ended := awaitLines(t, rig.owner, "session relay saw a refused frame end", session, 1)
	if len(ended) != 1 || ended[0]["stream_seq"] != float64(seq) || ended[0]["classes"] != "busy" || ended[0]["end"] != "done" {
		t.Fatalf("the owner logged the refused-frame lines %v, want the message at %d ended done with class busy", ended, seq)
	}
}

func TestARelaySocketRefusesASubjectAndAReplyItWasNotGranted(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t, withFlushWait(testwait.PastTheRun))
	const session, other = "ses_edge_refused", "ses_someone_else"
	client, _ := rig.open(t, session)
	client.subscribeOwn(session)
	held := rig.client.Connection().NumSubscriptions()

	refused := func(sid int, subject string) {
		t.Helper()
		if frame := client.next(testwait.UntilGiveUp(t)); frame.Op != "err" || frame.Code != "subject_not_granted" || frame.sid(t) != int64(sid) {
			t.Fatalf("a sub to %s was answered %s, want err subject_not_granted for sid %d", subject, frame.raw, sid)
		}
	}
	client.sub(2, bus.DeliverSubject(other))
	refused(2, bus.DeliverSubject(other))
	client.sub(3, "agentstream."+session+".control")
	refused(3, "agentstream."+session+".control")
	if now := rig.client.Connection().NumSubscriptions(); now != held {
		t.Errorf("the replica holds %d subscriptions after two refused subs, want the %d it held before", now, held)
	}
	client.send(map[string]any{"op": "unsub", "sid": 1})
	client.ping()
	testwait.Receive(t, "the replica's pong after the refused subscriptions and the unsubscribe", client.pongs)
	if subs := testnats.Subscriptions(t, rig.client.Connection(), bus.DeliverSubject(other)); len(subs) != 0 {
		t.Fatalf("the server lists %v on the other session's relay subject %s after the refused sub, want none", subs, bus.DeliverSubject(other))
	}
	if _, err := rig.owner.harness.client.Connection().RequestWithContext(testwait.Context(t), bus.DeliverSubject(other), nil); !errors.Is(err, natsgo.ErrNoResponders) {
		t.Fatalf("a request on the other session's relay subject %s was answered %v, want no responders", bus.DeliverSubject(other), err)
	}
	if t.Failed() {
		return
	}

	watcher := testnats.Connect(t, rig.owner.url)
	t.Cleanup(watcher.Close)
	never := bus.RelayReplyPrefix + "never.forwarded"
	heard, err := watcher.SubscribeSync(never)
	if err != nil {
		t.Fatalf("watch %s: %v", never, err)
	}
	if err := watcher.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the watcher: %v", err)
	}
	client.pub(never, bus.RelayReplyDone)
	if frame := client.next(testwait.UntilGiveUp(t)); frame.Op != "err" || frame.Code != "publish_not_granted" || frame.SID != nil {
		t.Fatalf("a pub to a reply never forwarded was answered %s, want err publish_not_granted naming no sid", frame.raw)
	}
	if msg, err := heard.NextMsg(500 * time.Millisecond); err == nil {
		t.Fatalf("the replica published %q on %s, which it never forwarded", msg.Data, never)
	}
}

//nolint:paralleltest // it changes listenerSendRequestBudget, which every listener in this package shares.
func TestAProbeOfASocketIsNeitherForwardedNorAnswered(t *testing.T) {
	oldBudget := listenerSendRequestBudget
	t.Cleanup(func() { listenerSendRequestBudget = oldBudget })
	for _, row := range []struct {
		name       string
		budget     time.Duration
		controlled bool
	}{
		{name: "production real clock", budget: sendRequestBudget},
		{name: "extended I/O budget fake clock", budget: 2 * time.Hour, controlled: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			listenerSendRequestBudget = row.budget
			rig := newRelaySocketRig(t)
			const session = "ses_edge_probed"
			client, _ := rig.open(t, session)
			held := rig.client.Connection().NumSubscriptions()
			client.subscribeOwn(session)

			var probeClock clock.Clock = clock.Real()
			var fake *clocktest.Fake
			if row.controlled {
				fake = clocktest.New(time.Now())
				probeClock = fake
			}
			prober := rig.client
			var probes chan *natsgo.Msg
			var probeSubscription *natsgo.Subscription
			if fake != nil {
				probes = make(chan *natsgo.Msg, 1)
				var err error
				probeSubscription, err = prober.Connection().ChanSubscribe(bus.DeliverSubject(session), probes)
				if err != nil {
					t.Fatalf("observe the socket's connection probe: %v", err)
				}
				defer func() { _ = probeSubscription.Unsubscribe() }()
				if err := prober.Connection().FlushWithContext(testnats.Context(t)); err != nil {
					t.Fatalf("flush the probe observer's subscription: %v", err)
				}
			}
			ctx, cancel := context.WithCancel(testnats.Context(t))
			defer cancel()
			type probe struct {
				heard relayProbe
				err   error
			}
			probed := make(chan probe, 1)
			go func() {
				heard, err := probeRelaySubject(ctx, probeClock, prober, nil, session)
				probed <- probe{heard, err}
			}()
			if fake != nil {
				testwait.Receive(t, "the connection probe to reach the silent socket's subject", probes)
				if armed := fake.Armed(); len(armed) != 1 || !armed[0].Equal(fake.Now().Add(time.Second)) {
					t.Fatalf("the silent socket's probe armed %v, want its one-second deadline", armed)
				}
				if err := probeSubscription.Unsubscribe(); err != nil {
					t.Fatalf("remove the probe observer's subscription: %v", err)
				}
				if err := prober.Connection().FlushWithContext(ctx); err != nil {
					t.Fatalf("flush the removal of the probe observer's subscription: %v", err)
				}
				fake.Advance(999 * time.Millisecond)
				select {
				case <-probed:
					t.Fatal("the silent socket's probe completed before one second")
				default:
				}
				fake.Advance(time.Millisecond)
			}
			got := testwait.Receive(t, "the silent socket's probe to end after one second", probed)
			flushOutrun := fake != nil && got.heard == relayFailed && errors.Is(got.err, context.DeadlineExceeded)
			if got.heard != relaySilent && !flushOutrun {
				t.Fatalf("the probe of a session whose socket subscribes its relay subject heard %d (%v), want silence", got.heard, got.err)
			}
			client.none(500*time.Millisecond, "the connection probe")
			publishRelayFrame(t, rig.owner.url, session, natsgo.Header{bus.ConnectionProbeHeader: []string{"1"}})
			client.none(500*time.Millisecond, "a message carrying the probe's header under a relay receipt")

			if err := client.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(testwait.UntilGiveUp(t))); err != nil {
				t.Fatalf("close the socket: %v", err)
			}
			waitFor(t, "the replica to drop the socket's subscription", func() bool {
				return rig.client.Connection().NumSubscriptions() == held
			})
			if heard, err := probeRelaySubject(ctx, probeClock, prober, nil, session); heard != relayNoResponders {
				t.Fatalf("the probe of a session whose socket closed heard %d (%v), want no responders", heard, err)
			}
		})
	}
}

// The listener closes a usable socket when the broker token's expiry arrives on its clock.
// Neither the unanswered message nor a message stored after the close is lost on reopen.
func TestAnOpenSocketClosesWhenItsTokenExpires(t *testing.T) {
	t.Parallel()
	const (
		session = "ses_live_expired"
		person  = "ada@example.com"
		owner   = "edge-a"
		replica = "edge-b"
		sender  = "edge-dispatch"
	)
	grants := map[string]natsgrant.Permissions{sender: natsgrant.Dispatch(sender, storeWords)}
	for _, name := range []string{owner, replica} {
		grant, err := natsgrant.Edge(name, []string{relaySocketProject})
		if err != nil {
			t.Fatal(err)
		}
		grants[name] = grant
	}
	seeds := make(map[string]string)
	var users []testnats.StaticUser
	for _, name := range []string{sender, owner, replica} {
		seed, public := testnats.User(t)
		seeds[name] = seed
		grant := grants[name]
		users = append(users, testnats.StaticUser{NKey: public, Publish: grant.Publish, Subscribe: grant.Subscribe})
	}
	nats, uri := testnats.StartConfig(t, testnats.GrantedUsersConfig(users...), []string{"-js"}, false)
	dispatch, err := bus.ConnectOwningStream([]string{uri}, append([]bus.ConnectOption{
		bus.WithName(sender), bus.WithEnvironment(testnats.SeedOnly(seeds[sender])),
	}, eventPublisherBounds(t)...)...)
	if err != nil {
		t.Fatalf("Dispatch's user creates the stream: %v", err)
	}
	t.Cleanup(dispatch.Close)
	for _, bucket := range bus.ListenerBuckets() {
		if _, err := dispatch.JS().CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bucket, Storage: natsgo.FileStorage}); err != nil {
			t.Fatalf("Dispatch's user makes the %s bucket: %v", bucket, err)
		}
	}
	access := projectaccesstest.NewServer(t,
		map[string]projectaccesstest.Row{relaySocketProject: {Visibility: "private", Owner: "owner@example.com", Listed: []string{person}}},
		map[string]string{person: "restricted"})
	broker := ciphertest.NewRig(t, ciphertest.WithProjectAccess(projectaccess.New(access.URL, access.Account, nil)))
	a := startEdgeListenerProcess(t, relayFixtureListenerBinary(t), uri, owner, relaySocketProject, broker.URL, broker.ListenerToken,
		bus.NkeySeedEnvVar+"="+seeds[owner])
	a.waitHealthy(t)

	client, err := bus.Connect([]string{uri}, bus.WithName(replica),
		bus.WithInboxPrefix(natsgrant.EdgeInboxPrefix(replica)), bus.WithEnvironment(testnats.SeedOnly(seeds[replica])))
	if err != nil {
		t.Fatalf("connect the socket replica: %v", err)
	}
	t.Cleanup(client.Close)
	tokens := newBrokerTokens(listenerBrokerConfig{
		BrokerURL: broker.URL, AccountTokenFile: accountTokenFile(t, broker.ListenerToken), Origin: listenerBrokerOrigin,
	})
	proofsJS, err := bus.JetStreamOn(client.Connection(), natsgo.MaxWait(processStoreRequestWait))
	if err != nil {
		t.Fatalf("open JetStream for the socket replica's spent-proof bucket: %v", err)
	}
	proofs, err := ensureSpentProofBucket(testwait.Context(t), client.Connection(), proofsJS, 1)
	if err != nil {
		t.Fatalf("open the socket replica's spent-proof bucket: %v", err)
	}
	replay := newSpentProofs(proofs)
	replay.clock = clocktest.TimeoutsAtGiveUp(t, clock.Real())
	verifier, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL:           tokens.config.BrokerURL,
		Account:             tokens.config.account(),
		Origins:             tokens.config.origins(),
		Replay:              replay,
		HTTP:                listenerFixtureHTTP(t),
		ServesDelegation:    true,
		AsksCurrentProjects: true,
		Address:             listenerSourceAddress,
		WaitArm:             testwait.BoundArm(t),
		Logger:              tokens.logger,
	})
	if err != nil {
		t.Fatalf("construct the socket replica's broker verifier: %v", err)
	}
	tokens.verifier.Store(verifier)
	logs := &cmdtest.LockedBuffer{}
	logger := logging.NewWithWriter(replica, logs)
	sockets := newRelaySockets(client, tokens, logger)
	fake := clocktest.New(time.Now())
	sockets.now = fake.Now
	sockets.newExpiryTimer = fake.NewTimer
	sockets.relaySocketCheckEvery = time.Hour
	sockets.flushWait = processStoreRequestWait
	sockets.closeGrace = processStoreRequestWait
	sockets.writeWait = processStoreRequestWait
	sockets.upgrader.HandshakeTimeout = processStoreRequestWait
	sockets.checkContext = func() (context.Context, context.CancelFunc) {
		return context.WithCancel(testwait.Context(t))
	}
	routes := http.NewServeMux()
	registerV1Routes(routes, &listenerDeps{client: client, relaySockets: sockets}, replica, logger)
	b := httptest.NewServer(apiAuth(listenerAPIAuth{brokers: tokens, logger: logger, edgeProjects: []string{relaySocketProject}}, routes))
	t.Cleanup(b.Close)
	t.Cleanup(sockets.stop)

	brokerURL, err := url.Parse(broker.URL)
	if err != nil {
		t.Fatal(err)
	}
	key := ciphertest.NewSigningKey(t)
	login := ciphertest.NewClient(t, broker.URL, brokerURL.Host)
	login.DPoP, login.UIToken = cipherclient.NewDPoPTransport, broker.UIToken
	device := login.DeviceLogin(t, key, person, "edge-live-expired")
	login.ApproveMachineLogin(t, person, device.UserCode)
	machine, err := login.DeviceToken(t, key, device)
	if err != nil {
		t.Fatalf("redeem the device login: %v", err)
	}
	caller := ciphertokentest.NewCallerWith(t, key)
	rig := &relaySocketRig{sockets: sockets, server: b, caller: caller, logs: logs}
	trade := func() string {
		t.Helper()
		token := ciphertest.TokenForm(t, broker.URL, key, url.Values{
			"grant_type":           {"urn:ietf:params:oauth:grant-type:token-exchange"},
			"client_id":            {oauthwire.ExchangeClientID},
			"subject_token":        {machine.AccessToken},
			"subject_token_type":   {oauthwire.SubjectTokenTypeAccessToken},
			"session":              {session},
			oauthwire.FormProjects: {relaySocketProject},
		})
		if token.Status != http.StatusOK || token.AccessToken == "" {
			t.Fatalf("trade a token for %s: %d %s", session, token.Status, token.Body)
		}
		return token.AccessToken
	}
	open := func(epoch, token string) *relaySocketClient {
		t.Helper()
		dialer := websocket.Dialer{Subprotocols: []string{relaySubprotocol}}
		conn, upgradeResponse, err := dialer.DialContext(testwait.Context(t),
			"ws"+strings.TrimPrefix(b.URL, "http")+relaySocketPath(session), rig.upgradeHeader(t, session, token))
		if err != nil {
			t.Fatalf("open the relay socket of %s: %v (%s)\n%s", session, err, describeUpgrade(upgradeResponse), rig.logs.String())
		}
		socket := startRelaySocketClient(t, conn)
		if got := conn.Subprotocol(); got != relaySubprotocol {
			t.Fatalf("the socket was opened with the subprotocol %q, want %q", got, relaySubprotocol)
		}
		socket.sub(1, bus.DeliverSubject(session))
		socket.ping()
		select {
		case <-socket.pongs:
		case err := <-socket.closed:
			t.Fatalf("the socket of %s closed before its first pong: %v", session, err)
		case <-time.After(listenerWaitBound(t)):
			t.Fatalf("the socket of %s answered no ping in time", session)
		}
		target := "http://127.0.0.1:" + strconv.Itoa(a.port) + "/v1/interests/subscribe"
		req := caller.Signed(t, http.MethodPost, target, token).WithContext(testwait.Context(t))
		registration, err := json.Marshal(deliveryModes(map[string]any{
			"session_id": session, "self_subscribed": true, "topics": []string{},
			"delivery": map[string]any{"consumer": true, "epoch": epoch},
		}))
		if err != nil {
			t.Fatal(err)
		}
		req.Body, req.ContentLength = io.NopCloser(bytes.NewReader(registration)), int64(len(registration))
		req.Header.Set("Content-Type", "application/json")
		response, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = response.Body.Close() }()
		if response.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(response.Body)
			t.Fatalf("register %s: %d %s", session, response.StatusCode, body)
		}
		return socket
	}
	publish := func(label string) contracts.Envelope {
		t.Helper()
		subject := contracts.LegacyAgentSubject(session)
		item := listenerTestEnvelope(subject, label)
		if _, err := dispatch.JS().Publish(subject, marshalListenerEnvelope(t, item), natsgo.Context(testwait.Context(t))); err != nil {
			t.Fatalf("store a message to %s: %v", session, err)
		}
		return item
	}

	token := trade()
	issued := broker.Introspect(t, token)
	if !issued.Active || issued.ExpiresAt <= 0 {
		t.Fatal("the broker did not report an active token with an expiry")
	}
	expiry := time.Unix(issued.ExpiresAt, 0)
	socket := open("epoch-1", token)
	serverSocket := rig.openSocket(t, session)
	held := publish("relay-live-held")
	if got := envelopeOf(t, socket.next(listenerWaitBound(t))); got.EventID != held.EventID {
		t.Fatalf("the socket sent %s, want %s", got.EventID, held.EventID)
	}
	if !fake.Now().Before(expiry) {
		t.Fatalf("the socket received the message at %s, want before token expiry %s", fake.Now(), expiry)
	}
	fake.AwaitArmedAt(t, "the socket's token expiry", expiry)
	select {
	case <-serverSocket.done:
		t.Fatal("the socket closed before its clock reached the token's expiry")
	default:
	}
	fake.Set(expiry.Add(time.Nanosecond))
	closeErr := testwait.Receive(t, "the socket's close at token expiry", socket.closed)
	var closed *websocket.CloseError
	if !errors.As(closeErr, &closed) || closed.Code != 4401 || closed.Text != "credential_expired" {
		t.Fatalf("the socket closed with %v, want 4401 credential_expired", closeErr)
	}
	if !broker.Introspect(t, token).Active {
		t.Fatal("the broker's real clock expired the token; only the listener's clock should move")
	}
	after := publish("relay-live-after")

	fake.Set(time.Now())
	reopened := open("epoch-2", trade())
	seen := map[string]bool{}
	deadline := time.Now().Add(listenerWaitBound(t))
	for !seen[held.EventID] || !seen[after.EventID] {
		if time.Now().After(deadline) {
			t.Fatalf("after the reopen the socket was sent %v, want both %s (unanswered at the close) and %s (stored after it)", seen, held.EventID, after.EventID)
		}
		frame := reopened.next(time.Until(deadline))
		seen[envelopeOf(t, frame).EventID] = true
		answer(reopened, frame)
	}
	if violations := regexp.MustCompile(`(Publish|Subscription) Violation - .*?Subject "[^"]*"`).FindAllString(nats.Log(), -1); len(violations) > 0 {
		t.Fatalf("the server refused %d requests under the rendered grants: %q", len(violations), violations)
	}
}

// A passed not-held deadline is an answer that holds for no time, as the broker writes it; so is a
// token within the broker's margin of its expiry, which closes as the expiry does; and an answer
// that names no validity closes as a broker that could not be asked.
//
//nolint:paralleltest // it requires each socket to stay open through quiet windows of 500 ms and 1 s (stillOpen) while its answer has not changed or still stands.
func TestAnOpenSocketClosesByTheBrokersAnswer(t *testing.T) {
	type outcome struct {
		code int
		text string
	}
	expired := outcome{relaySocketCloseExpired, relaySocketReasonExpired}
	refused := outcome{relaySocketCloseRefused, relaySocketReasonRefused}
	for _, row := range []struct {
		name  string
		life  time.Duration
		later func(rig *relaySocketRig, session, token string)
		want  *outcome
	}{
		{name: "its token's exp passed", life: 2 * time.Second, want: &expired,
			later: func(rig *relaySocketRig, session, token string) {
				rig.clock.advance(3 * time.Second)
				rig.broker.Says(token, ciphertoken.Introspection{})
			}},
		{name: "its token was revoked", life: time.Hour, want: &refused,
			later: func(rig *relaySocketRig, session, token string) {
				rig.broker.Says(token, ciphertoken.Introspection{})
			}},
		{name: "its answer binds no key", life: time.Hour, want: &refused,
			later: func(rig *relaySocketRig, session, token string) {
				answer := relaySocketAnswer(session, rig.caller.JKT(), time.Hour, relaySocketProject)
				answer.Thumbprint = ""
				rig.broker.Says(token, answer)
			}},
		{name: "its projects became another", life: time.Hour, want: &refused,
			later: func(rig *relaySocketRig, session, token string) {
				rig.broker.Says(token, relaySocketAnswer(session, rig.caller.JKT(), time.Hour, relaySocketOtherProject))
			}},
		{name: "its project was lost", life: time.Hour, want: &refused,
			later: func(rig *relaySocketRig, session, token string) {
				answer := relaySocketAnswer(session, rig.caller.JKT(), time.Hour)
				answer.IssuedProjects, answer.Projects = []string{relaySocketProject}, []string{}
				rig.broker.Says(token, answer)
			}},
		{name: "its session changed", life: time.Hour, want: &refused,
			later: func(rig *relaySocketRig, session, token string) {
				rig.broker.Says(token, relaySocketAnswer("ses_another", rig.caller.JKT(), time.Hour, relaySocketProject))
			}},
		{name: "its person became held", life: time.Hour, want: &outcome{relaySocketCloseRefused, relaySocketReasonMembershipHeld},
			later: func(rig *relaySocketRig, session, token string) {
				answer := relaySocketAnswer(session, rig.caller.JKT(), time.Hour, relaySocketProject)
				answer.Held = true
				rig.broker.Says(token, answer)
			}},
		{name: "its not-held answer's deadline passed", life: time.Hour, want: &outcome{websocket.CloseTryAgainLater, relaySocketReasonDeadlinePassed},
			later: func(rig *relaySocketRig, session, token string) {
				answer := relaySocketAnswer(session, rig.caller.JKT(), time.Hour, relaySocketProject)
				answer.NotHeldUntil, answer.ValidFor = oauthwire.NotHeldUntilPassed, new(int64(0))
				rig.broker.Says(token, answer)
			}},
		{name: "its answer holds for no time within its token's last seconds", life: time.Hour, want: &expired,
			later: func(rig *relaySocketRig, session, token string) {
				answer := relaySocketAnswer(session, rig.caller.JKT(), time.Hour, relaySocketProject)
				answer.ValidFor = new(int64(0))
				rig.broker.Says(token, answer)
			}},
		{name: "its answer names no validity", life: time.Hour, want: &outcome{websocket.CloseTryAgainLater, relaySocketReasonBrokerUnavailable},
			later: func(rig *relaySocketRig, session, token string) {
				answer := relaySocketAnswer(session, rig.caller.JKT(), time.Hour, relaySocketProject)
				answer.ValidFor = nil
				rig.broker.Says(token, answer)
			}},
		{name: "the broker cannot be asked", life: time.Hour, want: &outcome{websocket.CloseTryAgainLater, relaySocketReasonBrokerUnavailable},
			later: func(rig *relaySocketRig, session, token string) {
				rig.broker.Server.Close()
			}},
		{name: "its answer stands", life: time.Hour,
			later: func(rig *relaySocketRig, session, token string) {}},
		{name: "its not-held answer's deadline is ahead", life: time.Hour,
			later: func(rig *relaySocketRig, session, token string) {
				answer := relaySocketAnswer(session, rig.caller.JKT(), time.Hour, relaySocketProject)
				answer.NotHeldUntil = rig.clock.now().Add(time.Hour).Unix()
				rig.broker.Says(token, answer)
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newRelaySocketRig(t)
			const session = "ses_edge_checked"
			token := "access-token-of-a-checked-socket"
			rig.broker.Says(token, relaySocketAnswer(session, rig.caller.JKT(), row.life, relaySocketProject))
			client := rig.openWith(t, session, token)
			client.stillOpen(5*relaySocketTestCheck, "before the answer changed")

			row.later(rig, session, token)
			rig.clock.advance(oauthwire.MaxValidFor + time.Second)
			if row.want == nil {
				client.stillOpen(10*relaySocketTestCheck, "an answer that stands")
				return
			}
			code, text := client.closeCode(testwait.UntilGiveUp(t))
			if code != row.want.code || text != row.want.text {
				if testwait.PastGiveUp(client.giveUp) {
					t.Fatalf("its close %d %q: gave up at the test's give-up; the socket closed past it: %d %q\n%s", row.want.code, row.want.text, code, text, rig.logs.String())
				}
				t.Fatalf("the socket closed %d %q, want %d %q\n%s", code, text, row.want.code, row.want.text, rig.logs.String())
			}
		})
	}
}

func TestARelaySocketUpgradeIsRefusedAsTheWireSays(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t)
	const session, other = "ses_edge_upgrade", "ses_not_the_tokens"
	token := "access-token-of-the-upgrading-session"
	rig.broker.Says(token, relaySocketAnswer(session, rig.caller.JKT(), time.Hour, relaySocketProject))

	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, rig.server.URL+relaySocketPath(session), nil)
	if err != nil {
		t.Fatalf("build the POST: %v", err)
	}
	request.Header.Set("Content-Type", "application/json")
	posted, err := rig.server.Client().Do(request)
	if err != nil {
		t.Fatalf("POST %s: %v", relaySocketPath(session), err)
	}
	_ = posted.Body.Close()
	if posted.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST %s = %d, want 405", relaySocketPath(session), posted.StatusCode)
	}
	if _, response, err := rig.dialAs(t, session, http.Header{}); err == nil || response == nil || response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("an upgrade presenting no broker token = %v (%s), want 401", err, describeUpgrade(response))
	}

	_, response, err := rig.dialAs(t, other, rig.upgradeHeader(t, other, token), relaySubprotocol)
	if err == nil || response == nil || response.StatusCode != http.StatusForbidden {
		t.Fatalf("an upgrade of %s with %s's token = %v (%s), want 403", other, session, err, describeUpgrade(response))
	}
	if logged := rig.logs.String(); !strings.Contains(logged, "listener: broker token acts as another session") || !strings.Contains(logged, other) {
		t.Fatalf("the refusal wrote no sessionNotBound line naming %s:\n%s", other, logged)
	}

	if _, response, err := rig.dialAs(t, session, rig.upgradeHeader(t, session, token)); err == nil || response == nil || response.StatusCode != http.StatusBadRequest {
		t.Fatalf("an upgrade offering no subprotocol = %v (%s), want 400", err, describeUpgrade(response))
	}

	foreign := rig.upgradeHeader(t, session, token)
	foreign.Set("Origin", "https://elsewhere.example")
	if _, response, err := rig.dialAs(t, session, foreign, relaySubprotocol); err == nil || response == nil || response.StatusCode != http.StatusForbidden {
		t.Fatalf("an upgrade whose Origin is another host's = %v (%s), want 403", err, describeUpgrade(response))
	}
	own := rig.upgradeHeader(t, session, token)
	own.Set("Origin", rig.server.URL)
	first, response, err := rig.dialAs(t, session, own, relaySubprotocol)
	if err != nil {
		t.Fatalf("an upgrade whose Origin is the listener's own host = %v (%s), want it opened", err, describeUpgrade(response))
	}
	open := []*relaySocketClient{first}
	for range relaySocketMaxPerSession - 1 {
		open = append(open, rig.openWith(t, session, token))
	}
	if _, response, err := rig.dialAs(t, session, rig.upgradeHeader(t, session, token), relaySubprotocol); err == nil || response == nil || response.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("a fifth socket of %s = %v (%s), want 429", session, err, describeUpgrade(response))
	}

	rig.sockets.stop()
	for _, client := range open {
		if code, text := client.closeCode(testwait.UntilGiveUp(t)); code != websocket.CloseServiceRestart || text != relaySocketReasonStopping {
			if testwait.PastGiveUp(client.giveUp) {
				t.Fatalf("the stop's close %d %q: gave up at the test's give-up; the socket closed past it: %d %q", websocket.CloseServiceRestart, relaySocketReasonStopping, code, text)
			}
			t.Fatalf("a socket the listener's stop closed got %d %q, want %d %q", code, text, websocket.CloseServiceRestart, relaySocketReasonStopping)
		}
	}
	_, response, err = rig.dialAs(t, session, rig.upgradeHeader(t, session, token), relaySubprotocol)
	if err == nil || response == nil || response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("an upgrade after the listener's stop = %v (%s), want 503", err, describeUpgrade(response))
	}
	requireUpgradeCode(t, "an upgrade after the listener's stop", response, listenerwire.CodeListenerStopping)
}

// requireUpgradeCode reads the code of the answer to an upgrade the listener refused.
func requireUpgradeCode(t *testing.T, what string, response *http.Response, code string) {
	t.Helper()
	var answer listenerwire.APIError
	body, err := io.ReadAll(response.Body)
	if err == nil {
		err = json.Unmarshal(body, &answer)
	}
	if err != nil || answer.Code != code {
		t.Fatalf("%s answered %s (%v), want code %q", what, body, err, code)
	}
}

// TestARelayUpgradeAsksTheBrokerOnce moves the verifier's clock past the deadline of the answer
// the middleware admitted the upgrade on before the upgrade runs: the upgrade takes the token's
// expiry from that answer, so the broker is asked once. The watch's check is an hour apart, so
// only the upgrade could ask again.
func TestARelayUpgradeAsksTheBrokerOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		dated bool
	}{
		{name: "an answer that names its exp", dated: true},
		{name: "an answer that names no exp"},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newRelaySocketRig(t, withCheckEvery(time.Hour), withClockMovedAfterAdmission(oauthwire.MaxValidFor+time.Second))
			const session = "ses_edge_upgrade_asks_once"
			token := "access-token-of-the-session-asking-once"
			answer := relaySocketAnswer(session, rig.caller.JKT(), time.Hour, relaySocketProject)
			want := time.Unix(answer.ExpiresAt, 0)
			if !row.dated {
				answer.ExpiresAt = 0
				want = time.Time{}
			}
			rig.broker.Says(token, answer)
			rig.openWith(t, session, token)
			if got := rig.broker.Count(); got != 1 {
				t.Fatalf("the upgrade asked the broker about its token %d times, want once: the answer the middleware admitted it on decides it\n%s", got, rig.logs.String())
			}
			if got := rig.openSocket(t, session).expires; !got.Equal(want) {
				t.Fatalf("the socket's expiry is %v, want %v, the exp of the answer the upgrade was admitted on", got, want)
			}
		})
	}
}

func TestARelaySocketRefusesASessionThatIsNotOneSubjectToken(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t)
	const victim = "ses_edge_victim"
	for _, session := range []string{"*", ">", "ses_edge.dotted"} {
		t.Run(session, func(t *testing.T) {
			token := "access-token-of-the-session-" + session
			rig.broker.Says(token, relaySocketAnswer(session, rig.caller.JKT(), time.Hour, relaySocketProject))
			client, response, err := rig.dialAs(t, session, rig.upgradeHeader(t, session, token), relaySubprotocol)
			if err == nil {
				client.sub(1, bus.DeliverSubject(session))
				client.ping()
				select {
				case <-client.pongs:
				case frame := <-client.frames:
					t.Fatalf("the socket of the session %q was opened, and its sub of %s was answered %s; want 400 before the upgrade", session, bus.DeliverSubject(session), frame.raw)
				case <-time.After(listenerWaitBound(t)):
					t.Fatalf("the socket of the session %q was opened and answered no ping; want 400 before the upgrade", session)
				}
				publishRelayFrame(t, rig.owner.url, victim, natsgo.Header{})
				select {
				case frame := <-client.frames:
					t.Fatalf("the socket of the session %q was opened, and %s's frame reached it: %s", session, victim, frame.raw)
				case <-time.After(listenerWaitBound(t)):
					t.Fatalf("the socket of the session %q was opened; want 400 before the upgrade", session)
				}
			}
			if response == nil || response.StatusCode != http.StatusBadRequest {
				t.Fatalf("an upgrade of the session %q = %v (%s), want 400", session, err, describeUpgrade(response))
			}
		})
	}
	rig.open(t, "ses_edge_one_token")
}

// If this test fails because it is brittle, delete it.
func TestARelaySocketWhoseClientReadsNothingClosesWithinTheGrace(t *testing.T) {
	t.Parallel()
	const closeGrace = 200 * time.Millisecond
	for _, row := range []struct {
		name  string
		code  int
		start func(t *testing.T, rig *relaySocketRig, fake *clocktest.Fake, token string) (time.Time, <-chan struct{})
	}{
		{name: "a revoke", code: relaySocketCloseRefused,
			start: func(t *testing.T, rig *relaySocketRig, fake *clocktest.Fake, token string) (time.Time, <-chan struct{}) {
				rig.revoke(token)
				fake.AwaitArmedAt(t, "the socket's next check, armed at its configured interval once the first one's work has returned", fake.Now().Add(testwait.PastTheRun))
				before := time.Now()
				fake.Advance(testwait.PastTheRun)
				return before, nil
			}},
		{name: "the listener's stop", code: websocket.CloseServiceRestart,
			start: func(_ *testing.T, rig *relaySocketRig, _ *clocktest.Fake, _ string) (time.Time, <-chan struct{}) {
				stopped := make(chan struct{})
				before := time.Now()
				go func() {
					defer close(stopped)
					rig.sockets.stop()
				}()
				return before, stopped
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := clocktest.New(time.Unix(0, 0))
			giveUp := testwait.Context(t)
			rec := newControlWrites(giveUp)
			held := &heldWrites{}
			brokerTransport := &http.Transport{DialContext: (&net.Dialer{}).DialContext}
			t.Cleanup(brokerTransport.CloseIdleConnections)
			rig := newRelaySocketRig(t, withSocketClock(fake), withControlWrites(rec), withHeldWrites(held), withCloseGrace(closeGrace),
				withCheckEvery(testwait.PastTheRun), withWriteWait(testwait.PastTheRun), withFlushWait(testwait.PastTheRun),
				withCheckContext(func() (context.Context, context.CancelFunc) { return context.WithCancel(giveUp) }),
				withUpgradeWait(testwait.PastTheRun), withBrokerHTTP(&http.Client{Transport: brokerTransport}),
				withPendingLimits(1<<16, 1<<30))
			const session = "ses_edge_reads_nothing"
			token := "access-token-of-a-client-that-reads-nothing"
			rig.broker.Says(token, relaySocketAnswer(session, rig.caller.JKT(), testwait.PastTheRun, relaySocketProject))

			conn, counted, socket := rig.dialCounted(t, session, token)
			subscribed := counted.read.Load()
			held.hold(t)
			flood(t, rig.owner.url, session, 1)
			held.waitHeld(t, "the socket's write of the frame to wait at the gate")
			if socket.writeMu.TryLock() {
				socket.writeMu.Unlock()
				t.Fatal("the socket's write of the frame waits at the gate without the writer's lock, want the lock held through the write")
			}
			flood(t, rig.owner.url, session, 1)
			testwait.Until(t, "the socket to hold a frame behind the one it is writing", func() (int, bool) {
				frames, _ := socket.held()
				return frames, frames > 1
			})

			fake.AwaitArmedAt(t, "the socket's first check, at its configured interval", fake.Now().Add(testwait.PastTheRun))
			fake.Advance(testwait.PastTheRun)
			if ping := testwait.Receive(t, "the first check's ping", rec.calls); ping.kind != websocket.PingMessage {
				t.Fatalf("the first check wrote a control frame of type %d, want its ping (%d)", ping.kind, websocket.PingMessage)
			}
			if !socket.pinging.Load() {
				t.Fatal("the first check's ping waits behind the held frame with no ping marked in flight, want the mark set until its write returns")
			}
			before, stopped := row.start(t, rig, fake, token)
			if stopped != nil {
				t.Cleanup(func() {
					held.release()
					_ = conn.Close()
					joinWorker(t, "the listener's stop worker to return during cleanup", stopped)
				})
			}

			closing := testwait.Receive(t, "the socket's close write", rec.calls)
			if closing.kind != websocket.CloseMessage || closing.code != row.code {
				t.Fatalf("the socket wrote a control frame of type %d and code %d, want its close (%d) of code %d", closing.kind, closing.code, websocket.CloseMessage, row.code)
			}
			if closing.deadline.Before(before.Add(closeGrace)) || closing.deadline.After(closing.origin.Add(closeGrace)) {
				t.Fatalf("the close write's deadline is %s past the moment before the close and %s past the write, want the grace (%s) past the close's start, between the two", closing.deadline.Sub(before), closing.deadline.Sub(closing.origin), closeGrace)
			}
			err := testwait.Receive(t, "the close write's error", closing.err)
			if timeout, ok := errors.AsType[net.Error](err); !ok || !timeout.Timeout() {
				t.Fatalf("the close write behind the held writer returned %v, want the timeout of its deadline", err)
			}

			ended := make(chan error, 1)
			readerDone := make(chan struct{})
			t.Cleanup(func() {
				held.release()
				_ = conn.Close()
				joinWorker(t, "the stalled client's reader to stop", readerDone)
			})
			go func() {
				defer close(readerDone)
				_, _, err := conn.ReadMessage()
				ended <- err
			}()
			readErr := testwait.Receive(t, "the client's read to end, with the frame's write still held", ended)
			if read := counted.read.Load() - subscribed; read != 0 {
				t.Fatalf("the client read %d bytes before its read ended (%v), want none: the frame's write is held at the gate", read, readErr)
			}
			if waiting := held.waiting.Load(); waiting != 1 {
				t.Fatalf("%d writes wait at the gate as the client's read ends, want the frame's one", waiting)
			}
			if stopped != nil {
				testwait.Receive(t, "the listener's stop to return, with the frame's write still held", stopped)
			}

			held.release()
			testwait.Until(t, "the replica to let the socket go once its held write was let through", func() (int, bool) {
				holds := rig.holds(session)
				return holds, holds == 0
			})
		})
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it requires the socket to drop within 12 s (relaySocketWriteWait + relaySocketCloseGrace + 1 s) of its write blocking, a write whose own deadline is 10 s.
func TestARelaySocketWhoseWriteFailsIsDroppedAtOnce(t *testing.T) {
	held := &heldWrites{deadlines: true}
	rig := newRelaySocketRig(t, withCheckEvery(time.Hour), withHeldWrites(held))
	const session = "ses_edge_write_fails"
	token := "access-token-of-a-socket-whose-write-fails"
	rig.broker.Says(token, relaySocketAnswer(session, rig.caller.JKT(), 2*time.Hour, relaySocketProject))
	conn, _ := rig.dialStalled(t, session, token)
	sending := make(chan struct{})
	senderDone := make(chan struct{})
	t.Cleanup(func() {
		close(sending)
		_ = conn.Close()
		joinWorker(t, "the stalled client's sender to stop", senderDone)
	})
	go func() {
		defer close(senderDone)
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
	held.hold(t)
	flood(t, rig.owner.url, session, 1)
	held.waitHeld(t, "the socket's data write to wait at the gate")
	blocked := time.Now()
	within := relaySocketWriteWait + relaySocketCloseGrace + time.Second
	if !testwait.Holds(within, 10*time.Millisecond, func() bool { return rig.holds(session) == 0 }) {
		t.Fatalf("the socket was still open %s after its write blocked, want it dropped within %s of the write's deadline", time.Since(blocked).Round(time.Millisecond), relaySocketCloseGrace)
	}
	t.Logf("the socket was dropped %s after its write blocked", time.Since(blocked).Round(time.Millisecond))
}

func TestARelaySocketWhoseSubscriptionFallsBehindClosesSlowConsumer(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t, withCheckEvery(time.Hour), withCloseGrace(time.Hour))
	const session = "ses_edge_slow_consumer"
	token := "access-token-of-a-slow-consumer"
	rig.broker.Says(token, relaySocketAnswer(session, rig.caller.JKT(), time.Hour, relaySocketProject))
	conn, socket := rig.dialStalled(t, session, token)
	if err := socket.awaitSubscription(t).SetPendingLimits(1<<16, 1<<30); err != nil {
		t.Fatalf("raise the subscription's pending limits: %v", err)
	}
	socket.writeMu.Lock()
	t.Cleanup(sync.OnceFunc(socket.writeMu.Unlock))
	client := startRelaySocketClient(t, conn)
	flood(t, rig.owner.url, session, 80)
	err := testwait.Receive(t, "the socket whose pump is held to end, after 80 frames of 512 KiB came at once", client.closed)
	var closed *websocket.CloseError
	if !errors.As(err, &closed) || closed.Code != websocket.CloseTryAgainLater || closed.Text != relaySocketReasonSlowConsumer {
		heldMsgs, heldBytes := socket.held()
		t.Fatalf("the socket that fell behind ended with %v, want a close %d %q (it holds %d frames, %d bytes)", err, websocket.CloseTryAgainLater, relaySocketReasonSlowConsumer, heldMsgs, heldBytes)
	}
}

const relaySocketFrameWire = 700 << 10

//nolint:paralleltest // it reads every goroutine's stack (runtime.Stack in awaitControlWriteWaiting) for a close waiting in WriteControl, which another test's socket would also match.
func TestARelaySocketsCloseGoesBetweenTheFragmentsOfAFrame(t *testing.T) {
	held := &heldWrites{}
	rig := newRelaySocketRig(t, withCheckEvery(time.Hour), withPendingLimits(2, 1<<30), withCloseGrace(time.Hour), withWriteWait(time.Hour), withHeldWrites(held))
	const session = "ses_edge_held_writer"
	token := "access-token-of-a-held-writer"
	rig.broker.Says(token, relaySocketAnswer(session, rig.caller.JKT(), time.Hour, relaySocketProject))
	conn, counted, socket := rig.dialCounted(t, session, token)
	if err := socket.awaitSubscription(t).SetPendingLimits(1<<16, 1<<30); err != nil {
		t.Fatalf("raise the subscription's pending limits: %v", err)
	}
	client := startRelaySocketClient(t, conn)
	before := counted.read.Load()
	held.hold(t)
	flood(t, rig.owner.url, session, 1)
	held.waitHeld(t, "the socket's write of the first frame to wait at the gate")
	flood(t, rig.owner.url, session, 2)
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

//nolint:paralleltest // it reads every goroutine's stack (runtime.Stack in awaitControlWriteWaiting) for a ping waiting in WriteControl, which another test's socket would also match.
func TestARelaySocketsPingGoesBetweenTheFragmentsOfAFrame(t *testing.T) {
	held := &heldWrites{}
	rig := newRelaySocketRig(t, withCheckEvery(time.Hour), withPendingLimits(1<<16, 1<<30), withWriteWait(time.Hour), withHeldWrites(held))
	const session = "ses_edge_held_ping"
	token := "access-token-of-a-held-pinged-writer"
	rig.broker.Says(token, relaySocketAnswer(session, rig.caller.JKT(), time.Hour, relaySocketProject))
	conn, counted, socket := rig.dialCounted(t, session, token)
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
	readerDone := make(chan struct{})
	t.Cleanup(func() {
		_ = conn.Close()
		joinWorker(t, "the fragment client's reader to stop", readerDone)
	})
	go func() {
		defer close(readerDone)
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
	flood(t, rig.owner.url, session, 1)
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

//nolint:paralleltest // it requires the socket to stay open through a 1 s quiet window (stillOpen(time.Second)) after nats.go dropped frames ahead of its queue.
func TestARelaySocketStaysOpenWhenTheNATSClientDropsAFrameAheadOfItsQueue(t *testing.T) {
	rig := newRelaySocketRig(t, withCheckEvery(time.Hour))
	const session, sent = "ses_edge_nats_drops", 6
	client, _ := rig.open(t, session)
	client.subscribeOwn(session)
	socket := rig.openSocket(t, session)
	sub := socket.awaitSubscription(t)
	if err := sub.SetPendingLimits(2, 1<<30); err != nil {
		t.Fatalf("lower the subscription's pending limits: %v", err)
	}
	unlock := sync.OnceFunc(socket.queueMu.Unlock)
	socket.queueMu.Lock()
	defer unlock()
	flood(t, rig.owner.url, session, sent)
	var kept, dropped int
	accounted := testwait.HeldBeforeGiveUp(t, func() bool {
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
		if frame := client.next(testwait.UntilGiveUp(t)); frame.Op != "msg" {
			t.Fatalf("frame %d of the %d nats.go kept reached the client as %s, want a msg", i+1, kept, frame.raw)
		}
	}
	client.stillOpen(time.Second, "frames nats.go dropped ahead of the queue")
}

func TestARelaySocketsReplicaHoldsNoMoreThanItsBudget(t *testing.T) {
	t.Parallel()
	const budget, frames = 8 << 20, 20
	rig := newRelaySocketRig(t, withCheckEvery(time.Hour), withPendingLimits(1<<16, 1<<30), withReplicaBudget(budget))
	sessions := []string{"ses_edge_budget_a", "ses_edge_budget_b", "ses_edge_budget_c", "ses_edge_budget_d"}
	conns := make([]*websocket.Conn, len(sessions))
	sockets := make([]*relaySocket, len(sessions))
	unlocks := make([]func(), len(sessions))
	for i, session := range sessions {
		token := "access-token-of-" + session
		rig.broker.Says(token, relaySocketAnswer(session, rig.caller.JKT(), time.Hour, relaySocketProject))
		conns[i], sockets[i] = rig.dialStalled(t, session, token)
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
		joinWorker(t, "the byte-budget observer to stop", watched)
	})
	t.Cleanup(stopWatching)
	for _, session := range sessions {
		flood(t, rig.owner.url, session, frames)
	}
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

func TestARelaySocketPastTheListenersCapIsRefused503(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t, withMaxSockets(2))
	first, _ := rig.open(t, "ses_edge_cap_a")
	rig.open(t, "ses_edge_cap_b")
	const third = "ses_edge_cap_c"
	token := "access-token-of-the-socket-past-the-cap"
	rig.broker.Says(token, relaySocketAnswer(third, rig.caller.JKT(), time.Hour, relaySocketProject))
	_, response, err := rig.dialAs(t, third, rig.upgradeHeader(t, third, token), relaySubprotocol)
	if err == nil || response == nil || response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("a socket past the replica's cap of 2 = %v (%s), want 503", err, describeUpgrade(response))
	}
	requireUpgradeCode(t, "a socket past the replica's cap of 2", response, listenerwire.CodeRelaySocketsFull)
	if err := first.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(testwait.UntilGiveUp(t))); err != nil {
		t.Fatalf("close the first socket: %v", err)
	}
	if !testwait.Holds(listenerWaitBound(t), 10*time.Millisecond, func() bool { return rig.holds("ses_edge_cap_a") == 0 }) {
		t.Fatal("the replica still holds the first socket the time this package gives a wait after its client closed it")
	}
	rig.openWith(t, third, token)
}

func TestARelaySocketClosesOnABinaryFrame(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t)
	const session = "ses_edge_binary"
	client, _ := rig.open(t, session)
	client.subscribeOwn(session)
	client.sendRaw(websocket.BinaryMessage, []byte(`{"op":"unsub","sid":1}`))
	if code, text := client.closeCode(testwait.UntilGiveUp(t)); code != websocket.CloseUnsupportedData || text != relaySocketReasonTextOnly {
		t.Fatalf("a binary frame closed the socket %d %q, want %d %q", code, text, websocket.CloseUnsupportedData, relaySocketReasonTextOnly)
	}
}

func TestARelaySocketClosesWhenItsSubscriptionIsLost(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t)
	const session = "ses_edge_lost_subscription"
	client, _ := rig.open(t, session)
	client.subscribeOwn(session)
	rig.client.Close()
	if code, text := client.closeCode(testwait.UntilGiveUp(t)); code != websocket.CloseTryAgainLater || text != relaySocketReasonNATSUnavailable {
		if testwait.PastGiveUp(client.giveUp) {
			t.Fatalf("the close %d %q of a socket whose subscription was lost: gave up at the test's give-up; the socket closed past it: %d %q", websocket.CloseTryAgainLater, relaySocketReasonNATSUnavailable, code, text)
		}
		t.Fatalf("a socket whose subscription was lost closed %d %q, want %d %q", code, text, websocket.CloseTryAgainLater, relaySocketReasonNATSUnavailable)
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it requires the socket to close within 4 s (closeCode(4 * time.Second)) of opening with a token that expires in 2 s.
func TestAnOpenSocketClosesAtItsTokensExpiry(t *testing.T) {
	rig := newRelaySocketRig(t, withCheckEvery(time.Hour))
	const session = "ses_edge_expiring"
	token := "access-token-that-expires-in-two-seconds"
	rig.broker.Says(token, relaySocketAnswer(session, rig.caller.JKT(), 2*time.Second, relaySocketProject))
	client := rig.openWith(t, session, token)
	if code, text := client.closeCode(4 * time.Second); code != relaySocketCloseExpired || text != relaySocketReasonExpired {
		t.Fatalf("the socket closed %d %q at its token's expiry, want %d %q\n%s", code, text, relaySocketCloseExpired, relaySocketReasonExpired, rig.logs.String())
	}
}

// If this test fails because it is brittle, delete it.
func TestARelaySocketDropsItsConnectionWhenTheClientAnswersTheClose(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		close func(t *testing.T, rig *relaySocketRig, fake *clocktest.Fake, client *relaySocketClient, token string)
		code  int
		text  string
	}{
		{name: "a 4403 the check writes", code: relaySocketCloseRefused, text: relaySocketReasonRefused,
			close: func(t *testing.T, rig *relaySocketRig, fake *clocktest.Fake, _ *relaySocketClient, token string) {
				fake.AwaitArmed(t, "the socket's check at its token's expiry", 1)
				rig.revoke(token)
				fake.Advance(testwait.PastTheRun)
			}},
		{name: "a 1003 the reader writes", code: websocket.CloseUnsupportedData, text: relaySocketReasonTextOnly,
			close: func(_ *testing.T, _ *relaySocketRig, _ *clocktest.Fake, client *relaySocketClient, _ string) {
				client.sendRaw(websocket.BinaryMessage, []byte(`{"op":"unsub","sid":1}`))
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := clocktest.New(time.Now())
			rig := newRelaySocketRig(t, withExpiryTimer(fake.NewTimer), withCheckEvery(testwait.PastTheRun), withCloseGrace(testwait.PastTheRun))
			client, token := rig.open(t, "ses_edge_close_answered")
			row.close(t, rig, fake, client, token)
			if code, text := client.closeCode(testwait.UntilGiveUp(t)); code != row.code || text != row.text {
				t.Fatalf("the socket closed %d %q, want %d %q", code, text, row.code, row.text)
			}
			closed := time.Now()
			raw := client.conn.NetConn()
			giveUp, _ := testwait.GiveUpAt(t)
			if err := raw.SetReadDeadline(giveUp); err != nil {
				t.Fatalf("set the read deadline: %v", err)
			}
			_, err := raw.Read(make([]byte, 1))
			ended := time.Since(closed)
			if errors.Is(err, os.ErrDeadlineExceeded) {
				t.Fatalf("the connection after the answered close was still open %s later: gave up at the test's give-up waiting for the listener's end of it (EOF)", ended.Round(time.Millisecond))
			}
			if !errors.Is(err, io.EOF) {
				t.Fatalf("the connection after the answered close read %v, want the listener's end of it (EOF)", err)
			}
			t.Logf("the connection ended %s after the answered close", ended.Round(time.Millisecond))
		})
	}
}

func TestARelaySocketOfAPromptClientTakesABacklogPastItsPendingLimits(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t, withCheckEvery(time.Hour))
	const session, backlog = "ses_edge_backlog", 300
	rig.owner.subscribe(t, consumerRegistration(session, "epoch-1"))
	stored := map[string]bool{}
	for range backlog {
		item, _ := rig.owner.storeEvent(t, contracts.LegacyAgentSubject(session))
		stored[item.EventID] = true
	}
	client, _ := rig.open(t, session)
	client.subscribeOwn(session)
	for range 2 {
		client.pub(nextMsgFrame(t, client).Reply, bus.RelayReplyReceived)
	}
	awaitAckState(t, rig.owner.consumers, session, relayEdgeInFlight, 0)
	awaitSessionConsumerStored(t, rig.owner.harness.client.Conn, session)
	rig.owner.subscribe(t, consumerRegistration(session, "epoch-2"))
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
			client.pub(frame.Reply, bus.RelayReplyDone)
		case err := <-client.closed:
			t.Fatalf("the socket of a prompt client closed after %d of %d frames: %v\n%s", len(seen), backlog, err, rig.logs.String())
		case <-deadline:
			t.Fatalf("the socket of a prompt client was sent %d of %d frames within the time this package gives a wait", len(seen), backlog)
		}
	}
	client.stillOpen(time.Second, "after the backlog")
}

func TestARelaySocketClosesOnAFrameOverItsReadLimit(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t)
	const session = "ses_edge_oversized"
	client, _ := rig.open(t, session)
	padding := strings.Repeat("a", relaySocketReadLimit-200)
	client.send(map[string]any{"op": "pub", "subject": "notifications.envoy.relayreply.padded", "data": "", "padding": padding})
	if frame := client.next(testwait.UntilGiveUp(t)); frame.Code != "publish_not_granted" {
		t.Fatalf("a frame under the bound was answered %s, want it read and refused publish_not_granted", frame.raw)
	}
	client.send(map[string]any{"op": "pub", "subject": "notifications.envoy.relayreply.padded", "data": "", "padding": padding + strings.Repeat("a", 400)})
	if code, _ := client.closeCode(testwait.UntilGiveUp(t)); code != websocket.CloseMessageTooBig {
		t.Fatalf("a frame over the bound closed the socket %d, want %d", code, websocket.CloseMessageTooBig)
	}
}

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
			bound := testwait.Remaining(t, testwait.Margin())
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
		if testwait.PastGiveUp(client.giveUp) {
			t.Fatalf("no pong after a well-formed sub by the test's give-up; the socket closed past it: %v", err)
		}
		t.Fatalf("a well-formed sub closed the socket: %v", err)
	case <-client.giveUp.Done():
		t.Fatal("no pong after a well-formed sub by the test's give-up")
	}
}

func TestARelaySocketRefusesASubscriptionPastItsLimit(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t)
	const session = "ses_edge_many_subs"
	client, _ := rig.open(t, session)
	held := rig.client.Connection().NumSubscriptions()
	client.sub(1, bus.DeliverSubject(session))
	client.sub(2, bus.DeliverSubject(session))
	frame := client.next(testwait.UntilGiveUp(t))
	if frame.Op != "err" || frame.Code != relayErrSubscriptionLimit || frame.sid(t) != 2 {
		t.Fatalf("a second sub was answered %s, want err %s for sid 2", frame.raw, relayErrSubscriptionLimit)
	}
	if now := rig.client.Connection().NumSubscriptions(); now != held+1 {
		t.Fatalf("the replica holds %d subscriptions for the socket, want the one it took", now-held)
	}
	publishRelayFrame(t, rig.owner.url, session, natsgo.Header{})
	if got := client.next(testwait.UntilGiveUp(t)); got.Op != "msg" || got.sid(t) != 1 {
		t.Fatalf("the socket sent %s, want a msg under sid 1", got.raw)
	}
	client.none(time.Second, "a frame sent once")
	client.stillOpen(time.Second, "a sub past the limit")
}

func TestARelaySocketHandlesASubWholeBeforeItReadsTheNextFrame(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t, withSocketNATSLatency(400*time.Millisecond))
	const session = "ses_edge_in_order"
	client, _ := rig.open(t, session)
	client.sub(1, bus.DeliverSubject(session))
	client.sub(2, bus.DeliverSubject("ses_someone_else"))
	if frame := client.next(testwait.UntilGiveUp(t)); frame.Code != "subject_not_granted" || frame.sid(t) != 2 {
		t.Fatalf("the second sub was answered %s, want err subject_not_granted for sid 2", frame.raw)
	}
	sent := publishRelayFrame(t, rig.owner.url, session, natsgo.Header{})
	select {
	case frame := <-client.frames:
		if frame.Op != "msg" || frame.sid(t) != 1 || frame.Reply != sent.Reply {
			t.Fatalf("the message published once the second sub was answered reached the socket as %s, want the msg %s under sid 1", frame.raw, sent.Reply)
		}
	case <-time.After(listenerWaitBound(t)):
		t.Fatalf("the message %s published once the second sub was answered never reached the socket: the second sub was answered before the first's subscribe was held", sent.Reply)
	}
}

func TestAPingAfterASubIsAnsweredAfterTheSubscribe(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t, withSocketNATSLatency(400*time.Millisecond))
	const session = "ses_edge_flush"
	client, _ := rig.open(t, session)
	client.sub(1, bus.DeliverSubject(session))
	client.ping()
	select {
	case <-client.pongs:
	case <-time.After(listenerWaitBound(t)):
		t.Fatal("no pong within the time this package gives a wait, after the ping")
	}
	sent := publishRelayFrame(t, rig.owner.url, session, natsgo.Header{})
	select {
	case frame := <-client.frames:
		if frame.Op != "msg" || frame.Reply != sent.Reply {
			t.Fatalf("the socket sent %s, want the msg %s published the moment the pong arrived", frame.raw, sent.Reply)
		}
	case <-time.After(listenerWaitBound(t)):
		t.Fatalf("the message %s published the moment the pong arrived never reached the socket: the pong came before the subscribe was held", sent.Reply)
	}
}

func TestARelaySocketCarriesEveryValueOfAHeaderInOrder(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t)
	const session = "ses_edge_headers"
	client, _ := rig.open(t, session)
	client.subscribed(7, bus.DeliverSubject(session))

	want := natsgo.Header{"X-Repeated": {"first", "second", "third"}, "lower-case-Name": {"kept"}}
	publishRelayFrame(t, rig.owner.url, session, want)
	frame := client.next(testwait.UntilGiveUp(t))
	if len(frame.Headers) != len(want) {
		t.Fatalf("the frame carries the headers %v, want exactly %v", frame.Headers, want)
	}
	for name, values := range want {
		if got := frame.Headers[name]; !slices.Equal(got, values) {
			t.Fatalf("the frame carries %s: %q, want %q in that order (all of %s)", name, got, values, frame.raw)
		}
	}

	bare := publishRelayFrame(t, rig.owner.url, session, nil)
	frame = client.next(testwait.UntilGiveUp(t))
	if subjects := frame.Headers[bus.RelayHeaderSubject]; len(frame.Headers) != 1 || !slices.Equal(subjects, bare.Header.Values(bus.RelayHeaderSubject)) {
		t.Fatalf("a frame of a message carrying only the relay's header is %s, want exactly %s %v", frame.raw, bus.RelayHeaderSubject, bare.Header.Values(bus.RelayHeaderSubject))
	}
}

func TestANonEdgeListenerServesNoRelaySocket(t *testing.T) {
	t.Parallel()
	routes := http.NewServeMux()
	logger := logging.NewWithWriter("not-edge", &logtest.Buffer{})
	registerV1Routes(routes, &listenerDeps{}, "not-edge", logger)
	server := httptest.NewServer(apiAuth(listenerAPIAuth{logger: logger}, routes))
	t.Cleanup(server.Close)
	const session = "ses_not_on_an_edge"

	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, server.URL+relaySocketPath(session), nil)
	if err != nil {
		t.Fatalf("build the GET: %v", err)
	}
	plain, err := server.Client().Do(request)
	if err != nil {
		t.Fatalf("GET %s: %v", relaySocketPath(session), err)
	}
	_ = plain.Body.Close()
	if plain.StatusCode != http.StatusNotFound {
		t.Fatalf("GET %s on a listener that is not an edge = %d, want 404", relaySocketPath(session), plain.StatusCode)
	}
	dialer := websocket.Dialer{Subprotocols: []string{relaySubprotocol}, HandshakeTimeout: testwait.UntilGiveUp(t)}
	conn, response, err := dialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+relaySocketPath(session), nil)
	if conn != nil {
		t.Cleanup(func() { _ = conn.Close() })
	}
	if err == nil || response == nil || response.StatusCode != http.StatusNotFound {
		t.Fatalf("an upgrade of %s on a listener that is not an edge = %v (%s), want 404", relaySocketPath(session), err, describeUpgrade(response))
	}

	rig := newRelaySocketRig(t)
	rig.open(t, session)
}

func TestTheRelaySocketPassesTheSessionsOwnFormsShownUnderItsAgentSubject(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t)
	met := metrics.New()
	at := time.Now()
	rig.sockets.repositories = &edgeRepositories{now: func() time.Time { return at }, withheld: newEdgeWithheldCounter(met), answers: map[string]repositoryAnswer{
		relaySocketProject: {repositories: []string{"acme/pub"}, readAt: at},
	}}
	const session, other = "ses_edge_own_forms", "ses_edge_other_forms"
	own := contracts.LegacyAgentSubject(session)
	rig.owner.subscribe(t, consumerRegistration(session, "epoch-1"))
	client, _ := rig.open(t, session)
	client.subscribeOwn(session)

	directTo := func(session string) []byte {
		return withTopic(t, personsSend(t, session, session, "", "Look at the build.", "", "m-1:steer"), contracts.AgentSubject(contracts.NoProject, session))
	}
	mergeState := listenerTestEnvelope(own, "merge-state-"+id.New())
	mergeState.Source = "github"
	mergeState.Payload = `{"kind":"merge_state","repo":"acme/pub"}`
	for _, row := range []struct {
		name, subject string
		data          []byte
	}{
		{"Dispatch's direct message on its Dispatch form of no project", "notifications.dispatch.agent._." + session, directTo(session)},
		{"Dispatch's copy of PRIV's event on its Dispatch form of PRIV", "notifications.dispatch.agent." + relaySocketProject + "." + session,
			dispatchComment(t, relaySocketProject, "a comment", contracts.AgentSubject(relaySocketProject, session), "")},
		{"a merge-state copy", "notifications.github._._.merge_state." + session + ".acme.pub.1", marshalListenerEnvelope(t, mergeState)},
	} {
		ack, err := rig.owner.harness.client.JS().Publish(row.subject, row.data)
		if err != nil {
			t.Fatalf("store %s on %s: %v", row.name, row.subject, err)
		}
		frame := client.next(listenerWaitBound(t))
		if frame.Op != "msg" {
			t.Fatalf("the socket sent %s, want the frame of %s", frame.raw, row.name)
		}
		if shown := frame.Headers[bus.RelayHeaderSubject]; !slices.Equal(shown, []string{own}) {
			t.Errorf("the frame of %s names %s %v, want %s alone", row.name, bus.RelayHeaderSubject, shown, own)
		}
		if seqs := frame.Headers[bus.RelayHeaderStreamSeq]; !slices.Equal(seqs, []string{strconv.FormatUint(ack.Sequence, 10)}) || !bytes.Equal(frame.data(t), row.data) {
			t.Errorf("the frame of %s is at %v carrying %.200s, want the bytes stored at %d", row.name, seqs, frame.data(t), ack.Sequence)
		}
		client.pub(frame.Reply, bus.RelayReplyDone)
		awaitAcked(t, rig.owner.consumers, session, ack.Sequence)
	}

	publisher := testnats.Connect(t, rig.owner.url)
	for _, fault := range []struct {
		shown string
		data  []byte
	}{
		{"notifications.dispatch.agent._." + other, directTo(other)},
		{own, marshalListenerEnvelope(t, listenerTestEnvelope(contracts.AgentSubject(contracts.NoProject, other), "fault-"+id.New()))},
		{"notifications.envoy.brokerwake." + session, marshalListenerEnvelope(t, listenerTestEnvelope(contracts.RoleSubject(relaySocketOtherProject, "lead-reviewer"), "fault-"+id.New()))},
		{"notifications.dispatch.agent._." + session, directTo(session)},
	} {
		if err := publisher.PublishMsg(&natsgo.Msg{Subject: bus.DeliverSubject(session), Reply: relayFrameReceipt(session),
			Header: natsgo.Header{bus.RelayHeaderSubject: []string{fault.shown}}, Data: fault.data}); err != nil {
			t.Fatalf("publish a frame shown under %s: %v", fault.shown, err)
		}
	}
	flushed, release := clock.WithShownDeadline(testwait.Context(t))
	t.Cleanup(release)
	if err := publisher.FlushWithContext(flushed); err != nil {
		t.Fatalf("flush the frames: %v", err)
	}
	marker, _ := rig.owner.storeEvent(t, own)
	frame := client.next(listenerWaitBound(t))
	var item contracts.Envelope
	if frame.Op != "msg" || json.Unmarshal(frame.data(t), &item) != nil || item.EventID != marker.EventID {
		t.Fatalf("the socket sent %.300s before the marker %s, want nothing before it", frame.raw, marker.EventID)
	}
	for reason, want := range map[string]int64{withheldShownFormSubject: 3, withheldProjectNotHeld: 1} {
		if got := withheldOn(t, met, reason); got != want {
			t.Errorf("the socket counted %d frames withheld under %s, want %d", got, reason, want)
		}
	}
}
