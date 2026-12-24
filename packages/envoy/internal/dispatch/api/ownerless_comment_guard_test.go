package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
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
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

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

type ownerlessControl struct {
	name, marker         string
	id, reply, tailBlock string
	ref                  string
}

func (control ownerlessControl) blockRef() string { return control.blockRefUnder(control.ref) }

func (control ownerlessControl) blockRefUnder(ref string) string {
	return ref + "#b-" + control.tailBlock
}

const (
	ownerlessHead  = "Heronsong"
	ownerlessTail  = "Kestrelfall"
	ownerlessReply = "Wrenhollow"
)

var ownerlessWords = []string{ownerlessHead, ownerlessTail, ownerlessReply}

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
	onDocument := func(input map[string]any) string { return thread.commentOnDocument(t, input) }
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
		written := thread.writeSided(t, control.create, control.marker, control.marker, control.marker+" answers "+control.name+".")
		thread.controls = append(thread.controls, ownerlessControl{
			name: control.name, marker: control.marker, id: written.id, reply: written.reply, tailBlock: written.tailBlock, ref: control.ref(written.id),
		})
	}

	seedExec(t, tour.database, "the drop of comments_one_owner", `alter table comments drop constraint comments_one_owner`)
	seedExec(t, tour.database, "the post and its reply with no owner",
		`update comments set issue_key = null, artifact_id = null where id = any($1::uuid[])`, []string{thread.post, thread.reply})
	awaitBackgroundWrites(t, tour.served)
	thread.requireFixture(t)
	return thread
}

func (thread ownerlessThread) requireFixture(t *testing.T) {
	ctx := context.Background()
	var authors []string
	var ownerless, history, tailIndexed, cited, holders int
	if err := thread.database.Pool.QueryRow(ctx, `
		select (select array_agg(c.author ->> 'kind' order by c.id) from comments c where c.id = any($1::uuid[])),
		       (select count(*) from comments c where c.id = any($1::uuid[]) and c.issue_key is null and c.artifact_id is null),
		       (select count(*) from post_body_history h where h.comment_id::text = $2 and strpos(h.body, $3) > 0),
		       (select count(*) from comment_blocks b join comment_block_texts x on x.comment_id = b.comment_id and x.block_id = b.block_id
		        where b.comment_id::text = $2 and b.block_id = $4 and b.position is not null and strpos(x.text, $5) > 0),
		       (select count(distinct r.to_kind || ':' || r.to_id) from refs r
		        where strpos(r.from_id, $2) > 0
		          and (r.to_id = $6 or r.to_id = (select a.ref_key from artifacts a where a.id::text = $7) or strpos(r.to_id, $8) > 0)),
		       (select count(*) from comments c where strpos(c::text, $9) > 0 or strpos(c::text, $5) > 0 or strpos(c::text, $10) > 0)
	`, []string{thread.post, thread.reply}, thread.post, ownerlessHead+", the first draft.", thread.tailBlock, ownerlessTail,
		thread.issue, thread.documentID, thread.kept, ownerlessHead, ownerlessReply).Scan(&authors, &ownerless, &history, &tailIndexed, &cited, &holders); err != nil {
		t.Fatalf("read the fixture's side records: %v", err)
	}
	if !slices.Equal(authors, []string{"user", "user"}) {
		t.Errorf("the post and its reply are written by %v, want two people", authors)
	}
	if ownerless != 2 {
		t.Errorf("%d of the post and its reply have no issue and no document, want both", ownerless)
	}
	if history != 1 {
		t.Errorf("the post keeps %d edits holding its first draft, want one", history)
	}
	if tailIndexed == 0 {
		t.Errorf("the post holds no indexed block %s holding %q past the event log's cut", thread.tailBlock, ownerlessTail)
	}
	if cited != 3 {
		t.Errorf("the post's indexed edges reach %d of the issue, the document and the kept comment's block, want all three", cited)
	}
	if holders != 2 {
		t.Errorf("%d comments rows hold a marker of the thread, want the post's and the reply's, which the scan below leaves to them", holders)
	}
	rows, err := thread.database.Pool.Query(ctx, `select tablename from pg_tables where schemaname = 'public'`)
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read table names: %v", err)
	}
	ownRecords := []string{"comments", "post_body_history", "comment_blocks", "comment_block_texts", "events"}
	var elsewhere []string
	for _, table := range tables {
		alien, args := `true`, []any{ownerlessHead, ownerlessTail, ownerlessReply}
		if slices.Contains(ownRecords, table) {
			alien, args = `strpos(t::text, $4) = 0 and strpos(t::text, $5) = 0`, append(args, thread.post, thread.reply)
		}
		var held int
		if err := thread.database.Pool.QueryRow(ctx, `select count(*) from `+pgx.Identifier{table}.Sanitize()+` t
			where (strpos(t::text, $1) > 0 or strpos(t::text, $2) > 0 or strpos(t::text, $3) > 0) and `+alien, args...).Scan(&held); err != nil {
			t.Fatalf("read the rows of %s that hold a marker: %v", table, err)
		}
		if held > 0 {
			elsewhere = append(elsewhere, fmt.Sprintf("%s (%d)", table, held))
		}
	}
	if len(elsewhere) > 0 {
		t.Errorf("rows other than the post's and its reply's own comment rows, edit history, blocks, block texts and events hold a marker of the thread: %v", elsewhere)
	}
}

var ownerlessTables = []string{
	"comments", "comment_blocks", "comment_block_texts", "comment_block_state", "comment_block_refs", "comment_mentions",
	"comment_deliveries", "delivery_intents", "comment_thread_follows", "post_body_history", "refs",
}

func (thread ownerlessThread) ownerlessRows(t *testing.T) map[string]string {
	t.Helper()
	rows := make(map[string]string, len(ownerlessTables))
	for _, table := range ownerlessTables {
		var digest string
		if err := thread.database.Pool.QueryRow(context.Background(), `
			select count(*) || ':' || coalesce(sum(hashtextextended(t::text, 0)), 0) from `+table+` t
			where strpos(t::text, $1) > 0 or strpos(t::text, $2) > 0`, thread.post, thread.reply).Scan(&digest); err != nil {
			t.Fatalf("read the rows of %s that name the post or its reply: %v", table, err)
		}
		rows[table] = digest
	}
	return rows
}

func (thread ownerlessThread) commentOnDocument(t *testing.T, input map[string]any) string {
	t.Helper()
	created := dispatchRequest(t, thread.handler, http.MethodPost, "/api/v1/artifacts/"+thread.documentID+"/comments", input, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("comment on the project document: status=%d body=%s", created.Code, created.Body.String())
	}
	return decodeBody[model.Comment](t, created).ID
}

type sidedComment struct{ id, tailBlock, reply string }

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

func (thread ownerlessThread) ref(id, suffix string) string {
	return commentRefUnder(thread.issue, id, suffix)
}

