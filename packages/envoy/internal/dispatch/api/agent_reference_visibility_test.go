package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

const (
	hiddenAgent = "agent-hidden"
	publicAgent = "agent-public"
	nobodyAgent = "agent-nobody"

	agentProjectMember = "inside@example.com"
	agentOutsider      = "outside@example.com"
	otherProjectMember = "elsewhere@example.com"
	agentLimitedMember = "limited@example.com"
)

// newAgentReferenceRig holds one agent in a private project, others in a public one, and a reader on each side of them.
func newAgentReferenceRig(t *testing.T, publicAgents ...string) *privateProjectRig {
	t.Helper()
	rig := newPrivateProjectRig(t, testServerOptions{})
	const otherPrivate = "OTHR"
	requireTaken(t, "create another project", rig.asPerson(t, http.MethodPost, "/api/v1/projects",
		map[string]any{"key": otherPrivate, "name": otherPrivate}), http.StatusCreated)
	seedExec(t, rig.database, "the agents' identities", `insert into agent_sessions (id, project_key, placed_by_broker, person)
		select $1::text, $2::text, true, 'alice' union all select id, $4::text, true, 'alice' from unnest($3::text[]) id`,
		hiddenAgent, privateTestProject, append([]string{publicAgent}, publicAgents...), brokerTestProject)
	seedMember(t, rig.database, rig.deps, agentProjectMember, "full", privateTestProject)
	seedMember(t, rig.database, rig.deps, agentOutsider, "full", "")
	seedMember(t, rig.database, rig.deps, otherProjectMember, "full", otherPrivate)
	seedMember(t, rig.database, rig.deps, agentLimitedMember, "restricted", brokerTestProject)
	rig.makePrivate(t)
	seedExec(t, rig.database, "another private project", `update projects set visibility = 'private', owner = 'alice' where key = $1`, otherPrivate)
	return rig
}

// outwardAnswer is all that a caller can compare: the status, the body and each header but the date, the request's id and
// its timing.
func outwardAnswer(response *httptest.ResponseRecorder) string {
	headers := response.Header().Clone()
	for name := range headers {
		lower := strings.ToLower(name)
		if lower == "date" || strings.Contains(lower, "request-id") || strings.Contains(lower, "timing") {
			delete(headers, name)
		}
	}
	return fmt.Sprintf("%d %v %s", response.Code, headers, response.Body.String())
}

// The graph gives no address to an agent, so the route refuses each one before it reads anything.
func TestAnAgentAskedForItsReferencesAnswersAsAnIDThatNobodyHas(t *testing.T) {
	t.Parallel()
	rig := newAgentReferenceRig(t)
	for _, login := range []string{agentProjectMember, agentOutsider, otherProjectMember, agentLimitedMember} {
		for _, path := range []string{
			"/api/v1/references?to=", "/api/v1/references?from=", "/api/v2/references?to=", "/api/v2/references?from=",
			"/api/v1/reference-targets?ref=", "/api/v2/reference-targets?ref=",
		} {
			answers := map[string]string{}
			for _, agent := range []string{hiddenAgent, publicAgent, nobodyAgent} {
				response := dispatchRequest(t, rig.handler, http.MethodGet, path+url.QueryEscape("dispatch://agent/"+agent), nil, login)
				answers[agent] = strings.ReplaceAll(outwardAnswer(response), agent, "<agent>")
				if !strings.Contains(path, "/references?") {
					continue
				}
				requireTaken(t, login+" asks "+path+agent, response, http.StatusBadRequest)
				want := fmt.Sprintf("%q names a session, which the reference graph holds no node for", "dispatch://agent/"+agent)
				if code, text := refusalOf(t, response); code != "INVALID_REFERENCE" || text != want {
					t.Errorf("%s asks %s%s and reads %s %q, want INVALID_REFERENCE %q", login, path, agent, code, text, want)
				}
			}
			for _, agent := range []string{hiddenAgent, publicAgent} {
				if answers[agent] != answers[nobodyAgent] {
					t.Errorf("%s asks %s%s and reads\n%s\nwant the answer for an id that nobody has\n%s", login, path, agent, answers[agent], answers[nobodyAgent])
				}
			}
		}
	}
}

