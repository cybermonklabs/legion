package daemon

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// taskCancellationUnidentifiedLine is logged for a cancelled slot that names no plan write that
// cancelled it (cancellationOf). The architect is not told that cancellation, since any key the
// daemon could give it would be made up. It is a warning, said once for each cancelled state of
// the slot (unidentifiedCancellationMark), because nothing in the daemon can act on it.
const taskCancellationUnidentifiedLine = "dispatch task is cancelled with no plan write that cancelled it: " +
	"the architect is not told this cancellation, since no key tells it from another cancellation of its slot"

// unidentifiedCancellationMark keys the one warning for a cancelled slot that names no plan write.
// It is no identity of the cancellation and keys no notice. Dispatch raises the slot's readiness
// revision when it cancels the slot, so a slot restored and cancelled again without a plan write
// is warned of again.
func unidentifiedCancellationMark(issue string, slot dispatch.WorkflowTaskSlot) string {
	return issue + "/" + slot.Key + "/" + strconv.FormatInt(slot.ReadinessRevision, 10)
}

// cancellationOf reads the committed plan write that cancelled slot (dispatch.WorkflowTaskCancellation)
// as its notice carries it, the plan ID in canonical form. It reports false where the slot names no
// such write: no identity is made up for it, because a made-up one cannot later be told from a real
// one.
func cancellationOf(slot dispatch.WorkflowTaskSlot) (record.NoticeCancellation, bool) {
	cancelled := slot.Cancellation
	if cancelled == nil || cancelled.Version == nil || *cancelled.Version < 0 {
		return record.NoticeCancellation{}, false
	}
	plan, err := uuid.Parse(cancelled.PlanID)
	if err != nil {
		return record.NoticeCancellation{}, false
	}
	return record.NoticeCancellation{PlanID: plan.String(), Version: *cancelled.Version}, true
}

// cancellationMark is the key of the processed mark of the cancellation of the slot with slotKey by
// the plan write by (cancellationOf), which its notice also carries. Each committed cancellation has
// a key of its own, so a slot that is restored and cancelled again ends twice, also for the same
// reason, while every read of one cancellation shares its one key. A plan edit, an attempt or a
// launch changes neither part. The plan ID is a UUID and the version a number, so neither holds a
// slash and the slot key, which can, stays separable from the right.
func cancellationMark(issue, slotKey string, by record.NoticeCancellation) string {
	return issue + "/" + slotKey + "/cancellation/" + by.PlanID + "/" + strconv.FormatInt(by.Version, 10)
}

// settledEndMark is the key of the processed mark of a done or stopped end of the slot with slotKey.
// settled names that one end: for a done end the attempt whose result stands, for a stopped end the
// release that closed the slot. Dispatch's restore of a cancelled slot sets its attempt, its result
// attempt, its close and its release back to null (workflowstore's SyncTaskPlan), so a run after a
// restore is a new attempt, and a stop after it a new release. A slot that ends done, is removed,
// restored and ends done again therefore has two done ends under two keys, while every read of one
// end, before or after a later plan edit, shares one key. A later pass of a new attempt of the slot,
// and a later stop under a release of its own, are told the same way.
//
// An end that stands on neither names what it is instead. A completion without a commit has no
// attempt; Dispatch reads one only from a carried slot that is closed, which the restore opens, so
// it cannot recur on the slot. A done child issue has no attempt of the slot either: its end is the
// child's closure, named by the child issue and the issue.closed event that closed it
// (WorkflowIssueState.ClosedSeq), as "child-<issue>@<sequence>". Dispatch counts the events of each
// issue apart, so the sequence alone does not name a closure: a slot bound to another child that
// closed at the same sequence ends again. A child that a person reopens and that closes again ends
// a second time, under a key of its own, while a slot removed and restored while its child stays
// done keeps the one closure and the one end. A Dispatch that does not name the closing event gives
// "child-<issue>" alone, under which every closure of that child collapses onto its first. A closed
// slot with no release is told once.
//
// The outcome sits before the slot key, and settled after it. Neither an attempt nor a release, both
// UUIDs, nor the words that stand for them, nor a closure's issue key and sequence hold a slash, so
// the slot key, which can, stays separable from both sides.
func settledEndMark(issue, ended, slotKey, settled string) string {
	return issue + "/" + ended + "/" + slotKey + "/" + settled
}

