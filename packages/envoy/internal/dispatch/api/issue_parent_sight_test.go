package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// parentSightWorld is a row-security server whose public issues stand under, wait on and take
// their priority through issues of the private project rlsHush, which rlsMember does not see and
// rlsOwner does. Every link is written while rlsHush is still public, then rlsHush is made private.
type parentSightWorld struct {
	*rlsServer
	// hiddenParent is an rlsHush issue that states priority 1; root an rlsOpen issue that states
	// priority 2; hiddenMiddle an rlsHush issue under root.
	hiddenParent, root, hiddenMiddle string
	// child is an rlsList issue filed under hiddenParent, attached to the component "platform" of
	// rlsList's architecture; leaf an rlsOpen issue under hiddenMiddle; blocked an rlsOpen issue
	// blocked by hiddenParent and by root.
	child, leaf, blocked string
	// nearCopy is the near-copy gate's record of child's create, which names hiddenParent, the
	// parent that create named: the one record of rlsList.
	nearCopy string
}

// newParentSightWorld builds the world on a database of its own.
func newParentSightWorld(t *testing.T) *parentSightWorld {
	t.Helper()
	database := storetest.Open(t)
	seedRLSPeople(t, database)
	w := &parentSightWorld{rlsServer: newRLSServer(t, database, rlsServerConfig{})}
	for _, project := range []string{rlsOpen, rlsHush, rlsList} {
		w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": "The " + project + " project"}, http.StatusCreated)
	}
	for _, statement := range []string{
		`insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by)
			values ('LIST', 1, 'example/architecture', 'main', 1, '{"kind":"system","id":"test"}')`,
		`insert into architecture_snapshots (id, project_key, commit, files) values (904, 'LIST', 'c1', '{}')`,
		`insert into components (project_key, id, title, prose, parent, snapshot_id, source_id) values
			('LIST', 'platform', 'The platform', '', null, 904, 1)`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("seed the component model: %v", err)
		}
	}
	// file files an issue of project as rlsOwner, with create's members beside its own in the
	// create's body, and then writes links on it.
	file := func(project, title string, create, links map[string]any) string {
		t.Helper()
		body := map[string]any{"project": project, "title": title, "force": true}
		maps.Copy(body, create)
		key := createdIssue(t, "file "+title, w.as(t, rlsOwner, http.MethodPost, "/api/v1/issues", body)).Key
		if links != nil {
			w.asOK(t, rlsOwner, http.MethodPatch, "/api/v1/issues/"+key, links, http.StatusOK)
		}
		return key
	}
	w.hiddenParent = file(rlsHush, "The hidden parent", nil, map[string]any{"priority": 1})
	w.root = file(rlsOpen, "The visible root", nil, map[string]any{"priority": 2})
	w.hiddenMiddle = file(rlsHush, "The hidden middle", nil, map[string]any{"parent": w.root})
	w.child = file(rlsList, "The child of the hidden parent", map[string]any{"parent": w.hiddenParent}, map[string]any{
		"components": map[string]any{"mode": "explicit", "ids": []string{"platform"}},
	})
	w.leaf = file(rlsOpen, "The child of the hidden middle", nil, map[string]any{"parent": w.hiddenMiddle})
	w.blocked = file(rlsOpen, "The issue the hidden parent blocks", nil, map[string]any{"blocked_by": []string{w.hiddenParent, w.root}})
	w.nearCopy = w.text(t, `select id::text from near_copy_checks where issue_key = $1 and parent_key = $2`, w.child, w.hiddenParent)
	makeRLSPrivate(t, database, w.deps.Events, rlsHush)
	return w
}

// answer is what login's request answers, decoded, failing t unless its status is 200.
func (w *parentSightWorld) answer(t *testing.T, login, method, target string, body any) any {
	t.Helper()
	return sightAnswer(t, method+" "+target+" as "+login, w.as(t, login, method, target, body), http.StatusOK)
}

// keyedRequest is login's request of target under the Idempotency-Key key.
func (w *parentSightWorld) keyedRequest(t *testing.T, login, method, target, key string, body any) *http.Request {
	t.Helper()
	request := withPerson(brokerRequest(t, method, target, body, "", ""), login)
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	return request
}

