//go:build !race

package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/prioritystore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/prioritystore/prioritytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// TestThePrioritiesReadAnswersAsTheMergeBaseAnswersAfterEachWrite holds the read's answers to the
// walk's: before and after each of the read's writers, on one database, the two forms of
// /api/v1/priorities answer the same bytes over the stored membership and its fields
// (priorityReadQuery, prioritySummaryQuery) as the walk, which reads the base tables alone
// (walkedPrioritiesBytes); each part of the answer of the two forms of /api/v2/priorities holds the
// bytes of the same part of /api/v1's, and a key of it that is neither such a part nor paging fails
// (v2PartsDiffering); every count the four answer equals the one prioritytest computes in Go from
// the base tables; and priority_members holds exactly the rows prioritytest.ExpectedMembers computes
// from them (prioritytest.CheckMembers).
//
// It runs on the small fixture the routes write, and on a clone of the corpus of production's counts
// where DISPATCH_PRIORITIES_HEAVY=1.
//
// Negative control: issues_priority_members_fields (store migration 20261206010100) without its
// write of status leaves the moved issue's rows with the status it had, and the row status fails,
// naming the bytes and the counts that differ and the rows CheckMembers finds differing.
//
// The row event-pair-behind appends an event in SQL as a process of the release before
// 20261125143901 appends one during a roll or after a rollback
// (appendLeavingThePairBehind): it advances last_seq and leaves the issue's
// newest-event pair, and its rows', naming the event before. The stored read then dates each
// priority the issue advances by its probe of the event of last_seq, as the walk does from the
// issues row. Negative control: a stored read that takes each row's last_event_at wherever
// last_seq > 0 answers the time of the event before, and that row fails first, naming the
// newest_event_at where its answer differs from the walk's.
func TestThePrioritiesReadAnswersAsTheMergeBaseAnswersAfterEachWrite(t *testing.T) {
	t.Parallel()
	t.Run("small", func(t *testing.T) {
		handler, database := newTestHandlerWithStore(t)
		seedSmallPriorityWriteFixture(t, handler, database)
		checkPriorityWrites(t, handler, database, true)
	})
	if os.Getenv("DISPATCH_PRIORITIES_HEAVY") == "1" {
		t.Run("corpus", func(t *testing.T) {
			requireHeavyPrioritiesFixture(t, "a clone of the corpus of production's counts")
			corpus := seedPrioritiesReadCorpus(t)
			t.Log(corpus.census)
			corpus.census.hold(t)
			handler, _, _ := newTestServer(t, testServerOptions{store: corpus.database, identity: headerIdentity(corpus.database)})
			checkPriorityWrites(t, handler, corpus.database, false)
		})
	}
}

func seedSmallPriorityWriteFixture(t *testing.T, handler http.Handler, database *store.Store) {
	t.Helper()
	createTestProject(t, handler, "CORE", "SIDE")
	ids := []string{"compiler", "delivery", "editor", "runner", "storage", "retired"}
	for _, id := range ids {
		createTestPriority(t, handler, map[string]any{"id": id, "title": id, "description": "# Why\n\nWork for " + id + "."}, "alice")
	}
	root := seedPriorityIssue(t, handler, "CORE", "Compiler root", "in_progress", "", ids[:1])
	child := seedPriorityIssue(t, handler, "CORE", "Compiler child", "todo", root, ids[:1])
	seedPriorityIssue(t, handler, "CORE", "Compiler next step", "in_progress", child, nil)
	seedPriorityIssue(t, handler, "CORE", "Compiler finished recently", "done", root, nil)
	for _, item := range []struct{ project, title, status, id string }{
		{"SIDE", "Delivery root", "testing", "delivery"},
		{"SIDE", "Editor root", "retro", "editor"},
		{"CORE", "Runner root", "icebox", "runner"},
		{"CORE", "Storage root", "backlog", "storage"},
		{"CORE", "Retired root", "in_progress", "retired"},
	} {
		seedPriorityIssue(t, handler, item.project, item.title, item.status, "", []string{item.id})
	}
	seedPriorityIssue(t, handler, "CORE", "Compiler in review", "needs_review", root, nil)
	old, longAgo := seedPriorityIssue(t, handler, "CORE", "Compiler finished long ago", "", "", nil), time.Now().Add(-9*24*time.Hour)
	ageSeededIssue(t, database, old, longAgo)
	mustPriorityWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+old, map[string]any{"parent": root}, http.StatusOK)
	moveTestIssue(t, handler, old, "done", "alice")
	ageSeededIssue(t, database, old, longAgo)
	mustPriorityWrite(t, handler, http.MethodPost, "/api/v1/issues/"+child+"/claim", map[string]any{}, http.StatusOK)
	mustPriorityWrite(t, handler, http.MethodPost, "/api/v1/issues/"+child+"/asks", map[string]any{"question": "Which compiler?"}, http.StatusCreated)
	mustPriorityWrite(t, handler, http.MethodDelete, "/api/v1/priorities/retired", nil, http.StatusNoContent)
	seedPriorityIssue(t, handler, "CORE", "Unplaced in-flight leaf", "in_progress", "", nil)
	independent := seedPriorityIssue(t, handler, "CORE", "Unplaced subtree root", "triage", "", nil)
	seedPriorityIssue(t, handler, "CORE", "Unplaced subtree child", "todo", independent, nil)
	parent := seedPriorityIssue(t, handler, "CORE", "Depth boundary root", "todo", "", nil)
	for depth := 1; depth <= 32; depth++ {
		parent = seedPriorityIssue(t, handler, "CORE", fmt.Sprintf("Depth boundary issue %d", depth), "", parent, nil)
	}
}

