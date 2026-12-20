package daemon

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A core_point row this build cannot read holds the core-point lane of its issue as any unreadable
// row holds its lane: it and the point queued behind it stay unrun with every column kept, the
// runner logs it once and counts it under its kind, and the core-point lane of another issue still
// delivers its point to the core and finishes its row.
func TestAnUnreadableCorePointHoldsItsCorePointLane(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	clock := microClock()
	now := clock.Now()
	point := func(issue string, id int64) record.CorePoint {
		return record.CorePoint{Core: "workflow", Project: "LEGION", ID: id, Due: now.UnixMilli(), Point: "work",
			Obligation: record.ObligationRef{Kind: "step", Subject: issue + "/default/2/implementer/1", Episode: 1}}
	}
	const held, other = "LEGION-31", "LEGION-32"
	unread := plantOutboxRow(t, pool, held, record.OutboxKindCorePoint, record.LaneCorePoint,
		payloadWith(t, point(held, 2), map[string]any{"probeKey": 1, "crit": []string{"probeKey"}}), now)
	behind := plantOutboxRow(t, pool, held, record.OutboxKindCorePoint, record.LaneCorePoint, payloadWith(t, point(held, 3), nil), now)
	plantOutboxRow(t, pool, other, record.OutboxKindCorePoint, record.LaneCorePoint, payloadWith(t, point(other, 4), nil), now)
	kept := map[int64]keptColumns{}
	for _, id := range []int64{unread, behind} {
		columns, ok := keptColumnsOf(t, pool, id)
		if !ok {
			t.Fatalf("planted row %d is not in the outbox", id)
		}
		kept[id] = columns
	}

	var mu sync.Mutex
	delivered := map[string][]int64{}
	var logs syncBuffer
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: record.NewStore(), dispatch: &postingDispatch{},
		log: slog.New(slog.NewJSONHandler(&logs, nil)), coreNow: clock.Now,
		corePoint: func(_ context.Context, issue string, p record.CorePoint) error {
			mu.Lock()
			defer mu.Unlock()
			delivered[issue] = append(delivered[issue], p.ID)
			return nil
		}}
	runLanes(t, runner, clock)
	deliveredTo := func(issue string) []int64 {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(delivered[issue])
	}
	testwait.Eventually(t, "the other issue's point was delivered, its row left the outbox, and every lane exited", func() bool {
		return len(deliveredTo(other)) == 1 && outboxRowsOf(t, pool, other) == 0 && liveLanes(runner) == 0
	})
	fireSweep(t, clock)
	testwait.Eventually(t, "every lane the sweep woke exited", func() bool { return liveLanes(runner) == 0 })

	if got := deliveredTo(held); len(got) != 0 {
		t.Errorf("points %v of %s were delivered, want none: its core-point lane is held by row %d", got, held, unread)
	}
	if got := deliveredTo(other); !slices.Equal(got, []int64{4}) {
		t.Errorf("points delivered to %s = %v, want [4]", other, got)
	}
	for id, before := range kept {
		got, ok := keptColumnsOf(t, pool, id)
		if !ok || got.Attempts != before.Attempts || !got.NextAt.Equal(before.NextAt) || got.LastError != before.LastError ||
			got.LeaseToken != before.LeaseToken || (got.LeaseUntil == nil) != (before.LeaseUntil == nil) || got.Payload != before.Payload {
			t.Errorf("row %d = %+v (in the outbox %t), want it kept as %+v", id, got, ok, before)
		}
	}
	logged := map[int64]int{}
	for _, line := range loggedLines(t, logs.String(), outboxUnreadableLine) {
		if id, ok := line["row"].(float64); ok {
			logged[int64(id)]++
			if int64(id) == unread && (line["kind"] != string(record.OutboxKindCorePoint) || line["lane"] != string(record.LaneCorePoint) ||
				line["why"] != string(record.UnreadableCrit)) {
				t.Errorf("the line of row %d = %v, want kind core_point, lane core_point and why crit", unread, line)
			}
		}
	}
	if logged[unread] != 1 || logged[behind] != 0 {
		t.Errorf("rows logged = %v, want row %d once and row %d not at all", logged, unread, behind)
	}
	if got, want := runner.UnreadableRows(), map[string]int{string(record.OutboxKindCorePoint): 1}; !maps.Equal(got, want) {
		t.Errorf("UnreadableRows = %v, want %v", got, want)
	}
}
