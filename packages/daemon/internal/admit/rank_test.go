package admit

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const rankFirst, rankSecond = "LEGION-1", "LEGION-2"

func rankFact(t *testing.T, pool *pgxpool.Pool, a *Admission, id string, f intake.Fact, handlers ...intake.Handler) {
	t.Helper()
	if result, err := intake.ApplyFact(t.Context(), pool, "rank-test", id, f, append(handlers, a)...); err != nil || result.Refusal != nil {
		t.Fatalf("apply %s: %+v, %v", id, result, err)
	}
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
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := intake.SerializeFacts(ctx, tx); err != nil {
			return err
		}
		_, err := a.Reconcile(ctx, tx, nil, 0, intake.DispatchConsumerPosition{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRankBootReadsBeforePromotingInDispatchOrder(t *testing.T) {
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
	if got := readTestRank(t, pool, a); got.Unread == nil || got.Unread.Reason != record.RankReasonBoot {
		t.Fatalf("rank on boot = %+v, want boot's unread", got)
	}
	assertSlots(t, pool, nil)
	if treeOpen(t, pool, rankFirst) || treeOpen(t, pool, rankSecond) {
		t.Fatal("the boot opened a tree before the read")
	}
	ask := rankAsk(t, a)
	if !slices.Equal(ask.Starting, []string{rankFirst, rankSecond}) || len(ask.Returned) != 0 {
		t.Fatalf("boot ask = %+v", ask)
	}
	old.Bands[0].Starting = []string{rankSecond, rankFirst}
	applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: ask, Answer: &old})
	assertSlots(t, pool, []record.Slot{{Issue: rankSecond, Index: 0, AdmittedAt: fixedNow}})
	rankFact(t, pool, a, "next-pass", intake.ControllerTick{})
	if got := rankAsk(t, a); !slices.Equal(got.Starting, []string{rankFirst}) || !slices.Equal(got.Holding, []string{rankSecond}) {
		t.Fatalf("ask after grant = %+v, want %s starting and %s holding", got, rankFirst, rankSecond)
	}
}

func TestRankUnreadIsProjectLocalAndCanBeRetried(t *testing.T) {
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

func TestRankDiscardsAnswersUnderTheFactLock(t *testing.T) {
	const foreign, outsider, returning = "OTHER-3", "OTHER-4", spParent
	for _, tc := range []struct {
		name, reason string
		change       func(*testing.T, *pgxpool.Pool, *Admission)
		edit         func(*record.RankDecision)
	}{
		{name: "own issue", reason: rankFirst, change: func(t *testing.T, pool *pgxpool.Pool, a *Admission) {
			rankFact(t, pool, a, "own", intake.DispatchIssue{Key: rankFirst, Seq: 2, Type: "issue.updated", Status: "todo", ResolvedRepo: "acme/widgets", HandedOver: true})
		}},
		{name: "foreign issue", reason: foreign, change: func(t *testing.T, pool *pgxpool.Pool, a *Admission) {
			rankFact(t, pool, a, "foreign", intake.ForeignIssue{Key: foreign, Seq: 2, Status: "todo"})
		}},
		{name: "project setting", reason: "OTHER", change: func(t *testing.T, pool *pgxpool.Pool, a *Admission) {
			rankFact(t, pool, a, "project", intake.ProjectUpdated{Project: "OTHER", Seq: 2})
		}},
		{name: "new blocked_by", reason: rankFirst, change: func(t *testing.T, pool *pgxpool.Pool, a *Admission) {
			rankFact(t, pool, a, "new-link", intake.ForeignIssue{Key: outsider, Seq: 2, Status: "todo", Blockers: []string{rankFirst}})
		}},
		{name: "controller has no sequence", reason: "no comparable sequence", change: func(t *testing.T, pool *pgxpool.Pool, a *Admission) {
			rankFact(t, pool, a, "observed", intake.ControllerTick{Observed: []intake.IssueStatus{{Key: rankFirst, Status: "todo"}}})
		}},
		{name: "worker returns", reason: "current line", change: func(t *testing.T, pool *pgxpool.Pool, a *Admission) {
			rankFact(t, pool, a, "return", intake.BackwardMove{Issue: returning, Requester: claim.RoleArchitect,
				To: phase.Testing, Reason: "The checks must run again.", By: pnArchitect(t)}, a.engine)
		}},
		{name: "another project", reason: "different project", edit: func(d *record.RankDecision) { d.Project = "OTHER" }},
		{name: "missing key", reason: "current line", edit: func(d *record.RankDecision) { d.Bands[0].Starting = nil }},
		{name: "duplicate key", reason: "current line", edit: func(d *record.RankDecision) { d.Bands[0].Starting = append(d.Bands[0].Starting, rankFirst) }},
		{name: "unknown setting", reason: "bands", edit: func(d *record.RankDecision) { d.Setting = "other" }},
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
			if got := slots(t, pool); len(got) != 0 {
				t.Fatalf("stale answer gave %s the free slot: %v", rankFirst, got)
			}
			if state := readTestRank(t, pool, a); state.Decision != nil || state.Unread == nil || !strings.Contains(state.Unread.Reason, tc.reason) || strings.Contains(state.Unread.Reason, outsider) {
				t.Fatalf("rank state = %+v unread %+v, want rejection naming %q without naming %s", state, state.Unread, tc.reason, outsider)
			}
			if retry := rankAsk(t, a); retry.ID <= ask.ID || tc.name == "worker returns" && !slices.Equal(retry.Returned, []string{returning}) {
				t.Fatalf("retry = %+v after ask %+v", retry, ask)
			}
		})
	}
}

