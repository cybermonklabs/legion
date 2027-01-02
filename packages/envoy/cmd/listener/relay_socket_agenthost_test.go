package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/agenthost/abi"
	hostrelay "github.com/sjawhar/envoy/agenthost/relay"
	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/envoysettings"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	agentHostPingEvery   = 10 * time.Second
	agentHostFrameBound  = 10 * time.Second
	agentHostHeldFor     = 500 * time.Millisecond
	agentHostTokenWait   = time.Second
	agentHostTokenWaitAt = 3 * time.Second
)

func TestTheAgentHostsRelayTakesAFrameAsTheListenerSendsItAndSendsItsReceipts(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t)
	const session = "ses_agent_host_frame"
	if hostrelay.DeliverySubject(session) != bus.DeliverSubject(session) {
		t.Fatalf("the client subscribes to %s, want %s, the one subject the listener grants the session", hostrelay.DeliverySubject(session), bus.DeliverSubject(session))
	}
	host := newAgentHost(t, rig, session)
	reference, _ := rig.open(t, session)
	reference.subscribeOwn(session)
	host.run(t, true)
	agentHostSubscribed(t, rig, session, 2)

	header := natsgo.Header{
		"X-Repeated":            {"first", "second", "third"},
		"lower-case-Name":       {"kept"},
		bus.RelayHeaderProjects: {relaySocketProject},
	}
	sent := publishAgentHostFrame(t, rig.owner.url, session, header, "~~~~~~ ?????? ünïcödé")
	wire := reference.next(testwait.UntilGiveUp(t))
	if wire.Op != "msg" {
		t.Fatalf("the reference socket got %s, want the msg", wire.raw)
	}
	if !strings.Contains(wire.Data, "+") || !strings.Contains(wire.Data, "/") {
		t.Fatalf("UNKNOWN: the frame's data went out as %q, which holds no + or /, so it does not tell standard base64 from the URL alphabet", wire.Data)
	}
	if _, kept := wire.Headers[bus.RelayHeaderProjects]; kept {
		t.Fatalf("UNKNOWN: the listener sent %s, want it stripped as relaySocket.forward strips it", wire.raw)
	}

	frame := host.frame(t, "the frame the listener relayed")
	if frame.Subject != bus.DeliverSubject(session) || frame.Subject != wire.Subject {
		t.Errorf("the frame reached Frames on %q, want %q, the subject the listener sent", frame.Subject, wire.Subject)
	}
	if frame.Reply != sent.Reply || frame.Reply != wire.Reply {
		t.Errorf("the frame reached Frames with the reply %q, want %q, the reply the listener sent", frame.Reply, wire.Reply)
	}
	if !maps.EqualFunc(frame.Header, wire.Headers, slices.Equal) {
		t.Errorf("the frame reached Frames with the headers %v, want exactly %v, the headers the listener sent", frame.Header, wire.Headers)
	}
	published := maps.Clone(sent.Header)
	delete(published, bus.RelayHeaderProjects)
	if !maps.EqualFunc(frame.Header, published, slices.Equal) {
		t.Errorf("the frame reached Frames with the headers %v, want every header published but %s, each value in order: %v", frame.Header, bus.RelayHeaderProjects, published)
	}
	if !bytes.Equal(frame.Data, wire.data(t)) || !bytes.Equal(frame.Data, sent.Data) {
		t.Errorf("the frame reached Frames with the data %q, want the %q the listener sent byte for byte", frame.Data, wire.data(t))
	}
	if t.Failed() {
		return
	}

	watcher := testnats.Connect(t, rig.owner.url)
	t.Cleanup(watcher.Close)
	receipts, err := watcher.SubscribeSync(frame.Reply)
	if err != nil {
		t.Fatalf("watch the frame's reply subject: %v", err)
	}
	if err := watcher.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the receipt watcher: %v", err)
	}
	for _, word := range []string{bus.RelayReplyReceived, bus.RelayReplyDone} {
		if err := host.client.Publish(frame.Reply, []byte(word)); err != nil {
			t.Fatalf("publish %q on the frame's reply: %v", word, err)
		}
	}
	for _, word := range []string{bus.RelayReplyReceived, bus.RelayReplyDone} {
		msg, err := receipts.NextMsg(listenerWaitBound(t))
		if err != nil || string(msg.Data) != word {
			var got []byte
			if msg != nil {
				got = msg.Data
			}
			t.Fatalf("the receipt subject carried %q (%v), want %q, which the client published through its socket\n%s", got, err, word, rig.logs.String())
		}
	}
	var refusal *hostrelay.RefusalError
	if err := host.client.Publish(frame.Reply, []byte("not a receipt word")); !errors.As(err, &refusal) || refusal.Code != relayErrPublishNotGranted || refusal.Subject != frame.Reply {
		t.Fatalf("a publish of no receipt word on the frame's reply answered %v, want the listener's %s refusal for %s", err, relayErrPublishNotGranted, frame.Reply)
	}

	upgrades := host.front.upgrades()
	if len(upgrades) != 1 || upgrades[0].status != http.StatusSwitchingProtocols || upgrades[0].path != relaySocketPath(session) ||
		upgrades[0].token != host.broker.token(1) || upgrades[0].protocol != relaySubprotocol {
		t.Fatalf("the client's upgrades were %+v, want one of %s with the subprotocol %s and the broker's token %q, answered 101", upgrades, relaySocketPath(session), relaySubprotocol, host.broker.token(1))
	}
	if trades := host.broker.trades(); trades != 1 {
		t.Fatalf("the client traded %d times at its broker, want once for a socket that never closed", trades)
	}
	if !host.client.Connected() {
		t.Fatal("the client reports no open socket after the refused publish, want the socket it opened")
	}
}

