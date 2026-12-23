package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ownerlessThread is the route tour's server (newRouteTour) holding a thread of two comments that
// have no issue and no document, post and reply, beside comments that read as before. No route of
// this build writes a comment with no owner, and comments_one_owner forbids one, so the fixture
// writes post and reply on issue, drops the constraint in its own database and takes their issue
// from them by SQL. post has every side record a comment of release 1 can have (writeSided), and its
// last block, tailBlock, cites keptBlock, a block of kept, which is a comment on issue with keptReply
// under it. controls are a comment on issue and a comment on document written as the post is; citer,
// a comment on another issue, cites issue and document as the post does.
type ownerlessThread struct {
	tour                       *routeTour
	handler                    http.Handler
	database                   *store.Store
	issue, project             string
	post, reply                string
	tailBlock                  string
	kept, keptReply, keptBlock string
	document, documentID       string
	citer                      string
	controls                   []ownerlessControl
}

// ownerlessControl is a comment written as the post is, which reads as before: name says where it
// is written, marker is a word of its own that each of its texts holds, and ref is its reference.
type ownerlessControl struct {
	name, marker         string
	id, reply, tailBlock string
	ref                  string
}

// blockRef is the reference of the control's last block, which stands past the event log's cut.
func (control ownerlessControl) blockRef() string { return control.ref + "#b-" + control.tailBlock }

// The words of the ownerless thread's texts, which no other text of the fixture holds, so an answer
// that holds none of them gives no text of the thread. ownerlessHead opens the post's first draft
// and its first line, and ownerlessTail its last block, which stands wholly past the cut the event
// log makes of its body (model.EventBody): a read that gives the event log's copy of the post holds
// the first and not the second. ownerlessReply is the reply's.
const (
	ownerlessHead  = "Heronsong"
	ownerlessTail  = "Kestrelfall"
	ownerlessReply = "Wrenhollow"
)

var ownerlessWords = []string{ownerlessHead, ownerlessTail, ownerlessReply}

// keptText is a text of kept that every read of it gives.
const keptText = "A comment on the issue."

func newOwnerlessThread(t *testing.T) ownerlessThread {
	t.Helper()
	tour := newRouteTour(t)
	issue := tour.issue(t)
	thread := ownerlessThread{tour: tour, handler: tour.handler, database: tour.database, issue: issue.Key, project: tour.projectOf(t, issue)}

	thread.kept = createThreadComment(t, tour.handler, issue.Key, map[string]any{"body": "First draft of the kept comment."}, "alice").ID
	requireEdit(t, "edit kept", editCommentAs(t, tour.handler, thread.kept, keptText+"\n\nIts second block.", nil, nil))
	thread.keptReply = createThreadComment(t, tour.handler, issue.Key, map[string]any{"body": "A reply on the issue.", "reply_to": thread.kept}, "alice").ID
	thread.keptBlock = commentBlockIDs(t, tour.database, thread.kept)[0]

	document := createProjectDocument(t, tour.handler, thread.project, "Design notes", "# Design notes\n")
	thread.document, thread.documentID = "dispatch://"+thread.project+"/artifact/"+document.Slug, document.ID
	thread.citer = createThreadComment(t, tour.handler, tour.issue(t).Key, map[string]any{
		"body": "Cites dispatch://" + issue.Key + " and " + thread.document + ".",
	}, "alice").ID

	onIssue := func(input map[string]any) string {
		return createThreadComment(t, tour.handler, issue.Key, input, "alice").ID
	}
	onDocument := func(input map[string]any) string {
		created := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments", input, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("comment on the project document: status=%d body=%s", created.Code, created.Body.String())
		}
		return decodeBody[model.Comment](t, created).ID
	}
	post := thread.writeSided(t, onIssue, ownerlessHead, ownerlessTail, ownerlessReply+", a reply in the direct conversation.")
	thread.post, thread.reply, thread.tailBlock = post.id, post.reply, post.tailBlock
	for _, control := range []struct {
		name, marker string
		create       func(map[string]any) string
		ref          func(id string) string
	}{
		{"the comment on the issue", "Otterbank", onIssue, func(id string) string { return thread.ref(id, "") }},
		{"the comment on the project document", "Larchmere", onDocument, func(id string) string { return thread.document + "/comment/" + id }},
	} {
		written := thread.writeSided(t, control.create, control.marker, control.marker, "A reply to "+control.name+".")
		thread.controls = append(thread.controls, ownerlessControl{
			name: control.name, marker: control.marker, id: written.id, reply: written.reply, tailBlock: written.tailBlock, ref: control.ref(written.id),
		})
	}

	seedExec(t, tour.database, "the drop of comments_one_owner", `alter table comments drop constraint comments_one_owner`)
	seedExec(t, tour.database, "the post and its reply with no owner",
		`update comments set issue_key = null, artifact_id = null where id = any($1::uuid[])`, []string{thread.post, thread.reply})
	return thread
}

// sidedComment is a comment writeSided wrote: its id, its last block and its reply.
type sidedComment struct{ id, tailBlock, reply string }

// writeSided writes through create, as alice, a person, a comment with the side records a comment of
// release 1 can have: a mention of tourRecipient whose attempt the listener took, sent; an edit,
// which keeps the first draft, opened by head, in its history, to a body past the event log's cut
// (longCommentBody) whose first line opens with head and whose last block opens with tail and cites
// keptBlock, the issue and the document, edges the edit indexes; and a reply under it, reply.
func (thread ownerlessThread) writeSided(t *testing.T, create func(map[string]any) string, head, tail, reply string) sidedComment {
	t.Helper()
	id := create(map[string]any{
		"body": head + ", the first draft.", "mentions": []map[string]any{{"target": "session:" + tourRecipient}}, "delivery": "btw",
	})
	if attempts := settledCommentDeliveries(t, thread.database, id); len(attempts) != 1 || attempts[0].State != "sent" {
		t.Fatalf("the mention of %s in comment %s settled %#v, want one attempt, sent", tourRecipient, id, attempts)
	}
	body := longCommentBody(t, head+" opens this comment.", tail+" closes it past the cut, citing "+
		thread.ref(thread.kept, "#b-"+thread.keptBlock)+", dispatch://"+thread.issue+" and "+thread.document+".")
	requireEdit(t, "edit comment "+id, editCommentAs(t, thread.handler, id, body, nil, nil))
	blocks := commentBlockIDs(t, thread.database, id)
	return sidedComment{id: id, tailBlock: blocks[len(blocks)-1], reply: create(map[string]any{"body": reply, "reply_to": id})}
}

