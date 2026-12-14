package daemon

// workspace_check.go is the workspace check that every release and close of an issue pod runs
// before it deletes a disk.

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/texts"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// checkIssueWorkspace is the first act of an idle pod's release: it asks the shim of the claim the
// release named (record.IssueWorkspaceCheck.Claim, else its role's own claim: checkedClaim) — a
// process still running in the pod, because this row runs before the `release` rows that stop
// them — to read whether the workspace every claim of the issue shares holds work that no branch
// or tag on origin holds (runtime.WorkspaceWorkReader, workspace.WorkRevset): a commit under a
// working copy or a local bookmark that no remote branch or tag reaches, or a change in the
// working copy. The shim runs the `jj` of the workspace it already works in, and it dies with its
// claim's process. The daemon keeps no copy of the workspace: a pod whose workspace holds such
// work is not released at all.
//
// It is the first act of the release of a pod no claim owns too, where that release deletes the
// disk (payload.Launcher, workflow.UnownedPodRelease's Read): no role process runs in that pod, so
// the pod's launcher makes the same read (runtime.PodWorkspaceReader, R6 of
// #5285), and a decline tells the issue's architect (declineFor).
//
// A read that finds nothing lets the release go on to its role stops and its teardown, which
// deletes the pod's disk: nothing on it is lost, since all of it is on origin. A read that finds
// work declines the release, and so does a read that fails, since it cannot show that the
// workspace holds nothing (declineRelease). The daemon pushes nothing on a role's behalf.
//
// A read that finds no path of the pod that can read the workspace (runtime.ErrNoWorkspaceReader,
// noReaderOf) declines the release too, under hold workspace_no_reader, and tells the issue's
// architect and the project's controller once for the pod (noReaderDecline); no timer reads such a
// pod again (pods.DeclineUnreadRetry is for an ordinary failed read alone). Its decline keeps the
// work an earlier read of the same pod found, which holds the pod for that work, and its notices
// name it. Where a person's confirmation that the workspace of that very pod can go holds
// (store.Store.ConfirmPodRelease, store.Store.PodReleaseConfirmationNow), the release goes on as
// after a clean read, authorized by that confirmation, which records that it let the release
// through (declineRelease). The teardown takes the pod the release was marked over or nothing
// (record.IssueRelease.PodUID).
//
// A read made in another pod than the one the release was marked over (readOtherPod), a fallback
// read through the pod's launcher or a read that found no reader among them, is evidence of that
// pod alone, and cancels the release before it decides anything.
//
// A check of a release that is over does nothing. One that finds the project paused cancels the
// release as before, and so does one that finds the pod given work since the release's mark — a
// wake, a start, a claim in a turn or a turn after the mark's newest — before any read
// (store.IssueReleaseCheck, ReleaseCausePaused and ReleaseCauseOvertaken).
func (r *outbox) checkIssueWorkspace(ctx context.Context, row record.OutboxRow, payload record.IssueWorkspaceCheck) error {
	if r.supervisor == nil {
		return errors.New("issue workspace check executor has no claim supervisor")
	}
	if _, ok := r.supervisor.deps.Runtime.(runtime.IssueReleaser); !ok {
		// A runtime with no shared issue resources has no pod to release, so nothing to read.
		return nil
	}
	if payload.LeftPodClose() {
		return r.checkLeftPodWorkspace(ctx, row, payload)
	}
	decision, err := r.trees.IssueReleaseCheck(ctx, r.project, row.Issue, row.ID)
	if err != nil {
		return err
	}
	switch decision.Act {
	case store.ReleaseOver:
		r.log.Info("outbox release workspace check finished without acting: the pod's release is over",
			"row", row.ID, "issue", row.Issue)
		return nil
	case store.ReleaseCancel:
		// The project is paused (ReleaseCausePaused): the pause deletes no pod, so the release
		// is cancelled before any role stops, whatever reached its roles first. Or the pod was
		// given work since the mark (ReleaseCauseOvertaken): a read beside that work could miss
		// what it makes, so the release is cancelled before the read, and the pass decides the
		// pod again.
		hold, why := releaseHold(decision.Cause)
		return r.cancelRelease(ctx, row.Issue, payload.Tree, hold, why)
	}
	// The read's moment is taken before it starts, so a turn that starts while it runs is a turn
	// after the decline it may record (pods.IdleDecline.Stands).
	readAt := r.now().UTC()
	work, failed := r.readIssueWorkspace(ctx, row.Issue, payload)
	if readOtherPod(payload, work, failed) {
		// The read was made in a pod that took the place of the one the release was marked over:
		// its answer is evidence of that pod alone, which no pass decided, so it declines nothing
		// and lets nothing through, and the release is cancelled for the next pass to decide
		// afresh.
		r.log.Info("outbox: the release's check read another pod than the one the release was marked over; the read is discarded and the release cancelled",
			"issue", row.Issue, "role", payload.Role, "launcher", payload.Launcher, "markedPod", payload.PodUID, "readPod", readPodOf(work, failed))
		hold, why := releaseHold(store.ReleaseCauseOvertaken)
		return r.cancelRelease(ctx, row.Issue, payload.Tree, hold, why)
	}
	if failed != nil || work.HoldsWork() {
		return r.declineRelease(ctx, row.Issue, payload, readAt, work, failed)
	}
	// The workspace holds none of the work an earlier decline named, so that decline goes: kept,
	// it would hold the pod for work the daemon's own newer read found gone, whatever becomes of
	// this release (store.Store.ForgetIdleDecline).
	if err := r.trees.ForgetIdleDecline(ctx, r.project, row.Issue); err != nil {
		return err
	}
	// The release goes on: after a launcher's read (payload.Launcher) to its teardown alone, since
	// it stops no role, and after a role's read to its role stops.
	r.log.Info("outbox: the release read the issue's workspace and found nothing that no branch or tag on origin holds; the release goes on",
		"issue", row.Issue, "role", payload.Role, "launcher", payload.Launcher, "head", work.Head)
	return nil
}

