package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/webhook"
	"github.com/sjawhar/envoy/listenerwire"
)

// fullBucket is a bucket whose every write nats-server refuses as it refuses a write to a bucket
// at its byte limit (error 10077, "maximum bytes exceeded", which bus.KeyValue names
// bus.ErrStoreFull for the bucket), a put, a create, an update, a delete and a purge alike, and
// whose reads are the bucket's own. A refusal made here reaches every write a route or a pass
// makes, whatever the size of the record it would replace: the real server takes a write that
// replaces a larger record of the same key even when the bucket is full, so a fill cannot refuse
// a delete or a write that shrinks its record. bucket names the bucket where KeyValue is nil, a
// stand-in no read reaches. A write under its caller's context (bus.KeyValue.CreateWithin,
// UpdateWithin, PutWithin, DeleteWithin) goes through the handle's jetstream handle instead of
// this legacy one, so a handle built over fullBucket takes its twin (watching) as that handle.
type fullBucket struct {
	natsgo.KeyValue
	bucket   string
	onCreate func(string)
}

// fullStoreAnswer is nats-server's answer to a write a full bucket refused.
func fullStoreAnswer() error {
	return &natsgo.APIError{Code: http.StatusServiceUnavailable, ErrorCode: 10077, Description: "maximum bytes exceeded"}
}

// fullStoreJetStreamAnswer is fullStoreAnswer as the bucket's jetstream handle reports it: a
// *jetstream.APIError of the same status, code and description.
func fullStoreJetStreamAnswer() error {
	answer := fullStoreAnswer().(*natsgo.APIError)
	return &jetstream.APIError{Code: answer.Code, ErrorCode: jetstream.ErrorCode(answer.ErrorCode), Description: answer.Description}
}

func (b fullBucket) Bucket() string {
	if b.KeyValue == nil {
		return b.bucket
	}
	return b.KeyValue.Bucket()
}

func (fullBucket) Put(string, []byte) (uint64, error) { return 0, fullStoreAnswer() }

func (fullBucket) PutString(string, string) (uint64, error) { return 0, fullStoreAnswer() }

func (b fullBucket) Create(key string, _ []byte) (uint64, error) {
	if b.onCreate != nil {
		b.onCreate(key)
	}
	return 0, fullStoreAnswer()
}

func (fullBucket) Update(string, []byte, uint64) (uint64, error) { return 0, fullStoreAnswer() }

func (fullBucket) Delete(string, ...natsgo.DeleteOpt) error { return fullStoreAnswer() }

func (fullBucket) Purge(string, ...natsgo.DeleteOpt) error { return fullStoreAnswer() }

// watching is fullBucket's jetstream twin over inner (watchHandleFor): fullBucketJS, running the
// same onCreate.
func (b fullBucket) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return fullBucketJS{KeyValue: inner, onCreate: b.onCreate}
}

// fullBucketJS is fullBucket's jetstream twin: every write a caller bounds by its context
// answers the full bucket's refusal as the jetstream handle reports it (fullStoreJetStreamAnswer),
// a put, a create, an update, a delete and a purge alike, and onCreate runs before each create as
// fullBucket's does. Its reads and its watches are inner's; inner is nil beside a fullBucket that
// names its bucket alone, a stand-in no read or watch reaches.
type fullBucketJS struct {
	jetstream.KeyValue
	onCreate func(string)
}

func (fullBucketJS) Put(context.Context, string, []byte) (uint64, error) {
	return 0, fullStoreJetStreamAnswer()
}

func (fullBucketJS) PutString(context.Context, string, string) (uint64, error) {
	return 0, fullStoreJetStreamAnswer()
}

func (b fullBucketJS) Create(_ context.Context, key string, _ []byte, _ ...jetstream.KVCreateOpt) (uint64, error) {
	if b.onCreate != nil {
		b.onCreate(key)
	}
	return 0, fullStoreJetStreamAnswer()
}

func (fullBucketJS) Update(context.Context, string, []byte, uint64) (uint64, error) {
	return 0, fullStoreJetStreamAnswer()
}

func (fullBucketJS) Delete(context.Context, string, ...jetstream.KVDeleteOpt) error {
	return fullStoreJetStreamAnswer()
}

func (fullBucketJS) Purge(context.Context, string, ...jetstream.KVDeleteOpt) error {
	return fullStoreJetStreamAnswer()
}

// fullBucketError is the error bucket's handle (bus.KeyValue) answers a write a full bucket
// refused: bus.ErrStoreFull naming KV_<bucket>, over nats-server's refusal.
func fullBucketError(t *testing.T, bucket string) error {
	t.Helper()
	_, err := bus.NewKeyValue(fullBucket{bucket: bucket}, nil, nil).Put("full-store", []byte("{}"))
	if store, full := bus.FullStoreName(err); !full || store != "KV_"+bucket {
		t.Fatalf("a write the full bucket %s refused = %v, want bus.ErrStoreFull naming KV_%s", bucket, err, bucket)
	}
	return err
}

// watcherOf is the *kvwatch.Watcher holder keeps in its field watcher: the session registry's,
// the interest registry's, the known-session store's.
func watcherOf(holder any) *kvwatch.Watcher {
	field := reflect.ValueOf(holder).Elem().FieldByName("watcher")
	return reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Interface().(*kvwatch.Watcher)
}

// refuseWatcherWrites makes every write through watcher's bucket handle answer as a full bucket
// answers it, through its legacy handle (fullBucket) and its jetstream one (fullBucketJS,
// watchHandleFor) alike, keeping the handle's reads, its watch, its streams and the watcher's
// epoch, so the store over it still reads and judges as it did; restore puts the handle back. The
// handle is written under the watcher's own mutex, which every reader of it takes (Handle, KV).
func refuseWatcherWrites(t *testing.T, watcher *kvwatch.Watcher, onCreate ...func(string)) (restore func()) {
	t.Helper()
	value := reflect.ValueOf(watcher).Elem()
	muField := value.FieldByName("mu")
	if muField.Type() != reflect.TypeOf(sync.RWMutex{}) {
		t.Fatalf("kvwatch.Watcher.mu is %s, want sync.RWMutex: refuseWatcherWrites locks it as one", muField.Type())
	}
	mu := (*sync.RWMutex)(unsafe.Pointer(muField.UnsafeAddr()))
	kvField := value.FieldByName("kv")
	handle := reflect.NewAt(kvField.Type(), unsafe.Pointer(kvField.UnsafeAddr())).Elem()
	mu.Lock()
	old := handle.Interface().(bus.KeyValue)
	refusing := fullBucket{KeyValue: old.Legacy()}
	if len(onCreate) != 0 {
		refusing.onCreate = onCreate[0]
	}
	handle.Set(reflect.ValueOf(bus.NewKeyValue(refusing, watchHandleFor(refusing, old.WatchHandle()), old.Streams())))
	mu.Unlock()
	return func() {
		mu.Lock()
		defer mu.Unlock()
		handle.Set(reflect.ValueOf(old))
	}
}

