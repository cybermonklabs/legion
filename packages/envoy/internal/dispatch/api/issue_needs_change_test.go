package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// A needs_add adds each key the issue does not hold and keeps every link it holds. The answer
// holds the issue's whole list and needs_change, which names only the keys the write added,
// and the write appends one issue.updated that holds the whole list after it, with blocked_by in
// changed. PATCH /api/v2/issues/{key} answers the same member.
func TestANeedsAddKeepsEveryLinkTheIssueHoldsAndNamesOnlyTheKeysItAdded(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	keys := createListedIssues(t, handler, "CORE", 5)
	issue, a, b, c, d := keys[0], keys[1], keys[2], keys[3], keys[4]
	setBlockerLinks(t, handler, issue, a, b)

	before := readTestIssue(t, handler, issue)
	added := sendBlockerChange(t, handler, "v1", issue, map[string]any{"needs_add": []string{c}})
	requireBlockerChange(t, "the add of a key the issue does not hold", added, []string{a, b, c}, []string{c}, nil)
	if stored := readTestIssue(t, handler, issue).BlockedBy; !sameBlockerKeys(stored, []string{a, b, c}) {
		t.Errorf("%s is blocked by %v after the add, want %v", issue, stored, []string{a, b, c})
	}
	requireOneBlockerEvent(t, handler, issue, before.LastSeq, []string{a, b, c})

	before = readTestIssue(t, handler, issue)
	both := sendBlockerChange(t, handler, "v2", issue, map[string]any{"needs_add": []string{b, d}})
	requireBlockerChange(t, "the add of a held key and a new one on /api/v2", both, []string{a, b, c, d}, []string{d}, nil)
	if stored := readTestIssue(t, handler, issue).BlockedBy; !sameBlockerKeys(stored, []string{a, b, c, d}) {
		t.Errorf("%s is blocked by %v after the second add, want %v", issue, stored, []string{a, b, c, d})
	}
	requireOneBlockerEvent(t, handler, issue, before.LastSeq, []string{a, b, c, d})
}

// A needs_remove removes each key the issue holds and keeps every other link. The answer
// names as removed only the keys the issue held, and the write appends one issue.updated that
// holds the whole list after it.
func TestANeedsRemoveKeepsEveryOtherLinkAndNamesOnlyTheKeysItRemoved(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	keys := createListedIssues(t, handler, "CORE", 5)
	issue, a, b, c, unheld := keys[0], keys[1], keys[2], keys[3], keys[4]
	setBlockerLinks(t, handler, issue, a, b, c)

	before := readTestIssue(t, handler, issue)
	removed := sendBlockerChange(t, handler, "v1", issue, map[string]any{"needs_remove": []string{b, unheld}})
	requireBlockerChange(t, "the remove of a held key and a key the issue does not hold", removed, []string{a, c}, nil, []string{b})
	if stored := readTestIssue(t, handler, issue).BlockedBy; !sameBlockerKeys(stored, []string{a, c}) {
		t.Errorf("%s is blocked by %v after the remove, want %v", issue, stored, []string{a, c})
	}
	requireOneBlockerEvent(t, handler, issue, before.LastSeq, []string{a, c})
}

// A needs_add of a key the issue holds, and a needs_remove of a key it does not hold, change no
// link: the write answers 200 with a needs_change of two empty lists and appends no event, so the
// issue's last_seq stays as it was.
func TestANeedsChangeThatChangesNoLinkAppendsNoEvent(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	keys := createListedIssues(t, handler, "CORE", 3)
	issue, held, unheld := keys[0], keys[1], keys[2]
	setBlockerLinks(t, handler, issue, held)

	for _, row := range []struct {
		name string
		body map[string]any
	}{
		{name: "an add of a held key", body: map[string]any{"needs_add": []string{held}}},
		{name: "a remove of a key the issue does not hold", body: map[string]any{"needs_remove": []string{unheld}}},
		{name: "both at once", body: map[string]any{"needs_add": []string{held}, "needs_remove": []string{unheld}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := readTestIssue(t, handler, issue)
			answer := sendBlockerChange(t, handler, "v1", issue, row.body)
			requireBlockerChange(t, row.name, answer, []string{held}, nil, nil)
			if answer.LastSeq != before.LastSeq {
				t.Errorf("%s answered last_seq %d, want %d as it was", row.name, answer.LastSeq, before.LastSeq)
			}
			if after := readTestIssue(t, handler, issue); after.LastSeq != before.LastSeq || !sameBlockerKeys(after.BlockedBy, []string{held}) {
				t.Errorf("after %s %s reads last_seq %d and blocked_by %v, want %d and %v as they were",
					row.name, issue, after.LastSeq, after.BlockedBy, before.LastSeq, []string{held})
			}
			if events := blockerEventsAfter(t, handler, issue, before.LastSeq); len(events) != 0 {
				t.Errorf("%s appended %+v, want no event", row.name, events)
			}
		})
	}
}

