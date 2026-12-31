package workflow

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const maxOpenDefects = 20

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
		return e.unmergedHeadWithdrawal(ctx, tx, issue, *defect, fact)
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
	return e.withdrawDefect(ctx, tx, issue, *defect, fact.Reason)
}

func (e *Engine) withdrawDefect(ctx context.Context, tx pgx.Tx, issue record.Issue, defect record.Defect, why string) (intake.Result, error) {
	ended, err := e.store.WithdrawDefect(ctx, tx, issue.Key, defect.ID, strings.TrimSpace(why), e.now())
	if err != nil {
		return intake.Result{}, err
	}
	if !ended {
		return intake.Result{}, fmt.Errorf("withdraw defect %d of %s: the record read it open and ended none", defect.ID, issue.Key)
	}
	e.logOnCommit(ctx, "workflow: a reported defect was withdrawn", "issue", issue.Key, "defect", defect.ID, "kind", defect.Kind, "phase", issue.Phase)
	return intake.Result{Defect: &intake.DefectAnswer{Defect: defect.ID, State: intake.DefectWithdrawn}}, nil
}

func (e *Engine) unmergedHeadWithdrawal(ctx context.Context, tx pgx.Tx, issue record.Issue, reason record.Defect, fact intake.DefectWithdrawal) (intake.Result, error) {
	switch {
	case reason.WithdrawnAt != nil:
		return intake.Result{Defect: &intake.DefectAnswer{Defect: reason.ID, State: intake.DefectWithdrawn}}, nil
	case reason.HeadProvedAt != nil:
		return refused("DEFECT_IN_MERGED_CHANGE", fmt.Sprintf(
			"Reason %d of %s records task commit %s, which a merge was proved to hold: it is done. This withdrawal changed nothing.",
			reason.ID, issue.Key, reason.Head)), nil
	}
	var recorded []record.CommitPullRequest
	if reason.Head != "" {
		var err error
		if recorded, err = e.store.PullRequestsOfCommit(ctx, tx, issue.Key, reason.UnmergedTask, reason.Generation, reason.Head); err != nil {
			return intake.Result{}, err
		}
	}
	if refusal := unmergedHeadKept(issue, reason, commitPulls(reason, fact.Work, recorded)); refusal != nil {
		return intake.Result{Refusal: refusal}, nil
	}
	return e.withdrawDefect(ctx, tx, issue, reason, fact.Reason)
}

type commitPull struct {
	repo   string
	number int
	state  record.PullRequestState
}

func commitPulls(reason record.Defect, work *dispatch.WorkflowSnapshot, recorded []record.CommitPullRequest) []commitPull {
	if reason.Head == "" {
		return nil
	}
	var pulls []commitPull
	tie := func(repo string, number int) {
		if number > 0 && !slices.ContainsFunc(pulls, func(pull commitPull) bool { return pull.number == number && strings.EqualFold(pull.repo, repo) }) {
			pulls = append(pulls, commitPull{repo: repo, number: number})
		}
	}
	if work != nil {
		for _, attempt := range work.Attempts {
			if attempt.Task == reason.UnmergedTask && attempt.Report != nil && attempt.Report.PullRequest != nil &&
				strings.EqualFold(attempt.Report.Commit, reason.Head) {
				tie(attempt.Report.PullRequest.Repository, attempt.Report.PullRequest.Number)
			}
		}
		for _, pull := range work.PullRequests {
			if strings.EqualFold(pull.Head, reason.Head) {
				tie(pull.Repository, pull.Number)
			}
		}
	}
	for _, pull := range recorded {
		tie(pull.Repo, pull.Number)
	}
	for i := range pulls {
		pulls[i].state = commitPullState(pulls[i], work, recorded)
	}
	return pulls
}

func commitPullState(pull commitPull, work *dispatch.WorkflowSnapshot, recorded []record.CommitPullRequest) record.PullRequestState {
	same := func(repo string, number int) bool { return number == pull.number && strings.EqualFold(repo, pull.repo) }
	var seen []record.PullRequestState
	if work != nil {
		for _, shown := range work.PullRequests {
			if same(shown.Repository, shown.Number) {
				seen = append(seen, pullStateOf(record.PullRequestState(shown.State), shown.Merge != ""))
			}
		}
	}
	if len(seen) == 0 {
		for _, row := range recorded {
			if row.Row != nil && same(row.Repo, row.Number) {
				seen = append(seen, pullStateOf(row.Row.State, row.Row.MergeSHA != "" || !row.Row.MergedAt.IsZero()))
			}
		}
	}
	for _, state := range []record.PullRequestState{record.PullRequestOpen, record.PullRequestMerged, ""} {
		if slices.Contains(seen, state) {
			return state
		}
	}
	if len(seen) == 0 {
		return ""
	}
	return record.PullRequestClosed
}

func pullStateOf(state record.PullRequestState, merged bool) record.PullRequestState {
	switch {
	case merged || state == record.PullRequestMerged:
		return record.PullRequestMerged
	case state == record.PullRequestOpen || state == record.PullRequestClosed:
		return state
	}
	return ""
}

func unmergedHeadKept(issue record.Issue, reason record.Defect, pulls []commitPull) *intake.Refusal {
	kept := func(found string) *intake.Refusal {
		return refused("DEFECT_HEAD_NOT_MERGED", fmt.Sprintf("Reason %d of %s records task commit %s, which no merge contains. %s This withdrawal changed nothing.",
			reason.ID, issue.Key, reason.Head, found)).Refusal
	}
	if len(pulls) == 0 {
		return kept("Neither Dispatch nor Legion records a pull request that holds the commit, so nothing shows that it will not merge. Merge the commit to answer the reason.")
	}
	stands := func(state record.PullRequestState) int {
		return slices.IndexFunc(pulls, func(pull commitPull) bool { return pull.state == state })
	}
	if at := stands(record.PullRequestOpen); at >= 0 {
		return kept(fmt.Sprintf("Pull request %s#%d holds it and is open. Merge the pull request, or close it without a merge and withdraw the reason again.",
			pulls[at].repo, pulls[at].number))
	}
	if at := stands(record.PullRequestMerged); at >= 0 {
		return kept(fmt.Sprintf("Pull request %s#%d merged other commits in its place. Merge the commit itself to answer the reason.",
			pulls[at].repo, pulls[at].number))
	}
	if at := stands(""); at >= 0 {
		return kept(fmt.Sprintf("A run named pull request %s#%d at the commit, and neither Dispatch nor Legion records its state, so nothing shows that it will not merge. Merge the commit to answer the reason.",
			pulls[at].repo, pulls[at].number))
	}
	return nil
}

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
	open, err := e.store.RetroOfAgent(ctx, tx, issue.Key, issue.Generation, fact.By)
	if err != nil || open == nil || !open.Open() {
		return false, err
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	return err == nil && record.TaskRetroHolds(issue, stored, *open), err
}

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

func foldedDefectText(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

func checkReasonStands(defect record.Defect, issue record.Issue) bool {
	return !record.CarriedNow(defect, issue) || record.OnNextChange(issue) && defect.CarriedBy == issue.NextChange
}
