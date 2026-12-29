package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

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

// The agent's home becomes known after the person wrote to it, so the answer takes the agent's
// project and the question stays the person's own.
func TestADeliveryIsReadWithoutItsHiddenAnswer(t *testing.T) {
	t.Parallel()
	live := true
	var sent []map[string]any
	listener := sessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	statements := &statementCounter{}
	rig := newPrivateProjectRig(t, testServerOptions{envoyURL: listener.URL, tracer: statements})
	const asker, member = "bob", brokerTestPerson
	const answerWords = "The private launch password is violet."
	seedMember(t, rig.database, rig.deps, asker, "full", "")

	send := func(version string) *httptest.ResponseRecorder {
		return keyedRequest(t, rig.handler, http.MethodPost, "/api/"+version+"/agents/s1/messages",
			map[string]any{"body": "When is the launch?", "delivery": "btw"}, asker, "ask-in-"+version)
	}
	versions := []string{"v1", "v2"}
	questions, answers := map[string]string{}, map[string]string{}
	for _, version := range versions {
		questions[version] = createdID(t, send(version))
	}
	seedExec(t, rig.database, "the agent's private home", `
		insert into agent_sessions (id, project_key, placed_by_broker, person) values ('s1', $1, true, $2)
		on conflict (id) do update set project_key = excluded.project_key, placed_by_broker = true, person = excluded.person`,
		privateTestProject, member)
	for _, version := range versions {
		answers[version] = createdID(t, replyTo(t, rig.handler, questions[version], answerWords))
	}
	comment := func(project string) string {
		issue := rig.issue(t, project, "An issue of "+project, nil)
		return createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "Answered here."}))
	}
	shownComment, hiddenComment := comment(brokerTestProject), comment(privateTestProject)

	requireReads := func(t *testing.T, login string, lookups int, seesAnswer bool) {
		t.Helper()
		for _, version := range versions {
			question, answer := questions[version], answers[version]
			get := func(path string) func() *httptest.ResponseRecorder {
				return func() *httptest.ResponseRecorder {
					return dispatchRequest(t, rig.handler, http.MethodGet, "/api/"+version+path, nil, login)
				}
			}
			reads := []struct {
				what   string
				status int
				send   func() *httptest.ResponseRecorder
			}{
				{"the message", http.StatusOK, get("/messages/" + question)},
				{"the conversation", http.StatusOK, get("/agents/s1/messages")},
			}
			if login == asker {
				reads = append(reads, struct {
					what   string
					status int
					send   func() *httptest.ResponseRecorder
				}{"the repeated send", http.StatusCreated, func() *httptest.ResponseRecorder { return send(version) }})
			}
			for _, read := range reads {
				since := statements.mark()
				response := read.send()
				requireTaken(t, version+": "+read.what+" as "+login, response, read.status)
				if asked := statements.countSQL(since, readablePostsStatement); asked != lookups {
					t.Errorf("%s: %s as %s sent %d lookups of the posts it names, want %d", version, read.what, login, asked, lookups)
				}
				body := response.Body.String()
				want := `"reply_id":null`
				if seesAnswer {
					want = `"reply_id":"` + answer + `"`
				}
				for _, part := range []string{question, `"state":"sent"`, want} {
					if !strings.Contains(body, part) {
						t.Errorf("%s: %s as %s lacks %s: %s", version, read.what, login, part, body)
					}
				}
				if !seesAnswer && (strings.Contains(body, answer) || strings.Contains(body, "violet")) {
					t.Errorf("%s: %s as %s discloses the hidden answer: %s", version, read.what, login, body)
				}
			}
		}
	}

	requireReads(t, asker, 0, true)
	requireReads(t, member, 0, true)

	rig.makePrivate(t)
	for _, version := range versions {
		requireTaken(t, "the asker reading the hidden answer",
			dispatchRequest(t, rig.handler, http.MethodGet, "/api/"+version+"/messages/"+answers[version], nil, asker), http.StatusNotFound)
	}
	requireReads(t, member, 1, true)
	requireReads(t, asker, 1, false)

	viewer := model.Viewer{Open: true, Person: asker, Sees: []string{brokerTestProject}, AnyPrivate: true}
	since := statements.mark()
	readable, err := readablePosts(t.Context(), rig.served.deps.Store.Pool, viewer,
		[]namedPost{{id: shownComment}, {id: hiddenComment}, {id: questions["v1"]}, {id: answers["v1"]}})
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{shownComment: true, hiddenComment: false, questions["v1"]: true, answers["v1"]: false} {
		if readable[id].reads != want {
			t.Errorf("post %s reads as visible=%t, want %t", id, readable[id].reads, want)
		}
	}
	if asked := statements.countSQL(since, readablePostsStatement); asked != 1 {
		t.Errorf("messages and comments took %d lookups, want one", asked)
	}

	event := model.Event{Type: "message.edited", Payload: json.RawMessage(
		`{"id":"` + questions["v1"] + `","in_reply_to":null,"deliveries":[{"attempt":1,"reply_id":"` + answers["v1"] + `"},{"attempt":2,"reply_id":"` + shownComment + `"}]}`)}
	reader, err := rig.served.newEventReader(t.Context(), model.Actor{}, viewer, 1, func(int) model.Event { return event })
	if err != nil {
		t.Fatal(err)
	}
	changed, err := projectEventRelationships(&event, reader)
	if err != nil {
		t.Fatal(err)
	}
	payload := string(event.Payload.(json.RawMessage))
	if !changed || strings.Contains(payload, answers["v1"]) || !strings.Contains(payload, `"reply_id":null`) || !strings.Contains(payload, shownComment) {
		t.Errorf("the event projects to changed=%t %s, want the hidden answer alone blanked", changed, payload)
	}

	projects := []string{brokerTestProject, privateTestProject}
	for _, reader := range []struct {
		name   string
		viewer model.Viewer
		sees   bool
	}{
		{"the outsider", viewer, false},
		{"a member of both projects", model.Viewer{Open: true, Person: member, Sees: projects, AnyPrivate: true}, true},
		{"the author's session", model.Viewer{Session: "s1", Sees: projects, AnyPrivate: true}, true},
	} {
		for form, encode := range map[string]func(message string) string{
			"as stored": func(message string) string {
				if message != "" {
					message = `, "question_message": "` + message + `"`
				}
				return `{"id": "` + questions["v1"] + `", "rewrite": {"by": "person", "reason": "", "original": {"body": "Ship?"}, "agent_answer": true` + message + `}}`
			},
			"as written": func(message string) string {
				if message != "" {
					message = `"question_message":"` + message + `",`
				}
				return `{"id":"` + questions["v1"] + `","rewrite":{"by":"person","reason":"","agent_answer":true,` + message + `"original":{"body":"Ship?"}}}`
			},
		} {
			event := model.Event{Type: "ask.edited", Payload: json.RawMessage(encode(answers["v1"]))}
			want := encode("")
			if reader.sees {
				want = encode(answers["v1"])
			}
			projection, err := rig.served.newEventReader(t.Context(), model.Actor{}, reader.viewer, 1, func(int) model.Event { return event })
			if err != nil {
				t.Fatal(err)
			}
			if _, err := projectEventRelationships(&event, projection); err != nil {
				t.Fatal(err)
			}
			if payload := string(event.Payload.(json.RawMessage)); payload != want {
				t.Errorf("%s reads the rewrite's event, %s, as %s, want %s", reader.name, form, payload, want)
			}
		}
	}
}

