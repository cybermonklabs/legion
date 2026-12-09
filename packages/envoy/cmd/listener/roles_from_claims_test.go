package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// publishedSender sends one message from source to target through the send route and returns the
// sender the published envelope carries, as the target's own subscription reads it, after checking
// the route's answer carries the same.
func publishedSender(t *testing.T, state *listenerDeps, source, target string) *contracts.EnvelopeSender {
	t.Helper()
	probe, err := state.client.Conn.SubscribeSync(contracts.LegacyAgentSubject(target))
	if err != nil {
		t.Fatalf("subscribe to %s: %v", target, err)
	}
	defer func() { _ = probe.Unsubscribe() }()
	flushCtx, releaseFlush := clock.WithShownDeadline(testwait.Context(t))
	defer releaseFlush()
	if err := state.client.Conn.FlushWithContext(flushCtx); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	recorder := httptest.NewRecorder()
	sendHandler(state, logging.New("test")).ServeHTTP(recorder, postJSON("/v1/messages/send", sendBody(map[string]any{
		"source": "agent", "source_session": source, "target_session": target, "message": "who holds what?",
	})))
	if recorder.Code != http.StatusOK {
		t.Fatalf("send from %s: status %d, body %s; want 200", source, recorder.Code, recorder.Body.String())
	}
	var answered contracts.Envelope
	if err := json.Unmarshal(recorder.Body.Bytes(), &answered); err != nil {
		t.Fatalf("decode the send answer %s: %v", recorder.Body.String(), err)
	}
	msg, err := probe.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the envelope %s sent: %v", source, err)
	}
	var published contracts.Envelope
	if err := json.Unmarshal(msg.Data, &published); err != nil {
		t.Fatalf("decode the published envelope: %v", err)
	}
	if published.Sender == nil || published.Sender.SessionID != source {
		t.Fatalf("the published envelope's sender = %+v, want %s", published.Sender, source)
	}
	if answered.Sender == nil || !slices.Equal(answered.Sender.Roles, published.Sender.Roles) {
		t.Fatalf("the send answered sender %+v, but published %+v", answered.Sender, published.Sender)
	}
	return published.Sender
}

// sessionRows is GET /v1/sessions by session id.
func sessionRows(t *testing.T, registry *store.Registry, state *listenerDeps) map[string]listenerwire.SessionInfo {
	t.Helper()
	recorder := httptest.NewRecorder()
	sessionsHandler(routesTimeouts{state}, registry, state.sessions, nil).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/sessions", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET /v1/sessions: status %d, body %s; want 200", recorder.Code, recorder.Body.String())
	}
	var rows []listenerwire.SessionInfo
	if err := json.Unmarshal(recorder.Body.Bytes(), &rows); err != nil {
		t.Fatalf("decode GET /v1/sessions: %v", err)
	}
	byID := map[string]listenerwire.SessionInfo{}
	for _, row := range rows {
		byID[row.SessionID] = row
	}
	return byID
}

// storedClaim is the record of a claim naming session, as these tests store it straight to the
// role bucket, where another listener's claim lands. Its ClaimedAt is read from the wall clock,
// which is the clock these tests' registries read (store.Open's default: setupSessionsTest gives
// none), and nothing these tests run judges it: a session's roles are read from a claim's holder
// alone (store.Registry.RolesHeldBy), and a claim's age is weighed only by the claim route
// (store.Registry.ClaimRenewedWithin, from roleOwnSessionVerdict), which they do not call.
func storedClaim(t *testing.T, session string) []byte {
	t.Helper()
	value, err := json.Marshal(store.RoleClaim{HolderSessionID: session, ClaimedAt: time.Now().UnixMilli()})
	if err != nil {
		t.Fatalf("encode the claim naming %s: %v", session, err)
	}
	return value
}

// roleViewUnanswered reports whether recorder carries the answer a session route gives when the
// role claim view refuses it: the 503 with Retry-After: 1 whose body begins busUnansweredPrefix
// and carries store.ErrRoleViewNotReady's reason. The reason is part of the check because a bus
// that did not answer earns the same status, the same header and the same prefix, and these tests
// are about the view: an assertion that took either answer would pass for a silent bus, which is
// not what they set up.
func roleViewUnanswered(recorder *httptest.ResponseRecorder) bool {
	body := recorder.Body.String()
	return recorder.Code == http.StatusServiceUnavailable &&
		recorder.Header().Get("Retry-After") == "1" &&
		strings.Contains(body, busUnansweredPrefix) &&
		strings.Contains(body, store.ErrRoleViewNotReady.Error())
}

