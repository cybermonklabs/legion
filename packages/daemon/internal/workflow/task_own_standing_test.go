package workflow

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

func aheadOfB(t *testing.T) (*Engine, record.Issue, *pgxpool.Pool) {
	t.Helper()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer:a", "reviewer:ar"}, agents: []claim.Agent{"implementer-2", "reviewer-2"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer:b", "reviewer:br"}, agents: []claim.Agent{"implementer-3", "reviewer-3"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().DeletePullRequest(t.Context(), tx, "sjawhar/legion", 42)
	})
	seedTaskPRs(t, pool, root.Key, "a")
	return returnEngine(), root, pool
}

func TestTheStartOfATaskAheadOfAnotherNamesItsStepsAgent(t *testing.T) {
	t.Parallel()
	engine, root, pool := aheadOfB(t)
	taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Implementing {
		t.Fatalf("UNKNOWN: %s stands in %s once a moved to its review, want implementing, where b stands: the case's premise", root.Key, issue.Phase)
	}
	step := planStandingOf(t, pool, engine, root.Key, root.Generation).plan.Steps["a"][1]
	want := step.PlanAgent().ID()
	if want == "" {
		t.Fatalf("UNKNOWN: a's reviewer step %+v names no agent: the case's premise", step)
	}
	assertStartAgent(t, pool, root.Key, claim.RoleReviewer, want)
}

func TestAConflictOfATaskAheadOfAnotherIsToldToThatTasksStep(t *testing.T) {
	t.Parallel()
	engine, root, pool := aheadOfB(t)
	taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
	reviewer := agentClaim(t, root.Key, "reviewer-2")
	seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2}, reviewer,
		record.RunEntry{}, stepClock, true)
	conflicting := pullRequestsOf(t, pool, root.Key)[44]
	conflicting.ConflictingHead = conflicting.HeadSHA
	seedPR(t, pool, conflicting)
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Implementing {
		t.Fatalf("UNKNOWN: %s stands in %s, want implementing, where b stands: the case's premise", root.Key, issue.Phase)
	}
	onTask(t, pool, engine, root.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		pr, err := engine.scopePullRequest(ctx, tx, s)
		if err != nil {
			return err
		}
		if pr == nil || pr.Number != 44 {
			t.Fatalf("UNKNOWN: a's pull request is %+v, want #44", pr)
		}
		return engine.tellConfirmedConflict(ctx, tx, s, pr)
	})
	told := record.ConflictDelivery{Generation: root.Generation, Phase: phase.Reviewing, Repo: conflicting.Repo, Number: 44, Head: conflicting.HeadSHA}
	if got := conflictDeliveries(t, pool); !reflect.DeepEqual(got, []record.ConflictDelivery{told}) {
		t.Fatalf("the conflict notices queued = %+v, want %+v alone", got, told)
	}
	if messages := roleMessagesOf(t, pool, root.Key); len(messages) != 1 || messages[0].Role != string(reviewer) {
		t.Fatalf("the role messages = %+v, want one to a's reviewer %s", messages, reviewer)
	}
}

func TestAConflictOfALinkIsToldWhereTheTaskThatMergesStands(t *testing.T) {
	t.Parallel()
	engine, root, pool := aheadOfB(t)
	link := record.PullRequestLink{Repo: "acme/other", Number: 45}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return engine.store.ReplacePullRequestLinks(t.Context(), tx, root.Key, []record.PullRequestLink{link})
	})
	const head = "head-link"
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: link.Repo, Number: link.Number,
		Branch: "fix/other", Base: "main", HeadSHA: head, ConflictingHead: head, Failing: []string{}})
	if linked := storedPullRequest(t, pool, link.Repo, link.Number); linked == nil || !linked.Linked || linked.Task != "" {
		t.Fatalf("UNKNOWN: %s#%d is %+v, want the issue's link, no task's: the case's premise", link.Repo, link.Number, linked)
	}
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Implementing {
		t.Fatalf("UNKNOWN: %s stands in %s, want implementing, where a and b stand: the case's premise", root.Key, issue.Phase)
	}
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		pr, err := engine.pullRequest(ctx, tx, link.Repo, link.Number)
		if err != nil {
			return err
		}
		if pr == nil {
			t.Fatalf("UNKNOWN: the record holds no row of %s#%d", link.Repo, link.Number)
		}
		s, ok, err := engine.issueOfPullRequest(ctx, tx, *pr)
		if err != nil {
			return err
		}
		if !ok || s.Task() != "c" {
			t.Fatalf("UNKNOWN: %s#%d is read on the scope of task %q (its issue recorded: %t), want c, the task that merges", link.Repo, link.Number, s.Task(), ok)
		}
		return engine.tellConfirmedConflict(ctx, tx, s, pr)
	})
	told := record.ConflictDelivery{Generation: root.Generation, Phase: phase.Admitted, Repo: link.Repo, Number: link.Number, Head: head}
	if got := conflictDeliveries(t, pool); !reflect.DeepEqual(got, []record.ConflictDelivery{told}) {
		t.Fatalf("the conflict notices queued = %+v, want %+v alone", got, told)
	}
	architect := treeRoleToken(t, root.Key, claim.RoleArchitect)
	if messages := roleMessagesOf(t, pool, root.Key); len(messages) != 1 || messages[0].Role != architect {
		t.Fatalf("the role messages = %+v, want one to the architect that owns %s, %s", messages, root.Key, architect)
	}
}