func commentRefUnder(key, id, suffix string) string {
	return "dispatch://" + key + "/comment/" + id + suffix
}

var ownerlessReaders = []struct {
	name    string
	request func(*http.Request)
}{
	{"a person", func(request *http.Request) { request.Header.Set("X-Dispatch-User", "alice") }},
	{"an agent", func(request *http.Request) { request.Header.Set("Authorization", "Bearer agent-token") }},
}

func readTreesAs(handler http.Handler, path string, reader func(*http.Request)) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, path, nil)
	reader(request)
	request.Header.Set(displayTreesHeader, "1")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func requireNoOwnerlessText(t *testing.T, step string, answer *httptest.ResponseRecorder) {
	t.Helper()
	for _, word := range ownerlessWords {
		if strings.Contains(answer.Body.String(), word) {
			t.Errorf("%s: status=%d, and the answer holds %q: %.3000s", step, answer.Code, word, answer.Body.String())
		}
	}
}

func requireOwnerlessRefused(t *testing.T, step string, answer *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	requireNoOwnerlessText(t, step, answer)
	if answer.Code != status || code != "" && refusalCode(answer.Body.Bytes()) != code {
		t.Errorf("%s: status=%d body=%.3000s, want %d %s", step, answer.Code, answer.Body.String(), status, code)
	}
}

func normalizedAnswer(answer *httptest.ResponseRecorder, id, key string) string {
	var headers []string
	for name, values := range answer.Header() {
		headers = append(headers, name+": "+strings.Join(values, ", "))
	}
	slices.Sort(headers)
	whole := strings.ReplaceAll(fmt.Sprintf("%d\n%s\n%s", answer.Code, strings.Join(headers, "\n"), answer.Body.String()), id, "<id>")
	if key == "" {
		return whole
	}
	return strings.ReplaceAll(whole, key, "<key>")
}

func requireControlRead(t *testing.T, step string, answer *httptest.ResponseRecorder, word string) {
	t.Helper()
	requireNoOwnerlessText(t, step, answer)
	if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), word) {
		t.Errorf("%s: status=%d body=%.3000s, want 200 holding %q", step, answer.Code, answer.Body.String(), word)
	}
}

func brokerSession(t *testing.T, tour *routeTour, token string, projects []string) tourCaller {
	t.Helper()
	caller := newBrokerCaller(t)
	answer := liveNamedToken(caller.jkt)
	answer.Session, answer.Projects = tourRecipient, projects
	tour.brokerTokens.Says(token, answer)
	return tourCaller{Token: token, Broker: caller}
}

func inactiveBrokerSession(t *testing.T, tour *routeTour, token string) tourCaller {
	t.Helper()
	caller := newBrokerCaller(t)
	tour.brokerTokens.Says(token, ciphertoken.Introspection{Active: false})
	return tourCaller{Token: token, Broker: caller}
}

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

type ownerlessWalkStep struct {
	route   apiRoute
	name    string
	setup   func(*testing.T, *routeTour) tourRequest
	request tourRequest
}

func (request tourRequest) withID(id string) tourRequest {
	path := maps.Clone(request.Path)
	path["id"] = id
	request.Path = path
	return request
}

func (request tourRequest) namingRun(run string) tourRequest {
	header := request.Header.Clone()
	if header == nil {
		header = http.Header{}
	}
	header.Set(contracts.GoingRunHeader, run)
	request.Header = header
	return request
}

func rootedAtAComment(pattern string) bool {
	return pattern == "/comments/{id}" || strings.HasPrefix(pattern, "/comments/{id}/")
}

func notFoundOf(route apiRoute) (int, string) {
	if route.IDs == nil {
		return 0, ""
	}
	return answerOn(route, route.IDs.NotFound)
}

func answerOn(route apiRoute, code apicode.Code) (int, string) {
	if route.Version == apiV2 {
		return code.Status(), code.Name()
	}
	return code.V1Status(), code.V1Name()
}

func answerMembers(t *testing.T, answer *httptest.ResponseRecorder) []string {
	t.Helper()
	if answer.Body.Len() == 0 {
		return nil
	}
	return slices.Sorted(maps.Keys(decodeBody[map[string]json.RawMessage](t, answer)))
}

