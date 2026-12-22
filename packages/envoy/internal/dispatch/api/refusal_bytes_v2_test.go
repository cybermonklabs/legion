package api

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// v2RichRows is the body each /api/v2 row of TestEachAPIRefusalKeepsItsBytes writes beside the
// problem's header where it is richer than a plain refusal, by row: each is read strictly into it
// (requireStrictProblem), and each rich body a route the rules of /api/v2 bind declares has a row
// here (TestEachAPIRefusalKeepsItsBytes's inventory).
var v2RichRows = map[string]any{
	"v2/query-key-unknown":      queryKeyUnknownBody{},
	"v2/mark-stale":             markStaleV2{},
	"v2/broker-declared":        brokerRefusalV2{},
	"v2/broker-undeclared":      brokerRefusalV2{},
	"v2/edit-precondition":      editPreconditionError{},
	"v2/ambiguous-target":       ambiguousTargetError{},
	"v2/edit-lost":              editLostError{},
	"v2/spec-form":              specFormError{},
	"v2/parent-status-conflict": parentStatusConflictBody{},
	"v2/status-change-conflict": statusChangeConflict{},
	"v2/status-change-refusal":  statusChangeRefusal{},
	"v2/foreign-child-open":     foreignChildOpenError{},
	"v2/issue-duplicate":        issueDuplicateError{},
	"v2/issue-claimed":          issueClaimedError{},
	"v2/map-too-large":          issueMapTooLarge{},
	"v2/agent-no-answer":        agentInterruptNoAnswerResponse{},
	"v2/artifact-deleted":       artifactDeletedBody{},
	"v2/id-prefix-candidates":   idPrefixCandidatesBody{},
}

// idPrefixCandidatesBody is the members writeAmbiguousID's map holds, in the order its encoder
// sorts them; each candidate is read as its bytes.
type idPrefixCandidatesBody struct {
	Candidates []json.RawMessage `json:"candidates"`
	Code       string            `json:"code"`
	Error      string            `json:"error"`
}

// v2KeepsErrorBody reports whether the /api/v2 row name is a refusal of a layer that keeps
// ErrorBody: a row OfINFRA979 marks or a test hook.
func v2KeepsErrorBody(name string) bool {
	return strings.HasPrefix(name, "v2/infra979/") || strings.HasPrefix(name, "v2/test-hook-")
}

// requireV2Rows holds each /api/v2 row to its form: a row OfINFRA979 marks and a test hook
// keep application/json, and every other row is a problem read strictly (requireStrictProblem).
// Each rich body a route the rules of /api/v2 bind declares (apiRoute.shape's Refusals, and the
// decoder's queryKeyUnknownBody) has a row of v2RichRows that the test wrote.
func requireV2Rows(t *testing.T, rows apiRefusalRows, served *server) {
	t.Helper()
	for _, name := range slices.Sorted(maps.Keys(rows)) {
		row := rows[name]
		switch {
		case !strings.HasPrefix(name, "v2/"):
		case v2KeepsErrorBody(name):
			if row.ContentType != "application/json" {
				t.Errorf("%s: answered under %q, want application/json", name, row.ContentType)
			}
		default:
			requireStrictProblem(t, name, row)
		}
	}
	written := map[reflect.Type]bool{}
	for name, body := range v2RichRows {
		if _, wrote := rows[name]; wrote {
			written[reflect.TypeOf(body)] = true
		}
	}
	declared := map[reflect.Type]string{reflect.TypeFor[queryKeyUnknownBody](): "the decoder"}
	for _, route := range servedAt(apiV2, served.routes()) {
		if !route.v2Bound() {
			continue
		}
		for _, refusal := range route.shape().Refusals {
			if refusal.Body != nil {
				declared[reflect.TypeOf(refusal.Body)] = route.Method + " " + route.Pattern
			}
		}
	}
	for _, body := range slices.SortedFunc(maps.Keys(declared), func(a, b reflect.Type) int { return strings.Compare(a.String(), b.String()) }) {
		if !written[body] {
			t.Errorf("%s declares the refusal body %s, and no /api/v2 row writes it", declared[body], body)
		}
	}
}