// readIssueWorkspace is the workspace check's one read, and the error of a read that could not be
// made: through the shim of the claim the check names (checkedClaim, runtime.WorkspaceWorkReader),
// or, for a check of a pod in which no role process runs (payload.Launcher), through the pod's
// launcher (runtime.PodWorkspaceReader), sent the merged heads the issue's record names
// (readWithMergedHeads). A runtime that cannot make the read is such an error, and so is a store
// that cannot answer the heads, on which the check declines as for any read that could not be made.
func (r *outbox) readIssueWorkspace(ctx context.Context, issue string, payload record.IssueWorkspaceCheck) (runtime.WorkspaceWork, error) {
	if payload.Launcher {
		reader, ok := r.supervisor.deps.Runtime.(runtime.PodWorkspaceReader)
		if !ok {
			return runtime.WorkspaceWork{}, errors.New("the runtime cannot have the pod's launcher read the issue workspace")
		}
		return readWithMergedHeads(ctx, r.trees, r.project, issue, func(heads []string) (runtime.WorkspaceWork, error) {
			return reader.PodWorkspaceWork(ctx, issue, payload.AllHeads, heads)
		})
	}
	reader, ok := r.supervisor.deps.Runtime.(runtime.WorkspaceWorkReader)
	if !ok {
		return runtime.WorkspaceWork{}, errors.New("the runtime cannot read the issue workspace")
	}
	token, err := r.checkedClaim(issue, payload)
	if err != nil {
		return runtime.WorkspaceWork{}, err
	}
	return readWithMergedHeads(ctx, r.trees, r.project, issue, func(heads []string) (runtime.WorkspaceWork, error) {
		return reader.WorkspaceWork(ctx, issue, token, heads)
	})
}

// checkedClaim is the claim a check that a role's shim reads (payload.Launcher false) reads
// through and tells of what it found: the claim the row names, the live claim that works the open
// step where that is not its role's own token (checkClaim, record.SuperviseClaimNamed), else the
// role's own token (record.ClaimOrOwn), which is also what a row the release before wrote names.
func (r *outbox) checkedClaim(issue string, payload record.IssueWorkspaceCheck) (claim.Token, error) {
	token, err := record.ClaimOrOwn(r.project, issue, payload.Role, payload.Claim)
	if err != nil {
		return "", fmt.Errorf("name the claim %s's workspace check reads through: %w", issue, err)
	}
	return token, nil
}

// readWithMergedHeads makes read, one read of issue's workspace, with the merged heads the record
// of issue names in project, read through st (store.Store.MergedHeads) right before it, which the
// read leaves out with their ancestors; the work of a read that succeeded carries them
// (runtime.WorkspaceWork.MergedHeads). A store that cannot answer them is the read's error, and
// read is not called: a read without them could count a merged pull request's final head as work.
func readWithMergedHeads(ctx context.Context, st interface {
	MergedHeads(ctx context.Context, project, issue string) ([]string, error)
}, project, issue string, read func(heads []string) (runtime.WorkspaceWork, error)) (runtime.WorkspaceWork, error) {
	heads, err := st.MergedHeads(ctx, project, issue)
	if err != nil {
		return runtime.WorkspaceWork{}, fmt.Errorf("the merged heads the record of %s names could not be read, so no read of its workspace was made: %w", issue, err)
	}
	work, err := read(heads)
	if err == nil {
		work.MergedHeads = heads
	}
	return work, err
}

// noReaderOf is the *runtime.NoWorkspaceReaderError a failed read is or wraps, and nil for every
// other read: a read that found no path of its pod that can read the workspace
// (runtime.ErrNoWorkspaceReader), which names that pod and the evidence. One that names no pod is
// an ordinary failed read, since no decline of a pod nobody named can be told or confirmed.
func noReaderOf(failed error) *runtime.NoWorkspaceReaderError {
	var noReader *runtime.NoWorkspaceReaderError
	if errors.As(failed, &noReader) && noReader.PodUID != "" {
		return noReader
	}
	return nil
}

// readPodOf is the pod a read was made in: the pod a read that found no reader names
// (noReaderOf), else the pod its answer names (runtime.WorkspaceWork.PodUID), a role's read and a
// fallback read through the pod's launcher included, and "" where neither names one.
func readPodOf(work runtime.WorkspaceWork, failed error) string {
	if noReader := noReaderOf(failed); noReader != nil {
		return noReader.PodUID
	}
	return work.PodUID
}

// readOtherPod is whether the check's read was made in another pod than the one the pass queued
// the check over (record.IssueWorkspaceCheck.PodUID): a pod took its place, and the read is
// evidence of that pod alone. It holds for a launcher's read, a role's read, the fallback read a
// role's shim that cannot read leads to, and a read that found no reader (readPodOf), alike. A
// check or a read that names no pod is no such read.
func readOtherPod(payload record.IssueWorkspaceCheck, work runtime.WorkspaceWork, failed error) bool {
	read := readPodOf(work, failed)
	return payload.PodUID != "" && read != "" && read != payload.PodUID
}

// readPod is the pod a check's clean read, or a person's confirmation over a read that found no
// reader, lets a teardown or a suspension take: the pod the read names (readPodOf), else the pod
// the check was queued over, and "" where neither is named, which binds none.
func readPod(payload record.IssueWorkspaceCheck, work runtime.WorkspaceWork, failed error) string {
	if pod := readPodOf(work, failed); pod != "" {
		return pod
	}
	return payload.PodUID
}

// releaseConfirmationNow is the confirmation that lets an act over issue's pod pod go on where the
// check's read found no path of that pod that can read the workspace, and whether one does: the
// newest confirmation of pod that holds against the issue's claims and decline now
// (store.Store.PodReleaseConfirmationNow), read in ctx's transaction, which holds the lifecycle
// serializer. Only a check that names the pod it was queued over, the pod the read names, can go
// on by one: a confirmation over a pod the pass could not name may let the act take another pod's
// disk (pods.IdleDecline.Confirmed reads it so too).
func (r *outbox) releaseConfirmationNow(ctx context.Context, issue string, payload record.IssueWorkspaceCheck, pod string) (store.PodReleaseConfirmation, bool, error) {
	if payload.PodUID == "" || payload.PodUID != pod {
		return store.PodReleaseConfirmation{}, false, nil
	}
	return r.trees.PodReleaseConfirmationNow(ctx, r.project, issue, pod)
}

