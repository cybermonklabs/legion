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
		_, err := a.Reconcile(ctx, tx, nil, intake.NoBarrier(), intake.DispatchConsumerPosition{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestTheSlotGoesToTheIssueDispatchsOrderPlacesFirst(t *testing.T) {
	t.Parallel()
	const (
		lowerKey    = "LEGION-1"
		placedFirst = "LEGION-2"
	)
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedWaiting(t, pool, lowerKey, "a")
	seedMirror(t, pool, lowerKey, "todo")
	seedWaiting(t, pool, placedFirst, "b")
	seedMirror(t, pool, placedFirst, "todo")

	applyAsTheDaemon(t, pool, admission, "dispatch", "the-order", intake.RankOrder{Project: testProject, Seq: 1, Revision: 1,
		Keys: []string{placedFirst, lowerKey}}, engineStub{})
	observedTick(t, pool, admission, "the-pass")

	assertSlots(t, pool, []record.Slot{{Issue: placedFirst, Index: 0, AdmittedAt: fixedNow}})
	assertWaiting(t, pool, []string{lowerKey})
}

func TestACommittedOrderRejectsStaleOrdersAndOutstandingRankReplies(t *testing.T) {
	t.Parallel()
	pool, a := migratedPool(t), quiet(t, 0)
	seedWaiting(t, pool, rankFirst, "A")
	seedWaiting(t, pool, rankSecond, "B")
	rankBoot(t, pool, a)
	ask := rankAsk(t, a)
	answer := buildTestRank(t, pool, a, ask, record.PriorityFirst)
	want := []string{rankSecond, rankFirst}
	rankFact(t, pool, a, "new", intake.RankOrder{Project: testProject, Seq: 12, Revision: 8, Keys: want})
	for id, old := range map[string]intake.RankOrder{
		"old":   {Project: testProject, Seq: 11, Revision: 7, Keys: []string{rankFirst}},
		"equal": {Project: testProject, Seq: 12, Revision: 8, Keys: []string{}},
		"other": {Project: "OTHER", Seq: 13, Revision: 9, Keys: []string{"OTHER-1"}},
	} {
		rankFact(t, pool, a, id, old)
	}
	applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: ask, Answer: &answer})
	got := readTestRank(t, pool, a)
	if got.Unread != nil || got.Decision == nil || got.Decision.Committed == nil || got.Decision.Committed.Revision != 8 ||
		!slices.Equal(got.Decision.Committed.Keys, want) {
		t.Fatalf("Dispatch's committed order changed after an older response or another project's update: %+v", got)
	}
	assertWaiting(t, pool, want)
}

func TestTheRanksOrderTheLineWhileDispatchCanReadNoOrder(t *testing.T) {
	t.Parallel()
	const reason = "Dispatch could not read the committed order of LEGION: RANK_BOUND: A cycle."
	pool, a := migratedPool(t), quiet(t, 0)
	seedWaiting(t, pool, rankFirst, "A")
	seedWaiting(t, pool, rankSecond, "B")
	stored := intake.RankOrder{Project: testProject, Revision: 4, Keys: []string{rankSecond, rankFirst}}
	rankFact(t, pool, a, "stored", stored)
	assertWaiting(t, pool, stored.Keys)
	unreadAt := func(id string, revision int64) record.RankState {
		t.Helper()
		rankFact(t, pool, a, id, intake.RankOrder{Project: testProject, Revision: revision, Unread: reason})
		return readTestRank(t, pool, a)
	}
	standsWithNoAsk := func(when string, got, want record.RankState) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("rank state after %s = %+v, unread %+v; want %+v as it was", when, got, got.Unread, want)
		}
		if ask, asked := a.TakeRankAsk(); asked {
			t.Fatalf("the daemon asked %+v after %s, want nothing", ask, when)
		}
	}

	before := readTestRank(t, pool, a)
	standsWithNoAsk("an answer older than the stored order", unreadAt("older", 3), before)

	marked := unreadAt("same-revision", 4)
	if marked.Unread == nil || marked.Unread.Reason != reason || marked.Decision == nil || marked.Decision.Committed == nil || marked.Decision.Committed.Revision != 4 {
		t.Fatalf("rank state = %+v, unread %+v; want the stored order kept and unread for %q", marked, marked.Unread, reason)
	}
	ask := rankAsk(t, a)
	if !slices.Equal(ask.Starting, []string{rankFirst, rankSecond}) {
		t.Fatalf("ask = %+v, want both issues of the line", ask)
	}
	if again := unreadAt("same-answer", 4); !reflect.DeepEqual(again, marked) {
		t.Fatalf("rank state after the same answer = %+v, unread %+v; want %+v", again, again.Unread, marked)
	}

	answer := buildTestRank(t, pool, a, ask, record.BoardRankAlone)
	answer.NoOrder = "RANK_BOUND: A cycle."
	applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: ask, Answer: &answer})
	ranked := readTestRank(t, pool, a)
	if ranked.Unread != nil || ranked.Decision == nil || ranked.Decision.Committed != nil || ranked.Decision.NoOrder != answer.NoOrder {
		t.Fatalf("rank state = %+v, unread %+v; want the decision by the ranks", ranked, ranked.Unread)
	}
	assertWaiting(t, pool, []string{rankFirst, rankSecond})
	standsWithNoAsk("one more answer without an order", unreadAt("while-ranked", 4), ranked)

	rankFact(t, pool, a, "readable-again", intake.RankOrder{Project: testProject, Revision: 5, Keys: stored.Keys})
	if got := readTestRank(t, pool, a); got.Unread != nil || got.Decision == nil || got.Decision.Committed == nil || got.Decision.Committed.Revision != 5 || got.Decision.NoOrder != "" {
		t.Fatalf("rank state = %+v, unread %+v; want the order of revision 5 alone", got, got.Unread)
	}
	assertWaiting(t, pool, stored.Keys)
}

