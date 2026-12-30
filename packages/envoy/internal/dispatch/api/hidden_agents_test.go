package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type agentQuestions struct{ asked atomic.Int64 }

func (q *agentQuestions) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "dispatch_agent_standings") {
		q.asked.Add(1)
	}
	return ctx
}

func (q *agentQuestions) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

const (
	agentOfHidden     = "agent-of-the-hidden-project"
	agentOfNoProject  = "agent-of-no-project"
	agentWithoutARow  = "agent-without-a-row"
	agentOfNoSuchName = "agent-of-a-project-nobody-made"
	agentOfTwo        = "agent-that-wrote-in-two-projects"
	agentOfLimited    = "agent-of-a-limited-member"
)

type agentAuthorRig struct {
	*privateProjectRig
	questions *agentQuestions
	issue     string
}

func newAgentAuthorRig(t *testing.T) *agentAuthorRig {
	t.Helper()
	questions := &agentQuestions{}
	rig := &agentAuthorRig{privateProjectRig: newPrivateProjectRig(t, testServerOptions{tracer: questions}), questions: questions}
	for login, kind := range map[string]string{"bob": "full", "carol": "restricted", "dan": "restricted"} {
		project := brokerTestProject
		if kind == "full" {
			project = ""
		}
		seedMember(t, rig.database, rig.deps, login, kind, project)
	}
	rig.issue = rig.privateProjectRig.issue(t, brokerTestProject, "Written by many agents", nil)
	return rig
}

func (rig *agentAuthorRig) token(session, person string, projects ...string) string {
	token := strings.Join(append([]string{"token", session, person}, projects...), "-")
	answer := liveNamedToken(rig.caller.jkt)
	answer.Session, answer.Person, answer.Projects = session, person, projects
	rig.broker.Says(token, answer)
	return token
}

func (rig *agentAuthorRig) comment(t *testing.T, session, person string, projects ...string) string {
	t.Helper()
	return createdID(t, rig.send(t, rig.token(session, person, projects...), http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments",
		map[string]any{"body": "Written by an agent.", "actor": map[string]any{"kind": "session", "id": session}}))
}

func (rig *agentAuthorRig) commentBy(t *testing.T, author string) string {
	t.Helper()
	id := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments", map[string]any{"body": "Written by an agent."}))
	seedExec(t, rig.database, "give the comment its author", `update comments set author = $2::jsonb where id = $1::uuid`, id, author)
	return id
}

