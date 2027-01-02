//go:build testhooks

package conversations_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

func TestALimitedMembersPostGoesToASessionOnlyWithALoginThatNamesItsProject(t *testing.T) {
	t.Parallel()
	direct := func(t *testing.T, handler http.Handler, _ string) string {
		t.Helper()
		return requireCreatedMessage(t, apitest.PostAgentMessage(t, handler, "s2", map[string]any{"body": "Please look.", "delivery": "steer"}, "bob@example.com")).ID
	}
	onIssue := func(t *testing.T, handler http.Handler, issue string) string {
		t.Helper()
		return apitest.CreateIssueMessage(t, handler, issue, map[string]any{"body": "Please look.", "target": "session:s2", "delivery": "steer"}, "bob@example.com").ID
	}
	mention := func(t *testing.T, handler http.Handler, issue string) string {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
			"body": "Please look.", "mentions": []map[string]any{{"target": "session:s2", "delivery": "steer"}},
		}, "bob@example.com")
		return apitest.DecodeBody[model.Comment](t, apitest.WantStatus(t, "comment on the issue", response, http.StatusCreated)).ID
	}
	edit := func(t *testing.T, handler http.Handler, issue string) string {
		t.Helper()
		writes := func(what, person, method, path, body string, status int) model.Comment {
			t.Helper()
			token := apitest.MintPersonalToken(t, handler, person, person+"'s machine", []string{}).Token
			return apitest.DecodeBody[model.Comment](t, apitest.WantStatus(t, what, apitest.AgentRequest(t, handler, method, path,
				map[string]any{"body": body, "actor": apitest.NamedSession("s9")}, token), status))
		}
		id := writes("an agent comments for alice", "alice", http.MethodPost, "/api/v1/issues/"+issue+"/comments", "Please look.", http.StatusCreated).ID
		writes("the same agent edits for bob", "bob@example.com", http.MethodPatch, "/api/v1/comments/"+id, "Please look, [tester](dispatch://agent/s2).", http.StatusOK)
		return id
	}
	underQuestionOf := func(asking string) func(*testing.T, http.Handler, string) string {
		return func(t *testing.T, handler http.Handler, issue string) string {
			t.Helper()
			token := apitest.MintPersonalToken(t, handler, "bob@example.com", "bob's machine", []string{}).Token
			asked := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks",
				map[string]any{"question": "Which quay?", "actor": apitest.NamedSession(asking)}, token)
			ask := apitest.DecodeBody[model.Ask](t, apitest.WantStatus(t, "an agent asks for bob", asked, http.StatusCreated)).ID
			response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
				"body": "The north one.", "ask_id": ask, "mentions": []map[string]any{{"target": "session:s2", "delivery": "steer"}},
			}, "alice")
			return apitest.DecodeBody[model.Comment](t, apitest.WantStatus(t, "alice comments under the question", response, http.StatusCreated)).ID
		}
	}
	quotingComment := func(t *testing.T, handler http.Handler, issue string) string {
		t.Helper()
		quoted := apitest.CreateThreadComment(t, handler, issue, map[string]any{"body": "The north quay."}, "bob@example.com").ID
		return apitest.CreateThreadComment(t, handler, issue, map[string]any{
			"body": "Please look.", "reply_to": quoted, "reply_to_block": "b1", "mentions": []map[string]any{{"target": "session:s2", "delivery": "steer"}},
		}, "alice").ID
	}
	quotingAgent := func(t *testing.T, handler http.Handler, issue string) string {
		t.Helper()
		token := apitest.MintPersonalToken(t, handler, "alice", "alice's machine", []string{}).Token
		quoted := apitest.CreateThreadComment(t, handler, issue, map[string]any{"body": "The north quay."}, "bob@example.com").ID
		response := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
			"body": "Please look.", "reply_to": quoted, "reply_to_block": "b1", "actor": apitest.NamedSession("s9"),
			"mentions": []map[string]any{{"target": "session:s2", "delivery": "steer"}},
		}, token)
		return apitest.DecodeBody[model.Comment](t, apitest.WantStatus(t, "an agent quotes for alice", response, http.StatusCreated)).ID
	}
	answeringMessage := func(t *testing.T, handler http.Handler, issue string) string {
		t.Helper()
		answered := apitest.CreateIssueMessage(t, handler, issue, map[string]any{"body": "The north quay."}, "bob@example.com").ID
		return apitest.CreateIssueMessage(t, handler, issue, map[string]any{
			"body": "Please look.", "in_reply_to": answered, "target": "session:s2", "delivery": "steer",
		}, "alice").ID
	}
	answeringItsMessage := func(t *testing.T, handler http.Handler, issue string) string {
		t.Helper()
		token := apitest.MintPersonalToken(t, handler, "bob@example.com", "bob's machine", []string{}).Token
		wrote := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/messages",
			map[string]any{"body": "The north quay.", "actor": apitest.NamedSession("ghost")}, token)
		answered := apitest.DecodeBody[model.Message](t, apitest.WantStatus(t, "an agent writes for bob", wrote, http.StatusCreated)).ID
		return apitest.CreateIssueMessage(t, handler, issue, map[string]any{
			"body": "Please look.", "in_reply_to": answered, "target": "session:ghost", "delivery": "steer",
		}, "alice").ID
	}
	const (
		messageAttempt = `select state, coalesce(error, '') from message_deliveries where message_id = $1 order by attempt desc limit 1`
		mentionAttempt = `select state, coalesce(error, '') from comment_deliveries where comment_id = $1 order by attempt desc limit 1`
		forTheWriter   = "not sent: no login of this session names a project that gives it this post"
		forTheWords    = "not sent: this post shows words of an invited person, and this agent does not work in a project where it may read them. " +
			"Write to it in a post of its own."
		ownWords = ""
	)
	for _, post := range []struct {
		name          string
		write         func(t *testing.T, handler http.Handler, issue string) string
		kind, attempt string
		to            string
		failure       string
	}{
		{"a direct message", direct, "messages", messageAttempt, "s2", forTheWriter},
		{"a message on an issue", onIssue, "messages", messageAttempt, "s2", forTheWriter},
		{"a mention in a comment", mention, "comments", mentionAttempt, "s2", forTheWriter},
		{"a mention in an edit", edit, "comments", mentionAttempt, "s2", forTheWriter},
		{"a full member's mention under the question of a limited member's agent", underQuestionOf("s9"), "comments", mentionAttempt, "s2", forTheWords},
		{"a full member's mention of the limited member's agent under its own question", underQuestionOf("s2"), "comments", mentionAttempt, "s2", ownWords},
		{"a full member's mention of an agent under a question that a limited member's token asked in its name", underQuestionOf("s2"), "comments",
			mentionAttempt, "s2", forTheWords},
		{"a full member's mention in a reply that quotes a limited member's comment", quotingComment, "comments", mentionAttempt, "s2", forTheWords},
		{"a mention by a full member's agent in a reply that quotes a limited member's comment", quotingAgent, "comments", mentionAttempt, "s2", forTheWords},
		{"a full member's reply to a limited member's message", answeringMessage, "messages", messageAttempt, "s2", forTheWords},
		{"a full member's reply to the limited member's agent, which the listener does not know", answeringItsMessage, "messages", messageAttempt, "ghost", ownWords},
	} {
		for _, session := range []struct {
			name, named string
			gets        bool
		}{
			{"a login of the session names the project", "{OTHER,TEST}", true},
			{"each login of the session names another project", "{OTHER}", false},
		} {
			t.Run(post.name+", "+session.name, func(t *testing.T) {
				t.Parallel()
				listener := apitest.StoppedAndLive(t)
				handler, database, deps := testserver.NewTakeOverWindowServer(t, testserver.TestServerOptions{EnvoyURL: listener.Url})
				issue := testserver.CreateTestIssue(t, handler, "TEST", "Rebuild the quay")
				login := func(named string) {
					t.Helper()
					seedLogins(t, database, post.to, named)
				}
				if post.failure == ownWords {
					apitest.SeedExec(t, database, "the tie of the session to its owner",
						`insert into session_owners (session_id, login) values ($1, 'bob@example.com')`, post.to)
				}
				id := post.write(t, handler, issue)
				relayed := func() (copies []string, state, failure string) {
					t.Helper()
					testserver.RelayOutOfItsRetries(t, database, id)
					testserver.AwaitIntentsSettled(t, database, id)
					for _, sent := range listener.SentTo(post.to) {
						payload, _ := sent["payload"].(string)
						copies = append(copies, payload)
					}
					for _, queued := range publishedBy(t, deps) {
						copies = append(copies, queued.Payload)
					}
					if err := database.Pool.QueryRow(t.Context(), post.attempt, id).Scan(&state, &failure); err != nil {
						t.Fatalf("read the newest attempt: %v", err)
					}
					return copies, state, failure
				}
				testserver.SeedMember(t, database, deps, "bob@example.com", "restricted", "TEST")
				login(session.named)

				retried := func() (copies []string, state, failure string) {
					t.Helper()
					apitest.WantStatus(t, "another person retries the delivery", apitest.DispatchRequest(t, handler, http.MethodPost,
						"/api/v2/"+post.kind+"/"+id+"/deliveries", map[string]any{"delivery": "steer"}, "alice"), http.StatusCreated)
					return relayed()
				}

				copies, state, failure := relayed()
				if !session.gets && post.failure != ownWords {
					requireFailed := func(try string) {
						t.Helper()
						if len(copies) != 0 || state != model.DeliveryStateFailed || failure != post.failure {
							t.Fatalf("after %s the post left in %d copies and its attempt is %s with %q, want no copy and a failure with %q",
								try, len(copies), state, failure, post.failure)
						}
					}
					requireFailed("the first try")
					copies, state, failure = retried()
					requireFailed("a retry")
					login("{OTHER,TEST}")
					copies, state, failure = retried()
				}
				if len(copies) != 1 || strings.Contains(copies[0], `"protected_projects":["login:TEST"]`) == (post.failure == ownWords) {
					t.Errorf("the post left as %q, want one copy that names the post's project for the login %t", copies, post.failure != ownWords)
				}
				if state == model.DeliveryStateFailed {
					t.Errorf("the attempt failed: %s", failure)
				}
			})
		}
	}
}

