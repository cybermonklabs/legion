package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/decisionread"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type contentWriteRecorder struct {
	*docs.Service
}

type contentWrite struct{ route, document, entry string }

const seedEntry = "SeedText"

var recordedContentWrites = struct {
	sync.Mutex
	calls map[contentWrite]int
	seen  int
}{calls: map[contentWrite]int{}}

func noteContentWrite(ctx context.Context, document, entry string) {
	recordedContentWrites.Lock()
	defer recordedContentWrites.Unlock()
	recordedContentWrites.seen++
	route := routeName(ctx)
	if route == "" {
		return
	}
	recordedContentWrites.calls[contentWrite{route: route, document: document, entry: entry}]++
}

func (recorder contentWriteRecorder) SeedText(ctx context.Context, artifactID, markdown string, actor model.Actor) (docs.Stored, error) {
	noteContentWrite(ctx, artifactID, seedEntry)
	return recorder.Service.SeedText(ctx, artifactID, markdown, actor)
}

func (recorder contentWriteRecorder) ReplaceText(ctx context.Context, artifactID, markdown string, actor model.Actor, precondition *model.EditPrecondition) (docs.Stored, error) {
	noteContentWrite(ctx, artifactID, "ReplaceText")
	return recorder.Service.ReplaceText(ctx, artifactID, markdown, actor, precondition)
}

func (recorder contentWriteRecorder) ApplyOps(ctx context.Context, artifactID string, ops []model.EditOp, actor model.Actor, precondition *model.EditPrecondition) (docs.EditOutcome, error) {
	noteContentWrite(ctx, artifactID, "ApplyOps")
	return recorder.Service.ApplyOps(ctx, artifactID, ops, actor, precondition)
}

func (recorder contentWriteRecorder) RebuildDocument(ctx context.Context, artifactID string, markdown *string, actor model.Actor, precondition *model.EditPrecondition) (docs.RebuildReport, docs.VersionResult, error) {
	noteContentWrite(ctx, artifactID, "RebuildDocument")
	return recorder.Service.RebuildDocument(ctx, artifactID, markdown, actor, precondition)
}

func (recorder contentWriteRecorder) SetAskBlockText(ctx context.Context, artifactID, blockID string, edit docs.AskBlockEdit, actor model.Actor, precondition *model.EditPrecondition) (docs.AskBlockText, error) {
	noteContentWrite(ctx, artifactID, "SetAskBlockText")
	return recorder.Service.SetAskBlockText(ctx, artifactID, blockID, edit, actor, precondition)
}

func contentWritesUnder(route, document string) int {
	recordedContentWrites.Lock()
	defer recordedContentWrites.Unlock()
	total := 0
	for call, count := range recordedContentWrites.calls {
		if call.route == route && call.document == document && call.entry != seedEntry {
			total += count
		}
	}
	return total
}

func declaredContentWriteRoutes() map[string]bool {
	declared := map[string]bool{}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		if route.WritesContent {
			declared[route.Method+" "+route.Pattern] = true
		}
	}
	return declared
}

func undeclaredContentWrites() []string {
	declared := declaredContentWriteRoutes()
	recordedContentWrites.Lock()
	defer recordedContentWrites.Unlock()
	entries := map[string]map[string]bool{}
	for call := range recordedContentWrites.calls {
		if declared[call.route] || call.entry == seedEntry {
			continue
		}
		if entries[call.route] == nil {
			entries[call.route] = map[string]bool{}
		}
		entries[call.route][call.entry] = true
	}
	var undeclared []string
	for _, route := range slices.Sorted(maps.Keys(entries)) {
		undeclared = append(undeclared, fmt.Sprintf("%s reached %s", route, strings.Join(slices.Sorted(maps.Keys(entries[route])), ", ")))
	}
	return undeclared
}

type contentWriteCensus struct {
	requested, answered, recorded, writing, declared, seen, routed int
}

func takeContentWriteCensus() contentWriteCensus {
	routes := declaredContentWriteRoutes()
	census := contentWriteCensus{declared: len(routes)}
	for route := range routes {
		census.requested += requestsTo(route)
		census.answered += answeredTo(route)
	}
	recordedContentWrites.Lock()
	defer recordedContentWrites.Unlock()
	census.seen = recordedContentWrites.seen
	wrote := map[string]bool{}
	for call, count := range recordedContentWrites.calls {
		census.routed += count
		if routes[call.route] && call.entry != seedEntry {
			census.recorded += count
			wrote[call.route] = true
		}
	}
	census.writing = len(wrote)
	return census
}

func routedDocuments(t testing.TB, served *server) *docs.Service {
	t.Helper()
	return documentServiceIn(t, served.deps.Docs)
}

func documentServiceIn(t testing.TB, documents docs.API) *docs.Service {
	t.Helper()
	service, ok := documentServiceOf(documents)
	if !ok {
		t.Fatalf("document service is %T, want *docs.Service", documents)
	}
	return service
}

func documentServiceOf(documents docs.API) (*docs.Service, bool) {
	switch documents := documents.(type) {
	case *docs.Service:
		return documents, true
	case contentWriteRecorder:
		return documents.Service, true
	}
	return nil, false
}