// TestAnAgentIsHiddenByItsStoredProjectOrTheOneOnTheActor: Dispatch stands in the place of an agent whose project is
// hidden from the reader, whichever of the two names it. An agent of which neither names a project stays named for a full
// member, and for a limited member only where the actor names that member as its owner.
func TestAnAgentIsHiddenByItsStoredProjectOrTheOneOnTheActor(t *testing.T) {
	t.Parallel()
	rig := newAgentAuthorRig(t)
	const owner = brokerTestPerson
	private := rig.privateProjectRig.issue(t, privateTestProject, "Where the agent works", nil)
	createdID(t, rig.send(t, rig.token(agentOfHidden, owner, privateTestProject), http.MethodPost, "/api/v1/issues/"+private+"/comments",
		map[string]any{"body": "At work.", "actor": map[string]any{"kind": "session", "id": agentOfHidden}}))

	const inside, full, limited, otherLimited = "a member of the hidden project", "a full member outside", "carol, a limited member", "dan, another limited member"
	const agentOfTheLimited, itself, namesIt = "the agent of carol", "the hidden agent itself", "a person's token that names the hidden agent"
	everyone := []string{inside, full, limited, otherLimited, agentOfTheLimited, itself, namesIt}
	fullMembers := []string{inside, full, itself, namesIt}
	comments := []struct {
		what, id, agent string
		named           []string
	}{
		{"with a credential of no project", rig.comment(t, agentOfHidden, owner), agentOfHidden, []string{inside, itself}},
		{"with a credential of the public project", rig.comment(t, agentOfHidden, owner, brokerTestProject), agentOfHidden, []string{inside, itself}},
		{"by an agent of the public project", rig.comment(t, agentOfTwo, owner, brokerTestProject), agentOfTwo, everyone},
		{"by the same agent with the hidden project on the actor", rig.comment(t, agentOfTwo, owner, privateTestProject), agentOfTwo, []string{inside}},
		{"by an agent of no project", rig.comment(t, agentOfNoProject, owner), agentOfNoProject, fullMembers},
		{"by an agent without a stored row", rig.comment(t, agentWithoutARow, owner), agentWithoutARow, fullMembers},
		{"by an agent whose credential names a project that nobody made", rig.commentBy(t, `{"kind":"session","id":"`+agentOfNoSuchName+`","owner":"`+owner+`","project":"NOPE"}`), agentOfNoSuchName, fullMembers},
		{"by an agent of a limited member", rig.comment(t, agentOfLimited, "carol"), agentOfLimited, []string{inside, full, limited, agentOfTheLimited, itself, namesIt}},
		{"by the daemon of the hidden project", rig.commentBy(t, `{"kind":"session","id":"`+legionDaemonSessionPrefix+privateTestProject+`"}`),
			legionDaemonSessionPrefix + privateTestProject, []string{inside}},
		{"by a person through the hidden agent", rig.commentBy(t, `{"kind":"user","id":"`+owner+`","origin":{"session_title":"The hidden agent","cwd":"/hidden"},
			"act":{"session":"`+agentOfHidden+`","session_proven":true,"token_name":"architect"}}`), agentOfHidden, []string{inside, itself}},
		{"by a limited member through an agent of no known project", rig.commentBy(t, `{"kind":"user","id":"carol","act":{"session":"`+agentOfNoProject+`","token_name":"architect"}}`),
			agentOfNoProject, []string{inside, full, limited, agentOfTheLimited, itself, namesIt}},
	}
	seedExec(t, rig.database, "take the row of an agent", `delete from agent_sessions where id = $1`, agentWithoutARow)

	personal := mintPersonalToken(t, rig.handler, "bob", "architect", nil).Token
	asLogin := func(login string) func(path string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder {
			return listRead(t, rig.handler, path, listReadOptions{login: login})
		}
	}
	asToken := func(token, query string) func(path string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder {
			return rig.send(t, token, http.MethodGet, path+query, nil)
		}
	}
	readers := map[string]func(path string) *httptest.ResponseRecorder{
		inside: asLogin(owner), full: asLogin("bob"), limited: asLogin("carol"), otherLimited: asLogin("dan"),
		agentOfTheLimited: asToken(rig.token(agentOfLimited, "carol"), ""),
		itself:            asToken(rig.token(agentOfHidden, "bob"), ""),
		namesIt: func(path string) *httptest.ResponseRecorder {
			return agentRequest(t, rig.handler, http.MethodGet, path+"?session="+agentOfHidden, nil, personal)
		},
	}
	list := "/api/v1/issues/" + rig.issue + "/comments"
	named := func(reader string, comment string) model.Actor {
		t.Helper()
		response := readers[reader](list)
		requireTaken(t, reader+" reads the comments", response, http.StatusOK)
		for _, read := range decodeBody[[]model.Comment](t, response) {
			if read.ID == comment {
				return read.Author
			}
		}
		t.Fatalf("%s reads no comment %s", reader, comment)
		return model.Actor{}
	}
	written := rig.questions.asked.Load()
	for _, reader := range fullMembers {
		for _, comment := range comments {
			if author := named(reader, comment.id); author.ID != comment.agent && (author.Act == nil || author.Act.Session != comment.agent) {
				t.Errorf("while no project is private, %s reads the comment %s as %+v, want the agent %s", reader, comment.what, author, comment.agent)
			}
		}
	}
	if asked := rig.questions.asked.Load() - written; asked != 0 {
		t.Errorf("while no project is private, the answers to full members asked about agents %d times, want never", asked)
	}

	rig.makePrivate(t)
	hidden := model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
	for _, reader := range everyone {
		for _, comment := range comments {
			author := named(reader, comment.id)
			var shown bool
			switch {
			case author.Kind == "user":
				shown = author.Act != nil && author.Act.Session == comment.agent
				if author.Act == nil || author.Act.TokenName != "architect" ||
					!shown && (author.Act.Session != hidden.ID || author.Act.SessionProven || author.Origin != nil) {
					t.Errorf("%s reads the comment %s as %+v (act %+v), want an act of Dispatch with the token's name and nothing else", reader, comment.what, author, author.Act)
				}
			default:
				shown = author.ID == comment.agent
				if !shown && (author.Kind != hidden.Kind || author.ID != hidden.ID || author.Owner != nil || author.Project != nil) {
					t.Errorf("%s reads the comment %s as %+v, want Dispatch", reader, comment.what, author)
				}
			}
			if want := slices.Contains(comment.named, reader); shown != want {
				t.Errorf("%s sees the agent of the comment %s: %t, want %t (%+v)", reader, comment.what, shown, want, author)
			}
		}
	}
}

