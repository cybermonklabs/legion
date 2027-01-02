//go:build testhooks

package going_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/going"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

// TestAnAnswerAboutAnIssueThatAnAgentHoldsArrives: the server stores no source for the agent, so the stored answer is closed
// to every reader that the row policies judge. No policy judges this server's reads: the person gets the answer, and gets it
// again.
func TestAnAnswerAboutAnIssueThatAnAgentHoldsArrives(t *testing.T) {
	t.Parallel()
	const answer = "The pelican work has a claimant."
	answerer := &fakeAnswerer{searches: "pelican", frames: []going.Event{going.Text(answer), going.End(7, 0)}}
	rig := newGoingRoutesRig(t, answerer)
	issue, _ := testserver.SeedGoingProject(t, rig.Handler, "PEL")
	for _, claim := range []struct {
		name, actor string
		closed      bool
	}{
		{"a person", `{"kind":"user","id":"alice"}`, false},
		{"an agent", `{"kind":"session","id":"claimant"}`, true},
	} {
		mustExecItemText(t, rig.Database.Pool, `update issues set claimed_by = $2::jsonb, claimed_at = now() where key = $1`, issue, claim.actor)
		response := rig.Ask(t, "alice", map[string]any{"words": "Who holds the pelican work?", "project": "PEL"})
		if response.Code != http.StatusCreated {
			t.Fatalf("%s: ask: %d %s", claim.name, response.Code, response.Body)
		}
		run := apitest.DecodeBody[apitest.AskedRun](t, response)
		rig.AwaitTerminal(t, run.ID)
		for range 2 {
			read := rig.Stream(t, run.ID, "alice", "")
			if read.Code != http.StatusOK || !strings.Contains(read.Body.String(), answer) || strings.Contains(read.Body.String(), contracts.GoingErrorAnswerWithdrawn) {
				t.Errorf("%s: the answer reads %d %s, want it whole", claim.name, read.Code, read.Body)
			}
		}
		var named, closed bool
		if err := rig.Database.Pool.QueryRow(t.Context(), `select exists (select from going_request_sources where request_id = r.id and kind = 'issue' and item_id = $2),
			$3 = any(r.target_project_keys) from going_requests r where r.id = $1`, run.ID, issue, store.NobodyTarget).Scan(&named, &closed); err != nil {
			t.Fatal(err)
		}
		if !named || closed != claim.closed {
			t.Errorf("%s holds the issue: the request names it: %t, and it is closed: %t, want true and %t", claim.name, named, closed, claim.closed)
		}
	}
}
