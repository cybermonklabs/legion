//go:build e2e

package daemon

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestARemovedRoleCannotTakeAFirstMessage changes a live plan before or after its wake is queued.
//
//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
func TestARemovedRoleCannotTakeAFirstMessage(t *testing.T) {
	for _, afterQueue := range []bool{false, true} {
		name := "before"
		if afterQueue {
			name = "after"
		}
		t.Run(name, func(t *testing.T) {
			r := startFirstMessageRig(t, "scripts/e2e/first-message-removed.sh", "Removed-role proof", nil)
			firstMessagePauseRuntime(t, r)
			issue := firstMessageIssue(t, r, "Removed-role proof", false)
			implementer, tester, reviewer := r.token(issue, claim.RoleImplementer), r.token(issue, claim.RoleTester), r.token(issue, claim.RoleReviewer)
			r.seed(rigSeed{issue: issue, phase: phase.Implementing, role: claim.RoleImplementer, task: "Implement the issue."})
			seedFirstMessagePlan(t, r, issue, implementer)
			assertFirstMessageClaimVisible(t, r, implementer)
			serveFirstMessageGitHub(t, r, issue, firstMessageLiveRepository)
			r.boot()
			r.awaitReady(implementer)
			if afterQueue {
				status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/pause", api.OperatorPauseRequest{Reason: "first-message role removal proof"}, true)
				if status != http.StatusOK {
					t.Fatalf("pause = %d %s", status, body)
				}
			} else {
				removeFirstMessageTester(t, r, issue)
			}
			if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(tester), "REMOVED-FIRST-MESSAGE", nil, "removed-"+issue, rigLaunchSession); err != nil {
				t.Fatal(err)
			}
			firstMessageAwaitWakeAck(t, r, tester, true, 0)
			if afterQueue {
				id := firstMessageQueuedStart(t, r, issue, tester)
				assertNoFirstMessageClaim(t, r, tester)
				removeFirstMessageTester(t, r, issue)
				status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true)
				if status != http.StatusOK {
					t.Fatalf("resume = %d %s", status, body)
				}
				r.await("the removed role's queued start to be decided", 3*time.Minute, func() bool {
					var exists bool
					if err := r.st.Pool().QueryRow(testwait.Context(t), "select exists(select 1 from outbox where id = $1)", id).Scan(&exists); err != nil {
						t.Fatal(err)
					}
					return !exists
				})
			} else {
				var queued int
				if err := r.st.Pool().QueryRow(testwait.Context(t), `select count(*) from outbox where kind = 'supervise'
					and payload->>'op' = 'start' and payload->>'wakeKind' = 'role_message' and payload->>'wakeDetail' = $1`, string(tester)).Scan(&queued); err != nil {
					t.Fatal(err)
				}
				if queued != 0 {
					t.Fatalf("removed role %s has %d queued starts, want none", tester, queued)
				}
			}
			assertNoFirstMessageClaim(t, r, tester)
			// The remaining role is the reviewer, which reviews only a recorded pull request.
			recordFirstMessagePullRequest(t, r, issue, firstMessageLiveRepository)
			text := "REMAINING-ROLE-" + issue
			if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(reviewer), text, nil, "remaining-"+issue, rigLaunchSession); err != nil {
				t.Fatal(err)
			}
			firstMessageAwaitWakeAck(t, r, reviewer, true, 0)
			firstMessageAwaitInput(t, r, reviewer, text)
			waitFirstMessageStartSettled(t, r, issue, reviewer)
			assertOneFirstMessageProcess(t, r, reviewer)
		})
	}
}

func removeFirstMessageTester(t *testing.T, r *rig, issue string) {
	t.Helper()
	if err := store.Transact(testwait.Context(t), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		plan, err := r.records.Plan(ctx, tx, issue, 1)
		if err != nil {
			return err
		}
		if plan == nil || len(plan.Tasks) != 1 {
			t.Fatalf("the proof needs one stored task for %s, got %+v", issue, plan)
		}
		version := plan.Version
		version.Version++
		version.ArtifactID = "plan-without-tester"
		version.GivenAt = time.Now()
		// A version gives each task waiting with its given fields alone; the store keeps where a task
		// an earlier version gave stands (record.Store.PutPlan).
		given := plan.Tasks[0]
		tasks := []record.PlanTask{{Issue: given.Issue, Generation: given.Generation, Task: given.Task, PlanVersion: version.Version,
			BlockText: given.BlockText, Needs: given.Needs, Merges: given.Merges, StepsByDefault: given.StepsByDefault, State: record.TaskWaiting}}
		var steps []record.PlanStep
		for _, step := range plan.Steps[tasks[0].Task] {
			if step.Role == string(claim.RoleTester) {
				continue
			}
			step.Position = len(steps) + 1
			steps = append(steps, step)
		}
		if len(steps) != 2 {
			t.Fatalf("the revised plan has %d steps, want implementer and reviewer", len(steps))
		}
		return r.records.PutPlan(ctx, tx, version, tasks, steps)
	}); err != nil {
		t.Fatalf("remove tester from %s's plan: %v", issue, err)
	}
}
