package main

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type knownRig struct {
	*knownSessionRig
	kv nats.KeyValue
}

func setupKnownRig(t *testing.T, options ...bus.ConnectOption) *knownRig {
	t.Helper()
	rig := &knownRig{knownSessionRig: newKnownSessionRig(t, options...)}
	kv, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}
	rig.kv = kv
	return rig
}

func (r *knownRig) subscribe(t *testing.T, sessionID string, topics []string) {
	t.Helper()
	r.register(t, sessionID, map[string]any{
		"topics":             topics,
		"title":              "a known session",
		"capabilities":       []string{"aside"},
		"client_instance_id": "inst_one",
	})
}

func (r *knownRig) revision(t *testing.T, sessionID string) uint64 {
	t.Helper()
	entry, err := r.kv.Get(sessionID)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return 0
	}
	if err != nil {
		t.Fatalf("read %s from the known-session bucket: %v", sessionID, err)
	}
	return entry.Revision()
}

func knownMatchedIDs(known *session.KnownSessions, topic string) []string {
	ids := []string{}
	known.MatchEach(topic, func(record session.KnownSession) { ids = append(ids, record.SessionID) })
	slices.Sort(ids)
	return ids
}

// recordKnown writes record as the registration route writes a session's known-session record:
// admitted as the record's principal first, then written at the admission's revision
// (session.KnownSessions.AdmitRegistration, RecordRegistrationWithin). A row that needs the store
// to know a session its own registration did not record writes the record so, since only a
// registration creates one: an interest change or a clean stop of a session the bucket holds no
// record of writes nothing (session.KnownSessions.RecordWithin).
func recordKnown(t *testing.T, known *session.KnownSessions, record session.KnownSession) {
	t.Helper()
	admission, err := known.AdmitRegistration(testwait.Context(t), record.SessionID, record.Principal, nil, nil)
	if err != nil {
		t.Fatalf("admit %s's registration as %q: %v", record.SessionID, record.Principal, err)
	}
	if err := known.RecordRegistrationWithin(testwait.Context(t), admission, record, nil); err != nil {
		t.Fatalf("record %s's registration: %v", record.SessionID, err)
	}
}

func TestARegistrationWritesTheKnownSessionRecordWithTheRegisteredTopics(t *testing.T) {
	t.Parallel()
	rig := setupKnownRig(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)))
	budgetsUntilTheDeadline(t, rig.deps)
	rig.deps.clock = heldToTheGiveUp(t)
	team := "notifications.team.deploy-squad"
	rig.subscribe(t, "ses_registered", []string{team, "notifications.github.sjawhar.legion.pr.1"})

	record, ok := rig.known.Get("ses_registered")
	if !ok {
		t.Fatal("the registration wrote no known-session record")
	}
	stored, cached := rig.harness.registry.CachedInterest("ses_registered")
	if !cached {
		t.Fatal("the registration stored no interest row")
	}
	if !slices.Equal(record.Topics, stored.Topics) {
		t.Errorf("the record's topics are %v, want the registration's stored topics %v", record.Topics, stored.Topics)
	}
	if !slices.Contains(record.Topics, team) {
		t.Errorf("the record's topics are %v, want the team topic %q the registration stored", record.Topics, team)
	}
	if !slices.Contains(record.Topics, contracts.LegacyAgentSubject("ses_registered")) {
		t.Errorf("the record's topics are %v, want the session's own agent subject", record.Topics)
	}
	if filter := rig.filters(t, "ses_registered"); !slices.Contains(filter, team) {
		t.Errorf("the consumer filter %v does not hold the team topic the record counts the session for", filter)
	}
	if record.Title != "a known session" || !slices.Equal(record.Capabilities, []string{"aside"}) {
		t.Errorf("record = %#v, want the registration's title and capabilities", record)
	}
	if record.LastSeen != rig.clock.Now().UnixMilli() {
		t.Errorf("record.LastSeen = %d, want the write's clock %d", record.LastSeen, rig.clock.Now().UnixMilli())
	}
	if got := knownMatchedIDs(rig.known, team); !slices.Equal(got, []string{"ses_registered"}) {
		t.Errorf("MatchEach of the team topic = %v, want the session just registered", got)
	}
}