// useReleaseConfirmation records that confirmed let act over issue's pod pod through, in ctx's
// transaction (store.Store.UsePodReleaseConfirmation), which is the transaction the act decides
// in: a confirmation that no longer holds there fails that transaction, so the act writes nothing.
// The record is of the act's decision: the teardown or the suspension it queues can still take
// nothing (releaseIssue, suspendIssue, holdsPod), and the record stays.
func (r *outbox) useReleaseConfirmation(ctx context.Context, issue, pod string, confirmed store.PodReleaseConfirmation, act store.PodReleaseAct) error {
	used, err := r.trees.UsePodReleaseConfirmation(ctx, r.project, issue, pod, confirmed.ID, act, r.now().UTC())
	if err != nil {
		return err
	}
	if !used {
		return fmt.Errorf("the confirmation %d of the release of %s's pod %s no longer holds for the %s", confirmed.ID, issue, pod, act)
	}
	return nil
}

// confirmationAttrs is what a line of an act a person's confirmation authorized names of it.
func confirmationAttrs(confirmed heldConfirmation) []any {
	return []any{"confirmation", confirmed.ID, "confirmedBy", confirmed.ConfirmedBy, "source", confirmed.Source,
		"confirmedAt", confirmed.ConfirmedAt}
}

// holdsPod is whether the runtime holds pod as issue's pod, read by a teardown or a suspension
// bound to the pod its check was queued over or read (releaseIssue, suspendIssue) under the
// runtime's pod lock, which orders it after any launch that replaced the pod. A runtime that
// cannot say holds it.
func (r *outbox) holdsPod(issue, pod string) bool {
	pods, ok := r.supervisor.deps.Runtime.(issuePods)
	if !ok {
		return true
	}
	now, read := pods.IssuePod(issue)
	return read && now == pod
}

// checkLeftPodWorkspace is the first act of the close of a pod whose issue left the workflow while
// its tree runs on (workflow.LeftPodClose): the close deletes the pod's disk, so the disk is read
// first, as the idle release reads it, through a live role where one runs in the pod, and through
// the pod's launcher where none does (payload.Launcher, R6 of #5285). A read that
// finds work that origin does not hold, or that fails, declines the close (declineFor,
// store.DeclineLeftPodClose): the pod stays with its roles as they are, the role read through, or
// for a launcher's read the issue's architect, is told once, and the rule holds the pod while the
// decline stands. Its hold carries the read's sentence as its detail, where a cancel's carries
// none, and is otherwise recorded as a cancel's is (cancelRelease), as is its line. A read that
// found work while a claim of the issue was in a turn, or had started one since the pass that
// queued the check (store.Store.LeftPodTurned), records nothing: that turn can have pushed the work,
// so the check finishes without acting and the next pass reads again (the Legion reviewer's point
// 2 on R6). A read that finds nothing queues the close's stops and the issue's
// Sandbox suspension (leftPodStopRows) in one transaction with a view read again
// (workflow.LeftPodCloseAfterCheck), so a role that started a turn since the pass that queued the
// check (payload.TurnStart) — one that ended while the read ran too — or that is in one or was
// given work now, is not stopped; the next pass decides that pod again. A clean read also forgets
// the decline on record, whose work it found gone, in that same transaction. The suspension takes
// the pod the read named, else the pod the check was queued over, or nothing (readPod,
// record.IssueSuspend.PodUID).
//
// A read that finds no path of the pod that can read the workspace (noReaderOf) declines the close
// under hold workspace_no_reader, or unowned_workspace_no_reader for a launcher's check, and tells
// the issue's architect and the project's controller once for the pod (noReaderDecline). Where a
// person's confirmation that the workspace of that pod can go holds, read in the check's own
// transaction (releaseConfirmationNow), the close goes on as after a clean read, over that pod
// alone, and the confirmation records there that it let the close through
// (useReleaseConfirmation), whatever the suspension then takes.
//
// The check takes the lifecycle serializer (treelifecycle.Serialize) before it touches a row of the
// issue, as every writer of the issue's lifecycle does: a clean read that deleted the decline row
// before ReleaseIdleIssueTx took the serializer would hold that row while waiting for the serializer,
// and a decline written under the serializer by the lane that holds the row now would wait for that
// row, a deadlock. The decline itself, and the claim states a launcher's decline names, are read
// before the transaction.
//
// Either way the check finishes its own row in the transaction that records what it decided
// (FinishLeasedOutbox), so that transaction commits only while this run's lease holds the row: a
// run whose lease another lane took writes nothing, and the lane that holds the row decides the
// close. And a check whose commit outcome is unknown leaves no row to run again: the stops it
// committed run on the lane, and a retry would read the workspace after they took the role's shim
// away, and decline a close already done, under a hold that no pass ends, since no pass visits a
// pod with no Sandbox.
func (r *outbox) checkLeftPodWorkspace(ctx context.Context, row record.OutboxRow, payload record.IssueWorkspaceCheck) error {
	readAt := r.now().UTC()
	work, failed := r.readIssueWorkspace(ctx, row.Issue, payload)
	if readOtherPod(payload, work, failed) {
		// The read was made in a pod that took the place of the one the close was queued over:
		// its answer is evidence of that pod alone. The close marked nothing, so the check
		// finishes without acting and the next pass decides the pod that is there.
		r.log.Info("outbox: the close's check read another pod than the one the close of a left pod was queued over; the read is discarded",
			"issue", row.Issue, "role", payload.Role, "launcher", payload.Launcher, "queuedPod", payload.PodUID, "readPod", readPodOf(work, failed))
		return nil
	}
	now := r.now().UTC()
	noReader := noReaderOf(failed)
	declines := failed != nil || work.HoldsWork()
	var decline store.IdleReleaseDecline
	var hold workflow.IdleHold
	var why string
	if declines {
		var err error
		if decline, hold, why, err = r.declineFor(ctx, row.Issue, payload, readAt, work, failed); err != nil {
			return err
		}
	}
	return store.Transact(ctx, r.trees.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := treelifecycle.Serialize(ctx, tx); err != nil {
			return err
		}
		// A read that found no reader goes on as a clean read where a person's confirmation of
		// that very pod holds now, read under the serializer this transaction holds.
		var confirmed store.PodReleaseConfirmation
		var byConfirmation bool
		if noReader != nil {
			var err error
			if confirmed, byConfirmation, err = r.releaseConfirmationNow(ctx, row.Issue, payload, noReader.PodUID); err != nil {
				return err
			}
		}
		if declines && !byConfirmation {
			// A turn that ran beside the read can have pushed the work the read found: a decline
			// from it would hold the pod as holding that work until another turn, and for good
			// once the claims stop (pods.IdleDecline.HoldsUnpushedWork). The read is discarded,
			// and the next pass reads again, as a clean read beside such a turn is
			// (workflow.LeftPodCloseAfterCheck).
			turned, err := r.trees.LeftPodTurned(ctx, r.project, row.Issue, payload.TurnStart)
			if err != nil {
				return err
			}
			if turned {
				store.OnCommit(ctx, func() {
					r.log.Info("outbox: the close of the pod of an issue that left the workflow read work while a turn of its claims ran beside the read; the read is discarded, and the next pass reads again",
						"issue", row.Issue, "reason", why, "role", payload.Role, "launcher", payload.Launcher)
				})
				return r.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken)
			}
			told, err := r.trees.DeclineLeftPodClose(ctx, r.project, row.Issue, decline)
			if err != nil {
				return err
			}
			if err := store.RecordPodHoldTx(ctx, tx, store.PodHold{Project: r.project, Issue: row.Issue,
				Reason: hold.String(), Detail: why, At: r.now().UTC()}); err != nil {
				return err
			}
			store.OnCommit(ctx, func() {
				line := "outbox: the close of the pod of an issue that left the workflow is declined, and the pod stays with its workspace"
				if decline.NoReader != nil {
					line = "outbox: the close of the pod of an issue that left the workflow is declined: no path of the pod can read its workspace, so the pod stays with its workspace and no timer reads it again"
				}
				r.log.Info(line, "issue", row.Issue, "hold", hold.String(), "reason", why, "pod", decline.PodUID, "role", payload.Role,
					"launcher", payload.Launcher, "told", told)
			})
		} else {
			if err := r.trees.ForgetIdleDecline(ctx, r.project, row.Issue); err != nil {
				return err
			}
			closed, err := r.trees.ReleaseIdleIssueTx(ctx, tx, r.project, row.Issue, leftPodStopsAfterCheck(now, payload.TurnStart, readPod(payload, work, failed)))
			if err != nil {
				return err
			}
			if byConfirmation && closed {
				if err := r.useReleaseConfirmation(ctx, row.Issue, noReader.PodUID, confirmed, store.PodReleaseLeftPodClose); err != nil {
					return err
				}
			}
			store.OnCommit(ctx, func() {
				if byConfirmation {
					r.log.Info("outbox: no path of the pod can read the workspace of an issue that left the workflow, and a person confirmed that the workspace can go; the close goes on, authorized by that confirmation",
						append([]any{"issue", row.Issue, "pod", noReader.PodUID, "role", payload.Role, "launcher", payload.Launcher, "closing", closed},
							confirmationAttrs(heldConfirmationOf(confirmed))...)...)
					return
				}
				r.log.Info("outbox: the close of the pod of an issue that left the workflow read its workspace and found nothing that no branch or tag on origin holds",
					"issue", row.Issue, "role", payload.Role, "launcher", payload.Launcher, "head", work.Head, "closing", closed)
			})
		}
		// The check's row is finished twice: here, fenced on this run's lease, so a lease another
		// lane holds fails the whole transaction (record.ErrOutboxLeaseLost); and once the check
		// returns, by the lane's own finish (outbox.finish), whose FinishOutbox then deletes
		// nothing and answers nil.
		return r.records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken)
	})
}

