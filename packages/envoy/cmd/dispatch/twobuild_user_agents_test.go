//go:build twobuild

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	agentMarkPerson = "ada"
	agentMarkBound  = 3 * time.Second
)

type agentMarks struct {
	Read    string `json:"read_through"`
	Cleared string `json:"cleared_before"`
	Pinned  string `json:"pinned_at"`
}

func (m agentMarks) shown() agentMarks {
	if m.Pinned != "" {
		m.Pinned = "pinned"
	}
	return m
}

func TestAgentMarksOfTheReleaseBeforeCrossTheMigration(t *testing.T) {
	t.Parallel()
	b := unmigratedPair(t, openReleaseBeforeBuild(t))
	dispatchSlots.reserve(t, 2)
	older := b.startPrevious(t, nil)
	if hasTable(t, b.database, "user_agents") {
		t.Skipf("the %s makes the table user_agents itself, so it cannot cross the migration that makes it", b.previousName())
	}

	servers := []*dispatchProcess{older}
	want := map[string]agentMarks{}
	requireShown := func(when string) {
		t.Helper()
		var answers []string
		for _, server := range servers {
			answer := server.send(t, http.MethodGet, "/api/v1/me/agents/state", "", asUser(agentMarkPerson))
			var states map[string]agentMarks
			if answer.status != http.StatusOK || json.Unmarshal(answer.body, &states) != nil {
				t.Fatalf("%s, the %s does not answer the marks: %s", when, b.buildName(server), answer)
			}
			for session, marks := range states {
				states[session] = marks.shown()
			}
			if !reflect.DeepEqual(states, want) {
				t.Errorf("%s, the %s shows %v, want %v", when, b.buildName(server), states, want)
			}
			answers = append(answers, string(answer.body))
		}
		if answers[0] != answers[len(answers)-1] {
			t.Errorf("%s, the two builds answer %s and %s", when, answers[0], answers[1])
		}
	}
	mark := func(server *dispatchProcess, session, body string, stands agentMarks) {
		t.Helper()
		began := time.Now()
		answer := server.send(t, http.MethodPut, "/api/v1/me/agents/"+session+"/state", body, asUser(agentMarkPerson))
		took := time.Since(began)
		when := fmt.Sprintf("after %s for %s on the %s", body, session, b.buildName(server))
		if answer.status != http.StatusOK || took > agentMarkBound {
			t.Fatalf("%s the answer is %s in %s, want 200 within %s", when, answer, took, agentMarkBound)
		}
		if want[session] = stands; stands == (agentMarks{}) {
			delete(want, session)
		}
		requireShown(when)
	}
	const (
		early, late      = "2026-12-01T00:00:00Z", "2026-12-02T00:00:00Z"
		readEarly        = `{"read_through":"` + early + `"}`
		readLate         = `{"read_through":"` + late + `"}`
		clearEarly       = `{"cleared_before":"` + early + `"}`
		clearLate        = `{"cleared_before":"` + late + `"}`
		pinned, unpinned = `{"pinned":true}`, `{"pinned":false}`
	)

	mark(older, "ses_read", readLate, agentMarks{Read: late})
	mark(older, "ses_cleared", clearLate, agentMarks{Cleared: late})
	mark(older, "ses_pinned", pinned, agentMarks{Pinned: "pinned"})
	b.migrateLane(t, b.executable)
	requireShown("after the migration")
	newer := b.startCurrent(t, nil)
	servers = append(servers, newer)
	requireShown("with both builds")

	mark(newer, "ses_read", readEarly, agentMarks{Read: late})
	mark(newer, "ses_cleared", clearEarly, agentMarks{Cleared: early})
	mark(newer, "ses_pinned", unpinned, agentMarks{})
	for side, server := range servers {
		other, session := servers[1-side], func(what string) string { return fmt.Sprintf("ses_%s_%d", what, side) }
		mark(server, session("read"), readEarly, agentMarks{Read: early})
		mark(other, session("read"), readLate, agentMarks{Read: late})
		mark(server, session("read"), readEarly, agentMarks{Read: late})
		mark(server, session("read"), pinned, agentMarks{Read: late, Pinned: "pinned"})
		mark(other, session("read"), clearLate, agentMarks{Read: late, Cleared: late, Pinned: "pinned"})
		mark(server, session("read"), clearEarly, agentMarks{Read: late, Cleared: early, Pinned: "pinned"})
		mark(other, session("read"), unpinned, agentMarks{Read: late, Cleared: early})
		mark(server, session("pinned"), pinned, agentMarks{Pinned: "pinned"})
		mark(other, session("pinned"), unpinned, agentMarks{})
		mark(other, session("pinned"), unpinned, agentMarks{})
	}
	if apart := storetest.AgentMarksApart(t, b.database); len(apart) != 0 {
		t.Errorf("the older tables differ from user_agents for %q", apart)
	}
}
