package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAHiddenAgentThatActedForAPersonStaysAnAct(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, encoded, want string }{
		{"a person's actor",
			`{"author":{"kind":"user","id":"alice","act":{"session":"hidden","session_proven":true,"token_name":"laptop","scopes":["person"]}},"body":"b"}`,
			`{"author":{"kind":"user","id":"alice","act":{"session":"dispatch","session_proven":false,"token_name":"laptop","scopes":["person"]}},"body":"b"}`},
		{"an answer to a question, in a stored payload's spacing",
			`{"answer": {"act": {"scopes": ["person"], "session_proven": true, "session": "hidden"}, "text": "x", "user": "alice"}}`,
			`{"answer": {"act": {"scopes": ["person"], "session_proven": false, "session": "dispatch"}, "text": "x", "user": "alice"}}`},
		{"the token that an answer came through",
			`{"through_token":{"session":"hidden","token_name":"laptop","scopes":[]}}`, `{"through_token":{"session":"dispatch","token_name":"laptop","scopes":[]}}`},
		{"the agent of a definition",
			`{"agent":{"state":"waiting","session":"hidden","question":"q"}}`, `{"agent":{"state":"waiting","session":"dispatch","question":"q"}}`},
		{"two people, one behind an agent that the reader sees",
			`[{"act":{"session":"seen","session_proven":true}},{"act":{"session":"hidden"}}]`,
			`[{"act":{"session":"seen","session_proven":true}},{"act":{"session":"dispatch"}}]`},
		{"the agent that reads", `{"act":{"session":"reader"}}`, `{"act":{"session":"reader"}}`},
		{"the daemon of a hidden project", `{"act":{"session":"legion-daemon:PRIV"}}`, `{"act":{"session":"dispatch"}}`},
		{"the daemon of a project that the reader sees", `{"act":{"session":"legion-daemon:PUB"}}`, `{"act":{"session":"legion-daemon:PUB"}}`},
		{"a token without an agent", `{"act":{"token_id":"t1"}}`, `{"act":{"token_id":"t1"}}`},
		{"an act that is hidden already", `{"act":{"session":"dispatch","session_proven":true}}`, `{"act":{"session":"dispatch","session_proven":true}}`},
		{"the name of a step's agent", `{"agent":"hidden","verb":"act"}`, `{"agent":"hidden","verb":"act"}`},
		{"words that look like an act", `{"body":"{\"act\":{\"session\":\"hidden\"}}"}`, `{"body":"{\"act\":{\"session\":\"hidden\"}}"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			seen := map[string]bool{"seen": true, "legion-daemon:PRIV": true, "legion-daemon:PUB": true}
			sees := func(project string) bool { return project == "PUB" }
			shown, changed := blankAgentPlaces([]byte(test.encoded), actingAgents([]byte(test.encoded)), func(id string) bool {
				return hidesAgent(id, model.Viewer{Session: "reader"}, seen, sees)
			})
			if string(shown) != test.want || changed != (test.want != test.encoded) {
				t.Errorf("shown = %s, changed = %t, want %s", shown, changed, test.want)
			}
		})
	}
}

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
