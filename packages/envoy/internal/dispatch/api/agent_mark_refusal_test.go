package api

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type agentMarkWay struct {
	name, method string
	path         func(session string) string
	body         func(session string) any
}

func agentMarkWays() []agentMarkWay {
	return agentMarkWaysOf(everyAgentMark())
}

func everyAgentMark() map[string]any {
	const at = "2026-01-01T10:00:00Z"
	return map[string]any{"pinned": true, "cleared_before": at, "read_through": at}
}

// agentMarkWaysOf sends mark for the session, and every mark for the visible agent beside it, so that a list which is
// taken in part shows.
func agentMarkWaysOf(mark map[string]any) []agentMarkWay {
	own := func(string) any { return maps.Clone(mark) }
	bulk := func(string) string { return "/api/v2/me/marks" }
	items := func(sessions ...string) any {
		entries := make([]map[string]any, len(sessions))
		for index, session := range sessions {
			entry := maps.Clone(mark)
			if session == seenUnmarked {
				entry = everyAgentMark()
			}
			entry["kind"], entry["id"] = "agent", session
			entries[index] = entry
		}
		return map[string]any{"items": entries}
	}
	return []agentMarkWay{
		{"v1", http.MethodPut, func(session string) string { return "/api/v1/me/agents/" + session + "/state" }, own},
		{"v2", http.MethodPatch, func(session string) string { return "/api/v2/me/marks/agent/" + session }, own},
		{"v2 bulk", http.MethodPatch, bulk, func(session string) any { return items(session) }},
		{"v2 bulk before a visible agent", http.MethodPatch, bulk, func(session string) any { return items(session, seenUnmarked) }},
		{"v2 bulk after a visible agent", http.MethodPatch, bulk, func(session string) any { return items(seenUnmarked, session) }},
	}
}

const (
	seenUnmarked    = "seen-session-that-nobody-marks-alone"
	seenUntilHidden = "seen-session-that-is-marked-until-its-project-is-private"
)

func storedAgentMarks(t *testing.T, rig *privateProjectRig) string {
	t.Helper()
	var stored string
	if err := rig.database.Pool.QueryRow(t.Context(), `select jsonb_build_object(
		'clears', (select jsonb_agg(to_jsonb(t) order by t::text) from user_agent_state t),
		'reads', (select jsonb_agg(to_jsonb(t) order by t::text) from user_agent_read t),
		'pins', (select jsonb_agg(to_jsonb(t) order by t::text) from user_agent_pin t),
		'replies', (select jsonb_agg(to_jsonb(t) order by t::text) from user_agent_reply_read t),
		'events', (select count(*) from events where type = 'user_agent_state.updated'),
		'agents', (select jsonb_agg(t.id order by t.id) from agent_sessions t)
	)::text`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	return stored
}

// TestAMarkOnAnAgentThatItsWriterDoesNotSeeIsRefused sends the same marks for a visible agent, which takes them. So what
// refuses the others is their id alone, and a hidden id must not be told from one that Dispatch has never seen. Nobody
// here has pinned a hidden agent, so there is no pin of their own that an unpin could take off.
func TestAMarkOnAnAgentThatItsWriterDoesNotSeeIsRefused(t *testing.T) {
	t.Parallel()
	rig := newSeenSessionsRig(t, nil)
	seedExec(t, rig.database, "an agent of each project that only one case marks", `insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ($1, $2, true, $5), ($3, $4, true, $5)`,
		seenUnmarked, brokerTestProject, seenUntilHidden, privateTestProject, brokerTestPerson)
	full, limited, elsewhere := followerReaders[0].login, followerReaders[1].login, followerReaders[2].login
	hidden := []string{seenHidden, seenHiddenLive}

	check := func(state, login string, unseen, visible []string) {
		t.Helper()
		run := func(marks string, way agentMarkWay, visible []string) {
			t.Run(strings.Join([]string{state, login, marks, way.name}, "/"), func(t *testing.T) {
				send := func(session, attempt string) *httptest.ResponseRecorder {
					key := strings.ReplaceAll(strings.Join([]string{state, marks, way.name, attempt, session}, "-"), " ", "-")
					return keyedRequest(t, rig.handler, way.method, way.path(session), way.body(session), login, key)
				}
				refuse := func(session, when string) *httptest.ResponseRecorder {
					before := storedAgentMarks(t, rig)
					response := send(session, "refused")
					if response.Code < http.StatusBadRequest || response.Code >= http.StatusInternalServerError {
						t.Errorf("%s, the mark on %s answers %d %s, want a refusal", when, session, response.Code, response.Body)
					}
					if after := storedAgentMarks(t, rig); after != before {
						t.Errorf("%s, the mark on %s changed what is stored from %s to %s", when, session, before, after)
					}
					return response
				}
				for _, when := range []string{"at first", "repeated under its key"} {
					unknown := refuse(seenNever, when)
					for _, session := range unseen {
						if differences := answerDifferences(refuse(session, when), unknown, strings.NewReplacer(seenNever, session)); len(differences) > 0 {
							t.Errorf("%s, the hidden agent %s is told from an unknown one: %s", when, session, strings.Join(differences, "; "))
						}
					}
				}
				for _, session := range visible {
					before := storedAgentMarks(t, rig)
					requireTaken(t, "mark the visible agent "+session, send(session, "taken"), http.StatusOK)
					if storedAgentMarks(t, rig) == before {
						t.Errorf("the mark on the visible agent %s stored nothing", session)
					}
				}
			})
		}
		for _, way := range agentMarkWays() {
			run("every mark", way, visible)
		}
		for _, way := range agentMarkWaysOf(map[string]any{"pinned": false}) {
			run("an unpin", way, nil)
		}
	}

	check("every project public", full, nil, []string{seenPlaced, seenUntilHidden})
	check("every project public", elsewhere, nil, []string{seenPlaced, seenUntilHidden})
	check("every project public", limited, hidden, []string{seenPlaced})
	rig.makePrivate(t)
	check("one project private", full, hidden, []string{seenPlaced})
	check("one project private", elsewhere, hidden, []string{seenPlaced})
	check("one project private", limited, hidden, []string{seenPlaced})
	check("one project private", brokerTestPerson, nil, []string{seenPlaced, seenHidden})
}
