// Package dispatchtest is what the module's Go stand-ins of dispatch.Client share.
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

// NoStoredEvents is the IssueEvent of standIn, a stand-in of dispatch.Client that serves no stored
// Dispatch event, asked for event id of issue key: a read-back the stand-in cannot answer. It
// fails t, the test the stand-in was made for, where the stand-in was given one, and answers an
// error that names the stand-in either way: a failed read, so the consumer that asked naks the
// message and applies nothing. A path that must make no read-back proves it by passing.
func NoStoredEvents(t testing.TB, standIn, key string, id int64) (json.RawMessage, bool, error) {
	err := fmt.Errorf("%s serves no stored Dispatch events: it cannot read back event %d of %s", standIn, id, key)
	if t != nil {
		t.Helper()
		t.Errorf("%v", err)
	}
	return nil, false, err
}

// NoStoredEventsReader is the reader of Dispatch's events (intake.ConsumerSpec.ReadDispatchEvent)
// of standIn, consumers or a spec that hears no Dispatch event: each read-back is NoStoredEvents,
// which fails t where it is not nil and answers a failed read.
func NoStoredEventsReader(t testing.TB, standIn string) func(context.Context, string, int64) (json.RawMessage, bool, error) {
	return func(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
		return NoStoredEvents(t, standIn, key, id)
	}
}

// NoStoredProjectEvents fails an unexpected read of a project event and returns a failed read.
func NoStoredProjectEvents(t testing.TB, standIn, project string, id int64) (json.RawMessage, bool, error) {
	err := fmt.Errorf("%s serves no stored Dispatch project events: it cannot read back event %d of %s", standIn, id, project)
	if t != nil {
		t.Helper()
		t.Errorf("%v", err)
	}
	return nil, false, err
}

// NoStoredProjectEventsReader is a project reader for a spec that expects no project-event read.
func NoStoredProjectEventsReader(t testing.TB, standIn string) func(context.Context, string, int64) (json.RawMessage, bool, error) {
	return func(_ context.Context, project string, id int64) (json.RawMessage, bool, error) {
		return NoStoredProjectEvents(t, standIn, project, id)
	}
}

// NoStoredEventLog refuses an unexpected global event-log read.
func NoStoredEventLog(t testing.TB, standIn string, after int64, limit int) ([]json.RawMessage, error) {
	err := fmt.Errorf("%s serves no global Dispatch event log after %d with limit %d", standIn, after, limit)
	if t != nil {
		t.Helper()
		t.Errorf("%v", err)
	}
	return nil, err
}

// NoStoredEventLogReader is a global-log reader (intake.ConsumerSpec.ReadDispatchLog) for a spec
// whose consumers lose no stream range, so no coverage repair reads the log: a read fails t where
// it is not nil and answers a failed read.
func NoStoredEventLogReader(t testing.TB, standIn string) func(context.Context, int64, int) ([]json.RawMessage, error) {
	return func(_ context.Context, after int64, limit int) ([]json.RawMessage, error) {
		return NoStoredEventLog(t, standIn, after, limit)
	}
}

// Feed is the events a stand-in of Dispatch stores, by issue key and id, which a test fills
// before it publishes each one, as Dispatch stores an event before it publishes it. Read is the
// reader of Dispatch's events (intake.ConsumerSpec.ReadDispatchEvent, dispatch.Client.IssueEvent):
// the event stored under the key and id asked, and false for none. The zero Feed stores none, and
// its methods may be called from any goroutine.
type Feed struct {
	mu     sync.Mutex
	events map[feedKey]json.RawMessage
}

// feedKey is the issue key and the id an event of a Feed is stored under.
type feedKey struct {
	key string
	id  int64
}

// Store has the feed hold event as event id of issue key.
func (f *Feed) Store(key string, id int64, event json.RawMessage) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.events == nil {
		f.events = map[feedKey]json.RawMessage{}
	}
	f.events[feedKey{key, id}] = event
}

// Read answers the event stored as event id of issue key, and whether the feed stores one.
func (f *Feed) Read(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	event, ok := f.events[feedKey{key, id}]
	return event, ok, nil
}

// Contract is the daemon API contract a test's Dispatch client states (dispatch.New) in a package
// that cannot import the daemon's own (api.DaemonAPIVersion), because package api imports it.
const Contract = 1

// VersionBlocksFixture is the answer name under packages/contracts/fixtures/dispatch-version-blocks:
// a version read with its blocks that a real Dispatch served and envoy's api tests write, read from
// a test of a package directly under packages/daemon/internal.
func VersionBlocksFixture(t testing.TB, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "dispatch-version-blocks", name))
	if err != nil {
		t.Fatalf("read the fixture %s: %v", name, err)
	}
	return body
}

// WithoutBlocks is body, Dispatch's answer to a version read with its blocks, with no blocks key:
// the answer of a Dispatch that predates that read.
func WithoutBlocks(t testing.TB, body []byte) []byte {
	t.Helper()
	return changedAnswer(t, body, func(answer map[string]any) { delete(answer, "blocks") })
}

// LeavingOut is body, Dispatch's answer to a version read with its blocks, with the blocks of ids
// left out of its blocks and its markdown as it was: a version whose markdown holds blocks the read
// does not list.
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

// changedAnswer is body, a JSON object, with change made to it.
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