// refuseLegionWrites makes every write of the Legion agent registry's store answer as a full
// bucket answers it, through its legacy handle (fullBucket) and its jetstream one (fullBucketJS,
// watchHandleFor) alike, keeping its reads: the store's handle is written under the mutex every
// call of the store reads it under (legionagents.Store's kvMu).
func refuseLegionWrites(t *testing.T, agents *legionagents.Store) {
	t.Helper()
	value := reflect.ValueOf(agents).Elem()
	muField := value.FieldByName("kvMu")
	if muField.Type() != reflect.TypeOf(sync.RWMutex{}) {
		t.Fatalf("legionagents.Store.kvMu is %s, want sync.RWMutex", muField.Type())
	}
	mu := (*sync.RWMutex)(unsafe.Pointer(muField.UnsafeAddr()))
	kvField := value.FieldByName("kv")
	handle := reflect.NewAt(kvField.Type(), unsafe.Pointer(kvField.UnsafeAddr())).Elem()
	mu.Lock()
	defer mu.Unlock()
	old := handle.Interface().(bus.KeyValue)
	refusing := fullBucket{KeyValue: old.Legacy()}
	handle.Set(reflect.ValueOf(bus.NewKeyValue(refusing, watchHandleFor(refusing, old.WatchHandle()), old.Streams())))
}

// storeFullSeries is store's series of envoy_listener_store_full_refusals_total as /metrics
// renders it.
func storeFullSeries(store string) string {
	return fmt.Sprintf(`%s{store=%q}`, storeFullRefusalsMetric, store)
}

// storeFullCount is the count met holds of refusals of store, 0 where no refusal of it has been
// counted.
func storeFullCount(t *testing.T, met *metrics.Registry, store string) int64 {
	t.Helper()
	return max(counterValue(t, string(met.Text(storeFullRefusalsMetric)), storeFullSeries(store)), 0)
}

// storeFullCounts is storeFullCount of each of stores.
func storeFullCounts(t *testing.T, met *metrics.Registry, stores []string) map[string]int64 {
	t.Helper()
	counts := make(map[string]int64, len(stores))
	for _, store := range stores {
		counts[store] = storeFullCount(t, met, store)
	}
	return counts
}

// answeredStore is the store a route's full-store answer names: its error, the JSON error of a
// /v1 route or the text of a webhook's, opens with streamFullPrefix and names the store
// (storeFullText). It fails t on any other answer: a status other than 503, no Retry-After: 1, or
// an error that does not open with the prefix.
func answeredStore(t *testing.T, route string, recorder *httptest.ResponseRecorder) string {
	t.Helper()
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("%s over a full store: status %d, body %s; want 503", route, recorder.Code, recorder.Body.String())
	}
	if got := recorder.Header().Get("Retry-After"); got != "1" {
		t.Fatalf("%s over a full store: Retry-After %q, want 1: the same write is taken once the store has room", route, got)
	}
	text := strings.TrimSpace(recorder.Body.String())
	var answer listenerwire.APIError
	if json.Unmarshal(recorder.Body.Bytes(), &answer) == nil && answer.Error != "" {
		text = answer.Error
	}
	named, ok := strings.CutPrefix(text, streamFullPrefix+" (store ")
	if !ok {
		t.Fatalf("%s over a full store answered %q, want it to open with %q and name the store", route, text, streamFullPrefix)
	}
	store, _, ok := strings.Cut(named, ")")
	if !ok || store == "" {
		t.Fatalf("%s over a full store answered %q, which names no store", route, text)
	}
	return store
}

// requireAnsweredFull fails t unless recorder is the full-store answer naming one of stores
// (answeredStore), and the refusal is counted once, under that store, and nothing else is counted:
// every store of all keeps the count it had before the request, but the one the answer names,
// which rose by one.
func requireAnsweredFull(t *testing.T, met *metrics.Registry, route string, recorder *httptest.ResponseRecorder, before map[string]int64, all, stores []string) {
	t.Helper()
	store := answeredStore(t, route, recorder)
	if !slices.Contains(stores, store) {
		t.Fatalf("%s over a full store names the store %s, want one of %v", route, store, stores)
	}
	for _, each := range all {
		want := before[each]
		if each == store {
			want++
		}
		if got := storeFullCount(t, met, each); got != want {
			t.Fatalf("%s over a full store left %s at %d, want %d: one count, under the store the answer names", route, storeFullSeries(each), got, want)
		}
	}
}