func TestTheAgentHostsRelaySubscribeReturnsOnceTheListenerHoldsTheSubscription(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t, withSocketNATSLatency(400*time.Millisecond))
	const session = "ses_agent_host_subscribe"
	host := newAgentHost(t, rig, session)
	host.run(t, false)
	host.awaitConnected(t)
	if err := host.client.Subscribe(hostrelay.DeliverySubject(session)); err != nil {
		t.Fatalf("subscribe to the session's deliver subject: %v", err)
	}

	sent := publishRelayFrame(t, rig.owner.url, session, nil)
	frame, ok := testwait.Within(host.client.Frames(), agentHostFrameBound)
	if !ok || !bytes.Equal(frame.Data, sent.Data) {
		t.Fatalf("the frame published the moment Subscribe returned reached Frames as %+v (%t) within %s, want it: Subscribe returned before the listener held the subscription", frame, ok, agentHostFrameBound)
	}
	if err := host.client.Flush(testwait.Context(t)); err != nil {
		t.Fatalf("flush after the subscription: %v", err)
	}
}

func TestTheAgentHostsRelayCountsAsConnectedAndFlushesOnlyOnceTheListenerHoldsTheSubscriptionItSendsOnANewSocket(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t)
	const session = "ses_agent_host_resubscribe"
	host := newAgentHost(t, rig, session)
	host.run(t, true)
	agentHostSubscribed(t, rig, session, 1)
	host.awaitConnected(t)

	release := host.front.holdNext()
	t.Cleanup(release)
	host.front.cut(0)
	host.front.awaitUpgrade(t, 1)
	flushed := make(chan error, 1)
	go func() { flushed <- host.client.Flush(testwait.Context(t)) }()
	first := testwait.Until(t, "the client's first frame on its new socket", func() ([]agentHostWire, bool) {
		sent := host.front.fromClient(1)
		return sent, len(sent) > 0
	})[0]
	var resubscribe agentHostRequest
	if first.opcode != websocket.TextMessage || json.Unmarshal(first.payload, &resubscribe) != nil || resubscribe.Op != "sub" || resubscribe.Subject != bus.DeliverSubject(session) {
		t.Fatalf("the client's first frame on its new socket was opcode %d %q, want the sub of %s before anything else", first.opcode, first.payload, bus.DeliverSubject(session))
	}
	held := time.Now().Add(agentHostHeldFor)
	for time.Now().Before(held) {
		if host.client.Connected() {
			t.Fatalf("the client counts as connected while the listener has not yet taken the subscription it sent on its new socket")
		}
		select {
		case err := <-flushed:
			t.Fatalf("Flush answered %v while the listener had not yet taken the subscription the client sent on its new socket, want it to wait", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	release()
	if err := testwait.Receive(t, "the flush to return once the listener takes the subscription", flushed); err != nil {
		t.Fatalf("the flush answered %v once the listener took the subscription, want nil", err)
	}
	if !host.client.Connected() {
		t.Fatal("the client counts as not connected after the listener answered the subscription it sent on its new socket")
	}
	agentHostSubscribed(t, rig, session, 1)
	sent := publishRelayFrame(t, rig.owner.url, session, nil)
	if frame := host.frame(t, "the frame published once Flush returned on the new socket"); !bytes.Equal(frame.Data, sent.Data) {
		t.Fatalf("the new socket relayed the data %q, want %q", frame.Data, sent.Data)
	}
}

func TestTheAgentHostsRelayOpensAgainAtOnceOnAFreshTokenWhenItsTokenExpires(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t)
	const session = "ses_agent_host_expired"
	host := newAgentHost(t, rig, session, agentHostFirstTokenLife(5*time.Second))
	host.run(t, true)
	agentHostSubscribed(t, rig, session, 1)

	closed := host.front.awaitClose(t, 0, false)
	if closed.code != relaySocketCloseExpired || closed.reason != relaySocketReasonExpired {
		t.Fatalf("the listener closed the socket %d %q once its token expired, want %d %q", closed.code, closed.reason, relaySocketCloseExpired, relaySocketReasonExpired)
	}
	next := host.front.awaitUpgrade(t, 1)
	if gap := next.at.Sub(closed.at); gap >= agentHostTokenWait {
		t.Fatalf("the client opened again %s after %d %s, want at once", gap, closed.code, closed.reason)
	}
	if next.token != host.broker.token(2) || next.status != http.StatusSwitchingProtocols {
		t.Fatalf("the client opened again with the token %q, answered %d, want the fresh token %q, answered 101: a %d drops the token it closed", next.token, next.status, host.broker.token(2), closed.code)
	}
	agentHostSubscribed(t, rig, session, 1)
	sent := publishRelayFrame(t, rig.owner.url, session, nil)
	if frame := host.frame(t, "the frame published once the socket opened again"); !bytes.Equal(frame.Data, sent.Data) {
		t.Fatalf("the reopened socket relayed the data %q, want %q", frame.Data, sent.Data)
	}
	if upgrades, trades := host.front.upgrades(), host.broker.trades(); len(upgrades) != 2 || trades != 2 {
		t.Fatalf("the client made the upgrades %+v on %d trades, want two upgrades on two trades", upgrades, trades)
	}
}

func TestTheAgentHostsRelayWaitsASecondAndOpensAgainOnAFreshTokenWhenTheListenerRefusesItsToken(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t)
	const session = "ses_agent_host_refused"
	host := newAgentHost(t, rig, session)
	host.run(t, true)
	agentHostSubscribed(t, rig, session, 1)

	rig.revoke(host.broker.token(1))
	closed := host.front.awaitClose(t, 0, false)
	if closed.code != relaySocketCloseRefused || closed.reason != relaySocketReasonRefused {
		t.Fatalf("the listener closed the socket %d %q once its token was revoked, want %d %q", closed.code, closed.reason, relaySocketCloseRefused, relaySocketReasonRefused)
	}
	next := host.front.awaitUpgrade(t, 1)
	if gap := next.at.Sub(closed.at); gap < agentHostTokenWait || gap >= agentHostTokenWaitAt {
		t.Fatalf("the client opened again %s after %d %s, want the token's first wait of %s", gap, closed.code, closed.reason, agentHostTokenWait)
	}
	if next.token != host.broker.token(2) || next.status != http.StatusSwitchingProtocols {
		t.Fatalf("the client opened again with the token %q, answered %d, want the fresh token %q, answered 101: a %d drops the token it closed", next.token, next.status, host.broker.token(2), closed.code)
	}
	agentHostSubscribed(t, rig, session, 1)
	sent := publishRelayFrame(t, rig.owner.url, session, nil)
	if frame := host.frame(t, "the frame published once the socket opened again"); !bytes.Equal(frame.Data, sent.Data) {
		t.Fatalf("the reopened socket relayed the data %q, want %q", frame.Data, sent.Data)
	}
	if upgrades, trades := host.front.upgrades(), host.broker.trades(); len(upgrades) != 2 || trades != 2 {
		t.Fatalf("the client made the upgrades %+v on %d trades, want two upgrades on two trades", upgrades, trades)
	}
}

