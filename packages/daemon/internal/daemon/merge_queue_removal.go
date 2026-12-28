package daemon

import (
	"context"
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
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// mergeQueueRemovalSource is the processed_events source of each pull_request.dequeued event the
// daemon queued a merge-queue removal for, keyed by the Dispatch event's id.
const mergeQueueRemovalSource = "merge-queue-removal"

// queueMergeQueueRemoval queues the merge-queue removal Dispatch's pull_request.dequeued event
// (hint) owes issue's merger: one outbox row per Dispatch event, written in the transaction that
// marks the event processed, so a redelivery of the event queues nothing. The daemon reads no
// GitHub for it: Dispatch decided the removal from GitHub's own delivery.
func (w *workflowRuntime) queueMergeQueueRemoval(ctx context.Context, issue string, hint intake.IssueHint) error {
	removal, err := intake.ReadPullRequestDequeued(ctx, w.dispatch.IssueEvent, hint)
	if err != nil {
		return err
	}
	row, err := record.NewOutboxRow(issue, record.MergeQueueRemoval{Event: removal.Event, Repo: removal.Repository,
		Number: removal.Number, Head: removal.Head, Reason: removal.Reason}, w.clockNow())
	if err != nil {
		return err
	}
	var queued bool
	err = store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		fresh, err := w.records.MarkProcessed(ctx, tx, mergeQueueRemovalSource, strconv.FormatInt(removal.Event, 10))
		if err != nil || !fresh {
			return err
		}
		queued = true
		return w.records.Enqueue(ctx, tx, row)
	})
	if err == nil && queued {
		w.wakeOutbox(issue, record.OutboxKindMergeQueueRemoval)
	}
	return err
}

// mergeQueueRemoval delivers a merge-queue removal to the issue's current merger. A task workflow
// issue's merger is the current merger attempt Dispatch assigns to the pull request, reached at the
// session of its latest launch (deliverTaskMergeRemoval). A positional issue's merger is the open
// merge run's claim (workflow.MergingAt), reached through its role (deliverHeld). Neither path
// reads the design gate: a closed gate holds unstarted mergers, not the wake of an assigned one
// (INFRA-4528 R2).
func (r *outbox) mergeQueueRemoval(ctx context.Context, row record.OutboxRow, payload record.MergeQueueRemoval) error {
	attributes := []any{"row", row.ID, "issue", row.Issue, "event", payload.Event, "pullRequest", payload.Number, "head", payload.Head}
	client, ok := r.dispatch.(dispatch.TaskWorkflowClient)
	if !ok || r.supervisor == nil {
		return errors.New("the merge-queue removal executor has no task workflow client or claim supervisor")
	}
	view, err := client.WorkflowSnapshot(ctx, row.Issue)
	if dispatch.Missing(err) {
		r.log.Info("outbox merge-queue removal finished undelivered", append(attributes, "why", "Dispatch holds no workflow of the issue")...)
		return nil
	}
	if err != nil {
		return err
	}
	stage, err := store.ReadTaskWorkflowImport(ctx, r.pool, row.Issue)
	if err != nil {
		return err
	}
	if stage.ID != "" && !stage.Imported {
		return wait.Errorf("the merge-queue removal of %s waits for its task import", row.Issue)
	}
	if stage.ID != "" || view.Plan != nil && !view.PositionalPlan() {
		return r.deliverTaskMergeRemoval(ctx, row, client, view, stage.ID != "", payload, attributes)
	}
	return r.deliverPositionalMergeRemoval(ctx, row, payload, attributes)
}

