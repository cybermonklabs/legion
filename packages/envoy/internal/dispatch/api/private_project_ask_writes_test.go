package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	missingAsk         = "0f8fad5b-d9cb-469f-a165-70867728950e"
	askFollowerSession = "abcdef0123456789"
	askFileNonparty    = "ask-file-nonparty@example.com"
	askFileParty       = "ask-file-party@example.com"
)

type askWrite struct {
	route, path, body                                 string
	answered, followed, snoozed, replied, short, twin bool
}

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
		{"by its short id", write.short}, {"beside a second ask of that short id", write.twin},
	} {
		if held.holds {
			name += ", " + held.name
		}
	}
	return name
}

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
		{route: "GET /api/v1/asks/{id}/rewrites/stream", path: "/api/v1/asks/{id}/rewrites/stream"},
		{route: "PUT /api/v1/me/asks/{id}/snooze", path: "/api/v1/me/asks/{id}/snooze", body: snooze},
		{route: "DELETE /api/v1/me/asks/{id}/snooze", path: "/api/v1/me/asks/{id}/snooze", body: ``, snoozed: true},
		{route: "PUT /api/v1/me/threads/{id}/read", path: "/api/v1/me/threads/{id}/read", body: readThrough, replied: true},
		{route: "POST /api/v1/me/inbox/dismiss", path: "/api/v1/me/inbox/dismiss", body: `{"threads":["reply:{ask}"],"seen_replies":{"reply:{ask}":{"version":0}}}`, replied: true},
		{route: "PATCH /api/v2/asks/{id}", path: "/api/v2/asks/{id}", body: reword},
		{route: "PUT /api/v2/asks/{id}/followers/{session_id}", path: "/api/v2/asks/{id}" + follower, body: `{}`},
		{route: "DELETE /api/v2/asks/{id}/followers/{session_id}", path: "/api/v2/asks/{id}" + follower, body: `{}`, followed: true},
		{route: "POST /api/v2/asks/{id}/rewrites", path: "/api/v2/asks/{id}/rewrites", body: ``},
		{route: "GET /api/v2/asks/{id}/rewrites/stream", path: "/api/v2/asks/{id}/rewrites/stream"},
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
		{route: "GET /api/v1/asks/{id}/followers", path: "/api/v1/asks/{id}/followers", short: true},
		{route: "GET /api/v1/asks/{id}/followers", path: "/api/v1/asks/{id}/followers", short: true, twin: true},
	}
}

type askCaller struct {
	name            string
	fileHidden      func(*http.Request)
	hidden, control func(*http.Request)
	refuses         map[string]apicode.Code
}

