package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func (w *workflowRuntime) queueTaskPullDequeued(ctx context.Context, hint intake.IssueHint) error {
	removal, found, err := intake.ReadPullRequestDequeued(ctx, w.dispatch.IssueEvent, hint)
	if err != nil || !found {
		return err
	}
	row, err := record.NewOutboxRow(hint.Issue, record.TaskPullDequeued{Event: hint.Event, PullRequestDequeued: removal}, w.clockNow())
	if err != nil {
		return err
	}
	var queued bool
	err = store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		fresh, err := w.records.MarkProcessed(ctx, tx, "task-pull-dequeued", strconv.FormatInt(hint.Event, 10))
		if err != nil || !fresh {
			return err
		}
		queued = true
		return w.records.Enqueue(ctx, tx, row)
	})
	if err == nil && queued {
		w.wakeOutbox(hint.Issue, row.Kind)
	}
	return err
}

type dequeueTarget struct {
	slot   dispatch.WorkflowTaskSlot
	launch dispatch.WorkflowLaunch
}

func currentDequeuedMerger(view dispatch.WorkflowSnapshot, removal record.TaskPullDequeued) (dequeueTarget, string) {
	pull := taskLaunchPull(view, removal.Repository, removal.Number, nil)
	if pull == nil || pull.State != "open" || pull.Head != removal.Head {
		return dequeueTarget{}, "Dispatch does not hold the pull request open at that head"
	}
	for _, slot := range view.Tasks {
		if slot.Cancelled {
			continue
		}
		if slot.Attempt == "" && slot.ClosedAt == nil {
			for _, prior := range view.Attempts {
				if prior.TaskKey == slot.Key && dequeueMergerMatches(view.Issue, prior, removal) {
					return dequeueTarget{slot: slot}, ""
				}
			}
			continue
		}
		attempt, found := taskAttemptOf(view, slot.Attempt)
		if !found || attempt.TaskKey != slot.Key || attempt.TeamRun != slot.TeamRun || !dequeueMergerMatches(view.Issue, attempt, removal) {
			continue
		}
		if slot.ClosedAt != nil {
			return dequeueTarget{slot: slot}, ""
		}
		if !attempt.Current {
			continue
		}
		if len(attempt.Launches) == 0 {
			return dequeueTarget{slot: slot}, ""
		}
		latest := attempt.Launches[len(attempt.Launches)-1]
		if !dequeuePlacementMatches(latest, removal) || latest.Placement.Revision != removal.Head {
			return dequeueTarget{}, "the current merger launch has another pull request or head"
		}
		return dequeueTarget{slot: slot, launch: latest}, ""
	}
	return dequeueTarget{}, "no current merger is assigned to this pull request"
}

func dequeueMergerMatches(issue string, attempt dispatch.WorkflowAttempt, removal record.TaskPullDequeued) bool {
	if attempt.Report != nil || attempt.Definition.Role != string(claim.RoleMerger) || attempt.TeamIssue != "" && attempt.TeamIssue != issue {
		return false
	}
	if def := attempt.Definition; def.PullRequest == removal.Number && strings.EqualFold(def.Repository, removal.Repository) {
		return true
	}
	return len(attempt.Launches) != 0 && dequeuePlacementMatches(attempt.Launches[len(attempt.Launches)-1], removal)
}

func dequeuePlacementMatches(launch dispatch.WorkflowLaunch, removal record.TaskPullDequeued) bool {
	p := launch.Placement
	return p != nil && p.PullRequest == removal.Number && strings.EqualFold(p.Repository, removal.Repository)
}

const projectTaskReopenDeclined = "project-task-reopen-declined"

func exactTaskCustodyDeclined(err error) bool {
	var response *dispatch.Error
	return errors.As(err, &response) && taskCustodyRefusal(err) &&
		(response.Code == "RUN_REPORT_CONFLICT" || response.Code == "RUN_REPORT_NOT_FOUND" || response.Code == dispatch.IssueNotFound)
}

