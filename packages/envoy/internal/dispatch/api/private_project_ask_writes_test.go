// private_project_ask_writes_test.go holds the requests for one ask to the rule INFRA-6168 states
// for a private project's records: a person who does not read the project gets, for a read of one
// of its asks or a write to it, exactly the answer of the same request for an ask that does not
// exist, and the write changes nothing. Each route of the table whose path names an ask by its id
// is in the walk without any list naming it, and so are Define of an ask's words and the caller's
// own marks on an ask and its thread.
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
// standing for the ask, and the body it takes, {ask} standing for the ask and {event} for its
// answer's event. What the ask holds before its project turns private is what the request needs
// to change or read something: a person's answer (answered), the follower session (followed), the
// caller's snooze (snoozed), or the caller's reply in its thread (replied).
type askWrite struct {
	route, path, body                    string
	answered, followed, snoozed, replied bool
}

// askWrites are the requests the walk sends, each with a body its route takes.
func askWrites() []askWrite {
	snooze := fmt.Sprintf(`{"snoozed_until":%q}`, time.Now().Add(48*time.Hour).UTC().Format(time.RFC3339))
	readThrough := fmt.Sprintf(`{"read_through":%q}`, time.Now().UTC().Format(time.RFC3339))
	follower := "/followers/" + askFollowerSession
	reword := `{"question":"Reworded by a person who does not read its project?"}`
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
		{route: "PATCH /api/v2/asks/{id}", path: "/api/v2/asks/{id}", body: reword},
		{route: "PUT /api/v2/asks/{id}/followers/{session_id}", path: "/api/v2/asks/{id}" + follower, body: `{}`},
		{route: "DELETE /api/v2/asks/{id}/followers/{session_id}", path: "/api/v2/asks/{id}" + follower, body: `{}`, followed: true},
		{route: "POST /api/v2/asks/{id}/rewrites", path: "/api/v2/asks/{id}/rewrites", body: ``},
		{route: "PUT /api/v2/asks/{id}/state", path: "/api/v2/asks/{id}/state", body: `{"state":"resolved","reason":"Answered elsewhere."}`},
		{route: "PATCH /api/v2/me/marks/{kind}/{id}", path: "/api/v2/me/marks/ask/{id}", body: snooze},
		{route: "PATCH /api/v2/me/marks/{kind}/{id}", path: "/api/v2/me/marks/thread/{id}", body: readThrough, replied: true},
		{route: "POST /api/v1/definitions", path: "/api/v1/definitions", body: `{"ask_id":"{ask}","words":["node"]}`},
		{route: "POST /api/v2/definitions", path: "/api/v2/definitions", body: `{"ask_id":"{ask}","words":["node"]}`},
	}
}

// privateAskRig is the private-project rig with a model for Rewrite and Define, brokerTestPerson
// owning the private project, listedPerson on its access list and unlistedPerson off it.
type privateAskRig struct {
	*privateProjectRig
}

func newPrivateAskRig(t *testing.T) *privateAskRig {
	t.Helper()
	stand := modeltest.New(t,
		modeltest.Rule{Contains: rewriteMarker, Reply: modeltest.Reply{Text: keptRewrite(t)}},
		modeltest.Rule{Contains: defineMarker, Reply: modeltest.Reply{Text: `{"definitions":[{"words":"node","meaning":"The machine the reviewer runs on.","links":[]}]}`}},
	)
	rig := &privateAskRig{privateProjectRig: newPrivateProjectRig(t, testServerOptions{
		rewriteDefine: NewRewriteDefine(RewriteDefineConfig{Model: standInModel(stand.URL), Rules: reviewer.DefaultRules}),
	})}
	seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
	seedMember(t, rig.database, rig.deps, listedPerson, "full", privateTestProject)
	return rig
}