func TestARegistrationWhoseRecordWriteFailsWithTheBucketThereIsNotReadAsTheBucketMissing(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_record_refused"
	rig := newKnownSessionRig(t)
	js := rig.harness.client.JS()
	info, err := js.StreamInfo("KV_" + bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("read the known-session bucket's stream: %v", err)
	}
	info.Config.MaxMsgSize = 1
	if _, err := js.UpdateStream(&info.Config); err != nil {
		t.Fatalf("make the known-session stream take no write: %v", err)
	}
	if _, err := rig.known.AdmitRegistration(t.Context(), sessionID, "", nil, nil); err != nil {
		t.Fatalf("control: a registration's admission over the bucket that takes no write = %v; the case needs the read to stand and the write alone to fail", err)
	}

	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, postJSON("/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-"+sessionID)))
	if recorder.Code != http.StatusRequestEntityTooLarge || strings.Contains(recorder.Body.String(), knownBucketNotOpenWarning) {
		t.Errorf("the registration whose record write the bucket refused answered %d %s; want the store's own refusal, 413, and not the warning that the bucket is not open",
			recorder.Code, recorder.Body.String())
	}
	if _, found, err := rig.known.Read(t.Context(), sessionID); err != nil || found {
		t.Fatalf("control: the store's record of the registration after its write = found %t, %v; the case needs a write that stored nothing, with the bucket answering reads", found, err)
	}
	if _, err := js.StreamInfo("KV_" + bus.KnownSessionBucket); err != nil {
		t.Fatalf("control: the known-session bucket is not there, so this test says nothing about a write that failed with it there: %v", err)
	}
	if _, ok := rig.harness.registry.CachedInterest(sessionID); !ok {
		t.Error("the refused registration's interest row did not stand: what it stored before its record write is not undone")
	}
}

func TestACleanStopKeepsTheKnownSessionRecordAndMovesLastSeen(t *testing.T) {
	t.Parallel()
	rig := setupKnownRig(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)))
	budgetsUntilTheDeadline(t, rig.deps)
	rig.deps.clock = heldToTheGiveUp(t)
	team := "notifications.team.deploy-squad"
	rig.subscribe(t, "ses_stopping", []string{team})
	registered, ok := rig.known.Get("ses_stopping")
	if !ok {
		t.Fatal("the registration wrote no known-session record")
	}

	rig.clock.Advance(time.Minute)
	rig.stop(t, "ses_stopping")

	stopped, ok := rig.known.Get("ses_stopping")
	if !ok {
		t.Fatal("the clean stop removed the known-session record")
	}
	if !slices.Equal(stopped.Topics, registered.Topics) {
		t.Errorf("the stopped record's topics are %v, want the registered %v", stopped.Topics, registered.Topics)
	}
	if stopped.LastSeen != rig.clock.Now().UnixMilli() {
		t.Errorf("the stopped record's last_seen = %d, want the stop's clock %d", stopped.LastSeen, rig.clock.Now().UnixMilli())
	}
	if stopped.LastSeen <= registered.LastSeen {
		t.Errorf("the stop left last_seen at %d, want it past the registration's %d", stopped.LastSeen, registered.LastSeen)
	}
	if got := knownMatchedIDs(rig.known, team); !slices.Equal(got, []string{"ses_stopping"}) {
		t.Errorf("MatchEach of the team topic after the stop = %v, want the stopped session", got)
	}
}

