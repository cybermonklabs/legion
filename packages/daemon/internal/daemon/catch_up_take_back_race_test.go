package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const (
	firstArchitectSession = "ses-architect-first"
	nextArchitectSession  = "ses-architect-next"
)

// A person takes an answer back after the check of the catch-up that names it and before its send: the
// check reads the answer as standing, the daemon records the take-back, and the catch-up goes out naming
// the answer, since a sent notice cannot be recalled. The architect's role then passes to another session.
// The session that received the catch-up hears of the take-back from the daemon, after that catch-up:
// Dispatch tells a take-back to the sessions that it told the answer, and here the daemon, not Dispatch,
// told that session the answer. The daemon's record holds the answer taken back, and the catch-up that an
// unread end of the first one brings names it no more.
func TestATakeBackBetweenACatchUpsCheckAndItsSendReachesTheArchitectAfterTheCatchUp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d, fact := queuedCatchUpBeforeTakeBack(t, "")
	d.architectHolds(t, firstArchitectSession)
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
	d.architectHolds(t, nextArchitectSession)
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
	formerHolderToldOnce(t, d, takenBackRef)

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
// version. The architect's role then passes to another session. The session that received the catch-up
// hears from the daemon that the approval no longer stands, the daemon's record holds it taken back, and the
// catch-up that an unread end of the first one brings does not say it again.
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
	d.architectHolds(t, firstArchitectSession)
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
	d.architectHolds(t, nextArchitectSession)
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
	formerHolderToldOnce(t, d, "approved version 7")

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
// comes after the check that tells the architect what the catch-up named and no longer stands. The architect's
// role passes to another session before the take-back. The session that received the answer is told all the
// same, once, and the session that holds the role now is told nothing; the daemon's record holds the answer
// taken back.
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
// check and after the architect's role passed to another session, reaches the session that the catch-up told
// the approval to.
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

// The architect's role is vacant when a person takes back an answer that a told catch-up named. The session that
// received the catch-up is told all the same: the message goes to that session, not to the role.
func TestATakeBackReachesTheArchitectThatReceivedTheCatchUpWhileItsRoleIsVacant(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	d, fact := queuedCatchUpBeforeTakeBack(t, "")
	d.publisher.vacancy = true
	d.architectHolds(t, firstArchitectSession)
	row, queued := leaseCatchUp(t, d.pool, d.records, takeBackRoot, d.now)
	if err := d.runner.notice(ctx, row, queued); err != nil {
		t.Fatalf("deliver the catch-up: %v", err)
	}
	d.write(t, "finish the delivered catch-up", func(ctx context.Context, tx pgx.Tx) error {
		return d.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken)
	})
	d.publisher.free(architectRole(t))
	applyFact(t, d.pool, "dispatch", "take-back-while-the-role-is-vacant", fact, d.runner.engine)
	if err := d.runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the rows that the take-back queued: %v", err)
	}
	formerHolderToldOnce(t, d, takenBackRef)
}