// A stream the provisioning step made (testnats.Provisioned, topology.Apply) with a byte limit
// small enough to fill refuses a publish once it is full, and the listener answers that refusal
// as full on both of its message routes. The stream is filled through the routes themselves, a
// send and a topic publish in turn, until each has been refused once; then one more message
// through each is refused too. Every refusal is the 503 with Retry-After: 1 whose error opens with
// streamFullPrefix, names the store (ENVOY_NOTIFICATIONS) and carries bus.ErrStreamFull's own
// words, recorded stream_full, and counted once in envoy_listener_store_full_refusals_total under
// that store; the delivery counter beside it counts nothing. The stream keeps every message it
// took before it filled: its count, last sequence and bytes, and each message, read back after
// the refusals.
func TestAStreamTheProvisioningStepMadeRefusesWhenFullAndTheListenerAnswersFull(t *testing.T) {
	t.Parallel()
	const limit = 16 << 10
	uri := testnats.URL(t)
	testnats.Provisioned(t, uri, testnats.WithMaxBytesCap(8<<20), testnats.WithRowMaxBytes(bus.Stream, limit))
	client, err := bus.Connect([]string{uri}, heldClient(t)...)
	if err != nil {
		t.Fatalf("connect the listener's bus to the provisioned server: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	if info, err := client.JS().StreamInfo(bus.Stream); err != nil || info.Config.MaxBytes != limit {
		t.Fatalf("the provisioned stream %s = %+v, %v; want the row's byte limit %d", bus.Stream, info, err, limit)
	}
	const target = "ses_full_stream_target"
	deps := budgetRouteDeps(t, client, clocktest.New(time.Unix(0, 0)), target)
	met := metrics.New()
	refusals := newStoreFullRefusals(met)
	deps.delivery = &listenerDeliveryHandlerConfig{
		messagesDelivered: met.NewCounter("envoy_messages_delivered_total", "Total message delivery attempts"),
		logger:            logging.NewWithWriter("test", io.Discard),
	}
	delivered := func() string { return string(met.Text("envoy_messages_delivered_total")) }
	deliveredBefore := delivered()

	sequence := 0
	request := func(route string) *http.Request {
		sequence++
		message := fmt.Sprintf("message %d %s", sequence, strings.Repeat("x", 1<<10))
		if route == sendRoute {
			return postJSON(sendRoute, sendBody(map[string]any{"target_session": target, "source": "agent", "source_session": "ses_full_stream_sender", "message": message}))
		}
		return postJSON(publishRoute, sendBody(map[string]any{"topic": "notifications.team.full-stream", "source": "agent", "message": message}))
	}
	serve := func(route string) (*httptest.ResponseRecorder, map[string]any) {
		return serveRecorded(t, func(logger *logging.Logger) http.HandlerFunc {
			handler := sendHandler(deps, logger)
			if route == publishRoute {
				handler = publishHandler(deps, logger)
			}
			return withStoreFullRefusals(refusals, handler).ServeHTTP
		}, request(route))
	}
	refused := func(route string, recorder *httptest.ResponseRecorder, record map[string]any, count int64) {
		t.Helper()
		if store := answeredStore(t, route, recorder); store != bus.Stream {
			t.Fatalf("%s into the full stream names the store %s, want %s", route, store, bus.Stream)
		}
		if !strings.Contains(recorder.Body.String(), bus.ErrStreamFull.Error()) {
			t.Fatalf("%s into the full stream answered %s, want it to carry %q", route, recorder.Body.String(), bus.ErrStreamFull)
		}
		if record["outcome"] != string(outcomeStreamFull) {
			t.Fatalf("%s into the full stream is recorded %v, want %s: %v", route, record["outcome"], outcomeStreamFull, record)
		}
		if got := storeFullCount(t, met, bus.Stream); got != count {
			t.Fatalf("after %s into the full stream %s = %d, want %d: one count for each refusal", route, storeFullSeries(bus.Stream), got, count)
		}
	}

	var counted int64
	accepted := 0
	acceptedByRoute := map[string]int{}
	acceptedEvents := map[string]bool{}
	full := map[string]bool{}
	for turn := 0; turn < 64 && len(full) < 2; turn++ {
		route := []string{sendRoute, publishRoute}[turn%2]
		if full[route] {
			continue
		}
		recorder, record := serve(route)
		switch recorder.Code {
		case http.StatusOK:
			accepted++
			acceptedByRoute[route]++
			eventID, _ := record["event_id"].(string)
			if eventID == "" || acceptedEvents[eventID] {
				t.Fatalf("%s accepted no new event ID: %v", route, record)
			}
			acceptedEvents[eventID] = true
		case http.StatusServiceUnavailable:
			counted++
			refused(route, recorder, record, counted)
			full[route] = true
		default:
			t.Fatalf("%s while the stream filled: status %d, body %s", route, recorder.Code, recorder.Body.String())
		}
	}
	if len(full) < 2 || accepted == 0 {
		t.Fatalf("the routes took %d messages and were refused on %v, want the stream to fill part way and refuse both routes", accepted, full)
	}
	for _, route := range []string{sendRoute, publishRoute} {
		if acceptedByRoute[route] == 0 {
			t.Fatalf("%s stored no message during the fill, so both routes did not fill the stream", route)
		}
	}
	before, err := client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the full stream: %v", err)
	}
	if before.State.Msgs != uint64(accepted) {
		t.Fatalf("the full stream holds %d messages, want the %d the routes took", before.State.Msgs, accepted)
	}
	stored := make(map[uint64][]byte, accepted)
	for seq := before.State.FirstSeq; seq <= before.State.LastSeq; seq++ {
		message, err := client.JS().GetMsg(bus.Stream, seq)
		if err != nil {
			t.Fatalf("read stored message %d: %v", seq, err)
		}
		stored[seq] = message.Data
		var envelope contracts.Envelope
		if err := json.Unmarshal(message.Data, &envelope); err != nil || !acceptedEvents[envelope.EventID] {
			t.Fatalf("stored message %d is not an event a route accepted: %s (%v)", seq, message.Data, err)
		}
		delete(acceptedEvents, envelope.EventID)
	}
	if len(acceptedEvents) != 0 {
		t.Fatalf("the stream lost accepted events while it filled: %v", acceptedEvents)
	}

	for _, route := range []string{sendRoute, publishRoute} {
		recorder, record := serve(route)
		counted++
		refused(route, recorder, record, counted)
	}
	if got := delivered(); got != deliveredBefore {
		t.Fatalf("the refusals moved the delivery counter: %q, want %q", got, deliveredBefore)
	}
	after, err := client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream after the refusals: %v", err)
	}
	if after.State.Msgs != before.State.Msgs || after.State.FirstSeq != before.State.FirstSeq || after.State.LastSeq != before.State.LastSeq || after.State.Bytes != before.State.Bytes {
		t.Fatalf("the stream after the refusals = %+v, want the state before them, %+v", after.State, before.State)
	}
	for seq, data := range stored {
		message, err := client.JS().GetMsg(bus.Stream, seq)
		if err != nil {
			t.Fatalf("read stored message %d after the refusals: %v", seq, err)
		}
		if !slices.Equal(message.Data, data) {
			t.Fatalf("stored message %d changed under the refusals", seq)
		}
	}
}

// recordedRoutes is a route table (routeTable) that records each pattern registered on it and
// serves nothing: the router table the inventory below is read from.
type recordedRoutes struct{ patterns []string }

func (r *recordedRoutes) Handle(pattern string, _ http.Handler) {
	r.patterns = append(r.patterns, pattern)
}

