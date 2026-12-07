package workflow

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Each task notice producer addresses a part's owner from the task it acts for, not the issue's
// architect or another task of the plan. Siblings share their parent's sub-owner; a nested part
// reaches its immediate parent's sub-owner, on this issue rather than its tree root. Default and
// top-level notices leave To empty for the delivery-time owner walk. The controller receives no
// copy, but of the two notices noticeWithController also tells it, the escalated hold and the
// refused claim write, whose copy names no claim. The producers: the review cap, a failed claim's
// hold and worker-died, a lost and a forgotten session, the owner step, the silence wait notice
// (workerSilentWaiting) and repair (repairSilence), background work stalled
// (tellBackgroundStalled), the stuck review round of each of its two writers (tellStuckReview,
// tellStuckMergeState), a move's notice (startMove), the worker-died of a role that does not work
// the phase and of a claim that does not work the role's step of its task (claimFailed), the
// escalated hold (escalateHold), checks-red (mergeForward), the refused claim write
// (claimWriteRefused), and the notices of the recipient's own pull request, on its task's branch
// (AssignTaskBranch; the issue's own branch for the default task): its merge outside merging
// (merged, pr-merged), its close unmerged (closed, pr-closed-unmerged), its absence at the
// implementer's handoff (pullRequestMissing, with the recipient at its implementer's step) and its
// open head other than the handoff's (tellPullRequestAtAnotherHead), both pull-request-missing,
// and the merge of the branch it is based on (tellBaseMerged, base-merged), each with the smallest
// fact or row that reaches its write. A parent held before its retro (holdBeforeRetro) is only
// ever the task that merges or a run with no plan rows, so that producer runs for the default task
// alone, where its move's notice and the retro-held notice of the hold both name no claim. The
// control is the producers calling notice directly: every part's To is empty, including the
// worker-died beside a failed claim's held notice, and each pull request notice's.
//
// The owner step is the owner-step of the acceptance of the recipient's task (`implementer:work
// acceptance:owner` at step 2), written by its one writer, tellOwner: a part's names its task's
// sub-owner, the claim the start of that step names (startAgent), and a task of the top level and
// the default task with no plan rows name none. Its control is a tellOwner that never sets To,
// which queues each part's owner-step with To empty, and the part rows fail.
//
// The confirmed conflict of the recipient's pull request at that acceptance, a phase the
// architect works, is a role message to the owner of its task (tellConfirmedConflict): a part's
// sub-owner, and for a task of the top level and the default task the architect the owner walk
// ends at, the tree root's, since no architect claim holds its role. Its control is
// tellConfirmedConflict addressing the owning architect at every phase the architect works: each
// part's message goes to the tree root's architect, and the part rows fail.
func TestEachNoticeAboutAPartGoesToItsTasksSubOwner(t *testing.T) {
	t.Parallel()
	producers := []string{"review cap", "failed claim", "lost session", "forgotten session", "owner step",
		"silent worker waiting", "silent worker", "background stalled", "review stuck", "review stuck at its merge state",
		"phase move", "retro hold", "worker died off its phase", "worker died on another claim", "escalated hold",
		"checks red", "claim write refused", "confirmed conflict", "pull request merged", "pull request closed",
		"pull request missing", "pull request at another head", "base merged"}
	// stuck is the round both writers of a stuck review tell.
	stuck := round{outcome: roundStuck, cause: stuckMergeState, head: "head-43", state: "blocked", reason: "GitHub answers blocked for head-43"}
	for _, recipient := range []struct {
		name, task, parent string
		owner              claim.Agent
		noPlan             bool
	}{
		{name: "first sibling", task: "f1", parent: "f", owner: "sub-owner-f"},
		{name: "second sibling", task: "f2", parent: "f", owner: "sub-owner-f"},
		{name: "nested part", task: "f1a", parent: "f1", owner: "sub-owner-f1"},
		{name: "another parents part", task: "g1", parent: "g", owner: "sub-owner-g"},
		{name: "top-level task", task: "top"},
		{name: "default without plan rows", task: defaultTask, noPlan: true},
	} {
		t.Run(recipient.name, func(t *testing.T) {
			t.Parallel()
			for _, producer := range producers {
				// Only a line that merges holds the retro, and no part and no other task of the top
				// level here merges (holdBeforeRetro).
				if producer == "retro hold" && !recipient.noPlan {
					continue
				}
				t.Run(producer, func(t *testing.T) {
					pool := migratedPool(t)
					engine := stepEngine(nil)
					stepRoot(t, pool, phase.Implementing)
					// The owner step and the confirmed conflict stand the recipient at its owner's
					// acceptance, and the missing and the merged pull request at its implementer's
					// step, where no review round settles; every other producer acts on its review.
					accepting := producer == "owner step" || producer == "confirmed conflict"
					at, steps, last, place := phase.Reviewing, []string{"implementer:work", "reviewer:review"}, claim.Agent("reviewer-2"), stepPlace(2)
					if accepting {
						at, steps, last = phase.Accepting, []string{"implementer:work", "acceptance:owner"}, ""
					}
					if producer == "pull request missing" || producer == "pull request merged" {
						at, place = phase.Implementing, stepPlace(1)
					}
					issue := stepChild(t, pool, "LEGION-209", at, nil)
					agent := claim.Agent("reviewer")
					var to claim.Token
					if recipient.owner != "" {
						to = agentClaim(t, issue.Key, recipient.owner)
					}
					if !recipient.noPlan {
						// A part's owner comes from stored PartOf independently of its parent's place.
						tasks := []planTask{
							{id: "f", owner: "architect", state: record.TaskWaiting},
							{id: "g", owner: "planner", state: record.TaskWaiting},
							{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)},
						}
						for _, sibling := range []string{"f1", "f2"} {
							if sibling == recipient.task {
								continue
							}
							parent := planTask{id: sibling, partOf: "f", state: record.TaskWaiting}
							if sibling == recipient.parent {
								parent.owner = "architect"
							}
							tasks = append(tasks, parent)
						}
						agent = "reviewer-2"
						tasks = append(tasks, planTask{id: recipient.task, partOf: recipient.parent,
							steps: steps, agents: []claim.Agent{"implementer-2", last},
							state: record.TaskRunning, place: place})
						seedTasks(t, pool, issue.Key, issue.Generation, tasks...)
						// The role row belongs to a different running task. A claim's producer must
						// use the task of the step its claim works, not the first task or the role
						// row's task.
						seedPhase(t, pool, record.PhaseRow{Issue: issue.Key, Role: claim.RoleReviewer,
							Claim: agentClaim(t, issue.Key, "reviewer"), StepTask: "a", StepPlace: 2})
					} else {
						seedPhase(t, pool, record.PhaseRow{Issue: issue.Key, Role: claim.RoleReviewer,
							Claim: agentClaim(t, issue.Key, agent)})
					}
					onRecipient := func(act func(ctx context.Context, tx pgx.Tx, s TaskScope) error) {
						t.Helper()
						onTask(t, pool, engine, issue.Key, recipient.task, act)
					}
					// branch is the branch of the recipient's own pull request: its task's own,
					// and the issue's for the default task of a run with no plan rows.
					branch := func() string {
						t.Helper()
						if recipient.noPlan {
							return "legion/" + issue.Key
						}
						var assigned string
						seedRecord(t, pool, func(tx pgx.Tx) error {
							var err error
							assigned, err = record.NewStore().AssignTaskBranch(t.Context(), tx, issue.Key, issue.Generation, recipient.task)
							return err
						})
						return assigned
					}

					var wantNotices []record.Notice
					var wantController []string
					var wantTold []string
					switch producer {
					case "review cap":
						onRecipient(func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
							for range 3 {
								if err := engine.recordRound(ctx, tx, s.issue, s.walk, nil, nil); err != nil {
									return err
								}
							}
							return nil
						})
						wantNotices = []record.Notice{{Kind: "pr-blocked", Role: claim.RoleArchitect, To: to}}
					case "failed claim":
						fact := failedClaimOf(t, issue.Key, claim.RoleReviewer, agent)
						applyRefusingNothing(t, pool, engine, fact)
						if !recipient.noPlan {
							tasks := tasksOf(t, pool, engine, issue.Key)
							assertHeld(t, tasks, recipient.task, stepPlace(2), "")
							assertRuns(t, tasks, "a", stepPlace(2))
						}
						wantNotices = []record.Notice{
							{Kind: "held", Role: claim.RoleReviewer, Phase: phase.Reviewing, To: to},
							{Kind: "worker-died", Role: claim.RoleReviewer, Phase: phase.Reviewing, To: to},
						}
					case "lost session", "forgotten session":
						fact := intake.SessionLost{Issue: issue.Key, Role: claim.RoleReviewer, Claim: agentClaim(t, issue.Key, agent),
							Session: "earlier-session", Detail: "the recorded session is unavailable"}
						kind := record.NoticeKind("session-lost")
						if producer == "forgotten session" {
							fact.Cause, kind = supervise.SessionLossNotResumedByID, "session-forgotten"
						}
						applyRefusingNothing(t, pool, engine, fact)
						wantNotices = []record.Notice{{Kind: kind, Role: claim.RoleReviewer, Phase: phase.Reviewing, To: to}}
					case "owner step":
						onRecipient(func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
							step, ok := ownersAcceptance(s.walk, s.issue)
							if !ok {
								return fmt.Errorf("task %s of %s stands at no acceptance of its owner's", s.Task(), s.issue.Key)
							}
							return engine.tellOwner(ctx, tx, s.issue, step, 1, "Accept the work of "+s.Task()+".")
						})
						wantNotices = []record.Notice{{Kind: record.OwnerStepNotice, Role: "acceptance", Phase: phase.Accepting, To: to}}
					case "silent worker waiting":
						// The issue gave its slot back to wait on another issue, so its silent worker
						// is told of with no start row.
						if _, err := pool.Exec(t.Context(), "update issues set released_for_wait_at = $1 where key = $2", stepClock, issue.Key); err != nil {
							t.Fatalf("mark %s released for a wait: %v", issue.Key, err)
						}
						onRecipient(func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
							return engine.workerSilentWaiting(ctx, tx, s, intake.WorkerSilent{Issue: issue.Key, Role: claim.RoleReviewer,
								LastStep: stepClock.Add(-25 * time.Hour)}, stepClock)
						})
						wantNotices = []record.Notice{{Kind: workerSilentNotice, Role: claim.RoleReviewer, Phase: phase.Reviewing, To: to}}
					case "silent worker":
						onRecipient(func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
							return engine.repairSilence(ctx, tx, s, s.issue, record.RoleRun{Claim: &record.RoleClaim{}},
								record.PhaseRow{Issue: issue.Key, Role: claim.RoleReviewer},
								intake.WorkerSilent{Issue: issue.Key, Role: claim.RoleReviewer, LastStep: stepClock.Add(-2 * time.Hour)}, stepClock)
						})
						wantNotices = []record.Notice{{Kind: workerSilentNotice, Role: claim.RoleReviewer, Phase: phase.Reviewing, To: to}}
					case "background stalled":
						onRecipient(func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
							return engine.tellBackgroundStalled(ctx, tx, s, intake.WorkerBackgroundStalled{Issue: issue.Key, Role: claim.RoleReviewer,
								ReportedAt: stepClock.Add(-5 * time.Hour), Kinds: []string{"async-job"}}, stepClock)
						})
						wantNotices = []record.Notice{{Kind: record.WorkerBackgroundStalledNotice, Role: claim.RoleReviewer, Phase: phase.Reviewing, To: to}}
					case "review stuck":
						onRecipient(func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
							return engine.tellStuckReview(ctx, tx, s.issue, stuck, "the reviewer")
						})
						wantNotices = []record.Notice{{Kind: "review-stuck", Role: claim.RoleReviewer, Phase: phase.Reviewing, To: to}}
					case "review stuck at its merge state":
						onRecipient(func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
							row, err := engine.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
							if err != nil {
								return err
							}
							// The round the reviewer approved, whose stuck merge state is told.
							row.Decision = &record.ReviewDecision{State: "approved", Head: stuck.head}
							return engine.tellStuckMergeState(ctx, tx, s.issue, row, stuck, "the reviewer")
						})
						wantNotices = []record.Notice{{Kind: "review-stuck", Role: claim.RoleReviewer, Phase: phase.Reviewing, To: to}}
					case "phase move":
						// The part of a move that tells its notice, with no role to start.
						onRecipient(func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
							return engine.startMove(ctx, tx, s, nil, moveStart{into: s.issue.Phase, skipsMergeForward: true,
								notice: record.Notice{Kind: "phase-finished", Role: claim.RoleImplementer, Phase: phase.Implementing}})
						})
						wantNotices = []record.Notice{{Kind: "phase-finished", Role: claim.RoleImplementer, Phase: phase.Implementing, To: to}}
					case "retro hold":
						onRecipient(func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
							return engine.holdBeforeRetro(ctx, tx, s, TriggerReviewApproved, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro},
								record.PhaseRow{}, nil, "", acceptanceHold{code: signOffChildOpen, names: "LEGION-210"}, claim.RoleReviewer)
						})
						wantNotices = []record.Notice{
							{Kind: "phase-finished", Role: claim.RoleReviewer, Phase: phase.Reviewing, To: to},
							{Kind: "retro-held", Role: phase.RoleFor(phase.Retro), Phase: phase.Retro},
						}
					case "worker died off its phase":
						// The implementer's failure of the claim whose agent runs the recipient's
						// step, as a keyed agent's claim runs a step of another role: the
						// implementer does not work the phase, so nothing is held.
						failed := failedClaim(issue.Key, claim.RoleImplementer)
						failed.Claim = agentClaim(t, issue.Key, "reviewer-2")
						applyRefusingNothing(t, pool, engine, failed)
						wantNotices = []record.Notice{{Kind: "worker-died", Role: claim.RoleImplementer, Phase: phase.Reviewing, To: to}}
					case "worker died on another claim":
						// The recipient's reviewer step is worked by another claim than the one
						// that failed, which its own row names, so nothing is held.
						if !recipient.noPlan {
							seedPhase(t, pool, record.PhaseRow{Issue: issue.Key, Role: claim.RoleReviewer,
								Claim: agentClaim(t, issue.Key, "reviewer-3"), StepTask: recipient.task, StepPlace: 2})
						}
						applyRefusingNothing(t, pool, engine, failedClaimOf(t, issue.Key, claim.RoleReviewer, "reviewer-2"))
						wantNotices = []record.Notice{{Kind: "worker-died", Role: claim.RoleReviewer, Phase: phase.Reviewing, To: to}}
					case "escalated hold":
						applyRefusingNothing(t, pool, engine, failedClaimOf(t, issue.Key, claim.RoleReviewer, agent))
						held := recipient.task
						if recipient.noPlan {
							held = ""
						}
						applyRefusingNothing(t, pool, engine, intake.RetryOrEscalate{Issue: issue.Key, Decision: intake.EscalateDecision,
							Task: held, Reason: "the reviewer keeps failing"})
						wantNotices = []record.Notice{
							{Kind: "held", Role: claim.RoleReviewer, Phase: phase.Reviewing, To: to},
							{Kind: "worker-died", Role: claim.RoleReviewer, Phase: phase.Reviewing, To: to},
							{Kind: "held", Phase: phase.Reviewing, To: to},
						}
						wantController = []string{"held"}
					case "checks red":
						seedChildPR(t, pool, record.PullRequestOpen)
						onRecipient(func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
							pr := &record.PullRequest{State: record.PullRequestOpen, Issue: issue.Key, Repo: "sjawhar/legion", Number: 43,
								Branch: "legion/LEGION-209", Base: "main", HeadSHA: "head-43", Failing: []string{}}
							return engine.mergeForward(ctx, tx, s, pr, record.ConflictRequiresCurrent, nil)
						})
						wantNotices = []record.Notice{{Kind: "checks-red", Role: claim.RoleArchitect, Phase: phase.Reviewing, To: to}}
					case "claim write refused":
						applyRefusingNothing(t, pool, engine, intake.ClaimWriteRefused{Issue: issue.Key, Role: claim.RoleReviewer,
							Claim: agentClaim(t, issue.Key, agent), Tree: "LEGION-208", Store: "PutClaim", Stored: supervise.StateReady,
							Refused: supervise.StateIdle, Generation: issue.Generation, SQLState: "23514", Constraint: "claims_role_check"})
						wantNotices = []record.Notice{{Kind: record.ClaimWriteRefusedNotice, Role: claim.RoleReviewer, To: to}}
						wantController = []string{string(record.ClaimWriteRefusedNotice)}
					case "confirmed conflict":
						pr := record.PullRequest{State: record.PullRequestOpen, Issue: issue.Key, Repo: "sjawhar/legion", Number: 43,
							Branch: "legion/LEGION-209", Base: "main", HeadSHA: "head-43", ConflictingHead: "head-43", Failing: []string{}}
						seedPR(t, pool, pr)
						onRecipient(func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
							return engine.tellConfirmedConflict(ctx, tx, s, &pr)
						})
						told := string(to)
						if told == "" {
							told = treeRoleToken(t, "LEGION-208", claim.RoleArchitect)
						}
						wantTold = []string{told}
					case "pull request merged":
						// The merge of the recipient's pull request while its task implements: no
						// merge of the issue, which merging takes, so its owner is told.
						seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: issue.Key, Repo: "sjawhar/legion", Number: 43,
							Branch: branch(), Base: "main", HeadSHA: "head-43", Failing: []string{}})
						applyRefusingNothing(t, pool, engine, intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43",
							HeadSHA: "head-43", Base: "main", MergedAt: stepClock})
						wantNotices = []record.Notice{{Kind: "pr-merged", Role: claim.RoleArchitect, To: to}}
					case "pull request closed":
						seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: issue.Key, Repo: "sjawhar/legion", Number: 43,
							Branch: branch(), Base: "main", HeadSHA: "head-43", Failing: []string{}})
						applyRefusingNothing(t, pool, engine, intake.PullRequestClosed{Repo: "sjawhar/legion", Number: 43, HeadSHA: "head-43",
							UpdatedAt: stepClock})
						wantNotices = []record.Notice{{Kind: "pr-closed-unmerged", Role: claim.RoleArchitect, To: to}}
					case "pull request missing":
						// The recipient's implementer completed at commit-1 on its task's own step,
						// and no pull request is recorded on its branch.
						row := record.PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, Claim: agentClaim(t, issue.Key, "implementer-2"),
							HandoffCommit: "commit-1", CompletedAt: stepClock}
						if !recipient.noPlan {
							row.StepTask, row.StepPlace = recipient.task, 1
						}
						seedPhase(t, pool, row)
						applyRefusingNothing(t, pool, engine, intake.PullRequestMissing{Issue: issue.Key, Repo: "sjawhar/legion", Branch: branch(),
							HandoffCommit: "commit-1"})
						wantNotices = []record.Notice{{Kind: "pull-request-missing", Role: claim.RoleArchitect, To: to}}
					case "pull request at another head":
						onRecipient(func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
							return engine.tellPullRequestAtAnotherHead(ctx, tx, s.issue,
								record.PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, HandoffCommit: "commit-1"},
								record.PullRequest{State: record.PullRequestOpen, Issue: issue.Key, Repo: "sjawhar/legion", Number: 43,
									Branch: "legion/LEGION-209", HeadSHA: "head-43"})
						})
						wantNotices = []record.Notice{{Kind: "pull-request-missing", Role: claim.RoleArchitect, To: to}}
					case "base merged":
						// The recipient's pull request is based on the branch of LEGION-300's,
						// which merged.
						seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: issue.Key, Repo: "sjawhar/legion", Number: 43,
							Branch: branch(), Base: "legion/LEGION-300", HeadSHA: "head-43", Failing: []string{}})
						onRecipient(func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
							return engine.tellBaseMerged(ctx, tx, record.PullRequest{State: record.PullRequestMerged, Issue: "LEGION-300",
								Repo: "sjawhar/legion", Number: 50, Branch: "legion/LEGION-300", MergeSHA: "merge-50"})
						})
						wantNotices = []record.Notice{{Kind: record.BaseMergedNotice, Role: claim.RoleArchitect, To: to}}
					}

					gotNotices := issueNotices(t, pool, issue.Key)
					if len(gotNotices) != len(wantNotices) {
						t.Errorf("queued %d notices, want %d", len(gotNotices), len(wantNotices))
					}
					for i, want := range wantNotices {
						if i >= len(gotNotices) {
							break
						}
						got := gotNotices[i]
						if got.Kind != want.Kind || got.Role != want.Role || got.Phase != want.Phase || got.To != want.To {
							t.Errorf("notice %d routes kind=%s role=%s phase=%s To=%q, want kind=%s role=%s phase=%s To=%q for task %s",
								i, got.Kind, got.Role, got.Phase, got.To, want.Kind, want.Role, want.Phase, want.To, recipient.task)
						}
					}
					if got := controllerNoticesOn(t, pool, issue.Key); !slices.Equal(got, wantController) {
						t.Errorf("the controller received %v, want %v", got, wantController)
					}
					for _, row := range issueOutboxOf(t, pool, issue.Key, string(record.OutboxKindControllerNotice)) {
						if strings.Contains(string(row.payload), `"to"`) {
							t.Errorf("the controller's copy %s names a claim, want none", row.payload)
						}
					}
					if producer == "confirmed conflict" {
						told := outboxStrings(t, pool, `select payload->>'role' from outbox where kind = 'role_message' and issue = $1 order by id`, issue.Key)
						if !slices.Equal(told, wantTold) {
							t.Errorf("the confirmed conflict of task %s was told to %v, want %v", recipient.task, told, wantTold)
						}
					}
				})
			}
		})
	}

	t.Run("owner read errors propagate", func(t *testing.T) {
		readErr := errors.New("cannot read the task owner plan")
		for _, missing := range []bool{false, true} {
			t.Run(fmt.Sprintf("missing task %t", missing), func(t *testing.T) {
				pool := migratedPool(t)
				engine := stepEngine(nil)
				issue := stepRoot(t, pool, phase.Reviewing)
				seedTasks(t, pool, issue.Key, issue.Generation,
					planTask{id: "f1", partOf: "f", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"},
						state: record.TaskRunning, place: stepPlace(2)})
				var scope TaskScope
				onTask(t, pool, engine, issue.Key, "f1", func(_ context.Context, _ pgx.Tx, s TaskScope) error {
					scope = s
					return nil
				})
				failed := &noticeOwnerPlanStore{Store: engine.store, err: readErr}
				if missing {
					failed.err = nil
					failed.plan = &record.StoredPlan{Version: record.PlanVersion{Issue: issue.Key, Generation: issue.Generation}, Tasks: []record.PlanTask{{Task: "another"}}}
				}
				engine.store, engine.cfg.ReviewRoundCap = failed, 1
				err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
					return engine.recordRound(ctx, tx, scope.issue, scope.walk, nil, nil)
				})
				if missing {
					if err == nil || !strings.Contains(err.Error(), "task f1") || !strings.Contains(err.Error(), "no such task") {
						t.Errorf("the cap with a missing task returned %v, want the missing-task error", err)
					}
				} else if !errors.Is(err, readErr) {
					t.Errorf("the cap returned %v, want the plan-read error %v", err, readErr)
				}
				if got := issueOutboxOf(t, pool, issue.Key, string(record.OutboxKindNotice)); len(got) != 0 {
					t.Errorf("the failed owner read queued %d notices, want the whole transaction rolled back", len(got))
				}
				if got := messageBodies(t, pool); len(got) != 0 {
					t.Errorf("the failed owner read posted %q, want no issue message", got)
				}
			})
		}
	})
}

