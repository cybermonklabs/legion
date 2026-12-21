package admit

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testrank"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// firstAdmissionProject takes the project's cutover before any fixture run exists. Work seeded
// afterwards has to earn its first permit; a working phase or an owed start is not an old run.
func firstAdmissionProject(t testing.TB, pool store.TxPool, project string) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		granted, _, err := record.NewStore().CutOverRunPermits(ctx, tx, project, fixedNow)
		if err != nil {
			return err
		}
		if len(granted) != 0 {
			return fmt.Errorf("first-admission fixture cut over after runs existed: %v", granted)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// countedFixturePool is pool through the daemon's counted hand-out (testpg.Counted), so a fact this
// package's tests apply takes the fact lock on a connection counted in facts.
func countedFixturePool(pool store.TxPool) store.TxPool {
	return testpg.Counted(pool)
}

// applyRankedFact applies a committed fact as the daemon does (asTheDaemon) and then settles every
// admission among handlers as the daemon's timer and rank reader would (settleAdmission): the pass
// the fact owes runs (intake.OwedPass), and the separate reads of the rank it asks for answer. So
// an assertion of what the fact admitted holds the owed pass to what the fact's own pass decided. A
// test that pins that a fact runs no pass applies it with applyUnsettled instead.
func applyRankedFact(t testing.TB, ctx context.Context, pool store.TxPool, source, id string, fact intake.Fact, handlers ...intake.Handler) (intake.Result, error) {
	t.Helper()
	pool = testpg.Counted(pool)
	applied, through := asTheDaemon(t, ctx, pool, id, fact, handlers)
	result, err := intake.ApplyFact(ctx, pool, source, id, applied, through...)
	if err == nil && !pg.CommitScoped(ctx) {
		for _, h := range handlers {
			if a, ok := h.(*Admission); ok {
				settleAdmission(t, pool, a)
			}
		}
	}
	return result, err
}

// applyUnsettled applies a committed fact as the daemon does (asTheDaemon) and settles nothing
// after it: no owed pass runs and no rank read answers, so a test reads what the fact's own
// transaction did.
func applyUnsettled(t testing.TB, pool store.TxPool, source, id string, fact intake.Fact, handlers ...intake.Handler) {
	t.Helper()
	pool = testpg.Counted(pool)
	applied, through := asTheDaemon(t, context.Background(), pool, id, fact, handlers)
	if _, err := intake.ApplyFact(context.Background(), pool, source, id, applied, through...); err != nil {
		t.Fatalf("apply %s/%s: %v", source, id, err)
	}
}

// asTheDaemon is fact and handlers as the daemon applies fact under id. A phase worker's completion
// applies as the completion route applies one: the fact as the route builds it (routeFact), first
// through the workflow core's runner over the engine among handlers, on that engine's clock
// (workflowcore.Completion), which decides what the completion advances, then through handlers,
// admission's reaction to that move among them. Any other fact, and a completion handlers hold no
// engine for, applies as it is given. pool is a counted hand-out (testpg.Counted), which takes the
// fact turn the runner takes (corerun.Pool).
func asTheDaemon(t testing.TB, ctx context.Context, pool store.TxPool, id string, fact intake.Fact, handlers []intake.Handler) (intake.Fact, []intake.Handler) {
	t.Helper()
	completion, ok := fact.(intake.HandoffComplete)
	if !ok {
		return fact, handlers
	}
	for _, h := range handlers {
		if engine, ok := h.(*workflow.Engine); ok {
			built, err := routeFact(ctx, pool, completion)
			if err != nil {
				t.Fatalf("build completion %s as the route does: %v", id, err)
			}
			runner := workflowcore.Runner(pool.(corerun.Pool), workflowcore.New(record.NewStore(), engine)).WithClock(engine)
			return built, append([]intake.Handler{workflowcore.Completion(runner, id)}, handlers...)
		}
	}
	return fact, handlers
}

// routeFact is fact as the completion route builds it from the claim that completes (api's
// completionStanding): on an issue with a plan, a fact that names no task is of the task of the
// claim's run at the issue's generation, else of the task that merges; the claim serves the run
// whose generation the fact names (Serving); OwnClaim says whether it is the role's own claim of
// the issue; and a fact that names the handoff record the route wrote carries the report the
// record holds, as one JSON object.
func routeFact(ctx context.Context, pool store.TxPool, fact intake.HandoffComplete) (intake.HandoffComplete, error) {
	if fact.Task == "" {
		if err := store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			records := record.NewStore()
			issue, err := records.Issue(ctx, tx, fact.Issue)
			if err != nil || issue == nil {
				return err
			}
			stored, err := records.Plan(ctx, tx, issue.Key, issue.Generation)
			if err != nil || stored == nil {
				return err
			}
			run, ran, err := records.RunOfClaim(ctx, tx, issue.Key, issue.Generation, fact.Claim)
			if err != nil {
				return err
			}
			id := run.Ref.Task().String()
			if !ran {
				id, _ = stored.MergingTask()
			}
			if task, ok := stored.TaskOf(id); ok {
				fact.Task = task.Task
			}
			return nil
		}); err != nil {
			return fact, fmt.Errorf("read the task of completion of %s: %w", fact.Issue, err)
		}
	}
	if fact.Serving == 0 {
		fact.Serving = fact.Generation
	}
	if project, ok := fact.Claim.Project(); ok {
		own, err := claim.NewToken(project, fact.Issue, fact.Role)
		fact.OwnClaim = err == nil && own == fact.Claim
	}
	if fact.HandoffRecord != "" && fact.Report == "" {
		report, _ := json.Marshal(map[string]string{"record": fact.HandoffRecord})
		fact.Report = string(report)
	}
	return fact, nil
}

