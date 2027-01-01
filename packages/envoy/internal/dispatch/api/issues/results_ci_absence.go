package issues

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"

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
	q := s.Deps.Store.Pool
	tested, err := s.ResultCISubject(ctx, q, check, sha)
	if err != nil {
		return resolution, err
	}
	event, err := s.Deps.EventCIServing(ctx, q)
	if err != nil {
		return resolution, err
	}
	var evidence cievents.Reader
	if event {
		evidence = s.Deps.CiEvidence()
	}
	selected, err := s.resultCIRecords(ctx, check, tested, evidence)
	if err != nil {
		return resolution, err
	}
	if err := s.requireCIAbsence(ctx, q, check, selected.records, evidence); err != nil {
		return resolution, err
	}
	if err := RefuseSupersededCIResult(ctx, s.Deps.Store.Pool, check, selected.keys, sha); err != nil {
		return resolution, err
	}
	resolution.commitRepo = &selected.repo
	resolution.ciResultRepos = selected.keys
	resolution.ciAbsent = true
	resolution.commitRepositoryID = s.resultRepositoryID(ctx, check, tested.Repo, checkRepo)
	return resolution, nil
}

// resultRepositoryID is GitHub's id of checkRepo, the check's repository, where the write of a result
// of check decided that repository: commitRepo, the repository the write decided, is "" or names it.
// It is learned for an after_merge or default_branch check only, whose read can cross a rename of the
// issue's repository (checkkit's branchCommitRepositoryOf): a name does not tell a renamed repository
// from one that later took its old name, and the id does. A result of another repository is told by
// its name, as main tells it, so its write learns no id. GitHub is asked now, past the metadata cache,
// since a cached answer can be one from before a rename, and its answer is kept nowhere else, so the
// write changes no later read. It is 0 where GitHub did not answer; the write is never refused for it.
func (s *Server) resultRepositoryID(ctx context.Context, check ResolvedCheck, commitRepo string, checkRepo *string) int64 {
	if check.Attributes.When != checkkit.CheckWhenAfterMerge && check.Attributes.When != checkkit.CheckWhenDefaultBranch {
		return 0
	}
	name := core.Deref(checkRepo)
	client := s.Deps.ResultsGitHubForAPI()
	if name == "" || client == nil || (commitRepo != "" && !strings.EqualFold(commitRepo, name)) {
		return 0
	}
	id, err := delivery.RepositoryID(ctx, client, name)
	if err != nil {
		slog.Info("dispatch: GitHub did not give the id of a recorded result's repository",
			append([]any{"repo", name, "check", check.BlockID, "operation", core.RouteName(ctx)}, apirefusal.LogFields(err)...)...)
		return 0
	}
	return id
}

type ciResultRecords struct {
	repo    string
	records []ciResultRecord
	keys    []string
}

type ciResultRecord struct {
	checkkit.CheckStateSubject
	siblings []checkkit.CiListenerSibling
}

type CIResultSubject struct {
	checkkit.CheckStateSubject
	candidates []checkkit.CheckStateSubject
}

func (s *Server) ResultCISubject(ctx context.Context, q core.Queryer, check ResolvedCheck, sha string) (CIResultSubject, error) {
	refused := func(detail string) error {
		return ciResultRefusal(check.BlockID, check.Attributes.CICheck, detail)
	}
	heads, err := s.Deps.Attributor.HeadsAttributedTo(ctx, q, check.IssueKey, delivery.HeadAnswers{}, nil, nil)
	if err != nil {
		return CIResultSubject{}, err
	}
	subjects, err := checkkit.CheckStateSubjects(ctx, q, heads)
	if err != nil {
		return CIResultSubject{}, err
	}
	scope := checkkit.CiRepoScopeOf(check.Attributes.CIRepo)
	var candidates []checkkit.CheckStateSubject
	for _, subject := range subjects {
		if subject.Head != sha || scope != "" && scope != subject.Repo && checkkit.CiScopedRowRepo(subject, scope) == "" {
			continue
		}
		if scope == "" && len(candidates) > 0 {
			return CIResultSubject{}, refused(fmt.Sprintf("commit %s belongs to pull requests in both %s and %s; set ci_repo to identify one CI record", sha, candidates[0].Repo, subject.Repo))
		}
		candidates = append(candidates, subject)
	}
	if len(candidates) == 0 {
		return CIResultSubject{}, refused(fmt.Sprintf("Dispatch knows no current or former pull request head of %s at commit %s", check.IssueKey, sha))
	}
	return CIResultSubject{CheckStateSubject: candidates[0], candidates: candidates}, nil
}