// The readers of an owner's acceptance read the owner of each task whose acceptance the issue
// stands in, the claim the start of that step names (startAgent): a part's is its task's
// sub-owner, and a task of the top level's is the issue's own architect. The release of the pod
// arms the backstop of each such owner (AcceptanceOwners, which the daemon's armOwnerBackstop
// reads), and the failure of the issue's own architect while a part alone stands at its acceptance
// starts no architect (restartFailedOwner answers ownerElsewhere), since that architect owns no
// acceptance there, where at a task of the top level it starts the architect again at once. Where
// the part f1 and the task top of the top level stand at their acceptances at once, the release
// reads both owners, f's sub-owner first, as f1 sorts first, and the architect's failure starts it
// again for top's acceptance.
//
// The controls: each reader reading the issue's own architect (record.OwnerClaim of no one task)
// answers the architect for the part, and the failure queues the architect's start at the part's
// acceptance, and the part's rows fail; each reader reading the first task in task id order that
// stands at accepting (standingScopeOn) answers f's sub-owner alone for the row of both, and the
// failure starts no architect, and that row fails.
func TestTheReadersOfAnAcceptanceReadTheOwnerOfItsTask(t *testing.T) {
	t.Parallel()
	// atAcceptance is task id, a part of parent ("" for a task of the top level), at its step
	// `acceptance:owner`, its implementer named agent.
	atAcceptance := func(id, parent string, agent claim.Agent) planTask {
		return planTask{id: id, partOf: parent, steps: []string{"implementer:work", "acceptance:owner"},
			agents: []claim.Agent{agent, ""}, state: record.TaskRunning, place: stepPlace(2)}
	}
	for _, tc := range []struct {
		name    string
		tasks   []planTask
		owners  []claim.Agent
		restart ownerRestart
	}{
		{name: "a part", tasks: []planTask{atAcceptance("f1", "f", "implementer")}, owners: []claim.Agent{"sub-owner-f"}, restart: ownerElsewhere},
		{name: "a task of the top level", tasks: []planTask{atAcceptance("top", "", "implementer")}, owners: []claim.Agent{claim.Agent(claim.RoleArchitect)},
			restart: ownerRestarted},
		{name: "a part and a task of the top level at once", tasks: []planTask{atAcceptance("f1", "f", "implementer"), atAcceptance("top", "", "implementer-2")},
			owners: []claim.Agent{"sub-owner-f", claim.Agent(claim.RoleArchitect)}, restart: ownerRestarted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := stepEngine(nil)
			stepRoot(t, pool, phase.Implementing)
			issue := stepChild(t, pool, "LEGION-209", phase.Accepting, nil)
			seedTasks(t, pool, issue.Key, issue.Generation, append([]planTask{{id: "f", owner: "architect", state: record.TaskWaiting}}, tc.tasks...)...)
			var want []claim.Token
			for _, owner := range tc.owners {
				if owner == claim.Agent(claim.RoleArchitect) {
					want = append(want, claim.Token(treeRoleToken(t, issue.Key, claim.RoleArchitect)))
				} else {
					want = append(want, agentClaim(t, issue.Key, owner))
				}
			}
			var restart ownerRestart
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				stored, err := engine.store.Issue(ctx, tx, issue.Key)
				if err != nil || stored == nil {
					return fmt.Errorf("read %s: %v", issue.Key, err)
				}
				owners, err := AcceptanceOwners(ctx, engine.store, tx, *stored)
				if err != nil {
					return err
				}
				if !slices.Equal(owners, want) {
					t.Errorf("the owners of the acceptances of %s = %q, want %q", issue.Key, owners, want)
				}
				restart, err = engine.restartFailedOwner(ctx, tx, *stored)
				return err
			})
			wantStarts := 0
			if tc.restart == ownerRestarted {
				wantStarts = 1
			}
			if starts := roleStartsOf(t, pool, issue.Key, claim.RoleArchitect); restart != tc.restart || len(starts) != wantStarts {
				t.Errorf("the restart of the failed architect of %s = %d with the architect starts %+v, want %d with %d",
					issue.Key, restart, starts, tc.restart, wantStarts)
			}
		})
	}
}

