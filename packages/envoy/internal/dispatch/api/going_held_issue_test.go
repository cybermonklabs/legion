package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
)

// TestAnAnswerAboutAnIssueThatAnAgentHoldsArrivesWithUnfinishedKeys: the server stores no source for the agent, so the
// stored projects of the answer do not count as complete. The person still gets the answer, and gets it again.
func TestAnAnswerAboutAnIssueThatAnAgentHoldsArrivesWithUnfinishedKeys(t *testing.T) {
	t.Parallel()
	const answer = "The pelican work has a claimant."
	answerer := &fakeAnswerer{searches: "pelican", frames: []going.Event{going.Text(answer), going.End(7, 0)}}
	rig := newGoingRoutesRig(t, answerer)
	issue, _ := seedGoingProject(t, rig.handler, "PEL")
	for _, claim := range []struct {
		name, actor string
		finished    bool
	}{
		{"a person", `{"kind":"user","id":"alice"}`, true},
		{"an agent", `{"kind":"session","id":"claimant"}`, false},
	} {
		mustExecItemText(t, rig.database.Pool, `update issues set claimed_by = $2::jsonb, claimed_at = now() where key = $1`, issue, claim.actor)
		response := rig.ask(t, "alice", map[string]any{"words": "Who holds the pelican work?", "project": "PEL"})
		if response.Code != http.StatusCreated {
			t.Fatalf("%s: ask: %d %s", claim.name, response.Code, response.Body)
		}
		run := decodeBody[askedRun](t, response)
		rig.awaitTerminal(t, run.ID)
		for range 2 {
			read := rig.stream(t, run.ID, "alice", "")
			if read.Code != http.StatusOK || !strings.Contains(read.Body.String(), answer) || strings.Contains(read.Body.String(), contracts.GoingErrorAnswerWithdrawn) {
				t.Errorf("%s: the answer reads %d %s, want it whole", claim.name, read.Code, read.Body)
			}
		}
		var named, finished bool
		if err := rig.database.Pool.QueryRow(t.Context(), `select exists (select from going_request_sources where request_id = r.id and kind = 'issue' and item_id = $2),
			r.target_project_keys is not null from going_requests r where r.id = $1`, run.ID, issue).Scan(&named, &finished); err != nil {
			t.Fatal(err)
		}
		if !named || finished != claim.finished {
			t.Errorf("%s holds the issue: the request names it: %t, and its keys are finished: %t, want true and %t", claim.name, named, finished, claim.finished)
		}
	}
}
