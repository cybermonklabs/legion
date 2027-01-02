package admit

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const rankFirst, rankSecond, rankThird = "LEGION-1", "LEGION-2", "LEGION-3"

func rankFact(t *testing.T, pool *pgxpool.Pool, a *Admission, id string, f intake.Fact, handlers ...intake.Handler) {
	t.Helper()
	if result, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "rank-test", id, f, append(handlers, a)...); err != nil || result.Refusal != nil {
		t.Fatalf("apply %s: %+v, %v", id, result, err)
	}
	settleOwedPasses(t, pool, a)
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

func orderAnswer(revision int64, keys ...string) intake.OrderRead {
	return intake.OrderRead{Work: issues.ProjectWork{Project: testProject, Revision: revision, Keys: keys}}
}

func noOrderAnswer(revision int64, ranks *issues.OpenRanks) intake.OrderRead {
	return intake.OrderRead{Work: issues.ProjectWork{Project: testProject, Revision: revision, Ranks: ranks,
		Unread: &issues.RankUnread{Code: "RANK_BOUND", Reason: "A cycle."}}}
}

func rankedIssues(unread []string, ranked ...string) *issues.OpenRanks {
	ranks := &issues.OpenRanks{Order: []issues.PlacedIssue{}, Unread: []issues.UnreadIssue{}}
	for i, key := range ranked {
		ranks.Order = append(ranks.Order, issues.PlacedIssue{Issue: key, Rank: i + 1})
	}
	for _, key := range unread {
		ranks.Unread = append(ranks.Unread, issues.UnreadIssue{Issue: key, Code: "RANK_BOUND", Reason: "A cycle."})
	}
	return ranks
}

