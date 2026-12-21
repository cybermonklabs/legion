package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAgentMessageListRespectsIssueVisibility(t *testing.T) {
	t.Parallel()
	live := true
	var sent []map[string]any
	listener := sessionListener(t, &live, &sent)
	t.Cleanup(listener.Close)
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
	issue := createInteractionIssue(t, handler, "VAULT", "Server review", "Review the server.")
	seedMember(t, database, deps, "bob", "full", "")

	targeted := createIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "The first draft", "target": "session:s1", "delivery": "btw",
	}, "alice")
	delivered := createIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "The second draft", "target": "session:s1", "delivery": "btw",
	}, "alice")
	// Force the two roots to exercise different sides of the target/delivery union.
	seedExec(t, database, "a target-only root", `delete from message_deliveries where message_id = $1`, targeted.ID)
	seedExec(t, database, "a delivery-only root", `update messages set target = null where id = $1`, delivered.ID)
	seedExec(t, database, "the delivery-only root sorts first", `update messages set created_at = now() - interval '1 hour' where id = $1`, targeted.ID)
	makeMessageProjectPrivate(t, deps)

	for _, login := range []string{"alice", "bob"} {
		t.Run(login, func(t *testing.T) {
			var want, pageTwo []string
			if login == "alice" {
				want, pageTwo = []string{delivered.ID, targeted.ID}, []string{targeted.ID}
			}
			assertAgentMessageList(t, handler, login, want)
			assertAgentMessagePage(t, handler, login, "", len(want), want)
			assertAgentMessagePage(t, handler, login, "?limit=1&offset=1", len(want), pageTwo)
		})
	}
}

func TestAgentMessageListRespectsIssueLessSessionVisibility(t *testing.T) {
	t.Parallel()
	live := true
	var sent []map[string]any
	listener := sessionListener(t, &live, &sent)
	t.Cleanup(listener.Close)
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
	createInteractionIssue(t, handler, "VAULT", "Server review", "Review the server.")
	seedMember(t, database, deps, "bob", "full", "")
	response := postAgentMessage(t, handler, "s1", map[string]any{"body": "A direct message", "delivery": "btw"}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("send direct message: %d %s", response.Code, response.Body.String())
	}
	id := decodeBody[model.Message](t, response).ID
	seedExec(t, database, "filled session projects", `insert into session_projects_filled default values on conflict do nothing`)
	seedExec(t, database, "session acted in VAULT", `insert into session_projects (session_id, project_key) values ('s1', 'VAULT') on conflict do nothing`)
	seedExec(t, database, "Alice proved s1", `insert into session_owners (session_id, login) values ('s1', 'alice')`)

	for _, tc := range []struct {
		name, login string
		want        []string
	}{
		{"public project", "bob", []string{id}},
		{"private project member", "alice", []string{id}},
		{"private project nonmember", "bob", nil},
	} {
		if tc.name == "private project member" {
			makeMessageProjectPrivate(t, deps)
		}
		t.Run(tc.name, func(t *testing.T) {
			assertAgentMessageList(t, handler, tc.login, tc.want)
			assertAgentMessagePage(t, handler, tc.login, "?limit=1", len(tc.want), tc.want)
		})
	}
}

func makeMessageProjectPrivate(t *testing.T, deps Deps) {
	t.Helper()
	by := model.Actor{Kind: "user", ID: "alice"}
	accessWrite(t, deps.Store, "make VAULT private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, "VAULT", by.ID, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, "VAULT", model.ProjectPrivate, by)
		return err
	})
}