// The held notice admission tells a carried root at its promotion (HeldNotice, which admit's
// startMidPhaseMembers enqueues as it answers) reports the root's own hold, the one its standing
// takes from its tasks (standingOfTasks: the held task whose hold is from the first phase in
// today's order), and names the owner of that task, read once with the role (heldStep): a part f1
// of task f held alone names f's sub-owner; a held task of the top level, and a run with no plan
// rows, name none, so the notice goes to the root's own architect by the walk; and f1 held from
// testing beside top held from implementing reports top's hold, from implementing with the
// implementer, and names none, since top is the root's architect's. The test calls HeldNotice
// itself and runs no admission. Its controls: a HeldNotice that names no claim fails the row of f1
// alone, and a To read from the first held task in task id order names f1's sub-owner for top's
// hold and fails the row of both.
func TestACarriedRootsHoldIsToldToTheOwnerOfItsHeldTask(t *testing.T) {
	t.Parallel()
	// heldAt is task id, a part of parent ("" for a task of the top level), held at its one step,
	// role's.
	heldAt := func(id, parent string, role claim.Role) planTask {
		return planTask{id: id, partOf: parent, steps: []string{string(role)}, agents: []claim.Agent{claim.Agent(role)},
			state: record.TaskHeld, place: stepPlace(1)}
	}
	for _, tc := range []struct {
		name  string
		tasks []planTask
		from  phase.Phase
		role  claim.Role
		want  claim.Token
	}{
		{name: "a held part", tasks: []planTask{heldAt("f1", "f", claim.RoleTester)}, from: phase.Testing, role: claim.RoleTester,
			want: "legion-legion-legion-208-sub-owner-f"},
		{name: "a held task of the top level", tasks: []planTask{heldAt("top", "", claim.RoleTester)}, from: phase.Testing, role: claim.RoleTester},
		{name: "a held part beside a task of the top level held from an earlier phase",
			tasks: []planTask{heldAt("f1", "f", claim.RoleTester), heldAt("top", "", claim.RoleImplementer)}, from: phase.Implementing,
			role: claim.RoleImplementer},
		{name: "a run with no plan rows", from: phase.Testing, role: claim.RoleTester},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := stepEngine(nil)
			root := record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
				Project: "LEGION", Title: "root", Phase: phase.Held, Hold: &record.Hold{From: tc.from, Reason: record.HoldEscalated},
				Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
			seedIssue(t, pool, root)
			seedTreeLifecycle(t, pool, root.Key)
			if tc.tasks != nil {
				seedTasks(t, pool, root.Key, root.Generation, append([]planTask{{id: "f", owner: "architect", state: record.TaskWaiting}}, tc.tasks...)...)
			}
			want := record.Notice{Kind: "held", Role: tc.role, Phase: tc.from, Reason: string(record.HoldEscalated), To: tc.want}
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				stored, err := engine.store.Issue(ctx, tx, root.Key)
				if err != nil || stored == nil {
					return fmt.Errorf("read %s: %v", root.Key, err)
				}
				got, err := HeldNotice(ctx, engine.store, tx, *stored)
				if err != nil {
					return err
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("the carried root's held notice = %+v, want %+v", got, want)
				}
				return nil
			})
		})
	}
}

