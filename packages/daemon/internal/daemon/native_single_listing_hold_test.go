package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type heldChildPlans struct {
	*heldChildSnapshots
}

func (*heldChildPlans) PutTaskPlan(context.Context, string, string, dispatch.TaskPlanWrite) (dispatch.WorkflowPlan, error) {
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
		{name: "the holding notice at 6, then the person's todo at 7", log: []json.RawMessage{
			nativeStatusMove(writeChild, 5, person, "todo", map[string]any{"parent": writeRoot, "rank": "B", "labels": []string{}, "changed": []string{"title"}}),
			notice(6), todo(7),
		}, resumes: true},
		{name: "control: the person's todo at 6, then the holding notice at 7", log: []json.RawMessage{
			nativeStatusMove(writeChild, 5, person, "todo", map[string]any{"parent": writeRoot, "rank": "B", "labels": []string{}, "changed": []string{"title"}}),
			todo(6), notice(7),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newHeldChildRig(t, tc.log, 5, walked)
			r.w.bootStore = openOutboxStore(t, r.w.pool)
			plans := &heldChildPlans{heldChildSnapshots: r.snaps}
			r.queue.apply = func(ctx context.Context, snapshot dispatch.WorkflowSnapshot, _ intake.IssueHint) error {
				return r.w.applyTaskSnapshot(ctx, snapshot, plans, nil)
			}
			applied := observeListedProofTasks(t, r.queue, r.logs)
			r.held("after the walk", writeRoot, 0)
			r.listing(7)
			first, last := nativeLifecycleHint(writeChild, 6), intake.IssueHint{
				Issue: writeChild, Kind: intake.StopReachedEventType, Event: 1007, Revision: 7,
			}
			if tc.resumes {
				first, last = intake.IssueHint{Issue: writeChild, Kind: intake.StopReachedEventType, Event: 1006, Revision: 6},
					nativeLifecycleHint(writeChild, 7)
			}
			applied(first, last)
			if tc.resumes {
				r.resumed("after one listing at 7", 7)
				return
			}
			r.heldInRunOf(6, "after one listing at 7", writeRoot, 7)
		})
	}
}
