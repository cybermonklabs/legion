package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A phase owner the project release asks in the middle of its assignment's turn answers the ask,
// ends that turn, and the turn's result says it completed. The release takes the answer
// (projectReleaser.Answer, the route's handler for an answer naming the running release's round),
// which invalidates the assignment on the claim before it records the answer
// (supervise.Machine.ReleaseAnswered), so the result certifies no completion, and the boot's level
// resume of the owner — workflow's startStoppedClaim: the phase's resume task at the phases row's
// entry, naming its step's plan task, marked ResumeTask, ResendEntry and RuleResume — gives it that
// task again. Its control is
// the same turn with no answer: its result certifies the assignment, and the outbox gives the
// level resume no task (the start's read of the claim's phase completion), which is main's rule
// for a session that completed its assignment.
func TestAPhaseOwnerTheReleaseAskedMidTurnIsGivenItsTaskAgainAtTheBoot(t *testing.T) {
	t.Parallel()
	for _, answered := range []bool{true, false} {
		t.Run(fmt.Sprintf("the release took its answer: %v", answered), func(t *testing.T) {
			t.Parallel()
			rig, task := aWorkerWithItsPhasesTask(t)
			worker := claim.RoleImplementer
			token := rig.tokens[worker]
			delivery := rig.claimOf(worker).Pending.ID
			rig.handle(worker, supervise.StreamTurnStart{Claim: token})
			held := rig.awaitClaim(worker, "the turn to take the task", func(c supervise.Claim) bool {
				return c.Pending != nil && !c.Pending.ConfirmedAt.IsZero()
			})
			if answered {
				releaser := askingReleaser(rig, token, worker)
				if err := releaser.Answer(rig.ctx, token, held.Session, held.Generation, passedOverHead); err != nil {
					t.Fatalf("the release's answer of %s: %v", token, err)
				}
				if ask := releaser.run.result.Sandboxes[0].Asked[0]; ask.AnsweredAt == nil {
					t.Fatalf("the release's line holds the ask %+v, want it answered", ask)
				}
			}
			rig.handle(worker, supervise.StreamTurnEnd{Claim: token})
			rig.handle(worker, supervise.StreamPromptResult{Claim: token, DeliveryID: delivery, AgentInvoked: true, Status: "completed"})
			rig.awaitClaim(worker, "the turn's end to retire the task", func(c supervise.Claim) bool {
				return c.Pending == nil && c.State != supervise.StateWorking
			})
			if certified := rig.claimOf(worker).CompletedPhase.Session != ""; certified == answered {
				t.Fatalf("the turn's completed result certified a completion: %v (%+v), want %v: the release took the answer: %v",
					certified, rig.claimOf(worker).CompletedPhase, !answered, answered)
			}

			// The boot's start names the plan task of the run's step (startRequest), which the
			// completion the outbox reads is matched on.
			planTask := roleEntryRun(t, rig.pool, podUpdateIssue, worker).Ref.Task().String()
			resume := record.SuperviseRequest{Op: "start", Tree: podUpdateIssue, Role: worker, Generation: 1, Phase: phase.Implementing,
				PlanTask: planTask, Task: task, Entry: silenceEntry, ResumeTask: true, ResendEntry: true, RuleResume: true}
			row := mustOutboxRow(t, podUpdateIssue, resume, rig.clock.Now())
			if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				return rig.records.Enqueue(ctx, tx, row)
			}); err != nil {
				t.Fatalf("queue the boot's level resume: %v", err)
			}
			rig.drain()
			pending := rig.claimOf(worker).Pending
			switch {
			case answered && (pending == nil || pending.Task != task):
				t.Fatalf("after the boot's level resume the owner holds %+v, want its phase's resume task %q again", pending, task)
			case !answered && pending != nil:
				t.Fatalf("after the boot's level resume the owner holds %+v, want nothing: its session completed the assignment", pending)
			}
		})
	}
}

// askingReleaser is a project release that runs, over rig's machines, and has asked role's claim
// token on the one pod line it holds, as takePod leaves a release once its ask reached the role:
// what projectReleaser.Answer reads of a release that takes an answer. It records its result into a
// releaseRecord, which keeps nothing.
func askingReleaser(rig *podUpdateRig, token claim.Token, role claim.Role) *projectReleaser {
	run := &releaseRun{id: 1, asked: map[claim.Token]releaseAsk{token: {line: 0, reached: true}},
		result: api.ProjectReleaseResult{Sandboxes: []api.ReleasedSandbox{{Issue: podUpdateIssue,
			Asked: []api.ReleasedAsk{{Token: token, Role: role}}}}}}
	return &projectReleaser{mark: &projectRelease{}, store: &releaseRecord{}, machines: rig.sup, run: run,
		now: rig.clock.Now, log: slog.New(slog.DiscardHandler)}
}