func TestAgentUnreadCountsExcludeAnUnreadableConversation(t *testing.T) {
	t.Parallel()
	live := true
	var sent []map[string]any
	listener := sessionListener(t, &live, &sent)
	t.Cleanup(listener.Close)
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
	issue := createInteractionIssue(t, handler, "VAULT", "Server review", "Review the server.")
	seedMember(t, database, deps, "bob", "full", "")
	seedExec(t, database, "filled session projects", `insert into session_projects_filled default values on conflict do nothing`)
	seedExec(t, database, "session acted in VAULT", `insert into session_projects (session_id, project_key) values ('s1', 'VAULT') on conflict do nothing`)
	seedExec(t, database, "Alice proved s1", `insert into session_owners (session_id, login) values ('s1', 'alice')`)

	roots := map[string]string{}
	for _, login := range []string{"alice", "bob"} {
		response := postAgentMessage(t, handler, "s1", map[string]any{"body": "Please check the server.", "delivery": "btw"}, login)
		if response.Code != http.StatusCreated {
			t.Fatalf("send as %s: %d %s", login, response.Code, response.Body.String())
		}
		root := decodeBody[model.Message](t, response)
		roots[login] = root.ID
		if response := replyTo(t, handler, root.ID, "The server is ready."); response.Code != http.StatusCreated {
			t.Fatalf("reply to %s: %d %s", login, response.Code, response.Body.String())
		}
	}

	t.Run("public", func(t *testing.T) { assertAgentUnreadCount(t, handler, "bob", 1) })
	makeMessageProjectPrivate(t, deps)
	t.Run("private", func(t *testing.T) {
		assertAgentUnreadCount(t, handler, "alice", 1)
		assertAgentUnreadCount(t, handler, "bob", 0)
	})

	root := createIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "A private issue update", "target": "session:s1", "delivery": "btw",
	}, "alice")
	if response := replyTo(t, handler, root.ID, "Seen."); response.Code != http.StatusCreated {
		t.Fatalf("reply to the issue message: %d %s", response.Code, response.Body.String())
	}
	t.Run("private issue reply", func(t *testing.T) {
		assertAgentUnreadCount(t, handler, "alice", 1)
		assertAgentUnreadCount(t, handler, "bob", 0)
	})

	t.Run("dismissed cursor", func(t *testing.T) {
		at := time.Now().UTC().Truncate(time.Microsecond)
		for _, tc := range []struct {
			login      string
			rows, code int
		}{
			{"alice", 1, http.StatusOK},
			{"bob", 0, http.StatusBadRequest},
		} {
			seedExec(t, database, "dismissal stored while the root was readable",
				`insert into user_agent_thread_dismissed (login, message_id, dismissed_at) values ($1, $2, $3)`,
				tc.login, roots[tc.login], at)
			path := "/api/v2/me/threads?kind=agent&state=dismissed"
			list := dispatchRequest(t, handler, http.MethodGet, path, nil, tc.login)
			if list.Code != http.StatusOK {
				t.Fatalf("read dismissed as %s: %d %s", tc.login, list.Code, list.Body.String())
			}
			if got := len(decodeBody[myThreadsV2](t, list).Items); got != tc.rows {
				t.Errorf("dismissed as %s: got %d rows, want %d", tc.login, got, tc.rows)
			}
			cursor := url.QueryEscape(at.Format(time.RFC3339Nano) + "," + roots[tc.login])
			after := dispatchRequest(t, handler, http.MethodGet, path+"&after="+cursor, nil, tc.login)
			if after.Code != tc.code {
				t.Errorf("after dismissed root as %s: %d %s, want %d", tc.login, after.Code, after.Body.String(), tc.code)
			} else if tc.code == http.StatusBadRequest {
				requireOpenedHitRefused(t, "after a hidden dismissal", after, apicode.PositionInvalid)
			}
		}
	})
}

func assertAgentUnreadCount(t *testing.T, handler http.Handler, login string, want int) {
	t.Helper()
	get := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		answer := dispatchRequest(t, handler, http.MethodGet, path, nil, login)
		if answer.Code != http.StatusOK {
			t.Fatalf("%s as %s: %d %s", path, login, answer.Code, answer.Body.String())
		}
		return answer
	}
	states := decodeBody[userAgentStates](t, get("/api/v1/me/agents/state"))
	if got := states["s1"].UnreadReplies; got != want {
		t.Errorf("agent state as %s: unread %d, want %d", login, got, want)
	}
	mark := decodeBody[markV2](t, get("/api/v2/me/marks/agent/s1"))
	if mark.UnreadReplies == nil || *mark.UnreadReplies != want {
		t.Errorf("agent mark as %s: want unread %d, got %+v", login, want, mark)
	}
	for _, state := range []string{"unread", "inbox"} {
		query := "?kind=agent&limit=1&state=" + state
		v1 := decodeBody[displaymodel.MyRepliesResponse](t, get("/api/v1/me/replies"+query))
		if v1.Total != want || len(v1.Rows) != want {
			t.Errorf("v1 %s as %s: %d rows, total %d, want %d", state, login, len(v1.Rows), v1.Total, want)
		}
		v2 := decodeBody[myThreadsV2](t, get("/api/v2/me/threads"+query))
		if v2.Total == nil || *v2.Total != want || len(v2.Items) != want {
			t.Errorf("v2 %s as %s: %d rows, want %d rows and total %d", state, login, len(v2.Items), want, want)
		}
	}
}

func assertAgentMessageList(t *testing.T, handler http.Handler, login string, want []string) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/s1/messages", nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("v1 as %s: %d %s", login, response.Code, response.Body.String())
	}
	reads := decodeBody[[]agentConversationRead](t, response)
	ids := make([]string, 0, len(reads))
	for _, read := range reads {
		ids = append(ids, read.Message.ID)
	}
	if reads == nil || !slices.Equal(ids, want) {
		t.Errorf("v1 as %s: got %v (null: %t), want %v", login, ids, reads == nil, want)
	}
}

func assertAgentMessagePage(t *testing.T, handler http.Handler, login, query string, total int, want []string) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/agents/s1/messages"+query, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("v2%s as %s: %d %s", query, login, response.Code, response.Body.String())
	}
	read := decodeBody[page[agentMessageV2]](t, response)
	ids := make([]string, 0, len(read.Items))
	for _, item := range read.Items {
		ids = append(ids, item.ID)
	}
	if read.Items == nil || !slices.Equal(ids, want) || read.Total != total {
		t.Errorf("v2%s as %s: got %v (null: %t), total %d; want %v, total %d", query, login, ids, read.Items == nil, read.Total, want, total)
	}
}
