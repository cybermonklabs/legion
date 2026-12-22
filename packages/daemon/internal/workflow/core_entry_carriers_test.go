package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	gotoken "go/token"
	"log/slog"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

// The S7 entry carriers (INFRA-3570) in the engine's real fact transaction, over the real record,
// outbox and workflow core adapter: the core alone decides, at an actual entry into a merge, the
// owner's sign-off the entry consumes and the credit its merger's start carries, the retro beside
// the merge it opens, and, from the move writer's observation of each entry (CoreEvents.Entry), the
// merge-forward work of the place entered; the engine only writes them.

// recordedEntries is the engine's door to the workflow core keeping each entry observation the
// engine raises (CoreEvents.Entry), with the outbox's last row id as the fact's transaction held it
// then, before it hands the observation on to the door. Every other event goes through the door.
type recordedEntries struct {
	CoreEvents
	entries []recordedEntry
}

type recordedEntry struct {
	issue, key string
	entry      coreworkflow.EntryApplied
	// outboxMark is the last outbox row id the fact's transaction held when the engine raised it.
	outboxMark int64
}

// Entry keeps the observation, then hands it to the door.
func (r *recordedEntries) Entry(ctx context.Context, tx pgx.Tx, issue, key string, e coreworkflow.EntryApplied) error {
	seen := recordedEntry{issue: issue, key: key, entry: e}
	if err := tx.QueryRow(ctx, `select coalesce(max(id), 0) from outbox`).Scan(&seen.outboxMark); err != nil {
		return err
	}
	r.entries = append(r.entries, seen)
	if door, ok := r.CoreEvents.(interface {
		Entry(context.Context, pgx.Tx, string, string, coreworkflow.EntryApplied) error
	}); ok {
		return door.Entry(ctx, tx, issue, key, e)
	}
	return nil
}

// of is each kept observation of issue's task.
func (r *recordedEntries) of(issue, task string) []recordedEntry {
	var got []recordedEntry
	for _, seen := range r.entries {
		if seen.issue == issue && seen.entry.Task == task {
			got = append(got, seen)
		}
	}
	return got
}

// at is each kept observation of issue's task at place: the walk to a merge also observes the task's
// first start and each move before it, so a check of the entry into one place reads that place's.
func (r *recordedEntries) at(issue, task string, place int64) []recordedEntry {
	var got []recordedEntry
	for _, seen := range r.of(issue, task) {
		if seen.entry.Place == place {
			got = append(got, seen)
		}
	}
	return got
}

// recordEntries puts a recordedEntries before engine's door to the workflow core.
func recordEntries(engine *Engine) *recordedEntries {
	door := &recordedEntries{CoreEvents: engine.coreEvents}
	engine.coreEvents = door
	return door
}

// newEntryRig is newRetroRig whose engine logs to the buffer it answers, with its entry
// observations recorded (recordEntries).
func newEntryRig(t *testing.T) (*retroRig, *recordedEntries, *testlog.Buffer) {
	t.Helper()
	pool := migratedPool(t)
	clock := &checkClock{now: retroOpened}
	logged := &testlog.Buffer{}
	engine := New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateOff.Steps(), Linger: time.Hour,
		ProductionCheckBound: 48 * time.Hour, ProductionCheckRole: claim.RoleTester, ReviewAppLogin: testReviewApp, Repositories: testRepositories,
		Clock: clock.Now}, slog.New(slog.NewJSONHandler(logged, nil)), testCore)
	entries := recordEntries(engine)
	return &retroRig{pool: pool, engine: engine, clock: clock, seq: 10, apply: applyFacts(t, pool, engine)}, entries, logged
}

// coreTasks is the tasks of key as the workflow core loads them now, with what the runner keeps of
// key (committedCoreState), each at the place the core numbers.
func coreTasks(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) []coreworkflow.Task {
	t.Helper()
	return committedCoreState(t, pool, engine, key).Tasks
}

// coreTaskOf is task of key as the workflow core loads it now.
func coreTaskOf(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, task string) coreworkflow.Task {
	t.Helper()
	tasks := coreTasks(t, pool, engine, key)
	i := slices.IndexFunc(tasks, func(c coreworkflow.Task) bool { return c.ID == task })
	if i < 0 {
		t.Fatalf("the workflow core loads no task %q of %s among %+v", task, key, tasks)
	}
	return tasks[i]
}

// checkOneEntry fails t, and goes on, unless entries holds one observation of key's task at the place
// the core numbers its merge, a move into it at generation, kept after each retro start of the issue
// the outbox holds after mark (the retro was given before the observation).
func checkOneEntry(t *testing.T, r *retroRig, entries *recordedEntries, key, task string, generation int64, mark int64) {
	t.Helper()
	merged := coreTaskOf(t, r.pool, r.engine, key, task)
	seen := entries.at(key, task, merged.At)
	want := coreworkflow.EntryApplied{Generation: generation, Task: task, Place: merged.At, Kind: coreworkflow.EntryMove}
	if len(seen) != 1 || seen[0].entry != want {
		t.Errorf("the engine raised the entry observations %+v of %s's task %q; want the one %+v", seen, key, task, want)
		return
	}
	var retros, before int
	if err := r.pool.QueryRow(t.Context(), `select count(*), count(*) filter (where id <= $3) from outbox
		where issue = $1 and kind = 'supervise' and id > $2 and payload->>'op' = 'start' and (payload->>'retroRun') is not null`,
		key, mark, seen[0].outboxMark).Scan(&retros, &before); err != nil {
		t.Fatal(err)
	}
	if retros != before {
		t.Errorf("of the %d retro starts since the move, %d were queued before the entry's observation; want each before it", retros, before)
	}
}

// savedStart is what the record keeps of task's start for after its wait (record.WaitedStart on
// plan_tasks): its wait, the sign-off credit it keeps, the unproved reason it keeps (nil for none:
// plan_tasks.start_sign_off_unproved, which no release before S7 holds) and the deferred
// merge-forward ask it keeps (nil for none: plan_tasks.start_forward_ask).
type savedStart struct {
	wait         string
	afterSignOff bool
	unproved     *string
	forwardAsk   *string
}