func seedLogins(t *testing.T, database *store.Store, session, projects string) {
	t.Helper()
	apitest.SeedExec(t, database, "the projects that the logins of "+session+" named", `
		insert into agent_sessions (id, person, target_project_keys) values ($1, 'alice', $2::text[])
		on conflict (id) do update set target_project_keys = excluded.target_project_keys`, session, projects)
}

func awaitAllSent(t *testing.T, database *store.Store, what string) {
	t.Helper()
	testwait.Until(t, what, func() (int, bool) {
		owed := apitest.CountRows(t, database, `select (select count(*) from event_delivery where published_at is null)
			+ (select count(*) from delivery_intents where state = 'pending')`)
		return int(owed), owed == 0
	})
}

type limitedWriter struct {
	name     string
	byPerson bool
	sends    func(t *testing.T, rig *testserver.BrokerTokenRig) apitest.Sender
}

func waysALimitedMemberWrites(guest, project string) []limitedWriter {
	return []limitedWriter{
		{"at sign-in", true, func(t *testing.T, rig *testserver.BrokerTokenRig) apitest.Sender {
			return func(method, path string, body any) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, rig.Handler, method, path, body, guest)
			}
		}},
		{"by a token of their own", false, func(t *testing.T, rig *testserver.BrokerTokenRig) apitest.Sender {
			minted := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/me/agent-tokens",
				map[string]any{"name": "bob's machine", "scopes": []string{model.ScopePerson}, "projects": []string{project}}, guest)
			token := apitest.DecodeBody[apitest.AgentTokenResponse](t, apitest.WantStatus(t, "bob makes a token", minted, http.StatusCreated)).Token
			return func(method, path string, body any) *httptest.ResponseRecorder {
				body.(map[string]any)["actor"] = apitest.NamedSession("bobs-agent")
				return apitest.AgentRequest(t, rig.Handler, method, path, body, token)
			}
		}},
		{"through their agent", false, func(t *testing.T, rig *testserver.BrokerTokenRig) apitest.Sender {
			return rig.AgentOf(t, guest, project)
		}},
	}
}