func TestAHiddenAgentsFollowChangesNoReferencesOfAReaderOutside(t *testing.T) {
	t.Parallel()
	const second, third, fourth = "agent-second", "agent-third", "agent-fourth"
	rig := newAgentReferenceRig(t, second, third, fourth)
	issue := rig.issue(t, brokerTestProject, "A question that agents follow", nil)
	ask := idOf(t, "question", rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": "Which way does it go?", "options": []map[string]string{{"label": "Left"}, {"label": "Right"}},
	}))
	follow := func(agent string) {
		t.Helper()
		request := httptest.NewRequest(http.MethodPut, "/api/v1/asks/"+ask+"/followers/"+agent, nil)
		request.Header.Set("X-Dispatch-User", brokerTestPerson)
		requireTaken(t, "make "+agent+" follow the question", rig.serve(request), http.StatusNoContent)
	}
	from := "from=" + url.QueryEscape("dispatch://"+issue+"/ask/"+ask)
	newestTwo := "/api/v2/references?" + from + "&kind=followed_by&limit=2"
	paths := []string{
		"/api/v1/references?" + from, "/api/v1/references?" + from + "&kind=followed_by",
		"/api/v2/references?" + from, newestTwo, newestTwo + "&offset=2", newestTwo + "&sort=created_at",
	}
	read := func(login string) map[string]string {
		t.Helper()
		answers := map[string]string{}
		for _, path := range paths {
			response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
			requireTaken(t, login+" reads "+path, response, http.StatusOK)
			answers[path] = outwardAnswer(response)
		}
		return answers
	}
	requirePage := func(login string, total int, want ...string) {
		t.Helper()
		listed := decodeBody[struct {
			Items []struct {
				Node struct {
					ID string `json:"id"`
				} `json:"node"`
			} `json:"items"`
			Total int `json:"total"`
		}](t, dispatchRequest(t, rig.handler, http.MethodGet, newestTwo, nil, login))
		var agents []string
		for _, item := range listed.Items {
			agents = append(agents, item.Node.ID)
		}
		if !slices.Equal(agents, want) || listed.Total != total {
			t.Errorf("%s reads the page %v of %d, want %v of %d", login, agents, listed.Total, want, total)
		}
	}
	outside := []string{agentOutsider, otherProjectMember, agentLimitedMember}
	everybody := append([]string{agentProjectMember}, outside...)

	for _, agent := range []string{publicAgent, second, third} {
		follow(agent)
	}
	before := map[string]map[string]string{}
	for _, login := range everybody {
		before[login] = read(login)
	}
	follow(hiddenAgent)
	for _, login := range outside {
		for path, answer := range read(login) {
			if answer != before[login][path] {
				t.Errorf("once a hidden agent follows, %s reads %s as\n%s\nand read before\n%s", login, path, answer, before[login][path])
			}
		}
		requirePage(login, 3, third, second)
	}
	inside := read(agentProjectMember)
	for _, path := range paths {
		if inside[path] == before[agentProjectMember][path] {
			t.Errorf("once the agent follows, the member of its project reads %s as before", path)
		}
	}
	requirePage(agentProjectMember, 4, hiddenAgent, third)

	follow(fourth)
	for _, login := range outside {
		for path, answer := range read(login) {
			if answer == before[login][path] {
				t.Errorf("once an agent that %s sees follows, %s reads as before", login, path)
			}
		}
	}
}

