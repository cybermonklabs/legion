package api

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ownerlessThread is a thread of two comments that have no issue and no document, post and reply,
// beside two comments that read as before: kept, a comment on issue with keptReply under it, and
// documentComment, a comment on the project document document. No route of this build writes a
// comment with no owner, and comments_one_owner forbids one, so the fixture writes post and reply on
// issue, drops the constraint in its own database and takes their issue from them by SQL. post's
// body runs past the cut the event log makes of a body (model.EventBody), and its last block,
// tailBlock, stands wholly past the cut and cites kept, issue and document; an edit left its first
// draft in its history. kept was edited too, so its history holds its own first draft. citer, a
// comment on another issue, cites issue and document as the post does, and reads as before.
type ownerlessThread struct {
	handler         http.Handler
	database        *store.Store
	issue           string
	post, reply     string
	kept, keptReply string
	document        string
	documentID      string
	documentComment string
	documentRef     string
	citer           string
	tailBlock       string
}

// Every text of the ownerless thread holds one of these words, and no other text of the fixture
// does: an answer that holds none of them gives no text of the thread.
var ownerlessWords = []string{"of the direct post", "in the direct conversation"}

// keptText is a text of kept that every read of it gives.
const keptText = "A comment on the issue."

func newOwnerlessThread(t *testing.T) ownerlessThread {
	t.Helper()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "Comments with no owner", "before")
	thread := ownerlessThread{handler: handler, database: database, issue: issue.Key}

	thread.kept = createThreadComment(t, handler, issue.Key, map[string]any{"body": "First draft of the kept comment."}, "alice").ID
	requireEdit(t, "edit kept", editCommentAs(t, handler, thread.kept, keptText+"\n\nIts second block.", nil, nil))
	thread.keptReply = createThreadComment(t, handler, issue.Key, map[string]any{"body": "A reply on the issue.", "reply_to": thread.kept}, "alice").ID

	document := createProjectDocument(t, handler, "TEST", "Design notes", "# Design notes\n")
	thread.document, thread.documentID = "dispatch://TEST/artifact/"+document.Slug, document.ID
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments",
		map[string]any{"body": "A comment on the project document."}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("comment on the project document: status=%d body=%s", created.Code, created.Body.String())
	}
	thread.documentComment = decodeBody[model.Comment](t, created).ID
	thread.documentRef = thread.document + "/comment/" + thread.documentComment
	citing := createInteractionIssue(t, handler, "CITE", "An issue that cites", "before")
	thread.citer = createThreadComment(t, handler, citing.Key, map[string]any{
		"body": "Cites dispatch://" + issue.Key + " and " + thread.document + ".",
	}, "alice").ID

	thread.post = createThreadComment(t, handler, issue.Key, map[string]any{"body": "First draft of the direct post."}, "alice").ID
	body := ownerlessBody(t, "Tail of the direct post, past the cut, citing dispatch://"+issue.Key+"/comment/"+thread.kept+
		", dispatch://"+issue.Key+" and "+thread.document+".")
	requireEdit(t, "edit the post", editCommentAs(t, handler, thread.post, body, nil, nil))
	thread.reply = createThreadComment(t, handler, issue.Key, map[string]any{"body": "Reply in the direct conversation.", "reply_to": thread.post}, "alice").ID

	if err := database.Pool.QueryRow(context.Background(), `
		select block_id from comment_blocks where comment_id = $1 and position is not null order by position desc limit 1
	`, thread.post).Scan(&thread.tailBlock); err != nil {
		t.Fatalf("read the post's last block: %v", err)
	}
	seedExec(t, database, "the drop of comments_one_owner", `alter table comments drop constraint comments_one_owner`)
	seedExec(t, database, "the post and its reply with no owner",
		`update comments set issue_key = null, artifact_id = null where id = any($1::uuid[])`, []string{thread.post, thread.reply})
	return thread
}