// The planner's home becomes known after the send: a recipient of the private project at the send
// would hide the whole broadcast from its sender.
func TestABroadcastCountsOnlyTheAnswersItsReaderSees(t *testing.T) {
	t.Parallel()
	listener, _ := newBroadcastListener(t, broadcastSessions)
	rig := newPrivateProjectRig(t, testServerOptions{envoyURL: listener.URL})
	const sender, member = "bob", brokerTestPerson
	seedMember(t, rig.database, rig.deps, sender, "full", "")
	response := postBroadcast(t, rig.handler, map[string]any{
		"body": "Status?", "delivery": "btw", "session_ids": []string{"planner", "tester"},
	}, sender)
	requireTaken(t, "send the broadcast", response, http.StatusCreated)
	sent := decodeBody[broadcastResponse](t, response)
	homes := map[string]string{"planner": privateTestProject, "tester": brokerTestProject}
	for _, recipient := range sent.Recipients {
		seedBroadcastSession(t, rig, recipient.SessionID, homes[recipient.SessionID])
		answered := bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/messages/"+recipient.Message.ID+"/reply", map[string]any{
			"actor": map[string]any{"kind": "session", "id": recipient.SessionID}, "attempt": 1, "body": "Green.",
		})
		requireTaken(t, recipient.SessionID+" answering the broadcast", answered, http.StatusCreated)
	}

	type summary struct {
		ID         string `json:"id"`
		Recipients int    `json:"recipients"`
		Replies    int    `json:"replies"`
	}
	requireReplies := func(t *testing.T, login string, replies int) {
		t.Helper()
		list := func(version string) *httptest.ResponseRecorder {
			response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/"+version+"/broadcasts", nil, login)
			requireTaken(t, version+" broadcasts as "+login, response, http.StatusOK)
			return response
		}
		want := summary{ID: sent.ID, Recipients: 2, Replies: replies}
		for version, summaries := range map[string][]summary{
			"v1": decodeBody[[]summary](t, list("v1")),
			"v2": decodeBody[page[summary]](t, list("v2")).Items,
		} {
			if len(summaries) != 1 || summaries[0] != want {
				t.Errorf("%s broadcasts as %s = %+v, want %+v alone", version, login, summaries, want)
			}
		}
	}
	requireReplies(t, sender, 2)
	requireReplies(t, member, 2)
	rig.makePrivate(t)
	requireReplies(t, member, 2)
	requireReplies(t, sender, 1)
}

