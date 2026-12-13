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
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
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
					t.Errorf("the owner lost its visible hidden-only blocker's reason: %+v", fact)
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
					owner := decodeBody[legionBoardResponse](t, w.ok(t, "alice", http.MethodGet, target, nil, http.StatusOK))
					if card := legionCard(t, owner, "PUBA-3"); card.Waiting == nil || card.Waiting.Reason != "blocked" {
						t.Errorf("the owner lost its blocked child's card: %+v", card)
					}
					if fact := owner.Issues["PUBA-3"]; fact.WaitingReason != "blocked" {
						t.Errorf("the owner lost its visible blocked-child reason: %+v", fact)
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
			if stage == 1 && login == "alice" {
				// Any private project selects the restricted computation, even for its owner.
				reason = "ready"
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

// legionPopulationWorld holds the route clock still so parity compares the whole JSON body,
// including computed_at, rather than deleting fields from the response.
func legionPopulationWorld(t *testing.T) (hiddenParentWorld, time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	database := storetest.Open(t)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store: database, identity: headerIdentity(database), clock: clocktest.New(now),
	})
	w := hiddenParentWorld{handler: handler, database: database, served: served}
	w.file(t)
	nameLegionDaemon(t, handler, "PUBA", "http://127.0.0.1:1")
	seedLegionRead(t, database, "PUBA", now, "")
	return w, now
}

func seedLegionPopulationFact(t *testing.T, w hiddenParentWorld, key, root, reason string, depth int, now time.Time) {
	t.Helper()
	legionExec(t, w.database, `
		insert into issue_facts (project_key, issue_key, opened_at, hours_by_phase, work_hours,
		                         review_rounds, root_key, tree_depth, slot_hours, waiting_reason, updated_at)
		values ('PUBA', $1, $2, '{}'::jsonb, 0, 0, $3, $4, 0, $5, $2)
	`, key, now, root, depth, reason)
}

// legionPopulationBoards checks real HTTP routes while public, then both restricted HTTP
// readers and an explicitly full-system core reader over the same private fixtures.
func legionPopulationBoards(t *testing.T, w hiddenParentWorld, check func(*testing.T, legionBoardResponse)) {
	t.Helper()
	public := map[string]string{}
	issueBodies := map[string]string{}
	for _, target := range []string{"/api/v1/issues/PUBA-4/legion", "/api/v2/issues/PUBA-4?include=legion"} {
		issueBodies[target] = w.ok(t, "alice", http.MethodGet, target, nil, http.StatusOK).Body.String()
		if got := w.ok(t, "bob", http.MethodGet, target, nil, http.StatusOK).Body.String(); got != issueBodies[target] {
			t.Errorf("all-public issue body = %s, want unchanged %s", got, issueBodies[target])
		}
	}
	for _, version := range []string{"v1", "v2"} {
		target := "/api/" + version + "/projects/PUBA/legion/board"
		public[version] = w.ok(t, "alice", http.MethodGet, target, nil, http.StatusOK).Body.String()
		if got := w.ok(t, "bob", http.MethodGet, target, nil, http.StatusOK).Body.String(); got != public[version] {
			t.Fatalf("%s all-public body = %s, want %s", version, got, public[version])
		}
	}
	makeRLSPrivate(t, w.database, w.served.deps.Events, "PRIV")
	assertLegionFullSystemIssueBodies(t, w, issueBodies)
	full := legionFullSystemBoard(t, w)
	fullBody := legionProofJSON(t, legionBoardCompute(full, w.served.clock().Now()))
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			target := "/api/" + version + "/projects/PUBA/legion/board"
			if fullBody != public[version] {
				t.Errorf("full-system core board = %s, want all-public HTTP bytes %s", fullBody, public[version])
			}
			owner := decodeBody[legionBoardResponse](t, w.ok(t, "alice", http.MethodGet, target, nil, http.StatusOK))
			assertLegionOwnerBoard(t, owner, full)
			check(t, decodeBody[legionBoardResponse](t, w.ok(t, "bob", http.MethodGet, target, nil, http.StatusOK)))
		})
	}
}

func TestLegionHeaderCountsOnlyTheVisiblePopulation(t *testing.T) {
	t.Parallel()
	w, now := legionPopulationWorld(t)
	legionExec(t, w.database, `update issues set priority = 0 where key = 'PRIV-1'`)
	for _, key := range []string{"PUBA-1", "PRIV-1"} {
		seedLegionObservation(t, w.database, "PUBA", key, legion.FieldPhase, `"implementing"`, now)
		seedLegionObservation(t, w.database, "PUBA", key, legion.FieldSlot, `0`, now)
		seedLegionObservation(t, w.database, "PUBA", key, legion.FieldTree, fmt.Sprintf("%q", key), now)
	}
	seedLegionObservation(t, w.database, "PUBA", legion.AdmissionKey, legion.FieldAdmission,
		`{"cap":3,"p0Holders":1,"active":["PUBA-1","PRIV-1"],"trees":["PUBA-1","PRIV-1"],"waiting":[]}`, now)
	for _, version := range []string{"v1", "v2"} {
		full := decodeBody[legionBoardResponse](t, w.ok(t, "alice", http.MethodGet,
			"/api/"+version+"/projects/PUBA/legion/board", nil, http.StatusOK))
		if h := full.Header; h.SlotsInUse != 2 || h.Trees != 2 || h.P0Holders == nil || *h.P0Holders != 1 {
			t.Fatalf("full header = %+v, want slots=2 trees=2 P0=1", h)
		}
	}
	legionPopulationBoards(t, w, func(t *testing.T, board legionBoardResponse) {
		h := board.Header
		if h.SlotsInUse != 1 {
			t.Errorf("visible slots_in_use = %d, want 1", h.SlotsInUse)
		}
		if h.Trees != 1 {
			t.Errorf("visible trees = %d, want 1", h.Trees)
		}
		if h.P0Holders == nil || *h.P0Holders != 0 {
			t.Errorf("visible p0_holders = %v, want non-null 0", h.P0Holders)
		}
		if h.SlotCap == nil || *h.SlotCap != 3 {
			t.Errorf("slot_cap = %v, want unchanged 3", h.SlotCap)
		}
	})
}

func TestLegionP0CountUsesTheViewerEvenWithoutARemoval(t *testing.T) {
	t.Parallel()
	for _, hidden := range []bool{false, true} {
		t.Run(fmt.Sprintf("hidden_non_P0_holder=%t", hidden), func(t *testing.T) {
			w, now := legionPopulationWorld(t)
			// This variant names no hidden key at all unless its admission list does.
			legionExec(t, w.database, `update issues set parent_key = null where parent_key like 'PRIV-%'`)
			legionExec(t, w.database, `update issues set priority = 0 where key = 'PUBA-1'`)
			seedLegionObservation(t, w.database, "PUBA", "PUBA-1", legion.FieldPhase, `"implementing"`, now)
			seedLegionObservation(t, w.database, "PUBA", "PUBA-1", legion.FieldSlot, `0`, now)
			active := `["PUBA-1"]`
			if hidden {
				active = `["PUBA-1","PRIV-1"]`
			}
			seedLegionObservation(t, w.database, "PUBA", legion.AdmissionKey, legion.FieldAdmission,
				`{"cap":3,"p0Holders":0,"active":`+active+`,"waiting":[]}`, now)
			legionPopulationBoards(t, w, func(t *testing.T, board legionBoardResponse) {
				if got := board.Header.P0Holders; got == nil || *got != 1 {
					t.Errorf("Dispatch raised the visible holder to P0: p0_holders = %v, want 1 regardless of the hidden holder", got)
				}
			})
		})
	}
}

func TestLegionWaitingReasonUsesTheViewerEvenWithoutARemoval(t *testing.T) {
	t.Parallel()
	for _, hidden := range []bool{false, true} {
		t.Run(fmt.Sprintf("hidden_waiter=%t", hidden), func(t *testing.T) {
			w, now := legionPopulationWorld(t)
			legionExec(t, w.database, `update issues set parent_key = null where parent_key like 'PRIV-%'`)
			seedLegionObservation(t, w.database, "PUBA", "PUBA-4", legion.FieldPhase, `"admitted"`, now)
			waiting := `["PUBA-4"]`
			if hidden {
				waiting = `["PRIV-1","PUBA-4"]`
			}
			seedLegionObservation(t, w.database, "PUBA", legion.AdmissionKey, legion.FieldAdmission,
				`{"cap":1,"p0Holders":0,"waiting":`+waiting+`}`, now)
			seedLegionPopulationFact(t, w, "PUBA-4", "PUBA-4", "blocked", 0, now)
			legionPopulationBoards(t, w, func(t *testing.T, board legionBoardResponse) {
				fact, held := board.Issues["PUBA-4"]
				card := legionCard(t, board, "PUBA-4")
				if !held || fact.WaitingReason != "ready" || card.Waiting == nil || card.Waiting.Reason != fact.WaitingReason {
					t.Errorf("stale facts = %+v held=%t, card waiting=%+v; want newest visible reason ready", fact, held, card.Waiting)
				}
				if card.WaitingPlace == nil || *card.WaitingPlace != 1 || board.Header.QueueLength != 1 {
					t.Errorf("visible place/Queue count = %v/%d, want 1/1", card.WaitingPlace, board.Header.QueueLength)
				}
			})
			full := legionBoardCompute(legionFullSystemBoard(t, w), now)
			if full.Issues["PUBA-4"].WaitingReason != "blocked" {
				t.Error("the full-system reader lost the stored waiting_reason")
			}
		})
	}
}