// issueNotices is each notice the outbox of key holds, in the order written.
func issueNotices(t *testing.T, pool *pgxpool.Pool, key string) []record.Notice {
	t.Helper()
	var notices []record.Notice
	for _, row := range issueOutboxOf(t, pool, key, string(record.OutboxKindNotice)) {
		payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Issue: key, Kind: record.OutboxKindNotice, Payload: row.payload})
		if err != nil {
			t.Fatal(err)
		}
		notices = append(notices, payload.(record.Notice))
	}
	return notices
}

// noticeOwnerPlanStore fails only the owner lookup of a producer whose scope was already read.
// Counts and outbox writes still use PostgreSQL, so a returned error must roll them back together.
type noticeOwnerPlanStore struct {
	record.Store
	plan *record.StoredPlan
	err  error
}

func (s *noticeOwnerPlanStore) Plan(context.Context, pgx.Tx, string, uint64) (*record.StoredPlan, error) {
	return s.plan, s.err
}

// testerAlone is task id, a part of parent ("" for a task of the top level), running its one step,
// the tester's: no step before it can take back the work of a failed test (returnTarget).
func testerAlone(id, parent string) planTask {
	return planTask{id: id, partOf: parent, steps: []string{"tester"}, agents: []claim.Agent{"tester"},
		state: record.TaskRunning, place: stepPlace(1)}
}

