package workflow

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Cases 9, 16 and 17: the real keyed-agent wait prevents two tasks from sharing an active
// session. Releasing that session must take exactly one fix and keep every failure it waited on.
func TestVFixWaitsForItsAgentOnAnotherTask(t *testing.T) {
	for _, row := range []struct {
		name      string
		role      claim.Role
		changes   bool
		twoChecks bool
	}{
		{"9_review_requests_changes_during_wait", claim.RoleImplementer, true, false},
		{"16_two_checked_failures_during_wait", claim.RoleImplementer, false, true},
		{"17_keyed_agent_on_another_role", claim.RolePlanner, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			a := ciFixSteps()
			a.steps[0] = "implementer:r"
			// A declared key selects the same claim across roles unless its
			// stored name is reserved for another role (e.g. "implementer").
			a.agents[0] = "shared-r"
			b := planTask{
				id: "b", steps: []string{string(row.role) + ":r", "tester:b"},
				agents: []claim.Agent{a.agents[0], "tester-2"}, state: record.TaskWaiting,
			}
			if row.role == claim.RolePlanner {
				b.steps = []string{"planner:r", "implementer:b", "tester:b-test"}
				b.agents = []claim.Agent{a.agents[0], "implementer-2", "tester-2"}
			}
			z := planTask{id: "z", steps: []string{"tester:z"}, agents: []claim.Agent{"tester-3"}, needs: []string{"a", "b"}, state: record.TaskWaiting}
			r := newCIFixFixture(t, a, b, z)
			r.toReview()
			onTask(t, r.pool, r.engine, r.issue.Key, "b", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				return r.engine.startReady(ctx, tx, s.issue, s.plan, TriggerGateOpened, "")
			})
			if joined := tasksOf(t, r.pool, r.engine, r.issue.Key)["b"]; joined.StepWait == record.StepWaitJoin {
				mustTake(t, "task b joins at its own head", applyFactsRaw(t, r.pool, r.engine)("join-b", intake.TaskJoined{
					Issue: r.issue.Key, Generation: r.issue.Generation, Task: "b", Branch: joined.BranchOf(r.issue.Key),
					Needs: joined.Needs, Attempt: joined.JoinAttempt, Head: r.pulls["b"].HeadSHA,
				}))
			}
			other := deliverStart(t, r.pool, r.issue.Key, "b", row.role)
			if r.token(other) != r.token(r.implementation) || other.FreshSession {
				t.Fatalf("task b did not occupy the original implementer's session: %+v versus %+v", other, r.implementation)
			}
			prior := r.failureMessages(r.token(other), ciFixCheck, ciFixHead)

			r.failCI(ciFixHead, ciFixCheck)
			r.noStarts("the original implementation agent was busy on task b")
			if got := r.failureMessages(r.token(other), ciFixCheck, ciFixHead) - prior; got != 1 {
				t.Fatalf("the busy implementation agent got %d notices of the waiting fix, want 1", got)
			}
			if row.twoChecks {
				r.failCI(ciFixHead, ciFixCheckOther)
				r.noStarts("a second CI failure arrived while the same agent was busy")
			}
			if row.changes {
				r.endReview("changes_requested")
				r.noStarts("the review requested changes while the fix was waiting")
			}
			if run := taskRoleRun(t, r.pool, r.engine, r.issue.Key, "b", row.role); run.Entry.Entry != other.Entry || run.Claim != r.token(other) {
				t.Fatalf("task b lost its active attempt while the fix waited: %+v", run)
			}

			head := r.pulls["b"].HeadSHA
			if row.role == claim.RolePlanner {
				head = ""
			}
			r.taken(other, head, "pass", "other-task-finished-its-step", nil)
			fix := r.takeFix()
			if row.twoChecks && !strings.Contains(fix.Task, ciFixCheckOther) {
				t.Fatalf("the one fix lost the second failure it waited on: %q", fix.Task)
			}
			if row.changes && !strings.Contains(fix.Task, ciFixReviewFindings) {
				t.Fatalf("the queued fix lost the review findings: %q", fix.Task)
			}
			r.endFix(fix, ciFixHead, "pass", "fix-after-the-other-task")
			if row.changes {
				r.nextAt(claim.RoleTester, 2, 2, ciFixHead)
				r.assertReturns(1)
			} else {
				r.assertReviewOpen()
			}
		})
	}
}

func TestVFixAnotherFailureJoinsTheRunningFix(t *testing.T) {
	r := newCIFixFixture(t, ciFixSteps())
	r.toReview()
	r.failCI(ciFixHead, ciFixCheck)
	fix := r.takeFix()
	before := r.failureMessages(r.token(fix), ciFixCheckOther, ciFixHead)

	r.failCI(ciFixHead, ciFixCheckOther)
	r.assertReviewOpen()
	if got := r.failureMessages(r.token(fix), ciFixCheckOther, ciFixHead) - before; got != 1 {
		t.Fatalf("the running fix got %d messages naming the second check at its head, want 1", got)
	}
	r.endFix(fix, ciFixHead, "pass", "both-failures-were-external")
	// Fresh Dispatch serials for the same failed checks are not new work at this head.
	r.failCI(ciFixHead, ciFixCheck)
	r.failCI(ciFixHead, ciFixCheckOther)
	r.assertReviewOpen()
}