// settleAdmission runs what a owes once a fact has committed, as the daemon runs it with no other
// fact arriving: the owed pass (settleOwedPasses) and the rank reads the passes ask for
// (drainRank), until a owes neither.
func settleAdmission(t testing.TB, pool store.TxPool, a *Admission) {
	t.Helper()
	pool = testpg.Counted(pool)
	for {
		settleOwedPasses(t, pool, a)
		drainRank(t, pool, a)
		if owed, paid, _ := a.OwedPasses(); owed <= paid {
			return
		}
	}
}

// owedPassDelivery numbers the owed passes the tests apply, so each has an event id of its own.
var owedPassDelivery atomic.Uint64

// settleOwedPasses applies intake.OwedPass while a owes a pass (Admission.OwedPasses), each from
// the last pass a committed, as the daemon's timer applies it once the rest has passed, and
// answers how many it applied. An owed pass pays what it read at its start, so one apply settles
// every pass owed before it; a second is only for a count an owe raised after it began.
func settleOwedPasses(t testing.TB, pool store.TxPool, a *Admission) int {
	t.Helper()
	for applied := 0; ; applied++ {
		owed, paid, last := a.OwedPasses()
		if owed <= paid {
			return applied
		}
		if applied == 3 {
			t.Fatalf("%d owed passes left the owed count %d above the count paid, %d", applied, owed, paid)
		}
		applyOwedPass(t, pool, a, last.Began)
	}
}

// applyOwedPass applies one intake.OwedPass to a, as the daemon's timer applies it, measured from
// the pass that began at since.
func applyOwedPass(t testing.TB, pool store.TxPool, a *Admission, since time.Time) {
	t.Helper()
	pool = testpg.Counted(pool)
	id := fmt.Sprintf("owed-pass:%s:test:%d", a.project, owedPassDelivery.Add(1))
	if _, err := intake.ApplyFact(context.Background(), pool, "owed-pass", id, intake.OwedPass{Since: since}, a); err != nil {
		t.Fatalf("apply the owed pass %s: %v", id, err)
	}
}

