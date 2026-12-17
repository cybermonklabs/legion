package api

import (
	"fmt"
	"io"
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A phase completion from a tester on the new contract is refused before any fact reaches the
// workflow if it gives a verdict. The same completion without a verdict is recorded. Both hold
// for a test record whose check states serial is 0, as Dispatch stores it for an issue with no
// state event yet. A tester on the contract before can still send a verdict, but the check states
// at its tested head decide the move, and the tester's phase row holds no verdict.
func TestAPhaseCompletionCarriesNoVerdict(t *testing.T) {
	const issue = "LEGION-208"
	for _, serial := range []int64{1, 0} {
		t.Run(fmt.Sprintf("current_contract_serial_%d", serial), func(t *testing.T) {
			h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
			seedIssueAt(t, h, issue, phase.Testing)
			seedPullRequest(t, h, issue, headSHA)
			tester := newLiveClaim(t, h, issue, claim.RoleTester)
			written := tester.writeTestHandoff(1, serial)

			const route = "/legion/v1/handoff/complete"
			request := map[string]any{
				"grantId":        tester.grant(t),
				"summary":        "tests finished",
				"verdict":        "pass",
				"commit":         headSHA,
				"handoffId":      written,
				"handoffVersion": 1,
			}
			refused(t, h.request(http.MethodPost, route, request, nil), http.StatusBadRequest, "VERDICT_NOT_TAKEN")
			if got := facts.recorded(); len(got) != 0 {
				t.Fatalf("facts after the refusal = %#v, want none", got)
			}

			delete(request, "verdict")
			completion(t, h.request(http.MethodPost, route, request, nil))
			if fact := lastCompletion(t, facts); fact.Issue != issue || fact.Role != claim.RoleTester || fact.HandoffRecord != written || !serialIs(fact.StatesSerial, serial) {
				t.Fatalf("completion = %+v, want the tester's handoff %s on %s with serial %d", fact, written, issue, serial)
			}
		})
	}

	for _, tc := range []struct {
		verdict string
		state   string
		want    phase.Phase
	}{
		{"pass", "no", phase.Implementing},
		{"fail", "yes", phase.Reviewing},
	} {
		t.Run("legacy_"+tc.verdict, func(t *testing.T) {
			h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
			seedIssueAt(t, h, issue, phase.Testing)
			seedPullRequest(t, h, issue, headSHA)
			tester := newLiveClaim(t, h, issue, claim.RoleTester)
			written := tester.writeTestHandoff(1, 1)
			grant := tester.grant(t)
			h.makeStale(t, tester.token, tester.session, tester.secret, entryNumber(testingCompletionContract)-1)
			applyStates(t, h, issue, "acme/widgets", headSHA, 1, intake.DispatchCheckState{
				Check: "k1", State: tc.state, Roles: []string{"tester"}, Checks: []string{"k1"},
			})

			completion(t, h.complete(HandoffCompleteRequest{GrantID: grant, Summary: "tests finished",
				Verdict: tc.verdict, Commit: headSHA, HandoffID: written, HandoffVersion: 1}))
			assertIssuePhase(t, h, tc.want)

			var verdict string
			if err := h.store.Pool().QueryRow(t.Context(), "select verdict from phases where issue = $1 and role = $2",
				issue, string(claim.RoleTester)).Scan(&verdict); err != nil {
				t.Fatalf("read the verdict column of the tester's phase row: %v", err)
			}
			if verdict != "" {
				t.Fatalf("the tester's phase row holds verdict %q, want an empty verdict", verdict)
			}
		})
	}
}
