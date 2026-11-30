package workflow

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A merge forward is an act as the implementer, so while the record holds one asked of the owner
// that has not ended (record.OwnersMergeForward) the owner's slot holds the implement App (the
// daemon's ActsAs, which reads that predicate at each write of the slot). One predicate decides it,
// over the issue and its pull request as the record holds them, and each write of either record
// asks it of the record before the write and after it (ownersMergeForwardWritten):
//   - a write that ends the ask queues the write of the owner's slot back to its own App, as the end
//     of each step the owner does as a role of another App does (ownerSlotCredential). That write
//     is made where the record then answers the owner's own App, and an act of another App that
//     runs by then keeps its App (internal/daemon's slotCredential), so no path leaves the slot on
//     the implement App once no act holds it there;
//   - a write that opens the ask again asks the owner again (askOwnerAgain), since that ask's
//     delivery is what writes the slot for the implement App before it tells the owner.
//
// The writes are the pull request's (putPullRequest: a newer ask, the landing, the clear of the
// ask on a move into the implementation step or a leave, the close or the merge of the pull
// request), the issue's (writeIssueOn: a hold, a stopped task's among them, its release, and the
// issue's leave of the workflow) and a new generation's (clearGeneration: a child set back to
// todo, an adoption into a tree), which drops the ask with the run. The one other writer that ends
// an ask, the daemon's rename pass deleting a pull request record whose name another issue's
// holds, writes no issue whose pod may still be live (internal/daemon's renamePass keep), so no
// slot of the owner's runs then, and the owner's next launch writes the App the record gives it.
//
// A newer ask that replaces the one the record holds (mergeForward: the head moved, or the move
// out of the implementation step asks again) is a write of the pull request as any other is. Where
// it is asked of the owner too, the predicate stays true, and the slot stays on the implement App
// until the new ask ends. Where it reaches another claim, the agent of another step of the type
// implementation, the predicate turns false: the write ends the owner's ask, and the owner's slot
// is written back to its own App. A tree whose root lingers has every role suspended
// (record.TreeLingers), and the daemon's ActsAs answers the owner's own App there, which the
// owner's next launch writes; no fact of the linger is a write of the slot, and the predicate
// reads no linger.
//
// A step of the owner's own that the issue stands at when the ask opens, already told (the owner
// reviewing at `reviewer:owner` as the review App, or at its acceptance), is the worker of that
// step, which the ask's hold reaches (mergeForwardHold); its ask covers the hold and says the step
// waits (record.OwnersStepWaits). While the ask is open the slot holds the implement App, so every
// end of that step by the owner - its complete_step, and its direct sign_off and
// request_backward_move - is refused OWNER_STEP_WAITS_FOR_MERGE_FORWARD and records nothing
// (ownersStepWaits). The ask's end tells that step again, once (tellWaitingStepAgain), and from a
// landing on, the head it landed is the commit that step reviews (ownersCommitAt).

// ownersMergeForwardWritten acts on what a write of issue's records does to a merge forward asked
// of its owner, asking the one predicate (record.OwnersMergeForward) of the records before the
// write, before and beforePR, and after it, after and afterPR (nil for no pull request): where the
// write ends the ask, the owner's slot is written back to its own App (mergeForwardWriteBack) and
// the owner's step that waited for it is told again (tellWaitingStepAgain), and where it opens the
// ask again, the owner is asked again (askOwnerAgain). A write that lands a merge forward asked of
// another agent, a fresh implementer's, tells the owner's step that waited for it again too: the
// landed head is that step's to review whoever pushed the merge. Each writer hands it the record
// it writes as the store holds it and as the write leaves it, and the other record as the store
// holds it now, so of two writes of one fact that each end the ask, the second reads the first's
// record and acts on nothing.
func (e *Engine) ownersMergeForwardWritten(ctx context.Context, tx pgx.Tx, before, after record.Issue, beforePR, afterPR *record.PullRequest) error {
	was, is := record.OwnersMergeForward(before, beforePR), record.OwnersMergeForward(after, afterPR)
	switch {
	case was && !is:
		if err := e.mergeForwardWriteBack(ctx, tx, after); err != nil {
			return err
		}
		return e.tellWaitingStepAgain(ctx, tx, after, *beforePR.MergeForward, afterPR)
	case is && !was:
		return e.askOwnerAgain(ctx, tx, after, *afterPR)
	case !was && landsNow(beforePR, afterPR):
		return e.tellWaitingStepAgain(ctx, tx, after, *beforePR.MergeForward, afterPR)
	}
	return nil
}

