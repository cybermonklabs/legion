//go:build testhooks

package testserver

import (
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func (n IssueNames) keysNamed(keys []string) string {
	named := make([]string, len(keys))
	for index, key := range keys {
		named[index] = n.Name(key)
	}
	return "[" + strings.Join(named, ", ") + "]"
}

func FileNamed(t *testing.T, handler http.Handler, names IssueNames, name, project, parent string, priority *int) string {
	t.Helper()
	body := map[string]any{"project": project, "title": "The seed's " + name, "force": true}
	if parent != "" {
		body["parent"] = parent
	}
	if priority != nil {
		body["priority"] = *priority
	}
	key := apitest.CreatedIssue(t, "file the seed's "+name, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues", body, "alice")).Key
	names[key] = name
	return key
}

func ancestorsOf(t *testing.T, handler http.Handler, key string) []string {
	t.Helper()
	ancestors := []string{}
	for parent := apitest.ReadIssue(t, handler, key, "alice").Parent; parent != nil; parent = apitest.ReadIssue(t, handler, *parent, "alice").Parent {
		if len(ancestors) > core.ParentDepthCapForTest {
			t.Fatalf("%s's parent chain runs past %d links: %v", key, core.ParentDepthCapForTest, ancestors)
		}
		ancestors = append(ancestors, *parent)
	}
	return ancestors
}

func (n IssueNames) requireCarries(t *testing.T, handler http.Handler, what string, event apitest.ResolvedLogEvent, want apitest.ResolvedWant) {
	t.Helper()
	read := apitest.ReadIssue(t, handler, want.Key, "alice")
	payload := event.Payload
	if payload.Key != want.Key || payload.Title != read.Title || payload.Status != read.Status {
		t.Errorf("%s carries key %s, title %q and status %s, want %s's: title %q, status %s",
			what, payload.Key, payload.Title, payload.Status, n.Name(want.Key), read.Title, read.Status)
	}
	for _, field := range apitest.ResolvedFields {
		if _, present := event.Fields[field]; !present {
			t.Errorf("%s leaves out %s, which an issue event's issue always carries, null included", what, field)
		}
	}
	want.Own = read.Priority
	n.RequireResolvedAs(t, what, want, payload.Priority, payload.ResolvedPriority, payload.PriorityFrom)
	if ancestors := ancestorsOf(t, handler, want.Key); !slices.Equal(payload.Ancestors, ancestors) {
		t.Errorf("%s carries ancestors %s, want %s's parent chain, %s", what, n.keysNamed(payload.Ancestors), n.Name(want.Key), n.keysNamed(ancestors))
	}
}

func (n IssueNames) RequireResolvedEvents(t *testing.T, handler http.Handler, database *store.Store, head int64, written []apitest.WrittenWant, quiet []apitest.ResolvedEventWant) {
	t.Helper()
	writes := func(key string) bool {
		return slices.ContainsFunc(written, func(want apitest.WrittenWant) bool { return want.Key == key })
	}
	own := map[string]apitest.ResolvedLogEvent{}
	gained := map[string][]apitest.ResolvedLogEvent{}
	for _, event := range apitest.ResolvedLogEventsAfter(t, database, head) {
		switch {
		case writes(event.Key) && event.Kind != "issue.created" && !apitest.NamesOnlyResolvedFields(event.Payload.Changed):
			own[event.Key] = event
		case !writes(event.Key) && event.Kind == "issue.updated" && apitest.NamesOnlyResolvedFields(event.Payload.Changed):
			gained[event.Key] = append(gained[event.Key], event)
		}
	}
	for _, want := range quiet {
		events := gained[want.Key]
		delete(gained, want.Key)
		if len(events) != 1 {
			t.Errorf("%s gained %d issue.updated naming only resolved_priority and priority_from, want one: %s, changed %v",
				n.Name(want.Key), len(events), n.Reads(apitest.ResolvedWant{Key: want.Key, Resolved: want.Resolved, From: want.From}), want.Changed)
			if len(events) == 0 {
				continue
			}
		}
		event := events[0]
		what := fmt.Sprintf("%s's issue.updated of the write", n.Name(want.Key))
		if !slices.Equal(event.Payload.Changed, want.Changed) {
			t.Errorf("%s names changed %v, want %v", what, event.Payload.Changed, want.Changed)
		}
		n.requireCarries(t, handler, what, event, apitest.ResolvedWant{Key: want.Key, Resolved: want.Resolved, From: want.From})
		source, appended := own[want.Under]
		if !appended {
			continue
		}
		if !reflect.DeepEqual(event.Actor, source.Actor) {
			t.Errorf("%s was written by %+v, want the write's actor, %+v, which %s's own event names", what, event.Actor, source.Actor, n.Name(want.Under))
		}
		if !event.CreatedAt.Equal(source.CreatedAt) {
			t.Errorf("%s was appended at %s and %s's own event at %s: want both in the write's one transaction",
				what, event.CreatedAt.Format(time.RFC3339Nano), n.Name(want.Under), source.CreatedAt.Format(time.RFC3339Nano))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(gained)) {
		for _, event := range gained[key] {
			t.Errorf("%s gained an issue.updated naming only %v (resolved_priority %s from %s), want none: the write moved neither field of it",
				n.Name(key), event.Payload.Changed, apitest.PriorityName(event.Payload.ResolvedPriority), n.KeyName(core.DerefForTest(event.Payload.PriorityFrom)))
		}
	}
	for _, want := range written {
		event, appended := own[want.Key]
		if !appended {
			t.Errorf("the write appended no issue.updated or issue.closed on %s, which it wrote", n.Name(want.Key))
			continue
		}
		what := fmt.Sprintf("%s's own %s", n.Name(want.Key), event.Kind)
		n.requireCarries(t, handler, what, event, apitest.ResolvedWant{Key: want.Key, Resolved: want.Resolved, From: want.From})
		for _, field := range apitest.ResolvedFields {
			switch moved, named := slices.Contains(want.Moved, field), slices.Contains(event.Payload.Changed, field); {
			case moved && !named:
				t.Errorf("%s names changed %v, and the write moved its %s: want it named", what, event.Payload.Changed, field)
			case named && !moved:
				t.Errorf("%s names changed %v, and the write left its %s as it was: want it not named", what, event.Payload.Changed, field)
			}
		}
	}
}