func savedStartOf(t *testing.T, pool *pgxpool.Pool, key, task string) savedStart {
	t.Helper()
	var s savedStart
	if err := pool.QueryRow(t.Context(), `select coalesce(pt.step_wait::text, ''), coalesce(pt.start_after_sign_off, false),
		to_jsonb(pt) ->> 'start_sign_off_unproved', (to_jsonb(pt) -> 'start_forward_ask')::text
		from plan_tasks pt where pt.issue = $1 and pt.generation = 1 and pt.task = $2`, key, task).Scan(&s.wait, &s.afterSignOff, &s.unproved, &s.forwardAsk); err != nil {
		t.Fatalf("read the saved start of %s's task %s: %v", key, task, err)
	}
	return s
}

// unprovedStartReasons is the reason of each UnprovedStartLine in logged, in order.
func unprovedStartReasons(t *testing.T, logged *testlog.Buffer) []string {
	t.Helper()
	reasons := []string{}
	for line := range strings.SplitSeq(logged.String(), "\n") {
		if line == "" {
			continue
		}
		var entry struct{ Msg, Reason string }
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("decode the journal line %q: %v", line, err)
		}
		if entry.Msg == UnprovedStartLine {
			reasons = append(reasons, entry.Reason)
		}
	}
	return reasons
}

// mergerStartsOf is each start of task's merger the outbox holds for key.
func mergerStartsOf(t *testing.T, pool *pgxpool.Pool, key, task string) []record.SuperviseRequest {
	t.Helper()
	var got []record.SuperviseRequest
	for _, s := range roleStartsOf(t, pool, key, claim.RoleMerger) {
		if s.PlanTask == task {
			got = append(got, s)
		}
	}
	return got
}

// busyMergeOfTwo seeds on r the root LEGION-208, generation 1, in its run, of today's line (a
// retro place before each merge) where todays, else of the retro beside the merge, with the owner's
// plan of two tasks on the steps implementer, reviewer and the owner's acceptance: b stands at its
// merge with its merger at work, holding the merger's one agent (D4), and a, which needs b and so is
// the plan's task that merges (record.MergingTaskOf), stands at aAt (its owner's acceptance or its
// retro). The engine's walk gives the merge to a alone (Walk.Merges), and this base's loader gives a
// task another task needs a merge place only where it is the one the issue's verifying stands over
// (corerun/workflowcore's linesOf: PlanTask.VerifyingOver), so b is marked so: the core then reads
// b at its merge, running, its merger's agent held (mergerHeld), as two merges of a plan occupy the
// one merger (several merges' D4, core/workflow's TestTwoMergesOfOnePlanShareTheirMergersAgentOneAtATime).
// a is on the issue's branch with its open pull request #42 at headOne, confirmed conflicting at
// that head where conflicting; b is on its own branch with #45 open. The step each task stands at
// has its run open, as the start that put it there opened it, so no boot pass opens one
// (OpenUncountedRuns). It answers the issue's key.
func busyMergeOfTwo(t *testing.T, r *retroRig, todays bool, aAt record.TaskPlace, conflicting bool) string {
	t.Helper()
	root := stepRoot(t, r.pool, phase.Merging)
	key, generation := root.Key, root.Generation
	steps := []string{"implementer", "reviewer", "acceptance:owner"}
	seedTasks(t, r.pool, key, generation,
		planTask{id: "a", needs: []string{"b"}, steps: steps, agents: []claim.Agent{"implementer", "reviewer", ""}, state: record.TaskRunning, place: aAt},
		planTask{id: "b", steps: steps, agents: []claim.Agent{"implementer-2", "reviewer-2", ""}, state: record.TaskRunning,
			place: record.TaskPlace{Kind: record.PlaceMerge}})
	seedRecord(t, r.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `update plan_tasks set merges = true, verifying_over = true where issue = $1 and generation = $2 and task = 'b'`,
			key, int64(generation)); err != nil {
			return err
		}
		return r.engine.store.MarkRunStarted(t.Context(), tx, key, generation, root.Tree, r.engine.now(), !todays)
	})
	standAsRows(t, r.pool, key)
	seedTaskBranch(t, r.pool, key, "a", claim.IssueBranch(key))
	seedTaskBranch(t, r.pool, key, "b", claim.IssueBranch(key)+".b")
	prA := record.PullRequest{Issue: key, Repo: root.GitHubRepo, Number: 42, Branch: claim.IssueBranch(key), HeadSHA: headOne, Base: "main",
		State: record.PullRequestOpen, Failing: []string{}}
	if conflicting {
		prA.ConflictingHead = headOne
	}
	seedPR(t, r.pool, prA)
	seedPR(t, r.pool, record.PullRequest{Issue: key, Repo: root.GitHubRepo, Number: 45, Branch: claim.IssueBranch(key) + ".b", HeadSHA: "head-b",
		Base: "main", State: record.PullRequestOpen, Failing: []string{}})
	project, err := claim.ProjectToken(root.Project)
	if err != nil {
		t.Fatal(err)
	}
	merger, err := claim.NewToken(project, key, claim.RoleMerger)
	if err != nil {
		t.Fatal(err)
	}
	started := r.engine.now().Add(-time.Hour)
	seedRunAt(t, r.pool, key, generation, record.StepPlace{Task: "b", Kind: record.PlaceMerge}, merger, record.RunEntry{Entry: 1}, started, true)
	switch aAt.Kind {
	case record.PlaceRetro:
		seedRunAt(t, r.pool, key, generation, record.StepPlace{Task: "a", Kind: record.PlaceRetro}, agentClaim(t, key, "implementer"),
			record.RunEntry{Entry: 2}, started, true)
	default:
		owner, err := record.OwnerClaim(root)
		if err != nil {
			t.Fatal(err)
		}
		seedRunAt(t, r.pool, key, generation, aAt.StepPlace("a"), owner, record.RunEntry{}, started, true)
	}
	return key
}

// releaseB stands b of key done at its merge, as its take leaves it (D2), its merger's run ended as
// its completion ends it, and applies a fact that writes the issue, whose settle hands the merger's
// agent on (CoreEvents.AgentAvailable).
func releaseB(t *testing.T, r *retroRig, key string) {
	t.Helper()
	seedRecord(t, r.pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		run, ran, err := records.LatestRun(ctx, tx, key, record.StepPlace{Task: "b", Kind: record.PlaceMerge})
		if err != nil || !ran || run.Mark != record.RunOpen {
			return fmt.Errorf("b's merger run = %+v (found %t), %v; want it open", run, ran, err)
		}
		if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `update plan_tasks set state = 'done' where issue = $1 and generation = 1 and task = 'b'`, key)
		return err
	})
	standAsRows(t, r.pool, key)
	factTx(t, r.pool, r.engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.engine.store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		return r.engine.WriteIssue(ctx, tx, *issue)
	})
}

