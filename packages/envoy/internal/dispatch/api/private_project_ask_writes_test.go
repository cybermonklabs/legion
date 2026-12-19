// private_project_ask_writes_test.go holds the requests for one ask to the rule INFRA-6168 states
// for a private project's records: a person who does not read the project gets, for a read of one
// of its asks or a write to it, exactly the answer of the same request for an ask that does not
// exist, and the write changes nothing. Each route the hidden-target layer holds (seenTargetOf) and
// each whose path names an ask by its id is in the walk without any list naming it: among them a
// reply in the ask's thread and a comment on its issue, which answer as for an issue that does not
// exist. So are the writes that name the ask in their body: Define of its words, the caller's
// batch of marks on it and its thread, and the Inbox's dismissal of its thread. One row reads an
// ask on a file of an agent's conversation, which no project owns, by a caller the access rule of
// an ask (access.ItemOwnerClause) holds it from: that conversation's party, its session, reads it.
// A request with no credential, of each route the hidden-target layer holds, is refused as one
// that did not authenticate, 401 NO_IDENTITY, and never 500.
package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

const (
	// missingAsk is an ask id that no ask holds.
	missingAsk = "0f8fad5b-d9cb-469f-a165-70867728950e"
	// askFollowerSession is the session the follower routes name.
	askFollowerSession = "abcdef0123456789"
)

// askWrite is one request that names an ask: the route ("<method> <pattern>"), its path with {id}
// standing for the ask and {key} for its issue, and the body it takes, {ask} standing for the ask,
// {event} for its answer's event and {soon} for a time half a minute ahead of the request. What the
// ask holds before its project turns private is what the request needs to change or read
// something: a person's answer (answered), the follower session (followed), the caller's snooze
// (snoozed), or the caller's reply in its thread (replied). An ask on a file of an agent's
// conversation (onFile), which no project owns, stands on no issue: its own session reads it, and
// the unlisted person does not (access.ItemOwnerClause, by the conversation's party, that session).
// A row by its short id (short) names the ask by its first 8 hex digits, which the prefix layer
// resolves before the route runs, against a missing ask's first 8; a twin row's ask shares those 8
// with a second ask of the same conversation, so a caller who sees both is answered that the
// prefix names two (ID_AMBIGUOUS).
type askWrite struct {
	route, path, body                                         string
	answered, followed, snoozed, replied, onFile, short, twin bool
}

// name is write's name in the walk's rows: its route, its path, its body and what it was prepared
// with.
func (write askWrite) name() string {
	name := write.route + " at " + write.path
	if write.body != "" {
		name += " with " + write.body
	}
	for _, held := range []struct {
		name  string
		holds bool
	}{
		{"answered", write.answered}, {"followed", write.followed}, {"snoozed", write.snoozed}, {"replied", write.replied},
		{"on a conversation's file", write.onFile}, {"by its short id", write.short}, {"beside a second ask of that short id", write.twin},
	} {
		if held.holds {
			name += ", " + held.name
		}
	}
	return name
}

