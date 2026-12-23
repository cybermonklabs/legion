package workflow

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// MergerCompletionBound is how long a next change waits for the merger's completion of the
// generation that merged before it starts without it (D7): the merger completes in the turn that
// merged, so the bound is the fallback for a merger that never completes, and no change waits on
// a worker that has gone for longer than an hour.
const MergerCompletionBound = time.Hour

// ChangePlace is where a next change of an issue stands when it starts (StartNextChange): the
// tree it runs in, the parent it hangs under there, and since when its close waits. A reason
// found after a merge starts the change where the issue already stands (ChangeInPlace); a
// request for new work on a closed issue names the placement its own door decided (D17).
type ChangePlace struct {
	Tree       string
	Parent     *string
	WaitsSince *time.Time
	Request    *Request
}

// ChangeInPlace is the placement of a change that starts where the issue already stands: its own
// tree and parent, carrying the wait its merge began.
func ChangeInPlace(issue record.Issue) ChangePlace {
	return ChangePlace{Tree: issue.Tree, Parent: issue.Parent}
}

// StartNextChange is the one transition of new work on an issue whose work merged (D7): the next
// generation of that issue, at admitted with its gate kept, carrying reasons. Its callers are the
// judge of the close (startChangeIfDue), for a reason found after the merge, which starts the
// change where the issue stands (ChangeInPlace) once no run of the issue is open, and each door
// of a request for new work, through StartRequestedChange, each of which decides place first.
//
// In order: each open production check of a run before the change is closed as not run
// (closeOpenChecksBefore), with no claim retirement and no IssueSuspend, since the change's own
// roles work in that pod. A closed check of the issue's merge that names no generation, as one that
// closed under an older binary does, stays as it is: it counts for no generation
// (record.ProductionCheck.CountsFor), so the change's end with no pull request still opens the
// check of the change's own generation (endChange). A carried commit still needs containment
// evidence after a merge, so starting another change takes any such commit that is unproved.
// The record takes its next generation in place, at admitted with the status todo, the
// merge snapshot, the mark of the close on checks and the count of changes carried, and the merge
// its branch starts from is written beside it (record.Store.PutNextChangeStart); the generation's
// facts are cleared with the gate kept (record.Store.ClearChangeGeneration), so the change asks no
// person to approve the design again, and that clear keeps the newest merge of the set as the
// snapshot (D6), by its own rule at one merge time; the merge the change follows, by its repository
// and its number (Issue.NextChangeFollowsRepo and NextChangeFollows), is the snapshot that clear
// kept, read back after it and written in the same transaction (followKeptMerge); the read of each
// link of the issue is queued, as after any clear of a generation (rereadLinks): the clear deleted
// each pull request of the generation that is not open, a linked one's included, and the marks of
// the links' reads; and the owning architect is told. An open retro of no phase of the run before,
// after its close or beside its merge, ends stopped by the next change's start (EndOpenRetro,
// with the cause record.RetroEndNextChange), as a todo that takes the issue into a new run ends it
// (with the cause record.RetroEndTodo), before the clear: the change is new work of a new
// generation, whose issue takes no task of that retro (record.RetroTaskHolds), so it does not stay
// open beside the change until its bound. That end serves one case alone: a run_retros row open
// with no open run of its step. A retro this release opens starts its step's run as it opens
// (openRetroOn), the settle ends no retro's run while that retro is open, and the change starts
// only once no run of the issue is open (startChangeIfDue), so such a retro has
// ended before the start.
//
// It raises the issue's own generation and never its tree's, so a root's next change keeps each
// member's queued idle release, its suspension and its design-news credits, and leaves the tree's
// architect's run standing. It touches no other issue's record, phase row, pull request, gate or
// claim.
//
// The one hard guard, which is no count: a next change never starts while another one of the same
// issue is open (Issue.NextChange).
//
// It answers the record it started as its first write left it, nil where the guard started nothing.
// The clear after that write can keep another merge of the set as the snapshot, and the merge the
// change follows is written after the clear (followKeptMerge), so a caller that needs either reads
// the record again.
func (e *Engine) StartNextChange(ctx context.Context, tx pgx.Tx, issue record.Issue, reasons []record.Defect, place ChangePlace) (*record.Issue, error) {
	if record.OnNextChange(issue) {
		e.logOnCommit(ctx, "workflow: no next change starts while one of the issue is open", "issue", issue.Key,
			"generation", issue.Generation, "open", issue.NextChange)
		return nil, nil
	}
	now := e.now()
	next := nextGeneration(issue)
	if err := e.closeOpenChecksBefore(ctx, tx, issue.Key, next, ""); err != nil {
		return nil, err
	}
	if place.Request != nil {
		request := requestRow(issue, *place.Request, now)
		var err error
		if request.ID, err = e.store.PutDefect(ctx, tx, request); err != nil {
			return nil, err
		}
		reasons = append(slices.Clone(reasons), request)
		if place.WaitsSince == nil {
			place.WaitsSince = &now
		}
	}
	ids := make([]int64, 0, len(reasons))
	for _, reason := range reasons {
		ids = append(ids, reason.ID)
	}
	carried, err := e.store.CarryNextChangeDefects(ctx, tx, issue.Key, next, ids)
	if err != nil {
		return nil, err
	}
	if err := e.nextChangeStatus(ctx, tx, issue); err != nil {
		return nil, err
	}
	start, err := e.branchStartOf(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	started := issue
	started.NextChangeStart = start
	started.Generation, started.NextChange = next, next
	started.NextChanges++
	started.SetChildrenWait(nil)
	started.OwnState, started.Awaiting = record.IssueAdmitted, nil
	started.Status = "todo"
	started.MergerCompletionOwed = false
	started.StandingToldAt = nil
	if place.Tree != "" {
		started.Tree, started.Parent = place.Tree, place.Parent
	}
	if place.WaitsSince != nil {
		since := place.WaitsSince.UTC()
		started.CloseWaitSince = &since
	}
	entering, err := enteredAt(started, now)
	if err != nil {
		return nil, err
	}
	view, err := e.closeWaitFrom(ctx, tx, started, entering)
	if err != nil {
		return nil, err
	}
	old, err := storedWaitOf(issue)
	if err != nil {
		return nil, err
	}
	stored := e.waitOf(started, view, old, now)
	stored.Entered, stored.EnteredGeneration = view.facts.Entered, view.facts.EnteredGeneration
	if err := putStoredWait(&started, stored); err != nil {
		return nil, err
	}
	if err := e.WriteIssue(ctx, tx, started); err != nil {
		return nil, err
	}
	if err := e.store.PutNextChangeStart(ctx, tx, started.Key, start); err != nil {
		return nil, err
	}
	if err := e.store.MarkIssueMoved(ctx, tx, started.Key, now); err != nil {
		return nil, err
	}
	if err := e.EndOpenRetro(ctx, tx, started, record.RetroEndNextChange); err != nil {
		return nil, err
	}
	if err := e.store.ClearChangeGeneration(ctx, tx, started.Key, issue.Generation); err != nil {
		return nil, err
	}
	if err := e.followKeptMerge(ctx, tx, started.Key); err != nil {
		return nil, err
	}
	if err := e.rereadLinks(ctx, tx, started.Key); err != nil {
		return nil, err
	}
	if err := e.publishWait(ctx, tx, started); err != nil {
		return nil, err
	}
	e.logOnCommit(ctx, "workflow: the next change of an issue starts", "issue", started.Key, "tree", started.Tree,
		"generation", next, "changes", started.NextChanges, "reason_count", len(carried))
	if err := e.notice(ctx, tx, started.Key, record.Notice{Kind: "next-change", Role: claim.RoleArchitect,
		Reason: nextChangeReason(started, carried)}); err != nil {
		return nil, err
	}
	return &started, nil
}

func nextGeneration(issue record.Issue) uint64 {
	return issue.Generation + 1
}

func (e *Engine) followKeptMerge(ctx context.Context, tx pgx.Tx, key string) error {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil {
		return err
	}
	if issue == nil {
		return fmt.Errorf("record the merge the next change of %s follows: the issue has no record after its clear", key)
	}
	if issue.NextChangeFollows == issue.Merge.Number && issue.NextChangeFollowsRepo == issue.Merge.Repo {
		return nil
	}
	issue.NextChangeFollows, issue.NextChangeFollowsRepo = issue.Merge.Number, issue.Merge.Repo
	return e.WriteIssue(ctx, tx, *issue)
}

func (e *Engine) nextChangeStatus(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	if issue.Status == "todo" {
		return nil
	}
	return e.enqueue(ctx, tx, issue.Key, record.NextChangeStatusWrite("todo", issue.Status))
}

func nextChangeReason(issue record.Issue, reasons []record.Defect) string {
	text := fmt.Sprintf("The next change of %s started as generation %d, on its own branch with its approved design kept.", issue.Key, issue.Generation)
	if named := reasonLines(reasons); len(named) > 0 {
		text += " It carries these reasons:" + bulleted(named) + "\nIt waits in the admission line for a slot."
	} else {
		text += " It waits in the admission line for a slot."
	}
	if carriesRequest(reasons) {
		text += "\n" + requestInstruction
	}
	return text
}

func carriesRequest(reasons []record.Defect) bool {
	return slices.ContainsFunc(reasons, func(reason record.Defect) bool { return reason.Kind == record.DefectKindRequest })
}

func reasonLines(reasons []record.Defect) []string {
	var named []string
	for _, reason := range reasons {
		text := reason.Text
		if reason.Check != "" {
			text = "check " + reason.Check + ": " + text
		}
		named = append(named, fmt.Sprintf("%d (%s) %s", reason.ID, reason.Kind, text))
	}
	return named
}

func changeReasons(issue record.Issue, view closeView) []record.Defect {
	var reasons []record.Defect
	for _, defect := range view.facts.Defects {
		if record.CarriedNow(defect, issue) || !defect.Open() {
			continue
		}
		if defect.Kind == record.DefectKindCheck && !failedInRead(view, defect.Check) {
			continue
		}
		reasons = append(reasons, defect)
	}
	return reasons
}

func failedInRead(view closeView, check string) bool {
	for _, waiting := range view.wait.Checks {
		if waiting.Check == check && waiting.State == record.CheckStateFail {
			return true
		}
	}
	return false
}

func waitsInRead(view closeView, check string) bool {
	return slices.ContainsFunc(view.wait.Checks, func(w record.CheckWait) bool { return w.Check == check })
}

func productionChecksPass(view closeView) bool {
	if view.answer == nil || view.facts.Read == nil || view.facts.Read.Generation != view.facts.Generation {
		return false
	}
	found := false
	for i := range view.answer.Results.Checks {
		block := &view.answer.Results.Checks[i]
		if !lookRunsCheck(block) {
			continue
		}
		found = true
		if waitsInRead(view, block.BlockID) {
			return false
		}
	}
	return found
}

func (e *Engine) recordCheckReasons(ctx context.Context, tx pgx.Tx, issue record.Issue, view closeView) error {
	if view.wait.Unread {
		return nil
	}
	held, err := e.store.Defects(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	for _, failed := range view.wait.Checks {
		if failed.State != record.CheckStateFail {
			continue
		}
		known := false
		for _, defect := range held {
			if defect.Kind != record.DefectKindCheck {
				continue
			}
			if defect.Result != "" && defect.Result == failed.Result {
				known = true
				break
			}
			if defect.Check == failed.Check && defect.Open() && checkReasonStands(defect, issue) {
				known = true
				break
			}
		}
		if known {
			continue
		}
		id, err := e.store.PutDefect(ctx, tx, record.Defect{Issue: issue.Key, Generation: issue.Generation, Kind: record.DefectKindCheck,
			Text: checkFailedText(failed), Check: failed.Check, Result: failed.Result, Head: failed.Commit, ReportedAt: e.now()})
		if err != nil {
			return err
		}
		e.logOnCommit(ctx, "workflow: a check Dispatch computes as failed is a reason of the next change", "issue", issue.Key,
			"generation", issue.Generation, "check", failed.Check, "result", failed.Result, "defect", id)
	}
	return nil
}

func checkReasonStands(defect record.Defect, issue record.Issue) bool {
	return !record.CarriedNow(defect, issue) || record.OnNextChange(issue) && defect.CarriedBy == issue.NextChange
}

func checkFailedText(failed record.CheckWait) string {
	text := "Dispatch computes check " + failed.Check + " as failed after the merge."
	if failed.Result != "" {
		text += " Its deciding result is " + failed.Result + "."
	}
	return text
}

func (e *Engine) recordUnmergedReasons(ctx context.Context, tx pgx.Tx, issue record.Issue, view closeView) error {
	if len(view.wait.Unmerged) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(view.wait.Unmerged))
	for _, defect := range view.facts.Defects {
		if defect.Kind == record.DefectKindUnmergedHead {
			seen[defect.Head] = struct{}{}
		}
	}
	for _, unmerged := range view.wait.Unmerged {
		if _, known := seen[unmerged.Head]; known {
			continue
		}
		id, err := e.store.PutDefect(ctx, tx, record.Defect{Issue: issue.Key, Generation: issue.Generation, Kind: record.DefectKindUnmergedHead,
			Text: unmergedHeadText(unmerged), Head: unmerged.Head, UnmergedTask: unmerged.Task, ReportedAt: e.now()})
		if err != nil {
			return err
		}
		seen[unmerged.Head] = struct{}{}
		e.logOnCommit(ctx, "workflow: a task's passed head that no merged head holds is a reason of the next change", "issue", issue.Key,
			"generation", issue.Generation, "task", unmerged.Task, "head", unmerged.Head, "defect", id)
	}
	return nil
}

func unmergedHeadText(unmerged record.UnmergedHead) string {
	return "task " + unmerged.Task + " passed at " + unmerged.Head + ", which no merged head holds: this change carries that head as its input, so its work is not lost. " +
		"Merge that commit itself into the change: a cherry-pick or a rebase makes another commit, which does not count"
}

func (e *Engine) changeDue(issue record.Issue, view closeView) (time.Time, bool) {
	if view.wait.Unread {
		return time.Time{}, false
	}
	if !issue.MergerCompletionOwed {
		return time.Time{}, true
	}
	merged := issue.Merge.MergedAt
	if merged.IsZero() {
		merged = view.facts.Entered
	}
	fallback := merged.UTC().Add(MergerCompletionBound)
	if !e.now().Before(fallback) {
		return time.Time{}, true
	}
	return fallback, false
}

func (e *Engine) changeOpenedNoPullRequest(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	pr, err := e.store.MergeRunPullRequestRow(ctx, tx, issue.Key)
	if err != nil || pr == nil {
		return true, err
	}
	return e.followedMerge(issue, pr), nil
}

func (e *Engine) followedMerge(issue record.Issue, pr *record.PullRequest) bool {
	return pr.State == record.PullRequestMerged && pr.Number == issue.NextChangeFollows &&
		e.sameRepository(pr.Repo, issue.NextChangeFollowsRepo)
}

type changeCause string

const (
	changeResolved         changeCause = ""
	changeUnread           changeCause = "unread"
	changeReadOfOtherRun   changeCause = "read_generation_differs"
	changeReasonUnresolved changeCause = "unresolved_reason"
	changeOpenedPR         changeCause = "opened_pr"
)

func changeUnresolved(issue record.Issue, view closeView) changeCause {
	if read := view.facts.Read; read != nil && read.Generation != issue.Generation {
		return changeReadOfOtherRun
	}
	if view.wait.Unread {
		return changeUnread
	}
	production := false
	for _, defect := range view.facts.Defects {
		if defect.CarriedBy != issue.NextChange || !defect.Open() {
			continue
		}
		switch defect.Kind {
		case record.DefectKindProduction:
			production = true
			if !productionRecovered(issue, defect, view.assessed, view.facts.Read.ReadAt) {
				return changeReasonUnresolved
			}
		case record.DefectKindCheck:
			if waitsInRead(view, defect.Check) || awaitsApproval(view, defect.Check) {
				return changeReasonUnresolved
			}
		default:
			return changeReasonUnresolved
		}
	}
	if production && !productionChecksPass(view) {
		return changeReasonUnresolved
	}
	return changeResolved
}

func awaitsApproval(view closeView, check string) bool {
	if view.answer == nil || view.answer.Approval == nil {
		return false
	}
	approval := view.answer.Approval
	if approval.Version == 0 {
		return !slices.ContainsFunc(approval.Current, func(block dispatch.DocumentBlock) bool {
			return block.Type == record.CheckBlockType && block.ID == check
		})
	}
	return slices.Contains(record.UnapprovedChecks(approval), check)
}

func productionRecovered(issue record.Issue, defect record.Defect, checks []record.ProductionCheck, readAt time.Time) bool {
	for i := range slices.Backward(checks) {
		check := checks[i]
		reasons := check.ReassessmentReasons(issue)
		if len(reasons) == 0 {
			continue
		}
		if !slices.ContainsFunc(reasons, func(reason record.WaitReason) bool { return reason.ID == defect.ID }) ||
			check.ClosedAt != nil && readAt.Before(*check.ClosedAt) {
			return false
		}
		return defect.Head != "" && check.OfMerge(record.Merge{SHA: defect.Head}) &&
			defect.Generation < issue.Generation && check.OpenedAt.After(defect.ReportedAt) &&
			!check.Open() && check.Outcome == record.CheckRecorded
	}
	return false
}

func (e *Engine) endChange(ctx context.Context, tx pgx.Tx, issue record.Issue, withdrawn []record.WaitWithdrawal) error {
	now := e.now()
	ended := issue
	ended.NextChange = 0
	ended.SetChildrenWait(nil)
	ended.Awaiting = nil
	if err := e.endTasks(ctx, tx, &ended, phase.Verifying, record.DoneStatus); err != nil {
		return err
	}
	if err := e.status(ctx, tx, issue, PhaseStatus(phase.Verifying), ""); err != nil {
		return err
	}
	if status := PhaseStatus(phase.Verifying); status != "" {
		ended.Status = status
	}
	ended, err := e.writeIssue(ctx, tx, ended)
	if err != nil {
		return err
	}
	entering, err := enteredAt(ended, now)
	if err != nil {
		return err
	}
	after, err := e.closeWaitFrom(ctx, tx, ended, entering)
	if err != nil {
		return err
	}
	old, err := storedWaitOf(issue)
	if err != nil {
		return err
	}
	stored := e.waitOf(ended, after, old, now)
	stored.Entered, stored.EnteredGeneration = after.facts.Entered, after.facts.EnteredGeneration
	stored.Ended = &record.WaitChangeEnd{Generation: issue.NextChange, At: now}
	stored.Withdrawn = append(stored.Withdrawn, withdrawn...)
	if err := putStoredWait(&ended, stored); err != nil {
		return err
	}
	if err := e.WriteIssue(ctx, tx, ended); err != nil {
		return err
	}
	if err := e.store.MarkIssueMoved(ctx, tx, ended.Key, now); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a next change that opened no pull request ended", "issue", ended.Key, "generation", issue.NextChange,
		"mergeCommit", ended.Merge.SHA)
	if err := e.waitEntered(ctx, tx, ended, after, nil); err != nil {
		return err
	}
	if checkHeldBack(after.wait) || e.checkRole() == "" {
		return nil
	}
	return e.openChecksInVerifying(ctx, tx, ended, after.assessed)
}

