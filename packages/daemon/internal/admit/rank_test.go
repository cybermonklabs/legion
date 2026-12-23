package admit

import (
	"context"
	"errors"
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
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const rankFirst, rankSecond = "LEGION-1", "LEGION-2"

// rankFact applies f through a and settles the pass it owes (settleOwedPasses), so its pass's ask
// stands as the fact's own pass left it; the ask itself is the test's to take (rankAsk).
func rankFact(t *testing.T, pool *pgxpool.Pool, a *Admission, id string, f intake.Fact, handlers ...intake.Handler) {
	t.Helper()
	if result, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "rank-test", id, f, append(handlers, a)...); err != nil || result.Refusal != nil {
		t.Fatalf("apply %s: %+v, %v", id, result, err)
	}
	settleOwedPasses(t, pool, a)
}

func rankAsk(t *testing.T, a *Admission) intake.RankAsk {
	t.Helper()
	ask, ok := a.TakeRankAsk()
	if !ok {
		t.Fatal("no delivery rank request")
	}
	return ask
}

func rankBoot(t *testing.T, pool *pgxpool.Pool, a *Admission) {
	t.Helper()
	if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		_, err := a.Reconcile(ctx, tx, nil, 0, intake.DispatchConsumerPosition{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// A decision stored before a restart still orders the line after it: the boot marks it unread and
// asks for a fresh read, and the issue the stored decision ranks first takes the free slot.
func TestRankBootPromotesByTheStoredDecisionAndReadsAgain(t *testing.T) {
	t.Parallel()
	pool, a := migratedPool(t), quiet(t, 1)
	seedWaiting(t, pool, rankFirst, "A")
	seedWaiting(t, pool, rankSecond, "B")
	old := buildTestRank(t, pool, a, intake.RankAsk{Project: testProject, Starting: []string{rankFirst, rankSecond}}, record.PriorityFirst)
	inTx(t, pool, func(tx pgx.Tx) {
		if err := a.store.PutRankState(t.Context(), tx, testProject, record.RankState{Decision: &old}); err != nil {
			t.Fatal(err)
		}
	})
	rankBoot(t, pool, a)
	if got := readTestRank(t, pool, a); got.Decision == nil || got.Unread == nil || got.Unread.Reason != record.RankReasonBoot {
		t.Fatalf("rank on boot = %+v, want the stored decision kept with boot's unread", got)
	}
	assertSlots(t, pool, []record.Slot{{Issue: rankFirst, Index: 0, AdmittedAt: fixedNow}})
	if !treeOpen(t, pool, rankFirst) || treeOpen(t, pool, rankSecond) {
		t.Fatalf("the boot opened the tree of %s %t and of %s %t, want the first by the stored decision alone",
			rankFirst, treeOpen(t, pool, rankFirst), rankSecond, treeOpen(t, pool, rankSecond))
	}
	ask := rankAsk(t, a)
	if !slices.Equal(ask.Starting, []string{rankFirst, rankSecond}) || len(ask.Returned) != 0 || !slices.Equal(ask.Waiting, ask.Starting) {
		t.Fatalf("boot ask = %+v, want both starting and waiting for a slot", ask)
	}
	old.Bands[0].Starting = []string{rankSecond, rankFirst}
	applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: ask, Answer: &old})
	assertSlots(t, pool, []record.Slot{{Issue: rankFirst, Index: 0, AdmittedAt: fixedNow}})
	rankFact(t, pool, a, "next-pass", intake.ControllerTick{})
	if got := rankAsk(t, a); !slices.Equal(got.Starting, []string{rankSecond}) || !slices.Equal(got.Holding, []string{rankFirst}) || !slices.Equal(got.Waiting, []string{rankSecond}) {
		t.Fatalf("ask after grant = %+v, want %s starting and waiting and %s holding", got, rankSecond, rankFirst)
	}
}

func TestAPassAsksForRankAfterReturningASlot(t *testing.T) {
	t.Parallel()
	pool, a := migratedPool(t), quiet(t, 1)
	putIssue(t, pool, quietRootRecord(rankFirst, "A", phase.Implementing))
	seedLifecycle(t, pool, rankFirst)
	oweStart(t, pool, rankFirst, rankFirst, phase.Implementing)
	seedFixtureRank(t, pool, a)
	seeded := readTestRank(t, pool, a)

	applyUnsettled(t, pool, "rank-test", "return-slot", intake.ControllerTick{}, a)
	assertSlots(t, pool, []record.Slot{{Issue: rankFirst, Index: 0, AdmittedAt: fixedNow}})
	ask := rankAsk(t, a)
	if !slices.Equal(ask.Holding, []string{rankFirst}) || len(ask.Returned) != 0 {
		t.Fatalf("ask after returning a slot = %+v, want %s holding and no returned issue", ask, rankFirst)
	}
	if got := readTestRank(t, pool, a); !reflect.DeepEqual(got, seeded) {
		t.Fatalf("rank after returning a slot = %+v, unread %+v; want the seeded state %+v standing, since the pass writes none", got, got.Unread, seeded)
	}
}

// A pass that gives one issue its slot back and starts another's first phase in one round leaves
// slot holders and a line that the decision it read no longer covers, and no fact after it is
// sure to run a pass. So the pass asks for the next rank read itself once it commits, from the
// judgement its block was taken from, and writes no rank state. The returned issue's run continues
// on its permit; the first phase is a new run the current decision ranks, so it starts on the free
// slot. The pass is an owed pass over a store with the state events on, as the daemon's timer runs
// it, and the decision is current for the line before it, so the pass asks nothing before it
// promotes.
func TestAPassAsksForRankAfterReturningASlotAndStartingAFirstPhase(t *testing.T) {
	t.Parallel()
	const queued = "LEGION-3"
	pool, a := migratedPool(t), publishingAdmission(t, 2)
	// The work of rankFirst came back. rankSecond is a root at admitted whose design gate stands
	// open, so its own first phase waits for a slot. queued stays in the line behind the full cap.
	seedUnslottedRoot(t, pool, rankFirst, "A", phase.Implementing)
	oweStart(t, pool, rankFirst, rankFirst, phase.Implementing)
	seedUnslottedRoot(t, pool, rankSecond, "B", phase.Admitted)
	seedGate(t, pool, record.DesignGate{Issue: rankSecond, ArtifactID: "artifact-" + rankSecond, LatestVersion: 1, ApprovedVersion: new(1),
		ApprovedMark: record.EventMark{Seq: 4, At: fixedNow.Add(-time.Hour)}, EverOpened: true})
	seedWaiting(t, pool, queued, "C")
	assertStandsAs(t, pool, rankFirst, record.LineReturning, record.PartReturned, false)
	assertStandsAs(t, pool, rankSecond, record.LineFirstPhase, record.PartReturned, false)
	seedRewritten(t, pool)
	seedFixtureRank(t, pool, a)
	seeded := readTestRank(t, pool, a)

	oweOnePass(t, pool, a)
	if applied := settleOwedPasses(t, pool, a); applied != 1 {
		t.Fatalf("%d owed passes applied, want one", applied)
	}
	if !holdsSlot(t, pool, rankFirst) || !holdsSlot(t, pool, rankSecond) || holdsSlot(t, pool, queued) {
		t.Fatalf("slots after the pass = %+v, want %s and %s holding and %s waiting", slots(t, pool), rankFirst, rankSecond, queued)
	}
	if got := issue(t, pool, rankSecond).Phase; got == phase.Admitted {
		t.Fatalf("%s stands at admitted after the pass, want its first phase started on the slot it took", rankSecond)
	}
	assertWaiting(t, pool, []string{queued})
	ask := rankAsk(t, a)
	if !slices.Equal(ask.Holding, []string{rankFirst, rankSecond}) || len(ask.Returned) != 0 ||
		!slices.Equal(ask.Starting, []string{queued}) || !slices.Equal(ask.Waiting, []string{queued}) {
		t.Fatalf("ask after the pass = %+v, want %s and %s holding, and %s alone starting and waiting for a slot", ask, rankFirst, rankSecond, queued)
	}
	if got := readTestRank(t, pool, a); !reflect.DeepEqual(got, seeded) {
		t.Fatalf("rank after the pass = %+v, unread %+v; want the seeded state %+v standing, since the pass writes none", got, got.Unread, seeded)
	}
}

// An answer read while a link held the line's one issue back, applied after the link's blocker
// finished, was read for other issues waiting for a slot than wait now. It still ranks that issue,
// so it is taken with no unread state, the issue takes the free slot, and the pass reads again for
// the issues that wait for a slot now, whose comparison with the holders the slots reading needs.
func TestRankTakesAnAnswerReadForOtherIssuesWaitingForASlotAndReadsAgain(t *testing.T) {
	t.Parallel()
	rankRuleWaiting(t, false)
}

// rankRuleWaiting is TestRankTakesAnAnswerReadForOtherIssuesWaitingForASlotAndReadsAgain, its
// answers carrying revisions (sameRevisions) where revisions is set.
func rankRuleWaiting(t *testing.T, revisions bool) {
	const blocker = "LEGION-77"
	pool, a := migratedPool(t), quiet(t, 1)
	seedWaiting(t, pool, rankFirst, "A")
	seedMirror(t, pool, rankFirst, "todo", blocker)
	seedMirror(t, pool, blocker, "in_progress")
	rankBoot(t, pool, a)
	ask := rankAsk(t, a)
	if !slices.Equal(ask.Starting, []string{rankFirst}) || len(ask.Waiting) != 0 {
		t.Fatalf("ask = %+v, want %s starting and nothing waiting for a slot alone", ask, rankFirst)
	}
	answer := buildRuleRank(t, pool, a, ask, revisions)
	inTx(t, pool, func(tx pgx.Tx) {
		done := record.DispatchReading{Key: blocker, Project: testProject, Seq: 2,
			Status: record.Carry("done"), Parent: record.Carry(""), Blockers: record.Carry([]string{})}
		if err := record.NewStore().PutDispatchIssue(t.Context(), tx, done); err != nil {
			t.Fatal(err)
		}
	})
	applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: ask, Answer: &answer})
	if got := readTestRank(t, pool, a); got.Decision == nil || got.Unread != nil {
		t.Fatalf("rank state = %+v, unread %+v; want the answer taken with no unread state", got, got.Unread)
	}
	if !holdsSlot(t, pool, rankFirst) {
		t.Fatalf("%s did not take the free slot on the answer that ranks it", rankFirst)
	}
	retry := rankAsk(t, a)
	if retry.ID <= ask.ID || !slices.Equal(retry.Waiting, []string{rankFirst}) {
		t.Fatalf("retry = %+v after ask %+v, want %s waiting for a slot", retry, ask, rankFirst)
	}
	fresh := buildRuleRank(t, pool, a, retry, revisions)
	applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: retry, Answer: &fresh})
	if got := readTestRank(t, pool, a); got.Decision == nil || got.Unread != nil || !holdsSlot(t, pool, rankFirst) {
		t.Fatalf("rank state = %+v, unread %+v, slots %v; want the fresh answer taken and %s holding", got, got.Unread, slots(t, pool), rankFirst)
	}
}

