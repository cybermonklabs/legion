package admit

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func seedStarted(t *testing.T, pool *pgxpool.Pool, key string, at phase.Phase, shape func(*record.Issue)) {
	t.Helper()
	seedSlottedInPhase(t, pool, testProject, key, key, at, shape)
}

func TestAWaitingIssueHoldsNoSlot(t *testing.T) {
	t.Parallel()
	const (
		blocker     = "LEGION-90"
		finished    = "LEGION-91"
		unrecorded  = "LEGION-92"
		openChild   = "LEGION-93"
		gatedChild  = "LEGION-94"
		implBlocked = "LEGION-10"
		childWait   = "LEGION-11"
		testing_    = "LEGION-12"
		heldBlocked = "LEGION-13"
		merging     = "LEGION-14"
		accepting   = "LEGION-15"
		noRow       = "LEGION-16"
		carriesRun  = "LEGION-17"
		allDone     = "LEGION-20"
		noLink      = "LEGION-21"
		onPerson    = "LEGION-22"
		gateClosed  = "LEGION-23"
	)
	pool := migratedPool(t)
	admission := quiet(t, 12)

	seedMirror(t, pool, blocker, "in_progress")
	seedMirror(t, pool, finished, "done")

	for _, waiting := range []struct {
		key   string
		at    phase.Phase
		shape func(*record.Issue)
	}{
		{key: implBlocked, at: phase.Implementing},
		{key: testing_, at: phase.Testing},
		{key: heldBlocked, at: phase.Held, shape: func(issue *record.Issue) {
			issue.Hold = &record.Hold{From: phase.Implementing, Reason: record.HoldEscalated}
		}},
	} {
		seedStarted(t, pool, waiting.key, waiting.at, waiting.shape)
		seedMirror(t, pool, waiting.key, "in_progress", blocker)
	}
	for _, past := range []struct {
		key string
		at  phase.Phase
	}{{key: merging, at: phase.Merging}, {key: accepting, at: phase.Accepting}} {
		seedStarted(t, pool, past.key, past.at, nil)
		seedMirror(t, pool, past.key, "in_progress", blocker)
	}
	for _, waiting := range []struct {
		key   string
		at    phase.Phase
		shape func(*record.Issue)
	}{
		{key: carriesRun, at: phase.Planning, shape: func(issue *record.Issue) { issue.TakenBack = true }},
	} {
		seedStarted(t, pool, waiting.key, waiting.at, waiting.shape)
		seedMirror(t, pool, waiting.key, "in_progress", blocker)
	}
	seedStarted(t, pool, noRow, phase.Implementing, nil)
	seedMirror(t, pool, noRow, "in_progress", unrecorded)
	seedStarted(t, pool, childWait, phase.Admitted, nil)
	seedGate(t, pool, record.DesignGate{Issue: childWait, ArtifactID: "artifact-11", LatestVersion: 1,
		ApprovedVersion: new(1), EverOpened: true})
	seedMirror(t, pool, childWait, "in_progress")
	seedMirrorChild(t, pool, openChild, "backlog", childWait)

	seedStarted(t, pool, allDone, phase.Implementing, nil)
	seedMirror(t, pool, allDone, "in_progress", finished)
	seedStarted(t, pool, noLink, phase.Implementing, nil)
	seedMirror(t, pool, noLink, "in_progress")
	seedStarted(t, pool, onPerson, phase.AwaitingPerson, func(issue *record.Issue) {
		issue.Awaiting = &record.Awaiting{Ask: "ask-22", Since: record.EventMark{Seq: 2, At: fixedNow}}
	})
	seedMirror(t, pool, onPerson, "in_progress", blocker)
	seedStarted(t, pool, gateClosed, phase.Admitted, nil)
	seedMirror(t, pool, gateClosed, "in_progress", blocker)
	seedMirrorChild(t, pool, gatedChild, "backlog", gateClosed)

	tick(t, pool, admission, "tick")

	assertRowHolders(t, pool, allDone, noLink, onPerson, gateClosed)

	for _, key := range []string{implBlocked, childWait, testing_, heldBlocked, noRow, carriesRun} {
		released := issue(t, pool, key)
		if released.ReleasedForWaitAt == nil || !released.ReleasedForWaitAt.Equal(fixedNow) {
			t.Errorf("%s was released at %v, want the moment of the pass, %v: the mark is what tells it from an issue that never started", key, released.ReleasedForWaitAt, fixedNow)
		}
	}
	if got := issue(t, pool, implBlocked).Phase; got != phase.Implementing {
		t.Errorf("the released issue stands in %s, want implementing: taking the slot away stops nothing of its work", got)
	}
	if got := issue(t, pool, heldBlocked); got.Phase != phase.Held || got.Hold == nil || got.Hold.From != phase.Implementing {
		t.Errorf("the released held issue = %#v, want it held from implementing exactly as it stood", got)
	}
	for _, key := range []string{implBlocked, childWait, testing_, heldBlocked, noRow, carriesRun} {
		assertWaitsOnce(t, pool, key)
	}
	line := waitingLine(t, pool, testProject, nil)
	for _, key := range []string{allDone, noLink, onPerson, gateClosed} {
		if slices.Contains(line, key) {
			t.Errorf("%s stands in the waiting line %v, want it out of the line: it holds its slot and waits for none", key, line)
		}
	}
	for _, key := range []string{merging, accepting} {
		if marked := issue(t, pool, key).ReleasedForWaitAt; marked != nil {
			t.Errorf("%s carries a release for a wait at %v, want none: the unbound issue has no slot for the wait to take", key, marked)
		}
		if slices.Contains(line, key) {
			t.Errorf("%s stands in the waiting line %v, want it out of the line: the unbound issue needs no slot", key, line)
		}
	}

	root := issue(t, pool, gateClosed)
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		issues, err := records.LiveIssues(ctx, tx, testProject)
		if err != nil {
			t.Fatalf("list the project's issues: %v", err)
		}
		facts, err := record.ReadLineFacts(ctx, tx, records, testProject, issues, nil)
		if err != nil {
			t.Fatalf("read the line facts: %v", err)
		}
		if !record.CanWaitOnPerson(root, facts.Gates[root.Tree], true) {
			t.Fatalf("the root whose gate has never opened may wait on no person, want it able to: it kept the slot that says the daemon started it")
		}
	})

	t.Run("a root that arrived from another tree keeps the row it carries", func(t *testing.T) {
		const (
			arrived   = "LEGION-30"
			left      = "LEGION-31"
			returning = "LEGION-32"
			blocker   = "LEGION-98"
		)
		pool := migratedPool(t)
		admission := quiet(t, 1)
		seedStarted(t, pool, arrived, phase.Implementing, func(issue *record.Issue) {
			issue.HandedOverFrom = left
			issue.Status = "todo"
		})
		seedMirror(t, pool, arrived, "todo", blocker)
		seedMirror(t, pool, blocker, "in_progress")
		putIssue(t, pool, record.Issue{Key: returning, Repo: "acme/widgets", DefaultBranch: "main",
			GitHubRepo: "acme/widgets", Project: testProject, Title: returning, Tree: returning,
			Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "A", HandedOver: true})
		seedLifecycle(t, pool, returning)
		seedMirror(t, pool, returning, "in_progress")
		oweStart(t, pool, returning, returning, phase.Implementing)

		tick(t, pool, admission, "tick")

		assertRowHolders(t, pool, arrived)
		if got := issue(t, pool, arrived); got.ReleasedForWaitAt != nil {
			t.Fatalf("%s is marked released for a wait at %v, want no mark: it holds the row it arrived with", arrived, got.ReleasedForWaitAt)
		}
	})
}

