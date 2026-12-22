package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAReaddedTaskNamesAnEarlierOpenPullRequestWithoutClosingIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Testing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"tester:a"}, agents: []claim.Agent{"test-a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, state: record.TaskStopped},
		planTask{id: "z", steps: []string{"reviewer:z"}, agents: []claim.Agent{"rev-z"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	seedTaskBranch(t, pool, root.Key, "a", "legion/LEGION-208.a")
	apply := applyFacts(t, pool, engine)
	aBlock := keyed(t, "a", "", []string{"tester:a"})
	mustTake(t, "remove unused b", apply("version-2", laterVersion(t, root.Key, root.Generation, 2,
		aBlock, keyed(t, "z", "", []string{"reviewer:z"}, "a"))))

	const branch = "legion/LEGION-208.b"
	readd := laterVersion(t, root.Key, root.Generation, 3,
		aBlock, keyed(t, "b", "", []string{"implementer:b"}, "a"), keyed(t, "z", "", []string{"reviewer:z"}, "a", "b"))
	readd.Readded = map[string]intake.PlanRefRead{branch: {
		ReaddedRef: record.ReaddedRef{Unread: true}, Repository: "sjawhar/legion",
		OpenPulls: []int{2}, RetiredPulls: []int{3},
	}}
	mustTake(t, "re-add b", apply("version-3", readd))
	mustTake(t, "replay version 3", apply("version-3-again", readd))
	requireReaddNotice(t, pool, root.Key, branch, "pull request #2")
	if closes := pullRequestCloses(t, pool); len(closes) != 0 {
		t.Fatalf("registration queued closes %+v, want none", closes)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		clear, _, err := record.NewStore().PullRequestOpening(t.Context(), tx, "sjawhar/legion", "", 3, root.Key, branch)
		if err == nil && !clear.RetiredTask {
			t.Error("an earlier closed pull request on the reused branch was not retired")
		}
		return err
	})
}

func TestRegisterPlanTellsTheArchitectAboutTheWorkOfARemovedTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		run     bool
		started bool
		unkept  bool
		work    []string
		// workBranch is where the notice finds b's earlier work: a started task with no branch written
		// is the legacy holder of the issue's own branch.
		workBranch string
	}{
		{name: "step run", run: true, work: []string{"run of step 1"}, workBranch: "legion/LEGION-208.b"},
		{name: "started place without a run", started: true, work: []string{"started"}, workBranch: "legion/LEGION-208"},
		{name: "recorded run and unkept commits", run: true, unkept: true, work: []string{"run of step 1"}, workBranch: "legion/LEGION-208.b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Testing)
			a := planTask{id: "a", steps: []string{"tester:a"}, agents: []claim.Agent{"test-a"}, state: record.TaskRunning, place: stepPlace(1)}
			b := planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, state: record.TaskStopped}
			if tc.started {
				b.place = stepPlace(1)
			}
			z := planTask{id: "z", steps: []string{"reviewer:z"}, agents: []claim.Agent{"rev-z"}, needs: []string{"a", "b"}, state: record.TaskWaiting}
			seedTasks(t, pool, root.Key, root.Generation, a, b, z)
			seedTaskBranch(t, pool, root.Key, "a", "legion/LEGION-208.a")
			apply := applyFacts(t, pool, engine)
			aBlock := keyed(t, "a", "", a.steps)
			remove := laterVersion(t, root.Key, root.Generation, 2, aBlock, keyed(t, "z", "", z.steps, "a"))
			const branch = "legion/LEGION-208.b"
			if tc.run {
				// An older daemon could remove a task and leave its run behind.
				seedTaskBranch(t, pool, root.Key, "b", branch)
				seedRun(t, pool, root.Key, root.Generation, "b", 1, wakeTokenOf(t, root.Key, claim.RoleImplementer), false)
				seedRecord(t, pool, func(tx pgx.Tx) error {
					return record.NewStore().DeleteTasks(t.Context(), tx, root.Key, root.Generation, []string{"b"})
				})
			} else {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					return record.NewStore().DeletePullRequest(t.Context(), tx, root.Repo, 42)
				})
			}
			mustTake(t, "record the version without b", apply("remove-b", remove))
			fact := laterVersion(t, root.Key, root.Generation, 3, aBlock, keyed(t, "b", "", b.steps), keyed(t, "z", "", z.steps, "a", "b"))
			work := tc.work
			if tc.unkept {
				head, commit := strings.Repeat("a", 40), strings.Repeat("b", 40)
				fact.Readded = map[string]intake.PlanRefRead{branch: {
					ReaddedRef: record.ReaddedRef{Head: head, Start: strings.Repeat("c", 40)}, Unkept: []string{commit},
				}}
				work = append(work, head, commit)
			}
			mustTake(t, "re-add b", apply("readd-b", fact))
			mustTake(t, "replay the version", apply("readd-b-again", fact))
			requireReaddNotice(t, pool, root.Key, tc.workBranch, work...)
			if _, found := tasksOf(t, pool, engine, root.Key)["b"]; !found {
				t.Fatal("the accepted plan did not re-add task b")
			}
		})
	}
}