// buildRuleRank is buildTestRank's priority-first answer to ask, carrying revisions
// (sameRevisions) where revisions is set: the rank-rule tests run with and without them.
func buildRuleRank(t *testing.T, pool *pgxpool.Pool, a *Admission, ask intake.RankAsk, revisions bool) record.RankDecision {
	t.Helper()
	answer := buildTestRank(t, pool, a, ask, record.PriorityFirst)
	if revisions {
		sameRevisions(&answer)
	}
	return answer
}

// An answer read while two returned issues stood in one order, applied after they swapped with
// no key joining or leaving the line, was read for another line: Dispatch kept the order sent in
// each band, which its first depends on. It still ranks both, so it is taken with no unread state
// and orders the returned issues in the line's own order, and the pass reads again for the new
// order.
func TestRankTakesAnAnswerReadForAnotherOrderOfTheReturnedIssuesAndReadsAgain(t *testing.T) {
	t.Parallel()
	rankRuleLine(t, false)
}

// rankRuleLine is TestRankTakesAnAnswerReadForAnotherOrderOfTheReturnedIssuesAndReadsAgain, its
// answers carrying revisions where revisions is set.
func rankRuleLine(t *testing.T, revisions bool) {
	const older, newer = "LEGION-31", "LEGION-32"
	pool, a := migratedPool(t), quiet(t, 1)
	firstAdmissionProject(t, pool, testProject)
	returnedAt := func(key string, at time.Time) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), `update outbox set created_at = $2 where kind = $3 and issue = $1`,
			key, at, string(record.OutboxKindSupervise)); err != nil {
			t.Fatalf("date the owed start of %s: %v", key, err)
		}
	}
	for _, key := range []string{older, newer} {
		putIssue(t, pool, quietRootRecord(key, "A", phase.Implementing))
		seedLifecycle(t, pool, key)
		oweStart(t, pool, key, key, phase.Implementing)
	}
	returnedAt(older, fixedNow.Add(-2*time.Hour))
	returnedAt(newer, fixedNow.Add(-time.Hour))
	rankBoot(t, pool, a)
	ask := rankAsk(t, a)
	if !slices.Equal(ask.Returned, []string{older, newer}) {
		t.Fatalf("ask = %+v, want %s then %s returned", ask, older, newer)
	}
	answer := buildRuleRank(t, pool, a, ask, revisions)
	returnedAt(older, fixedNow.Add(-30*time.Minute))
	applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: ask, Answer: &answer})
	if got := readTestRank(t, pool, a); got.Decision == nil || got.Unread != nil {
		t.Fatalf("rank state = %+v, unread %+v; want the answer taken with no unread state", got, got.Unread)
	}
	assertSlots(t, pool, []record.Slot{{Issue: newer, Index: 0, AdmittedAt: fixedNow}})
	retry := rankAsk(t, a)
	if retry.ID <= ask.ID || !slices.Equal(retry.Returned, []string{newer, older}) {
		t.Fatalf("retry = %+v after ask %+v, want %s then %s returned", retry, ask, newer, older)
	}
	fresh := buildRuleRank(t, pool, a, retry, revisions)
	applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: retry, Answer: &fresh})
	if got := readTestRank(t, pool, a); got.Decision == nil || got.Unread != nil {
		t.Fatalf("rank state = %+v, unread %+v; want the fresh answer taken", got, got.Unread)
	}
	assertSlots(t, pool, []record.Slot{{Issue: newer, Index: 0, AdmittedAt: fixedNow}})
}