// Each refusal of a write of needs_add or needs_remove leaves the issue's links and its
// last_seq as they were: needs or blocked_by beside either member, a key in both, more than 20
// keys in one member, a merge that would leave more than 20 links, the issue itself, a key no issue
// holds, a key that would make the issue wait on itself, a closed issue, and either member in the
// status-change form of PATCH /api/v2/issues/{key}.
func TestEachRefusalOfANeedsChangeLeavesTheLinksAndTheSequenceAsTheyWere(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	keys := createListedIssues(t, handler, "CORE", 24)
	blockers, full, subject, waiter, closed := keys[:20], keys[20], keys[21], keys[22], keys[23]
	setBlockerLinks(t, handler, full, blockers...)
	setBlockerLinks(t, handler, subject, keys[0])
	setBlockerLinks(t, handler, waiter, subject)
	setBlockerLinks(t, handler, closed, keys[0])
	if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+closed, map[string]any{"status": "done"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("close %s: status=%d body=%s", closed, response.Code, response.Body.String())
	}
	tooMany := make([]string, 21)
	for index := range tooMany {
		tooMany[index] = fmt.Sprintf("CORE-%d", 1000+index)
	}

	for _, row := range []struct {
		name, version, subject string
		body                   map[string]any
		status                 int
		// code is the refusal's code, and text its words where the row holds them, "" where it
		// does not.
		code, text string
	}{
		{
			name: "blocked_by beside needs_add", version: "v1", subject: subject,
			body:   map[string]any{"blocked_by": []string{keys[1]}, "needs_add": []string{keys[2]}},
			status: http.StatusBadRequest, code: "BLOCKED_BY_INPUT", text: "blocked_by cannot be set beside needs_add or needs_remove",
		},
		{
			name: "blocked_by beside needs_remove", version: "v1", subject: subject,
			body:   map[string]any{"blocked_by": []string{keys[1]}, "needs_remove": []string{keys[0]}},
			status: http.StatusBadRequest, code: "BLOCKED_BY_INPUT", text: "blocked_by cannot be set beside needs_add or needs_remove",
		},
		{
			name: "needs beside needs_add", version: "v1", subject: subject,
			body:   map[string]any{"needs": []string{keys[1]}, "needs_add": []string{keys[2]}},
			status: http.StatusBadRequest, code: "BLOCKED_BY_INPUT", text: "needs cannot be set beside needs_add or needs_remove",
		},
		{
			name: "needs beside needs_remove, on v2", version: "v2", subject: subject,
			body:   map[string]any{"needs": []string{keys[1]}, "needs_remove": []string{keys[0]}},
			status: http.StatusBadRequest, code: "BLOCKED_BY_INPUT", text: "needs cannot be set beside needs_add or needs_remove",
		},
		{
			name: "a key in both members", version: "v1", subject: subject,
			body:   map[string]any{"needs_add": []string{keys[1]}, "needs_remove": []string{keys[1], keys[0]}},
			status: http.StatusBadRequest, code: "BLOCKED_BY_INPUT", text: keys[1] + " is in both needs_add and needs_remove",
		},
		{
			name: "21 keys in needs_add", version: "v1", subject: subject,
			body:   map[string]any{"needs_add": tooMany},
			status: http.StatusBadRequest, code: "BLOCKED_BY_INPUT", text: "needs_add is 1 over the 20-item limit (21/20)",
		},
		{
			name: "21 keys in needs_remove", version: "v1", subject: subject,
			body:   map[string]any{"needs_remove": tooMany},
			status: http.StatusBadRequest, code: "BLOCKED_BY_INPUT", text: "needs_remove is 1 over the 20-item limit (21/20)",
		},
		{
			name: "an add that would leave 21 links", version: "v1", subject: full,
			body:   map[string]any{"needs_add": []string{waiter}},
			status: http.StatusBadRequest, code: "BLOCKED_BY_INPUT", text: "blocked_by is 1 over the 20-item limit (21/20)",
		},
		{
			name: "the issue itself", version: "v1", subject: subject,
			body:   map[string]any{"needs_add": []string{subject}},
			status: http.StatusBadRequest, code: "BLOCKED_BY_INPUT", text: subject + " cannot be blocked by itself",
		},
		{
			name: "a key no issue holds", version: "v1", subject: subject,
			body:   map[string]any{"needs_add": []string{"CORE-9999"}},
			status: http.StatusBadRequest, code: "BLOCKED_BY_INPUT", text: "blocked_by issue CORE-9999 not found",
		},
		{
			name: "a key that would make the issue wait on itself", version: "v1", subject: subject,
			body:   map[string]any{"needs_add": []string{waiter}},
			status: http.StatusConflict, code: "DEPENDENCY_CYCLE",
		},
		{
			name: "a key that would make the issue wait on itself, on v2", version: "v2", subject: subject,
			body:   map[string]any{"needs_add": []string{waiter}},
			status: http.StatusConflict, code: "ISSUE_CYCLE",
		},
		{
			name: "an add on a closed issue", version: "v1", subject: closed,
			body:   map[string]any{"needs_add": []string{keys[1]}},
			status: http.StatusConflict, code: "ISSUE_CLOSED",
		},
		{
			name: "a remove on a closed issue", version: "v1", subject: closed,
			body:   map[string]any{"needs_remove": []string{keys[0]}},
			status: http.StatusConflict, code: "ISSUE_CLOSED",
		},
		{
			name: "needs_add in the status-change form", version: "v2", subject: subject,
			body:   map[string]any{"status": "todo", "dry_run": true, "needs_add": []string{keys[1]}},
			status: http.StatusBadRequest, code: "STATUS_CHANGE_INPUT",
		},
		{
			name: "needs_remove in the status-change form", version: "v2", subject: subject,
			body:   map[string]any{"status": "todo", "include_children": true, "needs_remove": []string{keys[0]}},
			status: http.StatusBadRequest, code: "STATUS_CHANGE_INPUT",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := readTestIssue(t, handler, row.subject)
			response := dispatchRequest(t, handler, http.MethodPatch, "/api/"+row.version+"/issues/"+row.subject, row.body, "alice")
			if code, text := refusalOf(t, response); response.Code != row.status || code != row.code || (row.text != "" && text != row.text) {
				t.Errorf("%s answered %d %s %q, want %d %s %q", row.name, response.Code, code, text, row.status, row.code, row.text)
			}
			if after := readTestIssue(t, handler, row.subject); !sameBlockerKeys(after.BlockedBy, before.BlockedBy) || after.LastSeq != before.LastSeq {
				t.Errorf("after %s %s reads blocked_by %v and last_seq %d, want %v and %d as they were",
					row.name, row.subject, after.BlockedBy, after.LastSeq, before.BlockedBy, before.LastSeq)
			}
		})
	}
}