func TestLegionReportedIssuesAndFactsUseOneVisiblePopulation(t *testing.T) {
	t.Parallel()
	w, now := legionPopulationWorld(t)
	for _, key := range []string{"PUBA-4", "PRIV-1"} {
		seedLegionObservation(t, w.database, "PUBA", key, legion.FieldPhase, `"admitted"`, now)
		seedLegionPopulationFact(t, w, key, key, "ready", 0, now)
	}
	seedLegionObservation(t, w.database, "PUBA", legion.AdmissionKey, legion.FieldAdmission,
		`{"cap":1,"p0Holders":0,"waiting":["PRIV-1","PUBA-4"]}`, now)
	legionPopulationBoards(t, w, func(t *testing.T, board legionBoardResponse) {
		if _, held := legionCardHeld(board, "PRIV-1"); held {
			t.Error("the hidden reported issue acquired a card")
		}
		if _, held := board.Issues["PRIV-1"]; held {
			t.Error("the hidden reported issue acquired a facts entry")
		}
		if board.Header.QueueLength != 1 {
			t.Errorf("visible queue_length = %d, want 1 Queue card", board.Header.QueueLength)
		}
		for _, column := range board.Columns {
			for _, card := range column.Cards {
				if card.Key == "PRIV-1" || card.Tree == "PRIV-1" {
					t.Errorf("hidden issue appears on a card: %+v", card)
				}
			}
		}
	})
}

func TestLegionTreeEndsBeforeTheFirstHiddenAncestor(t *testing.T) {
	t.Parallel()
	for _, root := range []string{"PRIV-1", "PUBA-1"} {
		t.Run("daemon_root="+root, func(t *testing.T) {
			w, now := legionPopulationWorld(t)
			legionExec(t, w.database, `update issues set parent_key = 'PUBA-1' where key = 'PRIV-1'`)
			for _, key := range []string{"PUBA-1", "PRIV-1", "PUBA-2"} {
				phase, tree := `"admitted"`, root
				if key == "PUBA-1" {
					phase, tree = `"implementing"`, key
				}
				seedLegionObservation(t, w.database, "PUBA", key, legion.FieldPhase, phase, now)
				// Neither a hidden root nor a visible shortcut may jump the hidden parent.
				seedLegionObservation(t, w.database, "PUBA", key, legion.FieldTree, fmt.Sprintf("%q", tree), now)
			}
			seedLegionObservation(t, w.database, "PUBA", "PUBA-1", legion.FieldSlot, `0`, now)
			seedLegionObservation(t, w.database, "PUBA", legion.AdmissionKey, legion.FieldAdmission,
				`{"cap":1,"p0Holders":0,"active":["PUBA-1"],"trees":["PUBA-1"],"waiting":[]}`, now)
			seedLegionPopulationFact(t, w, "PUBA-2", root, "", 2, now)
			legionPopulationBoards(t, w, func(t *testing.T, board legionBoardResponse) {
				child, cardHeld := legionCardHeld(board, "PUBA-2")
				fact, held := board.Issues["PUBA-2"]
				if !cardHeld || child.Tree != "PUBA-2" || !held || fact.RootKey != "PUBA-2" || fact.TreeDepth != 0 {
					t.Errorf("cut child card=%+v held=%t, facts=%+v held=%t, want PUBA-2/PUBA-2 at depth 0", child, cardHeld, fact, held)
				}
				if child.Children != 0 || legionCard(t, board, "PUBA-1").Children != 0 {
					t.Error("the unstarted child was counted across its hidden parent instead of carrying its own card")
				}
			})
		})
	}
}

func TestLegionChildrenCountOnlyVisibleUnstartedIssues(t *testing.T) {
	t.Parallel()
	w, now := legionPopulationWorld(t)
	for _, key := range []string{"PUBA-1", "PUBA-3", "PRIV-2"} {
		phase := `"admitted"`
		if key == "PUBA-1" {
			phase = `"implementing"`
		}
		seedLegionObservation(t, w.database, "PUBA", key, legion.FieldPhase, phase, now)
		seedLegionObservation(t, w.database, "PUBA", key, legion.FieldTree, `"PUBA-1"`, now)
	}
	seedLegionObservation(t, w.database, "PUBA", "PUBA-1", legion.FieldSlot, `0`, now)
	seedLegionObservation(t, w.database, "PUBA", legion.AdmissionKey, legion.FieldAdmission,
		`{"cap":1,"p0Holders":0,"active":["PUBA-1"],"trees":["PUBA-1"],"waiting":[]}`, now)
	for _, version := range []string{"v1", "v2"} {
		board := decodeBody[legionBoardResponse](t, w.ok(t, "alice", http.MethodGet,
			"/api/"+version+"/projects/PUBA/legion/board", nil, http.StatusOK))
		if got := legionCard(t, board, "PUBA-1").Children; got != 2 {
			t.Fatalf("full reader's children = %d, want 2", got)
		}
	}
	legionPopulationBoards(t, w, func(t *testing.T, board legionBoardResponse) {
		if got := legionCard(t, board, "PUBA-1").Children; got != 1 {
			t.Errorf("restricted reader's children = %d, want 1", got)
		}
	})
}

func TestLegionObservationSubjectsUseTheVisiblePopulationBeforePaging(t *testing.T) {
	t.Parallel()
	w, now := legionPopulationWorld(t)
	const field = legion.FieldPhase
	for index, key := range []string{"PRIV-1", "PUBA-1", "PUBA-4"} {
		seedLegionObservation(t, w.database, "PUBA", key, field, `"recorded"`, now.Add(time.Duration(index)*time.Second))
	}
	public := map[string]string{}
	target := func(version string, offset int) string {
		return fmt.Sprintf("/api/%s/projects/PUBA/legion/observations?from=2026-12-01T11:00:00Z&to=2026-12-01T13:00:00Z&field=%s&limit=1&offset=%d", version, field, offset)
	}
	for _, version := range []string{"v1", "v2"} {
		for offset := range 4 {
			path := target(version, offset)
			public[path] = w.ok(t, "alice", http.MethodGet, path, nil, http.StatusOK).Body.String()
			if got := w.ok(t, "bob", http.MethodGet, path, nil, http.StatusOK).Body.String(); got != public[path] {
				t.Errorf("all-public history = %s, want unchanged %s", got, public[path])
			}
		}
	}
	makeRLSPrivate(t, w.database, w.served.deps.Events, "PRIV")
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			for offset := range 4 {
				path := target(version, offset)
				if got := w.ok(t, "alice", http.MethodGet, path, nil, http.StatusOK).Body.String(); got != public[path] {
					t.Errorf("full history = %s, want unchanged %s", got, public[path])
				}
				got := decodeBody[page[legionObservationItem]](t, w.ok(t, "bob", http.MethodGet, path, nil, http.StatusOK))
				if got.Total != 2 {
					t.Errorf("visible history total = %d, want 2", got.Total)
				}
				if offset < 2 {
					want := []string{"PUBA-1", "PUBA-4"}[offset]
					if len(got.Items) != 1 || got.Items[0].Issue != want {
						t.Errorf("visible history page %d = %+v, want %s alone", offset, got.Items, want)
					}
				} else if len(got.Items) != 0 {
					t.Errorf("visible history page %d = %+v, want empty", offset, got.Items)
				}
			}
		})
	}
}

