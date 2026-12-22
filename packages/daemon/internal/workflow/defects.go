package workflow

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// maxOpenDefects is the most open reported defects an issue holds (record.DefectKindDefect): each
// is rendered whole into close-wait.md, which Dispatch holds to a megabyte, and carried by the
// next change, so neither may grow without end, and a role that finds more than this has found
// work its owning architect should weigh as one, not carry as twenty separate reports.
const maxOpenDefects = 20

// defectReport applies a role's report_defect (intake.DefectReport, D8). It is refused, recording
// nothing, for an issue the record does not hold (ISSUE_NOT_FOUND), in a tree that lingers
// (TREE_LINGERING), after the issue's close (DEFECT_ISSUE_CLOSED), before the relevant task's
// last step passed (DEFECT_BEFORE_LAST_STEP), or for a caller that may not report there
// (DEFECT_CALLER_NOT_ALLOWED, mayReportDefect).
// A report of an open defect with the same text, after folding white space, returns its id.
// A report naming a check whose reason still stands joins that reason without recording a new
// defect. A reason that a change already answered takes no report. A report that would exceed
// maxOpenDefects is refused DEFECT_LIMIT_REACHED. Otherwise it records the
// defect at the issue's generation, writes it into the stored wait that close-wait.md renders
// (waitNamesDefects), and tells the owning architect where another role reported it
// (defect-reported).
//
// It moves no phase and completes nothing: the role goes on with its step. Only the next change
// turns a defect into work (StartNextChange, Tasks 6 and 7), which this report does not start.
// The answer names the generation of the change that will carry the defect: the one after the
// issue's, or the change that already carries the reason a report joined.
func (e *Engine) defectReport(ctx context.Context, tx pgx.Tx, fact intake.DefectReport) (intake.Result, error) {
	issue, refusal, err := e.defectIssue(ctx, tx, fact.Issue, "this report of a defect recorded nothing")
	if err != nil || refusal != nil {
		return intake.Result{Refusal: refusal}, err
	}
	lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree)
	if err != nil {
		return intake.Result{}, err
	}
	if lingers {
		return refusedLingering(issue, "this report of a defect"), nil
	}
	if issue.Phase == phase.Done || issue.Status == record.DoneStatus {
		return refused("DEFECT_ISSUE_CLOSED", fmt.Sprintf(
			"%s is closed, so no change of it carries a defect; report it as a finding outside the issue. This report recorded nothing.", issue.Key)), nil
	}
	allowed, err := e.mayReportDefect(ctx, tx, issue, fact)
	if err != nil {
		return intake.Result{}, err
	}
	pastLastStep := record.StandsIn(issue, phase.Retro, phase.Merging, phase.Verifying) || allowed && fact.Role != claim.RoleArchitect
	if !pastLastStep {
		return refused("DEFECT_BEFORE_LAST_STEP", fmt.Sprintf(
			"%s stands in %s, and a step of its task is still to pass: a gap found now goes back by request_backward_move, or by the owner's return in accepting. This report recorded nothing.",
			issue.Key, record.StandsAt(issue))), nil
	}
	if !allowed {
		return intake.Result{Refusal: &intake.Refusal{Status: http.StatusForbidden, Code: "DEFECT_CALLER_NOT_ALLOWED", Message: fmt.Sprintf(
			"the %s may not report a defect of %s while it stands in %s: a worker reports during its retro, the merger while its task merges or still owes its completion, and the owning architect from retro on. This report recorded nothing.",
			fact.Role, issue.Key, record.StandsAt(issue))}}, nil
	}
	open, err := e.store.OpenDefects(ctx, tx, issue.Key)
	if err != nil {
		return intake.Result{}, err
	}
	// The change that will carry a defect: the one whose carry of it holds, else the next, which an
	// uncarried defect and one an earlier generation left carried both wait for (record.CarriedNow).
	carrier := func(defect record.Defect) uint64 {
		if record.CarriedNow(defect, issue) {
			return defect.CarriedBy
		}
		return issue.Generation + 1
	}
	text := foldedDefectText(fact.Text)
	for _, defect := range open {
		if defect.Kind == record.DefectKindDefect && foldedDefectText(defect.Text) == text {
			return intake.Result{Defect: &intake.DefectAnswer{Defect: defect.ID, State: intake.DefectSame, NextChange: carrier(defect)}}, nil
		}
	}
	if fact.Check != "" {
		for _, defect := range open {
			if defect.Kind == record.DefectKindCheck && defect.Check == fact.Check && checkReasonStands(defect, issue) {
				return intake.Result{Defect: &intake.DefectAnswer{Defect: defect.ID, State: intake.DefectJoined, NextChange: carrier(defect)}}, nil
			}
		}
	}
	reported := 0
	for _, defect := range open {
		if defect.Kind == record.DefectKindDefect {
			reported++
		}
	}
	if reported >= maxOpenDefects {
		return refused("DEFECT_LIMIT_REACHED", fmt.Sprintf(
			"%s holds %d open reported defects, the most an issue holds: withdraw one that is no defect, or fold this one into one that stands. This report recorded nothing.",
			issue.Key, reported)), nil
	}
	id, err := e.store.PutDefect(ctx, tx, record.Defect{Issue: issue.Key, Generation: issue.Generation, Kind: record.DefectKindDefect,
		Text: strings.TrimSpace(fact.Text), Role: fact.Role, Head: fact.Head, Check: fact.Check, ReportedAt: e.now()})
	if err != nil {
		return intake.Result{}, err
	}
	if err := e.waitNamesDefects(ctx, tx, issue, nil, fact.Role == claim.RoleMerger); err != nil {
		return intake.Result{}, err
	}
	if fact.Role != claim.RoleArchitect {
		if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: "defect-reported", Role: claim.RoleArchitect, Reason: fmt.Sprintf(
			"The %s reported defect %d of %s at head %s. The next change of %s carries it after the merge; withdraw it with withdraw_defect where it is no defect.",
			fact.Role, id, issue.Key, fact.Head, issue.Key)}); err != nil {
			return intake.Result{}, err
		}
	}
	e.logOnCommit(ctx, "workflow: a defect of the change was reported", "issue", issue.Key, "defect", id, "role", fact.Role,
		"phase", issue.Phase, "generation", issue.Generation)
	return intake.Result{Defect: &intake.DefectAnswer{Defect: id, State: intake.DefectRecorded, NextChange: issue.Generation + 1}}, nil
}

