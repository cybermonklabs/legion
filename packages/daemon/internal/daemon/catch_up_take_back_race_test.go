package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// A person takes an answer back after the check of the catch-up that names it and before its send: the
// check reads the answer as standing, the daemon records the take-back, and the catch-up goes out naming
// the answer, since a sent notice cannot be recalled. The architect then hears of the take-back from the
// daemon, after that catch-up: Dispatch tells a take-back to the sessions that it told the answer, and
// here the daemon, not Dispatch, told the architect the answer. The daemon's record holds the answer
// taken back, and the catch-up that an unread end of the first one brings names it no more.
func TestATakeBackBetweenACatchUpsCheckAndItsSendReachesTheArchitectAfterTheCatchUp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d, fact := queuedCatchUpBeforeTakeBack(t, "")
	row, queued := leaseCatchUp(t, d.pool, d.records, takeBackRoot, d.now)
	answer := keptMarkOf(t, queued, takenBackRef)
	takenBack := func() bool {
		t.Helper()
		reopened, err := store.ReadOnly(ctx, d.pool, "read whether the answer was taken back", func(ctx context.Context, tx pgx.Tx) (bool, error) {
			return d.records.KeptAskReopened(ctx, tx, answer)
		})
		if err != nil {
			t.Fatalf("read whether %s was taken back: %v", takenBackRef, err)
		}
		return reopened
	}
	d.publisher.hook = func() error {
		if takenBack() {
			return errors.New("the daemon recorded the take-back before the catch-up's check read the answer")
		}
		applyFact(t, d.pool, "dispatch", "take-back-between-check-and-send", fact, d.runner.engine)
		return nil
	}
	if err := d.runner.notice(ctx, row, queued); err != nil {
		t.Fatalf("deliver the catch-up: %v", err)
	}
	d.publisher.ranHook(t)
	d.write(t, "finish the delivered catch-up", func(ctx context.Context, tx pgx.Tx) error {
		return d.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken)
	})
	if err := d.runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the rows that the delivery queued: %v", err)
	}

	architect := architectTopic(t, takeBackRoot)
	sent := d.publisher.published()
	if len(sent) == 0 {
		t.Fatal("the delivery published nothing, want the catch-up")
	}
	catchUp, isNotice := sent[0].payload.(record.Notice)
	if sent[0].topic != architect || !isNotice || catchUp.CatchUp == nil || !strings.Contains(catchUp.CatchUp.Decided, takenBackRef) {
		t.Fatalf("the first publish = %s, want the catch-up to %s naming %s: the check read the answer as standing",
			publishesText(sent[:1]), architect, takenBackRef)
	}
	if !takenBack() {
		t.Errorf("the daemon's record does not hold %s as taken back", takenBackRef)
	}
	if left := keptDecisions(t, d.pool, d.records, takeBackRoot); len(left) != 0 {
		t.Errorf("kept after the catch-up = %+v, want nothing: the take-back forgot %s and the catch-up settled %s", left, takenBackRef, standingRef)
	}
	told := slices.IndexFunc(sent[1:], func(published outboxPublish) bool {
		text, _ := published.payload.(string)
		return published.topic == architect && strings.Contains(text, takenBackRef) && strings.Contains(text, "no longer stands")
	})
	if told < 0 {
		t.Errorf("after the catch-up the daemon published %s, want the architect told on %s that %s no longer stands",
			publishesText(sent[1:]), architect, takenBackRef)
	}

	if err := d.runner.unreadKept(ctx, reportedNotice{issue: takeBackRoot, notice: catchUp, key: sent[0].key}, listenerwire.ReasonExpired); err != nil {
		t.Fatalf("end the catch-up unread: %v", err)
	}
	row, queued = leaseCatchUp(t, d.pool, d.records, takeBackRoot, d.now)
	if err := d.runner.notice(ctx, row, queued); err != nil {
		t.Fatalf("deliver the catch-up that the unread end queued: %v", err)
	}
	after := d.publisher.published()[len(sent):]
	if len(after) != 1 {
		t.Fatalf("the catch-up after the unread end published %s, want one catch-up", publishesText(after))
	}
	next, isNotice := after[0].payload.(record.Notice)
	if !isNotice || next.CatchUp == nil || strings.Contains(next.CatchUp.Decided, takenBackRef) || !strings.Contains(next.CatchUp.Decided, standingRef) {
		t.Errorf("the catch-up after the unread end = %s, want it to name %s again and not %s", publishesText(after), standingRef, takenBackRef)
	}
}

