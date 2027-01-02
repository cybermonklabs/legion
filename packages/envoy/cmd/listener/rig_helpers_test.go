package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/cipher/api/unreadablekeysettest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	signedInRead   = "/v1/sessions?machine="
	signedInStatus = http.StatusBadRequest
)

func eventPublisherBounds(t *testing.T) []bus.ConnectOption {
	return []bus.ConnectOption{
		bus.WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())),
		bus.WithPublishAcknowledgementClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())),
	}
}

func linesIn(logs, name string, where map[string]any) []map[string]any {
	var found []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(logs), "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil || record["msg"] != name {
			continue
		}
		matches := true
		for key, value := range where {
			if record[key] != value {
				matches = false
				break
			}
		}
		if matches {
			found = append(found, record)
		}
	}
	return found
}

func linesOf(lines []map[string]any, event string, where map[string]any) []map[string]any {
	var matched []map[string]any
	for _, line := range lines {
		if line["event"] != event {
			continue
		}
		ok := true
		for key, value := range where {
			if line[key] != value {
				ok = false
				break
			}
		}
		if ok {
			matched = append(matched, line)
		}
	}
	return matched
}

func soleRecord(t *testing.T, logs string) map[string]any {
	t.Helper()
	written := strings.TrimSpace(logs)
	lines := strings.Split(written, "\n")
	if written == "" || len(lines) != 1 {
		t.Fatalf("one request wrote %d record lines, want exactly one:\n%s", len(lines), logs)
	}
	var record map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &record); err != nil {
		t.Fatalf("the record line is not JSON: %v\n%s", err, lines[0])
	}
	return record
}

func assertRecordFields(t *testing.T, record map[string]any, want map[string]any) {
	t.Helper()
	for field, expected := range want {
		if record[field] != expected {
			line, _ := json.Marshal(record)
			t.Fatalf("the record's %s = %#v, want %#v: %s", field, record[field], expected, line)
		}
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %T: %v", value, err)
	}
	return encoded
}

func recordTime(t *testing.T, record map[string]any, key string) time.Time {
	t.Helper()
	text, ok := record[key].(string)
	if !ok {
		t.Fatalf("record %v has no time %s", record, key)
	}
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		t.Fatalf("record %v: %s %q: %v", record, key, text, err)
	}
	return at
}

func routeAnswer(t *testing.T, handler http.HandlerFunc, req *http.Request) <-chan *httptest.ResponseRecorder {
	t.Helper()
	ctx := testwait.Context(t)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req.WithContext(ctx))
		if !testwait.PastGiveUp(ctx) {
			answered <- recorder
		}
	}()
	return answered
}

func awaitDurable(t *testing.T, client *bus.Client, consumer, what string, held func(*natsgo.ConsumerInfo) bool) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		info, err := client.JS().ConsumerInfo(bus.Stream, consumer)
		if err != nil {
			return fmt.Sprintf("read the durable %s: %v", consumer, err), false
		}
		return fmt.Sprintf("push-bound %v, %d pending ack, %d pending, ack floor %d", info.PushBound, info.NumAckPending, info.NumPending, info.AckFloor.Stream), held(info)
	})
}

func heldClient(t testing.TB, options ...bus.ConnectOption) []bus.ConnectOption {
	t.Helper()
	return append([]bus.ConnectOption{
		answeredRequests(t),
		startGuardAtGiveUp(t),
		bus.WithClock(&heldBounds{Fake: bustest.MovedAtTheGiveUp(t, clocktest.Held())}),
		bus.WithPublishAcknowledgementClock(clocktest.New(time.Now())),
		bus.WithPullClock(clocktest.New(time.Now())),
	}, options...)
}

type heldBounds struct {
	*clocktest.Fake
}

func (c *heldBounds) Sleep(ctx context.Context, d time.Duration) error {
	return clock.Real().Sleep(ctx, d)
}

func (c *heldBounds) After(d time.Duration) <-chan time.Time { return clock.Real().After(d) }

func (c *heldBounds) NewTimer(d time.Duration) clock.Timer { return clock.Real().NewTimer(d) }

func (c *heldBounds) NewTimerAt(at time.Time) clock.Timer {
	return clock.Real().NewTimer(at.Sub(c.Now()))
}

func (c *heldBounds) AfterFunc(d time.Duration, f func()) clock.Timer {
	return clock.Real().AfterFunc(d, f)
}

type listenerClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *listenerClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *listenerClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newRelease(t *testing.T) (<-chan struct{}, func()) {
	t.Helper()
	ch := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(ch) }) }
	t.Cleanup(release)
	return ch, release
}

type heldScanKV struct {
	jetstream.KeyValue
	release <-chan struct{}
}

func (kv heldScanKV) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	watcher, err := kv.KeyValue.Watch(ctx, keys, opts...)
	if err != nil {
		return nil, err
	}
	held := &heldScanWatcher{KeyWatcher: watcher, updates: make(chan jetstream.KeyValueEntry)}
	go func() {
		defer close(held.updates)
		scanning := true
		for entry := range watcher.Updates() {
			if entry == nil && scanning {
				scanning = false
				<-kv.release
			}
			held.updates <- entry
		}
	}()
	return held, nil
}

type heldScanWatcher struct {
	jetstream.KeyWatcher
	updates chan jetstream.KeyValueEntry
}

func (w *heldScanWatcher) Updates() <-chan jetstream.KeyValueEntry { return w.updates }

