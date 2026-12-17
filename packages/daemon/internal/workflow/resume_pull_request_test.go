package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// exampleStand is where one task of the example plan stands (seedExamplePlan).
type exampleStand struct {
	state record.TaskState
	place record.TaskPlace
}

// seedExamplePlan is stepRoot standing at at, holding the example plan of tasks a to e, each task
// where stands places it: a needs nothing and runs `implementer reviewer`, b needs nothing and runs
// `planner implementer reviewer`, c needs b and d needs a and c, each running `implementer
// reviewer`, and e needs d and runs `implementer tester`, so e is the task that merges. The steps
// of a role share one key and one agent in every task, and each key's agent holds the name
// record.NameAgents gives the first agent of its role, the role's own (claim.RoleAgentName), so
// each step starts on that name's claim and that agent's completion is the run's worker's. Each
// task works on the branch the starts of a plan give it, a on the issue's own legion/<KEY>
// and each other task on legion/<KEY>.<id>, where its own pull request is open at
// head-<id>: #1 for a (which takes the place of stepRoot's #42 on that branch) to #5 for e, in
// task order.
func seedExamplePlan(t *testing.T, pool *pgxpool.Pool, at phase.Phase, stands map[string]exampleStand) record.Issue {
	t.Helper()
	root := stepRoot(t, pool, at)
	task := func(id string, needs []string, steps ...string) planTask {
		agents := make([]claim.Agent, len(steps))
		for i, step := range steps {
			role, _, _ := strings.Cut(step, ":")
			agents[i] = claim.RoleAgentName(claim.Role(role))
		}
		return planTask{id: id, steps: steps, agents: agents, needs: needs, state: stands[id].state, place: stands[id].place}
	}
	seedTasks(t, pool, root.Key, root.Generation,
		task("a", nil, "implementer:i", "reviewer:r"),
		task("b", nil, "planner:p", "implementer:i", "reviewer:r"),
		task("c", []string{"b"}, "implementer:i", "reviewer:r"),
		task("d", []string{"a", "c"}, "implementer:i", "reviewer:r"),
		task("e", []string{"d"}, "implementer:i", "tester:t"))
	for number, id := range []string{"a", "b", "c", "d", "e"} {
		pr := examplePR(root.Key, id, number+1)
		seedTaskBranch(t, pool, root.Key, id, pr.Branch)
		seedPR(t, pool, pr)
	}
	return root
}

// examplePR is the open pull request #number of task id of the example plan of key, on the task's
// branch (seedExamplePlan) at head-<id>.
func examplePR(key, id string, number int) record.PullRequest {
	branch := claim.IssueBranch(key)
	if id != "a" {
		branch += "." + id
	}
	return record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion", Number: number,
		Branch: branch, HeadSHA: "head-" + id, Failing: []string{}}
}

// resumedBy is the task of role's newest start of key after the boot's resume by rule of role's
// claim, which the daemon itself suspended level with its entry (startSuspendedOwner): the resume
// task composed on the scope of the step role works (PromotedScope, as suspendedPhaseOwners reads
// it), which a worker resumed in a fresh session reads with no earlier task to read anything from.
func resumedBy(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, role claim.Role) string {
	t.Helper()
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		owner, err := engine.ownerOn(ctx, tx, *issue, role, record.RoleRun{Claim: &record.RoleClaim{}})
		if err != nil {
			return err
		}
		_, err = engine.startSuspendedOwner(ctx, tx, owner, record.Run{})
		return err
	})
	resumed := lastStart(t, pool, key, role)
	if !strings.Contains(resumed, " Resume the existing phase work.") {
		t.Fatalf("the boot's start of the %s of %s = %q, want the resume of its phase", role, key, resumed)
	}
	return resumed
}

// namesOnce fails unless task names sjawhar/legion#number exactly once and no other pull request.
func namesOnce(t *testing.T, who, task string, number int) {
	t.Helper()
	want := fmt.Sprintf(" Pull request: sjawhar/legion#%d.", number)
	if strings.Count(task, want) != 1 || strings.Count(task, " Pull request: ") != 1 {
		t.Fatalf("the %s's task = %q, want it to name sjawhar/legion#%d once, and no other pull request", who, task, number)
	}
}

