package api

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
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
	q := s.Deps.Store.Pool
	tested, err := s.resultCISubject(ctx, q, check, sha)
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
	if err := refuseSupersededCIResult(ctx, s.Deps.Store.Pool, check, selected.keys, sha); err != nil {
		return resolution, err
	}
	resolution.commitRepo = &selected.repo
	resolution.ciResultRepos = selected.keys
	resolution.ciAbsent = true
	return resolution, nil
}

type ciResultRecords struct {
	repo    string
	records []ciResultRecord
	keys    []string
}

type ciResultRecord struct {
	core.CheckStateSubject
	siblings []core.CiListenerSibling
}

type ciResultSubject struct {
	core.CheckStateSubject
	candidates []core.CheckStateSubject
}

func (s *server) resultCISubject(ctx context.Context, q core.Queryer, check resolvedCheck, sha string) (ciResultSubject, error) {
	refused := func(detail string) error {
		return ciResultRefusal(check.BlockID, check.Attributes.CICheck, detail)
	}
	heads, err := s.Deps.Attributor.HeadsAttributedTo(ctx, q, check.IssueKey, delivery.HeadAnswers{}, nil, nil)
	if err != nil {
		return ciResultSubject{}, err
	}
	subjects, err := core.CheckStateSubjects(ctx, q, heads)
	if err != nil {
		return ciResultSubject{}, err
	}
	scope := core.CiRepoScopeOf(check.Attributes.CIRepo)
	var candidates []core.CheckStateSubject
	for _, subject := range subjects {
		if subject.Head != sha || scope != "" && scope != subject.Repo && ciScopedRowRepo(subject, scope) == "" {
			continue
		}
		if scope == "" && len(candidates) > 0 {
			return ciResultSubject{}, refused(fmt.Sprintf("commit %s belongs to pull requests in both %s and %s; set ci_repo to identify one CI record", sha, candidates[0].Repo, subject.Repo))
		}
		candidates = append(candidates, subject)
	}
	if len(candidates) == 0 {
		return ciResultSubject{}, refused(fmt.Sprintf("Dispatch knows no current or former pull request head of %s at commit %s", check.IssueKey, sha))
	}
	return ciResultSubject{CheckStateSubject: candidates[0], candidates: candidates}, nil
}

func (s *server) resultCIRecords(ctx context.Context, check resolvedCheck, tested ciResultSubject, evidence cievents.Reader) (ciResultRecords, error) {
	sha, scope := tested.Head, core.CiRepoScopeOf(check.Attributes.CIRepo)
	refused := func(detail string) error {
		return ciResultRefusal(check.BlockID, check.Attributes.CICheck, detail)
	}
	var result ciResultRecords
	for _, subject := range tested.candidates {
		candidates, current := core.CiRecordCandidates(core.CheckStateHead{Repo: subject.Repo, Sha: sha, PullRequests: subject.PullRequests})
		var hasFact func(string) (bool, error)
		var readErr error
		if evidence != nil {
			hasFact = func(repo string) (bool, error) {
				if readErr != nil {
					return false, readErr
				}
				held, err := core.ParentCheckEvidence(ctx, evidence, repo, sha)
				if err != nil {
					readErr = s.refuseUnreadCIRecord(ctx, refused, false, repo, sha, err)
				}
				return held, err
			}
		} else {
			hasFact = core.ListenerCIFacts(ctx, s.Deps.Store.Pool, candidates)
		}
		choices := core.SelectCIRecords(delivery.NewestHead{Repo: subject.Repo, HeadSHA: sha}, scope, candidates, nil, current, hasFact)
		if readErr != nil {
			return ciResultRecords{}, readErr
		}
		for _, choice := range choices {
			index := slices.IndexFunc(result.records, func(record ciResultRecord) bool {
				return strings.EqualFold(record.Repo, choice.Repo)
			})
			if index < 0 {
				index = len(result.records)
				result.records = append(result.records, ciResultRecord{CheckStateSubject: core.CheckStateSubject{Repo: choice.Repo, Head: sha}})
			}
			record := &result.records[index]
			record.siblings = append(record.siblings, choice.Siblings...)
			for _, pr := range subject.PullRequests {
				if choice.HasPull(cmp.Or(pr.RowRepo, subject.Repo), pr.Number) && !slices.Contains(record.PullRequests, pr) {
					record.PullRequests = append(record.PullRequests, pr)
					record.Current = record.Current || !pr.IsFormer
				}
			}
			for _, key := range core.CiAbsenceRepos(subject.Repo, record.Repo) {
				if !slices.Contains(result.keys, key) {
					result.keys = append(result.keys, key)
				}
			}
		}
	}
	switch {
	case len(result.records) == 0:
		return ciResultRecords{}, refused(core.CiScopedRecordMissing)
	case len(tested.candidates) == 1:
		result.repo = tested.Repo
	case len(result.records) == 1:
		result.repo = refs.RepoKey(result.records[0].Repo)
	default:
		return ciResultRecords{}, refused(fmt.Sprintf("ci_repo %s does not identify a unique CI record at commit %s", scope, sha))
	}
	return result, nil
}

// ciScopedRowRepo is the repository, as its row spells it, that a pull request at subject is keyed
// under where the check's ci_repo (scope) names it and it is not subject's commit repository: a
// parent's, whose CI record the check reads at subject. It is "" where scope names no
// repository, names subject's, or names none of its pull requests' keys.
func ciScopedRowRepo(subject core.CheckStateSubject, scope string) string {
	if scope == "" || strings.EqualFold(scope, subject.Repo) {
		return ""
	}
	for _, pr := range subject.PullRequests {
		if strings.EqualFold(pr.RowRepo, scope) {
			return pr.RowRepo
		}
	}
	return ""
}