func drainRank(t testing.TB, pool store.TxPool, a *Admission) {
	t.Helper()
	for {
		ask, ok := a.TakeRankAsk()
		if !ok {
			return
		}
		answer := buildTestRank(t, pool, a, ask, record.PriorityFirst)
		applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: ask, Answer: &answer})
		if taken, _ := a.RankDecision(); taken != ask.ID {
			t.Fatalf("fixture's decision for %+v was discarded: %+v", ask, readTestRank(t, pool, a).Unread)
		}
	}
}

func readTestRank(t testing.TB, pool store.TxPool, a *Admission) record.RankState {
	t.Helper()
	state, err := store.ReadOnly(context.Background(), pool, "read rank state", func(ctx context.Context, tx pgx.Tx) (record.RankState, error) {
		return a.store.RankState(ctx, tx, a.project)
	})
	if err != nil {
		t.Fatal(err)
	}
	return state
}

// A restarted fixture can take the same ask ID and reuse the old Admission's address.
// Use a process-wide sequence so those facts have distinct delivery IDs.
var rankFixtureDelivery atomic.Uint64

func applyTestRank(t testing.TB, pool store.TxPool, a *Admission, fact intake.RankDecisionRead) {
	t.Helper()
	pool = testpg.Counted(pool)
	id := fmt.Sprintf("%s:%d", a.project, rankFixtureDelivery.Add(1))
	if _, err := intake.ApplyFact(context.Background(), pool, "test-rank", id, fact, a); err != nil {
		t.Fatalf("apply the rank decision: %v", err)
	}
}

// seedFixtureRank gives a test of one particular pass a decision from before that pass.
// It avoids running the separate read's pass and measuring that pass's unrelated repairs.
func seedFixtureRank(t testing.TB, pool store.TxPool, a *Admission) {
	t.Helper()
	ctx := context.Background()
	var ask intake.RankAsk
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		judged, err := (&operation{Admission: a}).finalJudgement(ctx, tx)
		if err != nil {
			return err
		}
		ask = rankAskOf(a.project, judged)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	answer := buildTestRank(t, pool, a, ask, record.PriorityFirst)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return a.store.PutRankState(ctx, tx, a.project, record.RankState{Decision: &answer})
	}); err != nil {
		t.Fatal(err)
	}
}