// assertOneNotice fails unless want is the one notice key's outbox holds, and the controller has
// no copy of it.
func assertOneNotice(t *testing.T, pool *pgxpool.Pool, key string, want record.Notice) {
	t.Helper()
	if got := issueNotices(t, pool, key); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Errorf("the notices of %s = %+v, want the one %+v", key, got, want)
	}
	if got := controllerNoticesOn(t, pool, key); len(got) != 0 {
		t.Errorf("the controller received %v, want no copy of the task-stopped notice", got)
	}
}

// stoppedPartRecipients is each task the stop tests stop, with the sub-owner whose claim the
// task-stopped notice names: siblings share their parent's sub-owner, a nested part reaches its
// immediate parent's, a part of another task that task's alone, and a task of the top level, the
// task default among them, names none.
var stoppedPartRecipients = []struct {
	name, task, parent string
	owner              claim.Agent
}{
	{name: "first sibling", task: "f1", parent: "f", owner: "sub-owner-f"},
	{name: "second sibling", task: "f2", parent: "f", owner: "sub-owner-f"},
	{name: "nested part", task: "f1a", parent: "f1", owner: "sub-owner-f1"},
	{name: "another parents part", task: "g1", parent: "g", owner: "sub-owner-g"},
	{name: "top-level task", task: "top"},
	{name: "default task", task: defaultTask},
}

