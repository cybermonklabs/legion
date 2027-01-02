package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

const podFreezesCountFor = 24 * time.Hour

const podCapacityToldSource = "pod-capacity-told"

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
	if f.WaitingForCapacity {
		return w.recordPodCapacityWait(pg.Worker(ctx, pg.ClassSupervise), f)
	}
	if round, begun := w.podRounds.Load(f.Claim); begun {
		f.Round = round.(int64)
	}
	recorded := func(ctx context.Context) error {
		p.recording.Lock()
		defer p.recording.Unlock()
		ctx, cancel := context.WithTimeout(ctx, readyReleaseTimeout)
		defer cancel()
		if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error { return w.recordPodFailure(ctx, tx, f) }); err != nil {
			return err
		}
		w.wakeOutbox(f.Issue, record.OutboxKindControllerNotice)
		return nil
	}
	if f.Frozen {
		return recorded(pg.Worker(ctx, pg.ClassSupervise))
	}
	go retryUntilApplied(pg.Worker(w.lifetime(), pg.ClassSupervise), w.log, alertRetryFirst, alertRetryMost, "record the failed start of an issue's pod", recorded)
	return nil
}

func (w *workflowRuntime) recordPodCapacityWait(ctx context.Context, f runtime.PodFailure) error {
	if f.Issue == "" || f.PodUID == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, readyReleaseTimeout)
	defer cancel()
	capacity := fmt.Sprintf("The pod of %s is still waiting for room in the cluster. Pod: %s, UID %s. The scheduler reported: %s",
		f.Issue, f.Pod, f.PodUID, storetext.FarSideError(f.Cause))
	var queued bool
	var streakIssue string
	err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `insert into processed_events (source, event_id, processed_at) values ($1, $2, $3)
			on conflict (source, event_id) do nothing`, podCapacityToldSource, f.Issue+"/"+f.PodUID, f.At)
		if err != nil {
			return fmt.Errorf("record the capacity notice for the pod of %s: %w", f.Issue, err)
		}
		queued = tag.RowsAffected() != 0
		streakIssue, err = store.RecordPodCapacityInfrastructureOutcome(ctx, tx, w.projectID, f.Issue, capacity, f.At)
		if err != nil {
			return err
		}
		if !queued {
			return nil
		}
		slot, _ := f.Claim.Slot()
		reason := capacity + fmt.Sprintf("\n\nThe daemon keeps this pod and will keep trying. If it needs to be replaced, check the UID first, then run "+
			"`legion controller delete-pod --issue %s --reason <why>`.", f.Issue)
		row, err := record.NewOutboxRow(f.Issue, record.ControllerNotice{Kind: "worker-died", Role: claim.Role(slot), Reason: reason}, w.clockNow())
		if err != nil {
			return err
		}
		return w.records.Enqueue(ctx, tx, row)
	})
	if err != nil {
		return err
	}
	if queued {
		w.wakeOutbox(f.Issue, record.OutboxKindControllerNotice)
	}
	if streakIssue != "" && (streakIssue != f.Issue || !queued) {
		w.wakeOutbox(streakIssue, record.OutboxKindControllerNotice)
	}
	return nil
}

type podCount struct{ inRow, updates, freezes int }