func (s *Server) resultCIRecords(ctx context.Context, check ResolvedCheck, tested CIResultSubject, evidence cievents.Reader) (ciResultRecords, error) {
	sha, scope := tested.Head, checkkit.CiRepoScopeOf(check.Attributes.CIRepo)
	refused := func(detail string) error {
		return ciResultRefusal(check.BlockID, check.Attributes.CICheck, detail)
	}
	var result ciResultRecords
	for _, subject := range tested.candidates {
		candidates, current := checkkit.CiRecordCandidates(checkkit.CheckStateHead{Repo: subject.Repo, Sha: sha, PullRequests: subject.PullRequests})
		var hasFact func(string) (bool, error)
		var readErr error
		if evidence != nil {
			hasFact = func(repo string) (bool, error) {
				if readErr != nil {
					return false, readErr
				}
				held, err := checkkit.ParentCheckEvidence(ctx, evidence, repo, sha)
				if err != nil {
					readErr = s.refuseUnreadCIRecord(ctx, refused, false, repo, sha, err)
				}
				return held, err
			}
		} else {
			hasFact = checkkit.ListenerCIFacts(ctx, s.Deps.Store.Pool, candidates)
		}
		choices := checkkit.SelectCIRecords(delivery.NewestHead{Repo: subject.Repo, HeadSHA: sha}, scope, candidates, nil, current, hasFact)
		if readErr != nil {
			return ciResultRecords{}, readErr
		}
		for _, choice := range choices {
			index := slices.IndexFunc(result.records, func(record ciResultRecord) bool {
				return strings.EqualFold(record.Repo, choice.Repo)
			})
			if index < 0 {
				index = len(result.records)
				result.records = append(result.records, ciResultRecord{CheckStateSubject: checkkit.CheckStateSubject{Repo: choice.Repo, Head: sha}})
			}
			record := &result.records[index]
			record.siblings = append(record.siblings, choice.Siblings...)
			for _, pr := range subject.PullRequests {
				if choice.HasPull(cmp.Or(pr.RowRepo, subject.Repo), pr.Number) && !slices.Contains(record.PullRequests, pr) {
					record.PullRequests = append(record.PullRequests, pr)
					record.Current = record.Current || !pr.IsFormer
				}
			}
			for _, key := range checkkit.CiAbsenceRepos(subject.Repo, record.Repo) {
				if !slices.Contains(result.keys, key) {
					result.keys = append(result.keys, key)
				}
			}
		}
	}
	switch {
	case len(result.records) == 0:
		return ciResultRecords{}, refused(checkkit.CiScopedRecordMissing)
	case len(tested.candidates) == 1:
		result.repo = tested.Repo
	case len(result.records) == 1:
		result.repo = refs.RepoKey(result.records[0].Repo)
	default:
		return ciResultRecords{}, refused(fmt.Sprintf("ci_repo %s does not identify a unique CI record at commit %s", scope, sha))
	}
	return result, nil
}

func (s *Server) requireCIAbsence(ctx context.Context, q core.Queryer, check ResolvedCheck, records []ciResultRecord, evidence cievents.Reader) error {
	var missing error
	verified := false
	for _, record := range records {
		var absentRecord bool
		var err error
		if evidence != nil {
			recorded, readErr := evidence.Read(ctx, record.Repo, record.Head)
			absentRecord, err = s.RequireEventCIAbsence(ctx, q, check, record.CheckStateSubject, recorded, readErr)
		} else {
			bucket := checkkit.ReadHeadCIRecords(ctx, s.Deps.CIRecords, checkkit.CheckStateHead{Repo: record.Repo, Sha: record.Head, PullRequests: record.PullRequests})
			absentRecord, err = s.verifyListenerCIAbsence(ctx, q, check, record, bucket)
		}
		switch {
		case err == nil:
			verified = true
		case !absentRecord:
			return err
		case missing == nil:
			missing = err
		}
	}
	if verified {
		return nil
	}
	return missing
}

func (s *Server) RequireStoredCIAbsence(ctx context.Context, q core.Queryer, check ResolvedCheck, tested CIResultSubject) error {
	evidence := cievents.StoreReader{Queryer: q}
	selected, err := s.resultCIRecords(ctx, check, tested, evidence)
	if err != nil {
		return err
	}
	if err := s.requireCIAbsence(ctx, q, check, selected.records, evidence); err != nil {
		return err
	}
	otherKeys := slices.DeleteFunc(selected.keys, func(repo string) bool { return repo == tested.Repo })
	return RefuseSupersededCIResult(ctx, q, check, otherKeys, tested.Head)
}

func (s *Server) RequireEventCIAbsence(ctx context.Context, q core.Queryer, check ResolvedCheck, tested checkkit.CheckStateSubject, recorded cievents.Head, readErr error) (missing bool, err error) {
	name, sha := check.Attributes.CICheck, tested.Head
	refused := func(detail string) error { return ciResultRefusal(check.BlockID, name, detail) }
	if readErr != nil {
		return false, s.refuseUnreadCIRecord(ctx, refused, false, tested.Repo, sha, readErr)
	}
	if !recorded.Known {
		return true, refused(checkkit.EventAbsenceDetail(cichecks.Answer{}))
	}
	maps, err := cichecks.ReadHeads(ctx, q, []string{refs.RepoKey(tested.Repo)})
	if err != nil {
		return false, err
	}
	head := delivery.NewestHead{Repo: tested.Repo, HeadSHA: sha, Number: tested.PullRequests[0].Number}
	answers, _ := checkkit.CiSelect(recorded, s.Deps.DispatchChecks, maps[refs.RepoKey(tested.Repo)], []string{name}, tested.Current, head)
	selected := answers[name]
	ignored := cichecks.IsWholeSuiteJob(name)
	if !ignored && checkkit.EventBridgeMarker(selected).Id != 0 {
		return false, refused(fmt.Sprintf("Dispatch records a counted CI run at %s in %s", sha, tested.Repo))
	}
	if !checkkit.EventAbsenceVerified(recorded) || !ignored && !selected.AbsenceEligible {
		return false, refused(checkkit.EventAbsenceDetail(selected))
	}
	return false, nil
}