// TestOneQuestionJudgesTheAgentsOfAnAnswer: a list of comments asks once, whether one hidden agent wrote them all or each
// has its own.
func TestOneQuestionJudgesTheAgentsOfAnAnswer(t *testing.T) {
	t.Parallel()
	rig := newAgentAuthorRig(t)
	const agents = 20
	for range agents {
		rig.commentBy(t, `{"kind":"session","id":"`+agentOfHidden+`"}`)
	}
	other := rig.privateProjectRig.issue(t, brokerTestProject, "Written by one agent each", nil)
	seedExec(t, rig.database, "agents of the hidden project", `insert into agent_sessions (id, project_key, placed_by_broker)
		select case n when 0 then $2 else $2 || '-' || n end, $1, true from generate_series(0, $3::int) n`, privateTestProject, agentOfHidden, agents)
	seedExec(t, rig.database, "a comment of each agent", `insert into comments (issue_key, author, body)
		select $1, jsonb_build_object('kind', 'session', 'id', $2::text || '-' || n), 'Written by an agent.' from generate_series(1, $3::int) n`, other, agentOfHidden, agents)
	rig.makePrivate(t)
	for _, issue := range []string{rig.issue, other} {
		for _, path := range []string{"/api/v1/issues/" + issue + "/comments", "/api/v2/issues/" + issue + "/comments"} {
			before := rig.questions.asked.Load()
			response := listRead(t, rig.handler, path, listReadOptions{login: "bob"})
			requireTaken(t, "GET "+path, response, http.StatusOK)
			if strings.Contains(response.Body.String(), agentOfHidden) || strings.Count(response.Body.String(), `{"kind":"system","id":"dispatch"}`) < agents {
				t.Fatalf("GET %s: want Dispatch in the place of each of the %d agents: %s", path, agents, response.Body)
			}
			if asked := rig.questions.asked.Load() - before; asked != 1 {
				t.Errorf("GET %s asked about its agents %d times, want once", path, asked)
			}
		}
	}
}

// TestATagFromBeforeAnAgentWasHiddenIsAnsweredAnew: the tag of an answer that named an agent holds nothing that changes
// when the agent's project turns private, so the reader's projects are part of it.
func TestATagFromBeforeAnAgentWasHiddenIsAnsweredAnew(t *testing.T) {
	t.Parallel()
	rig := newAgentAuthorRig(t)
	seedExec(t, rig.database, "an agent of the project that turns private", `insert into agent_sessions (id, project_key, placed_by_broker) values ($1, $2, true)`, agentOfHidden, privateTestProject)
	comment := rig.commentBy(t, `{"kind":"session","id":"`+agentOfHidden+`"}`)
	ref := "?ref=" + url.QueryEscape("dispatch://"+rig.issue+"/comment/"+comment)
	paths := []string{"/api/v1/issues/" + rig.issue + "/comments", "/api/v2/issues/" + rig.issue + "/comments", "/api/v1/reference-targets" + ref, "/api/v2/reference-targets" + ref}
	tags := map[string]string{}
	for _, path := range paths {
		response := listRead(t, rig.handler, path, listReadOptions{login: "bob"})
		tags[path] = listETagOf(t, response, "GET "+path)
		if !strings.Contains(response.Body.String(), agentOfHidden) {
			t.Fatalf("GET %s names no agent while everything is public, so it proves nothing: %s", path, response.Body)
		}
	}
	rig.makePrivate(t)
	for _, path := range paths {
		response := listRead(t, rig.handler, path, listReadOptions{login: "bob", etag: tags[path]})
		if response.Code != http.StatusOK || strings.Contains(response.Body.String(), agentOfHidden) {
			t.Errorf("GET %s with the tag from before: %d %s, want the answer without the agent", path, response.Code, response.Body)
			continue
		}
		again := listRead(t, rig.handler, path, listReadOptions{login: "bob", etag: listETagOf(t, response, "GET "+path)})
		if again.Code != http.StatusNotModified {
			t.Errorf("GET %s with its new tag: %d, want 304", path, again.Code)
		}
	}
}