func TestTheOrderThatAnswersTheDaemonsAskIsFollowed(t *testing.T) {
	t.Parallel()
	for name, order := range map[string]intake.RankOrder{
		"the stored order":                     {Revision: 4, Keys: []string{rankSecond, rankFirst}},
		"other issues first, at its revision":  {Revision: 4, Keys: []string{rankFirst, rankSecond}},
		"an order of a lower revision":         {Revision: 3, Keys: []string{rankFirst, rankSecond}},
		"the next order":                       {Revision: 5, Keys: []string{rankFirst, rankSecond}},
		"an order that places none of the two": {Revision: 5, Keys: []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, a := migratedPool(t), quiet(t, 1)
			seedWaiting(t, pool, rankFirst, "A")
			seedWaiting(t, pool, rankSecond, "B")
			inTx(t, pool, func(tx pgx.Tx) {
				if err := a.store.PutRankState(t.Context(), tx, testProject, record.RankState{Decision: &record.RankDecision{Project: testProject,
					Setting: record.BoardRankAlone, Committed: &record.CommittedOrder{Revision: 4, Keys: []string{rankSecond, rankFirst}}}}); err != nil {
					t.Fatal(err)
				}
			})
			rankBoot(t, pool, a)
			ask := rankAsk(t, a)
			assertSlots(t, pool, nil)
			order.Project = testProject
			applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: ask, Order: &order})
			if got := readTestRank(t, pool, a); got.Unread != nil || got.Decision == nil || got.Decision.Committed == nil ||
				!reflect.DeepEqual(*got.Decision.Committed, record.CommittedOrder{Revision: order.Revision, Keys: order.Keys}) {
				t.Fatalf("rank state = %+v, unread %+v; want the order %+v", got, got.Unread, order)
			}
			first := append(slices.Clone(order.Keys), rankFirst)[0]
			assertSlots(t, pool, []record.Slot{{Issue: first, Index: 0, AdmittedAt: fixedNow}})
			if further, asked := a.TakeRankAsk(); asked {
				t.Fatalf("the daemon asked %+v after an order, want nothing", further)
			}
		})
	}
}

func TestAnOrderAppliedDuringAnAskStandsAgainstItsAnswer(t *testing.T) {
	t.Parallel()
	pool, a := migratedPool(t), quiet(t, 0)
	seedWaiting(t, pool, rankFirst, "A")
	seedWaiting(t, pool, rankSecond, "B")
	rankBoot(t, pool, a)
	ask := rankAsk(t, a)
	newer := intake.RankOrder{Project: testProject, Revision: 9, Keys: []string{rankSecond, rankFirst}}
	rankFact(t, pool, a, "newer", newer)
	want := readTestRank(t, pool, a)
	older := intake.RankOrder{Project: testProject, Revision: 8, Keys: []string{rankFirst, rankSecond}}
	applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: ask, Order: &older})
	if got := readTestRank(t, pool, a); !reflect.DeepEqual(got, want) {
		t.Fatalf("rank state = %+v, want the order of revision 9 that came during the ask: %+v", got, want)
	}
	assertWaiting(t, pool, newer.Keys)
}

func TestBootOnlyReactivatesTheSameOrderAtTheSameRevision(t *testing.T) {
	t.Parallel()
	pool, a := migratedPool(t), quiet(t, 0)
	seedWaiting(t, pool, rankFirst, "A")
	seedWaiting(t, pool, rankSecond, "B")
	order := intake.RankOrder{Project: testProject, Revision: 4, Keys: []string{rankSecond, rankFirst}}
	applyUnsettled(t, pool, "dispatch", "previous", order, a)
	rankBoot(t, pool, a)
	changed := order
	changed.Keys = []string{rankFirst, rankSecond}
	applyUnsettled(t, pool, "dispatch", "changed", changed, a)
	got := readTestRank(t, pool, a)
	if got.Unread == nil || got.Decision == nil || got.Decision.Committed == nil || !slices.Equal(got.Decision.Committed.Keys, order.Keys) {
		t.Fatalf("different keys at the same revision reactivated the previous order: %+v", got)
	}
	applyUnsettled(t, pool, "dispatch", "unchanged", order, a)
	if got := readTestRank(t, pool, a); got.Unread != nil {
		t.Fatalf("a matching boot read left the committed order unread: %+v", got)
	}
	assertWaiting(t, pool, order.Keys)
}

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