func (r *outbox) deliverPositionalMergeRemoval(ctx context.Context, row record.OutboxRow, payload record.MergeQueueRemoval, attributes []any) error {
	if r.notices == nil {
		return errors.New("the merge-queue removal executor has no Envoy publisher")
	}
	at, err := r.mergingAt(ctx, row.Issue, payload.RepoOf, payload.Number, payload.Head)
	if err != nil {
		return err
	}
	if why := at.NoticeLeft(); why != "" {
		r.log.Info("outbox merge-queue removal finished undelivered", append(attributes, "why", why)...)
		return nil
	}
	return r.deliverHeld(ctx, row, heldMessage{token: at.Merger, role: claim.RoleMerger,
		what: "the merge-queue removal of " + row.Issue, message: payload.Message(row.Issue, at.PullRequest.Repo), attributes: attributes,
		claimEnded: "outbox merge-queue removal finished undelivered: the merger's claim has failed",
		delivered:  "outbox merge-queue removal delivered to the merger", mergeRules: true})
}

func (r *outbox) mergingAt(ctx context.Context, key string, repoOf func(issueRepo string) string, number int, head string) (workflow.MergeAt, error) {
	var at workflow.MergeAt
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		at, err = workflow.MergingAt(ctx, r.records, tx, key, repoOf, number, head)
		return err
	}); err != nil {
		return workflow.MergeAt{}, fmt.Errorf("read the merge of %s's pull request %d: %w", key, number, err)
	}
	if at.Issue == nil {
		at.Left = "the issue is not recorded"
	}
	return at, nil
}

// taskMergeRemovalTarget is the merger a task workflow's merge-queue removal reaches: its current
// attempt, that attempt's slot, and its latest launch.
type taskMergeRemovalTarget struct {
	attempt dispatch.WorkflowAttempt
	slot    dispatch.WorkflowTaskSlot
	launch  dispatch.WorkflowLaunch
}

// taskMergeRemovalTargetOf answers the merger view owes payload, a reason the removal is owed to
// nobody (left), or a wait error while it is owed but cannot be delivered yet. The merger is the
// current, unreported merger attempt whose task names the pull request or whose latest launch is
// placed at it, while Dispatch still holds the pull request open at the head that left the queue.
// A target with no launch is an attempt that has not launched yet. closedBy answers whether a
// project release of this daemon's project closed a closed slot, and whether that release has
// ended (outbox.closedByProjectRelease): the removal waits while that release runs, and while the
// boot's reopen of an ended release's task is still due (outbox.projectReopenPending). A slot an
// ended release left closed that no reopen will come for, or that any other stop closed, does not
// reopen by itself, so the removal is owed to nobody.
func taskMergeRemovalTargetOf(view dispatch.WorkflowSnapshot, issue string, payload record.MergeQueueRemoval,
	closedBy func(dispatch.WorkflowAttempt, dispatch.WorkflowTaskSlot) (held, ended bool, err error),
) (taskMergeRemovalTarget, string, error) {
	if view.Issue != issue || !view.Open {
		return taskMergeRemovalTarget{}, "the issue is closed", nil
	}
	pull := taskLaunchPull(view, payload.Repo, payload.Number)
	if pull == nil || pull.State != "open" || pull.Head != payload.Head {
		return taskMergeRemovalTarget{}, "Dispatch does not hold the pull request open at that head", nil
	}
	reopened := false
	for _, attempt := range view.Attempts {
		if attempt.Report != nil || attempt.Definition.Role != string(claim.RoleMerger) ||
			attempt.TeamIssue != "" && attempt.TeamIssue != issue || !mergerAttemptNamesPull(attempt, payload) {
			continue
		}
		var slot, task dispatch.WorkflowTaskSlot
		for _, current := range view.Tasks {
			if current.Key != attempt.TaskKey {
				continue
			}
			task = current
			if current.Attempt == attempt.ID && current.TeamRun == attempt.TeamRun {
				slot = current
			}
			break
		}
		// A closed slot still names its attempt, which Dispatch no longer reports current while
		// the slot is closed; the slot decides whether the removal waits for it to reopen. A
		// reopened task names no attempt until its next merger attempt starts, and the removal
		// waits for that merger.
		if !attempt.Current && (slot.Key == "" || slot.ClosedAt == nil) {
			reopened = reopened || task.Key != "" && task.Attempt == "" && task.ClosedAt == nil && !task.Cancelled
			continue
		}
		switch {
		case slot.Key == "" || slot.Cancelled:
			return taskMergeRemovalTarget{}, "the merger's task is no longer selected", nil
		case slot.ClosedAt != nil:
			held, ended, err := closedBy(attempt, slot)
			switch {
			case err != nil:
				return taskMergeRemovalTarget{}, "", err
			case !held:
				return taskMergeRemovalTarget{}, "the merger's task is closed by a stop that is not a project release", nil
			case ended:
				return taskMergeRemovalTarget{}, "the project release that closed the merger's task ended without reopening it", nil
			}
			return taskMergeRemovalTarget{}, "", wait.Errorf("the merge-queue removal of %s waits for the project release that closed its merger's task to end", issue)
		case len(attempt.Launches) == 0:
			return taskMergeRemovalTarget{attempt: attempt, slot: slot}, "", nil
		}
		latest := attempt.Launches[len(attempt.Launches)-1]
		if place := latest.Placement; place == nil || place.PullRequest != payload.Number ||
			!strings.EqualFold(place.Repository, payload.Repo) || place.Revision != payload.Head {
			return taskMergeRemovalTarget{}, "the merger's latest launch works at another pull request or head", nil
		}
		return taskMergeRemovalTarget{attempt: attempt, slot: slot, launch: latest}, "", nil
	}
	if reopened {
		return taskMergeRemovalTarget{}, "", wait.Errorf("the merge-queue removal of %s waits for its current merger to launch", issue)
	}
	return taskMergeRemovalTarget{}, "no current merger is assigned to the pull request", nil
}

