package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

func keepMoveBack(t *testing.T, c *endCase, run record.NoticeStep) {
	t.Helper()
	if err := store.Transact(c.ctx, c.pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := c.records.Issue(ctx, tx, c.key)
		if err != nil || issue == nil {
			return fmt.Errorf("read %s: %v", c.key, err)
		}
		if err := record.RememberSendBack(ctx, tx, *issue, "", claim.RoleMerger, phase.Merging, phase.Accepting, "backward"); err != nil {
			return err
		}
		return record.BindOwnerSendBack(ctx, tx, *issue, "", claim.RoleArchitect, run)
	}); err != nil {
		t.Fatalf("keep the move back and bind it to the owner-step's run: %v", err)
	}
}

func owesNotice(runner *outbox, id int64) bool {
	runner.owedMu.Lock()
	defer runner.owedMu.Unlock()
	_, owed := runner.owed[id]
	return owed
}

func endTelling(t *testing.T, c *endCase, id int64) {
	t.Helper()
	if err := store.Transact(c.ctx, c.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.EndNoticeSend(ctx, tx, id, c.clock.Now())
	}); err != nil {
		t.Fatalf("end the logical notice of row %d: %v", id, err)
	}
}

func setRootPhase(t *testing.T, c *endCase, at phase.Phase) {
	t.Helper()
	status := "in_progress"
	if at == phase.Admitted {
		status = "todo"
	}
	if _, err := c.pool.Exec(c.ctx, `update issues set phase = $2, status = $3 where key = $1`, c.key, string(at), status); err != nil {
		t.Fatalf("put %s at %s: %v", c.key, at, err)
	}
}

