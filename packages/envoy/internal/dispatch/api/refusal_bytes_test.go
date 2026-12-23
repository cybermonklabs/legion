package api

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

var updateRefusalGoldens = flag.Bool("updateRefusalGoldens", false, "rewrite testdata/refusal-bytes.json and the files of testdata/code-renderings/")

var refusalFixtureTime = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

type apiRefusalBytes struct {
	Status        int           `json:"status"`
	ContentType   string        `json:"content_type"`
	Headers       http.Header   `json:"headers"`
	Body          string        `json:"body"`
	MessageChange messageChange `json:"message_change,omitzero"`
}

// messageChange is the change that made a refusal, which keeps its code and status, answer
// another message than it did before: the kind of change, and the pull request that made it.
type messageChange struct {
	Kind        string `json:"kind"`
	PullRequest int    `json:"pull_request"`
}

// The changes a refusal that otherwise keeps its bytes may make to its message.
var (
	// upstreamTextReplaced is a fixed message for the code in place of the text of an upstream
	// error, which can carry a credential.
	upstreamTextReplaced = messageChange{Kind: "fixed message in place of upstream error text", PullRequest: 11667}
	// limitedTokenRoutesNamed is a limited token's refusal naming the caller-introspection routes
	// among the routes the token may call.
	limitedTokenRoutesNamed = messageChange{Kind: "limited-token message", PullRequest: 6997}
	// parentStatusRuleRestated is the parent-status rule's refusal stating the rule as it reads in
	// the projects it holds in: a closed issue has no open issue below it.
	parentStatusRuleRestated = messageChange{Kind: "parent-status rule's message", PullRequest: 9762}
)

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

func (rows apiRefusalRows) record(t *testing.T, name, code string, status int, response *httptest.ResponseRecorder, change *messageChange) {
	t.Helper()
	if _, exists := rows[name]; exists {
		t.Fatalf("duplicate refusal row %q", name)
	}
	var body errorBody
	if code != "" {
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Errorf("%s: decode refusal %q: %v", name, response.Body.String(), err)
			return
		}
	}
	if response.Code != status || body.Code != code {
		t.Errorf("%s: got %d %s, want %d %s", name, response.Code, response.Body.String(), status, code)
	}
	row := captureAPIRefusal(response)
	if change != nil {
		row.MessageChange = *change
	}
	rows[name] = row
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

