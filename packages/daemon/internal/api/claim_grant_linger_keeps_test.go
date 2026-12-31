package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// lingerRecords is the records claimWorkEnded reads: the issues by key, the open retros of the tree,
// the open production checks by issue and whether the operator holds the tree. No checking run is
// recorded, so a check's worker is its role's own claim of the issue (record.CheckWorker).
type lingerRecords struct {
	record.Store
	issues   map[string]record.Issue
	retros   []record.RunRetro
	checks   map[string][]record.ProductionCheck
	operator bool
	spared   map[string]bool
}

func (f *lingerRecords) TreeLifecycle(context.Context, pgx.Tx, string, string) (treelifecycle.Lifecycle, bool, error) {
	if !f.operator {
		return treelifecycle.Lifecycle{}, false, nil
	}
	return treelifecycle.Lifecycle{Authority: treelifecycle.AuthorityOperator}, true, nil
}

func (f *lingerRecords) Issue(_ context.Context, _ pgx.Tx, key string) (*record.Issue, error) {
	issue, found := f.issues[key]
	if !found {
		return nil, nil
	}
	return &issue, nil
}

func (f *lingerRecords) OpenRetrosOfTree(_ context.Context, _ pgx.Tx, tree string) ([]record.RunRetro, error) {
	var open []record.RunRetro
	for _, retro := range f.retros {
		if retro.Tree == tree {
			open = append(open, retro)
		}
	}
	return open, nil
}

func (f *lingerRecords) ServesTask(context.Context, pgx.Tx, string, claim.Token) (bool, error) {
	return false, nil
}

func (f *lingerRecords) ServesRetroTask(context.Context, pgx.Tx, string, claim.Token) (bool, error) {
	return false, nil
}

func (f *lingerRecords) OpenProductionChecksOfIssue(_ context.Context, _ pgx.Tx, issue string) ([]record.ProductionCheck, error) {
	return f.checks[issue], nil
}

func (f *lingerRecords) LastRunOfRole(context.Context, pgx.Tx, string, uint64, string, claim.Role) (record.Run, bool, error) {
	return record.Run{}, false, nil
}

const (
	lingerRoot  = "LEGION-1"
	lingerChild = "LEGION-2"
)