// signsOffA applies the owner's sign-off of task a of key, taken.
func signsOffA(t *testing.T, r *retroRig, key string) {
	t.Helper()
	signOff := rootsSignOff(t, r.pool, r.engine, key)
	signOff.Task = "a"
	mustTake(t, "the owner's sign-off of a", r.apply("a-signed-off", signOff))
}

// requireWaitsForTheMerger fails t unless task a of key stands at its merge waiting for the
// merger's agent, which b's merge holds, its merger not started.
func requireWaitsForTheMerger(t *testing.T, r *retroRig, key string) savedStart {
	t.Helper()
	assertTask(t, tasksOfNoBoot(t, r.pool, key), "a", record.TaskRunning, record.TaskPlace{Kind: record.PlaceMerge})
	saved := savedStartOf(t, r.pool, key, "a")
	if saved.wait != string(record.StepWaitAgent) || len(mergerStartsOf(t, r.pool, key, "a")) != 0 {
		t.Fatalf("a's entry left its step waiting for %q with the merger's starts %+v; want it waiting for the merger's agent, b's, and no start",
			saved.wait, mergerStartsOf(t, r.pool, key, "a"))
	}
	return saved
}

// tasksOfNoBoot is each task of key's plan at generation 1 as the store holds it now, read in a
// transaction that writes nothing (tasksOf runs a boot pass and a fact's settle first).
func tasksOfNoBoot(t *testing.T, pool *pgxpool.Pool, key string) map[string]record.PlanTask {
	t.Helper()
	var stored *record.StoredPlan
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		var err error
		stored, err = record.NewStore().Plan(t.Context(), tx, key, 1)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if stored == nil {
		t.Fatalf("%s has no plan at generation 1", key)
	}
	return tasksIn(stored)
}