func TestTheAgentHostsRelayOpensAgainAtOnceOnAnotherReplicaWhenItsListenerStops(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t)
	next := newRelaySocketReplica(t, rig.owner.url, relaySocketRigConfig{checkEvery: relaySocketTestCheck})
	const session = "ses_agent_host_stopping"
	host := newAgentHost(t, rig, session, agentHostAlsoOn(next))
	host.run(t, true)
	agentHostSubscribed(t, rig, session, 1)

	host.front.route(next)
	rig.sockets.stop()
	closed := host.front.awaitClose(t, 0, false)
	if closed.code != websocket.CloseServiceRestart || closed.reason != relaySocketReasonStopping {
		t.Fatalf("the stopping listener closed the socket %d %q, want %d %q", closed.code, closed.reason, websocket.CloseServiceRestart, relaySocketReasonStopping)
	}
	reopened := host.front.awaitUpgrade(t, 1)
	if gap := reopened.at.Sub(closed.at); gap >= agentHostTokenWait {
		t.Fatalf("the client opened again %s after %d %s, want at once", gap, closed.code, closed.reason)
	}
	if reopened.token != host.broker.token(1) || reopened.status != http.StatusSwitchingProtocols {
		t.Fatalf("the client opened again with the token %q, answered %d, want its token %q, answered 101: a stop is no fault of the token", reopened.token, reopened.status, host.broker.token(1))
	}
	agentHostSubscribed(t, next, session, 1)
	sent := publishRelayFrame(t, rig.owner.url, session, nil)
	if frame := host.frame(t, "the frame published once the socket opened on the other replica"); !bytes.Equal(frame.Data, sent.Data) {
		t.Fatalf("the other replica's socket relayed the data %q, want %q", frame.Data, sent.Data)
	}
	if upgrades, trades := host.front.upgrades(), host.broker.trades(); len(upgrades) != 2 || trades != 1 {
		t.Fatalf("the client made the upgrades %+v on %d trades, want two upgrades on one trade", upgrades, trades)
	}
}