// doneSettled names the done end of selected for settledEndMark.
func doneSettled(selected selectedTaskSettlement) string {
	switch child := selected.slot.Child; {
	case selected.attempt != "":
		return selected.attempt
	case selected.slot.CompletedWithoutCommit:
		return "without-commit"
	case child == nil || child.Issue == "":
		return "child"
	case child.ClosedSeq != nil:
		return "child-" + child.Issue + "@" + strconv.FormatInt(*child.ClosedSeq, 10)
	default:
		return "child-" + child.Issue
	}
}

// dispatchReadsDone reports whether Dispatch's board reads slot done, or reads it in no state.
// A pass stands as soon as it is recorded, so the finished rule (selectedTaskSettlements) also holds
// for a pass that a task attesting the slot can still fail by name, which ends that attempt and
// gives the slot another. Dispatch reads such a slot passed, not done (its
// TaskWorkflow.AttestationPending, which the board's state rests on), so a done end is queued only
// where the finished rule holds and Dispatch reads the slot done. The state alone does not decide:
// Dispatch reads every slot of a closed issue done, also a task that never ran. Where Dispatch gives
// no state, as one that does not serve it, or for a slot it did not project, the finished rule alone
// decides. That rule cannot see an attesting task still to come, and neither can a Dispatch that
// serves the state but predates AttestationPending, so Dispatch deploys before the daemon.
func dispatchReadsDone(slot dispatch.WorkflowTaskSlot) bool {
	return slot.State == "" || slot.State == "done"
}

// stoppedSettled names the stopped end of slot for settledEndMark.
func stoppedSettled(slot dispatch.WorkflowTaskSlot) string {
	if slot.ReleaseID != "" {
		return slot.ReleaseID
	}
	return "unreleased"
}

// closedResultAttempt is the attempt whose pass stands for slot, a slot Dispatch has closed, or nil
// where none does. selectedTaskSettlements names no attempt for such a slot: a close keeps the slot's
// attempt (CloseTask), while Dispatch reads an attempt current only while its slot is open
// (deriveAttempts), so its test that the held attempt is current fails. The result is read here the
// same way without that test: the one attempt of the slot whose pass stands, which must be the
// attempt the slot holds. Dispatch reads no person's wait on a closed slot current (taskWaitCurrent
// needs a launch it allows), so no wait holds it back.
func closedResultAttempt(snapshot dispatch.WorkflowSnapshot, slot dispatch.WorkflowTaskSlot) *dispatch.WorkflowAttempt {
	var result *dispatch.WorkflowAttempt
	for i := range snapshot.Attempts {
		attempt := &snapshot.Attempts[i]
		if attempt.TaskKey != slot.Key || !attempt.PassStands || attempt.ID == "" {
			continue
		}
		if result != nil {
			return nil
		}
		result = attempt
	}
	if result == nil || slot.Attempt == "" || result.ID != slot.Attempt {
		return nil
	}
	return result
}

