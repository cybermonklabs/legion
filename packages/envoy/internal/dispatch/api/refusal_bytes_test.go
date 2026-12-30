//go:build testhooks

package api

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

var updateRefusalGoldens = flag.Bool("updateRefusalGoldens", false, "rewrite testdata/refusal-bytes.json")

var refusalFixtureTime = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

type apiRefusalBytes struct {
	Status      int         `json:"status"`
	ContentType string      `json:"content_type"`
	Headers     http.Header `json:"headers"`
	Body        string      `json:"body"`
}

type apiRefusalRows map[string]apiRefusalBytes

func captureAPIRefusal(response *httptest.ResponseRecorder) apiRefusalBytes {
	header := response.Result().Header
	kept := make(http.Header)
	for _, key := range []string{"Retry-After", "Allow", "Deprecation", "Link", "Sunset", "Idempotency-Replayed"} {
		if values, ok := header[http.CanonicalHeaderKey(key)]; ok {
			kept[key] = values
		}
	}
	return apiRefusalBytes{Status: response.Code, ContentType: header.Get("Content-Type"), Headers: kept, Body: response.Body.String()}
}

func (rows apiRefusalRows) record(t *testing.T, name, code string, status int, response *httptest.ResponseRecorder) {
	t.Helper()
	if _, exists := rows[name]; exists {
		t.Fatalf("duplicate refusal row %q", name)
	}
	var body struct {
		Code string `json:"code"`
	}
	if code != "" {
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Errorf("%s: decode refusal %q: %v", name, response.Body.String(), err)
			return
		}
	}
	if response.Code != status || body.Code != code {
		t.Errorf("%s: got %d %s, want %d %s", name, response.Code, response.Body.String(), status, code)
	}
	rows[name] = captureAPIRefusal(response)
}

func compareRefusalRows[T any](t *testing.T, got, want map[string]T) {
	t.Helper()
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if actual, ok := got[name]; !ok {
			t.Errorf("missing refusal row %q", name)
		} else if !reflect.DeepEqual(actual, want[name]) {
			t.Errorf("%s:\n got %+v\nwant %+v", name, actual, want[name])
		}
	}
	for _, name := range slices.Sorted(maps.Keys(got)) {
		if _, ok := want[name]; !ok {
			t.Errorf("extra refusal row %q", name)
		}
	}
}

// TestEachAPIRefusalKeepsItsBytes holds the status, content type, kept headers and body of each
// refusal it brings about to its row of testdata/refusal-bytes.json. The rows hold refusals of the
// layers routes share (identity and tokens, the query and body decoders, the body drain, the keyed
// layer, the closed-issue upload layer and the test hooks), a kept refusal's replay, the refusals
// the secrets broker answers, and each rich body a handler writes, each on the versions its rows
// name. A refusal whose bytes change on every run, as an upstream's error text with a random port
// does, has no row. Rewrite the file with -updateRefusalGoldens only where an answer is meant to
// change; the test compares or writes it only once every group of rows ran to its end and no row
// failed.
func TestEachAPIRefusalKeepsItsBytes(t *testing.T) {
	t.Parallel()
	storetest.SkipWithoutDatabase(t)
	databases := []struct {
		name string
		rows func(*testing.T, apiRefusalRows)
	}{
		{"tokens, subscribers and one server", onOneRefusalDatabase(apiBrokerRefusalRows, apiBoxSignInRefusalRows,
			apiLimitedTokenRefusalRows, apiINFRA979TokenRefusalRows, apiSubscriberRefusalRows, apiOneServerRefusalRows)},
		{"linked read, claim and map", onOneRefusalDatabase(apiLinkedReadRefusalRows, apiClaimListenerRefusalRows,
			apiIssueMapRefusalRows)},
		{"architecture, spec form, broadcast and upload", onOneRefusalDatabase(apiArchitectureSourceRefusalRows, apiSpecFormRefusalRows,
			apiBroadcastRefusalRows, apiUploadPreconditionRefusalRows)},
		{"check run, message replies, contended claim and test hooks", onOneRefusalDatabase(apiCheckRunRefusalRows,
			apiMessageReplyRefusalRows, apiContendedClaimRefusalRows, apiTestHookRefusalRows)},
		{"kept role reply, schema and stop", onOneRefusalDatabase(apiKeptRoleReplyRefusalRows, apiOutsideSchemaRefusalRows,
			apiAgentStopRefusalRows)},
	}
	found := make([]apiRefusalRows, len(databases))
	ended := make([]bool, len(databases))
	t.Run("databases", func(t *testing.T) {
		var running sync.WaitGroup
		for index, database := range databases {
			found[index] = make(apiRefusalRows)
			running.Go(func() {
				// Not parallel: the databases run together in this test's own slot, since a parallel subtest waits for a slot behind every parallel test of the binary.
				t.Run(database.name, func(t *testing.T) {
					database.rows(t, found[index])
					ended[index] = true
				})
			})
		}
		running.Wait()
	})
	var unended []string
	for index, database := range databases {
		if !ended[index] {
			unended = append(unended, database.name)
		}
	}
	if len(unended) > 0 {
		t.Fatalf("the rows of %s did not run to their end, so the golden is neither compared nor written", strings.Join(unended, "; "))
	}
	rows := make(apiRefusalRows)
	for _, group := range found {
		for name, row := range group {
			if _, exists := rows[name]; exists {
				t.Errorf("duplicate refusal row %q", name)
			}
			rows[name] = row
		}
	}

	if t.Failed() {
		return
	}
	const path = "testdata/refusal-bytes.json"
	if *updateRefusalGoldens {
		data, err := json.MarshalIndent(rows, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var want apiRefusalRows
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatal(err)
	}
	compareRefusalRows(t, rows, want)
}

func onOneRefusalDatabase(groups ...func(*testing.T, apiRefusalRows, *store.Store)) func(*testing.T, apiRefusalRows) {
	return func(t *testing.T, rows apiRefusalRows) {
		database := storetest.Open(t)
		for _, group := range groups {
			group(t, rows, database)
		}
	}
}

func apiOneServerRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	options := nearCopyVerdictOptions(t)
	options.parentStatusRuleProjects = []string{ruleProject}
	options.clock = clocktest.New(refusalFixtureTime)
	options.store = database
	handler, _, _, served := newRegisteredTestServer(t, options)
	apiBasicRefusalRows(t, rows, handler)
	apiKeyReplayRefusalRows(t, rows, handler, database)
	apiIssueRefusalRows(t, rows, handler, database)
	apiDocumentRefusalRows(t, rows, handler, served)
	apiINFRA979LayerRefusalRows(t, rows, handler)
	apiINFRA979RefusalRows(t, rows, handler, database)
}

