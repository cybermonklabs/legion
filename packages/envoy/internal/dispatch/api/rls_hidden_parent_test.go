package api

// rls_hidden_parent_test.go holds the rows in which no field that names an issue the server
// checked or derived names one its reader does not see, in any answer, and a write of such a
// reader keeps the parent and the blockers it does not see. The world is filed by alice while
// every project is public:
//
//   - PRIV-1 has priority 1 and the repository acme/secret;
//   - PUBA-1 has priority 2 and an attachment that touches no component;
//   - PUBA-2 is PRIV-1's child, PUBA-3 PUBA-1's;
//   - PUBA-4 is blocked by PRIV-1 and PUBA-1;
//   - PUBA-5 is filed alone, PUBA-6 under PRIV-1, and PUBA-5 then moved under PUBA-6: a visible
//     parent under a hidden grandparent;
//   - PUBA-1 is then blocked by PRIV-1, and PRIV-2 filed under PUBA-1.
//
// Then PRIV turns private, alice its owner, and bob sees PUBA alone. An event bob writes records
// what the owner reads (rls_event_record_test.go), so alice's feeds give what the
// owner's read of each stored payload gives, the keys bob does not see included.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// hiddenParentWorld is one row's server over a database of its own, the world above filed on it,
// and served, the server, which a row reads at a past time waits on.
type hiddenParentWorld struct {
	handler  http.Handler
	database *store.Store
	served   *server
}

// hiddenParentRow is what a row reads of an issue an answer carries.
type hiddenParentRow struct {
	Key              string   `json:"key"`
	Parent           *string  `json:"parent"`
	PriorityFrom     *string  `json:"priority_from"`
	ResolvedPriority *int     `json:"resolved_priority"`
	ResolvedRepo     *string  `json:"resolved_repo"`
	BlockedBy        []string `json:"blocked_by"`
	Needs            []string `json:"needs"`
	Components       struct {
		InheritedFrom *string `json:"inherited_from"`
	} `json:"components"`
}

// newHiddenParentWorld files the world, and makes PRIV private where private is set.
func newHiddenParentWorld(t *testing.T, private bool) hiddenParentWorld {
	t.Helper()
	return newHiddenParentWorldThen(t, private, nil)
}

// newHiddenParentWorldThen is newHiddenParentWorld with then run on the world once it is filed,
// while every project is still public: a row that needs more of the world files it there.
func newHiddenParentWorldThen(t *testing.T, private bool, then func(hiddenParentWorld)) hiddenParentWorld {
	t.Helper()
	database := storetest.Open(t)
	handler, _, deps, served := newRegisteredTestServer(t, testServerOptions{store: database, identity: headerIdentity(database)})
	w := hiddenParentWorld{handler: handler, database: database, served: served}
	w.file(t)
	if then != nil {
		then(w)
	}
	if private {
		makeRLSPrivate(t, database, deps.Events, "PRIV")
	}
	return w
}

// file files the world above on w's server, as alice, while every project is public.
func (w hiddenParentWorld) file(t *testing.T) {
	t.Helper()
	for _, project := range []string{"PUBA", "PRIV"} {
		w.ok(t, "alice", http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": "The " + project + " project"}, http.StatusCreated)
	}
	keys := []string{
		w.fileIssue(t, "PRIV", "The secret parent", map[string]any{"priority": 1, "repo": "acme/secret"}),
		w.fileIssue(t, "PUBA", "The public parent", map[string]any{"priority": 2}),
		w.fileIssue(t, "PUBA", "The child of the secret parent", map[string]any{"parent": "PRIV-1"}),
		w.fileIssue(t, "PUBA", "The child of the public parent", map[string]any{"parent": "PUBA-1"}),
		w.fileIssue(t, "PUBA", "The issue blocked by both parents", map[string]any{"blocked_by": []string{"PRIV-1", "PUBA-1"}}),
		w.fileIssue(t, "PUBA", "The grandchild of the secret parent", nil),
		w.fileIssue(t, "PUBA", "The public child of the secret parent", map[string]any{"parent": "PRIV-1"}),
	}
	if want := []string{"PRIV-1", "PUBA-1", "PUBA-2", "PUBA-3", "PUBA-4", "PUBA-5", "PUBA-6"}; !slices.Equal(keys, want) {
		t.Fatalf("filed %v, want %v", keys, want)
	}
	w.ok(t, "alice", http.MethodPatch, "/api/v1/issues/PUBA-1", map[string]any{"components": map[string]any{"mode": "none", "reason": "process"}}, http.StatusOK)
	w.ok(t, "alice", http.MethodPatch, "/api/v1/issues/PUBA-5", map[string]any{"parent": "PUBA-6"}, http.StatusOK)
	w.ok(t, "alice", http.MethodPatch, "/api/v1/issues/PUBA-1", map[string]any{"blocked_by": []string{"PRIV-1"}}, http.StatusOK)
	if key := w.fileIssue(t, "PRIV", "The secret child of the public parent", map[string]any{"parent": "PUBA-1"}); key != "PRIV-2" {
		t.Fatalf("filed %s, want PRIV-2", key)
	}
}

// fileIssue is alice's create of an issue of project titled title, with fields beside, answering
// its key.
func (w hiddenParentWorld) fileIssue(t *testing.T, project, title string, fields map[string]any) string {
	t.Helper()
	body := map[string]any{"project": project, "title": title, "force": true}
	for name, value := range fields {
		body[name] = value
	}
	return createdIssue(t, "file "+title, w.send(t, "alice", http.MethodPost, "/api/v1/issues", body)).Key
}

// send is login's request.
func (w hiddenParentWorld) send(t *testing.T, login, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, w.handler, method, target, body, login)
}

// ok is login's request, failing t unless it answers want.
func (w hiddenParentWorld) ok(t *testing.T, login, method, target string, body any, want int) *httptest.ResponseRecorder {
	t.Helper()
	response := w.send(t, login, method, target, body)
	if response.Code != want {
		t.Fatalf("%s's %s %s: status=%d body=%s, want %d", login, method, target, response.Code, cutBody(response.Body.String()), want)
	}
	return response
}

