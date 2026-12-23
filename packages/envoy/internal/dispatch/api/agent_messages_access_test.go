package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestAgentMessageListRespectsIssueVisibility(t *testing.T) {
	t.Parallel()
	live := true
	var sent []map[string]any
	listener := sessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
	issue := createInteractionIssue(t, handler, "VAULT", "Server review", "Review the server.")
	seedMember(t, database, deps, "bob", "full", "")

	targeted := createIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "The first draft", "target": "session:s1", "delivery": "btw",
	}, "alice")
	delivered := createIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "The second draft", "target": "session:s1", "delivery": "btw",
	}, "alice")
	// The relay beside the server sends each post and writes the session its delivery names, which
	// the delivery-only root below is found by.
	awaitIntentsSettled(t, database, targeted.ID, delivered.ID)
	// Force the two roots to exercise different sides of the mention/delivery union.
	seedExec(t, database, "a mention-only root", `delete from comment_deliveries where comment_id = $1`, targeted.ID)
	seedExec(t, database, "a delivery-only root", `delete from comment_mentions where comment_id = $1`, delivered.ID)
	seedExec(t, database, "the delivery-only root sorts first", `update comments set created_at = now() - interval '1 hour' where id = $1`, targeted.ID)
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

func TestAgentMessageListKeepsDirectConversationsWithPrivateProjects(t *testing.T) {
	t.Parallel()
	live := true
	var sent []map[string]any
	listener := sessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	handler, _, deps, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
	createInteractionIssue(t, handler, "VAULT", "Server review", "Review the server.")
	seedMember(t, deps.Store, deps, "bob", "full", "")
	response := postAgentMessage(t, handler, "s1", map[string]any{"body": "A direct message", "delivery": "btw"}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("send direct message: %d %s", response.Code, response.Body.String())
	}
	id := decodeBody[model.Message](t, response).ID

	assertAgentMessageList(t, handler, "bob", []string{id})
	makeMessageProjectPrivate(t, deps)
	for _, login := range []string{"alice", "bob"} {
		assertAgentMessageList(t, handler, login, []string{id})
		assertAgentMessagePage(t, handler, login, "?limit=1", 1, []string{id})
	}

	token := mintPersonalToken(t, handler, "alice", "session owner", []string{model.ScopePerson})
	v1 := agentRequest(t, handler, http.MethodGet, "/api/v1/agents/s1/messages?session=s1", nil, token.Token)
	if v1.Code != http.StatusOK {
		t.Fatalf("v1 as the session owner's token: %d %s", v1.Code, v1.Body.String())
	}
	if rows := decodeBody[[]agentConversationRead](t, v1); len(rows) != 1 || rows[0].Message.ID != id {
		t.Errorf("v1 hid the session owner's direct message: %s", v1.Body.String())
	}
	v2 := agentRequest(t, handler, http.MethodGet, "/api/v2/agents/s1/messages?session=s1", nil, token.Token)
	if v2.Code != http.StatusOK {
		t.Fatalf("v2 as the session owner's token: %d %s", v2.Code, v2.Body.String())
	}
	if read := decodeBody[page[agentMessageV2]](t, v2); read.Total != 1 || len(read.Items) != 1 || read.Items[0].ID != id {
		t.Errorf("v2 hid the session owner's direct message: %s", v2.Body.String())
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

func TestAgentUnreadCountsOnlyDirectRepliesWithPrivateProjects(t *testing.T) {
	t.Parallel()
	live := true
	var sent []map[string]any
	listener := sessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	handler, _, deps, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
	issue := createInteractionIssue(t, handler, "VAULT", "Server review", "Review the server.")
	seedMember(t, deps.Store, deps, "bob", "full", "")
	var issueRoots []string
	for _, login := range []string{"bob", "alice"} {
		root := createIssueMessage(t, handler, issue.Key, map[string]any{
			"body": "An issue update from " + login, "target": "session:s1", "delivery": "btw",
		}, login)
		issueRoots = append(issueRoots, root.ID)
	}
	// The session replies with the shared agent token, which sees the public projects alone
	// (access.Resolve), and the sight gate holds the reply to that, so it replies while VAULT is
	// still public; what is read below is read after VAULT turned private.
	for _, id := range issueRoots {
		if response := replyTo(t, handler, id, "Seen."); response.Code != http.StatusCreated {
			t.Fatalf("reply to the issue message: %d %s", response.Code, response.Body.String())
		}
	}
	makeMessageProjectPrivate(t, deps)
	t.Run("issue replies alone", func(t *testing.T) {
		assertAgentMessagePage(t, handler, "alice", "", 2, []string{issueRoots[1], issueRoots[0]})
		assertAgentMessagePage(t, handler, "bob", "", 0, nil)
		for _, login := range []string{"alice", "bob"} {
			assertAgentUnreadCount(t, handler, login, 0)
			assertAgentMessagePage(t, handler, login, "?unread=true", 0, nil)
		}
	})

	// The session's replies to the people's direct messages are written as rows, as
	// TestAgentReadsKeepTheVisibilitySnapshot writes its late replies: the shared agent token the
	// test's listener replies with acts as no person and proves no session, so while VAULT is
	// private the sight gate holds POST /messages/{id}/reply to a conversation of a session it
	// cannot read as one nobody holds (access.PartyClause). What is counted below is the rows.
	roots := map[string]string{}
	for _, login := range []string{"alice", "bob"} {
		response := postAgentMessage(t, handler, "s1", map[string]any{"body": "Please check the server.", "delivery": "btw"}, login)
		if response.Code != http.StatusCreated {
			t.Fatalf("send as %s: %d %s", login, response.Code, response.Body.String())
		}
		root := decodeBody[model.Message](t, response)
		roots[login] = root.ID
		seedExec(t, deps.Store, "the session's reply to "+login, `
			insert into messages (issue_key, author, body, target, in_reply_to)
			select issue_key, '{"kind":"session","id":"s1"}'::jsonb, $2::text, target, id from messages where id = $1`,
			root.ID, "The server is ready.")
	}

	t.Run("with direct replies", func(t *testing.T) {
		for login := range roots {
			assertAgentUnreadCount(t, handler, login, 1)
		}
		for login, rootID := range roots {
			assertAgentMessagePage(t, handler, login, "?unread=true", 1, []string{rootID})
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

type holdConversationStatement struct {
	prefix string
	before atomic.Pointer[func()]
}

func (h *holdConversationStatement) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(data.SQL, h.prefix) {
		if before := h.before.Swap(nil); before != nil {
			(*before)()
		}
	}
	return ctx
}

func (*holdConversationStatement) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestAgentReadsKeepTheVisibilitySnapshot(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			database := storetest.Open(t)
			probe := &holdConversationStatement{prefix: agentCommentRoots}
			handler, _, deps, _ := newRegisteredTestServer(t, testServerOptions{
				store:    &store.Store{Pool: storetest.Traced(t, database.Pool, probe, nil)},
				identity: headerIdentity(database),
			})
			deps.Store = database
			issue := createInteractionIssue(t, handler, "VAULT", "Snapshot review", "Read only the visible draft.")
			seedMember(t, database, deps, "bob", "full", "")
			const early, late = "Public draft", "Private draft"
			message := createIssueMessage(t, handler, issue.Key, map[string]any{
				"body": early, "target": "session:s1", "delivery": "btw",
			}, "bob")
			before := func() {
				makeMessageProjectPrivate(t, deps)
				seedExec(t, database, "posts written after the project became private", `
					with reply as (
						insert into comments (issue_key, author, body, reply_to, answers)
						select issue_key, '{"kind":"session","id":"s1"}'::jsonb, $2::text, id, id from comments where id = $1
					), root as (
						insert into comments (issue_key, author, body)
						values ($3, '{"kind":"user","id":"alice"}', $2)
						returning id
					)
					insert into comment_mentions (comment_id, target, delivery)
					select id, 'session:s1', 'btw' from root
				`, message.ID, late, issue.Key)
				seedExec(t, database, "late delivery and request key on Bob's existing post", `
					with delivery as (
						insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
						values ($1, 'session:s1', 2, 'btw', 's1', 'sent')
						returning comment_id
					)
					insert into comment_send_request_keys (comment_id, send_request_key)
					select comment_id, 'late-request-key' from delivery
				`, message.ID)
			}
			probe.before.Store(&before)
			path := "/api/" + version + "/agents/s1/messages"
			answer := dispatchRequest(t, handler, http.MethodGet, path, nil, "bob")
			if probe.before.Load() != nil {
				t.Fatal("the read never reached the statement that releases the private write")
			}
			if answer.Code != http.StatusOK {
				t.Fatalf("read as Bob: %d %s", answer.Code, answer.Body.String())
			}
			var root agentConversationMessage
			switch version {
			case "v1":
				rows := decodeBody[[]agentConversationRead](t, answer)
				if len(rows) != 1 || rows[0].Message.ID != message.ID || len(rows[0].Replies) != 0 {
					t.Fatalf("v1 exposed a row or reply written after the visibility read: %s", answer.Body.String())
				}
				root = rows[0].Message
			case "v2":
				read := decodeBody[page[agentMessageV2]](t, answer)
				if read.Total != 1 || len(read.Items) != 1 || read.Items[0].ID != message.ID || len(read.Items[0].Replies) != 0 {
					t.Fatalf("v2 exposed a row, count, or reply written after the visibility read: %s", answer.Body.String())
				}
				root = read.Items[0].agentConversationMessage
			}
			if len(root.Deliveries) != len(message.Deliveries) || slices.ContainsFunc(root.Deliveries, func(delivery model.MessageDelivery) bool {
				return delivery.Attempt == 2
			}) {
				t.Errorf("the delivery list included a late attempt or lost an existing one: %s", answer.Body.String())
			}
			if root.SendRequestKey != nil {
				t.Errorf("the read included the late request key %q", *root.SendRequestKey)
			}
		})
	}
}
