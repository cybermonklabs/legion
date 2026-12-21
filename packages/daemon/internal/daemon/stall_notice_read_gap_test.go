package daemon

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestStallNoticeBasePushReadsAnImplementingHead(t *testing.T) {
	t.Parallel()
	f := newStallReadFixture(t, phase.Implementing, true)
	f.boot()
	f.waitForBootReads(1)
	owner := f.live(claim.RoleImplementer)
	f.pushAndRead("base-only", "base-1", "base-1", record.MergeabilityConflicting)
	first := f.requireFirstRead(stallReadHeadA)
	f.requireNoConflictRows()
	if got := f.batchReads.Load(); got != 1 {
		t.Fatalf("base-only conflict made %d batch queries; want one", got)
	}
	f.waitForConfirmation(stallReadHeadA)
	if at := f.pull().StateReadAt; at.Before(first.Add(time.Minute)) {
		t.Fatalf("confirming answer at %s is too early for first read at %s", at, first)
	}
	f.deliverConflict(owner, phase.Implementing, stallReadHeadA)
	f.requireStanding(phase.Implementing)
	f.requireNoMergeForward()
	f.requireCounts(owner, 1)
}

func TestStallNoticeBasePushReplayKeepsTheDeliveryCredit(t *testing.T) {
	t.Parallel()
	f := newStallReadFixture(t, phase.Testing, true)
	f.boot()
	f.waitForBootReads(1)
	f.confirmObserved(stallReadHeadA)
	queued := f.onlyConflictRow(claim.RoleTester, phase.Testing, stallReadHeadA)

	for _, tip := range []string{"queued-base-1", "queued-base-2"} {
		f.pushAndRead(tip, tip, tip, record.MergeabilityConflicting)
		if id := f.onlyConflictRow(claim.RoleTester, phase.Testing, stallReadHeadA); id != queued {
			t.Fatalf("pending row changed from %d to %d on base %s", queued, id, tip)
		}
	}
	f.requireCredit(f.token(claim.RoleTester), phase.Testing, stallReadHeadA, 0)
	f.requireNoMergeForward()
	if got := f.storedCount(f.reportSubject); got != 0 {
		t.Fatalf("queued notice has %d wire reports without a holder", got)
	}
	tester := f.live(claim.RoleTester)
	atA := f.deliverConflict(tester, phase.Testing, stallReadHeadA)
	f.requireCounts(tester, 1)
	for _, tip := range []string{"delivered-base-1", "delivered-base-2", "delivered-base-3"} {
		f.pushAndRead(tip, tip, tip, record.MergeabilityConflicting)
		f.requireNoConflictRows()
		f.requireCredit(tester.role, phase.Testing, stallReadHeadA, 1)
		f.requireCounts(tester, 1)
	}

	const currentBase = "delivered-base-3"
	priorBatches, priorMarker := f.batchReads.Load(), f.pull().BaseMoved
	f.fact("github", currentBase, intake.BasePush{Repo: stallReadRepo, Branch: "main", After: currentBase})
	if got := f.pull().BaseMoved; got != priorMarker || f.batchReads.Load() != priorBatches {
		t.Fatalf("the same envelope restored debt %q and made %d new reads; want unchanged marker %q and no read",
			got, f.batchReads.Load()-priorBatches, priorMarker)
	}
	// After the first read drained, an equal SHA under a distinct envelope can be a real
	// base return. Read it once without telling the tester a second time.
	f.pushAndRead("another-envelope-for-current-base", currentBase, currentBase, record.MergeabilityConflicting)
	if got := f.batchReads.Load(); got != priorBatches+1 {
		t.Fatalf("the distinct equal-SHA envelope after drain made %d reads; want one", got-priorBatches)
	}
	f.requireNoConflictRows()
	f.requireCredit(tester.role, phase.Testing, stallReadHeadA, 1)
	f.requireCounts(tester, 1)

	// The older delivery changes the marker, but GitHub still answers at its newer base.
	f.pushAndRead("older-base-late", "delivered-base-2", currentBase, record.MergeabilityConflicting)
	if got := f.batchReads.Load(); got != priorBatches+2 {
		t.Fatalf("the older different-SHA envelope made %d reads; want one", got-priorBatches-1)
	}
	f.requireNoConflictRows()
	f.requireCredit(tester.role, phase.Testing, stallReadHeadA, 1)
	f.requireCounts(tester, 1)

	f.pushAndRead("same-head-cleared", "clean-base", "clean-base", record.MergeabilityMergeable)
	if pr := f.pull(); pr.ConflictingHead != "" || pr.ConflictRead != nil {
		t.Fatalf("clean answer at %s retained the conflict: %+v", stallReadHeadA, pr)
	}
	f.requireCredit(tester.role, phase.Testing, stallReadHeadA, 1)
	f.pushAndRead("same-head-conflicts-again", "dirty-base", "dirty-base", record.MergeabilityConflicting)
	f.requireFirstRead(stallReadHeadA)
	f.requireNoConflictRows()
	f.waitForConfirmation(stallReadHeadA)
	f.requireNoConflictRows()
	f.requireCredit(tester.role, phase.Testing, stallReadHeadA, 1)
	f.requireCounts(tester, 1)

	f.answer.Store(&stallReadAnswer{head: stallReadHeadB, base: "dirty-base", state: record.MergeabilityConflicting})
	f.fact("github", "synchronize-to-B", intake.PullRequestSynchronized{Repo: stallReadRepo, Number: stallReadNumber,
		Branch: claim.IssueBranch(f.key), Base: "main", HeadSHA: stallReadHeadB, Before: stallReadHeadA, UpdatedAt: time.Now().UTC()})
	f.waitForFirstRead(stallReadHeadB)
	f.waitForConfirmation(stallReadHeadB)
	atB := f.deliverConflict(tester, phase.Testing, stallReadHeadB)
	if atA.SourceDedupeKey == atB.SourceDedupeKey || atA.SourceEventID == atB.SourceEventID || atA.DedupeKey == atB.DedupeKey {
		t.Fatalf("head A and B receipts must name distinct messages: A=%+v B=%+v", atA, atB)
	}
	f.requireNoMergeForward()
	f.requireStanding(phase.Testing)
	f.requireCounts(tester, 2)
}