func TestAStopOfATaskThatIsNotTheWaitsOwnerIsTakenInAwaitingChildren(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Reviewing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer:a", "tester"}, agents: []claim.Agent{"impl-a", "tester-a"}, state: record.TaskWaiting},
		planTask{id: "b", steps: []string{"implementer:b", "reviewer"}, agents: []claim.Agent{"impl-b", "reviewer-b"}, state: record.TaskRunning, place: stepPlace(2)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester-c"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	seedTaskPRs(t, pool, root.Key, "b")
	mirrorChild(t, pool, cwChild, root.Key, "todo", 1)
	wait := cwOwnedWait(t, pool, root.Key, "b", phase.Reviewing, phase.AwaitingChildren, "in_progress")
	apply := applyFacts(t, pool, engine)

	mustTake(t, "the owner's stop of a", apply("stop-a", ownersStop(t, root, "a")))
	if a := tasksOf(t, pool, engine, root.Key)["a"]; a.State != record.TaskStopped {
		t.Fatalf("task a after its stop is %s, want stopped", a.State)
	}
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.AwaitingChildren || !sameOwnedWait(issue.ChildrenWait, &wait) {
		t.Fatalf("%s after a's stop stands in %s with the wait %+v, want awaiting_children with b's wait %+v", root.Key, issue.Phase, issue.ChildrenWait, wait)
	}
	refusedWith(t, apply("stop-b", ownersStop(t, root, "b")), waitingOnChildren)
	if b := tasksOf(t, pool, engine, root.Key)["b"]; b.State != record.TaskRunning {
		t.Fatalf("task b after its refused stop is %s, want running", b.State)
	}
}

func TestADeferredReviewOfATaskAheadOfAnotherExpires(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := twoAgentTasks(t, pool, phase.Reviewing, []claim.Agent{"impl-b", "test-b", "rev-b"}, nil)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, "LEGION-208", 1, "a"), stepPlace(1), record.TaskRunning)
	})
	standAsRows(t, pool, "LEGION-208")
	if issue := issueOf(t, pool, engine, "LEGION-208"); issue.Phase != phase.Implementing {
		t.Fatalf("UNKNOWN: LEGION-208 stands in %s once a is back at its implementer, want implementing: the case's premise", issue.Phase)
	}
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: agentClaim(t, "LEGION-208", "rev-b"),
		StepTask: "b", StepPlace: 3, Entry: 1, CompletedAt: engine.now().Add(-classify.NullMergeableTellAfter - time.Minute),
		HandoffRecord: "review-b", HandoffVersion: 1, Decision: &record.ReviewDecision{State: "approved", Head: ownTaskHeadB,
			DeferredStuck: &record.DeferredReviewStuck{Repo: "sjawhar/legion", Number: 45, Head: ownTaskHeadB, HandoffRecord: "review-b", HandoffVersion: 1}}})
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		return engine.expireDeferredReviews(t.Context(), tx)
	}); err != nil {
		t.Fatalf("expireDeferredReviews: %v", err)
	}
	if notices := noticesOf(t, pool, "LEGION-208", "review-stuck"); len(notices) != 1 {
		t.Fatalf("the review-stuck notices = %+v, want one of b's stuck round", notices)
	}
}