// The same race for the approval kept for the root: the catch-up's check reads the approval as standing, a
// person takes back the answer that gave it, and the catch-up goes out saying that a person approved the
// version. The architect then hears from the daemon that the approval no longer stands, the daemon's record
// holds it taken back, and the catch-up that an unread end of the first one brings does not say it again.
func TestAnApprovalTakenBackBetweenACatchUpsCheckAndItsSendReachesTheArchitectAfterTheCatchUp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const (
		root    = takeBackRoot
		decided = approvalRaceDecided
		said    = approvalRaceSaid
	)
	a := approvalCatchUpBeforeTakeBack(t)
	d, row, queued, approval := a.d, a.row, a.queued, a.approval
	withdrawn := func() bool { return a.withdrawn(t) }
	d.publisher.hook = func() error {
		if withdrawn() {
			return errors.New("the daemon recorded the take-back before the catch-up's check read the approval")
		}
		applyFact(t, d.pool, "dispatch", "approval-take-back-between-check-and-send", a.takeBack, d.runner.engine)
		return nil
	}
	if err := d.runner.notice(ctx, row, queued); err != nil {
		t.Fatalf("deliver the catch-up: %v", err)
	}
	d.publisher.ranHook(t)
	d.write(t, "finish the delivered catch-up", func(ctx context.Context, tx pgx.Tx) error {
		return d.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken)
	})
	if err := d.runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the rows that the delivery queued: %v", err)
	}

	architect := architectTopic(t, root)
	sent := d.publisher.published()
	if len(sent) == 0 {
		t.Fatal("the delivery published nothing, want the catch-up")
	}
	catchUp, isNotice := sent[0].payload.(record.Notice)
	if sent[0].topic != architect || !isNotice || catchUp.CatchUp == nil || !strings.Contains(catchUp.CatchUp.Decided, said) {
		t.Fatalf("the first publish = %s, want the catch-up to %s saying %q: the check read the approval as standing",
			publishesText(sent[:1]), architect, said)
	}
	if !withdrawn() {
		t.Errorf("the daemon's record does not hold the approval of version %d as taken back", approval.Approved)
	}
	told := slices.IndexFunc(sent[1:], func(published outboxPublish) bool {
		text, _ := published.payload.(string)
		return published.topic == architect && strings.Contains(text, "approved version 7") && strings.Contains(text, "no longer stands")
	})
	if told < 0 {
		t.Errorf("after the catch-up the daemon published %s, want the architect told on %s that the approval of version 7 no longer stands",
			publishesText(sent[1:]), architect)
	}

	if err := d.runner.unreadKept(ctx, reportedNotice{issue: root, notice: catchUp, key: sent[0].key}, listenerwire.ReasonExpired); err != nil {
		t.Fatalf("end the catch-up unread: %v", err)
	}
	row, queued = leaseCatchUp(t, d.pool, d.records, root, d.now)
	if err := d.runner.notice(ctx, row, queued); err != nil {
		t.Fatalf("deliver the catch-up that the unread end queued: %v", err)
	}
	after := d.publisher.published()[len(sent):]
	if len(after) != 1 {
		t.Fatalf("the catch-up after the unread end published %s, want one catch-up", publishesText(after))
	}
	next, isNotice := after[0].payload.(record.Notice)
	if !isNotice || next.CatchUp == nil || strings.Contains(next.CatchUp.Decided, said) || !strings.Contains(next.CatchUp.Decided, decided) {
		t.Errorf("the catch-up after the unread end = %s, want it to name %s again and not say %q", publishesText(after), decided, said)
	}
}

