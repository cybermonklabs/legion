//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	liveUnreadCounts = `
	with recursive` + core.UnreadDirectRepliesCTEForTest + `,
	unread as (
		select session_id, count(*)::int as unread from unread_direct_replies group by session_id
	)
	select session_id, unread from unread`
)

func LiveUnread(t *testing.T, database *store.Store) map[apitest.UnreadPair]int {
	t.Helper()
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx, `
		select lower(author->>'id') from messages
		where issue_key is null and in_reply_to is null and target like 'session:%' and author->>'kind' = 'user'
		union select lower(login) from user_agent_read
		union select lower(login) from user_agent_state
		union select lower(login) from user_agent_reply_read`)
	if err != nil {
		t.Fatalf("list the people with direct messages or marks: %v", err)
	}
	people, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the people with direct messages or marks: %v", err)
	}
	live := map[apitest.UnreadPair]int{}
	for _, login := range people {
		counts, err := database.Pool.Query(ctx, liveUnreadCounts, login, login, nil)
		if err != nil {
			t.Fatalf("run the live walk for %s: %v", login, err)
		}
		for counts.Next() {
			var session string
			var unread int
			if err := counts.Scan(&session, &unread); err != nil {
				t.Fatalf("read the live walk for %s: %v", login, err)
			}
			live[apitest.UnreadPair{Login: login, Session: session}] = unread
		}
		if counts.Close(); counts.Err() != nil {
			t.Fatalf("read the live walk for %s: %v", login, counts.Err())
		}
	}
	return live
}

func RequireUnreadKept(t *testing.T, database *store.Store, what string) {
	t.Helper()
	live := LiveUnread(t, database)
	rows, err := database.Pool.Query(context.Background(), `select login, session_id, unread from user_agent_unread`)
	if err != nil {
		t.Fatalf("after %s, read user_agent_unread, each person's kept count of each session's unread replies: %v", what, err)
	}
	kept := map[apitest.UnreadPair]int{}
	for rows.Next() {
		var pair apitest.UnreadPair
		var unread int
		if err := rows.Scan(&pair.Login, &pair.Session, &unread); err != nil {
			t.Fatalf("after %s, read user_agent_unread: %v", what, err)
		}
		if unread <= 0 {
			t.Errorf("after %s, user_agent_unread holds a row of %d for %v, where it holds a row only for a count above zero", what, unread, pair)
		}
		kept[pair] = unread
	}
	if rows.Close(); rows.Err() != nil {
		t.Fatalf("after %s, read user_agent_unread: %v", what, rows.Err())
	}
	apitest.RequireKeptEqualsLive(t, what, apitest.AgentUnreadTable, kept, live, apitest.SameCount)
}

type CounterRig struct {
	Handler    http.Handler
	Database   *store.Store
	AliceRoot  model.Message
	AliceReply model.Message
	BobRoot    model.Message
	Extra      model.Message
}

func NewCounterRig(t *testing.T) *CounterRig {
	t.Helper()
	database, _ := apitest.RosterTemplate.Open(t)
	live := true
	sent := []map[string]any{}
	listener := apitest.SessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	handler, _, _ := NewTestServer(t, TestServerOptions{Store: database, EnvoyURL: listener.URL})
	rig := &CounterRig{Handler: handler, Database: database}
	rig.AliceRoot = rig.Send(t, "alice", "Where is the dashboard?")
	rig.AliceReply = rig.Reply(t, rig.AliceRoot.ID, "On it.")
	rig.BobRoot = rig.Send(t, "bob", "Where are the logs?")
	rig.Reply(t, rig.BobRoot.ID, "Looking.")
	return rig
}

func (rig *CounterRig) Send(t *testing.T, login, body string, fields ...any) model.Message {
	t.Helper()
	input := map[string]any{"body": body, "delivery": "aside"}
	for index := 0; index+1 < len(fields); index += 2 {
		input[fields[index].(string)] = fields[index+1]
	}
	response := apitest.PostAgentMessage(t, rig.Handler, apitest.CounterSession, input, login)
	return apitest.DecodeBody[model.Message](t, apitest.WantStatus(t, login+"'s message to s1", response, http.StatusCreated))
}

func (rig *CounterRig) Reply(t *testing.T, rootID, body string) model.Message {
	t.Helper()
	response := apitest.ReplyTo(t, rig.Handler, rootID, body)
	return apitest.DecodeBody[model.Message](t, apitest.WantStatus(t, "s1's reply to "+rootID, response, http.StatusCreated))
}

func (rig *CounterRig) PutState(t *testing.T, login string, body map[string]any) {
	t.Helper()
	apitest.WantStatus(t, login+"'s state of s1", apitest.DispatchRequest(t, rig.Handler, http.MethodPut, "/api/v1/me/agents/"+apitest.CounterSession+"/state", body, login), http.StatusOK)
}

func (rig *CounterRig) PatchMark(t *testing.T, body map[string]any) {
	t.Helper()
	apitest.WantStatus(t, "alice's agent mark on s1", apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v2/me/marks/agent/"+apitest.CounterSession, body, "alice"), http.StatusOK)
}

func (rig *CounterRig) Now(t *testing.T) time.Time {
	t.Helper()
	return DatabaseNow(t, rig.Database.Pool)
}