func TestRankHolderBoardMoveInvalidatesAnAnswerInFlightAndAfterAcceptance(t *testing.T) {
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
	if got := readTestRank(t, pool, a); got.Decision != nil || got.Unread == nil || got.Unread.Reason != reason {
		t.Fatalf("rank state after stale answer = %+v, unread %+v; want no decision and %q", got, got.Unread, reason)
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

func TestRankDiscardsAnswersWithTheWrongHolders(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*record.RankDecision, func())
	}{
		{"missing", func(d *record.RankDecision, _ func()) { d.Holders = d.Holders[:1] }},
		{"duplicate", func(d *record.RankDecision, _ func()) { d.Holders[1] = d.Holders[0] }},
		{"different", func(d *record.RankDecision, _ func()) { d.Holders[1].Issue = "OTHER-5" }},
		{"released while reading", func(_ *record.RankDecision, release func()) { release() }},
		{"answer covers current holders but the request asked for others", func(d *record.RankDecision, release func()) {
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
			answer := buildTestRank(t, pool, a, ask, record.PriorityFirst)
			tc.edit(&answer, func() {
				inTx(t, pool, func(tx pgx.Tx) {
					if err := a.store.ReleaseSlot(t.Context(), tx, high); err != nil {
						t.Fatal(err)
					}
				})
			})
			applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: ask, Answer: &answer})
			if got := readTestRank(t, pool, a); got.Decision != nil || got.Unread == nil || got.Unread.Reason != record.RankReasonHoldersChanged {
				t.Fatalf("rank state = %+v, unread %+v; want the holder mismatch", got, got.Unread)
			}
			if holdsSlot(t, pool, rankFirst) {
				t.Fatalf("%s got a slot from the rejected answer", rankFirst)
			}
			if retry := rankAsk(t, a); retry.ID <= ask.ID || !slices.Equal(retry.Starting, ask.Starting) {
				t.Fatalf("retry = %+v after answer to %+v, want the same line", retry, ask)
			}
		})
	}
}

func TestRankBoardAloneReturnsP3BeforeStartingP1(t *testing.T) {
	pool, a := migratedPool(t), quiet(t, 1)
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

func TestRankP0ExceptionUsesTheIssuesOwnResolvedPriority(t *testing.T) {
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

func TestRankHiddenInputsExpireBeforeTheNextGrant(t *testing.T) {
	pool, a := migratedPool(t), quiet(t, 1)
	seedSlotted(t, pool, "LEGION-9", "A")
	seedWaiting(t, pool, rankFirst, "B")
	rankBoot(t, pool, a)
	ask := rankAsk(t, a)
	answer := buildTestRank(t, pool, a, ask, record.PriorityFirst)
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
	assertSlots(t, pool, nil)
	if retry := rankAsk(t, a); !slices.Equal(retry.Starting, []string{rankFirst}) {
		t.Fatalf("expiry ask = %+v", retry)
	}
}

func TestRankBootPublishesEvenAnEmptyAskOnlyOnCommit(t *testing.T) {
	pool, a := migratedPool(t), quiet(t, 1)
	wakes := 0
	a.UseRankReads(func() { wakes++ })
	rollback := errors.New("roll back the listing")
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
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