func checkPriorityWrites(t *testing.T, handler http.Handler, database *store.Store, small bool) {
	t.Helper()
	trace := &speedTrace{}
	reader, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, tracer: trace, identity: headerIdentity(database)})
	var raw prioritytest.RawRows
	var members []prioritytest.Member
	check := func(t *testing.T) {
		t.Helper()
		raw = prioritytest.ReadRawRows(t, database.Pool)
		members = prioritytest.ExpectedMembers(raw)
		comparePriorityWriteReads(t, database, reader, trace, prioritytest.ExpectedWork(raw, members, time.Now()))
		prioritytest.CheckMembers(t, database.Pool, members)
	}
	t.Run("fixture", check)
	target := prioritytest.PickWriteTargets(t, database.Pool, raw, members)
	if small && target.ChainDepth != 32 {
		t.Fatalf("small fixture's longest chain has %d links, want 32", target.ChainDepth)
	}
	patch := func(t *testing.T, key, field string, value any) {
		t.Helper()
		mustPriorityWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{field: value}, http.StatusOK)
	}
	create := func(t *testing.T, title, field string, value any) string {
		t.Helper()
		return createAdvancingIssue(t, handler, map[string]any{
			"project": target.Project, "title": title, "force": true, field: value,
		}, "alice").Key
	}
	var askID, newOrigin string
	for _, row := range []struct {
		name  string
		write func(*testing.T)
	}{
		{"parent-set", func(t *testing.T) { patch(t, target.Unplaced, "parent", target.Member) }},
		{"parent-moved", func(t *testing.T) { patch(t, target.Moving, "parent", target.NewParent) }},
		{"parent-cleared", func(t *testing.T) { patch(t, target.Unplaced, "parent", nil) }},
		{"status", func(t *testing.T) { patch(t, target.Member, "status", "icebox") }},
		{"close", func(t *testing.T) { patch(t, target.Member, "status", "done") }},
		{"reopen", func(t *testing.T) { patch(t, target.Member, "status", "in_progress") }},
		{"advance", func(t *testing.T) { patch(t, target.Subtree, "advances", []string{target.Priority}) }},
		{"retract", func(t *testing.T) { patch(t, target.Subtree, "advances", []string{}) }},
		{"advance-on-create", func(t *testing.T) { newOrigin = create(t, "New own relation", "advances", []string{target.Priority}) }},
		{"create-under-member", func(t *testing.T) { create(t, "New inherited relation", "parent", newOrigin) }},
		{"claim", func(t *testing.T) {
			mustPriorityWrite(t, handler, http.MethodPost, "/api/v1/issues/"+target.Member+"/claim", map[string]any{}, http.StatusOK)
		}},
		{"release", func(t *testing.T) {
			mustPriorityWrite(t, handler, http.MethodDelete, "/api/v1/issues/"+target.Member+"/claim", nil, http.StatusOK)
		}},
		{"ask-open", func(t *testing.T) {
			response := mustPriorityWrite(t, handler, http.MethodPost, "/api/v1/issues/"+target.Member+"/asks",
				map[string]any{"question": "Which revision should we ship?"}, http.StatusCreated)
			askID = decodeBody[model.Ask](t, response).ID
		}},
		{"ask-answer", func(t *testing.T) {
			mustPriorityWrite(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{"text": "Ship the latest revision.", "expected_edited_at": nil}, http.StatusOK)
		}},
		{"event", func(t *testing.T) {
			mustPriorityWrite(t, handler, http.MethodPost, "/api/v1/issues/"+target.Member+"/comments", map[string]any{"body": "The revision is ready."}, http.StatusCreated)
		}},
		{"event-pair-behind", func(t *testing.T) {
			behind := appendLeavingThePairBehind(t, database.Pool, target.Member, "the fixture")
			t.Logf("%d rows of priority_members of %s hold their newest-event pair behind their last_seq", behind, target.Member)
		}},
		{"priority-gone", func(t *testing.T) {
			mustPriorityWrite(t, handler, http.MethodDelete, "/api/v1/priorities/"+target.Priority, nil, http.StatusNoContent)
		}},
		{"priority-live", func(t *testing.T) {
			ctx := t.Context()
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if err := prioritystore.SetState(ctx, tx, target.Priority, prioritystore.StateLive, model.Actor{Kind: "user", ID: "alice"}, time.Now()); err != nil {
				t.Fatalf("restore priority %s: %v", target.Priority, err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit the restore of %s: %v", target.Priority, err)
			}
		}},
		{"parked-origin", func(t *testing.T) { patch(t, newOrigin, "status", "backlog") }},
		{"chain-at-cap", func(t *testing.T) {
			t.Logf("state a new relation at the root of a chain of %d links", target.ChainDepth)
			patch(t, target.ChainRoot, "advances", target.ChainAdvances)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			row.write(t)
			check(t)
		})
	}
}