func (r *outbox) dequeueReleasePending(ctx context.Context, issue string, slot dispatch.WorkflowTaskSlot) (bool, error) {
	if slot.ReleaseID == "" {
		return false, nil
	}
	s := r.supervisor.store
	matches := func(id int64) bool { return taskReleaseID("project", id, issue, issue, slot) == slot.ReleaseID }
	latest, found, err := s.ReadProjectRelease(ctx, r.project)
	if err != nil {
		return false, err
	}
	if found && latest.EndedAt.IsZero() && matches(latest.ID) {
		return true, nil
	}
	if r.releaseStopped == nil || !slices.ContainsFunc(r.releaseStopped.projectReleaseIDs, matches) {
		return false, nil
	}
	team, err := s.TaskTeamRun(ctx, issue)
	if err != nil || team == "" || team != slot.TeamRun {
		return false, err
	}
	return store.ReadOnly(ctx, s.Pool(), "read whether custody allows the merger task to reopen", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		var declined bool
		err := tx.QueryRow(ctx, `select exists (select 1 from processed_events where source=$1 and event_id=$2)`,
			projectTaskReopenDeclined, slot.ReleaseID).Scan(&declined)
		return !declined, err
	})
}

type dequeueDelivery struct {
	Launch      claim.TaskLaunch `json:"launch"`
	Binding     string           `json:"binding"`
	TeamRun     string           `json:"team_run"`
	Session     string           `json:"session"`
	Generation  uint64           `json:"generation"`
	Incarnation string           `json:"incarnation"`
}

func readDequeueDelivery(rowID int64, first *record.FirstPublish) (dequeueDelivery, error) {
	var delivery dequeueDelivery
	if first != nil {
		if err := json.Unmarshal([]byte(first.Payload), &delivery); err != nil {
			return dequeueDelivery{}, fmt.Errorf("read the first dequeue delivery of row %d: %w", rowID, err)
		}
	}
	return delivery, nil
}

func (r *outbox) readDequeuedMerger(ctx context.Context, client dispatch.TaskWorkflowClient, issue string, removal record.TaskPullDequeued) (dequeueTarget, string, error) {
	view, err := client.WorkflowSnapshot(ctx, issue)
	if exactTaskCustodyDeclined(err) && dispatch.Missing(err) {
		return dequeueTarget{}, "Dispatch holds no issue workflow", nil
	}
	if err != nil {
		return dequeueTarget{}, "", err
	}
	if view.Issue != issue || view.Project != r.dispatchProject || !view.Open || view.Plan == nil || view.PositionalPlan() || taskSnapshotStops(view) {
		return dequeueTarget{}, "Dispatch holds no open local task workflow", nil
	}
	target, why := currentDequeuedMerger(view, removal)
	return target, why, nil
}

var errDequeueLaunchIneligible = errors.New("Dispatch no longer holds the merger's launch eligible")

