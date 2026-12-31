//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

type expiryJoinPod struct {
	*listenertest.Listener
	requests  *testnats.Proxy
	lease     *listenerRelay
	instance  string
	firstTick time.Time
}

type expiryJoinRig struct {
	uri             string
	seed            string
	machine         string
	times           *randomTime
	conn            *natsgo.Conn
	js              natsgo.JetStreamContext
	known           *session.KnownSessions
	streamID        string
	binary          string
	http            *http.Client
	active, standby *expiryJoinPod
}

func newExpiryJoinRig(t *testing.T, standby, leaseFree bool) *expiryJoinRig {
	t.Helper()
	seed, public := testnats.User(t)
	grant := testnats.Grant{
		Publish:   testnats.GrantRules{Allow: []string{">"}},
		Subscribe: testnats.GrantRules{Allow: []string{">"}},
	}
	if leaseFree {
		grant.Publish.Deny = []string{
			"$JS.API.STREAM.*.KV_" + bus.ListenerStateBucket,
			"$JS.API.CONSUMER.*.KV_" + bus.ListenerStateBucket + ".>",
			"$KV." + bus.ListenerStateBucket + ".>",
		}
	}
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: grant})
	admin := timedURL(t, server.AdminURL)
	times, _ := serverTimes.Load(admin)
	plain, err := url.Parse(admin)
	if err != nil {
		t.Fatal(err)
	}
	plain.User = nil
	r := &expiryJoinRig{
		uri: plain.String(), seed: seed, machine: "box-" + strings.ToLower(t.Name()),
		times: times.(*randomTime), conn: testnats.Connect(t, admin), binary: moveListenerBinary(t),
		http: newListenerTestHTTPClient(t),
	}
	r.js, err = r.conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	listenertest.Provision(t, r.uri, []string{bus.NkeySeedEnvVar + "=" + r.seed})
	r.known = openKnownSessionsOn(t, r.conn, time.Now)
	r.active = r.start(t)
	awaitRelaying(t, r.active.Listener, []bool{true})
	if leaseFree {
		r.active.WaitForOutput(t, "delivering without a lease")
	}
	if standby {
		r.standby = r.start(t)
		testwait.Eventually(t, "the second process to report standby", func() bool {
			request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, r.standby.URL+"/healthz", nil)
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Authorization", "Bearer "+listenerTestToken)
			response, err := r.http.Do(request)
			if err != nil {
				return false
			}
			defer response.Body.Close()
			var health listenerwire.Health
			return json.NewDecoder(response.Body).Decode(&health) == nil && health.Role == listenerwire.RoleStandby
		})
	}
	info, err := r.js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	r.streamID = info.Config.Metadata[bus.StreamIDMetadataKey]
	if r.streamID == "" {
		t.Fatal("the provisioned stream has no identity metadata")
	}
	now := time.Now().Truncate(time.Millisecond)
	for _, pod := range []*expiryJoinPod{r.active, r.standby} {
		if pod != nil {
			pod.Control.SetClock(t, now)
		}
	}
	r.cycleAt(t, r.active, now.Add(presenceInterval))
	return r
}

func (r *expiryJoinRig) start(t *testing.T) *expiryJoinPod {
	t.Helper()
	return r.startOn(t, r.machine)
}

func (r *expiryJoinRig) startOn(t *testing.T, machine string) *expiryJoinPod {
	t.Helper()
	lease := startListenerRelay(t, r.uri)
	requests := testnats.StartProxy(t, lease.relayed)
	instance := machine + "-" + fmt.Sprint(time.Now().UnixNano())
	listener := listenertest.Start(t, listenertest.Options{
		MachineID: machine, Binary: r.binary, NATSURL: requests.URL(), Token: listenerTestToken,
		Observe: true, Unprovisioned: true,
		Env: []string{bus.NkeySeedEnvVar + "=" + r.seed, "ENVOY_INSTANCE_ID=" + instance},
	})
	listener.WaitForOutput(t, readyLine)
	pod := &expiryJoinPod{Listener: listener, requests: requests, lease: lease, instance: instance}
	testwait.Eventually(t, "the presence observer to arm its first tick", func() bool {
		armed := listener.Control.Clock(t).Armed
		if len(armed) != 1 {
			return false
		}
		pod.firstTick = armed[0]
		return true
	})
	return pod
}