// A take-back that the daemon records after the catch-up's check, before the catch-up's settlement or after it,
// comes after the check that tells the architect what the catch-up named and no longer stands. The architect
// that received the answer is told all the same, once, and the daemon's record holds the answer taken back.
func TestATakeBackAfterTheCatchUpsCheckReachesTheArchitectThatReceivedTheAnswer(t *testing.T) {
	t.Parallel()
	for _, settled := range []bool{false, true} {
		t.Run(takeBackWindow(settled), func(t *testing.T) {
			t.Parallel()
			d, fact := queuedCatchUpBeforeTakeBack(t, "")
			row, queued := leaseCatchUp(t, d.pool, d.records, takeBackRoot, d.now)
			answer := keptMarkOf(t, queued, takenBackRef)
			takenBack := func() bool {
				t.Helper()
				reopened, err := store.ReadOnly(t.Context(), d.pool, "read whether the answer was taken back", func(ctx context.Context, tx pgx.Tx) (bool, error) {
					return d.records.KeptAskReopened(ctx, tx, answer)
				})
				if err != nil {
					t.Fatalf("read whether %s was taken back: %v", takenBackRef, err)
				}
				return reopened
			}
			takeBackAfterTheCheck(t, d, row, queued, fact, settled, takenBack, takenBackRef, takenBackRef)
		})
	}
}

// The same for the approval kept for the root: a take-back of the answer that gave it, after the catch-up's
// check, reaches the architect that the catch-up told the approval to.
func TestAnApprovalTakenBackAfterTheCatchUpsCheckReachesTheArchitectThatReceivedIt(t *testing.T) {
	t.Parallel()
	for _, settled := range []bool{false, true} {
		t.Run(takeBackWindow(settled), func(t *testing.T) {
			t.Parallel()
			a := approvalCatchUpBeforeTakeBack(t)
			takeBackAfterTheCheck(t, a.d, a.row, a.queued, a.takeBack, settled, func() bool { return a.withdrawn(t) }, approvalRaceSaid,
				"approved version 7")
		})
	}
}

func takeBackWindow(settled bool) string {
	if settled {
		return "after the settlement"
	}
	return "after the check, before the settlement"
}

func takeBackAfterTheCheck(t *testing.T, d *catchUpDelivery, row record.OutboxRow, queued record.Notice, fact intake.Fact, settled bool,
	takenBack func() bool, named, told string) {
	t.Helper()
	ctx := t.Context()
	if err := d.runner.deliverNotice(ctx, row, queued); err != nil {
		t.Fatalf("deliver the catch-up: %v", err)
	}
	settle := func() {
		t.Helper()
		if err := d.runner.settleTold(ctx, row, queued); err != nil {
			t.Fatalf("settle the catch-up: %v", err)
		}
	}
	if settled {
		settle()
	}
	if takenBack() {
		t.Fatal("the daemon recorded the take-back before the catch-up's check read it")
	}
	applyFact(t, d.pool, "dispatch", "take-back-after-the-check", fact, d.runner.engine)
	if !settled {
		settle()
	}
	d.write(t, "finish the delivered catch-up", func(ctx context.Context, tx pgx.Tx) error {
		return d.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken)
	})
	if err := d.runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the rows that the take-back queued: %v", err)
	}

	architect := architectTopic(t, row.Issue)
	sent := d.publisher.published()
	if len(sent) == 0 {
		t.Fatal("the delivery published nothing, want the catch-up")
	}
	catchUp, isNotice := sent[0].payload.(record.Notice)
	if sent[0].topic != architect || !isNotice || catchUp.CatchUp == nil || !strings.Contains(catchUp.CatchUp.Decided, named) {
		t.Fatalf("the first publish = %s, want the catch-up to %s naming %q: the check read it as standing", publishesText(sent[:1]), architect, named)
	}
	if !takenBack() {
		t.Errorf("the daemon's record does not hold %q as taken back", named)
	}
	if left := keptDecisions(t, d.pool, d.records, row.Issue); len(left) != 0 {
		t.Errorf("kept after the take-back = %+v, want nothing", left)
	}
	toldTimes := 0
	for _, published := range sent[1:] {
		text, _ := published.payload.(string)
		if published.topic == architect && strings.Contains(text, told) && strings.Contains(text, "no longer stands") {
			toldTimes++
		}
	}
	if toldTimes != 1 {
		t.Errorf("after the catch-up the daemon published %s, want the architect told on %s once that %q no longer stands",
			publishesText(sent[1:]), architect, told)
	}
}