func serveRefusalRequest(handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func requireRefusalSetup(t *testing.T, response *httptest.ResponseRecorder, status int) {
	t.Helper()
	if response.Code != status {
		t.Fatalf("set up refusal: got %d %s, want %d", response.Code, response.Body.String(), status)
	}
}

func apiBasicRefusalRows(t *testing.T, rows apiRefusalRows, handler http.Handler) {
	t.Helper()
	rows.record(t, "v1/plain", "NOT_FOUND", 404, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/NOPE-1", nil, "alice"))
	rows.record(t, "v1/authentication", "NO_IDENTITY", 401, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/NOPE-1", nil, ""))
	rows.record(t, "v2/plain", "ISSUE_NOT_FOUND", 404, dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/NOPE-1", nil, "alice"))
	rows.record(t, "v2/query-key-unknown", "QUERY_KEY_UNKNOWN", 400, dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/NOPE-1?unknown=1", nil, "alice"))
	decoded := httptest.NewRequest(http.MethodPost, "/api/v2/issues", strings.NewReader("{"))
	decoded.Header.Set("X-Dispatch-User", "alice")
	decoded.Header.Set("Content-Type", "application/json")
	rows.record(t, "v2/decode", "INVALID_JSON", 400, serveRefusalRequest(handler, decoded))

	drain := func(size int64) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/NOPE-1/messages", endlessBody(size))
		request.Header.Set("X-Dispatch-User", "alice")
		request.Header.Set(contracts.DispatchLoginHeader, "bob")
		request.Header.Set("Content-Type", "application/json")
		return serveRefusalRequest(handler, request)
	}
	requireRefusalSetup(t, drain(512), http.StatusConflict)
	rows.record(t, "v1/drain-replaces-refusal", "REQUEST_TOO_LARGE", 413, drain(maxJSONRequestBytes+1))
}

func apiKeyReplayRefusalRows(t *testing.T, rows apiRefusalRows, handler http.Handler, database *store.Store) {
	t.Helper()
	const pattern = "/api/v1/refusal/{thing}/writes"
	rig := newKeyedRigWith(t, testServerOptions{store: database, clock: clocktest.New(refusalFixtureTime)}, pattern,
		func(_ int32, w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, strings.Repeat("x", keyedAnswerKept+1))
		})
	large := func() *httptest.ResponseRecorder {
		return keyedRequest(t, rig.handler, http.MethodPost, "/api/v1/refusal/a/writes", nil, "alice", "large-fixed-answer")
	}
	first := large()
	requireRefusalSetup(t, first, http.StatusCreated)
	if first.Body.Len() != keyedAnswerKept+1 {
		t.Fatalf("first keyed answer: got %d bytes, want %d", first.Body.Len(), keyedAnswerKept+1)
	}
	again := large()
	rows.record(t, "v1/answer-not-kept-2xx", "ANSWER_NOT_KEPT", 201, again)
	if !replayed(again) || rig.runs.Load() != 1 {
		t.Fatal("the oversized keyed answer was not replayed as its original status")
	}

	refuse := func() *httptest.ResponseRecorder {
		return keyedRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "GOLD"}, "alice", "fixed-kept-refusal")
	}
	createTestProject(t, handler, "GOLD")
	first, again = refuse(), refuse()
	requireRefusalSetup(t, first, http.StatusBadRequest)
	if !replayed(again) || first.Body.String() != again.Body.String() {
		t.Fatal("the keyed refusal did not replay the first refusal's bytes")
	}
	rows.record(t, "v1/kept-refusal-replayed", "INVALID_ISSUE", 400, again)

	const statusPattern = "/api/v1/issues/{key}/status-change"
	const target = "/api/v1/issues/GOLD-1/status-change"
	const key = "fixed-status-only"
	body := map[string]any{"status": "in_progress"}
	point := statusChangeRecovery{Changed: []statusChangeEntry{{Key: "GOLD-1", Status: "in_progress", PreviousLastSeq: 7}}}
	holdRequestKey(t, database, heldKey{
		login: "alice", key: key, status: new(http.StatusConflict), recovery: point, pattern: statusPattern,
		request: jsonRequest(t, http.MethodPost, target, body, map[string]string{"key": "GOLD-1"}),
	})
	seedExec(t, database, "a status-change answer whose body was not kept",
		`update request_keys set response = null, committed_at = $1 where login = 'alice' and idempotency_key = $2`,
		refusalFixtureTime, key)
	response := keyedRequest(t, handler, http.MethodPost, target, body, "alice", key)
	rows.record(t, "v1/status-change-answer-not-kept", "ANSWER_NOT_KEPT", 409, response)
	if refused := decodeBody[statusChangeRefusal](t, response); !replayed(response) || !reflect.DeepEqual(refused.Changed, point.Changed) {
		t.Fatalf("status-only keyed answer omitted its recovery entry: %s", response.Body.String())
	}

	keptRefusal := func(pattern, target string, pathValues map[string]string, key string, status int, stored string) *httptest.ResponseRecorder {
		body := map[string]any{"state": "approved"}
		holdRequestKey(t, database, heldKey{
			login: "alice", key: key, status: &status, pattern: pattern,
			request: jsonRequest(t, http.MethodPost, target, body, pathValues),
		})
		seedExec(t, database, "a refusal an earlier build kept",
			`update request_keys set response = $2, headers = $3 where login = 'alice' and idempotency_key = $1`,
			key, []byte(stored), []byte(`{"Content-Type":["application/json"]}`))
		return keyedRequest(t, handler, http.MethodPost, target, body, "alice", key)
	}
	rows.record(t, "v1/kept-broker-refusal-replayed", "DECIDE_ON_BROKER_PAGE", http.StatusForbidden, keptRefusal(
		"/api/v1/credential-requests/{id}/approve", "/api/v1/credential-requests/rec1/approve", map[string]string{"id": "rec1"},
		"fixed-kept-broker-refusal", http.StatusForbidden, refusalBrokerDeclared))
	rows.record(t, "v1/kept-own-broker-route-refusal-replayed", "INVALID_DECISION", http.StatusBadRequest, keptRefusal(
		"/api/v1/credential-requests/{id}/approve", "/api/v1/credential-requests/rec1/approve", map[string]string{"id": "rec1"},
		"fixed-kept-own-refusal", http.StatusBadRequest, `{"code":"INVALID_DECISION","error":"request body must be a JSON object"}`+"\n"))
}

func apiIssueRefusalRows(t *testing.T, rows apiRefusalRows, handler http.Handler, database *store.Store) {
	t.Helper()
	createTestProject(t, handler, ruleProject)
	rule := ruleRig{handler: handler, database: database}
	parent := rule.file(t, "Refusal parent", "in_progress", "")
	_ = rule.file(t, "Open child in the same project", "in_progress", parent)
	rows.record(t, "v1/parent-status-conflict", "PARENT_STATUS_CONFLICT", 409, rule.send(t, patchOf(parent, map[string]any{"status": "done"})))
	statusPath := "/api/v1/issues/" + parent + "/status-change"
	rows.record(t, "v1/status-change-conflict", "PARENT_STATUS_CONFLICT", 409, rule.send(t, statusChangeOf(parent, map[string]any{"status": "done"})))
	rows.record(t, "v1/status-change-refusal", "STATUS_CHANGE_INPUT", 400, rule.send(t, statusChangeOf(parent, map[string]any{})))
	rows.record(t, "v1/status-change-layer-refusal", "NO_IDENTITY", 401, dispatchRequest(t, handler, http.MethodPost, statusPath, map[string]any{"status": "done"}, ""))

	foreignParent := rule.file(t, "Parent of a foreign child", "in_progress", "")
	createTestProject(t, handler, "SIDE")
	foreignChild := requireCreatedIssue(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "SIDE", "title": "Open child in another project"}, "alice")).Key
	seedExec(t, database, "a foreign child", `update issues set parent_key = $1 where key = $2`, foreignParent, foreignChild)
	rows.record(t, "v1/foreign-child-open", "FOREIGN_CHILD_OPEN", 409, rule.send(t, patchOf(foreignParent, map[string]any{"status": "retro", "refuse_open_foreign_children": true})))

	for i := 1; i <= 2; i++ {
		askID, documentID := chosenID("a0000002", i), chosenID("f0000100", i+6)
		seedExec(t, database, "a question document with a fixed id",
			`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			 values ($1::uuid, $2, $3, $4, $5, 'doc', $6::jsonb)`,
			documentID, parent, ruleProject, fmt.Sprintf("refusal-question-%d-md", i), fmt.Sprintf("refusal-question-%d.md", i), idPrefixAuthor)
		seedAsk(t, database, parent, askID, fmt.Sprintf("Which path %d?", i))
		seedExec(t, database, "the ask's fixed question document",
			`update asks set anchor = jsonb_build_object('artifact_id', $2::text) where id = $1::uuid`,
			askID, documentID)
	}
	rows.record(t, "v1/id-prefix-candidates", contracts.IDAmbiguous, 409, dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/a0000002", nil, "alice"))

	duplicate := map[string]any{"project": "GOLD", "title": "Astrolabe calibration drifts after a reseat", "spec": duplicateSpecAstrolabe}
	requireRefusalSetup(t, createIssueRequest(t, handler, duplicate), http.StatusCreated)
	rows.record(t, "v1/issue-duplicate", "POSSIBLE_DUPLICATE", 409, createIssueRequest(t, handler, duplicate))

	statePath := "/api/v1/me/issues/" + parent + "/state"
	requireRefusalSetup(t, dispatchRequest(t, handler, http.MethodPut, statePath, map[string]any{"seq": 1, "dismissed": []string{"kept"}}, "alice"), http.StatusOK)
	rows.record(t, "v1/user-state-stale", "STATE_STALE", 409, dispatchRequest(t, handler, http.MethodPut, statePath, map[string]any{"seq": 1, "dismissed": []string{"stale"}}, "alice"))
	markPath := "/api/v2/me/marks/issue/" + parent
	requireRefusalSetup(t, dispatchRequest(t, handler, http.MethodPatch, markPath, map[string]any{"seq": 5, "pinned": true}, "alice"), http.StatusOK)
	rows.record(t, "v2/mark-stale", "STATE_STALE", 409, dispatchRequest(t, handler, http.MethodPatch, markPath, map[string]any{"seq": 5, "pinned": false}, "alice"))

	live := &liveRegistry{}
	live.set("session-one", "session-two")
	claimHandler, claimDB, _ := claimHandlerOn(t, live, testServerOptions{store: database, issuesTestOptions: issuesTestOptions{claimWalkBound: pastTheRun}})
	seedExec(t, claimDB, "an existing claim at a fixed time", `update issues set claimed_by = '{"kind":"session","id":"session-one"}', claimed_at = $1 where key = $2`, refusalFixtureTime, parent)
	rows.record(t, "v1/issue-claimed", "ISSUE_CLAIMED", 409, bearerRequest(t, claimHandler, http.MethodPost, "/api/v1/issues/"+parent+"/claim", map[string]any{
		"actor": claimActorBody("session-two", "Second agent"),
	}))
}