// One visible and one hidden issue each hold a stored slot. With no admission block, with a block
// that lists no active issue, and with one whose only active issue is the hidden one, the
// restricted reader's filtered Active list is empty, so each answer counts the visible stored slot
// alone: the hidden key does not choose the count. Control: deciding the fallback from the
// unfiltered Active list answers 0 for the hidden-only block, which fails both its count and its
// comparison with the block that lists none.
func TestLegionSlotFallbackAndP0AbsenceUseTheVisiblePopulation(t *testing.T) {
	t.Parallel()
	slots := map[string]int{}
	for _, admission := range []struct{ name, value string }{
		{"no_admission", ""},
		{"no_active", `{"cap":3}`},
		{"hidden_active", `{"cap":3,"active":["PRIV-1"]}`},
	} {
		t.Run(admission.name, func(t *testing.T) {
			w, now := legionPopulationWorld(t)
			for _, key := range []string{"PUBA-1", "PRIV-1"} {
				seedLegionObservation(t, w.database, "PUBA", key, legion.FieldPhase, `"implementing"`, now)
				seedLegionObservation(t, w.database, "PUBA", key, legion.FieldSlot, `0`, now)
			}
			recorded := admission.value != ""
			if recorded {
				seedLegionObservation(t, w.database, "PUBA", legion.AdmissionKey, legion.FieldAdmission, admission.value, now)
			}
			legionPopulationBoards(t, w, func(t *testing.T, board legionBoardResponse) {
				slots[admission.name] = board.Header.SlotsInUse
				if got := board.Header.SlotsInUse; got != 1 {
					t.Errorf("visible slot fallback = %d, want 1", got)
				}
				got := board.Header.P0Holders
				if recorded && (got == nil || *got != 0) || !recorded && got != nil {
					t.Errorf("p0_holders = %v with admission recorded=%t, want 0 only with a block and null otherwise", got, recorded)
				}
			})
		})
	}
	if slots["hidden_active"] != slots["no_active"] {
		t.Errorf("slots_in_use = %d with only a hidden active issue and %d with none, want equal", slots["hidden_active"], slots["no_active"])
	}
}

func legionHistoryQuery(field string, from, to time.Time, extra string) string {
	query := "?from=" + from.Format(time.RFC3339Nano) + "&to=" + to.Format(time.RFC3339Nano)
	if field != "" {
		query += "&field=" + field
	}
	return query + extra
}

func legionPopulationHistories(t *testing.T, w hiddenParentWorld, query string, fullTotal int, check func(*testing.T, page[legionObservationItem])) {
	t.Helper()
	public := map[string]string{}
	issueBodies := map[string]string{}
	for _, target := range []string{"/api/v1/issues/PUBA-4/legion", "/api/v2/issues/PUBA-4?include=legion"} {
		issueBodies[target] = w.ok(t, "alice", http.MethodGet, target, nil, http.StatusOK).Body.String()
	}
	for _, version := range []string{"v1", "v2"} {
		target := "/api/" + version + "/projects/PUBA/legion/observations" + query
		before := w.ok(t, "alice", http.MethodGet, target, nil, http.StatusOK)
		public[version] = before.Body.String()
		if got := decodeBody[page[legionObservationItem]](t, before).Total; got != fullTotal {
			t.Fatalf("full history total = %d, want %d", got, fullTotal)
		}
		if got := w.ok(t, "bob", http.MethodGet, target, nil, http.StatusOK).Body.String(); got != public[version] {
			t.Errorf("all-public history = %s, want unchanged %s", got, public[version])
		}
	}
	makeRLSPrivate(t, w.database, w.served.deps.Events, "PRIV")
	assertLegionFullSystemIssueBodies(t, w, issueBodies)
	full := legionProofJSON(t, legionFullSystemHistory(t, w, query))
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			target := "/api/" + version + "/projects/PUBA/legion/observations" + query
			if full != public[version] {
				t.Errorf("full-system core history = %s, want all-public HTTP bytes %s", full, public[version])
			}
			owner := decodeBody[page[legionObservationItem]](t, w.ok(t, "alice", http.MethodGet, target, nil, http.StatusOK))
			assertLegionOwnerHistory(t, owner)
			check(t, decodeBody[page[legionObservationItem]](t, w.ok(t, "bob", http.MethodGet, target, nil, http.StatusOK)))
		})
	}
}

func TestLegionObservationAdmissionValuesUseTheVisiblePopulation(t *testing.T) {
	t.Parallel()
	for _, hidden := range []bool{false, true} {
		t.Run(fmt.Sprintf("hidden_references=%t", hidden), func(t *testing.T) {
			w, now := legionPopulationWorld(t)
			keys, blocked := `["PUBA-1"]`, `[{"issue":"PUBA-4","blockedBy":["PUBA-1"]}]`
			if hidden {
				keys = `["PUBA-1","PRIV-1"]`
				blocked = `[{"issue":"PUBA-4","blockedBy":["PUBA-1","PRIV-1"]},{"issue":"PRIV-2","blockedBy":["PUBA-1"]}]`
			}
			value := `{"cap":9007199254740993,"p0Holders":7,"active":` + keys +
				`,"waiting":` + keys + `,"trees":` + keys + `,"rank":{"order":` + keys + `},"blocked":` + blocked + `}`
			seedLegionObservation(t, w.database, "PUBA", "", legion.FieldAdmission, value, now)
			legionPopulationHistories(t, w, legionHistoryQuery(legion.FieldAdmission, now, now.Add(time.Hour), ""), 1,
				func(t *testing.T, got page[legionObservationItem]) {
					if got.Total != 1 || len(got.Items) != 1 {
						t.Fatalf("visible admission history = %+v, want one row", got)
					}
					var fields map[string]json.RawMessage
					if err := json.Unmarshal(got.Items[0].Value, &fields); err != nil {
						t.Fatal(err)
					}
					if string(fields["p0Holders"]) != "null" {
						t.Errorf("historical p0Holders = %s, want null with or without hidden keys", fields["p0Holders"])
					}
					if string(fields["cap"]) != "9007199254740993" {
						t.Errorf("recorded cap = %s, want exact 9007199254740993", fields["cap"])
					}
					var admission legion.Admission
					if err := json.Unmarshal(got.Items[0].Value, &admission); err != nil {
						t.Fatal(err)
					}
					for name, list := range map[string][]string{
						"active": admission.Active, "waiting": admission.Waiting, "trees": admission.Trees, "rank.order": admission.Rank.Order,
					} {
						if !slices.Equal(list, []string{"PUBA-1"}) {
							t.Errorf("historical %s = %v, want PUBA-1 alone", name, list)
						}
					}
					if len(admission.Blocked) != 1 || admission.Blocked[0].Issue != "PUBA-4" ||
						!slices.Equal(admission.Blocked[0].BlockedBy, []string{"PUBA-1"}) {
						t.Errorf("historical blocked = %+v, want PUBA-4 blocked by PUBA-1 alone", admission.Blocked)
					}
				})
		})
	}
}

func TestLegionObservationHiddenOnlyChangesLeaveNoRow(t *testing.T) {
	t.Parallel()
	w, now := legionPopulationWorld(t)
	seedLegionObservation(t, w.database, "PUBA", "", legion.FieldAdmission, `{"cap":1,"waiting":["PUBA-1"]}`, now)
	seedLegionObservation(t, w.database, "PUBA", "", legion.FieldAdmission, `{"cap":1,"waiting":["PUBA-1","PRIV-1"]}`, now.Add(time.Minute))
	legionPopulationHistories(t, w, legionHistoryQuery(legion.FieldAdmission, now, now.Add(time.Hour), ""), 2,
		func(t *testing.T, got page[legionObservationItem]) {
			if got.Total != 1 || len(got.Items) != 1 || !got.Items[0].ObservedAt.Equal(now) {
				t.Errorf("hidden-only change history = %+v, want only the first row and total 1", got)
			}
		})
}

func TestLegionObservationComparisonReadsBeforeEachWindow(t *testing.T) {
	t.Parallel()
	w, now := legionPopulationWorld(t)
	for _, observation := range []struct {
		at      time.Time
		waiting string
	}{
		{now.Add(-time.Minute), `["PUBA-1"]`},
		{now, `["PUBA-1","PRIV-1"]`},
		{now.Add(10 * time.Minute), `["PUBA-4"]`},
		{now.Add(20 * time.Minute), `["PUBA-4","PRIV-1"]`},
	} {
		seedLegionObservation(t, w.database, "PUBA", "", legion.FieldAdmission, `{"waiting":`+observation.waiting+`}`, observation.at)
	}
	query := legionHistoryQuery(legion.FieldAdmission, now, now.Add(time.Minute),
		"&compare_from="+now.Add(20*time.Minute).Format(time.RFC3339)+"&compare_to="+now.Add(21*time.Minute).Format(time.RFC3339))
	legionPopulationHistories(t, w, query, 2, func(t *testing.T, got page[legionObservationItem]) {
		if got.Total != 0 || len(got.Items) != 0 {
			t.Errorf("unchanged rows against pre-window and between-window predecessors = %+v, want no rows and total 0", got)
		}
	})
}

