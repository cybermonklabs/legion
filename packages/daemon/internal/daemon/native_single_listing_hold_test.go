package daemon

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

type heldChildPlans struct {
	*heldChildSnapshots
	puts atomic.Int64
}

func (p *heldChildPlans) PutTaskPlan(context.Context, string, string, dispatch.TaskPlanWrite) (dispatch.WorkflowPlan, error) {
	p.puts.Add(1)
	return dispatch.WorkflowPlan{}, nil
}

func TestASingleNativeListingAppliesAHoldingNoticeAndTheLaterTodo(t *testing.T) {
	t.Parallel()
	person := dispatch.Actor{Kind: "user", ID: "a-person"}
	todo := func(seq int64) json.RawMessage {
		return nativeStatusMove(writeChild, seq, person, "todo", map[string]any{"parent": writeRoot, "rank": "B", "labels": []string{}})
	}
	notice := func(seq int64) json.RawMessage {
		return issueEvent(writeChild, seq, intake.StopReachedEventType, person, map[string]any{"by": writeRoot, "by_seq": 8, "cause": "backlog"})
	}
	walked := func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if _, err := records.MarkStopped(ctx, tx, []string{writeChild}, writeRoot); err != nil {
			return err
		}
		_, err := records.ClaimStopSeen(ctx, tx, writeChild, writeRoot, 8, time.Now())
		return err
	}
	for _, tc := range []struct {
		name    string
		log     []json.RawMessage
		resumes bool
	}{
		{name: "the holding notice at 6, then the person's todo at 7", log: []json.RawMessage{notice(6), todo(7)}, resumes: true},
		{name: "control: the person's todo at 6, then the holding notice at 7", log: []json.RawMessage{todo(6), notice(7)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newHeldChildRig(t, tc.log, 5, walked)
			r.w.bootStore = openOutboxStore(t, r.w.pool)
			plans := &heldChildPlans{heldChildSnapshots: r.snaps}
			var applied atomic.Int64
			r.queue.apply = func(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
				applied.Add(1)
				return r.w.applyTaskSnapshot(ctx, snapshot, plans, nil)
			}
			r.held("after the walk", writeRoot, 0)
			r.listing(7)
			if applied.Load() == 0 {
				t.Fatalf("the listing of %s at 7 reached no snapshot apply; want the real queue and apply to drain", writeChild)
			}
			if tc.resumes {
				r.resumed("after one listing at 7", 7)
				return
			}
			r.held("after one listing at 7", writeRoot, 7)
		})
	}
}