// landsNow says whether the write of a pull request from before to after lands the merge forward
// before holds: after holds the same ask, of the same head, landed (workflow's mergeForwardLanded).
func landsNow(before, after *record.PullRequest) bool {
	return before != nil && before.MergeForward != nil && before.MergeForward.Landed == "" &&
		after != nil && after.MergeForward != nil && after.MergeForward.Landed != "" && after.MergeForward.Head == before.MergeForward.Head
}

// waitingStep is the owner's step of issue, standing on w, that a merge forward asked waits for:
// the owner's step the issue stands at (ownersStep), in the phase the ask was made in. On plan rows
// the ask's hold reaches that step as the owner's claim (mergeForwardHold), and an ask of the owner
// covers it (record.OwnersStepWaits); on a run with no plan rows the default acceptance:owner is
// held by nothing, the architect writing no workspace, but its review stands on the head a landing
// replaces all the same. It answers false for an ask made at the implementation step
// (record.MergeForward.Own), whose agent's own step and completion stand, for the owner's retro,
// whose agent is the role asked and is held by nothing, and at every place the owner does not work.
func waitingStep(issue record.Issue, w Walk, asked record.MergeForward) (standing, bool) {
	step, ok := ownersStep(w, issue)
	if !ok || asked.Own || asked.Phase != issue.Phase || step.place.Kind == record.PlaceRetro {
		return standing{}, false
	}
	return step, true
}

// tellWaitingStepAgain tells the owner's step that waited for asked, the merge forward the write of
// pr ended (ownersMergeForwardWritten), again, in the write's transaction: once the ask ends the
// slot holds the step's App again, and the step goes on. Where the issue stands at that step
// (waitingStep) with its run open at the issue's generation, it drops every owner-step of that run
// still queued (record.Store.DropOwnerSteps), whose payload holds its own copy of the task and
// whose executor judges the run by its count of starts alone, which the end does not change;
// writes the text it tells onto the step's phases row as its task (record.PhaseRow.EntryTask), so
// every later telling of the step, the catch-up of a session no telling reached among them
// (owedTask), names the head it tells; and queues one owner-step with that text through the one
// writer of the notice (tellOwner). A row whose executor already holds its lease is not dropped:
// its publish cannot be taken back, and the one queued here follows it.
//
// The text (toldAgainTask) names, where the merge landed, the head before it and the head it
// landed, the commit the step reviews from then on (ownersCommitAt); where the ask ended with no
// landing, as when the pull request closed unmerged, the head the step waited at, which stays its
// source. A pull request whose record no longer holds the ask (a clear of it on a move into the
// implementation step or awaiting_children, a leave, a new generation), a merged pull request, a
// tree that lingers and an issue that no longer stands at that step tell nothing: a move ends the
// step's run, and the step it reaches is told by its own start.
func (e *Engine) tellWaitingStepAgain(ctx context.Context, tx pgx.Tx, issue record.Issue, asked record.MergeForward, pr *record.PullRequest) error {
	if pr == nil || pr.MergeForward == nil || pr.State == record.PullRequestMerged || !issue.ActiveInWorkflow() {
		return nil
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return err
	}
	w, err := e.walk(ctx, tx, issue)
	if err != nil {
		return err
	}
	step, ok := waitingStep(issue, w, asked)
	if !ok {
		return nil
	}
	runs, err := e.store.StepRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return err
	}
	open := slices.IndexFunc(runs, openRunOf(step.place, issue.Generation))
	if open < 0 {
		return nil
	}
	starts := runs[open].Starts
	landed := ""
	if pr.MergeForward.Head == asked.Head {
		landed = pr.MergeForward.Landed
	}
	task, err := e.toldAgainTask(ctx, tx, issue, w, step, asked, *pr, landed)
	if err != nil {
		return err
	}
	if err := e.store.DropOwnerSteps(ctx, tx, issue.Key, stepRun(step.place, starts)); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: the owner's step that waited for a merge forward is told again", "issue", issue.Key, "tree", issue.Tree,
		"phase", issue.Phase, "head", asked.Head, "landed", landed, "starts", starts)
	return e.tellOwner(ctx, tx, issue, step, starts, task)
}