// defectWithdrawal applies the owning architect's withdraw_defect (intake.DefectWithdrawal, D8).
// It is refused, changing nothing, for an issue the record does not hold (ISSUE_NOT_FOUND), for a
// caller that does not own the issue by the rule of sign_off (DEFECT_WITHDRAW_NOT_OWNER), for an id
// the issue holds no defect of (DEFECT_NOT_FOUND), for a failed check's or a production check's
// reason, which only a new approved version of the Verification document changes
// (DEFECT_IS_A_CHECK), and for a defect a merged change carried, which is done
// (DEFECT_IN_MERGED_CHANGE). A defect a withdrawal already ended is answered withdrawn again, and
// nothing is written. A request for new work a person made (record.DefectKindRequest with
// record.RequesterPerson) is refused DEFECT_REQUEST_OF_A_PERSON: only that person ends it with no
// pull request, by setting the issue done. Otherwise the defect ends with the reason, and the
// stored wait names the withdrawal once, in the version close-wait.md writes for it; in verifying
// that is the close's own judgement (judgeCloseNoting), and on an open next change the change's
// (judgeOpenChange), since a withdrawal is an event each is judged on again. That judgement reads
// the newest read of the checks, which came before the withdrawal: the production check opens only
// when a read lands with no reason waiting (openCheckAtRead, which closeChecksRead alone runs), and
// the change ends with no pull request only at a fresh read (changeUnresolved). So where the checks
// are judged (checksJudged), the withdrawal also asks for a read of them now (askCloseRead), whose
// landing judges the close or the change again (closeChecksRead), and the withdrawal of the last
// reason waits for no other event. On an issue at done the withdrawal asks for no read and judges
// no change (worksOpenChange); where the issue holds a stored wait, that wait names the withdrawal
// among its withdrawals (waitNamesDefects).
func (e *Engine) defectWithdrawal(ctx context.Context, tx pgx.Tx, fact intake.DefectWithdrawal) (intake.Result, error) {
	issue, refusal, err := e.defectIssue(ctx, tx, fact.Issue, "this withdrawal changed nothing")
	if err != nil || refusal != nil {
		return intake.Result{Refusal: refusal}, err
	}
	owns, err := e.ownsBySignOff(ctx, tx, fact.By, issue)
	if err != nil {
		return intake.Result{}, err
	}
	if !owns {
		return intake.Result{Refusal: &intake.Refusal{Status: http.StatusForbidden, Code: "DEFECT_WITHDRAW_NOT_OWNER", Message: fmt.Sprintf(
			"only the architect that owns %s by the rule of sign_off withdraws a defect of it. This withdrawal changed nothing.", issue.Key)}}, nil
	}
	defect, err := e.store.Defect(ctx, tx, issue.Key, fact.Defect)
	if err != nil {
		return intake.Result{}, err
	}
	if defect == nil {
		return intake.Result{Refusal: intake.DefectNotFound(issue.Key, fmt.Sprint(fact.Defect))}, nil
	}
	switch {
	case defect.Kind == record.DefectKindCheck || defect.Kind == record.DefectKindProduction:
		return refused("DEFECT_IS_A_CHECK", fmt.Sprintf(
			"defect %d of %s is a %s check's fail, which only a new approved version of the Verification document changes. This withdrawal changed nothing.",
			defect.ID, issue.Key, defect.Kind)), nil
	case defect.Kind == record.DefectKindUnmergedHead:
		return refused("DEFECT_HEAD_NOT_MERGED", fmt.Sprintf(
			"Reason %d of %s records a task commit that no merge contains. Merge the commit to answer it. This withdrawal changed nothing.",
			defect.ID, issue.Key)), nil
	case defect.MergedAt != nil:
		return refused("DEFECT_IN_MERGED_CHANGE", fmt.Sprintf(
			"defect %d of %s was carried by change %d, which merged: it is done. This withdrawal changed nothing.", defect.ID, issue.Key, defect.CarriedBy)), nil
	case defect.WithdrawnAt != nil:
		return intake.Result{Defect: &intake.DefectAnswer{Defect: defect.ID, State: intake.DefectWithdrawn}}, nil
	case defect.Kind == record.DefectKindRequest && defect.Role == record.RequesterPerson:
		return refused("DEFECT_REQUEST_OF_A_PERSON", fmt.Sprintf(
			"Request %d of %s is a person's request for new work. Only that person ends it with no pull request, so ask them to set %s to done. This withdrawal changed nothing.",
			defect.ID, issue.Key, issue.Key)), nil
	}
	now := e.now()
	reason := strings.TrimSpace(fact.Reason)
	ended, err := e.store.WithdrawDefect(ctx, tx, issue.Key, defect.ID, reason, now)
	if err != nil {
		return intake.Result{}, err
	}
	if !ended {
		return intake.Result{}, fmt.Errorf("withdraw defect %d of %s: the record read it open and ended none", defect.ID, issue.Key)
	}
	if err := e.waitNamesDefects(ctx, tx, issue, []record.WaitWithdrawal{{ID: defect.ID, Kind: defect.Kind, Text: defect.Text, Reason: reason, At: now}}, false); err != nil {
		return intake.Result{}, err
	}
	if after, err := e.store.Issue(ctx, tx, issue.Key); err != nil {
		return intake.Result{}, err
	} else if after != nil && checksJudged(*after) {
		if err := e.askCloseRead(ctx, tx, *after); err != nil {
			return intake.Result{}, err
		}
	}
	e.logOnCommit(ctx, "workflow: a reported defect was withdrawn", "issue", issue.Key, "defect", defect.ID, "phase", issue.Phase)
	return intake.Result{Defect: &intake.DefectAnswer{Defect: defect.ID, State: intake.DefectWithdrawn}}, nil
}

