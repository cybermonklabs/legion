package record

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestMergeForwardHoldsNoRoleOnceItLandedThoughThePullRequestStandsAgainAtItsHead(t *testing.T) {
	t.Parallel()
	const head, landed = "c0de", "d00d"
	roles := append([]claim.Role{claim.RoleController}, claim.Roles...)
	for _, c := range []struct {
		name   string
		in, at phase.Phase
		asked  claim.Role
	}{
		{name: "an ask made in testing", in: phase.Testing, at: phase.Testing},
		{name: "an ask made in reviewing", in: phase.Reviewing, at: phase.Reviewing},
		{name: "an ask of the implementer made in reviewing, carried into merging", in: phase.Reviewing, at: phase.Merging,
			asked: claim.RoleImplementer},
		{name: "an ask that records no asked role, made in merging", in: phase.Merging, at: phase.Merging},
	} {
		pullRequest := &PullRequest{State: PullRequestOpen, Number: 42, HeadSHA: head,
			MergeForward: &MergeForward{Head: head, Base: "main", Phase: c.in, Role: c.asked, Why: ConflictCheckNotGreen}}
		place, _ := PlaceOn(phase.Order, c.at)
		issue := Issue{Key: "LEGION-208", Running: []RunningStep{{Task: "default", Place: place, Role: lineRole(c.at), Phase: c.at}}}
		for _, role := range roles {
			if got, want := MergeForwardHolds(pullRequest, issue, nil, c.at, role), role == lineRole(c.at); got != want {
				t.Fatalf("%s, not landed, holds the %s in %s = %t, want %t", c.name, role, c.at, got, want)
			}
		}
		pullRequest.MergeForward.Landed = landed
		for _, role := range roles {
			if MergeForwardHolds(pullRequest, issue, nil, c.at, role) {
				t.Errorf("%s that landed at %s holds the %s in %s while the pull request stands again at %s, want no hold",
					c.name, landed, role, c.at, head)
			}
		}
	}
}