// closedByProjectRelease answers whether a project release of this daemon's project closed the
// merger's task slot, and whether that release has ended. The slot names the release that closed
// it (taskReleaseID); a release of the issue's own team or of the attempt's outside team counts.
func (r *outbox) closedByProjectRelease(ctx context.Context, issue string, attempt dispatch.WorkflowAttempt, slot dispatch.WorkflowTaskSlot) (held, ended bool, release int64, err error) {
	if slot.ReleaseID == "" {
		return false, false, 0, nil
	}
	st := r.supervisor.store
	newest, found, err := st.ReadProjectRelease(ctx, r.project)
	if err != nil {
		return false, false, 0, err
	}
	releases, err := st.EndedProjectReleaseIDs(ctx, r.project)
	if err != nil {
		return false, false, 0, err
	}
	teams := []string{issue}
	if attempt.TeamIssue != "" && attempt.TeamIssue != issue {
		teams = append(teams, attempt.TeamIssue)
	}
	closedBy := func(release int64) bool {
		for _, team := range teams {
			if taskReleaseID("project", release, team, issue, slot) == slot.ReleaseID {
				return true
			}
		}
		return false
	}
	if found && closedBy(newest.ID) {
		return true, !newest.EndedAt.IsZero(), newest.ID, nil
	}
	for _, ended := range releases {
		if closedBy(ended) {
			return true, true, ended, nil
		}
	}
	return false, false, 0, nil
}

// projectReopenPending reports whether the boot's reopen pass (resumeProjectTaskReleases) has
// yet to reopen a task that an ended project release closed. That pass reads releaseStopped,
// which the outbox holds only after attach, and it reopens the task when this boot lists the
// release and the issue's task team still holds the task. So before attach the reopen is still
// to come, and after attach the conditions the pass checks decide whether it ever comes.
func (r *outbox) projectReopenPending(ctx context.Context, issue string, slot dispatch.WorkflowTaskSlot, release int64) (bool, error) {
	if r.releaseStopped == nil {
		return true, nil
	}
	if !slices.Contains(r.releaseStopped.projectReleaseIDs, release) ||
		taskReleaseID("project", release, issue, issue, slot) != slot.ReleaseID {
		return false, nil
	}
	team, err := r.supervisor.store.TaskTeamRun(ctx, issue)
	if err != nil {
		return false, err
	}
	return team != "" && team == slot.TeamRun, nil
}

