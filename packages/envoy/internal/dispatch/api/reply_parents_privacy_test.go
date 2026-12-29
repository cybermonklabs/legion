package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestNamedPostsAreFoundOnlyInTheirMembers(t *testing.T) {
	t.Parallel()
	const quoted = `"` + missingResult + `"`
	for name, row := range map[string]struct {
		encoded string
		want    int
	}{
		"at any depth":     {`[{"in_reply_to":` + quoted + `},{"message":{"in_reply_to" : ` + quoted + `}}]`, 2},
		"a broadcast":      {`{"message":{"broadcast_id":` + quoted + `}}`, 1},
		"a side question":  {`{"rewrite":{"question_message":` + quoted + `}}`, 1},
		"both members":     {`{"deliveries":[{"reply_id":` + quoted + `}],"in_reply_to":` + quoted + `,"replies":[{"reply_id":` + quoted + `}]}`, 3},
		"null":             {`{"in_reply_to":null,"reply_id":null}`, 0},
		"no post id":       {`{"in_reply_to":"b1","reply_id":""}`, 0},
		"a longer member":  {`{"in_reply_to_block":` + quoted + `,"last_reply_id":` + quoted + `}`, 0},
		"inside a text":    {`{"body":"\"in_reply_to\":\"` + missingResult + `\""}`, 0},
		"a value, no name": {`{"body":"in_reply_to","id":` + quoted + `}`, 0},
		"cut short":        {`{"in_reply_to":"5d4a`, 0},
	} {
		t.Run(name, func(t *testing.T) {
			named := namedPosts([]byte(row.encoded))
			if len(named) != row.want {
				t.Fatalf("found %d posts, want %d", len(named), row.want)
			}
			from := 0
			for _, post := range named {
				if post.id != missingResult || post.start < from || row.encoded[post.start:post.end] != quoted {
					t.Errorf("found %s at %d, %q, after %d; want %s at %s, in the order they stand",
						post.id, post.start, row.encoded[post.start:post.end], from, missingResult, quoted)
				}
				from = post.end
			}
		})
	}
}

