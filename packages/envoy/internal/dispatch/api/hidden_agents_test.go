package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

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
	// The answer to the comment of the limited member's agent has asked already.
	rig.questions.asked.Store(0)
	for _, reader := range fullMembers {
		for _, comment := range comments {
			if author := named(reader, comment.id); author.ID != comment.agent && (author.Act == nil || author.Act.Session != comment.agent) {
				t.Errorf("while no project is private, %s reads the comment %s as %+v, want the agent %s", reader, comment.what, author, comment.agent)
			}
		}
	}
	if asked := rig.questions.asked.Load(); asked != 0 {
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

const (
	agentOfHidden     = "agent-of-the-hidden-project"
	agentOfNoProject  = "agent-of-no-project"
	agentWithoutARow  = "agent-without-a-row"
	agentOfNoSuchName = "agent-of-a-project-nobody-made"
	agentOfTwo        = "agent-that-wrote-in-two-projects"
	agentOfLimited    = "agent-of-a-limited-member"
)

func newAgentAuthorRig(t *testing.T) *agentAuthorRig {
	t.Helper()
	return newAgentAuthorRigOn(t, testServerOptions{})
}

func (rig *agentAuthorRig) commentBy(t *testing.T, author string) string {
	t.Helper()
	id := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments", map[string]any{"body": "Written by an agent."}))
	seedExec(t, rig.database, "give the comment its author", `update comments set author = $2::jsonb where id = $1::uuid`, id, author)
	return id
}

const agentOfTwo = "agent-that-wrote-in-two-projects"

const agentWithoutARow = "agent-without-a-row"

const agentOfNoSuchName = "agent-of-a-project-nobody-made"

const agentOfNoProject = "agent-of-no-project"

const agentOfHidden = "agent-of-the-hidden-project"

type agentAuthorRig struct {
	*privateProjectRig
	questions *agentQuestions
	issue     string
}

func newAgentAuthorRigOn(t *testing.T, serving testServerOptions) *agentAuthorRig {
	t.Helper()
	questions := &agentQuestions{}
	serving.tracer = questions
	rig := &agentAuthorRig{privateProjectRig: newPrivateProjectRig(t, serving), questions: questions}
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

type agentQuestions struct{ asked atomic.Int64 }