func TestAPassAsksForRankAfterReturningASlotAndStartingAFirstPhase(t *testing.T) {
	t.Parallel()
	const queued = "LEGION-3"
	pool, a := migratedPool(t), publishingAdmission(t, 2)
	seedUnslottedRoot(t, pool, rankFirst, "A", phase.Implementing)
	var reads []string
	a.UseTaskReader(func(key string) { reads = append(reads, key) })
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
	if !slices.Contains(reads, rankSecond) {
		t.Fatalf("admission asked Dispatch to refresh %v, want %s to take its selected work on the new slot", reads, rankSecond)
	}
	assertWaitingForSlot(t, pool, []string{queued})
	ask := rankAsk(t, a)
	if !slices.Equal(ask.Holding, []string{rankFirst, rankSecond}) || !slices.Equal(ask.Returned, []string{rankSecond}) ||
		!slices.Equal(ask.Starting, []string{queued}) || !slices.Equal(ask.Waiting, []string{queued}) {
		t.Fatalf("ask after the pass = %+v, want both slots held, %s represented for its first work, and only %s seeking a slot", ask, rankSecond, queued)
	}
	if got := readTestRank(t, pool, a); !reflect.DeepEqual(got, seeded) {
		t.Fatalf("rank after the pass = %+v, unread %+v; want the seeded state %+v standing, since the pass writes none", got, got.Unread, seeded)
	}
}

func TestRankTakesAnAnswerReadForOtherIssuesWaitingForASlotAndReadsAgain(t *testing.T) {
	t.Parallel()
	rankRuleWaiting(t, false)
}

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

func buildRuleRank(t *testing.T, pool *pgxpool.Pool, a *Admission, ask intake.RankAsk, revisions bool) record.RankDecision {
	t.Helper()
	answer := buildTestRank(t, pool, a, ask, record.PriorityFirst)
	if revisions {
		sameRevisions(&answer)
	}
	return answer
}

func TestRankTakesAnAnswerReadForAnotherOrderOfTheReturnedIssuesAndReadsAgain(t *testing.T) {
	t.Parallel()
	rankRuleLine(t, false)
}

func rankRuleLine(t *testing.T, revisions bool) {
	const older, newer = "LEGION-31", "LEGION-32"
	pool, a := migratedPool(t), quiet(t, 1)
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
	drainRank(t, pool, a)
	if !holdsSlot(t, pool, rankFirst) || !holdsSlot(t, pool, other) {
		t.Fatalf("slots after retry = %+v, want both projects' grants", slots(t, pool))
	}
}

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

func TestRankTakesAnAnswerReadForOtherHoldersAndReadsAgain(t *testing.T) {
	t.Parallel()
	rankRuleHolders(t, false)
}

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
			tc.edit(&answer, func() {
				inTx(t, pool, func(tx pgx.Tx) {
					if err := a.store.ReleaseSlot(t.Context(), tx, high); err != nil {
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

func TestRankP0ExceptionUsesTheIssuesOwnResolvedPriority(t *testing.T) {
	t.Parallel()
	pool, a := migratedPool(t), quiet(t, 1)
	seedSlotted(t, pool, "LEGION-9", "A")
	p0Queued(t, pool, rankFirst, "B", record.P2, nil)
	p0Queued(t, pool, rankSecond, "C", record.P0, nil)
	rankBoot(t, pool, a)
	ask := rankAsk(t, a)
	answer := buildTestRank(t, pool, a, ask, record.PriorityFirst)
	answer.Bands = []record.RankBand{{Band: "P0", Starting: []string{rankFirst, rankSecond}}}
	applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: ask, Answer: &answer})
	if holdsSlot(t, pool, rankFirst) || !holdsSlot(t, pool, rankSecond) {
		t.Fatalf("slots = %+v, want only %s outside the cap, not %s", slots(t, pool), rankSecond, rankFirst)
	}
}

func TestRankExpiredHiddenInputsAskAgainAndStillOrderTheLine(t *testing.T) {
	t.Parallel()
	rankRuleHiddenExpiry(t, false)
}

func rankRuleHiddenExpiry(t *testing.T, revisions bool) {
	pool, a := migratedPool(t), quiet(t, 1)
	// The daemon always publishes state events, and with them every pass that admits takes the
	// judgement its next rank ask is made from.
	a.store = publishingStore()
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
		if _, err := a.Reconcile(ctx, tx, nil, intake.NoBarrier(), intake.DispatchConsumerPosition{}); err != nil {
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
