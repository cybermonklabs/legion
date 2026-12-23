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
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func publishedSender(t *testing.T, state *listenerDeps, source, target string) *contracts.EnvelopeSender {
	t.Helper()
	probe, err := state.client.Conn.SubscribeSync(contracts.LegacyAgentSubject(target))
	if err != nil {
		t.Fatalf("subscribe to %s: %v", target, err)
	}
	defer func() { _ = probe.Unsubscribe() }()
	if err := state.client.Conn.Flush(); err != nil {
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

func sessionRows(t *testing.T, registry *store.Registry, state *listenerDeps) map[string]listenerwire.SessionInfo {
	t.Helper()
	recorder := httptest.NewRecorder()
	sessionsHandler(registry, state.sessions, nil, nil).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/sessions", nil))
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

func storedClaim(t *testing.T, session string) []byte {
	t.Helper()
	value, err := json.Marshal(store.RoleClaim{HolderSessionID: session, ClaimedAt: time.Now().UnixMilli()})
	if err != nil {
		t.Fatalf("encode the claim naming %s: %v", session, err)
	}
	return value
}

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
	registry, sessions := setupSessionsTest(t,
		map[string][]string{stale: {contracts.RoleTopicPrefix + "reviewer"}, holder: nil, target: nil},
		[]string{stale, holder, bare, target})
	roles, err := client.JS().KeyValue(bus.RoleClaimBucket)
	if err != nil {
		t.Fatalf("open the role bucket: %v", err)
	}
	for role, session := range map[string]string{"reviewer": holder, "planner": bare} {
		if _, err := roles.Put(role, storedClaim(t, session)); err != nil {
			t.Fatalf("store %s's claim naming %s: %v", role, session, err)
		}
	}
	testwait.Eventually(t, "the claims to reach the registry's view", func() bool {
		a, errA := registry.RolesHeldBy(holder)
		b, errB := registry.RolesHeldBy(bare)
		return errA == nil && errB == nil && slices.Equal(a, []string{"reviewer"}) && slices.Equal(b, []string{"planner"})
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
		{"/v1/sessions", sessionsHandler(registry, sessions, nil, nil)},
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

func (k *lastWatchKV) last() jetstream.KeyWatcher {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.watcher
}

type feedsNothing struct{}

func (feedsNothing) BeginRead(kvwatch.Read)            {}
func (feedsNothing) Apply(kvwatch.Entry, kvwatch.Read) {}
func (feedsNothing) CompleteRead(kvwatch.Read)         {}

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
		{"/v1/sessions", sessionsHandler(registry, sessions, nil, nil)},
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
// The read under test, the Rewatch's watch on a connection of the row's own, waits on five things
// in turn: the server's answer to the watch's create, which nats.go waits 5 s for (the JetStream
// request wait, bus.KeyValue.WatchKeys); each release of the stand-in; the end of its scan,
// nats.go's nil after the last record; its read of the bucket's stream, which the watcher makes
// once the scan has ended (kvwatch's completeRead) and waits 10 s for (bus.RequestTimeout); then
// its read of the newest record of its keys from the stream's leader (kvwatch's settleFor,
// bus.KeyValue.LastRevisionFromLeader), bounded the same. Those limits run on the machine's
// clock, since no bus client owns the connection, and no hold falls in front of any of the three
// answers: the create has been answered before the watch installs the read, and the two reads of
// the stream are sent only once the scan has ended. The row's waits name these in turn.
// The scan's idle wait (kvwatch.ScanIdleTimeout, 10 s) is held as well: the registry's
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
		holder  = "ses_recreated_roles_holder"
		filler  = "ses_recreated_roles_filler"
		target  = "ses_recreated_roles_target"
		claims  = 3000
		entries = claims + 2
	)
	client := setupPublishTestClient(t)
	seeding, sessions := setupSessionsTest(t,
		map[string][]string{holder: nil, target: nil},
		[]string{holder, target})
	seeding.EndWatch(testwait.Context(t))
	rewatchConn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(rewatchConn.Close)
	applies := newApplyHolds(t, 1, entries-1)
	reads, idleWaits := &kvwatchtest.Waits{}, &watcherWaits{}
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1),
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
		for _, consumer := range streamConsumerInfos(t, adminJS, roleStream) {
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
	burst, err := client.Conn.JetStream(testnats.MaxWait(t))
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
	ask := func() bool {
		entry := sessionEntryRoute(t, state, holder)
		entryAnswered := requireRolesOrUnanswered(t, "GET /v1/registry/"+holder, entry, want, kept, entryRoles)
		list := httptest.NewRecorder()
		sessionsHandler(registry, sessions, nil, nil).ServeHTTP(list, httptest.NewRequest(http.MethodGet, "/v1/sessions", nil))
		listAnswered := requireRolesOrUnanswered(t, "GET /v1/sessions", list, want, kept, listedRoles)
		return entryAnswered && listAnswered
	}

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
	testwait.Until(t, fmt.Sprintf("the read of the new bucket, let go at entry %d, to complete: the end of its scan, nats.go's nil after its last record, its read of the bucket's stream, then its read of the newest record of its keys from the stream's leader", last), func() (string, bool) {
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

type heldRead struct {
	held, completed bool
}

func (r heldRead) String() string {
	return fmt.Sprintf("held at the stand-in: %v, read completed: %v", r.held, r.completed)
}

type applyHolds struct {
	holds   []*applyHold
	ended   <-chan struct{}
	entries atomic.Int64
}

type applyHold struct {
	entry             int
	arrived, released chan struct{}
	releaseOnce       sync.Once
}

func newApplyHolds(t *testing.T, entries ...int) *applyHolds {
	h := &applyHolds{ended: testwait.Context(t).Done()}
	for _, entry := range entries {
		h.holds = append(h.holds, &applyHold{entry: entry, arrived: make(chan struct{}), released: make(chan struct{})})
	}
	return h
}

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

func (h *applyHolds) releaseAll() {
	for _, hold := range h.holds {
		hold.release()
	}
}

func (h *applyHold) reached() bool {
	select {
	case <-h.arrived:
		return true
	default:
		return false
	}
}

func (h *applyHold) release() {
	h.releaseOnce.Do(func() { close(h.released) })
}