// longCommentBody is a body that runs past the cut the event log makes of a body (model.EventBody),
// in paragraphs each under the block limit: head, filler, and tail, which starts past UTF-16 unit
// contracts.DispatchEventBodyMax and stands wholly past the cut.
func longCommentBody(t *testing.T, head, tail string) string {
	t.Helper()
	paragraphs := []string{head}
	filler := strings.TrimSpace(strings.Repeat("Filler of a long comment. ", 40))
	for len(strings.Join(paragraphs, "\n\n")) <= contracts.DispatchEventBodyMax {
		paragraphs = append(paragraphs, filler)
	}
	body := strings.Join(append(paragraphs, tail), "\n\n")
	start := len(utf16.Encode([]rune(body[:strings.Index(body, tail)])))
	if cut, isCut := model.EventBody(body); !isCut || strings.Contains(cut, tail) || start < contracts.DispatchEventBodyMax {
		t.Fatalf("the body's event copy is cut %v and holds its tail %v, its tail at unit %d: want its tail past unit %d, wholly past the cut",
			isCut, strings.Contains(cut, tail), start, contracts.DispatchEventBodyMax)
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

// readTreesAs is GET path as reader, asking for display trees, so an answer that gives a text gives
// its tree too.
func readTreesAs(handler http.Handler, path string, reader func(*http.Request)) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, path, nil)
	reader(request)
	request.Header.Set(displayTreesHeader, "1")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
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

// requireOwnerlessRefused fails unless answer is status with code, any code where code is empty,
// and holds no text of the ownerless thread.
func requireOwnerlessRefused(t *testing.T, step string, answer *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	requireNoOwnerlessText(t, step, answer)
	if got := decodeBody[refusedAnswer](t, answer); answer.Code != status || code != "" && got.Code != code {
		t.Fatalf("%s: status=%d body=%s, want %d %s", step, answer.Code, answer.Body.String(), status, code)
	}
}

// normalizedAnswer is answer's status, headers and body, each with id written as <id>, so two
// answers that differ only by the id they name read the same.
func normalizedAnswer(answer *httptest.ResponseRecorder, id string) string {
	var headers []string
	for name, values := range answer.Header() {
		headers = append(headers, name+": "+strings.Join(values, ", "))
	}
	slices.Sort(headers)
	whole := fmt.Sprintf("%d\n%s\n%s", answer.Code, strings.Join(headers, "\n"), answer.Body.String())
	return strings.ReplaceAll(whole, id, "<id>")
}

// requireControlRead fails where answer holds a text of the ownerless thread, and marks t failed
// unless answer is 200 holding word, which an empty word always is.
func requireControlRead(t *testing.T, step string, answer *httptest.ResponseRecorder, word string) {
	t.Helper()
	requireNoOwnerlessText(t, step, answer)
	if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), word) {
		t.Errorf("%s: status=%d body=%.3000s, want 200 holding %q", step, answer.Code, answer.Body.String(), word)
	}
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

// inactiveBrokerSession is a broker-issued token, presented under its own key, that the broker
// answers inactive, as it answers one that expired or that it revoked.
func inactiveBrokerSession(t *testing.T, tour *routeTour, token string) tourCaller {
	t.Helper()
	caller := newBrokerCaller(t)
	tour.brokerTokens.Says(token, ciphertoken.Introspection{Active: false})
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

// requireBodyPolicy sends each write of walk that no decoder reads, an /api/v1 route file's, on a
// comment on an issue with a body its route cannot take, and fails where the answer is not the one
// the route's body policy gives (drainBeforeAnswer), whichever layer reads the body:
//   - a JSON body that runs one byte and more past the route's limit answers the route's 413;
//   - over a connection, a body that ends before its declared length, its sender's side then
//     closed, answers 400 INVALID_JSON where the route reads its body;
//   - over a connection, a body announced with Expect: 100-continue and never sent gets the
//     route's final answer first, with no 100 Continue, where the route reads no body.
func requireBodyPolicy(t *testing.T, tour *routeTour, walk []ownerlessWalkStep) {
	t.Helper()
	unread := map[string]bool{}
	for _, name := range []string{"PUT /api/v1/comments/{id}/followers/{session_id}", "DELETE /api/v1/comments/{id}/followers/{session_id}"} {
		if !slices.ContainsFunc(walk, func(step ownerlessWalkStep) bool { return step.route.Method+" "+step.route.Pattern == name }) {
			t.Fatalf("the walk holds no %s, whose handler reads no body", name)
		}
		unread[name] = true
	}
	served := httptest.NewServer(tour.handler)
	defer served.Close()
	// overTheWire sends sending's request line and headers with Content-Length declared, then
	// sent, and answers the status and body of the first response the server writes; closed closes
	// the sending side after sent, and expect announces the body with Expect: 100-continue. It
	// closes the connection before it answers, so a server still waiting on the body sees it end.
	overTheWire := func(sending *http.Request, declared int, sent string, closed, expect bool) (int, []byte) {
		t.Helper()
		connection, err := net.Dial("tcp", served.Listener.Addr().String())
		if err != nil {
			t.Fatalf("dial the tour's server: %v", err)
		}
		defer connection.Close()
		if err := connection.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
			t.Fatal(err)
		}
		head := fmt.Sprintf("%s %s HTTP/1.1\r\nHost: %s\r\nContent-Length: %d\r\n", sending.Method, sending.URL.RequestURI(), sending.Host, declared)
		if expect {
			head += "Expect: 100-continue\r\n"
		}
		var header strings.Builder
		if err := sending.Header.Write(&header); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(connection, head+header.String()+"\r\n"+sent); err != nil {
			t.Fatalf("send %s %s: %v", sending.Method, sending.URL.Path, err)
		}
		if closed {
			if err := connection.(*net.TCPConn).CloseWrite(); err != nil {
				t.Fatal(err)
			}
		}
		answer, err := http.ReadResponse(bufio.NewReader(connection), sending)
		if err != nil {
			t.Fatalf("read the answer to %s %s: %v", sending.Method, sending.URL.Path, err)
		}
		defer answer.Body.Close()
		if answer.StatusCode < http.StatusOK {
			return answer.StatusCode, nil
		}
		body, err := io.ReadAll(answer.Body)
		if err != nil {
			t.Fatalf("read the answer to %s %s: %v", sending.Method, sending.URL.Path, err)
		}
		return answer.StatusCode, body
	}
	for _, step := range walk {
		if step.route.columns || step.route.Method == http.MethodGet {
			continue
		}
		request := step.setup(t, tour)
		request.Key = ""
		limit, tooLarge := step.route.BodyLimit.Bytes, step.route.BodyLimit.TooLarge.code
		oversized := tour.request(t, step.route, request, "")
		// A string that never closes, so a route that decodes the body reads on to its limit.
		oversized.Body = io.NopCloser(io.MultiReader(strings.NewReader(`{"body":"`), endlessBody(limit+1)))
		oversized.ContentLength = -1
		if answer := tour.serve(oversized); answer.Code != tooLarge.V1Status() || decodeBody[refusedAnswer](t, answer).Code != tooLarge.V1Name() {
			t.Errorf("%s of a comment on an issue with a body past its limit: status=%d body=%s, want %d %s",
				step.name, answer.Code, answer.Body.String(), tooLarge.V1Status(), tooLarge.V1Name())
		}
		if unread[step.route.Method+" "+step.route.Pattern] {
			status, _ := overTheWire(tour.request(t, step.route, request, ""), 1, "", false, true)
			if status != http.StatusNoContent {
				t.Errorf("%s of a comment on an issue with an Expect: 100-continue body never sent: first answer %d, want final 204",
					step.name, status)
			}
			continue
		}
		status, body := overTheWire(tour.request(t, step.route, request, ""), 100, `{"body":"x"`, true, false)
		var refused refusedAnswer
		if err := json.Unmarshal(body, &refused); status != http.StatusBadRequest || err != nil || refused.Code != apicode.InvalidJSON.V1Name() {
			t.Errorf("%s of a comment on an issue with a body cut short of its declared length: status=%d body=%s, want 400 %s",
				step.name, status, body, apicode.InvalidJSON.V1Name())
		}
		if step.route.Method != http.MethodPatch || step.route.Pattern != "/api/v1/comments/{id}" {
			continue
		}
		for _, early := range []struct {
			key    string
			status int
			code   string
		}{
			{key: "invalid/key", status: http.StatusBadRequest, code: apicode.KeyInvalid.V1Name()},
			{key: "ownerless-body-in-flight-" + uuid.NewString(), status: http.StatusConflict, code: contracts.IdempotencyKeyInFlight},
		} {
			if early.status == http.StatusConflict {
				held := tour.request(t, step.route, request, early.key)
				held.SetPathValue("id", request.Path["id"])
				holdRequestKey(t, tour.database, heldKey{login: "alice", key: early.key, request: held, pattern: step.route.Pattern})
			}
			status, body := overTheWire(tour.request(t, step.route, request, early.key), 100, "", false, true)
			var refused refusedAnswer
			if err := json.Unmarshal(body, &refused); status != early.status || err != nil || refused.Code != early.code {
				t.Errorf("%s with key %q and an unsent Expect body: first answer %d %s, want %d %s",
					step.name, early.key, status, body, early.status, early.code)
			}
		}
	}
}