// The daemon stops after the catch-up reached the architect and before it recorded the telling. While it is down a
// person takes back an answer that the catch-up named, and the architect's role passes to another session. The
// daemon that starts again remembers nothing of the send, and still tells the session that received the catch-up
// that the answer no longer stands; the listener delivers no second copy of the catch-up.
func TestATakeBackReachesTheArchitectAfterTheDaemonStopsBetweenTheCatchUpsSendAndItsToldMark(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	d, fact := queuedCatchUpBeforeTakeBack(t, "")
	d.publisher.copies = map[string]string{}
	d.architectHolds(t, firstArchitectSession)
	stopped := errors.New("the daemon stopped before it recorded the telling")
	row, queued := leaseCatchUp(t, d.pool, d.records, takeBackRoot, d.now)
	if err := d.restarted(&toldMarkFails{Store: d.records, err: stopped}).notice(ctx, row, queued); !errors.Is(err, stopped) {
		t.Fatalf("the delivery before the stop = %v, want it stopped before the told mark", err)
	}
	if sent := d.publisher.published(); len(sent) != 1 {
		t.Fatalf("the delivery before the stop published %s, want the one catch-up", publishesText(sent))
	}
	d.architectHolds(t, nextArchitectSession)
	applyFact(t, d.pool, "dispatch", "take-back-while-the-daemon-is-down", fact, d.runner.engine)
	d.write(t, "let the lease of the daemon that stopped lapse", func(ctx context.Context, tx pgx.Tx) error {
		return d.records.RetryOutbox(ctx, tx, row.ID, row.LeaseToken, d.now, stopped.Error(), nil)
	})

	restarted := d.restarted(d.records)
	row, queued = leaseCatchUp(t, d.pool, d.records, takeBackRoot, d.now)
	if err := restarted.notice(ctx, row, queued); err != nil {
		t.Fatalf("deliver the catch-up after the start: %v", err)
	}
	if err := store.Transact(ctx, d.pool, func(ctx context.Context, tx pgx.Tx) error {
		return d.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken)
	}); err != nil && !errors.Is(err, record.ErrOutboxLeaseLost) {
		t.Fatalf("finish the delivered catch-up: %v", err)
	}
	if err := restarted.RunOnce(ctx); err != nil {
		t.Fatalf("run the rows that the delivery queued: %v", err)
	}
	formerHolderToldOnce(t, d, takenBackRef)
	if sent := d.publisher.published(); len(sent) != 1 {
		t.Errorf("the listener delivered %s, want the one catch-up: the start repeats it under its key", publishesText(sent))
	}
}

func TestAnUnsentPinnedCatchUpReportsTheOpenGateWithoutItsWithdrawnApproval(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		withdraw bool
		approved int
	}{
		{name: "standing approval", approved: 3},
		{name: "withdrawn approval", withdraw: true, approved: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			d, given, restored := catchUpWithGateApproval(t)
			d.architectHolds(t, nextArchitectSession)
			keptCatchUp(t, d.pool, d.records, takeBackRoot, 1, d.now)
			row, queued := leaseCatchUp(t, d.pool, d.records, takeBackRoot, d.now)

			allow := refuseKeptKeys(t, d.pool)
			err := d.runner.notice(ctx, row, queued)
			allow()
			if sent := d.publisher.published(); err == nil || !strings.Contains(err.Error(), "the test refuses to keep this key") || len(sent) != 0 {
				t.Fatalf("first attempt returned %v and delivered %s, want the key write to fail before any publication", err, publishesText(sent))
			}
			d.write(t, "make the unsent catch-up due again", func(ctx context.Context, tx pgx.Tx) error {
				return d.records.RetryOutbox(ctx, tx, row.ID, row.LeaseToken, d.now, err.Error(), nil)
			})
			var pinned string
			if err := d.pool.QueryRow(ctx, `select first_publish->>'payload' from outbox where id = $1`, row.ID).Scan(&pinned); err != nil {
				t.Fatalf("read the catch-up saved by the first attempt: %v", err)
			}
			var saved markedNotice
			if err := json.Unmarshal([]byte(pinned), &saved); err != nil {
				t.Fatalf("decode the saved catch-up: %v", err)
			}
			if queued.CatchUp.Kept != nil || saved.CatchUp == nil || saved.CatchUp.Kept != nil || len(saved.CatchUp.Gates) != 1 ||
				!saved.CatchUp.Gates[0].Open || saved.CatchUp.Gates[0].Approved != 3 {
				t.Fatalf("queued catch-up %+v, saved catch-up %+v, want the open gate's version 3 approval in the snapshot alone", queued.CatchUp, saved.CatchUp)
			}
			if tc.withdraw {
				takeBackCarriedApproval(t, d.pool, d.records, takeBackRoot, d.runner.engine, given, restored)
			}

			row, queued = leaseCatchUp(t, d.pool, d.records, takeBackRoot, d.now)
			restarted := d.restarted(d.records)
			if err := restarted.notice(ctx, row, queued); err != nil {
				t.Fatalf("retry the unsent catch-up: %v", err)
			}
			if len(d.publisher.published()) == 0 {
				row, queued = leaseCatchUp(t, d.pool, d.records, takeBackRoot, d.now)
				if err := restarted.notice(ctx, row, queued); err != nil {
					t.Fatalf("deliver the replacement catch-up: %v", err)
				}
			}
			sent := d.publisher.published()
			if len(sent) != 1 || sent[0].topic != architectTopic(t, takeBackRoot) {
				t.Fatalf("the listener delivered %s, want one catch-up to the root architect", publishesText(sent))
			}
			notice, ok := sent[0].payload.(record.Notice)
			if !ok || notice.CatchUp == nil || len(notice.CatchUp.Gates) != 1 {
				t.Fatalf("the architect received %+v, want a catch-up with the spec gate", sent[0].payload)
			}
			gate := notice.CatchUp.Gates[0]
			if gate.Step != record.DesignStepSpec || gate.Artifact != carriedApprovalDocument || gate.Version != 3 || !gate.Open || gate.Approved != tc.approved {
				t.Errorf("the architect received gate %+v, want the spec open at version 3 with approved version %d", gate, tc.approved)
			}
		})
	}
}

