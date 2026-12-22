package workflow

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// stepClock is the clock of every engine these tests build: each start and end they read is
// stamped with it.
var stepClock = time.Date(2026, 11, 17, 1, 0, 0, 0, time.UTC)

// stepEngine is the engine the step record tests drive: testEngine with no design gate, the fixed
// clock stepClock, and agent as the daemon's read of a step's agent (nil reads none).
func stepEngine(agent func(claim.Token) StepAgent) *Engine {
	return gatedStepEngine(config.DesignGateOff, agent)
}

// gatedStepEngine is stepEngine on a deployment whose design gate is policy, as the daemon builds
// its engine at boot.
func gatedStepEngine(policy config.DesignGate, agent func(claim.Token) StepAgent) *Engine {
	engine := testEngine(policy, nil)
	engine.cfg.Clock = func() time.Time { return stepClock }
	if agent != nil {
		engine.cfg.StepAgent = func(_ context.Context, _ pgx.Tx, token claim.Token) StepAgent { return agent(token) }
	}
	return engine
}

// placeOf is the place of kind at step in the task default, the key an expected id is computed
// from (StepID).
func placeOf(kind string, step int) record.StepPlace {
	return record.StepPlace{Task: "default", Kind: kind, Place: step}
}

// stepRoot is the root, generation 1, with its open pull request #42, recorded as
// recordtest.WriteIssue writes it: the record handed back names at, and the store stands it at admitted until
// its caller seeds where it stands (seedAt, or a plan of its own whose copy standAsRows writes).
func stepRoot(t *testing.T, pool *pgxpool.Pool, at phase.Phase) record.Issue {
	t.Helper()
	return stepRootOf(t, pool, "LEGION-208", at)
}

// stepRootOf is stepRoot for the root key, its pull request on its own branch (claim.IssueBranch).
func stepRootOf(t *testing.T, pool *pgxpool.Pool, key string, at phase.Phase) record.Issue {
	t.Helper()
	return stepRootAt(t, pool, key, at, 1)
}

// stepRootAt is stepRootOf at generation, for a test that seeds runs of the generation before the
// root's: a run is of generation 1 or more (step_starts_generation_check), the first an admission
// mints, so such a root stands at generation 2 or more.
func stepRootAt(t *testing.T, pool *pgxpool.Pool, key string, at phase.Phase, generation uint64) record.Issue {
	t.Helper()
	root := record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: key,
		Project: "LEGION", Title: "root", Phase: at, Generation: generation, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	seedIssue(t, pool, root)
	seedTreeLifecycle(t, pool, root.Key)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
		Branch: claim.IssueBranch(root.Key), HeadSHA: "head", Failing: []string{}})
	return root
}

// stepChild is the child key of the root standing at at (seedAt), held where hold names a hold,
// generation 3.
func stepChild(t *testing.T, pool *pgxpool.Pool, key string, at phase.Phase, hold *record.Hold) record.Issue {
	t.Helper()
	child := stepChildRecord(key, at, hold)
	seedAt(t, pool, child, at)
	return child
}

// stepChildOn is stepChild on the plan rows ownPlan writes once the child is recorded, for a test
// of a plan of its own, which places its tasks itself and ends with the write of the copy of where
// they put the child (seedTasks, standAsRows).
func stepChildOn(t *testing.T, pool *pgxpool.Pool, key string, at phase.Phase, ownPlan func()) record.Issue {
	t.Helper()
	child := stepChildRecord(key, at, nil)
	seedIssue(t, pool, child)
	ownPlan()
	return child
}

// stepChildRecord is the record of the child key of the root at at, held where hold names a hold,
// generation 3.
func stepChildRecord(key string, at phase.Phase, hold *record.Hold) record.Issue {
	parent := "LEGION-208"
	return record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: parent, Project: "LEGION",
		Title: key, Parent: &parent, Phase: at, Hold: hold, Generation: 3, Status: "in_progress", Rank: "V", LastDispatchSeq: 1}
}

// seedChildPR gives LEGION-209 its pull request #43 in state, with its merge commit where merged.
func seedChildPR(t *testing.T, pool *pgxpool.Pool, state record.PullRequestState) {
	t.Helper()
	pr := record.PullRequest{State: state, Issue: "LEGION-209", Repo: "sjawhar/legion", Number: 43,
		Branch: "legion/LEGION-209", HeadSHA: "head-43", Failing: []string{}}
	if state == record.PullRequestMerged {
		pr.MergeSHA = "merge-43"
	}
	seedPR(t, pool, pr)
}

// mergingChild seeds LEGION-209 at the retro under LEGION-208, with its open pull request, and
// moves it into merging through engine: the start of its merge step, which the test then ends.
func mergingChild(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
	t.Helper()
	stepChild(t, pool, "LEGION-209", phase.Retro, nil)
	seedChildPR(t, pool, record.PullRequestOpen)
	move(t, pool, engine, "LEGION-209", TriggerRetroCompleted, record.TaskPlace{}, record.PhaseRow{})
}

// holdFrom holds key from the phase from, where the death of that phase's worker's claim leaves it
// (seedAt: its task held at the place it stands, the run of that place going on).
func holdFrom(t *testing.T, pool *pgxpool.Pool, key string, from phase.Phase) {
	t.Helper()
	held := issueRecord(t, pool, key)
	held.Hold = &record.Hold{From: from}
	seedAt(t, pool, *held, phase.Held)
}

// startedUncounted deletes key's runs of the place at, as a step that started under a release that
// counted none of its starts stands at the upgrade: its plan rows hold where the issue stands, and
// the place holds no run, so the end of its step writes the count 0, from its start of the role's
// entry, or a start of this release counts its first run.
func startedUncounted(t *testing.T, pool *pgxpool.Pool, key string, at record.StepPlace) {
	t.Helper()
	execSQL(t, pool, `delete from step_starts where issue = $1 and task = $2 and kind = $3 and place = $4`, key, at.Task, at.Kind, at.Place)
}

// releaseBeforeEntry writes entry, raised at raised, on role's phases row of key, as the release
// before this one raised a phase worker's entry: on its row, before the runs held entries. No write
// of this release writes a worker's entry there (record.Store.PutPhase), so the test writes it in
// SQL. It stands for the entry of a step that release started, whose place holds no run of it
// (startedUncounted).
func releaseBeforeEntry(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, entry int64, raised time.Time) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), `update phases set entry = $3, entry_raised_at = $4 where issue = $1 and role = $2`, key, string(role), entry, raised)
	if err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("write the %s's entry %d of %s as the release before wrote it: %d rows, %v", role, entry, key, tag.RowsAffected(), err)
	}
}

// entryOnOpenRun writes entry on the open run of place on key, which a start of this release that
// raised none opened (the boot's OpenUncountedRuns, the promotion's StartStepRecord), as the start
// whose entry the role's worker stands on writes it on the run it opens (record.RunStart.Entry):
// the run keeps its count, and so the id of its record.
func entryOnOpenRun(t *testing.T, pool *pgxpool.Pool, key string, place record.StepPlace, entry record.RunEntry) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), `update step_starts set entry = $5, entry_task = $6, given_task = $7
		where issue = $1 and task = $2 and kind = $3 and place = $4 and run = 'open'`, key, place.Task, place.Kind, place.Place, entry.Entry, entry.Task, entry.Given)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("write entry %d on the open run of %s at %+v: %d rows, %v", entry.Entry, key, place, tag.RowsAffected(), err)
	}
}