// The answer to a write that carries neither needs_add nor needs_remove has no needs_change
// member, on both versions of the PATCH: a retitle's, and a blocked_by write's, which replaces the
// whole list.
func TestAWriteWithoutANeedsChangeAnswersNoNeedsChange(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	keys := createListedIssues(t, handler, "CORE", 2)
	for _, version := range []string{"v1", "v2"} {
		for _, row := range []struct {
			name string
			body map[string]any
		}{
			{name: "a retitle", body: map[string]any{"title": "Retitled on " + version}},
			{name: "a blocked_by write", body: map[string]any{"blocked_by": []string{keys[1]}}},
		} {
			response := dispatchRequest(t, handler, http.MethodPatch, "/api/"+version+"/issues/"+keys[0], row.body, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("%s on /api/%s: status=%d body=%s", row.name, version, response.Code, response.Body.String())
			}
			if member, has := decodeBody[map[string]json.RawMessage](t, response)["needs_change"]; has {
				t.Errorf("%s on /api/%s answered needs_change %s, want no such member", row.name, version, member)
			}
		}
	}
}

// A null needs or blocked_by beside needs_add or needs_remove names no list, as a null names none
// in every other write, so the write merges its change. The same member sent as [] names a list,
// which would replace the whole list, and is refused 400 BLOCKED_BY_INPUT, leaving the links and
// last_seq as they were.
func TestANullListBesideANeedsChangeIsAbsentAndAnEmptyListIsRefused(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	keys := createListedIssues(t, handler, "CORE", 3)
	issue, held, other := keys[0], keys[1], keys[2]
	setBlockerLinks(t, handler, issue, held)

	for _, list := range []string{"needs", "blocked_by"} {
		t.Run(list, func(t *testing.T) {
			before := readTestIssue(t, handler, issue)
			added := sendBlockerChange(t, handler, "v1", issue, map[string]any{list: nil, "needs_add": []string{other}})
			requireBlockerChange(t, "a needs_add beside a null "+list, added, []string{held, other}, []string{other}, nil)
			requireOneBlockerEvent(t, handler, issue, before.LastSeq, []string{held, other})

			before = readTestIssue(t, handler, issue)
			removed := sendBlockerChange(t, handler, "v2", issue, map[string]any{list: nil, "needs_remove": []string{other}})
			requireBlockerChange(t, "a needs_remove beside a null "+list+" on /api/v2", removed, []string{held}, nil, []string{other})
			requireOneBlockerEvent(t, handler, issue, before.LastSeq, []string{held})

			want := list + " cannot be set beside needs_add or needs_remove"
			for _, change := range []string{"needs_add", "needs_remove"} {
				before := readTestIssue(t, handler, issue)
				response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{list: []string{}, change: []string{held}}, "alice")
				if code, text := refusalOf(t, response); response.Code != http.StatusBadRequest || code != "BLOCKED_BY_INPUT" || text != want {
					t.Errorf("%s beside an empty %s answered %d %s %q, want 400 BLOCKED_BY_INPUT %q", change, list, response.Code, code, text, want)
				}
				if after := readTestIssue(t, handler, issue); !sameBlockerKeys(after.BlockedBy, before.BlockedBy) || after.LastSeq != before.LastSeq {
					t.Errorf("after %s beside an empty %s %s reads blocked_by %v and last_seq %d, want %v and %d as they were",
						change, list, issue, after.BlockedBy, after.LastSeq, before.BlockedBy, before.LastSeq)
				}
			}
		})
	}
}