// The listener takes an owner-step of a run a move back was bound to, or a design-gate reminder,
// and the database refuses the record of its notice until it recovers, so the row's finish fails
// with it and the notice stays owed. Once the database recovers, the row ends some other way than
// that finish, and the end records the notice the listener took in its own transaction, as the
// finish does: the worker lane holds the owner-step's one notice and its send_back, or the
// reminder's one notice, and the outbox owes nothing for the row.
// The ends are the row's next run ending it locally (finishEndedNotice) on a run of the
// acceptance that ended meanwhile; the row's next run on a logical notice another telling ended,
// that one also after the project release held the row unleased (HoldOutbox), at the time the hold
// set, since the end leaves the row, whose kept first publish has an unknown answer, in place for
// its run at its own next evaluation, so the run goes on to its publish and records the notice
// this process owes instead (sentBefore), then finishes as a telling; a final answer, the
// listener's refusal of the message itself or the stream's (finishRefused); a retry that
// RetryOutbox refuses because another telling ended the logical notice, the notice recorded first
// in the retry's transaction, which then ends the row (settle's finishEndedNotice); and the
// reminder's next run once its root left admitted, which drops the row (dropDesignGateReminder).
// A notice left unrecorded by such an end is lost for good: the row, the one source that could
// record it again, is gone.
func TestEveryEndOfARowRecordsTheNoticeItOwes(t *testing.T) {
	t.Parallel()
	refused := fmt.Errorf("publish notice: listener returned 413 Request Entity Too Large: %w",
		notify.ErrMessageRefused{Status: 413, Message: "too large to publish whole: an envelope of 1114573 bytes against the server's max payload of 1048576 bytes"})
	stream := fmt.Errorf("publish notice: listener returned 409 Conflict: %w", notify.ErrStreamRefused{Message: streamRefusal})
	runAgain := func(t *testing.T, c *endCase, runner *outbox) {
		t.Helper()
		if err := runner.RunOnce(c.ctx); err != nil {
			t.Fatalf("run the owner-step again: %v", err)
		}
	}
	claimAgain := func(t *testing.T, c *endCase) record.OutboxRow {
		t.Helper()
		return claimDueOutboxRow(t, c.pool, c.records, c.clock.Now())
	}
	for _, tc := range []struct {
		name     string
		reminder bool
		end      func(t *testing.T, c *endCase, runner *outbox, id int64)
	}{
		{name: "a local end: the run the owner-step tells ended", end: func(t *testing.T, c *endCase, runner *outbox, _ int64) {
			seedAcceptanceRun(t, c.pool, c.key, "default", 1, c.architect, record.RunEnded, c.at.Add(-time.Hour))
			runAgain(t, c, runner)
		}},
		{name: "the owed notice recorded before the publish: another telling ended the logical notice", end: func(t *testing.T, c *endCase, runner *outbox, id int64) {
			endTelling(t, c, id)
			runAgain(t, c, runner)
		}},
		{name: "the owed notice recorded before the publish: another telling ended the logical notice while the release held the row", end: func(t *testing.T, c *endCase, runner *outbox, id int64) {
			runner.holdForRelease(c.ctx, claimAgain(t, c))
			endTelling(t, c, id)
			c.clock.advance(releaseHoldSpacing)
			runAgain(t, c, runner)
		}},
		{name: "a final answer: the listener refuses the message itself", end: func(t *testing.T, c *endCase, runner *outbox, _ int64) {
			runner.settle(c.ctx, claimAgain(t, c), refused)
		}},
		{name: "a final answer: the message bus stream refuses the message", end: func(t *testing.T, c *endCase, runner *outbox, _ int64) {
			row := claimAgain(t, c)
			runner.settle(c.ctx, row, runner.roleRefusalEndOf(classifyRoleRefusal(stream), "notice", "row", row.ID))
		}},
		{name: "a retry RetryOutbox refuses: another telling ended the logical notice", end: func(t *testing.T, c *endCase, runner *outbox, _ int64) {
			row := claimAgain(t, c)
			endTelling(t, c, row.ID)
			runner.settle(c.ctx, row, errors.New("publish notice: listener returned 503 Service Unavailable"))
		}},
		{name: "a design-gate reminder whose root left admitted", reminder: true, end: func(t *testing.T, c *endCase, runner *outbox, _ int64) {
			setRootPhase(t, c, phase.Planning)
			runAgain(t, c, runner)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, listener, runner := ownerStepCase(t)
			notice := ownerStepOf("default", 1, 0)
			if tc.reminder {
				setRootPhase(t, c, phase.Admitted)
				notice = record.Notice{Kind: record.DesignGateOverdueNotice, Role: claim.RoleArchitect, TreeGeneration: 1,
					Reason: "the design gate is overdue"}
			} else {
				keepMoveBack(t, c, *notice.OwnerStep)
			}
			heal := refuseWorkerNotices(t, c.pool, 0)
			id := enqueueNoticeRow(t, c.pool, c.records, c.key, notice, c.at.Add(-time.Minute))
			if err := runner.RunOnce(c.ctx); err != nil {
				t.Fatalf("run the owner-step: %v", err)
			}
			if rows := outboxRowsOfKind(t, c.pool, c.key, record.OutboxKindNotice); rows != 1 || !owesNotice(runner, id) {
				t.Fatalf("%d owner-step rows, notice owed %t, while the database refuses the notice; want the row kept and its notice owed",
					rows, owesNotice(runner, id))
			}
			heal()
			c.clock.advance(outboxLease + time.Second)
			tc.end(t, c, runner, id)
			sent := listener.envelopes()
			if len(sent) != 1 {
				t.Fatalf("the listener was sent %d publishes of the owner-step, want one", len(sent))
			}
			if rows := outboxRowsOfKind(t, c.pool, c.key, record.OutboxKindNotice); rows != 0 {
				t.Fatalf("%d owner-step rows left, want the row ended", rows)
			}
			want := []workerevent.Event{
				{Kind: workerevent.Notice, Issue: c.key, Role: string(claim.RoleArchitect), Notice: string(record.OwnerStepNotice),
					Reason: "owner decision required", TextSHA256: workerevent.TextDigest(sent[0].payload)},
				{Kind: workerevent.SendBack, Issue: c.key, Role: string(claim.RoleMerger), From: string(phase.Merging),
					To: string(phase.Accepting), Reason: "backward", TextSHA256: workerevent.TextDigest(sentReason(t, sent[0]))},
			}
			if tc.reminder {
				want = []workerevent.Event{
					{Kind: workerevent.Notice, Issue: c.key, Role: string(claim.RoleArchitect), Notice: string(record.DesignGateOverdueNotice),
						Reason: "design gate overdue", TextSHA256: workerevent.TextDigest(sent[0].payload)},
				}
			}
			if lane := workerLane(t, c.pool); !slices.Equal(lane, want) {
				t.Fatalf("worker lane = %+v, want %+v: the end of the row lost the notice the listener took", lane, want)
			}
			if owesNotice(runner, id) {
				t.Fatalf("the outbox still owes a notice for row %d after the row ended", id)
			}
		})
	}
}