func TestEachAPIRefusalKeepsItsBytes(t *testing.T) {
	t.Parallel()
	rows := make(apiRefusalRows)
	options := nearCopyVerdictOptions(t)
	options.parentStatusRuleProjects = []string{ruleProject}
	options.clock = clocktest.New(refusalFixtureTime)
	handler, database, _, served := newRegisteredTestServer(t, options)
	apiBasicRefusalRows(t, rows, handler)
	apiKeyReplayRefusalRows(t, rows, handler, database)
	apiIssueRefusalRows(t, rows, handler, database)
	apiDocumentRefusalRows(t, rows, handler, served)
	apiBrokerRefusalRows(t, rows)
	apiBoxSignInRefusalRows(t, rows)
	apiGitHubRefusalRows(t, rows)
	apiListenerRefusalRows(t, rows)
	apiLimitedTokenRefusalRows(t, rows)
	apiINFRA979LayerRefusalRows(t, rows, handler)
	apiINFRA979RefusalRows(t, rows, handler, database)
	apiTestHookRefusalRows(t, rows)
	apiV2ProblemRefusalRows(t, rows, handler, database, served)
	requireV2Rows(t, rows, served)

	const path = "testdata/refusal-bytes.json"
	if *updateRefusalGoldens {
		if t.Failed() {
			return
		}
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

// codeRenderingsFile is the file of testdata/code-renderings/ that holds code's rows: its String,
// with ", " written "." and each other space "-", and a status the call names written "call"
// (v2-NO_ROUTE-404.v1-none.txt), so the name holds no space and no `*`, which a shell splits or
// expands.
func codeRenderingsFile(code apicode.Code) string {
	return strings.NewReplacer(", ", ".", " ", "-", "*", "call").Replace(code.String()) + ".txt"
}

// codeRenderingsBytes is a file of testdata/code-renderings/: rows, each by its name, one a line
// in the order of their names.
func codeRenderingsBytes(rows map[string]string) []byte {
	var data strings.Builder
	for _, name := range slices.Sorted(maps.Keys(rows)) {
		fmt.Fprintf(&data, "%s\t%s", name, rows[name])
	}
	return []byte(data.String())
}

// writeCodeRenderings writes rendered, each file's rows by name, into dir, and removes each file
// of dir that rendered does not hold.
func writeCodeRenderings(t *testing.T, dir string, rendered map[string]map[string]string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if _, kept := rendered[entry.Name()]; !kept {
			if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil {
				t.Fatal(err)
			}
		}
	}
	for file, rows := range rendered {
		if err := os.WriteFile(filepath.Join(dir, file), codeRenderingsBytes(rows), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// codeRenderingMismatches names each file rendered holds that dir lacks, each file of dir that
// rendered does not hold, and each row of a file that dir holds otherwise than rendered: a row
// missing, an extra row, or a row whose bytes changed. A dir that does not exist holds no file.
func codeRenderingMismatches(t *testing.T, dir string, rendered map[string]map[string]string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	var mismatches []string
	held := make(map[string]bool, len(entries))
	for _, entry := range entries {
		held[entry.Name()] = true
		if _, ok := rendered[entry.Name()]; !ok {
			mismatches = append(mismatches, fmt.Sprintf("extra code-renderings file %s, which no code renders", entry.Name()))
		}
	}
	for _, file := range slices.Sorted(maps.Keys(rendered)) {
		rows := rendered[file]
		if !held[file] {
			mismatches = append(mismatches, fmt.Sprintf("missing code-renderings file %s, which holds %q", file, slices.Sorted(maps.Keys(rows))))
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			t.Fatal(err)
		}
		want := make(map[string]string)
		for line := range strings.SplitAfterSeq(string(data), "\n") {
			if line == "" {
				continue
			}
			name, row, ok := strings.Cut(line, "\t")
			if _, exists := want[name]; !ok || exists {
				mismatches = append(mismatches, fmt.Sprintf("%s: row %q is no row, or a second row of its name", file, line))
				continue
			}
			want[name] = row
		}
		for _, name := range slices.Sorted(maps.Keys(want)) {
			if _, ok := rows[name]; !ok {
				mismatches = append(mismatches, fmt.Sprintf("%s: extra row %q", file, name))
			}
		}
		for _, name := range slices.Sorted(maps.Keys(rows)) {
			switch row, ok := want[name]; {
			case !ok:
				mismatches = append(mismatches, fmt.Sprintf("%s: missing row %q", file, name))
			case row != rows[name]:
				mismatches = append(mismatches, fmt.Sprintf("%s: row %q changed:\n got %q\nwant %q", file, name, rows[name], row))
			}
		}
	}
	return mismatches
}

func TestEachCodeKeepsItsRenderedBytes(t *testing.T) {
	t.Parallel()
	rendered := make(map[string]map[string]string)
	for _, code := range apicode.All() {
		for _, version := range []apiVersion{apiV1, apiV2} {
			if version == apiV1 && !code.InV1() || version == apiV2 && !code.InV2() {
				continue
			}
			name := fmt.Sprintf("v%d %s", version, code)
			file := codeRenderingsFile(code)
			if _, exists := rendered[file][name]; exists {
				t.Fatalf("duplicate code-rendering row %q", name)
			}
			handler := withAPIVersion(version, func(w http.ResponseWriter, r *http.Request) {
				if code == apicode.AnswerNotKept {
					writeErrorAt(w, r, code, http.StatusOK, "m")
				} else {
					writeError(w, r, code, "m")
				}
			})
			row := captureAPIRefusal(serveRefusalRequest(handler, httptest.NewRequest(http.MethodGet, "/api/scratch", nil)))
			headers, err := json.Marshal(row.Headers)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasSuffix(row.Body, "\n") || strings.Count(row.Body, "\n") != 1 {
				t.Fatalf("%s: expected one line of JSON with its newline, got %q", name, row.Body)
			}
			if rendered[file] == nil {
				rendered[file] = make(map[string]string)
			}
			rendered[file][name] = fmt.Sprintf("%d\t%s\t%s\t%s", row.Status, row.ContentType, headers, row.Body)
		}
	}

	const dir = "testdata/code-renderings"
	if *updateRefusalGoldens {
		writeCodeRenderings(t, dir, rendered)
		return
	}
	for _, mismatch := range codeRenderingMismatches(t, dir, rendered) {
		t.Error(mismatch)
	}

	t.Run("a missing file, an extra file and a changed row fail it", func(t *testing.T) {
		scratch := t.TempDir()
		writeCodeRenderings(t, scratch, rendered)
		files := slices.Sorted(maps.Keys(rendered))
		missing, changed := files[0], files[1]
		if err := os.Remove(filepath.Join(scratch, missing)); err != nil {
			t.Fatal(err)
		}
		const extra = "v2-NOT_A_CODE-499.v1-none.txt"
		if err := os.WriteFile(filepath.Join(scratch, extra), []byte("v2 v2 NOT_A_CODE 499, v1 none\t499\tapplication/json\t{}\t{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		changedRow := slices.Sorted(maps.Keys(rendered[changed]))[0]
		edited := maps.Clone(rendered[changed])
		edited[changedRow] = "x" + edited[changedRow]
		if err := os.WriteFile(filepath.Join(scratch, changed), codeRenderingsBytes(edited), 0o644); err != nil {
			t.Fatal(err)
		}
		mismatches := codeRenderingMismatches(t, scratch, rendered)
		for _, want := range []string{"extra code-renderings file " + extra, "missing code-renderings file " + missing, fmt.Sprintf("%s: row %q changed", changed, changedRow)} {
			if !slices.ContainsFunc(mismatches, func(m string) bool { return strings.HasPrefix(m, want) }) {
				t.Errorf("mismatches %q name no %q", mismatches, want)
			}
		}
		if len(mismatches) != 3 {
			t.Errorf("mismatches %q, want the three", mismatches)
		}
	})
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
	rows.record(t, "v1/plain", "NOT_FOUND", 404, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/NOPE-1", nil, "alice"), nil)
	rows.record(t, "v1/authentication", "NO_IDENTITY", 401, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/NOPE-1", nil, ""), nil)
	rows.record(t, "v2/plain", "ISSUE_NOT_FOUND", 404, dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/NOPE-1", nil, "alice"), nil)
	rows.record(t, "v2/query-key-unknown", "QUERY_KEY_UNKNOWN", 400, dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/NOPE-1?unknown=1", nil, "alice"), nil)
	decoded := httptest.NewRequest(http.MethodPost, "/api/v2/issues", strings.NewReader("{"))
	decoded.Header.Set("X-Dispatch-User", "alice")
	decoded.Header.Set("Content-Type", "application/json")
	rows.record(t, "v2/decode", "INVALID_JSON", 400, serveRefusalRequest(handler, decoded), nil)

	// A mismatched login answers before the handler reads the request body. The drain
	// keeps the inner 409 for a small body but replaces it for an over-limit body.
	drain := func(size int64) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/NOPE-1/messages", endlessBody(size))
		request.Header.Set("X-Dispatch-User", "alice")
		request.Header.Set(contracts.DispatchLoginHeader, "bob")
		request.Header.Set("Content-Type", "application/json")
		return serveRefusalRequest(handler, request)
	}
	requireRefusalSetup(t, drain(512), http.StatusConflict)
	rows.record(t, "v1/drain-replaces-refusal", "REQUEST_TOO_LARGE", 413, drain(maxJSONRequestBytes+1), nil)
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
	rows.record(t, "v1/answer-not-kept-2xx", "ANSWER_NOT_KEPT", 201, again, nil)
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
	rows.record(t, "v1/kept-refusal-replayed", "INVALID_ISSUE", 400, again, nil)

	// Seed a status-only refusal after a step committed. A stored 2xx with
	// recovery would replay as a successful status change instead.
	const statusPattern = "/api/v1/issues/{key}/status-change"
	const target = "/api/v1/issues/GOLD-1/status-change"
	const key = "fixed-status-only"
	body := map[string]any{"status": "in_progress"}
	point := statusChangeRecovery{Changed: []statusChangeEntry{{Key: "GOLD-1", Status: "in_progress", PreviousLastSeq: 7}}}
	holdRequestKey(t, database, heldKey{
		login: "alice", key: key, status: new(http.StatusConflict), recovery: point, pattern: statusPattern,
		request: jsonRequest(t, http.MethodPost, target, body, map[string]string{"key": "GOLD-1"}),
	})
	// holdRequestKey distinguishes a kept empty body from an answer not kept.
	seedExec(t, database, "a status-change answer whose body was not kept",
		`update request_keys set response = null, committed_at = $1 where login = 'alice' and idempotency_key = $2`,
		refusalFixtureTime, key)
	response := keyedRequest(t, handler, http.MethodPost, target, body, "alice", key)
	rows.record(t, "v1/status-change-answer-not-kept", "ANSWER_NOT_KEPT", 409, response, nil)
	if refused := decodeBody[statusChangeRefusal](t, response); !replayed(response) || !reflect.DeepEqual(refused.Changed, point.Changed) {
		t.Fatalf("status-only keyed answer omitted its recovery entry: %s", response.Body.String())
	}

	// A kept refusal whose message an earlier build wrote from another system's words is answered
	// again with its code's fixed message, and on a route that relays the secrets broker under the
	// broker's rule, each member it keeps where the broker wrote it. One in words that build wrote
	// itself is answered as it was kept.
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
	rows.record(t, "v1/kept-upstream-refusal-replayed", "GITHUB_UNREADABLE", http.StatusBadGateway, keptRefusal(
		"/api/v1/issues/{key}/results", "/api/v1/issues/GOLD-1/results", map[string]string{"key": "GOLD-1"},
		"fixed-kept-github-refusal", http.StatusBadGateway, `{"code":"GITHUB_UNREADABLE","error":"GitHub could not be read for whether acme/tools, `+
			`a repository the issue links a pull request in, holds commit 9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f: `+
			`GET https://api.github.com/repos/acme/tools/pulls/7: 500 Internal Server Error: Server Error. Nothing was recorded: record the result again"}`+"\n"),
		&upstreamTextReplaced)
	rows.record(t, "v1/kept-broker-refusal-replayed", "DECIDE_ON_BROKER_PAGE", http.StatusForbidden, keptRefusal(
		"/api/v1/credential-requests/{id}/approve", "/api/v1/credential-requests/rec1/approve", map[string]string{"id": "rec1"},
		"fixed-kept-broker-refusal", http.StatusForbidden, refusalBrokerDeclared), &upstreamTextReplaced)
	rows.record(t, "v1/kept-own-broker-route-refusal-replayed", "INVALID_DECISION", http.StatusBadRequest, keptRefusal(
		"/api/v1/credential-requests/{id}/approve", "/api/v1/credential-requests/rec1/approve", map[string]string{"id": "rec1"},
		"fixed-kept-own-refusal", http.StatusBadRequest, `{"code":"INVALID_DECISION","error":"request body must be a JSON object"}`+"\n"), nil)
}

func apiIssueRefusalRows(t *testing.T, rows apiRefusalRows, handler http.Handler, database *store.Store) {
	t.Helper()
	createTestProject(t, handler, ruleProject)
	rule := ruleRig{handler: handler, database: database}
	parent := rule.file(t, "Refusal parent", "in_progress", "")
	_ = rule.file(t, "Open child in the same project", "in_progress", parent)
	rows.record(t, "v1/parent-status-conflict", "PARENT_STATUS_CONFLICT", 409, rule.send(t, patchOf(parent, map[string]any{"status": "done"})), &parentStatusRuleRestated)
	statusPath := "/api/v1/issues/" + parent + "/status-change"
	rows.record(t, "v1/status-change-conflict", "PARENT_STATUS_CONFLICT", 409, rule.send(t, statusChangeOf(parent, map[string]any{"status": "done"})), &parentStatusRuleRestated)
	rows.record(t, "v1/status-change-refusal", "STATUS_CHANGE_INPUT", 400, rule.send(t, statusChangeOf(parent, map[string]any{})), nil)
	rows.record(t, "v1/status-change-layer-refusal", "NO_IDENTITY", 401, dispatchRequest(t, handler, http.MethodPost, statusPath, map[string]any{"status": "done"}, ""), nil)

	foreignParent := rule.file(t, "Parent of a foreign child", "in_progress", "")
	createTestProject(t, handler, "SIDE")
	foreignChild := requireCreatedIssue(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "SIDE", "title": "Open child in another project"}, "alice")).Key
	seedExec(t, database, "a foreign child", `update issues set parent_key = $1 where key = $2`, foreignParent, foreignChild)
	rows.record(t, "v1/foreign-child-open", "FOREIGN_CHILD_OPEN", 409, rule.send(t, patchOf(foreignParent, map[string]any{"status": "retro", "refuse_open_foreign_children": true})), nil)

	for i := 1; i <= 2; i++ {
		seedAsk(t, database, parent, chosenID("a0000002", i), fmt.Sprintf("Which path %d?", i))
	}
	rows.record(t, "v1/id-prefix-candidates", contracts.IDAmbiguous, 409, dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/a0000002", nil, "alice"), nil)

	duplicate := map[string]any{"project": "GOLD", "title": "Astrolabe calibration drifts after a reseat", "spec": duplicateSpecAstrolabe}
	requireRefusalSetup(t, createIssueRequest(t, handler, duplicate), http.StatusCreated)
	rows.record(t, "v1/issue-duplicate", "POSSIBLE_DUPLICATE", 409, createIssueRequest(t, handler, duplicate), nil)

	statePath := "/api/v1/me/issues/" + parent + "/state"
	requireRefusalSetup(t, dispatchRequest(t, handler, http.MethodPut, statePath, map[string]any{"seq": 1, "dismissed": []string{"kept"}}, "alice"), http.StatusOK)
	rows.record(t, "v1/user-state-stale", "STATE_STALE", 409, dispatchRequest(t, handler, http.MethodPut, statePath, map[string]any{"seq": 1, "dismissed": []string{"stale"}}, "alice"), nil)
	markPath := "/api/v2/me/marks/issue/" + parent
	requireRefusalSetup(t, dispatchRequest(t, handler, http.MethodPatch, markPath, map[string]any{"seq": 5, "pinned": true}, "alice"), http.StatusOK)
	rows.record(t, "v2/mark-stale", "STATE_STALE", 409, dispatchRequest(t, handler, http.MethodPatch, markPath, map[string]any{"seq": 5, "pinned": false}, "alice"), nil)

	live := &liveRegistry{}
	live.set("session-one", "session-two")
	claimHandler, claimDB, _ := claimHandlerOn(t, live, testServerOptions{store: database, claimWalkBound: pastTheRun})
	seedExec(t, claimDB, "an existing claim at a fixed time", `update issues set claimed_by = '{"kind":"session","id":"session-one"}', claimed_at = $1 where key = $2`, refusalFixtureTime, parent)
	rows.record(t, "v1/issue-claimed", "ISSUE_CLAIMED", 409, bearerRequest(t, claimHandler, http.MethodPost, "/api/v1/issues/"+parent+"/claim", map[string]any{
		"actor": claimActorBody("session-two", "Second agent"),
	}), nil)
}

// lostRefusalEdit supplies the result of a concurrent edit at the document-service
// boundary. The mounted HTTP edit route still authenticates, loads the document,
// runs its write transaction and calls the response writer itself.
type lostRefusalEdit struct{ docs.API }

func (lostRefusalEdit) ApplyOps(_ context.Context, _ string, _ []model.EditOp, _ model.Actor, _ *model.EditPrecondition) (docs.EditOutcome, error) {
	return docs.EditOutcome{}, &docs.ErrEditLost{Ops: []int{0}, Participants: []model.Actor{{Kind: "user", ID: "bob"}}}
}

func apiDocumentRefusalRows(t *testing.T, rows apiRefusalRows, handler http.Handler, served *server) {
	t.Helper()
	issue := createInteractionIssue(t, handler, "DOCS", "Refusals on document edits", "Body.\n\nShared line.\n\nShared line.\n")
	// Edits advertise their successor with the document ID in Link. Copy the
	// seeded text to a document whose ID is chosen by the test.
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
	rows.record(t, "v1/edit-precondition", "PRECONDITION_FAILED", 409, sessionRequest(t, handler, http.MethodPost, path, stale), nil)
	ambiguous := maps.Clone(body)
	ambiguous["ops"] = []map[string]any{{"op": "replace", "find": "Shared line.", "with": "Changed."}}
	rows.record(t, "v1/ambiguous-target", "TARGET_AMBIGUOUS", 409, sessionRequest(t, handler, http.MethodPost, path, ambiguous), nil)
	original := served.deps.Docs
	served.deps.Docs = lostRefusalEdit{original}
	response := sessionRequest(t, handler, http.MethodPost, path, body)
	served.deps.Docs = original
	rows.record(t, "v1/edit-lost", "EDIT_LOST_TO_CONCURRENT_CHANGE", 409, response, nil)

	form := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1", clock: clocktest.New(refusalFixtureTime)})
	// The refusal exposes the artifact ID. Seed the named version under a fixed
	// UUID instead of recording a UUID chosen by an issue's create route.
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
	rows.record(t, "v1/spec-form", "SPEC_FORM", 409, reviewFormVersion(t, form.handler, id, 1, "approved"), nil)
}

// The secrets broker writes each refusal with json.NewEncoder and appends answer_id after the
// members it wrote (internal/cipher/answer), so each answer the stand-in gives below ends in a
// newline and holds answer_id last, as the broker's captured answer does
// (testdata/broker-refusals/decide-on-broker-page.http).
const (
	refusalBrokerDeclared = `{"code":"DECIDE_ON_BROKER_PAGE","error":"decide on the broker's page",` +
		`"approve_url":"https://secrets.example.test/approve/rec1","answer_id":"answer-fixed-1"}` + "\n"
	refusalBrokerUndeclared = `{"code":"GRANT_SHIFTING","error":"a code a newer broker answers","answer_id":"answer-fixed-2"}` + "\n"
)

func apiBrokerRefusalRows(t *testing.T, rows apiRefusalRows) {
	t.Helper()
	broker := newRefusingBroker(t)
	handler, _, _ := newTestServer(t, testServerOptions{agentSecretsURL: broker.server.URL, clock: clocktest.New(refusalFixtureTime)})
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
		rows.record(t, row.name, row.code, row.result, response, &upstreamTextReplaced)
	}

	// Dispatch's own refusals of a route that relays the broker, each sent twice under one key:
	// the key keeps the first and answers the repeat with its bytes, and a body past the limit is
	// refused before the key is claimed, so its repeat is refused the same again.
	own := func(name, key, code string, status int, body any) {
		t.Helper()
		const approve = "/api/v1/credential-requests/rec1/approve"
		first := keyedRequest(t, handler, http.MethodPost, approve, body, "alice", key)
		again := keyedRequest(t, handler, http.MethodPost, approve, body, "alice", key)
		if again.Body.String() != first.Body.String() {
			t.Errorf("%s: the repeat %q is not the first answer %q", name, again.Body, first.Body)
		}
		rows.record(t, name, code, status, first, nil)
		rows.record(t, name+"-repeat", code, status, again, nil)
	}
	broker.refuse(http.StatusForbidden, refusalBrokerDeclared, "")
	own("v1/broker-route-invalid-decision", "own-invalid-decision", "INVALID_DECISION", http.StatusBadRequest, []any{})
	own("v1/broker-route-too-large", "own-too-large", "REQUEST_TOO_LARGE", http.StatusRequestEntityTooLarge, strings.Repeat("x", int(maxJSONRequestBytes)))
	if calls := broker.calls(); len(calls) != 0 {
		t.Errorf("Dispatch's own refusals called the broker: %v", calls)
	}
}

// apiBoxSignInRefusalRows are the refusal of a confirmed box sign-in's token on a route that relays
// the broker and decides a credential, sent twice under one key: the gate answers it before the
// keyed layer, so the repeat is refused the same again.
func apiBoxSignInRefusalRows(t *testing.T, rows apiRefusalRows) {
	t.Helper()
	_, rig := newCredentialRelayRig(t)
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
	rows.record(t, "v1/broker-route-browser-sign-in", "BROWSER_SIGN_IN_REQUIRED", http.StatusForbidden, first, nil)
	rows.record(t, "v1/broker-route-browser-sign-in-repeat", "BROWSER_SIGN_IN_REQUIRED", http.StatusForbidden, again, nil)
}

// apiGitHubRefusalRows are the /api/v1 refusals of a read of GitHub that failed, each under the
// fixed message that stands in place of the GitHub client's error text: the App's installation, a
// linked repository's read for a recorded result, an architecture source's save and its sync, the
// delivery settings' deploy repository, and a results token's check run that GitHub refuses and
// that GitHub does not answer.
func apiGitHubRefusalRows(t *testing.T, rows apiRefusalRows) {
	t.Helper()
	installation := appInstallationServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"message":"Bad credentials","documentation_url":"https://docs.github.com/rest","status":"401"}`)
	})
	rows.record(t, "v1/github-app-installation-unreadable", "GITHUB_UNREADABLE", http.StatusBadGateway,
		dispatchRequest(t, installation, http.MethodGet, "/api/v1/github/app-installation/acme/widgets", nil, "alice"), &upstreamTextReplaced)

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
		app:           &auth.AppConfig{ClientID: "Iv1.test", PEM: fixtureAppPEM(t)},
		githubAPIBase: githubtest.Server(t, githubtest.Spec{Handle: github.ServeHTTP}),
	})
	issue := issueInRepository(t, linked, "RELL", "acme/widgets", "A linked read that did not answer").Key
	uploadDocument(t, linked, "/api/v1/issues/"+issue, "verification.md", twoChecks)
	linkPullRequests(t, linked, issue, "https://github.com/acme/tools/pull/7")
	rows.record(t, "v1/result-linked-read-unreadable", "GITHUB_UNREADABLE", http.StatusBadGateway,
		recordResult(t, linked, issue, resultBody("k1", "pass", commit, nil)), &upstreamTextReplaced)

	sources := twoSourceFake()
	architecture, _ := newArchitectureSourceServer(t, sources)
	createTestProject(t, architecture, "CORE")
	rows.record(t, "v1/architecture-source-access", "SOURCE_ACCESS", http.StatusConflict,
		dispatchRequest(t, architecture, http.MethodPut, sourcePath("CORE", "legion/missing"), map[string]string{"branch": "main"}, "alice"), &upstreamTextReplaced)
	putSource(t, architecture, "CORE", "legion/arch", "main")
	sources.repos["legion/arch"].branchMissing = true
	rows.record(t, "v1/architecture-source-sync-access", "SOURCE_ACCESS", http.StatusConflict,
		dispatchRequest(t, architecture, http.MethodPost, sourcePath("CORE", "legion/arch")+"/sync", nil, "alice"), &upstreamTextReplaced)
	// The same sync under a key: the key keeps this build's refusal in its own words, and its
	// repeat is answered with the bytes it was kept with.
	syncKept := func() *httptest.ResponseRecorder {
		return keyedRequest(t, architecture, http.MethodPost, sourcePath("CORE", "legion/arch")+"/sync", nil, "alice", "fixed-kept-source-sync")
	}
	first, again := syncKept(), syncKept()
	if !replayed(again) || again.Body.String() != first.Body.String() {
		t.Errorf("the kept SOURCE_ACCESS was answered %q, then %q", first.Body, again.Body)
	}
	rows.record(t, "v1/kept-source-sync-access-replayed", "SOURCE_ACCESS", http.StatusConflict, again, &upstreamTextReplaced)
	rows.record(t, "v1/delivery-settings-access", "DELIVERY_SETTINGS_ACCESS", http.StatusConflict,
		dispatchRequest(t, architecture, http.MethodPut, "/api/v1/settings/delivery", map[string]any{
			"deploy_repo": "acme/widgets", "deploy_workflow_path": ".github/workflows/deploy.yml",
			"production_job_names":    []string{"widgets-release / widgets-release"},
			"pr_checks_workflow_path": ".github/workflows/pr-checks.yml", "population_authors": []string{"octocat"},
		}, "alice"), &upstreamTextReplaced)

	for _, row := range []struct {
		name, code       string
		upstream, status int
	}{
		{"v1/result-check-run-not-shown", "CHECK_RUN_NOT_SHOWN", http.StatusNotFound, http.StatusForbidden},
		{"v1/result-check-run-unreadable", "CHECK_RUN_UNREADABLE", http.StatusBadGateway, http.StatusServiceUnavailable},
	} {
		rig := newSpecResultsRig(t)
		rig.github.checkRunStatus = row.upstream
		rows.record(t, row.name, row.code, row.status, rig.post(t, specResultsProject, rig.token(nil), passOf(buildCheck)), &upstreamTextReplaced)
	}
}

// refusalListenerOutage answers a call of the Envoy listener 503, as a listener that cannot serve
// the call answers it.
func refusalListenerOutage(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = io.WriteString(w, `{"error":"the listener is draining"}`)
}

// withLinkID is response with id, an id the server chose for the request's path, written as {id}
// in its Link header: the row holds every other byte of the answer, the rest of its Link included,
// and an id that differs from run to run does not fail it.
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

// apiListenerRefusalRows are the /api/v1 refusals of a call of the Envoy listener that failed, each
// under the fixed message that stands in place of the listener client's error text: a broadcast's
// recipient lookup, an unsubscribe, the agents list, a claim's read of its holder, and a reply's
// read of who may answer what was kept for a role, of a role's holder and of a session's
// successors.
func apiListenerRefusalRows(t *testing.T, rows apiRefusalRows) {
	t.Helper()
	recipients, _ := newBroadcastListener(t, broadcastSessions, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/registry/tester" {
			return false
		}
		refusalListenerOutage(w)
		return true
	})
	broadcast, _ := newTargetedMessageHandler(t, recipients.URL)
	rows.record(t, "v1/broadcast-envoy-unavailable", "ENVOY_UNAVAILABLE", http.StatusServiceUnavailable, postBroadcast(t, broadcast, map[string]any{
		"body": "Status?", "delivery": "steer", "session_ids": []string{"planner", "tester"},
	}, "alice"), &upstreamTextReplaced)

	var topic atomic.Pointer[string]
	interests := http.NewServeMux()
	interests.HandleFunc("GET /v1/interests/planner", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"session_id":"planner","topics":[%q],"updated_at":1700000000000}`, *topic.Load())
	})
	interests.HandleFunc("POST /v1/interests/unsubscribe", func(w http.ResponseWriter, _ *http.Request) { refusalListenerOutage(w) })
	interests.HandleFunc("GET /v1/sessions", func(w http.ResponseWriter, _ *http.Request) { refusalListenerOutage(w) })
	listener := httptest.NewServer(interests)
	testcleanup.Add(t, listener.Close)
	subscribers, _, _ := newTestServer(t, testServerOptions{envoyURL: listener.URL})
	key := createTestIssue(t, subscribers, "TEST", "Remove a subscription")
	subscription := "notifications.dispatch.issue." + key + ".>"
	topic.Store(&subscription)
	rows.record(t, "v1/unsubscribe-failed", "ENVOY_UNSUBSCRIBE_FAILED", http.StatusBadGateway,
		dispatchRequest(t, subscribers, http.MethodDelete, "/api/v1/issues/"+key+"/subscribers/planner", nil, "alice"), &upstreamTextReplaced)
	rows.record(t, "v1/agents-envoy-unavailable", "ENVOY_UNAVAILABLE", http.StatusServiceUnavailable,
		dispatchRequest(t, agentsHandler(t, listener.URL), http.MethodGet, "/api/v1/agents", nil, "alice"), &upstreamTextReplaced)

	var holderUnread atomic.Bool
	holders, _ := newBroadcastListener(t, broadcastSessions, func(w http.ResponseWriter, r *http.Request) bool {
		if !holderUnread.Load() || r.Method != http.MethodGet || r.URL.Path != "/v1/registry/planner" {
			return false
		}
		refusalListenerOutage(w)
		return true
	})
	claims, _ := newTargetedMessageHandler(t, holders.URL)
	claim := "/api/v1/issues/" + claimIssueKey(t, claims, "todo") + "/claim"
	requireRefusalSetup(t, bearerRequest(t, claims, http.MethodPost, claim, map[string]any{"actor": claimActorBody("planner", "planner")}), http.StatusOK)
	holderUnread.Store(true)
	rows.record(t, "v1/claim-envoy-unavailable", "ENVOY_UNAVAILABLE", http.StatusServiceUnavailable,
		bearerRequest(t, claims, http.MethodPost, claim, map[string]any{"actor": claimActorBody("tester", "tester")}), &upstreamTextReplaced)

	// The reply's first read of the role, the role-holder rule's, names no holder; its second, of
	// who may answer what was kept for the role, is the one that fails.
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
	mentions, mentionsDatabase := newTargetedMessageHandler(t, stopped.URL)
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
		}), comment.ID), &upstreamTextReplaced)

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
	replies, replyDatabase, _ := newTestServer(t, testServerOptions{envoyURL: replyListener.URL})
	replied := createInteractionIssue(t, replies, "TEST", "Replies to a role and a session", "before")
	rig := &roleRouteReplies{listener: routes, handler: replies, database: replyDatabase, issue: replied.Key}
	toRole, toSession := rig.message(t, role, previous, "Who reviewed this?"), rig.direct(t, previous, "Did this reach you?")
	repliesUnread.Store(true)
	rows.record(t, "v1/message-reply-role-envoy-unavailable", "ENVOY_UNAVAILABLE", http.StatusServiceUnavailable,
		withLinkID(rig.replyMessage(t, toRole, replier, map[string]any{"body": "A reply"}, false), toRole.ID), &upstreamTextReplaced)
	rows.record(t, "v1/message-reply-successors-envoy-unavailable", "ENVOY_UNAVAILABLE", http.StatusServiceUnavailable,
		withLinkID(rig.replyMessage(t, toSession, replier, map[string]any{"body": "A reply"}, false), toSession.ID), &upstreamTextReplaced)
}

