package checkkit

import (
	"context"

	"fmt"

	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func ClosePassAtMerge(check displaymodel.CheckBlock, compared comparison) displaymodel.CheckPassStands {
	check.Results = slices.DeleteFunc(slices.Clone(check.Results), func(result displaymodel.CheckResult) bool {
		if result.CommitStands != nil && result.CommitStands.Basis != nil && result.CommitStands.Basis.MergeCommit != "" {
			return result.CommitSHA != result.CommitStands.Basis.MergeCommit
		}
		return !slices.ContainsFunc(check.ComparedWith, func(basis model.CheckBasis) bool { return basis.MergeCommit == result.CommitSHA })
	})
	return passStandsOf(check, compared)
}

func ClosePassAtDelivery(check displaymodel.CheckBlock, repository, branch, commit string) displaymodel.CheckPassStands {
	if ReadsTheLiveDeploy(check) {
		if deploy := check.PassStands.Deploy; deploy != nil && deploy.Commit == commit {
			return check.PassStands
		}
		return displaymodel.CheckPassStands{Answer: model.PassStandsNo, Reason: model.PassStandsReasonNoResult}
	}
	results := check.Results
	check.Results = nil
	for _, result := range results {
		resultRepository := check.Repo
		if result.CommitRepo != nil {
			resultRepository = *result.CommitRepo
		}
		if result.CommitSHA == commit && strings.EqualFold(resultRepository, repository) {
			// The task workflow already proved this exact commit delivered the work.
			result.CommitStands = new(core.AtRecordedBase(repository, branch, commit))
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