// ownerlessBody is a post's body that runs past the cut the event log makes of a body
// (model.EventBody), in paragraphs each under the block limit, and ends in tail, which stands
// wholly past the cut.
func ownerlessBody(t *testing.T, tail string) string {
	t.Helper()
	paragraphs := []string{"Head of the direct post."}
	filler := strings.TrimSpace(strings.Repeat("Filler of the direct post. ", 40))
	for len(strings.Join(paragraphs, "\n\n")) <= contracts.DispatchEventBodyMax {
		paragraphs = append(paragraphs, filler)
	}
	body := strings.Join(append(paragraphs, tail), "\n\n")
	if head, cut := model.EventBody(body); !cut || strings.Contains(head, tail) {
		t.Fatalf("the post's event body is cut %v and holds its tail %v: want its tail wholly past the cut", cut, strings.Contains(head, tail))
	}
	return body
}

// ref is the reference of the comment id on the fixture's issue, with suffix after it.
func (thread ownerlessThread) ref(id, suffix string) string {
	return "dispatch://" + thread.issue + "/comment/" + id + suffix
}

// ownerlessReaders are the credentials each read is made with: a person's, which holds the person
// scope, and an agent's bearer token.
var ownerlessReaders = []struct {
	name    string
	request func(*http.Request)
}{
	{"a person", func(request *http.Request) { request.Header.Set("X-Dispatch-User", "alice") }},
	{"an agent", func(request *http.Request) { request.Header.Set("Authorization", "Bearer agent-token") }},
}

// sendAs is method path as caller, with body as JSON where it is not nil, asking for display trees,
// so an answer that gives a text gives its tree too.
func sendAs(handler http.Handler, method, path string, body any, caller func(*http.Request)) *httptest.ResponseRecorder {
	var content *strings.Reader
	if body == nil {
		content = strings.NewReader("")
	} else {
		data, _ := json.Marshal(body)
		content = strings.NewReader(string(data))
	}
	request := httptest.NewRequest(method, path, content)
	caller(request)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(displayTreesHeader, "1")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// readAs is GET path as reader (sendAs).
func readAs(handler http.Handler, path string, reader func(*http.Request)) *httptest.ResponseRecorder {
	return sendAs(handler, http.MethodGet, path, nil, reader)
}

// requireNoOwnerlessText fails where answer holds a text of the ownerless thread.
func requireNoOwnerlessText(t *testing.T, step string, answer *httptest.ResponseRecorder) {
	t.Helper()
	for _, word := range ownerlessWords {
		if strings.Contains(answer.Body.String(), word) {
			t.Fatalf("%s: status=%d, and the answer holds %q: %s", step, answer.Code, word, answer.Body.String())
		}
	}
}

// requireOwnerlessRefused fails unless answer is status with code and holds no text of the
// ownerless thread.
func requireOwnerlessRefused(t *testing.T, step string, answer *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	requireNoOwnerlessText(t, step, answer)
	if got := decodeBody[refusedAnswer](t, answer); answer.Code != status || got.Code != code {
		t.Fatalf("%s: status=%d body=%s, want %d %s", step, answer.Code, answer.Body.String(), status, code)
	}
}

// ownerlessTourThread is a thread of two comments with no issue and no document on the route
// tour's server, as newOwnerlessThread makes one: post, which mentions the tour's recipient
// session, runs past the event log's cut and was edited once, and reply, a reply to it.
func ownerlessTourThread(t *testing.T, tour *routeTour) (post, reply string) {
	t.Helper()
	issue := tour.issue(t)
	created := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "First draft of the direct post.", "mentions": []map[string]any{{"target": "session:" + tourRecipient}}, "delivery": "btw",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the post: %d %s", created.Code, created.Body.String())
	}
	post = decodeBody[model.Comment](t, created).ID
	settledCommentDeliveries(t, tour.database, post)
	body := ownerlessBody(t, "Tail of the direct post.")
	requireEdit(t, "edit the post", editCommentAs(t, tour.handler, post, body, nil, nil))
	reply = createThreadComment(t, tour.handler, issue.Key, map[string]any{"body": "Reply in the direct conversation.", "reply_to": post}, "alice").ID
	seedExec(t, tour.database, "the drop of comments_one_owner", `alter table comments drop constraint comments_one_owner`)
	seedExec(t, tour.database, "the post and its reply with no owner",
		`update comments set issue_key = null, artifact_id = null where id = any($1::uuid[])`, []string{post, reply})
	return post, reply
}