func TestALimitedMembersWordsReachNoAgentOutsideTheirProject(t *testing.T) {
	t.Parallel()
	const guest, project, holder = "bob@example.com", "TEST", "s1"
	sessions := []string{holder, "s2"}
	for _, way := range waysALimitedMemberWrites(guest, project) {
		for at, inside := range sessions {
			outside := sessions[1-at]
			t.Run(way.name+", and "+inside+" works in the project", func(t *testing.T) {
				t.Parallel()
				envoy, listener := apitest.NewMentionListener(t)
				published := &apitest.RecordingOutboxPublisher{}
				rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
					EnvoyURL: envoy.URL, EnvoyTimeout: apitest.PastAnyRun, OutboxPublisher: published, Relay: true,
				})
				issue := apitest.CreateInteractionIssue(t, rig.Handler, project, "Rebuild the quay", "before").Key
				machine := apitest.MintPersonalToken(t, rig.Handler, "alice", "alice's machine", []string{}).Token
				asks, assigned := map[string]string{}, map[string]string{}
				for _, session := range sessions {
					assigned[session] = apitest.CreatedIssue(t, "an issue for "+session, apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues",
						map[string]any{"project": project, "title": "An issue for " + session, "force": true}, "alice")).Key
					asked := apitest.AgentRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks",
						map[string]any{"question": "Which quay?", "actor": apitest.NamedSession(session)}, machine)
					asks[session] = apitest.DecodeBody[model.Ask](t, apitest.WantStatus(t, session+" asks", asked, http.StatusCreated)).ID
				}
				testserver.SeedMember(t, rig.Database, rig.Deps, guest, "restricted", project)
				for session, named := range map[string]string{inside: "{OTHER,TEST}", outside: "{OTHER}"} {
					seedLogins(t, rig.Database, session, named)
				}
				send := way.sends(t, rig)
				created := func(path string, body map[string]any) string {
					t.Helper()
					return apitest.DecodeBody[struct{ ID string }](t, apitest.WantStatus(t, "POST "+path, send(http.MethodPost, path, body), http.StatusCreated)).ID
				}
				steer := func(target string) []map[string]any {
					return []map[string]any{{"target": target, "delivery": "steer"}}
				}
				comments, messages := "/api/v1/issues/"+issue+"/comments", "/api/v1/issues/"+issue+"/messages"
				addressed := map[string]string{"role-mention": holder}
				apitest.WantStatus(t, "mention the role", send(http.MethodPost, comments,
					map[string]any{"body": "Please look: role-mention.", "mentions": steer("role:reviewer")}), http.StatusCreated)
				for _, session := range sessions {
					for _, write := range []struct {
						what string
						send func(words string) *httptest.ResponseRecorder
					}{
						{"mention", func(words string) *httptest.ResponseRecorder {
							return send(http.MethodPost, comments, map[string]any{"body": words, "mentions": steer("session:" + session)})
						}},
						{"message", func(words string) *httptest.ResponseRecorder {
							return send(http.MethodPost, messages, map[string]any{"body": words, "target": "session:" + session, "delivery": "steer"})
						}},
						{"private-word", func(words string) *httptest.ResponseRecorder {
							return send(http.MethodPost, "/api/v1/agents/"+session+"/messages", map[string]any{"body": words, "delivery": "steer"})
						}},
						{"edit", func(words string) *httptest.ResponseRecorder {
							comment := created(comments, map[string]any{"body": "Soon."})
							return send(http.MethodPatch, "/api/v1/comments/"+comment, map[string]any{"body": words + " [it](dispatch://agent/" + session + ")"})
						}},
						{"assignment", func(words string) *httptest.ResponseRecorder {
							return send(http.MethodPatch, "/api/v1/issues/"+assigned[session], map[string]any{"title": words, "route": "session:" + session})
						}},
						{"comment-under-its-question", func(words string) *httptest.ResponseRecorder {
							return send(http.MethodPost, comments, map[string]any{"body": words, "ask_id": asks[session]})
						}},
						{"answer", func(words string) *httptest.ResponseRecorder {
							return send(http.MethodPost, "/api/v1/asks/"+asks[session]+"/answer", map[string]any{"text": words, "selected": []string{}, "expected_edited_at": nil})
						}},
					} {
						words := write.what + "-for-" + session
						response := write.send("Please look: " + words + ".")
						addressed[words] = session
						if response.Code >= http.StatusMultipleChoices {
							t.Errorf("%s: %d %s, want it taken", words, response.Code, response.Body.String())
						}
					}
				}
				awaitAllSent(t, rig.Database, "every event and every delivery to leave")

				left := listener.Sent()
				published.Mu.Lock()
				for _, item := range published.Items {
					sent := apitest.MentionListenerSend{Role: item.Topic, Payload: item.Payload}
					if session, direct := strings.CutPrefix(item.Topic, contracts.LegacyAgentSubject("")); direct {
						sent.Session, sent.Role = session, ""
					}
					left = append(left, sent)
				}
				published.Mu.Unlock()
				for _, queued := range publishedBy(t, rig.Deps) {
					left = append(left, apitest.MentionListenerSend{Session: strings.TrimPrefix(queued.Topic, contracts.LegacyAgentSubject("")), Payload: queued.Payload})
				}
				for words, session := range addressed {
					reached := false
					for _, sent := range left {
						if !strings.Contains(sent.Body+sent.Payload, words) {
							continue
						}
						if !strings.Contains(sent.Payload, `"protected_projects":["login:`+project+`"]`) {
							t.Errorf("the words of the %s left for %s %s without the project that a login of their reader has to name: %s", words, sent.Session, sent.Role, sent.Payload)
						}
						if sent.Session == outside && sent.Role == "" {
							t.Errorf("the words of the %s went to %s: %s", words, outside, sent.Payload)
						}
						reached = reached || sent.Session == inside
					}
					if owed := session == inside && (way.byPerson || !strings.HasPrefix(words, "assignment")); owed && !reached {
						t.Errorf("the words of the %s did not reach %s", words, inside)
					}
				}
			})
		}
	}
}