// An unchanged answer asks for no further read when returned work stands in two bands against the
// line's own order. The older issue came back first at P2 and the newer after it at P1, both behind a
// full cap, so the line holds them oldest first and Dispatch ranks the newer first; then a new
// root joins, which the decision does not rank, and the pass asks. The control puts both in one
// band.
func TestAnUnchangedAnswerAsksNoFurtherReadForReturnedWorkInTwoBands(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		older, newer record.Priority
	}{
		{"returned work in two bands, against the line's own order", record.P2, record.P1},
		{"control: returned work in one band", record.P2, record.P2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const older, newer, holder, joiner = "LEGION-31", "LEGION-32", "LEGION-9", "LEGION-40"
			pool, a := migratedPool(t), quiet(t, 1)
			// The returned work below is not a run an earlier release left in flight: it has to earn
			// its first permit, so it waits behind the full cap rather than continuing.
			firstAdmissionProject(t, pool, testProject)
			seedSlotted(t, pool, holder, "A")
			for key, priority := range map[string]record.Priority{older: tc.older, newer: tc.newer} {
				issue := quietRootRecord(key, "A", phase.Implementing)
				issue.Resolved = record.Resolved{Priority: priority, Known: true}
				putIssue(t, pool, issue)
				seedLifecycle(t, pool, key)
				oweStart(t, pool, key, key, phase.Implementing)
			}
			for key, at := range map[string]time.Time{older: fixedNow.Add(-2 * time.Hour), newer: fixedNow.Add(-time.Hour)} {
				if _, err := pool.Exec(t.Context(), `update outbox set created_at = $2 where kind = $3 and issue = $1`,
					key, at, string(record.OutboxKindSupervise)); err != nil {
					t.Fatalf("date the owed start of %s: %v", key, err)
				}
			}
			rankBoot(t, pool, a)
			answerUnchanged := func(ask intake.RankAsk) (intake.RankAsk, bool) {
				t.Helper()
				answer := buildTestRank(t, pool, a, ask, record.PriorityFirst)
				applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: ask, Answer: &answer})
				if got := readTestRank(t, pool, a); got.Decision == nil || got.Unread != nil {
					t.Fatalf("rank state after answering %+v = %+v, unread %+v; want the answer taken with no unread state", ask, got, got.Unread)
				}
				return a.TakeRankAsk()
			}
			if further, asked := answerUnchanged(rankAsk(t, a)); asked {
				t.Fatalf("the boot's answer asked again: %+v", further)
			}
			seedWaiting(t, pool, joiner, "B")
			applyUnsettled(t, pool, "controller", "join", intake.ControllerTick{}, engineStub{}, a)
			settleOwedPasses(t, pool, a)
			ask, further := rankAsk(t, a), 0
			for range 6 {
				next, asked := answerUnchanged(ask)
				if !asked {
					break
				}
				further, ask = further+1, next
			}
			if further != 0 {
				t.Fatalf("%d further asks over unchanged answers, the last %+v; want none", further, ask)
			}
			if holdsSlot(t, pool, older) || holdsSlot(t, pool, newer) || holdsSlot(t, pool, joiner) {
				t.Fatalf("an issue behind the full cap took a slot: %+v", slots(t, pool))
			}
		})
	}
}