// transientClose reports whether slot, a slot Dispatch has closed, is closed by a project release
// that the daemon will certainly open again, so that the close is no end of the task. A project
// release closes each slot its team holds under taskReleaseID("project", the release, ...)
// (closeIssueTasks), and opens it again once the claims it stops settle; where they do not, it leaves
// the slot closed (stopClaims, projectrelease_stop.go:198-200). The next boot ends every release no
// boot has ended (store EndProjectReleasesAtBoot, store/project_release.go:203-215), the set of
// releases a boot ended never drops one (EndedProjectReleaseIDs, :217-225; no row is deleted), and
// each reconcile of the issue, after this read, opens a closed slot under such a release whose team
// is the issue's task team (resumeProjectTaskReleases, task_reconcile.go:297-301,
// projectrelease_stop.go:153-187). An open that fails returns its error (projectrelease_stop.go:181-183),
// and the next reconcile tries again, so it is a retry, not a final close. The refusal that resume
// skips (:174-175) does not leave such a slot closed: Dispatch answers a close of a selected slot
// that is not cancelled, with the attempt it holds, under the release it is already closed under,
// with that close and no change (envoy workflowstore/task_custody.go:520-522, after the checks of
// api/workflow_tasks.go:375-388 and :440-442, which that slot meets). Only a boot ends a release, and
// a release can start while an earlier one that finished is still not ended (StartProjectRelease
// refuses only a pause). So a close under a release in that set, or under any release no boot has
// ended yet (UnendedProjectReleaseIDs), not the newest alone, is opened again at the latest after
// the next boot, and this is the test that code applies.
func (w *workflowRuntime) transientClose(ctx context.Context, snapshot dispatch.WorkflowSnapshot, slot dispatch.WorkflowTaskSlot) (bool, error) {
	if slot.ClosedAt == nil || slot.ReleaseID == "" || slot.Attempt == "" || slot.Cancelled || w.bootStore == nil {
		return false, nil
	}
	var releases []int64
	if w.releaseStopped != nil {
		releases = slices.Clone(w.releaseStopped.projectReleaseIDs)
	}
	unended, err := w.bootStore.UnendedProjectReleaseIDs(ctx, w.projectID)
	if err != nil {
		return false, err
	}
	releases = append(releases, unended...)
	if !slices.ContainsFunc(releases, func(id int64) bool {
		return taskReleaseID("project", id, snapshot.Issue, snapshot.Issue, slot) == slot.ReleaseID
	}) {
		return false, nil
	}
	team, err := w.bootStore.TaskTeamRun(ctx, snapshot.Issue)
	return err == nil && team != "" && team == slot.TeamRun, err
}