// onStored runs write in one transaction on key's record as the store holds it, as a fact applies
// it (applyInTx).
func onStored(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, write func(ctx context.Context, tx pgx.Tx, issue record.Issue) error) {
	t.Helper()
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		return write(ctx, tx, *issue)
	})
}

// move runs one transition of key on trigger (into target, for a backward move or a named return;
// the zero place names none) through engine, on the record as the store holds it, with handoff as
// the completion's row.
func move(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, trigger TriggerKind, target record.TaskPlace, handoff record.PhaseRow) {
	t.Helper()
	onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		pr, err := engine.store.PullRequestOnBranch(ctx, tx, key, claim.IssueBranch(key))
		if err != nil {
			return err
		}
		// A move no completion records (a backward move) says why, as the engine
		// requires of its notice; the other moves carry the reason unread.
		s, err := firstScope(ctx, tx, engine, issue)
		if err != nil {
			return err
		}
		return engine.transition(ctx, tx, s, trigger, target, handoff, pr, "the step test's move")
	})
}

// stepWrites is every step record row issue's outbox holds, in the order they were written.
func stepWrites(t *testing.T, pool *pgxpool.Pool, issue string) []record.StepRecord {
	t.Helper()
	var got []record.StepRecord
	for _, row := range issueOutboxOf(t, pool, issue, string(record.OutboxKindStepRecord)) {
		var write record.StepRecord
		if err := json.Unmarshal(row.payload, &write); err != nil {
			t.Fatalf("decode a step record row of %s: %v", issue, err)
		}
		got = append(got, write)
	}
	return got
}

func isStart(w record.StepRecord) bool { return w.StartedAt != nil && w.EndedAt == nil }
func isEnd(w record.StepRecord) bool   { return w.EndedAt != nil && w.Result != nil }

// mergeRuns is how many runs of a merge step_starts holds for issue: none for a merge GitHub made
// before any merger started, which runs no step and has its record written whole
// (recordMadeMerge).
func mergeRuns(t *testing.T, pool *pgxpool.Pool, issue string) int {
	t.Helper()
	var runs int
	if err := pool.QueryRow(t.Context(), `select count(*) from step_starts where issue = $1 and kind = 'merge'`, issue).Scan(&runs); err != nil {
		t.Fatalf("count the merge runs of %s: %v", issue, err)
	}
	return runs
}

// writesAt is the writes of one place among writes, those of kind at step, in their order.
func writesAt(writes []record.StepRecord, kind string, step int) []record.StepRecord {
	var at []record.StepRecord
	for _, w := range writes {
		if w.Kind == kind && w.Step == step {
			at = append(at, w)
		}
	}
	return at
}

// runOf is the latest start and the latest end among writes of kind at step, the zero record for
// none.
func runOf(writes []record.StepRecord, kind string, step int) (start, end record.StepRecord) {
	for _, w := range writesAt(writes, kind, step) {
		if isStart(w) {
			start = w
		}
		if isEnd(w) {
			end = w
		}
	}
	return start, end
}

// resultOf is the result an end write carries, "" for a start.
func resultOf(w record.StepRecord) string {
	if w.Result == nil {
		return ""
	}
	return *w.Result
}

// assertEnd fails unless w is the end of kind/step of issue's generation with result, returning
// to returned (nil: returning nowhere).
func assertEnd(t *testing.T, w record.StepRecord, kind string, step int, generation uint64, result string, returned *int) {
	t.Helper()
	if !isEnd(w) || w.Kind != kind || w.Step != step || w.Generation != generation || resultOf(w) != result || w.Task != "default" {
		t.Fatalf("write = %+v (result %q), want the end of %s %d of generation %d, %s", w, resultOf(w), kind, step, generation, result)
	}
	if (returned == nil) != (w.ReturnedTo == nil) || returned != nil && *returned != *w.ReturnedTo {
		t.Fatalf("the end of %s %d returns to %v, want %v", kind, step, w.ReturnedTo, returned)
	}
}

// A record's start and its end are two writes, maybe made by two daemons with a restart between
// them, and they meet in one record only when both compute one id. The count of starts is what
// carries it: a row of the store, raised by the start and read unchanged by the end.
func TestTheStartAndTheEndOfARunShareAnIDAcrossARestart(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, between func(pool *pgxpool.Pool)) (start, end record.StepRecord, pool *pgxpool.Pool) {
		pool = migratedPool(t)
		seedAt(t, pool, stepRoot(t, pool, phase.Implementing), phase.Implementing)
		move(t, pool, stepEngine(nil), "LEGION-208", TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		between(pool)
		// The restart: a new engine on a new store over the same database, and its boot.
		rebooted(t, pool)
		move(t, pool, stepEngine(nil), "LEGION-208", TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})
		start, end = runOf(stepWrites(t, pool, "LEGION-208"), "step", 3)
		return start, end, pool
	}
	start, end, pool := run(t, func(*pgxpool.Pool) {})
	if want := StepID("LEGION-208", 1, placeOf("step", 3), 1); start.ID != want {
		t.Fatalf("the start of testing has id %s, want %s (the first start of default/step/3)", start.ID, want)
	}
	if end.ID != start.ID {
		t.Fatalf("the end of testing has id %s after the restart, want the start's %s", end.ID, start.ID)
	}
	var starts int64
	if err := pool.QueryRow(t.Context(), `select starts from step_starts where issue = 'LEGION-208' and task = 'default' and kind = 'step' and place = 3`).Scan(&starts); err != nil || starts != 1 {
		t.Fatalf("starts of default/step/3 = %d, %v; want the one raise of the start", starts, err)
	}
	t.Run("control", func(t *testing.T) {
		start, end, _ := run(t, func(pool *pgxpool.Pool) {
			countedNone(t, pool, "LEGION-208")
		})
		if start.ID == "" || end.ID == start.ID {
			t.Fatalf("with the count deleted between the engines the end's id is %s and the start's %s; the count is what carries the id, so they must differ", end.ID, start.ID)
		}
	})
}

// The end of a run writes again the moment its start wrote, so the record's start is one moment
// whichever of the two writes reaches Dispatch first: the start is stamped to the microsecond,
// the precision the count of starts keeps it at, and the end, written by another engine after a
// restart, carries that moment and its own later one. The two engines' clocks differ and read
// nanoseconds, so an end that wrote its own moment as the start, or a start finer than what its
// end reads back, shows here.
func TestAnEndWritesTheMomentItsStartWrote(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, stepRoot(t, pool, phase.Implementing), phase.Implementing)
	began := time.Date(2026, 11, 17, 1, 2, 3, 456789123, time.UTC)
	ended := began.Add(90*time.Minute + 987654321*time.Nanosecond)
	starting, ending := stepEngine(nil), stepEngine(nil)
	starting.cfg.Clock = func() time.Time { return began }
	ending.cfg.Clock = func() time.Time { return ended }
	move(t, pool, starting, "LEGION-208", TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, ending, "LEGION-208", TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})
	start, end := runOf(stepWrites(t, pool, "LEGION-208"), "step", 3)
	if want := began.Truncate(time.Microsecond); start.StartedAt == nil || !start.StartedAt.Equal(want) {
		t.Fatalf("the start of testing began at %v, want %s, the moment its engine read to the microsecond", start.StartedAt, want)
	}
	if end.ID != start.ID || end.Agent != start.Agent || end.StartedAt == nil || !end.StartedAt.Equal(*start.StartedAt) || !end.EndedAt.Equal(ended) {
		t.Fatalf("the end of testing = %+v, want the start's id %s, agent %s and moment %s, ended at %s", end, start.ID, start.Agent, start.StartedAt, ended)
	}
}