// Three writes of needs_add and needs_remove that change different links of one issue
// at once each keep their change. The test holds the issue's project dependency lock until each
// of the three, on a backend of its own, queues behind it, so each reads the links it merges into
// only once the write before it has committed: the issue ends with every change, and each write
// appends one issue.updated whose list is the one before it with that write's change.
func TestNeedsChangesOfOneIssueAtOnceEachKeepTheirChange(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	keys := createListedIssues(t, handler, "CORE", 5)
	issue, a, b, c, d := keys[0], keys[1], keys[2], keys[3], keys[4]
	setBlockerLinks(t, handler, issue, a, b)
	before := readTestIssue(t, handler, issue)

	ctx := context.Background()
	gate, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = gate.Rollback(context.Background()) })
	if err := lockProjectIssueDependencies(ctx, gate, "CORE"); err != nil {
		t.Fatal(err)
	}
	writes := []map[string]any{
		{"needs_add": []string{c}},
		{"needs_add": []string{d}},
		{"needs_remove": []string{a}},
	}
	answers := make([]<-chan *httptest.ResponseRecorder, len(writes))
	for index, body := range writes {
		writeHandler, pid := oneConnectionHandler(t, deps)
		request := newDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+issue, body, "alice")
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			response := httptest.NewRecorder()
			writeHandler.ServeHTTP(response, request)
			answered <- response
		}()
		if response, early := storetest.WaitForQueuedBehind(t, gate, pid, answered); early {
			t.Fatalf("the write %v answered %d %s before it queued behind CORE's dependency lock", body, response.Code, response.Body.String())
		}
		answers[index] = answered
	}
	if err := gate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var added, removed []string
	for index := range writes {
		response := awaitResponse(t, answers[index])
		if response.Code != http.StatusOK {
			t.Fatalf("a write of the three: status=%d body=%s", response.Code, response.Body.String())
		}
		var answer struct {
			NeedsChange struct {
				Added   []string `json:"added"`
				Removed []string `json:"removed"`
			} `json:"needs_change"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
			t.Fatalf("decode %s: %v", response.Body.String(), err)
		}
		added = append(added, answer.NeedsChange.Added...)
		removed = append(removed, answer.NeedsChange.Removed...)
	}
	if !sameBlockerKeys(added, []string{c, d}) || !sameBlockerKeys(removed, []string{a}) {
		t.Errorf("the three answers added %v and removed %v, want %v and %v", added, removed, []string{c, d}, []string{a})
	}
	want := []string{b, c, d}
	if stored := readTestIssue(t, handler, issue).BlockedBy; !sameBlockerKeys(stored, want) {
		t.Fatalf("%s is blocked by %v after the three writes, want %v", issue, stored, want)
	}
	events := blockerEventsAfter(t, handler, issue, before.LastSeq)
	if len(events) != len(writes) {
		t.Fatalf("the three writes appended %+v, want %d events", events, len(writes))
	}
	previous := []string{a, b}
	for _, event := range events {
		if event.Type != "issue.updated" || !slices.Contains(event.Payload.Changed, "blocked_by") || blockerKeysApart(previous, event.Payload.BlockedBy) != 1 {
			t.Errorf("event %d is %s with blocked_by %v and changed %v, want an issue.updated naming blocked_by whose list is %v with one change",
				event.Seq, event.Type, event.Payload.BlockedBy, event.Payload.Changed, previous)
		}
		if event.Payload.Needs == nil || !sameBlockerKeys(*event.Payload.Needs, event.Payload.BlockedBy) {
			t.Errorf("event %d needs does not carry its blocked_by list %v: %v", event.Seq, event.Payload.BlockedBy, event.Payload.Needs)
		}
		previous = event.Payload.BlockedBy
	}
	if !sameBlockerKeys(previous, want) {
		t.Errorf("the last event holds blocked_by %v, want %v", previous, want)
	}
}

// Disjoint delta writes can preserve each other's links despite a stale merge read.
// Competing for the final link slot makes that stale read observable.
func TestNeedsAddsOfOneIssueAtOnceCountTheLinksReadUnderTheDependencyLock(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	keys := createListedIssues(t, handler, "CORE", 22)
	issue, held, adds := keys[0], keys[1:20], keys[20:]
	setBlockerLinks(t, handler, issue, held...)
	before := readTestIssue(t, handler, issue)

	ctx := context.Background()
	gate, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(context.Background())
	if err := lockProjectIssueDependencies(ctx, gate, "CORE"); err != nil {
		t.Fatal(err)
	}
	answers := make([]<-chan *httptest.ResponseRecorder, len(adds))
	for index, add := range adds {
		writeHandler, pid := oneConnectionHandler(t, deps)
		request := newDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"needs_add": []string{add}}, "alice")
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			response := httptest.NewRecorder()
			writeHandler.ServeHTTP(response, request)
			answered <- response
		}()
		if response, early := storetest.WaitForQueuedBehind(t, gate, pid, answered); early {
			t.Fatalf("the add of %s answered %d %s before it queued behind CORE's dependency lock", add, response.Code, response.Body.String())
		}
		answers[index] = answered
	}
	if err := gate.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	var taken []string
	for index, add := range adds {
		response := awaitResponse(t, answers[index])
		switch response.Code {
		case http.StatusOK:
			taken = append(taken, add)
			requireBlockerChange(t, "the add of "+add, decodeBody[blockerChangeAnswer](t, response), slices.Concat(held, []string{add}), []string{add}, nil)
		case http.StatusBadRequest:
			if code, text := refusalOf(t, response); code != "BLOCKED_BY_INPUT" || text != "blocked_by is 1 over the 20-item limit (21/20)" {
				t.Errorf("the add of %s was refused %s %q, want BLOCKED_BY_INPUT at the 20-item limit", add, code, text)
			}
		default:
			t.Fatalf("the add of %s answered %d %s", add, response.Code, response.Body.String())
		}
	}
	if len(taken) != 1 {
		t.Fatalf("the two adds of %v took %v, want exactly one of them: the second to take the lock must count the first one's link", adds, taken)
	}
	want := slices.Concat(held, taken)
	if stored := readTestIssue(t, handler, issue).BlockedBy; !sameBlockerKeys(stored, want) {
		t.Fatalf("%s is blocked by %d links %v after the two adds, want the %d links %v", issue, len(stored), stored, len(want), want)
	}
	requireOneBlockerEvent(t, handler, issue, before.LastSeq, want)
}

// blockerChangeAnswer is a PATCH's answer as these tests read it: the issue's dependency list in
// both members, its last_seq, and its needs_change member as Dispatch wrote it, empty where it
// wrote none.
type blockerChangeAnswer struct {
	Needs       *[]string       `json:"needs"`
	BlockedBy   []string        `json:"blocked_by"`
	LastSeq     int             `json:"last_seq"`
	NeedsChange json.RawMessage `json:"needs_change"`
}

// blockerEvent is an event on an issue as these tests read it.
type blockerEvent struct {
	Seq     int    `json:"seq"`
	Type    string `json:"type"`
	Payload struct {
		Needs     *[]string `json:"needs"`
		BlockedBy []string  `json:"blocked_by"`
		Changed   []string  `json:"changed"`
	} `json:"payload"`
}

// setBlockerLinks makes key blocked by targets, at least one, through a write of the whole
// blocked_by list.
func setBlockerLinks(t *testing.T, handler http.Handler, key string, targets ...string) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"blocked_by": targets}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("make %s blocked by %v: status=%d body=%s", key, targets, response.Code, response.Body.String())
	}
}

// sendBlockerChange sends body to PATCH /api/<version>/issues/<key> as alice and answers what
// Dispatch answered, failing the test on any status but 200.
func sendBlockerChange(t *testing.T, handler http.Handler, version, key string, body map[string]any) blockerChangeAnswer {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPatch, "/api/"+version+"/issues/"+key, body, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("PATCH /api/%s/issues/%s %v: status=%d body=%s", version, key, body, response.Code, response.Body.String())
	}
	return decodeBody[blockerChangeAnswer](t, response)
}

// blockerEventsAfter is each event on the issue key after its sequence seq, oldest first.
func blockerEventsAfter(t *testing.T, handler http.Handler, key string, seq int) []blockerEvent {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, fmt.Sprintf("/api/v1/issues/%s/events?after=%d", key, seq), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the events of %s after %d: status=%d body=%s", key, seq, response.Code, response.Body.String())
	}
	return decodeBody[[]blockerEvent](t, response)
}

// requireBlockerChange fails the test unless answer holds links, in any order, and a
// needs_change whose added and removed are lists, never null, that hold added and removed in
// sorted order.
func requireBlockerChange(t *testing.T, what string, answer blockerChangeAnswer, links, added, removed []string) {
	t.Helper()
	if !sameBlockerKeys(answer.BlockedBy, links) || answer.Needs == nil || !sameBlockerKeys(*answer.Needs, links) {
		t.Errorf("%s answered needs %v and blocked_by %v, want both %v", what, answer.Needs, answer.BlockedBy, links)
	}
	if len(answer.NeedsChange) == 0 {
		t.Errorf("%s answered no needs_change", what)
		return
	}
	var change struct {
		Added   *[]string `json:"added"`
		Removed *[]string `json:"removed"`
	}
	if err := json.Unmarshal(answer.NeedsChange, &change); err != nil {
		t.Fatalf("%s: decode needs_change %s: %v", what, answer.NeedsChange, err)
	}
	for _, list := range []struct {
		name string
		got  *[]string
		want []string
	}{{"added", change.Added, added}, {"removed", change.Removed, removed}} {
		if want := slices.Sorted(slices.Values(list.want)); list.got == nil || !slices.Equal(*list.got, want) {
			t.Errorf("%s answered needs_change %s, want %s to be the list %v", what, answer.NeedsChange, list.name, want)
		}
	}
}

// requireOneBlockerEvent fails the test unless the events on key after seq are one issue.updated
// that holds links, the issue's whole list after the write, and names blocked_by in changed.
func requireOneBlockerEvent(t *testing.T, handler http.Handler, key string, seq int, links []string) {
	t.Helper()
	events := blockerEventsAfter(t, handler, key, seq)
	if len(events) != 1 || events[0].Type != "issue.updated" {
		t.Fatalf("the events on %s after %d are %+v, want one issue.updated", key, seq, events)
	}
	if payload := events[0].Payload; !sameBlockerKeys(payload.BlockedBy, links) || payload.Needs == nil || !sameBlockerKeys(*payload.Needs, links) || !slices.Contains(payload.Changed, "blocked_by") {
		t.Errorf("the issue.updated on %s holds needs %v, blocked_by %v and changed %v, want both lists %v and blocked_by in changed",
			key, payload.Needs, payload.BlockedBy, payload.Changed, links)
	}
}

// sameBlockerKeys reports whether got and want hold the same keys, in any order.
func sameBlockerKeys(got, want []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want)))
}

// blockerKeysApart is how many keys one of before and after holds and the other does not.
func blockerKeysApart(before, after []string) int {
	apart := 0
	for _, key := range before {
		if !slices.Contains(after, key) {
			apart++
		}
	}
	for _, key := range after {
		if !slices.Contains(before, key) {
			apart++
		}
	}
	return apart
}