// askWrites are the requests the walk sends, each with a body its route takes.
func askWrites() []askWrite {
	snooze := fmt.Sprintf(`{"snoozed_until":%q}`, time.Now().Add(48*time.Hour).UTC().Format(time.RFC3339))
	readThrough := `{"read_through":"{soon}"}`
	follower := "/followers/" + askFollowerSession
	reword := `{"question":"Reworded by a person who does not read its project?"}`
	marks := func(item string) string { return `{"items":[` + item + `]}` }
	snoozeItem := fmt.Sprintf(`{"kind":"ask","id":"{ask}","snoozed_until":%q}`, time.Now().Add(48*time.Hour).UTC().Format(time.RFC3339))
	threadItem := `{"kind":"thread","id":"{ask}","read_through":"{soon}"}`
	reply := `{"body":"A reply in the thread.","ask_id":"{ask}"}`
	comment := `{"body":"A comment on the ask's issue."}`
	return []askWrite{
		{route: "GET /api/v1/asks/{id}", path: "/api/v1/asks/{id}", answered: true},
		{route: "GET /api/v1/asks/{id}/followers", path: "/api/v1/asks/{id}/followers", followed: true},
		{route: "GET /api/v2/asks/{id}", path: "/api/v2/asks/{id}?include=thread", answered: true},
		{route: "GET /api/v2/me/marks/{kind}/{id}", path: "/api/v2/me/marks/ask/{id}", snoozed: true},
		{route: "GET /api/v2/me/marks/{kind}/{id}", path: "/api/v2/me/marks/thread/{id}", replied: true},
		{route: "PATCH /api/v1/asks/{id}", path: "/api/v1/asks/{id}", body: reword},
		{route: "PUT /api/v1/asks/{id}/agreement", path: "/api/v1/asks/{id}/agreement", body: `{"answer_event_id":{event},"agreed":true}`, answered: true},
		{route: "POST /api/v1/asks/{id}/answer", path: "/api/v1/asks/{id}/answer", body: `{"text":"Ship it.","expected_edited_at":null}`},
		{route: "PUT /api/v1/asks/{id}/asked-of", path: "/api/v1/asks/{id}/asked-of", body: `{"asked_of":"carol@example.com"}`},
		{route: "POST /api/v1/asks/{id}/decline", path: "/api/v1/asks/{id}/decline", body: `{"note":"Not mine to answer."}`},
		{route: "PUT /api/v1/asks/{id}/followers/{session_id}", path: "/api/v1/asks/{id}" + follower, body: `{}`},
		{route: "DELETE /api/v1/asks/{id}/followers/{session_id}", path: "/api/v1/asks/{id}" + follower, body: `{}`, followed: true},
		{route: "POST /api/v1/asks/{id}/resolve", path: "/api/v1/asks/{id}/resolve", body: `{"kind":"resolved","reason":"Answered elsewhere."}`},
		{route: "POST /api/v1/asks/{id}/rewrites", path: "/api/v1/asks/{id}/rewrites", body: ``},
		{route: "PUT /api/v1/me/asks/{id}/snooze", path: "/api/v1/me/asks/{id}/snooze", body: snooze},
		{route: "DELETE /api/v1/me/asks/{id}/snooze", path: "/api/v1/me/asks/{id}/snooze", body: ``, snoozed: true},
		{route: "PUT /api/v1/me/threads/{id}/read", path: "/api/v1/me/threads/{id}/read", body: readThrough, replied: true},
		{route: "POST /api/v1/me/inbox/dismiss", path: "/api/v1/me/inbox/dismiss", body: `{"threads":["reply:{ask}"],"seen_replies":{"reply:{ask}":{"version":0}}}`, replied: true},
		{route: "PATCH /api/v2/asks/{id}", path: "/api/v2/asks/{id}", body: reword},
		{route: "PUT /api/v2/asks/{id}/followers/{session_id}", path: "/api/v2/asks/{id}" + follower, body: `{}`},
		{route: "DELETE /api/v2/asks/{id}/followers/{session_id}", path: "/api/v2/asks/{id}" + follower, body: `{}`, followed: true},
		{route: "POST /api/v2/asks/{id}/rewrites", path: "/api/v2/asks/{id}/rewrites", body: ``},
		{route: "PUT /api/v2/asks/{id}/state", path: "/api/v2/asks/{id}/state", body: `{"state":"resolved","reason":"Answered elsewhere."}`},
		{route: "PATCH /api/v2/me/marks/{kind}/{id}", path: "/api/v2/me/marks/ask/{id}", body: snooze},
		{route: "PATCH /api/v2/me/marks/{kind}/{id}", path: "/api/v2/me/marks/thread/{id}", body: readThrough, replied: true},
		{route: "PATCH /api/v2/me/marks", path: "/api/v2/me/marks", body: marks(snoozeItem)},
		{route: "PATCH /api/v2/me/marks", path: "/api/v2/me/marks", body: marks(`{"kind":"ask","id":"{ask}","snoozed_until":null}`), snoozed: true},
		{route: "PATCH /api/v2/me/marks", path: "/api/v2/me/marks", body: marks(threadItem)},
		{route: "PATCH /api/v2/me/marks", path: "/api/v2/me/marks", body: marks(threadItem), replied: true},
		{route: "POST /api/v1/issues/{key}/comments", path: "/api/v1/issues/{key}/comments", body: reply},
		{route: "POST /api/v1/issues/{key}/comments", path: "/api/v1/issues/{key}/comments", body: comment},
		{route: "POST /api/v2/issues/{key}/comments", path: "/api/v2/issues/{key}/comments", body: reply},
		{route: "POST /api/v2/issues/{key}/comments", path: "/api/v2/issues/{key}/comments", body: comment},
		{route: "POST /api/v1/definitions", path: "/api/v1/definitions", body: `{"ask_id":"{ask}","words":["node"]}`},
		{route: "POST /api/v2/definitions", path: "/api/v2/definitions", body: `{"ask_id":"{ask}","words":["node"]}`},
		// The ask on a conversation's file holds no opening event and no node, which the whole ask's
		// read needs; its followers read stands on the ask's row alone.
		{route: "GET /api/v1/asks/{id}/followers", path: "/api/v1/asks/{id}/followers", onFile: true},
		// The prefix layer resolves a short id before any route runs, so one route reads each kind
		// of ask by it: the private project's, the conversation file's, and a file's that shares its
		// short id with a second ask.
		{route: "GET /api/v1/asks/{id}/followers", path: "/api/v1/asks/{id}/followers", short: true},
		{route: "GET /api/v1/asks/{id}/followers", path: "/api/v1/asks/{id}/followers", onFile: true, short: true},
		{route: "GET /api/v1/asks/{id}/followers", path: "/api/v1/asks/{id}/followers", onFile: true, short: true, twin: true},
	}
}