// A occupies the shared merger (b's merge holds its agent, D4) and B enters its merge. The entry
// deletes B's mark in its own transaction, and B's original start, saved for after the wait, keeps
// the credit the entry consumed: a proved mark's priority, which reaches the start the release
// makes; or an unproved mark's reason, in its own column of the saved start (nothing logged while
// the start waits), logged once when that start succeeds, with no priority. Planted faults: a
// consume on the start only, the saved credit replaced by a read of the deleted mark at the wake,
// the reason lost across the wait, the reason logged at the entry rather than after the start.
func TestMergeEntryConsumesTheExactSignOff(t *testing.T) {
	t.Parallel()
	marks := func(t *testing.T, pool *pgxpool.Pool, key string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(t.Context(), `select count(*) from step_sign_offs where issue = $1 and task = 'a'`, key).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	t.Run("an unproved mark: deleted at the busy entry, its reason kept on the held start, logged once after that start", func(t *testing.T) {
		t.Parallel()
		const reason = "the records prove neither that an earlier release's sign-off is owed nor that a move into merging used it"
		r, _, logged := newEntryRig(t)
		key := busyMergeOfTwo(t, r, true, record.TaskPlace{Kind: record.PlaceRetro}, false)
		execSQL(t, r.pool, `insert into step_sign_offs (issue, task, kind, place, generation, unproved, signed_at)
			values ($1, 'a', 'step', 3, 1, $2, $3)`, key, reason, r.engine.now().Add(-time.Hour))
		taskMoves(t, r.pool, r.engine, key, "a", TriggerRetroCompleted, "")
		saved := requireWaitsForTheMerger(t, r, key)
		if n := marks(t, r.pool, key); n != 0 {
			t.Errorf("after a's entry the record holds %d of its sign-offs; want none: the entry deletes its mark", n)
		}
		if saved.afterSignOff {
			t.Errorf("a's saved start keeps the sign-off's priority; want none for an unproved mark")
		}
		if saved.unproved == nil || *saved.unproved != reason {
			t.Errorf("a's saved start keeps the unproved reason %v; want %q kept for the start after the wait", saved.unproved, reason)
		}
		if got := unprovedStartReasons(t, logged); len(got) != 0 {
			t.Errorf("while a's start waits the journal holds the unproved starts %q; want none before the start succeeds", got)
		}
		logged.Reset()
		releaseB(t, r, key)
		starts := mergerStartsOf(t, r.pool, key, "a")
		if len(starts) != 1 || starts[0].AfterSignOff {
			t.Fatalf("after the release the outbox holds a's merger starts %+v; want one with no priority", starts)
		}
		if got := unprovedStartReasons(t, logged); !slices.Equal(got, []string{reason}) {
			t.Errorf("after a's start the journal holds the unproved starts %q; want the saved reason once", got)
		}
		if after := savedStartOf(t, r.pool, key, "a"); after.unproved != nil || after.wait != "" {
			t.Errorf("after a's start its saved start keeps the wait %q and the reason %v; want both cleared with it", after.wait, after.unproved)
		}
	})

	t.Run("a proved mark: deleted at the busy entry, its priority kept on the held start for the start after the release", func(t *testing.T) {
		t.Parallel()
		r, entries, _ := newEntryRig(t)
		key := busyMergeOfTwo(t, r, false, stepPlace(3), false)
		mark := lastOutboxID(t, r.pool)
		signsOffA(t, r, key)
		saved := requireWaitsForTheMerger(t, r, key)
		if n := marks(t, r.pool, key); n != 0 {
			t.Errorf("after a's entry the record holds %d of its sign-offs; want none: the entry consumed the mark its sign-off made", n)
		}
		if !saved.afterSignOff || saved.unproved != nil {
			t.Errorf("a's saved start keeps the priority %t and the reason %v; want the priority and no reason", saved.afterSignOff, saved.unproved)
		}
		checkOneEntry(t, r, entries, key, "a", 1, mark)
		releaseB(t, r, key)
		if starts := mergerStartsOf(t, r.pool, key, "a"); len(starts) != 1 || !starts[0].AfterSignOff {
			t.Fatalf("after the release the outbox holds a's merger starts %+v; want one marked after the sign-off", starts)
		}
		if starts := mergerStartsOf(t, r.pool, key, "b"); slices.ContainsFunc(starts, func(s record.SuperviseRequest) bool { return s.AfterSignOff }) {
			t.Errorf("b's merger starts %+v carry a's priority; want none", starts)
		}
	})
}

// The entry into the merge of a line of the retro beside the merge opens the entering task's retro
// before the move writer's observation of that entry is raised, on the owner's sign-off that starts
// the merger and on one whose pull request GitHub merged already, which takes the merge: one
// observation of the move into the merge each, naming the task, its generation and the place the
// core numbers. Planted faults: the retro deferred past the entry, no observation of the entry, two.
func TestMergeEntryOpensOneRetroBeforeTakingMerge(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	t.Run("the sign-off that starts the merger", func(t *testing.T) {
		t.Parallel()
		r, entries, _ := newEntryRig(t)
		r.root(t, phase.Admitted)
		r.runTo(t, key, phase.Accepting)
		mark := lastOutboxID(t, r.pool)
		r.walkTo(t, key, phase.Merging)
		assertMergerBesideTheRetro(t, r.pool, key, 1, mark)
		tasks := coreTasks(t, r.pool, r.engine, key)
		if len(tasks) != 1 {
			t.Fatalf("the workflow core loads the tasks %+v of %s; want one", tasks, key)
		}
		checkOneEntry(t, r, entries, key, tasks[0].ID, 1, mark)
	})
	t.Run("the sign-off that takes a merge already made", func(t *testing.T) {
		t.Parallel()
		r, entries, _ := newEntryRig(t)
		r.root(t, phase.Admitted)
		r.runTo(t, key, phase.Accepting)
		r.apply("merged-42", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42"})
		issueStandsIn(t, r.pool, key, phase.Accepting)
		mark := lastOutboxID(t, r.pool)
		if result := signsOff(t, r.pool, r.engine, key); result.Refusal != nil {
			t.Fatalf("the sign-off was refused: %+v", result.Refusal)
		}
		issueStandsIn(t, r.pool, key, phase.Verifying)
		supervises := supervisesSince(t, r.pool, key, mark)
		if mergers, retros := phaseStartsOf(supervises, phase.Merging), retroStartsOf(supervises); len(mergers) != 0 || len(retros) != 1 {
			t.Fatalf("the take started the mergers %+v and the retros %+v; want no merger and one retro", mergers, retros)
		}
		tasks := coreTasks(t, r.pool, r.engine, key)
		if len(tasks) != 1 {
			t.Fatalf("the workflow core loads the tasks %+v of %s; want one", tasks, key)
		}
		checkOneEntry(t, r, entries, key, tasks[0].ID, 1, mark)
	})
}

// The retro's completion moves the task into its merge at a confirmed conflict: the merger is asked
// the merge forward once, merge-next (the engine's writer), on the move writer's one observation of
// that entry, which names the task at the place the core numbers its merge. Planted faults: no
// observation of the entry, the merge-forward work decided off the observation.
func TestEntryMergeForwardActions(t *testing.T) {
	t.Parallel()
	pool := plannedConflictIssue(t, phase.Retro, record.PullRequest{ConflictingHead: conflictHead}, "implementer", "tester")
	engine := readsAfter(time.Hour)
	entries := recordEntries(engine)
	applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer,
		Claim: seededClaim(t, claim.RoleImplementer), Summary: "retro done", Commit: conflictHead})
	if got := issuePhase(t, pool); got != phase.Merging {
		t.Fatalf("after the retro's completion, phase = %s, want merging", got)
	}
	if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, []record.MergeForwardMessage{mergerAsked()}) {
		t.Errorf("entering merging at the confirmed conflict queued %+v, want only %+v", got, mergerAsked())
	}
	a := coreTaskOf(t, pool, engine, "LEGION-208", "a")
	want := coreworkflow.EntryApplied{Generation: 1, Task: "a", Place: a.At, Kind: coreworkflow.EntryMove}
	if seen := entries.of("LEGION-208", "a"); len(seen) != 1 || seen[0].entry != want {
		t.Errorf("the engine raised the entry observations %+v; want the one %+v", seen, want)
	}
}

// A occupies the shared merger and B enters its merge at a confirmed conflict on B's own pull
// request, waiting for the merger's agent: the core's ask of the merger is recorded on B's row and
// kept with B's original saved start (plan_tasks.start_forward_ask), and nothing is sent to the
// merger's launch while it serves A. Planted faults: a send to the occupant's launch, the intent
// lost from the saved start.
func TestBusyMergeEntryDoesNotUseTheOccupyingSiblingsAsk(t *testing.T) {
	t.Parallel()
	r, entries, _ := newEntryRig(t)
	key := busyMergeOfTwo(t, r, false, stepPlace(3), true)
	mark := lastOutboxID(t, r.pool)
	signsOffA(t, r, key)
	saved := requireWaitsForTheMerger(t, r, key)
	if got := mergeForwardMessages(t, r.pool); len(got) != 0 {
		t.Errorf("a's entry while b holds the merger queued the merge-forward messages %+v; want none sent to the launch that serves b", got)
	}
	if ask := recordedPRNumbered(t, r.pool, key, 42).MergeForward; ask == nil || ask.Asked() != claim.RoleMerger || ask.Head != headOne ||
		ask.Phase != phase.Merging || ask.Why != record.ConflictMergeNext {
		t.Errorf("a's pull request #42 holds the ask %+v; want the merger's at %s in merging, merge-next", ask, headOne)
	}
	if saved.forwardAsk == nil || !strings.Contains(*saved.forwardAsk, "42") || !strings.Contains(*saved.forwardAsk, headOne) {
		t.Errorf("a's saved start keeps the deferred ask %v; want #42's merger ask at %s kept for its start", saved.forwardAsk, headOne)
	}
	if b := recordedPRNumbered(t, r.pool, key, 45); b.MergeForward != nil {
		t.Errorf("b's pull request #45 holds the ask %+v; want none: a's entry asks nothing of b's", b.MergeForward)
	}
	checkOneEntry(t, r, entries, key, "a", 1, mark)
}