// keyedAnswer is what login's status change answers under the Idempotency-Key key, decoded,
// failing t unless its status is 200. With inFlight set it is what the same request answers when
// it is sent again under key while the first runs, once the first's first step has committed
// (statusChangeAfterStep), decoded, failing t unless the first answers 200 and the repeat 409.
func (w *parentSightWorld) keyedAnswer(t *testing.T, login, method, target, key string, body any, inFlight bool) any {
	t.Helper()
	what := fmt.Sprintf("%s %s as %s under %s", method, target, login, key)
	first := w.keyedRequest(t, login, method, target, key, body)
	if !inFlight {
		return sightAnswer(t, what, w.serve(t, first), http.StatusOK)
	}
	// The repeat is built here, on the test's goroutine, and sent on the first's.
	repeat, repeated, sent := w.keyedRequest(t, login, method, target, key, body), httptest.NewRecorder(), false
	w.served.statusChangeAfterStep = func(context.Context, int) {
		if !sent {
			sent = true
			w.handler.ServeHTTP(repeated, repeat)
		}
	}
	defer func() { w.served.statusChangeAfterStep = nil }()
	sightAnswer(t, what, w.serve(t, first), http.StatusOK)
	if !sent {
		t.Fatalf("%s: no step of the call committed, so nothing was sent again while it ran", what)
	}
	return sightAnswer(t, what+", sent again while it ran", repeated, http.StatusConflict)
}

// sightAnswer is response's body decoded, failing t unless its status is want; what names the
// request.
func sightAnswer(t *testing.T, what string, response *httptest.ResponseRecorder, want int) any {
	t.Helper()
	if response.Code != want {
		t.Fatalf("%s: status=%d body=%s, want %d", what, response.Code, response.Body.String(), want)
	}
	var decoded any
	if err := json.Unmarshal(response.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("%s: decode %s: %v", what, response.Body.String(), err)
	}
	return decoded
}

// sightField is the value at path in value, a decoded JSON value: each step a member name, or, in
// a list, "key=<k>" for the element whose key member is k, or a decimal index. It is nil where a
// step finds nothing.
func sightField(value any, path ...string) any {
	for _, step := range path {
		switch node := value.(type) {
		case map[string]any:
			value = node[step]
		case []any:
			value = nil
			for index, element := range node {
				object, _ := element.(map[string]any)
				if step == fmt.Sprint(index) || (object != nil && step == "key="+fmt.Sprint(object["key"])) {
					value = element
					break
				}
			}
		default:
			return nil
		}
	}
	return value
}

// sightKeys is the sorted keys of the objects of list, a decoded JSON list, or nil for no list.
func sightKeys(list any) any {
	elements, ok := list.([]any)
	if !ok {
		return nil
	}
	keys := []string{}
	for _, element := range elements {
		keys = append(keys, fmt.Sprint(sightField(element, "key")))
	}
	slices.Sort(keys)
	return keys
}

// jsonKeys is keys as a decoded JSON list holds them.
func jsonKeys(keys ...string) []any {
	list := []any{}
	for _, key := range keys {
		list = append(list, key)
	}
	return list
}