func apiLimitedTokenRefusalRows(t *testing.T, rows apiRefusalRows) {
	t.Helper()
	rig := newApproveOnlyRig(t, testServerOptions{})
	const results, read = "refusal-results-token", "refusal-read-token"
	rig.broker.Says(results, resultsOnlyToken(rig.caller.jkt, resultsTokenProject))
	rig.broker.Says(read, readOnlyToken(rig.caller.jkt))
	rows.record(t, "v1/results-only-token", "RESULTS_ONLY_TOKEN", 403, rig.send(t, results, http.MethodGet, "/api/v1/issues/NOPE-1", nil), &limitedTokenRoutesNamed)
	rows.record(t, "v1/approve-only-token", "APPROVE_ONLY_TOKEN", 403, rig.send(t, rig.approveOnly, http.MethodPost, "/api/v1/issues", map[string]any{}), &limitedTokenRoutesNamed)
	rows.record(t, "v1/read-only-token", "READ_ONLY_TOKEN", 403, rig.send(t, read, http.MethodPost, "/api/v1/issues", map[string]any{}), nil)
}

func apiINFRA979RefusalRows(t *testing.T, rows apiRefusalRows, handler http.Handler, database *store.Store) {
	t.Helper()
	for _, row := range []struct {
		name, method, path, code string
		status                   int
		body                     any
	}{
		{"delivery-measures", http.MethodGet, "/delivery/measures", "DELIVERY_NOT_CONFIGURED", 404, nil},
		{"delivery-pipeline", http.MethodGet, "/delivery/pipeline", "DELIVERY_NOT_CONFIGURED", 404, nil},
		{"delivery-timeline", http.MethodGet, "/delivery/timeline", "DELIVERY_NOT_CONFIGURED", 404, nil},
		{"legion-board", http.MethodGet, "/projects/GOLD/legion/board", "LEGION_NOT_CONFIGURED", 404, nil},
		{"legion-daemon-get", http.MethodGet, "/projects/NOPE/legion/daemon", "PROJECT_NOT_FOUND", 404, nil},
		{"legion-daemon-put", http.MethodPut, "/projects/GOLD/legion/daemon", "LEGION_SETTING_INPUT", 400, map[string]any{"state_url": "not-a-url"}},
		{"legion-daemon-delete", http.MethodDelete, "/projects/GOLD/legion/daemon", "NOT_FOUND", 404, nil},
		{"delivery-settings-put", http.MethodPut, "/settings/delivery", "DELIVERY_SETTINGS_INPUT", 400, map[string]any{
			"deploy_repo": "example-org/example-repo", "deploy_workflow_path": "deploy.yml", "pr_checks_workflow_path": "checks.yml",
		}},
	} {
		rows.record(t, "v2/infra979/"+row.name, row.code, row.status, dispatchRequest(t, handler, row.method, "/api/v2"+row.path, row.body, "alice"), nil)
	}
	// A missing setting is a successful null on this route. Its own refusal is
	// the read error, so leave the table unreadable in this test's database only.
	seedExec(t, database, "unreadable delivery settings", `alter table delivery_settings rename to refusal_unreadable_settings`)
	rows.record(t, "v2/infra979/delivery-settings-get", "INTERNAL", 500, dispatchRequest(t, handler, http.MethodGet, "/api/v2/settings/delivery", nil, "alice"), nil)
}