func TestLegionObservationFirstHiddenRootComparesWithNull(t *testing.T) {
	t.Parallel()
	w, now := legionPopulationWorld(t)
	seedLegionObservation(t, w.database, "PUBA", "PUBA-1", legion.FieldTree, `"PRIV-1"`, now)
	seedLegionObservation(t, w.database, "PUBA", "PUBA-1", legion.FieldTree, `"PUBA-1"`, now.Add(time.Minute))
	legionPopulationHistories(t, w, legionHistoryQuery(legion.FieldTree, now, now.Add(time.Hour), ""), 2,
		func(t *testing.T, got page[legionObservationItem]) {
			if got.Total != 1 || len(got.Items) != 1 || string(got.Items[0].Value) != `"PUBA-1"` {
				t.Errorf("first hidden-root history = %+v, want only the visible root and total 1", got)
			}
		})
}

func TestLegionObservationHiddenRootReadsNullWithoutInventingHistory(t *testing.T) {
	t.Parallel()
	w, now := legionPopulationWorld(t)
	seedLegionObservation(t, w.database, "PUBA", "PUBA-1", legion.FieldTree, `"PUBA-1"`, now.Add(-time.Minute))
	seedLegionObservation(t, w.database, "PUBA", "PUBA-1", legion.FieldTree, `"PRIV-1"`, now)
	legionPopulationHistories(t, w, legionHistoryQuery(legion.FieldTree, now, now.Add(time.Hour), ""), 1,
		func(t *testing.T, got page[legionObservationItem]) {
			if got.Total != 1 || len(got.Items) != 1 || string(got.Items[0].Value) != "null" {
				t.Errorf("hidden root history = %+v, want one null root, never a current replacement", got)
			}
		})
}

func TestLegionObservationMetadataAndProjectionUseTheSameReferenceFields(t *testing.T) {
	t.Parallel()
	w, now := legionPopulationWorld(t)
	for range 3 {
		w.fileIssue(t, "PUBA", "Another visible historical reference", nil)
	}
	const visibleAsk = "70000000-0000-4000-8000-000000000001"
	visibleGate := seedLegionWaitTargets(t, w, "PUBA-1", visibleAsk)
	values := []legionObservationItem{
		{Issue: "PUBA-1", Field: legion.FieldTree, Value: json.RawMessage(`"PUBA-8"`), ObservedAt: now.Add(-time.Minute)},
		{Field: legion.FieldAdmission, Value: json.RawMessage(`{"cap":3,"p0Holders":1,"active":["PUBA-1"],"waiting":["PUBA-2"],"trees":["PUBA-3"],"rank":{"order":["PUBA-4"]},"blocked":[{"issue":"PUBA-5","blockedBy":["PUBA-6"]}]}`), ObservedAt: now},
		{Issue: "PUBA-1", Field: legion.FieldTree, Value: json.RawMessage(`"PUBA-7"`), ObservedAt: now},
		{Issue: "PUBA-4", Field: legion.FieldWaitingOn, Value: json.RawMessage(fmt.Sprintf(`{"kind":"ask","ask":%q,"artifactId":%q,"gateVersion":3}`, visibleAsk, visibleGate)), ObservedAt: now},
		{Field: legion.FieldSettings, Value: json.RawMessage(`{"project":"PUBA","runtime":{"kubernetes":{"sandbox":{"canary_issues":["PUBA-9"]}}},"projects":{"PUBA":{"production_check":"tester"}}}`), ObservedAt: now},
	}
	var expected []string
	for _, item := range values {
		seedLegionObservation(t, w.database, "PUBA", item.Issue, item.Field, string(item.Value), item.ObservedAt)
		keys, err := legionObservationKeys(item)
		if err != nil {
			t.Fatal(err)
		}
		expected = append(expected, legionTypedReferenceKeys(keys)...)
	}
	rows, err := w.database.Pool.Query(t.Context(), LegionObservationsMetadataQuery,
		"PUBA", now, now.Add(time.Hour), nil, nil, nil, nil, legionObservationReferenceFields, legionObservationReferencePaths, legionObservationReferenceKinds)
	if err != nil {
		t.Fatal(err)
	}
	extracted, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var kind, key string
		err := row.Scan(&kind, &key)
		return kind + ":" + key, err
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(extracted, distinctKeys(expected)) {
		t.Errorf("SQL reference keys = %v, want Go-read keys %v including the predecessor", extracted, distinctKeys(expected))
	}
	legionPopulationHistories(t, w, legionHistoryQuery("", now, now.Add(time.Hour), ""), 4,
		func(t *testing.T, got page[legionObservationItem]) {
			if got.Total != 4 || len(got.Items) != 4 {
				t.Fatalf("visible reference history = %+v, want all reference-bearing kinds", got)
			}
			for _, item := range got.Items {
				keys, err := legionObservationKeys(item)
				if err != nil {
					t.Fatal(err)
				}
				want := legionReferenceKeys{issues: []string{"PUBA-1", "PUBA-7"}}
				switch item.Field {
				case legion.FieldAdmission:
					want.issues = []string{"PUBA-1", "PUBA-2", "PUBA-3", "PUBA-4", "PUBA-5", "PUBA-6"}
				case legion.FieldWaitingOn:
					want = legionReferenceKeys{issues: []string{"PUBA-4"}, asks: []string{visibleAsk}, artifacts: []string{visibleGate}}
				case legion.FieldSettings:
					want = legionReferenceKeys{issues: []string{"PUBA-9"}}
				}
				if !slices.Equal(legionTypedReferenceKeys(keys), legionTypedReferenceKeys(want)) {
					t.Errorf("%s lost a visible reference: %v, want %v", item.Field, legionTypedReferenceKeys(keys), legionTypedReferenceKeys(want))
				}
			}
		})
}

func TestLegionObservationProjectionHidesUnjudgedKeys(t *testing.T) {
	t.Parallel()
	population := legionPopulation{restricted: true, judged: referenceSight{issues: map[string]bool{"PUBA-1": true}}}
	for _, item := range []legionObservationItem{
		{Issue: "PUBA-1", Field: legion.FieldTree, Value: json.RawMessage(`"PUBA-2"`)},
		{Issue: "PUBA-1", Field: legion.FieldAdmission, Value: json.RawMessage(`{"active":["PUBA-2"],"waiting":["PUBA-2"],"trees":["PUBA-2"],"rank":{"order":["PUBA-2"]},"blocked":[{"issue":"PUBA-2","blockedBy":["PUBA-2"]}]}`)},
		{Issue: "PUBA-1", Field: legion.FieldWaitingOn, Value: json.RawMessage(`{"kind":"gate","ask":"70000000-0000-4000-8000-000000000001","artifactId":"70000000-0000-4000-8000-000000000002","gateVersion":3}`)},
	} {
		t.Run(item.Field, func(t *testing.T) {
			value, err := projectLegionObservationValue(population, item.Field, item.Value)
			if err != nil {
				t.Fatal(err)
			}
			item.Value = value
			keys, err := legionObservationKeys(item)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(distinctKeys(keys.issues), []string{"PUBA-1"}) || len(keys.asks) != 0 || len(keys.artifacts) != 0 {
				t.Errorf("%s kept an unjudged reference: %s, keys=%v", item.Field, value, keys)
			}
		})
	}
}

func legionObservationPlanHasBackwardPointRead(node any) bool {
	switch node := node.(type) {
	case map[string]any:
		if node["Index Name"] == "legion_observations_point" && node["Scan Direction"] == "Backward" {
			return true
		}
		for _, child := range node {
			if legionObservationPlanHasBackwardPointRead(child) {
				return true
			}
		}
	case []any:
		for _, child := range node {
			if legionObservationPlanHasBackwardPointRead(child) {
				return true
			}
		}
	}
	return false
}

