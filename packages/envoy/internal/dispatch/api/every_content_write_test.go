package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// earlierPageBuild is the build an earlier page names, one of a release before the
// document-delete capability (contracts.DispatchWebBuildHeader).
const earlierPageBuild = "/assets/index-earlier.js"

// currentPageBuild is the build a page of this release names, beside the capability.
const currentPageBuild = "/assets/index-current.js"

// newPageRequest is newDispatchRequest from a page: build is the build it names, "" for a caller
// that names none, as an agent and the command line do, and capable is whether it names the
// document-delete capability.
func newPageRequest(t *testing.T, method, target string, body any, build string, capable bool) *http.Request {
	t.Helper()
	request := newDispatchRequest(t, method, target, body, "alice")
	if build != "" {
		request.Header.Set(contracts.DispatchWebBuildHeader, build)
	}
	if capable {
		request.Header.Set(contracts.DispatchWebCapabilitiesHeader, contracts.WebCapabilityDocumentDelete)
	}
	return request
}

// pageRequest sends newPageRequest's request to handler and answers the response.
func pageRequest(t *testing.T, handler http.Handler, method, target string, body any, build string, capable bool) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, newPageRequest(t, method, target, body, build, capable))
	return response
}

// staleContentCaller is one kind of caller of a content write, and the 409 its write gets when it
// was made at a count of deletes other than the document's.
type staleContentCaller struct {
	name, build string
	capable     bool
	code, words string
}

// staleContentCallers are a page that names the capability, a caller that names no build (an
// agent, the command line) and an earlier page.
var staleContentCallers = []staleContentCaller{
	{name: "a page with the capability", build: currentPageBuild, capable: true, code: "DOCUMENT_DELETED_SINCE_READ", words: docs.DocumentDeletedSinceReadMessage},
	{name: "a caller that names no build", code: "DOCUMENT_DELETED_SINCE_READ", words: docs.DocumentDeletedSinceReadMessage},
	{name: "an earlier page", build: earlierPageBuild, code: "EARLIER_PAGE_REFUSED", words: docs.EarlierPageRefusedMessage},
}

// pageWriteState is what a document's stored history holds: the version its updates stand at and
// how many updates it holds. Every write of document text appends an update, so two reads of it
// tell whether a write landed. A version is left out: the settlement a write leaves owed writes
// one of its own, at any time after that write, and would read as the next write's.
type pageWriteState struct {
	head    int64
	updates int
}