// apiINFRA979LayerRefusalRows are the refusals the layers of the /api/v2 rows OfINFRA979 marks
// answer before a row's handler decides anything, each layer's once, on a row it runs in front of:
// the caller's resolution, the parameter check, the as_of gate, the limited-token gate, the
// checks of a write and the drain, and the JSON body's decode, which each row's handler runs first.
func apiINFRA979LayerRefusalRows(t *testing.T, rows apiRefusalRows, handler http.Handler) {
	t.Helper()
	const measures, settings = "/api/v2/delivery/measures", "/api/v2/settings/delivery"
	// send serves method on target from alice with body under application/json, and then each
	// header of headers, a name followed by its value.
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
	rows.record(t, "v2/infra979/no-identity", "NO_IDENTITY", 401, dispatchRequest(t, handler, http.MethodGet, measures, nil, ""), nil)
	rows.record(t, "v2/infra979/token-unknown", "UNAUTHORIZED", 401, tokenRequest(t, handler, http.MethodGet, measures, nil, "no-such-token", ""), nil)
	rows.record(t, "v2/infra979/nul-in-query", "NUL_CHARACTER", 400, send(http.MethodGet, measures+"?search=%00", nil), nil)
	rows.record(t, "v2/infra979/as-of-not-served", "AS_OF_NOT_SERVED", 400, send(http.MethodGet, measures+"?as_of=2026-01-01T00:00:00Z", nil), nil)
	rows.record(t, "v2/infra979/login-changed", "LOGIN_CHANGED", 409, send(http.MethodPut, settings, empty(), contracts.DispatchLoginHeader, "bob"), nil)
	rows.record(t, "v2/infra979/drain-replaces-refusal", "REQUEST_TOO_LARGE", 413,
		send(http.MethodPut, settings, endlessBody(maxJSONRequestBytes+1), contracts.DispatchLoginHeader, "bob"), nil)
	rows.record(t, "v2/infra979/going-run-not-found", "GOING_REQUEST_NOT_FOUND", 404, send(http.MethodPut, settings, empty(), contracts.GoingRunHeader, "no-run"), nil)
	rows.record(t, "v2/infra979/json-content-type", "JSON_CONTENT_TYPE", 415, send(http.MethodPut, settings, empty(), "Content-Type", "text/plain"), nil)
	rows.record(t, "v2/infra979/invalid-json", "INVALID_JSON", 400, send(http.MethodPut, settings, strings.NewReader("{")), nil)
	oversized := `{"deploy_repo":"` + strings.Repeat("a", int(maxJSONRequestBytes)) + `"}`
	rows.record(t, "v2/infra979/request-too-large", "REQUEST_TOO_LARGE", 413, send(http.MethodPut, settings, strings.NewReader(oversized)), nil)
	rows.record(t, "v2/infra979/nul-in-body", "NUL_CHARACTER", 400, send(http.MethodPut, settings, strings.NewReader(`{"deploy_repo":"a\u0000b"}`)), nil)

	rig := newApproveOnlyRig(t, testServerOptions{})
	const results, machine, named = "infra979-results-token", "infra979-machine-token", "infra979-project-token"
	rig.broker.Says(results, resultsOnlyToken(rig.caller.jkt, resultsTokenProject))
	rig.broker.Says(machine, serviceOnlyToken(rig.caller.jkt))
	rig.broker.Says(named, liveNamedToken(rig.caller.jkt))
	seedProject(t, rig.brokerTokenRig, brokerTestProject, "Broker")
	rows.record(t, "v2/infra979/results-only-token", "RESULTS_ONLY_TOKEN", 403, rig.send(t, results, http.MethodGet, measures, nil), &limitedTokenRoutesNamed)
	rows.record(t, "v2/infra979/sign-in-required", "SIGN_IN_REQUIRED", 403, rig.send(t, machine, http.MethodPut, settings, map[string]any{}), nil)
	rows.record(t, "v2/infra979/project-scope-deployment", "PROJECT_SCOPE_DEPLOYMENT", 403, rig.send(t, named, http.MethodPut, settings, map[string]any{}), nil)
}