// TestAnAnswerThroughAHiddenAgentNamesDispatchInEveryEvent: each event that carries a question carries its answer, and one
// that replaces an answer carries both. The person who answered stays, and the agent that wrote for them reads as Dispatch.
func TestAnAnswerThroughAHiddenAgentNamesDispatchInEveryEvent(t *testing.T) {
	t.Parallel()
	rig := newAgentAuthorRig(t)
	seedExec(t, rig.database, "an agent of the project that turns private", `insert into agent_sessions (id, project_key, placed_by_broker) values ($1, $2, true)`, agentOfHidden, privateTestProject)
	ask := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+rig.issue+"/asks", map[string]any{"question": "Ship it?"}))
	kinds := []string{"ask.opened", "ask.edited", "ask.answered", "ask.resolved", "ask.handed_back", "ask.asked_of", "ask.anchor_refreshed"}
	seedExec(t, rig.database, "an event of each kind with an answer through the agent", `
		insert into events (issue_key, seq, type, actor, payload, notify)
		select opened.issue_key, issue.last_seq + kind.place, kind.name, opened.actor,
			opened.payload || jsonb_build_object('answer', $3::jsonb, 'previous_answer', $3::jsonb), false
		from unnest($2::text[]) with ordinality as kind(name, place), events opened join issues issue on issue.key = opened.issue_key
		where opened.type = 'ask.opened' and opened.payload ->> 'id' = $1`, ask, kinds,
		`{"user":"alice","selected":[],"text":"Yes.","at":"2026-12-28T01:00:00Z","act":{"session":"`+agentOfHidden+`","session_proven":true,"token_name":"architect"}}`)
	type answered struct {
		Type    string `json:"type"`
		Payload struct {
			Answer         *model.AskAnswer `json:"answer"`
			PreviousAnswer *model.AskAnswer `json:"previous_answer"`
		} `json:"payload"`
	}
	requireAgent := func(when, login, agent string) {
		t.Helper()
		for _, version := range []string{"v1", "v2"} {
			response := listRead(t, rig.handler, "/api/"+version+"/issues/"+rig.issue+"/events", listReadOptions{login: login})
			requireTaken(t, login+" reads the events", response, http.StatusOK)
			var events []answered
			if version == "v1" {
				events = decodeBody[[]answered](t, response)
			} else {
				events = decodeBody[page[answered]](t, response).Items
			}
			seen := map[string]bool{}
			for _, event := range events {
				if event.Payload.PreviousAnswer == nil {
					continue
				}
				seen[event.Type] = true
				for member, answer := range map[string]*model.AskAnswer{"answer": event.Payload.Answer, "previous_answer": event.Payload.PreviousAnswer} {
					if answer.User != "alice" || answer.Act == nil || answer.Act.Session != agent || answer.Act.TokenName != "architect" {
						t.Errorf("%s, %s reads the %s of %s on %s as %+v (act %+v), want alice's through %s", when, login, member, event.Type, version, answer, answer.Act, agent)
					}
				}
			}
			if len(seen) != len(kinds) {
				t.Errorf("%s, %s reads the answer in the events %v on %s, want it in each of %v", when, login, seen, version, kinds)
			}
		}
	}
	requireAgent("while no project is private", "bob", agentOfHidden)
	rig.makePrivate(t)
	requireAgent("once the agent's project is private", "bob", contracts.DispatchHiddenWorkflowActorID)
	requireAgent("once the agent's project is private", brokerTestPerson, agentOfHidden)
}

// TestAnAgentThatGetsAHiddenHomeLeavesTheListsThatNamedIt: the reader's projects stay as they were, and nobody writes to
// the comments or the events. An agent of no project gets a hidden one with its next credential, and a project that an
// agent's actor names is made later, private.
func TestAnAgentThatGetsAHiddenHomeLeavesTheListsThatNamedIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, agent, project string
		hide                 func(t *testing.T, rig *agentAuthorRig)
	}{
		{"its first project", agentOfNoProject, "", func(t *testing.T, rig *agentAuthorRig) {
			requireTaken(t, "the agent works in the hidden project",
				rig.send(t, rig.token(agentOfNoProject, brokerTestPerson, privateTestProject), http.MethodGet, "/api/v1/whoami", nil), http.StatusOK)
		}},
		{"the project on its actor", agentOfNoSuchName, `,"project":"LATER"`, func(t *testing.T, rig *agentAuthorRig) {
			seedExec(t, rig.database, "make the project that the actor names", `insert into projects (key, name, default_assignee, owner, visibility) values ('LATER', 'Later', $1, $1, 'private')`, brokerTestPerson)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newAgentAuthorRig(t)
			author := `{"kind":"session","id":"` + row.agent + `","owner":"` + brokerTestPerson + `"` + row.project + `}`
			rig.commentBy(t, author)
			seedExec(t, rig.database, "give the comment's event the same author", `update events set actor = $2::jsonb where issue_key = $1 and type = 'comment.created'`, rig.issue, author)
			rig.makePrivate(t)
			issue := "/issues/" + rig.issue
			tags := map[string]string{}
			paths := []string{"/api/v1" + issue + "/comments", "/api/v2" + issue + "/comments", "/api/v1" + issue + "/events", "/api/v2" + issue + "/events"}
			for _, path := range paths {
				response := listRead(t, rig.handler, path, listReadOptions{login: "bob"})
				tags[path] = listETagOf(t, response, "GET "+path)
				if !strings.Contains(response.Body.String(), row.agent) {
					t.Fatalf("GET %s names no agent before its project is hidden, so it proves nothing: %s", path, response.Body)
				}
				if again := listRead(t, rig.handler, path, listReadOptions{login: "bob", etag: tags[path]}); again.Code != http.StatusNotModified {
					t.Errorf("GET %s with its own tag: %d, want 304", path, again.Code)
				}
			}
			row.hide(t, rig)
			for _, path := range paths {
				for name, etag := range map[string]string{"with the tag from before": tags[path], "without a tag": ""} {
					response := listRead(t, rig.handler, path, listReadOptions{login: "bob", etag: etag})
					if response.Code != http.StatusOK || strings.Contains(response.Body.String(), row.agent) {
						t.Errorf("GET %s %s: %d %s, want the answer without the agent", path, name, response.Code, response.Body)
					}
				}
			}
		})
	}
}

