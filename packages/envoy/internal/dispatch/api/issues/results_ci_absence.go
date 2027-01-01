package issues

import (
	"cmp"
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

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
		if err == nil {
			resolution.commitRepositoryID = s.resultRepositoryID(ctx, check, core.Deref(resolution.commitRepo), checkRepo)
		}
		return resolution, err
	}
	tested, err := s.ResultCISubject(ctx, s.Deps.Store.Pool, check, sha)
	if err != nil {
		return resolution, err
	}
	if err := s.RequireCIAbsence(ctx, check, tested); err != nil {
		return resolution, err
	}
	if err := RefuseSupersededCIResult(ctx, s.Deps.Store.Pool, check, tested.Repo, sha); err != nil {
		return resolution, err
	}
	resolution.commitRepo = &tested.Repo
	resolution.ciAbsent = true
	resolution.commitRepositoryID = s.resultRepositoryID(ctx, check, tested.Repo, checkRepo)
	return resolution, nil
}

// resultRepositoryID is GitHub's id of the repository the write of a result of check decided: the
// repository named commitRepo, or checkRepo, the check's repository, where commitRepo is "". It is
// learned for an after_merge or default_branch check only, whose read can cross a rename of the
// issue's repository (checkkit's branchCommitRepositoryOf): a name does not tell a renamed repository
// from one that later took its old name, and the id does. GitHub is asked now whatever the metadata
// cache holds, since a cached answer can be one from before a rename. It is 0 where GitHub did not
// answer; the write is never refused for it.
func (s *Server) resultRepositoryID(ctx context.Context, check ResolvedCheck, commitRepo string, checkRepo *string) int64 {
	if check.Attributes.When != checkkit.CheckWhenAfterMerge && check.Attributes.When != checkkit.CheckWhenDefaultBranch {
		return 0
	}
	name := cmp.Or(commitRepo, core.Deref(checkRepo))
	client := s.Deps.ResultsGitHubForAPI()
	if name == "" || client == nil {
		return 0
	}
	results := checkkit.Of(s.Server)
	_, read, facts := s.Branches.FreshRepositoryFacts(ctx, client, results.BranchWrite(), nil, name, results.ResultsNow())
	if read != delivery.RepositoryReadable {
		return 0
	}
	return facts.ID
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
		return refused(fmt.Sprintf("Dispatch records a counted CI run at %s in %s", sha, tested.Repo))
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
	if problem != "" {
		return refused(problem)
	}
	if !selected.AbsenceEligible {
		return refused(checkkit.EventAbsenceDetail(selected))
	}
	return nil
}

func resultCheckWords(check ResolvedCheck) displaymodel.CheckBlock {
	return displaymodel.CheckBlock{ArtifactID: check.ArtifactID, BlockID: check.BlockID, Version: check.Version, SHA256: check.SHA256}
}

func RefuseSupersededCIResult(ctx context.Context, q core.Queryer, check ResolvedCheck, repo, sha string) error {
	if cichecks.IsWholeSuiteJob(check.Attributes.CICheck) {
		return nil
	}
	words := resultCheckWords(check)
	state, err := checkkit.ReadCISupersession(ctx, q, &words, repo, sha)
	if err != nil {
		return err
	}
	if state != checkkit.CiNeverSuperseded {
		return ciResultRefusal(check.BlockID, check.Attributes.CICheck, "Dispatch already observed a counted CI run here")
	}
	return nil
}

func (s *Server) RequireStoredCIAbsence(ctx context.Context, q core.Queryer, check ResolvedCheck, tested checkkit.CheckStateSubject) error {
	recorded, err := cievents.Read(ctx, q, tested.Repo, tested.Head)
	return (&Server{Server: s.Server}).RequireEventCIAbsence(ctx, q, check, tested, recorded, err)
}