func TestTheAgentHostsRelayAnswersTheListenersRefusalOfASubjectAndKeepsItsOwnSubscription(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t)
	const session = "ses_agent_host_refused_subject"
	other := "agentstream." + session + ".control"
	host := newAgentHost(t, rig, session)
	host.run(t, true)
	agentHostSubscribed(t, rig, session, 1)
	host.awaitConnected(t)

	for attempt := 1; attempt <= 2; attempt++ {
		var refusal *hostrelay.RefusalError
		if err := host.client.Subscribe(other); !errors.As(err, &refusal) || refusal.Code != relayErrSubjectNotGranted || refusal.Subject != other {
			t.Fatalf("Subscribe(%s) answered %v on attempt %d, want the listener's %s refusal for it", other, err, attempt, relayErrSubjectNotGranted)
		}
	}
	sids := map[int64]bool{}
	asked, refused := 0, 0
	for _, w := range host.front.wire() {
		if w.leg != 0 || w.opcode != websocket.TextMessage {
			continue
		}
		if w.fromClient {
			var sent agentHostRequest
			if json.Unmarshal(w.payload, &sent) == nil && sent.Op == "sub" && sent.Subject == other && sent.SID != nil {
				sids[*sent.SID] = true
				asked++
			}
			continue
		}
		var answer relayFrameRead
		if json.Unmarshal(w.payload, &answer) == nil && answer.Op == "err" && answer.Code == relayErrSubjectNotGranted && answer.SID != nil && sids[*answer.SID] {
			refused++
		}
	}
	if asked != 2 || refused != 2 {
		t.Fatalf("the client sent %d subs of %s and the listener refused %d of them, want each refusal to be the listener's answer to a sub the client sent", asked, other, refused)
	}

	sent := publishRelayFrame(t, rig.owner.url, session, nil)
	if frame := host.frame(t, "the frame published after the refusals"); !bytes.Equal(frame.Data, sent.Data) || frame.Subject != bus.DeliverSubject(session) {
		t.Fatalf("the socket relayed %+v after the refusals, want the frame on %s", frame, bus.DeliverSubject(session))
	}
	if !host.client.Connected() || host.front.legs() != 1 {
		t.Fatalf("after the refusals the client counts as connected: %t, on %d sockets, want the one socket it opened", host.client.Connected(), host.front.legs())
	}
}

func TestTheAgentHostsRelayStaysOpenAcrossItsPingIntervalsWhileTheListenerAnswersItsPings(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t)
	const session = "ses_agent_host_pings"
	host := newAgentHost(t, rig, session)
	host.run(t, true)
	agentHostSubscribed(t, rig, session, 1)
	opened := host.front.awaitUpgrade(t, 0).at

	across := 2*agentHostPingEvery + time.Second
	pings := testwait.Until(t, "two ping intervals of the client's socket, each ping answered, or the socket's end", func() ([]agentHostPing, bool) {
		pings, ended := host.front.pings(0)
		return pings, ended || (answeredPings(pings) >= 3 && time.Since(opened) >= across)
	})
	if _, ended := host.front.pings(0); ended || answeredPings(pings) < 3 {
		t.Fatalf("the socket ended (%t) %s after it opened with the pings %+v, want it open across two ping intervals while the listener answers each ping", ended, time.Since(opened).Round(time.Millisecond), pings)
	}
	if !host.client.Connected() {
		t.Fatal("the client counts as not connected after two ping intervals the listener answered")
	}
	sent := publishRelayFrame(t, rig.owner.url, session, nil)
	if frame := host.frame(t, "the frame published after two ping intervals"); !bytes.Equal(frame.Data, sent.Data) {
		t.Fatalf("the socket relayed the data %q after two ping intervals, want %q", frame.Data, sent.Data)
	}
}

func TestTheAgentHostsRelayTakesBackItsSubscriptionAndClosesNormallyWhenItsRunEnds(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t)
	const session = "ses_agent_host_stopped"
	host := newAgentHost(t, rig, session)
	host.run(t, true)
	agentHostSubscribed(t, rig, session, 1)
	host.awaitConnected(t)
	subscribed := host.front.fromClient(0)
	var sub agentHostRequest
	if len(subscribed) == 0 || json.Unmarshal(subscribed[0].payload, &sub) != nil || sub.Op != "sub" || sub.SID == nil {
		t.Fatalf("the client's first frames were %+v, want its sub", subscribed)
	}

	if err := host.stop(t); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run answered %v when its context ended, want context.Canceled", err)
	}
	select {
	case frame, open := <-host.client.Frames():
		if open {
			t.Fatalf("Frames handed over %+v after Run returned, want it closed", frame)
		}
	case <-time.After(listenerWaitBound(t)):
		t.Fatal("Frames stayed open after Run returned, want it closed")
	}
	sent := host.front.fromClient(0)[len(subscribed):]
	var unsub agentHostRequest
	if len(sent) != 3 || sent[0].opcode != websocket.TextMessage || json.Unmarshal(sent[0].payload, &unsub) != nil ||
		unsub.Op != "unsub" || unsub.SID == nil || *unsub.SID != *sub.SID || unsub.Subject != bus.DeliverSubject(session) ||
		sent[1].opcode != websocket.PingMessage || sent[2].opcode != websocket.CloseMessage || agentHostCloseOf(sent[2]).code != websocket.CloseNormalClosure {
		t.Fatalf("the client sent %s once its Run ended, want the unsub of sid %d, a ping and a close with %d", describeAgentHostWire(sent), *sub.SID, websocket.CloseNormalClosure)
	}
	testwait.Until(t, "the listener to let go of the closed socket", func() (int, bool) {
		held := rig.holds(session)
		return held, held == 0
	})
	if host.client.Connected() {
		t.Fatal("the client counts as connected after its Run returned")
	}
}