// openAsk opens rewriteQuestion on issue as the writer session and answers its id.
func (rig *privateAskRig) openAsk(t *testing.T, issue string) string {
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

// prepare gives ask what write needs to change something, while its project is public: brokerTestPerson's
// answer, the follower session, who's snooze, or who's reply in its thread. It answers the answer's
// event id, 0 where write needs none.
func (rig *privateAskRig) prepare(t *testing.T, write askWrite, issue, ask, who string) int64 {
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

// askWritten is what a write to ask must leave as it was: the ask's row, the events and comments of
// its issue, its followers, snoozes, answer agreements, definitions, rewrite and thread marks.
func (rig *privateAskRig) askWritten(t *testing.T, issue, ask string) string {
	t.Helper()
	var held string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select coalesce((select row_to_json(a)::text from asks a where a.id = $2::uuid), 'no ask')
		       || '; events ' || (select count(*) from events where issue_key = $1)
		       || '; comments ' || (select count(*) from comments where issue_key = $1)
		       || '; followers ' || coalesce((select string_agg(session_id, ',' order by session_id) from ask_followers where ask_id = $2::uuid), '')
		       || '; snoozes ' || coalesce((select string_agg(login || ' ' || snoozed_until::text, ',' order by login) from user_ask_snooze where ask_id = $2::uuid), '')
		       || '; agreements ' || coalesce((select string_agg(login || ' ' || agreed_at::text, ',' order by login) from answer_agreements where ask_id = $2::uuid), '')
		       || '; definitions ' || (select count(*) from definitions where ask_id = $2::uuid)
		       || '; rewrite ' || coalesce((select state from ask_rewrites where ask_id = $2::uuid), 'none')
		       || '; thread marks ' || (select count(*) from user_threads where thread_id = $2::uuid)
	`, issue, ask).Scan(&held); err != nil {
		t.Fatalf("read what a write to %s could change: %v", ask, err)
	}
	return held
}

// sendWrite is write's request from login to ask, its answer's event event.
func (rig *privateAskRig) sendWrite(write askWrite, ask string, event int64, login string) *httptest.ResponseRecorder {
	method, _, _ := strings.Cut(write.route, " ")
	fill := strings.NewReplacer("{id}", ask, "{ask}", ask, "{event}", fmt.Sprint(event))
	request := rawDispatchRequest(method, fill.Replace(write.path), fill.Replace(write.body), login)
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, request)
	return response
}

// settleRewrite waits for a rewrite a write started on ask to end, so no run outlives the test.
func (rig *privateAskRig) settleRewrite(t *testing.T, ask string) {
	t.Helper()
	var started bool
	if err := rig.database.Pool.QueryRow(context.Background(), `select exists (select 1 from ask_rewrites where ask_id = $1::uuid)`, ask).Scan(&started); err != nil {
		t.Fatalf("read the rewrite of %s: %v", ask, err)
	}
	if started {
		waitAskRewrite(t, rig.database, ask, "rewritten")
	}
}

// TestARequestForAPrivateProjectsAskAnswersAsAMissingOne: each request that names an ask
// (askWrites) answers the unlisted person, at a browser, a read of an ask of the private project
// or a write to it exactly as the same request for an ask that does not exist, in status, body and
// every header, once the missing ask is read as the private one (answerDifferences); and the
// request changes nothing of the private project's ask (askWritten). Each request is sent with a
// body its route takes, so the control, the same request by the person the access list names for
// an ask of its own, is taken. Every route of the table whose path names an ask by its id has a
// request in askWrites, so a route added later is walked.
func TestARequestForAPrivateProjectsAskAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := newPrivateAskRig(t)
	writes := askWrites()
	for _, route := range (&server{}).routes() {
		if route.IDs == nil || route.IDs.Kind != "ask" {
			continue
		}
		name := route.Method + " " + route.Pattern
		if !slices.ContainsFunc(writes, func(write askWrite) bool { return write.route == name }) {
			t.Errorf("%s names an ask by its id and askWrites holds no request of it", name)
		}
	}
	type sent struct {
		write                     askWrite
		issue, hidden, control    string
		hiddenEvent, controlEvent int64
	}
	cases := make([]sent, len(writes))
	for index, write := range writes {
		issue := rig.issue(t, privateTestProject, "The asks of "+write.path, nil)
		hidden, control := rig.openAsk(t, issue), rig.openAsk(t, issue)
		cases[index] = sent{write: write, issue: issue, hidden: hidden, control: control,
			hiddenEvent: rig.prepare(t, write, issue, hidden, unlistedPerson), controlEvent: rig.prepare(t, write, issue, control, listedPerson)}
	}
	rig.makePrivate(t)
	for _, c := range cases {
		name := c.write.route + " at " + c.write.path
		before := rig.askWritten(t, c.issue, c.hidden)
		hidden := rig.sendWrite(c.write, c.hidden, c.hiddenEvent, unlistedPerson)
		after := rig.askWritten(t, c.issue, c.hidden)
		missing := rig.sendWrite(c.write, missingAsk, c.hiddenEvent, unlistedPerson)
		differences := answerDifferences(hidden, missing, strings.NewReplacer(missingAsk, c.hidden))
		written := "nothing"
		if after != before {
			written = fmt.Sprintf("%s -> %s", before, after)
		}
		t.Logf("ROW %s | (a) missing ask: %d %s | (b) private ask: %d %s | (b) writes: %s", name,
			missing.Code, strings.TrimSpace(missing.Body.String()), hidden.Code, strings.TrimSpace(hidden.Body.String()), written)
		if len(differences) > 0 {
			t.Errorf("%s by the unlisted person: the private project's ask %s", name, strings.Join(differences, "; "))
		}
		if after != before {
			t.Errorf("%s by the unlisted person: the write to the private project's ask changed %s to %s, want nothing written", name, before, after)
		}
		taken := rig.sendWrite(c.write, c.control, c.controlEvent, listedPerson)
		if taken.Code < 200 || taken.Code > 299 {
			t.Errorf("%s by the person the access list names: %d %s, want the write taken", name, taken.Code, strings.TrimSpace(taken.Body.String()))
		}
		rig.settleRewrite(t, c.hidden)
		rig.settleRewrite(t, c.control)
	}
}