// rows is each issue the answer to target carries, by key: a listing's rows, /api/v2's in its
// page, or the one issue of a single read.
func (w hiddenParentWorld) rows(t *testing.T, login, target string) (map[string]hiddenParentRow, string) {
	t.Helper()
	response := w.ok(t, login, http.MethodGet, target, nil, http.StatusOK)
	body := response.Body.Bytes()
	var rows []hiddenParentRow
	switch {
	case strings.HasPrefix(target, "/api/v2/issues?"):
		var page struct {
			Items []hiddenParentRow `json:"items"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			t.Fatalf("decode %s: %v", target, err)
		}
		rows = page.Items
	case strings.Contains(target, "?"):
		if err := json.Unmarshal(body, &rows); err != nil {
			t.Fatalf("decode %s: %v", target, err)
		}
	default:
		var row hiddenParentRow
		if err := json.Unmarshal(body, &row); err != nil {
			t.Fatalf("decode %s: %v", target, err)
		}
		rows = []hiddenParentRow{row}
	}
	byKey := map[string]hiddenParentRow{}
	for _, row := range rows {
		byKey[row.Key] = row
	}
	return byKey, string(body)
}

// storedParent is key's parent as the owner reads it, "" for none.
func (w hiddenParentWorld) storedParent(t *testing.T, key string) string {
	t.Helper()
	var parent string
	if err := w.database.Pool.QueryRow(context.Background(), `select coalesce(parent_key, '') from issues where key = $1`, key).Scan(&parent); err != nil {
		t.Fatalf("read %s's parent: %v", key, err)
	}
	return parent
}

// storedBlockers is the issues key's stored blocked_by names, as the owner reads them, sorted.
func (w hiddenParentWorld) storedBlockers(t *testing.T, key string) []string {
	t.Helper()
	var targets []string
	if err := w.database.Pool.QueryRow(context.Background(), `
		select coalesce(array_agg(target_key order by target_key), '{}') from issue_links where issue_key = $1 and kind = 'blocked_by'
	`, key).Scan(&targets); err != nil {
		t.Fatalf("read %s's blockers: %v", key, err)
	}
	return targets
}

// lastEvent is the newest event's id, as the owner reads it.
func (w hiddenParentWorld) lastEvent(t *testing.T) int64 {
	t.Helper()
	var id int64
	if err := w.database.Pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from events`).Scan(&id); err != nil {
		t.Fatalf("read the newest event: %v", err)
	}
	return id
}

// keyOf is value, or "" for nil.
func keyOf(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// priorityOf is value as P<n>, or "" for nil.
func priorityOf(value *int) string {
	if value == nil {
		return ""
	}
	return fmt.Sprintf("P%d", *value)
}

// TestAHiddenParentAndBlockerAreNamedInNoAnswer: bob's v1 and v2
// listings and single reads give PUBA-2's parent as null, and alice's as PRIV-1; bob's priority,
// repository and component owner are what the walk under his viewer gives (PUBA-2 and PUBA-5
// resolve no priority, PUBA-3 resolves 2 from PUBA-1 and inherits its attachment from PUBA-1); his
// event feeds of PUBA-1, PUBA-2, PUBA-5 and PUBA-6, on /api/v1 and /api/v2, and every answer below
// hold the string PRIV- nowhere in their whole body, while alice's feeds hold PRIV-1; his ?parent=
// of PRIV-1 answers what ?parent= of a key no issue holds answers; his read of PUBA-2's graph
// edges names no PRIV- key; and his status change of PUBA-5 with include_parent, which moves
// PUBA-6 whose parent he does not see, answers no PRIV- key. alice's v1 and v2 feeds of PUBA-5 and
// PUBA-6 then give each event's payload as the owner reads it stored, and the issue.updated that
// bob's status change appended on each records the priority P1 from PRIV-1, which he does not see.
//
// A server that names those keys fails it this way: bob's reads give PUBA-2 "parent":"PRIV-1",
// his feeds hold PRIV-1 in parent, ancestors, priority_from, blocked_by, references_changed and
// child.added's child_key, his ?parent=PRIV-1 lists PUBA-2 and PUBA-6, the graph read names
// PRIV-1 as PUBA-2's node parent, and the status change's entry of PUBA-6 names parent PRIV-1.
// Without server.ownerIssueRead, bob's status change records null priority fields on PUBA-5 and
// PUBA-6.
func TestAHiddenParentAndBlockerAreNamedInNoAnswer(t *testing.T) {
	t.Parallel()
	w := newHiddenParentWorld(t, true)
	noPrivateKey := func(what, body string) {
		t.Helper()
		if strings.Contains(body, "PRIV-") {
			t.Errorf("bob's %s names a PRIV- key: %s", what, cutBody(body))
		}
	}
	for _, target := range []string{"/api/v1/issues?project=PUBA", "/api/v2/issues?project=PUBA", "/api/v1/issues/PUBA-2", "/api/v2/issues/PUBA-2"} {
		bob, body := w.rows(t, "bob", target)
		noPrivateKey(target, body)
		if row, held := bob["PUBA-2"]; !held || row.Parent != nil {
			t.Errorf("bob's %s gives PUBA-2 the parent %q (held %t), want null", target, keyOf(row.Parent), held)
		}
		if row := bob["PUBA-2"]; row.PriorityFrom != nil || row.ResolvedPriority != nil || row.ResolvedRepo != nil {
			t.Errorf("bob's %s gives PUBA-2 priority %s from %q and repository %q, want none of them", target,
				priorityOf(row.ResolvedPriority), keyOf(row.PriorityFrom), keyOf(row.ResolvedRepo))
		}
		alice, _ := w.rows(t, "alice", target)
		if row := alice["PUBA-2"]; keyOf(row.Parent) != "PRIV-1" || keyOf(row.PriorityFrom) != "PRIV-1" || priorityOf(row.ResolvedPriority) != "P1" {
			t.Errorf("alice's %s gives PUBA-2 the parent %q and priority %s from %q, want PRIV-1 and P1 from PRIV-1", target,
				keyOf(row.Parent), priorityOf(row.ResolvedPriority), keyOf(row.PriorityFrom))
		}
		if !strings.Contains(target, "?") {
			continue
		}
		if row := bob["PUBA-3"]; priorityOf(row.ResolvedPriority) != "P2" || keyOf(row.PriorityFrom) != "PUBA-1" || keyOf(row.Components.InheritedFrom) != "PUBA-1" {
			t.Errorf("bob's %s gives PUBA-3 priority %s from %q and components from %q, want P2 from PUBA-1 and components from PUBA-1", target,
				priorityOf(row.ResolvedPriority), keyOf(row.PriorityFrom), keyOf(row.Components.InheritedFrom))
		}
		if row := bob["PUBA-5"]; keyOf(row.Parent) != "PUBA-6" || row.PriorityFrom != nil || row.ResolvedPriority != nil {
			t.Errorf("bob's %s gives PUBA-5 the parent %q and priority %s from %q, want PUBA-6 and none", target,
				keyOf(row.Parent), priorityOf(row.ResolvedPriority), keyOf(row.PriorityFrom))
		}
		if row := bob["PUBA-4"]; !slices.Equal(row.BlockedBy, []string{"PUBA-1"}) {
			t.Errorf("bob's %s gives PUBA-4 blocked_by %v, want [PUBA-1]", target, row.BlockedBy)
		}
		if row := bob["PUBA-4"]; !slices.Equal(row.Needs, []string{"PUBA-1"}) {
			t.Errorf("bob's %s gives PUBA-4 needs %v, want [PUBA-1]", target, row.Needs)
		}
		if row := alice["PUBA-4"]; !slices.Equal(row.BlockedBy, []string{"PRIV-1", "PUBA-1"}) {
			t.Errorf("alice's %s gives PUBA-4 blocked_by %v, want [PRIV-1 PUBA-1]", target, row.BlockedBy)
		}
		if row := alice["PUBA-4"]; !slices.Equal(row.Needs, []string{"PRIV-1", "PUBA-1"}) {
			t.Errorf("alice's %s gives PUBA-4 needs %v, want [PRIV-1 PUBA-1]", target, row.Needs)
		}
		if row := alice["PUBA-5"]; keyOf(row.PriorityFrom) != "PRIV-1" {
			t.Errorf("alice's %s gives PUBA-5 its priority from %q, want PRIV-1", target, keyOf(row.PriorityFrom))
		}
	}

	for _, key := range []string{"PUBA-1", "PUBA-2", "PUBA-5", "PUBA-6"} {
		for _, version := range []string{"v1", "v2"} {
			target := "/api/" + version + "/issues/" + key + "/events"
			bob := w.ok(t, "bob", http.MethodGet, target, nil, http.StatusOK).Body.String()
			noPrivateKey(target, bob)
			if !strings.Contains(bob, `"issue.created"`) {
				t.Errorf("bob's %s holds no issue.created, so its search proves nothing: %s", target, cutBody(bob))
			}
			if alice := w.ok(t, "alice", http.MethodGet, target, nil, http.StatusOK).Body.String(); !strings.Contains(alice, "PRIV-1") {
				t.Errorf("alice's %s names PRIV-1 nowhere, want her feed as stored: %s", target, cutBody(alice))
			}
		}
	}

	for _, version := range []string{"v1", "v2"} {
		hidden := w.ok(t, "bob", http.MethodGet, "/api/"+version+"/issues?parent=PRIV-1", nil, http.StatusOK).Body.String()
		missing := w.ok(t, "bob", http.MethodGet, "/api/"+version+"/issues?parent=NOPE-1", nil, http.StatusOK).Body.String()
		if hidden != missing {
			t.Errorf("bob's %s ?parent=PRIV-1 answers %s, want what ?parent=NOPE-1 answers: %s", version, cutBody(hidden), cutBody(missing))
		}
		alice, _ := w.rows(t, "alice", "/api/"+version+"/issues?parent=PRIV-1")
		if _, held := alice["PUBA-2"]; !held {
			t.Errorf("alice's %s ?parent=PRIV-1 lists %v, want PUBA-2 among them", version, alice)
		}
	}

	graph := w.ok(t, "bob", http.MethodGet, "/api/v2/references?from=dispatch://PUBA-2", nil, http.StatusOK).Body.String()
	noPrivateKey("read of PUBA-2's graph edges", graph)
	if alice := w.ok(t, "alice", http.MethodGet, "/api/v2/references?from=dispatch://PUBA-2", nil, http.StatusOK).Body.String(); !strings.Contains(alice, "PRIV-1") {
		t.Errorf("alice's read of PUBA-2's graph edges names PRIV-1 nowhere: %s", cutBody(alice))
	}

	changed := w.ok(t, "bob", http.MethodPost, "/api/v1/issues/PUBA-5/status-change", map[string]any{"status": "in_progress", "include_parent": true}, http.StatusOK).Body.String()
	noPrivateKey("status change of PUBA-5 with include_parent", changed)
	if !strings.Contains(changed, `"PUBA-6"`) {
		t.Errorf("bob's status change of PUBA-5 names no entry of PUBA-6, so its search proves nothing: %s", cutBody(changed))
	}
	feed := w.ok(t, "bob", http.MethodGet, "/api/v2/issues/PUBA-6/events", nil, http.StatusOK).Body.String()
	noPrivateKey("v2 feed of PUBA-6 after the status change", feed)
	for _, key := range []string{"PUBA-5", "PUBA-6"} {
		for _, version := range []string{"v1", "v2"} {
			w.requireFeedIsTheRecord(t, "alice", version, key)
		}
		stored := w.newestRecord(t, key, "issue.updated")
		if stored.actor != "bob" || keyOf(stored.record.PriorityFrom) != "PRIV-1" || priorityOf(stored.record.ResolvedPriority) != "P1" {
			t.Errorf("the newest issue.updated of %s, event %d by %q, records priority %s from %q, want bob's status change recording P1 from PRIV-1, as the owner reads it",
				key, stored.id, stored.actor, priorityOf(stored.record.ResolvedPriority), keyOf(stored.record.PriorityFrom))
		}
	}
}

// TestAWriteOfAReaderWhoDoesNotSeeTheParentKeepsIt: bob's title
// edit of PUBA-2, his v1 PATCH that sends parent null and his v2 PATCH that sends it null each leave
// the stored parent at PRIV-1, which alice still reads, and append no child.removed on PRIV-1 and no
// event whose changed names parent; each answer gives the parent as null. His blocked_by writes of
// [] (v1) and of [PUBA-1] (v2) on PUBA-4 each keep PRIV-1 in the stored list, which alice still
// reads. His v2 PATCH that names PUBA-1, a parent he sees, sets it, as on an issue with no parent.
//
// A server that does not keep the parent fails it this way: the PATCH that sends parent null sets
// PUBA-2's stored parent to null and appends child.removed on PRIV-1; the answers give
// "parent":"PRIV-1". The blocked_by rows hold wherever the delete runs under row security, and fail
// on a build that deletes the hidden link.
func TestAWriteOfAReaderWhoDoesNotSeeTheParentKeepsIt(t *testing.T) {
	t.Parallel()
	w := newHiddenParentWorld(t, true)
	before := w.lastEvent(t)
	for _, write := range []struct {
		method, target string
		body           map[string]any
	}{
		{http.MethodPatch, "/api/v1/issues/PUBA-2", map[string]any{"title": "The child of the secret parent, retitled by bob"}},
		{http.MethodPatch, "/api/v1/issues/PUBA-2", map[string]any{"parent": nil}},
		{http.MethodPatch, "/api/v2/issues/PUBA-2", map[string]any{"parent": nil}},
	} {
		answer := w.ok(t, "bob", write.method, write.target, write.body, http.StatusOK)
		if body := answer.Body.String(); strings.Contains(body, "PRIV-") {
			t.Errorf("bob's %s %s %v answers a PRIV- key: %s", write.method, write.target, write.body, cutBody(body))
		}
		if parent := w.storedParent(t, "PUBA-2"); parent != "PRIV-1" {
			t.Fatalf("after bob's %s %s %v PUBA-2's stored parent is %q, want PRIV-1", write.method, write.target, write.body, parent)
		}
	}
	var removed, parentMoves int
	if err := w.database.Pool.QueryRow(context.Background(), `
		select count(*) filter (where issue_key = 'PRIV-1' and type = 'child.removed'),
		       count(*) filter (where issue_key = 'PUBA-2' and payload->'changed' @> '"parent"'::jsonb)
		from events where id > $1
	`, before).Scan(&removed, &parentMoves); err != nil {
		t.Fatalf("read the events bob's writes appended: %v", err)
	}
	if removed != 0 || parentMoves != 0 {
		t.Errorf("bob's writes appended %d child.removed on PRIV-1 and %d events of PUBA-2 naming a parent change, want none", removed, parentMoves)
	}
	if alice, _ := w.rows(t, "alice", "/api/v1/issues/PUBA-2"); keyOf(alice["PUBA-2"].Parent) != "PRIV-1" {
		t.Errorf("alice reads PUBA-2's parent as %q after bob's writes, want PRIV-1", keyOf(alice["PUBA-2"].Parent))
	}

	w.ok(t, "bob", http.MethodPatch, "/api/v1/issues/PUBA-4", map[string]any{"blocked_by": []string{}}, http.StatusOK)
	if stored := w.storedBlockers(t, "PUBA-4"); !slices.Equal(stored, []string{"PRIV-1"}) {
		t.Errorf("after bob's blocked_by [] PUBA-4 holds %v, want [PRIV-1]", stored)
	}
	w.ok(t, "bob", http.MethodPatch, "/api/v2/issues/PUBA-4", map[string]any{"blocked_by": []string{"PUBA-1"}}, http.StatusOK)
	if stored := w.storedBlockers(t, "PUBA-4"); !slices.Equal(stored, []string{"PRIV-1", "PUBA-1"}) {
		t.Errorf("after bob's blocked_by [PUBA-1] PUBA-4 holds %v, want [PRIV-1 PUBA-1]", stored)
	}
	if alice, _ := w.rows(t, "alice", "/api/v1/issues/PUBA-4"); !slices.Equal(alice["PUBA-4"].BlockedBy, []string{"PRIV-1", "PUBA-1"}) {
		t.Errorf("alice reads PUBA-4 blocked by %v, want [PRIV-1 PUBA-1]", alice["PUBA-4"].BlockedBy)
	}

	moved := w.ok(t, "bob", http.MethodPatch, "/api/v2/issues/PUBA-2", map[string]any{"parent": "PUBA-1"}, http.StatusOK)
	if parent := w.storedParent(t, "PUBA-2"); parent != "PUBA-1" {
		t.Errorf("bob's v2 PATCH naming PUBA-1 left PUBA-2's stored parent %q, want PUBA-1: %s", parent, cutBody(moved.Body.String()))
	}
}

// TestWithEveryProjectPublicAReaderReadsTheParent: with every
// project public nothing is hidden, and bob reads and writes as on main. His reads give PUBA-2 the
// parent PRIV-1 and its priority from PRIV-1, his feed of PUBA-2 is alice's byte for byte, his
// ?parent=PRIV-1 lists PUBA-2, and his PATCH that sends PUBA-6's parent null clears it.
func TestWithEveryProjectPublicAReaderReadsTheParent(t *testing.T) {
	t.Parallel()
	w := newHiddenParentWorld(t, false)
	for _, target := range []string{"/api/v1/issues?project=PUBA", "/api/v2/issues?project=PUBA", "/api/v1/issues/PUBA-2", "/api/v2/issues/PUBA-2"} {
		bob, _ := w.rows(t, "bob", target)
		if row := bob["PUBA-2"]; keyOf(row.Parent) != "PRIV-1" || keyOf(row.PriorityFrom) != "PRIV-1" || priorityOf(row.ResolvedPriority) != "P1" {
			t.Errorf("bob's %s gives PUBA-2 the parent %q and priority %s from %q, want PRIV-1 and P1 from PRIV-1", target,
				keyOf(row.Parent), priorityOf(row.ResolvedPriority), keyOf(row.PriorityFrom))
		}
	}
	for _, version := range []string{"v1", "v2"} {
		target := "/api/" + version + "/issues/PUBA-2/events"
		bob := w.ok(t, "bob", http.MethodGet, target, nil, http.StatusOK).Body.String()
		alice := w.ok(t, "alice", http.MethodGet, target, nil, http.StatusOK).Body.String()
		if bob != alice || !strings.Contains(bob, "PRIV-1") {
			t.Errorf("bob's %s is not alice's, or names no PRIV-1:\n bob   %s\n alice %s", target, cutBody(bob), cutBody(alice))
		}
		listed, _ := w.rows(t, "bob", "/api/"+version+"/issues?parent=PRIV-1")
		if _, held := listed["PUBA-2"]; !held {
			t.Errorf("bob's %s ?parent=PRIV-1 lists %v, want PUBA-2 among them", version, listed)
		}
	}
	w.ok(t, "bob", http.MethodPatch, "/api/v1/issues/PUBA-6", map[string]any{"parent": nil}, http.StatusOK)
	if parent := w.storedParent(t, "PUBA-6"); parent != "" {
		t.Errorf("bob's PATCH sending PUBA-6's parent null left it %q, want none, as on main", parent)
	}
}

// TestALiveEventFrameNamesNoHiddenParent is the live socket's case of the same rule: bob, who
// sees rlsOpen and not rlsHush, subscribes to the event feed, and alice moves rlsOpen's issue under
// rlsHush's. The frame of that issue.updated reaches bob with no key of rlsHush's issue in its
// payload, where alice's own read of the event names it.
//
// A server that names hidden keys fails it with a frame whose payload holds rlsHush's issue in
// parent and ancestors.
func TestALiveEventFrameNamesNoHiddenParent(t *testing.T) {
	t.Parallel()
	w := newSocketWorld(t, socketWorldOptions{})
	client := w.dial(t, rlsMember)
	subscribeEvents(t, client, "e", nil)
	hidden := w.issue[rlsHush]
	marker := "Moved under a hidden parent for bob's feed"
	w.asOK(t, rlsOwner, http.MethodPatch, "/api/v1/issues/"+w.issue[rlsOpen], map[string]any{"parent": hidden, "title": marker}, http.StatusOK)
	read := feedUntil(t, client, "e", marker)
	requireMarker(t, "bob's feed", read)
	last := read.events[len(read.events)-1]
	if strings.Contains(string(last.Payload), hidden) {
		t.Errorf("bob's frame of %s's move names %s, which he does not see: %s", w.issue[rlsOpen], hidden, last.Payload)
	}
	stored := w.asOK(t, rlsOwner, http.MethodGet, "/api/v1/issues/"+w.issue[rlsOpen]+"/events", nil, http.StatusOK).Body.String()
	if !strings.Contains(stored, hidden) {
		t.Errorf("alice's feed of %s names %s nowhere, so the frame's search proves nothing: %s", w.issue[rlsOpen], hidden, cutBody(stored))
	}
}

// TestANonOpenReadersFeedAndIssueReadAgreeOnAdvances holds a non-open reader's feed to her issue read.
// A limited member reads PUBA but no priority_nodes row. Compare her issue read with its event.
// This check changes no production rule.
func TestANonOpenReadersFeedAndIssueReadAgreeOnAdvances(t *testing.T) {
	t.Parallel()
	w := newHiddenParentWorldThen(t, true, func(w hiddenParentWorld) {
		w.ok(t, "alice", http.MethodPost, "/api/v1/priorities", map[string]any{
			"id": "record-goal", "title": "An advance in the event record",
		}, http.StatusCreated)
		w.ok(t, "alice", http.MethodPatch, "/api/v1/issues/PUBA-2", map[string]any{
			"advances": []string{"record-goal"},
		}, http.StatusOK)
		seedPeople(t, w.database, "lena")
		if _, err := w.database.Pool.Exec(t.Context(), `update people set member_kind = 'restricted' where email = 'lena'`); err != nil {
			t.Fatalf("make lena a limited member: %v", err)
		}
		listOnProject(t, w.database, "PUBA", "person", "lena")
	})
	if viewer := personViewer(t, w.database, "lena"); viewer.Open || !viewer.SeesProject("PUBA") {
		t.Fatalf("lena's viewer is %+v, want a non-open viewer that sees PUBA", viewer)
	}
	response := w.ok(t, "lena", http.MethodGet, "/api/v1/issues/PUBA-2", nil, http.StatusOK)
	issue := decodeBody[model.Issue](t, response)
	stored := w.newestRecord(t, "PUBA-2", "issue.updated")
	events, _ := w.feedEvents(t, "lena", feedTarget("v1", "PUBA-2"))
	event, held := events[stored.id]
	if !held {
		t.Fatalf("lena's feed has no event %d, which set PUBA-2's advances", stored.id)
	}
	var payload model.IssueEventPayload
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		t.Fatalf("decode event %d: %v", event.ID, err)
	}
	if !slices.Equal(payload.Advances, issue.Advances) {
		t.Errorf("lena's event %d advances %v, but her issue read advances %v", event.ID, payload.Advances, issue.Advances)
	}
}

// An open viewer keeps the same advances in the issue read and feed, even with a limited member.
func TestAnOpenReadersFeedAndIssueReadKeepAdvances(t *testing.T) {
	t.Parallel()
	w := newHiddenParentWorldThen(t, true, func(w hiddenParentWorld) {
		w.ok(t, "alice", http.MethodPost, "/api/v1/priorities", map[string]any{
			"id": "record-goal", "title": "An advance in the event record",
		}, http.StatusCreated)
		w.ok(t, "alice", http.MethodPatch, "/api/v1/issues/PUBA-2", map[string]any{
			"advances": []string{"record-goal"},
		}, http.StatusOK)
		seedPeople(t, w.database, "lena")
		if _, err := w.database.Pool.Exec(t.Context(), `update people set member_kind = 'restricted' where email = 'lena'`); err != nil {
			t.Fatalf("make lena a limited member: %v", err)
		}
		listOnProject(t, w.database, "PUBA", "person", "lena")
	})
	want := []model.IssueAdvance{{ID: "record-goal"}}
	stored := w.newestRecord(t, "PUBA-2", "issue.updated")
	for _, person := range []string{"alice", "bob"} {
		if viewer := personViewer(t, w.database, person); !viewer.Open {
			t.Fatalf("%s's viewer is %+v, want an open viewer", person, viewer)
		}
		for _, version := range []string{"v1", "v2"} {
			response := w.ok(t, person, http.MethodGet, "/api/"+version+"/issues/PUBA-2", nil, http.StatusOK)
			issue := decodeBody[model.Issue](t, response)
			if !slices.Equal(issue.Advances, want) {
				t.Errorf("%s's %s issue read advances %v, want %v", person, version, issue.Advances, want)
			}
			events, _ := w.feedEvents(t, person, feedTarget(version, "PUBA-2"))
			event, held := events[stored.id]
			if !held {
				t.Fatalf("%s's %s feed has no event %d", person, version, stored.id)
			}
			var payload model.IssueEventPayload
			if err := json.Unmarshal(event.Payload, &payload); err != nil {
				t.Fatalf("decode event %d: %v", event.ID, err)
			}
			if !slices.Equal(payload.Advances, want) {
				t.Errorf("%s's %s event advances %v, want %v", person, version, payload.Advances, want)
			}
		}
	}
}

func TestANeedsWriteNamesAHiddenTargetAsAMissingIssue(t *testing.T) {
	t.Parallel()
	w := newHiddenParentWorld(t, true)
	for _, version := range []string{"v1", "v2"} {
		for _, method := range []string{http.MethodPost, http.MethodPatch} {
			t.Run(version+" "+method, func(t *testing.T) {
				target := "/api/" + version + "/issues"
				if method == http.MethodPatch {
					target += "/PUBA-4"
				}
				awaitBackgroundWrites(t, w.served)
				before := issueCreateRowCounts(t, w.database)
				send := func(key string) *httptest.ResponseRecorder {
					body := map[string]any{"needs": []string{key}}
					if method == http.MethodPost {
						body["project"], body["title"], body["force"] = "PUBA", "A refused dependency", true
					}
					return w.send(t, "bob", method, target, body)
				}
				missing, hidden := send("NOPE-1"), send("PRIV-1")
				requireRefused(t, missing, http.StatusBadRequest, "NEEDS_INPUT")
				requireRefused(t, hidden, http.StatusBadRequest, "NEEDS_INPUT")
				if got, want := strings.ReplaceAll(hidden.Body.String(), "PRIV-1", "NOPE-1"), missing.Body.String(); got != want {
					t.Errorf("hidden needs target answers %s, want the missing target's %s", got, want)
				}
				awaitBackgroundWrites(t, w.served)
				after := issueCreateRowCounts(t, w.database)
				for table, want := range before {
					if got := after[table]; got != want {
						t.Errorf("refused needs write changed %s from %d rows to %d", table, want, got)
					}
				}
				if got := w.storedBlockers(t, "PUBA-4"); !slices.Equal(got, []string{"PRIV-1", "PUBA-1"}) {
					t.Errorf("refused needs write changed the stored dependencies to %v", got)
				}
			})
		}
	}
}

func TestAttributionReasonsNameNoHiddenIssueInEitherEventFeed(t *testing.T) {
	t.Parallel()
	w := newHiddenParentWorld(t, false)
	rows := []struct {
		name, to, reason string
		omit             bool
		id               int64
	}{
		{name: "visible old and hidden new", to: "PRIV-1", reason: "PRIV-1 mentioned in the title", omit: true},
		{name: "visible endpoints and hidden third citation", to: "PUBA-2", reason: `the body's trailer "Dispatch: PUBA-2 PRIV-1"`, omit: true},
		{name: "a lower-case branch with a hidden third key", to: "PUBA-2", reason: "the head branch fix/puba-2-priv-1", omit: true},
		{name: "all named issues visible", to: "PUBA-2", reason: `the body's trailer "Dispatch: PUBA-2 PUBA-3"`},
	}
	for index := range rows {
		row := &rows[index]
		from := "PUBA-1"
		tx, err := w.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		event, err := w.served.deps.Events.Append(t.Context(), tx, model.Event{
			IssueKey: &from, Type: delivery.AttributionEventType, Actor: delivery.AttributionEventActor,
			Payload: delivery.IssuePullRequestAttributionEventPayload{
				Repo: "acme/widgets", Number: index + 1, URL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", index+1),
				From: &from, To: &row.to, Source: "title_body", Reason: row.reason,
			},
		})
		if err != nil {
			_ = tx.Rollback(t.Context())
			t.Fatalf("append %s: %v", row.name, err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatalf("commit %s: %v", row.name, err)
		}
		row.id = event.ID
	}
	for _, version := range []string{"v1", "v2"} {
		events, _ := w.feedEvents(t, "bob", feedTarget(version, "PUBA-1"))
		for _, row := range rows {
			if got := events[row.id].Payload; !sameJSON(got, w.storedPayload(t, row.id)) {
				t.Errorf("all-public %s %s changed the stored payload: %s", version, row.name, got)
			}
		}
	}
	makeRLSPrivate(t, w.database, w.served.deps.Events, "PRIV")
	for _, version := range []string{"v1", "v2"} {
		bob, _ := w.feedEvents(t, "bob", feedTarget(version, "PUBA-1"))
		alice, _ := w.feedEvents(t, "alice", feedTarget(version, "PUBA-1"))
		for _, row := range rows {
			var got struct {
				Reason *string `json:"reason"`
			}
			if err := json.Unmarshal(bob[row.id].Payload, &got); err != nil {
				t.Fatalf("read bob's %s %s: %v", version, row.name, err)
			}
			if row.omit {
				if got.Reason != nil {
					t.Errorf("bob's %s %s keeps the hidden reason %q", version, row.name, *got.Reason)
				}
			} else if got.Reason == nil || *got.Reason != row.reason {
				t.Errorf("bob's %s %s changed its visible reason: %s", version, row.name, bob[row.id].Payload)
			}
			stored := w.storedPayload(t, row.id)
			if !sameJSON(alice[row.id].Payload, stored) {
				t.Errorf("alice's %s %s changed the stored payload: %s, want %s", version, row.name, alice[row.id].Payload, stored)
			}
			if err := json.Unmarshal(stored, &got); err != nil || got.Reason == nil || *got.Reason != row.reason {
				t.Errorf("%s no longer stores its complete reason: %s, error=%v", row.name, stored, err)
			}
		}
	}
}

func TestLegionDependencyAliasesNameNoHiddenIssue(t *testing.T) {
	t.Parallel()
	w := newHiddenParentWorld(t, false)
	nameLegionDaemon(t, w.handler, "PUBA", "http://127.0.0.1:1")
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	seedLegionObservation(t, w.database, "PUBA", "PUBA-4", legion.FieldPhase, `"admitted"`, now)
	seedLegionObservation(t, w.database, "PUBA", legion.AdmissionKey, legion.FieldAdmission,
		`{"cap":1,"active":[],"waiting":["PUBA-4"],"blocked":[{"issue":"PUBA-4","blockedBy":["PRIV-1","PUBA-1"]}]}`, now)
	seedLegionRead(t, w.database, "PUBA", now, "")
	legionExec(t, w.database, `
		insert into issue_facts (project_key, issue_key, opened_at, hours_by_phase, work_hours,
		                         review_rounds, root_key, tree_depth, slot_hours, waiting_reason, updated_at)
		select 'PUBA', key, $1, '{}'::jsonb, 0, 0, key, 0, 0, 'blocked', $1
		from unnest(array['PUBA-3', 'PUBA-4']) as given(key)
	`, now)
	whole := []string{"PRIV-1", "PUBA-1"}
	baseline := map[string][]byte{}
	check := func(private bool) {
		for _, login := range []string{"alice", "bob"} {
			want := whole
			if private && login == "bob" {
				want = []string{"PUBA-1"}
			}
			for _, target := range []string{
				"/api/v1/issues/PUBA-4/legion", "/api/v2/issues/PUBA-4?include=legion",
				"/api/v1/projects/PUBA/legion/board", "/api/v2/projects/PUBA/legion/board",
			} {
				t.Run(fmt.Sprintf("private=%t %s %s", private, login, target), func(t *testing.T) {
					response := w.ok(t, login, http.MethodGet, target, nil, http.StatusOK)
					var nonkeys any
					if strings.Contains(target, "/board") {
						board := decodeBody[legionBoardResponse](t, response)
						card := legionCard(t, board, "PUBA-4")
						if fact, held := board.Issues["PUBA-4"]; !held || fact.WaitingReason != "blocked" {
							t.Errorf("the mixed-blocker facts lost their stored reason: %+v, held=%t", fact, held)
						}
						if !slices.Equal(card.BlockedBy, want) || !slices.Equal(card.Needs, want) {
							t.Errorf("board blockers=%v needs=%v, want both %v", card.BlockedBy, card.Needs, want)
						}
						if card.Waiting == nil {
							t.Fatal("the blocked card lost its waiting state")
						}
						if card.Waiting.Reason != "blocked" || !slices.Equal(card.Waiting.BlockedBy, want) || !slices.Equal(card.Waiting.Needs, want) {
							t.Errorf("waiting=%+v, want blocked with both lists %v", card.Waiting, want)
						}
						card.BlockedBy, card.Needs = nil, nil
						card.Waiting.BlockedBy, card.Waiting.Needs = nil, nil
						nonkeys = card
					} else {
						raw := response.Body.Bytes()
						if strings.HasPrefix(target, "/api/v2/") {
							var answer struct {
								Legion json.RawMessage `json:"legion"`
							}
							if err := json.Unmarshal(raw, &answer); err != nil {
								t.Fatal(err)
							}
							raw = answer.Legion
						}
						var answer legionIssueResponse
						if err := json.Unmarshal(raw, &answer); err != nil {
							t.Fatal(err)
						}
						if answer.State == nil || !slices.Equal(answer.State.BlockedBy, want) || !slices.Equal(answer.State.Needs, want) {
							t.Fatalf("issue state=%+v, want both dependency aliases %v", answer.State, want)
						}
						answer.State.BlockedBy = nil
						answer.State.Needs = nil
						nonkeys = answer
					}
					encoded, err := json.Marshal(nonkeys)
					if err != nil {
						t.Fatal(err)
					}
					if before, held := baseline[target]; held {
						if !sameJSON(before, encoded) {
							t.Errorf("mask changed non-key fields: %s, want %s", encoded, before)
						}
					} else {
						baseline[target] = encoded
					}
				})
			}
		}
	}
	check(false)
	makeRLSPrivate(t, w.database, w.served.deps.Events, "PRIV")
	check(true)
	stored, err := legion.ReadIssue(t.Context(), w.database.Pool, "PUBA", "PUBA-4")
	if err != nil || !slices.Equal(stored.Admission.BlockersOf("PUBA-4"), whole) {
		t.Errorf("stored admission blockers=%v, error=%v, want %v", stored.Admission.BlockersOf("PUBA-4"), err, whole)
	}
	hiddenOnly := map[string][]byte{}
	for index, blocked := range []string{`[{"issue":"PUBA-4","blockedBy":["PRIV-1"]}]`, `[]`} {
		if index == 1 {
			legionExec(t, w.database, `update issue_facts set waiting_reason = 'ready' where issue_key = 'PUBA-4'`)
		}
		seedLegionObservation(t, w.database, "PUBA", legion.AdmissionKey, legion.FieldAdmission,
			`{"cap":1,"active":[],"waiting":["PUBA-4"],"blocked":`+blocked+`}`, now.Add(time.Duration(index+1)*time.Minute))
		for _, target := range []string{
			"/api/v1/issues/PUBA-4/legion", "/api/v2/issues/PUBA-4?include=legion",
			"/api/v1/projects/PUBA/legion/board", "/api/v2/projects/PUBA/legion/board",
		} {
			t.Run(fmt.Sprintf("hidden-only stage=%d %s", index, target), func(t *testing.T) {
				response := w.ok(t, "bob", http.MethodGet, target, nil, http.StatusOK)
				var projected any
				if strings.Contains(target, "/board") {
					board := decodeBody[legionBoardResponse](t, response)
					card := legionCard(t, board, "PUBA-4")
					if fact, held := board.Issues["PUBA-4"]; !held || fact.WaitingReason != "ready" {
						t.Errorf("the hidden-only facts did not use the filtered line: %+v, held=%t", fact, held)
					}
					if len(card.BlockedBy) != 0 || len(card.Needs) != 0 || card.Waiting == nil || card.Waiting.Reason != "ready" ||
						len(card.Waiting.BlockedBy) != 0 || len(card.Waiting.Needs) != 0 {
						t.Fatalf("hidden-only blocker did not project as no blocker: %+v, waiting=%+v", card, card.Waiting)
					}
					projected = card
				} else {
					raw := response.Body.Bytes()
					if strings.HasPrefix(target, "/api/v2/") {
						var answer struct {
							Legion json.RawMessage `json:"legion"`
						}
						if err := json.Unmarshal(raw, &answer); err != nil {
							t.Fatal(err)
						}
						raw = answer.Legion
					}
					var answer legionIssueResponse
					if err := json.Unmarshal(raw, &answer); err != nil {
						t.Fatal(err)
					}
					if answer.State == nil || len(answer.State.BlockedBy) != 0 || len(answer.State.Needs) != 0 {
						t.Fatalf("hidden-only issue state did not project as no blocker: %+v", answer.State)
					}
					projected = answer
				}
				encoded, err := json.Marshal(projected)
				if err != nil {
					t.Fatal(err)
				}
				if index == 0 {
					hiddenOnly[target] = encoded
				} else if !sameJSON(encoded, hiddenOnly[target]) {
					t.Errorf("no-blocker projection %s differs from hidden-only %s", encoded, hiddenOnly[target])
				}
			})
		}
		if index == 0 {
			for _, version := range []string{"v1", "v2"} {
				board := decodeBody[legionBoardResponse](t, w.ok(t, "alice", http.MethodGet,
					"/api/"+version+"/projects/PUBA/legion/board", nil, http.StatusOK))
				if fact := board.Issues["PUBA-4"]; fact.WaitingReason != "blocked" {
					t.Errorf("full sight changed the stored hidden-only reason: %+v", fact)
				}
			}
		}
	}
	seedLegionObservation(t, w.database, "PUBA", "PUBA-1", legion.FieldPhase, `"implementing"`, now)
	seedLegionObservation(t, w.database, "PUBA", "PUBA-1", legion.FieldSlot, `0`, now)
	seedLegionObservation(t, w.database, "PUBA", "PUBA-1", legion.FieldTree, `"PUBA-1"`, now)
	seedLegionObservation(t, w.database, "PUBA", "PUBA-3", legion.FieldPhase, `"admitted"`, now)
	seedLegionObservation(t, w.database, "PUBA", "PUBA-3", legion.FieldTree, `"PUBA-1"`, now)
	noPlace := map[string][]byte{}
	for index, blocked := range []string{`[{"issue":"PUBA-3","blockedBy":["PRIV-1"]}]`, `[]`} {
		if index == 1 {
			legionExec(t, w.database, `update issue_facts set waiting_reason = '' where issue_key = 'PUBA-3'`)
		}
		seedLegionObservation(t, w.database, "PUBA", legion.AdmissionKey, legion.FieldAdmission,
			`{"cap":1,"active":["PUBA-1"],"waiting":[],"blocked":`+blocked+`}`, now.Add(time.Duration(index+3)*time.Minute))
		for _, version := range []string{"v1", "v2"} {
			t.Run(fmt.Sprintf("no slot or place stage=%d %s", index, version), func(t *testing.T) {
				target := "/api/" + version + "/projects/PUBA/legion/board"
				board := decodeBody[legionBoardResponse](t, w.ok(t, "bob", http.MethodGet, target, nil, http.StatusOK))
				if _, held := legionCardHeld(board, "PUBA-3"); held {
					t.Fatal("an admitted child with only a hidden blocker acquired an artificial Queue card")
				}
				if parent := legionCard(t, board, "PUBA-1"); parent.Children != 1 {
					t.Errorf("the ancestor counts %d unstarted children, want 1", parent.Children)
				}
				fact, held := board.Issues["PUBA-3"]
				if !held || fact.WaitingReason != "" {
					t.Errorf("an unstarted child still has its hidden-only stored reason: %+v, held=%t", fact, held)
				}
				encoded, err := json.Marshal(board.Columns)
				if err != nil {
					t.Fatal(err)
				}
				if index == 0 {
					noPlace[version] = encoded
				} else if !sameJSON(encoded, noPlace[version]) {
					t.Errorf("the no-blocker cards %s differ from hidden-only %s", encoded, noPlace[version])
				}
				if index == 0 {
					full := decodeBody[legionBoardResponse](t, w.ok(t, "alice", http.MethodGet, target, nil, http.StatusOK))
					if card := legionCard(t, full, "PUBA-3"); card.Waiting == nil || card.Waiting.Reason != "blocked" {
						t.Errorf("full sight lost its blocked child's card: %+v", card)
					}
					if fact := full.Issues["PUBA-3"]; fact.WaitingReason != "blocked" {
						t.Errorf("full sight changed its stored blocked-child reason: %+v", fact)
					}
				}
			})
		}
	}
}

func TestLegionWaitingPlacesNameNoHiddenIssue(t *testing.T) {
	t.Parallel()
	w := newHiddenParentWorld(t, false)
	nameLegionDaemon(t, w.handler, "PUBA", "http://127.0.0.1:1")
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	seedLegionObservation(t, w.database, "PUBA", "PUBA-4", legion.FieldPhase, `"admitted"`, now)
	seedLegionObservation(t, w.database, "PUBA", legion.AdmissionKey, legion.FieldAdmission,
		`{"cap":1,"active":[],"waiting":["PRIV-1","PUBA-4"],"blocked":[]}`, now)
	seedLegionRead(t, w.database, "PUBA", now, "")
	legionExec(t, w.database, `
		insert into issue_facts (project_key, issue_key, opened_at, hours_by_phase, work_hours,
		                         review_rounds, root_key, tree_depth, slot_hours, waiting_reason, updated_at)
		values ('PUBA', 'PUBA-4', $1, '{}'::jsonb, 0, 0, 'PUBA-4', 0, 0, 'blocked', $1)
	`, now)
	for stage := range 3 {
		if stage == 1 {
			makeRLSPrivate(t, w.database, w.served.deps.Events, "PRIV")
		} else if stage == 2 {
			seedLegionObservation(t, w.database, "PUBA", legion.AdmissionKey, legion.FieldAdmission,
				`{"cap":1,"active":[],"waiting":["PUBA-4"],"blocked":[]}`, now.Add(time.Minute))
			legionExec(t, w.database, `update issue_facts set waiting_reason = 'ready' where issue_key = 'PUBA-4'`)
		}
		for _, login := range []string{"alice", "bob"} {
			place, reason := 2, "blocked"
			if stage == 2 || stage == 1 && login == "bob" {
				place, reason = 1, "ready"
			}
			for _, version := range []string{"v1", "v2"} {
				t.Run(fmt.Sprintf("stage=%d %s %s", stage, login, version), func(t *testing.T) {
					target := "/api/" + version + "/issues/PUBA-4"
					if version == "v1" {
						target += "/legion"
					} else {
						target += "?include=legion"
					}
					raw := w.ok(t, login, http.MethodGet, target, nil, http.StatusOK).Body.Bytes()
					if version == "v2" {
						var answer struct {
							Legion json.RawMessage `json:"legion"`
						}
						if err := json.Unmarshal(raw, &answer); err != nil {
							t.Fatal(err)
						}
						raw = answer.Legion
					}
					issue := decodeLegionIssue(t, raw)
					if issue.State == nil || issue.State.WaitingLine == nil ||
						issue.State.WaitingLine.Place != place || issue.State.WaitingLine.Length != place {
						t.Fatalf("waiting line=%+v, want place and length %d", issue.State, place)
					}
					board := decodeBody[legionBoardResponse](t, w.ok(t, login, http.MethodGet,
						"/api/"+version+"/projects/PUBA/legion/board", nil, http.StatusOK))
					card := legionCard(t, board, "PUBA-4")
					if card.WaitingPlace == nil || *card.WaitingPlace != place {
						t.Errorf("board waiting place=%v, want %d", card.WaitingPlace, place)
					}
					if fact, held := board.Issues["PUBA-4"]; !held || fact.WaitingReason != reason {
						t.Errorf("facts=%+v held=%t, want waiting reason %q", fact, held, reason)
					}
				})
			}
		}
	}
}