func (r *recordedRoutes) HandleFunc(pattern string, _ func(http.ResponseWriter, *http.Request)) {
	r.patterns = append(r.patterns, pattern)
}

// fullCIRecorder is a CI store whose every record a full envoy_ci_state refused, with the error
// a write of that bucket's handle answers (fullBucketError).
type fullCIRecorder struct {
	noCI
	err error
}

func (r fullCIRecorder) Record(context.Context, contracts.CIObservation) error { return r.err }

func (r fullCIRecorder) RecordSuite(context.Context, contracts.CIObservation) error { return r.err }

// storeFullRow is one row of the inventory: the route pattern it serves, what it writes, the
// stores whose refusal it may meet first, and its request served.
type storeFullRow struct {
	pattern, name string
	stores        []string
	serve         func(t *testing.T) *httptest.ResponseRecorder
}

// Every listener route that writes a store answers a write that store refused because it is full
// (bus.ErrStoreFull) with the full-store 503 (writeBusUnavailable, writeLegionAgentError,
// refuseBrokerToken, the webhooks' webhookStoreFullAnswer): Retry-After: 1, an error that opens
// with streamFullPrefix and names the store, and one count in
// envoy_listener_store_full_refusals_total under that store. The inventory is read from the router
// table first, the patterns registerV1Routes registers and the webhook routes, and fails on any
// pattern it neither has a row for nor names as one that writes no store. Each row serves the
// route's own handler over the store it writes: a registration, an unsubscribe, a role claim, an
// interest DELETE and a session DELETE over session, interest and role buckets whose every write
// the server refuses as full (fullBucket); a conditional role claim over a full role bucket, with
// session and interest stores writable so only the role bucket can refuse it; a send, a topic
// publish and both webhooks over a stream filled to its byte limit; the Legion agent registry's
// three writes over its full bucket; a GitHub CI record a full envoy_ci_state refused; and a
// request whose DPoP proof a full envoy_dpop_proofs cannot record.
func TestEveryRouteThatWritesAStoreAnswersAFullStoreAsFull(t *testing.T) {
	t.Parallel()
	met := metrics.New()
	refusals := newStoreFullRefusals(met)
	var (
		sessions  = "KV_" + bus.SessionBucket
		interests = "KV_" + bus.InterestBucket
		roles     = "KV_" + bus.RoleClaimBucket
		legion    = "KV_" + bus.LegionAgentBucket
		ciState   = "KV_" + bus.CIStateBucket
		proofs    = "KV_" + bus.DPoPProofBucket
		known     = "KV_" + bus.KnownSessionBucket
	)
	all := []string{sessions, interests, roles, known, bus.Stream, legion, ciState, proofs}
	registration := []string{sessions, interests, roles}

	// The registration routes: a registered session that follows a topic and holds a role, then
	// the session, interest and role buckets refusing every write.
	rig := newSessionConsumerRig(t)
	const holder, role, topic = "ses_full_store_holder", "full-store-reviewer", "notifications.team.full-store"
	const instance = "full-store-instance"
	rig.subscribe(t, sendBody(map[string]any{
		"session_id": holder, "client_instance_id": instance, "self_subscribed": true,
		"topics": []string{topic}, "delivery": map[string]any{"consumer": true, "epoch": "epoch-1"},
	}))
	grantRoleClaim(t, rig.mux, holder, role, instance, false)
	refuseWatcherWrites(t, watcherOf(rig.harness.sessions))
	refuseWatcherWrites(t, watcherOf(rig.harness.registry))
	setRegistryRoleKV(t, rig.harness.registry, fullBucket{KeyValue: registryRoleKV(t, rig.harness.registry)})
	registrationRoutes := withStoreFullRefusals(refusals, rig.mux)
	serveRegistration := func(request *http.Request) func(t *testing.T) *httptest.ResponseRecorder {
		return func(t *testing.T) *httptest.ResponseRecorder {
			recorder := httptest.NewRecorder()
			registrationRoutes.ServeHTTP(recorder, request.WithContext(testwait.Context(t)))
			return recorder
		}
	}

	// The conditional claim must reach the role write, not stop at a refused session refresh.
	conditional := newConditionalClaimRig(t, holder)
	setRegistryRoleKV(t, conditional.registry, fullBucket{KeyValue: registryRoleKV(t, conditional.registry)})
	conditional.set = withStoreFullRefusals(refusals, conditional.set)

	// A registration must also report a full known-session bucket after its session and
	// interest writes succeed. Keep this listener's other handles writable.
	knownRig := newSessionConsumerRig(t)
	knownRig.deps.known = openKnownSessionsOn(t, knownRig.harness.client.Conn, time.Now)
	refuseWatcherWrites(t, watcherOf(knownRig.deps.known))
	knownRoutes := withStoreFullRefusals(refusals, knownRig.mux)

	// The message routes and the webhooks: a stream filled to its byte limit. The provisioning
	// sets that limit on the account the rigs above provisioned, and no later client of the row
	// provisions again (connectPublishTestClient), so none raises it back over the fill.
	testnats.Provisioned(t, testnats.URL(t), preCutStore(testnats.WithRowMaxBytes(bus.Stream, 16<<10))...)
	streamClient := connectPublishTestClient(t, testnats.URL(t))
	const target = "ses_full_store_target"
	messageDeps := budgetRouteDeps(t, streamClient, clocktest.New(time.Unix(0, 0)), target)
	bustest.FillStream(t, streamClient)
	messageRoutes := http.NewServeMux()
	messageRoutes.HandleFunc(sendRoute, sendHandler(messageDeps, logging.NewWithWriter("test", io.Discard)))
	messageRoutes.HandleFunc(publishRoute, publishHandler(messageDeps, logging.NewWithWriter("test", io.Discard)))
	slackClock := clocktest.New(time.Unix(1_700_000_000, 0))
	hooks := webhookRoutes(&webhook.WebhookConfig{
		GitHub:     &webhook.GitHubWebhook{Secret: webhookSecret, MentionTrigger: "@legion"},
		Slack:      &webhook.SlackWebhook{Secret: webhookSecret},
		BodyBudget: webhook.DefaultBodyBudget,
	}, nil, webhookStoreFullAnswer(refusals), webhook.WithSlackClock(slackClock))
	for _, hook := range hooks {
		messageRoutes.Handle(hook.path, hook.handler(streamClient, nil))
	}
	streamRoutes := withStoreFullRefusals(refusals, messageRoutes)
	serveStream := func(request func() *http.Request) func(t *testing.T) *httptest.ResponseRecorder {
		return func(t *testing.T) *httptest.ResponseRecorder {
			recorder := httptest.NewRecorder()
			streamRoutes.ServeHTTP(recorder, request().WithContext(testwait.Context(t)))
			return recorder
		}
	}
	comment := `{"action":"created","repository":{"name":"widgets","owner":{"login":"acme"},"full_name":"acme/widgets"},` +
		`"issue":{"number":7,"title":"t","html_url":"https://github.com/acme/widgets/issues/7"},` +
		`"comment":{"id":4207,"body":"no mention here","html_url":"https://github.com/acme/widgets/issues/7#issuecomment-4207","user":{"login":"someone","type":"User"}},` +
		`"sender":{"login":"someone","type":"User"}}`
	checkSuite := `{"action":"completed","check_suite":{"id":900,"status":"completed","conclusion":"success",` +
		`"updated_at":"2026-10-26T03:01:00Z","head_sha":"abcdef1234567890abcdef1234567890abcdef12","app":{"id":15368},` +
		`"pull_requests":[{"number":41}]},"repository":{"name":"example-repo","owner":{"login":"example-org"}}}`
	ciRoute := withStoreFullRefusals(refusals, webhook.GitHubHandler(webhookSecret, "@legion", "", streamClient,
		fullCIRecorder{err: fullBucketError(t, bus.CIStateBucket)}, webhook.NewBodyBudget(webhook.DefaultBodyBudget, nil), webhookStoreFullAnswer(refusals)))

	// The Legion agent registry over its full bucket.
	agents := newLegionListener(t, connectPublishTestClient(t, testnats.URL(t)))
	refuseLegionWrites(t, agents.deps.legionAgents.store())
	legionRoutes := withStoreFullRefusals(refusals, agents.mux)
	serveLegion := func(method, target, body string) func(t *testing.T) *httptest.ResponseRecorder {
		return func(t *testing.T) *httptest.ResponseRecorder {
			recorder := httptest.NewRecorder()
			legionRoutes.ServeHTTP(recorder, httptest.NewRequestWithContext(testwait.Context(t), method, target, strings.NewReader(body)))
			return recorder
		}
	}

	// Every authenticated request: a broker token whose DPoP proof a full spent-proof bucket
	// cannot record. The store sends its create under the request's context
	// (bus.KeyValue.CreateWithin), through the bucket's jetstream handle, the full bucket's twin.
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	const token = "access-token-whose-proof-a-full-store-refused"
	broker.Says(token, sessionAnswer("ses_full_proofs", "ada@example.com", caller.JKT()))
	spent := fullBucket{bucket: bus.DPoPProofBucket}
	tokens := listenerBrokerTokensOver(t, broker.Server.URL, spentProofs{kv: bus.NewKeyValue(spent, spent.watching(nil), nil)})
	served := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	authenticated := withStoreFullRefusals(refusals, apiAuth(listenerAPIAuth{brokers: tokens, logger: logging.NewWithWriter("test-machine", io.Discard)}, served))

	rows := []storeFullRow{
		{"/v1/interests/subscribe", "a registration", registration, serveRegistration(postJSON("/v1/interests/subscribe", consumerRegistration("ses_full_store_newcomer", "epoch-1", topic)))},
		{"/v1/interests/subscribe", "a registration's known-session write", []string{known}, func(t *testing.T) *httptest.ResponseRecorder {
			recorder := httptest.NewRecorder()
			knownRoutes.ServeHTTP(recorder, postJSON("/v1/interests/subscribe", consumerRegistration("ses_known_store_full", "epoch-1", topic)).WithContext(testwait.Context(t)))
			return recorder
		}},
		{"/v1/interests/unsubscribe", "an unsubscribe", registration, serveRegistration(postJSON("/v1/interests/unsubscribe", sendBody(map[string]any{"session_id": holder, "topics": []string{topic}})))},
		{"/v1/interests/unsubscribe", "a role release", []string{roles}, serveRegistration(postJSON("/v1/interests/unsubscribe", sendBody(map[string]any{
			"session_id": holder, "client_instance_id": instance, "topics": []string{contracts.RoleTopicPrefix + role},
		})))},
		{"/v1/roles/set", "a role claim", registration, func(t *testing.T) *httptest.ResponseRecorder {
			return postRoleClaim(registrationRoutes, holder, "full-store-architect", instance, false)
		}},
		{"/v1/roles/set-if-holder", "a conditional role claim", []string{roles}, func(t *testing.T) *httptest.ResponseRecorder {
			return conditional.claim(sendBody(map[string]any{
				"session_id": holder, "role": "full-store-conditional", "if_holder_session_id": holder, "client_instance_id": instance,
			}))
		}},
		{"/v1/interests/", "a DELETE of a session's interests, which releases its role", registration, serveRegistration(httptest.NewRequest(http.MethodDelete, "/v1/interests/"+holder, nil))},
		{"/v1/sessions/", "a DELETE of a session", registration, serveRegistration(httptest.NewRequest(http.MethodDelete, "/v1/sessions/"+holder, nil))},
		{sendRoute, "a send", []string{bus.Stream}, serveStream(func() *http.Request {
			return postJSON(sendRoute, sendBody(map[string]any{"target_session": target, "source": "agent", "source_session": "ses_full_store_sender", "message": "the stream is full"}))
		})},
		{publishRoute, "a topic publish", []string{bus.Stream}, serveStream(func() *http.Request {
			return postJSON(publishRoute, sendBody(map[string]any{"topic": "notifications.team.full-store", "source": "agent", "message": "the stream is full"}))
		})},
		{"/webhook/github", "a GitHub event's publish", []string{bus.Stream}, serveStream(func() *http.Request {
			return githubDelivery("issue_comment", "delivery-full-stream", comment)
		})},
		{"/webhook/github", "a GitHub CI record", []string{ciState}, func(t *testing.T) *httptest.ResponseRecorder {
			recorder := httptest.NewRecorder()
			ciRoute.ServeHTTP(recorder, githubDelivery("check_suite", "delivery-full-ci-state", checkSuite).WithContext(testwait.Context(t)))
			return recorder
		}},
		{"/webhook/slack", "a Slack event's publish", []string{bus.Stream}, serveStream(func() *http.Request {
			return slackDelivery(slackClock.Now(), slackEvent("Ev_full_stream", "hello world"))
		})},
		{"/v1/legion/agents/sessions/", "a Legion agent's entry", []string{legion}, serveLegion(http.MethodPut, "/v1/legion/agents/sessions/ses-full-tester",
			legionEntry("ses-full-tester", "INFRA-448", "tester", "2026-10-26T03:15:00Z"))},
		{"/v1/legion/agents", "a batch of Legion agents", []string{legion}, serveLegion(http.MethodPut, "/v1/legion/agents",
			`{"entries":[`+legionEntry("ses-full-reviewer", "INFRA-448", "reviewer", "2026-10-26T03:15:00Z")+`]}`)},
		{"/v1/legion/projects/", "a Legion project's answering record", []string{legion}, serveLegion(http.MethodPut, "/v1/legion/projects/infra",
			`{"answering":true,"updated_at":"2026-10-26T03:15:00Z"}`)},
		{"", "a request whose DPoP proof is spent", []string{proofs}, func(t *testing.T) *httptest.ResponseRecorder {
			recorder := httptest.NewRecorder()
			authenticated.ServeHTTP(recorder, brokerTokenRequest(t, caller, http.MethodPost, "/v1/messages/publish", token, `{}`))
			return recorder
		}},
	}

	// The router table: every pattern is a row's or one that writes no store.
	writesNoStore := map[string]string{
		"/v1/roles/":               "GET of a role's holder",
		"/v1/registry/":            "GET of a session's entry",
		sessionSuccessorsPattern:   "GET of the sessions that replaced a session",
		"/v1/legion/agents/roles/": "GET of a role token's agents",
		"/v1/sessions":             "GET of the session list",
		relaySocketPattern:         "an edge's relay socket, which relays frames and writes no store",
		"/v1":                      "the 404 of a path /v1 serves nothing at",
		"/v1/":                     "the 404 of a path /v1 serves nothing at",
	}
	table := &recordedRoutes{}
	registerV1Routes(table, rig.deps, "test-machine", logging.NewWithWriter("test", io.Discard))
	patterns := slices.Clone(table.patterns)
	for _, hook := range hooks {
		patterns = append(patterns, hook.path)
	}
	for _, pattern := range patterns {
		_, reads := writesNoStore[pattern]
		written := slices.ContainsFunc(rows, func(row storeFullRow) bool { return row.pattern == pattern })
		if reads == written {
			t.Errorf("the route %s is %s in the inventory: every route either has a row or writes no store", pattern, map[bool]string{true: "both a row and a route that writes no store", false: "neither a row nor a route that writes no store"}[reads])
		}
	}
	for _, row := range rows {
		if row.pattern != "" && !slices.Contains(patterns, row.pattern) {
			t.Errorf("the row %q names %s, which the router table does not register", row.name, row.pattern)
		}
	}
	for pattern := range writesNoStore {
		if !slices.Contains(patterns, pattern) {
			t.Errorf("%s is named as writing no store, and the router table does not register it", pattern)
		}
	}
	if t.Failed() {
		t.FailNow()
	}

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			before := storeFullCounts(t, met, all)
			requireAnsweredFull(t, met, row.name, row.serve(t), before, all, row.stores)
		})
	}
}

