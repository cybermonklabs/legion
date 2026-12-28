package dispatchtest

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
)

func NoStoredEvents(t testing.TB, standIn, key string, id int64) (json.RawMessage, bool, error) {
	err := fmt.Errorf("%s serves no stored Dispatch events: it cannot read back event %d of %s", standIn, id, key)
	if t != nil {
		t.Helper()
		t.Errorf("%v", err)
	}
	return nil, false, err
}

func NoStoredEventsReader(t testing.TB, standIn string) func(context.Context, string, int64) (json.RawMessage, bool, error) {
	return func(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
		return NoStoredEvents(t, standIn, key, id)
	}
}

func NoStoredProjectEvents(t testing.TB, standIn, project string, id int64) (json.RawMessage, bool, error) {
	err := fmt.Errorf("%s serves no stored Dispatch project events: it cannot read back event %d of %s", standIn, id, project)
	if t != nil {
		t.Helper()
		t.Errorf("%v", err)
	}
	return nil, false, err
}

func NoStoredProjectEventsReader(t testing.TB, standIn string) func(context.Context, string, int64) (json.RawMessage, bool, error) {
	return func(_ context.Context, project string, id int64) (json.RawMessage, bool, error) {
		return NoStoredProjectEvents(t, standIn, project, id)
	}
}

type Feed struct {
	mu     sync.Mutex
	events map[feedKey]json.RawMessage
}

type feedKey struct {
	key string
	id  int64
}

func (f *Feed) Store(key string, id int64, event json.RawMessage) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.events == nil {
		f.events = map[feedKey]json.RawMessage{}
	}
	f.events[feedKey{key, id}] = event
}

func (f *Feed) Read(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	event, ok := f.events[feedKey{key, id}]
	return event, ok, nil
}

const Contract = 1