func TestAReleasedIssueThatPassesItsReviewLeavesTheLine(t *testing.T) {
	t.Parallel()
	const (
		key     = "LEGION-40"
		blocker = "LEGION-49"
	)
	pool := migratedPool(t)
	admission := quiet(t, 4)
	seedMirror(t, pool, blocker, "in_progress")
	seedStarted(t, pool, key, phase.Reviewing, nil)
	seedMirror(t, pool, key, "in_progress", blocker)

	tick(t, pool, admission, "release")
	if released := issue(t, pool, key); released.ReleasedForWaitAt == nil || holdsSlot(t, pool, key) {
		t.Fatalf("%s = %+v holding a slot %t, want it released for its wait: the premise is an issue in reviewing that a link holds",
			key, released, holdsSlot(t, pool, key))
	}
	if line := waitingLine(t, pool, testProject, nil); !slices.Contains(line, key) {
		t.Fatalf("the waiting line is %v, want %s in it while it waits in reviewing", line, key)
	}

	accepted := issue(t, pool, key)
	accepted.Phase, accepted.Status, accepted.DispatchStatus = phase.Accepting, "needs_review", "needs_review"
	putIssue(t, pool, accepted)
	tick(t, pool, admission, "past-review")

	if got := issue(t, pool, key); got.ReleasedForWaitAt != nil || holdsSlot(t, pool, key) {
		t.Fatalf("%s = %+v holding a slot %t, want no mark and no slot: in accepting it holds none, so no wait keeps one from it",
			key, got, holdsSlot(t, pool, key))
	}
	if line := waitingLine(t, pool, testProject, nil); slices.Contains(line, key) {
		t.Fatalf("the waiting line is %v, want %s out of it: in accepting it needs no slot", line, key)
	}
}