func (r *expiryJoinRig) registration(t *testing.T, pod *expiryJoinPod, sessionID string, confirmed *listenerwire.GapKey) listenerwire.SubscribeResponse {
	t.Helper()
	return r.register(t, pod, sessionID, "join-1", confirmed)
}

func (r *expiryJoinRig) register(t *testing.T, pod *expiryJoinPod, sessionID, epoch string, confirmed *listenerwire.GapKey, topics ...string) listenerwire.SubscribeResponse {
	t.Helper()
	delivery := map[string]any{"consumer": true, "epoch": epoch, "confirms_gap": true}
	if confirmed != nil {
		delivery["confirmed_gap"] = confirmed
	}
	body := map[string]any{"session_id": sessionID, "self_subscribed": true, "topics": append([]string{}, topics...), "delivery": delivery}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	response, err := beatRegistration(testwait.Context(t), r.http, pod.Port, string(encoded))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var answer listenerwire.SubscribeResponse
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("registration: status %d, decode %v", response.StatusCode, err)
	}
	return answer
}

func requireJoinNotice(t *testing.T, answer listenerwire.SubscribeResponse) listenerwire.GapKey {
	t.Helper()
	if answer.Delivery == nil || answer.Delivery.Gap == nil || !*answer.Delivery.Gap || answer.Delivery.GapKey == nil {
		t.Fatalf("the registration carries no keyed loss: %+v", answer.Delivery)
	}
	return *answer.Delivery.GapKey
}

func requireNoJoinNotice(t *testing.T, answer listenerwire.SubscribeResponse) {
	t.Helper()
	if answer.Delivery == nil || answer.Delivery.Gap == nil || *answer.Delivery.Gap || answer.Delivery.GapKey != nil {
		t.Fatalf("the registration repeats a loss: %+v", answer.Delivery)
	}
}

func (r *expiryJoinRig) notice(t *testing.T, pod *expiryJoinPod, sessionID string) listenerwire.GapKey {
	t.Helper()
	var answer listenerwire.SubscribeResponse
	testwait.Eventually(t, "the registration to carry the expired-message notice", func() bool {
		answer = r.registration(t, pod, sessionID, nil)
		return answer.Delivery != nil && answer.Delivery.GapKey != nil
	})
	return requireJoinNotice(t, answer)
}

func (r *expiryJoinRig) publish(t *testing.T, sessionID string) uint64 {
	t.Helper()
	return r.publishSubject(t, "notifications.agent."+sessionID)
}

func (r *expiryJoinRig) publishSubject(t *testing.T, subject string) uint64 {
	t.Helper()
	item := listenerTestEnvelope(subject, "join-"+fmt.Sprint(time.Now().UnixNano()))
	ack, err := r.js.Publish(subject, marshalListenerEnvelope(t, item))
	if err != nil {
		t.Fatal(err)
	}
	return ack.Sequence
}

func (r *expiryJoinRig) storedAt(t *testing.T, sequence uint64) time.Time {
	t.Helper()
	stored, err := r.js.GetMsg(bus.Stream, sequence, natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("read when the message at %d was stored: %v", sequence, err)
	}
	return stored.Time
}

func (pod *expiryJoinPod) cycleFinished(t *testing.T, at time.Time) bool {
	t.Helper()
	next := pod.firstTick
	if !next.After(at) {
		next = next.Add((at.Sub(next)/presenceInterval + 1) * presenceInterval)
	}
	return slices.ContainsFunc(pod.Control.Clock(t).Armed, next.Equal)
}

func (r *expiryJoinRig) setClock(t *testing.T, pod *expiryJoinPod, at time.Time) {
	t.Helper()
	r.times.reach(at)
	pod.Control.SetClock(t, at)
}

func (r *expiryJoinRig) cycleAt(t *testing.T, pod *expiryJoinPod, at time.Time) {
	t.Helper()
	r.setClock(t, pod, at)
	testwait.Eventually(t, "the presence cycle to finish and arm its next tick", func() bool {
		return pod.cycleFinished(t, at)
	})
}