// Every route the server mounts whose {id} names a comment, each method, read and write, on /api/v1
// and /api/v2 alike, refuses a comment that has no issue and no document with exactly 403
// THREAD_FORBIDDEN and changes nothing. The fixture's post and reply are written by a person and
// have no issue and no document, the post keeps its first draft in its history, an indexed block
// past the event log's cut and its indexed edges to the issue, the document and the kept comment's
// block, and no row but the post's and the reply's own comment rows, history, blocks, block texts
// and events holds a marker of the thread. The walk takes each route whose table entry names its
// {id} a comment (an idRoute of kind comment) and each whose pattern starts /comments/{id}, and
// fails where the two sets differ, where a route of either has no request, and where a request of
// its own tables, ownerlessV1Requests' and the route tour's steps of /comments/{id}, goes unsent.
// Each request first answers 2xx as it is made, for a comment on an issue, and each read answers
// each control as before, with its own word, under the route's own credential and under each
// credential below that is no refusal's. Then the post's id and the reply's are each sent under:
//   - the route's own credential, a person's (a personal token holding the person scope, as a
//     bearer, where the route refuses a cookie) and a broker-issued token of the session the post
//     mentions that names no project, each refused 403 THREAD_FORBIDDEN, each write under an
//     Idempotency-Key of its own, and each read that takes as_of also at a time after the fixture
//     was written;
//   - a token of that session that names a project, under which each write is refused 403
//     PROJECT_SCOPE by the project check first and each read 403 THREAD_FORBIDDEN;
//   - no credential, a bearer no credential matches, and, on GET /api/v1/comments/{id} and PUT
//     /api/v2/comments/{id}/state, a broker-issued token the broker answers inactive, each answered
//     401 exactly as an id no row has, its headers and body included;
//   - a browser's sign-in with no bearer (X-Dispatch-User, which the test server takes for a
//     browser's person as production takes a sign-in cookie) on a route only a bearer may call,
//     with no Idempotency-Key and no Dispatch-Going-Run, answered the route's refusal of a
//     browser, 403 REPLY_FORBIDDEN, exactly as an id no row has;
//   - on a write, the route's own credential naming in Dispatch-Going-Run a run no one recorded,
//     refused 403 THREAD_FORBIDDEN before the run check's 404.
//
// The /api/v2 document lists THREAD_FORBIDDEN on each operation of /api/v2 that refuses it. No row
// of the database but the proofs and the token use a credential's check records differs once every
// refused request has answered, a delivery attempt or intent the relay no longer works included
// with its claim and its tries, and request_keys holds no row under a key sent. A whole id no row
// has and a short id only the post or the reply holds are each answered the 404 the route's table
// entry names, where the first 8 characters of a comment on an issue are answered as its whole id.
// The id of a direct message that no comment holds is answered on every route exactly as an id no
// row has, under a person's credential, a restricted member's and, on a write that sends a body, a
// person's with a malformed body, which the decoder of /api/v2 answers 400 INVALID_JSON; on a
// write, under the route's own credential naming in Dispatch-Going-Run a run no one recorded,
// without a key and, where its route is keyed, under a key of its own, both 404
// GOING_REQUEST_NOT_FOUND, and the sight gate's 404 once a project is private; on a keyed write, a
// person's two sends of it under one key are answered as two sends of an id no row has under a key
// of its own, the second from the stored answer with Idempotency-Replayed, and neither once a
// project is private. Each write of the walk under such an id, its body announced with Expect:
// 100-continue and held until the later build's copy of the message commits, reads its body before
// it answers and is refused 403 THREAD_FORBIDDEN without a key and, where its route is keyed, under
// a key of its own, which it never claims and under which request_keys then holds no row; the same
// write of another message's id, held and released with no copy, is answered exactly as an id no
// row holds. The state write under the project-naming token is refused 403 PROJECT_SCOPE before it
// reads its body. A write the walk sends with no body sends an empty object under a person's token,
// which its route reads. The thread routes whose {id} names a thread of no kind, PUT
// /api/v1/me/threads/{id}/read and the read and write of a thread's mark, answer each control and
// answer the ownerless thread as they answer the control on the issue; the answers of the session
// the post mentions list each control, which mentions it too, and neither the post nor the reply;
// and every route whose table entry does not name its {id} a comment, sent either ownerless id,
// answers no text of the thread. The refusals and the message's answers hold again once a project
// is private. After every send of the walk, each row of the post's tables that names the post or
// the reply reads as before, and no event the walk appended names either, but for the read marks
// the thread routes write, as they write them for the control. Before the walk's refusals, while no
// project is private, a key sent twice with the post is refused twice rather than replayed, and a
// write of a comment on an issue under that key is answered as a new one and claims the key. With
// the later build's copy of a message committed just after the first run's read, a read of the
// message's id is refused 403 THREAD_FORBIDDEN by the read just around the handler; a keyed write
// held at its body until the copy commits claims no key before its 403; and a keyed write whose
// copy commits just after the second run's read is refused with no Idempotency-Key named on it and
// no row in request_keys.
//
// The writes of /api/v1 that take a body answer a comment on an issue and, on the follower writes
// and PATCH /api/v1/comments/{id}, one on a project document as follows: a body one byte past the
// route's limit is refused 413; the follower writes, whose handler reads no body, answer an Expect:
// 100-continue body never sent with their final 204 and no 100 Continue; a body cut short of its
// declared length is refused 400 INVALID_JSON without a key and, on the edit, 400
// REQUEST_BODY_UNREADABLE under a key of its own, which then holds no row in request_keys. Each
// keyed write of /api/v1 in the walk, under an invalid key or a key in flight, its body announced
// with Expect: 100-continue and never sent, is refused before any 100 Continue. Over a real
// connection, a keyed edit of a comment on an issue sent whole, after which the client closes its
// side, is answered 200, saves the edit and leaves one row under its key, and a repeat of a key in
// flight sent so with another body is answered 422 KEY_REUSED and changes neither the held key's
// row nor the comment.
func TestEveryCommentRouteRefusesAnOwnerlessComment(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]func(*testing.T){
		"a read whose copy commits after the first run":         readOfAMessagesIDWhoseCopyCommitsAfterTheFirstRun,
		"a keyed write held at its body":                        keyedWriteHeldAtItsBody,
		"a keyed write whose copy commits after the second run": keyedWriteWhoseCopyCommitsAfterTheSecondRun,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			row(t)
		})
	}
	thread := newOwnerlessThread(t)
	walk := newOwnerlessWalk(t, thread)
	walk.readEach(t)
	requireBodyPolicy(t, thread, walk.steps)
	walk.refuseRepeat(t)

	awaitBackgroundWrites(t, walk.tour.served)
	ownerlessBefore, walkFrom := thread.ownerlessRows(t), lastEventID(t, walk.tour.database)
	walk.refuseEach(t, false)
	walk.answerShortIDs(t)
	walk.answerAsMissing(t, false)
	walk.holdWrites(t)
	walk.requireDocumented(t)
	marksFrom := lastEventID(t, walk.tour.database)
	walk.markThreads(t)
	marksTo := lastEventID(t, walk.tour.database)
	walk.listAnswers(t)
	walk.sendOtherRoutes(t)
	madePrivateUntilHeld(t, walk.tour, walk.tour.project(t))
	walk.refuseEach(t, true)
	walk.answerAsMissing(t, true)
	thread.requireUnchangedSince(t, ownerlessBefore, walkFrom, marksFrom, marksTo)
}

const messageMarker = "Bramblecote"

type ownerlessWalk struct {
	thread                  ownerlessThread
	tour                    *routeTour
	post, reply             string
	agent, scoped, inactive tourCaller
	asOf                    string
	kinded                  map[string]apiRoute
	steps                   []ownerlessWalkStep
	keyed, stateWrite       int
	message, restricted     string
}

