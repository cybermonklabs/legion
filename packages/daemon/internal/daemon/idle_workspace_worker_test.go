package daemon

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pods"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

func TestALeftPodClosesCheckNamesItsFirstLiveClaim(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-209"
	keyed, err := claim.AgentToken("legion", issue, "impl-a")
	if err != nil {
		t.Fatal(err)
	}
	architect := mustClaimToken(t, issue, claim.RoleArchitect)
	for _, test := range []struct {
		name      string
		claims    []pods.IdleClaim
		wantRole  claim.Role
		wantNamed claim.Token
		want      claim.Token
	}{
		{name: "a role's own claim", claims: []pods.IdleClaim{
			{Token: architect, Role: claim.RoleArchitect, State: supervise.StateIdle},
			{Token: keyed, Role: claim.RoleImplementer, State: supervise.StateIdle},
		}, wantRole: claim.RoleArchitect, wantNamed: "", want: architect},
		{name: "a keyed worker's claim", claims: []pods.IdleClaim{
			{Token: keyed, Role: claim.RoleImplementer, State: supervise.StateIdle},
			{Token: architect, Role: claim.RoleArchitect, State: supervise.StateIdle},
		}, wantRole: claim.RoleImplementer, wantNamed: keyed, want: keyed},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			view := pods.IdleView{Project: "legion", Issue: issue, Tree: "LEGION-208", Generation: 1,
				StepStanding: pods.StepStanding{Phase: phase.Done}, Claims: test.claims}
			view.Root.Generation = 1
			var live []store.ReleasedClaim
			for _, c := range view.Claims {
				live = append(live, store.ReleasedClaim{Token: c.Token, Role: c.Role})
			}
			mark, err := leftPodCloseRows(view, workflow.IdleDecision{Close: true, Claims: live}, time.Now().UTC())
			if err != nil || len(mark.Rows) != 1 {
				t.Fatalf("workspace rows = %+v, %v; want the close's one workspace check", mark, err)
			}
			var check record.IssueWorkspaceCheck
			if err := json.Unmarshal(mark.Rows[0].Payload, &check); err != nil {
				t.Fatal(err)
			}
			if check.Role != test.wantRole || check.Claim != test.wantNamed {
				t.Fatalf("workspace check names the role %s and the claim %q, want %s and %q", check.Role, check.Claim, test.wantRole, test.wantNamed)
			}
			if got, err := record.ClaimOrOwn("legion", issue, check.Role, check.Claim); err != nil || got != test.want {
				t.Fatalf("workspace check reads through %s (%v), want %s", got, err, test.want)
			}
		})
	}
}
