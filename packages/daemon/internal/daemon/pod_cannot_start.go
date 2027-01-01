package daemon

import (
	"cmp"
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

// The sources under which processed_events keeps the failures of an issue's pod that still count, and the
// notice that the project's controller got of them.
const (
	podStartFailedSource = "pod-start-failed"
	podFrozeSource       = "pod-froze"
	podCannotStartSource = "pod-cannot-start"
)

// podFreezesCountFor is how long a pod that stopped answering counts. Its agents are ready in the next pod,
// so a ready agent cannot end that count as it ends the count of failed starts.
const podFreezesCountFor = 24 * time.Hour

// podFailures hands what the runtime says of failed pods to the workflow, which is built after it.
type podFailures struct {
	workflow atomic.Pointer[workflowRuntime]
}

func (p *podFailures) failed(f runtime.PodFailure) {
	w := p.workflow.Load()
	if w == nil {
		return
	}
	life := w.life
	if life == nil {
		life = context.Background()
	}
	go func() {
		retryUntilApplied(pg.Worker(life, pg.ClassSupervise), w.log, alertRetryFirst, alertRetryMost, "record the failure of an issue's pod",
			func(ctx context.Context) error {
				return store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error { return w.recordPodFailure(ctx, tx, f) })
			})
		w.wakeOutbox(f.Issue, record.OutboxKindControllerNotice)
	}()
}

// recordPodFailure counts a failure of an issue's pod and tells the project's controller at the limit,
// because no agent of the issue can act then. The next notice of the issue needs an agent of the issue that
// was ready after this one. A failure of one agent in a pod that runs never comes here.
func (w *workflowRuntime) recordPodFailure(ctx context.Context, tx pgx.Tx, f runtime.PodFailure) error {
	limit := w.limits.LaunchFailures
	if f.Issue == "" || limit <= 0 {
		return nil
	}
	var ready *time.Time
	if err := tx.QueryRow(ctx, `select max(last_ready) from claims where issue = $1`, f.Issue).Scan(&ready); err != nil {
		return fmt.Errorf("read when an agent of %s was last ready: %w", f.Issue, err)
	}
	var lastReady time.Time
	if ready != nil {
		lastReady = *ready
	}
	source, of, key, since := podStartFailedSource, f.Issue+"/"+string(f.Claim)+"/", f.At.UTC().Format(time.RFC3339Nano), lastReady
	what := "starts of the pod failed in a row"
	if f.Frozen {
		source, of, key, since = podFrozeSource, f.Issue+"/", f.PodUID, f.At.Add(-podFreezesCountFor)
		what = "pods of the issue did not answer within a day, so the daemon ended them"
	}
	if _, err := tx.Exec(ctx, `delete from processed_events where source = $1 and starts_with(event_id, $2) and processed_at <= $3`, source, of, since); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into processed_events (source, event_id, processed_at) values ($1, $2, $3) on conflict do nothing`, source, of+key, f.At); err != nil {
		return err
	}
	var count int
	if err := tx.QueryRow(ctx, `select count(*) from processed_events where source = $1 and starts_with(event_id, $2)`, source, of).Scan(&count); err != nil || count < limit {
		return err
	}
	if _, err := tx.Exec(ctx, `delete from processed_events where source = $1 and starts_with(event_id, $2)`, source, of); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `insert into processed_events (source, event_id, processed_at) values ($1, $2, $3)
		on conflict (source, event_id) do update set processed_at = excluded.processed_at where processed_events.processed_at < $4`,
		podCannotStartSource, f.Issue, f.At, lastReady)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	slot, _ := f.Claim.Slot()
	row, err := record.NewOutboxRow(f.Issue, record.ControllerNotice{Kind: "worker-died", Role: claim.Role(slot), Reason: fmt.Sprintf(
		"The pod of %s cannot start: %d %s. Pod: %s, UID %s. Node: %s. The last error: %s\n\n"+
			"You may delete that pod, retire the node, and tell the people of the issue. You need no order for it. "+
			"Look first: a pod with another UID is a later one, and a delete ends every agent in the pod. "+
			"The daemon sends no second notice for this issue until one of its agents was ready again.",
		f.Issue, count, what, f.Pod, cmp.Or(f.PodUID, "none"), cmp.Or(f.Node, "none"), storetext.FarSideError(f.Cause))}, w.clockNow())
	if err != nil {
		return err
	}
	return w.records.Enqueue(ctx, tx, row)
}