func lingerToken(t *testing.T, key string, role claim.Role) claim.Token {
	t.Helper()
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(project, key, role)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// A root's own phase worker gets no grant once its tree left the workflow or closed done and
// lingers, as a member's does: workflow's beginLinger ends every claim of the root (claimTargets
// reads the root's own claims as it reads each member's) but the agents of the open retros at the
// root and the workers of the root's open production checks that can run in it. A member's open
// check that cannot run in it (ProductionCheck.CanRunIn) spares no worker, as beginLinger skips
// it. A stop keeps no check's worker (workflow's stopMembers spares only retros, and a holding leave
// spares no checking worker). The controls: a running tree's root worker gets its grant, the claims
// the linger keeps at the root, its retro's agent and its runnable check's worker, keep theirs, and
// a root that left the workflow while the operator holds its tree ends no claim
// (workflow's leaveUnderOperator leaves the operator's tree alone).
func TestAGrantGoesOnlyToTheClaimsALingerKeepsAtTheRootAndAtEachMember(t *testing.T) {
	t.Parallel()
	until := time.Now().Add(time.Hour)
	running := record.Issue{Key: lingerRoot, Project: "LEGION", Tree: lingerRoot, Phase: phase.Implementing,
		Status: "in progress", DispatchStatus: "in progress", Generation: 3}
	closedDone := running
	closedDone.Phase, closedDone.Status, closedDone.DispatchStatus, closedDone.LingerUntil = phase.Done, record.DoneStatus, record.DoneStatus, &until
	leftWorkflow := running
	leftWorkflow.Phase, leftWorkflow.Status, leftWorkflow.DispatchStatus = phase.Done, "backlog", "backlog"
	stopped := leftWorkflow
	stopped.StoppedBy = lingerRoot
	child := record.Issue{Key: lingerChild, Project: "LEGION", Tree: lingerRoot, Phase: phase.Verifying,
		Status: "in progress", DispatchStatus: record.DoneStatus, Generation: 5}
	runnable := func(issue record.Issue) record.ProductionCheck {
		return record.ProductionCheck{Issue: issue.Key, Project: "LEGION", Tree: lingerRoot, Role: claim.RoleTester,
			Generation: issue.Generation, Task: "a"}
	}
	obsolete := func(issue record.Issue) record.ProductionCheck {
		check := runnable(issue)
		check.Generation = issue.Generation - 1
		return check
	}
	for _, tc := range []struct {
		name     string
		root     record.Issue
		issue    string
		role     claim.Role
		retro    bool
		checks   map[string][]record.ProductionCheck
		ended    bool
		operator bool
		own      bool
	}{
		{name: "the root's planner after its tree closed done and lingers", root: closedDone, issue: lingerRoot, role: claim.RolePlanner, ended: true},
		{name: "the root's planner after its tree left the workflow", root: leftWorkflow, issue: lingerRoot, role: claim.RolePlanner, ended: true},
		{name: "a member's tester whose open check cannot run in it", root: closedDone, issue: lingerChild, role: claim.RoleTester,
			checks: map[string][]record.ProductionCheck{lingerChild: {obsolete(child)}}, ended: true},
		{name: "the root's tester whose open check cannot run in it", root: closedDone, issue: lingerRoot, role: claim.RoleTester,
			checks: map[string][]record.ProductionCheck{lingerRoot: {obsolete(closedDone)}}, ended: true},
		{name: "the root's tester whose runnable open check its stop holds", root: stopped, issue: lingerRoot, role: claim.RoleTester,
			checks: map[string][]record.ProductionCheck{lingerRoot: {runnable(stopped)}}, ended: true},
		{name: "control: the root's planner while its tree runs", root: running, issue: lingerRoot, role: claim.RolePlanner},
		{name: "control: the agent of the root's open retro while its tree lingers", root: closedDone, issue: lingerRoot, role: claim.RolePlanner, retro: true},
		{name: "control: the worker of the root's runnable open check while its tree lingers", root: closedDone, issue: lingerRoot, role: claim.RoleTester,
			checks: map[string][]record.ProductionCheck{lingerRoot: {runnable(closedDone)}}},
		{name: "control: the worker of a member's runnable open check while its tree lingers", root: closedDone, issue: lingerChild, role: claim.RoleTester,
			checks: map[string][]record.ProductionCheck{lingerChild: {runnable(child)}}},
		{name: "control: the worker of the root's runnable open check after its tree left the workflow unstopped", root: leftWorkflow, issue: lingerRoot, role: claim.RoleTester,
			checks: map[string][]record.ProductionCheck{lingerRoot: {runnable(leftWorkflow)}}},
		{name: "control: the root's architect while its tree lingers, which the retro wake fences", root: closedDone, issue: lingerRoot, role: claim.RoleArchitect},
		{name: "control: the root's planner after its tree left the workflow while the operator holds the tree", root: leftWorkflow, issue: lingerRoot,
			role: claim.RolePlanner, operator: true},
		{name: "the planner of a member that became a root of its own in the operator's hand, before its claim left the closed tree", root: closedDone,
			issue: lingerChild, role: claim.RolePlanner, operator: true, own: true, ended: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			token := lingerToken(t, tc.issue, tc.role)
			member := child
			if tc.own {
				member.Tree = lingerChild
			}
			records := &lingerRecords{issues: map[string]record.Issue{lingerRoot: tc.root, lingerChild: member}, checks: tc.checks, operator: tc.operator}
			if tc.retro {
				records.retros = []record.RunRetro{{Issue: lingerRoot, Tree: lingerRoot, Generation: tc.root.Generation, Agent: token}}
			}
			c := supervise.Claim{Token: token, Issue: tc.issue, Tree: lingerRoot, Role: tc.role}
			ended, err := claimWorkEnded(t.Context(), records, nil, c)
			if err != nil {
				t.Fatalf("claimWorkEnded(%s) = %v", token, err)
			}
			if !tc.ended {
				if ended != "" {
					t.Fatalf("claimWorkEnded(%s) = %q, want no refusal: the linger keeps its work", token, ended)
				}
				return
			}
			if !strings.Contains(ended, string(token)) {
				t.Fatalf("claimWorkEnded(%s) = %q, want a refusal naming the claim: its work ended", token, ended)
			}
		})
	}
}

func (f *lingerRecords) SparedThroughLinger(context.Context, pgx.Tx, record.Issue) (map[string]bool, error) {
	return f.spared, nil
}