func TestRankUnreadIsProjectLocalAndCanBeRetried(t *testing.T) {
	t.Parallel()
	pool, a := migratedPool(t), quiet(t, 1)
	const other = "OTHER-1"
	b := newAdmissionForProject(t, "OTHER", 1, nil, nil)
	seedWaiting(t, pool, rankFirst, "A")
	seedWaitingForProject(t, pool, "OTHER", other, "A")
	rankBoot(t, pool, a)
	rankBoot(t, pool, b)
	first := rankAsk(t, a)
	since := readTestRank(t, pool, a).Unread.Since
	applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: first, Unread: "Dispatch could not read the decision: TEST: test refusal"})
	if got := readTestRank(t, pool, a).Unread; got == nil || !got.Since.Equal(since) || !strings.Contains(got.Reason, "test refusal") {
		t.Fatalf("unread after refusal = %+v, want refusal and unchanged since %v", got, since)
	}
	assertSlots(t, pool, nil)
	drainRank(t, pool, b)
	assertSlots(t, pool, []record.Slot{{Issue: other, Index: 0, AdmittedAt: fixedNow}})
	// The daemon's reader waits before taking this retry (tested by the daemon loop test).
	drainRank(t, pool, a)
	if !holdsSlot(t, pool, rankFirst) || !holdsSlot(t, pool, other) {
		t.Fatalf("slots after retry = %+v, want both projects' grants", slots(t, pool))
	}
}

func TestTheFallbackRankIsDisplayOnly(t *testing.T) {
	t.Parallel()
	pool, a := migratedPool(t), quiet(t, 1)
	seedWaiting(t, pool, rankFirst, "A")
	seedNoRankRoute(t, pool)

	applyUnsettled(t, pool, "controller", "tick-with-no-rank-route", intake.ControllerTick{}, a)

	assertSlots(t, pool, nil)
	if got := issue(t, pool, rankFirst); record.Continues(got) || len(startsOf(t, pool, rankFirst)) != 0 {
		t.Fatalf("%s received a permit or start from the display-only rank", rankFirst)
	}
	if entry := spEntry(spLine(t, pool), rankFirst); entry == nil || entry.Kind != record.LineQueuedRoot {
		t.Fatalf("the display-only line entry = %+v, want %s queued", entry, rankFirst)
	}
	seedFixtureRank(t, pool, a)
	applyUnsettled(t, pool, "controller", "tick-with-ranked-work", intake.ControllerTick{}, a)
	assertRowHolders(t, pool, rankFirst)
}