func mergerAttemptNamesPull(attempt dispatch.WorkflowAttempt, payload record.MergeQueueRemoval) bool {
	if def := attempt.Definition; def.PullRequest == payload.Number && strings.EqualFold(def.Repository, payload.Repo) {
		return true
	}
	if len(attempt.Launches) == 0 {
		return false
	}
	place := attempt.Launches[len(attempt.Launches)-1].Placement
	return place != nil && place.PullRequest == payload.Number && strings.EqualFold(place.Repository, payload.Repo)
}

// deliverTaskMergeRemoval delivers a task workflow merger's removal at the session of its latest
// launch. A running project release holds it: it waits, inside the merger's exact process, for the
// project to resume. An imported issue whose merger attempt has not launched, and whose imported
// merger claim has failed, has no merger left to tell; nor has a launch whose claim has failed,
// whether or not its end is recorded, nor a launch Dispatch no longer holds eligible.
func (r *outbox) deliverTaskMergeRemoval(ctx context.Context, row record.OutboxRow, client dispatch.TaskWorkflowClient,
	view dispatch.WorkflowSnapshot, imported bool, payload record.MergeQueueRemoval, attributes []any,
) error {
	st := r.supervisor.store
	if st == nil || r.reportSender == nil {
		return errors.New("the merge-queue removal executor has no task custody or session sender")
	}
	target, left, err := taskMergeRemovalTargetOf(view, row.Issue, payload,
		func(attempt dispatch.WorkflowAttempt, slot dispatch.WorkflowTaskSlot) (bool, bool, error) {
			held, ended, release, err := r.closedByProjectRelease(ctx, row.Issue, attempt, slot)
			if err != nil || !held || !ended {
				return held, ended, err
			}
			// The boot ends a release (daemon.go EndProjectReleasesAtBoot) before attach gives the
			// outbox and the workflow releaseStopped, and only a reconcile after attach reopens the
			// task (resumeProjectTaskReleases). While that reopen is still due, the removal waits as
			// it does for a running release.
			pending, err := r.projectReopenPending(ctx, row.Issue, slot, release)
			if err != nil || pending {
				return true, false, err
			}
			return true, true, nil
		})
	if err != nil {
		return err
	}
	if left != "" {
		return r.mergeRemovalUndelivered(attributes, left)
	}
	if target.launch.Number == 0 {
		// The imported merger's claim is the merge run's (workflow.MergingAt's Merger), and only the
		// attempt the import gave that run (its RunID) is that merger: the scheduler reads the claim's
		// failure for that attempt alone (importedMergerFailed). A later attempt of the task, taken
		// after a reopen, waits for its own launch, whatever became of the claim before it. The run
		// is read from the daemon's own records, not from GitHub; a run the records cannot address
		// names no claim, and the removal waits for the launch.
		if imported {
			at, err := r.mergingAt(ctx, row.Issue, payload.RepoOf, payload.Number, payload.Head)
			if err != nil {
				return err
			}
			if at.NoticeLeft() == "" && at.RunID != "" && target.attempt.ID == at.RunID {
				previous, found, err := st.ReadClaim(ctx, at.Merger)
				if err != nil {
					return err
				}
				if found && previous.Issue == row.Issue && previous.State == supervise.StateFailed {
					r.log.Info("outbox merge-queue removal finished undelivered: the merger's claim has failed", append(attributes, "state", previous.State)...)
					return nil
				}
			}
		}
		return wait.Errorf("the merge-queue removal of %s waits for its current merger to launch", row.Issue)
	}
	launch, err := st.ReadTaskLaunch(ctx, claim.TaskLaunch{
		Issue: row.Issue, Task: target.slot.Key, Attempt: target.attempt.ID, Launch: target.launch.Number,
	}, target.slot.TeamRun)
	if err != nil {
		return err
	}
	// A merger whose process died has its launch's end recorded (store saveTaskClaimProcess,
	// RecordTaskProcessExit) before or while its claim fails, so the failed claim is read before the
	// wait for a registered session: that session cannot come, and the row would wait, and keep the
	// pod from idling, until the head moved or the attempt changed.
	if worker, found, err := st.ReadClaim(ctx, launch.Claim); err != nil {
		return err
	} else if found && worker.State == supervise.StateFailed {
		r.log.Info("outbox merge-queue removal finished undelivered: the merger's claim has failed", append(attributes, "state", worker.State)...)
		return nil
	}
	latest := target.launch
	if latest.Retired || latest.EndedAt != nil || launch.EndedAt != nil || latest.Session == "" ||
		launch.Session != latest.Session || launch.ProcessGeneration == 0 || launch.ProcessLocator == nil {
		return wait.Errorf("the merge-queue removal of %s waits for its current merger's registered session", row.Issue)
	}
	machine, unpin, exists, err := r.supervisor.MachineOf(ctx, launch.Claim)
	if err != nil {
		return err
	}
	if !exists {
		return wait.Errorf("the merge-queue removal of %s waits for its merger's recorded process", row.Issue)
	}
	defer unpin()
	worker := machine.View().Claim
	if worker.State == supervise.StateFailed {
		r.log.Info("outbox merge-queue removal finished undelivered: the merger's claim has failed", append(attributes, "state", worker.State)...)
		return nil
	}
	if worker.Locator == nil || worker.Locator.Claim != launch.ProcessLocator.Claim ||
		worker.Locator.Incarnation != launch.ProcessLocator.Incarnation {
		return wait.Errorf("the merge-queue removal of %s waits for the merger's recorded process", row.Issue)
	}
	checking := false
	err = machine.SendReportReturn(ctx, row.Issue, launch.ProcessGeneration, launch.Session, func() error {
		checking = true
		eligible, err := client.TaskLaunchEligible(ctx, launch.TaskLaunch, launch.Session, launch.TaskLaunchProof)
		if taskCustodyRefusal(err) {
			return wait.Errorf("the merge-queue removal of %s waits for current merger custody: %w", row.Issue, err)
		}
		if err != nil {
			return err
		}
		if !eligible {
			return r.mergeRemovalUndelivered(attributes, "Dispatch no longer holds the merger's launch eligible")
		}
		_, paused, err := st.OpenPause(ctx, r.dispatchProject)
		if err != nil {
			return err
		}
		release, released, err := st.ReadProjectRelease(ctx, r.project)
		if err != nil {
			return err
		}
		if paused || released && release.EndedAt.IsZero() {
			return wait.Errorf("the merge-queue removal of %s waits for its project to resume", row.Issue)
		}
		stoppedBy, err := st.IssueStopSource(ctx, row.Issue)
		if err != nil {
			return err
		}
		if stoppedBy != "" {
			return r.mergeRemovalUndelivered(attributes, fmt.Sprintf("the issue is stopped by %s", stoppedBy))
		}
		if err := r.reportSender(ctx, notify.Message{Target: launch.Session, SourceSession: dispatch.DaemonSession(r.dispatchProject),
			Text: payload.Message(row.Issue, payload.Repo), IdempotencyKey: record.OutboxPublishKey(row.ID, row.CreatedAt), LiveOnly: true}); err != nil {
			return err
		}
		r.log.Info("outbox merge-queue removal delivered to the merger", append(attributes, "claim", launch.Claim, "session", launch.Session)...)
		return nil
	})
	if errors.Is(err, supervise.ErrMachineBusy) || err == nil && !checking {
		return wait.Errorf("the merge-queue removal of %s waits for its merger's exact process and session", row.Issue)
	}
	return err
}

// mergeRemovalUndelivered records that the outbox is done with a merge-queue removal it does
// not deliver, and why.
func (r *outbox) mergeRemovalUndelivered(attributes []any, why string) error {
	r.log.Info("outbox merge-queue removal finished undelivered", append(attributes, "why", why)...)
	return nil
}
