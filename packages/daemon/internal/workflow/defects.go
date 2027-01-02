package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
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
		if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: "defect-reported", Role: claim.RoleArchitect,
			Reason: defectReportedWords(fact.Role, id, issue.Key, fact.Head)}); err != nil {
			return intake.Result{}, err
		}
	}
	e.logOnCommit(ctx, "workflow: a defect of the change was reported", "issue", issue.Key, "defect", id, "role", fact.Role,
		"phase", issue.Phase, "generation", issue.Generation)
	return intake.Result{Defect: &intake.DefectAnswer{Defect: id, State: intake.DefectRecorded, NextChange: issue.Generation + 1}}, nil
}

func defectReportedWords(role claim.Role, id int64, issue, head string) string {
	return fmt.Sprintf("The %s reported defect %d of %s at head %s. The next change of %s carries it after the merge; withdraw it with withdraw_defect where it is no defect.",
		role, id, issue, head, issue)
}

func (e *Engine) defectWithdrawal(ctx context.Context, tx pgx.Tx, fact intake.DefectWithdrawal) (intake.Result, error) {
	issue, refusal, err := e.defectIssue(ctx, tx, fact.Issue, "this withdrawal changed nothing")
	if err != nil || refusal != nil {
		return intake.Result{Refusal: refusal}, err
	}
	owns, err := record.OwnsBySignOff(ctx, e.store, tx, fact.By, issue)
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
		open, err := e.store.LiveDefects(ctx, tx, issue.Key)
		if err != nil {
			return intake.Result{}, err
		}
		named := strings.TrimSpace(fact.Named)
		if named == "" {
			named = fmt.Sprint(fact.Defect)
		}
		return intake.Result{Refusal: intake.DefectNotFound(issue.Key, named, open)}, nil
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
	now, reason := e.now(), strings.TrimSpace(why)
	ended, err := e.store.WithdrawDefect(ctx, tx, issue.Key, defect.ID, reason, now)
	if err != nil {
		return intake.Result{}, err
	}
	if !ended {
		return intake.Result{}, fmt.Errorf("withdraw defect %d of %s: the record read it open and ended none", defect.ID, issue.Key)
	}
	e.logOnCommit(ctx, "workflow: a reported defect was withdrawn", "issue", issue.Key, "defect", defect.ID, "kind", defect.Kind, "phase", issue.Phase)
	withdrawn := record.WaitWithdrawal{ID: defect.ID, Kind: defect.Kind, Text: defect.Text, Reason: reason, At: now}
	if err := e.endChangeWithNoReasonLeft(ctx, tx, issue, withdrawn); err != nil {
		return intake.Result{}, err
	}
	return intake.Result{Defect: &intake.DefectAnswer{Defect: defect.ID, State: intake.DefectWithdrawn}}, nil
}