// askCaller is a credential the walk sends each request with: hidden presents the unlisted
// person's, and control the listed person's, each as that credential is presented. refuses is the
// refusal each route it names ("<method> <pattern>") answers this kind of credential whatever ask
// it names, so the control is refused there too: a session's token edits only the asks its
// session asked (NOT_AUTHOR) and follows for no other session (FOLLOWER_FORBIDDEN). A route that
// needs a scope the credential lacks refuses it too, before it reads anything (refusedForScope).
type askCaller struct {
	name            string
	hidden, control func(*http.Request)
	refuses         map[string]apicode.Code
}

// askCallers are the walk's credentials: the person's sign-in at a browser, and the person's broker
// token that names the private project, whose list covers it and whose person decides what it
// reads (access.Resolve).
func (rig *privateProjectRig) askCallers(t *testing.T) []askCaller {
	t.Helper()
	browser := func(login string) func(*http.Request) {
		return func(r *http.Request) { r.Header.Set("X-Dispatch-User", login) }
	}
	return []askCaller{
		{name: "at a browser", hidden: browser(unlistedPerson), control: browser(listedPerson)},
		{name: "by a broker token naming the private project", hidden: rig.presenting(t, rig.namingTokenOf(unlistedPerson)),
			control: rig.presenting(t, rig.namingTokenOf(listedPerson)), refuses: map[string]apicode.Code{
				"PATCH /api/v1/asks/{id}":                         apicode.NotAuthor,
				"PATCH /api/v2/asks/{id}":                         apicode.NotAuthor,
				"PUT /api/v1/asks/{id}/followers/{session_id}":    apicode.FollowerForbidden,
				"DELETE /api/v1/asks/{id}/followers/{session_id}": apicode.FollowerForbidden,
				"PUT /api/v2/asks/{id}/followers/{session_id}":    apicode.FollowerForbidden,
				"DELETE /api/v2/asks/{id}/followers/{session_id}": apicode.FollowerForbidden,
			}},
	}
}

func newPrivateAskRig(t *testing.T) *privateProjectRig {
	t.Helper()
	stand := modeltest.New(t,
		modeltest.Rule{Contains: rewriteMarker, Reply: modeltest.Reply{Text: keptRewrite(t)}},
		modeltest.Rule{Contains: defineMarker, Reply: modeltest.Reply{Text: `{"definitions":[{"words":"node","meaning":"The machine the reviewer runs on.","links":[]}]}`}},
	)
	rig := newPrivateProjectRig(t, testServerOptions{
		rewriteDefine: NewRewriteDefine(RewriteDefineConfig{Model: standInModel(stand.URL), Rules: reviewer.DefaultRules}),
	})
	seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
	seedMember(t, rig.database, rig.deps, listedPerson, "full", privateTestProject)
	return rig
}