// A session holds a role exactly when the role's claim names it, and every place that says who
// holds a role says so from the claims: a row of GET /v1/sessions, GET /v1/registry/<session_id>
// (which Dispatch's route roster reads) and the sender a send stamps. A session whose record keeps
// the role's topic from a claim another session now holds is reported holding nothing, and the
// claim's holder holds the role though its record lacks the topic, or though it has no interest
// record at all.
func TestARoleIsHeldByTheSessionItsClaimNamesWhateverTheRecordsTopics(t *testing.T) {
	t.Parallel()
	const (
		stale  = "ses_claims_stale_topic"
		holder = "ses_claims_holder_without_topic"
		bare   = "ses_claims_holder_without_record"
		target = "ses_claims_target"
	)
	client := setupPublishTestClient(t)
	seeding, sessions := setupSessionsTest(t,
		map[string][]string{stale: {contracts.RoleTopicPrefix + "reviewer"}, holder: nil, target: nil},
		[]string{stale, holder, bare, target})
	// Seed through the shared fixture, then read through a registry whose scheduled repair
	// is held. Only the incremental watch can apply the claims written after its first read.
	seeding.EndWatch(testwait.Context(t))
	reads := &kvwatchtest.Waits{}
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1),
		store.WithTimerClock(heldToTheGiveUp(t)), store.WithRequestWait(untilGiveUp(t)),
		store.WithRoleClaimWatch(kvwatch.WithStreamProbeInterval(0), kvwatch.WithAfterFunc(reads.After)))
	if err != nil {
		t.Fatalf("open the registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	waitForRegistry(t, registry)
	// The claims go in as another listener's claim would, straight to the role bucket, so no record
	// gains a topic on the way.
	roles, err := client.JS().KeyValue(bus.RoleClaimBucket)
	if err != nil {
		t.Fatalf("open the role bucket: %v", err)
	}
	for role, session := range map[string]string{"reviewer": holder, "planner": bare} {
		if _, err := roles.Put(role, storedClaim(t, session)); err != nil {
			t.Fatalf("store %s's claim naming %s: %v", role, session, err)
		}
	}
	testwait.Until(t, "the claims to reach the registry's view", func() (string, bool) {
		a, errA := registry.RolesHeldBy(holder)
		b, errB := registry.RolesHeldBy(bare)
		return fmt.Sprintf("%s: %v (%v); %s: %v (%v)", holder, a, errA, bare, b, errB),
			errA == nil && errB == nil && slices.Equal(a, []string{"reviewer"}) && slices.Equal(b, []string{"planner"})
	})
	state := holdRouteBounds(&listenerDeps{client: client, registry: registry, sessions: sessions})
	want := map[string][]string{stale: {}, holder: {"reviewer"}, bare: {"planner"}}

	rows := sessionRows(t, registry, state)
	if topics := rows[stale].Topics; !slices.Contains(topics, contracts.RoleTopicPrefix+"reviewer") {
		t.Fatalf("%s's row has topics %v; the test needs its stale role topic there", stale, topics)
	}
	if topics := rows[bare].Topics; len(topics) != 0 {
		t.Fatalf("%s's row has topics %v; the test needs it to have no interest record", bare, topics)
	}
	for session, roles := range want {
		if got := rows[session].Roles; !slices.Equal(got, roles) {
			t.Errorf("GET /v1/sessions reports %s holding %v, want %v", session, got, roles)
		}
		answer := sessionEntryRoute(t, state, session)
		if answer.Code != http.StatusOK {
			t.Fatalf("GET /v1/registry/%s: status %d, body %s; want 200", session, answer.Code, answer.Body.String())
		}
		if got := decodeSessionInfo(t, answer).Roles; !slices.Equal(got, roles) {
			t.Errorf("GET /v1/registry/%s reports roles %v, want %v", session, got, roles)
		}
		if got := publishedSender(t, state, session, target).Roles; !slices.Equal(got, roles) {
			t.Errorf("a send from %s stamps sender roles %v, want %v", session, got, roles)
		}
	}
}

// A claims view that cannot answer - here the role claim watcher ended, as nats.go ends it when its
// bucket goes away, and nothing replaced it - is not a session holding no roles. The two session
// routes answer the bus-unavailable 503 with Retry-After, never a row a roster would take for a
// role nobody holds. A send only stamps roles as a hint, so it still goes out, its sender carrying
// no roles.
func TestAClaimsViewThatCannotAnswerIsTheBusNotAnsweringOnTheSessionRoutes(t *testing.T) {
	t.Parallel()
	const (
		sender = "ses_claims_view_sender"
		target = "ses_claims_view_target"
	)
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t,
		map[string][]string{sender: nil, target: nil},
		[]string{sender, target})
	claimRoles(t, registry, sender, "reviewer")
	state := holdRouteBounds(&listenerDeps{client: client, registry: registry, sessions: sessions})
	if got := publishedSender(t, state, sender, target).Roles; !slices.Equal(got, []string{"reviewer"}) {
		t.Fatalf("control: a send from the claim's holder stamps roles %v, want [reviewer]", got)
	}

	endRoleClaimWatch(t, registry)
	testwait.Eventually(t, "the role claim view to stop answering once its watcher ended", func() bool {
		_, err := registry.RolesHeldBy(sender)
		return errors.Is(err, store.ErrRoleViewNotReady)
	})
	if registry.WatchErr() == nil {
		t.Fatal("the role claim view refuses while the registry reports no watcher that ended: the refusal is not the end of the watch this test sets up")
	}

	for _, route := range []struct {
		path    string
		handler http.Handler
	}{
		{"/v1/sessions", sessionsHandler(routesTimeouts{state}, registry, sessions, nil)},
		{"/v1/registry/" + sender, sessionEntryHandler(state)},
	} {
		recorder := httptest.NewRecorder()
		route.handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, route.path, nil))
		if !roleViewUnanswered(recorder) {
			t.Errorf("GET %s with a claims view that cannot answer: status %d, Retry-After %q, body %s; want the bus-unavailable 503 naming the role claim view's refusal",
				route.path, recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String())
		}
	}
	if got := publishedSender(t, state, sender, target).Roles; len(got) != 0 {
		t.Fatalf("a send whose claims view cannot answer stamps roles %v, want none", got)
	}
}