type agentHostConfig struct {
	life     func(n int) time.Duration
	replicas []*relaySocketRig
}

type agentHostOption func(*agentHostConfig)

func agentHostFirstTokenLife(life time.Duration) agentHostOption {
	return func(c *agentHostConfig) {
		c.life = func(n int) time.Duration {
			if n == 1 {
				return life
			}
			return time.Hour
		}
	}
}

func agentHostAlsoOn(replica *relaySocketRig) agentHostOption {
	return func(c *agentHostConfig) { c.replicas = append(c.replicas, replica) }
}

type agentHost struct {
	client  *hostrelay.Relay
	front   *agentHostFront
	broker  *agentHostBroker
	session string

	cancel  context.CancelFunc
	ran     chan error
	stopped sync.Once
	result  error
}

func newAgentHost(t *testing.T, rig *relaySocketRig, session string, options ...agentHostOption) *agentHost {
	t.Helper()
	config := agentHostConfig{life: func(int) time.Duration { return time.Hour }}
	for _, option := range options {
		option(&config)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("the agent host's DPoP key: %v", err)
	}
	jkt, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatalf("the thumbprint of the agent host's key: %v", err)
	}
	replicas := append([]*relaySocketRig{rig}, config.replicas...)
	broker := newAgentHostBroker(t, session, jkt, config.life, replicas)
	front := newAgentHostFront(t, rig)
	for _, replica := range replicas {
		admitAgentHostFront(t, replica, front.url())
	}
	settings, err := envoysettings.Load(func(key string) (string, bool) {
		if key == "ENVOY_URL" {
			return front.url(), true
		}
		return "", false
	}, filepath.Join(t.TempDir(), "envoy.json"))
	if err != nil {
		t.Fatalf("the agent host's settings: %v", err)
	}
	credential, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(broker.server.URL), Key: key, Subject: agentHostSubject{},
		Session: session, NoLauncherCredential: true, HTTP: broker.server.Client(),
	})
	if err != nil {
		t.Fatalf("the agent host's broker client: %v", err)
	}
	client, err := hostrelay.New(settings, session, credential)
	if err != nil {
		t.Fatalf("the agent host's relay client: %v", err)
	}
	return &agentHost{client: client, front: front, broker: broker, session: session}
}

func (h *agentHost) run(t *testing.T, subscribed bool) {
	t.Helper()
	if subscribed {
		if err := h.client.Subscribe(hostrelay.DeliverySubject(h.session)); err != nil {
			t.Fatalf("subscribe to %s before the relay runs: %v", hostrelay.DeliverySubject(h.session), err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel, h.ran = cancel, make(chan error, 1)
	go func() { h.ran <- h.client.Run(ctx) }()
	t.Cleanup(func() {
		if err := h.stop(t); !errors.Is(err, context.Canceled) {
			t.Errorf("the relay client's Run answered %v when its context ended, want context.Canceled", err)
		}
	})
}

func (h *agentHost) stop(t *testing.T) error {
	t.Helper()
	h.stopped.Do(func() {
		h.cancel()
		bound := listenerWaitBound(t)
		select {
		case h.result = <-h.ran:
		case <-time.After(bound):
			h.result = fmt.Errorf("Run did not return within %s of its context's end", bound)
		}
	})
	return h.result
}

func (h *agentHost) awaitConnected(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the relay client to count as connected", func() (bool, bool) {
		connected := h.client.Connected()
		return connected, connected
	})
}

func (h *agentHost) frame(t *testing.T, what string) abi.Frame {
	t.Helper()
	bound := listenerWaitBound(t)
	select {
	case frame, open := <-h.client.Frames():
		if !open {
			t.Fatalf("%s: Frames closed before a frame came", what)
		}
		return frame
	case <-time.After(bound):
		t.Fatalf("%s: no frame reached Frames within %s", what, bound)
	}
	return abi.Frame{}
}

type agentHostSubject struct{}

func (agentHostSubject) Token(context.Context) (string, string, error) {
	return "subject-token-of-the-agent-host", "urn:ietf:params:oauth:token-type:jwt", nil
}

func (agentHostSubject) Describe() string { return "the agent host's test identity" }

type agentHostBroker struct {
	t       *testing.T
	session string
	jkt     string
	life    func(n int) time.Duration
	stubs   []*relaySocketRig
	server  *httptest.Server

	mu     sync.Mutex
	minted []string
}

func newAgentHostBroker(t *testing.T, session, jkt string, life func(n int) time.Duration, replicas []*relaySocketRig) *agentHostBroker {
	t.Helper()
	broker := &agentHostBroker{t: t, session: session, jkt: jkt, life: life, stubs: replicas}
	broker.server = httptest.NewServer(http.HandlerFunc(broker.trade))
	t.Cleanup(broker.server.Close)
	return broker
}

func (b *agentHostBroker) trade(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/oauth/token" || r.ParseForm() != nil || r.PostForm.Get("session") != b.session {
		b.t.Errorf("the relay client traded with %s %s for the session %q, want a POST of /v1/oauth/token for %s", r.Method, r.URL.Path, r.PostForm.Get("session"), b.session)
		http.Error(w, "not the trade of the agent host's session", http.StatusBadRequest)
		return
	}
	b.mu.Lock()
	n := len(b.minted) + 1
	token := fmt.Sprintf("access-token-%d-of-%s", n, b.session)
	b.minted = append(b.minted, token)
	b.mu.Unlock()
	for _, replica := range b.stubs {
		replica.broker.Says(token, relaySocketAnswer(b.session, b.jkt, b.life(n), relaySocketProject))
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": token, "token_type": "DPoP", "expires_in": 3600})
}

func (b *agentHostBroker) token(n int) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if n < 1 || n > len(b.minted) {
		return fmt.Sprintf("(no trade %d yet)", n)
	}
	return b.minted[n-1]
}

