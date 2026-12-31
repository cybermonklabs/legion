package api

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func (s *server) resolveResultCommit(ctx context.Context, check resolvedCheck, checkRepo *string, sha string) (checkResolution, error) {
	resolution := check.checkResolution
	ci, err := isCIResultCheck(ctx, s.Deps.Store.Pool, check)
	if err != nil {
		return resolution, err
	}
	if !ci {
		resolution.commitRepo, err = s.refuseUnknownCommit(ctx, s.Deps.Store.Pool, check.IssueKey, checkRepo, sha)
		return resolution, err
	}
	tested, err := s.resultCISubject(ctx, s.Deps.Store.Pool, check, sha)
	if err != nil {
		return resolution, err
	}
	if err := s.requireCIAbsence(ctx, check, tested); err != nil {
		return resolution, err
	}
	resolution.commitRepo = &tested.Repo
	resolution.ciAbsent = true
	return resolution, nil
}

func (s *server) resultCISubject(ctx context.Context, q core.Queryer, check resolvedCheck, sha string) (core.CheckStateSubject, error) {
	refused := func(detail string) error {
		return ciResultRefusal(check.BlockID, check.Attributes.CICheck, detail)
	}
	heads, err := s.Deps.Attributor.HeadsAttributedTo(ctx, q, check.IssueKey, delivery.HeadAnswers{}, nil, nil)
	if err != nil {
		return core.CheckStateSubject{}, err
	}
	subjects, err := core.CheckStateSubjects(ctx, q, heads)
	if err != nil {
		return core.CheckStateSubject{}, err
	}
	scope := core.CiRepoScopeOf(check.Attributes.CIRepo)
	var tested *core.CheckStateSubject
	for i := range subjects {
		subject := &subjects[i]
		if subject.Head != sha || (scope != "" && scope != subject.Repo) {
			continue
		}
		if tested != nil && tested.Repo != subject.Repo {
			return core.CheckStateSubject{}, refused(fmt.Sprintf("commit %s belongs to pull requests in both %s and %s; scope the check with ci_repo", sha, tested.Repo, subject.Repo))
		}
		tested = subject
	}
	if tested == nil {
		return core.CheckStateSubject{}, refused(fmt.Sprintf("Dispatch knows no current or former pull request head of %s at commit %s", check.IssueKey, sha))
	}
	return *tested, nil
}

func (s *server) requireCIAbsence(ctx context.Context, check resolvedCheck, tested core.CheckStateSubject) error {
	event, err := s.Deps.EventCIServing(ctx, s.Deps.Store.Pool)
	if err != nil {
		return err
	}
	if event {
		recorded, err := s.Deps.CiEvidence().Read(ctx, tested.Repo, tested.Head)
		return s.requireEventCIAbsence(ctx, s.Deps.Store.Pool, check, tested, recorded, err)
	}
	bucket := core.ReadHeadCIRecords(ctx, s.Deps.CIRecords, core.CheckStateHead{Repo: tested.Repo, Sha: tested.Head, PullRequests: tested.PullRequests})
	return s.requireListenerCIAbsence(ctx, s.Deps.Store.Pool, check, tested, bucket)
}

func (s *server) requireStoredCIAbsence(ctx context.Context, q core.Queryer, check resolvedCheck, tested core.CheckStateSubject) error {
	recorded, err := cievents.Read(ctx, q, tested.Repo, tested.Head)
	return s.requireEventCIAbsence(ctx, q, check, tested, recorded, err)
}

func (s *server) requireEventCIAbsence(ctx context.Context, q core.Queryer, check resolvedCheck, tested core.CheckStateSubject, recorded cievents.Head, readErr error) error {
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
	answers, _ := core.CiSelect(recorded, s.Deps.DispatchChecks, maps[refs.RepoKey(tested.Repo)], []string{name}, tested.Current, head)
	selected := answers[name]
	ignored := cichecks.IsWholeSuiteJob(name)
	if !ignored && core.EventBridgeMarker(selected).Id != 0 {
		// A counted run of the job: Dispatch keeps the agent's result beside it, and the run keeps
		// its authority over the check here until the cut (INFRA-4843 R11a).
		return nil
	}
	if !core.EventAbsenceVerified(recorded) || !ignored && !selected.AbsenceEligible {
		return refused(core.EventAbsenceDetail(selected))
	}
	return nil
}

func (s *server) requireListenerCIAbsence(ctx context.Context, q core.Queryer, check resolvedCheck, tested core.CheckStateSubject, bucket core.HeadCIRecords) error {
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
	if problem != "" {
		return refused(problem)
	}
	if !selected.AbsenceEligible {
		return refused(core.EventAbsenceDetail(selected))
	}
	return nil
}