// openAsk opens rewriteQuestion on issue as the writer session and answers its id.
func (rig *privateProjectRig) openAsk(t *testing.T, issue string) string {
	t.Helper()
	opened := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": rewriteQuestion,
		"options":  []map[string]string{option("Ship it", "Release it today."), option("Do not file", "Wait.")},
		"actor":    map[string]any{"kind": "session", "id": askWriter},
	}, "agent-token")
	requireTaken(t, "the writer's ask on "+issue, opened, http.StatusCreated)
	return decodeBody[struct {
		ID string `json:"id"`
	}](t, opened).ID
}

// fileAsk stores a file of conversationSession's conversation and an ask on it, under id where id
// is not empty, and answers the ask's id. No route writes an ask on a conversation's file; a row an
// older binary left is what a read finds, as TestBM25CountsOnlyConversationFilesTheViewerMayRead
// seeds one.
func (rig *privateProjectRig) fileAsk(t *testing.T, id string) string {
	t.Helper()
	var ask string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		with file as (
			insert into artifacts (session_id, slug, name, kind, created_by)
			values ($1, 'walk-' || gen_random_uuid()::text, 'walk.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
			returning id)
		insert into asks (id, artifact_id, author, question)
		select coalesce(nullif($2, '')::uuid, gen_random_uuid()), id, jsonb_build_object('kind', 'session', 'id', $1::text), 'Which photo goes on the cover?' from file
		returning id::text`, conversationSession, id).Scan(&ask); err != nil {
		t.Fatalf("store an ask on a conversation's file: %v", err)
	}
	return ask
}

// fileTwins stores two asks on conversationSession's files whose ids share their first 8 hex
// digits, and answers the first.
func (rig *privateProjectRig) fileTwins(t *testing.T) string {
	t.Helper()
	first := rig.fileAsk(t, "")
	rig.fileAsk(t, first[:9]+"0000-4000-8000-000000000000")
	return first
}

// fileSessionToken is a broker token of the rig's caller whose session is conversationSession,
// the one party of the conversation fileAsk's file is in, acting for the listed person.
func (rig *privateProjectRig) fileSessionToken() string {
	token := "the conversation's own session's token"
	answer := liveNamedToken(rig.caller.jkt)
	answer.Session, answer.Person = conversationSession, listedPerson
	rig.broker.Says(token, answer)
	return token
}

// prepare gives ask what write needs to change something, while its project is public:
// brokerTestPerson's answer, the follower session, who's snooze, or who's reply in its thread. It
// answers the answer's event id, 0 where write needs none.
func (rig *privateProjectRig) prepare(t *testing.T, write askWrite, issue, ask, who string) int64 {
	t.Helper()
	if write.followed {
		requireTaken(t, "follow "+ask, dispatchRequest(t, rig.handler, http.MethodPut, "/api/v1/asks/"+ask+"/followers/"+askFollowerSession, map[string]any{}, brokerTestPerson),
			http.StatusNoContent)
	}
	if write.snoozed {
		requireTaken(t, who+"'s snooze of "+ask, dispatchRequest(t, rig.handler, http.MethodPut, "/api/v1/me/asks/"+ask+"/snooze",
			map[string]any{"snoozed_until": time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)}, who), http.StatusOK)
	}
	if write.replied {
		requireTaken(t, who+"'s reply to "+ask, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			map[string]any{"body": "A reply of " + who + ".", "ask_id": ask}, who), http.StatusCreated)
	}
	if !write.answered {
		return 0
	}
	requireTaken(t, "answer "+ask, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer",
		map[string]any{"text": "Ship it today."}, brokerTestPerson), http.StatusOK)
	var event int64
	if err := rig.database.Pool.QueryRow(context.Background(),
		`select id from events where issue_key = $1 and type = 'ask.answered' and payload->>'id' = $2 order by id desc limit 1`,
		issue, ask).Scan(&event); err != nil {
		t.Fatalf("read the answer event of %s: %v", ask, err)
	}
	return event
}

// askWritten is what a write to ask must leave as it was: the ask's row, the events of its issue
// and of its project, the comments of its issue, its followers, snoozes, answer agreements,
// definitions, rewrite and every row of its thread's marks.
func (rig *privateProjectRig) askWritten(t *testing.T, issue, ask string) string {
	t.Helper()
	var held string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select coalesce((select row_to_json(a)::text from asks a where a.id = $2::uuid), 'no ask')
		       || '; events ' || (select count(*) from events where issue_key = $1)
		       || '; project events ' || (select count(*) from events e join issues i on i.project_key = e.project_key where i.key = $1)
		       || '; comments ' || (select count(*) from comments where issue_key = $1)
		       || '; followers ' || coalesce((select string_agg(session_id, ',' order by session_id) from ask_followers where ask_id = $2::uuid), '')
		       || '; snoozes ' || coalesce((select string_agg(login || ' ' || snoozed_until::text, ',' order by login) from user_ask_snooze where ask_id = $2::uuid), '')
		       || '; agreements ' || coalesce((select string_agg(login || ' ' || agreed_at::text, ',' order by login) from answer_agreements where ask_id = $2::uuid), '')
		       || '; definitions ' || (select count(*) from definitions where ask_id = $2::uuid)
		       || '; rewrite ' || coalesce((select state from ask_rewrites where ask_id = $2::uuid), 'none')
		       || '; thread marks ' || coalesce((select string_agg(row_to_json(t)::text, ',' order by t.login) from user_threads t where t.thread_id = $2::uuid), '')
	`, issue, ask).Scan(&held); err != nil {
		t.Fatalf("read what a write to %s could change: %v", ask, err)
	}
	return held
}