// toldAgainTask is the task tellWaitingStepAgain tells the owner's step, standing on w, at the end
// of asked: the end's own sentences (waitedSentences) before the step's resume task, as the
// step's start names its round (namingTheReviewRound), so the round's sentences stay the task's
// last. It writes that text onto the step's phases row as its task where the row holds the step's
// entry (record.StepRowOf, the row startOwnersStep raised it on); a run with no plan rows raises no
// entry at its acceptance, and its tellings compose the resume task anew, at the head the pull
// request stands at (owedTask).
func (e *Engine) toldAgainTask(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, step standing, asked record.MergeForward, pr record.PullRequest,
	landed string) (string, error) {
	work, err := e.resumeTaskOn(ctx, tx, issue, w)
	if err != nil {
		return "", err
	}
	rows, err := e.store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return "", err
	}
	role := claim.Role(step.role)
	row, found := record.PhaseRowOf(rows, role), record.NoRowOfTheStep
	if w.Stored {
		worker, _ := w.workerAt(w.Place)
		row, found = record.StepRowOf(rows, worker.Role, step.place.Task, step.place.Place)
	}
	task := namingTheReviewRound(waitedSentences(issue, asked, pr, landed)+" "+work, role, step.at, row, rows)
	if found != record.RowOfTheStep {
		return task, nil
	}
	row.EntryTask = task
	return task, e.store.PutPhase(ctx, tx, row)
}

// waitedSentences is what the telling again of an owner's step at the end of asked says first:
// where the merge landed at landed, the landed message every worker of a step is told
// (record.MergeForwardLanded: both heads and how to read what the merge changed), and that the step
// goes on at the landed head, which the owner names as the commit it read when it ends the step;
// where it ended with no landing, that it ended and the step goes on at the head it waited at.
func waitedSentences(issue record.Issue, asked record.MergeForward, pr record.PullRequest, landed string) string {
	if landed != "" {
		message := record.MergeForwardMessage{Step: record.MergeForwardLanded, Head: asked.Head, Landed: landed, Base: asked.Base, Phase: issue.Phase,
			PullRequest: pr.Number}
		return fmt.Sprintf("%s Your step of %s waited for this merge, and it goes on now at head %s: do it at that head, and name head %s as the commit you read when you end it.",
			message.Message(issue.Key, pr), issue.Phase, landed, landed)
	}
	return fmt.Sprintf("%s: the merge of %s forward onto head %s of pull request %s#%d ended without landing, and pull request #%d is %s."+
		" Your step of %s waited for that merge, and it goes on now at head %s, where it waited.",
		issue.Key, asked.Base, asked.Head, pr.Repo, pr.Number, pr.Number, pr.State, issue.Phase, asked.Head)
}

// ownersStepWaits is the refusal of act, by's end of the owner's step issue stands at on w, while
// the merge forward pr holds is asked of the owner and open (record.OwnersMergeForward) and that
// step waits for it (waitingStep): 409 OWNER_STEP_WAITS_FOR_MERGE_FORWARD, which records nothing
// and leaves the fact unspent, so the same end is taken once the ask ended and the step was told
// again. act is the owner's complete_step, sign_off or request_backward_move. While the ask is open
// the owner's slot holds the implement App, and an end of the step then would record the review
// and move the issue on as the App that authored the pull request; and an end of a step of the
// owner's is its report alone, so no review on GitHub decides it meanwhile. nil where by is not the
// owner, where the ask is another agent's, and where no step of the owner's waits for it.
func ownersStepWaits(issue record.Issue, w Walk, pr *record.PullRequest, by claim.Token, act string) *intake.Refusal {
	if !record.OwnersMergeForward(issue, pr) || by != pr.MergeForward.Agent {
		return nil
	}
	asked := pr.MergeForward
	step, waits := waitingStep(issue, w, *asked)
	if !waits {
		return nil
	}
	return &intake.Refusal{Status: 409, Code: "OWNER_STEP_WAITS_FOR_MERGE_FORWARD", Message: fmt.Sprintf(
		"%s: the merge of %s forward onto head %s of pull request #%d is asked of you, as the %s, and has not landed, and your step of %s waits for it, so this %s changed nothing."+
			" Merge %s forward and push it, as the ask says. Once the merge lands, or the ask ends, the daemon tells you this step again with the head to do it at, and you end it then.",
		issue.Key, asked.Base, asked.Head, pr.Number, asked.Asked(), step.at, act, asked.Base)}
}

// waitedLanding is the head a merge forward landed while the owner's review step issue stands at
// on w waited for it (waitingStep), "" where none did: the record's merge forward of pr landed,
// was asked in the phase the issue stands in, and its hold reached that step, whoever pushed it,
// the owner asked as the agent of the implementation step or another implementer. From that
// landing on, the landed head is the step's one source (ownersCommitAt).
func waitedLanding(issue record.Issue, w Walk, pr *record.PullRequest) string {
	if pr == nil || pr.MergeForward == nil || pr.MergeForward.Landed == "" {
		return ""
	}
	if _, waited := waitingStep(issue, w, *pr.MergeForward); !waited {
		return ""
	}
	return pr.MergeForward.Landed
}