func newOwnerlessWalk(t *testing.T, thread ownerlessThread) *ownerlessWalk {
	tour := thread.tour
	walk := &ownerlessWalk{
		thread: thread, tour: tour, post: thread.post, reply: thread.reply,
		agent:    brokerSession(t, tour, "ownerless-guard-session", nil),
		scoped:   brokerSession(t, tour, "ownerless-guard-project-session", []string{thread.project}),
		inactive: inactiveBrokerSession(t, tour, "ownerless-guard-inactive-session"),
		kinded:   map[string]apiRoute{},
	}
	awaitBackgroundWrites(t, tour.served)
	walk.asOf = databaseNow(t, tour.database.Pool).UTC().Format(time.RFC3339Nano)

	rooted := map[string]apiRoute{}
	for _, route := range tour.served.routes() {
		name := route.Method + " " + route.Pattern
		if route.IDs != nil && route.IDs.Kind == "comment" {
			walk.kinded[name] = route
		}
		if rootedAtAComment(strings.TrimPrefix(route.Pattern, versionPrefix(route.Version))) {
			rooted[name] = route
		}
	}
	for _, name := range slices.Sorted(maps.Keys(walk.kinded)) {
		if _, held := rooted[name]; !held {
			t.Errorf("%s names a comment by its {id}, and its pattern does not start /comments/{id}", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(rooted)) {
		if _, held := walk.kinded[name]; !held {
			t.Errorf("%s starts /comments/{id}, and its table entry does not name its {id} a comment", name)
		}
	}
	walked := maps.Clone(walk.kinded)
	maps.Copy(walked, rooted)

	steps := map[string][]tourStep{}
	for _, step := range tourSteps() {
		steps[step.Method+" "+step.Pattern] = append(steps[step.Method+" "+step.Pattern], step)
	}
	v1Requests := ownerlessV1Requests()
	sent := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(walked)) {
		route := walked[name]
		if !route.columns {
			setup, held := v1Requests[name]
			if !held {
				t.Errorf("%s addresses a comment by its {id}, and ownerlessV1Requests makes no request of it", name)
				continue
			}
			sent[name] = true
			walk.steps = append(walk.steps, ownerlessWalkStep{route: route, name: name, setup: setup})
			continue
		}
		row := route.Method + " " + strings.TrimPrefix(route.Pattern, versionPrefix(route.Version))
		if len(steps[row]) == 0 {
			t.Errorf("%s addresses a comment by its {id}, and the route tour has no step of it", name)
			continue
		}
		sent[row] = true
		for _, step := range steps[row] {
			walk.steps = append(walk.steps, ownerlessWalkStep{route: route, name: name + " " + step.Name, setup: step.Setup})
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
	if len(walk.steps) == 0 {
		t.Fatal("the walk holds no route of a comment")
	}
	for index := range walk.steps {
		walk.steps[index].request = walk.steps[index].setup(t, tour)
	}
	walk.keyed = walk.indexOf(t, "PATCH /api/v2/comments/{id}")
	walk.stateWrite = walk.indexOf(t, "PUT /api/v2/comments/{id}/state")
	walk.message = walk.directMessage(t)
	walk.restricted = "ownerless-guard-restricted@example.com"
	seedMember(t, tour.database, tour.served.deps, walk.restricted, "restricted", tour.project(t))
	return walk
}

func (walk *ownerlessWalk) indexOf(t *testing.T, name string) int {
	t.Helper()
	index := slices.IndexFunc(walk.steps, func(step ownerlessWalkStep) bool { return step.route.Method+" "+step.route.Pattern == name })
	if index < 0 {
		t.Fatalf("the walk holds no %s", name)
	}
	return index
}

func (walk *ownerlessWalk) person(route apiRoute) tourCaller {
	if route.Auth == authBearer {
		return tourBearer(walk.tour.personToken)
	}
	return tourPerson("alice")
}

func (walk *ownerlessWalk) directMessage(t *testing.T) string {
	t.Helper()
	sent := postAgentMessage(t, walk.tour.handler, tourRecipient, map[string]any{"body": messageMarker + " opens a direct message.", "delivery": "btw"}, "alice")
	if sent.Code != http.StatusCreated {
		t.Fatalf("send a direct message: status=%d body=%s", sent.Code, sent.Body.String())
	}
	return decodeBody[model.Message](t, sent).ID
}

func besideOf(private bool) string {
	if private {
		return ", beside a private project"
	}
	return ""
}

func (walk *ownerlessWalk) readEach(t *testing.T) {
	tour := walk.tour
	for _, step := range walk.steps {
		answer := tour.send(t, step.route, step.request, "")
		requireNoOwnerlessText(t, step.name+" of a comment on an issue", answer)
		if answer.Code < http.StatusOK || answer.Code >= http.StatusMultipleChoices {
			t.Errorf("%s of a comment on an issue: status=%d body=%s, want 2xx", step.name, answer.Code, answer.Body.String())
		}
		if step.route.Method != http.MethodGet {
			continue
		}
		for _, control := range walk.thread.controls {
			word := control.marker
			if strings.HasSuffix(step.route.Pattern, "/followers") {
				word = ""
			}
			for _, reader := range []struct {
				under string
				as    tourCaller
			}{
				{"its own credential", step.request.As},
				{"a person's credential", walk.person(step.route)},
				{"the mentioned session's token, which names no project", walk.agent},
				{"a session's token that names a project", walk.scoped},
			} {
				request := step.request.withID(control.id)
				request.As = reader.as
				read := step.name + " of " + control.name + " under " + reader.under
				requireControlRead(t, read, tour.send(t, step.route, request, ""), word)
				if step.route.Read.AsOf == asOfAnswers {
					request.Query = withQueryValue(request.Query, "as_of", walk.asOf)
					requireControlRead(t, read+" as of "+walk.asOf, tour.send(t, step.route, request, ""), word)
				}
			}
		}
	}
}

func (walk *ownerlessWalk) refuseEach(t *testing.T, private bool) {
	tour, beside := walk.tour, besideOf(private)
	type refusedSend struct {
		under    string
		as       tourCaller
		query    url.Values
		status   int
		code     string
		asAbsent bool
		keyless  bool
	}
	awaitBackgroundWrites(t, tour.served)
	before := databaseFingerprint(t, tour.database)
	var keys []string
	inactiveOn := map[string]bool{}
	for _, index := range []int{walk.indexOf(t, "GET /api/v1/comments/{id}"), walk.stateWrite} {
		inactiveOn[walk.steps[index].route.Method+" "+walk.steps[index].route.Pattern] = true
	}
	for _, step := range walk.steps {
		read := step.route.Method == http.MethodGet
		person := walk.person(step.route)
		scopedCode := "PROJECT_SCOPE"
		if read {
			scopedCode = "THREAD_FORBIDDEN"
		}
		query := step.request.Query
		forbidden := http.StatusForbidden
		sends := []refusedSend{
			{under: "its own credential", as: step.request.As, query: query, status: forbidden, code: "THREAD_FORBIDDEN"},
			{under: "a person's credential", as: person, query: query, status: forbidden, code: "THREAD_FORBIDDEN"},
			{under: "the mentioned session's token, which names no project", as: walk.agent, query: query, status: forbidden, code: "THREAD_FORBIDDEN"},
			{under: "a session's token that names a project", as: walk.scoped, query: query, status: forbidden, code: scopedCode},
			{under: "no credential", as: tourCaller{}, query: query, status: http.StatusUnauthorized, asAbsent: true},
			{under: "a bearer no credential matches", as: tourBearer("ownerless-guard-no-such-token"), query: query,
				status: http.StatusUnauthorized, asAbsent: true},
		}
		if name := step.route.Method + " " + step.route.Pattern; inactiveOn[name] {
			inactiveOn[name] = false
			sends = append(sends, refusedSend{under: "a broker-issued token the broker answers inactive", as: walk.inactive, query: query,
				status: http.StatusUnauthorized, asAbsent: true})
		}
		if step.route.Auth == authBearer {
			status, code := answerOn(step.route, apicode.ReplyForbidden)
			sends = append(sends, refusedSend{
				under: "a browser's sign-in with no bearer, the X-Dispatch-User the test server takes for a browser's person",
				as:    tourPerson("alice"), query: query, status: status, code: code, asAbsent: true, keyless: true,
			})
		}
		if step.route.Read.AsOf == asOfAnswers {
			at := withQueryValue(query, "as_of", walk.asOf)
			sends = append(sends,
				refusedSend{under: "a person's credential, as of " + walk.asOf, as: person, query: at, status: forbidden, code: "THREAD_FORBIDDEN"},
				refusedSend{under: "the mentioned session's token, as of " + walk.asOf, as: walk.agent, query: at, status: forbidden, code: "THREAD_FORBIDDEN"},
			)
		}
		for _, id := range []string{walk.post, walk.reply} {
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
				row := step.name + " of " + id + " under " + send.under + beside
				if send.asAbsent {
					absentID, absentKey := uuid.NewString(), key()
					absent := tour.send(t, step.route, request.withID(absentID), absentKey)
					if send.status != 0 && (absent.Code != send.status || send.code != "" && refusalCode(absent.Body.Bytes()) != send.code) {
						t.Errorf("%s of an id no row has under %s%s: status=%d body=%s, want %d %s",
							step.name, send.under, beside, absent.Code, absent.Body.String(), send.status, send.code)
					}
					ownKey := key()
					answer := tour.send(t, step.route, request, ownKey)
					requireNoOwnerlessText(t, row, answer)
					if got, want := normalizedAnswer(answer, id, ownKey), normalizedAnswer(absent, absentID, absentKey); got != want {
						t.Errorf("%s answers otherwise than an id no row has:\n%s\nwant\n%s", row, got, want)
					}
					continue
				}
				requireOwnerlessRefused(t, row, tour.send(t, step.route, request, key()), send.status, send.code)
			}
			if read {
				continue
			}
			request := step.request.withID(id).namingRun(uuid.NewString())
			key := "ownerless-guard-" + uuid.NewString()
			keys = append(keys, key)
			requireOwnerlessRefused(t, step.name+" of "+id+" naming a run no one recorded"+beside, tour.send(t, step.route, request, key),
				http.StatusForbidden, "THREAD_FORBIDDEN")
		}
	}
	awaitBackgroundWrites(t, tour.served)
	after := databaseFingerprint(t, tour.database)
	for _, table := range slices.Sorted(maps.Keys(after)) {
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
}

func (walk *ownerlessWalk) answerShortIDs(t *testing.T) {
	tour, missing := walk.tour, uuid.NewString()
	for _, step := range walk.steps {
		status, code := notFoundOf(step.route)
		for _, id := range []string{missing, walk.post[:8], walk.reply[:8]} {
			requireOwnerlessRefused(t, step.name+" of "+id, tour.send(t, step.route, step.request.withID(id), ""), status, code)
		}
		whole, short := step.setup(t, tour), step.setup(t, tour)
		if step.route.Method == http.MethodGet {
			short = whole
		}
		whole.Key, short.Key = "", ""
		wholeAnswer := tour.send(t, step.route, whole, "")
		shortAnswer := tour.send(t, step.route, short.withID(short.Path["id"][:8]), "")
		row := step.name + " of a comment on an issue by the first 8 characters of its id"
		if step.route.Method == http.MethodGet {
			if got, want := normalizedAnswer(shortAnswer, whole.Path["id"], ""), normalizedAnswer(wholeAnswer, whole.Path["id"], ""); got != want {
				t.Errorf("%s answers otherwise than its whole id:\n%s\nwant\n%s", row, got, want)
			}
		} else if shortAnswer.Code != wholeAnswer.Code {
			t.Errorf("%s: status=%d body=%s, want %d as its whole id answers another such comment: %s",
				row, shortAnswer.Code, shortAnswer.Body.String(), wholeAnswer.Code, wholeAnswer.Body.String())
		}
	}
}

func (walk *ownerlessWalk) requireAnsweredAsAbsent(t *testing.T, row string, send func(id string, absent bool) string) {
	want := send(uuid.NewString(), true)
	got := send(walk.message, false)
	if strings.Contains(got, messageMarker) {
		t.Errorf("%s answers a message's id with its text:\n%s", row, got)
	}
	if got != want {
		t.Errorf("%s answers a message's id that no comment holds otherwise than an id no row holds:\n%s\nwant\n%s", row, got, want)
	}
}

func (walk *ownerlessWalk) answerAsMissing(t *testing.T, private bool) {
	tour, beside := walk.tour, besideOf(private)
	type idSend struct {
		under     string
		as        tourCaller
		malformed bool
	}
	for _, step := range walk.steps {
		person := walk.person(step.route)
		write := step.route.Method != http.MethodGet
		sends := []idSend{{"a person's credential", person, false}, {"a restricted member's credential", tourPerson(walk.restricted), false}}
		if write && step.request.Body != nil {
			sends = append(sends, idSend{"a person's credential, with a malformed body", person, true})
		}
		for _, send := range sends {
			row := step.name + " under " + send.under + beside
			walk.requireAnsweredAsAbsent(t, row, func(id string, absent bool) string {
				request := step.request.withID(id)
				request.As, request.Key = send.as, ""
				sending := tour.request(t, step.route, request, "")
				if send.malformed {
					sending.Body, sending.ContentLength = io.NopCloser(strings.NewReader("{")), 1
				}
				answer := tour.serve(sending)
				if send.malformed && absent && !private && step.route.Version == apiV2 {
					if status, code := answerOn(step.route, apicode.InvalidJSON); answer.Code != status || refusalCode(answer.Body.Bytes()) != code {
						t.Errorf("%s of an id no row holds: status=%d body=%s, want the decoder's %d %s", row, answer.Code, answer.Body.String(), status, code)
					}
				}
				return normalizedAnswer(answer, id, "")
			})
		}
		if write {
			wantStatus, wantCode := answerOn(step.route, apicode.GoingRequestNotFound)
			if private {
				wantStatus, wantCode = notFoundOf(step.route)
			}
			run, keyings := uuid.NewString(), []bool{false}
			if keyedMethod(step.route) {
				keyings = append(keyings, true)
			}
			for _, keyed := range keyings {
				under := "its own credential, naming a run no one recorded, without a key"
				if keyed {
					under = "its own credential, naming a run no one recorded, under a key of its own"
				}
				row := step.name + " under " + under + beside
				walk.requireAnsweredAsAbsent(t, row, func(id string, absent bool) string {
					request := step.request.withID(id).namingRun(run)
					request.Key = ""
					key := ""
					if keyed {
						key = "ownerless-guard-run-" + uuid.NewString()
					}
					answer := tour.send(t, step.route, request, key)
					if absent && (answer.Code != wantStatus || refusalCode(answer.Body.Bytes()) != wantCode) {
						t.Errorf("%s of an id no row holds: status=%d body=%s, want %d %s", row, answer.Code, answer.Body.String(), wantStatus, wantCode)
					}
					return normalizedAnswer(answer, id, key)
				})
			}
		}
		if !keyedMethod(step.route) {
			continue
		}
		row := step.name + " under a person's credential and a key" + beside
		walk.requireAnsweredAsAbsent(t, row, func(id string, absent bool) string {
			key := "ownerless-guard-missing-" + uuid.NewString()
			request := step.request.withID(id)
			request.As = person
			var both []string
			for send := range 2 {
				answer := tour.send(t, step.route, request, key)
				replayed := answer.Header().Get(contracts.IdempotencyReplayedHeader) == "?1"
				if absent && replayed != (send == 1 && !private) {
					t.Errorf("%s, send %d of an id no row holds: %s %v, want it on the second send alone, and on none where a project is private",
						row, send+1, contracts.IdempotencyReplayedHeader, replayed)
				}
				both = append(both, normalizedAnswer(answer, id, key))
			}
			return strings.Join(both, "\nsent again under the key:\n")
		})
	}
}

func (walk *ownerlessWalk) sendHeld(t *testing.T, route apiRoute, request tourRequest, key string) (*heldBody, <-chan *httptest.ResponseRecorder) {
	t.Helper()
	return serveHeld(t, walk.tour.handler, walk.tour.request(t, route, request, key))
}

func (walk *ownerlessWalk) requireNoKeyRow(t *testing.T, row, key string, since int) {
	if claimedSince(walk.tour.statements, since, key) {
		t.Errorf("%s: the keyed layer claimed its key %s before its refusal", row, key)
	}
	var stored int
	if err := walk.tour.database.Pool.QueryRow(context.Background(), `select count(*) from request_keys where idempotency_key = $1`, key).Scan(&stored); err != nil {
		t.Fatalf("count the request keys under %s: %v", key, err)
	}
	if stored != 0 {
		t.Errorf("%s: request_keys holds %d rows under its key, want none", row, stored)
	}
}

func (walk *ownerlessWalk) holdWrites(t *testing.T) {
	walk.holdScopedState(t)
	for _, step := range walk.steps {
		if step.route.Method == http.MethodGet {
			continue
		}
		request, under := step.request, "its own credential"
		request.Key = ""
		if request.Body == nil {
			request.Body, request.As, under = map[string]any{}, tourBearer(walk.tour.personToken), "a person's token and an empty object"
		}
		keys := []string{""}
		if keyedMethod(step.route) {
			keys = append(keys, "ownerless-guard-held-"+uuid.NewString())
		}
		for _, key := range keys {
			name := step.name + " under " + under + ", without a key"
			if key != "" {
				name = step.name + " under " + under + ", with a key"
			}
			t.Run(name, func(t *testing.T) { walk.holdWrite(t, name, step.route, request, key) })
		}
	}
}

func (walk *ownerlessWalk) holdWrite(t *testing.T, name string, route apiRoute, request tourRequest, key string) {
	tour := walk.tour
	id := walk.directMessage(t)
	row := fmt.Sprintf("%s, sent the message %s held at its body until the message's copy committed", name, id)
	since := tour.statements.mark()
	body, served := walk.sendHeld(t, route, request.withID(id), key)
	testwait.UntilBeforeAnswer(t, "it read its body", row, served, body.wasRead)
	seedExec(t, tour.database, "the later build's copy of the message", `
		insert into comments (id, issue_key, artifact_id, author, body)
		select id, null, null, author, body from messages where id = $1
	`, id)
	body.free()
	answer := testwait.Receive(t, row+" to answer", served)
	if strings.Contains(answer.Body.String(), messageMarker) || answer.Code != http.StatusForbidden || refusalCode(answer.Body.Bytes()) != "THREAD_FORBIDDEN" {
		t.Errorf("%s: status=%d body=%s, want 403 THREAD_FORBIDDEN with no text of the message", row, answer.Code, answer.Body.String())
	}
	if key != "" {
		walk.requireNoKeyRow(t, row, key, since)
	}

	twinID, twinKey, absentID, absentKey := walk.directMessage(t), "", uuid.NewString(), ""
	if key != "" {
		twinKey, absentKey = "ownerless-guard-twin-"+uuid.NewString(), "ownerless-guard-twin-"+uuid.NewString()
	}
	twinRow := fmt.Sprintf("%s, sent the message %s held at its body and released with no copy", name, twinID)
	twinBody, twinServed := walk.sendHeld(t, route, request.withID(twinID), twinKey)
	testwait.UntilBeforeAnswer(t, "it read its body", twinRow, twinServed, twinBody.wasRead)
	twinBody.free()
	twin := testwait.Receive(t, twinRow+" to answer", twinServed)
	sending := tour.request(t, route, request.withID(absentID), absentKey)
	sending.Header.Set("Expect", "100-continue")
	absent := tour.serve(sending)
	if got, want := normalizedAnswer(twin, twinID, twinKey), normalizedAnswer(absent, absentID, absentKey); strings.Contains(got, messageMarker) || got != want {
		t.Errorf("%s answers otherwise than an id no row holds:\n%s\nwant\n%s", twinRow, got, want)
	}
}

func (walk *ownerlessWalk) holdScopedState(t *testing.T) {
	step := walk.steps[walk.stateWrite]
	request, key, id := step.request, "ownerless-guard-held-"+uuid.NewString(), walk.directMessage(t)
	request.As, request.Key = walk.scoped, ""
	row := fmt.Sprintf("%s under a session's token that names a project, with a key, sent the message %s with its body held", step.name, id)
	since := walk.tour.statements.mark()
	body, served := walk.sendHeld(t, step.route, request.withID(id), key)
	answer := testwait.Until(t, row+" to answer or read its body", func() (*httptest.ResponseRecorder, bool) {
		if _, read := body.wasRead(); read {
			return nil, true
		}
		select {
		case answer := <-served:
			return answer, true
		default:
			return nil, false
		}
	})
	if answer == nil {
		t.Errorf("%s read its body before its refusal", row)
		body.free()
		answer = testwait.Receive(t, row+" to answer", served)
	}
	if answer.Code != http.StatusForbidden || refusalCode(answer.Body.Bytes()) != "PROJECT_SCOPE" {
		t.Errorf("%s: status=%d body=%s, want 403 PROJECT_SCOPE", row, answer.Code, answer.Body.String())
	}
	walk.requireNoKeyRow(t, row, key, since)
}

func (walk *ownerlessWalk) requireDocumented(t *testing.T) {
	_, v2Document := readOpenAPI(t, apiV2)
	for _, step := range walk.steps {
		if step.route.Version != apiV2 {
			continue
		}
		operation, documented := v2Document.Paths[step.route.Pattern][strings.ToLower(step.route.Method)]
		if _, listed := operation.RefusalCodes["THREAD_FORBIDDEN"]; !documented || !listed {
			t.Errorf("%s answers THREAD_FORBIDDEN, which the /api/v2 document does not list on %s %s", step.name, step.route.Method, step.route.Pattern)
		}
	}
}

func (walk *ownerlessWalk) markThreads(t *testing.T) {
	tour, alice, control := walk.tour, tourPerson("alice"), walk.thread.controls[0]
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
		var want *httptest.ResponseRecorder
		for _, read := range walk.thread.controls {
			answered := tour.send(t, row.route, row.request(read.id), "")
			if answered.Code != row.status {
				t.Errorf("%s of %s: status=%d body=%s, want %d", row.name, read.name, answered.Code, answered.Body.String(), row.status)
			}
			if want == nil {
				want = answered
			}
		}
		answer := tour.send(t, row.route, row.request(walk.post), "")
		requireNoOwnerlessText(t, row.name+" of the ownerless thread", answer)
		if answer.Code != row.status || !slices.Equal(answerMembers(t, answer), answerMembers(t, want)) {
			t.Errorf("%s of the ownerless thread: status=%d body=%s, want %d with the members of %s's: status=%d body=%s",
				row.name, answer.Code, answer.Body.String(), row.status, control.name, want.Code, want.Body.String())
		}
	}
}

func (walk *ownerlessWalk) listAnswers(t *testing.T) {
	tour := walk.tour
	for _, control := range walk.thread.controls {
		awaitPublishedCommentCreated(t, tour.database, control.id)
	}
	answers := dispatchRequest(t, tour.handler, http.MethodGet, "/api/v1/agents/"+tourRecipient+"/answers", nil, "alice")
	requireNoOwnerlessText(t, "GET /api/v1/agents/"+tourRecipient+"/answers", answers)
	listed := decodeBody[displaymodel.SessionAnswersResponse](t, answers)
	at := slices.IndexFunc(listed.Items, func(item displaymodel.SessionAnswerWithTrees) bool {
		return item.ID == walk.post || item.ID == walk.reply
	})
	if answers.Code != http.StatusOK || at >= 0 {
		t.Errorf("GET /api/v1/agents/%s/answers: status=%d, the ownerless thread at item %d, want 200 listing neither %s nor %s: %.3000s",
			tourRecipient, answers.Code, at, walk.post, walk.reply, answers.Body.String())
	}
	for _, control := range walk.thread.controls {
		if !slices.ContainsFunc(listed.Items, func(item displaymodel.SessionAnswerWithTrees) bool { return item.ID == control.id }) {
			t.Errorf("GET /api/v1/agents/%s/answers lists no item of %s %s, which mentions the session: %.3000s",
				tourRecipient, control.name, control.id, answers.Body.String())
		}
	}
}

func (walk *ownerlessWalk) sendOtherRoutes(t *testing.T) {
	tour, other := walk.tour, walk.tour.issue(t).Key
	for _, route := range tour.served.routes() {
		if _, kinded := walk.kinded[route.Method+" "+route.Pattern]; kinded || !strings.Contains(route.Pattern, "{id}") {
			continue
		}
		var body any
		if route.Method != http.MethodGet {
			body = map[string]any{}
		}
		for _, id := range []string{walk.post, walk.reply} {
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
					path[name] = walk.thread.tailBlock
				default:
					path[name] = "x"
				}
			}
			requireNoOwnerlessText(t, route.Method+" "+route.Pattern+" of "+id, tour.send(t, route, tourRequest{Path: path, Body: body, As: walk.person(route)}, ""))
		}
	}
}