// A review's request for changes ends the review failed, naming the implementation step it sends
// the work back to, and starts the implementer again: a second start of step 2, which is another
// record than the first.
func TestAFailedReviewEndsFailedAndStartsTheImplementerAgain(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, stepRoot(t, pool, phase.Planning), phase.Planning)
	engine := stepEngine(nil)
	move(t, pool, engine, "LEGION-208", TriggerPlannerCompleted, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, "LEGION-208", TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, "LEGION-208", TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})
	before := len(stepWrites(t, pool, "LEGION-208"))
	move(t, pool, engine, "LEGION-208", TriggerReviewRejected, record.TaskPlace{}, record.PhaseRow{})
	writes := stepWrites(t, pool, "LEGION-208")
	if len(writes) != before+2 {
		t.Fatalf("the rejection wrote %d step rows, want its end and one start: %+v", len(writes)-before, writes[before:])
	}
	end, start := writes[before], writes[before+1]
	assertEnd(t, end, "step", 4, 1, "failed", new(2))
	if end.Role != "reviewer" || end.Type != "review" || end.Agent != treeRoleToken(t, "LEGION-208", claim.RoleReviewer) {
		t.Fatalf("the review's end = %+v, want the reviewer's", end)
	}
	if !isStart(start) || start.Step != 2 || start.Role != "implementer" || start.ID != StepID("LEGION-208", 1, placeOf("step", 2), 2) {
		t.Fatalf("the rejection's start = %+v, want the implementer's second start of step 2", start)
	}
	if first := writes[1]; !isStart(first) || first.Step != 2 || first.ID == start.ID {
		t.Fatalf("the first start of step 2 = %+v; want a start of another id than the second's %s", first, start.ID)
	}
}

// A move back to the retro returns the work to place 0, the retro's: the end of the merge it
// interrupts is failed, its merger having asked for the move, and names returned_to 0, present in
// the row the outbox holds, where the forward end of the retro before it names none. A 0 left out
// would read as a return to nowhere.
func TestAMoveBackToTheRetroReturnsToPlaceZero(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, stepRoot(t, pool, phase.Retro), phase.Retro)
	engine := stepEngine(nil)
	move(t, pool, engine, "LEGION-208", TriggerRetroCompleted, record.TaskPlace{}, record.PhaseRow{})
	applyFacts(t, pool, engine)("merger-moves-back", intake.BackwardMove{Issue: "LEGION-208", Requester: claim.RoleMerger, To: phase.Retro,
		Reason: "the retro missed a finding"})
	if got := issueAt(t, pool, "LEGION-208"); got != phase.Retro {
		t.Fatalf("LEGION-208 stands at %s after the merger's move back, want retro", got)
	}
	writes := stepWrites(t, pool, "LEGION-208")
	if len(writes) != 4 || !isStart(writes[1]) || writes[1].Kind != "merge" || !isStart(writes[3]) || writes[3].Kind != "retro" || writes[3].Step != 0 {
		t.Fatalf("step rows = %+v, want the retro's end, the merge's start and end, and the retro's start again", writes)
	}
	assertEnd(t, writes[0], "retro", 0, 1, "passed", nil)
	assertEnd(t, writes[2], "merge", 0, 1, "failed", new(0))
	rows := issueOutboxOf(t, pool, "LEGION-208", string(record.OutboxKindStepRecord))
	for i, want := range map[int]bool{0: false, 2: true} {
		var payload map[string]any
		if err := json.Unmarshal(rows[i].payload, &payload); err != nil {
			t.Fatalf("decode step row %d: %v", i, err)
		}
		returned, present := payload["returned_to"]
		if present != want || present && returned != float64(0) {
			t.Fatalf("step row %d carries returned_to %v (present %t), want present %t and 0: %s", i, returned, present, want, rows[i].payload)
		}
	}
}

// A head that conflicts with its base moves no issue (dispatch://INFRA-4374): the merge forward
// keeps the phase, so the step the issue stands in neither ends nor starts again, and its run goes
// on through the merge.
func TestAConflictEndsNoStep(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Implementing, "in_progress", record.PullRequest{})
	confirmsConflict(t, pool, requiresCurrent)
	if asked := recordedPR(t, pool, "LEGION-208").MergeForward; asked == nil || asked.Phase != phase.Implementing {
		t.Fatalf("the merge forward = %+v, want one asked with the issue in implementing", asked)
	}
	if writes := stepWrites(t, pool, "LEGION-208"); len(writes) != 0 {
		t.Fatalf("step rows = %+v, want none: a confirmed conflict ends no step and starts none", writes)
	}
}

// One run of a step gets one end, however many writes end it: a second end of the same run, in
// the same transaction or a later one, finds the first end's mark in the store and queues nothing,
// and so does a second end of a step that started under the release before. The promotion's start
// of a step whose run is open writes nothing either (StartStepRecord), since that run goes on; a
// start once the run ended opens the next run, whose end is queued again.
func TestTwoEndsOfOneRunQueueOneRow(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, stepRoot(t, pool, phase.Implementing), phase.Implementing)
	stepChild(t, pool, "LEGION-209", phase.Testing, nil)
	startedUncounted(t, pool, "LEGION-209", placeOf("step", 3))
	engine := stepEngine(nil)
	move(t, pool, engine, "LEGION-208", TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	endTwice := func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		s, err := firstScope(ctx, tx, engine, issue)
		if err != nil {
			return err
		}
		w := s.walk
		// The run is the latest of testing's place, the one the settle finds open there.
		run, _, err := engine.store.LatestRun(ctx, tx, issue.Key, placeOf("step", 3))
		if err != nil {
			return err
		}
		if err := engine.endStep(ctx, tx, run, issue, w, standingIn(record.StandsAt(issue)), stepStopped); err != nil {
			return err
		}
		return engine.endStep(ctx, tx, run, issue, w, standingIn(record.StandsAt(issue)), stepStopped)
	}
	for _, key := range []string{"LEGION-208", "LEGION-209"} {
		onStored(t, pool, engine, key, endTwice)
		onStored(t, pool, engine, key, endTwice)
	}
	testingWrites := func(key string) (starts, ends []record.StepRecord) {
		for _, w := range writesAt(stepWrites(t, pool, key), "step", 3) {
			switch {
			case isStart(w):
				starts = append(starts, w)
			case isEnd(w):
				ends = append(ends, w)
			}
		}
		return starts, ends
	}
	if starts, ends := testingWrites("LEGION-208"); len(starts) != 1 || len(ends) != 1 || ends[0].ID != starts[0].ID {
		t.Fatalf("four ends of one run of testing wrote starts %+v and ends %+v, want one start and its one end", starts, ends)
	}
	if starts, ends := testingWrites("LEGION-209"); len(starts) != 0 || len(ends) != 1 || ends[0].ID != StepID("LEGION-209", 3, placeOf("step", 3), 0) {
		t.Fatalf("four ends of a run no start counted wrote starts %+v and ends %+v, want one end at the count 0", starts, ends)
	}
	startTwice := func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		if err := engine.StartStepRecord(ctx, tx, issue); err != nil {
			return err
		}
		return engine.StartStepRecord(ctx, tx, issue)
	}
	onStored(t, pool, engine, "LEGION-208", startTwice)
	onStored(t, pool, engine, "LEGION-208", endTwice)
	starts, ends := testingWrites("LEGION-208")
	if len(starts) != 2 || len(ends) != 2 || starts[1].ID != StepID("LEGION-208", 1, placeOf("step", 3), 2) || ends[1].ID != starts[1].ID {
		t.Fatalf("a start after the end, a second start and two ends wrote starts %+v and ends %+v, want the second run's one start and one end", starts, ends)
	}
}

