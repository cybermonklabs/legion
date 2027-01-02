package main

import (
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const relaySocketOtherPerson = "another-outside@example.com"

func TestAReplicaServesOnePersonNoMoreSocketsThanTheirCap(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t, withCheckEvery(time.Hour), withMaxSockets(relaySocketMaxPerCaller+1))
	sessionOf := func(i int) string { return "ses_edge_many_" + strconv.Itoa(i/relaySocketMaxPerSession) }
	for i := range relaySocketMaxPerCaller {
		rig.open(t, sessionOf(i))
	}
	next := sessionOf(relaySocketMaxPerCaller)
	token := "access-token-of-" + next
	rig.broker.Says(token, relaySocketAnswer(next, rig.caller.JKT(), time.Hour, relaySocketProject))
	if _, response, err := rig.dialAs(t, next, rig.upgradeHeader(t, next, token), relaySubprotocol); err == nil || response == nil || response.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("the person's socket past their cap of %d = %v (%s), want 429", relaySocketMaxPerCaller, err, describeUpgrade(response))
	}

	const other = "ses_edge_other_person"
	client, _ := rig.openAs(t, relaySocketOtherPerson, other)
	client.subscribeOwn(other)
	sent := publishRelayFrame(t, rig.owner.url, other, natsgo.Header{})
	if frame := client.next(testwait.UntilGiveUp(t)); frame.Op != "msg" || frame.Reply != sent.Reply {
		t.Fatalf("the other person's socket was sent %s, want the msg %s", frame.raw, sent.Reply)
	}
}

// TestEachProjectsWorkloadSessionsHoldTheirOwnShareOfAReplicasSockets holds a project's workload
// sessions, which have no person and no service, to a cap of their own project's (relayCallerKey):
// one project that fills its cap leaves another project's sessions room.
func TestEachProjectsWorkloadSessionsHoldTheirOwnShareOfAReplicasSockets(t *testing.T) {
	t.Parallel()
	sockets := &relaySockets{open: map[string]map[*relaySocket]struct{}{}, callers: map[string]*relayCaller{}, maxSockets: 4 * relaySocketMaxPerCaller}
	workload := func(project string, i int) *relaySocket {
		session := "ses_workload_" + project + "_" + strconv.Itoa(i/relaySocketMaxPerSession)
		return &relaySocket{session: session, admitted: ciphertoken.Caller{Session: session, Projects: []string{project},
			WorkloadPrincipal: "project:" + project, WorkloadRecord: session + "/1"}}
	}
	for i := range relaySocketMaxPerCaller {
		if status, refusal := sockets.admit(workload("ALPHA", i)); status != 0 {
			t.Fatalf("socket %d of the project's workload sessions = %d %s; want it admitted", i, status, refusal.Error)
		}
	}
	if status, _ := sockets.admit(workload("ALPHA", relaySocketMaxPerCaller)); status != http.StatusTooManyRequests {
		t.Fatalf("the project's socket past its cap of %d = %d; want 429", relaySocketMaxPerCaller, status)
	}
	if status, refusal := sockets.admit(workload("BETA", 0)); status != 0 {
		t.Fatalf("another project's workload session = %d %s; want it admitted beside the full project", status, refusal.Error)
	}
}

func TestOnePersonsSocketsHoldNoMoreThanTheirShareOfTheBudget(t *testing.T) {
	t.Parallel()
	const budget, share = 8 << 20, 2 << 20
	rig := newRelaySocketRig(t, withCheckEvery(time.Hour), withPendingLimits(1<<16, 1<<30), withReplicaBudget(budget), withCallerBudget(share))
	const other = "ses_edge_share_other"
	client, _ := rig.openAs(t, relaySocketOtherPerson, other)
	client.subscribeOwn(other)

	sent := []int{4, 4, 4, 3}
	sockets := make([]*relaySocket, len(sent))
	for i := range sent {
		session := "ses_edge_share_" + strconv.Itoa(i)
		held, _ := rig.open(t, session)
		held.subscribeOwn(session)
		sockets[i] = rig.openSocket(t, session)
		sockets[i].writeMu.Lock()
		t.Cleanup(sync.OnceFunc(sockets[i].writeMu.Unlock))
	}
	for i, n := range sent {
		flood(t, rig.owner.url, sockets[i].session, n)
	}
	if !testwait.Holds(listenerWaitBound(t), 10*time.Millisecond, func() bool {
		for i, socket := range sockets {
			if frames, _ := socket.held(); !socket.ended.Load() && frames != sent[i] {
				return false
			}
		}
		return true
	}) {
		t.Fatal("the person's sockets neither took the frames sent to them nor closed in time")
	}
	t.Logf("the person's sockets hold %d bytes of their %d share; the replica holds %d of its %d", sockets[0].caller.buffered.Load(), share, rig.sockets.buffered.Load(), budget)

	flood(t, rig.owner.url, other, 1)
	if frame := client.next(testwait.UntilGiveUp(t)); frame.Op != "msg" {
		t.Fatalf("the other person's socket was sent %s, want its msg", frame.raw)
	}
}

func TestAPersonsClosedSocketsGiveTheirPlacesBack(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t, withCheckEvery(time.Hour))
	sessionOf := func(i int) string { return "ses_edge_places_" + strconv.Itoa(i/relaySocketMaxPerSession) }
	var clients []*relaySocketClient
	for i := range relaySocketMaxPerCaller {
		client, _ := rig.open(t, sessionOf(i))
		clients = append(clients, client)
	}
	for _, client := range clients {
		_ = client.conn.Close()
	}
	if !testwait.Holds(listenerWaitBound(t), 10*time.Millisecond, func() bool {
		for i := range relaySocketMaxPerCaller {
			if rig.holds(sessionOf(i)) != 0 {
				return false
			}
		}
		return true
	}) {
		t.Fatal("the replica still holds the person's sockets the time this package gives a wait after their clients closed")
	}
	if records := rig.callerRecords(); records != 0 {
		t.Errorf("the replica keeps %d caller records after the person's %d sockets closed, want 0", records, relaySocketMaxPerCaller)
	}
	rig.open(t, "ses_edge_places_after")
}