func (s *Server) RequireListenerCIAbsence(ctx context.Context, q core.Queryer, check ResolvedCheck, tested CIResultSubject, bucket checkkit.HeadCIRecords) error {
	_, err := s.verifyListenerCIAbsence(ctx, q, check, ciResultRecord{CheckStateSubject: tested.CheckStateSubject}, bucket)
	return err
}

func (s *Server) verifyListenerCIAbsence(ctx context.Context, q core.Queryer, check ResolvedCheck, tested ciResultRecord, bucket checkkit.HeadCIRecords) (missing bool, err error) {
	name := check.Attributes.CICheck
	refused := func(detail string) error { return ciResultRefusal(check.BlockID, name, detail) }
	problemRefusal := func() error {
		if bucket.ReadErr != nil {
			return s.refuseUnreadCIRecord(ctx, refused, true, tested.Repo, tested.Head, bucket.ReadErr)
		}
		return refused(bucket.Problem)
	}
	ignored := cichecks.IsWholeSuiteJob(name)
	if bucket.Problem != "" && (ignored || len(tested.siblings) == 0) {
		return bucket.Missing, problemRefusal()
	}
	if ignored {
		return false, nil
	}
	maps, err := cichecks.ReadHeads(ctx, q, []string{refs.RepoKey(tested.Repo)})
	if err != nil {
		return false, err
	}
	head := delivery.NewestHead{Repo: tested.Repo, HeadSHA: tested.Head, Number: tested.PullRequests[0].Number}
	failures, _, err := checkkit.ReadListenerSiblingFailures(ctx, s.Deps.CIRecords, head, tested.siblings, maps[refs.RepoKey(tested.Repo)], []string{name})
	if _, failed := failures[name]; failed {
		return false, refused(fmt.Sprintf("Dispatch records a counted CI run at %s in %s", tested.Head, tested.Repo))
	}
	if err != nil {
		return false, s.refuseUnreadCIRecord(ctx, refused, true, tested.Repo, tested.Head, err)
	}
	if bucket.Problem != "" {
		return bucket.Missing, problemRefusal()
	}
	selected, _, problem := bucket.Selection(maps[refs.RepoKey(tested.Repo)], name, tested.Current, head)
	if problem != "" {
		return false, refused(problem)
	}
	if !selected.AbsenceEligible {
		return false, refused(checkkit.EventAbsenceDetail(selected))
	}
	return false, nil
}

// refuseUnreadCIRecord logs why a read of a CI record failed and refuses with no error text: the logged
// form main's /api/v2 problem refusals use (#16247). listener names the listener's record, else the event one.
func (s *Server) refuseUnreadCIRecord(ctx context.Context, refused func(string) error, listener bool, repo, sha string, err error) error {
	logged, record := "dispatch: read the CI record for an absent-job result", "its CI record"
	if listener {
		logged, record = "dispatch: read the listener's CI record for an absent-job result", "the listener's CI record"
	}
	s.Log().Warn(logged, append([]any{"code", apicode.CheckProvedByCI.Name(), "operation", core.RouteName(ctx), "repo", repo, "sha", sha}, apirefusal.LogFields(err)...)...)
	return refused(fmt.Sprintf("Dispatch could not read %s of %s at %s", record, repo, sha))
}

func resultCheckWords(check ResolvedCheck) displaymodel.CheckBlock {
	return displaymodel.CheckBlock{ArtifactID: check.ArtifactID, BlockID: check.BlockID, Version: check.Version, SHA256: check.SHA256}
}

func RefuseSupersededCIResult[R string | []string](ctx context.Context, q core.Queryer, check ResolvedCheck, repos R, sha string) error {
	if cichecks.IsWholeSuiteJob(check.Attributes.CICheck) {
		return nil
	}
	var keys []string
	switch repos := any(repos).(type) {
	case string:
		keys = []string{repos}
	case []string:
		keys = repos
	}
	words := resultCheckWords(check)
	for _, key := range keys {
		state, err := checkkit.ReadCISupersession(ctx, q, &words, key, sha)
		if err != nil {
			return err
		}
		if state != checkkit.CiNeverSuperseded {
			return ciResultRefusal(check.BlockID, check.Attributes.CICheck, "Dispatch already observed a counted CI run here")
		}
	}
	return nil
}
