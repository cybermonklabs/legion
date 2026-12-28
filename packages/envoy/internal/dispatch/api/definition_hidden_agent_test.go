package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
)

// TestADefinitionNamesAndAsksNoHiddenAgent: an agent of another project wrote the question whose words are defined. Once
// that project is private, a person outside it no longer reads the agent's id in an earlier definition, and a new one asks
// the agent nothing. The controls are the same person before that, and a member of the project after it.
func TestADefinitionNamesAndAsksNoHiddenAgent(t *testing.T) {
	t.Parallel()
	rig := newRewriteRig(t, []string{"btw"})
	words := []string{"store"}
	seedExec(t, rig.database, "the project of the question's writer", `insert into projects (key, name, default_assignee) values ('HID', 'Hidden', 'carol')`)
	seedMember(t, rig.database, rig.served.deps, "alice", "full", "")
	seedMember(t, rig.database, rig.served.deps, "carol", "full", "HID")
	askID := rig.ask(rewriteQuestion + " The store holds it.")
	seedExec(t, rig.database, "place the question's writer", `insert into agent_sessions (id, project_key, placed_by_broker, person) values ($1, 'HID', true, 'carol')
		on conflict (id) do update set project_key = excluded.project_key, placed_by_broker = true`, askWriter)
	endSessionFill(t, rig.database)
	rig.listener.register(listenerwire.SessionCredential{Person: "carol", Projects: []string{"HID"}, Broker: true})
	earlier, question := rig.sentSideQuestion(askID)

	seedExec(t, rig.database, "make the writer's project private", `update projects set visibility = 'private' where key = 'HID'`)
	if agent := rig.agentOf(earlier.ID); agent.Session != "" || agent.State != definitionAgentWaiting || agent.Question != question {
		t.Errorf("alice reads the agent of her earlier definition as %+v, want its question and state without its id", agent)
	}
	response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/me/definitions", nil, "alice")
	requireTaken(t, "list alice's definitions", response, http.StatusOK)
	if listed := decodeBody[page[definitionRead]](t, response).Items; len(listed) != 1 || listed[0].Agent.Session != "" || listed[0].Agent.Question != question {
		t.Errorf("alice's list holds %+v, want her one definition without the agent's id", listed)
	}
	if defined, asked := rig.defineAsks(map[string]any{"ask_id": askID, "words": words}); asked {
		t.Errorf("a new definition of alice asks the hidden agent: %+v", defined.Agent)
	}

	defined := rig.define("carol", map[string]any{"ask_id": askID, "words": words})
	if frames := rig.definitionFrames(defined.ID); defined.Agent.Session != askWriter || len(frames) != 1 {
		t.Errorf("a definition of carol, a member of the agent's project, has the agent %+v and sent %d questions, want one to %s", defined.Agent, len(frames), askWriter)
	}
}
