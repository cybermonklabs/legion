package api

import (
	"bytes"
	"cmp"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

// TestACallerWhoSeesEveryRowGetsTheChecksInTheirOrder sends the requests of apitest.CheckOrderCases. A check that only
// hides rows would answer first here, or would withhold a stored answer, if it ran for this caller.
func TestACallerWhoSeesEveryRowGetsTheChecksInTheirOrder(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	const project = "ORDER"
	createTestProject(t, handler, project)
	removable := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/"+project+"/artifacts", map[string]string{"name": "Removable"}, "alice")
	requireTaken(t, "create the document to remove", removable, http.StatusCreated)
	cases := apitest.CheckOrderCases(apitest.CheckOrderFixture{
		Person: "alice", Other: "bob",
		Document:  createProjectDocument(t, handler, project, "Marked", "# Marked\n").ID,
		Removable: decodeBody[uploadedArtifact](t, removable).Artifact.ID,
		Search: seedSearchRecords(t, database, seededSearchRecord{
			callerKind: "user", callerID: "alice", filters: `{"projects":["ORDER"],"project_count":1}`,
		})[0],
	})
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			first := map[string]*httptest.ResponseRecorder{}
			for index, sent := range c.Requests {
				request := httptest.NewRequest(sent.Method, sent.Path, strings.NewReader(sent.Body))
				request.Header.Set("Content-Type", cmp.Or(sent.ContentType, "application/json"))
				if sent.Login != "" {
					request.Header.Set("X-Dispatch-User", sent.Login)
				} else {
					request.Header.Set("Authorization", "Bearer agent-token")
				}
				if sent.Key != "" {
					request.Header.Set(contracts.IdempotencyKeyHeader, sent.Key)
				}
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				var code string
				if sent.Code != "" {
					code = responseCode(t, response)
				}
				if response.Code != sent.Status || code != sent.Code {
					t.Fatalf("request %d, %s %s: %d %s, want %d %s", index, sent.Method, sent.Path, response.Code, response.Body, sent.Status, sent.Code)
				}
				if named := response.Header().Get(contracts.IdempotencyKeyHeader) != ""; named != sent.NamesKey || replayed(response) != sent.Replayed {
					t.Errorf("request %d, %s %s: names its key=%t, replayed=%t, want %t, %t", index, sent.Method, sent.Path, named, replayed(response), sent.NamesKey, sent.Replayed)
				}
				if sent.Replayed && !bytes.Equal(response.Body.Bytes(), first[sent.Key].Body.Bytes()) {
					t.Errorf("request %d, %s %s: %s, want the first answer %s", index, sent.Method, sent.Path, response.Body, first[sent.Key].Body)
				}
				if first[sent.Key] == nil {
					first[sent.Key] = response
				}
			}
		})
	}
}

// TestARepeatedMarkOfADeletedDocumentIsReadAgainOnlyOnceAProjectIsPrivate: the stored answer holds the caller's own
// mark, so the document's deletion does not end it for a caller from whom nothing is hidden.
func TestARepeatedMarkOfADeletedDocumentIsReadAgainOnlyOnceAProjectIsPrivate(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{settle: time.Hour})
	document := createProjectDocument(t, rig.handler, brokerTestProject, "Marked", "# Marked\n").ID
	mark := func() *httptest.ResponseRecorder {
		return keyedRequest(t, rig.handler, http.MethodPatch, "/api/v2/me/marks/document/"+document, map[string]any{"read_version": 1}, brokerTestPerson, "deleted-document-mark")
	}
	first := mark()
	requireTaken(t, "mark the document", first, http.StatusOK)
	markDeleted(t, rig.database, document, 1)
	if again := mark(); again.Code != http.StatusOK || !replayed(again) || !bytes.Equal(again.Body.Bytes(), first.Body.Bytes()) {
		t.Errorf("the repeat after the delete: %d %s, want the first answer %s", again.Code, again.Body, first.Body)
	}
	rig.makePrivate(t)
	if again := mark(); again.Code != http.StatusGone || replayed(again) {
		t.Errorf("the repeat while a project is private: %d %s, want 410 for the deleted document", again.Code, again.Body)
	}
}

