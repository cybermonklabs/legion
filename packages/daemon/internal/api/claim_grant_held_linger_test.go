package api

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A root's own stop that leaves its tree lingers it held (workflow's stopLeaving, beginLinger with
// holding). The stop marks the members it reaches, those Dispatch shows open; a member Dispatch shows
// done while its record still verifies is not reached, so it stands unmarked in the workflow.
// beginLinger ends each claim of such a member but the agents of its open retros: a holding linger
// spares a member's checking worker only where the member's phase is done. The grant route must
// refuse the claims that linger ended, its tester with a runnable open check among them. The
// controls: the agent of that member's open retro, the worker of a done member's runnable open
// check, which beginLinger keeps in a held linger too, and the implementer of a running member the
// stop left as it ran (one that joined the tree after the stop), which beginLinger records spared.
func TestAGrantGoesToNoClaimAHeldLingerEndsAtAMemberItsStopDidNotMark(t *testing.T) {
	t.Parallel()
	until := time.Now().Add(time.Hour)
	held := record.Issue{Key: lingerRoot, Project: "LEGION", Tree: lingerRoot, Phase: phase.Done, Status: "backlog",
		DispatchStatus: "backlog", StoppedBy: lingerRoot, LingerUntil: &until, Generation: 3}
	verifying := record.Issue{Key: lingerChild, Project: "LEGION", Tree: lingerRoot, Phase: phase.Verifying,
		Status: "testing", DispatchStatus: record.DoneStatus, Generation: 5}
	done := verifying
	done.Phase, done.Status = phase.Done, record.DoneStatus
	running := verifying
	running.Phase, running.Status, running.DispatchStatus = phase.Implementing, "in_progress", "in_progress"
	runnable := func(issue record.Issue) map[string][]record.ProductionCheck {
		return map[string][]record.ProductionCheck{issue.Key: {{Issue: issue.Key, Project: "LEGION", Tree: lingerRoot,
			Role: claim.RoleTester, Generation: issue.Generation, Task: "a"}}}
	}
	for _, tc := range []struct {
		name   string
		member record.Issue
		role   claim.Role
		retro  bool
		spared bool
		ended  bool
	}{
		{name: "the tester of a verifying member Dispatch shows done, with a runnable open check", member: verifying, role: claim.RoleTester, ended: true},
		{name: "the planner of a verifying member Dispatch shows done", member: verifying, role: claim.RolePlanner, ended: true},
		{name: "control: the agent of that member's open retro", member: verifying, role: claim.RolePlanner, retro: true},
		{name: "control: the tester of a done member with a runnable open check", member: done, role: claim.RoleTester},
		{name: "control: the implementer of a running member the stop left as it ran", member: running, role: claim.RoleImplementer, spared: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			token := lingerToken(t, lingerChild, tc.role)
			records := &lingerRecords{issues: map[string]record.Issue{lingerRoot: held, lingerChild: tc.member}, checks: runnable(tc.member)}
			if tc.retro {
				records.retros = []record.RunRetro{{Issue: lingerChild, Tree: lingerRoot, Generation: tc.member.Generation, Agent: token}}
			}
			if tc.spared {
				records.spared = map[string]bool{lingerChild: true}
			}
			ended, err := claimWorkEnded(t.Context(), records, nil, supervise.Claim{Token: token, Issue: lingerChild, Tree: lingerRoot, Role: tc.role})
			if err != nil {
				t.Fatalf("claimWorkEnded(%s) = %v", token, err)
			}
			if !tc.ended {
				if ended != "" {
					t.Fatalf("claimWorkEnded(%s) = %q, want no refusal: the held linger keeps its work", token, ended)
				}
				return
			}
			if !strings.Contains(ended, string(token)) {
				t.Fatalf("claimWorkEnded(%s) = %q, want a refusal naming the claim: the held linger of %s ended its session", token, ended, lingerRoot)
			}
		})
	}
}