// declineFor is the decline a workspace check records for what its read found (work, failed nil)
// or for a read that failed (failed), and the hold and the sentence it is recorded under: the
// decline of a pod no path can read (noReaderDecline) where the read found no reader, whichever
// path made it, whose notices name the work the decline on record holds for that pod
// (store.Store.DeclinedWorkOf); the silent decline of the read of every head of an unused
// post-pause pod's disk (silentKeptDecline, under the unowned_ names) where payload.AllHeads, the
// pod's launcher's (keptDecline) where payload.Launcher, else the claim's the check read through
// (roleDecline).
func (r *outbox) declineFor(ctx context.Context, issue string, payload record.IssueWorkspaceCheck, readAt time.Time, work runtime.WorkspaceWork, failed error) (store.IdleReleaseDecline, workflow.IdleHold, string, error) {
	if noReader := noReaderOf(failed); noReader != nil {
		act, role := store.PodReleaseIdleRelease, payload.Role
		if payload.LeftPodClose() {
			act = store.PodReleaseLeftPodClose
		}
		if payload.Launcher || role == "" {
			role = claim.RoleArchitect
		}
		hold, why := declineHold(payload.Launcher, work, failed)
		kept, err := r.supervisor.store.DeclinedWorkOf(ctx, r.project, issue, noReader.PodUID)
		if err != nil {
			return store.IdleReleaseDecline{}, hold, why, err
		}
		decline, err := noReaderDecline(issue, role, act, readAt, noReader, kept)
		return decline, hold, why, err
	}
	if payload.AllHeads {
		decline := silentKeptDecline(readPod(payload, work, failed), readAt, work, failed)
		hold, why := declineHold(true, work, failed)
		return decline, hold, why, nil
	}
	if payload.Launcher {
		return r.keptDecline(ctx, issue, readAt, work, failed)
	}
	return r.roleDecline(issue, payload, readAt, work, failed)
}

