package dispatchtest

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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

func VersionBlocksFixture(t testing.TB, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "dispatch-version-blocks", name))
	if err != nil {
		t.Fatalf("read the fixture %s: %v", name, err)
	}
	return body
}

func WithoutBlocks(t testing.TB, body []byte) []byte {
	t.Helper()
	return changedAnswer(t, body, func(answer map[string]any) { delete(answer, "blocks") })
}

func LeavingOut(t testing.TB, body []byte, ids ...string) []byte {
	t.Helper()
	return changedAnswer(t, body, func(answer map[string]any) {
		blocks, _ := answer["blocks"].([]any)
		answer["blocks"] = slices.DeleteFunc(blocks, func(block any) bool {
			listed, _ := block.(map[string]any)
			id, _ := listed["id"].(string)
			return slices.Contains(ids, id)
		})
	})
}

func changedAnswer(t testing.TB, body []byte, change func(answer map[string]any)) []byte {
	t.Helper()
	var answer map[string]any
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode the answer: %v", err)
	}
	change(answer)
	changed, err := json.Marshal(answer)
	if err != nil {
		t.Fatalf("encode the changed answer: %v", err)
	}
	return changed
}