func (r *expiryJoinRig) awaitCycleWithoutQuery(t *testing.T, pod *expiryJoinPod, at time.Time, query *testnats.Withheld) {
	t.Helper()
	testwait.Eventually(t, "the interrupted presence cycle to end without another position read", func() bool {
		if query.Requests() != 0 {
			t.Fatal("the listener asked for another position after its receive term ended")
		}
		return pod.cycleFinished(t, at)
	})
}

func (r *expiryJoinRig) record(t *testing.T, sessionID string) session.KnownSession {
	t.Helper()
	record, found, err := r.known.Read(testwait.Context(t), sessionID)
	if err != nil || !found {
		t.Fatalf("read the known-session record: found %t, %v", found, err)
	}
	return record
}

func (r *expiryJoinRig) requireOwed(t *testing.T, sessionID string, sequence uint64) {
	t.Helper()
	testwait.Eventually(t, "the shared record to name the actual walked message", func() bool {
		record := r.record(t, sessionID)
		return record.Expiry != nil && slices.ContainsFunc(record.Expiry.Owed, func(owed session.ExpiryCandidate) bool {
			return owed.StreamID == r.streamID && owed.Sequence == sequence
		})
	})
}

func (r *expiryJoinRig) requireLost(t *testing.T, sessionID string, sequence uint64) {
	t.Helper()
	testwait.Eventually(t, "a cycle without registration to record the actual loss", func() bool {
		record := r.record(t, sessionID)
		return record.Expiry != nil && slices.ContainsFunc(record.Expiry.Lost, func(lost session.ExpiryCandidate) bool {
			return lost.StreamID == r.streamID && lost.Sequence == sequence
		})
	})
}

func (r *expiryJoinRig) place(t *testing.T) session.ExpiryWalk {
	t.Helper()
	place, _, found, err := r.known.ReadExpiryWalk(testwait.Context(t))
	if err != nil || !found {
		t.Fatalf("read the shared walk place: found %t, %v", found, err)
	}
	return place
}

func expiryWalkLeaseEnd(place session.ExpiryWalk) time.Time {
	return time.UnixMilli(place.StoredAt).Add(expiryWalkLease)
}

func (r *expiryJoinRig) expire(t *testing.T, through uint64) {
	t.Helper()
	if err := r.js.PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: through + 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.js.GetMsg(bus.Stream, through, natsgo.Context(testwait.Context(t))); !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Fatalf("the purged message at %d is still readable: %v", through, err)
	}
}

func (r *expiryJoinRig) requireReport(t *testing.T, sessionID string, key listenerwire.GapKey, lost uint64) {
	t.Helper()
	record := r.record(t, sessionID)
	if record.Expiry == nil || len(record.Expiry.Reports) != 1 {
		t.Fatalf("the shared record has no single notice: %+v", record.Expiry)
	}
	report := record.Expiry.Reports[0]
	if report.Key != (session.ExpiryKey{StreamID: key.StreamID, Sequence: key.Sequence}) ||
		!slices.Contains(report.Losses, session.ExpiryKey{StreamID: r.streamID, Sequence: lost}) {
		t.Fatalf("the notice %+v does not cover the actual expired message %d under %+v", report, lost, key)
	}
}

func joinFrameAt(t *testing.T, standIn *listenertest.StandIn, sequence uint64) listenertest.Frame {
	t.Helper()
	for {
		frame := standIn.Next(t)
		if frame.Msg.Header.Get(bus.RelayHeaderStreamSeq) == fmt.Sprint(sequence) {
			return frame
		}
	}
}

func requireJoinFrameKey(t *testing.T, frame listenertest.Frame, key listenerwire.GapKey) {
	t.Helper()
	if frame.Msg.Header.Get(bus.RelayHeaderGap) == "true" &&
		(frame.Msg.Header.Get(bus.RelayHeaderGapStreamID) != key.StreamID || frame.Msg.Header.Get(bus.RelayHeaderGapStreamSeq) != fmt.Sprint(key.Sequence)) {
		t.Fatalf("the relay frame and registration disagree on the gap key: %v, %+v", frame.Msg.Header, key)
	}
}