// ownerlessWalkStep is one request of the walk: a route of a comment, a name that tells two
// requests of one route apart, the setup that makes the request on an issue comment, and the
// request it made.
type ownerlessWalkStep struct {
	route   apiRoute
	name    string
	setup   func(*testing.T, *routeTour) tourRequest
	request tourRequest
}

// withID is request with its {id} set to id, its other path values kept.
func (request tourRequest) withID(id string) tourRequest {
	path := maps.Clone(request.Path)
	path["id"] = id
	request.Path = path
	return request
}

// rootedAtAComment reports whether pattern, version-free, addresses a comment by its {id}: it is
// /comments/{id} or starts /comments/{id}/.
func rootedAtAComment(pattern string) bool {
	return pattern == "/comments/{id}" || strings.HasPrefix(pattern, "/comments/{id}/")
}

// notFoundOf is the status and the code route answers, in its own version, for an id of its kind
// that no item has, as its table entry names it (idRoute.NotFound).
func notFoundOf(route apiRoute) (int, string) {
	if route.IDs == nil {
		return 0, ""
	}
	if route.Version == apiV2 {
		return route.IDs.NotFound.Status(), route.IDs.NotFound.Name()
	}
	return route.IDs.NotFound.V1Status(), route.IDs.NotFound.V1Name()
}

// answerMembers is the names of the members of answer's JSON object, sorted, and nil for an answer
// with no body.
func answerMembers(t *testing.T, answer *httptest.ResponseRecorder) []string {
	t.Helper()
	if answer.Body.Len() == 0 {
		return nil
	}
	return slices.Sorted(maps.Keys(decodeBody[map[string]json.RawMessage](t, answer)))
}