// A refusal of a full store is counted in envoy_listener_store_full_refusals_total alone, once,
// under the store it names, and nowhere else: not in the delivery counters, the request census or
// the webhook body budget's refusals, which sit on the same registry as main.go registers them,
// and every other refusal and failure a send or publish is answered - a bus that did not answer, a
// denied publish, a key or subject NATS refuses, a message too large, a write another writer beat,
// a topic the deployed stream does not capture - counts nothing there. The full ones are recorded
// stream_full, and no other is.
func TestAFullStoreRefusalIsCountedApartFromDeliveriesAndOtherRefusals(t *testing.T) {
	t.Parallel()
	met := metrics.New()
	refusals := newStoreFullRefusals(met)
	others := []string{"envoy_messages_delivered_total", "envoy_messages_naked_total", "envoy_listener_requests_total", webhookBodyRefusedMetric}
	for _, name := range others {
		met.NewCounter(name, "a counter main.go registers beside the full-store refusals")
	}
	streamFull := fmt.Errorf("%w: %w", bus.ErrStreamFull,
		&natsgo.APIError{Code: http.StatusServiceUnavailable, ErrorCode: 10077, Description: "maximum bytes exceeded"})
	sessionsFull := fullBucketError(t, bus.SessionBucket)
	for _, row := range []struct {
		name  string
		err   error
		store string
	}{
		{"a full stream", streamFull, bus.Stream},
		{"a full bucket", sessionsFull, "KV_" + bus.SessionBucket},
		{"a bus that did not answer", errors.New("nats: timeout"), ""},
		{"a denied publish", fmt.Errorf("%w: nats: permissions violation for publish", bus.ErrPublishDenied), ""},
		{"a subject NATS refuses", fmt.Errorf("%w: %q", bus.ErrInvalidSubject, "notifications.bad subject"), ""},
		{"a message too large", fmt.Errorf("%w: an envelope past the max payload", bus.ErrTooLarge), ""},
		{"a write another writer beat", fmt.Errorf("refresh role claimant registration: %w: session ses_raced", session.ErrWriteConflict), ""},
		{"a topic the deployed stream does not capture", fmt.Errorf("%w: notifications.team.x", bus.ErrSubjectNotDeployed), ""},
	} {
		before := storeFullCounts(t, met, []string{bus.Stream, "KV_" + bus.SessionBucket})
		recorder, record := serveRecorded(t, func(logger *logging.Logger) http.HandlerFunc {
			return func(w http.ResponseWriter, _ *http.Request) {
				rec := &requestRecord{logger: logger, line: "listener send", laneKey: "target_session", lane: "ses_counted", storeFull: refusals}
				rec.refuseBusUnavailable(w, row.err)
			}
		}, postJSON(sendRoute, "{}"))
		for store, count := range before {
			want := count
			if store == row.store {
				want++
			}
			if got := storeFullCount(t, met, store); got != want {
				t.Fatalf("%s: %s = %d, want %d", row.name, storeFullSeries(store), got, want)
			}
		}
		if full := row.store != ""; full != (record["outcome"] == string(outcomeStreamFull)) {
			t.Fatalf("%s is recorded %v (answered %d %s), want stream_full exactly for a full store", row.name, record["outcome"], recorder.Code, recorder.Body.String())
		}
		if row.store != "" {
			if store := answeredStore(t, row.name, recorder); store != row.store {
				t.Fatalf("%s answered the store %s, want %s", row.name, store, row.store)
			}
		}
	}
	for _, name := range others {
		for _, line := range strings.Split(string(met.Text(name)), "\n") {
			if strings.HasPrefix(line, name+"{") || strings.HasPrefix(line, name+" ") {
				t.Fatalf("a refusal was counted in %s: %q", name, line)
			}
		}
	}
	text := string(met.Text(storeFullRefusalsMetric))
	var samples []string
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, storeFullRefusalsMetric+"{") {
			samples = append(samples, line)
		}
	}
	want := []string{storeFullSeries(bus.Stream) + " 1", storeFullSeries("KV_"+bus.SessionBucket) + " 1"}
	slices.Sort(samples)
	slices.Sort(want)
	if !slices.Equal(samples, want) {
		t.Fatalf("envoy_listener_store_full_refusals_total holds %v, want %v: one count for each full store's refusal and none for any other", samples, want)
	}
}