// An issue a reader may read whose parent, blocker or priority source is an issue the reader may
// not read reads as it would where that issue does not exist: the parent null, the blocker left
// out of blocked_by, resolved_priority and priority_from null where the priority comes from the
// hidden issue or from an issue above it; and a listing filtered by the hidden parent lists and
// counts nothing. One row per field and route family; rlsOwner, who reads the hidden project, is
// answered each field as stored. The parent rows are held by the answers' own mask
// (issue_parent_sight.go): an issue's own, the near-copy gate's record of a create filed under the
// hidden parent, and a keyed status change's, answered from its recovery point to a repeat under
// its key; the blocker and priority rows by row security, which the reads run under, and are rows
// here so a change that read either around it is caught.
func TestAnIssueReadNamesNoIssueItsReaderMayNotRead(t *testing.T) {
	t.Parallel()
	w := newParentSightWorld(t)
	parent := func(path ...string) func(any) any {
		return func(answer any) any { return sightField(answer, append(path, "parent")...) }
	}
	field := func(path ...string) func(any) any {
		return func(answer any) any { return sightField(answer, path...) }
	}
	hp, child := w.hiddenParent, w.child
	// record is the issue and the parent of the near-copy record at path, so a read that finds no
	// record reads no issue either.
	record := func(path ...string) func(any) any {
		return func(answer any) any {
			at := sightField(answer, path...)
			return []any{sightField(at, "issue"), sightField(at, "parent")}
		}
	}
	rows := []struct {
		name           string
		method, target string
		body           any
		read           func(any) any
		member, owner  any
	}{
		{"GET /api/v1/issues/{key}: parent", http.MethodGet, "/api/v1/issues/" + child, nil, parent(), nil, hp},
		{"GET /api/v2/issues/{key}: parent", http.MethodGet, "/api/v2/issues/" + child + "?exclude=artifacts", nil, parent(), nil, hp},
		{"GET /api/v1/issues: parent", http.MethodGet, "/api/v1/issues?project=" + rlsList, nil, parent("key=" + child), nil, hp},
		{"GET /api/v2/issues: parent", http.MethodGet, "/api/v2/issues?project=" + rlsList, nil, parent("items", "key="+child), nil, hp},
		{"GET /api/v1/issues?parent=: the rows", http.MethodGet, "/api/v1/issues?parent=" + hp, nil,
			func(answer any) any { return sightKeys(answer) }, []string{}, []string{child}},
		{"GET /api/v1/issues?parent=&limit=: the count", http.MethodGet, "/api/v1/issues?limit=50&parent=" + hp, nil, field("total"), 0.0, 1.0},
		{"GET /api/v2/issues?parent=: the rows", http.MethodGet, "/api/v2/issues?parent=" + hp, nil,
			func(answer any) any { return sightKeys(sightField(answer, "items")) }, []string{}, []string{child}},
		{"GET /api/v2/issues?parent=: the count", http.MethodGet, "/api/v2/issues?parent=" + hp, nil, field("total"), 0.0, 1.0},
		{"GET /api/v1/projects/{key}/architecture: parent", http.MethodGet, "/api/v1/projects/" + rlsList + "/architecture", nil,
			parent("components", "0", "issues", "key="+child), nil, hp},
		{"GET /api/v1/near-copy-checks: parent", http.MethodGet, "/api/v1/near-copy-checks?project=" + rlsList, nil,
			record("checks", "0"), []any{child, nil}, []any{child, hp}},
		{"GET /api/v1/near-copy-checks/{id}: parent", http.MethodGet, "/api/v1/near-copy-checks/" + w.nearCopy, nil,
			record(), []any{child, nil}, []any{child, hp}},
		{"GET /api/v2/projects/{key}/near-copy-checks: parent", http.MethodGet, "/api/v2/projects/" + rlsList + "/near-copy-checks", nil,
			record("items", "0"), []any{child, nil}, []any{child, hp}},
		{"GET /api/v2/near-copy-checks/{id}: parent", http.MethodGet, "/api/v2/near-copy-checks/" + w.nearCopy, nil,
			record(), []any{child, nil}, []any{child, hp}},
		{"PATCH /api/v1/issues/{key}: parent", http.MethodPatch, "/api/v1/issues/" + child, map[string]any{"title": "Retitled through v1"}, parent(), nil, hp},
		{"PATCH /api/v2/issues/{key}: parent", http.MethodPatch, "/api/v2/issues/" + child, map[string]any{"title": "Retitled through v2"}, parent(), nil, hp},
		{"POST /api/v1/issues/{key}/claim: parent", http.MethodPost, "/api/v1/issues/" + child + "/claim", map[string]any{}, parent(), nil, hp},
		{"DELETE /api/v1/issues/{key}/claim: parent", http.MethodDelete, "/api/v1/issues/" + child + "/claim", nil, parent(), nil, hp},
		{"PUT /api/v2/issues/{key}/claim: parent", http.MethodPut, "/api/v2/issues/" + child + "/claim", map[string]any{}, parent(), nil, hp},
		{"DELETE /api/v2/issues/{key}/claim: parent", http.MethodDelete, "/api/v2/issues/" + child + "/claim", nil, parent(), nil, hp},
		// The real change first, to todo, which leaves the child where its dry run to backlog is a
		// change for each reader; a dry run answers what the call answers with the parent status
		// rule on, which refuses a child in work under a parent that is not.
		{"POST /api/v1/issues/{key}/status-change: the issue's parent", http.MethodPost, "/api/v1/issues/" + child + "/status-change",
			map[string]any{"status": "todo"}, parent("issue"), nil, hp},
		{"POST /api/v1/issues/{key}/status-change, a dry run: the issue's parent", http.MethodPost, "/api/v1/issues/" + child + "/status-change",
			map[string]any{"status": "backlog", "dry_run": true}, parent("issue"), nil, hp},
		{"POST /api/v1/issues/{key}/status-change, a dry run: the entry's parent", http.MethodPost, "/api/v1/issues/" + child + "/status-change",
			map[string]any{"status": "backlog", "dry_run": true}, parent("changed", "0"), nil, hp},
		{"GET /api/v1/issues/{key}: blocked_by", http.MethodGet, "/api/v1/issues/" + w.blocked, nil, field("blocked_by"), jsonKeys(w.root), jsonKeys(hp, w.root)},
		{"GET /api/v1/issues: blocked_by", http.MethodGet, "/api/v1/issues?project=" + rlsOpen, nil, field("key="+w.blocked, "blocked_by"), jsonKeys(w.root), jsonKeys(hp, w.root)},
		{"GET /api/v1/issues/{key}: priority_from, from the hidden parent", http.MethodGet, "/api/v1/issues/" + child, nil, field("priority_from"), nil, hp},
		{"GET /api/v1/issues/{key}: resolved_priority, from the hidden parent", http.MethodGet, "/api/v1/issues/" + child, nil, field("resolved_priority"), nil, 1.0},
		{"GET /api/v1/issues/{key}: priority_from, from above the hidden middle", http.MethodGet, "/api/v1/issues/" + w.leaf, nil, field("priority_from"), nil, w.root},
		{"GET /api/v1/issues: resolved_priority, from above the hidden middle", http.MethodGet, "/api/v1/issues?project=" + rlsOpen, nil,
			field("key="+w.leaf, "resolved_priority"), nil, 2.0},
	}
	// The keyed status changes, which run after the rows above for each reader: a call under a key;
	// its repeat under the same key, which the keyed layer answers from the call's recovery point
	// (replayStatusChange); and a repeat sent while a call runs, once its one step has committed,
	// which the keyed layer refuses 409 KEY_IN_FLIGHT with the point's entries
	// (refuseStatusChangeKey). Each call writes, from todo to backlog through /api/v1 and back
	// through the status-change form of /api/v2, so its key holds a point, and each read names the
	// entry's key, so a repeat that the handler ran again, which would change nothing, reads no
	// entry. rlsOwner's keys are hers alone.
	v1, v2 := "/api/v1/issues/"+child+"/status-change", "/api/v2/issues/"+child
	toBacklog, toTodo := map[string]any{"status": "backlog"}, map[string]any{"status": "todo", "include_children": true}
	// answered is each parent a status change's answer names, beside its one entry's key: the
	// issue's, the entry's and the entry's issue's.
	answered := func(answer any) any {
		return []any{sightField(answer, "issue", "parent"), sightField(answer, "changed", "0", "key"),
			sightField(answer, "changed", "0", "parent"), sightField(answer, "changed", "0", "issue", "parent")}
	}
	// refused is each parent a refusal's changed names, beside its one entry's key.
	refused := func(answer any) any {
		return []any{sightField(answer, "changed", "0", "key"), sightField(answer, "changed", "0", "parent"),
			sightField(answer, "changed", "0", "issue", "parent")}
	}
	keyed := []struct {
		name                string
		method, target, key string
		body                any
		inFlight            bool
		read                func(any) any
		member, owner       any
	}{
		{"POST /api/v1/issues/{key}/status-change under a key", http.MethodPost, v1, "sight-v1", toBacklog, false,
			answered, []any{nil, child, nil, nil}, []any{hp, child, hp, hp}},
		{"POST /api/v1/issues/{key}/status-change, its repeat under the same key", http.MethodPost, v1, "sight-v1", toBacklog, false,
			answered, []any{nil, child, nil, nil}, []any{hp, child, hp, hp}},
		{"PATCH /api/v2/issues/{key}, the status-change form under a key", http.MethodPatch, v2, "sight-v2", toTodo, false,
			answered, []any{nil, child, nil, nil}, []any{hp, child, hp, hp}},
		{"PATCH /api/v2/issues/{key}, the status-change form's repeat under the same key", http.MethodPatch, v2, "sight-v2", toTodo, false,
			answered, []any{nil, child, nil, nil}, []any{hp, child, hp, hp}},
		{"POST /api/v1/issues/{key}/status-change, a repeat while the call runs", http.MethodPost, v1, "sight-v1-running", toBacklog, true,
			refused, []any{child, nil, nil}, []any{child, hp, hp}},
		{"PATCH /api/v2/issues/{key}, the status-change form's repeat while the call runs", http.MethodPatch, v2, "sight-v2-running", toTodo, true,
			refused, []any{child, nil, nil}, []any{child, hp, hp}},
	}
	// Each reader runs every row in turn, rlsMember first, so a claim is released before the
	// other reader claims.
	for _, reader := range []string{rlsMember, rlsOwner} {
		for _, row := range rows {
			want := row.member
			if reader == rlsOwner {
				want = row.owner
			}
			if got := row.read(w.answer(t, reader, row.method, row.target, row.body)); !reflect.DeepEqual(got, want) {
				t.Errorf("%s, read by %s: got %#v, want %#v", row.name, reader, got, want)
			}
		}
		for _, row := range keyed {
			want := row.member
			if reader == rlsOwner {
				want = row.owner
			}
			if got := row.read(w.keyedAnswer(t, reader, row.method, row.target, row.key, row.body, row.inFlight)); !reflect.DeepEqual(got, want) {
				t.Errorf("%s, read by %s: got %#v, want %#v", row.name, reader, got, want)
			}
		}
	}
}

