package workflow

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// maxOpenDefects is the most open reported defects an issue holds (record.DefectKindDefect): each
// is rendered whole into close-wait.md, which Dispatch holds to a megabyte, and carried by the
// next change, so neither may grow without end, and a role that finds more than this has found
// work its owning architect should weigh as one, not carry as twenty separate reports.
const maxOpenDefects = 20

// defectReport applies a role's report_defect (intake.DefectReport, D8). It is refused, recording
// nothing, for an issue the record does not hold (ISSUE_NOT_FOUND), in a tree that lingers
// (TREE_LINGERING), after the issue's close (DEFECT_ISSUE_CLOSED), before its task's last step
// passed, which is everywhere but retro, merging and verifying, a hold from retro or merging and
// the parent held before its retro for its children included (DEFECT_BEFORE_LAST_STEP), and for a
// caller that may not report there (DEFECT_CALLER_NOT_ALLOWED, mayReportDefect). A report whose
// text, trimmed with its white space folded, is an open reported defect's of the issue is that
// defect, and one naming a check whose reason still stands (checkReasonStands) joins that reason:
// either answers that defect's id and records nothing. A reason that a change already answered
// takes no report, which is then a defect of its own. Past those, a report on an issue that holds
// maxOpenDefects open reported defects is refused DEFECT_LIMIT_REACHED. Otherwise it records the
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
	if !record.StandsIn(issue, phase.Retro, phase.Merging, phase.Verifying) {
		return refused("DEFECT_BEFORE_LAST_STEP", fmt.Sprintf(
			"%s stands in %s, and a step of its task is still to pass: a gap found now goes back by request_backward_move, or by the owner's return in accepting. This report recorded nothing.",
			issue.Key, record.StandsAt(issue))), nil
	}
	allowed, err := e.mayReportDefect(ctx, tx, issue, fact)
	if err != nil {
		return intake.Result{}, err
	}
	if !allowed {
		return intake.Result{Refusal: &intake.Refusal{Status: http.StatusForbidden, Code: "DEFECT_CALLER_NOT_ALLOWED", Message: fmt.Sprintf(
			"the %s may not report a defect of %s while it stands in %s: a worker reports during its retro, the merger in merging and in verifying until its completion of the merged generation lands, and the owning architect from retro on. This report recorded nothing.",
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
	if refusal := defectLimitRefusal(issue, open, 1); refusal != nil {
		return intake.Result{Refusal: refusal}, nil
	}
	ids, err := e.putDefects(ctx, tx, issue, []record.Defect{{Issue: issue.Key, Generation: issue.Generation, Kind: record.DefectKindDefect,
		Text: strings.TrimSpace(fact.Text), Role: fact.Role, Head: fact.Head, Check: fact.Check}})
	if err != nil {
		return intake.Result{}, err
	}
	return intake.Result{Defect: &intake.DefectAnswer{Defect: ids[0], State: intake.DefectRecorded, NextChange: issue.Generation + 1}}, nil
}

// defectLimitRefusal is DEFECT_LIMIT_REACHED where adding more reported defects to issue, whose
// open defects are open, would pass maxOpenDefects, and nil where the bound has room for them.
// Every recording of a reported defect is held to it: a role's report_defect (defectReport) and
// the failure of a done task that Legion records (recordDoneFailures).
func defectLimitRefusal(issue record.Issue, open []record.Defect, adding int) *intake.Refusal {
	reported := 0
	for _, defect := range open {
		if defect.Kind == record.DefectKindDefect {
			reported++
		}
	}
	if reported+adding <= maxOpenDefects {
		return nil
	}
	held := fmt.Sprintf("%s holds %d open reported defects, the most an issue holds", issue.Key, reported)
	if reported < maxOpenDefects {
		held = fmt.Sprintf("%s holds %d open reported defects, and the %d this report adds would pass %d, the most an issue holds",
			issue.Key, reported, adding, maxOpenDefects)
	}
	return refused("DEFECT_LIMIT_REACHED", held+": withdraw one that is no defect, or fold this one into one that stands. This report recorded nothing.").Refusal
}

// putDefects records defects, reported defects of issue that no open defect says and that the
// bound has room for (defectLimitRefusal), at the moment of the call, and answers their ids in
// order. It writes them into the stored wait that close-wait.md renders (waitNamesDefects), and
// tells the owning architect of each that another role reported (defect-reported).
func (e *Engine) putDefects(ctx context.Context, tx pgx.Tx, issue record.Issue, defects []record.Defect) ([]int64, error) {
	ids := make([]int64, len(defects))
	for i := range defects {
		defects[i].ReportedAt = e.now()
		id, err := e.store.PutDefect(ctx, tx, defects[i])
		if err != nil {
			return nil, err
		}
		ids[i] = id
	}
	if err := e.waitNamesDefects(ctx, tx, issue, nil); err != nil {
		return nil, err
	}
	for i, defect := range defects {
		if defect.Role != claim.RoleArchitect {
			if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: "defect-reported", Role: claim.RoleArchitect, Reason: fmt.Sprintf(
				"The %s reported defect %d of %s at head %s. The next change of %s carries it after the merge; withdraw it with withdraw_defect where it is no defect.",
				defect.Role, ids[i], issue.Key, defect.Head, issue.Key)}); err != nil {
				return nil, err
			}
		}
		e.logOnCommit(ctx, "workflow: a defect of the change was reported", "issue", issue.Key, "defect", ids[i], "role", defect.Role,
			"phase", issue.Phase, "generation", issue.Generation)
	}
	return ids, nil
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
// that is the close's own judgement (judgeCloseNoting), since a withdrawal is an event the close is
// judged on again. That judgement reads the newest read, which the withdrawn reason held, and the
// production check opens only at a read with no reason waiting (openCheckAtRead), so a withdrawal
// in verifying also asks for a read of the checks now: without it the withdrawal of the last
// defect left the issue waiting for whatever event read its checks next.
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
	case defect.MergedAt != nil:
		return refused("DEFECT_IN_MERGED_CHANGE", fmt.Sprintf(
			"defect %d of %s was carried by change %d, which merged: it is done. This withdrawal changed nothing.", defect.ID, issue.Key, defect.CarriedBy)), nil
	case defect.WithdrawnAt != nil:
		return intake.Result{Defect: &intake.DefectAnswer{Defect: defect.ID, State: intake.DefectWithdrawn}}, nil
	case defect.Kind == record.DefectKindRequest && defect.Role == record.RequesterPerson:
		return refused("DEFECT_REQUEST_OF_A_PERSON", fmt.Sprintf(
			"defect %d of %s is a person's request for new work. Only that person ends it with no pull request, so ask them to set %s to done. This withdrawal changed nothing.",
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
	if err := e.waitNamesDefects(ctx, tx, issue, []record.WaitWithdrawal{{ID: defect.ID, Text: defect.Text, Reason: reason, At: now}}); err != nil {
		return intake.Result{}, err
	}
	if after, err := e.store.Issue(ctx, tx, issue.Key); err != nil {
		return intake.Result{}, err
	} else if after != nil && after.Phase == phase.Verifying {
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
// task's last step: the worker of an open retro of this run, the implementer in the legacy retro
// phase, the merger in merging and in verifying until its completion of the merged generation
// lands (Issue.MergerCompletionOwed), and the architect that owns the issue by the rule of
// sign_off from retro on, a hold included. The open retro names its actual agent, which may work
// another role's step (retroAgent).
func (e *Engine) mayReportDefect(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DefectReport) (bool, error) {
	switch fact.Role {
	case claim.RoleImplementer:
		if issue.Phase == phase.Retro {
			return true, nil
		}
	case claim.RoleMerger:
		return issue.Phase == phase.Merging || issue.Phase == phase.Verifying && issue.MergerCompletionOwed, nil
	case claim.RoleArchitect:
		return e.ownsBySignOff(ctx, tx, fact.By, issue)
	}
	if fact.By == "" {
		return false, nil
	}
	open, err := e.store.OpenRetroOfIssue(ctx, tx, issue.Key)
	if err != nil || open == nil {
		return false, err
	}
	return open.Agent == fact.By && open.Generation == issue.Generation && record.RetroTaskHolds(issue, open.Generation), nil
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
// defects with every other term. Before the merge, in retro or merging or held from either, it
// replaces the stored wait's defects alone, keeping whatever an earlier entry into verifying left:
// nothing else of the close is read before the merge. Elsewhere it writes nothing, unless the
// issue holds a stored wait already, which then stops naming a withdrawn defect.
func (e *Engine) waitNamesDefects(ctx context.Context, tx pgx.Tx, issue record.Issue, withdrawn []record.WaitWithdrawal) error {
	if issue.Phase == phase.Verifying {
		return e.judgeCloseNoting(ctx, tx, issue, withdrawn)
	}
	// An open next change ends with no pull request once each reason it carries is resolved, a
	// reported defect by its withdrawal, so a report or a withdrawal judges the change (D7).
	if record.OnNextChange(issue) {
		return e.judgeOpenChange(ctx, tx, issue, withdrawn)
	}
	if !record.StandsIn(issue, phase.Retro, phase.Merging) && len(issue.CloseWait) == 0 {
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