// refuseRoleClaimView puts registry's role claim view where a listener start leaves it before its
// first complete read of the bucket: the watcher feeding the view is replaced by one that has read
// nothing, so the copy cannot be served (kvwatch.Watcher.Servable) and RolesHeldBy refuses. The
// holders the old watcher delivered stay in the view, which is the hard case: an answer read from
// them would name the holder's role, so only the copy's own servability can refuse it. The
// replacement feeds nothing, so it never touches those holders, which the stopped watcher may
// still be applying under the registry's lock this goroutine does not hold. Package store's own
// tests drive the registry's real watcher through the same state; from here the watcher field is
// reached the way api_test.go reaches the session registry's (replaceRoleClaimWatcher).
//
// It returns the refill's end: calling it starts that replacement watcher, which reads the bucket
// and makes the copy servable again, and waits until the view answers (store.Registry.RoleViewErr,
// the state every read of the view is refused by). It feeds nothing while it reads, so the view
// answers with the holders it already had - the listener's own refill is the state a caller that
// does not want it simply leaves alone, as every caller before this one does.
func refuseRoleClaimView(t *testing.T, registry *store.Registry) func() {
	t.Helper()
	refilling := replaceRoleClaimWatcher(t, registry, func(kv bus.KeyValue) bus.KeyValue { return kv })
	return func() {
		t.Helper()
		refilling.Start()
		testwait.Eventually(t, "the role claim view to answer again", func() bool {
			return registry.RoleViewErr() == nil
		})
	}
}

// replaceRoleClaimWatcher stops registry's role claim watcher and puts in its place, not started,
// one that feeds nothing (feedsNothing) from handle(kv), kv being the stopped watcher's bucket
// handle, and returns it. The field is reached the way api_test.go reaches the session registry's.
func replaceRoleClaimWatcher(t *testing.T, registry *store.Registry, handle func(bus.KeyValue) bus.KeyValue) *kvwatch.Watcher {
	t.Helper()
	field := reflect.ValueOf(registry).Elem().FieldByName("roleWatcher")
	watcher := reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem()
	current := watcher.Interface().(*kvwatch.Watcher)
	current.Stop()
	replacement := kvwatch.New("role claims", handle(current.KV()), feedsNothing{})
	watcher.Set(reflect.ValueOf(replacement))
	t.Cleanup(replacement.Stop)
	return replacement
}

// endRoleClaimWatch ends the watch that feeds registry's role claim view as nats.go ends the watch
// of a bucket that was deleted, so the view refuses from then on for the reason it refuses then:
// its watcher ended and nothing replaced it.
//
// It puts in place of the registry's role claim watcher one whose watches are nats.go's own
// watchers, the last kept as it is made (lastWatchKV), starts it, and waits until its read of the
// bucket has completed and the view answers, so a refusal after that is the end and not a read
// still under way. The replacement feeds nothing, as refuseRoleClaimView's does, so the view
// answers with the holders the stopped watcher delivered. Then it stops nats.go's watcher: Stop
// unsubscribes it, and the subscription's closed handler closes the watcher's updates, the one
// place nats.go closes them (nats.go v1.55.0 jetstream/kv.go, WatchFiltered). A deleted bucket
// reaches the same handler later: once a heartbeat check finds the ordered consumer silent,
// nats.go creates the consumer again, the missing stream refuses it, and nats.go unsubscribes
// (js.go, activityCheck and resetOrderedConsumer), which takes about 20 s, four of its 5 s
// heartbeat intervals (orderedHeartbeatsInterval). From the close on the code is main's:
// kvwatch.Watcher.consume reads the closed updates, Watcher.closed records the current watcher's
// end as its terminal error, and store.Registry.RoleViewErr refuses on that error, as RolesHeldBy
// and RolesBySession then do. Package store's TestRolesHeldByRefusesWhenItsViewCannotAnswer
// deletes the bucket itself.
func endRoleClaimWatch(t *testing.T, registry *store.Registry) {
	t.Helper()
	watches := &lastWatchKV{}
	replacement := replaceRoleClaimWatcher(t, registry, func(kv bus.KeyValue) bus.KeyValue {
		watches.KeyValue = kv.WatchHandle()
		return bus.NewKeyValue(kv.Legacy(), watches, kv.Streams())
	})
	replacement.Start()
	testwait.Eventually(t, "the replacement role claim watcher's read to complete", func() bool {
		return registry.RoleViewErr() == nil
	})
	last := watches.last()
	if last == nil {
		t.Fatal("the replacement role claim watcher completed a read with no watch made through its handle")
	}
	if err := last.Stop(); err != nil {
		t.Fatalf("stop nats.go's watcher of the role bucket: %v", err)
	}
}