// defectIssue is the record of key, or the 404 ISSUE_NOT_FOUND refusal of a call on an issue the
// record does not hold, whose sentence ends with what the call did.
func (e *Engine) defectIssue(ctx context.Context, tx pgx.Tx, key, did string) (record.Issue, *intake.Refusal, error) {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil {
		return record.Issue{}, nil, err
	}
	if issue == nil {
		return record.Issue{}, &intake.Refusal{Status: http.StatusNotFound, Code: "ISSUE_NOT_FOUND", Message: fmt.Sprintf("%s is not recorded; %s.", key, did)}, nil
	}
	return *issue, nil, nil
}

// mayReportDefect says whether fact's caller may report a defect of issue, which stands past its
// task's last step: the worker of its open retro, the merger by its own merge run
// (mergerMayReportDefect), and the architect that owns the issue by the rule of sign_off from retro
// on, a hold included.
func (e *Engine) mayReportDefect(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DefectReport) (bool, error) {
	if fact.Role == claim.RoleArchitect {
		return e.ownsBySignOff(ctx, tx, fact.By, issue)
	}
	if fact.Role == claim.RoleMerger {
		ok, err := e.mergerMayReportDefect(ctx, tx, issue, fact.By)
		if err != nil || ok || issue.Phase != phase.Retro {
			return ok, err
		}
	}
	if issue.Phase == phase.Retro {
		runs, err := e.store.OpenRuns(ctx, tx, []string{issue.Key})
		if err != nil {
			return false, err
		}
		for i := range runs {
			run := &runs[i]
			if run.Ref.Generation() == issue.Generation && run.Ref.Kind() == record.PlaceRetro {
				return fact.By == run.Claim, nil
			}
		}
		// A legacy retro without a run record belongs to the issue's implementer.
		return fact.Role == claim.RoleImplementer, nil
	}
	if fact.By == "" {
		return false, nil
	}
	// An open retro names its actual agent, which may work another role's step. One agent can hold
	// the retros of two tasks of the generation (their implementers share an agent key), so the
	// reporter's retro is the one its claim serves (retroOnClaim, as the completion route reads it),
	// not the one row of the agent.
	retros, err := e.store.OpenTaskRetrosOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return false, err
	}
	retros = slices.DeleteFunc(retros, func(r record.RunRetro) bool { return r.Generation != issue.Generation })
	ref, found, err := retroOnClaim(ctx, e.store, tx, fact.By, retros)
	if err != nil || !found {
		return false, err
	}
	i := slices.IndexFunc(retros, func(r record.RunRetro) bool {
		return r.Agent == fact.By && supervise.RetroRun(r.Generation) == ref.Run && r.Task == ref.Task
	})
	if i < 0 || !retros[i].Open() {
		return false, nil
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return false, err
	}
	return record.TaskRetroHolds(issue, stored, retros[i]), nil
}