// An answer read before a rank input changed under the fact lock is kept with that change as its
// unread state, and still ranks the waiting issue onto the free slot; so is one read before an
// issue joined the line, which waits behind it. An answer that ranks no entry of the line is kept
// and starts none. One for another project, or one that orders no line, is refused and leaves no
// decision. Each asks for a fresh read.
func TestRankKeepsStaleAnswersAndRefusesMalformedOnesUnderTheFactLock(t *testing.T) {
	t.Parallel()
	const foreign, outsider, returning = "OTHER-3", "OTHER-4", spParent
	for _, tc := range []struct {
		name, reason string
		kept, starts bool
		change       func(*testing.T, *pgxpool.Pool, *Admission)
		edit         func(*record.RankDecision)
	}{
		{name: "own issue", reason: rankFirst, kept: true, starts: true, change: func(t *testing.T, pool *pgxpool.Pool, a *Admission) {
			rankFact(t, pool, a, "own", intake.DispatchIssue{Key: rankFirst, Seq: 2, Type: "issue.updated", Status: "todo", ResolvedRepo: "acme/widgets", HandedOver: true})
		}},
		{name: "foreign issue", reason: foreign, kept: true, starts: true, change: func(t *testing.T, pool *pgxpool.Pool, a *Admission) {
			rankFact(t, pool, a, "foreign", intake.ForeignIssue{Key: foreign, Seq: 2, Status: "todo"})
		}},
		{name: "project setting", reason: "OTHER", kept: true, starts: true, change: func(t *testing.T, pool *pgxpool.Pool, a *Admission) {
			rankFact(t, pool, a, "project", intake.ProjectUpdated{Project: "OTHER", Seq: 2})
		}},
		{name: "new blocked_by", reason: rankFirst, kept: true, starts: true, change: func(t *testing.T, pool *pgxpool.Pool, a *Admission) {
			rankFact(t, pool, a, "new-link", intake.ForeignIssue{Key: outsider, Seq: 2, Status: "todo", Blockers: []string{rankFirst}})
		}},
		{name: "controller has no sequence", reason: "no comparable sequence", kept: true, starts: true, change: func(t *testing.T, pool *pgxpool.Pool, a *Admission) {
			rankFact(t, pool, a, "observed", intake.ControllerTick{Observed: []intake.IssueStatus{{Key: rankFirst, Status: "todo"}}})
		}},
		{name: "worker returns", reason: record.RankReasonLineChanged, kept: true, starts: true, change: func(t *testing.T, pool *pgxpool.Pool, a *Admission) {
			rankFact(t, pool, a, "return", pwRouted(t, pool, intake.BackwardMove{Issue: returning, Requester: claim.RoleArchitect,
				To: phase.Testing, Reason: "The checks must run again."}), a.engine)
		}},
		{name: "another project", reason: "different project", edit: func(d *record.RankDecision) { d.Project = "OTHER" }},
		{name: "missing key", reason: record.RankReasonLineChanged, kept: true, edit: func(d *record.RankDecision) { d.Bands[0].Starting = nil }},
		{name: "duplicate key", reason: "orders no line", edit: func(d *record.RankDecision) { d.Bands[0].Starting = append(d.Bands[0].Starting, rankFirst) }},
		{name: "unknown setting", reason: "orders no line", edit: func(d *record.RankDecision) { d.Setting = "other" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, a := migratedPool(t), quiet(t, 1)
			firstAdmissionProject(t, pool, testProject)
			seedWaiting(t, pool, rankFirst, "A")
			if tc.name == "worker returns" {
				spSeedParent(t, pool, returning, phase.Accepting, false, nil)
				pwPullRequest(t, pool, returning, record.PullRequestOpen)
			}
			rankBoot(t, pool, a)
			ask := rankAsk(t, a)
			answer := buildTestRank(t, pool, a, ask, record.PriorityFirst)
			answer.ReadSet.Issues[foreign], answer.ReadSet.Projects["OTHER"] = 1, 1
			if tc.change != nil {
				tc.change(t, pool, a)
			}
			if tc.edit != nil {
				tc.edit(&answer)
			}
			applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: ask, Answer: &answer})
			if got := holdsSlot(t, pool, rankFirst); got != tc.starts {
				t.Fatalf("%s holds a slot %t, want %t: slots %v", rankFirst, got, tc.starts, slots(t, pool))
			}
			if state := readTestRank(t, pool, a); (state.Decision != nil) != tc.kept || state.Unread == nil ||
				!strings.Contains(state.Unread.Reason, tc.reason) || strings.Contains(state.Unread.Reason, outsider) {
				t.Fatalf("rank state = %+v unread %+v, want the answer kept %t and an unread state naming %q without naming %s",
					state, state.Unread, tc.kept, tc.reason, outsider)
			}
			if retry := rankAsk(t, a); retry.ID <= ask.ID || tc.name == "worker returns" && !slices.Equal(retry.Returned, []string{returning}) {
				t.Fatalf("retry = %+v after ask %+v", retry, ask)
			}
		})
	}
}

