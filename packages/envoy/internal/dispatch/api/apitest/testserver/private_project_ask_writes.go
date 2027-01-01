//go:build testhooks

package testserver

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
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func (rig *PrivateProjectRig) AskCallers(t *testing.T) []apitest.AskCaller {
	t.Helper()
	browser := func(login string) func(*http.Request) {
		return func(r *http.Request) { r.Header.Set("X-Dispatch-User", login) }
	}
	return []apitest.AskCaller{
		{Name: "at a browser", Hidden: browser(apitest.UnlistedPerson), Control: browser(apitest.ListedPerson),
			Refuses: map[string]apicode.Code{
				"POST /api/v2/issues/{key}/notice-comments": apicode.NoticeDaemonRequired,
			}},
		{Name: "by a broker token naming the private project", Hidden: rig.Presenting(t, rig.NamingTokenOf(apitest.UnlistedPerson)),
			Control: rig.Presenting(t, rig.NamingTokenOf(apitest.ListedPerson)), Refuses: map[string]apicode.Code{
				"PATCH /api/v1/asks/{id}":                         apicode.NotAuthor,
				"PATCH /api/v2/asks/{id}":                         apicode.NotAuthor,
				"PUT /api/v1/asks/{id}/followers/{session_id}":    apicode.FollowerForbidden,
				"DELETE /api/v1/asks/{id}/followers/{session_id}": apicode.FollowerForbidden,
				"PUT /api/v2/asks/{id}/followers/{session_id}":    apicode.FollowerForbidden,
				"DELETE /api/v2/asks/{id}/followers/{session_id}": apicode.FollowerForbidden,
				"POST /api/v2/issues/{key}/notice-comments":       apicode.NoticeDaemonRequired,
			}},
	}
}

func (rig *PrivateProjectRig) OpenAsk(t *testing.T, issue string) string {
	t.Helper()
	opened := apitest.AgentRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": apitest.RewriteQuestion,
		"options":  []map[string]string{apitest.Option("Ship it", "Release it today."), apitest.Option("Do not file", "Wait.")},
		"actor":    map[string]any{"kind": "session", "id": apitest.AskWriter},
	}, "agent-token")
	apitest.RequireTaken(t, "the writer's ask on "+issue, opened, http.StatusCreated)
	return apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, opened).ID
}

func (rig *PrivateProjectRig) FileAsk(t *testing.T, id string) string {
	t.Helper()
	var ask string
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		with file as (
			insert into artifacts (session_id, slug, name, kind, created_by)
			values ($1, 'walk-' || gen_random_uuid()::text, 'walk.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
			returning id),
		ask as (
			insert into asks (id, artifact_id, author, question)
			select coalesce(nullif($2, '')::uuid, gen_random_uuid()), id, jsonb_build_object('kind', 'session', 'id', $1::text), 'Which photo goes on the cover?' from file
			returning id, artifact_id, author)
		insert into events (artifact_id, seq, type, actor, payload, notify)
		select artifact_id, 1, 'ask.opened', author, jsonb_build_object('id', id), false from ask
		returning payload->>'id'`, apitest.ConversationSession, id).Scan(&ask); err != nil {
		t.Fatalf("store an ask on a conversation's file: %v", err)
	}
	return ask
}

func (rig *PrivateProjectRig) FileTwins(t *testing.T) string {
	t.Helper()
	first := rig.FileAsk(t, "")
	rig.FileAsk(t, first[:9]+"0000-4000-8000-000000000000")
	return first
}

func (rig *PrivateProjectRig) FileSessionToken() string {
	token := "the conversation's own session's token"
	answer := apitest.LiveNamedToken(rig.Caller.Jkt)
	answer.Session, answer.Person, answer.Projects = apitest.ConversationSession, apitest.ListedPerson, []string{apitest.PrivateTestProject}
	rig.Broker.Says(token, answer)
	return token
}

func (rig *PrivateProjectRig) Prepare(t *testing.T, write apitest.AskWrite, issue, ask, who string) int64 {
	t.Helper()
	if write.Followed {
		apitest.RequireTaken(t, "follow "+ask, apitest.DispatchRequest(t, rig.Handler, http.MethodPut, "/api/v1/asks/"+ask+"/followers/"+apitest.AskFollowerSession, map[string]any{}, apitest.BrokerTestPerson),
			http.StatusNoContent)
	}
	if write.Snoozed {
		apitest.RequireTaken(t, who+"'s snooze of "+ask, apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v2/me/marks/ask/"+ask,
			map[string]any{"snoozed_until": time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)}, who), http.StatusOK)
	}
	if write.Replied {
		apitest.RequireTaken(t, who+"'s reply to "+ask, apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			map[string]any{"body": "A reply of " + who + ".", "ask_id": ask}, who), http.StatusCreated)
	}
	if !write.Answered {
		return 0
	}
	apitest.RequireTaken(t, "answer "+ask, apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer",
		map[string]any{"text": "Ship it today."}, apitest.BrokerTestPerson), http.StatusOK)
	var event int64
	if err := rig.Database.Pool.QueryRow(context.Background(),
		`select id from events where issue_key = $1 and type = 'ask.answered' and payload->>'id' = $2 order by id desc limit 1`,
		issue, ask).Scan(&event); err != nil {
		t.Fatalf("read the answer event of %s: %v", ask, err)
	}
	return event
}

func (rig *PrivateProjectRig) AskWritten(t *testing.T, issue, ask string) string {
	t.Helper()
	var held string
	if err := rig.Database.Pool.QueryRow(context.Background(), `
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

// SendWrite sends write where a client asks for the row that its Route names, a TableName of
// core.RoutesAndEntries. Its Path and its Body are written for the row's own method and pattern.
func (rig *PrivateProjectRig) SendWrite(t *testing.T, write apitest.AskWrite, issue, ask string, event int64, soon string, present func(*http.Request), key string) *httptest.ResponseRecorder {
	t.Helper()
	method, _, _ := strings.Cut(write.Route, " ")
	fill := strings.NewReplacer("{id}", ask, "{ask}", ask, "{key}", issue, "{event}", fmt.Sprint(event), "{soon}", soon)
	asked := Asked{Method: method, Target: fill.Replace(write.Path)}
	if write.Body != "" {
		asked.Body = json.RawMessage(fill.Replace(write.Body))
	}
	asked = rig.askedOf(t, write.Route, asked)
	var body string
	if asked.Body != nil {
		body = apitest.AsJSON(t, asked.Body)
	}
	request := httptest.NewRequest(asked.Method, asked.Target, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	if write.Accept != "" {
		request.Header.Set("Accept", write.Accept)
	}
	present(request)
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	response := httptest.NewRecorder()
	rig.Handler.ServeHTTP(response, request)
	return response
}

func (rig *PrivateProjectRig) SettleRewrite(t *testing.T, ask string) {
	t.Helper()
	var started bool
	if err := rig.Database.Pool.QueryRow(context.Background(), `select exists (select 1 from ask_rewrites where ask_id = $1::uuid)`, ask).Scan(&started); err != nil {
		t.Fatalf("read the rewrite of %s: %v", ask, err)
	}
	if started {
		apitest.WaitAskRewrite(t, rig.Database, ask, "rewritten")
	}
}