// lastWatchKV is a bucket's jetstream handle whose watches are nats.go's own watchers, the last of
// which it keeps for the test to end (endRoleClaimWatch).
type lastWatchKV struct {
	jetstream.KeyValue

	mu      sync.Mutex
	watcher jetstream.KeyWatcher
}

func (k *lastWatchKV) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	watcher, err := k.KeyValue.Watch(ctx, keys, opts...)
	if err == nil {
		k.mu.Lock()
		k.watcher = watcher
		k.mu.Unlock()
	}
	return watcher, err
}

// last is the last watcher Watch made, nil before the first.
func (k *lastWatchKV) last() jetstream.KeyWatcher {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.watcher
}

// feedsNothing is a kvwatch.Cache that keeps nothing: the replacement watcher must leave the
// registry's own view as the stopped watcher left it (refuseRoleClaimView).
type feedsNothing struct{}

func (feedsNothing) BeginRead(kvwatch.Read)            {}
func (feedsNothing) Apply(kvwatch.Entry, kvwatch.Read) {}
func (feedsNothing) CompleteRead(kvwatch.Read)         {}

// requireRolesOrUnanswered fails the test unless recorder answers 200 with the session's rows
// (rolesOf reads them) holding exactly want, or exactly kept, the copy the view had when the read
// under way began, or the role claim view's own bus-unavailable 503 (roleViewUnanswered). It
// reports whether the answer was the 200 holding want. Both lists name every role the session
// holds in the bucket being read, so no answer it allows is that session short of one.
func requireRolesOrUnanswered(t *testing.T, what string, recorder *httptest.ResponseRecorder, want, kept []string, rolesOf func([]byte) []string) bool {
	t.Helper()
	switch recorder.Code {
	case http.StatusOK:
		got := rolesOf(recorder.Body.Bytes())
		switch {
		case slices.Equal(got, want):
			return true
		case slices.Equal(got, kept):
			return false
		default:
			t.Fatalf("%s answered 200 with roles %v, want %v, the copy the view had (%v), or the bus-unavailable 503: a holder reported without its role", what, got, want, kept)
			return false
		}
	case http.StatusServiceUnavailable:
		if !roleViewUnanswered(recorder) {
			t.Fatalf("%s answered 503 with Retry-After %q and body %s, want the bus-unavailable 503 naming the role claim view's refusal", what, recorder.Header().Get("Retry-After"), recorder.Body.String())
		}
		return false
	default:
		t.Fatalf("%s answered %d %s, want 200 with roles %v or the bus-unavailable 503", what, recorder.Code, recorder.Body.String(), want)
		return false
	}
}

// A role claim view whose first scan its idle wait ended (kvwatch.ScanIdleTimeout) is not
// complete, so it says nothing about who holds a role. The two session routes answer the
// bus-unavailable 503 with Retry-After: 1, never the claim's holder listed with no roles, and a
// send still goes out, its sender carrying no roles.
func TestARoleViewWhoseFirstScanTimedOutIsTheBusNotAnsweringOnTheSessionRoutes(t *testing.T) {
	t.Parallel()
	const (
		holder = "ses_timed_out_view_holder"
		target = "ses_timed_out_view_target"
	)
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t,
		map[string][]string{holder: nil, target: nil},
		[]string{holder, target})
	claimRoles(t, registry, holder, "reviewer")
	state := holdRouteBounds(&listenerDeps{client: client, registry: registry, sessions: sessions})
	if got := decodeSessionInfo(t, sessionEntryRoute(t, state, holder)).Roles; !slices.Equal(got, []string{"reviewer"}) {
		t.Fatalf("control: GET /v1/registry/%s reports roles %v, want [reviewer]", holder, got)
	}
	refuseRoleClaimView(t, registry)

	for _, route := range []struct {
		path    string
		handler http.Handler
	}{
		{"/v1/sessions", sessionsHandler(routesTimeouts{state}, registry, sessions, nil)},
		{"/v1/registry/" + holder, sessionEntryHandler(state)},
	} {
		recorder := httptest.NewRecorder()
		route.handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, route.path, nil))
		if !roleViewUnanswered(recorder) {
			t.Errorf("GET %s with a role claim view whose first scan timed out: status %d, Retry-After %q, body %s; want the bus-unavailable 503 naming the role claim view's refusal",
				route.path, recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String())
		}
	}
	if got := publishedSender(t, state, holder, target).Roles; len(got) != 0 {
		t.Fatalf("a send whose role claim view timed out stamps roles %v, want none", got)
	}
}