func (w *workflowRuntime) noticeTaskFinishes(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
	if w.records == nil || snapshot.Plan == nil || snapshot.PositionalPlan() {
		return nil
	}
	type taskEnd struct {
		slot         dispatch.WorkflowTaskSlot
		ended        string
		mark         string
		cancellation *record.NoticeCancellation
	}
	var ends []taskEnd
	var unidentified []dispatch.WorkflowTaskSlot
	for _, slot := range snapshot.Tasks {
		if !slot.Cancelled || slot.Key == "" || slot.ID == "" {
			continue
		}
		// Selecting an authored plan can supersede the generated default without
		// making a cancellation decision about each of its task suggestions.
		if strings.HasPrefix(slot.Key, "default/") && !slot.Authored && slot.CancelReason == nil {
			continue
		}
		by, identified := cancellationOf(slot)
		if !identified {
			unidentified = append(unidentified, slot)
			continue
		}
		ends = append(ends, taskEnd{slot: slot, ended: "cancelled", mark: cancellationMark(snapshot.Issue, slot.Key, by), cancellation: &by})
	}
	for _, selected := range selectedTaskSettlements(snapshot) {
		switch {
		case selected.slot.Key == "" || selected.Cancelled:
		case selected.Finished && !dispatchReadsDone(selected.slot):
			// Dispatch does not read the pass as the task's end yet: a task of the plan has still to
			// attest it, or Dispatch holds the slot for a release.
		case selected.Finished:
			ends = append(ends, taskEnd{slot: selected.slot, ended: "done",
				mark: settledEndMark(snapshot.Issue, "done", selected.slot.Key, doneSettled(selected))})
		case selected.slot.ClosedAt == nil:
		default:
			// A stop closes the slot and cancels nothing, so a stopped task settles as neither
			// finished nor cancelled. A closed slot is not always a stop. A completion without a
			// commit reads as finished while closed (Finished), and is told above. The daemon closes
			// a slot for a while and opens it again (transientClose); such a close is no end. A slot
			// that is closed for good ends by the work it has done: where its standing result has
			// done the task's work (taskWorkDone, the rule Finished applies to an open slot), the
			// task is done, told under that attempt, the key of its pass. A pass and a release read in
			// one snapshot, and a pass that Dispatch read as passed until the close, because a task
			// attesting it could still fail it, are told so, while a pass already told done finds its
			// mark spent. Any other close, by a stop before the pass or before its delivery, is a
			// stop, told under the release that closed the slot.
			transient, err := w.transientClose(ctx, snapshot, selected.slot)
			if err != nil {
				return err
			}
			if transient {
				continue
			}
			if result := closedResultAttempt(snapshot, selected.slot); result != nil && taskWorkDone(selected.task, selected.slot, result) {
				ends = append(ends, taskEnd{slot: selected.slot, ended: "done",
					mark: settledEndMark(snapshot.Issue, "done", selected.slot.Key, result.ID)})
				continue
			}
			ends = append(ends, taskEnd{slot: selected.slot, ended: "stopped",
				mark: settledEndMark(snapshot.Issue, "stopped", selected.slot.Key, stoppedSettled(selected.slot))})
		}
	}
	if len(ends) == 0 && len(unidentified) == 0 {
		return nil
	}
	var queued bool
	var warn []dispatch.WorkflowTaskSlot
	err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		// A task end is queued also where the root is done: an end outlives its root's close, and
		// the close a queued end holds is freed by its delivery, its give-up or its bound.
		issue, err := w.records.Issue(ctx, tx, snapshot.Issue)
		if err != nil || issue == nil {
			return err
		}
		for _, slot := range unidentified {
			fresh, err := w.records.MarkProcessed(ctx, tx, "dispatch-task-cancellation-unidentified", unidentifiedCancellationMark(snapshot.Issue, slot))
			if err != nil {
				return err
			}
			if fresh {
				warn = append(warn, slot)
			}
		}
		for _, end := range ends {
			// Each end has a mark of its own, so a later end that contradicts an earlier one still
			// reaches the architect: Dispatch can restore a cancelled slot, which then finishes or is
			// cancelled again. A cancellation is keyed by the plan write that committed it
			// (cancellationMark), and its notice carries that write. A done or stopped end is keyed by
			// the attempt or the release it settled on (settledEndMark), which a restore clears and
			// every read of that one end shares, so a repeat of one end still collapses onto its first
			// notice and payload while a second end of the same kind is told.
			// Record the first observation of each end with its outbox payload in one commit.
			fresh, err := w.records.MarkProcessed(ctx, tx, "dispatch-task-finished", end.mark)
			if err != nil {
				return err
			}
			if !fresh {
				continue
			}
			reason := fmt.Sprintf("Task %s of %s is %s.", end.slot.ID, snapshot.Issue, end.ended)
			if end.ended == "cancelled" && end.slot.CancelReason != nil {
				reason += " " + *end.slot.CancelReason
			}
			row, err := record.NewOutboxRow(snapshot.Issue, record.Notice{
				Kind: record.TaskFinishedNotice, Role: claim.RoleArchitect, Reason: reason,
				TaskFinished: &record.NoticeTaskFinished{Task: end.slot.ID, Generation: uint64(snapshot.Plan.Generation), Ended: end.ended,
					Cancellation: end.cancellation, Mark: end.mark},
			}, w.clockNow())
			if err != nil {
				return err
			}
			if err := w.records.Enqueue(ctx, tx, row); err != nil {
				return err
			}
			queued = true
		}
		return nil
	})
	if err == nil && queued {
		w.wakeOutbox(snapshot.Issue, record.OutboxKindNotice)
	}
	if err == nil {
		for _, slot := range warn {
			told := []any{"issue", snapshot.Issue, "task", slot.ID, "slot", slot.Key, "readiness_revision", slot.ReadinessRevision, "revision", snapshot.Revision}
			if cancelled := slot.Cancellation; cancelled == nil {
				told = append(told, "cancellation", "absent")
			} else {
				version := "absent"
				if cancelled.Version != nil {
					version = strconv.FormatInt(*cancelled.Version, 10)
				}
				told = append(told, "plan_id", cancelled.PlanID, "version", version)
			}
			w.log.Warn(taskCancellationUnidentifiedLine, told...)
		}
	}
	return err
}

// taskResultStands reports whether an attempt of the slot holds the selected result. Dispatch
// keeps that mark after a release, so it reads the same before and after the slot is closed.
func taskResultStands(snapshot dispatch.WorkflowSnapshot, key string) bool {
	return slices.ContainsFunc(snapshot.Attempts, func(attempt dispatch.WorkflowAttempt) bool {
		return attempt.TaskKey == key && attempt.PassStands
	})
}