// Admission records both members on their own scopes. A numbered follower must not fall back
// to its plain role claim, and another promotion must not duplicate either open record.
func TestThePromotionRecordsEachJoinedStepsOwnNumberedAgent(t *testing.T) {
	t.Parallel()
	for _, joined := range []struct {
		words string
		at    phase.Phase
		roles []claim.Role
	}{
		{"tester+reviewer", phase.Testing, []claim.Role{claim.RoleTester, claim.RoleReviewer}},
		{"reviewer+tester", phase.Reviewing, []claim.Role{claim.RoleReviewer, claim.RoleTester}},
	} {
		t.Run(joined.words, func(t *testing.T) {
			pool := migratedPool(t)
			engine := stepEngine(nil)
			root := stepRoot(t, pool, joined.at)
			parsed, err := plan.ParseSteps("implementer " + joined.words)
			if err != nil {
				t.Fatalf("parse joined steps: %v", err)
			}
			seedPlanSteps(t, pool, root.Key, root.Generation, planSteps(plan.BuiltinRoles(), root.Key, root.Generation, "a", parsed))
			seedRecord(t, pool, func(tx pgx.Tx) error {
				records := record.NewStore()
				return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, "a"), stepPlace(2), record.TaskRunning)
			})
			standAsRows(t, pool, root.Key)
			if _, err := pool.Exec(t.Context(), `update plan_steps set agent = role || '-2'
				where issue = $1 and generation = $2 and position in (2, 3)`, root.Key, int64(root.Generation)); err != nil {
				t.Fatalf("name the joined agents: %v", err)
			}
			// Promotion precedes the boot pass: this run must get a counted start, not an
			// uncounted upgrade row that StartStepRecord correctly leaves open.
			factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				return engine.StartStepRecord(ctx, tx, root)
			})
			onStored(t, pool, engine, root.Key, engine.StartStepRecord)
			writes := stepWrites(t, pool, root.Key)
			if len(writes) != 2 {
				t.Fatalf("two promotions wrote %+v, want one start of each joined step", writes)
			}
			for i, role := range joined.roles {
				want, err := claim.AgentToken("legion", root.Key, claim.Agent(string(role)+"-2"))
				if err != nil {
					t.Fatal(err)
				}
				write := writes[i]
				place := record.StepPlace{Task: "a", Kind: "step", Place: i + 2}
				if !isStart(write) || write.Task != "a" || write.Step != i+2 || write.Role != string(role) ||
					write.Agent != string(want) || write.ID != StepID(root.Key, root.Generation, place, 1) {
					t.Fatalf("the %s's promotion record = %+v, want step %d of a under %s", role, write, i+2, want)
				}
			}
			if got := issueOf(t, pool, engine, root.Key); got.Phase != joined.at {
				t.Fatalf("promotion changed the join phase to %s, want %s", got.Phase, joined.at)
			}
			if got := taskOf(t, pool, engine, root.Key); got.Place != stepPlace(2) {
				t.Fatalf("promotion changed the join's place to %+v, want step 2", got.Place)
			}
		})
	}
}

// seedLaunch writes the claim_launches row of agent's launch at generation as the claim write that
// records its process adds it (store's upsertClaim), naming profile, none for "".
func seedLaunch(t *testing.T, pool *pgxpool.Pool, agent string, generation uint64, profile string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `insert into claim_launches (claim, generation, role_profile) values ($1, $2, nullif($3::text, ''))`,
		agent, int64(generation), profile); err != nil {
		t.Fatalf("record the launch of %s at %d: %v", agent, generation, err)
	}
}

// The end of a step carries the session and the model the daemon reads of its agent at that end,
// one read's pair, the role profile of the agent's launch, as the launch's claim_launches row names
// it, and the handoff record the ending role's completion named; the start carries none of them,
// since Dispatch keeps the first value it is given of each field and only the end names the model.
// This run's start counted nothing of its agent, so its end names the profile of the agent's latest
// launch, whatever the daemon's read of the agent names. A daemon that reads no agent writes no
// session and no model. An agent whose latest launch names no profile, one of the release before,
// and an agent with no launch row, are written with none rather than a guess.
func TestTheEndNamesTheModelThatAnswered(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	// The tester's run started under the release before (startedUncounted), which raised the
	// tester's entry on its row (releaseBeforeEntry), so its end takes its start from that entry.
	seedAt(t, pool, stepRoot(t, pool, phase.Testing), phase.Testing)
	startedUncounted(t, pool, "LEGION-208", placeOf("step", 3))
	raisedAt := stepClock.Add(-time.Hour)
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester})
	releaseBeforeEntry(t, pool, "LEGION-208", claim.RoleTester, 1, raisedAt)
	tester := treeRoleToken(t, "LEGION-208", claim.RoleTester)
	seedLaunch(t, pool, tester, 1, "legacy")
	seedLaunch(t, pool, tester, 2, "rebuilt")
	var asked []claim.Token
	engine := stepEngine(func(agent claim.Token) StepAgent {
		asked = append(asked, agent)
		return StepAgent{Session: "s1", Model: "second/second-model"}
	})
	report := "0b0e4c3e-5d0a-4a35-9c55-1f2e3d4c5b6a"
	move(t, pool, engine, "LEGION-208", TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{Role: claim.RoleTester, HandoffRecord: report})
	writes := stepWrites(t, pool, "LEGION-208")
	if len(writes) != 2 {
		t.Fatalf("step rows = %+v, want the end of testing and the start of reviewing", writes)
	}
	end, start := writes[0], writes[1]
	assertEnd(t, end, "step", 3, 1, "passed", nil)
	if end.Session == nil || *end.Session != "s1" || end.Model == nil || *end.Model != "second/second-model" {
		t.Fatalf("the end's session %v and model %v, want s1 and second/second-model", end.Session, end.Model)
	}
	if end.Profile == nil || *end.Profile != "rebuilt" {
		t.Fatalf("the end's profile %v, want rebuilt, its agent's latest launch's", end.Profile)
	}
	if end.Report == nil || *end.Report != report || end.StartedAt == nil || !end.StartedAt.Equal(raisedAt) || !end.EndedAt.Equal(stepClock) {
		t.Fatalf("the end = %+v, want report %s, started at the tester's entry %s and ended at %s", end, report, raisedAt, stepClock)
	}
	if start.Session != nil || start.Model != nil || start.Profile != nil || !start.StartedAt.Equal(stepClock) {
		t.Fatalf("the start = %+v, want no session, no model, no profile, started at %s", start, stepClock)
	}
	if len(asked) != 1 || string(asked[0]) != tester {
		t.Fatalf("the agents asked = %v, want the tester's at the end alone", asked)
	}

	t.Run("no agent read", func(t *testing.T) {
		pool := migratedPool(t)
		seedAt(t, pool, stepRoot(t, pool, phase.Testing), phase.Testing)
		seedLaunch(t, pool, treeRoleToken(t, "LEGION-208", claim.RoleTester), 1, "rebuilt")
		move(t, pool, stepEngine(nil), "LEGION-208", TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})
		writes := stepWrites(t, pool, "LEGION-208")
		for _, w := range writes {
			if w.Session != nil || w.Model != nil {
				t.Fatalf("write = %+v, want no session and no model with no StepAgent", w)
			}
		}
		if end := writes[0]; end.Profile == nil || *end.Profile != "rebuilt" {
			t.Fatalf("the end's profile %v, want rebuilt: the profile is the launch's row's, not the agent read's", end.Profile)
		}
	})

	for _, tc := range []struct {
		name     string
		launches []string
	}{
		{name: "a latest launch that names no profile", launches: []string{"rebuilt", ""}},
		{name: "an agent with no launch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, stepRoot(t, pool, phase.Testing), phase.Testing)
			for i, profile := range tc.launches {
				seedLaunch(t, pool, treeRoleToken(t, "LEGION-208", claim.RoleTester), uint64(i+1), profile)
			}
			engine := stepEngine(func(claim.Token) StepAgent { return StepAgent{Session: "s1", Model: "second/second-model"} })
			move(t, pool, engine, "LEGION-208", TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})
			for _, w := range stepWrites(t, pool, "LEGION-208") {
				if w.Profile != nil {
					t.Fatalf("write = %+v, want no profile", w)
				}
			}
		})
	}
}