func TestExpiryJoinStandbyRegistrationTellsOneLossOnce(t *testing.T) {
	t.Parallel()
	r := newExpiryJoinRig(t, true, false)
	const sessionID = "ses_join_once"
	standIn := listenertest.StartStandIn(t, r.conn, sessionID, listenertest.Received)
	requireNoJoinNotice(t, r.registration(t, r.standby, sessionID, nil))
	lost := r.publish(t, sessionID)
	joinFrameAt(t, standIn, lost)
	at := r.active.Control.Clock(t).Now.Add(walkedAge)
	r.cycleAt(t, r.active, at)
	r.requireOwed(t, sessionID, lost)
	r.expire(t, lost)
	r.cycleAt(t, r.active, at.Add(presenceInterval))
	key := r.notice(t, r.standby, sessionID)
	r.requireReport(t, sessionID, key, lost)
	if again := r.notice(t, r.active, sessionID); again != key {
		t.Fatalf("one loss acquired a second notice key: first %+v, repeat %+v", key, again)
	}
	requireJoinFrameKey(t, joinFrameAt(t, standIn, r.publish(t, sessionID)), key)
	requireNoJoinNotice(t, r.registration(t, r.standby, sessionID, &key))
	requireNoJoinNotice(t, r.registration(t, r.active, sessionID, nil))
	response, err := beatRegistration(testwait.Context(t), r.http, r.standby.Port, `{"session_id":"ses_join_wrong","port":1}`)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("the unsupported port was answered %d, want 400", response.StatusCode)
	}
}

func TestExpiryJoinNoticeKeepsItsKeyAfterActiveDies(t *testing.T) {
	t.Parallel()
	r := newExpiryJoinRig(t, true, false)
	const sessionID = "ses_join_notice_takeover"
	standIn := listenertest.StartStandIn(t, r.conn, sessionID, listenertest.Received)
	r.registration(t, r.standby, sessionID, nil)
	lost := r.publish(t, sessionID)
	joinFrameAt(t, standIn, lost)
	at := r.active.Control.Clock(t).Now.Add(walkedAge)
	r.cycleAt(t, r.active, at)
	r.requireOwed(t, sessionID, lost)
	r.expire(t, lost)
	r.cycleAt(t, r.active, at.Add(presenceInterval))
	key := r.notice(t, r.active, sessionID)
	r.active.Signal(t, syscall.SIGKILL)
	r.active.WaitExit(t, "SIGKILL")
	awaitRelaying(t, r.standby.Listener, []bool{true})
	if again := r.notice(t, r.standby, sessionID); again != key {
		t.Fatalf("takeover changed the unconfirmed notice key: first %+v, repeat %+v", key, again)
	}
	r.requireReport(t, sessionID, key, lost)
	requireNoJoinNotice(t, r.registration(t, r.standby, sessionID, &key))
	requireNoJoinNotice(t, r.registration(t, r.standby, sessionID, nil))
}

func TestExpiryJoinDeadWalkerIsReplacedAtItsExistingLease(t *testing.T) {
	t.Parallel()
	r := newExpiryJoinRig(t, true, false)
	const one, two = "ses_join_walk_one", "ses_join_walk_two"
	firstHost := listenertest.StartStandIn(t, r.conn, one, listenertest.Received)
	secondHost := listenertest.StartStandIn(t, r.conn, two, listenertest.Received)
	r.registration(t, r.standby, one, nil)
	r.registration(t, r.standby, two, nil)
	first := r.publish(t, one)
	joinFrameAt(t, firstHost, first)
	r.times.pass(presenceInterval)
	second := r.publish(t, two)
	joinFrameAt(t, secondHost, second)
	at := r.storedAt(t, second).Add(48*time.Hour - time.Second)
	r.cycleAt(t, r.active, at)
	r.requireOwed(t, one, first)
	held := r.place(t)
	if held.Through != first || held.StoredAt < at.UnixMilli() || held.StoredAt > r.times.now().UnixMilli() {
		t.Fatalf("the walker's cycle at %s left the place at %+v, want it at the first message at %d and stored at the server's time of that cycle", at, held, first)
	}
	leaseEnd := expiryWalkLeaseEnd(held)
	r.active.Signal(t, syscall.SIGKILL)
	r.active.WaitExit(t, "SIGKILL")
	awaitRelaying(t, r.standby.Listener, []bool{true})
	r.cycleAt(t, r.standby, leaseEnd.Add(-presenceInterval-time.Millisecond))
	if place := r.place(t); place != held {
		t.Fatalf("by %s the replacement changed the place under the dead walker's existing lease, which ends at %s: before %+v, after %+v", r.times.now(), leaseEnd, held, place)
	}
	r.cycleAt(t, r.standby, leaseEnd)
	r.requireOwed(t, two, second)
	if place := r.place(t); place.Through < second {
		t.Fatalf("the replacement did not pass the second message at the existing lease's end: %+v", place)
	}
	r.expire(t, second)
	r.cycleAt(t, r.standby, leaseEnd.Add(presenceInterval))
	r.requireLost(t, two, second)
	key := r.notice(t, r.standby, two)
	r.requireReport(t, two, key, second)
}

