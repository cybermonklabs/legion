package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestASupersededRaisedCatchUpFinishesAtItsOriginalBoundWithoutRepublishing(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-1"
	d := newLapsingCatchUp(t)
	board := &postingDispatch{t: t}
	alerts := &pubsubStandin{}
	d.runner.dispatch, d.runner.alerts = board, alertRouteTo(t, d.logs, alerts)
	d.runner.engine = wakeEngine(d.records, nil, d.clock.Now)
	d.publisher.answer = notify.ErrNotDelivered{Reason: notify.ReasonReceiptTimeout}
	sent := d.clock.Now().UTC().Truncate(time.Millisecond)
	runNoticeRuntime(t, d.runner)
	if raised, err := d.runner.noticeRaised(t.Context(), d.row.ID); err != nil || !raised {
		t.Fatalf("original catch-up raised=%t, err=%v; want a first publish followed by Envoy's failure", raised, err)
	}
	if err := store.Transact(t.Context(), d.pool, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := d.records.Issue(ctx, tx, issue)
		if err != nil {
			return err
		}
		stored.Generation++
		return recordtest.WriteIssue(ctx, tx, d.records, *stored)
	}); err != nil {
		t.Fatalf("move the root to a new generation: %v", err)
	}
	d.publisher.answer = nil
	d.clock.advance(2 * time.Minute)
	runNoticeRuntime(t, d.runner)
	if got := d.publisher.published(); len(got) != 0 || board.postsTo(issue) != 0 {
		t.Fatalf("superseded catch-up before its bound: publishes %+v, issue posts %d; want neither", got, board.postsTo(issue))
	}
	bound := sent.Add(noticeBound)
	var due time.Time
	if err := d.pool.QueryRow(t.Context(), `select next_at from outbox where id = $1`, d.row.ID).Scan(&due); err != nil {
		t.Fatalf("read the original row's deadline: %v", err)
	}
	if !due.Equal(bound) {
		t.Errorf("the stale row's next attempt = %s, want its original bound %s instead of another failed publish attempt", due, bound)
	}

	d.clock.advance(bound.Sub(d.clock.Now()))
	if err := d.runner.runRow(t.Context(), d.row); err != nil {
		t.Fatalf("run the stale catch-up at its original bound: %v", err)
	}
	if left := outboxRows(t, d.pool); left != 1 || len(d.publisher.published()) != 0 || board.postsTo(issue) != 1 {
		t.Fatalf("at the bound: %d rows, %d accepted Envoy publishes, %d issue posts; want only the successor row, no publish, and one issue post",
			left, len(d.publisher.published()), board.postsTo(issue))
	}
	requireNoFallbackAlerts(t, alerts)
	if kept := keptDecisions(t, d.pool, d.records, issue); len(kept) != 1 || kept[0].Ref != lapsingAsk || kept[0].ClaimedBy == 0 || kept[0].ClaimedBy == d.row.ID {
		t.Fatalf("after the stale notice: kept %+v; want its original decision claimed by the automatically queued successor", kept)
	}

	runNoticeRuntime(t, d.runner)
	new := d.publisher.published()
	if len(new) != 1 || new[0].topic != architectTopic(t, issue) || !strings.Contains(new[0].payload.(record.Notice).CatchUp.Decided, lapsingAsk) {
		t.Fatalf("successor publications %+v; want a single catch-up for %s's architect holding %s", new, issue, lapsingAsk)
	}
	sessionsTakeDelivered(t, d.runner, new, d.clock.Now())
	if kept := keptDecisions(t, d.pool, d.records, issue); len(kept) != 0 || outboxRows(t, d.pool) != 0 {
		t.Fatalf("after the successor's real take: kept %+v, rows %d; want neither", kept, outboxRows(t, d.pool))
	}
	requireNoFallbackAlerts(t, alerts)
}