func (w *workflowRuntime) recordPodFailure(ctx context.Context, tx pgx.Tx, f runtime.PodFailure) error {
	limit := w.limits.LaunchFailures
	if f.Issue == "" || limit <= 0 {
		return nil
	}
	round, since, err := record.PodCount(ctx, tx, f.Issue)
	if err != nil {
		return err
	}
	if f.Round != 0 && f.Round != round {
		return nil
	}
	var ready, turn, stopped, told time.Time
	if err := tx.QueryRow(ctx, `select coalesce(max(last_ready), 'epoch'),
		coalesce(max((session_run->>'turnFinishedAt')::timestamptz), 'epoch'),
		(select coalesce(max(processed_at), 'epoch') from processed_events where source = $2 and event_id = $1),
		(select coalesce(max(processed_at), 'epoch') from processed_events where source = $3 and event_id = $1)
		from claims where issue = $1`, f.Issue, record.PodTriesStoppedSource, record.PodTroubleToldSource).
		Scan(&ready, &turn, &stopped, &told); err != nil {
		return fmt.Errorf("read what the agents of %s did since its pod failed: %w", f.Issue, err)
	}
	if stopped.Unix() > 0 && ready.After(stopped) {
		if err := record.ForgetPodFailuresBefore(ctx, tx, f.Issue, ready); err != nil {
			return err
		}
		stopped, since = ready, ready
	}
	if !f.At.After(since) {
		return nil
	}
	at := f.At.UTC().Format(time.RFC3339Nano)
	source, key := record.PodStartFailedSource, strings.Join([]string{string(f.Claim), f.WaitedIn, at}, "/")
	switch {
	case f.Update:
		source, key = record.PodUpdateFailedSource, at
	case f.Frozen && turn.After(f.Created):
		source, key = record.PodFrozeLaterSource, f.PodUID
	case f.Frozen:
		source, key = record.PodFrozeSource, f.PodUID
	}
	if _, err := tx.Exec(ctx, `insert into processed_events (source, event_id, processed_at) select $1, $2, $3
		where not exists (select 1 from processed_events where source in ($4, $5) and event_id = $2) on conflict do nothing`,
		source, f.Issue+"/"+key, f.At, record.PodFrozeSource, record.PodFrozeLaterSource); err != nil {
		return fmt.Errorf("record a failure of the pod of %s: %w", f.Issue, err)
	}
	if stopped.After(ready) {
		return nil
	}
	count, err := countPodFailures(ctx, tx, f.Issue, latest(turn, stopped, since), latest(ready, told, since), latest(f.At.Add(-podFreezesCountFor), told, since))
	if err != nil {
		return err
	}
	var notice string
	unlessAfter := &ready
	deleteAdvice := "You may delete that pod"
	switch {
	case count.inRow >= limit:
		unlessAfter = nil
		if err := record.StopPodTries(ctx, tx, f.Issue, f.At); err != nil {
			return err
		}
		notice = fmt.Sprintf("The pod of %s failed %d times in a row, so the daemon starts nothing of this issue any more, its architect included.", f.Issue, count.inRow)
		deleteAdvice = fmt.Sprintf("You may delete that pod with `legion controller delete-pod --issue %s --reason <why>`", f.Issue)
	case told.After(ready):
		return nil
	case count.updates >= limit:
		notice = fmt.Sprintf("An update of the pod of %s failed %d times in a row, because the old pod does not go.", f.Issue, count.updates)
	case count.freezes >= limit:
		notice = fmt.Sprintf("%d pods of %s stopped answering within a day, and the daemon ends each such pod. It goes on with the issue in a new pod.", count.freezes, f.Issue)
	default:
		return nil
	}
	notice += fmt.Sprintf(" Pod: %s, UID %s. Node: %s. The last error: %s\n\n"+
		"%s, retire the node, and tell the people of the issue. You need no order for it. "+
		"Look first: a pod with another UID is a later one, and a delete ends every agent in the pod.",
		f.Pod, cmp.Or(f.PodUID, "none"), cmp.Or(f.Node, "none"), storetext.FarSideError(f.Cause), deleteAdvice)
	if count.inRow >= limit {
		notice += fmt.Sprintf(" A delete with that command lets the tries go on. Without one, let them go on with `legion controller retry --issue %s`, or with `legion controller retry --all` "+
			"for each stopped issue of the project. A retry of one agent of the issue does the same. The architect and each worker then go on with their tasks.", f.Issue)
	}
	slot, _ := f.Claim.Slot()
	return w.tellController(ctx, tx, f.Issue, f.At, unlessAfter, claim.Role(slot), notice)
}

func (w *workflowRuntime) tellRootArchitectCannotStart(ctx context.Context, tx pgx.Tx, c supervise.Claim) error {
	failed := "its last start failed"
	if c.Budgets.LaunchFailures > 1 {
		failed = fmt.Sprintf("its last %d starts failed", c.Budgets.LaunchFailures)
	}
	return w.tellController(ctx, tx, c.Issue, w.clockNow(), &c.LastReady, c.Role, fmt.Sprintf(
		"The architect of %s cannot start: %s. No other architect hears of it. The last error: %s\n\n"+
			"The daemon goes on trying. Look at the pod of the issue, find the cause, and tell the people of the issue. "+
			"When the cause is gone, start the architect at once with `legion controller retry --claim %s`. You need no order for it. "+
			"Other agents of the issue can work in the same pod, so do not delete the pod for this alone. "+
			"The daemon sends no second notice for this issue until its architect was ready again.",
		c.Issue, failed, storetext.FarSideError(cmp.Or(c.LastStartFailure, c.LastDeathCause, "none")), c.Token))
}

