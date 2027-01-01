package issues

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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
	if err := s.RequireCIAbsence(ctx, check, tested); err != nil {
		return resolution, err
	}
	resolution.commitRepo = &tested.Repo
	resolution.ciAbsent = true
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

func (s *Server) RequireCIAbsence(ctx context.Context, check ResolvedCheck, tested checkkit.CheckStateSubject) error {
	event, err := s.Deps.EventCIServing(ctx, s.Deps.Store.Pool)
	if err != nil {
		return err
	}
	if event {
		recorded, err := s.Deps.CiEvidence().Read(ctx, tested.Repo, tested.Head)
		return s.RequireEventCIAbsence(ctx, s.Deps.Store.Pool, check, tested, recorded, err)
	}
	bucket := checkkit.ReadHeadCIRecords(ctx, s.Deps.CIRecords, checkkit.CheckStateHead{Repo: tested.Repo, Sha: tested.Head, PullRequests: tested.PullRequests})
	return s.RequireListenerCIAbsence(ctx, s.Deps.Store.Pool, check, tested, bucket)
}

func (s *Server) RequireEventCIAbsence(ctx context.Context, q core.Queryer, check ResolvedCheck, tested checkkit.CheckStateSubject, recorded cievents.Head, readErr error) error {
	name, sha := check.Attributes.CICheck, tested.Head
	refused := func(detail string) error { return ciResultRefusal(check.BlockID, name, detail) }
	if readErr != nil {
		s.Log().Warn("dispatch: read the CI record for an absent-job result",
			append([]any{"code", apicode.CheckProvedByCI.Name(), "operation", core.RouteName(ctx), "repo", tested.Repo, "sha", sha}, apirefusal.LogFields(readErr)...)...)
		return refused(fmt.Sprintf("Dispatch could not read its CI record of %s at %s", tested.Repo, sha))
	}
	maps, err := cichecks.ReadHeads(ctx, q, []string{refs.RepoKey(tested.Repo)})
	if err != nil {
		return err
	}
	head := delivery.NewestHead{Repo: tested.Repo, HeadSHA: sha, Number: tested.PullRequests[0].Number}
	answers, _ := checkkit.CiSelect(recorded, s.Deps.DispatchChecks, maps[refs.RepoKey(tested.Repo)], []string{name}, tested.Current, head)
	selected := answers[name]
	ignored := cichecks.IsWholeSuiteJob(name)
	if !ignored && checkkit.EventBridgeMarker(selected).Id != 0 {
		// A counted run of the job: Dispatch keeps the agent's result beside it, and the run keeps
		// its authority over the check here until the cut.
		return nil
	}
	if !checkkit.EventAbsenceVerified(recorded) || !ignored && !selected.AbsenceEligible {
		return refused(checkkit.EventAbsenceDetail(selected))
	}
	return nil
}

func (s *Server) RequireListenerCIAbsence(ctx context.Context, q core.Queryer, check ResolvedCheck, tested checkkit.CheckStateSubject, bucket checkkit.HeadCIRecords) error {
	name := check.Attributes.CICheck
	refused := func(detail string) error { return ciResultRefusal(check.BlockID, name, detail) }
	if bucket.ReadErr != nil {
		s.Log().Warn("dispatch: read the listener's CI record for an absent-job result",
			append([]any{"code", apicode.CheckProvedByCI.Name(), "operation", core.RouteName(ctx), "repo", tested.Repo, "sha", tested.Head}, apirefusal.LogFields(bucket.ReadErr)...)...)
		return refused(fmt.Sprintf("Dispatch could not read the listener's CI record of %s at %s", tested.Repo, tested.Head))
	}
	if cichecks.IsWholeSuiteJob(name) {
		if bucket.Problem != "" {
			return refused(bucket.Problem)
		}
		return nil
	}
	maps, err := cichecks.ReadHeads(ctx, q, []string{refs.RepoKey(tested.Repo)})
	if err != nil {
		return err
	}
	head := delivery.NewestHead{Repo: tested.Repo, HeadSHA: tested.Head, Number: tested.PullRequests[0].Number}
	selected, _, problem := bucket.Selection(maps[refs.RepoKey(tested.Repo)], name, tested.Current, head)
	if checkkit.EventBridgeMarker(selected).Id != 0 {
		// A counted run of the job, as on the event path: Dispatch keeps the agent's result beside
		// it, and the run keeps its authority over the check here until the cut (spec R11a).
		return nil
	}
	if problem != "" {
		return refused(problem)
	}
	if !selected.AbsenceEligible {
		return refused(checkkit.EventAbsenceDetail(selected))
	}
	return nil
}

func (s *Server) RequireStoredCIAbsence(ctx context.Context, q core.Queryer, check ResolvedCheck, tested checkkit.CheckStateSubject) error {
	recorded, err := cievents.Read(ctx, q, tested.Repo, tested.Head)
	return (&Server{Server: s.Server}).RequireEventCIAbsence(ctx, q, check, tested, recorded, err)
}
