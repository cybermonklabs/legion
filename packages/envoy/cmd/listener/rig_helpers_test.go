package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"testing"
	"time"
	"unsafe"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testwait"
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

const readyLine = `"msg":"envoy-listener ready (NATS connected)"`