func (w *workflowRuntime) tellController(ctx context.Context, tx pgx.Tx, issue string, at time.Time, unlessAfter *time.Time, role claim.Role, reason string) error {
	if first, err := record.PodTroubleTold(ctx, tx, issue, at, unlessAfter); err != nil || !first {
		return err
	}
	row, err := record.NewOutboxRow(issue, record.ControllerNotice{Kind: "worker-died", Role: role, Reason: reason}, w.clockNow())
	if err != nil {
		return err
	}
	return w.records.Enqueue(ctx, tx, row)
}

func countPodFailures(ctx context.Context, tx pgx.Tx, issue string, inRow, updates, freezes time.Time) (count podCount, err error) {
	if _, err := tx.Exec(ctx, `delete from processed_events where starts_with(event_id, $1 || '/') and (
		source = $2 and processed_at <= $6 or source = $3 and processed_at <= least($6, $8) or
		source = $4 and processed_at <= $8 or source = $5 and processed_at <= $7)`, issue,
		record.PodStartFailedSource, record.PodFrozeSource, record.PodFrozeLaterSource, record.PodUpdateFailedSource,
		inRow, updates, freezes); err != nil {
		return podCount{}, fmt.Errorf("forget the earlier failures of the pod of %s: %w", issue, err)
	}
	if err := tx.QueryRow(ctx, `with failed as (
			select source, processed_at, string_to_array(event_id, '/') as part from processed_events
			where source in ($2, $3, $4, $5) and starts_with(event_id, $1 || '/')),
		starts as (select part[2] as agent, part[3] as pod from failed where source = $2 and processed_at > $6),
		froze as (select part[2] as pod from failed where source = $3 and processed_at > $6),
		agents as (select agent, count(*) as n from starts group by agent)
		select greatest((select count(*) from froze), (select max(n + (select count(*) from froze
				where not exists (select 1 from starts where starts.agent = agents.agent and starts.pod = froze.pod))) from agents)),
			(select count(*) from failed where source = $5 and processed_at > $7),
			(select count(*) from failed where source in ($3, $4) and processed_at > $8)`, issue,
		record.PodStartFailedSource, record.PodFrozeSource, record.PodFrozeLaterSource, record.PodUpdateFailedSource,
		inRow, updates, freezes).Scan(&count.inRow, &count.updates, &count.freezes); err != nil {
		return podCount{}, fmt.Errorf("count the failures of the pod of %s: %w", issue, err)
	}
	return count, nil
}

func latest(at ...time.Time) time.Time { return slices.MaxFunc(at, time.Time.Compare) }

var errPodTriesStopped = errors.New("its pod failed too often in a row")

func (w *workflowRuntime) waitsForFailedPod(snapshot dispatch.WorkflowSnapshot, err error) bool {
	if !errors.Is(err, runtime.ErrPodFailed) && !errors.Is(err, errPodTriesStopped) {
		return false
	}
	if w.taskIssues != nil {
		w.taskIssues.deferRead(intake.IssueHint{Issue: snapshot.Issue, Revision: snapshot.Revision})
	}
	return true
}

func (w *workflowRuntime) podTriesStopped(ctx context.Context, c supervise.Claim) error {
	if c.Issue == "" {
		return nil
	}
	var round int64
	stopped, err := store.ReadOnly(ctx, w.pool, "read whether the tries to start an issue's pod stopped", func(ctx context.Context, tx pgx.Tx) (stopped bool, err error) {
		if stopped, err = record.PodTriesStopped(ctx, tx, c.Issue); err != nil || stopped {
			return stopped, err
		}
		round, err = record.PodRound(ctx, tx, c.Issue)
		return false, err
	})
	switch {
	case err != nil:
		return fmt.Errorf("%w: %w", supervise.ErrLaunchWaits, err)
	case stopped:
		return wait.Routine(fmt.Errorf("nothing of %s starts, because %w, until the controller or a person lets the tries go on: %w",
			c.Issue, errPodTriesStopped, supervise.ErrLaunchWaits))
	}
	w.podRounds.Store(c.Token, round)
	return nil
}