type lostRefusalEdit struct{ docs.API }

func (lostRefusalEdit) ApplyOps(_ context.Context, _ string, _ []model.EditOp, _ model.Actor, _ *model.EditPrecondition) (docs.EditOutcome, error) {
	return docs.EditOutcome{}, &docs.ErrEditLost{Ops: []int{0}, Participants: []model.Actor{{Kind: "user", ID: "bob"}}}
}

type lostSuggestionEdit struct{ docs.API }

func (lostSuggestionEdit) ApplyOps(_ context.Context, _ string, _ []model.EditOp, _ model.Actor, _ *model.EditPrecondition) (docs.EditOutcome, error) {
	return docs.EditOutcome{}, &docs.ErrEditLost{Suggestion: "Changed.", Participants: []model.Actor{{Kind: "user", ID: "bob"}}}
}

func apiDocumentRefusalRows(t *testing.T, rows apiRefusalRows, handler http.Handler, served *server) {
	t.Helper()
	issue := createInteractionIssue(t, handler, "DOCS", "Refusals on document edits", "Body.\n\nShared line.\n\nShared line.\n")
	editID := chosenID("f0000100", 3)
	seedExec(t, served.deps.Store, "an edit document with a fixed id",
		`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
		 values ($1, $2, 'DOCS', 'edit-fixture-md', 'edit-fixture.md', 'doc', $3)`,
		editID, issue.Key, idPrefixAuthor)
	seedExec(t, served.deps.Store, "the edit document's live text",
		`insert into doc_updates (artifact_id, version, update)
		 select $1, version, update from doc_updates where artifact_id = $2`,
		editID, issue.PrimaryArtifactID)
	path := "/api/v1/artifacts/" + editID + "/edits"
	body := map[string]any{"ops": []map[string]any{{"op": "replace", "find": "Body.", "with": "Changed."}}, "actor": sessionActor()}
	stale := maps.Clone(body)
	stale["precondition"] = map[string]string{"document": "sha256:" + strings.Repeat("0", 64)}
	rows.record(t, "v1/edit-precondition", "PRECONDITION_FAILED", 409, sessionRequest(t, handler, http.MethodPost, path, stale))
	ambiguous := maps.Clone(body)
	ambiguous["ops"] = []map[string]any{{"op": "replace", "find": "Shared line.", "with": "Changed."}}
	rows.record(t, "v1/ambiguous-target", "TARGET_AMBIGUOUS", 409, sessionRequest(t, handler, http.MethodPost, path, ambiguous))
	original := served.deps.Docs
	served.deps.Docs = lostRefusalEdit{original}
	response := sessionRequest(t, handler, http.MethodPost, path, body)
	served.deps.Docs = original
	rows.record(t, "v1/edit-lost", "EDIT_LOST_TO_CONCURRENT_CHANGE", 409, response)
	served.deps.Docs = lostSuggestionEdit{original}
	for _, version := range []string{"v1", "v2"} {
		rows.record(t, version+"/edit-lost-suggestion", "EDIT_LOST_TO_CONCURRENT_CHANGE", 409,
			sessionRequest(t, handler, http.MethodPost, "/api/"+version+"/artifacts/"+editID+"/edits", body))
	}
	served.deps.Docs = original

	seedExec(t, served.deps.Store, "a delete mark at a fixed time",
		`insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		 values ($1, $2, '{"kind":"user","id":"alice"}', 1)`,
		editID, refusalFixtureTime)
	for _, version := range []string{"v1", "v2"} {
		rows.record(t, version+"/artifact-deleted", "ARTIFACT_DELETED", http.StatusGone,
			dispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/artifacts/"+editID, nil, "alice"))
	}
}

func apiSpecFormRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	form := newSpecFormTree(t, testServerOptions{documentsTestOptions: documentsTestOptions{specRoots: "ACME-1"}, clock: clocktest.New(refusalFixtureTime), store: database})
	seedExec(t, form.database, "an issue under the spec root",
		`insert into issues (key, project_key, number, title, parent_key, created_by, rank)
		 values ('ACME-3', 'ACME', 3, 'A document that breaks the form', $1, $2, 'Z')`,
		form.root, idPrefixAuthor)
	id := chosenID("f0000100", 1)
	seedExec(t, form.database, "a spec artifact with a fixed id",
		`insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
		 values ($1, 'ACME-3', 'ACME', 'spec', 'spec.md', 'doc', true, $2)`,
		id, idPrefixAuthor)
	fault := formFaults[0]
	seedExec(t, form.database, "a broken version of the spec", `insert into artifact_versions (artifact_id, number, markdown) values ($1, 1, $2)`, id, fault.document(fault.broken))
	rows.record(t, "v1/spec-form", "SPEC_FORM", 409, reviewFormVersion(t, form.handler, id, 1, "approved"))
}