// silentKeptDecline is the Kept decline of the read at at of pod (declineOf) that tells nobody: it
// names the issue's architect and carries no message. The read of every head of the disk of a pod
// a pause's hold stands on while the pod is unused records it, whether the unowned release's check
// made that read (declineFor) or an update round's (recordPodKept): a notice would wake the
// architect the pause stopped, only to tell it of a disk the pod keeps.
func silentKeptDecline(pod string, at time.Time, work runtime.WorkspaceWork, failed error) store.IdleReleaseDecline {
	decline := declineOf(claim.RoleArchitect, pod, at, work, failed)
	decline.Kept = true
	return decline
}

// declineOf is what every decline records of its read: its moment, readAt, the moment the read
// began, so a turn that started while the read ran — one that may have pushed the work the read
// found — is a turn after the decline, which ends it (pods.IdleDecline.Stands); the role told;
// the reason, pods.DeclineUnpushedWork or, for a read that failed, pods.DeclineWorkspaceUnread;
// the pod; and for a read that could read, the work it found.
func declineOf(role claim.Role, pod string, readAt time.Time, work runtime.WorkspaceWork, failed error) store.IdleReleaseDecline {
	decline := store.IdleReleaseDecline{At: readAt, Role: role, Reason: pods.DeclineUnpushedWork, PodUID: pod}
	if failed != nil {
		decline.Reason = pods.DeclineWorkspaceUnread
		return decline
	}
	decline.Head, decline.Commits, decline.Changed = work.Head, work.Count, work.Changed
	return decline
}

// declineHold is the hold a declined check keeps its pod under, and the sentence the hold record
// and the log line carry: what the read found (declineReason), that it found no path of the pod
// that can read the workspace (noReaderReason), or that it failed and why. A pod a live role runs
// in is held under the idle release's names, whose spelling is the decline's reason (workflow's
// idleHoldNames), and a pod no role runs in, whose launcher read it (unowned, keptDecline), under
// the unowned_ names, so a reader of the records can tell the two apart.
func declineHold(unowned bool, work runtime.WorkspaceWork, failed error) (workflow.IdleHold, string) {
	noReader := noReaderOf(failed)
	switch {
	case noReader != nil && unowned:
		return workflow.IdleHoldUnownedWorkspaceNoReader, noReaderReason(noReader)
	case noReader != nil:
		return workflow.IdleHoldWorkspaceNoReader, noReaderReason(noReader)
	case failed != nil && unowned:
		return workflow.IdleHoldUnownedWorkspaceUnread, unreadReason(failed)
	case failed != nil:
		return workflow.IdleHoldWorkspaceUnread, unreadReason(failed)
	case unowned:
		return workflow.IdleHoldUnownedUnpushedWork, declineReason(work)
	}
	return workflow.IdleHoldUnpushedWork, declineReason(work)
}

// The two openings of what the hold record and the log line say of a read that found no path of
// its pod that can read the workspace (noReaderReason), each a format of the pod: a role's shim of
// the pod refused the read (runtime.NoWorkspaceReaderError.ShimRefused), or no shim was asked. The
// state cuts a hold's detail to 200 characters (podHold.detail), and the opening comes first, so
// the detail begins with the phrase of its case when the workspace check writes the hold, until
// the next idle pass writes the hold again with an empty detail.
const (
	noReaderShimsRefused = "the role shims of pod %s cannot read the workspace: "
	noReaderNoShimAsked  = "no role shim of pod %s was asked to read the workspace: "
)

// noReaderReason is what the hold record and the log line say of a read that found no path of
// its pod that can read the workspace: the opening of its case (noReaderShimsRefused,
// noReaderNoShimAsked), with the pod, then each sentence of the evidence as data
// (quotedEvidence).
func noReaderReason(noReader *runtime.NoWorkspaceReaderError) string {
	opening := noReaderNoShimAsked
	if noReader.ShimRefused {
		opening = noReaderShimsRefused
	}
	return fmt.Sprintf(opening, noReader.PodUID) + quotedEvidence(noReader.Evidence)
}

// quotedEvidence is the evidence of a read that found no reader (runtime.NoWorkspaceReaderError's
// Evidence), one sentence for each reader the runtime could not use, each kept as a failed read's
// error is kept (farSideQuoted): the sentences carry a shim's words from the pod, and a notice
// carries them to the controller, which publishes its reason.
func quotedEvidence(evidence []string) string {
	if len(evidence) == 0 {
		return "the runtime named no reader"
	}
	quoted := make([]string, len(evidence))
	for i, line := range evidence {
		quoted[i] = farSideQuoted(line)
	}
	return strings.Join(quoted, ", ")
}

func noReaderDecline(issue string, role claim.Role, act store.PodReleaseAct, readAt time.Time, noReader *runtime.NoWorkspaceReaderError,
	kept store.DeclinedWork, rounds ...noReaderRound) (store.IdleReleaseDecline, error) {
	facts := noReaderNotice(issue, act, noReader, kept)
	for _, round := range rounds {
		facts.Round, facts.Drift, facts.PostPause, facts.WaitingRoles = round.id, round.drift, round.postPause, round.waiting
	}
	notice, err := record.NoticeOf(facts)
	if err != nil {
		return store.IdleReleaseDecline{}, fmt.Errorf("build the notice of %s's unreadable pod: %w", issue, err)
	}
	architect, err := record.NewOutboxRow(issue, notice, readAt)
	if err != nil {
		return store.IdleReleaseDecline{}, fmt.Errorf("encode the architect's notice of %s's pod that no path can read: %w", issue, err)
	}
	controller, err := record.NewOutboxRow(issue, record.ControllerNotice(notice), readAt)
	if err != nil {
		return store.IdleReleaseDecline{}, fmt.Errorf("encode the controller's notice of %s's pod that no path can read: %w", issue, err)
	}
	evidence := make([]string, len(noReader.Evidence))
	for i, line := range noReader.Evidence {
		evidence[i] = storetext.FarSideErrorEnds(line)
	}
	return store.IdleReleaseDecline{At: readAt, Role: role, Reason: pods.DeclineWorkspaceNoReader, PodUID: noReader.PodUID,
		NoReader: &store.WorkspaceNoReader{Operation: act, Evidence: evidence,
			Architect:  store.IdleReleaseRow{Kind: string(architect.Kind), Payload: architect.Payload},
			Controller: store.IdleReleaseRow{Kind: string(controller.Kind), Payload: controller.Payload}}}, nil
}