// sendWrite is write's request to ask on issue, its answer's event event, presented by present,
// under the Idempotency-Key key where key is not empty, with soon for {soon}.
func (rig *privateProjectRig) sendWrite(write askWrite, issue, ask string, event int64, soon string, present func(*http.Request), key string) *httptest.ResponseRecorder {
	method, _, _ := strings.Cut(write.route, " ")
	fill := strings.NewReplacer("{id}", ask, "{ask}", ask, "{key}", issue, "{event}", fmt.Sprint(event), "{soon}", soon)
	request := httptest.NewRequest(method, fill.Replace(write.path), strings.NewReader(fill.Replace(write.body)))
	request.Header.Set("Content-Type", "application/json")
	present(request)
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, request)
	return response
}

// settleRewrite waits for a rewrite a write started on ask to end, so no run outlives the test.
func (rig *privateProjectRig) settleRewrite(t *testing.T, ask string) {
	t.Helper()
	var started bool
	if err := rig.database.Pool.QueryRow(context.Background(), `select exists (select 1 from ask_rewrites where ask_id = $1::uuid)`, ask).Scan(&started); err != nil {
		t.Fatalf("read the rewrite of %s: %v", ask, err)
	}
	if started {
		waitAskRewrite(t, rig.database, ask, "rewritten")
	}
}

// answersCode is whether answer is code's refusal, in either version's name (refusalOf).
func answersCode(t *testing.T, answer *httptest.ResponseRecorder, code apicode.Code) bool {
	t.Helper()
	if answer.Code < 400 {
		return false
	}
	got, _ := refusalOf(t, answer)
	return got == code.Name() || got == code.V1Name()
}

// refusedForScope is whether answer refuses its credential the scope route needs
// (route.OAuthScopes), 403 OAUTH_SCOPE_REQUIRED, which it answers before it reads anything.
func refusedForScope(t *testing.T, route apiRoute, answer *httptest.ResponseRecorder) bool {
	t.Helper()
	return len(route.OAuthScopes) > 0 && answer.Code == http.StatusForbidden && answersCode(t, answer, apicode.OAuthScopeRequired)
}