// hookRefusalDocs injects a fixed document read error at the test hook's service
// boundary, rather than depending on a database error's environment-specific text.
type hookRefusalDocs struct{ *docs.Service }

func (hookRefusalDocs) AskBlockAttributes(context.Context, string) (map[string]map[string]any, error) {
	return nil, errors.New("fixed document hook read failure")
}

func apiTestHookRefusalRows(t *testing.T, rows apiRefusalRows) {
	t.Helper()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{testHooks: true, clock: clocktest.New(refusalFixtureTime)})
	originalDocs := served.deps.Docs
	served.deps.Docs = hookRefusalDocs{originalDocs.(*docs.Service)}
	hooked := chosenID("f0000100", 2)
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/_test/artifacts/"+hooked+"/ask-attributes", nil, "alice")
	v1Response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+hooked+"/_test/ask-attributes", nil, "alice")
	served.deps.Docs = originalDocs
	rows.record(t, "v2/test-hook-failed", "TEST_HOOK_FAILED", 500, response, &upstreamTextReplaced)
	rows.record(t, "v1/test-hook-failed", "TEST_HOOK_FAILED", 500, v1Response, &upstreamTextReplaced)

	frame := map[string]any{"responding": true}
	v1Stream := "/api/v1/agents/" + plannerSessionID + "/stream/_test/publish?as=responder"
	v2Stream := "/api/v2/_test/agents/" + plannerSessionID + "/stream/publish?as=responder"
	rows.record(t, "v1/test-hook-stream-unavailable", "STREAM_UNAVAILABLE", 503, dispatchRequest(t, handler, http.MethodPost, v1Stream, frame, "alice"), nil)
	rows.record(t, "v2/test-hook-stream-unavailable", "STREAM_UNAVAILABLE", 503, dispatchRequest(t, handler, http.MethodPost, v2Stream, frame, "alice"), nil)

	// No listener ever connects for this fan-out, keeping the lock key (which
	// normally comes from a PostgreSQL backend PID) at zero. The fake clock
	// expires the request without any wall-clock wait.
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
	rows.record(t, "v2/test-hook-timeout", "TEST_HOOK_TIMEOUT", 504, awaitResponse(t, answered), nil)

	// Close a second pool for the fan-out alone; the request's own auth and
	// routing still run on the original PostgreSQL server.
	closed := storetest.SecondProcess(t, database)
	closed.Pool.Close()
	fanoutServer.deps.Store = closed
	rows.record(t, "v2/test-hook-unavailable", "TEST_HOOK_UNAVAILABLE", 503, dispatchRequest(t, handler, http.MethodPost, disconnect, nil, "alice"), &upstreamTextReplaced)
}