// What this test defends: the returned count equals the number of `inUse--` executions. That decrement is the only change to inUse
// in releaseSlotsForWaits, and it runs once for each slot the store gave back. A decrement for a slot the loop skips, a second
// decrement, or a continue or nil-error return between a release and its decrement makes the count disagree with the slots that
// left the table.
//
// What this test does not check:
//   - The caller. promoteHolds adds the count to its released total (`released += waiting`). A caller that counts it twice breaks a
//     different invariant in a different function.
//   - The facts a pass reads. The test sets facts.Waits by hand after reread, where a pass gets them from blockers.JudgeLine.
//   - The declared-wait mark. No declared wait is seeded, so MarkDeclaredWaitRelease writes no row for LEGION-52: the test runs that
//     branch but does not show the mark is written. TestADeclaredWaitGivesTheSlotBackAndItsReturnNeedsNoSpareSlot covers the write:
//     without the mark, its waiter cannot take its slot back unless a slot is spare.
//     Checked: with MarkDeclaredWaitRelease forced to write no row, that test fails at its holders assertion and this one passes.
func TestTheSlotsReleasedForWaitsAreTheSlotsTheStoreGaveBack(t *testing.T) {
	t.Parallel()
	const (
		linked   = "LEGION-50"
		working  = "LEGION-51"
		declared = "LEGION-52"
		blocker  = "LEGION-59"
	)
	pool := migratedPool(t)
	admission := quiet(t, 3)
	for _, key := range []string{linked, working, declared} {
		seedStarted(t, pool, key, phase.Implementing, nil)
	}
	held := len(slots(t, pool))

	var moves passMoves
	var released int
	if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		issues, own, facts, err := admission.reread(ctx, tx)
		if err != nil {
			return err
		}
		facts.Waits = map[string]record.StartedWait{linked: {Issues: []string{blocker}}, declared: {}}
		released, err = admission.releaseSlotsForWaits(ctx, tx, issues, own, facts, &moves)
		return err
	}); err != nil {
		t.Fatalf("release the slots of the waiting issues: %v", err)
	}

	gaveBack := held - len(slots(t, pool))
	if released != 2 || released != gaveBack {
		t.Fatalf("the release for waits counted %d slots and the store gave back %d of %d, want 2 and 2: %s waits on %s and %s on its "+
			"declared wait, so each gives its slot back, and %s waits on nothing and keeps its slot", released, gaveBack, held,
			linked, blocker, declared, working)
	}
	assertRowHolders(t, pool, working)
	for key, want := range map[string]bool{linked: true, working: false, declared: true} {
		if got := issue(t, pool, key).ReleasedForWaitAt != nil; got != want {
			t.Errorf("%s marked released for its wait = %t, want %t", key, got, want)
		}
	}
	var taken []string
	for _, move := range moves.taken {
		taken = append(taken, move.Issue)
	}
	slices.Sort(taken)
	if want := []string{linked, declared}; !slices.Equal(taken, want) {
		t.Errorf("the pass recorded the slots of %v as taken, want %v: one take for each slot the count counts", taken, want)
	}
}