func TestStallNoticeStartupConfirmsThePersistedFirstRead(t *testing.T) {
	t.Parallel()
	f := newStallReadFixture(t, phase.Testing, true)
	f.holdConfirm.Store(true)
	d := f.boot()
	f.waitForBootReads(1)
	f.pushAndRead("conflicting-while-running", "restart-base", "restart-base", record.MergeabilityConflicting)
	first := f.requireFirstRead(stallReadHeadA)
	f.requireNoConflictRows()
	d.stop()
	if kept := f.pull().ConflictRead; kept == nil || kept.Head != stallReadHeadA || !kept.At.Equal(first) {
		t.Fatalf("stopped daemon's record = %+v, want its original read of %s at %s", kept, stallReadHeadA, first)
	}
	// Both boots use the same store. Only the startup read can confirm; keep the original
	// confirmation row from executing until the second boot has independently confirmed.
	timer := time.NewTimer(time.Until(first.Add(time.Minute)))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-t.Context().Done():
		t.Fatal("time to confirm the persisted first read did not elapse")
	}
	before := f.reads.Load()
	f.cfg.Port = holdPortOn(t, f.cfg.Bind)
	f.cfg.DaemonURL = fmt.Sprintf("http://%s:%d", f.cfg.Bind, f.cfg.Port)
	f.boot()
	f.waitForBootReads(2)
	f.waitForConfirmation(stallReadHeadA)
	if got := f.reads.Load(); got != before+1 {
		t.Fatalf("restart made %d GitHub reads, want the one startup answer", got-before)
	}
	f.onlyConflictRow(claim.RoleTester, phase.Testing, stallReadHeadA)
	if old, _, pending := f.secondRead(); pending && !old.FirstReadAt.Equal(first) {
		t.Fatalf("startup created a second minute of read debt: %+v (original first read %s)", old, first)
	}
	f.holdConfirm.Store(false)
	testwait.Eventually(t, "any original now-stale confirm row to finish", func() bool {
		_, _, pending := f.secondRead()
		return !pending
	})
	if got := f.reads.Load(); got != before+1 {
		t.Fatalf("stale confirm row made another request: %d GitHub reads since restart", got-before)
	}
	tester := f.live(claim.RoleTester)
	f.deliverConflict(tester, phase.Testing, stallReadHeadA)
	f.requireNoMergeForward()
	f.requireCounts(tester, 1)
}