// The report of a step whose role writes a handoff is the handoff its role's completion named, whichever of that completion
// and the review event lands first: an event that decides the round first ends the review before
// the reviewer completes, and the completion then names its handoff on that ended run's record,
// so one write of the run carries it. That write is the run's: its id, its role, its type, its
// agent and its generation, for a review this release started and counted (count 1) as for one
// that ran at the upgrade (count 0), whose end the store gave the count. The review's handoff is
// the review's alone: the sign-off that ends accepting passes the reviewer's row, and the record
// of acceptance names no report.
func TestAReviewsReportIsItsCompletionsWhicheverLandsFirst(t *testing.T) {
	t.Parallel()
	const report = "6f1d2c3b-4a5e-4f60-8a7b-9c0d1e2f3a4b"
	reviewer := treeRoleToken(t, "LEGION-208", claim.RoleReviewer)
	for _, tc := range []struct {
		name          string
		decision      string
		completeFirst bool
		want          phase.Phase
	}{
		{name: "changes requested, then the reviewer completes", decision: "changes_requested", want: phase.Implementing},
		{name: "the reviewer completes, then changes are requested", decision: "changes_requested", completeFirst: true, want: phase.Implementing},
		{name: "approved on a clean head, then the reviewer completes", decision: "approved", want: phase.Accepting},
		{name: "the reviewer completes, then an approval on a clean head", decision: "approved", completeFirst: true, want: phase.Accepting},
	} {
		for _, counted := range []bool{true, false} {
			name := tc.name + ", a review this release counted"
			if !counted {
				name = tc.name + ", a review running at the upgrade"
			}
			t.Run(name, func(t *testing.T) {
				pool := migratedPool(t)
				seedReview(t, pool, "green")
				// The review started under the release before, which counted no start of it
				// (startedUncounted).
				startedUncounted(t, pool, "LEGION-208", placeOf("step", 4))
				engine := testEngine(config.DesignGateRootIssues, nil)
				var starts int64
				if counted {
					// The start this release counted is in the store before the daemon boots, so
					// it is written with no boot pass before it (factTx); the boot then finds
					// the run open and opens nothing.
					factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
						issue, err := engine.store.Issue(ctx, tx, "LEGION-208")
						if err != nil {
							return err
						}
						return engine.StartStepRecord(ctx, tx, *issue)
					})
					starts = 1
				} else {
					// The daemon boots and opens the run the release before started.
					openUncountedRuns(t, pool, engine)
				}
				// The reviewer stands on its round's entry (seedRoundOneRows), whose task says it
				// started its step: on the run that stands, which the start that opened it raised
				// none on, so a completion after the review moved the issue on is its report.
				entryOnOpenRun(t, pool, "LEGION-208", placeOf("step", 4),
					record.RunEntry{Entry: 1, Task: "Continue root. Issue: LEGION-208. Phase: reviewing. Pull request: #42."})
				apply := applyFacts(t, pool, engine)
				review := func() {
					apply("review", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: tc.decision, CommitID: headOne, Author: testReviewApp,
						Body: "the review", Submitted: reviewerSubmitted(headOne)})
				}
				complete := func() {
					if result := complete(t, pool, engine, "reviewer-handoff", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleReviewer,
						Claim: reviewClaim, Summary: "reviewed", HandoffRecord: report, HandoffVersion: 1}); result.Refusal != nil {
						t.Fatalf("the reviewer's completion was refused: %+v", result.Refusal)
					}
				}
				if tc.completeFirst {
					complete()
					review()
				} else {
					review()
					complete()
				}
				if got := issueAt(t, pool, "LEGION-208"); got != tc.want {
					t.Fatalf("LEGION-208 stands at %s, want %s", got, tc.want)
				}
				run := StepID("LEGION-208", 1, placeOf("step", 4), starts)
				var reviewWrites, ends, late []record.StepRecord
				reports := map[string]int{}
				for _, w := range writesAt(stepWrites(t, pool, "LEGION-208"), "step", 4) {
					if w.ID != run || w.Task != "default" || w.Role != "reviewer" || w.Type != "review" || w.Agent != reviewer || w.Generation != 1 {
						t.Fatalf("a write of the review = %+v, want the identity of its run: id %s, role reviewer, type review, agent %s, generation 1",
							w, run, reviewer)
					}
					reviewWrites = append(reviewWrites, w)
					switch {
					case isEnd(w):
						ends = append(ends, w)
					case !isStart(w):
						late = append(late, w)
					}
					if w.Report != nil {
						reports[*w.Report]++
					}
				}
				if counted && (len(reviewWrites) == 0 || !isStart(reviewWrites[0])) {
					t.Fatalf("the writes of the review = %+v, want its counted start first", reviewWrites)
				}
				if len(ends) != 1 || len(reports) != 1 || reports[report] != 1 {
					t.Fatalf("the writes of the review = %+v with reports %v, want one end and one write naming %s", reviewWrites, reports, report)
				}
				// A completion that lands first names its handoff on the end; one that lands after
				// the end writes the report alone, the one write that is neither start nor end.
				if tc.completeFirst && (ends[0].Report == nil || len(late) != 0) || !tc.completeFirst && (ends[0].Report != nil || len(late) != 1) {
					t.Fatalf("the review's end = %+v and its later writes %+v, want the report on the end when the completion landed first, else on one write after it",
						ends[0], late)
				}
				if tc.want != phase.Accepting {
					return
				}
				apply("sign-off", rootsSignOff(t, pool, engine, "LEGION-208"))
				var ended bool
				for _, w := range writesAt(stepWrites(t, pool, "LEGION-208"), "step", 5) {
					if w.Report != nil {
						t.Fatalf("a write of the acceptance names report %s, want none: the reviewer's handoff is the review's", *w.Report)
					}
					ended = ended || isEnd(w)
				}
				if !ended {
					t.Fatal("the sign-off wrote no end of the acceptance")
				}
			})
		}
	}
}

