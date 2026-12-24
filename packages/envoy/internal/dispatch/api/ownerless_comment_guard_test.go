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

func (control ownerlessControl) blockRef() string { return control.ref + "#b-" + control.tailBlock }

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
		written := thread.writeSided(t, control.create, control.marker, control.marker, "A reply to "+control.name+".")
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
	t.Helper()
	ctx := context.Background()
	var authors []string
	var history, tailIndexed, cited int
	if err := thread.database.Pool.QueryRow(ctx, `
		select (select array_agg(c.author ->> 'kind' order by c.id) from comments c where c.id = any($1::uuid[])),
		       (select count(*) from post_body_history h where h.comment_id::text = $2 and strpos(h.body, $3) > 0),
		       (select count(*) from comment_blocks b join comment_block_texts x on x.comment_id = b.comment_id and x.block_id = b.block_id
		        where b.comment_id::text = $2 and b.block_id = $4 and b.position is not null and strpos(x.text, $5) > 0),
		       (select count(distinct r.to_kind || ':' || r.to_id) from refs r
		        where strpos(r.from_id, $2) > 0
		          and (r.to_id = $6 or r.to_id = (select a.ref_key from artifacts a where a.id::text = $7) or strpos(r.to_id, $8) > 0))
	`, []string{thread.post, thread.reply}, thread.post, ownerlessHead+", the first draft.", thread.tailBlock, ownerlessTail,
		thread.issue, thread.documentID, thread.kept).Scan(&authors, &history, &tailIndexed, &cited); err != nil {
		t.Fatalf("read the fixture's side records: %v", err)
	}
	if !slices.Equal(authors, []string{"user", "user"}) {
		t.Errorf("the post and its reply are written by %v, want two people", authors)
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
	return "dispatch://" + thread.issue + "/comment/" + id + suffix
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
// THREAD_FORBIDDEN and changes nothing. The fixture's post and reply are written by a person, the
// post keeps its first draft in its history, an indexed block past the event log's cut and its
// indexed edges to the issue, the document and the kept comment's block, and no other row holds a
// marker of the thread. The walk takes each route whose table entry names its {id} a comment (an
// idRoute of kind comment) and each whose pattern starts /comments/{id}, and fails where the two
// sets differ, where a route of either has no request, and where a request of its own tables,
// ownerlessV1Requests' and the route tour's steps of /comments/{id}, goes unsent. Each request
// first answers 2xx as it is made, for a comment on an issue, and each read answers each control as
// before, with its own word, under the route's own credential and under each credential below that
// is no refusal's. Then the post's id and the reply's are each sent under:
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
// The /api/v2 document lists THREAD_FORBIDDEN on each operation of /api/v2 that refuses it. A key
// sent again is refused again rather than replayed. No row of the database but the proofs and the
// token use a credential's check records differs once every refused request has answered, a
// delivery attempt or intent the relay no longer works included with its claim and its tries,
// request_keys holds no row under a key sent, and a write of a comment on an issue under a key sent
// with the post is answered as a new one. A whole id no row has and a short id only the post or the
// reply holds are each answered the 404 the route's table entry names, where the first 8
// characters of a comment on an issue are answered as its whole id. The id of a direct message
// that no comment holds is answered on every route exactly as an id no row has, under a person's
// credential, a restricted member's and, on a write that sends a body, a person's with a malformed
// body; on a write, under the route's own credential naming in Dispatch-Going-Run a run no one
// recorded, without a key and, where its route is keyed, under a key of its own, both 404
// GOING_REQUEST_NOT_FOUND while no project is private; on a keyed write, a person's two sends of it
// under one key are answered as two sends of an id no row has under a key of its own, the second,
// while no project is private, from the stored answer with Idempotency-Replayed. Each write of the
// walk under such an id, its body announced with Expect: 100-continue and held until the later
// build's copy of the message commits, reads its body before it answers and is refused 403
// THREAD_FORBIDDEN without a key and, where its route is keyed, under a key of its own, which it
// never claims and under which request_keys then holds no row; the same write of another message's
// id, held and released with no copy, is answered exactly as an id no row holds, and the state
// write under the project-naming token, refused 403 PROJECT_SCOPE before it reads its body, is
// answered so with no copy too. A write the walk sends with no body sends an empty object under a
// person's token, which its route reads. The thread routes whose {id} names a thread of no kind,
// PUT /api/v1/me/threads/{id}/read and the read and write of a thread's mark, answer each control
// and answer the ownerless thread as they answer the control on the issue; the answers of the
// session the post mentions list each control, which mentions it too, and neither the post nor
// the reply; and every other route whose pattern holds {id}, sent either ownerless id, answers no
// text of the thread. The refusals and the message's answers hold again once a project is private.
// After every send of the walk, each row of the post's tables that names the post or the reply
// reads as before, and no event the walk appended names either, but for the read marks the thread
// routes write, as they write them for the control. With the later build's copy of a message
// committed just after the first run's read, a read of the message's id is refused 403
// THREAD_FORBIDDEN by the read just around the handler; a keyed write held at its body until the
// copy commits claims no key before its 403; and a keyed write whose copy commits just after the
// second run's read is refused with no Idempotency-Key named on it and no row in request_keys.
//
// The writes of /api/v1 that take a body keep main's answers for a comment on an issue and, on the
// follower writes and PATCH /api/v1/comments/{id}, for one on a project document: a body one byte
// past the route's limit is refused 413; the follower writes, whose handler reads no body, answer
// an Expect: 100-continue body never sent with their final 204 and no 100 Continue; a body cut
// short of its declared length is refused 400 INVALID_JSON without a key and, on the edit, 400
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
		if step.route.Method != http.MethodGet {
			continue
		}
		person := tourPerson("alice")
		if step.route.Auth == authBearer {
			person = tourBearer(tour.personToken)
		}
		for _, control := range thread.controls {
			word := control.marker
			if strings.HasSuffix(step.route.Pattern, "/followers") {
				word = ""
			}
			for _, reader := range []struct {
				under string
				as    tourCaller
			}{
				{"its own credential", step.request.As},
				{"a person's credential", person},
				{"the mentioned session's token, which names no project", agent},
				{"a session's token that names a project", scoped},
			} {
				request := step.request.withID(control.id)
				request.As = reader.as
				read := step.name + " of " + control.name + " under " + reader.under
				requireControlRead(t, read, tour.send(t, step.route, request, ""), word)
				if step.route.Read.AsOf == asOfAnswers {
					request.Query = withQueryValue(request.Query, "as_of", asOf)
					requireControlRead(t, read+" as of "+asOf, tour.send(t, step.route, request, ""), word)
				}
			}
		}
	}
	requireBodyPolicy(t, thread, walk)

	keyed := slices.IndexFunc(walk, func(step ownerlessWalkStep) bool {
		return step.route.Method+" "+step.route.Pattern == "PATCH /api/v2/comments/{id}"
	})
	if keyed < 0 {
		t.Fatal("the walk holds no PATCH /api/v2/comments/{id}")
	}
	inactive := inactiveBrokerSession(t, tour, "ownerless-guard-inactive-session")
	type refusedSend struct {
		under    string
		as       tourCaller
		query    url.Values
		status   int
		code     string
		asAbsent bool
		keyless  bool
	}
	refuseEach := func(beside string) {
		awaitBackgroundWrites(t, tour.served)
		before := databaseFingerprint(t, tour.database)
		var keys []string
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
				status, code := answerOn(step.route, apicode.ReplyForbidden)
				sends = append(sends, refusedSend{
					under: "a browser's sign-in with no bearer, the X-Dispatch-User the test server takes for a browser's person",
					as:    tourPerson("alice"), query: query, status: status, code: code, asAbsent: true, keyless: true,
				})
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
	refuseRepeat := func(beside string) string {
		repeated := "ownerless-guard-repeated-" + uuid.NewString()
		for attempt := range 2 {
			answer := tour.send(t, walk[keyed].route, walk[keyed].request.withID(post), repeated)
			requireOwnerlessRefused(t, "the keyed edit of the ownerless comment"+beside, answer, http.StatusForbidden, "THREAD_FORBIDDEN")
			if replayed := answer.Header().Get(contracts.IdempotencyReplayedHeader); replayed != "" {
				t.Errorf("the keyed edit of the ownerless comment%s, sent %d times, is answered %s %q: a replay of a refusal", beside, attempt+1, contracts.IdempotencyReplayedHeader, replayed)
			}
		}
		var stored int
		if err := tour.database.Pool.QueryRow(context.Background(), `select count(*) from request_keys where idempotency_key = $1`, repeated).Scan(&stored); err != nil {
			t.Fatalf("count the request keys under %s: %v", repeated, err)
		}
		if stored != 0 {
			t.Errorf("request_keys holds %d rows under the key the keyed edit of the ownerless comment was sent twice under%s, want none", stored, beside)
		}
		return repeated
	}
	awaitBackgroundWrites(t, tour.served)
	ownerlessBefore, walkFrom := thread.ownerlessRows(t), lastEventID(t, tour.database)
	refuseEach("")
	repeated := refuseRepeat("")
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
	answeredAsMissing := func(beside string, sightFirst bool) {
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
						t.Errorf("%s of the message %s under %s%s answered its text: %s", step.name, id, send.under, beside, answer.Body.String())
					}
					answers[id] = normalizedAnswer(answer, id, "")
				}
				if answers[message] != answers[absent] {
					t.Errorf("%s under %s%s answers a message's id that no comment holds otherwise than an id no row holds:\n%s\nwant\n%s",
						step.name, send.under, beside, answers[message], answers[absent])
				}
			}
			if step.route.Method != http.MethodGet {
				goneRun, goneCode := answerOn(step.route, apicode.GoingRequestNotFound)
				run, keyings := uuid.NewString(), []bool{false}
				if keyedMethod(step.route) {
					keyings = append(keyings, true)
				}
				for _, keyed := range keyings {
					under := "its own credential, naming a run no one recorded, without a key"
					if keyed {
						under = "its own credential, naming a run no one recorded, under a key of its own"
					}
					absent := uuid.NewString()
					answers := map[string]string{}
					for _, id := range []string{absent, message} {
						request := step.request.withID(id).namingRun(run)
						request.Key = ""
						key := ""
						if keyed {
							key = "ownerless-guard-run-" + uuid.NewString()
						}
						answer := tour.send(t, step.route, request, key)
						if strings.Contains(answer.Body.String(), messageMarker) {
							t.Errorf("%s of the message %s under %s%s answered its text: %s", step.name, id, under, beside, answer.Body.String())
						}
						if id == absent && !sightFirst && (answer.Code != goneRun || refusalCode(answer.Body.Bytes()) != goneCode) {
							t.Errorf("%s of an id no row holds under %s%s: status=%d body=%s, want %d %s",
								step.name, under, beside, answer.Code, answer.Body.String(), goneRun, goneCode)
						}
						answers[id] = normalizedAnswer(answer, id, key)
					}
					if answers[message] != answers[absent] {
						t.Errorf("%s under %s%s answers a message's id that no comment holds otherwise than an id no row holds:\n%s\nwant\n%s",
							step.name, under, beside, answers[message], answers[absent])
					}
				}
			}
			if !keyedMethod(step.route) {
				continue
			}
			absent := uuid.NewString()
			repeats := map[string]string{}
			for _, id := range []string{absent, message} {
				key := "ownerless-guard-missing-" + uuid.NewString()
				request := step.request.withID(id)
				request.As = person
				var both []string
				for send := range 2 {
					answer := tour.send(t, step.route, request, key)
					if strings.Contains(answer.Body.String(), messageMarker) {
						t.Errorf("%s of the message %s under a key%s answered its text: %s", step.name, id, beside, answer.Body.String())
					}
					if replayed := answer.Header().Get(contracts.IdempotencyReplayedHeader); !sightFirst && (send == 1) != (replayed == "?1") {
						t.Errorf("%s of %s under a person's credential and a key%s, send %d: %s=%q, want ?1 on the second send alone, its stored answer",
							step.name, id, beside, send+1, contracts.IdempotencyReplayedHeader, replayed)
					}
					both = append(both, normalizedAnswer(answer, id, key))
				}
				repeats[id] = strings.Join(both, "\nsent again under the key:\n")
			}
			if repeats[message] != repeats[absent] {
				t.Errorf("%s under a person's credential and a key%s answers a message's id that no comment holds otherwise than an id no row holds:\n%s\nwant\n%s",
					step.name, beside, repeats[message], repeats[absent])
			}
		}
	}
	answeredAsMissing("", false)

	type heldSend struct {
		name       string
		route      apiRoute
		request    tourRequest
		key        string
		code       string
		beforeBody bool
	}
	stateWrite := slices.IndexFunc(walk, func(step ownerlessWalkStep) bool {
		return step.route.Method+" "+step.route.Pattern == "PUT /api/v2/comments/{id}/state"
	})
	if stateWrite < 0 {
		t.Fatal("the walk holds no PUT /api/v2/comments/{id}/state")
	}
	scopedState := walk[stateWrite].request
	scopedState.As = scoped
	heldSends := []heldSend{{
		name: walk[stateWrite].name + " under a session's token that names a project, with a key", route: walk[stateWrite].route,
		request: scopedState, key: "ownerless-guard-held-" + uuid.NewString(), code: "PROJECT_SCOPE", beforeBody: true,
	}}
	for _, step := range walk {
		if step.route.Method == http.MethodGet {
			continue
		}
		request, under := step.request, "its own credential"
		request.Key = ""
		if request.Body == nil {
			request.Body, request.As, under = map[string]any{}, tourBearer(tour.personToken), "a person's token and an empty object"
		}
		name := step.name + " under " + under
		heldSends = append(heldSends, heldSend{name: name + ", without a key", route: step.route, request: request, code: "THREAD_FORBIDDEN"})
		if keyedMethod(step.route) {
			heldSends = append(heldSends, heldSend{name: name + ", with a key", route: step.route, request: request,
				key: "ownerless-guard-held-" + uuid.NewString(), code: "THREAD_FORBIDDEN"})
		}
	}
	sendHeld := func(held heldSend, row, id, key string, copied bool) *httptest.ResponseRecorder {
		t.Helper()
		sending := tour.request(t, held.route, held.request.withID(id), key)
		sending.Header.Set("Expect", "100-continue")
		body := holdBody(row, sending.Body)
		sending.Body = io.NopCloser(body)
		served := make(chan *httptest.ResponseRecorder, 1)
		go func() { served <- tour.serve(sending) }()
		answer, read := body.first(t, served)
		switch {
		case read && held.beforeBody:
			t.Errorf("%s read its body before its refusal", row)
		case read && copied:
			seedExec(t, tour.database, "the later build's copy of the message", `
				insert into comments (id, issue_key, artifact_id, author, body)
				select id, null, null, author, body from messages where id = $1
			`, id)
		case answer != nil && !held.beforeBody:
			t.Errorf("%s answered before it read its body: status=%d body=%s", row, answer.Code, answer.Body.String())
			return nil
		}
		if read {
			close(body.release)
			answer = awaitHeldAnswer(t, row, served)
		}
		return answer
	}
	for _, held := range heldSends {
		id := directMessage()
		row := fmt.Sprintf("%s, sent the message %s held at its body until the message's copy committed", held.name, id)
		if held.beforeBody {
			row = fmt.Sprintf("%s, sent the message %s with its body held", held.name, id)
		}
		since := tour.statements.mark()
		if answer := sendHeld(held, row, id, held.key, true); answer != nil {
			if strings.Contains(answer.Body.String(), messageMarker) || answer.Code != http.StatusForbidden || refusalCode(answer.Body.Bytes()) != held.code {
				t.Errorf("%s: status=%d body=%s, want 403 %s with no text of the message", row, answer.Code, answer.Body.String(), held.code)
			}
		}
		if held.key != "" {
			if claimedSince(tour.statements, since, held.key) {
				t.Errorf("%s: the keyed layer claimed its key %s before its refusal", row, held.key)
			}
			var stored int
			if err := tour.database.Pool.QueryRow(context.Background(), `select count(*) from request_keys where idempotency_key = $1`, held.key).Scan(&stored); err != nil {
				t.Fatalf("count the request keys under %s: %v", held.key, err)
			}
			if stored != 0 {
				t.Errorf("%s: request_keys holds %d rows under its key, want none", row, stored)
			}
		}

		twinID, twinKey, absentID, absentKey := directMessage(), "", uuid.NewString(), ""
		if held.key != "" {
			twinKey, absentKey = "ownerless-guard-twin-"+uuid.NewString(), "ownerless-guard-twin-"+uuid.NewString()
		}
		twinRow := fmt.Sprintf("%s, sent the message %s held at its body and released with no copy", held.name, twinID)
		twin := sendHeld(held, twinRow, twinID, twinKey, false)
		if twin == nil {
			continue
		}
		if held.beforeBody {
			if twin.Code != http.StatusForbidden || refusalCode(twin.Body.Bytes()) != held.code {
				t.Errorf("%s: status=%d body=%s, want 403 %s", twinRow, twin.Code, twin.Body.String(), held.code)
			}
			continue
		}
		sending := tour.request(t, held.route, held.request.withID(absentID), absentKey)
		sending.Header.Set("Expect", "100-continue")
		absent := tour.serve(sending)
		if got, want := normalizedAnswer(twin, twinID, twinKey), normalizedAnswer(absent, absentID, absentKey); strings.Contains(got, messageMarker) || got != want {
			t.Errorf("%s answers otherwise than an id no row holds:\n%s\nwant\n%s", twinRow, got, want)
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
	marksFrom := lastEventID(t, tour.database)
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
		for _, read := range thread.controls {
			answered := tour.send(t, row.route, row.request(read.id), "")
			if answered.Code != row.status {
				t.Errorf("%s of %s: status=%d body=%s, want %d", row.name, read.name, answered.Code, answered.Body.String(), row.status)
			}
			if want == nil {
				want = answered
			}
		}
		answer := tour.send(t, row.route, row.request(post), "")
		requireNoOwnerlessText(t, row.name+" of the ownerless thread", answer)
		if answer.Code != row.status || !slices.Equal(answerMembers(t, answer), answerMembers(t, want)) {
			t.Errorf("%s of the ownerless thread: status=%d body=%s, want %d with the members of %s's: status=%d body=%s",
				row.name, answer.Code, answer.Body.String(), row.status, control.name, want.Code, want.Body.String())
		}
	}

	marksTo := lastEventID(t, tour.database)
	for _, control := range thread.controls {
		awaitPublishedCommentCreated(t, tour.database, control.id)
	}
	answers := dispatchRequest(t, tour.handler, http.MethodGet, "/api/v1/agents/"+tourRecipient+"/answers", nil, "alice")
	requireNoOwnerlessText(t, "GET /api/v1/agents/"+tourRecipient+"/answers", answers)
	listed := decodeBody[displaymodel.SessionAnswersResponse](t, answers)
	at := slices.IndexFunc(listed.Items, func(item displaymodel.SessionAnswerWithTrees) bool { return item.ID == post || item.ID == reply })
	if answers.Code != http.StatusOK || at >= 0 {
		t.Errorf("GET /api/v1/agents/%s/answers: status=%d, the ownerless thread at item %d, want 200 listing neither %s nor %s: %.3000s",
			tourRecipient, answers.Code, at, post, reply, answers.Body.String())
	}
	for _, control := range thread.controls {
		if !slices.ContainsFunc(listed.Items, func(item displaymodel.SessionAnswerWithTrees) bool { return item.ID == control.id }) {
			t.Errorf("GET /api/v1/agents/%s/answers lists no item of %s %s, which mentions the session: %.3000s",
				tourRecipient, control.name, control.id, answers.Body.String())
		}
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

	madePrivateUntilHeld(t, tour, tour.project(t))
	refuseEach(", beside a private project")
	refuseRepeat(", beside a private project")
	answeredAsMissing(", beside a private project", true)

	awaitBackgroundWrites(t, tour.served)
	ownerlessAfter := thread.ownerlessRows(t)
	for _, table := range ownerlessTables {
		if ownerlessBefore[table] != ownerlessAfter[table] {
			t.Errorf("after the walk the rows of %s that name the post or its reply read %s, want them as before: %s",
				table, ownerlessAfter[table], ownerlessBefore[table])
		}
	}
	var named []string
	if err := tour.database.Pool.QueryRow(context.Background(), `
		select coalesce(array_agg(e.type || ' ' || e.payload::text order by e.id), '{}') from events e
		where e.id > $1 and not (e.type = 'user_thread_state.updated' and e.id > $4 and e.id <= $5) and (strpos(e::text, $2) > 0 or strpos(e::text, $3) > 0)
	`, walkFrom, post, reply, marksFrom, marksTo).Scan(&named); err != nil {
		t.Fatalf("read the events of the walk that name the post or its reply: %v", err)
	}
	if len(named) != 0 {
		t.Errorf("the walk appended events that name the post or its reply, want none: %.3000s", strings.Join(named, "\n"))
	}
}

const heldRowBound = time.Minute

type heldBody struct {
	row              string
	reached, release chan struct{}
	once             sync.Once
	unreleased       error
	rest             io.Reader
}

func holdBody(row string, rest io.Reader) *heldBody {
	return &heldBody{row: row, reached: make(chan struct{}), release: make(chan struct{}), rest: rest}
}

func (body *heldBody) Read(p []byte) (int, error) {
	body.once.Do(func() {
		close(body.reached)
		if _, released := testwait.Within(body.release, heldRowBound); !released {
			body.unreleased = fmt.Errorf("%s: the test did not release the held body within %s", body.row, heldRowBound)
		}
	})
	if body.unreleased != nil {
		return 0, body.unreleased
	}
	return body.rest.Read(p)
}

func (body *heldBody) first(t *testing.T, served <-chan *httptest.ResponseRecorder) (*httptest.ResponseRecorder, bool) {
	t.Helper()
	bound := time.NewTimer(heldRowBound)
	defer bound.Stop()
	select {
	case <-body.reached:
		return nil, true
	case answer := <-served:
		return answer, false
	case <-bound.C:
		t.Errorf("%s neither read its body nor answered within %s", body.row, heldRowBound)
		return nil, false
	}
}

func awaitHeldAnswer(t *testing.T, row string, served <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	answer, answered := testwait.Within(served, heldRowBound)
	if !answered {
		t.Errorf("%s did not answer within %s of its body's release", row, heldRowBound)
	}
	return answer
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
				for _, read := range []struct {
					query url.Values
					word  string
				}{
					{url.Values{"to": {control.ref}}, control.reply},
					{url.Values{"to": {control.blockRef()}}, control.marker},
					{url.Values{"from": {control.ref}}, control.blockRef()},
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