// requireStrictProblem fails t unless row is an RFC 9457 problem whose members are read strictly:
// a plain refusal into dispatchwire.Problem, the decoder's refusal of an undeclared key into
// dispatchwire.QueryKeyUnknown, and a richer body as the four members of the header and then the
// members of its row's body (v2RichRows), with no member left over, each encoded back to the row's
// bytes.
func requireStrictProblem(t *testing.T, name string, row apiRefusalBytes) {
	t.Helper()
	if row.ContentType != apirefusal.ProblemContentType {
		t.Errorf("%s: answered under %q, want %s", name, row.ContentType, apirefusal.ProblemContentType)
		return
	}
	strict := func(data []byte, into any) bool {
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(into); err != nil {
			t.Errorf("%s: %s is read into no %T: %v", name, data, into, err)
			return false
		}
		return true
	}
	var encoded []byte
	var err error
	switch body, rich := v2RichRows[name]; {
	case name == "v2/query-key-unknown":
		var problem dispatchwire.QueryKeyUnknown
		if !strict([]byte(row.Body), &problem) {
			return
		}
		encoded, err = json.Marshal(problem)
	case rich:
		var header struct {
			Type   string `json:"type"`
			Title  string `json:"title"`
			Status int    `json:"status"`
			Detail string `json:"detail"`
		}
		members, err := orderedMembers([]byte(row.Body))
		if err != nil || len(members) < 4 {
			t.Errorf("%s: %s is no object of a problem's header and a body: %v", name, row.Body, err)
			return
		}
		headerObject, bodyObject := joinMembers(members[:4]), joinMembers(members[4:])
		into := reflect.New(reflect.TypeOf(body))
		if !strict(headerObject, &header) || !strict(bodyObject, into.Interface()) {
			return
		}
		headerBytes, _ := json.Marshal(header) // four plain members always encode
		bodyBytes, err := json.Marshal(into.Interface())
		if err != nil {
			t.Fatal(err)
		}
		encoded = append(append(bytes.TrimSuffix(headerBytes, []byte("}")), ','), bytes.TrimPrefix(bodyBytes, []byte("{"))...)
	default:
		var problem dispatchwire.Problem
		if !strict([]byte(row.Body), &problem) {
			return
		}
		encoded, err = json.Marshal(problem)
	}
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded)+"\n" != row.Body {
		t.Errorf("%s: %q encodes back as %q", name, row.Body, encoded)
	}
	var problem struct {
		Type   string `json:"type"`
		Status int    `json:"status"`
		Detail string `json:"detail"`
		Code   string `json:"code"`
		Error  string `json:"error"`
	}
	if err := json.Unmarshal([]byte(row.Body), &problem); err != nil || problem.Type != dispatchwire.ProblemType(problem.Code) ||
		problem.Status != row.Status || problem.Detail != problem.Error {
		t.Errorf("%s: %s, want the type of its code, the status %d and its error as its detail", name, row.Body, row.Status)
	}
}

// rawMember is one member of a JSON object, its value as the object's bytes hold it.
type rawMember struct {
	key   string
	value json.RawMessage
}

// orderedMembers is the members of the JSON object data, in their order.
func orderedMembers(data []byte) ([]rawMember, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	var members []rawMember
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, err
		}
		name, _ := key.(string)
		members = append(members, rawMember{name, value})
	}
	return members, nil
}

// joinMembers is the JSON object of members, in their order.
func joinMembers(members []rawMember) []byte {
	var object bytes.Buffer
	object.WriteByte('{')
	for index, member := range members {
		if index > 0 {
			object.WriteByte(',')
		}
		key, _ := json.Marshal(member.key)
		object.Write(key)
		object.WriteByte(':')
		object.Write(member.value)
	}
	object.WriteByte('}')
	return object.Bytes()
}