// Two starts of a step raise no phase entry: accepting, whose role is the architect that owns the
// issue (here the tree's: the root is its own architect's), and merging on a pull request GitHub
// already merged, where no merger starts. Each still writes its start. The merge runs no step, so
// the store holds no run of it, and its record is written whole at the move: its start and its end,
// passed, under no agent.
func TestAcceptingAndAMergeGitHubMadeGetAStart(t *testing.T) {
	t.Parallel()
	t.Run("accepting", func(t *testing.T) {
		pool := migratedPool(t)
		seedAt(t, pool, stepRoot(t, pool, phase.Reviewing), phase.Reviewing)
		move(t, pool, stepEngine(nil), "LEGION-208", TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
		writes := stepWrites(t, pool, "LEGION-208")
		if len(writes) != 2 {
			t.Fatalf("step rows = %+v, want the end of reviewing and the start of accepting", writes)
		}
		start := writes[1]
		if !isStart(start) || start.Step != 5 || start.Role != "acceptance" || start.Type != "review" || start.Agent != treeRoleToken(t, "LEGION-208", claim.RoleArchitect) {
			t.Fatalf("the start of accepting = %+v, want step 5, acceptance, review, the root's architect", start)
		}
	})
	t.Run("a merge GitHub made", func(t *testing.T) {
		pool := migratedPool(t)
		seedAt(t, pool, stepRoot(t, pool, phase.Retro), phase.Retro)
		seedPR(t, pool, record.PullRequest{State: record.PullRequestMerged, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42,
			Branch: "legion/LEGION-208", HeadSHA: "head", MergeSHA: "merge", Failing: []string{}})
		seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleMerger})
		releaseBeforeEntry(t, pool, "LEGION-208", claim.RoleMerger, 4, stepClock.Add(-48*time.Hour))
		move(t, pool, stepEngine(nil), "LEGION-208", TriggerRetroCompleted, record.TaskPlace{}, record.PhaseRow{})
		writes := stepWrites(t, pool, "LEGION-208")
		if len(writes) != 3 {
			t.Fatalf("step rows = %+v, want the end of the retro, the start of the merge and its end", writes)
		}
		assertEnd(t, writes[0], "retro", 0, 1, "passed", nil)
		start, end := writes[1], writes[2]
		if !isStart(start) || start.Kind != "merge" || start.Agent != "" || start.Role != "merger" {
			t.Fatalf("the merge's start = %+v, want a merge with no agent", start)
		}
		assertEnd(t, end, "merge", 0, 1, "passed", nil)
		assertMadeMergePullRequest(t, start, end)
		// The end writes again the moment its start wrote, never the merger's entry of an earlier
		// merge (stepClock less 48 hours), since no merger started for this one.
		if end.ID != start.ID || end.Agent != "" || end.StartedAt == nil || !end.StartedAt.Equal(*start.StartedAt) {
			t.Fatalf("the merge's end = %+v, want the start's id %s, no agent and the start's moment %v", end, start.ID, start.StartedAt)
		}
		if got := issueAt(t, pool, "LEGION-208"); got != phase.Verifying {
			t.Fatalf("LEGION-208 stands at %s, want verifying: its close waits for its checks", got)
		}
		if runs := mergeRuns(t, pool, "LEGION-208"); runs != 0 {
			t.Fatalf("step_starts holds %d runs of LEGION-208's merge, want none: no merger ran it", runs)
		}
	})
}

func assertMadeMergePullRequest(t *testing.T, start, end record.StepRecord) {
	t.Helper()
	if start.StepPullRequest != nil {
		t.Errorf("the synthetic merge's start names %v, want no pull request", *start.StepPullRequest)
	}
	if want := (record.StepPullRequest{Repo: "sjawhar/legion", Number: 42}); end.StepPullRequest == nil || *end.StepPullRequest != want {
		t.Errorf("the synthetic merge's end names %q, want sjawhar/legion#42", pullRequestOfWrite(&end))
	}
	if got := commitOf(end.EndCommit); got != "head" {
		t.Errorf("the synthetic merge ends at %q, want the pull request's head", got)
	}
}

// The acceptance of a child is its own architect's, the owner of its acceptance by rule
// (record.OwnerClaim), whatever architect runs now: the record of step 5 names the child's own
// architect at the start the review's approval writes and at the end the root's sign-off writes,
// and the end names the session and the model the daemon reads of that token (the start names
// neither: startStep); so does the end of a run of accepting the release before started, which no
// start counted. The one owner-step of the start is queued on the child's key, which the daemon's
// executor sends to the child's own architect alone (noticeArchitect) and holds for that claim,
// with the run it tells and the task of the acceptance. The root's architect keeps its two acts on
// the child in accepting: its sign_off is taken, and so is its request_backward_move. This holds
// for each state of the child's own claim: it holds its role, it failed, it has no claim, and the
// operator suspended it.
//
// The control: Engine.startAgent's phase.Accepting case answering the tree's architect, in place of
// record.OwnerClaim(issue), makes the record name the root's architect in the last three cases.
func TestTheOwnersAcceptanceIsNeverDoneByAnArchitectAbove(t *testing.T) {
	t.Parallel()
	tree, own := treeRoleToken(t, "LEGION-208", claim.RoleArchitect), treeRoleToken(t, "LEGION-209", claim.RoleArchitect)
	reads := map[string]StepAgent{
		tree: {Session: "ses-root-architect", Model: "anthropic/root-model"},
		own:  {Session: "ses-child-architect", Model: "anthropic/child-model"},
	}
	agent := func(token claim.Token) StepAgent { return reads[string(token)] }
	for _, tc := range []struct {
		name string
		// state is the child architect's claim, "" for none, suspended by by.
		state supervise.ClaimState
		by    supervise.SuspendSource
	}{
		{name: "the child's own architect holds its role", state: supervise.StateIdle},
		{name: "the child's own architect failed", state: supervise.StateFailed},
		{name: "the child's own architect has no claim"},
		{name: "the operator suspended the child's own architect", state: supervise.StateSuspended, by: supervise.SuspendedByOperator},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			seed := func(t *testing.T, at phase.Phase) (*pgxpool.Pool, *Engine) {
				t.Helper()
				pool := migratedPool(t)
				seedAt(t, pool, stepRoot(t, pool, phase.Implementing), phase.Implementing)
				stepChild(t, pool, "LEGION-209", at, nil)
				seedChildPR(t, pool, record.PullRequestOpen)
				if tc.state != "" {
					seedArchitectClaimIn(t, pool, "LEGION-1", "LEGION-209", 1, tc.state, tc.by)
				}
				return pool, stepEngine(agent)
			}
			owners := func(t *testing.T, w record.StepRecord) {
				t.Helper()
				if w.Agent != own || w.Role != "acceptance" || w.Generation != 3 {
					t.Fatalf("the record of LEGION-209's acceptance = %+v, want agent %s, the child's own architect", w, own)
				}
				if !isEnd(w) {
					if w.Session != nil || w.Model != nil {
						t.Fatalf("the start of LEGION-209's acceptance names session %v and model %v, want neither: the end names the pair", w.Session, w.Model)
					}
					return
				}
				if want := reads[own]; w.Session == nil || *w.Session != want.Session || w.Model == nil || *w.Model != want.Model {
					t.Fatalf("the end of LEGION-209's acceptance names session %v and model %v, want the child architect's %s and %s", w.Session, w.Model, want.Session, want.Model)
				}
			}

			t.Run("the approval starts it and the root's architect signs it off", func(t *testing.T) {
				pool, engine := seed(t, phase.Reviewing)
				move(t, pool, engine, "LEGION-209", TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
				told := noticesOf(t, pool, "LEGION-209", record.OwnerStepNotice)
				want := record.NoticeStep{Task: "default", Kind: "step", Place: 5, Starts: 1}
				if len(told) != 1 || told[0].OwnerStep == nil || *told[0].OwnerStep != want || told[0].Phase != phase.Accepting ||
					!strings.Contains(told[0].Reason, "LEGION-209") {
					t.Fatalf("the move into accepting told %+v, want one owner-step on LEGION-209 of run %+v with the acceptance's task", told, want)
				}
				if above := noticesOf(t, pool, "LEGION-208", record.OwnerStepNotice); len(above) != 0 {
					t.Fatalf("the root's outbox holds the owner-steps %+v, want none", above)
				}
				applyFacts(t, pool, engine)("sign-off", rootsSignOff(t, pool, engine, "LEGION-209"))
				if got := issueAt(t, pool, "LEGION-209"); got != phase.Retro {
					t.Fatalf("LEGION-209 stands at %s after the root architect's sign-off, want retro", got)
				}
				writes := writesAt(stepWrites(t, pool, "LEGION-209"), "step", 5)
				if len(writes) != 2 || !isStart(writes[0]) || !isEnd(writes[1]) || writes[1].ID != writes[0].ID {
					t.Fatalf("the writes of LEGION-209's step 5 = %+v, want the start of accepting and its end", writes)
				}
				owners(t, writes[0])
				owners(t, writes[1])
				assertEnd(t, writes[1], "step", 5, 3, "passed", nil)
			})
			t.Run("the root's architect moves it back", func(t *testing.T) {
				pool, engine := seed(t, phase.Reviewing)
				move(t, pool, engine, "LEGION-209", TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
				applyFacts(t, pool, engine)("move-back", rootsMoveBack(t, pool, engine, "LEGION-209", phase.Implementing, "the evidence does not cover the migration"))
				if got := issueAt(t, pool, "LEGION-209"); got != phase.Implementing {
					t.Fatalf("LEGION-209 stands at %s after the root architect's move back, want implementing", got)
				}
			})
			t.Run("a run the release before started", func(t *testing.T) {
				pool, engine := seed(t, phase.Accepting)
				startedUncounted(t, pool, "LEGION-209", placeOf("step", 5))
				applyFacts(t, pool, engine)("sign-off", rootsSignOff(t, pool, engine, "LEGION-209"))
				writes := writesAt(stepWrites(t, pool, "LEGION-209"), "step", 5)
				if len(writes) != 1 || writes[0].ID != StepID("LEGION-209", 3, placeOf("step", 5), 0) {
					t.Fatalf("the writes of LEGION-209's step 5 = %+v, want one end at the count 0", writes)
				}
				owners(t, writes[0])
				assertEnd(t, writes[0], "step", 5, 3, "passed", nil)
			})
		})
	}
}