// ownersCommitAt is the commit an end of the owner's review step issue stands at on w records as
// that step's reviewed commit (recordOwnersReview, where "" records the commit the step's task gave
// the owner to read), or the refusal of the end, which records nothing. commit is the commit the
// end names; direct says the end is the owner's own sign_off or request_backward_move (act), whose
// commit is optional, and not its report by complete_step, which names it wherever the step stands;
// required says the caller's claim is on the contract that added that field
// (intake.SignOff.CommitRequired).
//
//   - A commit that names the head a merge forward of the record replaced is refused as every
//     completion at a replaced head is (mergedForwardRefusal, HANDOFF_HEAD_MERGED_FORWARD), its
//     message naming the head that merge landed and the head the pull request stands at now: the
//     caller read code the issue no longer stands on.
//   - Where a merge forward landed while the step waited (waitedLanding), the commit the end names
//     is the one recorded: only the caller knows which head it read, since an end sent at the
//     replaced head before the landing's notice reached the owner reaches the daemon after it. An
//     end that names none is refused OWNER_COMMIT_REQUIRED where required, and taken from a caller
//     below the field's contract, which cannot send it, as the release before took it: recording
//     the head the pull request stands at.
//   - Elsewhere the report's commit is the one recorded, and a direct end records the step's one
//     source, the commit it names only where that source holds none (recordOwnersReview,
//     reviewEnd.named).
func ownersCommitAt(issue record.Issue, w Walk, pr *record.PullRequest, by claim.Token, commit string, direct, required bool, act string) (string, *intake.Refusal) {
	step, ok := ownersStep(w, issue)
	if !ok || step.typ != plan.TypeReview {
		return commit, nil
	}
	if commit != "" {
		if fence, fenced := mergedForwardRefusal(issue, claim.Role(step.role), by, issue.Phase, commit, pr); fenced {
			if direct {
				fence.Act = act
			}
			return "", fence.Result().Refusal
		}
	}
	landed := waitedLanding(issue, w, pr)
	switch {
	case landed == "" && direct:
		return "", nil
	case landed == "" || commit != "":
		return commit, nil
	case direct && required:
		return "", &intake.Refusal{Status: 409, Code: "OWNER_COMMIT_REQUIRED", Message: fmt.Sprintf(
			"%s: a merge of %s forward landed on pull request #%d at head %s while your step of %s waited for it, and this %s names no commit, so it changed nothing."+
				" Send it again naming in `commit` the head you read, head %s as the daemon told you this step again.",
			issue.Key, pr.MergeForward.Base, pr.Number, landed, issue.Phase, act, landed)}
	}
	return pr.HeadSHA, nil
}

// openAskAgent is the claim the merge forward pr holds open was asked of
// (record.PullRequest.MergeForwardOpen, record.MergeForward.Agent), "" for no pull request and
// for one that holds no open ask: the pull request's half of whether a merge forward asked of
// the owner is open (record.OwnersMergeForward).
func openAskAgent(pr *record.PullRequest) claim.Token {
	if pr == nil || !pr.MergeForwardOpen() {
		return ""
	}
	return pr.MergeForward.Agent
}

// pullRequestWritten is ownersMergeForwardWritten for a write of a pull request over before, the
// row the record held (nil for none), with after, read against the issue the record holds. A
// write that leaves the open ask's claim as it found it (openAskAgent) and lands nothing
// (landsNow) leaves the predicate as it found it whatever the issue, since the owner's claim is
// never "", so nothing more is read.
func (e *Engine) pullRequestWritten(ctx context.Context, tx pgx.Tx, before *record.PullRequest, after record.PullRequest) error {
	if openAskAgent(before) == openAskAgent(&after) && !landsNow(before, &after) {
		return nil
	}
	issue, err := e.store.Issue(ctx, tx, after.Issue)
	if err != nil || issue == nil {
		return err
	}
	return e.ownersMergeForwardWritten(ctx, tx, *issue, *issue, before, &after)
}

// issueWritten is ownersMergeForwardWritten for a write of after over the issue the record holds,
// with the pull request row the record holds. It reads the issue's standing alone first
// (record.Store.IssueStanding), the fields the predicate reads of the issue, and a write that
// leaves the issue's half of the predicate as it found it (record.Issue.ActiveInWorkflow) reads
// nothing more.
func (e *Engine) issueWritten(ctx context.Context, tx pgx.Tx, after record.Issue) error {
	before, err := e.store.IssueStanding(ctx, tx, after.Key)
	if err != nil || before == nil || before.ActiveInWorkflow() == after.ActiveInWorkflow() {
		return err
	}
	pr, err := e.store.PullRequestRow(ctx, tx, after.Key)
	if err != nil || pr == nil {
		return err
	}
	return e.ownersMergeForwardWritten(ctx, tx, *before, after, pr, pr)
}