func TestRankHolderBoardMoveInvalidatesAnAnswerInFlightAndAfterAcceptance(t *testing.T) {
	t.Parallel()
	const holder = "LEGION-9"
	pool, a := migratedPool(t), quiet(t, 1)
	seedQuietRoot(t, pool, holder, "C", phase.Implementing)
	seedWaiting(t, pool, rankFirst, "A")
	rankBoot(t, pool, a)
	ask := rankAsk(t, a)
	if !slices.Equal(ask.Holding, []string{holder}) || !slices.Equal(ask.Starting, []string{rankFirst}) {
		t.Fatalf("ask = %+v, want %s starting and %s holding", ask, rankFirst, holder)
	}
	answer := buildTestRank(t, pool, a, ask, record.PriorityFirst)
	move := func(id string, seq int64, rank string) {
		row := issue(t, pool, holder)
		rankFact(t, pool, a, id, intake.DispatchIssue{Key: holder, Seq: seq, Type: "issue.updated",
			Status: row.DispatchStatus, Title: row.Title, Rank: rank, ResolvedRepo: row.Repo, HandedOver: handed}, a.engine)
		if got := issue(t, pool, holder).Rank; got != rank {
			t.Fatalf("holder rank after the event = %q, want %q", got, rank)
		}
	}
	const reason = "A newer Dispatch observation changed " + holder + "."
	move("move-during-read", answer.ReadSet.Issues[holder]+1, "D")
	applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: ask, Answer: &answer})
	if got := readTestRank(t, pool, a); got.Decision == nil || !got.Decision.ReadAt.Equal(answer.ReadAt) || got.Unread == nil || got.Unread.Reason != reason {
		t.Fatalf("rank state after stale answer = %+v, unread %+v; want the answer kept with %q", got, got.Unread, reason)
	}
	retry := rankAsk(t, a)
	fresh := buildTestRank(t, pool, a, retry, record.PriorityFirst)
	applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: retry, Answer: &fresh})
	if got := readTestRank(t, pool, a); got.Decision == nil || got.Unread != nil {
		t.Fatalf("rank state = %+v, want a current decision", got)
	}
	move("move-after-read", fresh.ReadSet.Issues[holder]+1, "E")
	if got := readTestRank(t, pool, a); got.Decision == nil || got.Unread == nil || got.Unread.Reason != reason {
		t.Fatalf("rank state after later holder fact = %+v, unread %+v; want retained decision and %q", got, got.Unread, reason)
	}
	if got := rankAsk(t, a); got.ID <= retry.ID || !slices.Equal(got.Holding, ask.Holding) || !slices.Equal(got.Starting, ask.Starting) {
		t.Fatalf("new request = %+v, want the same line and holders as %+v", got, ask)
	}
	if holdsSlot(t, pool, rankFirst) || !holdsSlot(t, pool, holder) {
		t.Fatalf("slots = %v, want %s alone", slots(t, pool), holder)
	}
}

// An answer that does not cover the holders still ranks the line: it is taken with no unread
// state, the waiting issue takes a free slot, and the pass reads again for the holders the slots
// reading compares the first waiting issue with. An answer that covers the holders of now is
// current whatever holders the request named, so its own pass asks nothing, and the next pass
// reads again for the holder its grant added.
func TestRankTakesAnAnswerReadForOtherHoldersAndReadsAgain(t *testing.T) {
	t.Parallel()
	rankRuleHolders(t, false)
}

// rankRuleHolders is TestRankTakesAnAnswerReadForOtherHoldersAndReadsAgain, its answers carrying
// revisions where revisions is set.
func rankRuleHolders(t *testing.T, revisions bool) {
	for _, tc := range []struct {
		name   string
		covers bool
		edit   func(*record.RankDecision, func())
	}{
		{"missing", false, func(d *record.RankDecision, _ func()) { d.Holders = d.Holders[:1] }},
		{"duplicate", false, func(d *record.RankDecision, _ func()) { d.Holders[1] = d.Holders[0] }},
		{"different", false, func(d *record.RankDecision, _ func()) { d.Holders[1].Issue = "OTHER-5" }},
		{"released while reading", false, func(_ *record.RankDecision, release func()) { release() }},
		{"answer covers current holders but the request asked for others", true, func(d *record.RankDecision, release func()) {
			release()
			d.Holders = d.Holders[:1]
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const low, high = "LEGION-8", "LEGION-9"
			pool, a := migratedPool(t), quiet(t, 3)
			seedQuietRoot(t, pool, high, "D", phase.Implementing)
			seedQuietRoot(t, pool, low, "C", phase.Implementing)
			seedWaiting(t, pool, rankFirst, "A")
			rankBoot(t, pool, a)
			ask := rankAsk(t, a)
			if !slices.Equal(ask.Holding, []string{low, high}) {
				t.Fatalf("holding = %v, want sorted keys %s, %s", ask.Holding, low, high)
			}
			answer := buildRuleRank(t, pool, a, ask, revisions)
			// The release ends high's run, its permit with its row: a run that only gave its row
			// back keeps its permit and takes the row back at the next pass (restoreThenRefresh).
			tc.edit(&answer, func() {
				generation := issue(t, pool, high).Generation
				inTx(t, pool, func(tx pgx.Tx) {
					if err := a.store.ReleaseSlot(t.Context(), tx, high); err != nil {
						t.Fatal(err)
					}
					if err := a.store.ClearRunPermit(t.Context(), tx, high, generation); err != nil {
						t.Fatal(err)
					}
				})
			})
			applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: ask, Answer: &answer})
			if got := readTestRank(t, pool, a); got.Decision == nil || got.Unread != nil {
				t.Fatalf("rank state = %+v, unread %+v; want the answer taken with no unread state", got, got.Unread)
			}
			if !holdsSlot(t, pool, rankFirst) {
				t.Fatalf("%s did not take a free slot on the answer that ranks it", rankFirst)
			}
			if tc.covers {
				if extra, asked := a.TakeRankAsk(); asked {
					t.Fatalf("the pass of an answer that covers the holders asked %+v, want nothing", extra)
				}
				rankFact(t, pool, a, "next-pass", intake.ControllerTick{})
				if retry := rankAsk(t, a); retry.ID <= ask.ID || !slices.Equal(retry.Holding, []string{rankFirst, low}) {
					t.Fatalf("retry = %+v after answer to %+v, want %s and %s holding", retry, ask, rankFirst, low)
				}
				return
			}
			if retry := rankAsk(t, a); retry.ID <= ask.ID || !slices.Equal(retry.Starting, ask.Starting) {
				t.Fatalf("retry = %+v after answer to %+v, want the same line", retry, ask)
			}
		})
	}
}