// mergerMayReportDefect says whether merger, a merger's claim, may report a defect of issue, read
// from its own run of a task's merge at the issue's generation. The merger reports a defect before
// its completion, which comes before each merge (prompts/roles/merger.md), so the merger of a task
// is judged by that task while another task still implements, not by the phase the issue's tasks
// derive: its open run while its task stands at merging, or its finished run while its task still
// owes that run's completion (PlanTask.MergerOwedEntry). A run with no plan rows, or a merger with no
// run of a task's merge, is judged by the issue: in merging, and in verifying until the merger's
// completion of the merged generation lands (Issue.MergerCompletionOwed).
func (e *Engine) mergerMayReportDefect(ctx context.Context, tx pgx.Tx, issue record.Issue, merger claim.Token) (bool, error) {
	byIssue := issue.Phase == phase.Merging || issue.Phase == phase.Verifying && issue.MergerCompletionOwed
	if merger == "" {
		return byIssue, nil
	}
	run, found, err := e.store.RunOfClaim(ctx, tx, issue.Key, issue.Generation, merger)
	if err != nil || found && (run.Role != claim.RoleMerger || run.Ref.Kind() != record.PlaceMerge) {
		return false, err
	}
	if found && run.Mark == record.RunOpen {
		return e.store.StepStands(ctx, tx, issue.Key, issue.Generation, merger, phase.Merging)
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return false, err
	}
	if stored == nil || !found {
		return byIssue, nil
	}
	if run.Entry.Entry == 0 {
		return false, nil
	}
	task, found := stored.TaskOf(run.Ref.Task().String())
	return found && task.MergerOwedEntry == run.Entry.Entry, nil
}