// A recreated role bucket is read whole again, and nothing empties the view first: the copy keeps
// every holder it had through that read and loses only what the completed read found no evidence
// of (kvwatch.Copy). So until the read completes, GET /v1/registry/<session_id> and GET
// /v1/sessions answer the holder with the roles the copy held, or the bus-unavailable 503 with
// Retry-After: 1, and never the holder short of a role it holds, nor a part of the new bucket the
// read has reached so far. The read's completion is what resets the view, holders and revisions
// both: after it, a claim only the old bucket had (planner's) gives the holder nothing, and a claim
// the new bucket writes at a lower revision than the old bucket's claim of the same role
// (architect's) gives its holder the role, since a read of a recreated bucket drops the fence.
//
// The holder's claim is the last of thousands, and the routes are asked while the read is held,
// so how fast the read runs decides nothing. The registry's role claim watcher hands a stand-in
// (applyHolds) the read of each entry it is about to apply while that read's scan is under way
// (kvwatch.WithBeforeApply), on the read's own consume goroutine. The stand-in counts the entries
// of the reads of the new bucket, and at two of them it waits until the row lets it go, while the
// row asks both routes: the read's first entry, architect's claim, and the last filler's, the
// entry before reviewer's, which is the read's last. So every hold falls after the read has begun,
// since the watcher calls the stand-in for a read only once its watch has installed that read, and
// before the read completes, since a read completes only once its scan has delivered its last
// entry and the watcher has applied it. The routes read the registry's copies and the session
// registry, which reads on a connection of its own, so a hold changes what they answer only by
// where the read stands. An ask landed during the read when no completed read of the bucket is
// recorded once it was answered (store.Registry.RoleClaimRepair), and the row fails when none did,
// unless nats.go replaced the old watcher's held consumer (below).
//
// A hold holds the read's apply and nothing else. The connection goes on reading: the records the
// server sends meanwhile wait in nats.go's subscription, and the server's idle heartbeats reach
// that subscription, which nats.go's heartbeat check (js.go, activityCheck, every two of the
// consumer's 5 s heartbeat intervals) reads as activity, so the check resets no consumer of the
// read however long the row takes at a hold. The read is some 3,000 records of claims of about 100
// bytes, far inside the subscription's pending limits (natsgo.DefaultSubPendingMsgsLimit and
// DefaultSubPendingBytesLimit, 500,000 messages and 64 MiB), so nats.go drops none as a slow
// consumer.
//
// The read under test, the Rewatch's watch on a connection of the row's own, waits on four things
// in turn: the server's answer to the watch's create; each release of the stand-in; the end of its
// scan, nats.go's nil after the last record; then its read of the bucket's stream, which the watcher
// makes once the scan has ended (kvwatch's completeRead). The replacement connection has a held
// bus owner and answered request policy, so neither management request ends before the shared
// give-up. The row's waits name these in turn. The scan's idle wait
// (kvwatch.ScanIdleTimeout, 10 s) is held as well: the registry's
// role watch arms it through a watcherWaits the row never fires (kvwatch.WithScanIdleAfterFunc). A
// hold does not count toward that wait, since the watcher takes an entry as the scan's last from
// the moment the stand-in returns, but a scan whose records stopped coming would time out, and the
// watcher would read the bucket again 5 s later, a read that replaces the one under test. Held, the
// wait leaves a scan that never ends to fail the row at the give-up, which names the end of the
// read it waited for.
//
// The registry's role claim watcher as it runs before the Rewatch, the old watcher, must not read
// the new bucket by itself: such a read, completed, would take planner's claim out of the copy
// before the read under test began. So the old watcher's ordered consumer is deleted and held lost
// before the bucket is deleted (testnats.HoldConsumerLost): the old watcher is delivered nothing
// of the new bucket, and it reads that bucket by itself only where nats.go's heartbeat check
// replaces its lost consumer, which the hold's idle heartbeats keep the check from doing. Those
// heartbeats are the test's own timers, so a stall of the test past a whole check can still let
// nats.go replace it; ConsumerHold.Replaced says whether it did, and the row requires an ask
// during the read only where it did not. Where it did, the old watcher may read the new bucket
// too, and the stand-in counts the entries of that read with the Rewatch's. The synchronous Rewatch
// cannot hang on that read: the watcher calls the stand-in outside its applyMu, and the Rewatch's
// stop of the previous watcher unsubscribes it without reading its updates (kvwatch's consume,
// watch and subscription.stop). The watcher arms no stream probe (kvwatch.WithStreamProbeInterval),
// which would find the recreated bucket within 2 s and read it, and its scheduled read, due a
// minute after each read that completed (kvwatch.WithScheduledRead), is kept on kvwatchtest.Waits
// and never fired (kvwatch.WithAfterFunc). Waits hands the watcher's shorter waits to
// time.AfterFunc, and with the stream probe off a re-read's is the one left, which the old watcher
// does not arm once its read has completed and nothing more is delivered to it. A scan's idle wait
// never reaches Waits: the role watch arms it through the row's watcherWaits (above).
// setupSessionsTest's own registry is ended first (store.Registry.EndWatch), which unsubscribes its
// watchers and deletes their consumers, so nats.go makes no consumer again for its role claim
// watcher once the bucket is deleted, and the role stream carries no consumer but the old watcher's
// for the hold to take.
//
// A stall of the machine past a whole heartbeat check can still let nats.go reset the read's own
// consumer, as it can any ordered consumer's. So the row follows the role stream's consumer
// creates from before the Rewatch (testnats.FollowConsumerCreates), and a row that fails logs each
// create that replaced the read's consumer: a create by start sequence after the read's own create
// by last per subject, which is how nats.go makes an ordered consumer again (js.go,
// resetOrderedConsumer). A run that waits until the give-up then shows whether nats.go reset the
// read.
func TestARecreatedRoleBucketIsNeverAnsweredAsAHolderWithoutItsRole(t *testing.T) {
	t.Parallel()
	const (
		holder = "ses_recreated_roles_holder"
		filler = "ses_recreated_roles_filler"
		target = "ses_recreated_roles_target"
		claims = 3000
		// entries is how many entries a read of the new bucket delivers: architect's claim, the
		// filler claims and reviewer's claim, in the order they are stored.
		entries = claims + 2
	)
	client := setupPublishTestClient(t)
	// The session rows and the interest rows are setupSessionsTest's. Its registry's watchers are
	// ended at once (store.Registry.EndWatch), and nothing reads that registry again. The routes
	// read a registry of the test's own on the same account, whose role claim watcher arms no
	// stream probe, keeps its scheduled read on reads and its scans' idle waits on idleWaits, none
	// of them fired, hands the read of each entry of a scan to applies before it applies the entry,
	// and whose first read of the interest bucket takes both rows into its copy.
	seeding, sessions := setupSessionsTest(t,
		map[string][]string{holder: nil, target: nil},
		[]string{holder, target})
	seeding.EndWatch(testwait.Context(t))
	rewatchClient, err := bus.Connect([]string{testnats.URL(t)}, heldClient(t)...)
	if err != nil {
		t.Fatalf("connect the replacement bus: %v", err)
	}
	t.Cleanup(rewatchClient.Close)
	rewatchConn := rewatchClient.Conn
	applies := newApplyHolds(t, 1, entries-1)
	reads, idleWaits := &kvwatchtest.Waits{}, &watcherWaits{}
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1), store.WithTimerClock(heldToTheGiveUp(t)),
		store.WithRoleClaimWatch(kvwatch.WithStreamProbeInterval(0), kvwatch.WithAfterFunc(reads.After),
			kvwatch.WithScanIdleAfterFunc(idleWaits.after), kvwatch.WithBeforeApply(applies.before)), store.WithRequestWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	if err := registry.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the registry's caches: %v", err)
	}
	claimRoles(t, registry, holder, "reviewer", "planner")
	claimRoles(t, registry, target, "architect")
	state := holdRouteBounds(&listenerDeps{client: client, registry: registry, sessions: sessions})

	js := client.JS()
	old, err := js.KeyValue(bus.RoleClaimBucket)
	if err != nil {
		t.Fatalf("open the role bucket: %v", err)
	}
	oldArchitect, err := old.Get("architect")
	if err != nil {
		t.Fatalf("read architect's claim: %v", err)
	}
	// The old watcher's consumer is held lost from here (testnats.HoldConsumerLost), before the
	// bucket is deleted, since the hold reads the consumer and deletes it on the live stream. The
	// hold's idle heartbeats carry the sequences the consumer reports delivered, so the watcher's
	// subscription must have taken every record the consumer delivered before the hold reads them,
	// and the view does not show that: claimRoles applies each claim it writes to the view itself.
	// So the row waits until the consumer reports every record of the stream delivered, then
	// flushes the registry's connection, the one the watcher reads on: nats.go has read every record
	// the server wrote to that connection before the flush's answer, and the server writes a record
	// there as soon as its stream's send loop takes it from the consumer (nats-server consumer.go,
	// deliverMsg, which counts it delivered as it queues it). The writes after the hold land on the
	// recreated bucket's stream, which the deleted consumer does not read.
	admin := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(admin.Close)
	adminJS, err := jetstream.New(admin, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("admin JetStream: %v", err)
	}
	roleStream := "KV_" + bus.RoleClaimBucket
	watcherConsumer := cacheWatcherConsumer(t, adminJS, roleStream)
	lookups := testwait.Context(t)
	testwait.Until(t, "the role claim watcher's consumer "+watcherConsumer+" to report every record of "+roleStream+" delivered", func() (string, bool) {
		stream, err := adminJS.Stream(lookups, roleStream)
		if err != nil {
			t.Fatalf("read stream %s: %v", roleStream, err)
		}
		last := stream.CachedInfo().State.LastSeq
		for _, consumer := range consumerInfos(t, stream) {
			if consumer.Name == watcherConsumer {
				return fmt.Sprintf("delivered through stream sequence %d of %d, %d pending", consumer.Delivered.Stream, last, consumer.NumPending),
					consumer.Delivered.Stream == last && consumer.NumPending == 0
			}
		}
		t.Fatalf("%s no longer carries the role claim watcher's consumer %s", roleStream, watcherConsumer)
		return "", false
	})
	if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the registry's connection: %v", err)
	}
	hold := testnats.HoldConsumerLost(t, admin, roleStream, watcherConsumer)
	if err := js.DeleteKeyValue(bus.RoleClaimBucket); err != nil {
		t.Fatalf("delete the role bucket: %v", err)
	}
	recreated := testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: bus.RoleClaimBucket, Replicas: 1, Storage: natsgo.FileStorage})
	put := func(role, session string) uint64 {
		revision, err := recreated.Put(role, storedClaim(t, session))
		if err != nil {
			t.Fatalf("store %s's claim: %v", role, err)
		}
		return revision
	}
	if revision := put("architect", target); revision >= oldArchitect.Revision() {
		t.Fatalf("the new bucket's architect claim is at revision %d, the old one's at %d; the test needs the new one lower", revision, oldArchitect.Revision())
	}
	// The fillers go in as one pipelined burst of writes to the bucket's key subjects, and every
	// acknowledgement is read before reviewer's claim goes in, so that claim is the bucket's last.
	burst, err := client.Conn.JetStream()
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	fillerClaim := storedClaim(t, filler)
	acks := make([]natsgo.PubAckFuture, 0, claims)
	for i := range claims {
		ack, err := burst.PublishAsync(fmt.Sprintf("$KV.%s.filler-%04d", bus.RoleClaimBucket, i), fillerClaim)
		if err != nil {
			t.Fatalf("store filler claim %d: %v", i, err)
		}
		acks = append(acks, ack)
	}
	burstAcks(t, burst, fmt.Sprintf("the stream's acknowledgement of the %d filler claims", claims), acks)
	put("reviewer", holder)

	want := []string{"reviewer"}
	// planner's claim is the old bucket's alone, so it is the copy the view keeps until the read
	// of the new bucket completes and sweeps it.
	kept := []string{"planner", "reviewer"}
	entryRoles := func(body []byte) []string {
		var info listenerwire.SessionInfo
		if err := json.Unmarshal(body, &info); err != nil {
			t.Fatalf("decode GET /v1/registry/%s: %v", holder, err)
		}
		return info.Roles
	}
	listedRoles := func(body []byte) []string {
		var rows []listenerwire.SessionInfo
		if err := json.Unmarshal(body, &rows); err != nil {
			t.Fatalf("decode GET /v1/sessions: %v", err)
		}
		for _, row := range rows {
			if row.SessionID == holder {
				return row.Roles
			}
		}
		t.Fatalf("GET /v1/sessions answered 200 without %s: %s", holder, body)
		return nil
	}
	// ask asks both routes for the holder and reports whether both answered its roles.
	ask := func() bool {
		entry := sessionEntryRoute(t, state, holder)
		entryAnswered := requireRolesOrUnanswered(t, "GET /v1/registry/"+holder, entry, want, kept, entryRoles)
		list := httptest.NewRecorder()
		sessionsHandler(routesTimeouts{state}, registry, sessions, nil).ServeHTTP(list, httptest.NewRequest(http.MethodGet, "/v1/sessions", nil))
		listAnswered := requireRolesOrUnanswered(t, "GET /v1/sessions", list, want, kept, listedRoles)
		return entryAnswered && listAnswered
	}

	// The Rewatch returns once its watch has installed the read of the new bucket, after the server
	// has answered the watch's create. The read's scan then runs on the watcher's own consume
	// goroutine, where the stand-in holds it. The row learns that the read has begun from the stand-in
	// alone. The read's completion is the first completed read the registry records after the Rewatch.
	completed := registry.RoleClaimRepair().Completed
	creates := testnats.FollowConsumerCreates(t, admin, roleStream)
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		ownCreate, resets := false, 0
		for _, create := range creates.Take(t) {
			switch {
			case create.DeliverPolicy == "last_per_subject":
				ownCreate = true
			case ownCreate && create.DeliverPolicy == "by_start_sequence":
				resets++
				t.Logf("nats.go replaced the consumer of the read of the new bucket: %s, by start sequence at %d, filter %q", create.Subject, create.OptStartSeq, create.FilterSubject)
			}
		}
		if resets == 0 {
			t.Logf("no consumer create on %s replaced the consumer of the read of the new bucket", roleStream)
		}
	})
	if err := registry.Rewatch(testwait.Context(t), rewatchConn); err != nil {
		t.Fatalf("Rewatch: %v", err)
	}
	readCompleted := func() bool { return registry.RoleClaimRepair().Completed > completed }
	var heldAt []int
	refilling := 0
	for i, at := range applies.holds {
		waitFor := fmt.Sprintf("the read of the new bucket, once the server has answered its watch's create, to reach entry %d of its %d at the stand-in, or to complete", at.entry, entries)
		if i > 0 {
			waitFor = fmt.Sprintf("the read of the new bucket, let go at entry %d, to reach entry %d of its %d at the stand-in, or to complete", applies.holds[i-1].entry, at.entry, entries)
		}
		got := testwait.Until(t, waitFor, func() (heldRead, bool) {
			got := heldRead{held: at.reached(), completed: readCompleted()}
			return got, got.held || got.completed
		})
		if !got.held {
			break
		}
		heldAt = append(heldAt, at.entry)
		ask()
		if !readCompleted() {
			refilling++
		}
		at.release()
	}
	applies.releaseAll()
	last := applies.holds[len(applies.holds)-1].entry
	testwait.Until(t, fmt.Sprintf("the read of the new bucket, let go at entry %d, to complete: the end of its scan, nats.go's nil after its last record, then its read of the bucket's stream", last), func() (string, bool) {
		report := registry.RoleClaimRepair()
		return fmt.Sprintf("%d reads of the role bucket completed, %d of them before the Rewatch", report.Completed, completed), report.Completed > completed
	})
	testwait.Eventually(t, "both session routes to answer "+holder+" with its roles once the read of the new bucket completed", ask)
	t.Logf("the read of the new bucket was held at entries %v of its %d; at %d of those holds, with the read still under way, the session routes answered the copy the view had, or the bus-unavailable 503", heldAt, entries, refilling)
	switch {
	case hold.Replaced(t):
		t.Logf("nats.go replaced the old watcher's held consumer, so the old watcher may have read the new bucket before the Rewatch: the row does not judge how many holds landed during the read")
	case refilling == 0:
		t.Fatalf("none of the %d holds landed while the read of the new bucket was under way: the session routes were never asked during the read", len(heldAt))
	}
	if got := decodeSessionInfo(t, sessionEntryRoute(t, state, target)).Roles; !slices.Equal(got, []string{"architect"}) {
		t.Fatalf("after the refill GET /v1/registry/%s reports roles %v, want [architect]: the old bucket's revision fenced out the new bucket's claim", target, got)
	}
	if got := publishedSender(t, state, holder, target).Roles; !slices.Equal(got, want) {
		t.Fatalf("after the refill a send from %s stamps roles %v, want %v", holder, got, want)
	}
}