// seedStoppedPartPlan writes the plan of issue the stop tests stop recipient in: tasks f and g with
// sub-owners, a's step 2 running beside it, so the stop holds no issue, the sibling parts of f that
// are not the recipient, and the recipient running its tester alone (testerAlone).
func seedStoppedPartPlan(t *testing.T, pool *pgxpool.Pool, issue record.Issue, task, parent string) {
	t.Helper()
	tasks := []planTask{
		{id: "f", owner: "architect", state: record.TaskWaiting},
		{id: "g", owner: "planner", state: record.TaskWaiting},
		{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)},
	}
	for _, sibling := range []string{"f1", "f2"} {
		if sibling == task {
			continue
		}
		part := planTask{id: sibling, partOf: "f", state: record.TaskWaiting}
		if sibling == parent {
			part.owner = "architect"
		}
		tasks = append(tasks, part)
	}
	seedTasks(t, pool, issue.Key, issue.Generation, append(tasks, testerAlone(task, parent))...)
}

// The task-stopped notice of a stopped part goes to its task's sub-owner, from each of the two
// stops that write it: the owner's stop_task, and a failed step with no earlier step of the type
// implementation to take its work back (stopUnreturned). The owner is read after the stop, from
// the task's stored row, which the stop has written stopped: the issue's running steps
// (record.Issue.Running) then hold none of the task. Siblings share their parent's sub-owner, a
// nested part reaches its immediate parent's sub-owner, and a part of another task reaches that
// task's sub-owner alone. A task of the top level, the task default among them, leaves To empty
// for the delivery-time owner walk, and so does the stop of a run with no plan rows before its
// first step, the one stop such a run takes. Each notice keeps its kind, role, phase, reason and
// caller (StoppedBy), the stopped task's row keeps its reason, each other task goes on, and the
// controller receives no copy. A failed read of the owner, or a plan that no longer holds the
// task, fails the stop, and the stop and its notice roll back together.
//
// The fault it catches is a stopped part told to the issue's architect, or an owner read that
// fails and leaves the stop written. Its control is both stops calling notice directly: each
// part's To is empty, and each stop whose owner read fails commits.
func TestStoppedPartNoticesReachItsStoredOwner(t *testing.T) {
	t.Parallel()
	producers := []struct {
		name string
		// stop stops task of issue, failing the test where the stop fails, and answers the reason
		// the task's row keeps and the notice the stop writes, its To left empty.
		stop func(t *testing.T, pool *pgxpool.Pool, engine *Engine, issue record.Issue, task string) (string, record.Notice)
		// attempt makes the same stop in a transaction of its own and answers its error.
		attempt func(t *testing.T, pool *pgxpool.Pool, engine *Engine, issue record.Issue, task string) error
	}{
		{
			name: "the owner's stop",
			stop: func(t *testing.T, pool *pgxpool.Pool, engine *Engine, issue record.Issue, task string) (string, record.Notice) {
				t.Helper()
				fact := ownersStop(t, issue, task)
				mustTake(t, "the owner's stop of task "+task, applyFacts(t, pool, engine)("stop-"+task, fact))
				why := fmt.Sprintf("task %s of %s was stopped by its owner", task, issue.Key)
				return why, record.Notice{Kind: "task-stopped", Role: claim.RoleTester, Phase: phase.Testing, StoppedBy: fact.By,
					Reason: why + ", the architect " + string(fact.By)}
			},
			attempt: func(t *testing.T, pool *pgxpool.Pool, engine *Engine, issue record.Issue, task string) error {
				_, err := intake.ApplyFact(t.Context(), pool, "api", "stop-"+task, ownersStop(t, issue, task), engine, admissionStub{})
				return err
			},
		},
		{
			name: "a failed step with no implementation before it",
			stop: func(t *testing.T, pool *pgxpool.Pool, engine *Engine, issue record.Issue, task string) (string, record.Notice) {
				t.Helper()
				taskMoves(t, pool, engine, issue.Key, task, TriggerTesterFailed, "")
				why := "step 1 (tester) failed and no earlier step of the type implementation can take the work"
				return why, record.Notice{Kind: "task-stopped", Role: claim.RoleTester, Phase: phase.Testing,
					Reason: fmt.Sprintf("task %s of %s was stopped: %s", task, issue.Key, why)}
			},
			attempt: func(t *testing.T, pool *pgxpool.Pool, engine *Engine, issue record.Issue, task string) error {
				return onTaskAttempt(t, pool, engine, issue.Key, task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
					return engine.transition(ctx, tx, s, TriggerTesterFailed, record.TaskPlace{}, record.PhaseRow{}, nil, "")
				})
			},
		},
	}

	for _, recipient := range stoppedPartRecipients {
		t.Run(recipient.name, func(t *testing.T) {
			for _, producer := range producers {
				t.Run(producer.name, func(t *testing.T) {
					pool := migratedPool(t)
					engine := stepEngine(nil)
					stepRoot(t, pool, phase.Implementing)
					issue := stepChild(t, pool, "LEGION-209", phase.Testing, nil)
					seedStoppedPartPlan(t, pool, issue, recipient.task, recipient.parent)

					why, want := producer.stop(t, pool, engine, issue, recipient.task)

					after := tasksOf(t, pool, engine, issue.Key)
					assertTask(t, after, recipient.task, record.TaskStopped, stepPlace(1))
					if got := after[recipient.task].StoppedReason; got != why {
						t.Errorf("task %s is stopped for %q, want %q", recipient.task, got, why)
					}
					assertRuns(t, after, "a", stepPlace(2))
					// The stopped task runs no step, so only its stored row names its owner.
					running := issueOf(t, pool, engine, issue.Key).Running
					if slices.ContainsFunc(running, func(step record.RunningStep) bool { return step.Task == recipient.task }) {
						t.Errorf("the running steps of %s after the stop = %+v, want none of the stopped task %s", issue.Key, running, recipient.task)
					}
					if recipient.owner != "" {
						want.To = agentClaim(t, issue.Key, recipient.owner)
					}
					assertOneNotice(t, pool, issue.Key, want)
				})
			}
		})
	}

	// A run with no plan rows takes a stop only before its first step: the stop settles the plan
	// that step would walk, here the project's default steps, and stops their task default, whose
	// owner is the architect the issue's notices reach. The notice names admitted and that
	// architect's role, as every stop before a first step does.
	t.Run("default without plan rows", func(t *testing.T) {
		pool := migratedPool(t)
		engine := stepEngine(nil)
		stepRoot(t, pool, phase.Implementing)
		issue := stepChild(t, pool, "LEGION-209", phase.Admitted, nil)
		fact := ownersStop(t, issue, defaultTask)
		mustTake(t, "the owner's stop of task default", applyFacts(t, pool, engine)("stop-default", fact))

		why := fmt.Sprintf("task %s of %s was stopped by its owner", defaultTask, issue.Key)
		after := tasksOf(t, pool, engine, issue.Key)
		assertTask(t, after, defaultTask, record.TaskStopped, record.TaskPlace{})
		if got := after[defaultTask].StoppedReason; got != why {
			t.Errorf("task default is stopped for %q, want %q", got, why)
		}
		held := issueOf(t, pool, engine, issue.Key)
		if held.Phase != phase.Held || held.Hold == nil || held.Hold.From != phase.Admitted || !record.HeldFor(held, record.HoldTaskStopped) {
			t.Errorf("%s after the stop stands in %s with hold %+v, want held from admitted for its stopped task", issue.Key, held.Phase, held.Hold)
		}
		assertOneNotice(t, pool, issue.Key, record.Notice{Kind: "task-stopped", Role: claim.RoleArchitect, Phase: phase.Admitted, StoppedBy: fact.By,
			Reason: why + ", the architect " + string(fact.By)})
	})

	// f1 is the one task that runs, so its stop holds the issue. The owner read between that hold
	// and the stop's notice reads the plan through stoppedOwnerPlanStore.
	t.Run("a failed owner read rolls the stop back with its notice", func(t *testing.T) {
		for _, producer := range producers {
			assertStopRollsBackOnAFailedOwnerRead(t, producer.name, producer.attempt)
		}
	})
}