func readPageWriteState(t *testing.T, database *store.Store, artifactID string) pageWriteState {
	t.Helper()
	var state pageWriteState
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(max(version), 0), count(*) from doc_updates where artifact_id = $1
	`, artifactID).Scan(&state.head, &state.updates); err != nil {
		t.Fatalf("read the stored document %s: %v", artifactID, err)
	}
	return state
}

// markDeletedAndRestored deletes and restores the document through the safe delete's hook, which
// leaves it live at want deletes.
func markDeletedAndRestored(t *testing.T, handler http.Handler, database *store.Store, artifactID string, want int64) {
	t.Helper()
	for _, action := range []string{"mark", "clear"} {
		writeDeleteMark(t, handler, artifactID, action)
	}
	if mark := readDeleteMark(t, database, artifactID); mark.count != want || mark.deletedAt != "" {
		t.Fatalf("after the delete and the restore %s's mark is %+v, want the live document at %d deletes", artifactID, mark, want)
	}
}

// writeDeleteMark sends the safe delete's hook action, "mark" (the delete, which raises the count
// by one) or "clear" (the restore), for the document.
func writeDeleteMark(t *testing.T, handler http.Handler, artifactID, action string) {
	t.Helper()
	path := "/api/v1/artifacts/" + artifactID + "/_test/delete-mark"
	if answer := dispatchRequest(t, handler, http.MethodPost, path, map[string]string{"action": action}, "alice"); answer.Code != http.StatusNoContent {
		t.Fatalf("the delete hook's %s of %s answered %d %s, want 204", action, artifactID, answer.Code, answer.Body.String())
	}
}

// newBrokenTestHookServer is newBrokenTestServer with the test hooks mounted, the safe delete's
// and the document service's own, so a test marks and clears a document's delete
// (POST /api/v1/artifacts/{id}/_test/delete-mark), pauses a write of caller content, and rebuilds a
// history that does not load. Its documents settle only after an hour, so no settlement takes the
// failed load a rebuild is armed with; it answers the server's dependencies too, whose document
// service a test evicts a document's rooms through.
func newBrokenTestHookServer(t *testing.T) (http.Handler, *store.Store, Deps, *invalidLoadOnceStore) {
	t.Helper()
	var broken *invalidLoadOnceStore
	handler, database, deps := newTestServer(t, testServerOptions{
		settle:            time.Hour,
		testHooks:         true,
		documentTestHooks: true,
		persistence: func(database *store.Store) docs.VersionedStore {
			broken = &invalidLoadOnceStore{VersionedStore: docs.NewPgVersioned(database), invalid: make(map[string]bool)}
			return broken
		},
	})
	return handler, database, deps, broken
}

// seedBlockAskNow is seedBlockAsk on a server whose documents settle only after an hour
// (newBrokenTestHookServer), whose settlement would index the ask only then: it settles
// the spec at once (docs.Service.SettleNow), and answers the issue, its spec and the ask's id.
func seedBlockAskNow(t *testing.T, handler http.Handler, deps Deps, title, blockID, markdown, question string) (issueKey, spec, askID string) {
	t.Helper()
	issue := createInteractionIssue(t, handler, "TEST", title, "Context\n")
	written := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"actor": sessionActor(),
		"ops":   []map[string]string{{"op": "insert", "after": "end", "markdown": markdown}},
	})
	if written.Code != http.StatusOK {
		t.Fatalf("write ask block: status=%d body=%s", written.Code, written.Body.String())
	}
	documents, ok := deps.Docs.(*docs.Service)
	if !ok {
		t.Fatalf("document service is %T, want *docs.Service", deps.Docs)
	}
	documents.SettleNow(issue.PrimaryArtifactID)
	awaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, blockID, question)
	return issue.Key, issue.PrimaryArtifactID, blockAskID(t, handler, issue.Key, blockID)
}

// contentWriteFixture is a server with the safe delete's test hooks, whose document store fails
// the load a rebuild needs to fail (invalidLoadOnceStore), and the documents of every route of
// caller content: an issue's spec holding a decision block's ask, an issue's notes and a project's
// notes, each with the count of deletes it stands at.
type contentWriteFixture struct {
	t                   *testing.T
	handler             http.Handler
	database            *store.Store
	deps                Deps
	broken              *invalidLoadOnceStore
	issue, askID        string
	spec                string
	notes, projectNotes model.Artifact
	counts              map[string]int64
	written             int
	committed           openAPIDocumentForTest
}

func newContentWriteFixture(t *testing.T) *contentWriteFixture {
	t.Helper()
	handler, database, deps, broken := newBrokenTestHookServer(t)
	const askBlock = ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one?\n:::\n"
	issue, spec, askID := seedBlockAskNow(t, handler, deps, "Writes at a count of deletes", "a1", askBlock, "Which one?")
	f := &contentWriteFixture{
		t: t, handler: handler, database: database, deps: deps, broken: broken, issue: issue, askID: askID,
		spec:         spec,
		notes:        createIssueDocument(t, handler, issue, "notes.md", "Notes.\n"),
		projectNotes: uploadDocument(t, handler, "/api/v1/projects/TEST", "project-notes.md", "Project notes.\n").Artifact,
	}
	f.counts = map[string]int64{f.spec: 0, f.notes.ID: 0, f.projectNotes.ID: 0}
	if err := json.Unmarshal(committedOpenAPIOf(t, apiV2), &f.committed); err != nil {
		t.Fatalf("read the committed /api/v2 document: %v", err)
	}
	return f
}

// words is a phrase no other write of the test sends, which a stored write leaves in the text.
func (f *contentWriteFixture) words() string {
	f.written++
	return fmt.Sprintf("Wrote w%03d", f.written)
}

// contentWriteRoute is one route of caller content: the document it writes, the status a stored
// write answers, its /api/v2 operation whose x-refusal-codes name both 409s ("" at /api/v1), and its
// request for a write of words made at count (nil names no count).
type contentWriteRoute struct {
	name, operation, method string
	document                string
	stored                  int
	rebuild                 bool
	path                    string
	body                    func(words string) map[string]any
}

func (f *contentWriteFixture) routes() []contentWriteRoute {
	insert := func(words string) map[string]any {
		return map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": words + "."}}}
	}
	upload := func(name, prefix string) func(string) map[string]any {
		return func(words string) map[string]any {
			return map[string]any{"name": name, "content": prefix + " " + words + ".\n"}
		}
	}
	rebuild := func(words string) map[string]any { return map[string]any{"markdown": "Notes. " + words + ".\n"} }
	reword := func(words string) map[string]any { return map[string]any{"question": "Which one, " + words + "?"} }
	notes, project := f.notes, f.projectNotes
	return []contentWriteRoute{
		{name: "an edit batch at /api/v1", method: http.MethodPost, document: f.spec, stored: http.StatusOK,
			path: "/api/v1/artifacts/" + f.spec + "/edits", body: insert},
		{name: "an edit batch at /api/v2", method: http.MethodPost, document: f.spec, stored: http.StatusOK,
			operation: "/api/v2/artifacts/{id}/edits", path: "/api/v2/artifacts/" + f.spec + "/edits", body: insert},
		{name: "an edit batch by an issue document's slug", method: http.MethodPost, document: notes.ID, stored: http.StatusOK,
			path: "/api/v1/issues/" + f.issue + "/artifacts/" + notes.Slug + "/edits", body: insert},
		{name: "an edit batch by a project document's slug", method: http.MethodPost, document: project.ID, stored: http.StatusOK,
			path: "/api/v1/projects/TEST/artifacts/" + project.Slug + "/edits", body: insert},
		{name: "an upload over an issue document at /api/v1", method: http.MethodPost, document: notes.ID, stored: http.StatusCreated,
			path: "/api/v1/issues/" + f.issue + "/artifacts", body: upload("notes.md", "Notes.")},
		{name: "an upload over an issue document at /api/v2", method: http.MethodPost, document: notes.ID, stored: http.StatusCreated,
			operation: "/api/v2/issues/{key}/artifacts", path: "/api/v2/issues/" + f.issue + "/artifacts", body: upload("notes.md", "Notes.")},
		{name: "an upload over a project document at /api/v1", method: http.MethodPost, document: project.ID, stored: http.StatusCreated,
			path: "/api/v1/projects/TEST/artifacts", body: upload("project-notes.md", "Project notes.")},
		{name: "an upload over a project document at /api/v2", method: http.MethodPost, document: project.ID, stored: http.StatusCreated,
			operation: "/api/v2/projects/{key}/artifacts", path: "/api/v2/projects/TEST/artifacts", body: upload("project-notes.md", "Project notes.")},
		{name: "a rebuild from markdown at /api/v1", method: http.MethodPost, document: notes.ID, stored: http.StatusOK, rebuild: true,
			path: "/api/v1/artifacts/" + notes.ID + "/rebuild", body: rebuild},
		{name: "a rebuild from markdown at /api/v2", method: http.MethodPost, document: notes.ID, stored: http.StatusOK, rebuild: true,
			operation: "/api/v2/artifacts/{id}/rebuilds", path: "/api/v2/artifacts/" + notes.ID + "/rebuilds", body: rebuild},
		{name: "a decision block's reword at /api/v1", method: http.MethodPatch, document: f.spec, stored: http.StatusOK,
			path: "/api/v1/asks/" + f.askID, body: reword},
		{name: "a decision block's reword at /api/v2", method: http.MethodPatch, document: f.spec, stored: http.StatusOK,
			operation: "/api/v2/asks/{id}", path: "/api/v2/asks/" + f.askID, body: reword},
	}
}

// request is route's write of words from caller, made at count (nil names none). A rebuild's
// request arms the one failed load that makes its document need one.
func (f *contentWriteFixture) request(route contentWriteRoute, caller staleContentCaller, words string, count *int64) *http.Request {
	f.t.Helper()
	body := route.body(words)
	if count != nil {
		body["delete_count"] = *count
	}
	if route.rebuild {
		f.broken.failNextLoad(route.document)
	}
	return newPageRequest(f.t, route.method, route.path, body, caller.build, caller.capable)
}

func (f *contentWriteFixture) send(route contentWriteRoute, caller staleContentCaller, words string, count *int64) *httptest.ResponseRecorder {
	f.t.Helper()
	response := httptest.NewRecorder()
	f.handler.ServeHTTP(response, f.request(route, caller, words, count))
	return response
}

// text is the document's text as a room loaded from Postgres holds it: the document's rooms are
// evicted first, so the read cannot answer a room that holds what the store does not.
func (f *contentWriteFixture) text(document string) string {
	f.t.Helper()
	if err := f.deps.Docs.Evict(context.Background(), document); err != nil {
		f.t.Fatalf("evict %s's room: %v", document, err)
	}
	read := dispatchRequest(f.t, f.handler, http.MethodGet, "/api/v1/artifacts/"+document+"/text", nil, "alice")
	if read.Code != http.StatusOK {
		f.t.Fatalf("read %s's text: %d %s", document, read.Code, read.Body.String())
	}
	return decodeBody[artifactText](f.t, read).Markdown
}

// newestVersion is the markdown of the document's newest version.
func (f *contentWriteFixture) newestVersion(document string) string {
	f.t.Helper()
	return newestVersionMarkdown(f.t, f.database, document)
}

// newestVersionMarkdown is the markdown of the newest version database holds of document.
func newestVersionMarkdown(t *testing.T, database *store.Store, document string) string {
	t.Helper()
	var markdown string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(markdown, '') from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, document).Scan(&markdown); err != nil {
		t.Fatalf("read %s's newest version: %v", document, err)
	}
	return markdown
}

// requireStored fails unless response stored route's write of words: its success status, an
// update the document's history did not hold before, and the words in the text.
func (f *contentWriteFixture) requireStored(what string, route contentWriteRoute, before pageWriteState, response *httptest.ResponseRecorder, words string) {
	f.t.Helper()
	if response.Code != route.stored {
		f.t.Fatalf("%s: %s answered %d %s, want %d", what, route.name, response.Code, response.Body.String(), route.stored)
	}
	if after := readPageWriteState(f.t, f.database, route.document); after == before {
		f.t.Fatalf("%s: %s left the document's history at %+v, want the write stored", what, route.name, after)
	}
	if text := f.text(route.document); !strings.Contains(text, words) {
		f.t.Fatalf("%s: after %s the document reads %q, want %q in it", what, route.name, text, words)
	}
}

// requireRefused fails unless nothing of route's write of words from caller is in doc_updates, in
// a room loaded from Postgres, or in the newest version, and response refused it with the 409 that
// caller is told. What was stored is read first, so a write a check let through fails on it.
func (f *contentWriteFixture) requireRefused(what string, route contentWriteRoute, caller staleContentCaller, before pageWriteState, response *httptest.ResponseRecorder, words string) {
	f.t.Helper()
	if after := readPageWriteState(f.t, f.database, route.document); after != before {
		f.t.Fatalf("%s: %s from %s answered %d and left the document's history at %+v, want %+v as it stood: nothing of the write is in doc_updates",
			what, route.name, caller.name, response.Code, after, before)
	}
	if text := f.text(route.document); strings.Contains(text, words) {
		f.t.Fatalf("%s: a room loaded from Postgres after %s from %s reads %q, holding the write", what, route.name, caller.name, text)
	}
	if version := f.newestVersion(route.document); strings.Contains(version, words) {
		f.t.Fatalf("%s: the newest version after %s from %s holds the write: %q", what, route.name, caller.name, version)
	}
	if code, text := refusalOf(f.t, response); response.Code != http.StatusConflict || code != caller.code || text != caller.words {
		f.t.Fatalf("%s: %s from %s answered %d %s, want 409 %s with the words its caller shows",
			what, route.name, caller.name, response.Code, response.Body.String(), caller.code)
	}
}

// restore marks every document deleted and restores it, raising each count by one.
func (f *contentWriteFixture) restore(documents ...string) {
	f.t.Helper()
	for _, document := range documents {
		f.counts[document]++
		markDeletedAndRestored(f.t, f.handler, f.database, document, f.counts[document])
	}
}

// Every write of a caller's content names the count of deletes it was made at, delete_count, on
// every route that stores one (each declared WritesContent: the edit batches, the uploads over a
// document, the rebuilds from markdown and a decision block's reword), from each caller: a page
// with the capability, a request that names no page build (the command line's form) and a page
// build without the capability. A write that names no count is made at 0: stored at count 0,
// refused at count 1. Stale - made at 0, sent once a delete and a restore (the safe delete's hook)
// raised the count to 1 - is refused 409 DOCUMENT_DELETED_SINCE_READ to the first two and 409
// EARLIER_PAGE_REFUSED to the earlier page, and nothing of it is in doc_updates, in a room loaded
// from Postgres, or in the newest version; each /api/v2 operation lists both codes. Current - made
// at 1 - is stored. Race: a write paused once its request is read, while a delete and a restore
// commit, is refused when it goes on and stores nothing, since its transaction reads the count
// under the lock the delete takes. An accepted suggestion applies text the server already holds,
// so a suggestion made at 0 is accepted at 1 by each caller and stored.
func TestEveryContentWriteNamesItsDeleteCount(t *testing.T) {
	t.Parallel()
	f := newContentWriteFixture(t)
	count := func(n int64) *int64 { return &n }
	// Lines of the spec each caller's accepted suggestion replaces, written at count 0 with the
	// suggestions themselves.
	clauses := []string{"Alpha clause", "Beta clause", "Gamma clause"}
	for _, clause := range clauses {
		if written := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/artifacts/"+f.spec+"/edits", map[string]any{
			"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": clause + "."}},
		}, "alice"); written.Code != http.StatusOK {
			t.Fatalf("write %q into the spec: %d %s", clause, written.Code, written.Body.String())
		}
	}
	suggestions := make([]string, len(clauses))
	for index, clause := range clauses {
		created := sessionRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments", map[string]any{
			"body": "suggested", "anchor": map[string]any{"artifact": "spec", "quote": clause},
			"suggestion": map[string]string{"replace_with": clause + " accepted"}, "actor": sessionActor(),
		})
		if created.Code != http.StatusCreated {
			t.Fatalf("suggest a replacement of %q: status=%d body=%s", clause, created.Code, created.Body.String())
		}
		suggestions[index] = decodeBody[model.Comment](t, created).ID
	}

	routes := f.routes()
	for _, route := range routes {
		for _, caller := range staleContentCallers {
			for _, made := range []*int64{nil, count(0)} {
				what := "made at 0 naming the count"
				if made == nil {
					what = "naming no count at count 0"
				}
				words, before := f.words(), readPageWriteState(t, f.database, route.document)
				f.requireStored(what+" from "+caller.name, route, before, f.send(route, caller, words, made), words)
			}
		}
	}

	f.restore(f.spec, f.notes.ID, f.projectNotes.ID)
	for _, route := range routes {
		for _, caller := range staleContentCallers {
			for _, made := range []*int64{count(0), nil} {
				what := "stale, made at 0"
				if made == nil {
					what = "naming no count at count 1"
				}
				words, before := f.words(), readPageWriteState(t, f.database, route.document)
				f.requireRefused(what, route, caller, before, f.send(route, caller, words, made), words)
			}
			words, before := f.words(), readPageWriteState(t, f.database, route.document)
			f.requireStored("current, made at 1 from "+caller.name, route, before, f.send(route, caller, words, count(f.counts[route.document])), words)
		}
		if route.operation != "" {
			for _, code := range []string{"DOCUMENT_DELETED_SINCE_READ", "EARLIER_PAGE_REFUSED"} {
				if listed := f.committed.Paths[route.operation][strings.ToLower(route.method)].RefusalCodes[code]; listed != float64(http.StatusConflict) {
					t.Errorf("%s %s lists %s at %v in its x-refusal-codes, want 409", route.method, route.operation, code, listed)
				}
			}
		}
	}

	capable := staleContentCallers[0]
	for _, route := range routes {
		pause := "/api/v1/artifacts/" + route.document + "/_test/write-pauses/after-read"
		if armed := dispatchRequest(t, f.handler, http.MethodPut, pause, nil, "alice"); armed.Code != http.StatusNoContent {
			t.Fatalf("arm the write pause of %s: %d %s", route.name, armed.Code, armed.Body.String())
		}
		words, before := f.words(), readPageWriteState(t, f.database, route.document)
		request := f.request(route, capable, words, count(f.counts[route.document]))
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			response := httptest.NewRecorder()
			f.handler.ServeHTTP(response, request)
			answered <- response
		}()
		if parked := dispatchRequest(t, f.handler, http.MethodGet, pause+"?wait=20s", nil, "alice"); parked.Code != http.StatusOK || !decodeBody[writePauseState](t, parked).Parked {
			t.Fatalf("%s did not park at after-read: %d %s", route.name, parked.Code, parked.Body.String())
		}
		f.restore(route.document)
		if released := dispatchRequest(t, f.handler, http.MethodDelete, pause, nil, "alice"); released.Code != http.StatusOK {
			t.Fatalf("release the write pause of %s: %d %s", route.name, released.Code, released.Body.String())
		}
		f.requireRefused("race, made at the count before a delete and a restore that committed while it waited", route, capable, before,
			testwait.Receive(t, "the paused "+route.name, answered), words)
	}

	for index, caller := range staleContentCallers {
		method, path, body := http.MethodPost, "/api/v1/comments/"+suggestions[index]+"/accept", any(map[string]any{})
		if caller.build == "" {
			method, path, body = http.MethodPut, "/api/v2/comments/"+suggestions[index]+"/state", map[string]string{"state": "accepted"}
		}
		before := readPageWriteState(t, f.database, f.spec)
		if accepted := pageRequest(t, f.handler, method, path, body, caller.build, caller.capable); accepted.Code != http.StatusOK {
			t.Fatalf("the accept from %s of a suggestion made at count 0 answered %d %s, want 200", caller.name, accepted.Code, accepted.Body.String())
		}
		if after := readPageWriteState(t, f.database, f.spec); after == before {
			t.Fatalf("the accept from %s left the spec's history at %+v, want it stored", caller.name, after)
		}
		if text := f.text(f.spec); !strings.Contains(text, clauses[index]+" accepted") {
			t.Fatalf("after the accept from %s the spec reads %q, want the accepted text", caller.name, text)
		}
	}
}

// A write of a caller's content whose document a delete marks while the write waits after its
// first read (docs.WritePauseAfterRead) meets a document still deleted: every route of caller
// content answers 410 ARTIFACT_DELETED, as it answers a write sent after the delete, from every
// caller, and not the 409 its count's check would answer, since the count the write names is below
// the one the delete raised. Nothing of the write is in doc_updates, in a room loaded from Postgres
// once the document is restored, or in the newest version. The delete takes the document owner's
// lock (writeDeleteMarkHook), so each route reads the mark under the lock it writes under, before
// the count's check.
func TestAWriteWhoseDocumentIsDeletedWhileItWaitsIsToldItIsDeleted(t *testing.T) {
	t.Parallel()
	f := newContentWriteFixture(t)
	for _, route := range f.routes() {
		for _, caller := range staleContentCallers {
			pause := "/api/v1/artifacts/" + route.document + "/_test/write-pauses/after-read"
			if armed := dispatchRequest(t, f.handler, http.MethodPut, pause, nil, "alice"); armed.Code != http.StatusNoContent {
				t.Fatalf("arm the write pause of %s: %d %s", route.name, armed.Code, armed.Body.String())
			}
			current := f.counts[route.document]
			words, before := f.words(), readPageWriteState(t, f.database, route.document)
			request := f.request(route, caller, words, &current)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				response := httptest.NewRecorder()
				f.handler.ServeHTTP(response, request)
				answered <- response
			}()
			if parked := dispatchRequest(t, f.handler, http.MethodGet, pause+"?wait=20s", nil, "alice"); parked.Code != http.StatusOK || !decodeBody[writePauseState](t, parked).Parked {
				t.Fatalf("%s from %s did not park at after-read: %d %s", route.name, caller.name, parked.Code, parked.Body.String())
			}
			writeDeleteMark(t, f.handler, route.document, "mark")
			if released := dispatchRequest(t, f.handler, http.MethodDelete, pause, nil, "alice"); released.Code != http.StatusOK {
				t.Fatalf("release the write pause of %s: %d %s", route.name, released.Code, released.Body.String())
			}
			response := testwait.Receive(t, "the paused "+route.name, answered)
			after := readPageWriteState(t, f.database, route.document)
			writeDeleteMark(t, f.handler, route.document, "clear")
			f.counts[route.document]++
			if after != before {
				t.Fatalf("%s from %s answered %d and left the document's history at %+v, want %+v as it stood: nothing of the write is in doc_updates",
					route.name, caller.name, response.Code, after, before)
			}
			if text := f.text(route.document); strings.Contains(text, words) {
				t.Fatalf("a room loaded from Postgres after %s from %s reads %q, holding the write", route.name, caller.name, text)
			}
			if version := f.newestVersion(route.document); strings.Contains(version, words) {
				t.Fatalf("the newest version after %s from %s holds the write: %q", route.name, caller.name, version)
			}
			if code, _ := refusalOf(t, response); response.Code != http.StatusGone || code != "ARTIFACT_DELETED" {
				t.Errorf("%s made at %d from %s, whose document a delete marked while it waited, answered %d %s, want 410 ARTIFACT_DELETED",
					route.name, current, caller.name, response.Code, response.Body.String())
			}
		}
	}
}

// A write paused after its request is read holds nothing another write waits on, as the pause's
// purpose says (docs.WritePauseAfterRead): while a guarded edit is parked there, a second guarded
// edit of the same document takes the document's conditional-edit turn and is stored. The parked
// edit, released, then meets a document its token no longer matches.
func TestAPausedGuardedEditHoldsNoTurnOfItsDocument(t *testing.T) {
	t.Parallel()
	handler, _, _, _ := newBrokenTestHookServer(t)
	issue := createArtifactIssue(t, handler)
	document := createIssueDocument(t, handler, issue.Key, "notes.md", "Notes.\n")
	read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document.ID+"/text", nil, "alice")
	token := decodeBody[artifactText](t, read).Token
	guarded := func(words string) *http.Request {
		return newDispatchRequest(t, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/edits", map[string]any{
			"ops":          []map[string]string{{"op": "insert", "after": "end", "markdown": words}},
			"precondition": map[string]string{"document": token},
		}, "alice")
	}
	serve := func(request *http.Request) <-chan *httptest.ResponseRecorder {
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			answered <- response
		}()
		return answered
	}
	pause := "/api/v1/artifacts/" + document.ID + "/_test/write-pauses/after-read"
	if armed := dispatchRequest(t, handler, http.MethodPut, pause, nil, "alice"); armed.Code != http.StatusNoContent {
		t.Fatalf("arm the write pause: %d %s", armed.Code, armed.Body.String())
	}
	first := serve(guarded("The parked edit."))
	if parked := dispatchRequest(t, handler, http.MethodGet, pause+"?wait=20s", nil, "alice"); parked.Code != http.StatusOK || !decodeBody[writePauseState](t, parked).Parked {
		t.Fatalf("the first guarded edit did not park: %d %s", parked.Code, parked.Body.String())
	}
	// The first edit is released only after the second answers, so a second edit that waited on the
	// first's conditional-edit turn would never answer.
	if second := testwait.Receive(t, "the second guarded edit, beside the parked one", serve(guarded("The edit beside it."))); second.Code != http.StatusOK {
		t.Fatalf("the second guarded edit answered %d %s, want 200", second.Code, second.Body.String())
	}
	if released := dispatchRequest(t, handler, http.MethodDelete, pause, nil, "alice"); released.Code != http.StatusOK {
		t.Fatalf("release the write pause: %d %s", released.Code, released.Body.String())
	}
	if code, _ := refusalOf(t, testwait.Receive(t, "the released guarded edit", first)); code != "PRECONDITION_FAILED" {
		t.Fatalf("the released guarded edit answered %s, want PRECONDITION_FAILED: its token is the one the second edit changed", code)
	}
}

// The count of deletes rides beside the client's precondition and changes no check of it: an
// upload that names the document's token and its count is checked by the token and stored, as is
// a file's upload that names a count and no token (the file is checked by no token, and its
// version holds no document text the count could judge); and an edit whose precondition names
// neither token is refused 400 INVALID_PRECONDITION with or without a count, never applied as an
// edit no token guards.
func TestTheCountRidesBesideThePreconditionAndChangesNoCheckOfIt(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
	issue := createArtifactIssue(t, handler)
	document := createIssueDocument(t, handler, issue.Key, "notes.md", "Notes.\n")
	markDeletedAndRestored(t, handler, database, document.ID, 1)

	read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document.ID+"/text", nil, "alice")
	token := decodeBody[artifactText](t, read).Token
	guarded := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "notes.md", "content": "Notes, guarded.\n", "precondition": map[string]string{"document": token}, "delete_count": 1,
	}, "alice")
	if guarded.Code != http.StatusCreated {
		t.Fatalf("an upload naming the document's token and its count answered %d %s, want 201", guarded.Code, guarded.Body.String())
	}

	target := "/api/v1/issues/" + issue.Key + "/artifacts"
	first := multipartRequest(t, handler, target, map[string]string{"name": "data.bin"}, "data.bin", "application/octet-stream", []byte{1, 2, 3}, "alice")
	if first.Code != http.StatusCreated {
		t.Fatalf("the file's first upload answered %d %s, want 201", first.Code, first.Body.String())
	}
	replaced := multipartRequest(t, handler, target, map[string]string{"name": "data.bin", "delete_count": "1"}, "data.bin", "application/octet-stream", []byte{4, 5, 6}, "alice")
	if replaced.Code != http.StatusCreated {
		t.Fatalf("a file's upload naming a count and no token answered %d %s, want 201: the count is no token of the file", replaced.Code, replaced.Body.String())
	}

	// The edit naming the document's own count comes first: the count alone cannot refuse it, so
	// only the refusal of a precondition naming neither token stands between it and the document.
	before := readPageWriteState(t, database, document.ID)
	for _, body := range []map[string]any{
		{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "Unguarded, with the count."}}, "precondition": map[string]any{}, "delete_count": 1},
		{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "Unguarded, no count."}}, "precondition": map[string]any{}},
	} {
		edited := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/edits", body, "alice")
		if code, _ := refusalOf(t, edited); edited.Code != http.StatusBadRequest || code != "INVALID_PRECONDITION" {
			t.Fatalf("an edit whose precondition names neither token, %v, answered %d %s, want 400 INVALID_PRECONDITION", body, edited.Code, edited.Body.String())
		}
	}
	if after := readPageWriteState(t, database, document.ID); after != before {
		t.Fatalf("the refused edits left the document at %+v, want %+v as it stood", after, before)
	}
}

// A document whose stored tree is outside the Proof schema has no text to read, and its text read
// answers 409 DOC_SCHEMA; the only way to repair it is an upload of its whole text, which names the
// count of deletes it was made at, as every write of a caller's content does. So the refusal
// carries the document's count, as the text read does for every other document: the repair of a
// document deleted and restored names the count it read there and is stored, and one that names
// none is made at 0 and refused 409 DOCUMENT_DELETED_SINCE_READ, storing nothing.
func TestARepairOfARestoredDocumentOutsideTheSchemaNamesTheCountItsReadAnswers(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
	issue := createArtifactIssue(t, handler)
	document := createIssueDocument(t, handler, issue.Key, "notes.md", "Notes.\n")
	markDeletedAndRestored(t, handler, database, document.ID, 1)
	seeded := readPageWriteState(t, database, document.ID)
	if broken := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/_test/outside-schema", nil, "alice"); broken.Code != http.StatusNoContent {
		t.Fatalf("put the document outside the schema: %d %s", broken.Code, broken.Body.String())
	}
	// The hook's write reaches doc_updates after its answer, so the refused repair is measured
	// against the history that holds it.
	pollUntil(t, 20*time.Second, "the write that put the document outside the schema stored", func() bool {
		return readPageWriteState(t, database, document.ID).updates > seeded.updates
	})

	read := pageRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document.ID+"/text", nil, currentPageBuild, true)
	refused := decodeBody[outsideSchemaText](t, read)
	if read.Code != http.StatusConflict || refused.Code != "DOC_SCHEMA" || refused.DeleteCount == nil || *refused.DeleteCount != 1 {
		t.Fatalf("the text read of the document outside the schema answered %d %s, want 409 DOC_SCHEMA naming delete_count 1",
			read.Code, read.Body.String())
	}

	upload := func(body map[string]any) (int, string) {
		t.Helper()
		answered := pageRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", body, currentPageBuild, true)
		code, _ := refusalOf(t, answered)
		return answered.Code, code
	}
	before := readPageWriteState(t, database, document.ID)
	if status, code := upload(map[string]any{"name": "notes.md", "content": "Notes, repaired with no count.\n"}); status != http.StatusConflict || code != "DOCUMENT_DELETED_SINCE_READ" {
		t.Fatalf("the repair naming no count answered %d %s, want 409 DOCUMENT_DELETED_SINCE_READ", status, code)
	}
	if after := readPageWriteState(t, database, document.ID); after != before {
		t.Fatalf("the refused repair left the document at %+v, want %+v as it stood", after, before)
	}
	if status, code := upload(map[string]any{"name": "notes.md", "content": "Notes, repaired.\n", "delete_count": *refused.DeleteCount}); status != http.StatusCreated {
		t.Fatalf("the repair naming the count its read answered answered %d %s, want 201", status, code)
	}
	repaired := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document.ID+"/text", nil, "alice")
	if text := decodeBody[artifactText](t, repaired); repaired.Code != http.StatusOK || text.Markdown != "Notes, repaired.\n" {
		t.Fatalf("after the repair the text read answered %d %s, want the repaired text", repaired.Code, repaired.Body.String())
	}
}

// A Rewrite is Dispatch's write, made from the decision block as it stands, so its detached run
// names the count of deletes its own transaction reads: the Rewrite of a decision block in a
// document deleted and restored (the safe delete's hook) is stored, and the route's own request,
// which answers 202 and writes nothing, reaches none of the document service's content writes.
func TestARewriteOfARestoredDocumentsAskStores(t *testing.T) {
	t.Parallel()
	rig := newRewriteRigWith(t, []string{"steer"}, rewriteRigOptions{testHooks: true})
	id := rig.uploadBlock(rewriteDocument("Wait."))
	document, _ := rig.blockDocument(id)
	markDeletedAndRestored(t, rig.handler, rig.database, document, 1)
	const route = "POST /api/v1/asks/{id}/rewrites"
	before := contentWritesUnder(route, document)
	rig.rewrite(id)
	if reason := rig.waitRewrite(id, model.RewriteRewritten); reason != "" {
		t.Fatalf("the rewrite of the restored document's ask ended with %q", reason)
	}
	pollUntil(t, 20*time.Second, "a version of the restored document holding the rewrite", func() bool {
		return strings.Contains(newestVersionMarkdown(t, rig.database, document), "ship it today or wait for a fix")
	})
	if after := contentWritesUnder(route, document); after != before {
		t.Errorf("%s's own request reached %d content writes of the document service, want none", route, after-before)
	}
}