// apiV2ProblemRefusalRows are the /api/v2 rows of the refusals a route the rules of /api/v2 bind
// writes, each a problem: the keyed layer's, the drain's, the scope gate's, and each rich body such
// a route writes.
func apiV2ProblemRefusalRows(t *testing.T, rows apiRefusalRows, handler http.Handler, database *store.Store, served *server) {
	t.Helper()
	const create = "/api/v2/issues"
	refusedKey := func(body map[string]any) *httptest.ResponseRecorder {
		return keyedRequest(t, handler, http.MethodPost, create, body, "alice", "fixed-v2-reused-key")
	}
	requireRefusalSetup(t, refusedKey(map[string]any{"project": "GOLD"}), http.StatusBadRequest)
	rows.record(t, "v2/key-reused", contracts.IdempotencyKeyReused, http.StatusUnprocessableEntity, refusedKey(map[string]any{"project": "GOLD", "title": "Another"}), nil)

	// A mismatched login answers before the handler reads the body, and the drain replaces that
	// answer for a body past the route's own bound.
	createRoute, found := servedRouteOf(served, http.MethodPost, create)
	if !found {
		t.Fatalf("the route table mounts no POST %s", create)
	}
	drain := func(size int64) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, create, endlessBody(size))
		request.Header.Set("X-Dispatch-User", "alice")
		request.Header.Set(contracts.DispatchLoginHeader, "bob")
		request.Header.Set("Content-Type", "application/json")
		return serveRefusalRequest(handler, request)
	}
	requireRefusalSetup(t, drain(512), http.StatusConflict)
	rows.record(t, "v2/drain-too-large", "REQUEST_TOO_LARGE", http.StatusRequestEntityTooLarge, drain(createRoute.BodyLimit.Bytes+1), nil)

	// The scope gate, a layer in front of the handler, answers a problem on such a route too: a
	// read-only token holds no person scope, which GET /api/v2/nodes requires.
	reader := mintPersonalToken(t, handler, "alice", "scope-missing", []string{model.ScopeRead})
	rows.record(t, "v2/scope-missing", "OAUTH_SCOPE_REQUIRED", http.StatusForbidden, agentRequest(t, handler, http.MethodGet, "/api/v2/nodes", nil, reader.Token), nil)

	// The keyed layer answers a repeat whose first answer it did not keep at that answer's status.
	large := http.NewServeMux()
	large.HandleFunc(http.MethodPost+" "+create, routeContext(withMount(&mount{version: apiV2, route: &createRoute, name: http.MethodPost + " " + create}, nil,
		served.keyedWrites(v1Route(served, routeDecl{Method: http.MethodPost, Pattern: create}, nil), func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, strings.Repeat("x", keyedAnswerKept+1))
		}))))
	sendLarge := func() *httptest.ResponseRecorder {
		return keyedRequest(t, large, http.MethodPost, create, map[string]any{"project": "GOLD", "title": "Large"}, "alice", "fixed-v2-large-answer")
	}
	requireRefusalSetup(t, sendLarge(), http.StatusCreated)
	rows.record(t, "v2/answer-not-kept-2xx", contracts.IdempotencyAnswerNotKept, http.StatusCreated, sendLarge(), nil)

	rule := ruleRig{handler: handler, database: database}
	parent := rule.file(t, "Problem parent", "in_progress", "")
	_ = rule.file(t, "Open child of the problem parent", "in_progress", parent)
	patch := func(key string, body map[string]any) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+key, body, "alice")
	}
	rows.record(t, "v2/issue-changed", "ISSUE_CHANGED", http.StatusConflict, patch(parent, map[string]any{"title": "Renamed", "expected_sequence": 1}), nil)
	rows.record(t, "v2/parent-status-conflict", "PARENT_STATUS_CONFLICT", http.StatusConflict, patch(parent, map[string]any{"status": "done"}), &parentStatusRuleRestated)
	rows.record(t, "v2/status-change-conflict", "PARENT_STATUS_CONFLICT", http.StatusConflict, patch(parent, map[string]any{"status": "done", "dry_run": true}), &parentStatusRuleRestated)
	rows.record(t, "v2/status-change-refusal", "STATUS_CHANGE_INPUT", http.StatusBadRequest, patch(parent, map[string]any{"include_children": true}), nil)

	foreignParent := rule.file(t, "Problem parent of a foreign child", "in_progress", "")
	foreignChild := requireCreatedIssue(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "SIDE", "title": "Open problem child in another project"}, "alice")).Key
	seedExec(t, database, "a foreign child of the problem parent", `update issues set parent_key = $1 where key = $2`, foreignParent, foreignChild)
	rows.record(t, "v2/foreign-child-open", "FOREIGN_CHILD_OPEN", http.StatusConflict, patch(foreignParent, map[string]any{"status": "retro", "refuse_open_foreign_children": true}), nil)

	rows.record(t, "v2/id-prefix-candidates", contracts.IDAmbiguous, http.StatusConflict, dispatchRequest(t, handler, http.MethodGet, "/api/v2/asks/a0000002", nil, "alice"), nil)

	duplicate := map[string]any{"project": "GOLD", "title": "Astrolabe calibration drifts after a reseat", "spec": duplicateSpecAstrolabe}
	rows.record(t, "v2/issue-duplicate", "POSSIBLE_DUPLICATE", http.StatusConflict, dispatchRequest(t, handler, http.MethodPost, create, duplicate, "alice"), nil)

	live := &liveRegistry{}
	live.set("session-one", "session-two")
	claimHandler, claimDB, _ := claimHandlerOn(t, live, testServerOptions{store: database, claimWalkBound: pastTheRun})
	seedExec(t, claimDB, "a claim of the problem parent at a fixed time", `update issues set claimed_by = '{"kind":"session","id":"session-one"}', claimed_at = $1 where key = $2`, refusalFixtureTime, parent)
	rows.record(t, "v2/issue-claimed", "ISSUE_CLAIMED", http.StatusConflict, bearerRequest(t, claimHandler, http.MethodPut, "/api/v2/issues/"+parent+"/claim", map[string]any{
		"actor": claimActorBody("session-two", "Second agent"),
	}), nil)

	apiV2DocumentRefusalRows(t, rows, handler, served)
	apiV2OwnServerRefusalRows(t, rows)
}