// The task-stopped notice of a task stopped for a role the deployment no longer defines goes to
// the stopped task's owner, from each of the two writers of that stop: the stop of the task at its
// lost step (stopLostRole), and the stop a person's todo keeps on a root held for that task
// (keepLostStop). The owner is read after the stop, from the task's stored row (noticeOwner):
// siblings share their parent's sub-owner, a nested part reaches its immediate parent's, a part of
// another task that task's alone, and a task of the top level, the task default among them, leaves
// To empty for the delivery-time owner walk. Each notice keeps the kind, the lost role, the place
// the copy stands at and the reason that names the step and the role, the stopped task's row keeps
// that reason, each other task goes on, and the controller receives no copy. A failed read of the
// owner, or a plan that no longer holds the task, fails the stop, and the stop, the status write a
// kept stop queues and the notice roll back together.
//
// The fault it catches is a part stopped for its lost role told to the issue's architect, or an
// owner read that fails and leaves the stop written. Its control is both writers calling notice
// directly: each part's To is empty, and each stop whose owner read fails commits.
func TestLostRoleStopNoticesReachTheStoppedTasksOwner(t *testing.T) {
	t.Parallel()
	const why = "step 1 names the role tester, which the deployment no longer defines"
	producers := []struct {
		name string
		stop func(ctx context.Context, tx pgx.Tx, engine *Engine, s TaskScope) error
	}{
		{name: "the stop at the lost step", stop: func(ctx context.Context, tx pgx.Tx, engine *Engine, s TaskScope) error {
			return engine.stopLostRole(ctx, tx, s, stepPlace(1), stepStopped)
		}},
		{name: "the stop a todo keeps", stop: func(ctx context.Context, tx pgx.Tx, engine *Engine, s TaskScope) error {
			return engine.keepLostStop(ctx, tx, s, stepPlace(1), personsTodo(s.issue.Key))
		}},
	}

	for _, recipient := range stoppedPartRecipients {
		t.Run(recipient.name, func(t *testing.T) {
			for _, producer := range producers {
				t.Run(producer.name, func(t *testing.T) {
					pool := migratedPool(t)
					engine := stepEngine(nil)
					stepRoot(t, pool, phase.Implementing)
					issue := stepChild(t, pool, "LEGION-209", phase.Testing, nil)
					seedStoppedPartPlan(t, pool, issue, recipient.task, recipient.parent)

					var standing phase.Phase
					onTask(t, pool, engine, issue.Key, recipient.task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
						standing = record.StandsAt(s.issue)
						return producer.stop(ctx, tx, engine, s)
					})

					after := tasksOf(t, pool, engine, issue.Key)
					if got := after[recipient.task]; got.State != record.TaskStopped || got.StoppedReason != why {
						t.Errorf("task %s after the stop = %s with %q, want stopped with %q", recipient.task, got.State, got.StoppedReason, why)
					}
					assertRuns(t, after, "a", stepPlace(2))
					want := record.Notice{Kind: "task-stopped", Role: claim.RoleTester, Phase: standing,
						Reason: fmt.Sprintf("task %s of %s was stopped: %s", recipient.task, issue.Key, why)}
					if recipient.owner != "" {
						want.To = agentClaim(t, issue.Key, recipient.owner)
					}
					assertOneNotice(t, pool, issue.Key, want)
				})
			}
		})
	}

	// f1 is the one task that runs, so its stop holds the issue. The owner read between that hold
	// and the stop's notice reads the plan through stoppedOwnerPlanStore.
	t.Run("a failed owner read rolls the stop back with its notice", func(t *testing.T) {
		for _, producer := range producers {
			assertStopRollsBackOnAFailedOwnerRead(t, producer.name, func(t *testing.T, pool *pgxpool.Pool, engine *Engine, issue record.Issue, task string) error {
				return onTaskAttempt(t, pool, engine, issue.Key, task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
					return producer.stop(ctx, tx, engine, s)
				})
			})
		}
	})
}

// onTaskAttempt runs act as onTask does, in one transaction of its own that opens and settles a
// fact, on the scope of task of key, and answers act's error, or the transaction's, rather than
// failing the test on it.
func onTaskAttempt(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, task string, act func(ctx context.Context, tx pgx.Tx, s TaskScope) error) error {
	t.Helper()
	return store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		ctx = engine.OpenFact(ctx)
		stored, err := engine.store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		s, err := engine.scopeOf(ctx, tx, *stored, task)
		if err != nil {
			return err
		}
		if err := act(ctx, tx, s); err != nil {
			return err
		}
		return engine.SettleFact(ctx, tx)
	})
}