func (e *Engine) changeMerged(ctx context.Context, tx pgx.Tx, issue record.Issue, pr *record.PullRequest, at time.Time) (record.Issue, *record.WaitChangeEnd, error) {
	carried := issue.Generation
	if issue.NextChange != carried {
		if err := e.store.MergeDefects(ctx, tx, issue.Key, carried, at); err != nil {
			return issue, nil, err
		}
		return issue, nil, nil
	}
	if err := e.store.MergeDefects(ctx, tx, issue.Key, carried, at); err != nil {
		return issue, nil, err
	}
	issue.NextChange = 0
	number := 0
	if pr != nil {
		number = pr.Number
	}
	e.logOnCommit(ctx, "workflow: a next change merged its pull request", "issue", issue.Key, "generation", carried, "pullRequest", number)
	return issue, &record.WaitChangeEnd{Generation: carried, PullRequest: number, At: at}, nil
}

func (e *Engine) mergedEntry(ctx context.Context, tx pgx.Tx, s *TaskScope, pr *record.PullRequest, now time.Time) (*record.WaitChangeEnd, error) {
	issue := s.issue
	at := issue.Merge.MergedAt
	if at.IsZero() {
		at = now
	}
	issue, ended, err := e.changeMerged(ctx, tx, issue, pr, at)
	if err != nil {
		return nil, err
	}
	if err := e.closeEarlierCheck(ctx, tx, issue); err != nil {
		return nil, err
	}
	merger, err := e.phaseRowOn(ctx, tx, issue, s.walk, claim.RoleMerger)
	if err != nil {
		return nil, err
	}
	entry, err := e.entryRunOn(ctx, tx, issue, s.walk, claim.RoleMerger)
	if err != nil {
		return nil, err
	}
	issue.MergerCompletionOwed = entry.Entry.Task != "" && !merger.Completed()
	s.issue = issue
	return ended, nil
}