type contentWriteOperation struct {
	RequestBody struct {
		Content map[string]struct {
			Schema json.RawMessage `json:"schema"`
		} `json:"content"`
	} `json:"requestBody"`
}

type contentWriteDocument struct {
	Paths      map[string]map[string]contentWriteOperation `json:"paths"`
	Components struct {
		Schemas map[string]json.RawMessage `json:"schemas"`
	} `json:"components"`
}

func (document contentWriteDocument) requestProperties(t *testing.T, schema json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	var object struct {
		Ref        string                     `json:"$ref"`
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(schema, &object); err != nil {
		t.Fatalf("read a request schema %s: %v", schema, err)
	}
	if name, named := strings.CutPrefix(object.Ref, "#/components/schemas/"); named {
		component, held := document.Components.Schemas[name]
		if !held {
			t.Fatalf("a request schema names the component %s, which the document does not hold", name)
		}
		return document.requestProperties(t, component)
	}
	return object.Properties
}

// Every route the table declares WritesContent takes delete_count, the count of deletes its
// caller made the content at, in each body it takes, as the committed documents a generated
// client is written from describe it: the component schema of a JSON body and the form of a
// multipart one. No other route's body names it, so a route that stores no caller's content in a
// document, an agent's upload among them, offers no count it would never read. A content write
// added later without the field fails here, and one added without the declaration fails
// TestOnlyDeclaredRoutesWriteContent.
func TestEveryContentWriteRouteTakesTheDeleteCount(t *testing.T) {
	t.Parallel()
	documents := map[apiVersion]contentWriteDocument{}
	for _, version := range openAPIVersions {
		var document contentWriteDocument
		if err := json.Unmarshal(committedOpenAPIOf(t, version), &document); err != nil {
			t.Fatalf("read the committed /api/v%d document: %v", version, err)
		}
		documents[version] = document
	}
	served := &server{deps: Deps{TestHooksEnabled: true}}
	declared, bodies := 0, 0
	for _, route := range served.routes() {
		name := route.Method + " " + route.Pattern
		operation, held := documents[route.Version].Paths[route.Pattern][strings.ToLower(route.Method)]
		if !route.WritesContent {
			for media, body := range operation.RequestBody.Content {
				bodies++
				if _, named := documents[route.Version].requestProperties(t, body.Schema)["delete_count"]; named {
					t.Errorf("%s is not declared WritesContent and its %s body names delete_count", name, media)
				}
			}
			continue
		}
		declared++
		if !held || len(operation.RequestBody.Content) == 0 {
			t.Errorf("%s writes content and its committed operation takes no request body", name)
			continue
		}
		for media, body := range operation.RequestBody.Content {
			field, named := documents[route.Version].requestProperties(t, body.Schema)["delete_count"]
			if !named {
				t.Errorf("%s writes content and its %s body names no delete_count", name, media)
				continue
			}
			var schema struct {
				Type    any    `json:"type"`
				Minimum *int64 `json:"minimum"`
			}
			if err := json.Unmarshal(field, &schema); err != nil {
				t.Fatalf("read %s's %s delete_count %s: %v", name, media, field, err)
			}
			if !strings.Contains(string(field), `"integer"`) || schema.Minimum == nil || *schema.Minimum != 0 {
				t.Errorf("%s's %s delete_count is %s, want an integer of 0 or more", name, media, field)
			}
		}
	}
	if declared == 0 || bodies == 0 {
		t.Fatalf("UNKNOWN: %d routes declared WritesContent and %d bodies of the others were read, so the field was not held to both", declared, bodies)
	}
	t.Logf("%d routes declared WritesContent, each read in the committed documents, and %d request bodies of the other routes", declared, bodies)
}

type contentWriteProbe struct {
	route, document string
	status          int
	send            func(t *testing.T) *httptest.ResponseRecorder
}

func undeclaredDocumentRoutes() map[string]bool {
	routes := map[string]bool{}
	for _, route := range (&server{}).routes() {
		if route.Method == http.MethodGet || route.WritesContent {
			continue
		}
		if slices.ContainsFunc([]string{"/artifacts/{id}", "/artifacts/{slug}", "/asks/{id}", "/comments/{id}"}, func(names string) bool {
			return strings.Contains(route.Pattern, names)
		}) {
			routes[route.Method+" "+route.Pattern] = true
		}
	}
	return routes
}

// The declaration WritesContent is held to what each route's handler does, with no call graph:
// every test server's routes write through contentWriteRecorder, which counts each call of an
// entry point a write of caller content reaches by the route the request came in on. Here each
// route declared WritesContent is sent one valid request (an upload over an existing document,
// so it reaches ReplaceText), which must reach one of them for the document it names; and each
// route undeclaredDocumentRoutes names - a title's correction, a named version, a review, an
// ask's answer, a suggestion's accept, a comment's edit - is sent one valid request, which must
// reach none for the document it acts on. A route of either kind with no request here fails, and
// so does a request to a route the table does not hold. Every other route is held to the same
// rule by the package's whole run, whose requests TestMain reads through the same recorder
// (undeclaredContentWrites), and TestMain names each undeclared mutating route no request of the
// run reached (unreachedUndeclaredWrites). So a content write added later without the declaration
// fails, and the declaration's field is held by TestEveryContentWriteRouteTakesTheDeleteCount.
//
// The server is the route tour's (newRouteTour): a comment's delivery and reply, a subscriber's
// removal and an ask's Rewrite each need the Envoy listener or the model it fakes.
func TestOnlyDeclaredRoutesWriteContent(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	handler := tour.handler
	const askBlock = ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one?\n:::\n"
	issue, askID := seedBlockAsk(t, handler, "Routes that write a document's text", "a1", askBlock, "Which one?")
	spec := issue.PrimaryArtifactID
	owner := "/api/v1/issues/" + issue.Key
	notes := createIssueDocument(t, handler, issue.Key, "notes.md", "Notes.\n")
	projectNotes := uploadDocument(t, handler, "/api/v1/projects/TEST", "project-notes.md", "Project notes.\n").Artifact
	rebuiltV1, rebuiltV2 := tour.unloadableDocument(t), tour.unloadableDocument(t)
	removedV1, removedV2 := emptyDocument(t, handler, issue.Key, "Removed at v1"), emptyDocument(t, handler, issue.Key, "Removed at v2")
	reviewed := uploadDocument(t, handler, owner, "reviewed.md", "Reviewed.\n").Artifact
	plan := uploadDocument(t, handler, owner, "plan.md", "# Plan\n\nThe plan.\n").Artifact
	premortem := uploadDocument(t, handler, owner, "premortem.md", readPremortemCapture(t).Document.Markdown).Artifact
	decisions := sessionRequest(t, handler, http.MethodPost, owner+"/artifacts", map[string]any{
		"name": "choices.md", "content": keptDocument, "actor": sessionActor(),
	})
	requireAgentWrite(t, "the agent's decisions", decisions, http.StatusCreated)
	choices := decodeBody[uploadedArtifact](t, decisions).Artifact
	questionBlocks := func(blocks ...string) string {
		markdown := "# Questions\n"
		for _, block := range blocks {
			markdown += "\n:::ask{#" + block + " urgency=\"med\" multiple=\"false\"}\nWhich store keeps " + block + "?\n\n" +
				"- Postgres: The store Dispatch runs on.\n- Files: A directory beside it.\n:::\n"
		}
		return markdown
	}
	questions := uploadDocument(t, handler, owner, "questions.md", questionBlocks(
		"answered", "declined", "resolved", "handed_on", "followed_v1", "followed_v2", "moved_v2", "snoozed")).Artifact
	rewrites := uploadDocument(t, handler, owner, "rewrites.md",
		questionBlocks("rewritten_v1", "rewritten_v2", "instructed_v1", "instructed_v2")).Artifact
	threads := uploadDocument(t, handler, owner, "threads.md", "Threads.\n\nA passage the comments quote.\n").Artifact
	awaitSettled(t, tour.database, removedV1.ID, removedV2.ID, reviewed.ID, plan.ID, premortem.ID, choices.ID, questions.ID, rewrites.ID, threads.ID)
	question := func(block string) string { return askOfBlock(t, handler, owner+"/asks", questions.ID, block) }
	rewritten := func(block string) string { return askOfBlock(t, handler, owner+"/asks", rewrites.ID, block) }
	followedV1, followedV2, snoozed := question("followed_v1"), question("followed_v2"), question("snoozed")

	request := func(method, target string, body any) func(t *testing.T) *httptest.ResponseRecorder {
		return func(t *testing.T) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, method, target, body, "alice")
		}
	}
	instructedRewrite := func(version, id string) func(t *testing.T) *httptest.ResponseRecorder {
		return func(t *testing.T) *httptest.ResponseRecorder {
			t.Helper()
			response := dispatchRequest(t, handler, http.MethodPost, "/api/"+version+"/asks/"+id+"/instructed-rewrites",
				askRewriteInput{Instructions: tourContentWriteInstructions}, "alice")
			if response.Code != http.StatusAccepted {
				return response
			}
			waitAskRewrite(t, tour.database, id, model.RewriteRewritten)
			var question, instructions string
			if err := tour.database.Pool.QueryRow(t.Context(), `
				select asks.question, ask_rewrites.instructions from asks
				join ask_rewrites on ask_rewrites.ask_id = asks.id where asks.id = $1`, id).Scan(&question, &instructions); err != nil {
				t.Fatalf("%s: read the rewritten ask and run: %v", version, err)
			}
			const wantQuestion = "Which store keeps these records?"
			if question != wantQuestion || instructions != tourContentWriteInstructions {
				t.Errorf("%s: question = %q, instructions = %q; want model wording %q and run instructions %q",
					version, question, instructions, wantQuestion, tourContentWriteInstructions)
			}
			return response
		}
	}
	insert := func(words string) map[string]any {
		return map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": words}}}
	}
	suggest := func(t *testing.T, quote, replaceWith string) string {
		t.Helper()
		created := sessionRequest(t, handler, http.MethodPost, owner+"/comments", map[string]any{
			"body": "suggested", "anchor": map[string]any{"artifact": "spec", "quote": quote},
			"suggestion": map[string]string{"replace_with": replaceWith}, "actor": sessionActor(),
		})
		if created.Code != http.StatusCreated {
			t.Fatalf("suggest a replacement of %q: status=%d body=%s", quote, created.Code, created.Body.String())
		}
		return decodeBody[model.Comment](t, created).ID
	}
	comment := func(t *testing.T, input map[string]any) string {
		t.Helper()
		input["anchor"] = map[string]any{"artifact": threads.Slug, "quote": "A passage the comments quote."}
		created := dispatchRequest(t, handler, http.MethodPost, owner+"/comments", input, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("comment on %s: status=%d body=%s", threads.Slug, created.Code, created.Body.String())
		}
		return decodeBody[model.Comment](t, created).ID
	}
	remark := func(t *testing.T) string { return comment(t, map[string]any{"body": "A remark on the passage."}) }
	mentioned := func(t *testing.T) string {
		t.Helper()
		id := comment(t, map[string]any{
			"body": "Can the passage ship?", "mentions": []map[string]any{{"target": "session:" + tourRecipient}}, "delivery": "btw",
		})
		settledCommentDeliveries(t, tour.database, id)
		return id
	}
	directPost := func(t *testing.T) string {
		t.Helper()
		created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/agents/"+tourRecipient+"/comments",
			map[string]any{"body": "Can the tour ship?", "delivery": "steer"}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("post to %s: status=%d body=%s", tourRecipient, created.Code, created.Body.String())
		}
		id := decodeBody[model.Comment](t, created).ID
		settledCommentDeliveries(t, tour.database, id)
		return id
	}
	reply := map[string]any{"actor": map[string]any{"kind": "session", "id": tourRecipient}, "attempt": 1, "body": "It can ship."}
	take := map[string]any{"actor": map[string]any{"kind": "session", "id": tourRecipient}, "state": "accepted"}
	followedThread := remark(t)
	const threadFollower, askFollowerV1, askFollowerV2 = "session-probe-thread", "session-probe-follows-v1", "session-probe-follows-v2"
	risks := make([]PremortemEntry, 0, 11)
	for risk := range 11 {
		risks = append(risks, PremortemEntry{Risk: risk, Checks: []string{}, Reason: fmt.Sprintf("No check of this issue covers risk %d.", risk)})
	}
	snoozedUntil := time.Now().Add(3 * time.Hour).UTC().Truncate(time.Millisecond).Format(time.RFC3339Nano)

	probes := []contentWriteProbe{
		{"POST /api/v1/issues/{key}/artifacts", notes.ID, http.StatusCreated,
			request(http.MethodPost, owner+"/artifacts", map[string]string{"name": "notes.md", "content": "Notes, uploaded at v1.\n"})},
		{"POST /api/v2/issues/{key}/artifacts", notes.ID, http.StatusCreated,
			request(http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]string{"name": "notes.md", "content": "Notes, uploaded at v2.\n"})},
		{"POST /api/v1/projects/{key}/artifacts", projectNotes.ID, http.StatusCreated,
			request(http.MethodPost, "/api/v1/projects/TEST/artifacts", map[string]string{"name": "project-notes.md", "content": "Project notes at v1.\n"})},
		{"POST /api/v2/projects/{key}/artifacts", projectNotes.ID, http.StatusCreated,
			request(http.MethodPost, "/api/v2/projects/TEST/artifacts", map[string]string{"name": "project-notes.md", "content": "Project notes at v2.\n"})},
		{"POST /api/v1/artifacts/{id}/edits", spec, http.StatusOK,
			request(http.MethodPost, "/api/v1/artifacts/"+spec+"/edits", insert("Added at v1."))},
		{"POST /api/v2/artifacts/{id}/edits", spec, http.StatusOK,
			request(http.MethodPost, "/api/v2/artifacts/"+spec+"/edits", insert("Added at v2."))},
		{"POST /api/v1/issues/{key}/artifacts/{slug}/edits", notes.ID, http.StatusOK,
			request(http.MethodPost, owner+"/artifacts/"+notes.Slug+"/edits", insert("Added by the issue's slug."))},
		{"POST /api/v1/projects/{key}/artifacts/{slug}/edits", projectNotes.ID, http.StatusOK,
			request(http.MethodPost, "/api/v1/projects/TEST/artifacts/"+projectNotes.Slug+"/edits", insert("Added by the project's slug."))},
		{"POST /api/v1/artifacts/{id}/rebuild", rebuiltV1, http.StatusOK,
			request(http.MethodPost, "/api/v1/artifacts/"+rebuiltV1+"/rebuild", map[string]any{"markdown": "Rebuilt at v1.\n"})},
		{"POST /api/v2/artifacts/{id}/rebuilds", rebuiltV2, http.StatusOK,
			request(http.MethodPost, "/api/v2/artifacts/"+rebuiltV2+"/rebuilds", map[string]any{"markdown": "Rebuilt at v2.\n"})},
		{"PATCH /api/v1/asks/{id}", spec, http.StatusOK,
			request(http.MethodPatch, "/api/v1/asks/"+askID, map[string]string{"question": "Which one, at v1?"})},
		{"PATCH /api/v2/asks/{id}", spec, http.StatusOK,
			request(http.MethodPatch, "/api/v2/asks/"+askID, map[string]string{"question": "Which one, at v2?"})},

		{"PATCH /api/v1/artifacts/{id}", notes.ID, http.StatusOK,
			request(http.MethodPatch, "/api/v1/artifacts/"+notes.ID, map[string]string{"name": "Field notes"})},
		{"PATCH /api/v2/artifacts/{id}", notes.ID, http.StatusOK,
			request(http.MethodPatch, "/api/v2/artifacts/"+notes.ID, map[string]string{"name": "Notes again"})},
		{"DELETE /api/v1/artifacts/{id}", removedV1.ID, http.StatusNoContent,
			request(http.MethodDelete, "/api/v1/artifacts/"+removedV1.ID, nil)},
		{"DELETE /api/v2/artifacts/{id}", removedV2.ID, http.StatusNoContent,
			request(http.MethodDelete, "/api/v2/artifacts/"+removedV2.ID, nil)},
		{"POST /api/v1/artifacts/{id}/versions", spec, http.StatusCreated,
			request(http.MethodPost, "/api/v1/artifacts/"+spec+"/versions", map[string]string{"summary": "Named at v1"})},
		{"POST /api/v1/issues/{key}/artifacts/{slug}/versions", notes.ID, http.StatusCreated,
			request(http.MethodPost, owner+"/artifacts/"+notes.Slug+"/versions", map[string]string{"summary": "Named by the issue's slug"})},
		{"POST /api/v1/projects/{key}/artifacts/{slug}/versions", projectNotes.ID, http.StatusCreated,
			request(http.MethodPost, "/api/v1/projects/TEST/artifacts/"+projectNotes.Slug+"/versions", map[string]string{"summary": "Named by the project's slug"})},
		{"POST /api/v2/artifacts/{id}/versions", spec, http.StatusCreated,
			request(http.MethodPost, "/api/v2/artifacts/"+spec+"/versions", map[string]string{"summary": "Named at v2"})},
		{"POST /api/v1/artifacts/{id}/approval-requests", spec, http.StatusCreated, func(t *testing.T) *httptest.ResponseRecorder {
			return sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+spec+"/approval-requests", map[string]any{"actor": sessionActor()})
		}},
		{"POST /api/v2/artifacts/{id}/approval-requests", notes.ID, http.StatusCreated,
			request(http.MethodPost, "/api/v2/artifacts/"+notes.ID+"/approval-requests", map[string]any{"summary": "Approve the notes."})},
		{"POST /api/v1/artifacts/{id}/asks", projectNotes.ID, http.StatusCreated,
			request(http.MethodPost, "/api/v1/artifacts/"+projectNotes.ID+"/asks", map[string]any{"question": "Which way do the notes go, at v1?"})},
		{"POST /api/v2/artifacts/{id}/asks", projectNotes.ID, http.StatusCreated,
			request(http.MethodPost, "/api/v2/artifacts/"+projectNotes.ID+"/asks", map[string]any{"question": "Which way do the notes go, at v2?"})},
		{"POST /api/v1/artifacts/{id}/comments", projectNotes.ID, http.StatusCreated,
			request(http.MethodPost, "/api/v1/artifacts/"+projectNotes.ID+"/comments", map[string]any{"body": "The notes read well at v1."})},
		{"POST /api/v2/artifacts/{id}/comments", projectNotes.ID, http.StatusCreated,
			request(http.MethodPost, "/api/v2/artifacts/"+projectNotes.ID+"/comments", map[string]any{"body": "The notes read well at v2."})},
		{"POST /api/v1/artifacts/{id}/reviews", reviewed.ID, http.StatusCreated,
			request(http.MethodPost, "/api/v1/artifacts/"+reviewed.ID+"/reviews", map[string]any{"state": "approved", "reason": "It reads well."})},
		{"POST /api/v1/artifacts/{id}/versions/{number}/reviews", reviewed.ID, http.StatusCreated,
			request(http.MethodPost, "/api/v1/artifacts/"+reviewed.ID+"/versions/1/reviews", map[string]any{"state": "approved"})},
		{"POST /api/v2/artifacts/{id}/reviews", reviewed.ID, http.StatusCreated,
			request(http.MethodPost, "/api/v2/artifacts/"+reviewed.ID+"/reviews", map[string]any{"state": "approved"})},
		{"POST /api/v1/artifacts/{id}/plan-reviews", plan.ID, http.StatusCreated,
			request(http.MethodPost, "/api/v1/artifacts/"+plan.ID+"/plan-reviews", map[string]any{"version": 1})},
		{"POST /api/v2/artifacts/{id}/plan-reviews", plan.ID, http.StatusCreated,
			request(http.MethodPost, "/api/v2/artifacts/"+plan.ID+"/plan-reviews", map[string]any{"version": 1})},
		{"POST /api/v1/artifacts/{id}/restores", notes.ID, http.StatusConflict,
			request(http.MethodPost, "/api/v1/artifacts/"+notes.ID+"/restores", nil)},
		{"POST /api/v2/artifacts/{id}/restores", notes.ID, http.StatusConflict,
			request(http.MethodPost, "/api/v2/artifacts/"+notes.ID+"/restores", nil)},
		{"DELETE /api/v1/artifacts/{id}/subscribers/{session_id}", projectNotes.ID, http.StatusNoContent, func(t *testing.T) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+projectNotes.ID+"/subscribers/"+tour.subscribeToDocument(t, projectNotes.ID), nil, "alice")
		}},
		{"DELETE /api/v2/artifacts/{id}/subscribers/{session_id}", projectNotes.ID, http.StatusNoContent, func(t *testing.T) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodDelete, "/api/v2/artifacts/"+projectNotes.ID+"/subscribers/"+tour.subscribeToDocument(t, projectNotes.ID), nil, "alice")
		}},
		{"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep", choices.ID, http.StatusOK,
			request(http.MethodPost, "/api/v1/artifacts/"+choices.ID+"/blocks/d1/keep",
				map[string]any{"text_sha256": decisionread.TextSum(":::decision{#d1 replaced=\"false\"}\n" + keptWords + "\n:::\n")})},
		{"POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert", premortem.ID, http.StatusOK,
			request(http.MethodPost, owner+"/artifacts/"+premortem.Slug+"/premortem-convert", map[string]any{"prevented_by": risks, "dry_run": false})},

		{"POST /api/v1/asks/{id}/answer", questions.ID, http.StatusOK,
			request(http.MethodPost, "/api/v1/asks/"+question("answered")+"/answer", map[string]any{"selected": []string{"Postgres"}, "expected_edited_at": nil})},
		{"PUT /api/v1/asks/{id}/agreement", questions.ID, http.StatusOK, func(t *testing.T) *httptest.ResponseRecorder {
			answered := question("answered")
			events := answerEventIDsOf(t, tour.database, answered)
			if len(events) == 0 {
				t.Fatalf("ask %s holds no answer event to agree with", answered)
			}
			return dispatchRequest(t, handler, http.MethodPut, "/api/v1/asks/"+answered+"/agreement",
				map[string]any{"answer_event_id": events[len(events)-1], "agreed": true}, "alice")
		}},
		{"POST /api/v1/asks/{id}/decline", questions.ID, http.StatusOK,
			request(http.MethodPost, "/api/v1/asks/"+question("declined")+"/decline", map[string]any{"note": "Not mine to say."})},
		{"POST /api/v1/asks/{id}/resolve", questions.ID, http.StatusOK,
			request(http.MethodPost, "/api/v1/asks/"+question("resolved")+"/resolve", map[string]any{"kind": "resolved", "reason": "Settled on the issue."})},
		{"PUT /api/v1/asks/{id}/asked-of", questions.ID, http.StatusOK,
			request(http.MethodPut, "/api/v1/asks/"+question("handed_on")+"/asked-of", map[string]any{"asked_of": "bob"})},
		{"PUT /api/v1/asks/{id}/followers/{session_id}", questions.ID, http.StatusNoContent, func(t *testing.T) *httptest.ResponseRecorder {
			return sessionRequest(t, handler, http.MethodPut, "/api/v1/asks/"+followedV1+"/followers/"+askFollowerV1,
				map[string]any{"actor": map[string]any{"kind": "session", "id": askFollowerV1}})
		}},
		{"DELETE /api/v1/asks/{id}/followers/{session_id}", questions.ID, http.StatusNoContent, func(t *testing.T) *httptest.ResponseRecorder {
			return sessionRequest(t, handler, http.MethodDelete, "/api/v1/asks/"+followedV1+"/followers/"+askFollowerV1,
				map[string]any{"actor": map[string]any{"kind": "session", "id": askFollowerV1}})
		}},
		{"PUT /api/v2/asks/{id}/followers/{session_id}", questions.ID, http.StatusOK,
			request(http.MethodPut, "/api/v2/asks/"+followedV2+"/followers/"+askFollowerV2, nil)},
		{"DELETE /api/v2/asks/{id}/followers/{session_id}", questions.ID, http.StatusNoContent,
			request(http.MethodDelete, "/api/v2/asks/"+followedV2+"/followers/"+askFollowerV2, nil)},
		{"PUT /api/v2/asks/{id}/state", questions.ID, http.StatusOK,
			request(http.MethodPut, "/api/v2/asks/"+question("moved_v2")+"/state", map[string]any{"state": "answered", "selected": []string{"Postgres"}, "expected_edited_at": nil})},
		{"PUT /api/v1/me/asks/{id}/snooze", questions.ID, http.StatusOK,
			request(http.MethodPut, "/api/v1/me/asks/"+snoozed+"/snooze", map[string]any{"snoozed_until": snoozedUntil})},
		{"DELETE /api/v1/me/asks/{id}/snooze", questions.ID, http.StatusNoContent,
			request(http.MethodDelete, "/api/v1/me/asks/"+snoozed+"/snooze", nil)},
		{"POST /api/v1/asks/{id}/rewrites", rewrites.ID, http.StatusAccepted,
			request(http.MethodPost, "/api/v1/asks/"+rewritten("rewritten_v1")+"/rewrites", nil)},
		{"POST /api/v2/asks/{id}/rewrites", rewrites.ID, http.StatusAccepted,
			request(http.MethodPost, "/api/v2/asks/"+rewritten("rewritten_v2")+"/rewrites", nil)},
		{"POST /api/v1/asks/{id}/instructed-rewrites", rewrites.ID, http.StatusAccepted,
			instructedRewrite("v1", rewritten("instructed_v1"))},
		{"POST /api/v2/asks/{id}/instructed-rewrites", rewrites.ID, http.StatusAccepted,
			instructedRewrite("v2", rewritten("instructed_v2"))},

		{"POST /api/v1/comments/{id}/accept", spec, http.StatusOK, func(t *testing.T) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+suggest(t, "Context", "Background")+"/accept", map[string]any{}, "alice")
		}},
		{"PUT /api/v2/comments/{id}/state", spec, http.StatusOK, func(t *testing.T) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPut, "/api/v2/comments/"+suggest(t, "Background", "Setting")+"/state", map[string]string{"state": "accepted"}, "alice")
		}},
		{"PATCH /api/v1/comments/{id}", threads.ID, http.StatusOK, func(t *testing.T) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+remark(t), map[string]any{"body": "A remark, edited at v1."}, "alice")
		}},
		{"DELETE /api/v1/comments/{id}", threads.ID, http.StatusOK, func(t *testing.T) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodDelete, "/api/v1/comments/"+remark(t), nil, "alice")
		}},
		{"POST /api/v1/comments/{id}/resolve", threads.ID, http.StatusOK, func(t *testing.T) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+remark(t)+"/resolve", map[string]any{}, "alice")
		}},
		{"POST /api/v1/comments/{id}/reopen", threads.ID, http.StatusOK, func(t *testing.T) *httptest.ResponseRecorder {
			id := remark(t)
			if resolved := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+id+"/resolve", map[string]any{}, "alice"); resolved.Code != http.StatusOK {
				t.Fatalf("resolve the comment to reopen: status=%d body=%s", resolved.Code, resolved.Body.String())
			}
			return dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+id+"/reopen", map[string]any{}, "alice")
		}},
		{"POST /api/v1/comments/{id}/reject", threads.ID, http.StatusOK, func(t *testing.T) *httptest.ResponseRecorder {
			id := comment(t, map[string]any{"body": "Say it plainer.", "suggestion": map[string]any{"replace_with": "A paragraph the comments quote."}})
			return dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+id+"/reject", map[string]any{}, "alice")
		}},
		{"PUT /api/v1/comments/{id}/followers/{session_id}", threads.ID, http.StatusNoContent,
			request(http.MethodPut, "/api/v1/comments/"+followedThread+"/followers/"+threadFollower, nil)},
		{"DELETE /api/v1/comments/{id}/followers/{session_id}", threads.ID, http.StatusNoContent,
			request(http.MethodDelete, "/api/v1/comments/"+followedThread+"/followers/"+threadFollower, nil)},
		{"POST /api/v1/comments/{id}/deliveries", threads.ID, http.StatusCreated, func(t *testing.T) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+mentioned(t)+"/deliveries", map[string]any{"delivery": "steer"}, "alice")
		}},
		{"POST /api/v1/comments/{id}/reply", threads.ID, http.StatusCreated, func(t *testing.T) *httptest.ResponseRecorder {
			return bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+mentioned(t)+"/reply", reply)
		}},
		{"PATCH /api/v2/comments/{id}", threads.ID, http.StatusOK, func(t *testing.T) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPatch, "/api/v2/comments/"+remark(t), map[string]any{"body": "A remark, edited at v2."}, "alice")
		}},
		{"DELETE /api/v2/comments/{id}", threads.ID, http.StatusOK, func(t *testing.T) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodDelete, "/api/v2/comments/"+remark(t), nil, "alice")
		}},
		{"PUT /api/v2/comments/{id}/body", threads.ID, http.StatusOK, func(t *testing.T) *httptest.ResponseRecorder {
			id := remark(t)
			_, etag := commentBodyRead(t, handler, id)
			saved := newDispatchRequest(t, http.MethodPut, "/api/v2/comments/"+id+"/body", map[string]any{"body": "A remark, saved over the body it read."}, "alice")
			saved.Header.Set("If-Match", etag)
			answered := httptest.NewRecorder()
			handler.ServeHTTP(answered, saved)
			return answered
		}},
		{"POST /api/v2/comments/{id}/deliveries", threads.ID, http.StatusCreated, func(t *testing.T) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost, "/api/v2/comments/"+mentioned(t)+"/deliveries", map[string]any{"delivery": "btw"}, "alice")
		}},
		{"POST /api/v2/comments/{id}/replies", threads.ID, http.StatusCreated, func(t *testing.T) *httptest.ResponseRecorder {
			return bearerRequest(t, handler, http.MethodPost, "/api/v2/comments/"+mentioned(t)+"/replies", reply)
		}},
		{"POST /api/v1/comments/{id}/direct-replies", threads.ID, http.StatusCreated, func(t *testing.T) *httptest.ResponseRecorder {
			return bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+directPost(t)+"/direct-replies", reply)
		}},
		{"POST /api/v2/comments/{id}/direct-replies", threads.ID, http.StatusCreated, func(t *testing.T) *httptest.ResponseRecorder {
			return bearerRequest(t, handler, http.MethodPost, "/api/v2/comments/"+directPost(t)+"/direct-replies", reply)
		}},
		{"PUT /api/v1/comments/{id}/deliveries/{attempt}/state", threads.ID, http.StatusOK, func(t *testing.T) *httptest.ResponseRecorder {
			return bearerRequest(t, handler, http.MethodPut, "/api/v1/comments/"+directPost(t)+"/deliveries/1/state", take)
		}},
		{"PUT /api/v2/comments/{id}/deliveries/{attempt}/state", threads.ID, http.StatusOK, func(t *testing.T) *httptest.ResponseRecorder {
			return bearerRequest(t, handler, http.MethodPut, "/api/v2/comments/"+directPost(t)+"/deliveries/1/state", take)
		}},
	}

	table := map[string]bool{}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		table[route.Method+" "+route.Pattern] = true
	}
	declared, undeclared := declaredContentWriteRoutes(), undeclaredDocumentRoutes()
	if len(undeclared) == 0 {
		t.Fatal("UNKNOWN: the route table holds no undeclared mutating route of a document, an ask or a comment, so no route was held to writing none")
	}
	probed := map[string]bool{}
	reached := 0
	for _, probe := range probes {
		if !table[probe.route] {
			t.Errorf("a request is sent to %s, which the route table does not hold", probe.route)
			continue
		}
		probed[probe.route] = true
		before, requests := contentWritesUnder(probe.route, probe.document), requestsTo(probe.route)
		answered := probe.send(t)
		if answered.Code != probe.status {
			t.Errorf("%s answered %d %s, want %d", probe.route, answered.Code, answered.Body.String(), probe.status)
			continue
		}
		if requestsTo(probe.route) == requests {
			t.Errorf("%s answered %d and the run's count of requests by route (routeCounting) holds none to it", probe.route, answered.Code)
		}
		wrote := contentWritesUnder(probe.route, probe.document) - before
		switch {
		case declared[probe.route] && wrote == 0:
			t.Errorf("%s is declared WritesContent and its request reached none of ReplaceText, ApplyOps, RebuildDocument and SetAskBlockText", probe.route)
		case !declared[probe.route] && wrote > 0:
			t.Errorf("%s writes caller content (%d calls of the document service's content writes) and is not declared WritesContent", probe.route, wrote)
		case declared[probe.route]:
			reached++
		}
	}
	for _, route := range slices.Sorted(maps.Keys(declared)) {
		if !probed[route] {
			t.Errorf("%s is declared WritesContent and this test sends it no request", route)
		}
	}
	for _, route := range slices.Sorted(maps.Keys(undeclared)) {
		if !probed[route] {
			t.Errorf("%s is a mutating route of a document, an ask or a comment, not declared WritesContent, and this test sends it no request", route)
		}
	}
	if reached == 0 {
		t.Fatal("UNKNOWN: no declared route's request was counted, so the recorder saw nothing to judge the others by")
	}
	t.Logf("%d of %d routes declared WritesContent reached a content write of the document service; %d undeclared routes of a document, an ask or a comment were each sent a request",
		reached, len(declared), len(undeclared))
}