func TestLegionObservationStreamingWindowHasAKeyedPredecessorPlan(t *testing.T) {
	// Not parallel: this records the restricted route's wall-clock time over 10,000 rows.
	w, now := legionPopulationWorld(t)
	seedLegionObservation(t, w.database, "PUBA", "PUBA-1", legion.FieldPhase, `"admitted"`, now.Add(-time.Second))
	legionExec(t, w.database, `
		insert into legion_observations (project, issue_key, field, value, observed_at)
		select 'PUBA', 'PUBA-1', 'phase',
			to_jsonb(case when point % 2 = 0 then 'planning'::text else 'implementing'::text end),
			$1::timestamptz + point * interval '1 microsecond'
		from generate_series(1, 10000) point
	`, now)
	legionExec(t, w.database, `analyze legion_observations`)
	arguments := []any{"PUBA", now, now.Add(time.Minute), nil, legion.FieldPhase, nil, nil, legionObservationReferenceFields, legionObservationReferencePaths, legionObservationReferenceKinds}
	for _, statement := range []struct {
		name string
		sql  string
		args []any
	}{
		{"metadata", LegionObservationsMetadataQuery, arguments},
		{"stream", LegionObservationsStreamQuery, arguments[:7]},
	} {
		var raw json.RawMessage
		if err := w.database.Pool.QueryRow(t.Context(), "explain (format json) "+statement.sql, statement.args...).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var plan any
		if err := json.Unmarshal(raw, &plan); err != nil {
			t.Fatal(err)
		}
		t.Logf("%s predecessor plan: %s", statement.name, raw)
		if !legionObservationPlanHasBackwardPointRead(plan) {
			t.Errorf("%s has no backward keyed read through legion_observations_point: %s", statement.name, raw)
		}
	}
	makeRLSPrivate(t, w.database, w.served.deps.Events, "PRIV")
	query := legionHistoryQuery(legion.FieldPhase, now, now.Add(time.Minute), "&limit=1")
	for _, version := range []string{"v1", "v2"} {
		started := time.Now()
		response := w.ok(t, "bob", http.MethodGet, "/api/"+version+"/projects/PUBA/legion/observations"+query, nil, http.StatusOK)
		elapsed := time.Since(started)
		got := decodeBody[page[legionObservationItem]](t, response)
		if got.Total != 10000 || len(got.Items) != 1 {
			t.Errorf("streamed history = total %d, page length %d, want 10000/1", got.Total, len(got.Items))
		}
		t.Logf("%s restricted history: input_rows=10000 kept_rows=%d retained_rows=%d elapsed=%s", version, got.Total, len(got.Items), elapsed)
	}
}

func legionTypedReferenceKeys(keys legionReferenceKeys) []string {
	var named []string
	for kind, values := range map[string][]string{"issue": keys.issues, "ask": keys.asks, "artifact": keys.artifacts} {
		for _, key := range values {
			if key != "" {
				named = append(named, kind+":"+key)
			}
		}
	}
	return distinctKeys(named)
}

// seedLegionWaitTargets makes a real ask and uses the issue's real primary document as its gate.
func seedLegionWaitTargets(t *testing.T, w hiddenParentWorld, issue, ask string) string {
	t.Helper()
	legionExec(t, w.database, `insert into asks (id, issue_key, author, question)
		values ($1, $2, '{"kind":"user","id":"alice"}', 'When may this work resume?')`, ask, issue)
	return decodeBody[model.Issue](t, w.ok(t, "alice", http.MethodGet, "/api/v1/issues/"+issue, nil, http.StatusOK)).PrimaryArtifactID
}