// heldRead is where the read of the new bucket stands, as the recreated bucket's row reads it while
// it waits for the read's next hold.
type heldRead struct {
	held, completed bool
}

func (r heldRead) String() string {
	return fmt.Sprintf("held at the stand-in: %v, read completed: %v", r.held, r.completed)
}

// applyHolds stands in, for the recreated bucket's row, for the hook a KV watcher calls before it
// applies each entry of a read's scan (kvwatch.WithBeforeApply). It counts the entries of the reads
// of the new bucket, the reads past epoch 0: the watcher read the old bucket at its first epoch,
// and its epoch moves only when a watch installs onto a recreated bucket (kvwatch.Read.Epoch). At
// each entry the row chose, it waits until the row lets it go. The watcher calls it on the read's
// consume goroutine, so a hold holds that read's apply and not the connection's reads.
type applyHolds struct {
	// holds are the entries it waits at, in the order the row takes them.
	holds []*applyHold
	// ended ends a wait the row never let go: the row's give-up, or its end (testwait.Context).
	ended <-chan struct{}
	// entries counts the entries of the reads of the new bucket it was called for.
	entries atomic.Int64
}

// applyHold is one entry an applyHolds waits at.
type applyHold struct {
	// entry is the entry it waits at, counted from 1 among the entries of the reads of the new
	// bucket.
	entry int
	// arrived is closed once the stand-in has come to entry and waits there, and released is
	// closed by the row to let it go on.
	arrived, released chan struct{}
	releaseOnce       sync.Once
}