// namesResumedWork checks the composed work identity and the pull request's placement between
// the task's steps and the resume instruction, without fixing the surrounding prose.
func namesResumedWork(t *testing.T, text, task string, at phase.Phase, step, steps string, number int) {
	t.Helper()
	namesOnce(t, "resumed "+task, text, number)
	stepsAt := strings.Index(text, " Steps: "+steps)
	if stepsAt < 0 {
		t.Fatalf("the resumed task = %q, want the steps %q", text, steps)
	}
	for _, part := range []string{" Task: " + task + ".", fmt.Sprintf(" Phase: %s.", at), step} {
		if part != "" {
			if pos := strings.Index(text, part); pos < 0 || pos >= stepsAt {
				t.Fatalf("the resumed task = %q, want %q before its steps", text, part)
			}
		}
	}
	stepsEnd := strings.IndexByte(text[stepsAt:], '.')
	pullAt := strings.Index(text, fmt.Sprintf(" Pull request: sjawhar/legion#%d.", number))
	resumeAt := strings.Index(text, " Resume the existing phase work.")
	if stepsEnd < 0 || pullAt < stepsAt+stepsEnd+1 || resumeAt <= pullAt {
		t.Fatalf("the resumed task = %q, want its pull request after the task's steps and before the resume instruction", text)
	}
}

// Each step's task names its repository-qualified pull request in a resume as in a start.
// Of the example plan a to e, the resumed merger of e names sjawhar/legion#5 and the resumed
// reviewer of c names sjawhar/legion#3. The start of c's review names that same pull request.
// A resumed reviewer of a plan of one names sjawhar/legion#42 on the issue's own branch.
// Each resume places its sole pull request after the task's steps and before the resume instruction.
//
// The fault it catches is a resumed merger told no number, which reads the pull request on
// legion/<KEY>, a's, by the prompts' fallback (`prompts/go/worker-common.md`), and merges it (its
// control: the resume task composed with no pull request, resumeText without Standing.pull, under
// which the resumed merger names no number).
func TestAResumedStepNamesItsTasksPullRequest(t *testing.T) {
	t.Parallel()
	done := func(at int) exampleStand { return exampleStand{state: record.TaskDone, place: stepPlace(at)} }
	waiting := exampleStand{state: record.TaskWaiting}

	t.Run("the merger of the task that merges, resumed by the boot", func(t *testing.T) {
		pool, engine := migratedPool(t), textEngine()
		root := seedExamplePlan(t, pool, phase.Merging, map[string]exampleStand{"a": done(2), "b": done(3), "c": done(2), "d": done(2),
			"e": {state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceMerge}}})

		merger := resumedBy(t, pool, engine, root.Key, claim.RoleMerger)
		namesResumedWork(t, merger, "e", phase.Merging, "", "1 implementer:i, 2 tester:t", 5)
	})

	t.Run("the reviewer of a task that does not merge, resumed by the boot", func(t *testing.T) {
		pool, engine := migratedPool(t), textEngine()
		root := seedExamplePlan(t, pool, phase.Reviewing, map[string]exampleStand{
			"a": done(2), "b": done(3), "c": {state: record.TaskRunning, place: stepPlace(2)}, "d": waiting, "e": waiting,
		})

		reviewer := resumedBy(t, pool, engine, root.Key, claim.RoleReviewer)
		namesResumedWork(t, reviewer, "c", phase.Reviewing, " Step 2 of 2: reviewer:r.", "1 implementer:i, 2 reviewer:r", 3)
	})

	t.Run("the start of a step names its task's pull request once", func(t *testing.T) {
		pool, engine := migratedPool(t), textEngine()
		root := seedExamplePlan(t, pool, phase.Implementing, map[string]exampleStand{
			"a": done(2), "b": done(3), "c": {state: record.TaskRunning, place: stepPlace(1)}, "d": waiting, "e": waiting,
		})

		mustTake(t, "the implementer's completion of c", applyFacts(t, pool, engine)("implement-c",
			completedBy(t, root.Key, claim.RoleImplementer, "implementer", "c", "")))

		reviewer := lastStart(t, pool, root.Key, claim.RoleReviewer)
		if !strings.Contains(reviewer, " Task: c. Step 2 of 2: reviewer:r.") {
			t.Fatalf("the reviewer's start = %q, want c's review", reviewer)
		}
		namesOnce(t, "started reviewer of c", reviewer, 3)
	})

	t.Run("the reviewer of the one task of a plan of one, resumed by the boot", func(t *testing.T) {
		pool, engine := migratedPool(t), textEngine()
		root := stepRoot(t, pool, phase.Reviewing)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
		seedRecord(t, pool, func(tx pgx.Tx) error {
			records := record.NewStore()
			return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, "a"), stepPlace(2), record.TaskRunning)
		})

		reviewer := resumedBy(t, pool, engine, root.Key, claim.RoleReviewer)
		namesResumedWork(t, reviewer, "a", phase.Reviewing, " Step 2 of 2: reviewer.", "1 implementer, 2 reviewer", 42)
	})
}