func seedOrder(t *testing.T, pool *pgxpool.Pool, a *Admission, decision record.RankDecision) {
	t.Helper()
	decision.Project = testProject
	inTx(t, pool, func(tx pgx.Tx) {
		if err := a.store.PutRankState(t.Context(), tx, testProject, record.RankState{Decision: &decision}); err != nil {
			t.Fatal(err)
		}
	})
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

func TestAnOlderOrderNeverTakesThePlaceOfANewerOne(t *testing.T) {
	t.Parallel()
	pool, a := migratedPool(t), quiet(t, 0)
	seedWaiting(t, pool, rankFirst, "A")
	seedWaiting(t, pool, rankSecond, "B")
	rankBoot(t, pool, a)
	want := []string{rankSecond, rankFirst}
	rankFact(t, pool, a, "new", intake.RankOrder{Project: testProject, Seq: 12, Revision: 8, Keys: want})
	stored := readTestRank(t, pool, a)
	if stored.Unread != nil || stored.Decision.Revision() != 8 || !slices.Equal(stored.Decision.Keys(), want) {
		t.Fatalf("rank state = %+v, want the order of revision 8", stored)
	}
	for id, old := range map[string]intake.Fact{
		"an older event":                    intake.RankOrder{Project: testProject, Seq: 11, Revision: 7, Keys: []string{rankFirst, rankSecond}},
		"an event at the same revision":     intake.RankOrder{Project: testProject, Seq: 12, Revision: 8, Keys: []string{}},
		"an event of another project":       intake.RankOrder{Project: "OTHER", Seq: 13, Revision: 9, Keys: []string{"OTHER-1"}},
		"a read that started before":        orderAnswer(7, rankFirst, rankSecond),
		"ranks that were read before":       noOrderAnswer(7, rankedIssues(nil, rankFirst, rankSecond)),
		"a refusal that was read before it": noOrderAnswer(7, nil),
	} {
		rankFact(t, pool, a, id, old)
		if got := readTestRank(t, pool, a); !reflect.DeepEqual(got, stored) {
			t.Fatalf("rank state after %s = %+v, want %+v as it was", id, got, stored)
		}
	}
	assertWaiting(t, pool, want)
}

func TestAFreeSlotIsGivenWhateverAReadOfTheOrderAnswers(t *testing.T) {
	t.Parallel()
	const noOrder = "RANK_BOUND: A cycle."
	const noAnswer = "Dispatch did not answer the read of the order: 502"
	for name, tc := range map[string]struct {
		read      intake.OrderRead
		want      []string
		noOrder   string
		noNewer   string
		committed bool
	}{
		"an order":                             {read: orderAnswer(4, rankFirst, rankSecond, rankThird), want: []string{rankFirst, rankSecond, rankThird}, committed: true},
		"the ranks of every issue":             {read: noOrderAnswer(4, rankedIssues(nil, rankSecond, rankFirst, rankThird)), want: []string{rankSecond, rankFirst, rankThird}, noOrder: noOrder},
		"ranks, the first issue unread":        {read: noOrderAnswer(4, rankedIssues([]string{rankThird}, rankFirst, rankSecond)), want: []string{rankThird, rankFirst, rankSecond}, noOrder: noOrder},
		"ranks, the second issue unread":       {read: noOrderAnswer(4, rankedIssues([]string{rankSecond}, rankFirst, rankThird)), want: []string{rankFirst, rankThird, rankSecond}, noOrder: noOrder},
		"ranks, an issue of no line is unread": {read: noOrderAnswer(4, rankedIssues([]string{"LEGION-90"}, rankFirst, rankSecond, rankThird)), want: []string{rankFirst, rankSecond, rankThird}, noOrder: noOrder},
		"no order and no ranks":                {read: noOrderAnswer(4, nil), want: []string{rankThird, rankSecond, rankFirst}, noNewer: "Dispatch can read no order of the project: " + noOrder, committed: true},
		"a failure":                            {read: intake.OrderRead{Failed: noAnswer}, want: []string{rankThird, rankSecond, rankFirst}, noNewer: noAnswer, committed: true},
		"no route":                             {read: intake.OrderRead{Failed: record.RankReasonNoRoute}, want: []string{rankThird, rankSecond, rankFirst}, noNewer: record.RankReasonNoRoute, committed: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const holder = "LEGION-9"
			pool, a := migratedPool(t), quiet(t, 1)
			seedSlotted(t, pool, holder, "A")
			for i, key := range []string{rankFirst, rankSecond, rankThird} {
				seedWaiting(t, pool, key, string(rune('B'+i)))
			}
			rankFact(t, pool, a, "in-force", intake.RankOrder{Project: testProject, Revision: 4, Keys: []string{rankThird, rankSecond, rankFirst}})

			applyOrderRead(t, pool, a, tc.read)

			assertWaiting(t, pool, tc.want)
			state := readTestRank(t, pool, a)
			noNewer := ""
			if state.Decision.NoNewer != nil {
				noNewer = state.Decision.NoNewer.Reason
			}
			if state.Unread != nil || state.Decision.NoOrder != tc.noOrder || noNewer != tc.noNewer || (state.Decision.Committed != nil) != tc.committed {
				t.Fatalf("rank state = %+v, unread %+v, no newer %q; want an order that counts, committed %t, no order %q, no newer %q",
					state.Decision, state.Unread, noNewer, tc.committed, tc.noOrder, tc.noNewer)
			}
			rankFact(t, pool, a, "free", intake.DispatchIssue{Key: holder, Seq: 2, Status: "done"})
			assertSlots(t, pool, []record.Slot{{Issue: tc.want[0], Index: 0, AdmittedAt: fixedNow}})
		})
	}
}