func TestAGateOnlyCatchUpWithdrawalCorrectsTheArchitectSessionThatReceivedIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	d, given, restored := catchUpWithGateApproval(t)
	d.architectHolds(t, firstArchitectSession)
	keptCatchUp(t, d.pool, d.records, takeBackRoot, 1, d.now)
	row, queued := leaseCatchUp(t, d.pool, d.records, takeBackRoot, d.now)
	if err := d.runner.notice(ctx, row, queued); err != nil {
		t.Fatalf("deliver the catch-up before the withdrawal: %v", err)
	}
	sent := d.publisher.published()
	if len(sent) != 1 || sent[0].topic != architectTopic(t, takeBackRoot) {
		t.Fatalf("the listener delivered %s, want one catch-up to the first architect", publishesText(sent))
	}
	notice, ok := sent[0].payload.(record.Notice)
	if !ok || notice.CatchUp == nil || notice.CatchUp.Kept != nil || len(notice.CatchUp.Gates) != 1 {
		t.Fatalf("the first architect received %+v, want a catch-up with the spec gate and no kept decision", sent[0].payload)
	}
	gate := notice.CatchUp.Gates[0]
	if gate.Artifact != carriedApprovalDocument || !gate.Open || gate.Approved != 3 {
		t.Fatalf("the first architect received gate %+v, want its standing approval of version 3", gate)
	}
	d.write(t, "finish the delivered catch-up", func(ctx context.Context, tx pgx.Tx) error {
		return d.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken)
	})

	d.architectHolds(t, nextArchitectSession)
	takeBackCarriedApproval(t, d.pool, d.records, takeBackRoot, d.runner.engine, given, restored)
	if err := d.restarted(d.records).RunOnce(ctx); err != nil {
		t.Fatalf("run the rows the take-back queued: %v", err)
	}
	formerHolderToldOnce(t, d, "approved version 3")
}

func catchUpWithGateApproval(t *testing.T) (*catchUpDelivery, record.EventMark, record.EventMark) {
	t.Helper()
	d := newCatchUpDelivery(t)
	given, restored := carryApprovalToRestoredVersion(t, d.pool, d.records, takeBackRoot, d.runner.engine)
	if _, err := d.pool.Exec(t.Context(), `delete from outbox where issue = $1 and kind = $2 and payload->>'kind' = 'design-approved'`,
		takeBackRoot, record.OutboxKindNotice); err != nil {
		t.Fatalf("clear the standalone approval notices from setup: %v", err)
	}
	return d, given, restored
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
	d.architectHolds(t, firstArchitectSession)
	if err := d.runner.deliverNotice(ctx, row, queued); err != nil {
		t.Fatalf("deliver the catch-up: %v", err)
	}
	d.architectHolds(t, nextArchitectSession)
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
	formerHolderToldOnce(t, d, told)
}