func comparePriorityWriteReads(t *testing.T, database *store.Store, reader http.Handler, trace *speedTrace, want prioritytest.Work) {
	t.Helper()
	bytesMatch, countsMatch := true, true
	v1 := map[bool][]byte{}
	for _, form := range prioritytest.RouteForms {
		got := readStoredPriorities(t, reader, trace, form)
		if form.V2 {
			if differing := v2PartsDiffering(got, v1[form.Summary], form.Summary); len(differing) > 0 {
				t.Errorf("GET %s answers otherwise than /api/v1's same form: %s", form.Target, strings.Join(differing, "; "))
				bytesMatch = false
			}
		} else {
			v1[form.Summary] = got
			if walked := walkedPrioritiesBytes(t, database, []string{}, form.Summary); !bytes.Equal(got, walked) {
				t.Errorf("GET %s answers %d bytes over the stored membership and %d over the walk: %s",
					form.Target, len(got), len(walked), firstJSONDifference(got, walked))
				bytesMatch = false
			}
		}
		if err := prioritytest.CheckReadCounts(got, form.V2, form.Summary, want); err != nil {
			t.Errorf("GET %s counts: %v", form.Target, err)
			countsMatch = false
		}
	}
	if bytesMatch {
		t.Log("both v1 forms: the stored membership answers the walk's bytes; both v2 forms: each part answers v1's bytes")
	}
	if countsMatch {
		t.Log("all four forms: counts match the Go computation")
	}
}

func readStoredPriorities(t *testing.T, reader http.Handler, trace *speedTrace, form prioritytest.RouteForm) []byte {
	t.Helper()
	trace.take()
	response := listRead(t, reader, form.Target, listReadOptions{counted: true})
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%.300s", form.Target, response.Code, response.Body.String())
	}
	statements, _ := trace.take()
	if len(statements) == 0 || statements[len(statements)-1].sql != storedPrioritiesText(form.Summary) {
		t.Fatalf("read %s did not end with its statement over the stored membership, of the %d the trace saw", form.Target, len(statements))
	}
	return response.Body.Bytes()
}