// brokerSession is a broker-issued token of the tour's recipient session, acting for the broker's
// test person and naming projects, none where projects is empty, presented under its own key.
func brokerSession(t *testing.T, tour *routeTour, token string, projects []string) tourCaller {
	t.Helper()
	caller := newBrokerCaller(t)
	answer := liveNamedToken(caller.jkt)
	answer.Session, answer.Projects = tourRecipient, projects
	tour.brokerTokens.Says(token, answer)
	return tourCaller{Token: token, Broker: caller}
}

// ownerlessV1Requests are the requests the walk sends each /api/v1 route of a comment that no row of
// /api/v2 declares, each made on an issue comment the request answers 2xx for: a route file's own,
// which the route tour does not walk.
func ownerlessV1Requests() map[string]func(*testing.T, *routeTour) tourRequest {
	alice := tourPerson("alice")
	on := func(object func(*testing.T, *routeTour) string, body any, as tourCaller) func(*testing.T, *routeTour) tourRequest {
		return func(t *testing.T, tour *routeTour) tourRequest {
			return tourRequest{Path: map[string]string{"id": object(t, tour), "session_id": tourRecipient}, Body: body, As: as}
		}
	}
	comment := func(t *testing.T, tour *routeTour) string { return tour.comment(t, tour.issue(t)) }
	mentioned := func(t *testing.T, tour *routeTour) string { return tour.mentionedComment(t, tour.issue(t)) }
	return map[string]func(*testing.T, *routeTour) tourRequest{
		"GET /api/v1/comments/{id}":    on(comment, nil, alice),
		"PATCH /api/v1/comments/{id}":  on(comment, map[string]any{"body": "A toured comment, edited."}, alice),
		"DELETE /api/v1/comments/{id}": on(comment, nil, alice),
		"POST /api/v1/comments/{id}/accept": on(func(t *testing.T, tour *routeTour) string {
			return tour.suggestion(t, tour.issue(t), true)
		}, map[string]any{}, alice),
		"POST /api/v1/comments/{id}/reject": on(func(t *testing.T, tour *routeTour) string {
			return tour.suggestion(t, tour.issue(t), false)
		}, map[string]any{}, alice),
		"POST /api/v1/comments/{id}/reopen": on(func(t *testing.T, tour *routeTour) string {
			return tour.resolvedComment(t, tour.issue(t))
		}, map[string]any{}, alice),
		"POST /api/v1/comments/{id}/resolve": on(comment, map[string]any{}, alice),
		"GET /api/v1/comments/{id}/blocks":   on(comment, nil, alice),
		"GET /api/v1/comments/{id}/history": on(func(t *testing.T, tour *routeTour) string {
			return tour.editedComment(t, tour.issue(t))
		}, nil, alice),
		"POST /api/v1/comments/{id}/deliveries":               on(mentioned, map[string]any{"delivery": "btw"}, alice),
		"PUT /api/v1/comments/{id}/followers/{session_id}":    on(comment, nil, alice),
		"DELETE /api/v1/comments/{id}/followers/{session_id}": on(comment, nil, alice),
		"POST /api/v1/comments/{id}/reply": on(mentioned, map[string]any{
			"actor": map[string]any{"kind": "session", "id": tourRecipient}, "attempt": 1, "body": "The tour can ship.",
		}, tourBearer("agent-token")),
	}
}

// ownerlessWalkStep is one request of the walk: a route of a comment, a name that tells two
// requests of one route apart, and the request, made on an issue comment.
type ownerlessWalkStep struct {
	route   apiRoute
	name    string
	request tourRequest
}