func (e *Engine) startChangeIfDue(ctx context.Context, tx pgx.Tx, key string) (bool, error) {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil || issue.Phase != phase.Verifying || !InWorkflow(*issue) {
		return false, err
	}
	view, err := e.closeWait(ctx, tx, *issue)
	if err != nil {
		return false, err
	}
	if err := e.recordCheckReasons(ctx, tx, *issue, view); err != nil {
		return false, err
	}
	if err := e.recordUnmergedReasons(ctx, tx, *issue, view); err != nil {
		return false, err
	}
	if view, err = e.closeWait(ctx, tx, *issue); err != nil {
		return false, err
	}
	reasons := changeReasons(*issue, view)
	if len(reasons) == 0 {
		return false, nil
	}
	at, due := e.changeDue(*issue, view)
	if !due {
		if !at.IsZero() {
			return false, e.askCloseReadAt(ctx, tx, *issue, at)
		}
		return false, nil
	}
	open, err := e.store.OpenRuns(ctx, tx, []string{key})
	if err != nil {
		return false, err
	}
	if len(open) > 0 {
		e.logOnCommit(ctx, "workflow: the next change of an issue waits for its open runs", "issue", key,
			"generation", issue.Generation, "runs", len(open))
		return false, nil
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return false, err
	}
	started, err := e.StartNextChange(ctx, tx, *issue, reasons, ChangeInPlace(*issue))
	return started != nil, err
}

