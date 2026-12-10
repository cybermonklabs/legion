package workflow

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// A merge forward is an act as the implementer, so while the record holds one asked of the owner
// that has not ended (record.OwnerActsForMerge) the owner's slot holds the implement App (the
// daemon's ActsAs, which reads that predicate at each write of the slot). One predicate decides it,
// over the issue and its pull request as the record holds them, and each write of either record
// asks it of the record before the write and after it:
//   - a write that ends the ask queues the write of the owner's slot back to its own App, as the end
//     of each step the owner does as a role of another App does (ownerSlotCredential). That write
//     is made where the record then answers the owner's own App, and an act of another App that
//     runs by then keeps its App (internal/daemon's slotCredential), so no path leaves the slot on
//     the implement App once no act holds it there;
//   - a write of the issue that opens the ask again asks the owner again (askOwnerAgain), since that
//     ask's delivery is what writes the slot for the implement App before it tells the owner.
//
// The writes are the pull request's (putPullRequest, ownerMergeWritten: a newer ask, the landing,
// the withdrawal of the ask where a move leaves it owed by nobody, the clear of the ask on a move
// into the implementation step or a leave, the close or the merge of the pull request) and the
// issue's (putStanding, ownerMergeIssueWritten: a hold, a stopped task's among them, and its
// release). The one other writer that ends an ask, the daemon's rename pass deleting a pull request
// record whose name another issue's holds, writes no issue whose pod may still be live, so no slot
// of the owner's runs then, and the owner's next launch writes the App the record gives it. A tree
// whose root lingers has every role suspended (record.TreeLingers), and the daemon's ActsAs answers
// the owner's own App there, which the owner's next launch writes.
//
// A step of the owner's own that the issue stands at while the ask stands, whatever phase the ask
// was made in, waits for it: one told before the ask is the worker of that step, which the ask's
// hold reaches, so its ask covers the hold and says the step waits (record.OwnersStepWaits); one
// that starts while the ask stands, as the owner's acceptance a reviewer's approval moves the task
// into with the ask made in reviewing still owed, is told nothing while the slot holds the implement
// App. While the ask is open every end of that step by the owner is refused
// OWNER_STEP_WAITS_FOR_MERGE_FORWARD and records nothing (ownerStepWaitRefusal). The ask's end tells
// that step again, once, and from a landing on the head it landed at is the commit that step
// reviews (ownerMergeWritten, ownerMergeResume).

// ownerMergeWritten acts on what a write of the pull request before, as the record held it, to
// after does to a merge forward before held open: where the write ends an ask of issue's owner
// (record.OwnerActsForMerge, over the issue as the record holds it now) the owner's slot is written
// back to its own App (ownerSlotCredential), and where it ends the ask of any agent with the ask
// still on the record, the owner's step that waited for it is told again: the owner's step the task
// stands at, but its retro, where the ask was owed (record.MergeForwardOwedAt), whatever phase it
// was made in. The telling is the end of the ask (ownerMergeEnded) before the step's resume task,
// which the write records as the task of the step's run (record.Store.GiveRunTask) in place of every
// owner-step of that run still queued (record.Store.DropOwnerSteps). Of two writes of one fact that
// each end the ask, the second reads the first's record and writes no slot again. It changes
// neither merge scheduling nor GitHub review policy.
func (e *Engine) ownerMergeWritten(ctx context.Context, tx pgx.Tx, before *record.PullRequest, after record.PullRequest) error {
	if before == nil || before.MergeForward == nil {
		return nil
	}
	asked := before.MergeForward
	stillOpen := after.MergeForwardOpen() && after.MergeForward.Agent == asked.Agent
	if !before.MergeForwardOpen() || stillOpen {
		return nil
	}
	issue, err := e.store.Issue(ctx, tx, after.Issue)
	if err != nil || issue == nil {
		return err
	}
	owner, err := record.OwnerClaim(*issue)
	// The record this write replaces is judged on its open ask alone (MergeForwardOpen, read above):
	// a synchronize writes the moved head before it records the landing (pullRequestSynchronized,
	// then mergeForwardLanded), so that record holds the ask beside a head past it in one
	// transaction, and the owner's slot acted for the ask until this write. An issue whose key makes
	// no claim token has no owner, so no ask of its was the owner's.
	wasOwners := err == nil && issue.ActiveInWorkflow() && asked.Agent == owner && record.MergeForwardOwedAt(*asked, *issue, record.StandsAt(*issue))
	if wasOwners && !record.OwnerActsForMerge(*issue, &after, owner) {
		if err := e.ownerSlotCredential(ctx, tx, *issue, owner); err != nil {
			return err
		}
	}
	if asked.Own || after.MergeForward == nil {
		return nil
	}
	// The issue read above is the one the pull request is recorded for, and its scope carries the
	// run of its task (pullRequestScope); nothing between here and the telling writes a run.
	s, err := pullRequestScope(ctx, e.store, tx, *issue, after)
	if err != nil {
		return err
	}
	step, own := ownersStep(s)
	if !own || step.place.Kind == record.PlaceRetro || !record.MergeForwardOwedAt(*asked, s.issue, s.standsAt()) {
		return nil
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return err
	}
	if s.run.Task().String() == "" {
		return nil
	}
	work, err := e.resumeTaskOfStep(ctx, tx, s, nil)
	if err != nil {
		return err
	}
	if work, err = e.withBaseMergeRun(ctx, tx, s.issue, s.workPhase(), ownerMergeEnded(issue.Key, step, after, work)); err != nil {
		return err
	}
	if err := e.store.DropOwnerSteps(ctx, tx, issue.Key, s.run.Notice()); err != nil {
		return err
	}
	if err := e.store.GiveRunTask(ctx, tx, s.run, work); err != nil {
		return err
	}
	return e.tellOwner(ctx, tx, *issue, step, s.run.Starts(), work)
}