// namesAskByPath is whether route's path names an ask, its thread or its issue: a route whose {id}
// is an ask's (idRoute.Kind), a mark of any kind, whose {id} names an ask or its thread under
// those kinds, a thread's read mark, whose {id} is a thread's root, and a comment's create on an
// issue, which takes a reply in an ask's thread.
func namesAskByPath(route apiRoute) bool {
	return route.IDs != nil && route.IDs.Kind == "ask" ||
		holdsSegments(route.Pattern, "/marks/{kind}/{id}") ||
		holdsSegments(route.Pattern, "/me/threads/{id}") ||
		route.Method == http.MethodPost && strings.HasSuffix(route.Pattern, "/issues/{key}/comments")
}

// TestARequestForAPrivateProjectsAskAnswersAsAMissingOne: each request that names an ask
// (askWrites), sent by each of the walk's callers (askCallers) for the unlisted person, answers a
// read of an ask of the private project or a write to it exactly as the same request for an ask
// that does not exist, and for an issue that does not exist where its path names the ask's issue,
// in status, body and every header, once the missing ones are read as the private ones
// (answerDifferences); a write sent again under its Idempotency-Key answers the repeat alike too;
// and the requests change nothing of the private project's ask (askWritten). Each request is sent
// with a body its route takes, so the control, the same request by the person the access list
// names for an ask of its own, is taken, but where the route refuses that kind of credential for
// any ask: for a scope it lacks, before anything is read (refusedForScope), or as askCaller.refuses
// lists. The ask on a conversation's file (askWrite.onFile) answers the unlisted person as a missing
// one too, and its control is the same read by that conversation's own session, which is taken. By
// its short id (askWrite.short), which the prefix layer resolves before the route runs, each ask
// answers as a short id no ask has; one the file's ask shares with a second ask (askWrite.twin)
// answers so too, where the conversation's own session is answered that it names two. Every route
// that names an ask or its issue by its path (namesAskByPath) has a request in askWrites, so a
// route added later is walked.
func TestARequestForAPrivateProjectsAskAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := newPrivateAskRig(t)
	writes := askWrites()
	routes := map[string]apiRoute{}
	for _, route := range (&server{}).routes() {
		name := route.Method + " " + route.Pattern
		routes[name] = route
		if namesAskByPath(route) && !slices.ContainsFunc(writes, func(write askWrite) bool { return write.route == name }) {
			t.Errorf("%s names an ask or its issue by its path and askWrites holds no request of it", name)
		}
	}
	type sent struct {
		write                     askWrite
		caller                    askCaller
		issue, hidden, control    string
		hiddenEvent, controlEvent int64
		controlBy                 func(*http.Request)
	}
	var cases []sent
	for _, caller := range rig.askCallers(t) {
		for _, write := range writes {
			if write.onFile {
				ask := ""
				if write.twin {
					ask = rig.fileTwins(t)
				} else {
					ask = rig.fileAsk(t, "")
				}
				cases = append(cases, sent{write: write, caller: caller, hidden: ask, control: ask, controlBy: rig.presenting(t, rig.fileSessionToken())})
				continue
			}
			issue := rig.issue(t, privateTestProject, "The asks of "+write.path, nil)
			hidden, control := rig.openAsk(t, issue), rig.openAsk(t, issue)
			cases = append(cases, sent{write: write, caller: caller, issue: issue, hidden: hidden, control: control,
				hiddenEvent: rig.prepare(t, write, issue, hidden, unlistedPerson), controlEvent: rig.prepare(t, write, issue, control, listedPerson),
				controlBy: caller.control})
		}
	}
	rig.makePrivate(t)
	for index, c := range cases {
		name := c.write.name() + ", " + c.caller.name
		method, _, _ := strings.Cut(c.write.route, " ")
		soon := time.Now().Add(30 * time.Second).UTC().Format(time.RFC3339)
		hiddenKey, missingKey := "", ""
		if method != http.MethodGet {
			hiddenKey, missingKey = fmt.Sprintf("ask-walk-%d-hidden", index), fmt.Sprintf("ask-walk-%d-missing", index)
		}
		// A row by its short id names each ask by its first 8 hex digits, the missing one too.
		hiddenID, missingID, controlID := c.hidden, missingAsk, c.control
		if c.write.short {
			hiddenID, missingID, controlID = c.hidden[:8], missingAsk[:8], c.control[:8]
		}
		before := rig.askWritten(t, c.issue, c.hidden)
		hidden := rig.sendWrite(c.write, c.issue, hiddenID, c.hiddenEvent, soon, c.caller.hidden, hiddenKey)
		hiddenAgain := rig.sendWrite(c.write, c.issue, hiddenID, c.hiddenEvent, soon, c.caller.hidden, hiddenKey)
		after := rig.askWritten(t, c.issue, c.hidden)
		missing := rig.sendWrite(c.write, missingIssue, missingID, c.hiddenEvent, soon, c.caller.hidden, missingKey)
		missingAgain := rig.sendWrite(c.write, missingIssue, missingID, c.hiddenEvent, soon, c.caller.hidden, missingKey)
		// The missing request's own targets, and the key it was sent under, which an answer echoes,
		// read as the private request's.
		read := []string{missingID, hiddenID, missingIssue, c.issue}
		if hiddenKey != "" {
			read = append(read, missingKey, hiddenKey)
		}
		private := strings.NewReplacer(read...)
		written := "nothing"
		if after != before {
			written = fmt.Sprintf("%s -> %s", before, after)
		}
		t.Logf("ROW %s | (a) missing: %d %s | (b) private: %d %s | (b) writes: %s", name,
			missing.Code, strings.TrimSpace(missing.Body.String()), hidden.Code, strings.TrimSpace(hidden.Body.String()), written)
		if differences := answerDifferences(hidden, missing, private); len(differences) > 0 {
			t.Errorf("%s: the private project's ask %s", name, strings.Join(differences, "; "))
		}
		if differences := answerDifferences(hiddenAgain, missingAgain, private); hiddenKey != "" && len(differences) > 0 {
			t.Errorf("%s, sent again under its Idempotency-Key: the private project's ask %s", name, strings.Join(differences, "; "))
		}
		if after != before {
			t.Errorf("%s: the write to the private project's ask changed %s to %s, want nothing written", name, before, after)
		}
		taken := rig.sendWrite(c.write, c.issue, controlID, c.controlEvent, soon, c.controlBy, "")
		refused, listed := c.caller.refuses[c.write.route]
		switch {
		case taken.Code >= 200 && taken.Code <= 299:
		case c.write.twin && answersCode(t, taken, apicode.IDAmbiguous):
			t.Logf("CONTROL %s: the conversation's own session, who sees both asks, is answered that the short id names two, %d %s", name, taken.Code, strings.TrimSpace(taken.Body.String()))
		case refusedForScope(t, routes[c.write.route], taken) && refusedForScope(t, routes[c.write.route], hidden):
			t.Logf("CONTROL %s: refused the scope its route needs, %d %s, as the unlisted person's request was", name, taken.Code, strings.TrimSpace(taken.Body.String()))
		case listed && answersCode(t, taken, refused):
			t.Logf("CONTROL %s: refused its credential, %d %s, as the route refuses it for any ask", name, taken.Code, strings.TrimSpace(taken.Body.String()))
		default:
			t.Errorf("%s, by the person the access list names: %d %s, want the write taken", name, taken.Code, strings.TrimSpace(taken.Body.String()))
		}
		rig.settleRewrite(t, c.hidden)
		rig.settleRewrite(t, c.control)
	}
}