func TestTheRanksAndTheNextOrderAreTakenAtOneRevision(t *testing.T) {
	t.Parallel()
	pool, a := migratedPool(t), quiet(t, 0)
	seedWaiting(t, pool, rankFirst, "A")
	seedWaiting(t, pool, rankSecond, "B")
	inForce := intake.RankOrder{Project: testProject, Revision: 4, Keys: []string{rankSecond, rankFirst}}
	rankFact(t, pool, a, "in-force", inForce)
	applyOrderRead(t, pool, a, noOrderAnswer(4, rankedIssues(nil, rankFirst, rankSecond)))
	assertWaiting(t, pool, []string{rankFirst, rankSecond})

	rankFact(t, pool, a, "late", inForce)
	assertWaiting(t, pool, []string{rankFirst, rankSecond})

	applyOrderRead(t, pool, a, noOrderAnswer(4, rankedIssues(nil, rankSecond, rankFirst)))
	if state := readTestRank(t, pool, a); state.Decision.Committed != nil {
		t.Fatalf("rank state = %+v, want the ranks that changed with no event", state.Decision)
	}
	assertWaiting(t, pool, []string{rankSecond, rankFirst})

	applyOrderRead(t, pool, a, orderAnswer(4, rankFirst, rankSecond))
	if state := readTestRank(t, pool, a); state.Decision.Committed == nil || state.Decision.NoOrder != "" {
		t.Fatalf("rank state = %+v, want the order that Dispatch can read again", state.Decision)
	}
	assertWaiting(t, pool, []string{rankFirst, rankSecond})
}

func TestAStartGivesNoSlotBeforeDispatchAnswers(t *testing.T) {
	t.Parallel()
	committed := record.RankDecision{Setting: record.BoardRankAlone, Committed: &record.KeyOrder{Revision: 4, Keys: []string{rankSecond, rankFirst}}}
	olderDaemons := record.RankDecision{Setting: record.PriorityFirst, ReadAt: fixedNow, Bands: []record.RankBand{{Starting: []string{rankSecond}}, {Starting: []string{rankFirst}}}}
	failed := intake.OrderRead{Failed: "Dispatch did not answer the read of the order: 502"}
	for name, tc := range map[string]struct {
		stored *record.RankDecision
		read   intake.OrderRead
		want   string
		unread bool
	}{
		"a stored order, and the same":                          {stored: &committed, read: orderAnswer(4, rankSecond, rankFirst), want: rankSecond},
		"a stored order, and another at its revision":           {stored: &committed, read: orderAnswer(4, rankFirst, rankSecond), want: rankFirst},
		"a stored order, and one of a lower revision":           {stored: &committed, read: orderAnswer(3, rankFirst, rankSecond), want: rankFirst},
		"a stored order, and one that places none of them":      {stored: &committed, read: orderAnswer(5, []string{}...), want: rankFirst},
		"a stored order, and the ranks":                         {stored: &committed, read: noOrderAnswer(4, rankedIssues(nil, rankFirst, rankSecond)), want: rankFirst},
		"a stored order, and the ranks with one issue unread":   {stored: &committed, read: noOrderAnswer(4, rankedIssues([]string{rankSecond}, rankFirst)), want: rankSecond},
		"a stored order, and neither order nor ranks":           {stored: &committed, read: noOrderAnswer(4, nil), want: rankSecond},
		"a stored order, and no route":                          {stored: &committed, read: intake.OrderRead{Failed: record.RankReasonNoRoute}, want: rankSecond},
		"a stored order, and a failure":                         {stored: &committed, read: failed, unread: true},
		"an older daemon's order, and neither order nor ranks":  {stored: &olderDaemons, read: noOrderAnswer(4, nil), want: rankSecond},
		"an older daemon's order, and the ranks with an unread": {stored: &olderDaemons, read: noOrderAnswer(4, rankedIssues([]string{rankFirst}, rankSecond)), want: rankSecond},
		"no stored order, and the ranks with one issue unread":  {read: noOrderAnswer(4, rankedIssues([]string{rankFirst}, rankSecond)), want: rankSecond},
		"no stored order, and no route":                         {read: intake.OrderRead{Failed: record.RankReasonNoRoute}, want: rankFirst, unread: true},
		"no stored order, and neither order nor ranks":          {read: noOrderAnswer(4, nil), unread: true},
		"no stored order, and a failure":                        {read: failed, unread: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, a := migratedPool(t), quiet(t, 1)
			seedWaiting(t, pool, rankFirst, "A")
			seedWaiting(t, pool, rankSecond, "B")
			if tc.stored != nil {
				seedOrder(t, pool, a, *tc.stored)
			}
			rankBoot(t, pool, a)
			assertSlots(t, pool, nil)

			applyOrderRead(t, pool, a, tc.read)

			var want []record.Slot
			if tc.want != "" {
				want = []record.Slot{{Issue: tc.want, Index: 0, AdmittedAt: fixedNow}}
			}
			assertSlots(t, pool, want)
			if state := readTestRank(t, pool, a); (state.Unread != nil) != tc.unread {
				t.Fatalf("rank state = %+v, unread %+v; want unread %t", state.Decision, state.Unread, tc.unread)
			}
		})
	}
}