// recordedPRNumbered is key's pull request number as the record holds it.
func recordedPRNumbered(t *testing.T, pool *pgxpool.Pool, key string, number int) record.PullRequest {
	t.Helper()
	var pr *record.PullRequest
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		var err error
		pr, err = record.NewStore().PullRequestByNumber(t.Context(), tx, "sjawhar/legion", number)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if pr == nil || pr.Issue != key {
		t.Fatalf("the record holds no pull request #%d of %s: %+v", number, key, pr)
	}
	return *pr
}

// One write-only path writes a core move: the engine's move writer makes no sign-off, retro or
// merge-forward judgment of its own, so none of the decision functions survives in this package's
// source (startMove, its moveStart, followsSignOff, withdrawStaleAsk, withdrawUnowed,
// askMergerAtEntry, mergeForwardOnEntry), and the door a core move enters by (EnterStep) reaches
// no arrive, the writer of the moves that carry no core move. A core move into the merge is
// written once and observed once, and the retry of the merge held for its failed merger, which
// sends the entry again, raises no observation. Its controls: the source walk finds arrive and
// EnterStep themselves, and the writes it counts are there.
func TestCoreMoveHasOneWriter(t *testing.T) {
	t.Parallel()
	t.Run("no decision function survives and the core move's door reaches no arrive", func(t *testing.T) {
		t.Parallel()
		files, err := filepath.Glob("*.go")
		if err != nil {
			t.Fatal(err)
		}
		declared := map[string]bool{}
		var enterStepCalls []string
		seen := 0
		fset := gotoken.NewFileSet()
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			seen++
			parsed, err := parser.ParseFile(fset, file, nil, 0)
			if err != nil {
				t.Fatalf("parse %s: %v", file, err)
			}
			for _, decl := range parsed.Decls {
				switch d := decl.(type) {
				case *ast.FuncDecl:
					declared[d.Name.Name] = true
					if d.Name.Name != "EnterStep" || d.Recv == nil || d.Body == nil {
						continue
					}
					ast.Inspect(d.Body, func(node ast.Node) bool {
						if call, ok := node.(*ast.CallExpr); ok {
							switch fn := call.Fun.(type) {
							case *ast.Ident:
								enterStepCalls = append(enterStepCalls, fn.Name)
							case *ast.SelectorExpr:
								enterStepCalls = append(enterStepCalls, fn.Sel.Name)
							}
						}
						return true
					})
				case *ast.GenDecl:
					for _, spec := range d.Specs {
						if ts, ok := spec.(*ast.TypeSpec); ok {
							declared[ts.Name.Name] = true
						}
					}
				}
			}
		}
		if seen == 0 || !declared["arrive"] || !declared["EnterStep"] || len(enterStepCalls) == 0 {
			t.Fatalf("UNKNOWN: the source walk read %d files, found arrive %t, EnterStep %t and %d calls in EnterStep; it cannot judge the writer",
				seen, declared["arrive"], declared["EnterStep"], len(enterStepCalls))
		}
		for _, name := range []string{"startMove", "moveStart", "followsSignOff", "withdrawStaleAsk", "withdrawUnowed", "askMergerAtEntry", "mergeForwardOnEntry"} {
			if declared[name] {
				t.Errorf("the package still declares %s; want it deleted: the core decides what it decided", name)
			}
		}
		for _, name := range []string{"arrive", "startMove"} {
			if slices.Contains(enterStepCalls, name) {
				t.Errorf("EnterStep calls %s; want the core move written by the one write-only writer", name)
			}
		}
	})
	t.Run("a core move into the merge is observed once, and the held merge's retry observes no entry", func(t *testing.T) {
		t.Parallel()
		const key = "LEGION-208"
		r, entries, _ := newEntryRig(t)
		r.root(t, phase.Admitted)
		r.runTo(t, key, phase.Accepting)
		mark := lastOutboxID(t, r.pool)
		r.walkTo(t, key, phase.Merging)
		if mergers := phaseStartsOf(supervisesSince(t, r.pool, key, mark), phase.Merging); len(mergers) != 1 {
			t.Fatalf("the move into the merge started the mergers %+v; want one", mergers)
		}
		tasks := coreTasks(t, r.pool, r.engine, key)
		if len(tasks) != 1 {
			t.Fatalf("the workflow core loads the tasks %+v of %s; want one", tasks, key)
		}
		checkOneEntry(t, r, entries, key, tasks[0].ID, 1, mark)
		outboxRan(t, r.pool)
		holdFrom(t, r.pool, key, phase.Merging)
		retry := lastOutboxID(t, r.pool)
		applyRefusingNothing(t, r.pool, r.engine, intake.RetryOrEscalate{Issue: key, Decision: intake.RetryDecision, Reason: "the merger failed"})
		assertPhase(t, r.pool, phase.Merging)
		if mergers := phaseStartsOf(supervisesSince(t, r.pool, key, retry), phase.Merging); len(mergers) != 1 || !mergers[0].ResendEntry {
			t.Fatalf("the held merge's retry started the mergers %+v; want the entry sent again once", mergers)
		}
		if seen := entries.at(key, tasks[0].ID, tasks[0].At); len(seen) != 1 {
			t.Errorf("after the held merge's retry the engine raised the entry observations %+v; want still the one of the move", seen)
		}
		if retros := retroStartsOf(supervisesSince(t, r.pool, key, retry)); len(retros) != 0 {
			t.Errorf("the held merge's retry started the retros %+v; want none", retros)
		}
	})
}

