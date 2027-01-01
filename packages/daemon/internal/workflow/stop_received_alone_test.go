package workflow

import (
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestAnActiveRecipientAppliesOnlyItsOwnStopNotice(t *testing.T) {
	t.Parallel()
	began := time.Date(2026, 9, 22, 0, 0, 0, 0, time.UTC)
	t.Run("a member of the recipient's tree", func(t *testing.T) {
		t.Parallel()
		r := newReplayRig(t)
		seedWorkingClaim(t, r.pool, xprojRoot, xprojRoot)
		run := seedOpenFlowRun(t, r.pool, replayMember, began)
		r.mustDeliverTo(xprojRoot, replaySource, 3)
		r.leftByItsNotice(xprojRoot)
		r.keepsItsRun("after the notice of its ancestor "+xprojRoot, replayMember, run)
		r.takesItsOwnNoticeOnce(replayMember, run)
	})
	t.Run("a root beneath the recipient", func(t *testing.T) {
		t.Parallel()
		r := newBeneathRig(t, true)
		run := seedOpenFlowRun(t, r.pool, beneathRoot, began)
		r.mustDeliverTo(beneathRecipient, replaySource, 3)
		r.leftByItsNotice(beneathRecipient)
		r.keepsItsRun("after the notice of its ancestor "+beneathRecipient, beneathRoot, run)
		r.takesItsOwnNoticeOnce(beneathRoot, run)
	})
}

func (r *replayRig) leftByItsNotice(key string) {
	r.t.Helper()
	if got := issueRecord(r.t, r.pool, key); got.StoppedBy != replaySource || got.Phase == phase.Implementing {
		r.t.Fatalf("%s after its own notice stands at %s, stopped by %q; want it out of its run, stopped by %s",
			key, got.Phase, got.StoppedBy, replaySource)
	}
}

func (r *replayRig) keepsItsRun(when, key string, run int64) {
	r.t.Helper()
	if got := issueRecord(r.t, r.pool, key); got.StoppedBy != "" || got.Phase != phase.Implementing {
		r.t.Fatalf("%s %s stands at %s, stopped by %q; want it in its own run, held by no stop", key, when, got.Phase, got.StoppedBy)
	}
	if open := openFlowRunsOf(r.t, r.pool, key); len(open) != 1 || open[0].id != run {
		r.t.Fatalf("%s %s has open flow runs %+v; want its run %d open", key, when, open, run)
	}
	if rows := outboxRowsOf(r.t, r.pool, key); rows != 0 {
		r.t.Fatalf("%s %s has %d queued outbox rows; want no session end, release or suspension of its claim", key, when, rows)
	}
	if seen := r.stopsSeenOf(key); len(seen) != 0 {
		r.t.Fatalf("%s %s holds stop receipts %v; want none", key, when, seen)
	}
}

func (r *replayRig) takesItsOwnNoticeOnce(key string, run int64) {
	r.t.Helper()
	r.mustDeliverTo(key, replaySource, 3)
	r.leftByItsNotice(key)
	if ended := flowRunOf(r.t, r.pool, key, run); ended.endedAt == nil {
		r.t.Fatalf("%s after its own notice keeps its run %d open; want it ended", key, run)
	}
	ends := r.ends(key)
	if ends == 0 {
		r.t.Fatalf("%s after its own notice has no session end queued; want its claim's session ended", key)
	}
	r.appliedOnce("after its own notice", key, ends)
	r.mustDeliverTo(key, replaySource, 3)
	r.leftByItsNotice(key)
	r.appliedOnce("after its own notice again", key, ends)
}

func (r *replayRig) appliedOnce(when, key string, ends int) {
	r.t.Helper()
	line := fmt.Sprintf("msg=\"workflow: a stop reached an issue\" issue=%s by=%s", key, replaySource)
	if n := strings.Count(r.logged.String(), line); n != 1 {
		r.t.Fatalf("the stop of %s by %s applied %d times %s, want once", key, replaySource, n, when)
	}
	if want := map[string]int64{replaySource: 3}; !maps.Equal(r.stopsSeenOf(key), want) {
		r.t.Fatalf("the stop receipts of %s %s = %v, want %v", key, when, r.stopsSeenOf(key), want)
	}
	if n := r.ends(key); n != ends {
		r.t.Fatalf("%s %s has %d session ends, want %d", key, when, n, ends)
	}
}

func (r *replayRig) stopsSeenOf(key string) map[string]int64 {
	r.t.Helper()
	var stops map[string]record.StopSeen
	seedRecord(r.t, r.pool, func(tx pgx.Tx) error {
		var err error
		stops, err = record.NewStore().StopsSeen(r.t.Context(), tx, key)
		return err
	})
	seen := make(map[string]int64, len(stops))
	for by, stop := range stops {
		seen[by] = stop.BySeq
	}
	return seen
}