// TestARepeatedStopIsReadAgainOnlyOnceAProjectIsPrivate: an undo between the two requests changes what a new read of
// the run answers.
func TestARepeatedStopIsReadAgainOnlyOnceAProjectIsPrivate(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Before the command")
	path, client := w.propose(t, "Rename the issue", e4Rename(t, issue, "After the command"))
	plan := w.readPlan(t, path)
	requireCommandStatus(t, "approve the rename", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	applyCommandRows(t, client, plan.Run, []int{0})
	stop := func() (*httptest.ResponseRecorder, bool) {
		t.Helper()
		answer := keyedRequest(t, w.alice, http.MethodPut, path+"/state", map[string]string{"state": "stopped"}, "", "repeated-stop")
		requireCommandStatus(t, "stop the run", answer, http.StatusOK)
		return answer, decodeBody[struct{ Undoable bool }](t, answer).Undoable
	}
	first, undoable := stop()
	if !undoable {
		t.Fatalf("the ended run cannot be undone: %s", first.Body)
	}
	requireCommandStatus(t, "undo the command", reverseCommand(w.alice, path), http.StatusOK)
	if again, _ := stop(); !replayed(again) || !bytes.Equal(again.Body.Bytes(), first.Body.Bytes()) {
		t.Errorf("the repeat after the undo: %s, want the first answer %s", again.Body, first.Body)
	}
	createTestIssue(t, w.bob, "VAULT", "A hidden issue")
	seedExec(t, w.db, "make another project private", `update projects set owner = $1, visibility = 'private' where key = 'VAULT'`, commandWitnessBob)
	if again, undoable := stop(); !replayed(again) || undoable {
		t.Errorf("the repeat while a project is private: %s, want the run as it is now", again.Body)
	}
}

// TestAStoredAnswerReadAgainAsARefusalKeepsItsHeadersUntilAProjectIsPrivate: the first answer's headers can name a row
// that a caller no longer sees.
func TestAStoredAnswerReadAgainAsARefusalKeepsItsHeadersUntilAProjectIsPrivate(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	const pattern, id = "/test/read-again/writes", "00000000-0000-4000-8000-0000000c0de0"
	route := apiRoute{
		routeRow: routeRow{Method: http.MethodPost, Pattern: pattern, Reread: func(_ *server, w http.ResponseWriter, r *http.Request, _ string, _ int, _ []byte) {
			writeError(w, r, apicode.NotFound, "not found")
		}},
		Version: apiV2,
	}
	limit, tooLarge := routeBody(http.MethodPost, pattern)
	route.BodyLimit = routeBodyLimit{limit, tooLarge}
	mux := http.NewServeMux()
	mux.HandleFunc(http.MethodPost+" "+pattern, rig.served.routeContext(rig.served.keyedWrites(route, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "/api/v2/comments/"+id)
		WriteJSON(w, http.StatusCreated, map[string]string{"id": id, "body": "A post."})
	})))
	send := func() *httptest.ResponseRecorder {
		return keyedRequest(t, mux, http.MethodPost, pattern, map[string]any{"n": 1}, brokerTestPerson, "read-again")
	}
	requireTaken(t, "write the post", send(), http.StatusCreated)
	for _, private := range []bool{false, true} {
		if private {
			rig.makePrivate(t)
		}
		again := send()
		if again.Code != http.StatusNotFound || !replayed(again) || (again.Header().Get("Location") == "") != private {
			t.Errorf("the repeat with private=%t: %d %v %s, want 404 with the first answer's Location=%t", private, again.Code, again.Header(), again.Body, !private)
		}
	}
}

// TestADefinitionLooksForItsSourceFirstOnlyOnceAProjectIsPrivate: a caller who may not see the source gets the answer
// of a missing one, whatever else is wrong with the request.
func TestADefinitionLooksForItsSourceFirstOnlyOnceAProjectIsPrivate(t *testing.T) {
	t.Parallel()
	rig := newRewriteRig(t, nil)
	const missing = "00000000-0000-4000-8000-0000000c0de0"
	createTestProject(t, rig.handler, "VAULT")
	for _, private := range []bool{false, true} {
		if private {
			seedExec(t, rig.database, "make another project private", `update projects set owner = 'bob', visibility = 'private' where key = 'VAULT'`)
		}
		for _, version := range []string{"v1", "v2"} {
			for _, row := range []struct {
				what, code string
				body       map[string]any
				fault      bool
			}{
				{"a missing ask", "NOT_FOUND", map[string]any{"ask_id": missing, "words": []string{"store"}}, false},
				{"a missing document", "ARTIFACT_NOT_FOUND", map[string]any{"document": missing, "words": []string{"store"}}, false},
				{"a missing ask and no words", "NOT_FOUND", map[string]any{"ask_id": missing, "words": []string{" "}}, true},
				{"a missing document and a version 0", "ARTIFACT_NOT_FOUND", map[string]any{"document": missing, "words": []string{"store"}, "version": 0}, true},
			} {
				status, code := http.StatusNotFound, row.code
				if row.fault && !private {
					status, code = http.StatusBadRequest, "DEFINITION_INPUT"
				}
				response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/"+version+"/definitions", row.body, "alice")
				if response.Code != status || responseCode(t, response) != code {
					t.Errorf("%s, %s with private=%t: %d %s, want %d %s", version, row.what, private, response.Code, response.Body, status, code)
				}
			}
		}
	}
}

// TestABroadcastPastItsBudgetAnswersWhatEndedIt: the refusal names the read that the listener did not answer, or how many
// sessions were decided.
func TestABroadcastPastItsBudgetAnswersWhatEndedIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		budget time.Duration
		text   string
	}{
		{"before a read starts", time.Nanosecond, "decided 0 of 2 selected sessions within the 1ns resolution budget (context deadline exceeded)"},
		{"during a read", 50 * time.Millisecond, "GET /v1/registry/"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener, _ := newBroadcastListener(t, broadcastSessions, func(_ http.ResponseWriter, r *http.Request) bool {
				if !strings.HasPrefix(r.URL.Path, "/v1/registry/") {
					return false
				}
				<-r.Context().Done()
				return true
			})
			handler, _, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
			served.broadcastResolveBudget = row.budget
			response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/broadcasts",
				map[string]any{"body": "Status?", "delivery": "steer", "session_ids": []string{"planner", "tester"}}, "alice")
			code, text := refusalOf(t, response)
			if want := "envoy listener unavailable: " + row.text; response.Code != http.StatusServiceUnavailable || code != "ENVOY_UNAVAILABLE" || !strings.HasPrefix(text, want) {
				t.Errorf("the send answered %d %s, want 503 ENVOY_UNAVAILABLE that starts %q", response.Code, response.Body, want)
			}
		})
	}
}