type noReaderRound struct {
	id, drift string
	postPause bool
	waiting   []claim.Role
}

func noReaderNotice(issue string, act store.PodReleaseAct, noReader *runtime.NoWorkspaceReaderError, kept store.DeclinedWork) texts.WorkspaceNoReaderRecord {
	evidence := make([]string, len(noReader.Evidence))
	for i, line := range noReader.Evidence {
		evidence[i] = farSideQuoted(line)
	}
	shows := texts.NoReaderUnasked
	switch noReaderCaseOf(noReader, kept) {
	case noReaderKeptWork:
		shows = texts.NoReaderKeptWork
	case noReaderRefused:
		shows = texts.NoReaderShimRefused
	}
	return texts.WorkspaceNoReaderRecord{NoticeHead: texts.NoticeHead{Kind: texts.WorkspaceNoReader, Issue: issue},
		Pod: noReader.PodUID, Operation: string(act), ShimRefused: noReader.ShimRefused, Evidence: evidence,
		KeptHead: kept.Head, KeptCommits: kept.Commits, KeptChanged: kept.Changed, Case: shows}
}

// noReaderCase is what a read that found no reader shows, which picks the steps of each notice of
// that read (noReaderCaseOf).
type noReaderCase int

const (
	// noReaderKeptWork is a read of a pod whose decline keeps work that an earlier read found
	// (store.DeclinedWork.Holds): a role pushes that work, and nobody asks a person.
	noReaderKeptWork noReaderCase = iota
	// noReaderRefused is a read that a role's shim refused (runtime.NoWorkspaceReaderError.ShimRefused),
	// of a pod whose decline keeps no work: a person decides whether the pod may go.
	noReaderRefused
	// noReaderUnasked is a read that asked no role's shim, of a pod whose decline keeps no work: a
	// role started in the pod has its shim read the workspace before anyone asks a person.
	noReaderUnasked
)

// noReaderCaseOf is what the read noReader shows of a pod whose decline on record keeps kept.
func noReaderCaseOf(noReader *runtime.NoWorkspaceReaderError, kept store.DeclinedWork) noReaderCase {
	switch {
	case kept.Holds():
		return noReaderKeptWork
	case noReader.ShimRefused:
		return noReaderRefused
	}
	return noReaderUnasked
}

// unreadReason is what the hold record and the log line say of a read that failed (readError).
func unreadReason(failed error) string {
	return "the workspace could not be read: " + readError(failed)
}

// readError is a failed workspace read's error as the daemon keeps it, in a notice, a hold record
// and a log line: the far side's text, bounded keeping both its ends (storetext.FarSideErrorEnds),
// since the process that made the read cut its middle out and kept its end for its note on a git
// lock (shimwire.CutAnswerError), and quoted
// (strconv.Quote). The text is the pod's: jj's words about files a role writes, or a path a role
// wrote that the guard refusing the read names (workspace's sharedRepository). A notice carries it
// in its `read_error` field (texts.WorkspaceKeptRecord, texts.WorkspaceTakenRecord, which carry no
// reason) to the issue's architect and, in its place, to the controller, which relays the notice's
// fields and quotes `read_error` as the pod's text, so it goes as one quoted string, which no line
// of it can leave.
func readError(failed error) string {
	return farSideQuoted(failed.Error())
}

// farSideQuoted is text, a far side's text, as a notice, a hold record and a log line carry it:
// bounded keeping both its ends (storetext.FarSideErrorEnds), since the process that made a read
// cut its middle out and kept its end for its note on a git lock (shimwire.CutAnswerError), and
// quoted (strconv.Quote).
func farSideQuoted(text string) string {
	return strconv.Quote(storetext.FarSideErrorEnds(text))
}

// roleDecline is the decline of a check read through the shim of a live claim of payload.Role, the
// claim the check names (checkedClaim). Its pod is the one the runtime holds for the issue now, so
// a later pass can tell a decline taken in a pod a relaunch since replaced
// (pods.IdleDecline.Stands). That claim is told that the release waits for its push
// (declineMessage): two claims of one issue can hold one role (record.WorkerClaim: a numbered agent
// `<role>-<n>` of it beside the role's own claim) — so the role alone could tell the other one. The
// decline itself stays keyed by its role. The store queues that message only where the decline
// names other work than the decline on record (store's recordDecline). A read that failed tells
// nobody, since there is nothing the claim can push on its word; it is a log line and a hold
// record, and the decline lets the pass ask again after an hour (pods.DeclineUnreadRetry).
func (r *outbox) roleDecline(issue string, payload record.IssueWorkspaceCheck, readAt time.Time, work runtime.WorkspaceWork, failed error) (store.IdleReleaseDecline, workflow.IdleHold, string, error) {
	pod := ""
	if podRuntime, ok := r.supervisor.deps.Runtime.(issuePods); ok {
		if uid, read := podRuntime.IssuePod(issue); read {
			pod = uid
		}
	}
	decline := declineOf(payload.Role, pod, readAt, work, failed)
	hold, why := declineHold(false, work, failed)
	if failed != nil {
		return decline, hold, why, nil
	}
	token, err := r.checkedClaim(issue, payload)
	if err != nil {
		return store.IdleReleaseDecline{}, hold, "", err
	}
	told, err := record.NewRoleMessage(string(token), declinedRecord(issue, work), texts.UrgencyOf(texts.IdleReleaseDeclined, payload.Role, texts.Variant{}))
	if err != nil {
		return store.IdleReleaseDecline{}, hold, "", fmt.Errorf("build the message of %s's declined release: %w", issue, err)
	}
	message, err := record.NewOutboxRow(issue, told, readAt)
	if err != nil {
		return store.IdleReleaseDecline{}, hold, "", fmt.Errorf("encode the message of %s's declined release: %w", issue, err)
	}
	decline.Message = &store.IdleReleaseRow{Kind: string(message.Kind), Payload: message.Payload}
	return decline, hold, why, nil
}