const (
	refusalBrokerDeclared = `{"code":"DECIDE_ON_BROKER_PAGE","error":"decide on the broker's page",` +
		`"approve_url":"https://secrets.example.test/approve/rec1","answer_id":"answer-fixed-1"}` + "\n"
	refusalBrokerUndeclared = `{"code":"GRANT_SHIFTING","error":"a code a newer broker answers","answer_id":"answer-fixed-2"}` + "\n"
)

func apiBrokerRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	broker := newRefusingBroker(t)
	handler, _, _ := newTestServer(t, testServerOptions{identityTestOptions: identityTestOptions{agentSecretsURL: broker.server.URL}, clock: clocktest.New(refusalFixtureTime), store: database})
	const declared, undeclared = refusalBrokerDeclared, refusalBrokerUndeclared
	for _, row := range []struct {
		name, method, target, body, code string
		status, result                   int
		input                            any
	}{
		{"v1/broker-declared", http.MethodPost, "/api/v1/credential-requests/rec1/approve", declared, "DECIDE_ON_BROKER_PAGE", 403, 403, nil},
		{"v1/broker-undeclared", http.MethodPost, "/api/v1/credential-grants/grant1/revoke", undeclared, "GRANT_SHIFTING", 409, 409, nil},
		{"v1/broker-code-shape", http.MethodPost, "/api/v1/credential-grants/grant1/revoke", `{"code":"bad-code","error":"a refusal with a nonconforming code"}` + "\n", "AGENT_SECRETS_UNAVAILABLE", 409, 409, nil},
		{"v1/broker-gateway-html", http.MethodGet, "/api/v1/signins", `<html>Bad Gateway</html>`, "AGENT_SECRETS_UNAVAILABLE", 502, 502, nil},
		{"v2/broker-declared", http.MethodPut, "/api/v2/credential-requests/rec1/state", declared, "DECIDE_ON_BROKER_PAGE", 403, 403, map[string]any{"state": "approved"}},
		{"v2/broker-undeclared", http.MethodDelete, "/api/v2/credential-grants/grant1", undeclared, "AGENT_SECRETS_REFUSAL_UNDECLARED", 409, 502, nil},
	} {
		broker.refuse(row.status, row.body, "")
		response := dispatchRequest(t, handler, row.method, row.target, row.input, "alice")
		if calls := broker.calls(); len(calls) != 1 {
			t.Fatalf("%s: got %v broker calls, want one", row.name, calls)
		}
		rows.record(t, row.name, row.code, row.result, response)
	}

	own := func(name, key, code string, status int, body any) {
		t.Helper()
		const approve = "/api/v1/credential-requests/rec1/approve"
		first := keyedRequest(t, handler, http.MethodPost, approve, body, "alice", key)
		again := keyedRequest(t, handler, http.MethodPost, approve, body, "alice", key)
		if again.Body.String() != first.Body.String() {
			t.Errorf("%s: the repeat %q is not the first answer %q", name, again.Body, first.Body)
		}
		rows.record(t, name, code, status, first)
		rows.record(t, name+"-repeat", code, status, again)
	}
	broker.refuse(http.StatusForbidden, refusalBrokerDeclared, "")
	own("v1/broker-route-invalid-decision", "own-invalid-decision", "INVALID_DECISION", http.StatusBadRequest, []any{})
	own("v1/broker-route-too-large", "own-too-large", "REQUEST_TOO_LARGE", http.StatusRequestEntityTooLarge, strings.Repeat("x", int(maxJSONRequestBytes)))
	if calls := broker.calls(); len(calls) != 0 {
		t.Errorf("Dispatch's own refusals called the broker: %v", calls)
	}
	installation := appInstallationServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"message":"Bad credentials","documentation_url":"https://docs.github.com/rest","status":"401"}`)
	})
	for _, version := range []string{"v1", "v2"} {
		path := "/api/v1/github/app-installation/acme/widgets"
		if version == "v2" {
			path = "/api/v2/repositories/acme/widgets/app-installation"
		}
		rows.record(t, version+"/github-app-installation-unreadable", "GITHUB_UNREADABLE", http.StatusBadGateway,
			dispatchRequest(t, installation, http.MethodGet, path, nil, "alice"))
	}
}

func apiBoxSignInRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	credentials := newFakeBrokerRig(t)
	rig := newBrokerTokenRigOn(t, testServerOptions{
		identityTestOptions: identityTestOptions{agentSecretsURL: credentials.server.URL},
		projectsTestOptions: projectsTestOptions{admins: []string{brokerTestPerson}},
		store:               database,
	})
	caller := newBrokerCaller(t)
	const token = "confirmed-box-with-approve"
	rig.broker.Says(token, signInApproveAnswer(caller.jkt))
	send := func() *httptest.ResponseRecorder {
		request := caller.presenting(t, http.MethodPost, "/api/v1/credential-requests/rec1/approve", token, map[string]any{"code": "ABCD-2345"})
		request.Header.Set(contracts.IdempotencyKeyHeader, "own-browser-sign-in")
		return rig.serve(request)
	}
	first, again := send(), send()
	if again.Body.String() != first.Body.String() {
		t.Errorf("the repeat %q is not the first answer %q", again.Body, first.Body)
	}
	rows.record(t, "v1/broker-route-browser-sign-in", "BROWSER_SIGN_IN_REQUIRED", http.StatusForbidden, first)
	rows.record(t, "v1/broker-route-browser-sign-in-repeat", "BROWSER_SIGN_IN_REQUIRED", http.StatusForbidden, again)
}

func apiLinkedReadRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	const commit = "9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f"
	github := http.NewServeMux()
	github.HandleFunc("GET /repos/acme/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`)
	})
	github.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"token":"ghs_fake_77","expires_at":"2099-01-01T00:00:00Z"}`)
	})
	github.HandleFunc("GET /repos/acme/widgets/commits/"+commit, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = io.WriteString(w, `{"message":"No commit found for SHA: `+commit+`"}`)
	})
	github.HandleFunc("GET /repos/acme/tools/pulls/7", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"message":"Server Error"}`)
	})
	linked, _, _ := newTestServer(t, testServerOptions{
		githubTestOptions: githubTestOptions{
			app:           &auth.AppConfig{ClientID: "Iv1.test", PEM: fixtureAppPEM(t)},
			githubAPIBase: githubtest.Server(t, githubtest.Spec{Handle: github.ServeHTTP}),
		},
		store: database,
	})
	issue := issueInRepository(t, linked, "RELL", "acme/widgets", "A linked read that did not answer").Key
	uploadDocument(t, linked, "/api/v1/issues/"+issue, "verification.md", twoChecks)
	linkPullRequests(t, linked, issue, "https://github.com/acme/tools/pull/7")
	rows.record(t, "v1/result-linked-read-unreadable", "GITHUB_UNREADABLE", http.StatusBadGateway,
		recordResult(t, linked, issue, resultBody("k1", "pass", commit, nil)))
}

func apiArchitectureSourceRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	sources := twoSourceFake()
	options := architectureAppOptions(t, sources)
	options.store = database
	architecture, _, _ := newTestServer(t, options)
	createTestProject(t, architecture, "CORE")
	rows.record(t, "v1/architecture-source-access", "SOURCE_ACCESS", http.StatusConflict,
		dispatchRequest(t, architecture, http.MethodPut, sourcePath("CORE", "legion/missing"), map[string]string{"branch": "main"}, "alice"))
	putSource(t, architecture, "CORE", "legion/arch", "main")
	sources.repos["legion/arch"].branchMissing = true
	rows.record(t, "v1/architecture-source-sync-access", "SOURCE_ACCESS", http.StatusConflict,
		dispatchRequest(t, architecture, http.MethodPost, sourcePath("CORE", "legion/arch")+"/sync", nil, "alice"))
	syncKept := func() *httptest.ResponseRecorder {
		return keyedRequest(t, architecture, http.MethodPost, sourcePath("CORE", "legion/arch")+"/sync", nil, "alice", "fixed-kept-source-sync")
	}
	first, again := syncKept(), syncKept()
	if !replayed(again) || again.Body.String() != first.Body.String() {
		t.Errorf("the kept SOURCE_ACCESS was answered %q, then %q", first.Body, again.Body)
	}
	rows.record(t, "v1/kept-source-sync-access-replayed", "SOURCE_ACCESS", http.StatusConflict, again)
	rows.record(t, "v1/delivery-settings-access", "DELIVERY_SETTINGS_ACCESS", http.StatusConflict,
		dispatchRequest(t, architecture, http.MethodPut, "/api/v1/settings/delivery", map[string]any{
			"deploy_repo": "acme/widgets", "deploy_workflow_path": ".github/workflows/deploy.yml",
			"production_job_names":    []string{"widgets-release / widgets-release"},
			"pr_checks_workflow_path": ".github/workflows/pr-checks.yml", "population_authors": []string{"octocat"},
		}, "alice"))
}

func apiCheckRunRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	rig := newSpecResultsRigOn(t, testServerOptions{store: database})
	rig.github.checkRunStatus = http.StatusNotFound
	rows.record(t, "v1/result-check-run-not-shown", "CHECK_RUN_NOT_SHOWN", http.StatusForbidden, rig.post(t, specResultsProject, rig.token(nil), passOf(buildCheck)))
}

func refusalListenerOutage(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = io.WriteString(w, `{"error":"the listener is draining"}`)
}

func withLinkID(response *httptest.ResponseRecorder, id string) *httptest.ResponseRecorder {
	held := httptest.NewRecorder()
	for name, values := range response.Result().Header {
		for _, value := range values {
			if name == "Link" {
				value = strings.ReplaceAll(value, id, "{id}")
			}
			held.Header().Add(name, value)
		}
	}
	held.WriteHeader(response.Code)
	_, _ = held.Write(response.Body.Bytes())
	return held
}

func apiBroadcastRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	recipients, _ := newBroadcastListener(t, broadcastSessions, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/registry/tester" {
			return false
		}
		refusalListenerOutage(w)
		return true
	})
	broadcast, _, _ := newTestServer(t, testServerOptions{envoyURL: recipients.URL, relay: true, store: database})
	rows.record(t, "v1/broadcast-envoy-unavailable", "ENVOY_UNAVAILABLE", http.StatusServiceUnavailable, postBroadcast(t, broadcast, map[string]any{
		"body": "Status?", "delivery": "steer", "session_ids": []string{"planner", "tester"},
	}, "alice"))
}

func apiSubscriberRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	var topic atomic.Pointer[string]
	interests := http.NewServeMux()
	interests.HandleFunc("GET /v1/interests/planner", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"session_id":"planner","topics":[%q],"updated_at":1700000000000}`, *topic.Load())
	})
	interests.HandleFunc("POST /v1/interests/unsubscribe", func(w http.ResponseWriter, _ *http.Request) { refusalListenerOutage(w) })
	interests.HandleFunc("GET /v1/sessions", func(w http.ResponseWriter, _ *http.Request) { refusalListenerOutage(w) })
	listener := httptest.NewServer(interests)
	testcleanup.Add(t, listener.Close)
	subscribers, _, _ := newTestServer(t, testServerOptions{envoyURL: listener.URL, store: database})
	key := createTestIssue(t, subscribers, "TEST", "Remove a subscription")
	subscription := "notifications.dispatch.issue." + key + ".>"
	topic.Store(&subscription)
	removal := newDispatchRequest(t, http.MethodDelete, "/api/v1/issues/"+key+"/subscribers/planner", nil, "alice")
	removal.Header.Set(contracts.DispatchWebBuildHeader, earlierPageBuild)
	rows.record(t, "v1/unsubscribe-earlier-page", "EARLIER_PAGE_REFUSED", http.StatusConflict, serveRefusalRequest(subscribers, removal))
	rows.record(t, "v1/agents-envoy-unavailable", "ENVOY_UNAVAILABLE", http.StatusServiceUnavailable,
		dispatchRequest(t, agentsHandlerWithStore(t, listener.URL, database), http.MethodGet, "/api/v1/agents", nil, "alice"))
}

func apiClaimListenerRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	var holderUnread atomic.Bool
	holders, _ := newBroadcastListener(t, broadcastSessions, func(w http.ResponseWriter, r *http.Request) bool {
		if !holderUnread.Load() || r.Method != http.MethodGet || r.URL.Path != "/v1/registry/planner" {
			return false
		}
		refusalListenerOutage(w)
		return true
	})
	claims, _, _ := newTestServer(t, testServerOptions{envoyURL: holders.URL, relay: true, store: database})
	claim := "/api/v1/issues/" + claimIssueKey(t, claims, "todo") + "/claim"
	requireRefusalSetup(t, bearerRequest(t, claims, http.MethodPost, claim, map[string]any{"actor": claimActorBody("planner", "planner")}), http.StatusOK)
	holderUnread.Store(true)
	rows.record(t, "v1/claim-envoy-unavailable", "ENVOY_UNAVAILABLE", http.StatusServiceUnavailable,
		bearerRequest(t, claims, http.MethodPost, claim, map[string]any{"actor": claimActorBody("tester", "tester")}))
}

func apiContendedClaimRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	key := ""
	for _, contention := range []struct {
		version, method string
		changes         []string
	}{
		{"v1", http.MethodPost, []string{"session-two", "session-three"}},
		{"v2", http.MethodPut, []string{"session-one", "session-two"}},
	} {
		live := &liveRegistry{}
		live.set("session-one", "session-two", "session-three", "session-nine")
		lookups := make(chan int, 8)
		held := make([]<-chan struct{}, len(contention.changes))
		releases := make([]func(), len(contention.changes))
		for attempt := range contention.changes {
			held[attempt], releases[attempt] = heldUntilReleased(t)
		}
		listener := claimListener(t, live, func(lookup int) {
			lookups <- lookup
			if lookup <= len(held) {
				<-held[lookup-1]
			}
		})
		handler, _, _ := newTestServer(t, testServerOptions{envoyURL: listener.URL, store: database})
		if key == "" {
			key = claimIssueKey(t, handler, "todo")
		}
		claim := func(method, version, id string) *httptest.ResponseRecorder {
			return bearerRequest(t, handler, method, "/api/"+version+"/issues/"+key+"/claim", map[string]any{
				"actor": claimActorBody(id, "worker "+id),
			})
		}
		if contention.version == "v1" {
			requireRefusalSetup(t, claim(http.MethodPost, "v1", "session-one"), http.StatusOK)
		}
		contested := make(chan *httptest.ResponseRecorder, 1)
		go func() { contested <- claim(contention.method, contention.version, "session-nine") }()
		for attempt, next := range contention.changes {
			awaitLookup(t, lookups, attempt+1)
			requireRefusalSetup(t, dispatchRequest(t, handler, http.MethodDelete, "/api/v1/issues/"+key+"/claim", nil, "alice"), http.StatusOK)
			requireRefusalSetup(t, claim(http.MethodPost, "v1", next), http.StatusOK)
			seedExec(t, database, "the new holder's claim at a fixed time", `update issues set claimed_at = $1 where key = $2`, refusalFixtureTime, key)
			releases[attempt]()
		}
		rows.record(t, contention.version+"/claim-contended", "CLAIM_CONTENDED", http.StatusConflict,
			testwait.Receive(t, "the contested claim's answer once every attempt's lookup was let go", contested))
	}
}

func apiIssueMapRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	tree := newIssueMapFixtureWithOptions(t, testServerOptions{issuesTestOptions: issuesTestOptions{issueMapWalkLimit: 1}, store: database})
	root := tree.create(t, "Root", "", "")
	tree.create(t, "First child", "Root", "")
	tree.create(t, "Second child", "Root", "")
	for _, version := range []string{"v1", "v2"} {
		rows.record(t, version+"/map-too-large", "MAP_TOO_LARGE", http.StatusUnprocessableEntity,
			dispatchRequest(t, tree.handler, http.MethodGet, "/api/"+version+"/issues/"+root+"/map", nil, "alice"))
	}
}

func apiUploadPreconditionRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	handler, _, _ := newTestServer(t, testServerOptions{settle: time.Hour, store: database})
	issue := createArtifactIssue(t, handler)
	artifactID := seedUploadedDocument(t, handler, issue.Key, "notes.md", "# Notes\n\nbefore\n")
	stale := uploadBase(t, handler, artifactID)
	requireRefusalSetup(t, postUpload(t, handler, issue.Key, map[string]any{
		"name": "notes.md", "content": "# Notes\n\nfirst\n", "precondition": stale,
	}), http.StatusCreated)
	for _, version := range []string{"v1", "v2"} {
		rows.record(t, version+"/upload-precondition", "PRECONDITION_FAILED", http.StatusConflict,
			dispatchRequest(t, handler, http.MethodPost, "/api/"+version+"/issues/"+issue.Key+"/artifacts", map[string]any{
				"name": "notes.md", "content": "# Notes\n\nsecond\n", "precondition": stale,
			}, "alice"))
	}

	requireRefusalSetup(t, multipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{"name": "diagram.png"},
		"diagram.png", "image/png", []byte("\x89PNG\r\n\x1a\nfirst"), "alice"), http.StatusCreated)
	for _, version := range []string{"v1", "v2"} {
		rows.record(t, version+"/file-upload-precondition", "PRECONDITION_FAILED", http.StatusConflict,
			multipartRequest(t, handler, "/api/"+version+"/issues/"+issue.Key+"/artifacts",
				map[string]string{"name": "diagram.png", "precondition": `{"document":"sha256:` + strings.Repeat("0", 64) + `"}`},
				"diagram.png", "image/png", []byte("\x89PNG\r\n\x1a\nsecond"), "alice"))
	}

	closeArtifactIssue(t, handler, issue.Key)
	for _, version := range []string{"v1", "v2"} {
		rows.record(t, version+"/upload-issue-closed", "ISSUE_CLOSED", http.StatusConflict,
			dispatchRequest(t, handler, http.MethodPost, "/api/"+version+"/issues/"+issue.Key+"/artifacts",
				map[string]any{"name": "late.md", "content": "# Late\n"}, "alice"))
	}
}

func apiOutsideSchemaRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	handler, _, _ := newTestServer(t, testServerOptions{testHooks: true, store: database})
	issue := createInteractionIssue(t, handler, "SCHM", "A document outside the schema", "Spec.\n")
	document := createIssueDocument(t, handler, issue.Key, "notes.md", "Notes.\n")
	seeded := readPageWriteState(t, database, document.ID)
	requireRefusalSetup(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/_test/outside-schema", nil, "alice"),
		http.StatusNoContent)
	pollUntil(t, 20*time.Second, "the write that put the document outside the schema stored", func() bool {
		return readPageWriteState(t, database, document.ID).updates > seeded.updates
	})
	rows.record(t, "v1/doc-schema", "DOC_SCHEMA", http.StatusConflict,
		withLinkID(dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document.ID+"/text", nil, "alice"), document.ID))
}

func apiAgentStopRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	handler, _, _ := newTestServer(t, testServerOptions{agentsTestOptions: agentsTestOptions{agentStream: agentstream.NewMemory()}, store: database})
	for _, version := range []string{"v1", "v2"} {
		rows.record(t, version+"/agent-no-answer", "AGENT_NO_ANSWER", http.StatusConflict,
			dispatchRequest(t, handler, http.MethodPost, "/api/"+version+interruptTestPath, agentInterruptInput{TurnID: "absent"}, "alice"))
	}
}

func apiKeptRoleReplyRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	var keptRoleUnread atomic.Bool
	var roleReads atomic.Int32
	stopped := newStoppedAgentListener(t)
	served := stopped.Config.Handler
	stopped.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if keptRoleUnread.Load() && r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/") && roleReads.Add(1) > 1 {
			refusalListenerOutage(w)
			return
		}
		served.ServeHTTP(w, r)
	})
	mentions, mentionsDatabase, _ := newTestServer(t, testServerOptions{envoyURL: stopped.URL, relay: true, store: database})
	mentioned := createInteractionIssue(t, mentions, "TEST", "A kept mention's reply", "before")
	target := "role:" + unstartedRole
	comment := decodeMentionedComment(t, postMentionedComment(t, mentions, mentioned.Key, map[string]any{
		"body": "Can the reviewer explain this?", "delivery": "btw", "mentions": []map[string]any{{"target": target}},
	}))
	if settled := settledCommentDeliveries(t, mentionsDatabase, comment.ID); len(settled) != 1 ||
		settled[0].State != model.DeliveryStateQueued || settled[0].SessionID != nil {
		t.Fatalf("the role mention's attempts = %#v, want one kept for the role", settled)
	}
	keptRoleUnread.Store(true)
	rows.record(t, "v1/kept-role-reply-envoy-unavailable", "ENVOY_UNAVAILABLE", http.StatusServiceUnavailable,
		withLinkID(bearerRequest(t, mentions, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reply", map[string]any{
			"actor": map[string]any{"kind": "session", "id": "first-reviewer"}, "attempt": 1, "target": target, "body": "Answered.",
		}), comment.ID))
}

func apiMessageReplyRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	const role, previous, replier = "golden-reviewer", "ses_previous", "ses_replier"
	routes := &roleRouteListener{holders: map[string]string{}, lapsed: map[string]bool{}}
	routes.claim(role, previous, true)
	var repliesUnread atomic.Bool
	replyListener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if repliesUnread.Load() && r.Method == http.MethodGet && (r.URL.Path == "/v1/roles/"+role || r.URL.Path == "/v1/sessions/"+previous+"/successors") {
			refusalListenerOutage(w)
			return
		}
		routes.serve(w, r)
	}))
	testcleanup.Add(t, replyListener.Close)
	replies, replyDatabase, _ := newTestServer(t, testServerOptions{envoyURL: replyListener.URL, store: database})
	replied := createInteractionIssue(t, replies, "TEST", "Replies to a role and a session", "before")
	rig := &roleRouteReplies{listener: routes, handler: replies, database: replyDatabase, issue: replied.Key}
	toRole, toSession := rig.message(t, role, previous, "Who reviewed this?"), rig.direct(t, previous, "Did this reach you?")
	repliesUnread.Store(true)
	rows.record(t, "v1/message-reply-role-envoy-unavailable", "ENVOY_UNAVAILABLE", http.StatusServiceUnavailable,
		withLinkID(rig.replyMessage(t, toRole, replier, map[string]any{"body": "A reply"}, false), toRole.ID))
	rows.record(t, "v1/message-reply-successors-envoy-unavailable", "ENVOY_UNAVAILABLE", http.StatusServiceUnavailable,
		withLinkID(rig.replyMessage(t, toSession, replier, map[string]any{"body": "A reply"}, false), toSession.ID))
}

func apiLimitedTokenRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	rig := newApproveOnlyRig(t, testServerOptions{
		deploysTestOptions: deploysTestOptions{deployRecorderRows: mustDeployRecorderRows(t, deploysTokenService+"="+deploysTokenSession+"=acme/widgets=worker")},
		store:              database,
	})
	const results, read, deploys = "refusal-results-token", "refusal-read-token", "refusal-deploys-token"
	rig.broker.Says(results, resultsOnlyToken(rig.caller.jkt, resultsTokenProject))
	rig.broker.Says(read, readOnlyToken(rig.caller.jkt))
	rig.broker.Says(deploys, deploysOnlyToken(rig.caller.jkt))
	rows.record(t, "v1/results-only-token", "RESULTS_ONLY_TOKEN", 403, rig.send(t, results, http.MethodGet, "/api/v1/issues/NOPE-1", nil))
	rows.record(t, "v1/approve-only-token", "APPROVE_ONLY_TOKEN", 403, rig.send(t, rig.approveOnly, http.MethodPost, "/api/v1/issues", map[string]any{}))
	rows.record(t, "v1/read-only-token", "READ_ONLY_TOKEN", 403, rig.send(t, read, http.MethodPost, "/api/v1/issues", map[string]any{}))
	for _, row := range []struct {
		name, method, path string
		body               any
	}{
		{"v1/deploys-only-token", http.MethodGet, "/api/v1/issues/NOPE-1", nil},
		{"v2/deploys-only-token", http.MethodGet, "/api/v2/openapi", nil},
		{"ws/deploys-only-token", http.MethodGet, "/ws/live", nil},
		{"v1/deploys-recorder-ownership", http.MethodPost, "/api/v1/deploys", deployBody("unlisted", afterMergeC1)},
		{"v2/deploys-recorder-ownership", http.MethodPost, "/api/v2/deploys", deployBody("unlisted", afterMergeC1)},
	} {
		rows.record(t, row.name, apicode.DeploysOnlyToken.Name(), http.StatusForbidden, rig.send(t, deploys, row.method, row.path, row.body))
	}
}

func apiINFRA979RefusalRows(t *testing.T, rows apiRefusalRows, handler http.Handler, database *store.Store) {
	t.Helper()
	for _, row := range []struct {
		name, method, path, code string
		status                   int
		body                     any
	}{
		{"legion-board", http.MethodGet, "/projects/GOLD/legion/board", "LEGION_NOT_CONFIGURED", 404, nil},
		{"legion-daemon-get", http.MethodGet, "/projects/NOPE/legion/daemon", "PROJECT_NOT_FOUND", 404, nil},
		{"legion-daemon-put", http.MethodPut, "/projects/GOLD/legion/daemon", "LEGION_SETTING_INPUT", 400, map[string]any{"state_url": "not-a-url"}},
		{"legion-daemon-delete", http.MethodDelete, "/projects/GOLD/legion/daemon", "NOT_FOUND", 404, nil},
		{"delivery-settings-put", http.MethodPut, "/settings/delivery", "DELIVERY_SETTINGS_INPUT", 400, map[string]any{
			"deploy_repo": "example-org/example-repo", "deploy_workflow_path": "deploy.yml", "pr_checks_workflow_path": "checks.yml",
		}},
	} {
		rows.record(t, "v2/infra979/"+row.name, row.code, row.status, dispatchRequest(t, handler, row.method, "/api/v2"+row.path, row.body, "alice"))
	}
	seedExec(t, database, "unreadable delivery settings", `alter table delivery_settings rename to refusal_unreadable_settings`)
	rows.record(t, "v2/infra979/delivery-settings-get", "INTERNAL", 500, dispatchRequest(t, handler, http.MethodGet, "/api/v2/settings/delivery", nil, "alice"))
}

func apiINFRA979LayerRefusalRows(t *testing.T, rows apiRefusalRows, handler http.Handler) {
	t.Helper()
	const settings = "/api/v2/settings/delivery"
	send := func(method, target string, body io.Reader, headers ...string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, target, body)
		request.Header.Set("X-Dispatch-User", "alice")
		request.Header.Set("Content-Type", "application/json")
		for index := 0; index+1 < len(headers); index += 2 {
			request.Header.Set(headers[index], headers[index+1])
		}
		return serveRefusalRequest(handler, request)
	}
	empty := func() io.Reader { return strings.NewReader("{}") }
	rows.record(t, "v2/infra979/no-identity", "NO_IDENTITY", 401, dispatchRequest(t, handler, http.MethodGet, settings, nil, ""))
	rows.record(t, "v2/infra979/token-unknown", "UNAUTHORIZED", 401, tokenRequest(t, handler, http.MethodGet, settings, nil, "no-such-token", ""))
	rows.record(t, "v2/infra979/nul-in-query", "NUL_CHARACTER", 400, send(http.MethodGet, settings+"?search=%00", nil))
	rows.record(t, "v2/infra979/as-of-not-served", "AS_OF_NOT_SERVED", 400, send(http.MethodGet, settings+"?as_of=2026-01-01T00:00:00Z", nil))
	rows.record(t, "v2/infra979/login-changed", "LOGIN_CHANGED", 409, send(http.MethodPut, settings, empty(), contracts.DispatchLoginHeader, "bob"))
	rows.record(t, "v2/infra979/drain-replaces-refusal", "REQUEST_TOO_LARGE", 413,
		send(http.MethodPut, settings, endlessBody(maxJSONRequestBytes+1), contracts.DispatchLoginHeader, "bob"))
	rows.record(t, "v2/infra979/going-run-not-found", "GOING_REQUEST_NOT_FOUND", 404, send(http.MethodPut, settings, empty(), contracts.GoingRunHeader, "no-run"))
	rows.record(t, "v2/infra979/json-content-type", "JSON_CONTENT_TYPE", 415, send(http.MethodPut, settings, empty(), "Content-Type", "text/plain"))
	rows.record(t, "v2/infra979/invalid-json", "INVALID_JSON", 400, send(http.MethodPut, settings, strings.NewReader("{")))
	oversized := `{"deploy_repo":"` + strings.Repeat("a", int(maxJSONRequestBytes)) + `"}`
	rows.record(t, "v2/infra979/request-too-large", "REQUEST_TOO_LARGE", 413, send(http.MethodPut, settings, strings.NewReader(oversized)))
	rows.record(t, "v2/infra979/nul-in-body", "NUL_CHARACTER", 400, send(http.MethodPut, settings, strings.NewReader(`{"deploy_repo":"a\u0000b"}`)))
}

func apiINFRA979TokenRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	const settings = "/api/v2/settings/delivery"
	rig := newApproveOnlyRig(t, testServerOptions{store: database})
	const results, machine = "infra979-results-token", "infra979-machine-token"
	rig.broker.Says(results, resultsOnlyToken(rig.caller.jkt, resultsTokenProject))
	rig.broker.Says(machine, serviceOnlyToken(rig.caller.jkt))
	rows.record(t, "v2/infra979/results-only-token", "RESULTS_ONLY_TOKEN", 403, rig.send(t, results, http.MethodGet, settings, nil))
	rows.record(t, "v2/infra979/settings-scope-required", "OAUTH_SCOPE_REQUIRED", 403, rig.send(t, machine, http.MethodPut, settings, map[string]any{}))
}

type hookRefusalDocs struct{ *docs.Service }

func (hookRefusalDocs) AskBlockAttributes(context.Context, string) (map[string]map[string]any, error) {
	return nil, errors.New("fixed document hook read failure")
}

func apiTestHookRefusalRows(t *testing.T, rows apiRefusalRows, database *store.Store) {
	t.Helper()
	handler, _, deps, served := newRegisteredTestServer(t, testServerOptions{testHooks: true, clock: clocktest.New(refusalFixtureTime), store: database})
	originalDocs := served.deps.Docs
	served.deps.Docs = hookRefusalDocs{deps.Docs.(*docs.Service)}
	hooked := chosenID("f0000100", 2)
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/_test/artifacts/"+hooked+"/ask-attributes", nil, "alice")
	v1Response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+hooked+"/_test/ask-attributes", nil, "alice")
	served.deps.Docs = originalDocs
	rows.record(t, "v2/test-hook-failed", "TEST_HOOK_FAILED", 500, response)
	rows.record(t, "v1/test-hook-failed", "TEST_HOOK_FAILED", 500, v1Response)

	frame := map[string]any{"responding": true}
	v1Stream := "/api/v1/agents/" + plannerSessionID + "/stream/_test/publish?as=responder"
	v2Stream := "/api/v2/_test/agents/" + plannerSessionID + "/stream/publish?as=responder"
	rows.record(t, "v1/test-hook-stream-unavailable", "STREAM_UNAVAILABLE", 503, dispatchRequest(t, handler, http.MethodPost, v1Stream, frame, "alice"))
	rows.record(t, "v2/test-hook-stream-unavailable", "STREAM_UNAVAILABLE", 503, dispatchRequest(t, handler, http.MethodPost, v2Stream, frame, "alice"))

	originalFanout := served.testHooks
	defer func() { served.testHooks = originalFanout }()
	clock := clocktest.New(refusalFixtureTime)
	deps.Clock = clock
	fanoutServer := &server{deps: deps}
	served.testHooks = &testHookFanout{server: fanoutServer, waiting: make(map[string]*testHookWait)}
	const disconnect = "/api/v2/_test/live/disconnect"
	request := newDispatchRequest(t, http.MethodPost, disconnect, nil, "alice").WithContext(t.Context())
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- serveRefusalRequest(handler, request) }()
	end := refusalFixtureTime.Add(testHookTimeout)
	clock.AwaitArmedAt(t, "the fan-out timeout", end)
	clock.Set(end)
	rows.record(t, "v2/test-hook-timeout", "TEST_HOOK_TIMEOUT", 504, awaitResponse(t, answered))

	closed := storetest.SecondProcess(t, database)
	closed.Pool.Close()
	fanoutServer.deps.Store = closed
	rows.record(t, "v2/test-hook-unavailable", "TEST_HOOK_UNAVAILABLE", 503, dispatchRequest(t, handler, http.MethodPost, disconnect, nil, "alice"))
}