// The ready path's starts raise the entry observation of their own kind after the start, so the
// core judges each one's merge forward (entryApplied) and the engine judges none: the gate's first
// start of a task raises one EntryApplied{first_start} at the place it started, and a person's
// restart of a task its owner stopped raises one EntryApplied{restart_from_stop} at step 1. Planted
// faults it catches: a first start or a restart that raises no observation, or one of another kind.
func TestTheReadyPathRaisesEachStartsOwnEntry(t *testing.T) {
	t.Parallel()
	t.Run("the gate's first start raises first_start", func(t *testing.T) {
		t.Parallel()
		const key = "LEGION-208"
		r, entries, _ := newEntryRig(t)
		r.root(t, phase.Admitted)
		generation := issueRecord(t, r.pool, key).Generation
		seedStepsPlan(t, r.pool, key, generation, "implementer", "tester")
		firstStep(t, r.pool, r.engine, key)
		if a := coreTaskOf(t, r.pool, r.engine, key, "a"); a.At != 1 || a.State != coreworkflow.TaskRunning {
			t.Fatalf("control: the first start left task a of %s at %d, %s; want it running at its first step", key, a.At, a.State)
		}
		want := coreworkflow.EntryApplied{Generation: int64(generation), Task: "a", Place: 1, Kind: coreworkflow.EntryFirstStart}
		if seen := entries.of(key, "a"); len(seen) != 1 || seen[0].entry != want {
			t.Errorf("the first start raised the entry observations %+v; want the one %+v", seen, want)
		}
	})
	t.Run("the restart of a stopped task raises restart_from_stop", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := gatedStepEngine(config.DesignGateRootIssues, nil)
		entries := recordEntries(engine)
		root := stoppedWithItsGateOpen(t, pool, engine)
		before := len(entries.entries)
		restartsAtStepOne(t, pool, engine, root.Key)
		var seen []recordedEntry
		for _, e := range entries.entries[before:] {
			if e.issue == root.Key {
				seen = append(seen, e)
			}
		}
		want := coreworkflow.EntryApplied{Generation: int64(root.Generation), Task: "a", Place: 1, Kind: coreworkflow.EntryRestartFromStop}
		if len(seen) != 1 || seen[0].entry != want {
			t.Errorf("the restart raised the entry observations %+v; want the one %+v", seen, want)
		}
	})
}

// readyEventsKept counts the core_events rows the runner keeps under the keys of the ready events
// (workflowcore.ReadyKey, ReadyFirstStartKey): a spent key would leave one, and its event again would
// be answered from it, never reaching the core.
func readyEventsKept(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `select count(*) from core_events where key like 'ready:%' or key like 'ready-first-start:%'`).Scan(&n); err != nil {
		t.Fatalf("count the kept ready events: %v", err)
	}
	return n
}