func TestAConstraintARiskAndAFindingNameNoIssueThatTheirReaderMayNotSee(t *testing.T) {
	t.Parallel()
	rig := newAgentReferenceRig(t)
	const hiddenTitle = "HIDDENISSUETITLE"
	type standing struct {
		issue, own string
		addresses  []string
		constraint string
	}
	place := func(project, own, title string) standing {
		t.Helper()
		issue := rig.issue(t, project, title, map[string]any{"spec": "# " + title + "\n"})
		base := "/api/v1/issues/" + issue
		created := func(what, path string, body map[string]any) *httptest.ResponseRecorder {
			t.Helper()
			response := rig.asPerson(t, http.MethodPost, base+path, body)
			requireTaken(t, what, response, http.StatusCreated)
			return response
		}
		lens := decodeBody[lensInvoked](t, created("invoke a lens", "/lenses", map[string]any{
			"on": "dispatch://" + issue + "/spec", "kind": graphstore.LensKindPreMortem, "findings": []string{"It is late"},
		}))
		risk := decodeBody[riskWritten](t, created("write a risk", "/risks", map[string]any{
			"lens": lens.Address, "heading": "It is late", "early_warning": "A sign", "prevention": "A guard",
		}))
		constraint := decodeBody[constraintRead](t, created("write a constraint", "/constraints", map[string]any{
			"standard": "Every read answers in a second", "reference": "the service's own target",
		}))
		finding := lens.Findings[0].Address
		seedExec(t, rig.database, "a project of the nodes' own", `update graph_nodes set project_key = $1 where id = any($2)`,
			own, []string{lens.ID, risk.ID, constraint.ID, strings.TrimPrefix(finding, "dispatch://")})
		return standing{issue: issue, own: own, addresses: []string{constraint.Address, risk.Address, finding, lens.Address}, constraint: constraint.ID}
	}
	onHidden := place(privateTestProject, brokerTestProject, hiddenTitle)
	onOpen := place(brokerTestProject, privateTestProject, "An issue that everybody sees")

	get := func(login, path string) *httptest.ResponseRecorder {
		t.Helper()
		return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
	}
	lists := []string{"/api/v1/people/" + brokerTestPerson + "/nodes", "/api/v2/nodes?person=" + brokerTestPerson}
	reads := func(address string) []string {
		escaped := url.QueryEscape(address)
		return []string{"/api/v1/references?from=" + escaped, "/api/v2/references?from=" + escaped}
	}
	names := func(login string) {
		t.Helper()
		for _, path := range lists {
			answer := get(login, path)
			requireTaken(t, login+" reads "+path, answer, http.StatusOK)
			for _, side := range []standing{onHidden, onOpen} {
				if !strings.Contains(answer.Body.String(), side.issue) || !strings.Contains(answer.Body.String(), side.constraint) {
					t.Errorf("%s reads %s without %s or its constraint", login, path, side.issue)
				}
			}
		}
		for _, side := range []standing{onHidden, onOpen} {
			for _, address := range side.addresses {
				for _, path := range reads(address) {
					answer := get(login, path)
					requireTaken(t, login+" reads "+path, answer, http.StatusOK)
					if !strings.Contains(answer.Body.String(), `"issue_key":"`+side.issue+`"`) {
						t.Errorf("%s reads %s without the issue %s: %s", login, path, side.issue, answer.Body)
					}
				}
			}
			answer := get(login, "/api/v1/issues/"+side.issue+"/constraints")
			requireTaken(t, login+" reads the constraints of "+side.issue, answer, http.StatusOK)
			if !strings.Contains(answer.Body.String(), side.constraint) {
				t.Errorf("%s reads the constraints of %s without its one: %s", login, side.issue, answer.Body)
			}
		}
	}

	names(agentProjectMember)
	for _, login := range []string{agentOutsider, otherProjectMember, agentLimitedMember} {
		for _, path := range lists {
			answer := get(login, path)
			for _, secret := range []string{onHidden.issue, hiddenTitle, onOpen.constraint} {
				if strings.Contains(answer.Body.String(), secret) {
					t.Errorf("%s reads %s, which names %s", login, path, secret)
				}
			}
		}
		for _, address := range onHidden.addresses {
			for _, path := range reads(address) {
				answer := get(login, path)
				requireTaken(t, login+" reads "+path, answer, http.StatusOK)
				if body := answer.Body.String(); strings.Contains(body, onHidden.issue) || strings.Contains(body, hiddenTitle) {
					t.Errorf("%s reads %s, which names the hidden issue: %s", login, path, body)
				}
			}
		}
		for _, address := range onOpen.addresses {
			for _, path := range reads(address) {
				requireTaken(t, login+" reads "+path, get(login, path), http.StatusNotFound)
			}
		}
		if answer := get(login, "/api/v1/issues/"+onOpen.issue+"/constraints"); strings.Contains(answer.Body.String(), onOpen.constraint) {
			t.Errorf("%s reads a hidden project's constraint on %s: %s", login, onOpen.issue, answer.Body)
		}
	}

	seedExec(t, rig.database, "nothing private", `update projects set visibility = 'public'`)
	names(agentOutsider)
}