// TestAMessageNamesNoBroadcastThatItsReaderCannotSee: one broadcast went to a visible and to a hidden session, so it is
// hidden from whoever does not see both. The visible session's message stays, and its broadcast's id beside a broadcast
// that answers as missing would tell of the hidden recipient. A broadcast to the visible session alone keeps its name
// for a full member. A limited member opens no broadcast of another writer that belongs to no project.
func TestAMessageNamesNoBroadcastThatItsReaderCannotSee(t *testing.T) {
	t.Parallel()
	rig, _ := newHiddenReadsRig(t)
	type sentTo struct{ broadcast, message string }
	send := func(sessions ...string) sentTo {
		t.Helper()
		response := postBroadcast(t, rig.handler, map[string]any{"body": "Status?", "delivery": "btw", "session_ids": sessions}, brokerTestPerson)
		requireTaken(t, "send the broadcast", response, http.StatusCreated)
		sent := decodeBody[broadcastResponse](t, response)
		if len(sent.Recipients) != len(sessions) || sent.Recipients[0].SessionID != readShown {
			t.Fatalf("the broadcast went to %+v, want %v", sent.Recipients, sessions)
		}
		return sentTo{sent.ID, sent.Recipients[0].Message.ID}
	}
	mixed, alone := send(readShown, readHidden), send(readShown)
	rig.makePrivate(t)
	settleServed(t, rig.served)
	named := func(broadcast string) string { return `"broadcast_id":"` + broadcast + `"` }
	for _, version := range []string{"v1", "v2"} {
		read := func(login, path string, status int) string {
			t.Helper()
			response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/"+version+path, nil, login)
			requireTaken(t, "GET /api/"+version+path+" as "+login, response, status)
			return response.Body.String()
		}
		if body := read(brokerTestPerson, "/messages/"+mixed.message, http.StatusOK); !strings.Contains(body, named(mixed.broadcast)) {
			t.Errorf("%s: who sees both sessions reads the message without its broadcast: %s", version, body)
		}
		for _, reader := range followerReaders {
			if body := read(reader.login, "/messages/"+mixed.message, http.StatusOK); strings.Contains(body, mixed.broadcast) || !strings.Contains(body, `"broadcast_id":null`) {
				t.Errorf("%s: %s reads the message with a broadcast that they cannot see: %s", version, reader.login, body)
			}
			closed, opened := []string{mixed.broadcast}, reader.kind == "full"
			if body := read(reader.login, "/messages/"+alone.message, http.StatusOK); strings.Contains(body, named(alone.broadcast)) != opened || !opened && !strings.Contains(body, `"broadcast_id":null`) {
				t.Errorf("%s: %s reads the message to the visible session, want its broadcast named: %t: %s", version, reader.login, opened, body)
			}
			if opened {
				read(reader.login, "/broadcasts/"+alone.broadcast, http.StatusOK)
			} else {
				closed = append(closed, alone.broadcast)
			}
			for _, broadcast := range closed {
				if hidden, missing := read(reader.login, "/broadcasts/"+broadcast, http.StatusNotFound), read(reader.login, "/broadcasts/"+missingResult, http.StatusNotFound); hidden != missing {
					t.Errorf("%s: %s reads the hidden broadcast as %s, and a missing one as %s", version, reader.login, hidden, missing)
				}
			}
		}
	}
	const log = "/api/v1/events/log?after=0&limit=1000"
	for login, sees := range map[string]bool{brokerTestPerson: true, followerReaders[0].login: false} {
		response := dispatchRequest(t, rig.handler, http.MethodGet, log, nil, login)
		requireTaken(t, "read the event log as "+login, response, http.StatusOK)
		if strings.Contains(response.Body.String(), mixed.broadcast) != sees {
			t.Errorf("%s finds the broadcast in the event log, want it there: %t: %s", login, sees, response.Body)
		}
	}
}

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