func TestTheHolderOfARoleGetsALimitedMembersMentionOnce(t *testing.T) {
	t.Parallel()
	listener, _ := apitest.NewMentionListener(t)
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, EnvoyTimeout: apitest.PastAnyRun})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Rebuild the quay", "before").Key
	apitest.WantStatus(t, "route the issue to the role's holder", apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue,
		map[string]any{"route": "session:s1"}, "alice"), http.StatusOK)
	testserver.SeedMember(t, database, deps, "bob@example.com", "restricted", "TEST")
	apitest.SeedExec(t, database, "the projects that the holder's logins named",
		`insert into agent_sessions (id, person, target_project_keys) values ('s1', 'alice', '{OTHER,TEST}')
		on conflict (id) do update set target_project_keys = excluded.target_project_keys`)

	comment := apitest.CreateThreadComment(t, handler, issue, map[string]any{
		"body": "Please look.", "mentions": []map[string]any{{"target": "role:reviewer", "delivery": "steer"}},
	}, "bob@example.com").ID
	twice := publishedToSession(t, deps, issue, comment, "s1")
	settled := testserver.SettledCommentDeliveries(t, database, comment)
	if len(settled) != 1 || settled[0].State != model.DeliveryStateSent || settled[0].SessionID == nil || *settled[0].SessionID != "s1" {
		t.Fatalf("the mention of the role = %#v, want its one attempt sent to s1", settled)
	}
	if twice {
		t.Errorf("an event of comment %s went to s1 beside the mention, want the mention alone", comment)
	}
}