func TestStallNoticeTestingOpenFollowsUnknownBeforeConfirmation(t *testing.T) {
	t.Parallel()
	f := newStallReadFixture(t, phase.Testing, false)
	release := make(chan struct{})
	f.answers = func(read int32) stallReadAnswer {
		answer := stallReadAnswer{head: stallReadHeadA, base: "open-base", state: record.MergeabilityConflicting}
		switch read {
		case 1:
			answer.state = record.MergeabilityUnknown
		case 2:
			answer.gate = release
		}
		return answer
	}
	f.boot()
	f.waitForBootReads(1)
	tester := f.live(claim.RoleTester)
	f.fact("github", "opened-in-testing", intake.PullRequestOpened{Repo: stallReadRepo, Number: stallReadNumber,
		Branch: claim.IssueBranch(f.key), Base: "main", HeadSHA: stallReadHeadA, UpdatedAt: time.Now().UTC()})
	testwait.Eventually(t, "GitHub to receive the ladder retry while its answer is withheld", func() bool {
		return f.reads.Load() >= 2
	})
	if pr := f.pull(); pr.HeadSHA != stallReadHeadA || pr.Mergeability != record.MergeabilityUnknown ||
		pr.ConflictRead != nil || pr.ConflictingHead != "" || pr.ConflictNotice != nil {
		t.Fatalf("while GitHub withholds the retry answer, want unknown at %s with no first read or notice; got %+v", stallReadHeadA, pr)
	}
	if row, _, pending := f.secondRead(); pending {
		t.Fatalf("unknown created a confirmation row: %+v", row)
	}
	f.requireNoConflictRows()
	f.requireCounts(tester, 0)
	close(release)
	first := f.waitForFirstRead(stallReadHeadA)
	if got := f.reads.Load(); got != 2 {
		t.Fatalf("first conflicting answer followed %d reads; want unknown then conflict only", got)
	}
	f.requireNoConflictRows()
	f.waitForConfirmation(stallReadHeadA)
	if !f.pull().StateReadAt.After(first.Add(time.Minute-time.Microsecond)) ||
		len(loggedLines(t, f.logs.String(), secondReadAnswered)) != 1 {
		t.Fatalf("first and confirming answers did not have the one-minute separation and exactly one confirmation: %s then %s", first, f.pull().StateReadAt)
	}
	f.deliverConflict(tester, phase.Testing, stallReadHeadA)
	f.requireNoMergeForward()
	f.requireStanding(phase.Testing)
	f.requireCounts(tester, 1)
}