// pullReads is the real store, counting its reads of the pull requests of the issue key, by each
// read an issue's pull requests have (whole or as their rows: one task's, the one that merges,
// each task's, one branch's), made before the store writes a start of a worker of key
// (record.Store.EnqueueStart): what a start's handler and the start's task read up to that start.
// Every read and write is the real store's.
type pullReads struct {
	record.Store
	key     string
	reads   int
	started bool
}

// read counts a read of issue's pull requests, where issue is s's and no start of it was written.
func (s *pullReads) read(issue string) {
	if issue == s.key && !s.started {
		s.reads++
	}
}

func (s *pullReads) PullRequestOfTask(ctx context.Context, tx pgx.Tx, task record.TaskID) (*record.PullRequest, error) {
	s.read(task.Issue())
	return s.Store.PullRequestOfTask(ctx, tx, task)
}

func (s *pullReads) PullRequestOfRun(ctx context.Context, tx pgx.Tx, ref record.StepRef) (*record.PullRequest, error) {
	s.read(ref.Issue())
	return s.Store.PullRequestOfRun(ctx, tx, ref)
}

func (s *pullReads) PullRequestOfLatestRun(ctx context.Context, tx pgx.Tx, task record.TaskID, place record.TaskPlace) (*record.PullRequest, bool, error) {
	pr, ran, err := s.Store.PullRequestOfLatestRun(ctx, tx, task, place)
	if ran {
		s.read(task.Issue())
	}
	return pr, ran, err
}

func (s *pullReads) PullRequestRowOfTask(ctx context.Context, tx pgx.Tx, task record.TaskID) (*record.PullRequest, error) {
	s.read(task.Issue())
	return s.Store.PullRequestRowOfTask(ctx, tx, task)
}

func (s *pullReads) PullRequestRowOfRun(ctx context.Context, tx pgx.Tx, ref record.StepRef) (*record.PullRequest, error) {
	s.read(ref.Issue())
	return s.Store.PullRequestRowOfRun(ctx, tx, ref)
}

func (s *pullReads) PullRequestRowOfLatestRun(ctx context.Context, tx pgx.Tx, task record.TaskID, place record.TaskPlace) (*record.PullRequest, bool, error) {
	pr, ran, err := s.Store.PullRequestRowOfLatestRun(ctx, tx, task, place)
	if ran {
		s.read(task.Issue())
	}
	return pr, ran, err
}

func (s *pullReads) MergePullRequest(ctx context.Context, tx pgx.Tx, issue string) (*record.PullRequest, error) {
	s.read(issue)
	return s.Store.MergePullRequest(ctx, tx, issue)
}

func (s *pullReads) MergePullRequestRow(ctx context.Context, tx pgx.Tx, issue string) (*record.PullRequest, error) {
	s.read(issue)
	return s.Store.MergePullRequestRow(ctx, tx, issue)
}

func (s *pullReads) MergeRunPullRequestRow(ctx context.Context, tx pgx.Tx, issue string) (*record.PullRequest, error) {
	s.read(issue)
	return s.Store.MergeRunPullRequestRow(ctx, tx, issue)
}