func TestALimitedMemberSeesSomebodyElsesAgentByItsIdAlone(t *testing.T) {
	t.Parallel()
	listener, _ := apitest.NewMentionListener(t)
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, EnvoyTimeout: apitest.PastAnyRun})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Rebuild the quay", "before").Key
	testserver.SeedMember(t, database, deps, "bob@example.com", "restricted", "TEST")
	apitest.SeedExec(t, database, "the persons of two agents", `
		insert into agent_sessions (id, person, target_project_keys) values ('s1', 'alice', '{TEST}'), ('s9', 'bob@example.com', '{TEST}')
		on conflict (id) do update set person = excluded.person, target_project_keys = excluded.target_project_keys`)
	for session, person := range map[string]string{"s1": "alice", "s9": "bob@example.com"} {
		token := apitest.MintListingToken(t, handler, person, person+"'s machine", []string{"TEST"})
		apitest.WantStatus(t, session+" comments for "+person, apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
			"body": "The quay is dry.", "actor": map[string]any{"kind": "session", "id": session, "origin": map[string]any{"session_title": "title of " + session, "cwd": "/srv/" + session}},
		}, token), http.StatusCreated)
	}
	mention := apitest.CreateThreadComment(t, handler, issue, map[string]any{
		"body": "Please look.", "mentions": []map[string]any{{"target": "role:legion-test-reviewer", "delivery": "steer"}},
	}, "bob@example.com").ID
	testserver.SettledCommentDeliveries(t, database, mention)

	for reader, hidden := range map[string]string{"alice": "", "bob@example.com": "s1"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/comments", nil, reader)
		for _, comment := range apitest.DecodeBody[[]model.Comment](t, apitest.WantStatus(t, reader+" reads the comments", response, http.StatusOK)) {
			author := comment.Author
			switch {
			case comment.ID == mention:
				if len(comment.Deliveries) != 1 || comment.Deliveries[0].State != model.DeliveryStateSent {
					t.Errorf("%s reads the mention of the role that s1 holds as %+v, want one delivery sent", reader, comment.Deliveries)
				}
			case author.Kind == "session" && (author.Owner == nil || (author.Origin == nil) != (author.ID == hidden)):
				t.Errorf("%s reads the author %+v, want its person, and its origin unless it is %q", reader, author, hidden)
			}
		}
		if told := strings.Contains(response.Body.String(), "title of s1"); told != (hidden == "") {
			t.Errorf("%s reads the title of alice's agent: %t, want %t", reader, told, hidden == "")
		}
	}
}