const (
	approvalRaceDecided = "dispatch://LEGION-1/ask/ask-named"
	approvalRaceSaid    = "A person approved version 7 of the primary document"
)

type approvalCatchUp struct {
	d        *catchUpDelivery
	row      record.OutboxRow
	queued   record.Notice
	takeBack intake.Fact
	approval record.KeptApproval
}

// approvalCatchUpBeforeTakeBack leases a catch-up of takeBackRoot that names a kept decision and the approval a
// person gave at a known moment, with the fact of that person's take-back of the answer that gave it.
func approvalCatchUpBeforeTakeBack(t *testing.T) approvalCatchUp {
	t.Helper()
	approval := record.KeptApproval{Step: record.DesignStepSpec, Artifact: "artifact-spec", Approved: 7, Latest: 8}
	givenAt := time.Date(2026, 12, 30, 9, 0, 0, 123456000, time.UTC)
	d := newCatchUpDelivery(t)
	d.write(t, "keep the approval a person gave at a known moment", func(ctx context.Context, tx pgx.Tx) error {
		if err := d.records.PutGate(ctx, tx, record.DesignGate{Issue: takeBackRoot, Step: record.DesignStepSpec, ArtifactID: approval.Artifact,
			LatestVersion: 8, ApprovedVersion: new(7), ApprovedMark: record.EventMark{Seq: 7, At: givenAt}}); err != nil {
			return err
		}
		return d.records.KeepReadmittedApproval(ctx, tx, takeBackRoot, approval)
	})
	keepDecision(t, d.pool, d.records, takeBackRoot, approvalRaceDecided, time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC))
	keptCatchUp(t, d.pool, d.records, takeBackRoot, 1, d.now)
	row, queued := leaseCatchUp(t, d.pool, d.records, takeBackRoot, d.now)
	takeBack := intake.DispatchAskOpened{Key: takeBackRoot, Ask: "ask-spec", Kind: record.AskApproval, Artifact: approval.Artifact,
		Mark: record.EventMark{Seq: 30, At: givenAt.Add(time.Hour)}, WithdrawnAnswerAt: &givenAt}
	return approvalCatchUp{d: d, row: row, queued: queued, takeBack: takeBack, approval: approval}
}

func (a approvalCatchUp) withdrawn(t *testing.T) bool {
	t.Helper()
	taken, err := store.ReadOnly(t.Context(), a.d.pool, "read whether the approval was taken back", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return a.d.records.KeptApprovalWithdrawn(ctx, tx, takeBackRoot, a.approval)
	})
	if err != nil {
		t.Fatalf("read whether the approval of version %d was taken back: %v", a.approval.Approved, err)
	}
	return taken
}

func keptMarkOf(t *testing.T, notice record.Notice, ref string) record.DecisionMark {
	t.Helper()
	if notice.NamesKept() {
		for _, mark := range notice.CatchUp.Kept.Decisions {
			if mark.Ref == ref {
				return mark
			}
		}
	}
	t.Fatalf("the catch-up %+v names no kept decision %s", notice.CatchUp, ref)
	return record.DecisionMark{}
}

func publishesText(sent []outboxPublish) string {
	lines := make([]string, 0, len(sent))
	for _, published := range sent {
		text := fmt.Sprintf("%v", published.payload)
		if notice, isNotice := published.payload.(record.Notice); isNotice && notice.CatchUp != nil {
			text = "catch-up naming " + notice.CatchUp.Decided
		}
		lines = append(lines, fmt.Sprintf("[%s: %s]", published.topic, text))
	}
	if len(lines) == 0 {
		return "nothing"
	}
	return strings.Join(lines, " ")
}