func requireReaddNotice(t *testing.T, pool *pgxpool.Pool, issue, branch string, work ...string) {
	t.Helper()
	notices := noticesOfKind(t, pool, issue, record.TaskRefKeptNotice)
	if len(notices) != 1 || notices[0].Role != claim.RoleArchitect {
		t.Fatalf("notices = %+v, want one for the architect", notices)
	}
	reason := notices[0].Reason
	for _, want := range append([]string{"task b", branch, "refs/tags/legion-cancelled/<work-id>/<head>", "transfer"}, work...) {
		if !strings.Contains(reason, want) {
			t.Errorf("notice %q does not name %q", reason, want)
		}
	}
}

// A stopped legacy task's open pull request blocks replacing it with default in a multi-task
// plan. Without the pull request, the same plan can replace the task and take the bare branch.
func TestAVersionCannotReplaceALegacyHolderOfTheBareBranchWithAnOpenPullRequest(t *testing.T) {
	t.Parallel()
	for _, open := range []bool{false, true} {
		name := "without a pull request"
		if open {
			name = "with an open pull request"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Testing)
			b := planTask{id: "b", steps: []string{"tester:b"}, agents: []claim.Agent{"test-b"}, state: record.TaskRunning, place: stepPlace(1)}
			z := planTask{id: "z", steps: []string{"reviewer:z"}, agents: []claim.Agent{"rev-z"}, needs: []string{"a", "b"}, state: record.TaskWaiting}
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskStopped, place: stepPlace(1)},
				b, z)
			seedTaskBranch(t, pool, root.Key, b.id, "legion/LEGION-208.b")
			if !open {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					return record.NewStore().DeletePullRequest(t.Context(), tx, root.Repo, 42)
				})
			}

			branch := claim.IssueBranch(root.Key)
			version := laterVersion(t, root.Key, root.Generation, 2,
				keyed(t, b.id, "", b.steps),
				keyed(t, plan.DefaultTask, "", []string{"implementer:default", "tester:default"}),
				keyed(t, z.id, "", z.steps, b.id, plan.DefaultTask))
			result := applyFacts(t, pool, engine)("version-2", version)
			if closes := pullRequestCloses(t, pool); len(closes) != 0 {
				t.Fatalf("registration queued closes %+v, want none for the bare branch", closes)
			}
			tasks := tasksOf(t, pool, engine, root.Key)
			if open {
				if result.Refusal == nil || result.Refusal.Code != "PLAN_REFUSED" || !strings.Contains(result.Refusal.Message, "pull request #42") {
					t.Fatalf("registration = %+v, want a refusal naming pull request #42", result.Refusal)
				}
				if tasks["a"].State != record.TaskStopped || tasks[plan.DefaultTask].Task != "" {
					t.Fatalf("refusal did not keep the stopped task: tasks %+v", tasks)
				}
				if pr := recordedPullRequestOf(t, pool, root.Key, "a"); pr == nil || pr.Number != 42 ||
					pr.State != record.PullRequestOpen || pr.Branch != branch || pr.HeadSHA != "head" {
					t.Fatalf("refusal changed the earlier pull request: %+v", pr)
				}
				return
			}
			mustTake(t, "replace a without a pull request", result)
			if got := tasks[plan.DefaultTask].Branch; got != branch {
				t.Fatalf("default took %q, want the bare branch %q", got, branch)
			}
		})
	}
}