func TestALimitedMemberWritesToAnAgentOfTheirProjectAndReadsItsAnswer(t *testing.T) {
	t.Parallel()
	const bob = "bob@example.com"
	listener, _ := apitest.NewMentionListener(t)
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, EnvoyTimeout: apitest.PastAnyRun})
	quay := apitest.CreateInteractionIssue(t, handler, "TEST", "Rebuild the quay", "before")
	apitest.CreateInteractionIssue(t, handler, "OTHER", "Dredge the basin", "before")
	testserver.SeedMember(t, database, deps, bob, "restricted", "TEST")
	apitest.SeedExec(t, database, "an agent of alice in each project and one of bob", `
		insert into agent_sessions (id, person, target_project_keys) values ('s1', 'alice', '{TEST}'), ('s2', 'alice', '{OTHER}'), ('s3', 'bob@example.com', '{TEST}')
		on conflict (id) do update set person = excluded.person, target_project_keys = excluded.target_project_keys`)
	apitest.SeedExec(t, database, "an agent of alice whose own project is OTHER, with a login for TEST", `
		insert into agent_sessions (id, person, project_key, placed_by_broker, target_project_keys) values ('s4', 'alice', 'OTHER', true, '{TEST}')`)
	apitest.SeedExec(t, database, "bob's agent tied to him", `insert into session_owners (session_id, login) values ('s3', $1)`, bob)
	apitest.SeedExec(t, database, "the agents' projects marked filled", `insert into session_projects_filled default values on conflict do nothing`)
	type thread struct {
		Message model.Message   `json:"message"`
		Replies []model.Message `json:"replies"`
	}
	threads := func(session string) []thread {
		t.Helper()
		return apitest.DecodeBody[[]thread](t, apitest.WantStatus(t, "bob reads what he wrote to "+session,
			apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/"+session+"/messages", nil, bob), http.StatusOK))
	}
	requireThreads := func(what, session string, want ...string) {
		t.Helper()
		got := []string{}
		for _, thread := range threads(session) {
			got = append(got, thread.Message.Body)
		}
		if slices.Sort(got); !slices.Equal(got, want) {
			t.Errorf("%s: bob reads the threads %q of %s, want %q", what, got, session, want)
		}
	}
	requireUnknown := func(session string) {
		t.Helper()
		answer := apitest.WantStatus(t, "bob writes to "+session, apitest.PostAgentMessage(t, handler, session, map[string]any{"body": "Is it dry?", "delivery": "steer"}, bob), http.StatusCreated)
		sent := apitest.DecodeBody[struct {
			model.Message
			Recipients model.WriteRecipients `json:"write_recipients"`
		}](t, answer)
		if len(sent.Deliveries) != 1 || sent.Deliveries[0].State != model.DeliveryStatePending || sent.Recipients.Known || len(sent.Recipients.Items) != 0 {
			t.Errorf("a message to %s answers %s, want a pending attempt and no recipient", session, answer.Body)
		}
		testserver.AwaitIntentsSettled(t, database, sent.ID)
		requireThreads("an agent he may not write to", session)
	}

	asked := requireCreatedMessage(t, apitest.PostAgentMessage(t, handler, "s1", map[string]any{"body": "Is the quay dry?", "delivery": "steer"}, bob)).ID
	testserver.AwaitIntentsSettled(t, database, asked)
	token := apitest.MintPersonalToken(t, handler, "alice", "alice's machine", nil).Token
	apitest.WantStatus(t, "s1 answers", apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/messages/"+asked+"/reply",
		map[string]any{"body": "It is dry.", "attempt": 1, "actor": apitest.NamedSession("s1")}, token), http.StatusCreated)
	for _, session := range []string{"s1", "s3"} {
		requireCreatedMessage(t, apitest.PostAgentMessage(t, handler, session, map[string]any{"body": "Alice asks.", "delivery": "steer"}, "alice"))
	}

	if got := threads("s1"); len(got) != 1 || got[0].Message.ID != asked || len(got[0].Message.Deliveries) != 1 || got[0].Message.Deliveries[0].State != model.DeliveryStateSent ||
		len(got[0].Replies) != 1 || got[0].Replies[0].Body != "It is dry." {
		t.Errorf("bob reads %+v of s1, want his own message alone, sent and answered", got)
	}

	onIssue := func(body string, answers *string, target, login string) string {
		t.Helper()
		input := map[string]any{"body": body}
		if answers != nil {
			input["in_reply_to"] = *answers
		}
		if target != "" {
			input["target"], input["delivery"] = target, "steer"
		}
		return apitest.CreateIssueMessage(t, handler, quay.Key, input, login).ID
	}
	onIssue("Alice alone.", nil, "session:s1", "alice")
	joined := onIssue("Alice, and bob below.", nil, "session:s1", "alice")
	more := onIssue("It leaks.", &joined, "", "alice")
	onIssue("I can look.", &more, "", bob)
	bobs := apitest.MintListingToken(t, handler, bob, "bob's machine", []string{"TEST"})
	apitest.WantStatus(t, "an agent of bob asks s1 on the issue", apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+quay.Key+"/messages", map[string]any{
		"body": "Bob's agent asks.", "target": "session:s1", "delivery": "steer", "actor": apitest.NamedSession("s5")}, bobs), http.StatusCreated)
	requireThreads("somebody else's agent", "s1", "Alice, and bob below.", "Bob's agent asks.", "Is the quay dry?")

	inOther := apitest.MintListingToken(t, handler, "alice", "alice's machine for OTHER", []string{"OTHER"})
	var last string
	for _, from := range []struct{ session, token, body string }{
		{"s1", token, "Her agent asks."}, {"s4", token, "An agent of OTHER asks that also works in TEST."}, {"s2", inOther, "An agent of OTHER asks."},
	} {
		last = requireCreatedMessage(t, apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/agents/s3/messages?session="+from.session,
			map[string]any{"body": from.body, "delivery": "steer"}, from.token)).ID
	}
	testserver.AwaitIntentsSettled(t, database, last)
	requireThreads("his own agent", "s3", "Alice asks.", "Her agent asks.")
	requireUnknown("s2")
	requireUnknown("nobody-knows-it")

	apitest.CreateInteractionIssue(t, handler, "VEILED", "Survey the quarry", "before")
	apitest.SeedExec(t, database, "a hidden project that s1 worked in", `insert into session_projects (session_id, project_key) values ('s1', 'VEILED')`)
	apitest.AccessWrite(t, database, "make VEILED private", func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `update projects set visibility = 'private' where key = 'VEILED'`)
		return err
	})
	requireUnknown("s1")
	requireThreads("his own agent, where a hidden one wrote", "s3", "Alice asks.")
}