func TestRankBoardAloneReturnsP3BeforeStartingP1(t *testing.T) {
	t.Parallel()
	pool, a := migratedPool(t), quiet(t, 1)
	firstAdmissionProject(t, pool, testProject)
	came := quietRootRecord(rankFirst, "Z", phase.Implementing)
	came.Priority = record.P3
	putIssue(t, pool, came)
	seedLifecycle(t, pool, rankFirst)
	oweStart(t, pool, rankFirst, rankFirst, phase.Implementing)
	p0Queued(t, pool, rankSecond, "A", record.P1, nil)
	rankBoot(t, pool, a)
	ask := rankAsk(t, a)
	answer := buildTestRank(t, pool, a, ask, record.BoardRankAlone)
	applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: ask, Answer: &answer})
	assertSlots(t, pool, []record.Slot{{Issue: rankFirst, Index: 0, AdmittedAt: fixedNow}})
}

func TestRankP0BandGrantsNoCapacityException(t *testing.T) {
	t.Parallel()
	pool, a := migratedPool(t), quiet(t, 1)
	seedSlotted(t, pool, "LEGION-9", "A")
	p0Queued(t, pool, rankFirst, "B", record.P2, nil)
	p0Queued(t, pool, rankSecond, "C", record.P0, nil)
	rankBoot(t, pool, a)
	ask := rankAsk(t, a)
	answer := buildTestRank(t, pool, a, ask, record.PriorityFirst)
	answer.Bands = []record.RankBand{{Band: "P0", Starting: []string{rankSecond, rankFirst}}}
	applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: ask, Answer: &answer})
	if holdsSlot(t, pool, rankFirst) || holdsSlot(t, pool, rankSecond) {
		t.Fatalf("slots = %+v, want neither candidate outside the ceiling, whatever band the answer names", slots(t, pool))
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-9", Index: 0, AdmittedAt: fixedNow}})
	closeTree(t, pool, a, "holder-finishes", "LEGION-9", "A")
	if holdsSlot(t, pool, rankFirst) || !holdsSlot(t, pool, rankSecond) {
		t.Fatalf("slots = %+v, want the P0 issue admitted only after capacity is free", slots(t, pool))
	}
}

// A decision with hidden inputs expires at its deadline, which asks for a fresh read. Until that
// read is answered the expired decision still orders the line, so the issue it ranks takes a slot
// freed after the expiry.
func TestRankExpiredHiddenInputsAskAgainAndStillOrderTheLine(t *testing.T) {
	t.Parallel()
	rankRuleHiddenExpiry(t, false)
}

// rankRuleHiddenExpiry is TestRankExpiredHiddenInputsAskAgainAndStillOrderTheLine, its answer
// carrying revisions where revisions is set.
func rankRuleHiddenExpiry(t *testing.T, revisions bool) {
	pool, a := migratedPool(t), quiet(t, 1)
	seedSlotted(t, pool, "LEGION-9", "A")
	seedWaiting(t, pool, rankFirst, "B")
	rankBoot(t, pool, a)
	ask := rankAsk(t, a)
	answer := buildRuleRank(t, pool, a, ask, revisions)
	answer.HiddenInputs = true
	answer.RequestedAt = fixedNow
	applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: ask, Answer: &answer})
	if readTestRank(t, pool, a).Unread != nil || holdsSlot(t, pool, rankFirst) {
		t.Fatal("the hidden-input decision should stand without a free slot")
	}
	deadline := fixedNow.Add(record.HiddenRankTTL)
	a.UseClock(func() time.Time { return deadline })
	rankFact(t, pool, a, "expired", intake.RankExpired{At: deadline})
	if got := readTestRank(t, pool, a).Unread; got == nil || got.Reason != record.RankReasonExpired {
		t.Fatalf("expiry = %+v, want an unread decision", got)
	}
	rankFact(t, pool, a, "free", intake.DispatchIssue{Key: "LEGION-9", Seq: 2, Status: "done"})
	if !holdsSlot(t, pool, rankFirst) {
		t.Fatalf("slots = %v, want %s on the slot freed after the expiry", slots(t, pool), rankFirst)
	}
	if got := readTestRank(t, pool, a).Unread; got == nil || got.Reason != record.RankReasonExpired {
		t.Fatalf("rank unread after the grant = %+v, want the expiry standing until the fresh read", got)
	}
	if retry := rankAsk(t, a); !slices.Equal(retry.Holding, []string{rankFirst}) || len(retry.Starting)+len(retry.Returned) != 0 {
		t.Fatalf("expiry ask = %+v, want a fresh read with %s holding and nothing in the line", retry, rankFirst)
	}
}