func (s *pullReads) TaskPullRequests(ctx context.Context, tx pgx.Tx, issue string) ([]record.PullRequest, error) {
	s.read(issue)
	return s.Store.TaskPullRequests(ctx, tx, issue)
}

func (s *pullReads) TaskPullRequestRows(ctx context.Context, tx pgx.Tx, issue string) ([]record.PullRequest, error) {
	s.read(issue)
	return s.Store.TaskPullRequestRows(ctx, tx, issue)
}

func (s *pullReads) PullRequestOnBranch(ctx context.Context, tx pgx.Tx, issue, branch string) (*record.PullRequest, error) {
	s.read(issue)
	return s.Store.PullRequestOnBranch(ctx, tx, issue, branch)
}

func (s *pullReads) PullRequestRowOnBranch(ctx context.Context, tx pgx.Tx, issue, branch string) (*record.PullRequest, error) {
	s.read(issue)
	return s.Store.PullRequestRowOnBranch(ctx, tx, issue, branch)
}

func (s *pullReads) EnqueueStart(ctx context.Context, tx pgx.Tx, row record.OutboxRow) error {
	if row.Issue == s.key {
		s.started = true
	}
	return s.Store.EnqueueStart(ctx, tx, row)
}

// countsPullReads makes engine count, from now on, the reads of the pull requests of key up to the
// first start of key it writes (pullReads), and answers the count.
func countsPullReads(engine *Engine, key string) *pullReads {
	reads := &pullReads{Store: engine.store, key: key}
	engine.store = reads
	return reads
}