func (b *agentHostBroker) trades() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.minted)
}

func admitAgentHostFront(t *testing.T, replica *relaySocketRig, origin string) {
	t.Helper()
	verifier, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL: replica.broker.Server.URL,
		Account:   listenerBrokerAccount("listener-account-token"),
		Origins:   []string{listenerBrokerOrigin, origin},
		Replay:    &spentProofsInMemory{},
		Address:   listenerSourceAddress,
		Now:       replica.clock.now,
		WaitArm:   testwait.BoundArm(t),
	})
	if err != nil {
		t.Fatalf("build a verifier that takes proofs naming %s: %v", origin, err)
	}
	replica.sockets.brokers.verifier.Store(verifier)
}

func agentHostSubscribed(t *testing.T, rig *relaySocketRig, session string, sockets int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d sockets of %s on the replica to hold a subscription", sockets, session), func() (int, bool) {
		rig.sockets.mu.Lock()
		defer rig.sockets.mu.Unlock()
		held := 0
		for socket := range rig.sockets.open[session] {
			socket.subsMu.Lock()
			if socket.conn != nil && len(socket.subs) > 0 {
				held++
			}
			socket.subsMu.Unlock()
		}
		return held, held >= sockets
	})
}

func publishAgentHostFrame(t *testing.T, url, session string, header natsgo.Header, summary string) *natsgo.Msg {
	t.Helper()
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	subject := "notifications.dispatch.issue." + relaySocketProject + "." + relaySocketProject + "-1.comment.created"
	header.Set(bus.RelayHeaderSubject, subject)
	item := listenerTestEnvelope(subject, "row-"+t.Name())
	item.PayloadSummary = summary
	msg := &natsgo.Msg{Subject: bus.DeliverSubject(session), Reply: relayFrameReceipt(session), Header: header, Data: marshalListenerEnvelope(t, item)}
	if err := conn.PublishMsg(msg); err != nil {
		t.Fatalf("publish a frame for %s: %v", session, err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the frame for %s: %v", session, err)
	}
	return msg
}

type agentHostRequest struct {
	Op      string `json:"op"`
	SID     *int64 `json:"sid"`
	Subject string `json:"subject"`
	Data    []byte `json:"data"`
}

type agentHostFront struct {
	t        *testing.T
	listener net.Listener
	backend  atomic.Pointer[string]
	closing  chan struct{}
	workers  sync.WaitGroup

	mu       sync.Mutex
	joined   []*agentHostLeg
	events   []agentHostWire
	nextGate chan struct{}
}

type agentHostLeg struct {
	client, server net.Conn
	gate           chan struct{}
	upgraded       atomic.Bool
}

type agentHostWire struct {
	leg        int
	fromClient bool
	head       string
	opcode     int
	payload    []byte
	at         time.Time
}

type agentHostUpgrade struct {
	leg                   int
	at                    time.Time
	path, token, protocol string
	status                int
}

type agentHostClose struct {
	code   int
	reason string
	at     time.Time
}

type agentHostPing struct {
	payload  string
	at       time.Time
	answered bool
}

func newAgentHostFront(t *testing.T, rig *relaySocketRig) *agentHostFront {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the agent host's front: %v", err)
	}
	front := &agentHostFront{t: t, listener: listener, closing: make(chan struct{})}
	front.route(rig)
	front.workers.Add(1)
	go front.accept()
	t.Cleanup(func() {
		front.close()
		if t.Failed() {
			t.Logf("the relay client's wire through its front:\n%s", front.transcript())
		}
	})
	return front
}

func (f *agentHostFront) url() string { return "http://" + f.listener.Addr().String() }

func (f *agentHostFront) route(replica *relaySocketRig) {
	address := replica.server.Listener.Addr().String()
	f.backend.Store(&address)
}