func TestTheVersionOfAnAcceptedSuggestionNamesThePersonWhoSuggestedIt(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Rebuild the quay", "The north quay.").Key
	suggestion := apitest.CreateThreadComment(t, handler, issue, map[string]any{
		"body": "Suggested.", "anchor": map[string]any{"artifact": "spec", "quote": "north"}, "suggestion": map[string]string{"replace_with": "south"},
	}, "bob@example.com").ID
	before := apitest.CountRows(t, database, `select coalesce(max(id), 0) from events`)
	apitest.WantStatus(t, "accept the suggestion", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+suggestion+"/accept",
		map[string]any{}, "alice"), http.StatusOK)
	var editor, cause string
	if err := database.Pool.QueryRow(t.Context(), `
		select actor->>'id', coalesce(caused_by::text, 'nobody') from events where type = 'artifact.version' and id > $1 order by id limit 1
	`, before).Scan(&editor, &cause); err != nil {
		t.Fatalf("read the version's event: %v", err)
	}
	if editor != "alice" || cause != "{bob@example.com}" {
		t.Errorf("the version is by %s and names %s as its cause, want alice and bob", editor, cause)
	}
}

// TestALimitedMemberCannotTellAnAgentElsewhereFromNoAgent holds that what a limited member writes to an agent of another
// project, and to an id that no agent has, gives one answer, both at once and after the delivery has ended.
func TestALimitedMemberCannotTellAnAgentElsewhereFromNoAgent(t *testing.T) {
	t.Parallel()
	const guest, project = "bob@example.com", "TEST"
	const elsewhere, nobody = "s1", "s7"
	varies := regexp.MustCompile(`TEST-\d+|"([a-z_]*seq(uence)?|id|number)":\d+|"event_ids":\[[0-9,]*\]|"(etag|rank)":"[^"]*"`)
	for _, way := range waysALimitedMemberWrites(guest, project) {
		t.Run(way.name, func(t *testing.T) {
			t.Parallel()
			envoy, listener := apitest.NewMentionListener(t)
			lookups := func() int {
				listener.Mu.Lock()
				defer listener.Mu.Unlock()
				return listener.LookupsAnswered
			}
			rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
				EnvoyURL: envoy.URL, EnvoyTimeout: apitest.PastAnyRun, OutboxPublisher: &apitest.RecordingOutboxPublisher{}, Relay: true,
			})
			machine := apitest.MintPersonalToken(t, rig.Handler, "alice", "alice's machine", []string{}).Token
			other := apitest.CreateInteractionIssue(t, rig.Handler, "OTHER", "Paint the boat", "before").Key
			apitest.WantStatus(t, "the agent works elsewhere", apitest.AgentRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+other+"/comments",
				map[string]any{"body": "Done.", "actor": apitest.NamedSession(elsewhere)}, machine), http.StatusCreated)
			seedLogins(t, rig.Database, elsewhere, "{OTHER}")
			apitest.CreateInteractionIssue(t, rig.Handler, project, "Sweep the quay", "before")
			issues := map[string]string{}
			for _, session := range []string{elsewhere, nobody} {
				issues[session] = apitest.CreatedIssue(t, "an issue", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues",
					map[string]any{"project": project, "title": "Rebuild the quay " + uuid.NewString()}, "alice")).Key
			}
			testserver.SeedMember(t, rig.Database, rig.Deps, guest, "restricted", project)
			send := way.sends(t, rig)

			reads := map[string]map[string]string{elsewhere: {}, nobody: {}}
			keep := func(session, what string, response *httptest.ResponseRecorder) {
				if response.Code >= http.StatusMultipleChoices {
					t.Errorf("%s, for %s: %d %s, want a success", what, session, response.Code, response.Body.String())
				}
				body := strings.ReplaceAll(response.Body.String(), session, "the-agent")
				reads[session][what] = fmt.Sprintf("%d %s", response.Code, varies.ReplaceAllString(perRequestValues.ReplaceAllString(body, "-"), "-"))
			}
			for session, issue := range issues {
				at, comments := "/api/v1/issues/"+issue, "/api/v1/issues/"+issue+"/comments"
				steer := []map[string]any{{"target": "session:" + session, "delivery": "steer"}}
				edited := apitest.DecodeBody[struct{ ID string }](t, apitest.WantStatus(t, "a comment to edit",
					send(http.MethodPost, comments, map[string]any{"body": "Soon."}), http.StatusCreated)).ID
				for _, write := range []struct {
					what, method, path string
					body               map[string]any
					mentions           bool
				}{
					{"a mention", http.MethodPost, comments, map[string]any{"body": "Please look.", "mentions": steer}, true},
					{"a message", http.MethodPost, at + "/messages", map[string]any{"body": "Please look.", "target": "session:" + session, "delivery": "steer"}, false},
					{"an edit", http.MethodPatch, "/api/v1/comments/" + edited, map[string]any{"body": "Please look, [it](dispatch://agent/" + session + ")."}, true},
					{"an assignment", http.MethodPatch, at, map[string]any{"route": "session:" + session}, false},
				} {
					before := lookups()
					keep(session, "the answer to "+write.what, send(write.method, write.path, write.body))
					awaitAllSent(t, rig.Database, "the delivery of "+write.what+" to end")
					if after := lookups(); write.mentions && after != before {
						t.Errorf("%s of %s asked the listener %d times, want none", write.what, session, after-before)
					}
				}
				for _, version := range []string{"v1", "v2"} {
					for _, list := range []string{"", "/comments", "/messages", "/events"} {
						keep(session, "/api/"+version+"/issues/{key}"+list,
							apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/"+version+"/issues/"+issue+list, nil, guest))
					}
				}
			}
			for what, got := range reads[elsewhere] {
				if want := reads[nobody][what]; got != want {
					t.Errorf("%s tells an agent of another project from no agent:\n%s\n%s", what, got, want)
				}
			}
		})
	}
}