// A step running when this release deploys has no count of starts and no record in Dispatch. Its
// end still writes one record: the count 0, every identity field, and its start from the role's
// entry, which the release before raised on its row, so the route makes the node.
func TestAnIssueRunningAtTheUpgradeEndsWithOneRecord(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, stepRoot(t, pool, phase.Testing), phase.Testing)
	startedUncounted(t, pool, "LEGION-208", placeOf("step", 3))
	t0 := stepClock.Add(-3 * time.Hour)
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester})
	releaseBeforeEntry(t, pool, "LEGION-208", claim.RoleTester, 2, t0)
	move(t, pool, stepEngine(nil), "LEGION-208", TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})
	writes := stepWrites(t, pool, "LEGION-208")
	if len(writes) != 2 {
		t.Fatalf("step rows = %+v, want the end of testing and the start of reviewing", writes)
	}
	end := writes[0]
	assertEnd(t, end, "step", 3, 1, "passed", nil)
	if end.ID != StepID("LEGION-208", 1, placeOf("step", 3), 0) || end.StartedAt == nil || !end.StartedAt.Equal(t0) ||
		end.Role != "tester" || end.Type != "testing" || end.Agent != treeRoleToken(t, "LEGION-208", claim.RoleTester) {
		t.Fatalf("the end = %+v, want count 0, the tester's identity and its start at %s", end, t0)
	}
}

// A merge that ran under the release before ends with the claim and the moment its start would
// have named, and its merger's entry names the moment only when this visit to merging raised it.
// One whose merger this visit started ends under that merger, at its entry, which the move into
// merging raised (enter) after the retro's completion that brought the issue to merging, or at its
// very moment where the clock gave the two one reading. A merge GitHub had made when that
// completion brought the issue to merging started no merger, so the entry its merger still holds
// is an earlier visit's, raised before that completion: that merge runs no step, so the boot opens
// no run of it and writes its record whole, as the move into merging does (recordMadeMerge): its
// start and its end at the count 1, passed, under no agent. The release before left each root
// waiting in merging on a child, and the boot's sweep takes the merge (sweepMerged): the root
// waits in verifying, and the move ends the merge's run where it has one.
func TestAnUpgradedMergeNamesOnlyAMergerOfItsOwnVisit(t *testing.T) {
	t.Parallel()
	retroCompleted := stepClock.Add(-2 * time.Hour)
	for _, tc := range []struct {
		name   string
		entry  time.Time
		merger bool
	}{
		{name: "the merger of an earlier visit", entry: stepClock.Add(-48 * time.Hour)},
		{name: "the merger of this visit, entered at the completion's moment", entry: retroCompleted, merger: true},
		{name: "the merger of this visit, entered after the completion", entry: retroCompleted.Add(time.Minute), merger: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, stepRoot(t, pool, phase.Merging), phase.Merging)
			startedUncounted(t, pool, "LEGION-208", placeOf("merge", 0))
			seedPR(t, pool, record.PullRequest{State: record.PullRequestMerged, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42,
				Branch: "legion/LEGION-208", HeadSHA: "head", MergeSHA: "merge", Failing: []string{}})
			stepChild(t, pool, "LEGION-209", phase.Testing, nil)
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, CompletedAt: retroCompleted})
			releaseBeforeEntry(t, pool, "LEGION-208", claim.RoleImplementer, 5, retroCompleted.Add(-time.Hour))
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleMerger})
			releaseBeforeEntry(t, pool, "LEGION-208", claim.RoleMerger, 2, tc.entry)
			applyFacts(t, pool, stepEngine(nil))("boot", intake.DaemonBooted{Boot: 1})
			if got := issueAt(t, pool, "LEGION-208"); got != phase.Verifying {
				t.Fatalf("LEGION-208 stands at %s after the boot took its merge, want verifying", got)
			}
			writes := stepWrites(t, pool, "LEGION-208")
			if !tc.merger {
				id := StepID("LEGION-208", 1, placeOf("merge", 0), 1)
				if len(writes) != 2 || writes[0].ID != id || writes[1].ID != id {
					t.Fatalf("step rows = %+v, want the merge's start and end at the count 1", writes)
				}
				start, end := writes[0], writes[1]
				if !isStart(start) || start.Kind != "merge" || start.Role != "merger" || start.Agent != "" {
					t.Fatalf("the merge's start = %+v, want a merge with no agent", start)
				}
				assertEnd(t, end, "merge", 0, 1, "passed", nil)
				assertMadeMergePullRequest(t, start, end)
				if end.Agent != "" || end.Role != "merger" || end.StartedAt == nil || !end.StartedAt.Equal(*start.StartedAt) {
					t.Fatalf("the merge's end = %+v, want no agent and the start's moment %v: the merger's entry %s is an earlier visit's",
						end, start.StartedAt, tc.entry)
				}
				if runs := mergeRuns(t, pool, "LEGION-208"); runs != 0 {
					t.Fatalf("step_starts holds %d runs of LEGION-208's merge, want none: no merger ran it", runs)
				}
				return
			}
			if len(writes) != 1 || writes[0].ID != StepID("LEGION-208", 1, placeOf("merge", 0), 0) {
				t.Fatalf("step rows = %+v, want the merge's one end at the count 0", writes)
			}
			end := writes[0]
			assertEnd(t, end, "merge", 0, 1, "passed", nil)
			if end.Agent != treeRoleToken(t, "LEGION-208", claim.RoleMerger) || end.StartedAt == nil || !end.StartedAt.Equal(tc.entry) {
				t.Fatalf("the merge's end = %+v, want the merger of this visit, started at its entry %s", end, tc.entry)
			}
		})
	}
}

