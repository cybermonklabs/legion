package workflow

import (
	"context"
	"fmt"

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
// A step of the owner's own that the issue stands at when the ask opens, already told, is the
// worker of that step, which the ask's hold reaches; its ask covers the hold and says the step
// waits (record.OwnersStepWaits). While the ask is open the slot holds the implement App, so every
// end of that step by the owner is refused OWNER_STEP_WAITS_FOR_MERGE_FORWARD and records nothing
// (ownerStepWaitRefusal). The ask's end tells that step again, once, and from a landing on the head
// it landed at is the commit that step reviews (ownerMergeResume).

// ownerMergeWritten acts on what a write of the pull request before, as the record held it, to
// after does to a merge forward before held open: where the write ends an ask of issue's owner
// (record.OwnerActsForMerge, over the issue as the record holds it now) the owner's slot is written
// back to its own App (ownerSlotCredential), and where it ends the ask of any agent with the ask
// still on the record, the owner's step that waited for it is told again. Of two writes of one fact
// that each end the ask, the second reads the first's record and writes no slot again. It changes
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
	if err != nil {
		return err
	}
	// The record this write replaces is judged on its open ask alone (MergeForwardOpen, read above):
	// a synchronize writes the moved head before it records the landing (pullRequestSynchronized,
	// then mergeForwardLanded), so that record holds the ask beside a head past it in one
	// transaction, and the owner's slot acted for the ask until this write.
	wasOwners := issue.ActiveInWorkflow() && asked.Agent == owner && record.MergeForwardOwedAt(*asked, *issue, record.StandsAt(*issue))
	if wasOwners && !record.OwnerActsForMerge(*issue, &after, owner) {
		if err := e.ownerSlotCredential(ctx, tx, *issue, owner); err != nil {
			return err
		}
	}
	if asked.Own || after.MergeForward == nil {
		return nil
	}
	s, found, err := e.issueOfPullRequest(ctx, tx, after)
	if err != nil || !found {
		return err
	}
	step, own := ownersStep(s)
	if !own || step.place.Kind == record.PlaceRetro || step.at != asked.Phase {
		return nil
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return err
	}
	s, err = scopeWithRun(ctx, e.store, tx, s)
	if err != nil || s.run.Task().String() == "" {
		return err
	}
	work, err := e.resumeTaskFrom(ctx, tx, s, nil)
	if err != nil {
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
// predicate as it found it (record.Issue.ActiveInWorkflow) reads nothing more. Otherwise, for the
// pull request of each task of the issue (record.Store.TaskPullRequestRows), a write that ends an
// ask of the owner (record.OwnerActsForMerge) writes the owner's slot back to its own App once, and
// one that opens it again, a hold's retry or a stopped task's restart, asks the owner again
// (askOwnerAgain). An issue whose key makes no claim token has no owner's slot.
func (e *Engine) ownerMergeIssueWritten(ctx context.Context, tx pgx.Tx, after record.Issue) error {
	before, err := e.store.Issue(ctx, tx, after.Key)
	if err != nil || before == nil || before.ActiveInWorkflow() == after.ActiveInWorkflow() {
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
	ended := false
	for _, pr := range prs {
		was, is := record.OwnerActsForMerge(*before, &pr, owner), record.OwnerActsForMerge(after, &pr, owner)
		switch {
		case was && !is:
			ended = true
		case is && !was:
			if err := e.askOwnerAgain(ctx, tx, after, pr); err != nil {
				return err
			}
		}
	}
	if !ended {
		return nil
	}
	return e.ownerSlotCredential(ctx, tx, after, owner)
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
	queued, err := queueAsk(ctx, e.store, tx, issue, pr, *asked, asked.Agent, 0, e.now())
	if err != nil || !queued {
		return err
	}
	e.logOnCommit(ctx, "workflow: a merge forward asked of the owner opens again, and the owner is asked again", "issue", issue.Key,
		"tree", issue.Tree, "owner", asked.Agent, "head", asked.Head, "base", asked.Base)
	return nil
}

// ownerMergeResume preserves the landed head in later catch-up and silence tasks.
func (e *Engine) ownerMergeResume(ctx context.Context, tx pgx.Tx, s TaskScope, work string) (string, error) {
	step, own := ownersStep(s)
	if !own || step.place.Kind == record.PlaceRetro {
		return work, nil
	}
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil || pr == nil || pr.MergeForward == nil {
		return work, err
	}
	asked := pr.MergeForward
	if asked.Own || asked.Phase != step.at || pr.MergeForwardOpen() {
		return work, nil
	}
	head := asked.Landed
	if head == "" && pr.State == record.PullRequestMerged && pr.HeadSHA != asked.Head {
		head = pr.HeadSHA
	}
	if head == "" {
		return fmt.Sprintf("The forward merge of %s onto %s ended without landing; pull request #%d is %s. Your step goes on at %s. %s",
			asked.Base, asked.Head, pr.Number, pr.State, asked.Head, work), nil
	}
	message := record.MergeForwardMessage{Step: record.MergeForwardLanded, Head: asked.Head, Landed: head, Base: asked.Base,
		Phase: step.at, PullRequest: pr.Number}
	return message.Message(s.issue.Key, *pr) + " Your step waited for this merge. Review the new head and name that commit when you report. " + work, nil
}