// TestARequestWithNoCredentialForAPrivateProjectsAskIsRefusedAsOneThatDidNotAuthenticate: each
// request of a route the hidden-target layer holds (seenTargetOf), for an ask of the private
// project or for its issue, sent with no credential - no Authorization header and no sign-in - is
// refused 401 NO_IDENTITY, the refusal of a caller who did not authenticate, and never 500. The
// layer sits outside every check that refuses such a caller (routeLayers), so the request reaches
// it, and it passes a caller whose credential does not resolve on without reading its viewer
// (withinSeenTarget): the refusal is the one behind it, as on a route the layer does not hold. The
// answer is the one the same request gets for an ask, or an issue, that does not exist
// (answerDifferences), and the request changes nothing of the ask (askWritten). Every route the
// layer holds has a request in the walk, by the ask's id and, where askWrites sends one, by its
// short id, which the prefix layer outside resolves first.
func TestARequestWithNoCredentialForAPrivateProjectsAskIsRefusedAsOneThatDidNotAuthenticate(t *testing.T) {
	t.Parallel()
	rig := newPrivateAskRig(t)
	s := &server{}
	held := map[string]bool{}
	for _, route := range s.routes() {
		if resolve, _ := s.seenTargetOf(route, route.Handler); resolve != nil {
			held[route.Method+" "+route.Pattern] = true
		}
	}
	type sent struct {
		write      askWrite
		issue, ask string
		event      int64
	}
	var cases []sent
	walked := map[string]bool{}
	for _, write := range askWrites() {
		if !held[write.route] {
			continue
		}
		walked[write.route] = true
		switch {
		case write.twin:
			cases = append(cases, sent{write: write, ask: rig.fileTwins(t)})
		case write.onFile:
			cases = append(cases, sent{write: write, ask: rig.fileAsk(t, "")})
		default:
			issue := rig.issue(t, privateTestProject, "The asks of "+write.path+" with no credential", nil)
			ask := rig.openAsk(t, issue)
			cases = append(cases, sent{write: write, issue: issue, ask: ask, event: rig.prepare(t, write, issue, ask, listedPerson)})
		}
	}
	for route := range held {
		if !walked[route] {
			t.Errorf("the hidden-target layer holds %s and askWrites holds no request of it", route)
		}
	}
	if len(cases) == 0 {
		t.Fatalf("walked no request of a route the hidden-target layer holds (%d routes held)", len(held))
	}
	rig.makePrivate(t)
	noCredential := func(*http.Request) {}
	for index, c := range cases {
		name := c.write.name() + ", with no credential"
		method, _, _ := strings.Cut(c.write.route, " ")
		soon := time.Now().Add(30 * time.Second).UTC().Format(time.RFC3339)
		hiddenKey, missingKey := "", ""
		if method != http.MethodGet {
			hiddenKey, missingKey = fmt.Sprintf("no-credential-%d-hidden", index), fmt.Sprintf("no-credential-%d-missing", index)
		}
		hiddenID, missingID := c.ask, missingAsk
		if c.write.short {
			hiddenID, missingID = c.ask[:8], missingAsk[:8]
		}
		before := rig.askWritten(t, c.issue, c.ask)
		hidden := rig.sendWrite(c.write, c.issue, hiddenID, c.event, soon, noCredential, hiddenKey)
		after := rig.askWritten(t, c.issue, c.ask)
		missing := rig.sendWrite(c.write, missingIssue, missingID, c.event, soon, noCredential, missingKey)
		read := []string{missingID, hiddenID, missingIssue, c.issue}
		if hiddenKey != "" {
			read = append(read, missingKey, hiddenKey)
		}
		t.Logf("ROW %s | private: %d %s | missing: %d %s", name,
			hidden.Code, strings.TrimSpace(hidden.Body.String()), missing.Code, strings.TrimSpace(missing.Body.String()))
		if hidden.Code != http.StatusUnauthorized || !answersCode(t, hidden, apicode.NoIdentity) {
			t.Errorf("%s: answered %d %s, want 401 %s", name, hidden.Code, strings.TrimSpace(hidden.Body.String()), apicode.NoIdentity.Name())
		}
		if differences := answerDifferences(hidden, missing, strings.NewReplacer(read...)); len(differences) > 0 {
			t.Errorf("%s: the private project's ask %s", name, strings.Join(differences, "; "))
		}
		if after != before {
			t.Errorf("%s: the request changed %s to %s, want nothing written", name, before, after)
		}
		rig.settleRewrite(t, c.ask)
	}
	t.Logf("sent %d requests with no credential, of the %d routes the hidden-target layer holds", len(cases), len(held))
}