func (walk *ownerlessWalk) refuseRepeat(t *testing.T) {
	tour, step := walk.tour, walk.steps[walk.keyed]
	repeated := "ownerless-guard-repeated-" + uuid.NewString()
	for attempt := range 2 {
		answer := tour.send(t, step.route, step.request.withID(walk.post), repeated)
		requireOwnerlessRefused(t, "the keyed edit of the ownerless comment", answer, http.StatusForbidden, "THREAD_FORBIDDEN")
		if replayed := answer.Header().Get(contracts.IdempotencyReplayedHeader); replayed != "" {
			t.Errorf("the keyed edit of the ownerless comment, sent %d times, is answered %s %q: a replay of a refusal", attempt+1, contracts.IdempotencyReplayedHeader, replayed)
		}
	}
	var stored int
	if err := tour.database.Pool.QueryRow(context.Background(), `select count(*) from request_keys where idempotency_key = $1`, repeated).Scan(&stored); err != nil {
		t.Fatalf("count the request keys under %s: %v", repeated, err)
	}
	if stored != 0 {
		t.Errorf("request_keys holds %d rows under the key the keyed edit of the ownerless comment was sent twice under, want none", stored)
	}
	since := tour.statements.mark()
	if answer := tour.send(t, step.route, step.setup(t, tour), repeated); answer.Code != http.StatusOK || answer.Header().Get(contracts.IdempotencyReplayedHeader) != "" {
		t.Errorf("the keyed edit of a comment on an issue under the key the ownerless comment's was refused under: status=%d %s=%q body=%s, want 200, no replay",
			answer.Code, contracts.IdempotencyReplayedHeader, answer.Header().Get(contracts.IdempotencyReplayedHeader), answer.Body.String())
	}
	if !claimedSince(tour.statements, since, repeated) {
		t.Errorf("the keyed edit of a comment on an issue under %s: the tour's statements show no claim of its key", repeated)
	}
}

