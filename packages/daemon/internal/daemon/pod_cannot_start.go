package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"sync"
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
// notice or warning that the daemon gave of them or of its root's architect (podTroubleTold).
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

	// recording lets each record count the ones before it.
	recording sync.Mutex
}

// failed records the failure. At an error a frozen pod is not recorded, and the runtime does not end it then,
// so its next look asks again. Nothing asks again about a failed start, so that one is tried until it is recorded.
func (p *podFailures) failed(ctx context.Context, f runtime.PodFailure) error {
	w := p.workflow.Load()
	if w == nil {
		return errors.New("the daemon has not read its issues yet")
	}
	recorded := func(ctx context.Context) error {
		p.recording.Lock()
		defer p.recording.Unlock()
		ctx, cancel := context.WithTimeout(ctx, readyReleaseTimeout)
		defer cancel()
		if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error { return w.recordPodFailure(ctx, tx, f) }); err != nil {
			return err
		}
		w.wakeOutbox(f.Issue, record.OutboxKindNotice)
		return nil
	}
	if f.Frozen {
		return recorded(pg.Worker(ctx, pg.ClassSupervise))
	}
	go retryUntilApplied(pg.Worker(w.lifetime(), pg.ClassSupervise), w.log, alertRetryFirst, alertRetryMost, "record the failed start of an issue's pod", recorded)
	return nil
}

// recordPodFailure counts a failure of an issue's pod and tells of it at the limit, because no agent of the
// issue can act then: a worker-died notice goes to the issue's architect, and for a tree root, whose pod runs
// its architect, the daemon writes one warning to its log and tells no agent. The next notice of the issue
// needs an agent of the issue that was ready after this one, and counts only later failures. A failure of one
// agent in a pod that runs never comes here.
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
		what = "pods of the issue stopped answering within a day, and the daemon ends each such pod"
	}
	if _, err := tx.Exec(ctx, `delete from processed_events where source = $1 and starts_with(event_id, $2) and processed_at <= $3`, source, of, since); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into processed_events (source, event_id, processed_at) values ($1, $2, $3) on conflict do nothing`, source, of+key, f.At); err != nil {
		return err
	}
	var count int
	if err := tx.QueryRow(ctx, `select count(*) from processed_events where source = $1 and starts_with(event_id, $2) and processed_at > $3 and processed_at > $4`,
		source, of, since, lastTold).Scan(&count); err != nil || count < limit {
		return err
	}
	if first, err := podTroubleTold(ctx, tx, f.Issue, f.At, lastReady); err != nil || !first {
		return err
	}
	slot, _ := f.Claim.Slot()
	notice := fmt.Sprintf("The pod of %s cannot start: %d %s. Pod: %s, UID %s. Node: %s. The last error: %s\n\n"+
		"A person may delete that pod, or retire the node: ask a person in Dispatch for it. "+
		"Look first: a pod with another UID is a later one, and a delete ends every agent in the pod. "+
		"The daemon sends no second notice for this issue until one of its agents was ready again.",
		f.Issue, count, what, f.Pod, cmp.Or(f.PodUID, "none"), cmp.Or(f.Node, "none"), storetext.FarSideError(f.Cause))
	root, err := issueIsTreeRoot(ctx, tx, f.Issue)
	if err != nil {
		return err
	}
	if root {
		// The pod of a tree root runs its architect, and no architect is above it: a broken architect is the
		// daemon's, and what the daemon cannot recover goes to its log.
		pg.OnCommit(ctx, func() {
			w.log.Warn(rootPodCannotStartLine, "issue", f.Issue, "role", slot, "pod", f.Pod, "podUID", f.PodUID, "node", f.Node,
				"error", storetext.FarSideError(f.Cause), "notice", notice)
		})
		return nil
	}
	row, err := record.NewOutboxRow(f.Issue, record.Notice{Kind: "worker-died", Role: claim.Role(slot), Reason: notice}, w.clockNow())
	if err != nil {
		return err
	}
	return w.records.Enqueue(ctx, tx, row)
}

// rootPodCannotStartLine is the log line of a tree root's pod that cannot start, written once as the notice of
// another issue's pod is sent to that issue's architect.
const rootPodCannotStartLine = "workflow: the pod of a tree root cannot start; no agent is told"

// rootArchitectCannotStartLine is the log line of a tree root architect that cannot start, written once until the
// architect is ready again.
const rootArchitectCannotStartLine = "workflow: the architect of a tree root cannot start; the daemon goes on trying and no agent is told"

// tellRootArchitectCannotStart writes the log line of a tree root architect whose launches keep failing. A broken
// architect is the daemon's: the daemon goes on trying, and no controller, agent or person is told.
func (w *workflowRuntime) tellRootArchitectCannotStart(ctx context.Context, tx pgx.Tx, c supervise.Claim) error {
	if first, err := podTroubleTold(ctx, tx, c.Issue, w.clockNow(), c.LastReady); err != nil || !first {
		return err
	}
	failed := "its last start failed"
	if c.Budgets.LaunchFailures > 1 {
		failed = fmt.Sprintf("its last %d starts failed", c.Budgets.LaunchFailures)
	}
	pg.OnCommit(ctx, func() {
		w.log.Warn(rootArchitectCannotStartLine, "issue", c.Issue, "claim", c.Token, "failed", failed,
			"error", storetext.FarSideError(cmp.Or(c.LastStartFailure, c.LastDeathCause, "none")))
	})
	return nil
}

// podTroubleTold keeps, as the issue's podCannotStartSource row, that the daemon told of the trouble of the issue's
// pod or of its root's architect at the moment at. It answers false where it told of it already and no agent of the
// issue was ready after that (ready), so the daemon tells of it once until an agent is ready again.
func podTroubleTold(ctx context.Context, tx pgx.Tx, issue string, at, ready time.Time) (first bool, err error) {
	tag, err := tx.Exec(ctx, `insert into processed_events (source, event_id, processed_at) values ($1, $2, $3)
		on conflict (source, event_id) do update set processed_at = excluded.processed_at where processed_events.processed_at < $4`,
		podCannotStartSource, issue, at, ready)
	if err != nil {
		return false, fmt.Errorf("keep that the daemon told of the trouble of %s: %w", issue, err)
	}
	return tag.RowsAffected() != 0, nil
}

// issueIsTreeRoot answers whether a claim of issue is of the tree issue roots.
func issueIsTreeRoot(ctx context.Context, tx pgx.Tx, issue string) (bool, error) {
	var root bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from claims where issue = $1 and tree = $1)`, issue).Scan(&root); err != nil {
		return false, fmt.Errorf("read whether %s is a tree root: %w", issue, err)
	}
	return root, nil
}