func (e *Engine) endChangeWithNoReasonLeft(ctx context.Context, tx pgx.Tx, issue record.Issue, withdrawn record.WaitWithdrawal) error {
	if !RunsNextChange(issue) || issue.StoppedBy != "" {
		return nil
	}
	open, err := e.store.OpenDefects(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(open, func(defect record.Defect) bool { return record.CarriedNow(defect, issue) }) {
		return nil
	}
	set, err := e.pullRequestSet(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(set, func(pr record.PullRequest) bool { return !e.followedMerge(issue, &pr) }) {
		return nil
	}
	var stored record.StoredWait
	if len(issue.CloseWait) > 0 {
		if err := json.Unmarshal(issue.CloseWait, &stored); err != nil {
			return fmt.Errorf("read the stored wait of %s at the end of its change %d: %w", issue.Key, issue.NextChange, err)
		}
	}
	now, generation := withdrawn.At, issue.NextChange
	closeWait, err := json.Marshal(record.StoredWait{Entered: now, EnteredGeneration: generation,
		Ended: &record.WaitChangeEnd{Generation: generation, At: now}, Withdrawn: append(stored.Withdrawn, withdrawn)})
	if err != nil {
		return fmt.Errorf("record the end of change %d of %s: %w", generation, issue.Key, err)
	}
	ended := issue
	ended.NextChange, ended.Hold, ended.Awaiting = 0, nil, nil
	ended.SetChildrenWait(nil)
	if err := e.endTasks(ctx, tx, &ended, phase.Verifying, record.DoneStatus); err != nil {
		return err
	}
	ended.OwnState, ended.Status, ended.CloseWait = record.IssueVerifying, PhaseStatus(phase.Verifying), closeWait
	if err := e.WriteIssue(ctx, tx, ended); err != nil {
		return err
	}
	if err := e.store.MarkIssueMoved(ctx, tx, issue.Key, now); err != nil {
		return err
	}
	if issue.DispatchStatus != record.DoneStatus {
		if err := e.store.DropStatusWritesOfKinds(ctx, tx, issue.Key, record.OrdinaryStatusRow, record.CloseStatusRow); err != nil {
			return err
		}
		if err := e.enqueue(ctx, tx, issue.Key, record.CloseRequest(issue.DispatchStatus, "", generation)); err != nil {
			return err
		}
	}
	e.logOnCommit(ctx, "workflow: a next change that opened no pull request ended when its last reason was withdrawn", "issue", issue.Key,
		"generation", generation, "defect", withdrawn.ID, "mergeCommit", issue.Merge.SHA)
	return nil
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
	pulls, unshown := commitPulls(reason, fact, recorded)
	if refusal := unmergedHeadKept(issue, reason, pulls, unshown); refusal != nil {
		return intake.Result{Refusal: refusal}, nil
	}
	return e.withdrawDefect(ctx, tx, issue, reason, fact.Reason)
}

type pullSight struct {
	repo   string
	number int
	ids    [2]int64
	head   string
	state  record.PullRequestState
	listed bool
}

func (p pullSight) name() string { return fmt.Sprintf("%s#%d", p.repo, p.number) }

func (p pullSight) samePull(other pullSight) bool {
	return p.number == other.number && strings.EqualFold(p.repo, other.repo) ||
		p.ids[0] > 0 && p.ids[1] > 0 && p.ids == other.ids
}

type commitPull struct {
	name  string
	state record.PullRequestState
}

func dispatchSights(fact intake.DefectWithdrawal) []pullSight {
	var sights []pullSight
	if fact.Work != nil {
		for _, pull := range fact.Work.PullRequests {
			sights = append(sights, pullSight{repo: pull.Repository, number: pull.Number, ids: [2]int64{pull.RepositoryID, pull.PullID},
				head: pull.Head, state: pullStateOf(record.PullRequestState(pull.State), pull.Merge != "")})
		}
	}
	for _, pull := range fact.Credited {
		sights = append(sights, pullSight{repo: pull.Repo, number: pull.Number, state: pullStateOf(record.PullRequestState(pull.State), false), listed: true})
	}
	return sights
}

func sightsOfPull(seed pullSight, sights []pullSight) []pullSight {
	var group []pullSight
	for grown := true; grown; {
		grown = false
		for _, sight := range sights {
			if !slices.Contains(group, sight) && (seed.samePull(sight) || slices.ContainsFunc(group, sight.samePull)) {
				group, grown = append(group, sight), true
			}
		}
	}
	return group
}

func commitPulls(reason record.Defect, fact intake.DefectWithdrawal, recorded []record.CommitPullRequest) (pulls, unshown []commitPull) {
	if reason.Head == "" {
		return nil, nil
	}
	sights := dispatchSights(fact)
	var seeds []pullSight
	if fact.Work != nil {
		for _, attempt := range fact.Work.Attempts {
			if attempt.Task == reason.UnmergedTask && attempt.Report != nil && attempt.Report.PullRequest != nil &&
				strings.EqualFold(attempt.Report.Commit, reason.Head) {
				pull := attempt.Report.PullRequest
				seeds = append(seeds, pullSight{repo: pull.Repository, number: pull.Number, ids: [2]int64{pull.RepositoryID, pull.PullID}})
			}
		}
	}
	for _, sight := range sights {
		if !sight.listed && strings.EqualFold(sight.head, reason.Head) {
			seeds = append(seeds, sight)
		}
	}
	for _, pull := range recorded {
		seeds = append(seeds, pullSight{repo: pull.Repo, number: pull.Number})
	}
	var held []pullSight
	for _, seed := range seeds {
		if seed.number <= 0 {
			continue
		}
		group := sightsOfPull(seed, sights)
		held = append(held, group...)
		pulls = append(pulls, pullOfSights(seed, group))
	}
	for _, sight := range sights {
		if (sight.state == record.PullRequestOpen || sight.state == record.PullRequestMerged) && !slices.Contains(held, sight) && !headShown(sight, sights) &&
			!slices.ContainsFunc(unshown, func(pull commitPull) bool { return pull.name == sight.name() }) {
			unshown = append(unshown, commitPull{name: sight.name(), state: sight.state})
		}
	}
	return pulls, unshown
}

func pullOfSights(seed pullSight, group []pullSight) commitPull {
	if len(group) == 0 {
		return commitPull{name: seed.name()}
	}
	for _, state := range []record.PullRequestState{record.PullRequestOpen, record.PullRequestMerged, ""} {
		if at := slices.IndexFunc(group, func(sight pullSight) bool { return sight.state == state }); at >= 0 {
			return commitPull{name: group[at].name(), state: state}
		}
	}
	return commitPull{name: seed.name(), state: record.PullRequestClosed}
}

func headShown(sight pullSight, sights []pullSight) bool {
	if !sight.listed {
		return sight.head != ""
	}
	return slices.ContainsFunc(sights, func(shown pullSight) bool {
		return !shown.listed && shown.number == sight.number && strings.EqualFold(shown.repo, sight.repo) && shown.head != ""
	})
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

func unmergedHeadKept(issue record.Issue, reason record.Defect, pulls, unshown []commitPull) *intake.Refusal {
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
		return kept(fmt.Sprintf("Pull request %s holds it and is open. Merge the pull request, or close it without a merge and withdraw the reason again.",
			pulls[at].name))
	}
	if at := stands(record.PullRequestMerged); at >= 0 {
		return kept(fmt.Sprintf("Pull request %s merged other commits in its place. Merge the commit itself to answer the reason.", pulls[at].name))
	}
	if at := stands(""); at >= 0 {
		return kept(fmt.Sprintf("Pull request %s holds it, and Dispatch records no state for it, so nothing shows that it will not merge. Merge the commit to answer the reason.",
			pulls[at].name))
	}
	for _, pull := range unshown {
		if pull.state == record.PullRequestOpen {
			return kept(fmt.Sprintf("Pull request %s of %s is open, and Dispatch shows no commit for it, so it may hold the commit. Merge it, or close it without a merge, and withdraw the reason again.",
				pull.name, issue.Key))
		}
	}
	if len(unshown) > 0 {
		return kept(fmt.Sprintf("Pull request %s of %s merged, and Dispatch shows no commit for it, so it may have merged other commits in the commit's place. Merge the commit itself to answer the reason.",
			unshown[0].name, issue.Key))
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
		return record.OwnsBySignOff(ctx, e.store, tx, fact.By, issue)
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

func foldedDefectText(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

func checkReasonStands(defect record.Defect, issue record.Issue) bool {
	return !record.CarriedNow(defect, issue) || record.OnNextChange(issue) && defect.CarriedBy == issue.NextChange
}
