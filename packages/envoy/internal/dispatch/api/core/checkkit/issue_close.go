package checkkit

import (
	"cmp"
	"context"

	"fmt"

	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type IssueCloseBlocker struct {
	Rule  string   `json:"rule" enum:"CLOSE_CHILD_OPEN,CLOSE_PULL_REQUEST_OPEN,CLOSE_DELIVERY_MISSING,CLOSE_CHECK_FAILED,CLOSE_CHECK_PENDING,CLOSE_DEFECT_OPEN,CLOSE_ASK_OPEN"`
	Keys  []string `json:"keys" nullable:"false"`
	Count int      `json:"count" minimum:"0"`
}

type CloseBlock struct {
	Code          apicode.Code             `json:"-" dispatch:"private"`
	Keys          []string                 `json:"-" dispatch:"private"`
	Reason        string                   `json:"-" dispatch:"private"`
	ReasonDetails []core.CloseReasonDetail `json:"-" dispatch:"private"`
	OfChecks      bool                     `json:"-" dispatch:"private"`
}

func (block CloseBlock) Blocker() IssueCloseBlocker {
	keys := block.Keys
	if keys == nil {
		keys = []string{}
	}
	return IssueCloseBlocker{Rule: block.Code.Name(), Keys: keys, Count: len(keys)}
}

// ConfiguresPostMergeWork reports whether a Verification's checks configure work after the merge:
// an after_merge or default_branch check that names no ci_check. Only then is a generated
// production task ready, and only then does it hold the verified close. The answer does not depend
// on the checks' results: a Verification result is not bound to one merge, and the production
// task's own report is.
func ConfiguresPostMergeWork(checks []displaymodel.CheckBlock) bool {
	return slices.ContainsFunc(checks, func(check displaymodel.CheckBlock) bool {
		return (check.When == CheckWhenAfterMerge || check.When == CheckWhenDefaultBranch) && check.CICheck == ""
	})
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
	atBasis := FailuresAtBasis(checks)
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

func FailuresAtBasis(checks []displaymodel.CheckBlock) []string {
	var failures []string
	for _, check := range checks {
		if check.When != CheckWhenAfterMerge {
			continue
		}
		for _, result := range check.Results {
			if result.Verdict == "fail" && result.CommitStands != nil && result.CommitStands.Answer == model.CommitAtBasis {
				failures = append(failures, result.ID)
			}
		}
	}
	return failures
}

func (s *Server) VerifiedCloseReader(ctx context.Context, issueKey string, inputs core.CloseCheckInputs) (context.Context, *ComparisonReader, func(), error) {
	if githubrate.CallerOf(ctx) == core.GitHubCaller {
		ctx = githubrate.WithCaller(ctx, ResultsCaller)
	}
	release := func() {}
	if s.Deps.ResultsGitHubForAPI() != nil {
		taken, err := s.CheckReads.Take(ctx)
		if err != nil {
			return ctx, nil, release, err
		}
		release = taken
	}
	var repo *string
	if inputs.Basis.Repo != "" {
		repo = &inputs.Basis.Repo
	}
	reader := NewComparisonReader(s.Server, NoCommitNamed, true, map[string]core.RepositoryAnswer{issueKey: {Repo: repo, Answered: true}})
	return store.AsideFromRequest(ctx), reader, release, nil
}

func (s *Server) ExactBranchAnswer(ctx context.Context, repo, branch, sha string) (delivery.BranchAnswer, error) {
	contains, err := s.ExactResultCommitOnBranch(ctx, repo, branch, sha)
	switch {
	case err != nil:
		return delivery.BranchUnknown, err
	case contains:
		return delivery.BranchCarries, nil
	}
	return delivery.BranchDoesNotCarry, nil
}

// CheckedDeployReads holds, for each repository, the deploys of answers that a check of checks reads.
func CheckedDeployReads(checks []displaymodel.CheckBlock, answers map[string]CurrentDeploysAnswer) core.CloseDeployReads {
	if len(answers) == 0 {
		return nil
	}
	reads := make(core.CloseDeployReads, len(answers))
	for _, check := range checks {
		if !readsTheLiveDeploy(check) {
			continue
		}
		repo := cmp.Or(ciRepoScope(check), check.Repo)
		answer, ok := answers[repo]
		if !ok || answer.Err != nil {
			continue
		}
		read := reads[repo]
		switch {
		case check.Program == "":
			read.Implicit = true
			read.Programs = nil
		case !read.Implicit && !slices.Contains(read.Programs, check.Program):
			read.Programs = append(read.Programs, check.Program)
		}
		reads[repo] = read
	}
	for repo, read := range reads {
		slices.Sort(read.Programs)
		read.Before = read.SelectPrograms(answers[repo].Deploys)
		reads[repo] = read
	}
	return reads
}

func (s *Server) ConfirmStoredBranches(ctx context.Context, q core.Queryer, read map[delivery.CloseBranchQuery]delivery.BranchAnswer) error {
	now := s.ResultsNow()
	for key, before := range read {
		current, err := delivery.StoredBranchAnswer(ctx, q, key.Repo, key.Branch, key.Commit, now)
		if err != nil {
			return err
		}
		if current != before {
			return core.ErrStaleCloseChecks
		}
	}
	return nil
}