func TestADeferredReviewOfATaskHeldFromReviewingOutlivesTheHold(t *testing.T) {
	t.Parallel()
	oneTask := func(t *testing.T, pool *pgxpool.Pool) (*Engine, func()) {
		root := stepRoot(t, pool, phase.Held)
		root.Hold = &record.Hold{From: phase.Reviewing}
		seedAt(t, pool, root, phase.Held)
		return returnEngine(), func() {
			root.Hold = nil
			seedAt(t, pool, root, phase.Reviewing)
		}
	}
	for _, tc := range []struct {
		name       string
		seed       func(t *testing.T, pool *pgxpool.Pool) (engine *Engine, release func())
		task, head string
		number     int
		place      int
	}{
		{
			name: "a plan of two tasks", task: "b", head: ownTaskHeadB, number: 45, place: 3,
			seed: func(t *testing.T, pool *pgxpool.Pool) (*Engine, func()) {
				engine := twoAgentTasks(t, pool, phase.Reviewing, []claim.Agent{"impl-b", "test-b", "rev-b"}, nil)
				onB := func(act func(ctx context.Context, tx pgx.Tx, records record.Store, b record.TaskID) error) {
					seedRecord(t, pool, func(tx pgx.Tx) error {
						records := record.NewStore()
						return act(t.Context(), tx, records, storedTaskID(t, tx, records, "LEGION-208", 1, "b"))
					})
					standAsRows(t, pool, "LEGION-208")
				}
				onB(func(ctx context.Context, tx pgx.Tx, _ record.Store, b record.TaskID) error {
					return recordtest.SeedHeldTask(ctx, tx, b, "")
				})
				if issue := issueOf(t, pool, engine, "LEGION-208"); issue.Phase != phase.Reviewing {
					t.Fatalf("UNKNOWN: LEGION-208 stands in %s while a reviews and b is held, want reviewing: the case's premise", issue.Phase)
				}
				return engine, func() {
					onB(func(ctx context.Context, tx pgx.Tx, records record.Store, b record.TaskID) error {
						return records.ReleaseTask(ctx, tx, b)
					})
				}
			},
		},
		{name: "a plan of one task", task: "default", head: "head", number: 42, place: 4, seed: oneTask},
		{name: "a row that names no task, on a plan of one task", head: "head", number: 42, seed: oneTask},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine, release := tc.seed(t, pool)
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleReviewer),
				StepTask: tc.task, StepPlace: tc.place, Entry: 1, CompletedAt: engine.now().Add(-classify.NullMergeableTellAfter - time.Minute),
				HandoffRecord: "review-held", HandoffVersion: 1, Decision: &record.ReviewDecision{State: "approved", Head: tc.head,
					DeferredStuck: &record.DeferredReviewStuck{Repo: "sjawhar/legion", Number: tc.number, Head: tc.head, HandoffRecord: "review-held", HandoffVersion: 1}}})
			expire := func() {
				t.Helper()
				if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
					return engine.expireDeferredReviews(t.Context(), tx)
				}); err != nil {
					t.Fatalf("expireDeferredReviews: %v", err)
				}
			}
			due := func() bool {
				t.Helper()
				var owed bool
				seedRecord(t, pool, func(tx pgx.Tx) error {
					var err error
					owed, err = HasDeferredReviewDue(t.Context(), tx, record.NewStore(), engine.cfg.Project, engine.now())
					return err
				})
				return owed
			}

			if tc.task != "" && due() {
				t.Fatalf("the entry sweep's gate reads a due review while %s is held, want none", tc.task)
			}
			expire()
			if notices := noticesOf(t, pool, "LEGION-208", "review-stuck"); len(notices) != 0 {
				t.Fatalf("the review-stuck notices while the task is held = %+v, want none", notices)
			}
			var waits bool
			seedRecord(t, pool, func(tx pgx.Tx) error {
				rows, err := record.NewStore().Phases(t.Context(), tx, "LEGION-208")
				for _, row := range rows {
					if row.Role == claim.RoleReviewer && row.StepTask == tc.task && row.StepPlace == tc.place {
						waits = row.Decision != nil && row.Decision.DeferredStuck != nil
					}
				}
				return err
			})
			if !waits {
				t.Fatalf("the expiry while the task is held from reviewing cleared the wait of its deferred review, want it kept")
			}

			release()
			if tc.task != "" && !due() {
				t.Fatalf("the entry sweep's gate reads no due review once %s's hold is released, want its stuck round", tc.task)
			}
			expire()
			if notices := noticesOf(t, pool, "LEGION-208", "review-stuck"); len(notices) != 1 {
				t.Fatalf("the review-stuck notices once the task's hold is released = %+v, want one of its stuck round", notices)
			}
		})
	}
}