func TestAFailedReadLeavesTheLineOfADispatchWithoutTheRoute(t *testing.T) {
	t.Parallel()
	pool, a := migratedPool(t), quiet(t, 1)
	rankBoot(t, pool, a)
	applyOrderRead(t, pool, a, intake.OrderRead{Failed: record.RankReasonNoRoute})
	applyOrderRead(t, pool, a, intake.OrderRead{Failed: "Dispatch did not answer the read of the order: 502"})
	seedWaiting(t, pool, rankFirst, "A")
	rankFact(t, pool, a, "next-pass", intake.ControllerTick{})
	assertSlots(t, pool, []record.Slot{{Issue: rankFirst, Index: 0, AdmittedAt: fixedNow}})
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

func TestAPassGivesItsSlotsToReturnedWorkAndAFirstPhaseBeforeANewStart(t *testing.T) {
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
	if got := readTestRank(t, pool, a); !reflect.DeepEqual(got, seeded) {
		t.Fatalf("rank after the pass = %+v, unread %+v; want the seeded state %+v standing, since the pass writes none", got, got.Unread, seeded)
	}
}

func TestOneProjectsUnreadOrderHoldsNoOtherProjectsSlot(t *testing.T) {
	t.Parallel()
	pool, a := migratedPool(t), quiet(t, 1)
	const other = "OTHER-1"
	b := newAdmissionForProject(t, "OTHER", 1, nil, nil)
	seedWaiting(t, pool, rankFirst, "A")
	seedWaitingForProject(t, pool, "OTHER", other, "A")
	rankBoot(t, pool, a)
	rankBoot(t, pool, b)
	applyOrderRead(t, pool, a, noOrderAnswer(1, nil))
	assertSlots(t, pool, nil)
	drainRank(t, pool, b)
	assertSlots(t, pool, []record.Slot{{Issue: other, Index: 0, AdmittedAt: fixedNow}})
	drainRank(t, pool, a)
	if !holdsSlot(t, pool, rankFirst) || !holdsSlot(t, pool, other) {
		t.Fatalf("slots after the next read = %+v, want both projects' grants", slots(t, pool))
	}
}

func TestRankP0ExceptionUsesTheIssuesOwnResolvedPriority(t *testing.T) {
	t.Parallel()
	pool, a := migratedPool(t), quiet(t, 1)
	seedSlotted(t, pool, "LEGION-9", "A")
	p0Queued(t, pool, rankFirst, "B", record.P2, nil)
	p0Queued(t, pool, rankSecond, "C", record.P0, nil)
	rankBoot(t, pool, a)
	applyOrderRead(t, pool, a, orderAnswer(1, rankFirst, rankSecond))
	if holdsSlot(t, pool, rankFirst) || !holdsSlot(t, pool, rankSecond) {
		t.Fatalf("slots = %+v, want only %s outside the cap, not %s", slots(t, pool), rankSecond, rankFirst)
	}
}