func (e *Engine) judgeOpenChange(ctx context.Context, tx pgx.Tx, issue record.Issue, withdrawn []record.WaitWithdrawal, workFinished bool) error {
	if !worksOpenChange(issue) {
		e.logOnCommit(ctx, "workflow: an issue at done works no change, so its open change is not judged", "issue", issue.Key,
			"phase", issue.Phase, "status", issue.Status, "generation", issue.Generation, "change", issue.NextChange)
		return nil
	}
	view, err := e.closeWait(ctx, tx, issue)
	if err != nil {
		return err
	}
	if err := e.recordCheckReasons(ctx, tx, issue, view); err != nil {
		return err
	}
	if err := e.recordUnmergedReasons(ctx, tx, issue, view); err != nil {
		return err
	}
	if view, err = e.closeWait(ctx, tx, issue); err != nil {
		return err
	}
	if !record.AcceptedPhase(record.StandsAt(issue)) {
		if joined := changeReasons(issue, view); len(joined) > 0 {
			if err := e.joinReasons(ctx, tx, issue, joined); err != nil {
				return err
			}
			if view, err = e.closeWait(ctx, tx, issue); err != nil {
				return err
			}
		}
	}
	none, err := e.changeOpenedNoPullRequest(ctx, tx, issue)
	if err != nil {
		return err
	}
	cause := changeUnresolved(issue, view)
	if none && cause == changeResolved {
		return e.endChange(ctx, tx, issue, withdrawn)
	}
	if none && workFinished {
		if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: "next-change", Role: claim.RoleArchitect, Reason: fmt.Sprintf(
			"The tasks for change %d of %s finished without opening a pull request. The change is still open. Review close-wait.md and give the change more work if needed.",
			issue.NextChange, issue.Key)}); err != nil {
			return err
		}
	}
	resolved := cause == changeResolved
	if !none {
		cause = changeOpenedPR
	}
	read := view.facts.Read
	var readGeneration uint64
	if read != nil {
		readGeneration = read.Generation
	}
	e.logOnCommit(ctx, "workflow: an open next change stays open", "issue", issue.Key, "cause", string(cause), "phase", issue.Phase,
		"generation", issue.Generation, "change", issue.NextChange, "no_own_pull_request", none, "resolved", resolved,
		"unread", view.wait.Unread, "read", read != nil, "read_generation", readGeneration)
	return e.storeWait(ctx, tx, issue, view, withdrawn)
}