// textLines counts the lines of logs, as slog's text handler writes them, that carry msg and each
// of attrs.
func textLines(logs, msg string, attrs ...string) int {
	n := 0
	for _, line := range strings.Split(logs, "\n") {
		if !strings.Contains(line, fmt.Sprintf("msg=%q", msg)) {
			continue
		}
		matched := true
		for _, attr := range attrs {
			matched = matched && strings.Contains(line, attr)
		}
		if matched {
			n++
		}
	}
	return n
}

// jsonLines counts the records of logs, the listener's JSON lines, whose msg is msg and which
// carry each of fields.
func jsonLines(logs, msg string, fields map[string]any) int {
	n := 0
	for _, line := range strings.Split(logs, "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil || record["msg"] != msg {
			continue
		}
		matched := true
		for key, value := range fields {
			matched = matched && record[key] == value
		}
		if matched {
			n++
		}
	}
	return n
}

// Each write of the listener's own that no sender waits on - the session reaper's delete of a
// gone session's record, the role claim reaper's release of a claim whose holder is gone, and the
// known-session store's write of a session's record after an interest change - logs a write its
// full bucket refused once, naming the store, counts it once in
// envoy_listener_store_full_refusals_total under that store, and leaves the record as it was; the
// next pass, or the next write of the record, makes the write again. Each row's buckets refuse
// every write as a full bucket does (fullBucket) for two passes, each logged and counted, and then
// take it again: the pass after that does the write and counts nothing.
func TestAnInternalWriteAFullBucketRefusesIsLoggedWithItsStoreAndCounted(t *testing.T) {
	t.Parallel()

	t.Run("the session reaper's delete", func(t *testing.T) {
		t.Parallel()
		client := setupPublishTestClient(t)
		logs := &cmdtest.LockedBuffer{}
		ctx := testwait.Context(t)
		sessions, err := openSessionRegistry(t, ctx, client.Conn, session.WithSessionLogger(slog.New(slog.NewTextHandler(logs, nil))))
		if err != nil {
			t.Fatalf("open the session registry: %v", err)
		}
		t.Cleanup(sessions.StopWatch)
		const gone = "ses_full_store_gone"
		kv, err := client.JS().KeyValue(bus.SessionBucket)
		if err != nil {
			t.Fatalf("open the session bucket: %v", err)
		}
		lastSeen := time.Now().Add(-session.GoneHorizon - 5*time.Minute).UnixMilli()
		if _, err := kv.Put(gone, fmt.Appendf(nil, `{"session_id":%q,"port":0,"machine_id":"test-machine","dir":"/work","updated_at":%d,"projects":null}`, gone, lastSeen)); err != nil {
			t.Fatalf("register %s as last seen past the gone horizon: %v", gone, err)
		}
		waitFor(t, "the session cache to hold the gone session's record", func() bool {
			_, err := sessions.Get(gone)
			return err == nil
		})
		met := metrics.New()
		reaper := session.SessionReaper{StoreFull: newStoreFullRefusals(met)}
		store := "KV_" + bus.SessionBucket
		const line = "session reaper kept a record its full store refused to delete; the next pass deletes it again"

		restore := refuseWatcherWrites(t, watcherOf(sessions))
		for pass := 1; pass <= 2; pass++ {
			if reaped := sessions.ReapSessions(ctx, reaper); reaped != 0 {
				t.Fatalf("pass %d over the full bucket reaped %d records, want none", pass, reaped)
			}
			if n := textLines(logs.String(), line, "store="+store, "session_id="+gone); n != pass {
				t.Fatalf("after pass %d the reaper logged the full store %d times, want once for each pass:\n%s", pass, n, logs.String())
			}
			if got := storeFullCount(t, met, store); got != int64(pass) {
				t.Fatalf("after pass %d %s = %d, want %d", pass, storeFullSeries(store), got, pass)
			}
		}
		if n := textLines(logs.String(), "session reaper kept a record it could not delete"); n != 0 {
			t.Fatalf("the reaper logged the full store's refusal %d more times as a delete that failed:\n%s", n, logs.String())
		}
		restore()
		if reaped := sessions.ReapSessions(ctx, reaper); reaped != 1 {
			t.Fatalf("the pass after the bucket has room reaped %d records, want the gone session's", reaped)
		}
		if got := storeFullCount(t, met, store); got != 2 {
			t.Fatalf("after the pass with room %s = %d, want it still at 2", storeFullSeries(store), got)
		}
	})

	t.Run("the role claim reaper's release", func(t *testing.T) {
		t.Parallel()
		client := setupPublishTestClient(t)
		logs := &cmdtest.LockedBuffer{}
		ctx := testwait.Context(t)
		met := metrics.New()
		clock := clocktest.New(time.Now())
		registry, err := store.Open(ctx, client.Conn, store.WithLogger(slog.New(slog.NewTextHandler(logs, nil))),
			store.WithStoreFullRefusals(newStoreFullRefusals(met)), store.WithClock(clock.Now))
		if err != nil {
			t.Fatalf("open the registry: %v", err)
		}
		t.Cleanup(registry.StopWatch)
		if err := registry.WaitForCacheReady(ctx); err != nil {
			t.Fatalf("wait for the registry's caches: %v", err)
		}
		const role, holder = "full-store-tester", "ses_full_store_gone_holder"
		if _, err := registry.SetRole(holder, "test-machine", role, false); err != nil {
			t.Fatalf("claim %s for %s: %v", role, holder, err)
		}
		// The claim's renewal is an hour behind the registry's clock, past the live window the
		// passes weigh it against, and its holder answers no liveness check: a claim the reaper
		// releases.
		clock.Advance(time.Hour)
		gone := func(string) bool { return false }
		bucket := "KV_" + bus.RoleClaimBucket
		const line = "role reaper kept a claim whose release its full store refused; the next pass releases it again"

		original := registryRoleKV(t, registry)
		setRegistryRoleKV(t, registry, fullBucket{KeyValue: original})
		for pass := 1; pass <= 2; pass++ {
			sweep, err := registry.ReapRoleClaims(ctx, gone, 0, time.Minute)
			if err != nil {
				t.Fatalf("pass %d over the full bucket: %v", pass, err)
			}
			if sweep.Reaped != 0 || sweep.Skipped != 1 {
				t.Fatalf("pass %d over the full bucket = %+v, want the claim kept and counted skipped", pass, sweep)
			}
			if n := textLines(logs.String(), line, "store="+bucket, "role="+role); n != pass {
				t.Fatalf("after pass %d the reaper logged the full store %d times, want once for each pass:\n%s", pass, n, logs.String())
			}
			if got := storeFullCount(t, met, bucket); got != int64(pass) {
				t.Fatalf("after pass %d %s = %d, want %d", pass, storeFullSeries(bucket), got, pass)
			}
		}
		if n := textLines(logs.String(), "role reaper skipped a claim it could not release"); n != 0 {
			t.Fatalf("the reaper logged the full store's refusal %d more times as a release that failed:\n%s", n, logs.String())
		}
		setRegistryRoleKV(t, registry, original)
		sweep, err := registry.ReapRoleClaims(ctx, gone, 0, time.Minute)
		if err != nil || sweep.Reaped != 1 {
			t.Fatalf("the pass after the bucket has room = %+v, %v; want the claim released", sweep, err)
		}
		if got := storeFullCount(t, met, bucket); got != 2 {
			t.Fatalf("after the pass with room %s = %d, want it still at 2", storeFullSeries(bucket), got)
		}
	})

	t.Run("the known-session store's chunk write", func(t *testing.T) {
		t.Parallel()
		client, _ := recordSizeBus(t, 0)
		registry, sessions := openRouteTestRegistries(t, client)
		known := openKnownSessionsOn(t, client.Conn, time.Now)
		const id = "ses_full_store_known"
		if err := sessions.Put(id, session.SessionEntry{SelfSubscribed: true, MachineID: "test-machine", Dir: "/work"}); err != nil {
			t.Fatalf("register %s: %v", id, err)
		}
		waitFor(t, "the session cache to hold the session", func() bool {
			_, err := sessions.Get(id)
			return err == nil
		})
		// Keep the interest row larger than this server's 64 KiB payload. Its known-session
		// record must therefore write chunks before its manifest, not just one small head.
		topics := wideTopics(recordTestTopicCount, recordTestLongToken, "known-full-store")
		topics = topics[:len(topics)-1]
		requireRecordPayloadSide(t, client, topics, true)
		if _, err := registry.UpsertWithin(testwait.Context(t), store.Interest{SessionID: id, MachineID: "test-machine", Dir: "/work"}, topics); err != nil {
			t.Fatalf("store the session's chunked interest row: %v", err)
		}
		d := &listenerDeps{client: client, registry: registry, sessions: sessions, known: known}
		met := metrics.New()
		ctx := context.WithValue(testwait.Context(t), storeFullRefusalsKey{}, newStoreFullRefusals(met))
		logs := &cmdtest.LockedBuffer{}
		logger := logging.NewWithWriter("test", logs)
		bucket := "KV_" + bus.KnownSessionBucket

		creates := make(chan string, 16)
		restore := refuseWatcherWrites(t, watcherOf(known), func(key string) {
			select {
			case creates <- key:
			default:
			}
		})
		for write := 1; write <= 2; write++ {
			recordFollowedTopics(ctx, d, id, logger)
			select {
			case key := <-creates:
				if !kvchunk.IsChunkKey(key) {
					t.Fatalf("write %d attempted Create(%q), want a chunk before the manifest", write, key)
				}
			default:
				t.Fatalf("write %d attempted no chunk: the refusal would not cover a chunk write", write)
			}
			if len(creates) != 0 {
				t.Fatalf("write %d retried a refused chunk in the same pass instead of the next write", write)
			}
			if n := jsonLines(logs.String(), knownRecordStoreFullLine, map[string]any{"store": bucket, "session_id": id}); n != write {
				t.Fatalf("after write %d the store's refusal is logged %d times, want once for each write:\n%s", write, n, logs.String())
			}
			if got := storeFullCount(t, met, bucket); got != int64(write) {
				t.Fatalf("after write %d %s = %d, want %d", write, storeFullSeries(bucket), got, write)
			}
			if _, held := known.Get(id); held {
				t.Fatalf("after write %d the store holds a record the full bucket refused", write)
			}
		}
		if n := jsonLines(logs.String(), "known-session record not written after an interest change", nil); n != 0 {
			t.Fatalf("the full store's refusal was logged %d more times as a write that failed:\n%s", n, logs.String())
		}
		restore()
		recordFollowedTopics(ctx, d, id, logger)
		record, held := known.Get(id)
		if !held || !slices.Equal(record.Topics, topics) {
			t.Fatalf("the write after the bucket has room did not store every topic of %s:\n%s", id, logs.String())
		}
		kv, err := client.JS().KeyValue(bus.KnownSessionBucket)
		if err != nil {
			t.Fatalf("open the known-session bucket: %v", err)
		}
		entry, err := kv.Get(id)
		if err != nil || !kvchunk.IsManifest(entry.Value()) {
			t.Fatalf("the successful retry stored no chunk manifest: %v", err)
		}
		if got := storeFullCount(t, met, bucket); got != 2 {
			t.Fatalf("after the write with room %s = %d, want it still at 2", storeFullSeries(bucket), got)
		}
	})
}