// withID is request with its {id} set to id, its other path values kept.
func (request tourRequest) withID(id string) tourRequest {
	path := maps.Clone(request.Path)
	path["id"] = id
	request.Path = path
	return request
}

// Every route the server mounts whose {id} names a comment (an idRoute of kind comment), each
// method, read and write, on /api/v1 and /api/v2 alike, refuses a comment that has no issue and no
// document with exactly 403 THREAD_FORBIDDEN and changes nothing. Each route's request is sent as
// it is made for a comment on an issue, which it answers 2xx: the route tour's step for a row of
// /api/v2, at each path the row is mounted at, and ownerlessV1Requests' for a route file of /api/v1;
// a route of a comment with neither fails the test. The same request naming the ownerless comment
// is refused under the credential the route takes (a person's, or the agent bearer the reply
// routes take), and under a broker-issued token of the session the comment mentions that names no
// project; a read is refused by the reply's id too. Under a token of that session that names a
// project, each write is refused 403 PROJECT_SCOPE first, the project check answering a comment of
// no project before the guard, and each read 403 THREAD_FORBIDDEN, which the /api/v2 document lists
// on each operation of /api/v2. A keyed write refused so stores no key: sent again under it, it is
// refused again rather than replayed, and a write of a comment on an issue under the same key is
// answered as a new one. No answer holds any text of the thread, and no row of the database but the
// proofs the broker-token check records differs once every refused request has answered. A comment
// on a project document is read by every read as before. The thread routes whose {id} names a
// thread of no kind, PUT /api/v1/me/threads/{id}/read and the read and write of a thread's mark,
// answer the thread as any thread root, with no text of it, and the answers of the session the
// comment mentions still list it.
func TestEveryCommentRouteRefusesAnOwnerlessComment(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	post, reply := ownerlessTourThread(t, tour)
	issue := tour.issue(t)
	agent := brokerSession(t, tour, "ownerless-guard-session", nil)
	scoped := brokerSession(t, tour, "ownerless-guard-project-session", []string{tour.projectOf(t, issue)})
	project := tour.project(t)
	document := createProjectDocument(t, tour.handler, project, "Design notes", "# Design notes\n")
	documented := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments",
		map[string]any{"body": "A comment on the project document."}, "alice")
	if documented.Code != http.StatusCreated {
		t.Fatalf("comment on the project document: %d %s", documented.Code, documented.Body.String())
	}
	documentComment := decodeBody[model.Comment](t, documented).ID

	steps := map[string][]tourStep{}
	for _, step := range tourSteps() {
		steps[step.Method+" "+step.Pattern] = append(steps[step.Method+" "+step.Pattern], step)
	}
	v1Requests := ownerlessV1Requests()
	var walk []ownerlessWalkStep
	var routes []apiRoute
	for _, route := range tour.served.routes() {
		if route.IDs == nil || route.IDs.Kind != "comment" {
			continue
		}
		routes = append(routes, route)
		name := route.Method + " " + route.Pattern
		if !route.columns {
			setup, held := v1Requests[name]
			if !held {
				t.Fatalf("%s names a comment by its id, and ownerlessV1Requests makes no request of it", name)
			}
			walk = append(walk, ownerlessWalkStep{route: route, name: name, request: setup(t, tour)})
			continue
		}
		rowSteps := steps[route.Method+" "+strings.TrimPrefix(route.Pattern, versionPrefix(route.Version))]
		if len(rowSteps) == 0 {
			t.Fatalf("%s names a comment by its id, and the route tour has no step of it", name)
		}
		for _, step := range rowSteps {
			walk = append(walk, ownerlessWalkStep{route: route, name: name + " " + step.Name, request: step.Setup(t, tour)})
		}
	}
	if len(routes) < len(v1Requests) {
		t.Fatalf("the walk found %d routes of a comment, fewer than the %d route files of /api/v1 it makes requests of", len(routes), len(v1Requests))
	}

	awaitBackgroundWrites(t, tour.served)
	before := databaseFingerprint(t, tour.database)
	for _, step := range walk {
		read := step.route.Method == http.MethodGet
		ids := []string{post}
		if read {
			ids = append(ids, reply)
		}
		for _, id := range ids {
			request := step.request.withID(id)
			for _, as := range []struct {
				name   string
				caller tourCaller
			}{{"its own credential", step.request.As}, {"the mentioned session's token", agent}} {
				request.As = as.caller
				requireOwnerlessRefused(t, step.name+" of "+id+" under "+as.name, tour.send(t, step.route, request, ""),
					http.StatusForbidden, "THREAD_FORBIDDEN")
			}
			request.As = scoped
			code := "PROJECT_SCOPE"
			if read {
				code = "THREAD_FORBIDDEN"
			}
			requireOwnerlessRefused(t, step.name+" of "+id+" under a session's token that names a project", tour.send(t, step.route, request, ""),
				http.StatusForbidden, code)
		}
	}
	_, v2Document := readOpenAPI(t, apiV2)
	for _, step := range walk {
		if step.route.Version != apiV2 {
			continue
		}
		operation, documented := v2Document.Paths[step.route.Pattern][strings.ToLower(step.route.Method)]
		if _, listed := operation.RefusalCodes["THREAD_FORBIDDEN"]; !documented || !listed {
			t.Errorf("%s answers THREAD_FORBIDDEN, which the /api/v2 document does not list on %s %s", step.name, step.route.Method, step.route.Pattern)
		}
	}
	// A keyed write refused for the comment stores no key: the same key sent again is refused again
	// and not replayed, and a write of a comment on an issue under it is answered as a new one.
	const key = "ownerless-guard-keyed-edit"
	keyed := slices.IndexFunc(walk, func(step ownerlessWalkStep) bool {
		return step.route.Method+" "+step.route.Pattern == "PATCH /api/v2/comments/{id}"
	})
	if keyed < 0 {
		t.Fatal("the walk holds no PATCH /api/v2/comments/{id}")
	}
	for attempt := range 2 {
		answer := tour.send(t, walk[keyed].route, walk[keyed].request.withID(post), key)
		requireOwnerlessRefused(t, "the keyed edit of the ownerless comment", answer, http.StatusForbidden, "THREAD_FORBIDDEN")
		if replayed := answer.Header().Get(contracts.IdempotencyReplayedHeader); replayed != "" {
			t.Fatalf("the keyed edit of the ownerless comment, sent %d times, is answered %s %q: a replay of a refusal", attempt+1, contracts.IdempotencyReplayedHeader, replayed)
		}
	}
	awaitBackgroundWrites(t, tour.served)
	after := databaseFingerprint(t, tour.database)
	for _, table := range slices.Sorted(maps.Keys(after)) {
		// The broker-token check records each proof's id before any route runs, to refuse a replay of it.
		if table != "dpop_proofs" && before[table] != after[table] {
			t.Errorf("the refused requests changed the table %s", table)
		}
	}

	for index, step := range walk {
		stepKey := ""
		if index == keyed {
			stepKey = key
		}
		if answer := tour.send(t, step.route, step.request, stepKey); answer.Code < http.StatusOK || answer.Code >= http.StatusMultipleChoices {
			t.Errorf("%s of a comment on an issue: status=%d body=%s, want 2xx", step.name, answer.Code, answer.Body.String())
		}
		// A read from an after names a correction of the step's own comment, which another holds none of.
		if step.route.Method == http.MethodGet && !step.request.Query.Has("after") {
			request := step.request.withID(documentComment)
			if answer := tour.send(t, step.route, request, ""); answer.Code != http.StatusOK {
				t.Errorf("%s of a comment on a project document: status=%d body=%s, want 200", step.name, answer.Code, answer.Body.String())
			}
		}
	}

	// The routes of a thread whose {id} names no kind of item answer an ownerless thread as they did:
	// the read mark's write writes nothing for a thread the caller never wrote in, and the thread's
	// mark is read and written as any thread root's is, each with no text of it.
	alice := tourPerson("alice")
	mounted := tour.served.routes()
	threadReadIndex := slices.IndexFunc(mounted, func(route apiRoute) bool {
		return route.Method+" "+route.Pattern == "PUT /api/v1/me/threads/{id}/read"
	})
	if threadReadIndex < 0 {
		t.Fatal("the server mounts no PUT /api/v1/me/threads/{id}/read")
	}
	threadRead := tourRequest{Path: map[string]string{"id": post}, Body: map[string]any{"read_through": time.Now().UTC().Format(time.RFC3339)}, As: alice}
	mark := tourRequest{Path: map[string]string{"kind": "thread", "id": post}, As: alice}
	putBack := mark
	putBack.Body = map[string]any{"dismissed": false}
	for _, thread := range []struct {
		name    string
		route   apiRoute
		request tourRequest
		status  int
	}{
		{"PUT /api/v1/me/threads/{id}/read", mounted[threadReadIndex], threadRead, http.StatusNoContent},
		{"GET /api/v2/me/marks/thread/{id}", tour.requireMounted(t, http.MethodGet, "/me/marks/{kind}/{id}"), mark, http.StatusOK},
		{"PATCH /api/v2/me/marks/thread/{id}", tour.requireMounted(t, http.MethodPatch, "/me/marks/{kind}/{id}"), putBack, http.StatusOK},
	} {
		answer := tour.send(t, thread.route, thread.request, "")
		requireNoOwnerlessText(t, thread.name+" of the ownerless thread", answer)
		if answer.Code != thread.status {
			t.Errorf("%s of the ownerless thread: status=%d body=%s, want %d", thread.name, answer.Code, answer.Body.String(), thread.status)
		}
	}

	// The answers of the session the post mentions list it, as they list a direct message to the
	// session: no route of a comment and no loader of the graph stands between that view and the
	// comments it reads.
	answers := dispatchRequest(t, tour.handler, http.MethodGet, "/api/v1/agents/"+tourRecipient+"/answers", nil, "alice")
	if answers.Code != http.StatusOK || !strings.Contains(answers.Body.String(), post) {
		t.Errorf("GET /api/v1/agents/%s/answers: status=%d body=%s, want 200 listing the post %s", tourRecipient, answers.Code, answers.Body.String(), post)
	}
}