func TestExpiryJoinStandbyAsksNoPositionDuringTheActiveFirstPull(t *testing.T) {
	t.Parallel()
	r := newExpiryJoinRig(t, true, false)
	const sessionID = "ses_join_first_pull"
	hold := r.active.Control.Arm(t, listenertest.BarrierRelayBeforePull, listenertest.Selector{SessionID: sessionID})
	r.registration(t, r.standby, sessionID, nil)
	r.active.Control.AwaitReached(t, 0, hold)
	r.publish(t, sessionID)
	query := r.standby.requests.Withhold(causeInfoSubject(fixedConsumerName(t, sessionID)), "")
	t.Cleanup(query.Release)
	before := r.place(t)
	at := r.standby.Control.Clock(t).Now.Add(walkedAge)
	r.setClock(t, r.standby, at)
	testwait.Eventually(t, "the standby to finish its cycle without asking for a consumer position", func() bool {
		if query.Requests() != 0 {
			t.Fatalf("the standby asked for a consumer position while the active relay waited for its first pull: %d queries", query.Requests())
		}
		return r.standby.cycleFinished(t, at)
	})
	if after := r.place(t); after != before {
		t.Fatalf("the standby moved the walk place: before %+v, after %+v", before, after)
	}
	r.active.Control.Release(t, hold.ID)
}

func TestExpiryJoinLeaseFreeReceiverJudgesItsRunningSession(t *testing.T) {
	t.Parallel()
	r := newExpiryJoinRig(t, false, true)
	const sessionID = "ses_join_lease_free"
	standIn := listenertest.StartStandIn(t, r.conn, sessionID, listenertest.Received)
	r.registration(t, r.active, sessionID, nil)
	lost := r.publish(t, sessionID)
	joinFrameAt(t, standIn, lost)
	at := r.active.Control.Clock(t).Now.Add(walkedAge)
	r.cycleAt(t, r.active, at)
	r.requireOwed(t, sessionID, lost)
	r.expire(t, lost)
	r.cycleAt(t, r.active, at.Add(presenceInterval))
	r.requireLost(t, sessionID, lost)
	key := r.notice(t, r.active, sessionID)
	r.requireReport(t, sessionID, key, lost)
}

