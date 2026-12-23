package api

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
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
	name := check.Attributes.CICheck
	decision := bucket.job(name, isLegionSuiteJob(tested.repo, name))
	if run := decision.run; rememberCI && run != nil {
		marker := supersessionOf(run)
		if decision.problem == "" || marker.outcome == ciSupersededFailure {
			words := resultCheckWords(check)
			if err := markCISupersession(ctx, s.deps.Store.Pool, &words, tested.repo, sha, marker); err != nil {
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
		return resolution, ciFallbackWritesOff()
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

func ciFallbackWritesOff() error {
	return errorf(apicode.FeatureOff, "Dispatch does not accept agent results for absent CI jobs until deployment operators confirm the configured rollback build supports them")
}

func resultCheckWords(check resolvedCheck) displaymodel.CheckBlock {
	return displaymodel.CheckBlock{ArtifactID: check.ArtifactID, BlockID: check.BlockID, Version: check.Version, SHA256: check.SHA256}
}

func refuseSupersededCIResult(ctx context.Context, q queryer, check resolvedCheck, repo, sha string) error {
	if isLegionSuiteJob(repo, check.Attributes.CICheck) {
		return nil
	}
	words := resultCheckWords(check)
	state, err := readCISupersession(ctx, q, &words, repo, sha)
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
		if result.Retracted == nil && fallbackAt(result, repo, sha) && sameFallbackWords(result) {
			return true
		}
	}
	return false
}

func sameFallbackWords(result *displaymodel.CheckResult) bool {
	return result.CheckWordsMoved != nil && !*result.CheckWordsMoved
}

func fallbackAt(result *displaymodel.CheckResult, repo, sha string) bool {
	return result.CIAbsent && result.CommitRepo != nil && result.CommitSHA == sha && strings.EqualFold(*result.CommitRepo, repo)
}

func supersessionOf(run *ciRun) ciSupersedingRun {
	if run.status == ciRunCompleted && !ciOKProvesNothing(run) {
		switch delivery.ProofOfCheckRun(run.conclusion).Verdict {
		case model.CIStateFail:
			return ciSupersedingRun{id: run.id, outcome: ciSupersededFailure}
		case model.CIStatePass:
			return ciSupersedingRun{id: run.id, outcome: ciSupersededPass}
		}
	}
	return ciSupersedingRun{id: run.id, outcome: ciSupersededOther}
}

// A higher run ID decides even if the outcome changes. On the same run, completed
// evidence takes precedence and a conflicting failure is not cleared by a pass.
// Keep the row update in markCISupersession ordered the same way.
func supersessionAdvances(old, seen ciSupersedingRun) bool {
	if old.id != seen.id {
		return seen.id > old.id
	}
	return old.outcome == ciNeverSuperseded ||
		seen.outcome == ciSupersededFailure && old.outcome != ciSupersededFailure ||
		old.outcome == ciSupersededOther && seen.outcome == ciSupersededPass
}

const ciResultSuperseded = "the named CI job has authority at this repository and commit"

const legionSuiteJobAbsentText = "Dispatch treats runs of the whole-suite ci job in cybermonklabs/legion as absent for individual checks. "

// Path selection can leave the whole-suite job green without testing a particular check.
func isLegionSuiteJob(repo, name string) bool {
	return name == "ci" && strings.EqualFold(repo, "cybermonklabs/legion")
}

// The settler and the result writer record supersession. Results GETs and the merge gate
// read current and stored authority without changing either.
func bridgeCIAnswer(ctx context.Context, pool *store.Pool, bucket headCIRecords, check displaymodel.CheckBlock,
	name string, at delivery.NewestHead, keepExpired, rememberCI bool, words lineWords,
) (checkStateCI, error) {
	if isLegionSuiteJob(at.Repo, name) {
		if problem := bucket.job(name, true).problem; problem != "" && !(keepExpired && bucket.expired) {
			return bridgeUnread(check, name, at, problem, words), nil
		}
		return checkStateCI{}, nil
	}
	repo := strings.ToLower(at.Repo)
	var marker ciSupersedingRun
	for i := range check.Results {
		result := &check.Results[i]
		if result.CISuperseded != 0 && fallbackAt(result, repo, at.HeadSHA) && sameFallbackWords(result) {
			seen := ciSupersedingRun{id: result.CISupersedingRunID, outcome: ciSupersession(result.CISuperseded)}
			if supersessionAdvances(marker, seen) {
				marker = seen
			}
		}
	}
	if bucket.retained != nil {
		run, exists := bucket.retained.Checks[contracts.CheckNameKey(name)]
		if exists && (run.AppID != contracts.GithubActionsAppID || run.CheckRunID == 0) {
			return bridgeUnread(check, name, at, "The retained CI run cannot be identified as a GitHub Actions run.", words), nil
		}
		if exists && run.Conclusion != "skipped" {
			return settledCIAnswer(check, name, at, ciRunFromRecord(name, run), words), nil
		}
	}
	decision := bucket.job(name, false)
	if decision.run != nil {
		answer := settledCIAnswer(check, name, at, decision.run, words)
		if decision.problem == "" || answer.ci.State == model.CIStateFail {
			if rememberCI {
				seen := supersessionOf(decision.run)
				if supersessionAdvances(marker, seen) {
					if err := markCISupersession(ctx, pool, &check, repo, at.HeadSHA, seen); err != nil {
						return bridgeUnread(check, name, at, "Dispatch could not preserve the named job's authority.", words), err
					}
				}
			}
			return answer, nil
		}
	}
	// The last run may have changed after the result rows were read, just before eviction.
	// Re-read its outcome rather than treating a missing record as absence or an older verdict.
	if (keepExpired && bucket.expired) || (marker.outcome == ciNeverSuperseded && decision.problem == "") {
		var err error
		marker.outcome, err = readCISupersession(ctx, pool, &check, repo, at.HeadSHA)
		if err != nil {
			return bridgeUnread(check, name, at, "Dispatch could not read the named job's stored authority.", words), err
		}
	}
	switch marker.outcome {
	case ciSupersededFailure:
		return checkStateCI{ci: ciUnconcluded(check, name, &at, model.CIStateFail, ciCaseFailure,
			"Dispatch observed a failure from the named CI job at this repository and commit.", words)}, nil
	case ciSupersededPass:
		if keepExpired && bucket.expired {
			return checkStateCI{ci: ciUnconcluded(check, name, &at, model.CIStatePass, "success",
				"Dispatch observed a pass from the named CI job at this repository and commit.", words)}, nil
		}
		return bridgeUnread(check, name, at, "The verified listener record no longer shows the named CI pass.", words), nil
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
		subject.merged = subject.merged || head.MergedAt != nil
		rowRepo := head.RowRepo()
		if !slices.ContainsFunc(subject.pullRequests, func(pr checkStatePullRequest) bool {
			return pr.number == head.Number && strings.EqualFold(pr.rowRepo, rowRepo)
		}) {
			subject.pullRequests = append(subject.pullRequests, checkStatePullRequest{number: head.Number, isFormer: true, rowRepo: rowRepo})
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
		if subject.merged && bucket.expired {
			retained, held, err := delivery.MergedHeadCI(ctx, s.deps.Store.Pool, head.Repo, head.HeadSHA)
			if err != nil {
				return bridgeUnread(check, name, head, "Dispatch could not read the retained CI record for this merged head.", words), err
			}
			if held {
				bucket.retained = &retained
			}
		}
		cache[key] = bucket
	}
	answer, err := bridgeCIAnswer(ctx, s.deps.Store.Pool, bucket, check, name, head, subject.keepExpired, false, words)
	if err != nil || answer.ci != nil || snapshot == nil || isLegionSuiteJob(head.Repo, name) {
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