func (r *outbox) deliverTaskPullDequeued(ctx context.Context, row record.OutboxRow, removal record.TaskPullDequeued) error {
	client, ok := r.dispatch.(dispatch.TaskPullLaunchClient)
	if !ok || r.supervisor == nil || r.supervisor.store == nil || r.reportSender == nil {
		return fmt.Errorf("dequeue wake %d has no native task custody or session sender", row.ID)
	}
	left := func(why string) error {
		r.log.Info("dequeue wake finished undelivered", "row", row.ID, "issue", row.Issue, "event", removal.Event, "head", removal.Head, "why", why)
		return nil
	}
	waiting := func(why string) error {
		return wait.Errorf("the dequeue wake for %s at %s waits for %s", row.Issue, removal.Head, why)
	}
	target, why, err := r.readDequeuedMerger(ctx, client, row.Issue, removal)
	if err != nil {
		return err
	}
	if why != "" {
		return left(why)
	}
	prior, err := readDequeueDelivery(row.ID, row.FirstPublish)
	if err != nil {
		return err
	}
	if row.FirstPublish != nil && (prior.Launch.Task != target.slot.Key || prior.Launch.Attempt != target.slot.Attempt ||
		prior.Launch.Launch != target.launch.Number || target.slot.ClosedAt != nil ||
		target.launch.Retired || target.launch.EndedAt != nil || target.launch.ScopeEndedAt != nil) {
		return left("the merger launch of the first delivery no longer holds")
	}
	if target.slot.ClosedAt != nil {
		pending, err := r.dequeueReleasePending(ctx, row.Issue, target.slot)
		if err != nil {
			return err
		}
		if pending {
			return waiting("its project release to reopen the merger task")
		}
		return left("the merger task is closed")
	}
	if target.launch.Number == 0 {
		return waiting("its current merger to launch")
	}
	st := r.supervisor.store
	launch, err := st.ReadTaskLaunch(ctx, claim.TaskLaunch{
		Issue: row.Issue, Task: target.slot.Key, Attempt: target.slot.Attempt, Launch: target.launch.Number,
	}, target.slot.TeamRun)
	if errors.Is(err, store.ErrTaskCustodyChanged) {
		return left("the merger's exact saved launch no longer holds")
	}
	if err != nil {
		return err
	}
	if worker, found, err := st.ReadClaim(ctx, launch.Claim); err != nil {
		return err
	} else if found && worker.State == supervise.StateFailed {
		return left("the merger's claim has failed")
	}
	if target.launch.Retired || target.launch.EndedAt != nil || target.launch.ScopeEndedAt != nil || launch.EndedAt != nil {
		return left("the merger's launch ended")
	}
	if target.launch.Session == "" || launch.Session != target.launch.Session || launch.ProcessGeneration == 0 || launch.ProcessLocator == nil {
		return waiting("its current merger's registered session")
	}
	to := dequeueDelivery{Launch: launch.TaskLaunch, Binding: launch.BindingID, TeamRun: launch.TeamRun,
		Session: launch.Session, Generation: launch.ProcessGeneration, Incarnation: launch.ProcessLocator.Incarnation}
	if row.FirstPublish != nil && prior != to {
		return left("the merger session of the first delivery was replaced")
	}
	machine, unpin, exists, err := r.supervisor.MachineOf(ctx, launch.Claim)
	if err != nil {
		return err
	}
	if !exists {
		return waiting("its merger's recorded process")
	}
	defer unpin()
	worker := machine.View().Claim
	if worker.Locator == nil || worker.Locator.Claim != launch.ProcessLocator.Claim || worker.Locator.Incarnation != launch.ProcessLocator.Incarnation {
		return waiting("its merger's recorded process")
	}
	checked := false
	err = machine.SendReportReturn(ctx, row.Issue, launch.ProcessGeneration, launch.Session, func() error {
		checked = true
		_, paused, err := st.OpenPause(ctx, r.dispatchProject)
		if err != nil {
			return err
		}
		release, running, err := st.ReadProjectRelease(ctx, r.project)
		if err != nil {
			return err
		}
		if paused || running && release.EndedAt.IsZero() {
			return waiting("its project to resume")
		}
		stopped, err := st.IssueStopSource(ctx, row.Issue)
		if err != nil {
			return err
		}
		if stopped != "" {
			return left("the issue is stopped by " + stopped)
		}
		eligible, err := client.TaskLaunchEligibleForPull(ctx, launch.TaskLaunch, launch.Session, launch.TaskLaunchProof, removal.PullRequestDequeued)
		if err != nil {
			return err
		}
		if !eligible {
			return errDequeueLaunchIneligible
		}
		first, _, err := r.firstPublish(ctx, row, record.FirstPublish{
			Message:   removal.Message(row.Issue),
			DedupeKey: record.OutboxPublishKey(row.ID, row.CreatedAt),
		}, to, nil)
		if err != nil {
			return err
		}
		kept, err := readDequeueDelivery(row.ID, &first)
		if err != nil {
			return err
		}
		if kept != to {
			return left("the saved first delivery belongs to a different merger session")
		}
		err = r.reportSender(ctx, notify.Message{Target: kept.Session, SourceSession: dispatch.DaemonSession(r.dispatchProject),
			Text: first.Message, IdempotencyKey: first.DedupeKey, LiveOnly: true, ConnectedOnly: true})
		var refusal notify.ErrMessageRefused
		if errors.Is(err, notify.ErrRefused) && !errors.As(err, &refusal) {
			r.log.Info("listener refused the dequeue wake", "row", row.ID, "issue", row.Issue,
				"event", removal.Event, "head", removal.Head, "launch", kept.Launch, "binding", kept.Binding,
				"session", kept.Session, "generation", kept.Generation, "incarnation", kept.Incarnation,
				"reason", storetext.FarSideError(err.Error()))
			return nil
		}
		return err
	})
	if errors.Is(err, supervise.ErrMachineBusy) || err == nil && !checked {
		return waiting("its merger's exact process and session")
	}
	if !exactTaskCustodyDeclined(err) && !errors.Is(err, errDequeueLaunchIneligible) {
		return err
	}
	if row.FirstPublish == nil {
		current, why, err := r.readDequeuedMerger(ctx, client, row.Issue, removal)
		if err != nil {
			return err
		}
		if why != "" {
			return left(why)
		}
		if current.slot.Key == target.slot.Key && current.slot.ClosedAt != nil {
			pending, err := r.dequeueReleasePending(ctx, row.Issue, current.slot)
			if err != nil {
				return err
			}
			if pending {
				return waiting("its project release to reopen the merger task")
			}
		}
	}
	return left("Dispatch refused the merger's exact launch custody")
}