// The person who wrote the first message leaves its project: their unread mark and their Inbox start
// from the messages they wrote, so only their counts can show that a hidden first message leaves them.
func TestAnAnswerIsReadWithoutItsHiddenFirstMessage(t *testing.T) {
	t.Parallel()
	live := true
	var sent []map[string]any
	listener := sessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	statements := &statementCounter{}
	rig := newPrivateProjectRig(t, testServerOptions{envoyURL: listener.URL, tracer: statements})
	const writer, bystander = "writer@example.com", "bob"
	const firstWords, answerWords = "The private launch password is violet.", "The launch moved to Friday."

	seedMember(t, rig.database, rig.deps, writer, "restricted", privateTestProject)
	minted := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{
		"name": "private writer", "scopes": []string{model.ScopePerson}, "projects": []string{privateTestProject},
	}, writer)
	requireTaken(t, "mint the private credential", minted, http.StatusCreated)
	first := createdID(t, agentRequest(t, rig.handler, http.MethodPost, "/api/v1/agents/s1/messages", map[string]any{
		"body": firstWords, "delivery": "btw",
	}, decodeBody[agentTokenResponse](t, minted).Token))
	answer := createdID(t, replyTo(t, rig.handler, first, answerWords))
	for _, login := range []string{writer, bystander} {
		seedMember(t, rig.database, rig.deps, login, "full", "")
	}

	read := func(t *testing.T, login, path string, lookups int) string {
		t.Helper()
		since := statements.mark()
		response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
		requireTaken(t, login+" reading "+path, response, http.StatusOK)
		if asked := statements.countSQL(since, readablePostsStatement); asked != lookups {
			t.Errorf("%s as %s sent %d lookups of the posts it names, want %d", path, login, asked, lookups)
		}
		return response.Body.String()
	}
	pages := []string{"/api/v1/messages/" + answer, "/api/v2/messages/" + answer, "/api/v1/events/log", "/api/v2/events"}
	requireWhole := func(t *testing.T, login string, lookups int) {
		t.Helper()
		for _, path := range pages {
			body := read(t, login, path, lookups)
			for _, want := range []string{`"in_reply_to":"` + first + `"`, firstWords, answerWords} {
				if !strings.Contains(body, want) {
					t.Errorf("%s as %s lacks %s: %s", path, login, want, body)
				}
			}
		}
		assertAgentMessageList(t, rig.handler, login, []string{first})
		assertAgentMessagePage(t, rig.handler, login, "", 1, []string{first})
	}
	requireAnswerAlone := func(t *testing.T, login string) {
		t.Helper()
		for _, path := range pages {
			body := read(t, login, path, 1)
			for _, want := range []string{`"id":"` + answer + `"`, `"in_reply_to":null`, answerWords} {
				if !strings.Contains(body, want) {
					t.Errorf("%s as %s lacks %s: %s", path, login, want, body)
				}
			}
			for _, secret := range []string{first, "violet"} {
				if strings.Contains(body, secret) {
					t.Errorf("%s as %s discloses %q of the hidden first message: %s", path, login, secret, body)
				}
			}
		}
		for _, path := range []string{
			"/api/v1/messages/" + answer + "/blocks", "/api/v1/messages/" + answer + "/history", "/api/v2/messages/" + answer + "/corrections",
		} {
			if body := read(t, login, path, 0); strings.Contains(body, first) || strings.Contains(body, "violet") {
				t.Errorf("%s as %s discloses the hidden first message: %s", path, login, body)
			}
		}
		assertAgentMessageList(t, rig.handler, login, []string{})
		assertAgentMessagePage(t, rig.handler, login, "", 0, []string{})
	}
	requireWaiting := func(t *testing.T, want int) {
		t.Helper()
		assertAgentUnreadCount(t, rig.handler, writer, want)
		inbox := decodeBody[struct {
			Items  []struct{} `json:"items"`
			Counts struct {
				ThreadsUnread int `json:"threads_unread"`
			} `json:"counts"`
		}](t, dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/me/inbox", nil, writer))
		if len(inbox.Items) != want || inbox.Counts.ThreadsUnread != want {
			t.Errorf("the writer's Inbox holds %d items and counts %d unread threads, want %d of each",
				len(inbox.Items), inbox.Counts.ThreadsUnread, want)
		}
	}

	requireWhole(t, writer, 0)
	requireWhole(t, bystander, 0)
	requireWaiting(t, 1)

	rig.makePrivate(t)
	requireWhole(t, writer, 1)
	requireWaiting(t, 1)
	requireAnswerAlone(t, bystander)

	accessWrite(t, rig.database, "take the writer off the private project", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, rig.deps.Events, privateTestProject, access.PrincipalPerson, writer,
			model.Actor{Kind: "user", ID: brokerTestPerson})
		return err
	})
	requireAnswerAlone(t, writer)
	requireWaiting(t, 0)

	for _, version := range []string{"v1", "v2"} {
		for _, write := range []struct {
			method, path string
			body         any
		}{
			{http.MethodPatch, "", map[string]any{"body": "Changed."}},
			{http.MethodDelete, "", nil},
			{http.MethodPost, "/deliveries", map[string]any{"delivery": "btw"}},
		} {
			target := "/api/" + version + "/messages/"
			hidden := dispatchRequest(t, rig.handler, write.method, target+first+write.path, write.body, writer)
			missing := dispatchRequest(t, rig.handler, write.method, target+missingResult+write.path, write.body, writer)
			if hidden.Code != http.StatusNotFound || missing.Code != http.StatusNotFound ||
				hidden.Body.String() != strings.ReplaceAll(missing.Body.String(), missingResult, first) {
				t.Errorf("%s %s of the hidden first message = %d %s; of a missing one = %d %s",
					version, write.method+write.path, hidden.Code, hidden.Body, missing.Code, missing.Body)
			}
		}
	}
}

func (c *statementCounter) countSQL(since int, sql string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	count := 0
	for _, statement := range c.sent[since:] {
		if statement.sql == sql {
			count++
		}
	}
	return count
}