// A late open of pull request #2 must not claim the re-added b while it waits for a.
// If pull request attribution counted predicted branches as assigned, it would record #2 for b.
func TestAnUnassignedTaskDoesNotClaimAnOldPullRequestOnItsPredictedBranch(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Testing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"tester:a"}, agents: []claim.Agent{"test-a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, state: record.TaskWaiting},
		planTask{id: "z", steps: []string{"reviewer:z"}, agents: []claim.Agent{"rev-z"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	seedTaskBranch(t, pool, root.Key, "a", "legion/LEGION-208")
	apply := applyFacts(t, pool, engine)
	a := keyed(t, "a", "", []string{"tester:a"})
	mustTake(t, "version 2 removes b", apply("version-2", laterVersion(t, root.Key, root.Generation, 2,
		a, keyed(t, "z", "", []string{"reviewer:z"}, "a"))))
	const branch = "legion/LEGION-208.b"
	readd := laterVersion(t, root.Key, root.Generation, 3,
		a, keyed(t, "b", "", []string{"implementer:b"}, "a"), keyed(t, "z", "", []string{"reviewer:z"}, "b"))
	// Registration found no ref and no open pull request on b's branch.
	readd.Readded = map[string]intake.PlanRefRead{branch: {}}
	mustTake(t, "version 3 adds b behind a", apply("version-3", readd))
	waiting := tasksOf(t, pool, engine, root.Key)["b"]
	if waiting.State != record.TaskWaiting || waiting.Branch != "" {
		t.Fatalf("new task b = %+v, want an unassigned task waiting on a", waiting)
	}
	mustTake(t, "late first open of #2", apply("opened-2", intake.PullRequestOpened{
		Repo: "sjawhar/legion", Number: 2, Branch: branch, Base: "main", HeadSHA: "head-from-old-task",
		UpdatedAt: time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC),
	}))
	if got := pullRequestRows(t, pool, 2); got != 0 {
		t.Errorf("the record holds %d rows of old #2 before the new task acquires the branch; want none", got)
	}
}

func TestAnIssueBranchPullRequestPreventsRemovalAndDoesNotBelongToAWaitingTask(t *testing.T) {
	t.Parallel()
	for _, state := range []record.PullRequestState{record.PullRequestOpen, record.PullRequestClosed} {
		t.Run(string(state), func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Testing)
			branch := claim.IssueBranch(root.Key)
			seedPR(t, pool, record.PullRequest{State: state, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
				Branch: branch, HeadSHA: "head", Failing: []string{}})
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskStopped, place: stepPlace(1)},
				planTask{id: "b", steps: []string{"tester:b"}, agents: []claim.Agent{"test-b"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "z", steps: []string{"reviewer:z"}, agents: []claim.Agent{"rev-z"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
			seedTaskBranch(t, pool, root.Key, "a", branch)
			seedTaskBranch(t, pool, root.Key, "b", "legion/LEGION-208.b")
			apply := applyFacts(t, pool, engine)

			version := laterVersion(t, root.Key, root.Generation, 2,
				keyed(t, "b", "", []string{"tester:b"}), keyed(t, "z", "", []string{"reviewer:z"}, "b"))
			assertRefusedKeepingWork(t, pool, engine, root, "version-2", apply, version, intake.PlanRefused(
				[]plan.Refusal{intake.TaskWorkRemoved("a", []string{"the branch " + branch, "pull request #42"})}))
			if pr := recordedPullRequestOf(t, pool, root.Key, "z"); pr != nil {
				t.Fatalf("waiting task z's pull request = %+v, want none", pr)
			}
		})
	}
}

func TestAVersionCannotReplaceThePlansOnlyTaskWithAnOpenPullRequest(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	const task = plan.DefaultTask
	branch := claim.IssueBranch(root.Key)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: task, steps: []string{"implementer:default"}, agents: []claim.Agent{"impl-default"}, state: record.TaskStopped})
	seedTaskBranch(t, pool, root.Key, task, branch)
	apply := applyFacts(t, pool, engine)
	version := laterVersion(t, root.Key, root.Generation, 2, keyed(t, "y", "", []string{"implementer:y", "tester:y"}))
	assertRefusedKeepingWork(t, pool, engine, root, "version-2", apply, version, intake.PlanRefused(
		[]plan.Refusal{intake.TaskWorkRemoved(task, []string{"the branch " + branch, "pull request #42"})}))
	if closes := pullRequestCloses(t, pool); len(closes) != 0 {
		t.Fatalf("refused registration queued closes %+v, want none", closes)
	}
}
