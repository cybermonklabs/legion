package supervise

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// A take of a phase task first hands the agent's working copy its role's App identity for the
// claim's issue, so a commit the task makes is authored by the bot rather than by whoever the
// workspace last named. A take the adoption stops is refused, and what the claim is charged for it
// is the split refusedAdoption makes (take.go): the shim's own refusal of the working copy is the
// far side's answer about this workspace and spends the prompt budget, while a transport failure
// under the call and a failure to mint the role's App identity — which never leaves the daemon,
// and is an outage of the App rather than a fault of this workspace — spend nothing and are
// offered again until the call succeeds.
func TestTakeAdoptsTheRoleIdentityBeforeItIsAccepted(t *testing.T) {
	bot := runtime.GitIdentity{Name: "legion-implementer[bot]", Email: "7+legion-implementer[bot]@users.noreply.github.com"}
	for _, tc := range []struct {
		name string
		// mint is what the role's App identity is answered with, and fail what the runtime
		// answers the adoption itself with.
		mint      error
		fail      error
		prompts   int
		adoptions int
		budgets   Budgets
	}{
		{name: "an adopted working copy gets the task", prompts: 1, adoptions: 1},
		{name: "a working copy the shim refuses to adopt does not, and is charged",
			fail:      adoptRefusal("jj metaedit exited 1: the git lock /w/.git/index.lock was last written 31m ago"),
			adoptions: 1, budgets: Budgets{PromptFailures: 1}},
		{name: "an adoption the transport loses is charged nothing", fail: errBoom, adoptions: 1},
		{name: "an App identity that cannot be minted is charged nothing",
			mint: errors.New("mint the implementer's installation token: the GitHub App is unreachable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTakeHarness(t)
			var asked []string
			h.deps.Identity = func(_ context.Context, role claim.Role, issue string) (runtime.GitIdentity, error) {
				asked = append(asked, string(role)+" "+issue)
				return bot, tc.mint
			}
			h.restart()
			if tc.fail != nil {
				h.rt.FailAdoptWorkingCopy(tc.fail)
			}
			h.launch()
			h.connect()
			h.register()
			h.ready()
			h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 5})
			h.wantPrompts(tc.prompts)

			adoptions := h.rt.CallsOf("AdoptWorkingCopy")
			if len(adoptions) != tc.adoptions || tc.adoptions == 1 && adoptions[0].Identity != bot {
				t.Fatalf("adoptions = %+v, want %d for %v", adoptions, tc.adoptions, bot)
			}
			if want := string(h.claim().Role) + " " + h.claim().Issue; len(asked) != 1 || asked[0] != want {
				t.Fatalf("identity asked for %v, want once for %q, the claim's role and issue", asked, want)
			}
			h.wantBudgets(tc.budgets)
			if p := h.pending(); p.Task != "implement the plan" || p.taken() != (tc.prompts == 1) {
				t.Fatalf("pending %+v, want the task taken only where the adoption was made", p)
			}
		})
	}
}