// An issue at admitted runs no step: the architect works that phase, and the task's first step is
// planning. So an end and a start of the step an issue at admitted stands in write nothing, and the
// opening of its gate (StartFirstPhase) writes the start of planning and no end: startAgent and
// upgradedStart are never asked there, and endOfTransition's answer is read by no end.
func TestAnIssueAtAdmittedRunsNoStep(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Admitted)
	engine := stepEngine(nil)
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		s, err := firstScope(ctx, tx, engine, root)
		if err != nil {
			return err
		}
		w := s.walk
		if err := engine.endStep(ctx, tx, record.Run{}, root, w, standingIn(record.StandsAt(root)), stepStopped); err != nil {
			return err
		}
		return engine.StartStepRecord(ctx, tx, root)
	})
	if writes := stepWrites(t, pool, root.Key); len(writes) != 0 {
		t.Fatalf("an end and a start at admitted wrote %+v, want nothing", writes)
	}
	firstStep(t, pool, engine, root.Key)
	writes := stepWrites(t, pool, root.Key)
	if len(writes) != 1 || !isStart(writes[0]) || writes[0].Kind != "step" || writes[0].Step != 1 || writes[0].Role != "planner" {
		t.Fatalf("the move out of admitted wrote %+v, want the start of step 1 alone", writes)
	}
}

// A started step's task names the run it opens as the request of each check result its worker
// records (`dispatch result --request-id`): `step/` and the id the step's Dispatch record is
// written under (stepWrite), once. A second start of the same step names its own run, not the
// first, and a resume of the step's work names the run that stands open (resumeTaskFrom).
func TestAStartedStepsTaskNamesItsRecordAsItsRequest(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, stepRoot(t, pool, phase.Planning), phase.Planning)
	engine := stepEngine(nil)
	const key = "LEGION-208"
	names := func(task, id string) bool {
		return strings.Count(task, "request id is") == 1 && strings.Contains(task, "Your request id is `step/"+id+"`")
	}
	move(t, pool, engine, key, TriggerPlannerCompleted, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	tested, _ := runOf(stepWrites(t, pool, key), "step", 3)
	if task := newestStart(t, pool, key, claim.RoleTester).Task; tested.ID == "" || !names(task, tested.ID) {
		t.Fatalf("the tester's task = %q, want it to name once the request of its step's record, step/%s", task, tested.ID)
	}
	move(t, pool, engine, key, TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, key, TriggerReviewRejected, record.TaskPlace{}, record.PhaseRow{})
	again, _ := runOf(stepWrites(t, pool, key), "step", 2)
	if want := StepID(key, 1, placeOf("step", 2), 2); again.ID != want {
		t.Fatalf("the implementer's second start of step 2 has the record %s, want %s", again.ID, want)
	}
	if task := newestStart(t, pool, key, claim.RoleImplementer).Task; !names(task, again.ID) {
		t.Fatalf("the implementer's second task = %q, want it to name once the request of its second run, step/%s", task, again.ID)
	}
	var resume string
	onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		s, err := firstScope(ctx, tx, engine, issue)
		if err != nil {
			return err
		}
		resume, err = engine.ResumeTask(ctx, tx, s)
		return err
	})
	if !names(resume, again.ID) {
		t.Fatalf("the implementer's resume task = %q, want it to name once the request of its open run, step/%s", resume, again.ID)
	}
}

// A relaunch on another role profile ends its agent's run and opens another attempt of the same
// step, a record of its own (splitAtProfile). The entry the new run keeps names the new record as
// its request in place of the ended run's, and so does a send of that entry to a claim behind it
// (SendOwedEntry). Its control is 655e4dc0, where both name the ended run.
func TestAProfileSplitNamesItsNewRunAsTheRequest(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	root := stepRoot(t, pool, phase.Implementing)
	seedAt(t, pool, root, phase.Implementing)
	bootBefore(t, pool, engine)
	factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, root.Key)
		if err != nil {
			return err
		}
		s, err := engine.scopeOf(ctx, tx, *issue, "default")
		if err != nil {
			return err
		}
		return engine.start(ctx, tx, s, claim.RoleImplementer, record.WaitedStart{}, taskPull{})
	})
	var ended, opened record.Run
	factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, root.Key)
		if err != nil {
			return err
		}
		runs, err := engine.store.OpenRuns(ctx, tx, []string{root.Key})
		if err != nil {
			return err
		}
		for _, run := range runs {
			if run.Ref.Kind() != record.PlaceStep || run.Ref.Position() != 2 {
				continue
			}
			ended = run
			if err := engine.store.KeepStartTotals(ctx, tx, run.Ref, record.StartTotals{Generation: 1, Live: true, FromZero: 2}); err != nil {
				return err
			}
			if err := engine.store.KeepLaunch(ctx, tx, record.LaunchKey{Claim: run.Claim, Generation: 1}, "legacy"); err != nil {
				return err
			}
			if err := engine.store.KeepLaunch(ctx, tx, record.LaunchKey{Claim: run.Claim, Generation: 2}, "rebuilt"); err != nil {
				return err
			}
			if err := engine.splitAtProfile(ctx, tx, *issue, run.Claim, 2); err != nil {
				return err
			}
			after, err := engine.store.OpenRuns(ctx, tx, []string{root.Key})
			if err != nil {
				return err
			}
			for _, next := range after {
				if next.Ref.Place() == run.Ref.Place() {
					opened = next
				}
			}
			return nil
		}
		return nil
	})
	if ended.Kept.ID == "" || opened.Kept.ID == "" || opened.Ref.Starts() <= ended.Ref.Starts() {
		t.Fatalf("the split ended %+v and opened %+v, want a later attempt of the implementer's step", ended.Ref, opened.Ref)
	}
	names := func(task, id string) bool {
		return strings.Count(task, "request id is") == 1 && strings.Contains(task, "Your request id is `step/"+id+"`")
	}
	if !names(opened.Entry.Task, opened.Kept.ID) {
		t.Errorf("the split run's entry task = %q, want it to name once its own record, step/%s, not the ended run's, step/%s", opened.Entry.Task, opened.Kept.ID, ended.Kept.ID)
	}
	factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, root.Key)
		if err != nil {
			return err
		}
		s, err := engine.scopeOf(ctx, tx, *issue, "default")
		if err != nil {
			return err
		}
		return engine.SendOwedEntry(ctx, tx, s, claim.RoleImplementer, opened)
	})
	if task := newestStart(t, pool, root.Key, claim.RoleImplementer).Task; !names(task, opened.Kept.ID) {
		t.Errorf("the owed entry's send = %q, want it to name once the split run's record, step/%s", task, opened.Kept.ID)
	}
}