func TestExpiryJoinReceiveTermLostBetweenWindowsStopsPositionQueries(t *testing.T) {
	t.Parallel()
	r := newExpiryJoinRig(t, true, false)
	const topic = "notifications.team.expiry-join.broadcast"
	sessions := make([]string, expiryPositionReadsAtOnce+1)
	hosts := make([]*listenertest.StandIn, len(sessions))
	for i := range sessions {
		sessions[i] = fmt.Sprintf("ses_join_window_%d", i)
		hosts[i] = listenertest.StartStandIn(t, r.conn, sessions[i], listenertest.Received)
		r.register(t, r.active, sessions[i], "join-1", nil, topic)
	}
	lost := r.publishSubject(t, topic)
	for _, host := range hosts {
		joinFrameAt(t, host, lost)
	}
	at := r.active.Control.Clock(t).Now.Add(walkedAge)
	r.cycleAt(t, r.active, at)
	for _, sessionID := range sessions {
		r.requireOwed(t, sessionID, lost)
	}
	queries := make([]*testnats.Withheld, len(sessions))
	for i, sessionID := range sessions {
		queries[i] = r.active.requests.Withhold(causeInfoSubject(fixedConsumerName(t, sessionID)), "")
		t.Cleanup(queries[i].Release)
	}
	r.expire(t, lost)
	cycleAt := at.Add(presenceInterval)
	r.setClock(t, r.active, cycleAt)
	testwait.Eventually(t, "the first full window of position reads to wait at the wire", func() bool {
		return len(slices.DeleteFunc(slices.Clone(queries), func(query *testnats.Withheld) bool { return query.Requests() == 0 })) == expiryPositionReadsAtOnce
	})
	var unasked int
	for i, query := range queries {
		if query.Requests() == 0 {
			unasked = i
		}
	}
	after := r.active.Control.Seq(t)
	cutMoveLease(t, r.active.lease, r.active.instance)
	awaitMoveTermLoss(t, r.active.Listener, after)
	for i, query := range queries {
		if i != unasked {
			query.Release()
		}
	}
	r.awaitCycleWithoutQuery(t, r.active, cycleAt, queries[unasked])
	awaitRelaying(t, r.standby.Listener, []bool{true})
	r.cycleAt(t, r.standby, cycleAt.Add(expiryWalkLease))
	r.requireLost(t, sessions[unasked], lost)
	key := r.notice(t, r.standby, sessions[unasked])
	r.requireReport(t, sessions[unasked], key, lost)
	requireNoJoinNotice(t, r.registration(t, r.standby, sessions[unasked], &key))
}

func TestExpiryJoinWalkLosesTermBetweenRecipientWindows(t *testing.T) {
	t.Parallel()
	expiryJoinWalkTermLoss(t, false)
}

func TestExpiryJoinWalkRegainsTermBeforeRecipientWindowReturns(t *testing.T) {
	t.Parallel()
	expiryJoinWalkTermLoss(t, true)
}

func expiryJoinWalkTermLoss(t *testing.T, regain bool) {
	t.Helper()
	r := newExpiryJoinRig(t, false, false)
	const topic = "notifications.team.expiry-join.recipient-windows"
	sessions := make([]string, expiryWalkReadAhead+1)
	hosts := make([]*listenertest.StandIn, len(sessions))
	for i := range sessions {
		sessions[i] = fmt.Sprintf("ses_join_recipients_%d", i)
		hosts[i] = listenertest.StartStandIn(t, r.conn, sessions[i], listenertest.Received)
		r.register(t, r.active, sessions[i], "join-1", nil, topic)
	}
	lost := r.publishSubject(t, topic)
	for _, host := range hosts {
		joinFrameAt(t, host, lost)
	}
	walker := r.startOn(t, r.machine+"-walker")
	awaitRelaying(t, walker.Listener, []bool{true})
	at := r.active.Control.Clock(t).Now.Add(walkedAge)
	walker.Control.SetClock(t, time.Now().Truncate(time.Millisecond))
	queries := make([]*testnats.Withheld, len(sessions))
	for i, sessionID := range sessions {
		queries[i] = walker.requests.Withhold(causeInfoSubject(fixedConsumerName(t, sessionID)), "")
		t.Cleanup(queries[i].Release)
	}
	r.setClock(t, walker, at)
	testwait.Eventually(t, "the first recipient window to wait at the wire", func() bool {
		return len(slices.DeleteFunc(slices.Clone(queries), func(query *testnats.Withheld) bool { return query.Requests() == 0 })) == expiryWalkReadAhead
	})
	var unasked int
	for i, query := range queries {
		if query.Requests() == 0 {
			unasked = i
		}
	}
	after := walker.Control.Seq(t)
	heal := cutMoveLease(t, walker.lease, walker.instance)
	awaitMoveTermLoss(t, walker.Listener, after)
	if regain {
		heal()
		awaitRelaying(t, walker.Listener, []bool{true, false, true})
	}
	for i, query := range queries {
		if i != unasked {
			query.Release()
		}
	}
	r.awaitCycleWithoutQuery(t, walker, at, queries[unasked])
	place := r.place(t)
	if place.Through >= lost {
		t.Fatalf("the interrupted walker passed a message before all its recipients were recorded: %+v, message %d", place, lost)
	}
	leaseEnd := expiryWalkLeaseEnd(place)
	r.cycleAt(t, r.active, leaseEnd)
	for _, sessionID := range sessions {
		r.requireOwed(t, sessionID, lost)
	}
	r.expire(t, lost)
	r.cycleAt(t, r.active, leaseEnd.Add(presenceInterval))
	r.requireLost(t, sessions[unasked], lost)
	key := r.notice(t, r.active, sessions[unasked])
	r.requireReport(t, sessions[unasked], key, lost)
	requireNoJoinNotice(t, r.registration(t, r.active, sessions[unasked], &key))
	requireNoJoinNotice(t, r.registration(t, r.active, sessions[unasked], nil))
}

