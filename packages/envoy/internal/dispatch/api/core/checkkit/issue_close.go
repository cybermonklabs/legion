package checkkit

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (c *ComparisonReader) ReadCloseDeliveryCoverage(ctx context.Context, check displaymodel.CheckBlock, heads []core.CloseCheckHead) {
	read := func(repository, commit string) {
		if commit == "" {
			return
		}
		for _, head := range heads {
			repo := cmp.Or(head.PullRepo, head.Repo)
			if !head.Open && head.Merge != "" && head.Merge != commit && strings.EqualFold(repository, repo) {
				c.holds(ctx, repo, commit, head.Merge)
			}
		}
	}
	if ReadsTheLiveDeploy(check) {
		if deploy := check.PassStands.Deploy; deploy != nil {
			read(cmp.Or(CiRepoScope(check), check.Repo), deploy.Commit)
		}
	}
	for _, result := range check.Results {
		if StandingCommit(result) != "" {
			read(closeResultRepository(check, result), result.CommitSHA)
		}
	}
}

func closeResultRepository(check displaymodel.CheckBlock, result displaymodel.CheckResult) string {
	if result.CommitRepo != nil {
		return *result.CommitRepo
	}
	return check.Repo
}

// CloseResultDeliveryCoverage reports whether a current result's tested build contains a delivery.
func CloseResultDeliveryCoverage(check displaymodel.CheckBlock, result displaymodel.CheckResult, repository, merge string, holds map[[3]string]core.HoldRead) delivery.HoldAnswer {
	if StandingCommit(result) == "" {
		return delivery.DoesNotHold
	}
	return closeBuildDeliveryCoverage(closeResultRepository(check, result), result.CommitSHA, repository, merge, holds)
}

func closeBuildDeliveryCoverage(repo, commit, repository, merge string, holds map[[3]string]core.HoldRead) delivery.HoldAnswer {
	if !strings.EqualFold(repo, repository) || commit == "" {
		return delivery.DoesNotHold
	}
	if commit == merge {
		return delivery.Holds
	}
	return holds[[3]string{strings.ToLower(repository), commit, merge}].Answer
}

// CloseDeliveryCoverageError reports an unread comparison that can affect a delivery's verdict.
func CloseDeliveryCoverageError(check displaymodel.CheckBlock, repository, merge string, holds map[[3]string]core.HoldRead) error {
	if ReadsTheLiveDeploy(check) {
		if deploy := check.PassStands.Deploy; deploy != nil &&
			closeBuildDeliveryCoverage(cmp.Or(CiRepoScope(check), check.Repo), deploy.Commit, repository, merge, holds) == delivery.HoldUnknown {
			return fmt.Errorf("read whether deployed build %s in %s contains merge %s", deploy.Commit, repository, merge)
		}
		return nil
	}
	for _, result := range check.Results {
		if CloseResultDeliveryCoverage(check, result, repository, merge, holds) == delivery.HoldUnknown {
			return fmt.Errorf("read whether check result %s on %s in %s contains merge %s", result.ID, result.CommitSHA, repository, merge)
		}
	}
	return nil
}

func ClosePassAtDelivery(check displaymodel.CheckBlock, repository, branch, merge string, holds map[[3]string]core.HoldRead) displaymodel.CheckPassStands {
	if ReadsTheLiveDeploy(check) {
		if deploy := check.PassStands.Deploy; deploy != nil &&
			closeBuildDeliveryCoverage(cmp.Or(CiRepoScope(check), check.Repo), deploy.Commit, repository, merge, holds) == delivery.Holds {
			return check.PassStands
		}
		return displaymodel.CheckPassStands{Answer: model.PassStandsNo, Reason: model.PassStandsReasonNoResult}
	}
	results := check.Results
	check.Results = nil
	for _, result := range results {
		if CloseResultDeliveryCoverage(check, result, repository, merge, holds) == delivery.Holds {
			// The comparison here is against this delivery, which may precede the check's branch basis.
			result.CommitStands = new(core.AtRecordedBase(repository, branch, merge))
			check.Results = append(check.Results, result)
		}
	}
	return newestResultStands(check, comparison{})
}

// OpenCheckDefects returns the failing results of the issue's after_merge checks that Dispatch keeps
// as defects of the open issue: each recorded while the issue was open, on an issue whose workflow
// has task slots, at a commit that the results comparison of checks places at the issue's
// after-merge subject merge (model.CommitAtBasis), or that a task slot of the issue names in
// fixes_defect. The second holds a defect whose fix is planned: the plan can change the subject
// merge, as a child's planned fix does for the merge of its parent that delivered it. checks are
// the issue's checks as its verified close reads them (CheckDefectChecks). A failure recorded after
// a verified close is RetainedCheckDefects' instead. named limits the answer to those results;
// includeRetracted keeps retracted results.
func OpenCheckDefects(
	ctx context.Context, q core.Queryer, issue string, checks []displaymodel.CheckBlock, named []string, includeRetracted bool,
) ([]core.CloseReasonDetail, error) {
	var atBasis []string
	for _, check := range checks {
		if check.When != CheckWhenAfterMerge {
			continue
		}
		for _, result := range check.Results {
			if result.Verdict == "fail" && result.CommitStands != nil && result.CommitStands.Answer == model.CommitAtBasis {
				atBasis = append(atBasis, result.ID)
			}
		}
	}
	rows, err := q.Query(ctx, `
		select result.id::text, result.issue_key
		from check_results result
		join events recorded on recorded.issue_key = result.check_issue_key and recorded.seq = result.event_seq
			and recorded.type = 'result.recorded' and recorded.payload->>'result_id' = result.id::text
		left join lateral (
			select event.type from events event
			where event.issue_key = result.check_issue_key and event.seq < result.event_seq
				and (event.type = 'issue.closed' or
					(event.type = 'issue.updated' and event.payload->'changed' ? 'closed_at'))
			order by event.seq desc limit 1
		) boundary on true
		where result.check_issue_key = $1 and result.verdict = 'fail' and recorded.payload->>'when' = $3
			and (result.id = any($5::uuid[]) or exists (select 1 from workflow_task_slots fix
				where fix.issue_key = result.check_issue_key and fix.fixes_defect = result.id))
			and ($2::uuid[] is null or result.id = any($2::uuid[]))
			and ($4 or not exists (select 1 from check_result_retractions where result_id = result.id))
			and (boundary.type is null or boundary.type = 'issue.updated')
			and exists (select 1 from workflow_task_slots slot where slot.issue_key = result.check_issue_key)
		order by result.event_seq, result.id`, issue, named, CheckWhenAfterMerge, includeRetracted, atBasis)
	if err != nil {
		return nil, fmt.Errorf("read the check failures kept as defects of open %s: %w", issue, err)
	}
	return pgx.CollectRows(rows, core.ScanDefect)
}