// The workflow core selects the ready tasks from the record's stored rows, at the triggers that
// made them ready, and the engine writes only the starts it selects.
//
//   - The gate's opening starts the tasks whose stored needs are done, their joins queued in task key
//     order whatever order the rows were written in; a task whose need left, or names no task of
//     the plan, waits; and no finished task starts again.
//   - A version's selection runs after its stopped tasks: a done need lets its dependent start on
//     every plan, a passed need only on a plan that attests. A changed stopped task that needs a task
//     waits at no act, its pass raised and its stop's reason gone, and the same selection starts it
//     where its need lets it, as an ordinary first start that names the version's reason; a stopped
//     task the version does not change stays stopped.
//   - A settle that made no task pass starts nothing, even of a task whose needs are done.
//   - The ready event spends no key: its replay reaches the core, which starts nothing again, and a
//     later trigger under the same key starts the task it made ready, once.
//
// The faults it catches: a need that left or a passed need on an earlier plan letting a task start,
// selection out of key order, a restart that judges its needs itself, a settle that selects without
// a completion, and a ready key that is spent.
func TestReadySelectionUsesStoredNeedsAndTrigger(t *testing.T) {
	t.Parallel()
	t.Run("the gate starts only tasks whose stored needs are done", func(t *testing.T) {
		t.Parallel()
		pool, engine := migratedPool(t), returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		// Legacy rows read at the gate's opening, rather than a plan registration that takes no missing need.
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "z", steps: []string{"implementer:z"}, agents: []claim.Agent{"impl-z"}, needs: []string{"done"}, state: record.TaskWaiting},
			planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, needs: []string{"done"}, state: record.TaskWaiting},
			planTask{id: "done", steps: []string{"implementer:done"}, agents: []claim.Agent{"impl-done"}, state: record.TaskDone, place: stepPlace(1)},
			planTask{id: "left", steps: []string{"implementer:left"}, agents: []claim.Agent{"impl-left"}, state: record.TaskLeft, place: stepPlace(1)},
			planTask{id: "needs-left", steps: []string{"implementer:needs-left"}, agents: []claim.Agent{"impl-needs-left"}, needs: []string{"left"},
				state: record.TaskWaiting},
			planTask{id: "needs-missing", steps: []string{"implementer:needs-missing"}, agents: []claim.Agent{"impl-needs-missing"},
				needs: []string{"missing"}, state: record.TaskWaiting},
			planTask{id: "finish", steps: []string{"implementer:finish"}, agents: []claim.Agent{"impl-finish"},
				needs: []string{"a", "z", "needs-left", "needs-missing"}, state: record.TaskWaiting})
		seedTaskBranch(t, pool, root.Key, "done", claim.IssueBranch(root.Key))
		seedTaskBranch(t, pool, root.Key, "left", claim.IssueBranch(root.Key)+".left")

		firstStepRaw(t, pool, engine, root.Key)

		tasks := tasksOf(t, pool, engine, root.Key)
		assertWaits(t, tasks, "a", stepPlace(1), record.StepWaitJoin)
		assertWaits(t, tasks, "z", stepPlace(1), record.StepWaitJoin)
		if got, want := joinRowsOf(t, pool, root.Key), []string{"a at 1", "z at 1"}; !slices.Equal(got, want) {
			t.Errorf("the gate's opening queued joins %v, want %v in task key order", got, want)
		}
		assertTask(t, tasks, "done", record.TaskDone, stepPlace(1))
		assertTask(t, tasks, "left", record.TaskLeft, stepPlace(1))
		assertTask(t, tasks, "needs-missing", record.TaskWaiting, record.TaskPlace{})
		assertTask(t, tasks, "needs-left", record.TaskWaiting, record.TaskPlace{})
	})
	for _, tc := range []struct {
		name    string
		pool    func(*testing.T) *pgxpool.Pool
		attests bool
		joins   []string
	}{
		{name: "a version's selection on an earlier plan", pool: migratedPool, joins: []string{"needs-done at 1"}},
		{name: "a version's selection on a plan that attests", pool: attestationPool, attests: true,
			joins: []string{"needs-done at 1", "needs-passed at 1", "restart at 1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine := tc.pool(t), returnEngine()
			root := stepRoot(t, pool, phase.Implementing)
			seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "active", steps: []string{"implementer:active"}, agents: []claim.Agent{"impl-active"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "done", steps: []string{"implementer:done"}, agents: []claim.Agent{"impl-done"}, state: record.TaskDone, place: stepPlace(1)},
				planTask{id: "passed", steps: []string{"implementer:passed"}, agents: []claim.Agent{"impl-passed"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "parked", steps: []string{"implementer:parked"}, agents: []claim.Agent{"impl-parked"}, needs: []string{"done"}, state: record.TaskWaiting},
				planTask{id: "restart", steps: []string{"implementer:restart"}, agents: []claim.Agent{"impl-restart"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "finish", steps: []string{"implementer:finish"}, agents: []claim.Agent{"impl-finish"},
					needs: []string{"active", "parked", "passed", "restart"}, state: record.TaskWaiting})
			issueBranch := claim.IssueBranch(root.Key)
			seedTaskBranch(t, pool, root.Key, "active", issueBranch)
			for _, id := range []string{"done", "passed", "restart"} {
				seedTaskBranch(t, pool, root.Key, id, issueBranch+"."+id)
			}
			stopTasks(t, pool, root.Key, root.Generation, "parked", "restart")
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return record.NewStore().MarkRunStarted(t.Context(), tx, root.Key, root.Generation, root.Tree, stepClock, true)
			})
			if tc.attests {
				assertAttestationRun(t, pool, root.Key, root.Generation)
			}

			given := laterVersion(t, root.Key, root.Generation, 2, block("active", ""), block("done", ""), block("passed", ""),
				block("restart", " Again.", "passed"), block("needs-passed", "", "passed"), block("needs-done", "", "done"),
				block("parked", "", "done"), block("finish", "", "active", "parked", "needs-done", "needs-passed", "restart"))
			mustTake(t, "version 2", applyFactsRaw(t, pool, engine)("version-2", given))

			tasks := tasksOf(t, pool, engine, root.Key)
			assertTask(t, tasks, "parked", record.TaskStopped, record.TaskPlace{})
			assertWaits(t, tasks, "needs-done", stepPlace(1), record.StepWaitJoin)
			if got := joinRowsOf(t, pool, root.Key); !slices.Equal(got, tc.joins) {
				t.Errorf("version 2 queued joins %v, want %v", got, tc.joins)
			}
			restarted := tasks["restart"]
			if restarted.Counts.Pass != 1 || restarted.StoppedReason != "" {
				t.Errorf("restart after version 2 has pass %d and stop reason %q, want pass 1 and no stop reason", restarted.Counts.Pass, restarted.StoppedReason)
			}
			if !tc.attests {
				assertTask(t, tasks, "needs-passed", record.TaskWaiting, record.TaskPlace{})
				assertTask(t, tasks, "restart", record.TaskWaiting, record.TaskPlace{})
				return
			}
			assertWaits(t, tasks, "needs-passed", stepPlace(1), record.StepWaitJoin)
			assertWaits(t, tasks, "restart", stepPlace(1), record.StepWaitJoin)
			if restarted.StartMovedBack || restarted.StepWaitFrom != phase.Admitted ||
				!strings.Contains(restarted.StartReason, "the owner gave version 2 of the plan while task restart was stopped") {
				t.Fatalf("restart saved %+v, want the ordinary first start of a task waiting at no act, naming the version's reason", restarted.WaitedStart)
			}
		})
	}
	t.Run("a settle that made no task pass starts nothing", func(t *testing.T) {
		t.Parallel()
		pool, engine := migratedPool(t), returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskWaiting})
		onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			return engine.store.DeleteHandover(ctx, tx, issue.Key)
		})
		assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskWaiting, record.TaskPlace{})
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 0 {
			t.Fatalf("a settle before the gate's opening started %+v, want nothing: no task passed", starts)
		}
	})
	t.Run("the ready event spends no key", func(t *testing.T) {
		t.Parallel()
		pool, engine := migratedPool(t), returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
			planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, needs: []string{"a"}, state: record.TaskWaiting},
			planTask{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, needs: []string{"x"}, state: record.TaskWaiting},
			planTask{id: "x", steps: []string{"implementer:x"}, agents: []claim.Agent{"impl-x"}, state: record.TaskRunning, place: stepPlace(1)})
		seedTaskBranch(t, pool, root.Key, "a", claim.IssueBranch(root.Key))
		seedTaskBranch(t, pool, root.Key, "x", claim.IssueBranch(root.Key)+".x")
		ready := func() {
			t.Helper()
			onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
				return engine.ready(ctx, tx, issue, coreworkflow.ReadyVersion, "", "", "", "the plan has waiting tasks")
			})
		}
		ready()
		ready()
		if got, want := joinRowsOf(t, pool, root.Key), []string{"b at 1"}; !slices.Equal(got, want) {
			t.Fatalf("two applies of the same ready event queued joins %v, want %v: b once, c waiting for x", got, want)
		}
		if kept := readyEventsKept(t, pool); kept != 0 {
			t.Fatalf("the runner kept %d ready events, want none: a ready key names its event for tracing alone", kept)
		}
		execSQL(t, pool, `update plan_tasks set state = 'done' where issue = $1 and task = 'x'`, root.Key)
		ready()
		if got, want := joinRowsOf(t, pool, root.Key), []string{"b at 1", "c at 1"}; !slices.Equal(got, want) {
			t.Fatalf("the ready event under the same key once x is done queued joins %v, want %v: c once, b not again", got, want)
		}
	})
}