func (thread ownerlessThread) requireUnchangedSince(t *testing.T, before map[string]string, walkFrom, marksFrom, marksTo int64) {
	awaitBackgroundWrites(t, thread.tour.served)
	after := thread.ownerlessRows(t)
	for _, table := range ownerlessTables {
		if before[table] != after[table] {
			t.Errorf("after the walk the rows of %s that name the post or its reply read %s, want them as before: %s", table, after[table], before[table])
		}
	}
	var named []string
	if err := thread.database.Pool.QueryRow(context.Background(), `
		select coalesce(array_agg(e.type || ' ' || e.payload::text order by e.id), '{}') from events e
		where e.id > $1 and not (e.type = 'user_thread_state.updated' and e.id > $4 and e.id <= $5) and (strpos(e::text, $2) > 0 or strpos(e::text, $3) > 0)
	`, walkFrom, thread.post, thread.reply, marksFrom, marksTo).Scan(&named); err != nil {
		t.Fatalf("read the events of the walk that name the post or its reply: %v", err)
	}
	if len(named) != 0 {
		t.Errorf("the walk appended events that name the post or its reply, want none: %.3000s", strings.Join(named, "\n"))
	}
}

type heldBody struct {
	reached, release   chan struct{}
	reading, releasing sync.Once
	rest               io.Reader
}

