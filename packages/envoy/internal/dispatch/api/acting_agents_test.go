package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAnAnswerKeepsTheAgentThatItsRequestNamesAndTheOneItsPersonSees(t *testing.T) {
	t.Parallel()
	const own, missing = "worker-of-the-outsider", "worker-that-does-not-exist"
	rig := newHiddenAgentRig(t)
	seedBroadcastSession(t, rig, own, brokerTestProject)
	token := mintPersonalToken(t, rig.handler, fullOutsider, "laptop", nil).Token
	issue := rig.issue(t, brokerTestProject, "Asks everybody", nil)
	rig.makePrivate(t)
	for _, test := range []struct{ name, agent, later string }{
		{"a hidden agent", privateHomeAgent.session, "dispatch"},
		{"an agent that does not exist", missing, missing},
		{"the person's own agent", own, own},
	} {
		for _, place := range []string{"the query", "the body"} {
			t.Run(test.name+" in "+place, func(t *testing.T) {
				ask := createdID(t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Which way?"}, "alice"))
				query, body := test.agent, map[string]any{"text": "This way."}
				if place == "the body" {
					query, body["actor"] = "", model.Actor{Kind: "session", ID: test.agent}
				}
				answered := answerAsToken(t, rig.handler, ask, token, query, body)
				requireTaken(t, "answer through "+test.agent, answered, http.StatusOK)
				if act := `"act":{"session":"` + test.agent + `"`; !strings.Contains(answered.Body.String(), act) {
					t.Errorf("the answer to the request that names the agent lacks %s: %s", act, answered.Body)
				}
				read := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/asks/"+ask, nil, fullOutsider)
				if act := `"act":{"session":"` + test.later + `"`; !strings.Contains(read.Body.String(), act) {
					t.Errorf("the person's later read lacks %s: %s", act, read.Body)
				}
			})
		}
	}
}