func TestAFrameTheReplicaRefusesLeavesNothingOnItsPerson(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t, withCheckEvery(time.Hour), withPendingLimits(1<<16, 1<<30), withReplicaBudget(2<<20))
	const idle, session = "ses_edge_refund_idle", "ses_edge_refund_held"
	kept, _ := rig.open(t, idle)
	kept.subscribeOwn(idle)
	person := rig.openSocket(t, idle).caller

	held, _ := rig.open(t, session)
	held.subscribeOwn(session)
	socket := rig.openSocket(t, session)
	socket.writeMu.Lock()
	unlock := sync.OnceFunc(socket.writeMu.Unlock)
	t.Cleanup(unlock)
	flood(t, rig.owner.url, session, 6)
	if !testwait.Holds(listenerWaitBound(t), 10*time.Millisecond, socket.ended.Load) {
		t.Fatalf("the held socket did not close in time; the replica holds %d bytes", rig.sockets.buffered.Load())
	}
	unlock()
	if !testwait.Holds(listenerWaitBound(t), 10*time.Millisecond, func() bool { return rig.sockets.buffered.Load() == 0 }) {
		t.Fatalf("the replica still counts %d bytes the time this package gives a wait after the held socket closed", rig.sockets.buffered.Load())
	}
	if got := person.buffered.Load(); got != 0 {
		t.Fatalf("the person's count is %d bytes with only an idle socket open, want 0: a frame the replica refused stayed on it", got)
	}
}

//nolint:paralleltest // it requires the replica to keep the socket's place through a 1 s quiet window (testwait.Holds(time.Second)) after the client closes.
func TestARelaySocketGivesItsPlaceBackOnlyAfterItsPumpsLastFrame(t *testing.T) {
	rig := newRelaySocketRig(t, withCheckEvery(time.Hour))
	const session = "ses_edge_pump_last"
	client, _ := rig.open(t, session)
	client.subscribeOwn(session)
	socket := rig.openSocket(t, session)
	socket.writeMu.Lock()
	unlock := sync.OnceFunc(socket.writeMu.Unlock)
	t.Cleanup(unlock)
	publishRelayFrame(t, rig.owner.url, session, natsgo.Header{})
	if !testwait.Holds(listenerWaitBound(t), 10*time.Millisecond, func() bool { frames, _ := socket.held(); return frames == 1 }) {
		t.Fatal("the socket took no frame within the time this package gives a wait")
	}
	_ = client.conn.Close()
	if testwait.Holds(time.Second, 10*time.Millisecond, func() bool { return rig.holds(session) == 0 }) {
		t.Fatalf("the replica gave the socket's place back while its pump still held a frame; the person's record counts %d bytes and the replica keeps %d caller records", socket.caller.buffered.Load(), rig.callerRecords())
	}
	unlock()
	if !testwait.Holds(listenerWaitBound(t), 10*time.Millisecond, func() bool { return rig.holds(session) == 0 }) {
		t.Fatal("the replica still holds the socket the time this package gives a wait after its pump let its frame go")
	}
	if got, records := socket.caller.buffered.Load(), rig.callerRecords(); got != 0 || records != 0 {
		t.Fatalf("after the socket was given back its person's record counts %d bytes and the replica keeps %d caller records, want 0 and 0", got, records)
	}
}

func TestARelaySocketForwardsNoFrameWhoseReceiptNamesAnotherSession(t *testing.T) {
	t.Parallel()
	rig := newRelaySocketRig(t)
	const session, other = "ses_edge_own_receipts", "ses_edge_someone_else"
	client, _ := rig.open(t, session)
	client.subscribeOwn(session)

	publisher := testnats.Connect(t, rig.owner.url)
	t.Cleanup(publisher.Close)
	strayHeader := natsgo.Header{bus.RelayHeaderSubject: {"notifications.dispatch.issue." + relaySocketProject + "." + relaySocketProject + "-1.comment.created"}}
	for _, reply := range []string{
		relayFrameReceipt(other),
		bus.RelayReplyPrefix + "edge-rows.rows." + session,
		relayFrameReceipt(session) + ".more",
	} {
		if err := publisher.PublishMsg(&natsgo.Msg{Subject: bus.DeliverSubject(session), Reply: reply, Header: strayHeader, Data: []byte(`{"stray":true}`)}); err != nil {
			t.Fatalf("publish a frame whose receipt is %s: %v", reply, err)
		}
	}
	own := &natsgo.Msg{Subject: bus.DeliverSubject(session), Reply: relayFrameReceipt(session), Data: []byte(`{"own":true}`),
		Header: natsgo.Header{bus.RelayHeaderSubject: {"notifications.dispatch.issue." + relaySocketProject + "." + relaySocketProject + "-1.comment.created"}}}
	if err := publisher.PublishMsg(own); err != nil {
		t.Fatalf("publish the session's own frame: %v", err)
	}
	if err := publisher.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the frames: %v", err)
	}
	if frame := client.next(testwait.UntilGiveUp(t)); frame.Op != "msg" || frame.Reply != own.Reply {
		t.Fatalf("the socket sent %s first, want the msg %s of its own session: a frame whose receipt is no receipt of the session was forwarded", frame.raw, own.Reply)
	}
	client.none(500*time.Millisecond, "after the session's own frame")
}