func buildTestRank(t testing.TB, pool store.TxPool, a *Admission, ask intake.RankAsk, setting record.RankSetting) record.RankDecision {
	t.Helper()
	answer, err := store.ReadOnly(context.Background(), pool, "build fixture's rank decision", func(ctx context.Context, tx pgx.Tx) (record.RankDecision, error) {
		readAt := a.now()
		byKey := make(map[string]testrank.Issue, len(ask.Returned)+len(ask.Starting)+len(ask.Holding))
		for _, keys := range [][]string{ask.Returned, ask.Starting, ask.Holding} {
			for _, key := range keys {
				if _, known := byKey[key]; known {
					continue
				}
				i, err := a.store.Issue(ctx, tx, key)
				if err != nil {
					return record.RankDecision{}, err
				}
				if i == nil {
					return record.RankDecision{}, fmt.Errorf("no issue %s for the ask", key)
				}
				byKey[key] = testrank.Issue{Rank: i.Rank, Priority: i.AdmissionPriority(), Seq: i.LastDispatchSeq}
			}
		}
		return *testrank.Decision(ask, setting, readAt, func(key string) testrank.Issue { return byKey[key] }), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return answer
}

// lineEntryOf is key's entry in the test project's waiting line, judged as waitingLine judges it
// (judgedLine), and false where the line holds none.
func lineEntryOf(t *testing.T, pool *pgxpool.Pool, key string) (record.LineEntry, bool) {
	t.Helper()
	var found record.LineEntry
	var stands bool
	for _, entry := range judgedLine(t, pool, testProject, nil) {
		if entry.Issue.Key == key {
			found, stands = entry, true
		}
	}
	return found, stands
}

// assertStandsAs reads that key stands in the waiting line as kind, in part, holding a slot or
// not as holds says: the place a row of the line's kinds is about, read before the pass that
// promotes it.
func assertStandsAs(t *testing.T, pool *pgxpool.Pool, key string, kind record.LineKind, part record.LinePart, holds bool) {
	t.Helper()
	entry, stands := lineEntryOf(t, pool, key)
	if !stands {
		t.Fatalf("%s stands nowhere in the waiting line %v, want it there as %s", key, waitingLine(t, pool, testProject, nil), kind)
	}
	if entry.Kind != kind || entry.Part != part || entry.Holds != holds {
		t.Fatalf("%s stands in the line as %s in part %s holding a slot %t, want %s in part %s holding a slot %t",
			key, entry.Kind, entry.Part, entry.Holds, kind, part, holds)
	}
}

// assertNotStarted fails where key holds an admission slot or a run permit: every start of a new
// run grants it its permit, with the slot where it takes one (record.Store.PutSlot), so no pass has
// started a run of key. after names what the test applied last.
func assertNotStarted(t *testing.T, pool *pgxpool.Pool, key, after string) {
	t.Helper()
	if held, permit := holdsSlot(t, pool, key), issue(t, pool, key).RunPermit; held || permit != nil {
		t.Fatalf("after %s %s holds a slot %t and the run permit %+v, want no run of it started: no slot and no permit", after, key, held, permit)
	}
}

// assertTheAnswerStarts answers ask with the fixture's decision for it (buildTestRank) and applies
// that answer as the rank reader does, settling nothing after it (applyTestRank), so what it reads
// is the answer's own transaction, the rank read's pass: admission takes the answer, key's new run
// starts on it with a slot and a run permit, key and holders alone hold the slots, so no other run
// took one ahead of key, and the transaction reads the project's live records once (reads) and
// queues at most one admission block event (admissionEvents).
func assertTheAnswerStarts(t *testing.T, pool *pgxpool.Pool, a *Admission, reads *passReads, ask intake.RankAsk, key string, holders ...string) {
	t.Helper()
	answer := buildTestRank(t, pool, a, ask, record.PriorityFirst)
	live, events := reads.live, len(admissionEvents(t, pool))
	applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: ask, Answer: &answer})
	if taken, _ := a.RankDecision(); taken != ask.ID {
		t.Fatalf("the answer to the ask %+v was not taken: %+v", ask, readTestRank(t, pool, a).Unread)
	}
	if got := issue(t, pool, key); !holdsSlot(t, pool, key) || got.RunPermit == nil {
		t.Fatalf("after the answer %s holds the run permit %+v on the slots %+v, want its new run started on the answer", key, got.RunPermit, slots(t, pool))
	}
	assertRowHolders(t, pool, append([]string{key}, holders...)...)
	if read := reads.live - live; read != 1 {
		t.Fatalf("the answer's pass read the project's live records %d times, want once", read)
	}
	if queued := len(admissionEvents(t, pool)) - events; queued > 1 {
		t.Fatalf("the answer's pass queued %d admission block events, want at most one", queued)
	}
}

// assertTheAnswerStartsAheadOf reads the rank ask a's last pass made (rankAsk), the pass asked
// names, and fails unless it asks for a line where key and added, a new root, start; then the
// answer to that ask starts key (assertTheAnswerStarts) and leaves added unstarted.
func assertTheAnswerStartsAheadOf(t *testing.T, pool *pgxpool.Pool, a *Admission, reads *passReads, key, added, asked string) {
	t.Helper()
	ask := rankAsk(t, a)
	if len(ask.Starting) != 2 || !slices.Contains(ask.Starting, key) || !slices.Contains(ask.Starting, added) {
		t.Fatalf("%s asked %+v, want a read of a line where %s and the new root %s start", asked, ask, key, added)
	}
	assertTheAnswerStarts(t, pool, a, reads, ask, key)
	assertNotStarted(t, pool, added, "the answer")
}