// newApplyHolds returns the stand-in that waits at each of entries.
func newApplyHolds(t *testing.T, entries ...int) *applyHolds {
	h := &applyHolds{ended: testwait.Context(t).Done()}
	for _, entry := range entries {
		h.holds = append(h.holds, &applyHold{entry: entry, arrived: make(chan struct{}), released: make(chan struct{})})
	}
	return h
}

// before is the hook the watcher calls with the read of each entry it is about to apply.
func (h *applyHolds) before(read kvwatch.Read) {
	if read.Epoch == 0 {
		return
	}
	entry := int(h.entries.Add(1))
	for _, hold := range h.holds {
		if hold.entry != entry {
			continue
		}
		close(hold.arrived)
		select {
		case <-hold.released:
		case <-h.ended:
		}
	}
}

// releaseAll lets the stand-in go on from every entry it waits at or will come to.
func (h *applyHolds) releaseAll() {
	for _, hold := range h.holds {
		hold.release()
	}
}

// reached reports whether the stand-in has come to the hold's entry.
func (h *applyHold) reached() bool {
	select {
	case <-h.arrived:
		return true
	default:
		return false
	}
}

// release lets the stand-in go on from the hold's entry, or past it once it comes to it.
func (h *applyHold) release() {
	h.releaseOnce.Do(func() { close(h.released) })
}