// The reads of the reference graph skip a comment that has no issue and no document, as they skip a
// direct message: a reference to it, to a block of it past the event log's cut or from it answers
// 404 on /api/v1 and /api/v2; the backlinks of the comment, the issue and the document it cites,
// and the references the issue's and the document's own routes read, list no node of it or of its
// blocks, where they list citer, which cites the two as the post does; the batched reference read
// answers it, its block and its reply gone, with no name and no tree; and each member of a read of
// several records that names it gives its single read's refusal. No answer holds any text of the
// thread, and a comment on an issue and one on a project document read as they did.
func TestTheReferenceReadsSkipAnOwnerlessComment(t *testing.T) {
	t.Parallel()
	thread := newOwnerlessThread(t)
	post, tail := thread.ref(thread.post, ""), thread.ref(thread.post, "#b-"+thread.tailBlock)
	for _, reader := range ownerlessReaders {
		for _, version := range []string{"v1", "v2"} {
			for _, query := range []url.Values{{"to": {post}}, {"to": {tail}}, {"from": {post}}} {
				step := "GET /api/" + version + "/references?" + query.Encode() + " as " + reader.name
				requireOwnerlessRefused(t, step, readAs(thread.handler, "/api/"+version+"/references?"+query.Encode(), reader.request),
					http.StatusNotFound, "NOT_FOUND")
			}
		}

		for _, cited := range []string{thread.ref(thread.kept, ""), "dispatch://" + thread.issue, thread.document} {
			for _, version := range []string{"v1", "v2"} {
				step := "the backlinks on /api/" + version + " of " + cited + ", which the post cites, as " + reader.name
				backlinks := readAs(thread.handler, "/api/"+version+"/references?"+url.Values{"to": {cited}}.Encode(), reader.request)
				requireNoOwnerlessText(t, step, backlinks)
				if backlinks.Code != http.StatusOK || strings.Contains(backlinks.Body.String(), thread.post) || strings.Contains(backlinks.Body.String(), thread.reply) {
					t.Fatalf("%s: status=%d body=%s, want 200 naming no node of the post or its reply", step, backlinks.Code, backlinks.Body.String())
				}
			}
		}
		issueRefs, documentRefs := "/issues/"+thread.issue+"/references", "/artifacts/"+thread.documentID+"/references"
		// /api/v2 answers one list a read: an issue's linked_from and a document's direction=in hold
		// the nodes that cite it.
		for path, cites := range map[string]bool{
			"/api/v1" + issueRefs: true, "/api/v2" + issueRefs + "?relation=linked_from": true,
			"/api/v2" + issueRefs + "?relation=links": false, "/api/v2" + issueRefs + "?relation=members": false,
			"/api/v1" + documentRefs: true, "/api/v2" + documentRefs + "?direction=in": true, "/api/v2" + documentRefs + "?direction=out": false,
		} {
			references := readAs(thread.handler, path, reader.request)
			requireNoOwnerlessText(t, path+" as "+reader.name, references)
			body := references.Body.String()
			if references.Code != http.StatusOK || strings.Contains(body, thread.post) || strings.Contains(body, thread.reply) ||
				cites && !strings.Contains(body, thread.citer) {
				t.Fatalf("%s as %s: status=%d body=%s, want 200 naming no node of the post or its reply, and the comment that cites the owner where it lists those",
					path, reader.name, references.Code, body)
			}
		}
		replied := false
		for _, edge := range decodeBody[model.GraphReferences](t, readAs(thread.handler, "/api/v1/references?"+url.Values{"to": {thread.ref(thread.kept, "")}}.Encode(), reader.request)).Edges {
			replied = replied || edge.Node.ID == thread.keptReply
		}
		if !replied {
			t.Fatalf("the backlinks of the comment the post cites as %s list no reply of it", reader.name)
		}

		named := []string{post, tail, thread.ref(thread.reply, ""), thread.ref(thread.kept, ""), thread.documentRef}
		for _, path := range []string{"/api/v1/reference-targets?", "/api/v2/reference-targets?"} {
			answer := readAs(thread.handler, path+url.Values{"ref": named}.Encode(), reader.request)
			requireNoOwnerlessText(t, path+" as "+reader.name, answer)
			var targets []displaymodel.ReferenceTarget
			if strings.HasPrefix(path, "/api/v1/") {
				targets = decodeBody[displaymodel.ReferenceTargets](t, answer).Targets
			} else {
				targets = decodeBody[page[displaymodel.ReferenceTarget]](t, answer).Items
			}
			if answer.Code != http.StatusOK || len(targets) != len(named) {
				t.Fatalf("%s as %s: status=%d body=%s, want one member per reference", path, reader.name, answer.Code, answer.Body.String())
			}
			for index, target := range targets[:3] {
				if !target.Gone || target.Name != "" || target.TextTree != nil || target.Author != nil {
					t.Fatalf("%s as %s: the member of %s is %#v, want it gone with no name, tree or author", path, reader.name, named[index], target)
				}
			}
			for index, want := range map[int]string{3: keptText, 4: "A comment on the project document."} {
				if target := targets[index]; target.Gone || !strings.HasPrefix(target.Name, want) {
					t.Fatalf("%s as %s: the member of %s is %#v, want its name %q", path, reader.name, named[index], target, want)
				}
			}
		}

		several := readAs(thread.handler, referenceReadsOf("v2",
			"/api/v1/comments/"+thread.post,
			"/api/v1/references?"+url.Values{"to": {tail}}.Encode(),
			"/api/v1/reference-targets?"+url.Values{"ref": {post}}.Encode(),
			"/api/v1/comments/"+thread.kept,
		), reader.request)
		requireNoOwnerlessText(t, "the read of several records as "+reader.name, several)
		members := decodeBody[page[referenceRead]](t, several).Items
		statuses := make([]int, len(members))
		for index, member := range members {
			statuses[index] = member.Status
		}
		if several.Code != http.StatusOK || !slices.Equal(statuses, []int{http.StatusForbidden, http.StatusNotFound, http.StatusOK, http.StatusOK}) ||
			!strings.Contains(string(members[0].Body), `"THREAD_FORBIDDEN"`) || !strings.Contains(string(members[3].Body), keptText) {
			t.Fatalf("the read of several records as %s: status=%d body=%s, want its members 403 THREAD_FORBIDDEN, 404, 200 and 200 with the kept comment",
				reader.name, several.Code, several.Body.String())
		}
		var gone displaymodel.ReferenceTargets
		if err := json.Unmarshal(members[2].Body, &gone); err != nil || len(gone.Targets) != 1 || !gone.Targets[0].Gone {
			t.Fatalf("the read of several records as %s: its names read answered %s (%v), want the post gone", reader.name, members[2].Body, err)
		}
	}
}

