package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAVersionThatGivesTheMergeToAnExistingTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		state     record.TaskState
		delivered bool
	}{
		{name: "a passed task with open work", state: record.TaskPassed},
		{name: "a done task with open work", state: record.TaskDone},
		{name: "a done task whose work reached main", state: record.TaskDone, delivered: true},
		{name: "a running task", state: record.TaskRunning},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine := attestationPool(t), returnEngine()
			root := stepRootIssue(t, pool, "LEGION-208", phase.Implementing, 1)
			key, gen := root.Key, root.Generation
			first := stepPlace(1)
			c := planTask{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a"}, state: record.TaskWaiting}
			if tc.state != record.TaskRunning {
				c.state, c.place = record.TaskStopped, first
			}
			seedTasks(t, pool, key, gen,
				planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: first}, c)
			seedTaskPRs(t, pool, key, "a")
			pr := ownTaskPullRequest(t, pool, "a")
			pr.Base = root.DefaultBranch
			seedPR(t, pool, pr)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return record.NewStore().MarkRunStarted(t.Context(), tx, key, gen, root.Tree, stepClock, true)
			})
			onTask(t, pool, engine, key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				return engine.start(ctx, tx, s, claim.RoleImplementer, record.WaitedStart{}, taskPull{})
			})
			start := deliverStart(t, pool, key, "a", claim.RoleImplementer)
			apply := applyFacts(t, pool, engine)
			if tc.state != record.TaskRunning {
				report := completedBy(t, key, claim.RoleImplementer, "impl-a", "a", "")
				report.Entry = start.Entry
				mustTake(t, "a's implementation", apply("implemented-a", report))
				assertTask(t, tasksOf(t, pool, engine, key), "a", record.TaskPassed, first)
			}
			if tc.state == record.TaskDone {
				proveTaskHead(t, pool, engine, key, "a")
			}
			if tc.delivered {
				mustTake(t, "a's work reaching main", apply("merged-a", intake.PullRequestMerged{
					Repo: pr.Repo, Number: pr.Number, Base: root.DefaultBranch, HeadSHA: pr.HeadSHA,
					MergeSHA: "merge-a", MergedAt: stepClock,
				}))
			}
			beforeTasks := tasksOf(t, pool, engine, key)
			assertTask(t, beforeTasks, "a", tc.state, first)
			own := ownTaskPullRequest(t, pool, "a")
			wantPullState := record.PullRequestOpen
			if tc.delivered {
				wantPullState = record.PullRequestMerged
			}
			if own.Number != pr.Number || own.HeadSHA != pr.HeadSHA || own.Base != root.DefaultBranch ||
				own.State != wantPullState || own.MergedAsOwn != tc.delivered {
				t.Fatalf("a's pull request before version 2 = %+v, want #%d at %s on %s, %s", own, pr.Number, pr.HeadSHA, root.DefaultBranch, wantPullState)
			}
			if a := beforeTasks["a"]; tc.state != record.TaskRunning && a.PassedHead != own.HeadSHA {
				t.Fatalf("a passed at %q, want its pull request head %s", a.PassedHead, own.HeadSHA)
			}
			before := planStandingOf(t, pool, engine, key, gen).plan
			if before.TaskMerges("a") || !before.TaskMerges("c") {
				t.Fatalf("version 1 merges %v, want only c", before.MergingTasks())
			}
			impl := rowStep{task: "a", place: 1}
			attempt, found := roleEntryRuns(t, pool, key, claim.RoleImplementer)[impl]
			if !found || attempt.Entry.Entry != start.Entry || attempt.Claim != start.Claim ||
				(attempt.Mark == record.RunOpen) != (tc.state == record.TaskRunning) {
				t.Fatalf("a's implementation before version 2 = %+v (found %t), want the attempt from %+v in state %s", attempt, found, start, tc.state)
			}

			mark := lastOutboxID(t, pool)
			mustTake(t, "version 2", apply("version-2", laterVersion(t, key, gen, 2,
				keyed(t, "a", "", []string{"implementer:a"}))))
			revised := planStandingOf(t, pool, engine, key, gen)
			a := revised.task(t)
			if revised.plan.Version.Version != 2 || a.Task != "a" {
				t.Fatalf("version %d kept %+v, want version 2 with just a", revised.plan.Version.Version, a)
			}
			if tc.state == record.TaskPassed {
				if a.State != record.TaskRunning || a.Place != first || a.StepWait != record.StepWaitAttestation {
					t.Fatalf("after version 2 a = %+v, want it waiting for its passed head to be read before merging", a)
				}
				proveTaskHead(t, pool, engine, key, "a")
			}

			requests := supervisesSince(t, pool, key, mark)
			kept := roleEntryRuns(t, pool, key, claim.RoleImplementer)[impl]
			implementation := phaseStartsOf(requests, phase.Implementing)
			if kept.Ref != attempt.Ref || kept.Entry.Entry != attempt.Entry.Entry || kept.Claim != attempt.Claim ||
				kept.Mark != attempt.Mark || len(implementation) != 0 {
				t.Fatalf("version 2 changed a's implementation: was %+v, now %+v, new starts %+v", attempt, kept, implementation)
			}
			mergers := phaseStartsOf(requests, phase.Merging)
			tasks := tasksOf(t, pool, engine, key)
			if tc.state == record.TaskRunning || tc.delivered {
				assertTask(t, tasks, "a", tc.state, first)
				if len(mergers) != 0 {
					t.Fatalf("version 2 started mergers %+v, want none while a implements or after its work reached main", mergers)
				}
				return
			}
			if a := tasks["a"]; a.State != record.TaskRunning || a.Place.Kind != record.PlaceMerge ||
				len(mergers) != 1 || mergers[0].Role != claim.RoleMerger || mergers[0].PlanTask != "a" {
				t.Fatalf("after version 2 a = %+v, merger starts = %+v; want a at its merge with one start for its open pull request #%d", a, mergers, pr.Number)
			}
			merge := taskRoleRun(t, pool, engine, key, "a", claim.RoleMerger)
			if merge.Mark != record.RunOpen || merge.Entry.Entry != mergers[0].Entry || !merge.PullRequest.Names(pr.Repo, pr.Number) {
				t.Fatalf("a's merger run = %+v, want the open entry %d for %s#%d", merge, mergers[0].Entry, pr.Repo, pr.Number)
			}
		})
	}
}