// architectHolds makes session the holder of takeBackRoot's architect role, as the listener answers it.
func (d *catchUpDelivery) architectHolds(t *testing.T, session string) {
	t.Helper()
	d.publisher.holds(architectRole(t), session)
}

func architectRole(t *testing.T) string {
	t.Helper()
	return string(mustClaimToken(t, takeBackRoot, claim.RoleArchitect))
}

// formerHolderToldOnce checks that the session that received the catch-up, firstArchitectSession, was sent once
// that told no longer stands, and that no other session, and no publish to the architect's role, said it.
func formerHolderToldOnce(t *testing.T, d *catchUpDelivery, told string) {
	t.Helper()
	var former int
	var others []string
	for _, message := range d.publisher.sent() {
		if !strings.Contains(message.Text, told) || !strings.Contains(message.Text, "no longer stands") {
			continue
		}
		if message.Target == firstArchitectSession {
			former++
			continue
		}
		others = append(others, message.Target)
	}
	architect := architectTopic(t, takeBackRoot)
	var published []outboxPublish
	for _, sent := range d.publisher.published() {
		if text, _ := sent.payload.(string); sent.topic == architect && strings.Contains(text, "no longer stands") {
			published = append(published, sent)
		}
	}
	if former != 1 || len(others) != 0 || len(published) != 0 {
		t.Errorf("the session that received the catch-up, %s, was told %d times that %q no longer stands, other sessions %v, "+
			"and the architect's role was published %s; want %s told once and nothing else",
			firstArchitectSession, former, told, others, publishesText(published), firstArchitectSession)
	}
}

// restarted answers an outbox over d's store and listener with none of the memory of d's runner, as a daemon that
// started again, reading and writing through records.
func (d *catchUpDelivery) restarted(records record.Store) *outbox {
	r := d.runner
	return &outbox{log: r.log, pool: r.pool, dispatchProject: r.dispatchProject, records: records, notices: r.notices,
		reportSender: r.reportSender, supervisor: r.supervisor, project: r.project, gatedSteps: r.gatedSteps, now: r.now,
		engine: r.engine, owedDelivered: r.owedDelivered, corePoint: r.corePoint, coreNow: r.coreNow}
}

// toldMarkFails is a store whose first told mark fails with err, as for a daemon that stops before it writes it.
type toldMarkFails struct {
	record.Store
	err    error
	failed atomic.Bool
}

func (s *toldMarkFails) MarkProcessed(ctx context.Context, tx pgx.Tx, source, eventID string) (bool, error) {
	if source == record.KeptToldSource && s.failed.CompareAndSwap(false, true) {
		return false, s.err
	}
	return s.Store.MarkProcessed(ctx, tx, source, eventID)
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
	named := approval
	named.AnswerAt = givenAt
	if kept := queued.CatchUp.Kept; kept == nil || kept.KeptApproval != named {
		t.Fatalf("the queued catch-up keeps %+v, want the approval with the answer that gave it, %+v", kept, named)
	}
	return approvalCatchUp{d: d, row: row, queued: queued, takeBack: takeBack, approval: named}
}

func (a approvalCatchUp) withdrawn(t *testing.T) bool {
	t.Helper()
	taken, err := store.ReadOnly(t.Context(), a.d.pool, "read whether the approval was taken back", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return a.d.records.KeptApprovalWithdrawn(ctx, tx, a.approval)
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

// withoutAnswer answers approval without the answer that gave it, for a check of its version pair alone.
func withoutAnswer(approval record.KeptApproval) record.KeptApproval {
	approval.AnswerAt, approval.Ask, approval.ReviewIssue, approval.Reviewer = time.Time{}, "", "", ""
	return approval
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