func serveHeld(t *testing.T, handler http.Handler, request *http.Request) (*heldBody, <-chan *httptest.ResponseRecorder) {
	t.Helper()
	body := &heldBody{reached: make(chan struct{}), release: make(chan struct{}), rest: request.Body}
	testcleanup.Add(t, body.free)
	request.Body = io.NopCloser(body)
	request.Header.Set("Expect", "100-continue")
	served := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, request)
		served <- answer
	}()
	return body, served
}

func (body *heldBody) Read(p []byte) (int, error) {
	body.reading.Do(func() {
		close(body.reached)
		<-body.release
	})
	return body.rest.Read(p)
}

func (body *heldBody) free() { body.releasing.Do(func() { close(body.release) }) }

func (body *heldBody) wasRead() (struct{}, bool) {
	select {
	case <-body.reached:
		return struct{}{}, true
	default:
		return struct{}{}, false
	}
}

func claimedSince(statements *statementCounter, since int, key string) bool {
	statements.mu.Lock()
	defer statements.mu.Unlock()
	return slices.ContainsFunc(statements.sent[since:], func(statement sentStatement) bool {
		return strings.Contains(statement.sql, "insert into request_keys") && slices.Contains(statement.args, any(key))
	})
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
// post is, read as they did under their own references and under the key no issue holds, each read
// answering its own word.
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
				comment := commentRefUnder(key, thread.post, "")
				block := commentRefUnder(key, thread.post, "#b-"+thread.tailBlock)
				for _, query := range []url.Values{{"to": {comment}}, {"to": {block}}, {"from": {comment}}, {"from": {block}}} {
					step, answer := references(query)
					requireOwnerlessRefused(t, step, answer, http.StatusNotFound, "NOT_FOUND")
				}
			}
			for _, control := range thread.controls {
				for _, ref := range []string{control.ref, commentRefUnder(unheld, control.id, "")} {
					block := control.blockRefUnder(ref)
					for _, read := range []struct {
						query url.Values
						word  string
					}{
						{url.Values{"to": {ref}}, control.marker},
						{url.Values{"to": {block}}, control.marker},
						{url.Values{"from": {ref}}, control.blockRef()},
						{url.Values{"from": {block}}, control.marker},
					} {
						step, answer := references(read.query)
						requireControlRead(t, step, answer, read.word)
					}
				}
			}
			for _, cited := range []string{kept, keptBlock, "dispatch://" + thread.issue, thread.document} {
				step, backlinks := references(url.Values{"to": {cited}})
				requireNoOwnerlessText(t, step, backlinks)
				if body := backlinks.Body.String(); backlinks.Code != http.StatusOK || strings.Contains(body, thread.post) || strings.Contains(body, thread.reply) {
					t.Errorf("%s: status=%d body=%s, want 200 naming no node of the post or its reply", step, backlinks.Code, body)
				}
			}
			step, blockLinks := references(url.Values{"to": {keptBlock}})
			for _, control := range thread.controls {
				if body := blockLinks.Body.String(); !strings.Contains(body, control.id) || !strings.Contains(body, control.tailBlock) {
					t.Errorf("%s: body=%s, want the last block of %s, which cites the block as the post's does", step, body, control.name)
				}
			}
		}

		issueRefs, documentRefs := "/issues/"+thread.issue+"/references", "/artifacts/"+thread.documentID+"/references"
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
				t.Errorf("%s as %s: status=%d body=%s, want 200 naming no node of the post or its reply, and the comment that cites the owner where it lists those",
					path, reader.name, references.Code, body)
			}
		}
		replied := false
		for _, edge := range decodeBody[model.GraphReferences](t, readTreesAs(thread.handler, "/api/v1/references?"+url.Values{"to": {kept}}.Encode(), reader.request)).Edges {
			replied = replied || edge.Node.ID == thread.keptReply
		}
		if !replied {
			t.Errorf("the backlinks of the comment the post cites as %s list no reply of it", reader.name)
		}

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
				t.Errorf("%s as %s: status=%d body=%s, want one member per reference", path, reader.name, answer.Code, answer.Body.String())
				continue
			}
			for index, target := range targets {
				switch want := named[index]; {
				case want.word == "" && (!target.Gone || target.Name != "" || target.TextTree != nil || target.Author != nil):
					t.Errorf("%s as %s: the member of %s is %#v, want it gone with no name, tree or author", path, reader.name, want.ref, target)
				case want.word != "" && (target.Gone || !strings.Contains(target.Name, want.word)):
					t.Errorf("%s as %s: the member of %s is %#v, want its name holding %q", path, reader.name, want.ref, target, want.word)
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
				t.Errorf("%s: status=%d body=%s, want its members answered %v", step, several.Code, several.Body.String(), want)
				continue
			}
			for index, word := range words {
				if !strings.Contains(string(members[index].Body), word) {
					t.Errorf("%s: the member %s answered %s, want it holding %s", step, reads[index], members[index].Body, word)
				}
			}
			var gone displaymodel.ReferenceTargets
			if err := json.Unmarshal(members[2].Body, &gone); err != nil || len(gone.Targets) != 1 || !gone.Targets[0].Gone {
				t.Errorf("%s: its names read answered %s (%v), want the post gone", step, members[2].Body, err)
			}
		}
	}
}