// An id written short names no comment that has no issue and no document: a prefix such a comment
// shares with one comment on an issue names that comment, and one it shares with two answers 409
// ID_AMBIGUOUS listing those two alone, with no text of it among their first lines.
func TestAShortIDSkipsAnOwnerlessComment(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "PRE", "Short ids of comments with no owner", "before")
	seedExec(t, database, "the drop of comments_one_owner", `alter table comments drop constraint comments_one_owner`)
	seed := func(id string, owned bool, body string) {
		t.Helper()
		var key *string
		if owned {
			key = &issue.Key
		}
		seedExec(t, database, "a comment", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`,
			id, key, idPrefixAuthor, body)
	}
	seed(chosenID("d0000001", 1), false, "Head of the direct post.\n\n"+strings.Repeat("Filler of the direct post. ", 1300))
	seed(chosenID("d0000001", 2), true, "A remark on the issue.")
	seed(chosenID("d0000002", 1), false, "Head of the direct post, the second.")
	seed(chosenID("d0000002", 2), true, "A first remark on the issue.")
	seed(chosenID("d0000002", 3), true, "A second remark on the issue.")

	for _, reader := range ownerlessReaders {
		one := readAs(handler, "/api/v2/comments/d0000001", reader.request)
		requireNoOwnerlessText(t, "the prefix one comment on the issue carries as "+reader.name, one)
		if one.Code != http.StatusOK || decodeBody[struct{ ID string }](t, one).ID != chosenID("d0000001", 2) {
			t.Fatalf("the prefix one comment on the issue carries as %s: status=%d body=%s, want 200 and that comment",
				reader.name, one.Code, one.Body.String())
		}
		for _, path := range []string{"/api/v1/comments/d0000002", "/api/v2/comments/d0000002"} {
			two := readAs(handler, path, reader.request)
			requireNoOwnerlessText(t, path+" as "+reader.name, two)
			answer := decodeBody[ambiguousIDAnswer](t, two)
			ids := make([]string, len(answer.Candidates))
			for index, candidate := range answer.Candidates {
				ids[index] = candidate.ID
			}
			if two.Code != http.StatusConflict || answer.Code != "ID_AMBIGUOUS" ||
				!slices.Equal(ids, []string{chosenID("d0000002", 2), chosenID("d0000002", 3)}) {
				t.Fatalf("%s as %s: status=%d body=%s, want 409 ID_AMBIGUOUS listing the two comments on the issue alone",
					path, reader.name, two.Code, two.Body.String())
			}
		}
	}
}