// assertStopRollsBackOnAFailedOwnerRead seeds LEGION-209 in testing with task f, which names a
// sub-owner, and its part f1 running its tester alone, the one task that runs, and makes the stop
// attempt names of f1 while the owner read of its notice fails (stoppedOwnerPlanStore): with an
// error of the read, and with a plan that holds no f1. Each attempt fails, the first with the
// read's error and the second naming f1 as no task of the plan, and leaves the issue in testing
// with no hold, no notice, no step stop and f1 running at its step.
func assertStopRollsBackOnAFailedOwnerRead(t *testing.T, name string, attempt func(t *testing.T, pool *pgxpool.Pool, engine *Engine, issue record.Issue, task string) error) {
	t.Helper()
	readErr := errors.New("cannot read the stopped task's owner")
	for _, missing := range []bool{false, true} {
		t.Run(fmt.Sprintf("%s, missing task %t", name, missing), func(t *testing.T) {
			pool := migratedPool(t)
			engine := stepEngine(nil)
			stepRoot(t, pool, phase.Implementing)
			issue := stepChild(t, pool, "LEGION-209", phase.Testing, nil)
			seedTasks(t, pool, issue.Key, issue.Generation, planTask{id: "f", owner: "architect", state: record.TaskWaiting}, testerAlone("f1", "f"))
			bootBefore(t, pool, engine)
			failed := &stoppedOwnerPlanStore{noticeOwnerPlanStore: noticeOwnerPlanStore{Store: engine.store, err: readErr}}
			if missing {
				failed.err = nil
				failed.plan = &record.StoredPlan{Version: record.PlanVersion{Issue: issue.Key, Generation: issue.Generation}, Tasks: []record.PlanTask{{Task: "another"}}}
			}
			engine.store = failed
			err := attempt(t, pool, engine, issue, "f1")
			engine.store = failed.Store

			if missing {
				if err == nil || !strings.Contains(err.Error(), "task f1") || !strings.Contains(err.Error(), "no such task") {
					t.Errorf("the stop with a missing task returned %v, want the missing-task error", err)
				}
			} else if !errors.Is(err, readErr) {
				t.Errorf("the stop returned %v, want the owner-read error %v", err, readErr)
			}
			if now := issueOf(t, pool, engine, issue.Key); now.Phase != phase.Testing || now.Hold != nil {
				t.Errorf("%s after the failed owner read stands in %s with hold %+v, want testing with no hold", issue.Key, now.Phase, now.Hold)
			}
			if got := issueOutboxOf(t, pool, issue.Key, string(record.OutboxKindNotice)); len(got) != 0 {
				t.Errorf("the failed owner read queued %d notices, want the stop and its notice rolled back together", len(got))
			}
			if got := superviseRowsOf(t, pool, issue.Key, "step_stop"); len(got) != 0 {
				t.Errorf("the failed owner read queued the step stops %+v, want none", got)
			}
			assertRuns(t, tasksOf(t, pool, engine, issue.Key), "f1", stepPlace(1))
		})
	}
}

// stoppedOwnerPlanStore gives noticeOwnerPlanStore's answer to the plan reads made while a stop
// holds the issue for its stopped task and no notice is queued yet: the owner read of the stop's
// notice, which comes after the stop's writes and before the notice. Every other read, the stop's
// own and the fact's settle after the notice among them, uses PostgreSQL, so a stop that reads no
// owner commits, and a stop whose owner read fails must roll back the rows it wrote.
type stoppedOwnerPlanStore struct {
	noticeOwnerPlanStore
	noticed bool
}

func (s *stoppedOwnerPlanStore) Enqueue(ctx context.Context, tx pgx.Tx, row record.OutboxRow) error {
	if row.Kind == record.OutboxKindNotice {
		s.noticed = true
	}
	return s.Store.Enqueue(ctx, tx, row)
}

func (s *stoppedOwnerPlanStore) Plan(ctx context.Context, tx pgx.Tx, key string, generation uint64) (*record.StoredPlan, error) {
	issue, err := s.Issue(ctx, tx, key)
	if err != nil {
		return nil, err
	}
	if s.noticed || issue == nil || issue.Hold == nil || issue.Hold.Reason != record.HoldTaskStopped {
		return s.Store.Plan(ctx, tx, key, generation)
	}
	return s.noticeOwnerPlanStore.Plan(ctx, tx, key, generation)
}

// A launch of a task's sub-owner is told again the confirmed conflict it owns a notice of, as a
// launch of an architect is (conflictNoticesAtLaunch's owner branch): the part f1 of task f stands
// at its acceptance on a branch of its own, the confirmed conflict of its pull request is told to
// f's sub-owner (tellConfirmedConflict), that row is delivered and finished, and the ready of the
// sub-owner's launch 2 queues the notice again, to that claim. The control is claimReady sending a
// sub-owner's ready down a phase worker's path, where it works no step of a role (readyStepOf) and
// is told nothing: the second message is missing.
func TestASubOwnersLaunchIsToldAgainTheConflictItOwns(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	stepRoot(t, pool, phase.Implementing)
	issue := stepChild(t, pool, "LEGION-209", phase.Accepting, nil)
	seedTasks(t, pool, issue.Key, issue.Generation,
		planTask{id: "f", owner: "architect", state: record.TaskWaiting},
		planTask{id: "f1", partOf: "f", steps: []string{"implementer:work", "acceptance:owner"}, agents: []claim.Agent{"implementer", ""},
			state: record.TaskRunning, place: stepPlace(2)})
	var branch string
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		branch, err = record.NewStore().AssignTaskBranch(t.Context(), tx, issue.Key, issue.Generation, "f1")
		return err
	})
	pr := record.PullRequest{State: record.PullRequestOpen, Issue: issue.Key, Repo: "sjawhar/legion", Number: 43, Branch: branch,
		Base: "main", HeadSHA: "head-43", ConflictingHead: "head-43", Failing: []string{}}
	seedPR(t, pool, pr)
	onTask(t, pool, engine, issue.Key, "f1", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return engine.tellConfirmedConflict(ctx, tx, s, &pr)
	})
	subOwner := agentClaim(t, issue.Key, "sub-owner-f")
	told := func() []string {
		return outboxStrings(t, pool, `select payload->>'role' from outbox where kind = 'role_message' and issue = $1 order by id`, issue.Key)
	}
	if got := told(); !slices.Equal(got, []string{string(subOwner)}) {
		t.Fatalf("the confirmed conflict of f1 was told to %v, want f's sub-owner %s", got, subOwner)
	}
	if _, err := pool.Exec(t.Context(), `delete from outbox where kind = 'role_message' and issue = $1`, issue.Key); err != nil {
		t.Fatalf("finish the delivered conflict notice: %v", err)
	}

	applyRefusingNothing(t, pool, engine, intake.ClaimReady{Issue: issue.Key, Role: claim.RoleSubOwner, Claim: subOwner, Launch: 2})
	if got := told(); !slices.Equal(got, []string{string(subOwner)}) {
		t.Errorf("the ready of the sub-owner's launch 2 told the conflict to %v, want it told again to %s", got, subOwner)
	}
}