func replaceCIWatcher(t *testing.T, ci *cistore.Store, wrap func(jetstream.KeyValue) jetstream.KeyValue, options ...kvwatch.Option) *kvwatch.Watcher {
	t.Helper()
	slotField := reflect.ValueOf(ci).Elem().FieldByName("watcher")
	slot := reflect.NewAt(slotField.Type(), unsafe.Pointer(slotField.UnsafeAddr())).Elem()
	old := slot.Interface().(*kvwatch.Watcher)
	cacheField := reflect.ValueOf(old).Elem().FieldByName("cache")
	cache := reflect.NewAt(cacheField.Type(), unsafe.Pointer(cacheField.UnsafeAddr())).Elem().Interface().(kvwatch.Cache)
	old.End(testwait.Context(t))
	replacement := kvwatch.New("cistore", bus.NewKeyValue(old.KV().Legacy(), wrap(old.KV().WatchHandle()), old.KV().Streams()), cache, options...)
	slot.Set(reflect.ValueOf(replacement))
	replacement.Start()
	return replacement
}

const staleBound = 2 * time.Minute

type roleBudgetResponse struct {
	*httptest.ResponseRecorder
	now       func() time.Time
	writtenAt time.Time
}

func (w *roleBudgetResponse) WriteHeader(status int) {
	if w.writtenAt.IsZero() {
		w.writtenAt = w.now()
	}
	w.ResponseRecorder.WriteHeader(status)
}

func startBudgetAnswer(fake *clocktest.Fake, handler http.HandlerFunc, req *http.Request) <-chan *roleBudgetResponse {
	answered := make(chan *roleBudgetResponse, 1)
	go func() {
		recorder := &roleBudgetResponse{ResponseRecorder: httptest.NewRecorder(), now: fake.Now}
		handler.ServeHTTP(recorder, req)
		answered <- recorder
	}()
	return answered
}

func markBeforeBudget(t *testing.T, fake *clocktest.Fake, what string, deadline time.Time) {
	t.Helper()
	before := deadline.Add(-time.Nanosecond)
	marker := fake.After(before.Sub(fake.Now()))
	fake.Set(before)
	testwait.Receive(t, "the marker just before "+what+" expires", marker)
}

func wantAnswerAtBudget(t *testing.T, what string, deadline time.Time, answer *roleBudgetResponse) {
	t.Helper()
	if !answer.writtenAt.Equal(deadline) {
		t.Fatalf("%s wrote status %d at %s, want %s: %s", what, answer.Code, answer.writtenAt, deadline, answer.Body)
	}
}

func listenerOrigin(port int) string { return "http://127.0.0.1:" + strconv.Itoa(port) }

func keySetOutage(t *testing.T, retryAfter string) *unreadablekeysettest.Answer {
	t.Helper()
	outage := unreadablekeysettest.Read(t).JSONRoute.Asking(retryAfter)
	return &outage
}

func publish(t *testing.T, client *bus.Client, item contracts.Envelope) {
	t.Helper()
	if err := client.Publish(item); err != nil {
		t.Fatalf("publish %s: %v", item.Topic, err)
	}
	if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the publish of %s: %v", item.Topic, err)
	}
}

func newEnvelope(source, topic, message string) contracts.Envelope {
	eventID := "evt-" + id.New()
	return contracts.Envelope{
		EventID:        eventID,
		Source:         source,
		SourceEventID:  eventID,
		Topic:          topic,
		DedupeKey:      "live-topics-test." + eventID,
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: message,
		Payload:        message,
		TraceID:        "trace-" + eventID,
	}
}

func storeSessionList(t testing.TB, client *bus.Client, session string, topics ...string) {
	t.Helper()
	const lane = native.SessionListPrefix + ">"
	js, wait := client.JS(), natsgo.Context(testwait.Context(t))
	info, err := js.StreamInfo(bus.Stream, wait)
	if err != nil {
		t.Fatalf("read %s before it carries the session lists: %v", bus.Stream, err)
	}
	if !slices.Contains(info.Config.Subjects, lane) {
		bustest.SetStreamSubjects(t, js, append(slices.Clone(info.Config.Subjects), lane))
	}
	header, body, err := listentry.Encode(listentry.Entry{Write: strings.Repeat("a", 32), Count: 1, List: listentry.List{
		ContextID: strings.Repeat("c", 64), ListID: "list", Scope: json.RawMessage(`{}`), Topics: topics, TakenOff: map[string][]string{},
	}})
	if err != nil {
		t.Fatalf("encode the list of %s: %v", session, err)
	}
	if _, err := js.PublishMsg(&natsgo.Msg{Subject: native.SessionListPrefix + session, Header: header, Data: body}, wait); err != nil {
		t.Fatalf("store the list of %s: %v", session, err)
	}
}

func followsOf(t testing.TB, client *bus.Client, renames ghrename.Renames) *follows {
	t.Helper()
	return &follows{renames: renames, lists: store.OpenListFollowers(t.Context(), client, clocktest.TimeoutsAtGiveUp(t, clock.Real()), bustest.Logger(t))}
}

func followersOf(t testing.TB, from *follows, pulls ...mergestate.PullRequest) mergestate.Followers {
	t.Helper()
	found, err := from.Read(testwait.Context(t), pulls...)
	if err != nil {
		t.Fatalf("read who follows %v: %v", pulls, err)
	}
	return found
}

const readyLine = `"msg":"envoy-listener ready (NATS connected)"`