// clearGeneration clears the facts of issue's run (Engine.ClearGeneration) before the issue
// takes its next generation: a re-entry of a child set back to todo (ReenterChild) and an adoption
// into a tree (moveIntoTree). The clear drops the merge forward of the issue's pull request with
// the run, so it is a write of that pull request (ownersMergeForwardWritten), which ends a merge
// forward asked of the owner while the owner's architect may still run. An issue out of the
// workflow or held (record.Issue.ActiveInWorkflow) has no such ask open before the clear or after
// it, nor a step of the owner's to tell again, so its pull request is not read.
func (e *Engine) clearGeneration(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	if !issue.ActiveInWorkflow() {
		return e.ClearGeneration(ctx, tx, issue, e.now())
	}
	before, err := e.store.PullRequestRow(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	if err := e.ClearGeneration(ctx, tx, issue, e.now()); err != nil {
		return err
	}
	if before == nil {
		return nil
	}
	after, err := e.store.PullRequestRow(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	return e.ownersMergeForwardWritten(ctx, tx, issue, issue, before, after)
}

// askOwnerAgain asks the owner of issue again for the merge forward pr holds, where a write opens
// it again (ownersMergeForwardWritten): a hold's retry or a stopped task's restart after the hold
// ended it and wrote the slot back to the owner's own App. The owner's slot acts as the implementer
// once more, and the owner was told of the ask before. Nothing else writes the slot then: the ask
// is asked once for each head (mergeForward), and the slot's next refresh or launch comes after the
// owner was told to merge. The ask told again is that write: its delivery has the runtime write the
// owner's slot for the implement App and tells the owner only once the slot's gh files hold it (the
// daemon's ownerSlotActs). It is the ask the record holds, built by the one builder mergeForward's
// ask uses too (record.MergeForward.Ask): to the claim it reached, as the role it was made as, and
// queued alone, its hold sent with the first ask. It covers the hold as the first ask did where the
// owner is the worker of the step the task stands at (mergeForwardHold): there the hold's worker is
// named by the owner's own claim (record.Issue.StepWorker), and everywhere else by its role's phases
// row, which names another agent, so the claim test the first ask's addressing made
// (addressMergeForward) is made here on the hold's recipient alone, with nothing addressed. An ask
// of the owner at that head still queued does both already (record.Store.QueuedMergeForwardAsk),
// so none is queued behind it; mergeForward relies on that, since it queues its ask before it
// writes the record that opens the merge forward. A tree that lingers has every role suspended and
// is asked nothing, as mergeForward asks it nothing.
func (e *Engine) askOwnerAgain(ctx context.Context, tx pgx.Tx, issue record.Issue, pr record.PullRequest) error {
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return err
	}
	asked := pr.MergeForward
	if pending, err := e.store.QueuedMergeForwardAsk(ctx, tx, issue.Key, "", asked.Agent, asked.Head); err != nil || pending {
		return err
	}
	hold, held, err := mergeForwardHold(issue, *asked)
	if err != nil {
		return err
	}
	var covers record.MergeForwardStep
	if held && hold.claim == asked.Agent {
		covers = record.MergeForwardHold
	}
	e.logOnCommit(ctx, "workflow: a merge forward asked of the owner opens again, and the owner is asked again", "issue", issue.Key,
		"tree", issue.Tree, "owner", asked.Agent, "head", asked.Head, "base", asked.Base)
	return e.enqueue(ctx, tx, issue.Key, asked.Ask(pr.Number, covers))
}

// mergeForwardWriteBack queues the supervise slot_credential that writes the slot of issue's owner
// back to the App of its own role (record.OwnerSlotWriteBack), for the end of a merge forward asked
// of the owner. An issue whose key makes no claim token has no owner's slot.
func (e *Engine) mergeForwardWriteBack(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	row, ok := record.OwnerSlotWriteBack(issue)
	if !ok {
		return nil
	}
	e.logOnCommit(ctx, "workflow: a merge forward asked of the owner ended, and its slot is written back to its own App", "issue", issue.Key,
		"tree", issue.Tree, "owner", row.Claim)
	return e.enqueue(ctx, tx, issue.Key, row)
}
