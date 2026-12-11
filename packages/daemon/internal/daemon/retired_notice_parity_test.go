package daemon

import (
	"bytes"
	"context"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type retiredNoticeResult struct {
	queued    []string
	remaining int
	delivered int
	log       string
}

func retiredNoticeOutcome(t *testing.T, keep bool) retiredNoticeResult {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, true)
	st, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.store, sup.deps.Store = st, st
	sup.keepRetiredMachines = keep
	token := mustClaimToken(t, "LEGION-1", claim.RoleArchitect)
	if err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleArchitect, State: supervise.StateRetired, Session: "ses_arch"}); err != nil {
		t.Fatal(err)
	}
	_, release, found, err := sup.MachineOf(ctx, token)
	if err != nil || !found || release == nil {
		t.Fatalf("load architect: found=%t err=%v", found, err)
	}
	release()
	want := 0
	if keep {
		want = 1
	}
	if got := sup.count(); got != want {
		t.Fatalf("keep=%t: %d machines, want %d", keep, got, want)
	}
	var logged bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return a
	}}))
	publisher := &holderPublisher{}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	runner := &outbox{log: log, pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
		project: "legion", now: func() time.Time { return now }}
	notice := record.Notice{Kind: "phase-finished", Role: claim.RoleReviewer, Phase: phase.Reviewing, Summary: "approved the head"}
	report := laneReport{"evt-exception", "delivery_failed", architectTopic(t, "LEGION-1"), "phase-finished on LEGION-2", notice, "legion-outbox:78", "ses_arch"}
	if err := runner.rehold(ctx, report.envelope(t)); err != nil {
		t.Fatal(err)
	}
	queued := queuedNotices(t, pool)
	copied := notice
	copied.Resends, copied.ResendOf = 1, 78
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", copied, now))
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	_, delivered := publisher.snapshot()
	return retiredNoticeResult{queued: queued, remaining: outboxRows(t, pool), delivered: len(delivered), log: logged.String()}
}

func TestEvictedArchitectNoticesMatchRetained(t *testing.T) {
	t.Parallel()
	retained := retiredNoticeOutcome(t, true)
	evicted := retiredNoticeOutcome(t, false)
	if !reflect.DeepEqual(retained, evicted) {
		t.Fatalf("retained: %+v\nevicted: %+v", retained, evicted)
	}
	if len(evicted.queued) != 0 || evicted.remaining != 0 || evicted.delivered != 0 {
		t.Fatalf("the retired architect's notice was not ended undelivered: %+v", evicted)
	}
}