func legionPopulationIssue(t *testing.T, w hiddenParentWorld, login, version, key string) legionIssueResponse {
	t.Helper()
	target := "/api/" + version + "/issues/" + key
	if version == "v1" {
		target += "/legion"
	} else {
		target += "?include=legion"
	}
	raw := w.ok(t, login, http.MethodGet, target, nil, http.StatusOK).Body.Bytes()
	if version == "v2" {
		var body struct {
			Legion json.RawMessage `json:"legion"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		raw = body.Legion
	}
	decodeLegionIssue(t, raw)
	var answer legionIssueResponse
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatal(err)
	}
	return answer
}

func TestLegionCurrentHiddenAskReadsAsAMissingAsk(t *testing.T) {
	t.Parallel()
	w, now := legionPopulationWorld(t)
	const hiddenAsk = "71000000-0000-4000-8000-000000000001"
	const missingAsk = "71000000-0000-4000-8000-000000000002"
	seedLegionWaitTargets(t, w, "PRIV-1", hiddenAsk)
	seedLegionObservation(t, w.database, "PUBA", "PUBA-4", legion.FieldPhase, `"awaiting_person"`, now)
	wait := func(ask string) string {
		return fmt.Sprintf(`{"kind":"ask","ask":%q,"since":"2026-12-01T11:00:00Z","answeredBy":"a person"}`, ask)
	}
	seedLegionObservation(t, w.database, "PUBA", "PUBA-4", legion.FieldWaitingOn, wait(hiddenAsk), now)
	legionPopulationBoards(t, w, func(t *testing.T, board legionBoardResponse) {
		card := legionCard(t, board, "PUBA-4")
		if card.WaitingOn == nil || card.WaitingOn.Kind != "ask" || card.WaitingOn.Since == nil {
			t.Errorf("the card lost non-reference wait facts: %+v", card.WaitingOn)
		}
	})
	before := map[string]legionIssueResponse{}
	for _, version := range []string{"v1", "v2"} {
		before[version] = legionPopulationIssue(t, w, "bob", version, "PUBA-4")
		state := before[version].State
		if state == nil || state.WaitingOn == nil || state.WaitingOn.Ask != "" || state.WaitingOn.Kind != "ask" ||
			state.WaitingOn.Since == nil || state.WaitingOn.AnsweredBy != "a person" {
			t.Errorf("%s hidden ask retained an id or lost other facts: %+v", version, state)
		}
		owner := legionPopulationIssue(t, w, "alice", version, "PUBA-4")
		if owner.State == nil || owner.State.WaitingOn == nil || owner.State.WaitingOn.Ask != hiddenAsk {
			t.Errorf("%s owner lost its visible ask: %+v", version, owner.State)
		}
	}
	seedLegionObservation(t, w.database, "PUBA", "PUBA-4", legion.FieldWaitingOn, wait(missingAsk), now.Add(time.Minute))
	for _, version := range []string{"v1", "v2"} {
		missing := legionPopulationIssue(t, w, "bob", version, "PUBA-4")
		first, _ := json.Marshal(before[version])
		second, _ := json.Marshal(missing)
		if !sameJSON(first, second) {
			t.Errorf("%s hidden ask = %s, missing ask = %s; want identical wait answers", version, first, second)
		}
		owner := legionPopulationIssue(t, w, "alice", version, "PUBA-4")
		if owner.State == nil || owner.State.WaitingOn == nil || owner.State.WaitingOn.Ask != "" {
			t.Errorf("%s owner retained the missing ask: %+v", version, owner.State)
		}
		full := legionFullSystemIssue(t, w, "PUBA-4")
		if full.State == nil || full.State.WaitingOn == nil || full.State.WaitingOn.Ask != missingAsk {
			t.Errorf("%s full-system reader lost the recorded ask: %+v", version, full.State)
		}
	}
}

func TestLegionGateWaitOmitsTheHiddenDocumentAndVersionTogether(t *testing.T) {
	t.Parallel()
	w, now := legionPopulationWorld(t)
	gate := seedLegionWaitTargets(t, w, "PRIV-1", "72000000-0000-4000-8000-000000000001")
	value := fmt.Sprintf(`{"kind":"gate","artifactId":%q,"gateVersion":17,"since":"2026-12-01T11:00:00Z","answeredBy":"approved"}`, gate)
	seedLegionObservation(t, w.database, "PUBA", "PUBA-4", legion.FieldPhase, `"awaiting_person"`, now)
	seedLegionObservation(t, w.database, "PUBA", "PUBA-4", legion.FieldWaitingOn, value, now)
	legionPopulationHistories(t, w, legionHistoryQuery(legion.FieldWaitingOn, now, now.Add(time.Hour), ""), 1,
		func(t *testing.T, got page[legionObservationItem]) {
			if got.Total != 1 || len(got.Items) != 1 {
				t.Fatalf("gate history = %+v, want one wait", got)
			}
			var wait map[string]json.RawMessage
			if err := json.Unmarshal(got.Items[0].Value, &wait); err != nil {
				t.Fatal(err)
			}
			if _, held := wait["artifactId"]; held {
				t.Errorf("historical gate retained its hidden document: %s", got.Items[0].Value)
			}
			if _, held := wait["gateVersion"]; held {
				t.Errorf("historical gate retained its hidden document's version: %s", got.Items[0].Value)
			}
		})
	for _, version := range []string{"v1", "v2"} {
		issue := legionPopulationIssue(t, w, "bob", version, "PUBA-4")
		if issue.State == nil || issue.State.WaitingOn == nil {
			t.Fatalf("%s lost the gate wait", version)
		}
		wait := issue.State.WaitingOn
		if wait.ArtifactID != "" || wait.GateVersion != nil || wait.Kind != "gate" || wait.Since == nil || wait.AnsweredBy != "approved" {
			t.Errorf("%s gate wait = %+v, want document and version omitted with all other facts", version, wait)
		}
		owner := legionPopulationIssue(t, w, "alice", version, "PUBA-4")
		if owner.State == nil || owner.State.WaitingOn == nil || owner.State.WaitingOn.ArtifactID != gate ||
			owner.State.WaitingOn.GateVersion == nil || *owner.State.WaitingOn.GateVersion != 17 {
			t.Errorf("%s owner lost its visible gate fields: %+v", version, owner.State)
		}
	}
}

func TestLegionHistoricalHiddenAskOnlyChangeLeavesNoRow(t *testing.T) {
	t.Parallel()
	w, now := legionPopulationWorld(t)
	const hiddenAsk = "73000000-0000-4000-8000-000000000001"
	seedLegionWaitTargets(t, w, "PRIV-1", hiddenAsk)
	seedLegionObservation(t, w.database, "PUBA", "PUBA-4", legion.FieldWaitingOn, `{"kind":"ask","since":"2026-12-01T11:00:00Z"}`, now)
	seedLegionObservation(t, w.database, "PUBA", "PUBA-4", legion.FieldWaitingOn,
		fmt.Sprintf(`{"kind":"ask","ask":%q,"since":"2026-12-01T11:00:00Z"}`, hiddenAsk), now.Add(time.Minute))
	legionPopulationHistories(t, w, legionHistoryQuery(legion.FieldWaitingOn, now, now.Add(time.Hour), ""), 2,
		func(t *testing.T, got page[legionObservationItem]) {
			if got.Total != 1 || len(got.Items) != 1 || !got.Items[0].ObservedAt.Equal(now) {
				t.Errorf("hidden-ask-only change = %+v, want first wait alone and total 1", got)
			}
		})
}

func TestLegionHistoricalValuesOmitUnknownMembersAndKinds(t *testing.T) {
	t.Parallel()
	w, now := legionPopulationWorld(t)
	for _, item := range []struct{ field, value string }{
		{legion.FieldAdmission, `{"cap":1,"waiting":["PUBA-1"],"future":"PRIV-1","rank":{"order":["PUBA-1"],"future":"PRIV-1"}}`},
		{legion.FieldWaitingOn, `{"kind":"ask","since":"2026-12-01T11:00:00Z","future":"PRIV-1"}`},
		{"future_kind", `{"issue":"PRIV-1"}`},
	} {
		seedLegionObservation(t, w.database, "PUBA", "PUBA-4", item.field, item.value, now)
	}
	legionPopulationHistories(t, w, legionHistoryQuery("", now, now.Add(time.Hour), ""), 3,
		func(t *testing.T, got page[legionObservationItem]) {
			if got.Total != 2 || len(got.Items) != 2 {
				t.Errorf("known history kinds = %+v, want admission and waiting_on only", got)
			}
			for _, item := range got.Items {
				if item.Field == "future_kind" || strings.Contains(string(item.Value), "PRIV-1") || strings.Contains(string(item.Value), `"future"`) {
					t.Errorf("restricted history passed an undeclared member or kind: %+v", item)
				}
			}
		})
}

func TestLegionCustomClaimHistoryKeepsItsEndAndOmitsUnsupportedShapes(t *testing.T) {
	t.Parallel()
	w, now := legionPopulationWorld(t)
	field := legion.ClaimFieldPrefix + "security"
	seedLegionObservation(t, w.database, "PUBA", "PUBA-1", field, `"working"`, now)
	seedLegionObservation(t, w.database, "PUBA", "PUBA-1", field, `null`, now.Add(time.Minute))
	query := legionHistoryQuery(field, now, now.Add(time.Hour), "")
	public := map[string]string{}
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/projects/PUBA/legion/observations" + query
		public[version] = w.ok(t, "alice", http.MethodGet, path, nil, http.StatusOK).Body.String()
	}
	makeRLSPrivate(t, w.database, w.served.deps.Events, "PRIV")
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			path := "/api/" + version + "/projects/PUBA/legion/observations" + query
			for _, login := range []string{"alice", "bob"} {
				response := w.ok(t, login, http.MethodGet, path, nil, http.StatusOK)
				if got := decodeBody[page[legionObservationItem]](t, response); got.Total != 2 || len(got.Items) != 2 {
					t.Errorf("%s claim.security history = %+v, want working and its null end", login, got)
				}
				if got := response.Body.String(); got != public[version] {
					t.Errorf("%s claim.security history = %s, want unchanged %s", login, got, public[version])
				}
			}
		})
	}
	invalid := legion.ClaimFieldPrefix + "invalid"
	seedLegionObservation(t, w.database, "PUBA", "PUBA-1", invalid, `{"future":"PRIV-1"}`, now)
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/projects/PUBA/legion/observations" + legionHistoryQuery(invalid, now, now.Add(time.Hour), "")
		got := decodeBody[page[legionObservationItem]](t, w.ok(t, "bob", http.MethodGet, path, nil, http.StatusOK))
		if got.Total != 0 || len(got.Items) != 0 {
			t.Errorf("%s unsupported claim shape survived: %+v", version, got)
		}
	}
}

func TestLegionHistoryDeclarationCoversEveryWriterKind(t *testing.T) {
	t.Parallel()
	root := "PUBA-1"
	state := legion.State{
		Admission: &legion.Admission{}, Settings: map[string]json.RawMessage{},
		Issues: map[string]legion.Issue{
			root: {
				Phase: legion.PhaseAdmitted, StepRole: "security", Tree: &root, Slot: &legion.Slot{Index: 0},
				WaitingOn: json.RawMessage(`{"kind":"ask"}`), Architect: &legion.Claim{State: "working"},
				Workers: map[string]legion.Worker{"security": {Claim: legion.Claim{State: "working"}}},
			},
		},
	}
	seen := map[string]bool{}
	for _, observation := range state.Observations() {
		kind := legionObservationKindOf(observation.Field)
		if kind == nil {
			t.Errorf("writer field %s has no history declaration", observation.Field)
			continue
		}
		seen[kind.field] = true
	}
	for _, kind := range legionObservationKinds {
		if !seen[kind.field] {
			t.Errorf("declaration %s has no populated writer observation", kind.field)
		}
	}
}

func TestLegionSettingsUseTheSameVisibleProjectionOnBoardAndHistory(t *testing.T) {
	t.Parallel()
	w, now := legionPopulationWorld(t)
	value := `{"project":"PUBA","runtime":{"kubernetes":{"sandbox":{"type":"gvisor","canary_issues":["PUBA-1","PRIV-1","MISSING-1"],"future":"PRIV-1"}}},"projects":{"PUBA":{"production_check":"tester"},"PRIV":{"production_check":"off"}},"worker_backends":{"security":"omp"},"future":"PRIV-1"}`
	seedLegionObservation(t, w.database, "PUBA", "", legion.FieldSettings, value, now)
	check := func(t *testing.T, raw []byte, owner bool) {
		t.Helper()
		var settings struct {
			Runtime struct {
				Kubernetes struct {
					Sandbox struct {
						Type   string   `json:"type"`
						Canary []string `json:"canary_issues"`
					} `json:"sandbox"`
				} `json:"kubernetes"`
			} `json:"runtime"`
			Projects       map[string]json.RawMessage `json:"projects"`
			WorkerBackends map[string]string          `json:"worker_backends"`
		}
		if err := json.Unmarshal(raw, &settings); err != nil {
			t.Fatal(err)
		}
		wantCanaries, wantProjects := []string{"PUBA-1"}, 1
		if owner {
			wantCanaries, wantProjects = []string{"PUBA-1", "PRIV-1"}, 2
		}
		if !slices.Equal(settings.Runtime.Kubernetes.Sandbox.Canary, wantCanaries) {
			t.Errorf("visible canaries = %v, want %v", settings.Runtime.Kubernetes.Sandbox.Canary, wantCanaries)
		}
		if len(settings.Projects) != wantProjects || settings.Projects["PUBA"] == nil || owner && settings.Projects["PRIV"] == nil {
			t.Errorf("visible settings projects = %v, want %d owned/visible entries", settings.Projects, wantProjects)
		}
		if strings.Contains(string(raw), `"future"`) {
			t.Errorf("settings forwarded an unknown member: %s", raw)
		}
		if settings.WorkerBackends["security"] != "omp" || settings.Runtime.Kubernetes.Sandbox.Type != "gvisor" {
			t.Errorf("settings lost declared non-reference values: %s", raw)
		}
	}
	// Capture the board before the history helper makes the project private.
	boards := map[string]string{}
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/projects/PUBA/legion/board"
		boards[version] = w.ok(t, "alice", http.MethodGet, path, nil, http.StatusOK).Body.String()
		if got := w.ok(t, "bob", http.MethodGet, path, nil, http.StatusOK).Body.String(); got != boards[version] {
			t.Errorf("all-public settings board = %s, want %s", got, boards[version])
		}
	}
	legionPopulationHistories(t, w, legionHistoryQuery(legion.FieldSettings, now, now.Add(time.Hour), ""), 1,
		func(t *testing.T, got page[legionObservationItem]) {
			if got.Total != 1 || len(got.Items) != 1 {
				t.Fatalf("settings history = %+v, want one row", got)
			}
			check(t, got.Items[0].Value, false)
		})
	fullBoard := legionProofJSON(t, legionBoardCompute(legionFullSystemBoard(t, w), now))
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/projects/PUBA/legion/board"
		if fullBoard != boards[version] {
			t.Errorf("full-system settings board = %s, want unchanged %s", fullBoard, boards[version])
		}
		board := decodeBody[legionBoardResponse](t, w.ok(t, "bob", http.MethodGet, path, nil, http.StatusOK))
		raw, err := json.Marshal(board.Settings)
		if err != nil {
			t.Fatal(err)
		}
		check(t, raw, false)
		owner := decodeBody[legionBoardResponse](t, w.ok(t, "alice", http.MethodGet, path, nil, http.StatusOK))
		raw, err = json.Marshal(owner.Settings)
		if err != nil {
			t.Fatal(err)
		}
		check(t, raw, true)
		historyPath := "/api/" + version + "/projects/PUBA/legion/observations" + legionHistoryQuery(legion.FieldSettings, now, now.Add(time.Hour), "")
		ownerHistory := decodeBody[page[legionObservationItem]](t, w.ok(t, "alice", http.MethodGet, historyPath, nil, http.StatusOK))
		if ownerHistory.Total != 1 || len(ownerHistory.Items) != 1 {
			t.Fatalf("owner settings history = %+v, want one row", ownerHistory)
		}
		check(t, ownerHistory.Items[0].Value, true)
	}
}

func TestLegionHistoricalHiddenCanaryOnlyChangeLeavesNoRow(t *testing.T) {
	t.Parallel()
	w, now := legionPopulationWorld(t)
	for index, canaries := range []string{`["PUBA-1"]`, `["PUBA-1","PRIV-1"]`} {
		seedLegionObservation(t, w.database, "PUBA", "", legion.FieldSettings,
			`{"project":"PUBA","runtime":{"kubernetes":{"sandbox":{"canary_issues":`+canaries+`}}}}`,
			now.Add(time.Duration(index)*time.Minute))
	}
	legionPopulationHistories(t, w, legionHistoryQuery(legion.FieldSettings, now, now.Add(time.Hour), ""), 2,
		func(t *testing.T, got page[legionObservationItem]) {
			if got.Total != 1 || len(got.Items) != 1 || !got.Items[0].ObservedAt.Equal(now) {
				t.Errorf("hidden-canary-only history = %+v, want first settings row alone and total 1", got)
			}
		})
}

func legionSettingsPathDeclared(path []string) bool {
	for _, member := range legionObservationKindOf(legion.FieldSettings).members {
		if len(path) > len(member.path) {
			continue
		}
		matches := true
		for index, step := range path {
			if member.path[index] != step && member.path[index] != "#" {
				matches = false
				break
			}
		}
		if matches {
			return true
		}
	}
	return false
}

func legionSettingsTypedRolePaths(t *testing.T) [][]string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "../../../../daemon/internal/api/settings.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	types := map[string]ast.Expr{}
	for _, declaration := range file.Decls {
		if group, ok := declaration.(*ast.GenDecl); ok {
			for _, specification := range group.Specs {
				if named, ok := specification.(*ast.TypeSpec); ok {
					types[named.Name.Name] = named.Type
				}
			}
		}
	}
	nameOf := func(field *ast.Field) string {
		if len(field.Names) != 1 {
			t.Fatal("the settings role guard needs an explicit named field")
		}
		name := field.Names[0].Name
		if !ast.IsExported(name) {
			return "-"
		}
		if field.Tag != nil {
			tag, err := strconv.Unquote(field.Tag.Value)
			if err != nil {
				t.Fatal(err)
			}
			if tagged := strings.Split(reflect.StructTag(tag).Get("json"), ",")[0]; tagged != "" {
				name = tagged
			}
		}
		return name
	}
	var paths [][]string
	resolving := map[string]bool{}
	var visit func(ast.Expr, []string)
	visit = func(expression ast.Expr, path []string) {
		paths = append(paths, path)
		switch expression := expression.(type) {
		case *ast.ArrayType:
			visit(expression.Elt, append(slices.Clone(path), "*"))
		case *ast.MapType:
			visit(expression.Value, append(slices.Clone(path), "#"))
		case *ast.StarExpr:
			visit(expression.X, path)
		case *ast.StructType:
			for _, field := range expression.Fields.List {
				if name := nameOf(field); name != "-" {
					visit(field.Type, append(slices.Clone(path), name))
				}
			}
		case *ast.Ident:
			switch expression.Name {
			case "string", "bool", "int", "int64", "float64":
			default:
				definition, present := types[expression.Name]
				if !present || resolving[expression.Name] {
					t.Fatalf("unclassified settings role type %s", expression.Name)
				}
				resolving[expression.Name] = true
				visit(definition, path)
				delete(resolving, expression.Name)
			}
		default:
			t.Fatalf("unclassified settings role type %T", expression)
		}
	}
	settings, ok := types["Settings"].(*ast.StructType)
	if !ok {
		t.Fatal("the daemon Settings type is not a struct")
	}
	seen := map[string]bool{}
	for _, field := range settings.Fields.List {
		name := nameOf(field)
		if name == "roles" || name == "role_types" {
			seen[name] = true
			visit(field.Type, []string{name})
		}
	}
	if !seen["roles"] || !seen["role_types"] {
		t.Fatal("the typed role guard did not read both roles and role_types")
	}
	return paths
}

func TestLegionSettingsDeclarationCoversThePublishedAndTypedRoleShapes(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../../contracts/fixtures/daemon-api/state.json")
	if err != nil {
		t.Fatal(err)
	}
	var state struct {
		Settings json.RawMessage `json:"settings"`
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	value, err := legionObservationValue(state.Settings)
	if err != nil {
		t.Fatal(err)
	}
	paths := legionSettingsTypedRolePaths(t)
	var visit func(any, []string)
	visit = func(value any, path []string) {
		paths = append(paths, path)
		switch value := value.(type) {
		case map[string]any:
			for name, child := range value {
				visit(child, append(slices.Clone(path), name))
			}
		case []any:
			elementPath := append(slices.Clone(path), "*")
			paths = append(paths, elementPath)
			for _, child := range value {
				visit(child, elementPath)
			}
		}
	}
	visit(value, nil)
	references, err := legionObservationKeys(legionObservationItem{Field: legion.FieldSettings, Value: state.Settings})
	if err != nil {
		t.Fatal(err)
	}
	population := legionPopulation{
		restricted: true, viewer: model.Viewer{All: true},
		judged: referenceSight{issues: map[string]bool{}},
	}
	for _, key := range references.issues {
		population.judged.issues[key] = true
	}
	projected, err := projectLegionObservationValue(population, legion.FieldSettings, state.Settings)
	if err != nil {
		t.Fatal(err)
	}
	if !sameJSON(projected, state.Settings) {
		t.Errorf("declared settings lost a published value:\n%s\nwant:\n%s", projected, state.Settings)
	}
	for _, path := range paths {
		if !legionSettingsPathDeclared(path) {
			t.Errorf("published or typed settings path %s is neither declared nor explicitly excluded", strings.Join(path, "."))
		}
	}
}

func TestLegionObservationHistoryReusesItsViewerScopedTransaction(t *testing.T) {
	t.Parallel()
	w, now := legionPopulationWorld(t)
	seedLegionObservation(t, w.database, "PUBA", "PUBA-4", legion.FieldPhase, `"admitted"`, now)
	seedLegionObservation(t, w.database, "PUBA", "PUBA-4", legion.FieldPhase, `"planning"`, now.Add(time.Minute))
	makeRLSPrivate(t, w.database, w.served.deps.Events, "PRIV")
	viewer := model.Viewer{Person: "bob", Open: true, AnyPrivate: true, Sees: []string{"PUBA"}}
	ctx := store.WithTransactionTracking(store.WithViewer(t.Context(), viewer))
	tx, err := w.served.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	arguments := []any{"PUBA", now, now.Add(time.Hour), nil, legion.FieldPhase, nil, nil, 10, 0}
	items, total, err := readVisibleLegionObservations(ctx, tx, arguments, legionObservationsQuery{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(items) != 2 {
		t.Errorf("history inside the caller's transaction = %d/%d, want 2/2", total, len(items))
	}
	var isolation, readOnly, role string
	if err := tx.QueryRow(ctx, `select current_setting('transaction_isolation'),
		current_setting('transaction_read_only'), current_user`).Scan(&isolation, &readOnly, &role); err != nil {
		t.Fatalf("history ended or replaced its caller's transaction: %v", err)
	}
	if isolation != "repeatable read" || readOnly != "on" || role != "dispatch_app" {
		t.Errorf("history transaction = %s/%s/%s, want repeatable read/on/dispatch_app", isolation, readOnly, role)
	}
}

func legionProofJSON(t *testing.T, value any) string {
	t.Helper()
	response := httptest.NewRecorder()
	WriteJSON(response, http.StatusOK, value)
	if response.Code != http.StatusOK {
		t.Fatalf("encode the full-system core answer: %d %s", response.Code, response.Body.String())
	}
	return response.Body.String()
}

func legionFullSystemBoard(t *testing.T, w hiddenParentWorld) *legionBoardPopulation {
	t.Helper()
	ctx := store.WithViewer(t.Context(), *model.ServerViewer)
	population, err := w.served.readLegionBoard(ctx, "PUBA", w.served.clock().Now())
	if err != nil {
		t.Fatal(err)
	}
	return population
}

func legionFullSystemIssue(t *testing.T, w hiddenParentWorld, key string) legionIssueResponse {
	t.Helper()
	answer, err := w.served.readLegionIssue(store.WithViewer(t.Context(), *model.ServerViewer), key)
	if err != nil {
		t.Fatal(err)
	}
	return answer
}

func legionFullSystemHistory(t *testing.T, w hiddenParentWorld, queryString string) page[legionObservationItem] {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/projects/PUBA/legion/observations"+queryString, nil)
	query, err := readLegionObservationsQuery(request)
	if err != nil {
		t.Fatal(err)
	}
	items, total, err := readLegionObservations(store.WithViewer(t.Context(), *model.ServerViewer), w.served.deps.Store.Pool, "PUBA", query)
	if err != nil {
		t.Fatal(err)
	}
	return newPage(items, total, pageQuery{Limit: query.Limit, Offset: query.Offset})
}

func assertLegionFullSystemIssueBodies(t *testing.T, w hiddenParentWorld, public map[string]string) {
	t.Helper()
	full := strings.TrimSpace(legionProofJSON(t, legionFullSystemIssue(t, w, "PUBA-4")))
	for target, body := range public {
		raw := []byte(body)
		if strings.HasPrefix(target, "/api/v2/") {
			var answer struct {
				Legion json.RawMessage `json:"legion"`
			}
			if err := json.Unmarshal(raw, &answer); err != nil {
				t.Fatal(err)
			}
			raw = answer.Legion
		}
		if strings.TrimSpace(string(raw)) != full {
			t.Errorf("%s full-system Legion core = %s, want its complete all-public HTTP Legion body %s", target, full, raw)
		}
	}
}

// The owner sees every existing issue key in these fixtures, but is still a restricted HTTP
// viewer once PRIV is private. Counts and waiting reasons therefore use the visible inputs.
func assertLegionOwnerBoard(t *testing.T, board legionBoardResponse, raw *legionBoardPopulation) {
	t.Helper()
	cards := map[string]legionBoardCard{}
	queue := 0
	for _, column := range board.Columns {
		if column.ID == legion.ColumnQueue {
			queue = len(column.Cards)
		}
		for _, card := range column.Cards {
			cards[card.Key] = card
		}
	}
	slots, trees, p0 := 0, 0, 0
	if raw.admission != nil {
		trees = len(raw.admission.Trees)
		for _, key := range raw.admission.Active {
			if card, held := cards[key]; held && card.ResolvedPriority != nil && *card.ResolvedPriority == 0 {
				p0++
			}
		}
	}
	if raw.admission != nil && len(raw.admission.Active) > 0 {
		slots = len(raw.admission.Active)
	} else {
		for _, issue := range raw.issues {
			if issue.state.Slot != nil {
				slots++
			}
		}
	}
	if board.Header.SlotsInUse != slots || board.Header.Trees != trees || board.Header.QueueLength != queue {
		t.Errorf("owner counts = %+v, want visible slots/trees/Queue cards %d/%d/%d", board.Header, slots, trees, queue)
	}
	if raw.admission != nil && (board.Header.P0Holders == nil || *board.Header.P0Holders != p0) ||
		raw.admission == nil && board.Header.P0Holders != nil {
		t.Errorf("owner p0_holders = %v, want its visible-card count %d, null only without a block", board.Header.P0Holders, p0)
	}
	if len(board.Issues) != len(raw.facts) {
		t.Errorf("owner lost facts it sees: %d entries, want %d", len(board.Issues), len(raw.facts))
	}
	for key, fact := range board.Issues {
		reason := ""
		if card, held := cards[key]; held && card.Waiting != nil {
			reason = card.Waiting.Reason
		}
		if fact.WaitingReason != reason {
			t.Errorf("owner facts[%s].waiting_reason = %q, want its newest card reason %q", key, fact.WaitingReason, reason)
		}
	}
}

func assertLegionOwnerHistory(t *testing.T, history page[legionObservationItem]) {
	t.Helper()
	for _, item := range history.Items {
		if legionObservationKindOf(item.Field) == nil {
			t.Errorf("owner history retained an unknown field kind: %+v", item)
		}
		if item.Field == legion.FieldAdmission && string(item.Value) != "null" {
			var value map[string]json.RawMessage
			if err := json.Unmarshal(item.Value, &value); err != nil {
				t.Fatal(err)
			}
			if string(value["p0Holders"]) != "null" {
				t.Errorf("owner historical p0Holders = %s, want null even though it sees every named key", value["p0Holders"])
			}
		}
	}
}

func TestLegionRestrictedCurrentWaitKeepsMalformedKnownFieldRejection(t *testing.T) {
	// Not parallel: it records the process's default logger through logtest.SetDefault.
	w, now := legionPopulationWorld(t)
	gate := seedLegionWaitTargets(t, w, "PRIV-1", "74000000-0000-4000-8000-000000000001")
	raw := fmt.Sprintf(`{"kind":"gate","artifactId":%q,"gateVersion":"7","since":"2026-12-01T11:00:00Z"}`, gate)
	seedLegionObservation(t, w.database, "PUBA", "PUBA-4", legion.FieldPhase, `"awaiting_person"`, now)
	seedLegionObservation(t, w.database, "PUBA", "PUBA-4", legion.FieldWaitingOn, raw, now)
	makeRLSPrivate(t, w.database, w.served.deps.Events, "PRIV")
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	for _, version := range []string{"v1", "v2"} {
		for _, login := range []string{"alice", "bob"} {
			from := len(records.Records())
			answer := legionPopulationIssue(t, w, login, version, "PUBA-4")
			if answer.State == nil || answer.State.WaitingOn != nil || answer.State.Phase != legion.PhaseAwaitingPerson {
				t.Errorf("%s %s repaired a malformed known member into a valid wait: %+v", version, login, answer.State)
			}
			var warnings []slog.Record
			for _, record := range records.Records()[from:] {
				named := false
				record.Attrs(func(attr slog.Attr) bool {
					named = named || attr.Key == "issue" && attr.Value.String() == "PUBA-4"
					return true
				})
				if named && record.Level == slog.LevelWarn {
					warnings = append(warnings, record)
				}
			}
			if len(warnings) != 1 {
				t.Fatalf("%s %s malformed wait logged %d warnings, want exactly one", version, login, len(warnings))
			}
			text := warnings[0].Message
			warnings[0].Attrs(func(attr slog.Attr) bool {
				text += " " + attr.Key + "=" + attr.Value.String()
				return true
			})
			for _, value := range []string{"gate", gate, "7", "2026-12-01T11:00:00Z"} {
				if strings.Contains(text, value) {
					t.Errorf("%s %s malformed-wait warning holds an object value %q: %s", version, login, value, text)
				}
			}
			from = len(records.Records())
			board := decodeBody[legionBoardResponse](t, w.ok(t, login, http.MethodGet,
				"/api/"+version+"/projects/PUBA/legion/board", nil, http.StatusOK))
			card := legionCard(t, board, "PUBA-4")
			if card.WaitingOn == nil || card.WaitingOn.Kind != "gate" || card.WaitingOn.Since == nil {
				t.Errorf("%s %s changed the board's narrower wait decoder: %+v", version, login, card.WaitingOn)
			}
			for _, record := range records.Records()[from:] {
				record.Attrs(func(attr slog.Attr) bool {
					if attr.Key == "issue" && attr.Value.String() == "PUBA-4" && record.Level == slog.LevelWarn {
						t.Errorf("%s %s board called the issue's stricter decoder: %s", version, login, record.Message)
					}
					return true
				})
			}
		}
	}
}