func (f *agentHostFront) accept() {
	defer f.workers.Done()
	for {
		client, err := f.listener.Accept()
		if err != nil {
			return
		}
		server, err := net.Dial("tcp", *f.backend.Load())
		if err != nil {
			_ = client.Close()
			continue
		}
		f.mu.Lock()
		select {
		case <-f.closing:
			f.mu.Unlock()
			_ = client.Close()
			_ = server.Close()
			return
		default:
		}
		leg := &agentHostLeg{client: client, server: server, gate: f.nextGate}
		f.nextGate = nil
		index := len(f.joined)
		f.joined = append(f.joined, leg)
		f.workers.Add(2)
		f.mu.Unlock()
		go f.pump(index, leg, true)
		go f.pump(index, leg, false)
	}
}

func (f *agentHostFront) pump(index int, leg *agentHostLeg, fromClient bool) {
	defer f.workers.Done()
	src, dst := leg.server, leg.client
	if fromClient {
		src, dst = leg.client, leg.server
	}
	parser := &agentHostParser{leg: leg, fromClient: fromClient, emit: func(head string, opcode int, payload []byte) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.events = append(f.events, agentHostWire{leg: index, fromClient: fromClient, head: head, opcode: opcode, payload: payload, at: time.Now()})
	}}
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			held := fromClient && leg.gate != nil && leg.upgraded.Load()
			parser.feed(buf[:n])
			if held {
				select {
				case <-leg.gate:
				case <-f.closing:
					return
				}
			}
			if _, werr := dst.Write(buf[:n]); werr != nil && err == nil {
				err = werr
			}
		}
		if err != nil {
			_ = leg.client.Close()
			_ = leg.server.Close()
			return
		}
	}
}

func (f *agentHostFront) close() {
	f.mu.Lock()
	close(f.closing)
	for _, leg := range f.joined {
		_ = leg.client.Close()
		_ = leg.server.Close()
	}
	f.mu.Unlock()
	_ = f.listener.Close()
	f.workers.Wait()
}

func (f *agentHostFront) holdNext() func() {
	gate := make(chan struct{})
	f.mu.Lock()
	f.nextGate = gate
	f.mu.Unlock()
	return sync.OnceFunc(func() { close(gate) })
}

func (f *agentHostFront) cut(index int) {
	f.mu.Lock()
	leg := f.joined[index]
	f.mu.Unlock()
	_ = leg.client.Close()
	_ = leg.server.Close()
}

func (f *agentHostFront) legs() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.joined)
}

func (f *agentHostFront) wire() []agentHostWire {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.events)
}

func (f *agentHostFront) fromClient(leg int) []agentHostWire {
	var sent []agentHostWire
	for _, w := range f.wire() {
		if w.leg == leg && w.fromClient && w.head == "" && w.opcode != websocket.PongMessage {
			sent = append(sent, w)
		}
	}
	return sent
}

func (f *agentHostFront) upgrades() []agentHostUpgrade {
	var upgrades []agentHostUpgrade
	answered := map[int]int{}
	for _, w := range f.wire() {
		if w.head == "" {
			continue
		}
		if w.fromClient {
			upgrade := agentHostUpgrade{leg: w.leg, at: w.at}
			if request, err := http.ReadRequest(bufio.NewReader(strings.NewReader(w.head))); err == nil {
				upgrade.path = request.URL.Path
				upgrade.token, _ = strings.CutPrefix(request.Header.Get("Authorization"), "DPoP ")
				upgrade.protocol = request.Header.Get("Sec-WebSocket-Protocol")
			}
			upgrades = append(upgrades, upgrade)
			continue
		}
		nth := answered[w.leg]
		answered[w.leg]++
		for i := range upgrades {
			if upgrades[i].leg != w.leg {
				continue
			}
			if nth == 0 {
				upgrades[i].status = agentHostStatus(w.head)
				break
			}
			nth--
		}
	}
	return upgrades
}

func (f *agentHostFront) awaitUpgrade(t *testing.T, n int) agentHostUpgrade {
	t.Helper()
	upgrades := testwait.Until(t, fmt.Sprintf("the listener to answer upgrade %d of the relay client", n+1), func() ([]agentHostUpgrade, bool) {
		upgrades := f.upgrades()
		return upgrades, len(upgrades) > n && upgrades[n].status != 0
	})
	return upgrades[n]
}

func (f *agentHostFront) awaitClose(t *testing.T, leg int, fromClient bool) agentHostClose {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("a close frame on socket %d", leg+1), func() (agentHostClose, bool) {
		for _, w := range f.wire() {
			if w.leg == leg && w.fromClient == fromClient && w.head == "" && w.opcode == websocket.CloseMessage {
				return agentHostCloseOf(w), true
			}
		}
		return agentHostClose{}, false
	})
}

