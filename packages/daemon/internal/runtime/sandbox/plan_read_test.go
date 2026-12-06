package sandbox

import (
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// errPlanUnread is a store that cannot read an issue's plan, as during a short database outage.
var errPlanUnread = errors.New("the database is not answering")

// A launch whose issue's plan cannot be read builds its pod as the stored claims' failed read
// builds its gh bundles: the slots of the runtime's roles, and the slot of its own claim where
// that is a name no role has and its launch's role names an App. It fails nothing, so no outage of
// the store is charged to the claim's launch budget. The pod then lacks any other slot the plan
// names, and nothing adds one until the pod is built again. The fault: the launch failed for the
// plan's read alone.
func TestALaunchWhosePlanCannotBeReadBuildsTheSlotsOfItsRolesAndItsOwn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		token claim.Token
		want  []claim.Role
	}{
		{name: "a claim named for its role", token: deploymentImplementer, want: claim.Roles},
		{name: "an agent whose name is no role", token: secondImplementer, want: append(slices.Clone(claim.Roles), "implementer-2")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t, nil, withPlanAgents(map[claim.Agent]claim.Role{
				"implementer": claim.RoleImplementer, "reviewer": claim.RoleReviewer, "implementer-2": claim.RoleImplementer, "tester-2": claim.RoleTester,
			}))
			g.store.failPlan(errPlanUnread)
			loc := g.spawn(testSpec(t, tc.token, claim.RoleImplementer, testTree))
			pod := g.pod(loc.Sandbox.Name)
			if pod == nil {
				t.Fatalf("the launch built no pod %s", loc.Sandbox.Name)
			}
			if got := builtRoles(pod.Spec); !slices.Equal(got, tc.want) {
				t.Errorf("the pod's slots with the plan unread = %v, want %v", got, tc.want)
			}
		})
	}
}