func TestExpiryJoinShutdownWaitsForItsPresenceObserver(t *testing.T) {
	t.Parallel()
	r := newExpiryJoinRig(t, false, false)
	control := r.active.Control
	exit := control.Arm(t, listenertest.BarrierPresenceObserverBeforeExit, listenertest.Selector{})
	drain := control.Arm(t, listenertest.BarrierListenerBeforeDrain, listenertest.Selector{})
	drains := func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventReached && event.Hold == drain.ID
	}
	r.active.Terminate(t)
	control.AwaitReached(t, 0, exit)
	waiting := control.Await(t, 0, "the stop to come to its wait for the key-value loops", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventKVLoopsWait
	})
	held, cancel := context.WithTimeout(testwait.Context(t), stopHTTPGrace/4)
	defer cancel()
	if early, found := control.AwaitWithin(t, held, 0, "a drain while the presence observer still runs", drains); found {
		t.Fatalf("the stop began to drain NATS while its presence observer still ran: %+v", early)
	}
	control.Release(t, exit.ID)
	drained := control.Await(t, waiting.Seq, "the stop to drain NATS once the observer ended", drains)
	released := control.Await(t, 0, "the observer to go on", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventReleased && event.Hold == exit.ID
	})
	if drained.Seq < released.Seq {
		t.Fatalf("the stop drained NATS at event %d, before the observer went on at event %d", drained.Seq, released.Seq)
	}
	control.Release(t, drain.ID)
	r.active.WaitExit(t, "SIGTERM")
}

func TestExpiryJoinLosingTermStopsReadsThroughDeletedNumbers(t *testing.T) {
	t.Parallel()
	r := newExpiryJoinRig(t, true, false)
	const subject = "notifications.team.expiry-join.deleted"
	r.publishSubject(t, subject)
	deleted := make([]uint64, expiryWalkReadAhead+2)
	for i := range deleted {
		deleted[i] = r.publishSubject(t, subject)
	}
	r.publishSubject(t, subject)
	for _, sequence := range deleted {
		if err := r.js.DeleteMsg(bus.Stream, sequence); err != nil {
			t.Fatal(err)
		}
	}
	reads := "$JS.API.STREAM.MSG.GET." + bus.Stream
	first := r.active.requests.Withhold(reads, fmt.Sprintf(`"seq":%d}`, deleted[0]))
	next := r.active.requests.Withhold(reads, fmt.Sprintf(`"seq":%d}`, deleted[expiryWalkReadAhead]))
	t.Cleanup(first.Release)
	t.Cleanup(next.Release)
	at := r.active.Control.Clock(t).Now.Add(walkedAge)
	r.setClock(t, r.active, at)
	testwait.Receive(t, "the read through the first deleted number to wait", first.Held())
	after := r.active.Control.Seq(t)
	cutMoveLease(t, r.active.lease, r.active.instance)
	awaitMoveTermLoss(t, r.active.Listener, after)
	first.Release()
	r.awaitCycleWithoutQuery(t, r.active, at, next)
	if place := r.place(t); place.Through >= deleted[expiryWalkReadAhead] {
		t.Fatalf("the old term passed numbers after its held read: %+v", place)
	}
}
