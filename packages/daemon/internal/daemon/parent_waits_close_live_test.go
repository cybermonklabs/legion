//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type parentWaitsCloseLive struct {
	*parentWaitsLive
	holdReads       atomic.Bool
	holdDone        atomic.Bool
	controllerTicks chan time.Time
	closeBlocked    chan struct{}
	releaseClose    func()
	apply           func(context.Context, string, string, intake.Fact) (intake.Result, error)
	tune            func(*overrides)
	appliers        chan func(context.Context, string, string, intake.Fact) (intake.Result, error)
	ticks           int
}

type parentWaitsWork struct {
	phase         phase.Phase
	status        string
	generation    uint64
	slot          int
	admitted      int64
	entry         int64
	given         int64
	deliveryEntry int64
	confirmed     int64
	entryTask     string
	deliveryID    string
	task          string
	claimState    supervise.ClaimState
}

func (r *parentWaitsCloseLive) parentWork() parentWaitsWork {
	r.t.Helper()
	ctx := context.Background()
	var work parentWaitsWork
	work.slot = -1
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, r.key)
		if err != nil {
			return err
		}
		if issue == nil {
			return fmt.Errorf("no record of %s", r.key)
		}
		work.phase, work.status, work.generation = issue.Phase, issue.Status, issue.Generation
		runs, err := r.records.EntryRuns(ctx, tx, []string{r.key})
		if err != nil {
			return err
		}
		worker, _ := record.RoleEntryRun(runs, r.key, claim.RoleImplementer)
		work.entry, work.entryTask = worker.Entry.Entry, worker.Entry.Task
		slots, err := r.records.Slots(ctx, tx)
		if err != nil {
			return err
		}
		for _, slot := range slots {
			if slot.Issue == r.key {
				work.slot, work.admitted = slot.Index, slot.AdmittedAt.UnixMicro()
			}
		}
		return nil
	}); err != nil {
		r.t.Fatalf("read the parent's persisted work: %v", err)
	}
	worker, found, err := r.st.ReadClaim(ctx, r.imp.token)
	if err != nil || !found {
		r.t.Fatalf("read the parent's persisted implementer: found %t, %v", found, err)
	}
	work.given, work.claimState = worker.GivenEntry, worker.State
	return work
}

func (r *parentWaitsCloseLive) childAndMirror(key string) (*record.Issue, record.DispatchIssueRow) {
	r.t.Helper()
	var issue *record.Issue
	var mirror record.DispatchIssueRow
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if issue, err = r.records.Issue(ctx, tx, key); err != nil {
			return err
		}
		rows, err := r.records.DispatchIssuesOf(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		for _, row := range rows {
			if row.Key == key {
				mirror = row
			}
		}
		return nil
	}); err != nil {
		r.t.Fatalf("read %s and its mirror: %v", key, err)
	}
	return issue, mirror
}

func (r *parentWaitsCloseLive) tick(observed ...intake.IssueStatus) {
	r.t.Helper()
	r.ticks++
	id := fmt.Sprintf("%s-close-echo-tick-%d", r.cfg.Project, r.ticks)
	result, err := r.apply(context.Background(), "controller", id, intake.ControllerTick{Observed: observed})
	if err != nil || result.Refusal != nil {
		r.t.Fatalf("apply the real controller/admission pass %s: %+v, %v", id, result, err)
	}
	r.note("applied real controller/admission pass %s with %d Dispatch observations", id, len(observed))
}

func (r *parentWaitsCloseLive) noParentEffects(mark int64) {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select id, kind, payload from outbox_written
		where id > $1 and (issue = $2 or payload->>'issue' = $2) order by id`, mark, r.key)
	if err != nil {
		r.t.Fatalf("read the parent's durable effects: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var kind record.OutboxKind
		var payload json.RawMessage
		if err := rows.Scan(&id, &kind, &payload); err != nil {
			r.t.Fatalf("read a durable parent effect: %v", err)
		}
		forbidden := kind == record.OutboxKindPhaseEnded
		switch kind {
		case record.OutboxKindSupervise:
			var request record.SuperviseRequest
			if err := json.Unmarshal(payload, &request); err != nil {
				r.t.Fatal(err)
			}
			forbidden = request.Op == "retire_task" || request.Op == "issue_close" || request.Op == "tree_close" ||
				request.Op == "end_session" || request.Op == "step_stop" || request.Op == "start" && request.Role == claim.RoleImplementer
		case record.OutboxKindNotice:
			var notice record.Notice
			if err := json.Unmarshal(payload, &notice); err != nil {
				r.t.Fatal(err)
			}
			forbidden = notice.Kind == workflow.AwaitingChildrenNoticeKind
		case record.OutboxKindStateChange:
			var change record.StateChange
			if err := json.Unmarshal(payload, &change); err != nil {
				r.t.Fatal(err)
			}
			for _, field := range change.Changes {
				if field.Field == record.StateFieldPhase || field.Field == record.StateFieldSlot || field.Field == record.StateFieldWaitingOn {
					forbidden = true
				}
			}
		}
		if forbidden {
			r.t.Fatalf("the close interval queued parent transition or worker effect %d: %s %s", id, kind, payload)
		}
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read durable parent effects: %v", err)
	}
}