// ownerMergeIssueWritten is the issue's half of the owner's merge-forward writes, for a write of
// after over the issue the record holds (putStanding): a write that leaves the issue's half of the
// predicate as it found it (record.Issue.ActiveInWorkflow) reads nothing more than the issue's
// standing (record.Store.IssuePhaseAndHold), one narrow read for each write of an issue. Otherwise, for
// the pull request of each task of the issue (record.Store.TaskPullRequestRows), a write that opens
// an ask of the owner again (record.OwnerActsForMerge), a hold's retry or a stopped task's restart,
// asks the owner again (askOwnerAgain); and a write that ends one reads the whole record the issue
// stood at, whose running steps the predicate reads, and writes the owner's slot back to its own
// App once. No ask of the owner holds for an issue that is not active in the workflow, so only the
// write that ends the issue's activity can end one, and only the one that begins it can open one.
// An issue whose key makes no claim token has no owner's slot.
func (e *Engine) ownerMergeIssueWritten(ctx context.Context, tx pgx.Tx, after record.Issue) error {
	standing, err := e.store.IssuePhaseAndHold(ctx, tx, after.Key)
	if err != nil || standing == nil || standing.ActiveInWorkflow() == after.ActiveInWorkflow() {
		return err
	}
	owner, err := record.OwnerClaim(after)
	if err != nil {
		return nil
	}
	prs, err := e.store.TaskPullRequestRows(ctx, tx, after.Key)
	if err != nil {
		return err
	}
	if !standing.ActiveInWorkflow() {
		for _, pr := range prs {
			if record.OwnerActsForMerge(after, &pr, owner) {
				if err := e.askOwnerAgain(ctx, tx, after, pr); err != nil {
					return err
				}
			}
		}
		return nil
	}
	before, err := e.store.Issue(ctx, tx, after.Key)
	if err != nil || before == nil {
		return err
	}
	for _, pr := range prs {
		if record.OwnerActsForMerge(*before, &pr, owner) {
			return e.ownerSlotCredential(ctx, tx, after, owner)
		}
	}
	return nil
}

// askOwnerAgain asks the owner of issue again for the merge forward pr holds, where a write of the
// issue opens it again (ownerMergeIssueWritten): a hold's retry or a stopped task's restart after
// the hold ended it and wrote the slot back to the owner's own App. The owner's slot acts as the
// implementer once more, and the owner was told of the ask before. Nothing else writes the slot
// then: the ask is asked once for each head (mergeForward), and the slot's next refresh or launch
// comes after the owner was told to merge. The ask told again is that write: its delivery has the
// runtime write the owner's slot for the implement App and tells the owner only once the slot's gh
// files hold it (the daemon's ownerSlotActs). It is the ask the record holds, built by the one
// builder every ask again uses (queueAsk, mergeForwardMessageOf): to the claim it reached, as the
// role it was made as, and queued alone, its hold sent with the first ask, at no launch, so its
// delivery tells the owner's next one. It covers the hold as the first ask did where the owner is
// the worker of the step the task stands at (askAgainCover). An ask of that role at that head still
// queued does both already (record.Store.QueuedMergeForwardAsk), so none is queued behind it. A tree
// that lingers has every role suspended and is asked nothing, as mergeForward asks it nothing.
func (e *Engine) askOwnerAgain(ctx context.Context, tx pgx.Tx, issue record.Issue, pr record.PullRequest) error {
	asked := pr.MergeForward
	queued, err := queueAsk(ctx, e.store, tx, issue, pr, *asked, asked.Agent, 0, e.now(), nil)
	if err != nil || !queued {
		return err
	}
	e.logOnCommit(ctx, "workflow: a merge forward asked of the owner opens again, and the owner is asked again", "issue", issue.Key,
		"tree", issue.Tree, "owner", asked.Agent, "head", asked.Head, "base", asked.Base)
	return nil
}

