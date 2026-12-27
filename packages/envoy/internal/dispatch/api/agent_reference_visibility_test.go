package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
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