// ownsBySignOff says whether architect owns issue by the rule of sign_off: an architect of the
// issue's tree now (record.ArchitectOfTree) that is the issue's own architect or one above it
// (record.ArchitectAbove), as the workflow judges sign_off under the fact lock (requestRefusal).
func (e *Engine) ownsBySignOff(ctx context.Context, tx pgx.Tx, architect claim.Token, issue record.Issue) (bool, error) {
	if architect == "" {
		return false, nil
	}
	ofTree, err := record.ArchitectOfTree(ctx, e.store, tx, architect, issue)
	if err != nil || !ofTree {
		return false, err
	}
	return record.ArchitectAbove(ctx, e.store, tx, architect, issue)
}

// waitNamesDefects writes issue's open reported defects, and withdrawn, the defects a withdrawal
// just ended, into the stored wait that close-wait.md renders, and queues its write. The write
// keeps each withdrawal the wait already holds, since no version of the document has said it yet.
// In verifying that is the close's judgement (judgeCloseNoting), which reads the
// defects with every other term. The merger can report while the issue still stands in an earlier
// phase on account of another task; that report updates only the defects, not the close checks.
// A withdrawal also updates a wait that already exists, even at done.
func (e *Engine) waitNamesDefects(ctx context.Context, tx pgx.Tx, issue record.Issue, withdrawn []record.WaitWithdrawal, reportedFromMerge bool) error {
	if issue.Phase == phase.Verifying {
		return e.judgeCloseNoting(ctx, tx, issue, withdrawn)
	}
	early, err := e.hasEarlyMerge(ctx, tx, issue, "")
	if err != nil {
		return err
	}
	if early {
		return e.rememberEarlyCheckWait(ctx, tx, issue, withdrawn)
	}
	// An open next change ends with no pull request once each reason it carries is resolved, a
	// reported defect by its withdrawal, so a report or a withdrawal judges the change it works
	// (D7).
	if worksOpenChange(issue) {
		return e.judgeOpenChange(ctx, tx, issue, withdrawn, false)
	}
	if !reportedFromMerge && !record.StandsIn(issue, phase.Retro, phase.Merging) && len(issue.CloseWait) == 0 {
		return nil
	}
	open, err := e.store.OpenDefects(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	stored, err := storedWaitOf(issue)
	if err != nil {
		return err
	}
	stored.Defects = nil
	for _, defect := range open {
		if defect.Kind != record.DefectKindCheck && defect.Kind != record.DefectKindProduction {
			stored.Defects = append(stored.Defects, waitReason(defect))
		}
	}
	stored.Withdrawn = append(stored.Withdrawn, withdrawn...)
	if err := putStoredWait(&issue, stored); err != nil {
		return err
	}
	if err := e.WriteIssue(ctx, tx, issue); err != nil {
		return err
	}
	return e.publishWait(ctx, tx, issue)
}

// foldedDefectText is text trimmed, with each run of white space inside it one space: two reports
// whose texts fold to one are one defect (D8).
func foldedDefectText(text string) string {
	return strings.Join(strings.Fields(text), " ")
}