// ownerMergeResume is work, a later telling of the owner's step on s (its catch-up, a nudge of its
// silence, its resume task), with the end of the merge forward the record holds told first
// (ownerMergeEnded) where that ask ended and the step waited for it: where the head the step's task
// gave it to read (ownersReadCommit) is a head a merge forward replaced (replacedByMerge). So every
// later telling of a step that waited names the head the end told it, and a step given a head no
// merge replaced, as one that started at the head a landing left, is told nothing of the merge. The
// end of the ask tells the step that waits for it itself (ownerMergeWritten). An open ask, an ask
// made at the implementation step (MergeForward.Own), the owner's retro and a place the owner does
// not work add nothing. rows is the issue's phases rows where the caller read them in this
// transaction, nil for none, which it reads then.
func (e *Engine) ownerMergeResume(ctx context.Context, tx pgx.Tx, s TaskScope, work string, rows []record.PhaseRow) (string, error) {
	step, own := ownersStep(s)
	if !own || step.place.Kind == record.PlaceRetro {
		return work, nil
	}
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil || pr == nil || pr.MergeForward == nil {
		return work, err
	}
	if pr.MergeForward.Own || pr.MergeForwardOpen() {
		return work, nil
	}
	if rows == nil {
		if rows, err = e.store.Phases(ctx, tx, s.issue.Key); err != nil {
			return work, err
		}
	}
	if !replacedByMerge(ownersReadCommit(s.walk, rows, s.walk.Place.Position), *pr.MergeForward) {
		return work, nil
	}
	return ownerMergeEnded(s.issue.Key, step, *pr, work), nil
}

// replacedByMerge says whether head is a head a merge forward of the record asked replaced: the
// head asked was made at, or the head of a merge forward that landed before it
// (record.MergeForward.Earlier). No head ("") is none.
func replacedByMerge(head string, asked record.MergeForward) bool {
	if head == "" {
		return false
	}
	return head == asked.Head || slices.ContainsFunc(asked.Earlier, func(old record.LandedMergeForward) bool { return old.Head == head })
}

// ownerMergeEnded is work, a task of the owner's step at step on the pull request pr of issue key,
// after the end of the merge forward pr holds, which that step waited for: where it landed
// (landingOf), the landed message naming the head it was asked of and the head it left, and that
// the step reviews the new head and names it; where it ended with no landing, as when the pull
// request closed unmerged or merged at the head the step waited at, that the step goes on at the
// head it waited at.
func ownerMergeEnded(key string, step standing, pr record.PullRequest, work string) string {
	asked := pr.MergeForward
	head := landingOf(&pr)
	if head == "" {
		return fmt.Sprintf("The forward merge of %s onto %s ended without landing; pull request #%d is %s. Your step goes on at %s. %s",
			asked.Base, asked.Head, pr.Number, pr.State, asked.Head, work)
	}
	message := record.MergeForwardMessage{Step: record.MergeForwardLanded, Head: asked.Head, Landed: head, Base: asked.Base,
		Phase: step.at, PullRequest: pr.Number}
	return message.Message(key, pr) + " Your step waited for this merge. Review the new head and name that commit when you report. " + work
}

// landingOf is the head the merge forward pr's record holds landed at, "" for none, for no record
// and for no merge forward: the landing the record's ask holds (mergeForwardLanded); else, for a
// pull request that merged at a head other than the one the ask was made at, the head it merged at.
// The merge's push moved the pull request there, and its synchronize came after the merge or never
// came: the merge records the head it names, and the synchronize handler drops a merged record. It
// is the one rule of that head: the head the owner's step that waited is told to go on at
// (ownerMergeEnded), the head an end of a review step that its verdict ends is judged at
// (reviewedCommit), and the head the completion fence names (mergedForwardRefusal).
func landingOf(pr *record.PullRequest) string {
	switch {
	case pr == nil || pr.MergeForward == nil:
		return ""
	case pr.MergeForward.Landed != "":
		return pr.MergeForward.Landed
	case pr.State == record.PullRequestMerged && pr.HeadSHA != "" && pr.HeadSHA != pr.MergeForward.Head:
		return pr.HeadSHA
	}
	return ""
}