func TestAHundredUnchangedHeartbeatsWriteTheRecordAtMostTwice(t *testing.T) {
	t.Parallel()
	rig := setupKnownRig(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)))
	budgetsUntilTheDeadline(t, rig.deps)
	rig.deps.clock = heldToTheGiveUp(t)
	topics := []string{"notifications.team.deploy-squad"}
	const heartbeats = 100
	step := 5 * time.Second
	if total := step * (heartbeats - 1); total >= session.KnownSessionRefreshAge {
		t.Fatalf("the heartbeats span %s, which is not inside the %s refresh age", total, session.KnownSessionRefreshAge)
	}
	for i := range heartbeats {
		if i > 0 {
			rig.clock.Advance(step)
		}
		rig.subscribe(t, "ses_heartbeat", topics)
	}
	if revision := rig.revision(t, "ses_heartbeat"); revision > 2 {
		t.Errorf("%d unchanged heartbeats wrote the record %d times, want at most 2", heartbeats, revision)
	} else {
		t.Logf("%d unchanged heartbeats inside %s wrote the record %d time(s)", heartbeats, session.KnownSessionRefreshAge, revision)
	}

	rig.subscribe(t, "ses_heartbeat", append(slices.Clone(topics), "notifications.team.another-squad"))
	record, ok := rig.known.Get("ses_heartbeat")
	if !ok {
		t.Fatal("the record is gone after a changed registration")
	}
	if !slices.Contains(record.Topics, "notifications.team.another-squad") {
		t.Errorf("the record's topics are %v, want the topic the changed registration added", record.Topics)
	}
}

func TestARefollowWritesTheKnownSessionRecord(t *testing.T) {
	t.Parallel()
	rig := setupKnownRig(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)))
	budgetsUntilTheDeadline(t, rig.deps)
	rig.deps.clock = heldToTheGiveUp(t)
	rig.deps.consumers.clock = heldToTheGiveUp(t)
	kept, dropped := "notifications.team.deploy-squad", "notifications.team.other-squad"
	rig.subscribe(t, "ses_refollow", []string{kept, dropped})
	registered, ok := rig.known.Get("ses_refollow")
	if !ok {
		t.Fatal("the registration wrote no known-session record")
	}
	if !slices.Contains(registered.Topics, dropped) {
		t.Fatalf("the registered record's topics are %v, want the topic the unsubscribe will remove", registered.Topics)
	}
	if entry := rig.entry(t, "ses_refollow"); entry.Delivery != session.DeliveryConsumer {
		t.Fatalf("ses_refollow's entry is %#v, want one that records consumer delivery", entry)
	}

	rig.clock.Advance(session.KnownSessionRefreshAge + time.Minute)
	body, err := json.Marshal(map[string]any{"session_id": "ses_refollow", "topics": []string{dropped}})
	if err != nil {
		t.Fatal(err)
	}
	rig.post(t, "/v1/interests/unsubscribe", string(body))

	after, ok := rig.known.Get("ses_refollow")
	if !ok {
		t.Fatal("the unsubscribe removed the known-session record")
	}
	if slices.Contains(after.Topics, dropped) {
		t.Errorf("the record's topics are %v, want the unsubscribed %q gone", after.Topics, dropped)
	}
	if !slices.Contains(after.Topics, kept) {
		t.Errorf("the record's topics are %v, want the topic the session still follows", after.Topics)
	}
	if after.LastSeen != rig.clock.Now().UnixMilli() {
		t.Errorf("the record's last_seen = %d, want the unsubscribe's clock %d", after.LastSeen, rig.clock.Now().UnixMilli())
	}
	if filter := rig.filters(t, "ses_refollow"); slices.Contains(filter, dropped) {
		t.Errorf("the consumer filter %v still holds the unsubscribed %q", filter, dropped)
	}
}

