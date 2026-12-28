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

const MergerCompletionBound = time.Hour

type ChangePlace struct {
	Tree       string
	Parent     *string
	WaitsSince *time.Time
	Request    *Request
	Carry      *VersionCarry
	// Pending names the heads a counted read found an open pull request of the issue still holds.
	// StartNextChange does not carry their live reasons unless its reasons name them. Only the
	// change the engine starts on a read sets it; a requested change carries every live reason.
	Pending []string
}

func ChangeInPlace(issue record.Issue) ChangePlace {
	return ChangePlace{Tree: issue.Tree, Parent: issue.Parent}
}

func (e *Engine) ChangeCarry(ctx context.Context, tx pgx.Tx, issue record.Issue) (*VersionCarry, error) {
	return e.pendingVersion(ctx, tx, issue)
}

func (e *Engine) StartNextChange(ctx context.Context, tx pgx.Tx, issue record.Issue, reasons []record.Defect, place ChangePlace) (*record.Issue, error) {
	if record.OnNextChange(issue) {
		e.logOnCommit(ctx, "workflow: no next change starts while one of the issue is open", "issue", issue.Key,
			"generation", issue.Generation, "open", issue.NextChange)
		return nil, nil
	}
	carry := place.Carry
	if carry == nil {
		var err error
		if carry, err = e.pendingVersion(ctx, tx, issue); err != nil {
			return nil, err
		}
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
	carried, err := e.store.CarryNextChangeDefects(ctx, tx, issue.Key, next, ids, place.Pending)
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
	old, err := storedWaitOf(issue)
	if err != nil {
		return nil, err
	}
	if issue.Merge.Merged() && e.retainedDelivery(issue, old) == nil {
		owed, err := e.independentPassesOwed(ctx, tx, issue, old)
		if err != nil {
			return nil, err
		}
		merge := issue.Merge
		old.RetainedDelivery = &record.WaitDelivery{Repo: merge.Repo, Pull: merge.Number, Head: merge.Head, SHA: merge.SHA, Owed: owed}
	}
	entering := old
	entering.Entered, entering.EnteredGeneration = now, next
	view, err := e.closeWaitFrom(ctx, tx, started, entering)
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
	if err := e.carryVersion(ctx, tx, started.Key, carry, &started); err != nil {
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
		// The counterpart for a head: a counted read that no longer reports the head as unmerged has
		// answered the reason, so the next change does not take it. An unread or failed read reports
		// no heads at all and leaves every one of them standing.
		if defect.Kind == record.DefectKindUnmergedHead && !view.wait.Unread && !unmergedInRead(view, defect.Head) {
			continue
		}
		reasons = append(reasons, defect)
	}
	return reasons
}

func unmergedInRead(view closeView, head string) bool {
	return slices.ContainsFunc(view.wait.Unmerged, func(unmerged record.UnmergedHead) bool { return unmerged.Head == head })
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
	place := ChangeInPlace(*issue)
	// A head an open pull request of the issue still holds is not this change's work, though the
	// change opens for another reason.
	for _, pending := range view.wait.InFlight {
		place.Pending = append(place.Pending, pending.Head)
	}
	started, err := e.StartNextChange(ctx, tx, *issue, reasons, place)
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

func nextChangeStartOnBranch(issue record.Issue, branch string) *record.StartAt {
	if branch != "" && branch != claim.IssueBranch(issue.Key) {
		return nil
	}
	return nextChangeStartAt(issue)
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
		if !e.sameRepository(pr.Repo, issue.Repo) {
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