// Every route the server mounts whose {id} names a comment, each method, read and write, on /api/v1
// and /api/v2 alike, refuses a comment that has no issue and no document with exactly 403
// THREAD_FORBIDDEN and changes nothing. The walk takes each route whose table entry names its {id} a
// comment (an idRoute of kind comment) and each whose pattern starts /comments/{id}, and fails where
// the two sets differ, where a route of either has no request, and where a request of its own
// tables, ownerlessV1Requests' and the route tour's steps of /comments/{id}, goes unsent. Each
// request first answers 2xx as it is made, for a comment on an issue, and each read answers each
// control as before, with its own word. Then the post's id and the reply's are each sent under:
//   - the route's own credential, a person's (a personal token holding the person scope, as a
//     bearer, where the route refuses a cookie) and a broker-issued token of the session the post
//     mentions that names no project, each refused 403 THREAD_FORBIDDEN, each write under an
//     Idempotency-Key of its own, and each read that takes as_of also at a time after the fixture
//     was written;
//   - a token of that session that names a project, under which each write is refused 403
//     PROJECT_SCOPE by the project check first and each read 403 THREAD_FORBIDDEN;
//   - no credential, a bearer no credential matches, and, on GET /api/v1/comments/{id} and PUT
//     /api/v2/comments/{id}/state, a broker-issued token the broker answers inactive, each answered
//     as an id no row has, 401;
//   - a sign-in at a browser on a route only a bearer may call, with no Idempotency-Key, answered
//     as an id no row has;
//   - on a write, the route's own credential naming in Dispatch-Going-Run a run no one recorded,
//     refused 403 THREAD_FORBIDDEN before the run check's 404.
//
// The /api/v2 document lists THREAD_FORBIDDEN on each operation of /api/v2 that refuses it. A key
// sent again is refused again rather than replayed. No row of the database but the proofs and the
// token use a credential's check records differs once every refused request has answered,
// request_keys holds no row under a key sent, and a write of a comment on an issue under a key sent
// with the post is answered as a new one. A whole id no row has and a short id only the post or the
// reply holds are each answered the 404 the route's table entry names. The id of a direct message
// that no comment holds is answered on every route exactly as an id no row has, under a person's
// credential, a restricted member's and, on a write that sends a body, a person's with a malformed
// body. A state write under such an id held at its body until the later build's copy of the
// message commits is refused 403 THREAD_FORBIDDEN with no key kept, and under the project-naming
// token 403 PROJECT_SCOPE before its body. The thread routes whose {id} names a thread of no kind,
// PUT /api/v1/me/threads/{id}/read and the read and write of a thread's mark, answer the ownerless
// thread as they answer the control on the issue; the answers of the session the post mentions
// list neither the post nor the reply; and every other route whose pattern holds {id}, sent either
// ownerless id, answers no text of the thread. The refusals and the message's answers hold again
// once a project is private.
func TestEveryCommentRouteRefusesAnOwnerlessComment(t *testing.T) {
	t.Parallel()
	thread := newOwnerlessThread(t)
	tour, post, reply := thread.tour, thread.post, thread.reply
	agent := brokerSession(t, tour, "ownerless-guard-session", nil)
	scoped := brokerSession(t, tour, "ownerless-guard-project-session", []string{thread.project})
	awaitBackgroundWrites(t, tour.served)
	asOf := databaseNow(t, tour.database.Pool).UTC().Format(time.RFC3339Nano)

	kinded, rooted := map[string]apiRoute{}, map[string]apiRoute{}
	for _, route := range tour.served.routes() {
		name := route.Method + " " + route.Pattern
		if route.IDs != nil && route.IDs.Kind == "comment" {
			kinded[name] = route
		}
		if rootedAtAComment(strings.TrimPrefix(route.Pattern, versionPrefix(route.Version))) {
			rooted[name] = route
		}
	}
	for _, name := range slices.Sorted(maps.Keys(kinded)) {
		if _, held := rooted[name]; !held {
			t.Errorf("%s names a comment by its {id}, and its pattern does not start /comments/{id}", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(rooted)) {
		if _, held := kinded[name]; !held {
			t.Errorf("%s starts /comments/{id}, and its table entry does not name its {id} a comment", name)
		}
	}
	walked := maps.Clone(kinded)
	maps.Copy(walked, rooted)

	steps := map[string][]tourStep{}
	for _, step := range tourSteps() {
		steps[step.Method+" "+step.Pattern] = append(steps[step.Method+" "+step.Pattern], step)
	}
	v1Requests := ownerlessV1Requests()
	sent := map[string]bool{}
	var walk []ownerlessWalkStep
	for _, name := range slices.Sorted(maps.Keys(walked)) {
		route := walked[name]
		if !route.columns {
			setup, held := v1Requests[name]
			if !held {
				t.Errorf("%s addresses a comment by its {id}, and ownerlessV1Requests makes no request of it", name)
				continue
			}
			sent[name] = true
			walk = append(walk, ownerlessWalkStep{route: route, name: name, setup: setup})
			continue
		}
		row := route.Method + " " + strings.TrimPrefix(route.Pattern, versionPrefix(route.Version))
		if len(steps[row]) == 0 {
			t.Errorf("%s addresses a comment by its {id}, and the route tour has no step of it", name)
			continue
		}
		sent[row] = true
		for _, step := range steps[row] {
			walk = append(walk, ownerlessWalkStep{route: route, name: name + " " + step.Name, setup: step.Setup})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(v1Requests)) {
		if !sent[name] {
			t.Errorf("ownerlessV1Requests makes a request of %s, and the walk does not send it", name)
		}
	}
	for _, row := range slices.Sorted(maps.Keys(steps)) {
		if rootedAtAComment(steps[row][0].Pattern) && !sent[row] {
			t.Errorf("the route tour has steps of %s, and the walk sends none of them", row)
		}
	}
	if len(walk) == 0 {
		t.Fatal("the walk holds no route of a comment")
	}

	for index := range walk {
		walk[index].request = walk[index].setup(t, tour)
	}
	for _, step := range walk {
		answer := tour.send(t, step.route, step.request, "")
		requireNoOwnerlessText(t, step.name+" of a comment on an issue", answer)
		if answer.Code < http.StatusOK || answer.Code >= http.StatusMultipleChoices {
			t.Errorf("%s of a comment on an issue: status=%d body=%s, want 2xx", step.name, answer.Code, answer.Body.String())
		}
		// A read from an after names a correction of the step's own comment, which a control holds
		// none of.
		if step.route.Method != http.MethodGet || step.request.Query.Has("after") {
			continue
		}
		for _, control := range thread.controls {
			word := control.marker
			// The followers of a thread are sessions: the read answers no text of it.
			if strings.HasSuffix(step.route.Pattern, "/followers") {
				word = ""
			}
			request := step.request.withID(control.id)
			requireControlRead(t, step.name+" of "+control.name, tour.send(t, step.route, request, ""), word)
			if step.route.Read.AsOf == asOfAnswers {
				request.Query = withQueryValue(request.Query, "as_of", asOf)
				requireControlRead(t, step.name+" of "+control.name+" as of "+asOf, tour.send(t, step.route, request, ""), word)
			}
		}
	}
	requireBodyPolicy(t, tour, walk)

	keyed := slices.IndexFunc(walk, func(step ownerlessWalkStep) bool {
		return step.route.Method+" "+step.route.Pattern == "PATCH /api/v2/comments/{id}"
	})
	if keyed < 0 {
		t.Fatal("the walk holds no PATCH /api/v2/comments/{id}")
	}
	inactive := inactiveBrokerSession(t, tour, "ownerless-guard-inactive-session")
	// refusedSend is one send of the walk: its credential and query, and the answer it gets, either
	// status with code, or, where asAbsent holds, the answer of an id no row has under the same
	// credential, which is status where status is not 0. A keyless send carries no Idempotency-Key.
	type refusedSend struct {
		under    string
		as       tourCaller
		query    url.Values
		status   int
		code     string
		asAbsent bool
		keyless  bool
	}
	// refuseEach sends every step of the walk with the post's and the reply's whole id under each
	// credential, each read that takes as_of also as of asOf, and each write under a key of its own
	// and again naming a run no one recorded, then the keyed edit of the post twice under one key,
	// beside naming the deployment's state in each step. It fails where an answer is not its refusal
	// or holds a text of the thread, where the refusals changed a table, or where request_keys holds
	// a row under a key they carried, and answers the keyed edit's key.
	refuseEach := func(beside string) string {
		awaitBackgroundWrites(t, tour.served)
		before := databaseFingerprint(t, tour.database)
		var keys []string
		// Each send of a token the broker answers inactive asks the broker again, and the tour's
		// one address holds a bucket of such checks, so a read and a write carry it once a leg.
		inactiveOn := map[string]bool{}
		for _, name := range []string{"GET /api/v1/comments/{id}", "PUT /api/v2/comments/{id}/state"} {
			if !slices.ContainsFunc(walk, func(step ownerlessWalkStep) bool { return step.route.Method+" "+step.route.Pattern == name }) {
				t.Fatalf("the walk holds no %s, which carries the sends of a token the broker answers inactive", name)
			}
			inactiveOn[name] = true
		}
		for _, step := range walk {
			read := step.route.Method == http.MethodGet
			person := tourPerson("alice")
			if step.route.Auth == authBearer {
				person = tourBearer(tour.personToken)
			}
			scopedCode := "PROJECT_SCOPE"
			if read {
				scopedCode = "THREAD_FORBIDDEN"
			}
			query := step.request.Query
			forbidden := http.StatusForbidden
			sends := []refusedSend{
				{under: "its own credential", as: step.request.As, query: query, status: forbidden, code: "THREAD_FORBIDDEN"},
				{under: "a person's credential", as: person, query: query, status: forbidden, code: "THREAD_FORBIDDEN"},
				{under: "the mentioned session's token, which names no project", as: agent, query: query, status: forbidden, code: "THREAD_FORBIDDEN"},
				{under: "a session's token that names a project", as: scoped, query: query, status: forbidden, code: scopedCode},
				// A credential that does not resolve gets the answer an id no row has, 401, since
				// a client renews a stale token only on a 401.
				{under: "no credential", as: tourCaller{}, query: query, status: http.StatusUnauthorized, asAbsent: true},
				{under: "a bearer no credential matches", as: tourBearer("ownerless-guard-no-such-token"), query: query,
					status: http.StatusUnauthorized, asAbsent: true},
			}
			if name := step.route.Method + " " + step.route.Pattern; inactiveOn[name] {
				inactiveOn[name] = false
				sends = append(sends, refusedSend{under: "a broker-issued token the broker answers inactive", as: inactive, query: query,
					status: http.StatusUnauthorized, asAbsent: true})
			}
			if step.route.Auth == authBearer {
				// A route only a bearer may call refuses a browser's sign-in whatever id it names,
				// with any status the route answers an id no row has.
				sends = append(sends, refusedSend{under: "a sign-in at a browser", as: tourPerson("alice"), query: query, asAbsent: true, keyless: true})
			}
			if step.route.Read.AsOf == asOfAnswers {
				at := withQueryValue(query, "as_of", asOf)
				sends = append(sends,
					refusedSend{under: "a person's credential, as of " + asOf, as: person, query: at, status: forbidden, code: "THREAD_FORBIDDEN"},
					refusedSend{under: "the mentioned session's token, as of " + asOf, as: agent, query: at, status: forbidden, code: "THREAD_FORBIDDEN"},
				)
			}
			for _, id := range []string{post, reply} {
				for _, send := range sends {
					request := step.request.withID(id)
					request.As, request.Query = send.as, send.query
					key := func() string {
						if read || send.keyless {
							return ""
						}
						key := "ownerless-guard-" + uuid.NewString()
						keys = append(keys, key)
						return key
					}
					if send.keyless {
						request.Key = ""
					}
					status, code := send.status, send.code
					if send.asAbsent {
						absent := tour.send(t, step.route, request.withID(uuid.NewString()), key())
						if status != 0 && absent.Code != status {
							t.Fatalf("%s of an id no row has under %s%s: status=%d body=%s, want %d", step.name, send.under, beside, absent.Code, absent.Body.String(), status)
						}
						status, code = absent.Code, decodeBody[refusedAnswer](t, absent).Code
					}
					requireOwnerlessRefused(t, step.name+" of "+id+" under "+send.under+beside, tour.send(t, step.route, request, key()),
						status, code)
				}
				if read {
					continue
				}
				// A run no one recorded, which the run check answers 404 GOING_REQUEST_NOT_FOUND: the
				// guard runs outside that check and answers first.
				request := step.request.withID(id)
				request.Header = request.Header.Clone()
				if request.Header == nil {
					request.Header = http.Header{}
				}
				request.Header.Set(contracts.GoingRunHeader, uuid.NewString())
				key := "ownerless-guard-" + uuid.NewString()
				keys = append(keys, key)
				requireOwnerlessRefused(t, step.name+" of "+id+" naming a run no one recorded"+beside, tour.send(t, step.route, request, key),
					http.StatusForbidden, "THREAD_FORBIDDEN")
			}
		}
		repeated := "ownerless-guard-repeated-" + uuid.NewString()
		keys = append(keys, repeated)
		for attempt := range 2 {
			answer := tour.send(t, walk[keyed].route, walk[keyed].request.withID(post), repeated)
			requireOwnerlessRefused(t, "the keyed edit of the ownerless comment"+beside, answer, http.StatusForbidden, "THREAD_FORBIDDEN")
			if replayed := answer.Header().Get(contracts.IdempotencyReplayedHeader); replayed != "" {
				t.Fatalf("the keyed edit of the ownerless comment%s, sent %d times, is answered %s %q: a replay of a refusal", beside, attempt+1, contracts.IdempotencyReplayedHeader, replayed)
			}
		}
		awaitBackgroundWrites(t, tour.served)
		after := databaseFingerprint(t, tour.database)
		for _, table := range slices.Sorted(maps.Keys(after)) {
			// A credential's check records, before any route runs, each broker-issued proof it
			// spent, a personal token's last use (agentTokenUse) and the person a broker-issued
			// token's session acts for (recordSessionToken).
			if table != "dpop_proofs" && table != "agent_tokens" && table != "session_owners" && before[table] != after[table] {
				t.Errorf("the refused requests%s changed the table %s", beside, table)
			}
		}
		var stored int
		if err := tour.database.Pool.QueryRow(context.Background(),
			`select count(*) from request_keys where idempotency_key = any($1)`, keys).Scan(&stored); err != nil {
			t.Fatalf("count the request keys the walk sent: %v", err)
		}
		if stored != 0 {
			t.Errorf("request_keys holds %d rows under the %d keys the refused writes%s carried, want none", stored, len(keys), beside)
		}
		return repeated
	}
	repeated := refuseEach("")
	fresh := walk[keyed].setup(t, tour)
	if answer := tour.send(t, walk[keyed].route, fresh, repeated); answer.Code != http.StatusOK || answer.Header().Get(contracts.IdempotencyReplayedHeader) != "" {
		t.Errorf("the keyed edit of a comment on an issue under the key the ownerless comment's was refused under: status=%d %s=%q body=%s, want 200, no replay",
			answer.Code, contracts.IdempotencyReplayedHeader, answer.Header().Get(contracts.IdempotencyReplayedHeader), answer.Body.String())
	}

	missing := uuid.NewString()
	for _, step := range walk {
		status, code := notFoundOf(step.route)
		for _, id := range []string{missing, post[:8], reply[:8]} {
			requireOwnerlessRefused(t, step.name+" of "+id, tour.send(t, step.route, step.request.withID(id), ""), status, code)
		}
	}

	// A message's id that no comment holds passes both runs of the refusal, and every route answers
	// it exactly as it answers an id no row holds, from the same layers: the guard tells no caller
	// whether a message exists. The later build copies each message into a comment with no issue
	// and no document under the message's own id.
	const messageMarker = "Bramblecote"
	directMessage := func() string {
		t.Helper()
		sent := postAgentMessage(t, tour.handler, tourRecipient, map[string]any{"body": messageMarker + " opens a direct message.", "delivery": "btw"}, "alice")
		if sent.Code != http.StatusCreated {
			t.Fatalf("send a direct message: status=%d body=%s", sent.Code, sent.Body.String())
		}
		return decodeBody[model.Message](t, sent).ID
	}
	message := directMessage()
	restricted := "ownerless-guard-restricted@example.com"
	seedMember(t, tour.database, tour.served.deps, restricted, "restricted", tour.project(t))
	// answeredAsMissing sends each step of the walk with the message's id and with an id no row
	// holds, under a person's credential, a restricted member's and, on a write that sends a body,
	// a person's with a malformed body, and fails where the two answers differ but by the id.
	answeredAsMissing := func(beside string) {
		t.Helper()
		type idSend struct {
			under     string
			as        tourCaller
			malformed bool
		}
		for _, step := range walk {
			person := tourPerson("alice")
			if step.route.Auth == authBearer {
				person = tourBearer(tour.personToken)
			}
			sends := []idSend{
				{under: "a person's credential", as: person},
				{under: "a restricted member's credential", as: tourPerson(restricted)},
			}
			if step.route.Method != http.MethodGet && step.request.Body != nil {
				sends = append(sends, idSend{under: "a person's credential, with a malformed body", as: person, malformed: true})
			}
			for _, send := range sends {
				absent := uuid.NewString()
				answers := map[string]string{}
				for _, id := range []string{absent, message} {
					request := step.request.withID(id)
					request.As, request.Key = send.as, ""
					sending := tour.request(t, step.route, request, "")
					if send.malformed {
						sending.Body, sending.ContentLength = io.NopCloser(strings.NewReader("{")), 1
					}
					answer := tour.serve(sending)
					if strings.Contains(answer.Body.String(), messageMarker) {
						t.Fatalf("%s of the message %s under %s%s answered its text: %s", step.name, id, send.under, beside, answer.Body.String())
					}
					answers[id] = normalizedAnswer(answer, id)
				}
				if answers[message] != answers[absent] {
					t.Errorf("%s under %s%s answers a message's id that no comment holds otherwise than an id no row holds:\n%s\nwant\n%s",
						step.name, send.under, beside, answers[message], answers[absent])
				}
			}
		}
	}
	answeredAsMissing("")

	// The body consumer must recheck before acting on a copy that committed during its read.
	// The keyed edit checks before claiming its key; the unkeyed edit checks after JSON decoding.
	// A project-naming credential still meets the project refusal before any body read.
	v1Edit := walk[slices.IndexFunc(walk, func(step ownerlessWalkStep) bool {
		return step.route.Method+" "+step.route.Pattern == "PATCH /api/v1/comments/{id}"
	})]
	editBody, err := json.Marshal(v1Edit.request.Body)
	if err != nil {
		t.Fatalf("encode the /api/v1 edit's body: %v", err)
	}
	stateWrite := tour.requireMounted(t, http.MethodPut, "/comments/{id}/state")
	for _, held := range []struct {
		route  apiRoute
		body   string
		under  string
		as     tourCaller
		status int
		code   string
		keyed  bool
	}{
		{route: stateWrite, body: `{"state":"open"}`, under: "a person's credential", as: tourPerson("alice"), status: http.StatusForbidden, code: "THREAD_FORBIDDEN", keyed: true},
		{route: stateWrite, body: `{"state":"open"}`, under: "a session's token that names a project", as: scoped, status: http.StatusForbidden, code: "PROJECT_SCOPE", keyed: true},
		{route: v1Edit.route, body: string(editBody), under: "a person's credential with a key", as: tourPerson("alice"), status: http.StatusForbidden, code: "THREAD_FORBIDDEN", keyed: true},
		{route: v1Edit.route, body: string(editBody), under: "a person's credential without a key", as: tourPerson("alice"), status: http.StatusForbidden, code: "THREAD_FORBIDDEN"},
	} {
		id := directMessage()
		key := ""
		if held.keyed {
			key = "ownerless-guard-held-" + uuid.NewString()
		}
		sending := tour.request(t, held.route, tourRequest{Path: map[string]string{"id": id}, As: held.as}, key)
		body := &heldBody{reached: make(chan struct{}), release: make(chan struct{}), rest: strings.NewReader(held.body)}
		sending.Body, sending.ContentLength = io.NopCloser(body), int64(len(held.body))
		served := make(chan *httptest.ResponseRecorder, 1)
		go func() { served <- tour.serve(sending) }()
		var answer *httptest.ResponseRecorder
		select {
		case answer = <-served:
		case <-body.reached:
			seedExec(t, tour.database, "the later build's copy of the message", `
				insert into comments (id, issue_key, artifact_id, author, body)
				select id, null, null, author, body from messages where id = $1
			`, id)
			close(body.release)
			answer = <-served
		}
		name := held.route.Method + " " + strings.Replace(held.route.Pattern, "{id}", id, 1)
		if strings.Contains(answer.Body.String(), messageMarker) || answer.Code != held.status || decodeBody[refusedAnswer](t, answer).Code != held.code {
			t.Fatalf("%s under %s, held at its body until the message's copy landed: status=%d body=%s, want %d %s with no text of the message",
				name, held.under, answer.Code, answer.Body.String(), held.status, held.code)
		}
		var stored int
		if err := tour.database.Pool.QueryRow(context.Background(), `select count(*) from request_keys where idempotency_key = $1`, key).Scan(&stored); err != nil {
			t.Fatalf("count the request keys under %s: %v", key, err)
		}
		if stored != 0 {
			t.Errorf("%s under %s, held at its body: request_keys holds %d rows under its key, want none", name, held.under, stored)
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

	// The control on the issue is a thread root alice wrote, as she wrote the post.
	alice := tourPerson("alice")
	control := thread.controls[0]
	mounted := tour.served.routes()
	threadReadIndex := slices.IndexFunc(mounted, func(route apiRoute) bool {
		return route.Method+" "+route.Pattern == "PUT /api/v1/me/threads/{id}/read"
	})
	if threadReadIndex < 0 {
		t.Fatal("the server mounts no PUT /api/v1/me/threads/{id}/read")
	}
	readThrough := time.Now().UTC().Format(time.RFC3339)
	for _, row := range []struct {
		name    string
		route   apiRoute
		status  int
		request func(id string) tourRequest
	}{
		{"PUT /api/v1/me/threads/{id}/read", mounted[threadReadIndex], http.StatusNoContent, func(id string) tourRequest {
			return tourRequest{Path: map[string]string{"id": id}, Body: map[string]any{"read_through": readThrough}, As: alice}
		}},
		{"GET /api/v2/me/marks/thread/{id}", tour.requireMounted(t, http.MethodGet, "/me/marks/{kind}/{id}"), http.StatusOK, func(id string) tourRequest {
			return tourRequest{Path: map[string]string{"kind": "thread", "id": id}, As: alice}
		}},
		{"PATCH /api/v2/me/marks/thread/{id}", tour.requireMounted(t, http.MethodPatch, "/me/marks/{kind}/{id}"), http.StatusOK, func(id string) tourRequest {
			return tourRequest{Path: map[string]string{"kind": "thread", "id": id}, Body: map[string]any{"dismissed": false}, As: alice}
		}},
	} {
		want := tour.send(t, row.route, row.request(control.id), "")
		answer := tour.send(t, row.route, row.request(post), "")
		requireNoOwnerlessText(t, row.name+" of the ownerless thread", answer)
		if answer.Code != row.status || want.Code != row.status || !slices.Equal(answerMembers(t, answer), answerMembers(t, want)) {
			t.Errorf("%s of the ownerless thread: status=%d body=%s, want %d with the members of %s's: status=%d body=%s",
				row.name, answer.Code, answer.Body.String(), row.status, control.name, want.Code, want.Body.String())
		}
	}

	// The answers view lists a comment only by its issue's or its document's project, or by the
	// conversation file it sits on (sessionanswers' readablePost), so it lists the post to nobody.
	answers := dispatchRequest(t, tour.handler, http.MethodGet, "/api/v1/agents/"+tourRecipient+"/answers", nil, "alice")
	requireNoOwnerlessText(t, "GET /api/v1/agents/"+tourRecipient+"/answers", answers)
	listed := decodeBody[displaymodel.SessionAnswersResponse](t, answers)
	at := slices.IndexFunc(listed.Items, func(item displaymodel.SessionAnswerWithTrees) bool { return item.ID == post || item.ID == reply })
	if answers.Code != http.StatusOK || at >= 0 {
		t.Errorf("GET /api/v1/agents/%s/answers: status=%d, the ownerless thread at item %d, want 200 listing neither %s nor %s: %.3000s",
			tourRecipient, answers.Code, at, post, reply, answers.Body.String())
	}

	other := tour.issue(t).Key
	for _, route := range mounted {
		if _, held := walked[route.Method+" "+route.Pattern]; held || !strings.Contains(route.Pattern, "{id}") {
			continue
		}
		as := alice
		if route.Auth == authBearer {
			as = tourBearer(tour.personToken)
		}
		var body any
		if route.Method != http.MethodGet {
			body = map[string]any{}
		}
		for _, id := range []string{post, reply} {
			path := map[string]string{}
			for _, name := range patternWildcards(route.Pattern) {
				switch name {
				case "id":
					path[name] = id
				case "key":
					path[name] = other
				case "session_id":
					path[name] = tourRecipient
				case "kind":
					path[name] = "thread"
				case "block_id":
					path[name] = thread.tailBlock
				default:
					path[name] = "x"
				}
			}
			requireNoOwnerlessText(t, route.Method+" "+route.Pattern+" of "+id, tour.send(t, route, tourRequest{Path: path, Body: body, As: as}, ""))
		}
	}

	// Once a project is private, the sight gate holds every caller but the server to the rows it
	// sees, and a comment with no issue and no document is none of them: each refusal stands, never
	// the 404 of a comment nobody holds, which a client would read as a deleted post while release 1
	// answers it 200, and a message's id is still answered as an id no row holds.
	madePrivateUntilHeld(t, tour, tour.project(t))
	refuseEach(", beside a private project")
	answeredAsMissing(", beside a private project")
}

// heldBody is a request body whose first read waits: it closes reached, then reads nothing until
// release closes, so a test can change the database while a route waits on its body.
type heldBody struct {
	reached, release chan struct{}
	once             sync.Once
	rest             io.Reader
}

func (body *heldBody) Read(p []byte) (int, error) {
	body.once.Do(func() {
		close(body.reached)
		<-body.release
	})
	return body.rest.Read(p)
}

// A delegated write of a comment that has no issue and no document, on each route of a comment the
// delegated-write gate holds, is refused 403 DELEGATION_ONLY_TOKEN by the project check, to which
// the guard leaves a project-scoped credential's write, before the gate reads its body: a
// delegation-only token names exactly one project, and such a comment belongs to none. The body
// sent is no JSON, which the gate answers 400 INVALID_JSON once it reads it, as it answers the same
// write of a comment on an issue of the token's project.
func TestADelegatedWriteOfAnOwnerlessCommentIsRefusedBeforeItsBody(t *testing.T) {
	t.Parallel()
	rig := newDelegationAPIRig(t)
	own := seedProject(t, rig.brokerTokenRig, "ACME", "Ownerless delegation")
	ownerless := seededID(t, rig.brokerTokenRig, "comment", "/api/v1/issues/"+own.issue+"/comments", map[string]any{"body": "A post to one session."})
	seedExec(t, rig.database, "the drop of comments_one_owner", `alter table comments drop constraint comments_one_owner`)
	seedExec(t, rig.database, "the comment with no owner", `update comments set issue_key = null, artifact_id = null where id = $1`, ownerless)
	send := func(route apiRoute, id string) *httptest.ResponseRecorder {
		request := rig.caller.presenting(t, route.Method, strings.Replace(route.Pattern, "{id}", id, 1), rig.token, nil)
		request.Body, request.ContentLength = io.NopCloser(strings.NewReader("{")), 1
		request.Header.Set("Content-Type", "application/json")
		return rig.serve(request)
	}
	gated := 0
	for _, route := range rig.served.routes() {
		if route.Delegation == "" || route.IDs == nil || route.IDs.Kind != "comment" {
			continue
		}
		gated++
		name := route.Method + " " + route.Pattern
		if refused := send(route, ownerless); refused.Code != http.StatusForbidden || gateRefusalOf(refused).Code != delegationOnlyCode {
			t.Errorf("%s of the comment with no owner: %d %s, want 403 %s", name, refused.Code, refused.Body.String(), delegationOnlyCode)
		}
		if control := send(route, own.comment); control.Code != http.StatusBadRequest || gateRefusalOf(control).Code != "INVALID_JSON" {
			t.Errorf("%s of the comment on the issue: %d %s, want 400 INVALID_JSON", name, control.Code, control.Body.String())
		}
	}
	if gated == 0 {
		t.Fatal("the delegated-write gate holds no route of a comment")
	}
}

// The reads of the reference graph skip a comment that has no issue and no document, its node and
// its blocks: a reference to or from it, or to or from its block past the event log's cut,
// under the key of the issue it was written on or a key no issue holds, answers 404 on /api/v1 and
// /api/v2. The backlinks of the comment whose block it cites, of that block, of the issue and of the
// document it cites, and the references the issue's and the document's own routes read, list no
// node of it or of its blocks, where they list citer, which cites the issue and the document as the
// post does, and the controls' blocks, which cite the same block. The batched reference read answers
// it, its block and its reply gone, with no name and no tree, and each member of a read of several
// records, on /api/v1 and /api/v2, that names it gives its single read's refusal. No answer holds
// any text of the thread, and a comment on an issue and one on a project document, written as the
// post is, read as they did, each read answering its own word.
func TestTheReferenceReadsSkipAnOwnerlessComment(t *testing.T) {
	t.Parallel()
	thread := newOwnerlessThread(t)
	post, tail := thread.ref(thread.post, ""), thread.ref(thread.post, "#b-"+thread.tailBlock)
	kept, keptBlock := thread.ref(thread.kept, ""), thread.ref(thread.kept, "#b-"+thread.keptBlock)
	unheld := thread.project + "-9999"
	for _, reader := range ownerlessReaders {
		for _, version := range []string{"v1", "v2"} {
			references := func(query url.Values) (string, *httptest.ResponseRecorder) {
				path := "/api/" + version + "/references?" + query.Encode()
				return "GET " + path + " as " + reader.name, readTreesAs(thread.handler, path, reader.request)
			}
			for _, key := range []string{thread.issue, unheld} {
				comment := "dispatch://" + key + "/comment/" + thread.post
				block := comment + "#b-" + thread.tailBlock
				for _, query := range []url.Values{{"to": {comment}}, {"to": {block}}, {"from": {comment}}, {"from": {block}}} {
					step, answer := references(query)
					requireOwnerlessRefused(t, step, answer, http.StatusNotFound, "NOT_FOUND")
				}
			}
			for _, control := range thread.controls {
				// A read to or from a comment answers its node, which carries no text, and the far
				// ends of its edges; a read to or from its block answers the block's text.
				for _, read := range []struct {
					query url.Values
					word  string
				}{
					{url.Values{"to": {control.ref}}, ""},
					{url.Values{"to": {control.blockRef()}}, control.marker},
					{url.Values{"from": {control.ref}}, ""},
					{url.Values{"from": {control.blockRef()}}, control.marker},
				} {
					step, answer := references(read.query)
					requireControlRead(t, step, answer, read.word)
				}
			}
			for _, cited := range []string{kept, keptBlock, "dispatch://" + thread.issue, thread.document} {
				step, backlinks := references(url.Values{"to": {cited}})
				requireNoOwnerlessText(t, step, backlinks)
				if body := backlinks.Body.String(); backlinks.Code != http.StatusOK || strings.Contains(body, thread.post) || strings.Contains(body, thread.reply) {
					t.Fatalf("%s: status=%d body=%s, want 200 naming no node of the post or its reply", step, backlinks.Code, body)
				}
			}
			step, blockLinks := references(url.Values{"to": {keptBlock}})
			for _, control := range thread.controls {
				if body := blockLinks.Body.String(); !strings.Contains(body, control.id) || !strings.Contains(body, control.tailBlock) {
					t.Fatalf("%s: body=%s, want the last block of %s, which cites the block as the post's does", step, body, control.name)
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
			references := readTreesAs(thread.handler, path, reader.request)
			requireNoOwnerlessText(t, path+" as "+reader.name, references)
			body := references.Body.String()
			if references.Code != http.StatusOK || strings.Contains(body, thread.post) || strings.Contains(body, thread.reply) ||
				cites && !strings.Contains(body, thread.citer) {
				t.Fatalf("%s as %s: status=%d body=%s, want 200 naming no node of the post or its reply, and the comment that cites the owner where it lists those",
					path, reader.name, references.Code, body)
			}
		}
		replied := false
		for _, edge := range decodeBody[model.GraphReferences](t, readTreesAs(thread.handler, "/api/v1/references?"+url.Values{"to": {kept}}.Encode(), reader.request)).Edges {
			replied = replied || edge.Node.ID == thread.keptReply
		}
		if !replied {
			t.Fatalf("the backlinks of the comment the post cites as %s list no reply of it", reader.name)
		}

		// Each reference with the word its name holds, or "" for one answered gone.
		named := []struct{ ref, word string }{{post, ""}, {tail, ""}, {thread.ref(thread.reply, ""), ""}, {kept, keptText}}
		for _, control := range thread.controls {
			named = append(named, struct{ ref, word string }{control.ref, control.marker}, struct{ ref, word string }{control.blockRef(), control.marker})
		}
		refs := make([]string, len(named))
		for index, name := range named {
			refs[index] = name.ref
		}
		for _, path := range []string{"/api/v1/reference-targets?", "/api/v2/reference-targets?"} {
			answer := readTreesAs(thread.handler, path+url.Values{"ref": refs}.Encode(), reader.request)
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
			for index, target := range targets {
				switch want := named[index]; {
				case want.word == "" && (!target.Gone || target.Name != "" || target.TextTree != nil || target.Author != nil):
					t.Fatalf("%s as %s: the member of %s is %#v, want it gone with no name, tree or author", path, reader.name, want.ref, target)
				case want.word != "" && (target.Gone || !strings.Contains(target.Name, want.word)):
					t.Fatalf("%s as %s: the member of %s is %#v, want its name holding %q", path, reader.name, want.ref, target, want.word)
				}
			}
		}

		reads := []string{
			"/api/v1/comments/" + thread.post,
			"/api/v1/references?" + url.Values{"to": {tail}}.Encode(),
			"/api/v1/reference-targets?" + url.Values{"ref": {post}}.Encode(),
			"/api/v1/comments/" + thread.kept,
		}
		words := []string{`"THREAD_FORBIDDEN"`, "", "", keptText}
		for _, control := range thread.controls {
			reads, words = append(reads, "/api/v1/comments/"+control.id), append(words, control.marker)
		}
		for _, version := range []string{"v1", "v2"} {
			step := "the read of several records on /api/" + version + " as " + reader.name
			several := readTreesAs(thread.handler, referenceReadsOf(version, reads...), reader.request)
			requireNoOwnerlessText(t, step, several)
			members := decodeBody[page[referenceRead]](t, several).Items
			statuses := make([]int, len(members))
			for index, member := range members {
				statuses[index] = member.Status
			}
			want := []int{http.StatusForbidden, http.StatusNotFound, http.StatusOK, http.StatusOK, http.StatusOK, http.StatusOK}
			if several.Code != http.StatusOK || !slices.Equal(statuses, want) {
				t.Fatalf("%s: status=%d body=%s, want its members answered %v", step, several.Code, several.Body.String(), want)
			}
			for index, word := range words {
				if !strings.Contains(string(members[index].Body), word) {
					t.Fatalf("%s: the member %s answered %s, want it holding %s", step, reads[index], members[index].Body, word)
				}
			}
			var gone displaymodel.ReferenceTargets
			if err := json.Unmarshal(members[2].Body, &gone); err != nil || len(gone.Targets) != 1 || !gone.Targets[0].Gone {
				t.Fatalf("%s: its names read answered %s (%v), want the post gone", step, members[2].Body, err)
			}
		}
	}
}

// An id written short names no comment that has no issue and no document: a prefix such a comment
// shares with one comment on an issue names that comment, as a route's id and as a reference under
// the issue's key, and one it shares with two answers 409 ID_AMBIGUOUS listing those two alone, as a
// route's id, as a reference under the issue's key, and as the comment of a question map on /api/v1
// and of the asks of /api/v2, with no text of it among their first lines.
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
	// alongside shares one with the ownerless comment, and apart shares only every.
	const one, every = "d0000002-0000", "d0000002"
	alongside, apart := "d0000002-0000-4000-8000-000000000002", "d0000002-1000-4000-8000-000000000003"
	seed("d0000002-0000-4000-8000-000000000001", false,
		ownerlessHead+" opens the direct post.\n\n"+strings.Repeat("Filler of a long comment. ", 1300)+"\n\n"+ownerlessTail+" closes it.")
	seed(alongside, true, "A first remark on the issue.")
	seed(apart, true, "A second remark on the issue.")
	reference := func(prefix string) string {
		return url.Values{"to": {"dispatch://" + issue.Key + "/comment/" + prefix}}.Encode()
	}

	for _, reader := range ownerlessReaders {
		for _, path := range []string{"/api/v1/comments/" + one, "/api/v2/comments/" + one, "/api/v1/references?" + reference(one), "/api/v2/references?" + reference(one)} {
			answer := readTreesAs(handler, path, reader.request)
			requireNoOwnerlessText(t, path+" as "+reader.name, answer)
			var named string
			switch {
			case strings.Contains(path, "/references?"):
				named = decodeBody[model.GraphReferences](t, answer).Node.ID
			case strings.HasPrefix(path, "/api/v1/"):
				named = decodeBody[struct{ Comment struct{ ID string } }](t, answer).Comment.ID
			default:
				named = decodeBody[struct{ ID string }](t, answer).ID
			}
			if answer.Code != http.StatusOK || named != alongside {
				t.Fatalf("%s as %s: status=%d body=%s, want 200 and the comment on the issue that carries the prefix", path, reader.name, answer.Code, answer.Body.String())
			}
		}
		for _, path := range []string{
			"/api/v1/comments/" + every, "/api/v2/comments/" + every,
			"/api/v1/references?" + reference(every), "/api/v2/references?" + reference(every),
			"/api/v1/references/questions?" + url.Values{"kind": {"comment"}, "id": {every}}.Encode(),
			"/api/v2/asks?" + url.Values{"source": {"comment:" + every}}.Encode(),
		} {
			ambiguous := readTreesAs(handler, path, reader.request)
			requireNoOwnerlessText(t, path+" as "+reader.name, ambiguous)
			answer := decodeBody[ambiguousIDAnswer](t, ambiguous)
			ids := make([]string, len(answer.Candidates))
			for index, candidate := range answer.Candidates {
				ids[index] = candidate.ID
			}
			if ambiguous.Code != http.StatusConflict || answer.Code != "ID_AMBIGUOUS" || !slices.Equal(ids, []string{alongside, apart}) {
				t.Fatalf("%s as %s: status=%d body=%s, want 409 ID_AMBIGUOUS listing the two comments on the issue alone",
					path, reader.name, ambiguous.Code, ambiguous.Body.String())
			}
		}
	}
}
