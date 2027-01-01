package issues

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func (s *Server) resolveResultCommit(ctx context.Context, check ResolvedCheck, checkRepo *string, sha string) (checkResolution, error) {
	resolution := check.checkResolution
	ci, err := IsCIResultCheck(ctx, s.Deps.Store.Pool, check)
	if err != nil {
		return resolution, err
	}
	if !ci {
		resolution.commitRepo, err = s.refuseUnknownCommit(ctx, s.Deps.Store.Pool, check.IssueKey, checkRepo, sha)
		return resolution, err
	}
	tested, err := s.ResultCISubject(ctx, s.Deps.Store.Pool, check, sha)
	if err != nil {
		return resolution, err
	}
	run, err := s.CountedCIRun(ctx, check, tested)
	if err != nil {
		return resolution, err
	}
	resolution.commitRepo = &tested.Repo
	resolution.ciJobCheck = true
	resolution.ciRun = run
	return resolution, nil
}

func (s *Server) ResultCISubject(ctx context.Context, q core.Queryer, check ResolvedCheck, sha string) (checkkit.CheckStateSubject, error) {
	refused := func(detail string) error {
		return ciResultRefusal(check.BlockID, check.Attributes.CICheck, detail)
	}
	heads, err := s.Deps.Attributor.HeadsAttributedTo(ctx, q, check.IssueKey, delivery.HeadAnswers{}, nil, nil)
	if err != nil {
		return checkkit.CheckStateSubject{}, err
	}
	subjects, err := checkkit.CheckStateSubjects(ctx, q, heads)
	if err != nil {
		return checkkit.CheckStateSubject{}, err
	}
	scope := checkkit.CiRepoScopeOf(check.Attributes.CIRepo)
	var tested *checkkit.CheckStateSubject
	for i := range subjects {
		subject := &subjects[i]
		if subject.Head != sha || (scope != "" && scope != subject.Repo) {
			continue
		}
		if tested != nil && tested.Repo != subject.Repo {
			return checkkit.CheckStateSubject{}, refused(fmt.Sprintf("commit %s belongs to pull requests in both %s and %s; scope the check with ci_repo", sha, tested.Repo, subject.Repo))
		}
		tested = subject
	}
	if tested == nil {
		return checkkit.CheckStateSubject{}, refused(fmt.Sprintf("Dispatch knows no current or former pull request head of %s at commit %s", check.IssueKey, sha))
	}
	return *tested, nil
}

// CountedCIRun reads the counted run of the check's CI job at the tested commit, which the results
// route stores beside the agent's result it takes there. It refuses nothing: a record that is
// missing, unsettled or unreadable, a pending run, or a run that is not the job's counted run gives
// no run, and the reads of the check then decide whether the result counts.
func (s *Server) CountedCIRun(ctx context.Context, check ResolvedCheck, tested checkkit.CheckStateSubject) (checkkit.CiSupersedingRun, error) {
	event, err := s.Deps.EventCIServing(ctx, s.Deps.Store.Pool)
	if err != nil {
		return checkkit.CiSupersedingRun{}, err
	}
	if event {
		recorded, err := s.Deps.CiEvidence().Read(ctx, tested.Repo, tested.Head)
		return s.eventCountedCIRun(ctx, s.Deps.Store.Pool, check, tested, recorded, err)
	}
	bucket := checkkit.ReadHeadCIRecords(ctx, s.Deps.CIRecords, checkkit.CheckStateHead{Repo: tested.Repo, Sha: tested.Head, PullRequests: tested.PullRequests})
	return s.listenerCountedCIRun(ctx, s.Deps.Store.Pool, check, tested, bucket)
}

func (s *Server) eventCountedCIRun(ctx context.Context, q core.Queryer, check ResolvedCheck, tested checkkit.CheckStateSubject, recorded cievents.Head, readErr error) (checkkit.CiSupersedingRun, error) {
	name := check.Attributes.CICheck
	if readErr != nil {
		s.Log().Warn("dispatch: read the CI record beside an agent's result",
			append([]any{"operation", core.RouteName(ctx), "repo", tested.Repo, "sha", tested.Head}, apirefusal.LogFields(readErr)...)...)
		return checkkit.CiSupersedingRun{}, nil
	}
	if cichecks.IsWholeSuiteJob(name) {
		return checkkit.CiSupersedingRun{}, nil
	}
	maps, err := cichecks.ReadHeads(ctx, q, []string{refs.RepoKey(tested.Repo)})
	if err != nil {
		return checkkit.CiSupersedingRun{}, err
	}
	head := delivery.NewestHead{Repo: tested.Repo, HeadSHA: tested.Head, Number: tested.PullRequests[0].Number}
	answers, _ := checkkit.CiSelect(recorded, s.Deps.DispatchChecks, maps[refs.RepoKey(tested.Repo)], []string{name}, tested.Current, head)
	return checkkit.EventBridgeMarker(answers[name]), nil
}

func (s *Server) listenerCountedCIRun(ctx context.Context, q core.Queryer, check ResolvedCheck, tested checkkit.CheckStateSubject, bucket checkkit.HeadCIRecords) (checkkit.CiSupersedingRun, error) {
	name := check.Attributes.CICheck
	if bucket.ReadErr != nil {
		s.Log().Warn("dispatch: read the listener's CI record beside an agent's result",
			append([]any{"operation", core.RouteName(ctx), "repo", tested.Repo, "sha", tested.Head}, apirefusal.LogFields(bucket.ReadErr)...)...)
		return checkkit.CiSupersedingRun{}, nil
	}
	if cichecks.IsWholeSuiteJob(name) {
		return checkkit.CiSupersedingRun{}, nil
	}
	maps, err := cichecks.ReadHeads(ctx, q, []string{refs.RepoKey(tested.Repo)})
	if err != nil {
		return checkkit.CiSupersedingRun{}, err
	}
	head := delivery.NewestHead{Repo: tested.Repo, HeadSHA: tested.Head, Number: tested.PullRequests[0].Number}
	selected, _, _ := bucket.Selection(maps[refs.RepoKey(tested.Repo)], name, tested.Current, head)
	return checkkit.EventBridgeMarker(selected), nil
}
