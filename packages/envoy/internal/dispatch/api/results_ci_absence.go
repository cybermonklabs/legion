package api

import (
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
)

// resolveResultCommit resolves the tested repository before taking result-owner locks. A retry
// must resolve it again: the check may have changed its CI job or repository.
func (s *server) resolveResultCommit(ctx context.Context, check resolvedCheck, checkRepo *string, sha string) (checkResolution, error) {
	resolution := check.checkResolution
	ci, err := isCIResultCheck(ctx, s.deps.Store.Pool, check)
	if err != nil {
		return resolution, err
	}
	if !ci {
		resolution.commitRepo, err = s.refuseUnknownCommit(ctx, s.deps.Store.Pool, check.IssueKey, checkRepo, sha)
		return resolution, err
	}
	undecided := func(detail string) error {
		return ciResultUndecided(check.BlockID, check.Attributes.CICheck, detail)
	}
	ctx, cancel := s.ciReadBound(ctx)
	defer cancel()
	heads, err := s.deps.Attributor.HeadsAttributedTo(ctx, s.deps.Store.Pool, check.IssueKey, delivery.HeadAnswers{})
	if err != nil {
		return resolution, err
	}
	subjects, err := (&checkStatesSettler{pool: s.deps.Store.Pool}).subjectsOf(ctx, heads)
	if err != nil {
		return resolution, err
	}
	scope := ciRepoScopeOf(check.Attributes.CIRepo)
	var tested *checkStateSubject
	for i := range subjects {
		subject := &subjects[i]
		if subject.head != sha || (scope != "" && scope != subject.repo) {
			continue
		}
		if tested != nil && tested.repo != subject.repo {
			return resolution, undecided(fmt.Sprintf("commit %s belongs to pull requests in both %s and %s; scope the check with ci_repo", sha, tested.repo, subject.repo))
		}
		tested = subject
	}
	if tested == nil {
		return resolution, undecided(fmt.Sprintf("Dispatch knows no current or former pull request head of %s at commit %s", check.IssueKey, sha))
	}
	bucket := readHeadCIRecords(ctx, s.deps.CIRecords, checkStateHead{repo: tested.repo, sha: sha, pullRequests: tested.pullRequests})
	decision := bucket.job(check.Attributes.CICheck)
	if decision.problem != "" {
		return resolution, undecided(decision.problem)
	}
	if decision.run != nil {
		return resolution, ciResultRefusal(check.BlockID, check.Attributes.CICheck, fmt.Sprintf("the listener records an Actions run at %s in %s", sha, tested.repo))
	}
	if !s.deps.WriteCIAbsenceResults {
		return resolution, undecided("the deployment has not enabled fallback results for its rollback build")
	}
	// A live older build would treat a fallback as an ordinary result and remove ci_check.
	live, err := processes.Live(ctx, s.deps.Store.Pool)
	if err != nil {
		return resolution, err
	}
	for _, process := range live {
		if process.Commit != s.deps.BuildCommit {
			return resolution, undecided("another Dispatch build still serves; wait for the rollout")
		}
	}
	resolution.commitRepo = &tested.repo
	resolution.ciAbsent = true
	return resolution, nil
}

func hasOrdinaryResult(results []displaymodel.CheckResult) bool {
	for i := range results {
		if !results[i].CIAbsent {
			return true
		}
	}
	return false
}

func hasCIAbsenceAt(check *displaymodel.CheckBlock, repo, sha string) bool {
	for i := range check.Results {
		result := &check.Results[i]
		if result.Retracted == nil && fallbackAt(result, repo, sha) && !checkWordsMoved(check, result) {
			return true
		}
	}
	return false
}

func fallbackAt(result *displaymodel.CheckResult, repo, sha string) bool {
	return result.CIAbsent && result.CommitRepo != nil && result.CommitSHA == sha && strings.EqualFold(*result.CommitRepo, repo)
}

const ciResultSuperseded = "the named CI job has authority at this repository and commit"