// TestASharedCommentListLeavesTheNameOfItsBuilderOut: an agent whose credential proves its session reads its own name,
// although its project is hidden from its person, and the person does not find the list that it builds. The person's token
// that only names an agent builds the list that their browser goes on from, and neither of the two reads an agent's name.
func TestASharedCommentListLeavesTheNameOfItsBuilderOut(t *testing.T) {
	t.Parallel()
	rig := newAgentAuthorRig(t)
	seedExec(t, rig.database, "an agent of the project that turns private", `insert into agent_sessions (id, project_key, placed_by_broker) values ($1, $2, true)`, agentOfHidden, privateTestProject)
	seedExec(t, rig.database, "an agent of the public project", `insert into agent_sessions (id, project_key, placed_by_broker) values ($1, $2, true)`, agentOfTwo, brokerTestProject)
	rig.commentBy(t, `{"kind":"session","id":"`+agentOfHidden+`"}`)
	rig.commentBy(t, `{"kind":"session","id":"`+agentOfTwo+`","project":"`+privateTestProject+`"}`)
	personal := mintPersonalToken(t, rig.handler, "bob", "architect", nil).Token
	rig.makePrivate(t)
	list := "/api/v1/issues/" + rig.issue + "/comments"
	agents := []string{agentOfHidden, agentOfTwo}
	for _, builder := range agents {
		rig.served.commentLists, rig.served.listAnswers = newCommentListCache(commentListCacheBytes), newListAnswerCache(listAnswerCacheBytes)
		own := rig.send(t, rig.token(agentOfHidden, "bob"), http.MethodGet, list, nil)
		requireTaken(t, "the hidden agent reads its comment", own, http.StatusOK)
		if !strings.Contains(own.Body.String(), agentOfHidden) {
			t.Errorf("the hidden agent does not read its own name: %s", own.Body)
		}
		requireTaken(t, "the other agent reads the comments", rig.send(t, rig.token(agentOfTwo, "bob"), http.MethodGet, list, nil), http.StatusOK)
		key := commentListKeyFor(t, rig.served, rig.issue, "bob")
		key.trees = false
		if rig.served.commentLists.get(key) != nil {
			t.Fatal("their person finds a list that an agent built with a credential that proves its session")
		}

		naming := agentRequest(t, rig.handler, http.MethodGet, list+"?session="+builder, nil, personal)
		built := rig.served.commentLists.get(key)
		_, held, _ := commentListCacheHolds(rig.served.commentLists)
		browser := listRead(t, rig.handler, list, listReadOptions{login: "bob"})
		read := rig.served.commentLists.get(key)
		_, holds, _ := commentListCacheHolds(rig.served.commentLists)
		requireTaken(t, "the person's token that names "+builder+" reads the comments", naming, http.StatusOK)
		requireTaken(t, "the person's browser reads the comments", browser, http.StatusOK)
		if built == nil || read == nil || len(built.rows) != len(agents) || !slices.Equal(built.rows, read.rows) || holds != held {
			t.Fatalf("the person's browser did not go on from the list that their token naming %s built, so the names prove nothing about a shared list", builder)
		}
		for _, agent := range agents {
			if strings.Contains(naming.Body.String(), agent) {
				t.Errorf("the person's token that only names %s reads the name of %s: %s", builder, agent, naming.Body)
			}
			if strings.Contains(browser.Body.String(), agent) {
				t.Errorf("the person's browser reads the name of %s in the list that their token naming %s built: %s", agent, builder, browser.Body)
			}
		}
	}
}