var reachedRoutes = struct {
	sync.Mutex
	requests map[string]int
	answered map[string]int
}{requests: map[string]int{}, answered: map[string]int{}}

func requestsTo(route string) int {
	reachedRoutes.Lock()
	defer reachedRoutes.Unlock()
	return reachedRoutes.requests[route]
}

func answeredTo(route string) int {
	reachedRoutes.Lock()
	defer reachedRoutes.Unlock()
	return reachedRoutes.answered[route]
}

type routeCounting struct{ *http.ServeMux }

func (mux routeCounting) Handle(pattern string, handler http.Handler) {
	mux.ServeMux.Handle(pattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reachedRoutes.Lock()
		reachedRoutes.requests[pattern]++
		reachedRoutes.Unlock()
		status := &statusSeen{ResponseWriter: w}
		handler.ServeHTTP(status, r)
		if status.code >= 200 && status.code < 300 {
			reachedRoutes.Lock()
			reachedRoutes.answered[pattern]++
			reachedRoutes.Unlock()
		}
	}))
}

func (mux routeCounting) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	mux.Handle(pattern, http.HandlerFunc(handler))
}

type statusSeen struct {
	http.ResponseWriter
	code int
}

func (s *statusSeen) WriteHeader(code int) {
	if s.code == 0 {
		s.code = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusSeen) Write(body []byte) (int, error) {
	if s.code == 0 {
		s.code = http.StatusOK
	}
	return s.ResponseWriter.Write(body)
}

func (s *statusSeen) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (s *statusSeen) Flush() { _ = s.FlushError() }

func (s *statusSeen) FlushError() error { return http.NewResponseController(s.ResponseWriter).Flush() }

func (s *statusSeen) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(s.ResponseWriter).Hijack()
}

func unreachedUndeclaredWrites() (unreached []string, undeclared, reached int) {
	reachedRoutes.Lock()
	defer reachedRoutes.Unlock()
	for _, route := range (&server{}).routes() {
		if route.Method == http.MethodGet || route.WritesContent {
			continue
		}
		undeclared++
		if name := route.Method + " " + route.Pattern; reachedRoutes.requests[name] == 0 {
			unreached = append(unreached, name)
		}
	}
	slices.Sort(unreached)
	return unreached, undeclared, len(reachedRoutes.requests)
}