func TestStallNoticeReturnToTestingFencesTheOldTesterRow(t *testing.T) {
	t.Parallel()
	f := newStallReadFixture(t, phase.Testing, true)
	f.boot()
	f.waitForBootReads(1)
	tester := f.live(claim.RoleTester)
	f.confirmObserved(stallReadHeadA)
	oldTester := f.onlyConflictRow(claim.RoleTester, phase.Testing, stallReadHeadA)
	f.complete("tester-fails", tester, claim.RoleTester, "fail")
	f.requireStanding(phase.Implementing)
	implementer := f.live(claim.RoleImplementer)
	rows := f.conflictRows()
	if len(rows) != 2 || rows[oldTester].Conflict == nil {
		t.Fatalf("tester return left rows %+v, want original tester row and one new implementer row", rows)
	}
	var newImplementer int64
	for id, msg := range rows {
		if id != oldTester {
			f.checkRow(msg, claim.RoleImplementer, phase.Implementing, stallReadHeadA)
			newImplementer = id
		}
	}
	f.allowRoleRow.Store(newImplementer)
	f.take(implementer, newImplementer, stallReadHeadA+" conflicts with main")
	f.requireCredit(implementer.role, phase.Implementing, stallReadHeadA, 1)
	f.complete("implementer-returns", implementer, claim.RoleImplementer, "")
	f.requireStanding(phase.Testing)
	f.requireHolder(tester)
	if id := f.onlyConflictRow(claim.RoleTester, phase.Testing, stallReadHeadA); id != oldTester {
		t.Fatalf("tester retry queued a different row %d; want original %d, no new row", id, oldTester)
	}
	f.allowRoleRow.Store(oldTester)
	f.rowEnded(oldTester)
	f.requireCredit(implementer.role, phase.Implementing, stallReadHeadA, 1)
	f.requireNoConflictRows()
	f.requireNoMergeForward()
	f.requireCounts(implementer, 1)
	if got := f.storedCount("notifications.agent." + tester.id); got != 0 {
		t.Fatalf("stale row %d stored %d tester copies despite the implementer receipt", oldTester, got)
	}
	select {
	case frame := <-tester.frames:
		t.Fatalf("stale tester row published a frame: %s", frame.Data)
	default:
	}
}

func TestStallNoticeRetroEntryDeliversOnlyTheMergersAsk(t *testing.T) {
	t.Parallel()
	f := newStallReadFixture(t, phase.Retro, true)
	f.boot()
	f.waitForBootReads(1)
	implementer := f.live(claim.RoleImplementer)
	f.confirmObserved(stallReadHeadA)
	retroRow := f.onlyConflictRow(claim.RoleImplementer, phase.Retro, stallReadHeadA)
	f.requireNoMergeForward()
	releaseRead := make(chan struct{})
	defer close(releaseRead)
	answer := *f.answer.Load()
	answer.gate = releaseRead
	f.answer.Store(&answer)
	f.complete("finish-retro", implementer, claim.RoleImplementer, "")
	f.requireStanding(phase.Merging)
	if id := f.onlyConflictRow(claim.RoleImplementer, phase.Retro, stallReadHeadA); id != retroRow {
		t.Fatalf("the retro's pending row changed on entry to merging: old %d, now %d", retroRow, id)
	}
	var id int64
	var raw []byte
	var asks int
	if err := f.pool.QueryRow(t.Context(), `select id, payload, count(*) over () from outbox where issue = $1 and kind = $2`,
		f.key, record.OutboxKindMergeForward).Scan(&id, &raw, &asks); err != nil {
		t.Fatal(err)
	}
	if asks != 1 {
		t.Fatalf("entering merging queued %d merge-forward rows, want one", asks)
	}
	var ask record.MergeForwardMessage
	if err := json.Unmarshal(raw, &ask); err != nil || ask.Step != record.MergeForwardAsk ||
		ask.Role != claim.RoleMerger || ask.Phase != phase.Merging || ask.Head != stallReadHeadA ||
		ask.PullRequest != stallReadNumber || ask.Base != "main" {
		t.Fatalf("entry merge-forward row = %+v (%v), want merger ask at the same head", ask, err)
	}
	merger := f.live(claim.RoleMerger)
	f.allowMergeRow.Store(id)
	f.take(merger, id, "acme/widgets#86")
	if got := f.pull().MergeForward; got == nil || got.Head != stallReadHeadA || got.Phase != phase.Merging || got.SentLaunch != 1 {
		t.Fatalf("merge-forward credit = %+v, want launch 1 of merging's ask at %s", got, stallReadHeadA)
	}
	f.allowRoleRow.Store(retroRow)
	f.rowEnded(retroRow)
	f.requireNoConflictRows()
	f.requireCounts(merger, 1)
	if got := f.storedCount("notifications.agent." + implementer.id); got != 0 {
		t.Fatalf("the stale retro row stored %d implementer copies", got)
	}
}