func (f *agentHostFront) pings(leg int) (pings []agentHostPing, ended bool) {
	for _, w := range f.wire() {
		if w.leg != leg || w.head != "" {
			continue
		}
		switch {
		case w.opcode == websocket.CloseMessage:
			ended = true
		case w.fromClient && w.opcode == websocket.PingMessage:
			pings = append(pings, agentHostPing{payload: string(w.payload), at: w.at})
		case !w.fromClient && w.opcode == websocket.PongMessage:
			for i := range pings {
				if !pings[i].answered && pings[i].payload == string(w.payload) {
					pings[i].answered = true
					break
				}
			}
		}
	}
	return pings, ended || f.legs() > leg+1
}

func answeredPings(pings []agentHostPing) int {
	answered := 0
	for _, ping := range pings {
		if ping.answered {
			answered++
		}
	}
	return answered
}

func agentHostStatus(head string) int {
	fields := strings.Fields(head)
	if len(fields) < 2 {
		return -1
	}
	status, err := strconv.Atoi(fields[1])
	if err != nil {
		return -1
	}
	return status
}

func agentHostCloseOf(w agentHostWire) agentHostClose {
	closed := agentHostClose{code: websocket.CloseNoStatusReceived, at: w.at}
	if len(w.payload) >= 2 {
		closed.code, closed.reason = int(binary.BigEndian.Uint16(w.payload)), string(w.payload[2:])
	}
	return closed
}

func describeAgentHostWire(frames []agentHostWire) string {
	described := make([]string, 0, len(frames))
	for _, w := range frames {
		switch w.opcode {
		case websocket.CloseMessage:
			closed := agentHostCloseOf(w)
			described = append(described, fmt.Sprintf("close %d %q", closed.code, closed.reason))
		case websocket.TextMessage:
			described = append(described, fmt.Sprintf("text %s", w.payload))
		default:
			described = append(described, fmt.Sprintf("opcode %d %q", w.opcode, w.payload))
		}
	}
	return "[" + strings.Join(described, ", ") + "]"
}

func (f *agentHostFront) transcript() string {
	events := f.wire()
	lines := make([]string, 0, len(events))
	for _, w := range events {
		way := "listener to client"
		if w.fromClient {
			way = "client to listener"
		}
		said := strings.TrimSpace(w.head)
		if said == "" {
			said = describeAgentHostWire([]agentHostWire{w})
		}
		lines = append(lines, fmt.Sprintf("%s socket %d %s: %s", w.at.Format("15:04:05.000000"), w.leg+1, way, said))
	}
	return strings.Join(lines, "\n")
}

type agentHostParser struct {
	leg        *agentHostLeg
	fromClient bool
	emit       func(head string, opcode int, payload []byte)

	held      []byte
	plain     bool
	skip      int
	message   []byte
	messageOp int
}

func (p *agentHostParser) feed(data []byte) {
	if p.plain {
		return
	}
	p.held = append(p.held, data...)
	for {
		if p.skip > 0 {
			dropped := min(p.skip, len(p.held))
			p.held, p.skip = p.held[dropped:], p.skip-dropped
			if p.skip > 0 {
				return
			}
		}
		if p.leg.upgraded.Load() {
			if !p.frame() {
				return
			}
			continue
		}
		end := bytes.Index(p.held, []byte("\r\n\r\n"))
		if end < 0 {
			return
		}
		head := string(p.held[:end+4])
		p.held = p.held[end+4:]
		p.emit(head, 0, nil)
		if p.fromClient {
			continue
		}
		if agentHostStatus(head) == http.StatusSwitchingProtocols {
			p.leg.upgraded.Store(true)
			continue
		}
		response, err := http.ReadResponse(bufio.NewReader(strings.NewReader(head)), nil)
		if err != nil || response.ContentLength < 0 {
			p.plain = true
			return
		}
		p.skip = int(response.ContentLength)
	}
}

func (p *agentHostParser) frame() bool {
	if len(p.held) < 2 {
		return false
	}
	head, size := 2, uint64(p.held[1]&0x7f)
	switch size {
	case 126:
		if len(p.held) < 4 {
			return false
		}
		head, size = 4, uint64(binary.BigEndian.Uint16(p.held[2:4]))
	case 127:
		if len(p.held) < 10 {
			return false
		}
		head, size = 10, binary.BigEndian.Uint64(p.held[2:10])
	}
	var mask []byte
	if p.held[1]&0x80 != 0 {
		if len(p.held) < head+4 {
			return false
		}
		mask, head = p.held[head:head+4], head+4
	}
	if uint64(len(p.held)-head) < size {
		return false
	}
	end := head + int(size)
	payload := slices.Clone(p.held[head:end])
	if mask != nil {
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
	}
	fin, opcode := p.held[0]&0x80 != 0, int(p.held[0]&0x0f)
	p.held = p.held[end:]
	switch {
	case opcode >= websocket.CloseMessage:
		p.emit("", opcode, payload)
	case opcode == 0:
		p.message = append(p.message, payload...)
		if fin {
			p.emit("", p.messageOp, p.message)
			p.message = nil
		}
	case fin:
		p.emit("", opcode, payload)
	default:
		p.messageOp, p.message = opcode, payload
	}
	return true
}