// keptDecline is the decline of a check the pod's launcher read (R6 of #5285): no
// role process runs in the pod, so no live role is there to tell. The decline is Kept and names the
// pod the launcher read (runtime.WorkspaceWork.PodUID), since a pod that took its place since holds
// another disk. Its role is the issue's architect, whose workspace-kept notice (keptNotice) is its
// message: it names each claim's state and what the read found, a failed read's error included, and
// the store queues it once for each pod (store's recordDecline), whether the read found work or
// failed. Its hold is recorded under the unowned_ names (declineHold).
func (r *outbox) keptDecline(ctx context.Context, issue string, readAt time.Time, work runtime.WorkspaceWork, failed error) (store.IdleReleaseDecline, workflow.IdleHold, string, error) {
	hold, why := declineHold(true, work, failed)
	claims, err := r.trees.ClaimStatesIn(ctx, r.project, issue)
	if err != nil {
		return store.IdleReleaseDecline{}, hold, "", err
	}
	decline, err := keptNoticeDecline(issue, work.PodUID, readAt, work, failed, keptNotice(issue, work.PodUID, claims, work, failed))
	if err != nil {
		return store.IdleReleaseDecline{}, hold, "", err
	}
	return decline, hold, why, nil
}

// keptNoticeDecline is the Kept decline of the read at readAt of issue's pod, pod
// (silentKeptDecline), with the message that tells the issue's architect: its workspace-kept notice
// (record.WorkspaceKeptNotice), whose record is notice. It is the decline of a pod whose launcher
// read it (keptDecline), and the record of an
// update round's keep that tells no open phase's worker (recordPodKept). The store queues the
// notice once for each pod (store's recordDecline).
func keptNoticeDecline(issue, pod string, readAt time.Time, work runtime.WorkspaceWork, failed error, notice texts.WorkspaceKeptRecord) (store.IdleReleaseDecline, error) {
	told, err := record.NoticeOf(notice)
	if err != nil {
		return store.IdleReleaseDecline{}, fmt.Errorf("encode the notice of %s's kept pod: %w", issue, err)
	}
	message, err := record.NewOutboxRow(issue, told, readAt)
	if err != nil {
		return store.IdleReleaseDecline{}, fmt.Errorf("encode the notice of %s's kept pod: %w", issue, err)
	}
	decline := silentKeptDecline(pod, readAt, work, failed)
	decline.Message = &store.IdleReleaseRow{Kind: string(message.Kind), Payload: message.Payload}
	return decline, nil
}

// declineRelease ends a release whose workspace check found work that no branch or tag on origin
// holds on a working copy or a local bookmark (failed nil), or could not read the workspace
// (failed, the read's error). A decline at the check's first attempt cancels the release before any
// role stopped, so the pod stays exactly as it was; where that attempt failed and the same pass's
// role stop has run, a later attempt's decline queues each stopped role's resume, as a cancel does.
// In the cancel's own transaction the store records the decline
// (store.DeclineIssueRelease, declineFor), which the idle rule reads to keep the pod under that
// reason with no new mark and no new read while it stands (pods.IdleDecline.Stands). So a pod that
// keeps its work is asked once, and its role is told once: a read after a turn that finds the same
// work keeps the decline and tells nobody. A decline made while the project is paused, where the
// release had stopped a role, records each such role as stopped by the pause rather than resuming
// it, holds the pod and arms the open phase's worker's backstop as a cancel does, by the same rule
// (pausedCancel, outbox.getsBackstop). Its hold carries the read's sentence as its detail, where a
// cancel's carries none, and is otherwise recorded as a cancel's is (cancelRelease), as is its line.
//
// A read that found no path of the pod that can read the workspace (noReaderOf) is decided in that
// transaction first, under the lifecycle serializer: where a person's confirmation of that pod
// holds (releaseConfirmationNow), the release goes on as after a clean read, the decline on record
// is forgotten and the confirmation records that it let the idle release through
// (useReleaseConfirmation), whatever the teardown then takes, and the line says the release goes
// on by that confirmation. Otherwise the decline is recorded
// with the read's record and its two notices (noReaderDecline), and the role is told nothing.
func (r *outbox) declineRelease(ctx context.Context, issue string, payload record.IssueWorkspaceCheck, readAt time.Time, work runtime.WorkspaceWork, failed error) error {
	decline, hold, why, err := r.declineFor(ctx, issue, payload, readAt, work, failed)
	if err != nil {
		return err
	}
	return store.Transact(ctx, r.trees.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if decline.NoReader != nil {
			// The serializer comes before the decline row is touched, as in every writer of the
			// issue's lifecycle (checkLeftPodWorkspace says why).
			if err := treelifecycle.Serialize(ctx, tx); err != nil {
				return err
			}
			confirmed, ok, err := r.releaseConfirmationNow(ctx, issue, payload, decline.PodUID)
			if err != nil {
				return err
			}
			if ok {
				if err := r.trees.ForgetIdleDecline(ctx, r.project, issue); err != nil {
					return err
				}
				if err := r.useReleaseConfirmation(ctx, issue, decline.PodUID, confirmed, store.PodReleaseIdleRelease); err != nil {
					return err
				}
				store.OnCommit(ctx, func() {
					r.log.Info("outbox: no path of the pod can read the issue's workspace, and a person confirmed that the workspace can go; the release goes on, authorized by that confirmation",
						append([]any{"issue", issue, "pod", decline.PodUID, "role", payload.Role, "launcher", payload.Launcher},
							confirmationAttrs(heldConfirmationOf(confirmed))...)...)
				})
				return nil
			}
		}
		declined, err := r.trees.DeclineIssueRelease(ctx, r.project, issue, decline, r.releaseResume(issue, payload.Tree), record.OutOfWorkflow,
			r.pausedCancel())
		if err != nil {
			return err
		}
		if !declined.Declined {
			store.OnCommit(ctx, func() {
				r.log.Info("outbox release workspace check finished without acting: the pod's release was over when it declined",
					"issue", issue, "hold", hold.String(), "reason", why)
			})
			return nil
		}
		if err := store.RecordPodHoldTx(ctx, tx, store.PodHold{Project: r.project, Issue: issue,
			Reason: hold.String(), Detail: why, At: r.now().UTC()}); err != nil {
			return err
		}
		store.OnCommit(ctx, func() {
			// A launcher's decline (payload.Launcher) is of the release of a pod no claim owns,
			// told to the issue's architect once for the pod; a role's tells that role, and no
			// release is asked again until a role of the issue starts a turn. A decline of a pod
			// no path can read tells the issue's architect and the project's controller once for
			// the pod, and no timer asks again.
			line := "outbox: the release of an issue's pod is declined, and the pod stays with its workspace"
			if decline.NoReader != nil {
				line = "outbox: the release of an issue's pod is declined: no path of the pod can read its workspace, so the pod stays with its workspace and no timer reads it again"
			}
			r.log.Info(line, "issue", issue, "hold", hold.String(), "reason", why, "pod", decline.PodUID, "role", payload.Role,
				"launcher", payload.Launcher, "told", declined.Told)
		})
		return nil
	})
}

