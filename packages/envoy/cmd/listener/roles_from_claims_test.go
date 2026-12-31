package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/store"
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
	sessionsHandler(clock.Real(), registry, state.sessions, nil, nil).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/sessions", nil))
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

// roleViewUnanswered reports whether recorder holds the 503 of a role claim view that cannot
// answer: the bus-unavailable words naming the view's refusal, which deployed clients read, and the
// code role_view_not_ready, since the bus was not asked.
func roleViewUnanswered(recorder *httptest.ResponseRecorder) bool {
	body := recorder.Body.String()
	var answer listenerwire.APIError
	return recorder.Code == http.StatusServiceUnavailable &&
		recorder.Header().Get("Retry-After") == "1" &&
		strings.Contains(body, busUnansweredPrefix) &&
		strings.Contains(body, store.ErrRoleViewNotReady.Error()) &&
		json.Unmarshal(recorder.Body.Bytes(), &answer) == nil && answer.Code == listenerwire.CodeRoleViewNotReady
}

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
	state := holdRouteBounds(&listenerDeps{client: client, registry: registry, sessions: sessions, privateProjects: listedCopy()})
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
	state := holdRouteBounds(&listenerDeps{client: client, registry: registry, sessions: sessions, privateProjects: listedCopy()})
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
		{"/v1/sessions", sessionsHandler(clock.Real(), registry, sessions, nil, nil)},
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
	return replaceUnfedWatcher(t, registry, "roleWatcher", "role claims", handle)
}

func replaceUnfedWatcher(t *testing.T, registry *store.Registry, slot, name string, handle func(bus.KeyValue) bus.KeyValue) *kvwatch.Watcher {
	t.Helper()
	field := reflect.ValueOf(registry).Elem().FieldByName(slot)
	watcher := reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem()
	current := watcher.Interface().(*kvwatch.Watcher)
	current.Stop()
	replacement := kvwatch.New(name, handle(current.KV()), feedsNothing{})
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
		{"/v1/sessions", sessionsHandler(clock.Real(), registry, sessions, nil, nil)},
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