// An id written short names no comment that has no issue and no document: a prefix the post of the
// ownerless thread shares with one comment on an issue names that comment, as a route's id and as a
// reference under the issue's key, and one it shares with two answers 409 ID_AMBIGUOUS listing
// those two alone, as a route's id, as a reference under the issue's key, and as the comment of a
// question map on /api/v1 and of the asks of /api/v2, with no text of it among their first lines.
func TestAShortIDSkipsAnOwnerlessComment(t *testing.T) {
	t.Parallel()
	thread := newOwnerlessThread(t)
	handler, issue := thread.handler, thread.issue
	one, every := thread.post[:13], thread.post[:8]
	group := []byte(thread.post[9:13])
	if group[0] == '0' {
		group[0] = '1'
	} else {
		group[0] = '0'
	}
	alongside, apart := one+"-4000-8000-000000000002", every+"-"+string(group)+"-4000-8000-000000000003"
	for id, body := range map[string]string{alongside: "A first remark on the issue.", apart: "A second remark on the issue."} {
		seedExec(t, thread.database, "a comment on the issue that shares a prefix with the post",
			`insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`, id, issue, idPrefixAuthor, body)
	}
	both := []string{alongside, apart}
	slices.Sort(both)
	reference := func(prefix string) string {
		return url.Values{"to": {"dispatch://" + issue + "/comment/" + prefix}}.Encode()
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
				t.Errorf("%s as %s: status=%d body=%s, want 200 and the comment on the issue that carries the prefix", path, reader.name, answer.Code, answer.Body.String())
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
			slices.Sort(ids)
			if ambiguous.Code != http.StatusConflict || answer.Code != "ID_AMBIGUOUS" || !slices.Equal(ids, both) {
				t.Errorf("%s as %s: status=%d body=%s, want 409 ID_AMBIGUOUS listing the two comments on the issue alone",
					path, reader.name, ambiguous.Code, ambiguous.Body.String())
			}
		}
	}
}