// declineReason is what the hold record and the log line say a read that found work found: the
// count of commits on a working copy or a local bookmark that no branch or tag on origin holds, and
// whether the working copy holds a change, on the working-copy commit the read was made at; then
// the commits it named, the first shimwire.MaxWorkspaceWorkCommits of that count
// (runtime.WorkspaceWork.Commits), and the merged heads the read was sent
// (runtime.WorkspaceWork.MergedHeads). So a reader of the log or the record can tell which commits
// held the pod, and against which heads: a commit that is one of those heads or an ancestor of one
// is a read that did not leave it out.
func declineReason(work runtime.WorkspaceWork) string {
	return fmt.Sprintf("%d commit(s) not on origin, working-copy change %t, head %s, commits %s, merged heads sent %s",
		work.Count, work.Changed, work.Head, commitList(work.Commits), commitList(work.MergedHeads))
}

func commitList(ids []string) string {
	if len(ids) == 0 {
		return "none"
	}
	return fmt.Sprint(ids)
}

// declinedRecord is what the role is told when the release's check finds work in the workspace
// that origin does not hold (texts.IdleReleaseDeclinedRecord): the change in the working copy with
// the commit it sits on, and the commits that origin does not hold by count and by id, the others
// counted where the read named fewer than it found. That the release waits for the role's push,
// that the daemon pushes nothing and what the role does are its prompt's passage on the kind. The
// commit ids are 40 hexadecimal digits each, since the daemon reads no other answer from the shim
// (shimwire.WorkspaceWorkResult.Validate).
func declinedRecord(issue string, work runtime.WorkspaceWork) texts.IdleReleaseDeclinedRecord {
	found := workFoundOf(work, nil)
	return texts.IdleReleaseDeclinedRecord{RoleHead: texts.RoleHead{Kind: texts.IdleReleaseDeclined, Issue: issue},
		Changed: found.Changed, Head: found.Head, Commits: found.Commits, CommitIDs: found.CommitIDs, MoreCommitIDs: found.MoreCommitIDs}
}

// workFoundOf is what a read of an issue's workspace found, as the notices and messages of a kept
// pod and of a replaced one name it (texts.WorkFound): the change in the working copy with the
// commit it sits on, the count of the commits on a working copy or a local bookmark that no branch
// or tag on origin holds with the ids the read named (up to shimwire.MaxWorkspaceWorkCommits of
// them) and the count of the others, or, for a read that failed (failed), only its error as the
// daemon keeps it (readError). The commit ids are 40 hexadecimal digits each, since the daemon
// reads no other answer from the shim (shimwire.WorkspaceWorkResult.Validate).
func workFoundOf(work runtime.WorkspaceWork, failed error) texts.WorkFound {
	if failed != nil {
		return texts.WorkFound{ReadError: readError(failed)}
	}
	found := texts.WorkFound{Changed: work.Changed, Commits: work.Count, CommitIDs: work.Commits}
	if work.Changed {
		found.Head = work.Head
	}
	if work.Count > len(work.Commits) {
		found.MoreCommitIDs = work.Count - len(work.Commits)
	}
	return found
}

// claimStatesOf is claims as a notice of a pod names them: the role and the state of each claim of
// the issue, in the order the store gives them.
func claimStatesOf(claims store.ClaimStates) []texts.ClaimState {
	states := make([]texts.ClaimState, len(claims))
	for i, c := range claims {
		states[i] = texts.ClaimState{Role: c.Role, State: string(c.State)}
	}
	return states
}

// keptNotice is the issue's architect's workspace-kept notice (texts.WorkspaceKeptRecord) for a
// pod in which no role process runs: the pod's launcher read its workspace before the delete and
// found work that no branch or tag on origin holds (failed nil), or could not read it (failed).
// It names the pod, what the read found or why it failed and the state of each claim of the issue
// (keptRecord). That the daemon pushes and saves nothing, what ends the keep and how the work is
// pushed are the architect's prompt's.
func keptNotice(issue, pod string, claims store.ClaimStates, work runtime.WorkspaceWork, failed error) texts.WorkspaceKeptRecord {
	return keptRecord(issue, texts.KeepLauncher, pod, "", claims, work, failed)
}

// keptRecord is the workspace-kept record of issue's pod in the one shape every keep of a pod
// gives it (keptNotice, roundKeptNotice): what made the read (keep, a texts.Keep word), the pod,
// the drift where the read was made for one (drift, "" for none), what the read found or why it
// failed, and the state of each claim of the issue, none where the daemon holds none.
func keptRecord(issue, keep, pod, drift string, claims store.ClaimStates, work runtime.WorkspaceWork, failed error) texts.WorkspaceKeptRecord {
	kept := texts.WorkspaceKeptRecord{NoticeHead: texts.NoticeHead{Kind: texts.WorkspaceKept, Issue: issue}, Keep: keep, Pod: pod, Drift: drift,
		WorkFound: workFoundOf(work, failed)}
	if len(claims) > 0 {
		kept.Claims = claimStatesOf(claims)
	}
	return kept
}
