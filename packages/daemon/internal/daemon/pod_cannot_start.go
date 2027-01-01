package daemon

import (
	"cmp"
	"context"
	"errors"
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
	"github.com/sjawhar/legion/daemon/internal/supervise"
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

// failed records the failure. At an error nothing is recorded, and the runtime ends no frozen pod then.
func (p *podFailures) failed(ctx context.Context, f runtime.PodFailure) error {
	w := p.workflow.Load()
	if w == nil {
		return errors.New("the daemon has not read its issues yet")
	}
	if err := store.Transact(pg.Worker(ctx, pg.ClassSupervise), w.pool, func(ctx context.Context, tx pgx.Tx) error { return w.recordPodFailure(ctx, tx, f) }); err != nil {
		return err
	}
	w.wakeOutbox(f.Issue, record.OutboxKindControllerNotice)
	return nil
}

// recordPodFailure counts a failure of an issue's pod and tells the project's controller at the limit,
// because no agent of the issue can act then. The next notice of the issue needs an agent of the issue that
// was ready after this one, and counts only later failures. A failure of one agent in a pod that runs never
// comes here.
func (w *workflowRuntime) recordPodFailure(ctx context.Context, tx pgx.Tx, f runtime.PodFailure) error {
	limit := w.limits.LaunchFailures
	if f.Issue == "" || limit <= 0 {
		return nil
	}
	var ready, told *time.Time
	if err := tx.QueryRow(ctx, `select (select max(last_ready) from claims where issue = $1),
		(select processed_at from processed_events where source = $2 and event_id = $1)`, f.Issue, podCannotStartSource).Scan(&ready, &told); err != nil {
		return fmt.Errorf("read when an agent of %s was last ready: %w", f.Issue, err)
	}
	var lastReady, lastTold time.Time
	if ready != nil {
		lastReady = *ready
	}
	if told != nil {
		lastTold = *told
	}
	since := lastReady
	if lastTold.After(since) {
		since = lastTold
	}
	source, of, key := podStartFailedSource, f.Issue+"/"+string(f.Claim)+"/", f.At.UTC().Format(time.RFC3339Nano)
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
	if err := tx.QueryRow(ctx, `select count(*) from processed_events where source = $1 and starts_with(event_id, $2) and processed_at > $3`,
		source, of, lastTold).Scan(&count); err != nil || count < limit {
		return err
	}
	slot, _ := f.Claim.Slot()
	_, err := w.tellControllerCannotStart(ctx, tx, f.Issue, f.At, lastReady, claim.Role(slot), fmt.Sprintf(
		"The pod of %s cannot start: %d %s. Pod: %s, UID %s. Node: %s. The last error: %s\n\n"+
			"You may delete that pod, retire the node, and tell the people of the issue. You need no order for it. "+
			"Look first: a pod with another UID is a later one, and a delete ends every agent in the pod. "+
			"The daemon sends no second notice for this issue until one of its agents was ready again.",
		f.Issue, count, what, f.Pod, cmp.Or(f.PodUID, "none"), cmp.Or(f.Node, "none"), storetext.FarSideError(f.Cause)))
	return err
}

// tellRootArchitectCannotStart tells the project's controller of a root issue's architect whose starts fail,
// because no architect above it can hear of it.
func (w *workflowRuntime) tellRootArchitectCannotStart(ctx context.Context, tx pgx.Tx, c supervise.Claim) (bool, error) {
	return w.tellControllerCannotStart(ctx, tx, c.Issue, w.clockNow(), c.LastReady, c.Role, fmt.Sprintf(
		"The architect of %s cannot start: its last %d starts failed. No other architect hears of it. The last error: %s\n\n"+
			"The daemon goes on trying. Find the cause, and tell the people of the issue. You need no order for it. "+
			"Other agents of the issue can work in the same pod. "+
			"The daemon sends no second notice for this issue until its architect was ready again.",
		c.Issue, c.Budgets.LaunchFailures, storetext.FarSideError(cmp.Or(c.LastStartFailure, c.LastDeathCause, "none"))))
}

// tellControllerCannotStart queues the notice unless the controller got one of this issue after ready.
func (w *workflowRuntime) tellControllerCannotStart(ctx context.Context, tx pgx.Tx, issue string, at, ready time.Time, role claim.Role, reason string) (bool, error) {
	tag, err := tx.Exec(ctx, `insert into processed_events (source, event_id, processed_at) values ($1, $2, $3)
		on conflict (source, event_id) do update set processed_at = excluded.processed_at where processed_events.processed_at < $4`,
		podCannotStartSource, issue, at, ready)
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	row, err := record.NewOutboxRow(issue, record.ControllerNotice{Kind: "worker-died", Role: role, Reason: reason}, w.clockNow())
	if err != nil {
		return false, err
	}
	return true, w.records.Enqueue(ctx, tx, row)
}