func (e *Engine) joinReasons(ctx context.Context, tx pgx.Tx, issue record.Issue, reasons []record.Defect) error {
	ids := make([]int64, 0, len(reasons))
	for _, reason := range reasons {
		ids = append(ids, reason.ID)
	}
	if err := e.store.CarryDefects(ctx, tx, issue.Key, issue.NextChange, "", ids); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: a reason joins the open next change", "issue", issue.Key, "generation", issue.NextChange, "reasons", ids)
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: "next-change", Role: claim.RoleArchitect, Reason: fmt.Sprintf(
		"These reasons joined the open next change %d of %s, which carries them:%s\nIts later steps take them.",
		issue.NextChange, issue.Key, bulleted(reasonLines(reasons)))})
}

func nextChangeStartAt(issue record.Issue) *record.StartAt {
	if !record.OnNextChange(issue) || !issue.NextChangeStart.Merged() {
		return nil
	}
	base := issue.NextChangeStart.Base
	if base == "" {
		base = issue.DefaultBranch
	}
	if base == "" {
		return nil
	}
	return &record.StartAt{Bookmark: claim.IssueBranch(issue.Key), Base: base, MergedHead: issue.NextChangeStart.Head}
}

func (e *Engine) branchStartOf(ctx context.Context, tx pgx.Tx, issue record.Issue) (record.Merge, error) {
	merges, snapshot, err := e.mergesOfRun(ctx, tx, issue, "the start of a next change")
	if err != nil {
		return record.Merge{}, err
	}
	var newest *record.PullRequest
	for _, pr := range merges {
		if pr.MergedIntoIssueBase || !e.sameRepository(pr.Repo, issue.Repo) {
			continue
		}
		if newest == nil || e.mergedAfter(pr, newest, snapshot) {
			newest = pr
		}
	}
	if newest == nil {
		if snapshot == nil && issue.Merge.Merged() && (issue.Merge.Repo == "" || e.sameRepository(issue.Merge.Repo, issue.Repo)) {
			return record.Merge{Number: issue.Merge.Number, Base: issue.Merge.Base, Head: issue.Merge.Head}, nil
		}
		return record.Merge{}, nil
	}
	merge := e.mergeOf(issue, *newest)
	return record.Merge{Number: merge.Number, Base: merge.Base, Head: merge.Head}, nil
}