// apiV2DocumentRefusalRows are the /api/v2 refusals of a document: an edit's, the spec form's and
// a deleted document's.
func apiV2DocumentRefusalRows(t *testing.T, rows apiRefusalRows, handler http.Handler, served *server) {
	t.Helper()
	issue := createInteractionIssue(t, handler, "PROB", "Problems on document edits", "Body.\n\nShared line.\n\nShared line.\n")
	editID := chosenID("f0000100", 4)
	seedExec(t, served.deps.Store, "a /api/v2 edit document with a fixed id",
		`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
		 values ($1, $2, 'PROB', 'problem-edit-fixture-md', 'problem-edit-fixture.md', 'doc', $3)`,
		editID, issue.Key, idPrefixAuthor)
	seedExec(t, served.deps.Store, "the /api/v2 edit document's live text",
		`insert into doc_updates (artifact_id, version, update)
		 select $1, version, update from doc_updates where artifact_id = $2`,
		editID, issue.PrimaryArtifactID)
	edit := func(body map[string]any) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+editID+"/edits", body, "alice")
	}
	body := map[string]any{"ops": []map[string]any{{"op": "replace", "find": "Body.", "with": "Changed."}}}
	stale := maps.Clone(body)
	stale["precondition"] = map[string]string{"document": "sha256:" + strings.Repeat("0", 64)}
	rows.record(t, "v2/edit-precondition", "PRECONDITION_FAILED", http.StatusConflict, edit(stale), nil)
	ambiguous := map[string]any{"ops": []map[string]any{{"op": "replace", "find": "Shared line.", "with": "Changed."}}}
	rows.record(t, "v2/ambiguous-target", "TARGET_AMBIGUOUS", http.StatusConflict, edit(ambiguous), nil)
	original := served.deps.Docs
	served.deps.Docs = lostRefusalEdit{original}
	response := edit(body)
	served.deps.Docs = original
	rows.record(t, "v2/edit-lost", "EDIT_LOST_TO_CONCURRENT_CHANGE", http.StatusConflict, response, nil)

	deletedID := chosenID("f0000100", 6)
	seedExec(t, served.deps.Store, "a document to delete with a fixed id",
		`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
		 values ($1, $2, 'PROB', 'deleted-fixture-md', 'deleted-fixture.md', 'doc', $3)`,
		deletedID, issue.Key, idPrefixAuthor)
	markHistory(t, served.deps.Store, deletedID, "artifact.removed", `mark as (
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		select id, '2026-01-01T00:00:00Z'::timestamptz, '{"kind":"user","id":"alice"}', $2 from doc
		returning artifact_id)`, 1)
	rows.record(t, "v2/artifact-deleted", "ARTIFACT_DELETED", http.StatusGone, dispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+deletedID, nil, "alice"), nil)

	form := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1", clock: clocktest.New(refusalFixtureTime)})
	seedExec(t, form.database, "an issue under the spec root",
		`insert into issues (key, project_key, number, title, parent_key, created_by, rank)
		 values ('ACME-3', 'ACME', 3, 'A document that breaks the form', $1, $2, 'Z')`,
		form.root, idPrefixAuthor)
	id := chosenID("f0000100", 5)
	seedExec(t, form.database, "a spec artifact with a fixed id",
		`insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
		 values ($1, 'ACME-3', 'ACME', 'spec', 'spec.md', 'doc', true, $2)`,
		id, idPrefixAuthor)
	fault := formFaults[0]
	seedExec(t, form.database, "a broken version of the spec", `insert into artifact_versions (artifact_id, number, markdown) values ($1, 1, $2)`, id, fault.document(fault.broken))
	rows.record(t, "v2/spec-form", "SPEC_FORM", http.StatusConflict, dispatchRequest(t, form.handler, http.MethodPost, "/api/v2/artifacts/"+id+"/approval-requests", map[string]any{}, "alice"), nil)
}

// apiV2OwnServerRefusalRows are the /api/v2 refusals a server of their own answers: an issue map
// past its walk bound, and a stop no session answers.
func apiV2OwnServerRefusalRows(t *testing.T, rows apiRefusalRows) {
	t.Helper()
	issueMaps := newIssueMapFixtureWithOptions(t, testServerOptions{issueMapWalkLimit: 3, clock: clocktest.New(refusalFixtureTime)})
	root := issueMaps.create(t, "R", "", "")
	seedIssueMapCards(t, issueMaps, root, 4)
	rows.record(t, "v2/map-too-large", "MAP_TOO_LARGE", http.StatusUnprocessableEntity, dispatchRequest(t, issueMaps.handler, http.MethodGet, "/api/v2/issues/"+root+"/map", nil, "alice"), nil)

	stops, _, _ := newTestServer(t, testServerOptions{agentStream: agentstream.NewMemory(), clock: clocktest.New(refusalFixtureTime)})
	rows.record(t, "v2/agent-no-answer", "AGENT_NO_ANSWER", http.StatusConflict,
		dispatchRequest(t, stops, http.MethodPost, "/api/v2"+interruptTestPath, agentInterruptInput{TurnID: "absent"}, "alice"), nil)
}