func (s *server) requireCIAbsence(ctx context.Context, q core.Queryer, check resolvedCheck, records []ciResultRecord, evidence cievents.Reader) error {
	var missing error
	verified := false
	for _, record := range records {
		var absentRecord bool
		var err error
		if evidence != nil {
			recorded, readErr := evidence.Read(ctx, record.Repo, record.Head)
			absentRecord, err = s.requireEventCIAbsence(ctx, q, check, record.CheckStateSubject, recorded, readErr)
		} else {
			bucket := core.ReadHeadCIRecords(ctx, s.Deps.CIRecords, core.CheckStateHead{Repo: record.Repo, Sha: record.Head, PullRequests: record.PullRequests})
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

func (s *server) requireStoredCIAbsence(ctx context.Context, q core.Queryer, check resolvedCheck, tested ciResultSubject) error {
	evidence := cievents.StoreReader{Queryer: q}
	selected, err := s.resultCIRecords(ctx, check, tested, evidence)
	if err != nil {
		return err
	}
	if err := s.requireCIAbsence(ctx, q, check, selected.records, evidence); err != nil {
		return err
	}
	otherKeys := slices.DeleteFunc(selected.keys, func(repo string) bool { return repo == tested.Repo })
	return refuseSupersededCIResult(ctx, q, check, otherKeys, tested.Head)
}

func (s *server) requireEventCIAbsence(ctx context.Context, q core.Queryer, check resolvedCheck, tested core.CheckStateSubject, recorded cievents.Head, readErr error) (missing bool, err error) {
	name, sha := check.Attributes.CICheck, tested.Head
	refused := func(detail string) error { return ciResultRefusal(check.BlockID, name, detail) }
	if readErr != nil {
		return false, s.refuseUnreadCIRecord(ctx, refused, false, tested.Repo, sha, readErr)
	}
	if !recorded.Known {
		return true, refused(core.EventAbsenceDetail(cichecks.Answer{}))
	}
	maps, err := cichecks.ReadHeads(ctx, q, []string{refs.RepoKey(tested.Repo)})
	if err != nil {
		return false, err
	}
	head := delivery.NewestHead{Repo: tested.Repo, HeadSHA: sha, Number: tested.PullRequests[0].Number}
	answers, _ := core.CiSelect(recorded, s.Deps.DispatchChecks, maps[refs.RepoKey(tested.Repo)], []string{name}, tested.Current, head)
	selected := answers[name]
	ignored := cichecks.IsWholeSuiteJob(name)
	if !ignored && core.EventBridgeMarker(selected).Id != 0 {
		return false, refused(fmt.Sprintf("Dispatch records a counted CI run at %s in %s", sha, tested.Repo))
	}
	if !core.EventAbsenceVerified(recorded) || !ignored && !selected.AbsenceEligible {
		return false, refused(core.EventAbsenceDetail(selected))
	}
	return false, nil
}

func (s *server) requireListenerCIAbsence(ctx context.Context, q core.Queryer, check resolvedCheck, tested ciResultSubject, bucket core.HeadCIRecords) error {
	_, err := s.verifyListenerCIAbsence(ctx, q, check, ciResultRecord{CheckStateSubject: tested.CheckStateSubject}, bucket)
	return err
}

func (s *server) verifyListenerCIAbsence(ctx context.Context, q core.Queryer, check resolvedCheck, tested ciResultRecord, bucket core.HeadCIRecords) (missing bool, err error) {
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
	failures, _, err := core.ReadListenerSiblingFailures(ctx, s.Deps.CIRecords, head, tested.siblings, maps[refs.RepoKey(tested.Repo)], []string{name})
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
		return false, refused(core.EventAbsenceDetail(selected))
	}
	return false, nil
}

// refuseUnreadCIRecord logs why a read of a CI record failed and refuses with no error text: the logged
// form main's /api/v2 problem refusals use (#16247). listener names the listener's record, else the event one.
func (s *server) refuseUnreadCIRecord(ctx context.Context, refused func(string) error, listener bool, repo, sha string, err error) error {
	logged, record := "dispatch: read the CI record for an absent-job result", "its CI record"
	if listener {
		logged, record = "dispatch: read the listener's CI record for an absent-job result", "the listener's CI record"
	}
	s.Log().Warn(logged, append([]any{"code", apicode.CheckProvedByCI.Name(), "operation", core.RouteName(ctx), "repo", repo, "sha", sha}, apirefusal.LogFields(err)...)...)
	return refused(fmt.Sprintf("Dispatch could not read %s of %s at %s", record, repo, sha))
}

func resultCheckWords(check resolvedCheck) displaymodel.CheckBlock {
	return displaymodel.CheckBlock{ArtifactID: check.ArtifactID, BlockID: check.BlockID, Version: check.Version, SHA256: check.SHA256}
}

func refuseSupersededCIResult[R string | []string](ctx context.Context, q core.Queryer, check resolvedCheck, repos R, sha string) error {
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
		state, err := core.ReadCISupersession(ctx, q, &words, key, sha)
		if err != nil {
			return err
		}
		if state != core.CiNeverSuperseded {
			return ciResultRefusal(check.BlockID, check.Attributes.CICheck, "Dispatch already observed a counted CI run here")
		}
	}
	return nil
}