func TestRemovingASessionsInterestsThroughTheAdminRouteEmptiesItsRecord(t *testing.T) {
	t.Parallel()
	rig := setupKnownRig(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)))
	budgetsUntilTheDeadline(t, rig.deps)
	rig.deps.clock = heldToTheGiveUp(t)
	held := http.NewServeMux()
	registerV1Routes(held, rig.deps, "test-machine", rig.harness.config.logger)
	team := "notifications.team.deploy-squad"
	rig.subscribe(t, "ses_admin_removed", []string{team})
	registered, ok := rig.known.Get("ses_admin_removed")
	if !ok {
		t.Fatal("the registration wrote no known-session record")
	}
	if !slices.Contains(registered.Topics, team) {
		t.Fatalf("the registered record's topics are %v, want the team topic the removal will take", registered.Topics)
	}

	rig.clock.Advance(session.KnownSessionRefreshAge + time.Minute)
	recorder := httptest.NewRecorder()
	held.ServeHTTP(recorder, httptest.NewRequest(http.MethodDelete, "/v1/interests/ses_admin_removed", nil))
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("DELETE /v1/interests/ses_admin_removed: status=%d body=%s", recorder.Code, recorder.Body.String())
	}

	after, ok := rig.known.Get("ses_admin_removed")
	if !ok {
		t.Fatal("the removal took the known-session record; it must stay, naming no topic")
	}
	if len(after.Topics) != 0 {
		t.Errorf("the record's topics are %v, want none: the route removed every interest the session had", after.Topics)
	}
	if after.LastSeen != rig.clock.Now().UnixMilli() {
		t.Errorf("the record's last_seen = %d, want the removal's clock %d", after.LastSeen, rig.clock.Now().UnixMilli())
	}
	if got := knownMatchedIDs(rig.known, team); len(got) != 0 {
		t.Errorf("the team topic still matches %v, so a publish on it would count a session that no longer follows it", got)
	}
}

const deniedBucketOpenWait = 50 * time.Millisecond

func TestAListenerWhoseKnownSessionBucketIsNotOpenCarriesNeitherCount(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, listenerGrantBeforeSessionConsumers()...)
	connectionLog := &cmdtest.LockedBuffer{}
	client, err := bus.ConnectOwningStream([]string{grant.URL}, bus.WithReplicas(1), answeredRequests(t), startGuardAtGiveUp(t),
		bus.WithClock(heldToTheGiveUp(t)),
		bus.WithEnvironment(testnats.SeedOnly(seed)), bus.WithLogger(slog.New(slog.NewJSONHandler(connectionLog, nil))))
	if err != nil {
		t.Fatalf("connect the listener's user: %v", err)
	}
	bustest.Fixture(client.Conn)
	t.Cleanup(client.Close)
	storeLog := &cmdtest.LockedBuffer{}
	known, err := session.OpenKnownSessions(t.Context(), client.Conn, session.WithKnownSessionReplicas(1),
		session.WithKnownSessionLogger(slog.New(slog.NewJSONHandler(storeLog, nil))),
		session.WithKnownSessionOpenWait(deniedBucketOpenWait))
	if err != nil {
		t.Fatalf("open the known-session store over a bucket the grant does not carry: %v", err)
	}
	t.Cleanup(known.StopWatch)
	if known.Opened() {
		t.Fatal("the bucket opened under a grant that does not carry it, so this test says nothing about a listener that cannot open it")
	}
	if logged := storeLog.String(); !strings.Contains(logged, "the known-session bucket is not open") {
		t.Fatalf("the store did not report its bucket not open; its log:\n%s", logged)
	}
	lookup := "$JS.API.STREAM.INFO.KV_" + bus.KnownSessionBucket
	testwait.Next(t, "the listener's connection to report the server's refusal of the store's request "+lookup, connectionLog.Stream(), func(line string) bool {
		return strings.Contains(line, "envoy nats async error") && strings.Contains(line, "Permissions Violation for Publish") && strings.Contains(line, lookup)
	})

	harness := newListenerDeliveryHarnessOn(t, client)
	deps := harness.publishDeps(t)
	deps.known = known
	recipients, connected := recipientCounts(t.Context(), deps, "notifications.team.deploy-squad", "ses_sender", deps.client.PublishTakesJetStream(t.Context(), "notifications.team.deploy-squad"))
	if recipients != nil || connected != nil {
		t.Errorf("the counts are %v and %v, want both left out while the bucket is not open", recipients, connected)
	}
	if _, recorded := known.Get("ses_sender"); recorded {
		t.Error("a store whose bucket is not open answered a record")
	}
	if err := known.RecordWithin(testwait.Context(t), session.KnownSession{SessionID: "ses_sender"}, nil); err != nil {
		t.Errorf("a write to a store whose bucket is not open answered %v, want nil: it writes nothing and fails nothing", err)
	}
}