func TestRankBootPublishesEvenAnEmptyAskOnlyOnCommit(t *testing.T) {
	t.Parallel()
	pool, a := migratedPool(t), quiet(t, 1)
	wakes := 0
	a.UseRankReads(func() { wakes++ })
	rollback := errors.New("roll back the listing")
	if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := a.Reconcile(ctx, tx, nil, 0, intake.DispatchConsumerPosition{}); err != nil {
			return err
		}
		if ask, ok := a.TakeRankAsk(); ok || wakes != 0 {
			t.Fatalf("uncommitted boot published %+v with %d wakes", ask, wakes)
		}
		return rollback
	}); !errors.Is(err, rollback) {
		t.Fatalf("boot rollback: %v", err)
	}
	if ask, ok := a.TakeRankAsk(); ok || wakes != 0 {
		t.Fatalf("rolled-back boot published %+v with %d wakes", ask, wakes)
	}
	rankBoot(t, pool, a)
	if ask := rankAsk(t, a); wakes != 1 || ask.Project != testProject || len(ask.Returned)+len(ask.Starting) != 0 {
		t.Fatalf("empty boot published %+v with %d wakes", ask, wakes)
	}
}

func TestRankFreshUnreadWaitDoesNotReportAStall(t *testing.T) {
	t.Parallel()
	pool, a := migratedPool(t), quiet(t, 2)
	const quietRoot = "LEGION-9"
	registerController(t, pool)
	seedQuietRoot(t, pool, quietRoot, "A", phase.Implementing)
	seedWaiting(t, pool, rankFirst, "B")
	a.UseStalledTreeNotice(time.Hour)
	settled := settleMovements(t, pool, quietRoot)
	a.UseClock(func() time.Time { return settled.Add(2 * time.Hour) })

	rankBoot(t, pool, a)
	if got := stalledRoots(t, pool); len(got) != 0 {
		t.Fatalf("the pass reported stalls %v during a fresh unread wait", got)
	}
	if holdsSlot(t, pool, rankFirst) {
		t.Fatalf("%s got a slot before the rank read", rankFirst)
	}
	drainRank(t, pool, a)
	if got := stalledRoots(t, pool); !slices.Equal(got, []string{quietRoot}) {
		t.Fatalf("after the decision, stalled roots = %v, want %s alone", got, quietRoot)
	}
	if !holdsSlot(t, pool, rankFirst) {
		t.Fatalf("%s did not get the free slot after the rank read", rankFirst)
	}
}

func TestRankUnreadPastTheNoticePeriodReportsAStall(t *testing.T) {
	t.Parallel()
	pool, a := migratedPool(t), quiet(t, 2)
	const quietRoot = "LEGION-9"
	const period = time.Hour
	registerController(t, pool)
	// With a current decision, the free slot lets the queued entry move and
	// silences the quiet root's wait on a person.
	seedQuietRoot(t, pool, quietRoot, "A", phase.AwaitingPerson)
	seedWaiting(t, pool, rankFirst, "B")
	a.UseStalledTreeNotice(period)
	since := settleMovements(t, pool, quietRoot).Add(2 * period)
	now := since
	a.UseClock(func() time.Time { return now })
	rankBoot(t, pool, a)

	refuse := func() {
		t.Helper()
		ask := rankAsk(t, a)
		if !slices.Equal(ask.Starting, []string{rankFirst}) || len(ask.Returned) != 0 {
			t.Fatalf("rank ask = %+v, want only %s starting", ask, rankFirst)
		}
		applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: ask, Unread: "Dispatch did not answer the read: test failure"})
		if holdsSlot(t, pool, rankFirst) {
			t.Fatalf("%s got a slot without a rank decision", rankFirst)
		}
	}
	now = since.Add(period / 2)
	refuse()
	if got := stalledRoots(t, pool); len(got) != 0 {
		t.Fatalf("the controller was told of %v inside the notice period", got)
	}
	now = since.Add(period + time.Second)
	refuse()
	if got := stalledRoots(t, pool); !slices.Equal(got, []string{quietRoot}) {
		t.Fatalf("the controller was told of %v after the notice period, want %s alone", got, quietRoot)
	}
}

func TestRankNewWaitingIssueDoesNotReportAStallFromAnOldDecision(t *testing.T) {
	t.Parallel()
	pool, a := migratedPool(t), quiet(t, 2)
	const quietRoot = "LEGION-9"
	const period = time.Hour
	registerController(t, pool)
	seedQuietRoot(t, pool, quietRoot, "A", phase.AwaitingPerson)
	a.UseStalledTreeNotice(period)
	now := settleMovements(t, pool, quietRoot)
	a.UseClock(func() time.Time { return now })
	seedFixtureRank(t, pool, a)

	now = now.Add(2 * period)
	seedWaiting(t, pool, rankFirst, "B")
	rankFact(t, pool, a, "line-changed", intake.ControllerTick{})
	if got := stalledRoots(t, pool); len(got) != 0 {
		t.Fatalf("the first pass after the line changed reported stalls %v, want none", got)
	}
	if got := readTestRank(t, pool, a).Unread; got == nil || !got.Since.Equal(now) {
		t.Fatalf("unread after the line changed = %+v, want a wait starting at %v", got, now)
	}
	if ask := rankAsk(t, a); !slices.Equal(ask.Starting, []string{rankFirst}) || len(ask.Returned) != 0 {
		t.Fatalf("rank ask = %+v, want only %s starting", ask, rankFirst)
	}
}