// A ready task's first start keeps its sequence, the core deciding each part and the engine writing
// it.
//
//   - A gate whose ready tasks all name a lost first role stops each, with no branch, and writes no
//     plan node, no opening notice and no start.
//   - A ready task with needs whose first role is lost stops with no branch and no join.
//   - A stopped task that needs a task, restarted by a version, waits at no act until its need's
//     pass, and the core's selection at that pass starts it: its first join is queued then, once.
//   - The ready_first_start event spends no key either: its replay reaches the core, which starts
//     nothing again once the task moved.
//
// The faults it catches: stopping a lost role after its branch, a restart that starts a task before
// its need passed, an engine pass that selects nothing, and a ready_first_start key that is spent.
func TestReadyStartPreservesFirstStartSequence(t *testing.T) {
	t.Parallel()
	t.Run("the gate with only lost first roles writes no opening", func(t *testing.T) {
		t.Parallel()
		pool, engine := migratedPool(t), lostChecker()
		root := stepRoot(t, pool, phase.Admitted)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"checker"}, agents: []claim.Agent{"checker-a"}, state: record.TaskWaiting},
			planTask{id: "b", steps: []string{"checker"}, agents: []claim.Agent{"checker-b"}, state: record.TaskWaiting},
			planTask{id: "finish", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
		loseCheckersModel(t, pool, root.Key)

		firstStepRaw(t, pool, engine, root.Key)

		tasks := tasksOf(t, pool, engine, root.Key)
		for _, id := range []string{"a", "b"} {
			if task := tasks[id]; task.State != record.TaskStopped || task.StoppedReason == "" || task.Branch != "" {
				t.Errorf("lost task %s stands %+v, want a stopped task with a reason and no branch", id, task)
			}
		}
		if notices := noticesOf(t, pool, root.Key, "task-stopped"); len(notices) != 2 {
			t.Errorf("stop notices = %+v, want one for each lost task", notices)
		}
		if notices := noticesOf(t, pool, root.Key, "phase-finished"); len(notices) != 0 {
			t.Errorf("the gate sent opening notices %+v but started no task", notices)
		}
		if rows := rowsSince(t, pool, root.Key, string(record.OutboxKindPlanRecord), 0); len(rows) != 0 {
			t.Errorf("the gate queued plan records %+v but started no task", rows)
		}
		if starts := superviseRowsOf(t, pool, root.Key, "start"); len(starts) != 0 {
			t.Errorf("the gate queued starts %+v though every ready first role is lost", starts)
		}
	})
	t.Run("a ready task with needs whose first role is lost stops with no branch or join", func(t *testing.T) {
		t.Parallel()
		pool, engine := migratedPool(t), lostChecker()
		root := stepRoot(t, pool, phase.Implementing)
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "b", steps: []string{"checker"}, agents: []claim.Agent{"checker"}, needs: []string{"x"}, state: record.TaskWaiting},
			planTask{id: "c", steps: []string{"tester:c"}, agents: []claim.Agent{"test-c"}, needs: []string{"a", "b"}, state: record.TaskWaiting},
			planTask{id: "x", steps: []string{"reviewer:x"}, agents: []claim.Agent{"rev-x"}, state: record.TaskRunning, place: stepPlace(1)})
		loseCheckersModel(t, pool, root.Key)

		taskMoves(t, pool, engine, root.Key, "x", TriggerReviewApproved, "")

		b := tasksOf(t, pool, engine, root.Key)["b"]
		if b.State != record.TaskStopped || b.Branch != "" {
			t.Fatalf("b after x's pass stands %s on branch %q, want stopped with no branch", b.State, b.Branch)
		}
		if rows := joinRowsOf(t, pool, root.Key); len(rows) != 0 {
			t.Fatalf("the lost role's stop queued joins %v, want none", rows)
		}
	})
	t.Run("a restarted task that needs a task starts at its need's pass", func(t *testing.T) {
		t.Parallel()
		pool, engine := migratedPool(t), returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "x", steps: []string{"reviewer:x"}, agents: []claim.Agent{"rev-x"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "r", steps: []string{"implementer:r"}, agents: []claim.Agent{"impl-r"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "z", steps: []string{"implementer:z"}, agents: []claim.Agent{"impl-z"}, needs: []string{"r", "x"}, state: record.TaskWaiting})
		seedTaskBranch(t, pool, root.Key, "x", claim.IssueBranch(root.Key))
		seedTaskBranch(t, pool, root.Key, "r", claim.IssueBranch(root.Key)+".r")
		stopTasks(t, pool, root.Key, root.Generation, "r")
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return record.NewStore().MarkRunStarted(t.Context(), tx, root.Key, root.Generation, root.Tree, stepClock, true)
		})
		mustTake(t, "version 2", applyFactsRaw(t, pool, engine)("version-2", laterVersion(t, root.Key, root.Generation, 2,
			roleBlock("x", "reviewer", ""), roleBlock("r", "implementer", " Again.", "x"), roleBlock("z", "implementer", "", "r", "x"))))

		r := tasksOf(t, pool, engine, root.Key)["r"]
		if r.State != record.TaskWaiting || r.Counts.Pass != 1 || r.StoppedReason != "" {
			t.Fatalf("r after version 2 = %s with pass %d stopped for %q, want waiting at no act, pass 1, no stop's reason", r.State, r.Counts.Pass, r.StoppedReason)
		}
		if rows := joinRowsOf(t, pool, root.Key); len(rows) != 0 {
			t.Fatalf("version 2 queued joins %v before x passed, want none", rows)
		}

		taskMovesRaw(t, pool, engine, root.Key, "x", TriggerReviewApproved, "")

		assertWaits(t, tasksOf(t, pool, engine, root.Key), "r", stepPlace(1), record.StepWaitJoin)
		if got, want := joinRowsOf(t, pool, root.Key), []string{"r at 1"}; !slices.Equal(got, want) {
			t.Fatalf("x's pass queued joins %v, want %v", got, want)
		}
	})
	t.Run("the ready_first_start event spends no key", func(t *testing.T) {
		t.Parallel()
		pool, engine := migratedPool(t), returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
			planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, needs: []string{"a"}, state: record.TaskWaiting})
		seedTaskBranch(t, pool, root.Key, "a", claim.IssueBranch(root.Key))
		first := func() {
			t.Helper()
			onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
				return engine.coreEvents.ReadyFirstStart(ctx, tx, issue.Key, coreworkflow.ReadyFirstStart{Task: "b", Source: coreworkflow.ReadyVersion},
					record.TaskPlace{})
			})
		}
		onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			s, err := engine.scopeOf(ctx, tx, issue, "b")
			if err != nil {
				return err
			}
			return engine.startTaskCopy(ctx, tx, &s)
		})
		first()
		first()
		if got, want := joinRowsOf(t, pool, root.Key), []string{"b at 1"}; !slices.Equal(got, want) {
			t.Fatalf("two applies of b's first start queued joins %v, want %v", got, want)
		}
		if kept := readyEventsKept(t, pool); kept != 0 {
			t.Fatalf("the runner kept %d ready events, want none", kept)
		}
	})
}