func v2PartsDiffering(v2, v1 []byte, summary bool) []string {
	var got, want map[string]json.RawMessage
	if err := json.Unmarshal(v2, &got); err != nil {
		return []string{fmt.Sprintf("decode the v2 answer: %v", err)}
	}
	if err := json.Unmarshal(v1, &want); err != nil {
		return []string{fmt.Sprintf("decode the v1 answer: %v", err)}
	}
	var differing []string
	same := func(path string, got, want json.RawMessage) {
		if !bytes.Equal(got, want) {
			differing = append(differing, fmt.Sprintf("%s holds %.200s, want %.200s", path, got, want))
		}
	}
	same("items", got["items"], want["priorities"])
	same("empty", got["empty"], want["empty"])
	for _, fault := range []string{"work_under_no_priority", "priority_work_parked"} {
		var gotParts, wantParts map[string]json.RawMessage
		if err := json.Unmarshal(got[fault], &gotParts); err != nil {
			differing = append(differing, fmt.Sprintf("decode %s of v2: %v", fault, err))
			continue
		}
		if err := json.Unmarshal(want[fault], &wantParts); err != nil {
			differing = append(differing, fmt.Sprintf("decode %s of v1: %v", fault, err))
			continue
		}
		compared := map[string]json.RawMessage{"count": nil}
		maps.Copy(compared, gotParts)
		if !summary {
			maps.Copy(compared, wantParts)
		}
		for _, part := range slices.Sorted(maps.Keys(compared)) {
			same(fault+"."+part, gotParts[part], wantParts[part])
		}
	}
	for _, key := range slices.Sorted(maps.Keys(got)) {
		switch key {
		case "items", "empty", "work_under_no_priority", "priority_work_parked", "total", "limit", "offset":
		default:
			differing = append(differing, fmt.Sprintf("%s is a key this comparison does not know", key))
		}
	}
	return differing
}

func firstJSONDifference(got, want []byte) string {
	var a, b any
	if err := json.Unmarshal(got, &a); err != nil {
		return fmt.Sprintf("the answer is not JSON: %v", err)
	}
	if err := json.Unmarshal(want, &b); err != nil {
		return fmt.Sprintf("the expected answer is not JSON: %v", err)
	}
	path, at, wanted := jsonDifference("$", a, b)
	if path == "" {
		return "the two answers hold the same values in other bytes"
	}
	describe := func(value any) string {
		encoded, _ := json.Marshal(value)
		return fmt.Sprintf("%.200s", encoded)
	}
	return fmt.Sprintf("%s (the server answers %s, want %s)", path, describe(at), describe(wanted))
}

func jsonDifference(path string, a, b any) (string, any, any) {
	switch wanted := b.(type) {
	case map[string]any:
		got, isObject := a.(map[string]any)
		if !isObject {
			return path, a, b
		}
		keys := make([]string, 0, len(wanted)+len(got))
		for key := range wanted {
			keys = append(keys, key)
		}
		for key := range got {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		for _, key := range slices.Compact(keys) {
			if differs, at, want := jsonDifference(path+"."+key, got[key], wanted[key]); differs != "" {
				return differs, at, want
			}
		}
	case []any:
		got, isList := a.([]any)
		if !isList {
			return path, a, b
		}
		for index := range min(len(got), len(wanted)) {
			if differs, at, want := jsonDifference(fmt.Sprintf("%s[%d]", path, index), got[index], wanted[index]); differs != "" {
				return differs, at, want
			}
		}
		if len(got) != len(wanted) {
			return fmt.Sprintf("%s[%d]", path, min(len(got), len(wanted))), len(got), len(wanted)
		}
	default:
		if !reflect.DeepEqual(a, b) {
			return path, a, b
		}
	}
	return "", nil, nil
}

func appendLeavingThePairBehind(t testing.TB, q store.Queryer, issue, what string) int {
	t.Helper()
	ctx := t.Context()
	var seq int
	if err := q.QueryRow(ctx, `
		with appended as (
			insert into events (issue_key, seq, type, actor, payload, notify, published_at, created_at)
			select i.key, i.last_seq + 1, 'comment.created', i.created_by, '{}'::jsonb, false, clock_timestamp(), clock_timestamp()
			from issues i
			where i.key = $1
			returning issue_key, seq
		)
		update issues i set last_seq = appended.seq
		from appended
		where i.key = appended.issue_key
		returning i.last_seq`, issue).Scan(&seq); err != nil {
		t.Fatalf("append an event to %s in %s that leaves its newest-event pair behind: %v", issue, what, err)
	}
	var behind int
	if err := q.QueryRow(ctx, `select count(*) from priority_members
		where issue_key = $1 and last_seq > 0 and last_event_at_seq is distinct from last_seq`, issue).Scan(&behind); err != nil {
		t.Fatalf("count the rows of %s in %s whose newest-event pair is behind their last_seq: %v", issue, what, err)
	}
	if behind == 0 {
		t.Fatalf("no row of priority_members of %s in %s holds its newest-event pair behind its last_seq after the append of seq %d, so a read probes no event", issue, what, seq)
	}
	return behind
}