// A start reads the pull request of its task once in its transaction, up to the start it writes:
// a handler that judged its move on that row hands it on (readPull), and the started step's task
// names that row (Standing.pull) with no read of its own; a start whose handler read none reads it
// once where its standing is composed (standingPart). Of the example plan, the implementer's
// completion of c, which starts c's review through the transition, reads c's row once; so does the
// tester's pass of an issue with no plan rows, which starts its review on the row of the issue's
// merge; the retry of its held implementing, which starts its implementer again (retryPhase,
// restart); and a person's todo on the root a plan of one task holds for its stopped task, which
// restarts the task at its first step on the row the guard of open children read
// (startAtFirstStep, childrenHoldingTaskStart). The release of the example plan's task that merges,
// e, held for its children at its retro, reads e's row once, at its standing (StartHeldRetro, which
// reads none of its own), and names e's #5, not a's #1 on the issue's own branch. Each start names
// the row it read, once. The merge forward a move asks after its start reads the whole record of
// that pull request again (mergeForwardOnEntry), which it writes; that read is the merge forward's,
// after the start, and the count stops at the start.
//
// The fault it catches is a start that reads the row again for its text after its handler read
// it, two reads of one row up to one start (its control: standingPart reading the row whatever its
// caller read, under which the first four each read it twice), and a release of a held retro that
// names the issue's own pull request in place of its task's (its control: StartHeldRetro reading the
// pull request on the issue's own branch, record.Store.PullRequestRowOnBranch, and handing it to
// its start, under which it reads twice and names #1).
func TestAStartReadsItsTasksPullRequestOnce(t *testing.T) {
	t.Parallel()
	readsOnce := func(t *testing.T, who string, reads *pullReads, task string, number int) {
		t.Helper()
		if reads.reads != 1 {
			t.Fatalf("the %s read the pull requests of %s %d times up to its start, want once", who, reads.key, reads.reads)
		}
		namesOnce(t, who, task, number)
	}
	done := func(at int) exampleStand { return exampleStand{state: record.TaskDone, place: stepPlace(at)} }
	waiting := exampleStand{state: record.TaskWaiting}

	t.Run("a completion that starts the next step of its task", func(t *testing.T) {
		pool, engine := migratedPool(t), textEngine()
		root := seedExamplePlan(t, pool, phase.Implementing, map[string]exampleStand{
			"a": done(2), "b": done(3), "c": {state: record.TaskRunning, place: stepPlace(1)}, "d": waiting, "e": waiting,
		})
		reads := countsPullReads(engine, root.Key)

		mustTake(t, "the implementer's completion of c", applyFacts(t, pool, engine)("implement-c",
			completedBy(t, root.Key, claim.RoleImplementer, "implementer", "c", "")))

		reviewer := lastStart(t, pool, root.Key, claim.RoleReviewer)
		if !strings.Contains(reviewer, " Task: c. Step 2 of 2: reviewer:r.") {
			t.Fatalf("the reviewer's start = %q, want c's review", reviewer)
		}
		readsOnce(t, "implementer's completion of c", reads, reviewer, 3)
	})

	t.Run("a completion of an issue with no plan rows", func(t *testing.T) {
		pool, engine := migratedPool(t), textEngine()
		root := stepRoot(t, pool, phase.Testing)
		seedAt(t, pool, root, phase.Testing)
		// The tester's completion names the pull request's head, which a check state is keyed by,
		// so the pull request stands at a full commit.
		pr := recordedPR(t, pool, root.Key)
		pr.HeadSHA = headOne
		seedPR(t, pool, pr)
		reads := countsPullReads(engine, root.Key)

		completes(t, pool, engine, claim.RoleTester, "test", 1)

		readsOnce(t, "tester's pass", reads, lastStart(t, pool, root.Key, claim.RoleReviewer), 42)
	})

	t.Run("the retry of a held phase of an issue with no plan rows", func(t *testing.T) {
		pool, engine := migratedPool(t), textEngine()
		root := stepRoot(t, pool, phase.Implementing)
		root.Phase, root.Hold = phase.Held, &record.Hold{From: phase.Implementing}
		seedAt(t, pool, root, phase.Held)
		reads := countsPullReads(engine, root.Key)

		mustTake(t, "the retry", applyFacts(t, pool, engine)("retry", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision,
			Reason: "the claim failed"}))

		readsOnce(t, "retry", reads, lastStart(t, pool, root.Key, claim.RoleImplementer), 42)
	})

	t.Run("the restart of the stopped task of a plan of one", func(t *testing.T) {
		pool, engine := migratedPool(t), textEngine()
		root := stoppedAtTesting(t, pool, engine)
		reads := countsPullReads(engine, root.Key)

		mustTake(t, "the todo", applyFacts(t, pool, engine)("todo", personsTodo(root.Key)))

		implementer := lastStart(t, pool, root.Key, claim.RoleImplementer)
		if !strings.Contains(implementer, restartedBy) {
			t.Fatalf("the implementer's start = %q, want the restart's, holding %q", implementer, restartedBy)
		}
		readsOnce(t, "todo's restart", reads, implementer, 42)
	})

	t.Run("the release of a held retro of the task that merges", func(t *testing.T) {
		pool, engine := migratedPool(t), textEngine()
		root := seedExamplePlan(t, pool, phase.Admitted, map[string]exampleStand{"a": done(2), "b": done(3), "c": done(2), "d": done(2),
			"e": {state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceRetro}}})
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		seedRecord(t, pool, func(tx pgx.Tx) error {
			records := record.NewStore()
			if err := records.HoldTask(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, "e"), record.HoldForChildren); err != nil {
				return err
			}
			_, err := tx.Exec(t.Context(), `update issues set phase = 'held', held_from = 'retro', hold_reason = 'children' where key = $1`, root.Key)
			return err
		})
		reads := countsPullReads(engine, root.Key)

		var started bool
		applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			issue, err := engine.store.Issue(ctx, tx, root.Key)
			if err != nil {
				return err
			}
			started, err = engine.StartHeldRetro(ctx, tx, *issue)
			return err
		})

		if !started {
			t.Fatalf("StartHeldRetro(%s) = false, want true: e's held retro is released, nothing holding it", root.Key)
		}
		retro := lastStart(t, pool, root.Key, claim.RoleImplementer)
		if !strings.Contains(retro, " Phase: retro. Task: e.") {
			t.Fatalf("the implementer's start = %q, want e's retro", retro)
		}
		readsOnce(t, "release of e's held retro", reads, retro, 5)
	})
}