// A write of an issue whose parent or a blocker is an issue its writer may not read keeps that
// link where the write does not name the field. A write that names parent runs as it does where
// no hidden parent stands, and one that names blocked_by replaces the blockers its writer sees and
// keeps each hidden one, since a client sends back the whole list it read (dispatch://INFRA-7328/comment/a3969a12-a285-4e22-ae5a-46b8fa171a7c):
// rlsMember retitles the rlsList issue under the hidden parent and the rlsOpen issue the hidden
// parent blocks, and rlsOwner reads both links still stored; then rlsMember clears the parent and
// names a blocked_by of none, and rlsOwner reads the parent gone and the hidden blocker alone left.
func TestAWriteKeepsAHiddenLinkItDoesNotName(t *testing.T) {
	t.Parallel()
	w := newParentSightWorld(t)
	stored := func(key, member string) any {
		t.Helper()
		return sightField(w.answer(t, rlsOwner, http.MethodGet, "/api/v1/issues/"+key, nil), member)
	}
	rows := []struct {
		name        string
		key         string
		body        map[string]any
		member      string
		wantsStored any
	}{
		{"a retitle keeps the hidden parent", w.child, map[string]any{"title": "Retitled by a reader of LIST"}, "parent", w.hiddenParent},
		{"a retitle keeps the hidden blocker", w.blocked, map[string]any{"title": "Retitled by a reader of OPEN"}, "blocked_by", jsonKeys(w.hiddenParent, w.root)},
		{"a parent of null clears the hidden parent", w.child, map[string]any{"parent": nil}, "parent", nil},
		{"a blocked_by of none removes the blocker its writer sees and keeps the hidden blocker", w.blocked, map[string]any{"blocked_by": []string{}}, "blocked_by", jsonKeys(w.hiddenParent)},
	}
	for _, row := range rows {
		w.asOK(t, rlsMember, http.MethodPatch, "/api/v1/issues/"+row.key, row.body, http.StatusOK)
		if got := stored(row.key, row.member); !reflect.DeepEqual(got, row.wantsStored) {
			t.Errorf("%s: %s of %s reads %#v to %s, want %#v", row.name, row.member, row.key, got, rlsOwner, row.wantsStored)
		}
	}
}
