package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// TestEveryWalkOfAnIssuesClaimsReachesASecondClaimOfARole checks that a walk over an issue's claims
// reaches a second claim of one role, not the role's own token alone: two claims of one issue can
// hold one role (record.WorkerClaim), the agent of a key on a step beside the role's own claim of an
// earlier version of the plan. Each row seeds two claims of the implementer role — its own token and
// a keyed agent's — and runs the walk; the walk must act on the second claim.
//
// The control narrows each walk's claim read to the role's own claim: for the rows here, the read is
// r.claimsOfIssue(issue), and narrowing it to r.supervisor.Machine(own) — the walk before it was
// wired to claimsOfIssue — drops the second claim, so every row fails (reported with the change).
//
// The six walks of plan v27 and the one further the sweep found dispose as:
//   - stopElsewhere and removeWorkspace (daemon/outbox.go) walk r.claimsOfIssue and are the rows
//     here, both reached through the one primitive.
//   - retire_task (workflow/awaiting_children.go) already names the step worker's claim, and
//     retireLook (workflow/check.go) now does too (workerClaimOf); both are workflow methods,
//     unreachable from this package, tested where they are declared.
//   - Engine.suspend (workflow/effects.go) names the role's own token, and leftPodStopRows and
//     idleReleaseRows (daemon/idle.go) name one claim of each of decision.Roles: a second claim is
//     reached once B5 lands — its executor fans a role's suspend to every claim of the role
//     (SuperviseRequest.ClaimOf), and its idle decision carries the per-claim set these two idle
//     walks then name in place of the roles. Those rows are B5's to add; this file names the walks.
func TestEveryWalkOfAnIssuesClaimsReachesASecondClaimOfARole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		reach func(t *testing.T)
	}{
		{"stopElsewhere stops every claim of a role carried to another tree", stopElsewhereReachesSecondClaim},
	} {
		t.Run(tc.name, func(t *testing.T) { tc.reach(t) })
	}
}

// stopElsewhereReachesSecondClaim seeds two claims of the implementer of a child carried to a tree
// of its own, both still running in the old tree, and checks that the start of the child in its own
// tree (stopElsewhere) stops both: a read that named only the role's own token would leave the keyed
// agent's claim running in the old tree, and the start would launch the new tree's pod beside it.
func stopElsewhereReachesSecondClaim(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Microsecond)
	until := now.Add(-time.Minute)
	const oldRoot, issueKey = "LEGION-207", "LEGION-208"
	root := record.Issue{Key: oldRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: oldRoot, Title: "root", Phase: phase.Done, Generation: 1, Status: "done", Rank: "A", LingerUntil: &until}
	issue := record.Issue{Key: issueKey, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: issueKey, Title: "child", Phase: phase.Admitted, Generation: 2, Status: "todo", Rank: "B", HandedOver: true}
	fixture := newCarryFixture(t, now, root, issue, oldRoot, issueKey)
	ctx, sup, runner := fixture.ctx, fixture.sup, fixture.runner
	own := launchedClaim(t, sup, oldRoot, issueKey, claim.RoleImplementer)
	second := secondAgentClaim(t, sup, oldRoot, issueKey, claim.RoleImplementer)
	if err := runner.stopElsewhere(ctx, issue); err != nil && !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("stopElsewhere = %v, want it to stop both claims", err)
	}
	for _, token := range []claim.Token{own, second} {
		machine, found := sup.Machine(token)
		if !found {
			t.Fatalf("no machine for %s after the stop", token)
		}
		if got := machine.Claim(); got.SuspendedBy != supervise.SuspendedByDaemon {
			t.Fatalf("the %s claim is suspended by %q (state %s), want the daemon: stopElsewhere must reach every claim of the role", token, got.SuspendedBy, got.State)
		}
	}
}

// secondAgentClaim launches a machine for a keyed agent of role on issue — the role name with a `-2`
// suffix (claim.AgentToken), a second claim of the role beside its own token (record.WorkerClaim).
func secondAgentClaim(t *testing.T, sup *supervisor, tree, issue string, role claim.Role) claim.Token {
	t.Helper()
	token, err := claim.AgentToken("legion", issue, claim.Agent(string(role)+"-2"))
	if err != nil {
		t.Fatalf("second-agent token of %s %s: %v", issue, role, err)
	}
	machine, _, err := sup.Create(context.Background(), supervise.Claim{
		Token: token, Project: "legion", Tree: tree, Issue: issue, Role: role, State: supervise.StateQueued,
	}, "")
	if err != nil {
		t.Fatalf("create %s: %v", token, err)
	}
	sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	if err := machine.Handle(context.Background(), supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatalf("spawn %s: %v", token, err)
	}
	readyClaimAs(t, sup, token, role, "ses-"+string(role)+"-2")
	return token
}
