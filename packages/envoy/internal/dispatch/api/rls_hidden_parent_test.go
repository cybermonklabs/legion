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

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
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
	return newHiddenParentWorldOn(t, private, testServerOptions{}, then)
}

// newHiddenParentWorldOn is newHiddenParentWorldThen on a server built from serving, whose store
// and identity it sets.
func newHiddenParentWorldOn(t *testing.T, private bool, serving testServerOptions, then func(hiddenParentWorld)) hiddenParentWorld {
	t.Helper()
	database := storetest.Open(t)
	serving.store, serving.identity = database, headerIdentity(database)
	handler, _, deps, served := newRegisteredTestServer(t, serving)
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

// eventPagesGet is login's GET of target on w, as equalEventPagesToIssueRoute sends its reads.
func (w hiddenParentWorld) eventPagesGet(t *testing.T, login string) func(string) *httptest.ResponseRecorder {
	return func(target string) *httptest.ResponseRecorder {
		t.Helper()
		return w.send(t, login, http.MethodGet, target, nil)
	}
}

func (w hiddenParentWorld) childAddedSeq(t *testing.T, parent, child string) int {
	t.Helper()
	events := decodeBody[struct {
		Items []struct {
			Seq     int    `json:"seq"`
			Type    string `json:"type"`
			Payload struct {
				ChildKey string `json:"child_key"`
			} `json:"payload"`
		} `json:"items"`
	}](t, w.ok(t, "alice", http.MethodGet, "/api/v2/issues/"+parent+"/events?sort=-seq&limit=200", nil, http.StatusOK)).Items
	for _, event := range events {
		if event.Type == "child.added" && event.Payload.ChildKey == child {
			return event.Seq
		}
	}
	t.Fatalf("alice's feed of %s holds no child.added of %s: %+v", parent, child, events)
	return 0
}

// pageHoldsSeq reports whether page holds the event seq.
func pageHoldsSeq(t *testing.T, page eventPagesTestPage, seq int) bool {
	t.Helper()
	for _, event := range page.Events {
		var held int
		if err := json.Unmarshal(event["seq"], &held); err != nil {
			t.Fatal(err)
		}
		if held == seq {
			return true
		}
	}
	return false
}

func TestEventPagesAnswerAHiddenIssueAsAMissingOne(t *testing.T) {
	t.Parallel()
	w := newHiddenParentWorldThen(t, true, func(w hiddenParentWorld) {
		// Creation records the parent on the child; a move appends the parent's child.added.
		w.ok(t, "alice", http.MethodPatch, "/api/v1/issues/PRIV-2", map[string]any{"parent": nil}, http.StatusOK)
		w.ok(t, "alice", http.MethodPatch, "/api/v1/issues/PRIV-2", map[string]any{"parent": "PUBA-1"}, http.StatusOK)
	})
	mixed := w.ok(t, "bob", http.MethodGet, "/api/v2/events/pages?issue=PUBA-1&issue=PRIV-1&issue=NOPE-9", nil, http.StatusOK)
	var raw struct {
		Pages []json.RawMessage `json:"pages"`
	}
	if err := json.Unmarshal(mixed.Body.Bytes(), &raw); err != nil || len(raw.Pages) != 3 {
		t.Fatalf("bob's pages of PUBA-1, PRIV-1 and NOPE-9: %v, %s", err, mixed.Body.String())
	}
	hidden, missing := string(raw.Pages[1]), string(raw.Pages[2])
	if want := `{"issue_key":"NOPE-9","events":[],"error":{"code":"ISSUE_NOT_FOUND","error":"no issue NOPE-9"}}`; missing != want {
		t.Fatalf("bob's page of a key no issue holds is %s, want %s", missing, want)
	}
	if strings.ReplaceAll(hidden, "PRIV-1", "NOPE-9") != missing {
		t.Errorf("bob's page of PRIV-1 is %s, want the page of a key no issue holds, %s, with PRIV-1 for NOPE-9", hidden, missing)
	}
	alone := w.ok(t, "bob", http.MethodGet, "/api/v2/events/pages?issue=PUBA-1", nil, http.StatusOK)
	var aloneRaw struct {
		Pages []json.RawMessage `json:"pages"`
	}
	if err := json.Unmarshal(alone.Body.Bytes(), &aloneRaw); err != nil || len(aloneRaw.Pages) != 1 || string(aloneRaw.Pages[0]) != string(raw.Pages[0]) {
		t.Errorf("bob's page of PUBA-1 beside PRIV-1 and NOPE-9 is %s, want his page of PUBA-1 alone, %s", raw.Pages[0], alone.Body.String())
	}
	bob := equalEventPagesToIssueRoute(t, w.eventPagesGet(t, "bob"), []string{"PUBA-1"}, nil, 200, alone)
	alice := equalEventPagesToIssueRoute(t, w.eventPagesGet(t, "alice"), []string{"PRIV-1", "PUBA-1"}, nil, 200,
		w.ok(t, "alice", http.MethodGet, "/api/v2/events/pages?issue=PRIV-1&issue=PUBA-1", nil, http.StatusOK))
	if len(alice.Pages[0].Events) == 0 {
		t.Errorf("alice's page of PRIV-1 holds no event, want PRIV-1's own")
	}
	added := w.childAddedSeq(t, "PUBA-1", "PRIV-2")
	if pageHoldsSeq(t, bob.Pages[0], added) || !pageHoldsSeq(t, alice.Pages[1], added) {
		t.Errorf("the child.added of PRIV-2 (seq %d) is on bob's page of PUBA-1: %t, on alice's: %t; want only alice's",
			added, pageHoldsSeq(t, bob.Pages[0], added), pageHoldsSeq(t, alice.Pages[1], added))
	}
}

func TestWithEveryProjectPublicEventPagesAnswerAsOnMain(t *testing.T) {
	t.Parallel()
	w := newHiddenParentWorldThen(t, false, func(w hiddenParentWorld) {
		// Creation records the parent on the child; a move appends the parent's child.added.
		w.ok(t, "alice", http.MethodPatch, "/api/v1/issues/PRIV-2", map[string]any{"parent": nil}, http.StatusOK)
		w.ok(t, "alice", http.MethodPatch, "/api/v1/issues/PRIV-2", map[string]any{"parent": "PUBA-1"}, http.StatusOK)
	})
	target := "/api/v2/events/pages?issue=PUBA-1&issue=PRIV-1"
	bob := w.ok(t, "bob", http.MethodGet, target, nil, http.StatusOK).Body.String()
	if alice := w.ok(t, "alice", http.MethodGet, target, nil, http.StatusOK).Body.String(); bob != alice {
		t.Errorf("bob's %s is not alice's:\n bob   %s\n alice %s", target, cutBody(bob), cutBody(alice))
	}
	pages := equalEventPagesToIssueRoute(t, w.eventPagesGet(t, "bob"), []string{"PUBA-1", "PRIV-1"}, nil, 200,
		w.ok(t, "bob", http.MethodGet, target, nil, http.StatusOK))
	if added := w.childAddedSeq(t, "PUBA-1", "PRIV-2"); !pageHoldsSeq(t, pages.Pages[0], added) {
		t.Errorf("bob's page of PUBA-1 leaves out the child.added of PRIV-2 (seq %d), want it as on main", added)
	}
	missing := w.ok(t, "bob", http.MethodGet, "/api/v2/events/pages?issue=NOPE-9", nil, http.StatusOK).Body.String()
	if !strings.Contains(missing, `"error":{"code":"ISSUE_NOT_FOUND","error":"no issue NOPE-9"}`) {
		t.Errorf("bob's page of a key no issue holds is %s, want ISSUE_NOT_FOUND", missing)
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

func legionObservationPlanHasRowSecurity(node any) bool {
	switch node := node.(type) {
	case map[string]any:
		filter, _ := node["Filter"].(string)
		if node["Relation Name"] == "legion_observations" && strings.Contains(filter, "dispatch_sees_project(") {
			return true
		}
		for _, child := range node {
			if legionObservationPlanHasRowSecurity(child) {
				return true
			}
		}
	case []any:
		for _, child := range node {
			if legionObservationPlanHasRowSecurity(child) {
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
	statements := []struct {
		name string
		sql  string
		args []any
	}{
		{"metadata", LegionObservationsMetadataQuery, arguments},
		{"stream", LegionObservationsStreamQuery, arguments[:7]},
	}
	for _, statement := range statements {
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
	ctx := store.WithTransactionTracking(store.WithViewer(t.Context(), personViewer(t, w.database, "bob")))
	for _, statement := range statements {
		for _, kind := range []string{"custom", "generic"} {
			t.Run(statement.name+" "+kind, func(t *testing.T) {
				tx, err := w.served.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				var raw json.RawMessage
				if kind == "custom" {
					if _, err := tx.Exec(ctx, `set local plan_cache_mode = force_custom_plan`); err != nil {
						t.Fatal(err)
					}
					err = tx.QueryRow(ctx, "explain (analyze, format json) "+statement.sql, statement.args...).Scan(&raw)
				} else {
					// EXPLAIN owns these placeholders; pgx's simple-query path tries to interpolate them.
					results, genericErr := tx.Conn().PgConn().Exec(ctx, "explain (generic_plan, format json) "+statement.sql).ReadAll()
					if genericErr != nil || len(results) != 1 {
						t.Fatalf("%s generic request-role predecessor plan: %d results, %v", statement.name, len(results), genericErr)
					}
					if len(results[0].Rows) != 1 {
						t.Fatalf("%s generic request-role predecessor plan: %d rows, want one", statement.name, len(results[0].Rows))
					}
					if len(results[0].Rows[0]) != 1 {
						t.Fatalf("%s generic request-role predecessor plan: %d columns, want one", statement.name, len(results[0].Rows[0]))
					}
					raw = results[0].Rows[0][0]
				}
				if err != nil {
					t.Fatalf("%s %s request-role predecessor plan: %v", statement.name, kind, err)
				}
				t.Logf("%s %s request-role predecessor plan: %s", statement.name, kind, raw)
				var plan any
				if err := json.Unmarshal(raw, &plan); err != nil {
					t.Fatal(err)
				}
				if !legionObservationPlanHasBackwardPointRead(plan) {
					t.Errorf("%s %s has no backward keyed read through legion_observations_point: %s", statement.name, kind, raw)
				}
				if !legionObservationPlanHasRowSecurity(plan) {
					t.Errorf("%s %s has no legion_observations row-security filter: %s", statement.name, kind, raw)
				}
			})
		}
	}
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

// seedLegionWaitTargets makes a real ask, with the opened event every ask read resolves (seedAsk),
// and uses the issue's real primary document as its gate.
func seedLegionWaitTargets(t *testing.T, w hiddenParentWorld, issue, ask string) string {
	t.Helper()
	seedAsk(t, w.database, issue, ask, "When may this work resume?")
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
	value := `{"project":"PUBA","runtime":{"kubernetes":{"sandbox":{"type":"gvisor","canary_issues":["PUBA-1","PRIV-1","MISSING-1"],"future":"PRIV-1"}}},"projects":{"PUBA":{"production_check":"tester"},"PRIV":{"production_check":"off"}},"worker_backends":{"security":"omp"},"models":["checker-model","PRIV-1"],"future":"PRIV-1"}`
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
			Models         []string                   `json:"models"`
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
		if want := []string{"checker-model", "PRIV-1"}; !slices.Equal(settings.Models, want) {
			t.Errorf("deployment model names = %v, want %v", settings.Models, want)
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

// agentWorkSpec is the spec of each project's agent work issue: a passage an anchored suggestion
// quotes.
const agentWorkSpec = "A passage the agent reads.\n"

// agentMissingKey is an issue key no issue holds.
const agentMissingKey = "NOPE-9"

// The sessions of the agent world that no credential proves, each of which wrote one remark under
// its title (titledActor): agentPrivSession on PRIV's agent work issue alone, agentPubSession on
// PUBA's. The listener holds agentPrivSession as a subscriber of PUBA's work issue and project
// document.
const (
	agentPrivSession = "session-agent-priv"
	agentPubSession  = "session-agent-puba"
)

// agentAskActs are the acts on a block ask that the shared token's rows make, each of an ask of its
// own, whose block id is agentAskBlockID's.
var agentAskActs = []string{"reword", "retract", "resolve"}

// agentAskQuestion is the question of the block ask act is made on.
func agentAskQuestion(act string) string { return "Does the agent " + act + " this?" }

// agentAskBlockID is the block id of the ask act is made on in side's spec. It names the side
// because alice's inbox, which awaitIndexedAskBlock reads, holds both sides' asks.
func agentAskBlockID(side, act string) string { return "ask-" + side + "-" + act }

// agentAskBlock is the `:::ask` block of the ask act is made on in side's spec.
func agentAskBlock(side, act string) string {
	return ":::ask{#" + agentAskBlockID(side, act) + " urgency=\"high\" multiple=\"false\"}\n" + agentAskQuestion(act) + "\n\n- Yes: Go ahead\n- No: Hold it\n:::\n"
}

// agentSubscriber is the session the listener holds as a subscriber of side's owner, "work" for
// its agent work issue or "document" for its project document. version is the API version of the
// session's own removal, "" for PRIV's, which no removal reaches.
func agentSubscriber(side, owner, version string) string {
	session := "session-agent-sub-" + side + "-" + owner
	if version != "" {
		session += "-" + version
	}
	return session
}

// agentWorld is the hidden-parent world on a server that asks an Envoy listener stand-in, with
// what the shared token's writes and reads name on each side of PRIV's visibility, filed while
// every project is public (seed). ids names each target by "<side> <what>", side "priv" or
// "puba". public is what the shared token and alice read while every project was public, by
// "shared <target>" and "alice <target>".
type agentWorld struct {
	hiddenParentWorld
	listener *fakeListener
	ids      map[string]string
	public   map[string]string
}

// newAgentWorld files the agent world and makes PRIV private.
func newAgentWorld(t *testing.T) *agentWorld {
	t.Helper()
	envoyURL, listener := newFakeListener(t, nil, []map[string]any{
		{"session_id": agentPrivSession, "title": sessionTitle(agentPrivSession), "last_seen": 200, "projects": []string{"PRIV"}},
		{"session_id": agentPubSession, "title": sessionTitle(agentPubSession), "last_seen": 100, "projects": []string{"PUBA"}},
	})
	world := &agentWorld{listener: listener, ids: map[string]string{}, public: map[string]string{}}
	world.hiddenParentWorld = newHiddenParentWorldOn(t, true, testServerOptions{envoyURL: envoyURL}, func(w hiddenParentWorld) {
		world.hiddenParentWorld = w
		world.seed(t)
	})
	return world
}

// seed files, while every project is public, an agent work issue of each project with a spec that
// holds a block ask for each act of agentAskActs; on it a suggestion anchored to the spec, a
// floating one, a thread and a resolved thread, each alice's, and a document uploaded to it; a
// project document of each project; PRIV's work issue's Verification document; PUBA issues to
// close, edit, claim and move; each session's remark; and the listener's subscribers. It then
// reads what the shared token and alice read (agentReads).
func (w *agentWorld) seed(t *testing.T) {
	t.Helper()
	if _, err := w.database.Pool.Exec(t.Context(), `insert into session_projects_filled default values`); err != nil {
		t.Fatalf("fill the session ties: %v", err)
	}
	for _, project := range []string{"PRIV", "PUBA"} {
		side := strings.ToLower(project)
		work := createdIssue(t, "file "+project+"'s agent work", w.send(t, "alice", http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": "The agent's work in " + project, "spec": agentWorkSpec, "force": true,
		}))
		w.ids[side+" work"], w.ids[side+" spec"] = work.Key, work.PrimaryArtifactID
		awaitSettled(t, w.database, work.PrimaryArtifactID)
		blocks := make([]string, 0, len(agentAskActs))
		for _, act := range agentAskActs {
			blocks = append(blocks, agentAskBlock(side, act))
		}
		requireTaken(t, "the session's ask blocks in "+work.Key+"'s spec", w.write(t, http.MethodPost, "/api/v1/artifacts/"+work.PrimaryArtifactID+"/edits", map[string]any{
			"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": strings.Join(blocks, "\n")}},
		}), http.StatusOK)
		for _, act := range agentAskActs {
			awaitIndexedAskBlock(t, w.handler, work.PrimaryArtifactID, agentAskBlockID(side, act), agentAskQuestion(act))
			w.ids[side+" ask-"+act] = blockAskID(t, w.handler, work.Key, agentAskBlockID(side, act))
		}
		awaitSettled(t, w.database, work.PrimaryArtifactID)
		w.ids[side+" suggestion"] = w.comment(t, work.Key, map[string]any{
			"body": "Say it plainer.", "suggestion": map[string]any{"replace_with": "A paragraph"},
			"anchor": map[string]any{"artifact": "spec", "quote": "A passage"},
		})
		w.ids[side+" floating"] = w.comment(t, work.Key, map[string]any{"body": "Say it another way.", "suggestion": map[string]any{"replace_with": "Another passage"}})
		w.ids[side+" thread"] = w.comment(t, work.Key, map[string]any{"body": "A thread the agent resolves."})
		resolved := w.comment(t, work.Key, map[string]any{"body": "A thread the agent reopens."})
		w.ok(t, "alice", http.MethodPost, "/api/v1/comments/"+resolved+"/resolve", map[string]any{}, http.StatusOK)
		w.ids[side+" resolved"] = resolved
		awaitSettled(t, w.database, work.PrimaryArtifactID)
		w.ids[side+" notes"] = uploadDocument(t, w.handler, "/api/v1/issues/"+work.Key, "Launch notes", "# Notes\n").Artifact.ID
		document := createProjectDocument(t, w.handler, project, "agent-notes.md", "# Notes\n")
		w.ids[side+" document"], w.ids[side+" slug"] = document.ID, document.Slug
	}
	w.ids["priv verification"] = uploadDocument(t, w.handler, "/api/v1/issues/"+w.ids["priv work"], "verification.md", "# Verification\n").Artifact.ID
	for _, what := range []string{"close", "edit", "claim", "move"} {
		w.ids["puba "+what] = w.fileIssue(t, "PUBA", "The agent's issue to "+what, nil)
	}
	for side, session := range map[string]string{"priv": agentPrivSession, "puba": agentPubSession} {
		requireTaken(t, session+"'s remark", w.write(t, http.MethodPost, "/api/v1/issues/"+w.ids[side+" work"]+"/comments", map[string]any{
			"body": "A remark of the session's own.", "actor": titledActor(session),
		}), http.StatusCreated)
	}
	issueTopic := func(side string) string { return issueSubscriberBase(w.ids[side+" work"]) + ".>" }
	documentTopic := func(side, project string) string { return documentSubscriberBase(project, w.ids[side+" slug"]) + ".>" }
	w.listener.mu.Lock()
	w.listener.interests[agentPrivSession] = []string{issueTopic("puba"), documentTopic("puba", "PUBA")}
	for _, side := range []struct {
		name, project string
		versions      []string
	}{{"priv", "PRIV", []string{""}}, {"puba", "PUBA", []string{"v1", "v2"}}} {
		for _, version := range side.versions {
			w.listener.interests[agentSubscriber(side.name, "work", version)] = []string{issueTopic(side.name)}
			w.listener.interests[agentSubscriber(side.name, "document", version)] = []string{documentTopic(side.name, side.project)}
		}
	}
	w.listener.mu.Unlock()
	// Known-session reads do not refresh the registry copy that supplies titles and session
	// visibility, so populate it through the live list before saving the all-public answers.
	w.read(t, "alice", "/api/v1/agents")
	for _, targets := range w.agentReads() {
		for _, target := range targets {
			w.public["shared "+target] = w.read(t, "", target)
			w.public["alice "+target] = w.read(t, "alice", target)
		}
	}
}

// write is the shared token's request, naming in the body the session sessionActor gives where
// body names no actor.
func (w *agentWorld) write(t *testing.T, method, target string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	if _, named := body["actor"]; !named {
		body["actor"] = sessionActor()
	}
	return agentRequest(t, w.handler, method, target, body, "agent-token")
}

// upload is the shared token's multipart upload of a text file to key's issue, as an agent files
// one: each member a field, the actor its JSON.
func (w *agentWorld) upload(t *testing.T, key string) *httptest.ResponseRecorder {
	t.Helper()
	actor, err := json.Marshal(sessionActor())
	if err != nil {
		t.Fatalf("encode the actor: %v", err)
	}
	body, bodyType, err := apitest.MultipartUpload(map[string]string{"name": "evidence.txt", "actor": string(actor)}, "evidence.txt", "text/plain", []byte("The evidence the agent files.\n"))
	if err != nil {
		t.Fatalf("build the upload: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/"+key+"/artifacts", body)
	request.Header.Set("Content-Type", bodyType)
	request.Header.Set("Authorization", "Bearer agent-token")
	response := httptest.NewRecorder()
	w.handler.ServeHTTP(response, request)
	return response
}

// comment is alice's comment on key's issue with body, answering its id.
func (w *agentWorld) comment(t *testing.T, key string, body map[string]any) string {
	t.Helper()
	return decodeBody[struct {
		ID string `json:"id"`
	}](t, w.ok(t, "alice", http.MethodPost, "/api/v1/issues/"+key+"/comments", body, http.StatusCreated)).ID
}

// read is login's GET of target, the shared token's where login is empty, failing t unless it
// answers 200, and answers its body.
func (w *agentWorld) read(t *testing.T, login, target string) string {
	t.Helper()
	var response *httptest.ResponseRecorder
	if login == "" {
		response = dispatchRequestBearer(t, w.handler, target)
	} else {
		response = w.send(t, login, http.MethodGet, target, nil)
	}
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %q: status=%d body=%s, want 200", target, login, response.Code, response.Body.String())
	}
	return response.Body.String()
}

// agentReads are the reads every authenticated caller makes, by what they list: the sessions
// Dispatch holds a record of among agentPubSession and agentPrivSession, the people, and the
// subscribers of PUBA's agent work issue and project document.
func (w *agentWorld) agentReads() map[string][]string {
	known := "?id=" + agentPubSession + "&id=" + agentPrivSession
	work, document := w.ids["puba work"], w.ids["puba document"]
	return map[string][]string{
		"known":  {"/api/v1/agents/known" + known, "/api/v2/known-sessions" + known},
		"people": {"/api/v1/users", "/api/v2/users"},
		"subscribers": {
			"/api/v1/issues/" + work + "/subscribers", "/api/v2/issues/" + work + "/subscribers",
			"/api/v1/artifacts/" + document + "/subscribers", "/api/v2/artifacts/" + document + "/subscribers",
		},
	}
}

// target is the world's id named name, or name itself where name is a key or a project key, which
// holds no space. A name with a space that the world does not hold is a target an earlier row was
// to make and did not, which fails t.
func (w *agentWorld) target(t *testing.T, name string) string {
	t.Helper()
	if id, named := w.ids[name]; named {
		return id
	}
	if strings.Contains(name, " ") {
		t.Fatalf("the world holds no %s", name)
	}
	return name
}

// agentWriteRow is one write of the shared token's, made of a PRIV target (hidden), of a target
// no row holds (missing) and of a PUBA target (visible), each named as agentWorld.target reads it.
// status is what the visible write answers, and taken, where it is set, reads that answer.
type agentWriteRow struct {
	name                     string
	hidden, missing, visible string
	status                   int
	send                     func(t *testing.T, target string) *httptest.ResponseRecorder
	taken                    func(t *testing.T, response *httptest.ResponseRecorder)
}

// writeRows are the shared token's writes of TestTheSharedTokenWritesAndReadsNoPRIVTarget, in the
// order they run: a write that makes the visible target of a later one comes first.
func (w *agentWorld) writeRows() []agentWriteRow {
	missingID := uuid.NewString()
	at := func(method, path string, body func() map[string]any) func(*testing.T, string) *httptest.ResponseRecorder {
		return func(t *testing.T, target string) *httptest.ResponseRecorder {
			t.Helper()
			return w.write(t, method, strings.ReplaceAll(path, "{}", target), body())
		}
	}
	fields := func(pairs ...any) func() map[string]any {
		return func() map[string]any {
			body := map[string]any{}
			for index := 0; index+1 < len(pairs); index += 2 {
				body[pairs[index].(string)] = pairs[index+1]
			}
			return body
		}
	}
	create := func(body func(target string) map[string]any) func(*testing.T, string) *httptest.ResponseRecorder {
		return func(t *testing.T, target string) *httptest.ResponseRecorder {
			t.Helper()
			return w.write(t, http.MethodPost, "/api/v1/issues", body(target))
		}
	}
	rows := []agentWriteRow{
		{name: "close", hidden: "priv work", missing: agentMissingKey, visible: "puba close", status: http.StatusOK,
			send: at(http.MethodPost, "/api/v1/issues/{}/status-change", fields("status", "done"))},
		{name: "status PATCH", hidden: "priv work", missing: agentMissingKey, visible: "puba edit", status: http.StatusOK,
			send: at(http.MethodPatch, "/api/v1/issues/{}", fields("status", "backlog"))},
		{name: "claim", hidden: "priv work", missing: agentMissingKey, visible: "puba claim", status: http.StatusOK,
			send: at(http.MethodPost, "/api/v1/issues/{}/claim", fields())},
		{name: "create in a project", hidden: "PRIV", missing: "NOPE", visible: "PUBA", status: http.StatusCreated,
			send: create(func(project string) map[string]any {
				return map[string]any{"project": project, "title": "An issue the agent files", "force": true}
			})},
		{name: "create under a parent", hidden: "PRIV-1", missing: "NOPE-1", visible: "PUBA-1", status: http.StatusCreated,
			send: create(func(parent string) map[string]any {
				return map[string]any{"project": "PUBA", "title": "An issue the agent files under a parent", "parent": parent, "force": true}
			})},
		{name: "move under a parent", hidden: "PRIV-1", missing: "NOPE-1", visible: "PUBA-1", status: http.StatusOK,
			send: func(t *testing.T, parent string) *httptest.ResponseRecorder {
				t.Helper()
				return w.write(t, http.MethodPatch, "/api/v1/issues/"+w.ids["puba move"], map[string]any{"parent": parent})
			}},
		{name: "document rename", hidden: "priv notes", missing: missingID, visible: "puba notes", status: http.StatusOK,
			send: at(http.MethodPatch, "/api/v1/artifacts/{}", fields("name", "The agent's notes"))},
		{name: "suggestion accept", hidden: "priv suggestion", missing: missingID, visible: "puba suggestion", status: http.StatusOK,
			send: at(http.MethodPost, "/api/v1/comments/{}/accept", fields())},
		{name: "suggestion reject", hidden: "priv floating", missing: missingID, visible: "puba floating", status: http.StatusOK,
			send: at(http.MethodPost, "/api/v1/comments/{}/reject", fields())},
		{name: "thread resolve", hidden: "priv thread", missing: missingID, visible: "puba thread", status: http.StatusOK,
			send: at(http.MethodPost, "/api/v1/comments/{}/resolve", fields())},
		{name: "thread reopen", hidden: "priv resolved", missing: missingID, visible: "puba resolved", status: http.StatusOK,
			send: at(http.MethodPost, "/api/v1/comments/{}/reopen", fields())},
		{name: "Verification document upload", hidden: "priv work", missing: agentMissingKey, visible: "puba work", status: http.StatusCreated,
			send: at(http.MethodPost, "/api/v1/issues/{}/artifacts", fields("name", "verification.md", "content", "# Verification\n")),
			taken: func(t *testing.T, response *httptest.ResponseRecorder) {
				w.ids["puba verification"] = decodeBody[uploadedArtifact](t, response).Artifact.ID
			}},
		{name: "file upload", hidden: "priv work", missing: agentMissingKey, visible: "puba work", status: http.StatusCreated, send: w.upload},
	}
	for _, document := range []string{"spec", "verification"} {
		rows = append(rows,
			agentWriteRow{name: document + " named version", hidden: "priv " + document, missing: missingID, visible: "puba " + document, status: http.StatusCreated,
				send: at(http.MethodPost, "/api/v1/artifacts/{}/versions", fields("summary", "The agent's checkpoint"))},
			agentWriteRow{name: document + " edit", hidden: "priv " + document, missing: missingID, visible: "puba " + document, status: http.StatusOK,
				send: at(http.MethodPost, "/api/v1/artifacts/{}/edits", fields("ops", []map[string]any{{"op": "insert", "after": "end", "markdown": "A passage the agent adds."}}))})
	}
	rows = append(rows,
		agentWriteRow{name: "ask reword", hidden: "priv ask-reword", missing: missingID, visible: "puba ask-reword", status: http.StatusOK,
			send: at(http.MethodPatch, "/api/v1/asks/{}", fields("question", "Does the agent reword this now?"))},
		agentWriteRow{name: "ask retract", hidden: "priv ask-retract", missing: missingID, visible: "puba ask-retract", status: http.StatusOK,
			send: at(http.MethodPost, "/api/v1/asks/{}/resolve", fields("kind", "retracted", "reason", "No longer needed."))},
		agentWriteRow{name: "ask resolve", hidden: "priv ask-resolve", missing: missingID, visible: "puba ask-resolve", status: http.StatusOK,
			send: at(http.MethodPost, "/api/v1/asks/{}/resolve", fields("kind", "resolved", "reason", "Settled."))})
	for _, version := range []string{"v1", "v2"} {
		for _, owner := range []struct{ route, side, missing string }{{"issues", "work", agentMissingKey}, {"artifacts", "document", missingID}} {
			rows = append(rows, agentWriteRow{
				name: version + " subscriber self-removal of " + owner.route, hidden: "priv " + owner.side, missing: owner.missing,
				visible: "puba " + owner.side, status: http.StatusNoContent,
				send: func(t *testing.T, target string) *httptest.ResponseRecorder {
					t.Helper()
					session := agentSubscriber("priv", owner.side, "")
					if target == w.target(t, "puba "+owner.side) {
						session = agentSubscriber("puba", owner.side, version)
					}
					return w.write(t, http.MethodDelete, "/api/"+version+"/"+owner.route+"/"+target+"/subscribers/"+session,
						map[string]any{"actor": map[string]any{"kind": "session", "id": session}})
				}})
		}
	}
	return rows
}

func (w *agentWorld) requireWriteAsMissing(t *testing.T, row agentWriteRow) {
	t.Helper()
	hidden, visible := w.target(t, row.hidden), w.target(t, row.visible)
	awaitBackgroundWrites(t, w.served)
	awaitSettledDocuments(t, w.database)
	before := agentWrittenRows(t, w.served)
	removals := len(w.listener.unsubscribeCalls())
	asked := w.listener.requestCount()
	refused := row.send(t, hidden)
	requests := w.listener.requestSnapshot()
	hiddenRequests := requests[asked:]
	asked = len(requests)
	absent := row.send(t, row.missing)
	requests = w.listener.requestSnapshot()
	missingRequests := requests[asked:]
	t.Logf("%s listener baseline: hidden=%+v missing=%+v", row.name, hiddenRequests, missingRequests)
	if !slices.EqualFunc(hiddenRequests, missingRequests, func(hidden, missing fakeListenerRequest) bool {
		return hidden.method == missing.method && hidden.path == missing.path
	}) {
		t.Errorf("%s listener requests differ: hidden=%+v missing=%+v", row.name, hiddenRequests, missingRequests)
	}
	hiddenNames := []string{"PRIV", documentSubscriberBase("PRIV", w.ids["priv slug"])}
	for name, id := range w.ids {
		if strings.HasPrefix(name, "priv ") && name != "priv slug" {
			hiddenNames = append(hiddenNames, id)
		}
	}
	for _, calls := range [][]fakeListenerRequest{hiddenRequests, missingRequests} {
		for _, request := range calls {
			if (request.method != http.MethodGet && request.method != http.MethodHead && request.method != http.MethodOptions) ||
				strings.Contains(request.path, "/unsubscribe") {
				t.Errorf("%s sent a listener write for a hidden or missing target: %+v", row.name, request)
			}
			for _, name := range hiddenNames {
				if strings.Contains(request.path, name) || strings.Contains(request.body, name) {
					t.Errorf("%s listener request names hidden target %q: %+v", row.name, name, request)
				}
			}
		}
	}
	assertUnchanged(t, row.name+" of "+hidden+" and of "+row.missing, before, agentWrittenRows(t, w.served))
	if got := len(w.listener.unsubscribeCalls()); got != removals {
		t.Errorf("%s of %s and of %s asked the listener to unsubscribe %d times, want none", row.name, hidden, row.missing, got-removals)
	}
	answeredAsMissing(t, "the shared token's "+row.name, refused, absent, hidden, row.missing)
	taken := row.send(t, visible)
	requireTaken(t, "the shared token's "+row.name+" of "+visible, taken, row.status)
	if row.taken != nil {
		row.taken(t, taken)
	}
}

// An expired listener record may be refreshed before a sight judgement even when the write is
// later refused. storeRouteRoster upserts route_roster and its trigger upserts
// route_roster_session_projects: those cache writes are not changes to the target.
func agentWrittenRows(t *testing.T, served *server) map[string]string {
	t.Helper()
	rows := databaseFingerprint(t, served.deps.System)
	delete(rows, "route_roster")
	delete(rows, "route_roster_session_projects")
	return rows
}

// agentSubscriberEntry is session's entry in a subscriber list's answer, a /api/v1 array or a
// /api/v2 page's items, and whether the answer lists it.
func agentSubscriberEntry(t *testing.T, body, session string) (subscriber, bool) {
	t.Helper()
	var listed []subscriber
	if strings.HasPrefix(strings.TrimSpace(body), "[") {
		if err := json.Unmarshal([]byte(body), &listed); err != nil {
			t.Fatalf("decode the subscribers %s: %v", body, err)
		}
	} else {
		var page struct {
			Items []subscriber `json:"items"`
		}
		if err := json.Unmarshal([]byte(body), &page); err != nil {
			t.Fatalf("decode the subscribers' page %s: %v", body, err)
		}
		listed = page.Items
	}
	for _, entry := range listed {
		if entry.SessionID == session {
			return entry, true
		}
	}
	return subscriber{}, false
}

// TestTheSharedTokenWritesAndReadsNoPRIVTarget: the shared token naming a session, which writes and
// reads each route below with no person scope and whose viewer sees PUBA and not PRIV, writes no
// target of PRIV and reads none, in a deployment where PRIV turned private after the world was
// filed.
//
//   - Each write of writeRows of a PRIV target answers, byte for byte, what the same write of a
//     target no row holds answers, the missing name read as the PRIV one: a close, a PATCH of the
//     status, a claim, a create in PRIV, a create and a move under PRIV-1, a rename of a document of
//     PRIV's, a suggestion's accept and reject and a thread's resolve and reopen, an upload of a
//     Verification document and of a file to PRIV's issue, a named version and an edit of its spec
//     and of its Verification document, a block ask's reword, retraction and resolution, and a
//     session's removal of its own subscription to PRIV's issue and project document on both
//     versions. Neither changes a row, read on the system store, nor asks the listener to
//     unsubscribe anything. The same write of a PUBA target is taken.
//   - The sessions Dispatch holds a record of list agentPubSession and not agentPrivSession, which
//     wrote only in PRIV, nor its title; alice, who sees PRIV, reads both, and while every project
//     was public the shared token read what she read.
//   - The people list is alice's and bob's alike, and was alice's while every project was public.
//   - PUBA's subscriber lists name agentPrivSession as a session no registry knows: no title, no
//     state, not live. Alice reads its title, and so did the shared token while every project was
//     public. PRIV's issue's and project document's subscriber lists answer as missing ones.
func TestTheSharedTokenWritesAndReadsNoPRIVTarget(t *testing.T) {
	t.Parallel()
	w := newAgentWorld(t)
	for _, row := range w.writeRows() {
		t.Run(row.name, func(t *testing.T) {
			w.requireWriteAsMissing(t, row)
		})
	}
	reads := w.agentReads()
	title := sessionTitle(agentPrivSession)
	t.Run("known sessions", func(t *testing.T) {
		for _, target := range reads["known"] {
			if public, alices := w.public["shared "+target], w.public["alice "+target]; public != alices ||
				!strings.Contains(public, agentPrivSession) || !strings.Contains(public, title) {
				t.Errorf("with every project public the shared token's GET %s answered %s and alice's %s, want one answer holding %s and its title",
					target, public, alices, agentPrivSession)
			}
			if shared := w.read(t, "", target); !strings.Contains(shared, agentPubSession) ||
				strings.Contains(shared, agentPrivSession) || strings.Contains(shared, title) {
				t.Errorf("the shared token's GET %s answers %s, want %s and neither %s nor its title", target, shared, agentPubSession, agentPrivSession)
			}
			if alices := w.read(t, "alice", target); !strings.Contains(alices, agentPrivSession) || !strings.Contains(alices, title) {
				t.Errorf("alice's GET %s answers %s, want %s and its title", target, alices, agentPrivSession)
			}
		}
	})
	t.Run("people", func(t *testing.T) {
		for _, target := range reads["people"] {
			if public, alices := w.public["shared "+target], w.public["alice "+target]; public != alices {
				t.Errorf("with every project public the shared token's GET %s answered %s and alice's %s, want one answer", target, public, alices)
			}
			shared := w.read(t, "", target)
			for _, login := range []string{"alice", "bob"} {
				if theirs := w.read(t, login, target); theirs != shared {
					t.Errorf("the shared token's GET %s answers %s and %s's %s, want one answer", target, shared, login, theirs)
				}
			}
		}
	})
	t.Run("subscriber lists", func(t *testing.T) {
		for _, target := range reads["subscribers"] {
			if public, _ := agentSubscriberEntry(t, w.public["shared "+target], agentPrivSession); public.Title != title {
				t.Errorf("with every project public the shared token's GET %s listed %s as %+v, want its title %q", target, agentPrivSession, public, title)
			}
			body := w.read(t, "", target)
			if hidden, held := agentSubscriberEntry(t, body, agentPrivSession); !held || hidden.Title != "" || hidden.State != "" || hidden.Live || strings.Contains(body, title) {
				t.Errorf("the shared token's GET %s answers %s, want %s listed as a session no registry knows, with no title, no state and not live",
					target, body, agentPrivSession)
			}
			if seen, _ := agentSubscriberEntry(t, w.read(t, "alice", target), agentPrivSession); seen.Title != title {
				t.Errorf("alice's GET %s lists %s as %+v, want its title %q", target, agentPrivSession, seen, title)
			}
		}
	})
	t.Run("subscriber lists of PRIV", func(t *testing.T) {
		missingID := uuid.NewString()
		for _, version := range []string{"v1", "v2"} {
			for _, owner := range []struct{ route, hidden, missing string }{
				{"issues", w.ids["priv work"], agentMissingKey}, {"artifacts", w.ids["priv document"], missingID},
			} {
				path := func(target string) string {
					return "/api/" + version + "/" + owner.route + "/" + target + "/subscribers"
				}
				answeredAsMissing(t, "the shared token's GET "+path(owner.hidden),
					dispatchRequestBearer(t, w.handler, path(owner.hidden)), dispatchRequestBearer(t, w.handler, path(owner.missing)), owner.hidden, owner.missing)
			}
		}
	})
}
