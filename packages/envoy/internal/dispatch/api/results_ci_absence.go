package api

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// resolveResultCommit resolves the tested repository before taking result-owner locks. A retry
// must resolve it again: the check may have changed its CI job or repository.
func (s *server) resolveResultCommit(ctx context.Context, check resolvedCheck, checkRepo *string, sha string, rememberCI bool) (checkResolution, error) {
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
	subjects, err := checkStateSubjects(ctx, s.deps.Store.Pool, heads)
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
	if run := decision.run; rememberCI && run != nil {
		fail := run.status == ciRunCompleted && !ciOKProvesNothing(tested.repo, run) &&
			delivery.ProofOfCheckRun(run.conclusion).Verdict == model.CIStateFail
		if decision.problem == "" || fail {
			if err := markCISupersession(ctx, s.deps.Store.Pool, check.ArtifactID, check.BlockID, tested.repo, sha, check.Version, check.SHA256, supersessionOf(fail)); err != nil {
				return resolution, err
			}
		}
	}
	if decision.problem != "" {
		return resolution, undecided(decision.problem)
	}
	if decision.run != nil {
		return resolution, ciResultRefusal(check.BlockID, check.Attributes.CICheck, fmt.Sprintf("the listener records an Actions run at %s in %s", sha, tested.repo))
	}
	if err := refuseSupersededCIResult(ctx, s.deps.Store.Pool, check, tested.repo, sha); err != nil {
		return resolution, err
	}
	if !s.deps.WriteCIAbsenceResults {
		return resolution, errorf(apicode.FeatureOff, "Dispatch does not accept agent results for absent CI jobs until deployment operators confirm the configured rollback build supports them")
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

func refuseSupersededCIResult(ctx context.Context, q queryer, check resolvedCheck, repo, sha string) error {
	state, err := readCISupersession(ctx, q, check.ArtifactID, check.BlockID, repo, sha, check.Version, check.SHA256)
	if err != nil {
		return err
	}
	if state != ciNeverSuperseded {
		return ciResultRefusal(check.BlockID, check.Attributes.CICheck, "Dispatch already observed a counted CI run here")
	}
	return nil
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

func supersessionOf(failed bool) ciSupersession {
	if failed {
		return ciSupersededFailure
	}
	return ciSupersededOther
}

const ciResultSuperseded = "the named CI job has authority at this repository and commit"

// bridgeCIAnswer stores the first confirmed supersession on the result before reporting
// it. A former head can outlive the listener's bucket. A lost key must not revive a
// result the named job has already superseded.
func bridgeCIAnswer(ctx context.Context, pool *store.Pool, bucket headCIRecords, check displaymodel.CheckBlock,
	name string, at delivery.NewestHead, keepExpired bool, words lineWords,
) (checkStateCI, error) {
	repo := strings.ToLower(at.Repo)
	marker := ciNeverSuperseded
	for i := range check.Results {
		result := &check.Results[i]
		if result.CISuperseded != 0 && fallbackAt(result, repo, at.HeadSHA) && !checkWordsMoved(&check, result) {
			marker = max(marker, ciSupersession(result.CISuperseded))
		}
	}
	decision := bucket.job(name)
	if decision.run != nil {
		answer := settledCIAnswer(check, name, at, decision.run, words)
		if decision.problem == "" || answer.ci.State == model.CIStateFail {
			if marker == ciNeverSuperseded {
				seen := supersessionOf(answer.ci.State == model.CIStateFail)
				if err := markCISupersession(ctx, pool, check.ArtifactID, check.BlockID, repo, at.HeadSHA, check.Version, check.SHA256, seen); err != nil {
					return bridgeUnread(check, name, at, "Dispatch could not preserve the named job's authority.", words), err
				}
			}
			return answer, nil
		}
	}
	// The bucket can expire after this request read the result rows but before it
	// read CI. Observe a concurrent supersession before treating that miss as proof.
	if marker == ciNeverSuperseded && (decision.problem == "" || (keepExpired && bucket.expired)) {
		var err error
		marker, err = readCISupersession(ctx, pool, check.ArtifactID, check.BlockID, repo, at.HeadSHA, check.Version, check.SHA256)
		if err != nil {
			return bridgeUnread(check, name, at, "Dispatch could not read the named job's stored authority.", words), err
		}
	}
	switch marker {
	case ciSupersededFailure:
		return checkStateCI{ci: ciUnconcluded(check, name, &at, model.CIStateFail, ciCaseFailure,
			"Dispatch observed a failure from the named CI job at this repository and commit.", words)}, nil
	case ciSupersededOther:
		return bridgeUnread(check, name, at, "The named CI job superseded the agent's result, but its verdict is not available.", words), nil
	}
	if decision.problem != "" && !(keepExpired && bucket.expired) {
		return bridgeUnread(check, name, at, decision.problem, words), nil
	}
	return checkStateCI{}, nil
}

// bridgeCIHeads groups all pull requests that the listener records at one head. A named read
// can still ask about a former head of an open pull request, not an arbitrary commit.
func (s *server) bridgeCIHeads(ctx context.Context, issue string, reader *comparisonReader) (map[ciHeadKey]checkStateHead, error) {
	attributed, err := reader.attributedHeads(ctx, issue)
	if err != nil {
		return nil, err
	}
	subjects, err := checkStateSubjects(ctx, s.deps.Store.Pool, attributed)
	if err != nil {
		return nil, err
	}
	heads := make(map[ciHeadKey]checkStateHead, len(subjects))
	for _, subject := range subjects {
		heads[ciHeadKeyOf(subject.repo, subject.head)] = checkStateHead{
			repo: subject.repo, sha: subject.head, pullRequests: subject.pullRequests, keepExpired: !subject.current,
		}
	}
	for _, head := range attributed {
		if head.Open {
			continue
		}
		key := ciHeadKeyOf(head.Repo, head.HeadSHA)
		subject, held := heads[key]
		if !held {
			subject = checkStateHead{repo: head.Repo, sha: head.HeadSHA, keepExpired: true}
		}
		if !slices.ContainsFunc(subject.pullRequests, func(pr checkStatePullRequest) bool { return pr.number == head.Number }) {
			subject.pullRequests = append(subject.pullRequests, checkStatePullRequest{number: head.Number, isFormer: true})
		}
		heads[key] = subject
	}
	return heads, nil
}

func (s *server) readBridgeCIAt(ctx context.Context, cache map[ciHeadKey]headCIRecords, subject checkStateHead,
	check displaymodel.CheckBlock, name string, head delivery.NewestHead, snapshot *ciSnapshotEvidence, words lineWords,
) (checkStateCI, error) {
	key := ciHeadKeyOf(head.Repo, head.HeadSHA)
	bucket, held := cache[key]
	if !held {
		readContext, cancel := s.ciReadBound(ctx)
		bucket = readHeadCIRecords(readContext, s.deps.CIRecords, subject)
		cancel()
		cache[key] = bucket
	}
	answer, err := bridgeCIAnswer(ctx, s.deps.Store.Pool, bucket, check, name, head, subject.keepExpired, words)
	if err != nil || answer.ci != nil || snapshot == nil {
		return answer, err
	}
	checks := snapshot.checks
	if slices.Contains(checks.Running, name) || slices.Contains(checks.Failed, name) ||
		slices.Contains(checks.Successful, name) || slices.Contains(checks.Statuses, name) ||
		(slices.Contains(checks.Passed, name) && !bucket.verifiesSkip(name, checks.SkippedRunIDs[name])) {
		return bridgeUnread(check, name, head, "The merge window reports a run or status not explained by the verified listener record.", words), nil
	}
	return answer, nil
}

func annotateBridgeCI(results []displaymodel.CheckResult, atHead map[ciHeadKey]*model.CheckCI) {
	for i := range results {
		result := &results[i]
		if !result.CIAbsent || result.CommitRepo == nil {
			continue
		}
		answer, held := atHead[ciHeadKeyOf(*result.CommitRepo, result.CommitSHA)]
		switch {
		case !held:
			result.NotCounted = "this read has no verified evidence for the result's repository and commit"
		case answer != nil && answer.State == model.CIStateUnread:
			result.NotCounted = answer.Detail
		case answer != nil:
			result.NotCounted = ciResultSuperseded
		}
	}
}