func (rig *privateProjectRig) askCallers(t *testing.T) []askCaller {
	t.Helper()
	browser := func(login string) func(*http.Request) {
		return func(r *http.Request) { r.Header.Set("X-Dispatch-User", login) }
	}
	return []askCaller{
		{name: "at a browser", hidden: browser(unlistedPerson), control: browser(listedPerson), fileHidden: browser(askFileNonparty)},
		{name: "by a broker token naming the private project", hidden: rig.presenting(t, rig.namingTokenOf(unlistedPerson)),
			fileHidden: rig.presenting(t, rig.namingTokenOf(askFileNonparty)),
			control:    rig.presenting(t, rig.namingTokenOf(listedPerson)), refuses: map[string]apicode.Code{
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
<<<<<<< 05a4f6ee
	seedMember(t, rig.database, rig.deps, askFileNonparty, "restricted", "")
	seedMember(t, rig.database, rig.deps, askFileParty, "restricted", "")
||||||| d853902591c6066fe414bd7f2036c97f2a665487
=======
	seedStoredSessions(t, rig.database, askFollowerSession)
>>>>>>> origin/legion/i19-e812
	return rig
}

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

// addTwin stores a second ask beside ask, on the same issue and with the same short id.
func (rig *privateProjectRig) addTwin(t *testing.T, ask string) {
	t.Helper()
<<<<<<< 05a4f6ee
	tx, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if err := store.SetViewer(t.Context(), tx, store.Viewer{Person: askFileParty, Session: conversationSession}); err != nil {
		t.Fatal(err)
	}
	var ask string
	if err := tx.QueryRow(t.Context(), `
		with file as (
			insert into artifacts (session_id, slug, name, kind, created_by)
			values ($1, 'walk-' || gen_random_uuid()::text, 'walk.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
			returning id)
		insert into asks (id, artifact_id, author, question)
		select coalesce(nullif($2, '')::uuid, gen_random_uuid()), id, jsonb_build_object('kind', 'session', 'id', $1::text), 'Which photo goes on the cover?' from file
		returning id::text`, conversationSession, id).Scan(&ask); err != nil {
		t.Fatalf("store an ask on a conversation's file: %v", err)
	}
	var project *string
	var owner string
	var party, nonparty bool
	if err := tx.QueryRow(t.Context(), `select project_key, owner, $2 = any(parties), $3 = any(parties)
		from asks where id = $1::uuid`, ask, "person:"+askFileParty, "person:"+askFileNonparty).Scan(&project, &owner, &party, &nonparty); err != nil {
		t.Fatal(err)
	}
	if project != nil || owner != "session:"+conversationSession || !party || nonparty {
		t.Fatalf("conversation-file ask protection = project %v owner %q party %t nonparty %t", project, owner, party, nonparty)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return ask
}

func (rig *privateProjectRig) fileTwins(t *testing.T) string {
	t.Helper()
	first := rig.fileAsk(t, "")
	rig.fileAsk(t, first[:9]+"0000-4000-8000-000000000000")
	return first
}

func (rig *privateProjectRig) fileSessionToken() string {
	token := "the conversation's own session's token"
	answer := liveNamedToken(rig.caller.jkt)
	answer.Session, answer.Person = conversationSession, askFileParty
	rig.broker.Says(token, answer)
	return token
||||||| d853902591c6066fe414bd7f2036c97f2a665487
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

func (rig *privateProjectRig) fileTwins(t *testing.T) string {
	t.Helper()
	first := rig.fileAsk(t, "")
	rig.fileAsk(t, first[:9]+"0000-4000-8000-000000000000")
	return first
}

func (rig *privateProjectRig) fileSessionToken() string {
	token := "the conversation's own session's token"
	answer := liveNamedToken(rig.caller.jkt)
	answer.Session, answer.Person = conversationSession, listedPerson
	rig.broker.Says(token, answer)
	return token
=======
	seedExec(t, rig.database, "a second ask of the short id", `insert into asks (id, issue_key, author, question)
		select $2::uuid, issue_key, author, question from asks where id = $1::uuid`, ask, ask[:9]+"0000-4000-8000-000000000000")
>>>>>>> origin/legion/i19-e812
}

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

func answersCode(t *testing.T, answer *httptest.ResponseRecorder, code apicode.Code) bool {
	t.Helper()
	if answer.Code < 400 {
		return false
	}
	got, _ := refusalOf(t, answer)
	return got == code.Name() || got == code.V1Name()
}

func refusedForScope(t *testing.T, route apiRoute, answer *httptest.ResponseRecorder) bool {
	t.Helper()
	return len(route.OAuthScopes) > 0 && answer.Code == http.StatusForbidden && answersCode(t, answer, apicode.OAuthScopeRequired)
}

func TestARequestForAPrivateProjectsAskAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := newPrivateAskRig(t)
	writes := askWrites()
	routes := map[string]apiRoute{}
	for _, route := range (&server{}).routes() {
		name := route.Method + " " + route.Pattern
		routes[name] = route
	}
	type sent struct {
		write                     askWrite
		caller                    askCaller
		issue, hidden, control    string
		hiddenEvent, controlEvent int64
	}
	var cases []sent
	for _, caller := range rig.askCallers(t) {
		for _, write := range writes {
			issue := rig.issue(t, privateTestProject, "The asks of "+write.path, nil)
			hidden, control := rig.openAsk(t, issue), rig.openAsk(t, issue)
			if write.twin {
				rig.addTwin(t, hidden)
				rig.addTwin(t, control)
			}
			cases = append(cases, sent{write: write, caller: caller, issue: issue, hidden: hidden, control: control,
				hiddenEvent: rig.prepare(t, write, issue, hidden, unlistedPerson), controlEvent: rig.prepare(t, write, issue, control, listedPerson)})
		}
	}
	rig.makePrivate(t)
	for _, caller := range rig.askCallers(t) {
		for _, probe := range []struct {
			present      func(*http.Request)
			person, kind string
		}{
			{caller.fileHidden, askFileNonparty, "restricted"},
			{caller.hidden, unlistedPerson, "full"},
			{rig.presenting(t, rig.fileSessionToken()), askFileParty, "restricted"},
		} {
			identity := rig.sendWrite(askWrite{route: "GET /api/v2/me", path: "/api/v2/me"}, "", "", 0, "", probe.present, "")
			requireTaken(t, "read the conversation-file caller's identity", identity, http.StatusOK)
			me := decodeBody[meV2](t, identity)
			if me.Person == nil || *me.Person != probe.person || me.MemberKind == nil || *me.MemberKind != probe.kind {
				t.Fatalf("conversation-file caller = %s, want person %q, member kind %q", identity.Body, probe.person, probe.kind)
			}
		}
	}
	for index, c := range cases {
		name := c.write.name() + ", " + c.caller.name
		method, _, _ := strings.Cut(c.write.route, " ")
		soon := time.Now().Add(30 * time.Second).UTC().Format(time.RFC3339)
		hiddenKey, missingKey := "", ""
		if method != http.MethodGet {
			hiddenKey, missingKey = fmt.Sprintf("ask-walk-%d-hidden", index), fmt.Sprintf("ask-walk-%d-missing", index)
		}
		hiddenID, missingID, controlID := c.hidden, missingAsk, c.control
		if c.write.short {
			hiddenID, missingID, controlID = c.hidden[:8], missingAsk[:8], c.control[:8]
		}
		before := rig.askWritten(t, c.issue, c.hidden)
		present := c.caller.hidden
		if c.write.onFile {
			present = c.caller.fileHidden
		}
		hidden := rig.sendWrite(c.write, c.issue, hiddenID, c.hiddenEvent, soon, present, hiddenKey)
		hiddenAgain := rig.sendWrite(c.write, c.issue, hiddenID, c.hiddenEvent, soon, present, hiddenKey)
		after := rig.askWritten(t, c.issue, c.hidden)
		missing := rig.sendWrite(c.write, missingIssue, missingID, c.hiddenEvent, soon, present, missingKey)
		missingAgain := rig.sendWrite(c.write, missingIssue, missingID, c.hiddenEvent, soon, present, missingKey)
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
		if c.write.onFile && (hidden.Code != http.StatusNotFound || missing.Code != http.StatusNotFound) {
			t.Errorf("%s: conversation-file non-party answered hidden=%d missing=%d, want both target refusals", name, hidden.Code, missing.Code)
		}
		if differences := answerDifferences(hidden, missing, private); len(differences) > 0 {
			t.Errorf("%s: the private project's ask %s", name, strings.Join(differences, "; "))
		}
		if differences := answerDifferences(hiddenAgain, missingAgain, private); hiddenKey != "" && len(differences) > 0 {
			t.Errorf("%s, sent again under its Idempotency-Key: the private project's ask %s", name, strings.Join(differences, "; "))
		}
		if after != before {
			t.Errorf("%s: the write to the private project's ask changed %s to %s, want nothing written", name, before, after)
		}
		taken := rig.sendWrite(c.write, c.issue, controlID, c.controlEvent, soon, c.caller.control, "")
		refused, listed := c.caller.refuses[c.write.route]
		switch {
		case taken.Code >= 200 && taken.Code <= 299:
		case c.write.twin && answersCode(t, taken, apicode.IDAmbiguous):
			t.Logf("CONTROL %s: the listed person, who sees both asks, is answered that the short id names two, %d %s", name, taken.Code, strings.TrimSpace(taken.Body.String()))
		case refusedForScope(t, routes[c.write.route], taken) && refusedForScope(t, routes[c.write.route], hidden):
			t.Logf("CONTROL %s: refused the scope its route needs, %d %s, as the unlisted person's request was", name, taken.Code, strings.TrimSpace(taken.Body.String()))
		case listed && answersCode(t, taken, refused):
			t.Logf("CONTROL %s: refused its credential, %d %s, as the route refuses it for any ask", name, taken.Code, strings.TrimSpace(taken.Body.String()))
		default:
			t.Errorf("%s, by the person the access list names: %d %s, want the write taken", name, taken.Code, strings.TrimSpace(taken.Body.String()))
		}
		if c.write.onFile {
			full := rig.sendWrite(c.write, c.issue, controlID, c.controlEvent, soon, c.caller.hidden, "")
			want := http.StatusOK
			if c.write.twin {
				want = http.StatusConflict
				if !answersCode(t, full, apicode.IDAmbiguous) {
					t.Errorf("%s: full member's ambiguous prefix = %s, want ID_AMBIGUOUS", name, full.Body)
				}
			}
			requireTaken(t, "read a projectless ask as a full member", full, want)
			if differences := answerDifferences(full, taken, strings.NewReplacer()); len(differences) > 0 {
				t.Errorf("%s: the full member and the conversation's party differ: %s", name, strings.Join(differences, "; "))
			}
			if final := rig.askWritten(t, c.issue, c.hidden); final != before {
				t.Errorf("%s: conversation-file reads changed %s to %s", name, before, final)
			}
		}
		rig.settleRewrite(t, c.hidden)
		rig.settleRewrite(t, c.control)
	}
}
