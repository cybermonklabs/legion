package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/go-github/v93/github"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// The job named in ci_check decides at each head where it runs. A recorded result for a job
// shown absent at a head is not CI evidence there and does not change the rule at any other head.
// A due check uses every open head in scope, or the final head of the last merge in scope.
// The comparison supplies the scope when the document names branches and the read names no
// commit. Otherwise issueCIHeads uses the issue's attributed pull requests. A check that names
// the repository its CI runs in (`ci_repo`) takes its heads from the issue's pull requests in
// that repository alone, compared without case (R3), and no check run of another repository is
// read for it. The routes' reads and the merge bot gate's read naming no commit read check runs
// once per repository and commit and derive a result from the run that `ci_check` names. The
// gate's read at a head answers from the window snapshot it judges instead (ciSnapshotReads) and
// reads no check run. The same comparisonReader judges where derived and recorded results stand.

// ciReadDeadline bounds the whole read of the check runs of every head of one results read, the
// token mints and every page together: the route is read inside a role's turn and inside the
// reviewer's gate, and a read that runs out is a failed read the next one repairs.
// githubapp.RequestTimeout bounds one call at twice this, so the bound is the context's
// (ciReadBound), which runs on the server's clock.
const ciReadDeadline = 10 * time.Second

// ciReadBound is ctx bounded by ciReadDeadline on s's clock (s.clock(): Deps.Clock, the real
// clock in production), the bound of each read of GitHub a results read makes: the reads of every
// head together (readCIHeads), and each head's read inside it (readCIRuns). A server whose test
// set ciReadHold bounds each read by that instead, so the test can end a bound on an event of its
// own, once the reads it waits for have ended, and never on a clock a stopped scheduler runs past.
func (s *server) ciReadBound(ctx context.Context) (context.Context, context.CancelFunc) {
	if s.ciReadHold != nil {
		return s.ciReadHold(ctx)
	}
	return s.clock().WithTimeout(ctx, ciReadDeadline)
}

// ciHeadReadConcurrency is how many heads' check runs one results read reads at one time: the
// number the reconcile reads pull requests with (delivery's reconcilePartialConcurrency), so an
// issue with eleven open pull requests takes two rounds within the one ciReadDeadline.
const ciHeadReadConcurrency = 8

// ciCheckRunPages bounds the pages of one head's check runs, a hundred runs a page, as
// cireconcile bounds its own reads of the same listing. A next link past it fails the read.
const ciCheckRunPages = 100

// ciResultRole is the role a derived result names: the producer, never a role that recorded it.
const ciResultRole = "ci"

// ciResultActorKind is the kind of actor a derived result names, whose id is the slug of the
// GitHub App that created the run.
const ciResultActorKind = "github_app"

// ciResultIDPrefix is what a derived result's id begins with, before the check run's own id, so
// no derived id can be read as a stored row's uuid.
const ciResultIDPrefix = "ci-run:"

// ciObservedOutputRunes is how much of the run's output title and summary, taken together, a
// derived result's observed text carries: the bound of the CI evidence contract's record
// (cievidence.OutputRunes), so the record holds what the results read shows.
const ciObservedOutputRunes = cievidence.OutputRunes

// ciUnreadDetailRunes is how long the detail of a check whose runs GitHub could not be read for
// is, at most: the bound ciObservedOutputRunes puts on a run's output.
const ciUnreadDetailRunes = ciObservedOutputRunes

// The cases that name why a check CI proves holds no derived result, beside the conclusions GitHub
// writes. A conclusion decides by its class (delivery.ProofOfCheckRun): a pass or a fail derives a
// result, and every other conclusion is its own case, which proves nothing.
const (
	ciCaseNotCompleted = delivery.CICaseNotCompleted
	ciCaseAbsent       = "absent"
	ciCaseNoHead       = "no_head"
	ciCaseUnreadable   = "github_unreadable"
	// ciCaseJobRecorded is a run that passed or failed at a head where the check's CI job
	// recorded a result of its own for the check: no_result, since the run's conclusion is the
	// whole job's.
	ciCaseJobRecorded = "job_recorded"
	// ciCaseNotDerivedAt is the no_result answer when a named commit does not match any of
	// the heads read for the check. A run at another head is no answer at that commit.
	ciCaseNotDerivedAt = "not_derived_at"
	// ciCaseReadFailed means a Dispatch read failed before it could read the check run.
	// If Dispatch cannot order the merges (issueCIHeads or comparison.unordered), in the
	// repository the check names in `ci_repo` where it names one, it reads no head because it
	// cannot tell which pull request in scope merged last.
	ciCaseReadFailed = model.ReasonReadFailed
	// ciCaseSnapshotUndecided is a run the window's snapshot, the gate's evidence, holds no
	// conclusion for, or cannot stand in for (ciSnapshotReads): unread, so no pass stands at its
	// commit, but for passStandsReasonSnapshotUndecided, which the gate does not take for a failed
	// read.
	ciCaseSnapshotUndecided = passStandsReasonSnapshotUndecided
)

// ciRunCompleted is the status of a check run that has concluded.
const ciRunCompleted = "completed"

// resultsCaller separates an API route's CI results reads from its other GitHub calls. A caller
// that already has a narrower kind, such as the merge bot, keeps that kind.
const resultsCaller = "results"

// ciOKEvidenceEndText is contracts.CIOKEvidenceEnd, from which a ci-ok run proves no check, as the
// route descriptions write it: 2026-12-19T02:00:00Z.
var ciOKEvidenceEndText = contracts.CIOKEvidenceEnd.Format(time.RFC3339)

// ciRun is one GitHub check run, with the fields a derived result is made of. startedAt is when
// the run started, GitHub's started_at (a check run carries no created_at), zero where the read
// holds none; the check states settler takes it from the listener's record (cistore's
// Check.StartedAt), and where a record holds none, the time of the run's last observation
// (recordedStart).
type ciRun struct {
	id          int64
	name        string
	status      string
	conclusion  string
	startedAt   time.Time
	completedAt time.Time
	htmlURL     string
	title       string
	summary     string
	appSlug     string
}

// deriveCIResults reads each check CI proves (validCICheck). Without a named commit, on an
// issue whose checks name branches, it reads the check's subjects, and skips a check that is not
// yet due. Otherwise it reads the issue-wide heads of the check's scope (ciHeadSetsOf), including,
// with a named commit, any at that commit. A check that names a repository in `ci_repo` is read
// at the heads of the issue's pull requests in that repository alone, compared without case
// (R3): a head of another repository is no head of the check, and no check run is read there for
// it. Its comparison reads the same scope from the check's `ci_repo` (ciRepoScope), so the heads
// a check is read at are the heads its comparison names. Checks share one GitHub read
// per repository and commit, and all those reads share one deadline. A failed GitHub read makes
// that head unread, while a failed Dispatch database read returns an error. With snapshot, the
// gate's evidence of the asked pull request, it reads no check run: it selects the same heads,
// and answers each from the snapshot (ciSnapshotReads). The count it answers is the number of
// heads it selected, each of which a read without snapshot lists once.
//
// ciAt selects the top-level CI answer. Where Dispatch cannot order the merged heads in
// scope, the check has no CI head and answers unread for read_failed. Where its scope holds no
// head, its ci is the case no_head, and that of a check naming a repository names it as its repo.
// A pass or fail at a head adds a derived result to the check's results, newest first. The
// returned reads are keyed by block ID, then repository and commit, so each subject gets its
// own read and a pass in one repository cannot hide a fail at the same commit in another.
func (s *server) deriveCIResults(ctx context.Context, reader *comparisonReader, issueKey string, checks []displaymodel.CheckBlock, snapshot *ciSnapshotEvidence) (map[string]map[ciHeadKey]*model.CheckCI, int, error) {
	if githubrate.CallerOf(ctx) == GitHubCaller {
		ctx = githubrate.WithCaller(ctx, resultsCaller)
	}
	var proved []provedCI
	for index := range checks {
		if validCICheck(checks[index]) {
			attributes := docs.CheckAttributesOfBlock(checks[index])
			proved = append(proved, provedCI{check: &checks[index], name: attributes.CICheck, repo: attributes.CIRepo, scope: ciRepoScopeOf(attributes.CIRepo)})
		}
	}
	if len(proved) == 0 {
		return nil, 0, nil
	}
	// A non-nil set marks an issue whose checks name branches, even if no stored entry is valid.
	if reader.at != noCommitNamed || reader.partBranches[issueKey] == nil {
		sets, err := s.ciHeadSetsOf(ctx, issueKey, reader, proved)
		if err != nil {
			return nil, 0, err
		}
		for i := range proved {
			set := sets[proved[i].scope]
			proved[i].heads, proved[i].unordered = set.heads, !set.ordered
		}
	} else {
		// A later check can refresh a merge and invalidate earlier comparisons.
		for {
			generation := reader.fills.generation
			for i := range proved {
				p := &proved[i]
				compared := reader.comparedWith(ctx, *p.check)
				if compared.headReadErr != nil {
					return nil, 0, compared.headReadErr
				}
				p.reason, p.unordered = compared.reason, compared.unordered
				p.heads = ciHeadsOf(compared.subjects)
			}
			if generation == reader.fills.generation {
				break
			}
		}
	}
	var heads []delivery.NewestHead
	headIndex := make(map[ciHeadKey]int)
	names := make(map[string]struct{})
	ordinaryHeads := make(map[ciHeadKey]bool)
	var bridgeSubjects map[ciHeadKey]checkStateHead
	var bridgeReads map[ciHeadKey]headCIRecords
	active := slices.DeleteFunc(proved, func(p provedCI) bool { return p.reason == model.ReasonNotYetDue })
	if len(active) == 0 {
		return nil, 0, nil
	}
	for _, p := range active {
		if slices.ContainsFunc(p.check.Results, func(result displaymodel.CheckResult) bool { return result.CIAbsent }) {
			var err error
			bridgeSubjects, err = s.bridgeCIHeads(ctx, issueKey, reader)
			if err != nil {
				return nil, 0, err
			}
			bridgeReads = make(map[ciHeadKey]headCIRecords)
			break
		}
	}
	for i := range active {
		p := &active[i]
		if reader.at != noCommitNamed {
			for key, subject := range bridgeSubjects {
				if key.commit == reader.at && (p.scope == "" || p.scope == key.repo) &&
					hasCIAbsenceAt(p.check, key.repo, key.commit) {
					p.heads = withCIHead(p.heads, delivery.NewestHead{Repo: subject.repo, Number: subject.pullRequests[0].number, HeadSHA: key.commit})
				}
			}
			sortCIHeads(p.heads)
		}
		names[p.name] = struct{}{}
		for _, head := range p.heads {
			key := ciHeadKeyOf(head.Repo, head.HeadSHA)
			if _, held := headIndex[key]; !held {
				headIndex[key] = len(heads)
				heads = append(heads, head)
			}
			if !hasCIAbsenceAt(p.check, head.Repo, head.HeadSHA) {
				ordinaryHeads[key] = true
			}
		}
	}
	// Every case below writes a line, and every line names the run, so the rule its words are kept
	// by is read before any of them; an issue holding no check CI proves still reads nothing.
	words, err := s.readLineWords(ctx, s.deps.Store.Pool)
	if err != nil {
		return nil, 0, err
	}
	var reads []ciHeadRead
	switch {
	case snapshot != nil:
		reads = ciSnapshotReads(heads, reader.at, *snapshot, names)
	case len(heads) > 0:
		reads = s.readCIHeads(ctx, heads, names, ordinaryHeads)
	}
	answers := make(map[string]map[ciHeadKey]*model.CheckCI, len(active))
	for _, p := range active {
		if p.unordered {
			detail := fmt.Sprintf("Dispatch holds no time of merge for a merged pull request of %s, so it cannot tell which of them merged last, and read no head.", ciIssueIn(issueKey, p.repo))
			if reader.at == noCommitNamed && len(p.check.Branches) != 0 {
				detail = fmt.Sprintf("Dispatch holds no time of merge for a merged pull request on the check's branches%s, so it cannot tell which merged last, and read no head.", ciInRepo(p.repo))
			}
			p.check.CI = ciUnconcluded(*p.check, p.name, nil, model.CIStateUnread, ciCaseReadFailed, detail, words)
			continue
		}
		if len(p.heads) == 0 {
			detail := fmt.Sprintf("Dispatch holds no open or merged pull request head of %s.", ciIssueIn(issueKey, p.repo))
			if p.reason == model.ReasonNoPullRequestOnBranches {
				detail = fmt.Sprintf("Dispatch holds no open or merged pull request on the check's branches%s.", ciInRepo(p.repo))
			}
			p.check.CI = ciUnconcluded(*p.check, p.name, nil, model.CIStateNoResult, ciCaseNoHead,
				detail, words)
			p.check.CI.Repo = p.repo
			continue
		}
		atHead := make(map[ciHeadKey]*model.CheckCI, len(p.heads))
		for _, head := range p.heads {
			key := ciHeadKeyOf(head.Repo, head.HeadSHA)
			read := reads[headIndex[key]]
			if read.skipped {
				continue
			}
			if subject, found := bridgeSubjects[key]; found && hasCIAbsenceAt(p.check, head.Repo, head.HeadSHA) &&
				(snapshot == nil || (snapshot.checks.Head == head.HeadSHA && strings.EqualFold(snapshot.repo, head.Repo))) {
				bucket, held := bridgeReads[key]
				if !held {
					readContext, cancel := s.ciReadBound(ctx)
					bucket = readHeadCIRecords(readContext, s.deps.CIRecords, subject)
					cancel()
					bridgeReads[key] = bucket
				}
				answer, counts := bridgeCIAnswer(bucket, *p.check, p.name, head, subject.keepExpired, words)
				if counts && snapshot != nil {
					// The gate can veto on a newer positive observation. Its name-only
					// view cannot establish absence or distinguish skipped from neutral.
					checks := snapshot.checks
					if slices.Contains(checks.Running, p.name) || slices.Contains(checks.Failed, p.name) ||
						slices.Contains(checks.Successful, p.name) || slices.Contains(checks.Statuses, p.name) {
						answer = bridgeUnread(*p.check, p.name, head, "The merge window reports the named job or status, but the verified listener record does not.", words)
						counts = false
					}
				}
				atHead[key] = answer.ci
				if !counts && answer.result != nil {
					p.check.Results = append(p.check.Results, *answer.result)
				}
				continue
			}
			switch detail, unread := read.unread[p.name]; {
			case hasCIAbsenceAt(p.check, head.Repo, head.HeadSHA):
				atHead[key] = ciUnconcluded(*p.check, p.name, &head, model.CIStateUnread, ciCaseSnapshotUndecided,
					"Dispatch has no verified listener record for this head in the requested read.", words)
			case read.err != nil:
				atHead[key] = ciUnconcluded(*p.check, p.name, &head, model.CIStateUnread, ciCaseUnreadable,
					ciUnreadDetail(head, read.err), words)
			case unread:
				atHead[key] = ciUnconcluded(*p.check, p.name, &head, model.CIStateUnread, ciCaseSnapshotUndecided, detail, words)
			default:
				answer, result := ciAnswerOf(*p.check, p.name, head, read.runs[p.name], false, words)
				atHead[key] = answer
				if result != nil {
					p.check.Results = append(p.check.Results, *result)
				}
			}
		}
		for i := range p.check.Results {
			result := &p.check.Results[i]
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
		p.check.Results = newestResultsFirst(p.check.Results)
		p.check.CI = ciAt(*p.check, p.name, reader.at, p.heads, atHead, words)
		answers[p.check.BlockID] = atHead
	}
	return answers, len(heads), nil
}

// bridgeCIHeads groups all pull requests that the listener records at one head. A named read
// can still ask about a former head of an open pull request, not an arbitrary commit.
func (s *server) bridgeCIHeads(ctx context.Context, issue string, reader *comparisonReader) (map[ciHeadKey]checkStateHead, error) {
	attributed, err := reader.attributedHeads(ctx, issue)
	if err != nil {
		return nil, err
	}
	subjects, err := (&checkStatesSettler{pool: s.deps.Store.Pool}).subjectsOf(ctx, attributed)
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

// ciIssueIn is how a `ci` detail names the pull requests whose heads a check is read at: the
// issue's, and those of the issue in repo where the check names one in `ci_repo`.
func ciIssueIn(issueKey, repo string) string {
	return issueKey + ciInRepo(repo)
}

// ciInRepo is the words a `ci` detail adds to name the repository a check names in `ci_repo`,
// and none where it names none.
func ciInRepo(repo string) string {
	if repo == "" {
		return ""
	}
	return " in " + repo
}

// ciAt selects the top-level CI answer from a check's non-empty list of its own heads and their
// reads. With no named commit it returns the first head's read. Otherwise it returns the first
// matching head's read, or not_derived_at with the named commit and a list of the heads read and
// no other.
func ciAt(check displaymodel.CheckBlock, name, at string, heads []delivery.NewestHead, atHead map[ciHeadKey]*model.CheckCI, words lineWords) *model.CheckCI {
	if at == noCommitNamed {
		return atHead[ciHeadKeyOf(heads[0].Repo, heads[0].HeadSHA)]
	}
	for _, head := range heads {
		if head.HeadSHA == at {
			return atHead[ciHeadKeyOf(head.Repo, head.HeadSHA)]
		}
	}
	derivedAt := make([]string, len(heads))
	for index, head := range heads {
		derivedAt[index] = fmt.Sprintf("at %s, the head of %s#%d", head.HeadSHA, head.Repo, head.Number)
	}
	ci := ciUnconcluded(check, name, nil, model.CIStateNoResult, ciCaseNotDerivedAt,
		fmt.Sprintf("Dispatch holds no result of this check at %s, since it derives the check only %s.", at, joinAnd(derivedAt)), words)
	ci.Commit = at
	return ci
}

// ciHeadKey is one head a check CI proves is read at: the repository of its pull request, where
// its check runs are read, and its commit. Two repositories may hold one commit, each with runs of
// its own there, so every step of the read keys a head by both (deriveCIResults, ciHeadsOf,
// eachSubjectStands), never by the commit alone.
type ciHeadKey struct {
	repo   string
	commit string
}

// ciHeadKeyOf is the one key constructor for inserting and looking up a repository's head.
func ciHeadKeyOf(repo, commit string) ciHeadKey {
	return ciHeadKey{repo: strings.ToLower(repo), commit: commit}
}

// ciHeadsOf deduplicates subjects by repository and commit and sorts them by descending
// pull request number. The first head supplies the check's CI line.
func ciHeadsOf(subjects []headSubject) []delivery.NewestHead {
	heads := make([]delivery.NewestHead, 0, len(subjects))
	for _, subject := range subjects {
		heads = withCIHead(heads, delivery.NewestHead{Repo: subject.repo, Number: *subject.basis.PullRequest, HeadSHA: subject.basis.Commit})
	}
	sortCIHeads(heads)
	return heads
}

func sortCIHeads(heads []delivery.NewestHead) {
	slices.SortStableFunc(heads, func(a, b delivery.NewestHead) int { return b.Number - a.Number })
}

// ciHeadSet is the heads the checks CI proves of one scope are read at (issueCIHeads), and
// ordered false where Dispatch cannot tell which merged pull request merged last and read no head.
type ciHeadSet struct {
	heads   []delivery.NewestHead
	ordered bool
}

// ciHeadSetsOf is the heads each scope of proved is read at, by the scope (ciRepoScopeOf): "" for
// the checks that name no repository in `ci_repo`, whose heads are of every repository (R4), and
// the repository, lower-cased, for the checks that name one, whose heads are of
// that repository alone (R3). Each scope's heads are read once (issueCIHeads), at a generation of
// the read's fill its own read ended at. A refresh one scope's fill makes can move another
// scope's rows, so where a later scope's read ended at another generation than an earlier one's,
// every scope is read again, as comparedWith reads the bases again: the heads each check is read
// at are then the heads its comparison names. Each row is refreshed once a read (refreshMerge),
// so the reads settle.
func (s *server) ciHeadSetsOf(ctx context.Context, issueKey string, reader *comparisonReader, proved []provedCI) (map[string]ciHeadSet, error) {
	for {
		sets := map[string]ciHeadSet{}
		var settled uint64
		moved := false
		for _, p := range proved {
			if _, read := sets[p.scope]; read {
				continue
			}
			heads, ordered, err := s.issueCIHeads(ctx, issueKey, p.scope, reader)
			if err != nil {
				return nil, err
			}
			if len(sets) > 0 && reader.fills.generation != settled {
				moved = true
			}
			settled = reader.fills.generation
			sets[p.scope] = ciHeadSet{heads: heads, ordered: ordered}
		}
		if !moved {
			return sets, nil
		}
	}
}

// issueCIHeads selects issue-wide heads without applying a check's branches, of the issue's pull
// requests in the repository scope names (repositoryHeads), where scope is a check's
// (ciRepoScopeOf), and of every repository where it is "". Each decision it makes is made within
// those rows alone. It selects every open head there, highest pull request number first. If none
// is open there, it selects the final head of the pull request that merged last there: in every
// repository the one head delivery.NewestPullRequestHead answers, and in one the head of the
// lowest MergeRank among its rows. If it cannot order the merges, it returns no heads and false.
//
// For ?at= it also selects the named commit wherever it heads an open or merged pull
// request among those rows, including linked pull requests. A repository and commit already
// selected needs no second read. A commit that heads no open or merged pull request there adds
// no head, so ciAt answers it not_derived_at: the head of a pull request in another repository
// than the one scope names is no head of the check.
func (s *server) issueCIHeads(ctx context.Context, issueKey, scope string, reader *comparisonReader) ([]delivery.NewestHead, bool, error) {
	for {
		generation := reader.fills.generation
		attributed, err := reader.attributedHeads(ctx, issueKey)
		if err != nil {
			return nil, false, err
		}
		if scope != "" {
			attributed = repositoryHeads(attributed, scope)
		}
		var heads []delivery.NewestHead
		for _, head := range attributed {
			if head.Open {
				heads = withCIHead(heads, delivery.NewestHead{Repo: head.Repo, Number: head.Number, HeadSHA: head.HeadSHA})
			}
		}
		if len(heads) > 0 {
			sortCIHeads(heads)
			return withNamedCommitHeads(heads, attributed, reader.at), true, nil
		}
		ordered := reader.mergedInOrder(ctx, attributed)
		if generation != reader.fills.generation {
			continue
		}
		if !ordered {
			return nil, false, nil
		}
		if scope != "" {
			if newest := newestMergedHead(attributed); newest >= 0 {
				head := attributed[newest]
				heads = append(heads, delivery.NewestHead{Repo: head.Repo, Number: head.Number, HeadSHA: head.HeadSHA})
			}
			return withNamedCommitHeads(heads, attributed, reader.at), true, nil
		}
		head, found, err := delivery.NewestPullRequestHead(ctx, s.deps.Store.Pool, issueKey, reader.answers)
		if err != nil {
			return nil, true, err
		}
		if found {
			heads = append(heads, head)
		}
		return withNamedCommitHeads(heads, attributed, reader.at), true, nil
	}
}

// withNamedCommitHeads is heads followed by each of attributed whose commit is at, the commit a
// reader named, unless heads holds its repository and commit already (withCIHead), and heads
// alone where at is noCommitNamed.
func withNamedCommitHeads(heads []delivery.NewestHead, attributed []delivery.AttributedHead, at string) []delivery.NewestHead {
	if at == noCommitNamed {
		return heads
	}
	for _, head := range attributed {
		if head.HeadSHA == at {
			heads = withCIHead(heads, delivery.NewestHead{Repo: head.Repo, Number: head.Number, HeadSHA: head.HeadSHA})
		}
	}
	return heads
}

// withCIHead is heads with head after them, read in the repository of its own row, unless one of
// them is of that repository and commit already: two repositories at one commit are two heads,
// each read there (ciHeadKey).
func withCIHead(heads []delivery.NewestHead, head delivery.NewestHead) []delivery.NewestHead {
	key := ciHeadKeyOf(head.Repo, head.HeadSHA)
	if slices.ContainsFunc(heads, func(held delivery.NewestHead) bool { return ciHeadKeyOf(held.Repo, held.HeadSHA) == key }) {
		return heads
	}
	return append(heads, head)
}

// ciHeadRead is the answer for the check runs at one head: GitHub's, the run of each name or the
// error that made the read fail (readCIHeads), or the window snapshot's (ciSnapshotReads). A
// skipped head is one the snapshot answers nothing at, since it is not at the named commit and
// the gate never reads it; unread holds, by run name, each run the snapshot cannot answer, with
// the detail that says why.
type ciHeadRead struct {
	runs    map[string]*ciRun
	err     error
	skipped bool
	unread  map[string]string
}

// readCIHeads reads the check runs of each head (readCIRuns), at most ciHeadReadConcurrency at one
// time, all under one ciReadDeadline: a head whose read did not end by then answers its error,
// and every other head keeps its own answer. Each answer is at the index of its head.
func (s *server) readCIHeads(ctx context.Context, heads []delivery.NewestHead, names map[string]struct{}, ordinaryHeads map[ciHeadKey]bool) []ciHeadRead {
	ctx, cancel := s.ciReadBound(ctx)
	defer cancel()
	reads := make([]ciHeadRead, len(heads))
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(ciHeadReadConcurrency)
	for index, head := range heads {
		if !ordinaryHeads[ciHeadKeyOf(head.Repo, head.HeadSHA)] {
			continue
		}
		group.Go(func() error {
			reads[index] = s.readCIRuns(groupCtx, head, names)
			return nil
		})
	}
	_ = group.Wait()
	return reads
}

// ciSnapshotEvidence is what the merge bot gate's read at a head answers each check CI proves
// from: the window snapshot's checks of the asked pull request (mergebot.SnapshotChecks), in repo,
// that pull request's repository. The bot asks only after its readiness rule judged those lists
// at that head, so the gate judges the view the bot just judged, and lists no check run.
type ciSnapshotEvidence struct {
	repo   string
	checks mergebot.SnapshotChecks
}

// ciSnapshotReads answers each of heads, in order, from evidence, for the runs names holds, and
// reads no GitHub. A head at another commit than at is skipped: the gate reads the pass of a check
// at the named commit alone (namedCommitStands). The head at at in evidence's repository, where
// evidence is of that head, answers from evidence (ciSnapshotRead). Any other head at at is in
// another repository, or evidence is of another head, and the snapshot holds no view of it, so
// each of its runs is unread, which fails the check at the gate: a run there may have failed.
// Repositories compare without case, as heads do (issueCIHeads).
func ciSnapshotReads(heads []delivery.NewestHead, at string, evidence ciSnapshotEvidence, names map[string]struct{}) []ciHeadRead {
	reads := make([]ciHeadRead, len(heads))
	for index, head := range heads {
		switch {
		case head.HeadSHA != at:
			reads[index] = ciHeadRead{skipped: true}
		case !strings.EqualFold(head.Repo, evidence.repo), evidence.checks.Head != at:
			detail := fmt.Sprintf("Dispatch's merge window judged no view of %s at %s.", head.Repo, head.HeadSHA)
			unread := make(map[string]string, len(names))
			for name := range names {
				unread[name] = detail
			}
			reads[index] = ciHeadRead{unread: unread}
		default:
			reads[index] = ciSnapshotRead(head, evidence.checks, names)
		}
	}
	return reads
}

// ciSnapshotRead is the answer at head for each run of names from checks, the window's view there.
// A name a commit status shares is unread: the view merges a status with the check run of its name
// (mergewindow.PullRequest), and a check CI proves reads check runs alone. Then a failed name is a
// run that concluded failure, a running one a run that has not concluded, and a strictly
// successful one a run that concluded success. A name the view holds in none of its lists, as a
// neutral or skipped run, or no run at all, is unread: the view holds no conclusion that decides
// it, so the gate fails it, as it fails a run that proves nothing. Its runs have no id, so the
// result derived from one has the id ci-run:0 (ciAnswerOf): derivedAtAnotherHead compares it with
// its answer's Result and pass_stands names it, and the gate's answer reads neither.
func ciSnapshotRead(head delivery.NewestHead, checks mergebot.SnapshotChecks, names map[string]struct{}) ciHeadRead {
	read := ciHeadRead{runs: map[string]*ciRun{}, unread: map[string]string{}}
	view := fmt.Sprintf("The merge window's view of %s at %s", head.Repo, head.HeadSHA)
	for name := range names {
		switch {
		case slices.Contains(checks.Statuses, name):
			read.unread[name] = view + " holds a commit status named " + name + "; a check CI proves reads check runs alone."
		case slices.Contains(checks.Failed, name):
			read.runs[name] = &ciRun{name: name, status: ciRunCompleted, conclusion: "failure"}
		case slices.Contains(checks.Running, name):
			read.runs[name] = &ciRun{name: name, status: "in_progress"}
		case slices.Contains(checks.Successful, name):
			read.runs[name] = &ciRun{name: name, status: ciRunCompleted, conclusion: "success"}
		default:
			read.unread[name] = view + " holds no check run named " + name + " that passed, failed or is running."
		}
	}
	return read
}

// newestResultsFirst orders results as the read of the stored ones does (loadCheckResults), by
// newerResultFirst.
func newestResultsFirst(results []displaymodel.CheckResult) []displaymodel.CheckResult {
	slices.SortStableFunc(results, newerResultFirst)
	return results
}

// newerResultFirst is the one order of a check's results, the order the results read lists them
// in: newest first by CreatedAt, the higher ID first between two of one time. It is below zero
// where a comes before b, so a was recorded after b. Every choice of "the newest" result among
// several reads it (newestResultsFirst, subjectState), so the list and the results that decide a
// state never disagree on which result is newer.
func newerResultFirst(a, b displaymodel.CheckResult) int {
	if order := b.CreatedAt.Compare(a.CreatedAt); order != 0 {
		return order
	}
	return strings.Compare(b.ID, a.ID)
}

// provedCI is a check CI proves, name, the run its `ci_check` names, and repo, the repository its
// `ci_repo` names or "" where it names none, each as the rules read it, trimmed
// (docs.CheckAttributesOfBlock): the block as served keeps `ci_check` and `ci_repo` as written.
// scope is repo's scope (ciRepoScopeOf), the key of the heads it is read at; repo, as the check
// writes it, is what its `ci` names. heads are the heads the read selected for it, reason the
// reason its comparison gave where its comparison selected them, and unordered whether Dispatch
// could not order the merges of its scope and so selected none.
type provedCI struct {
	check     *displaymodel.CheckBlock
	name      string
	repo      string
	scope     string
	heads     []delivery.NewestHead
	reason    string
	unordered bool
}

// ciRepoScope is a check's repository applicability, independent of CI derivation.
// Invalid nonempty scope stays nonempty, so it never falls back to every repository.
func ciRepoScope(check displaymodel.CheckBlock) string {
	return ciRepoScopeOf(strings.TrimSpace(check.CIRepo))
}

// ciRepoScopeOf is the scope a `ci_repo`, trimmed as the rules read it, names: the repository in
// the form Dispatch stores one it reads (refs.ParseExternalRepo: lower-cased, one trailing `.git`
// trimmed off the name, as GitHub strips it and as the rules take it, refs.SplitGitHubRepo), since
// rows are compared with it without case (repositoryHeads); and "" where it names none. A value
// refs.ParseExternalRepo refuses, such as one with a second `/`, whitespace inside or a `#` in its
// name, breaks the repository rule of `ci_repo`, and reaches here all the same: validCICheck holds
// a check CI proves to the rules of `ci_check` alone, and a write from the browser keeps such a
// `ci_repo` until settlement deletes it. It keeps its trimmed form, lower-cased, so it names no
// stored row and the check reads no head (ciCaseNoHead). It never scopes to "", which is every
// repository (R4). Every key of a scope's heads and comparison is made here, so a check is read at
// the heads its comparison names.
func ciRepoScopeOf(repo string) string {
	if repo == "" {
		return ""
	}
	if parsed, ok := refs.ParseExternalRepo(repo); ok {
		repo = parsed
	}
	return strings.ToLower(repo)
}

// readCIRuns reads every page of the check runs of head's commit, in head's own repository,
// under one ciReadDeadline, and answers one run of each name in names (ciRunReplaces): the run of
// the highest id, since GitHub keeps every attempt of a run and the newest decides
// (classify.mergeAttemptSets in the daemon keeps one name's run the same way), except that a run
// of ci-ok's from contracts.CIOKEvidenceEnd on never takes the place of one from before it. A row
// whose repository is no name GitHub allows
// (refs.SplitGitHubRepo) is the error before any GitHub call: an earlier release could key a row
// by `acme/..`, the name a repository rename stored before the routes held names to that rule
// gave it, and its halves would go into the paths as they are. A deployment holding no App key, a
// token GitHub would not mint, an HTTP error, a rate limit and the deadline are each the error,
// worded as GitHub answered it. The token never reaches it: it is sent in a header, and no answer
// names it.
func (s *server) readCIRuns(ctx context.Context, head delivery.NewestHead, names map[string]struct{}) ciHeadRead {
	owner, repo, err := refs.SplitGitHubRepo(head.Repo)
	if err != nil {
		return ciHeadRead{err: fmt.Errorf("the pull request row's %w", err)}
	}
	ctx, cancel := s.ciReadBound(ctx)
	defer cancel()
	read := s.readCIRunPages(ctx, owner, repo, head.HeadSHA, names)
	if read.err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		read.err = fmt.Errorf("no answer within %s: %w", ciReadDeadline, read.err)
	}
	return read
}

func (s *server) readCIRunPages(ctx context.Context, owner, repo, sha string, names map[string]struct{}) ciHeadRead {
	token, err := s.deps.GitHub.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return ciHeadRead{err: fmt.Errorf("mint an installation token: %w", err)}
	}
	read := ciHeadRead{runs: make(map[string]*ciRun)}
	err = s.deps.GitHub.ScanCommitCheckRuns(ctx, token, owner, repo, sha, ciCheckRunPages, func(runs []github.CheckRun) {
		for i := range runs {
			run := &runs[i]
			name := run.GetName()
			if _, wanted := names[name]; !wanted {
				continue
			}
			if ciRunReplaces(name, run.GetID(), run.GetStartedAt().Time, read.runs[name]) {
				read.runs[name] = ciRunOf(run)
			}
		}
	})
	if errors.Is(err, githubapp.PageLimitError(ciCheckRunPages)) {
		err = fmt.Errorf("the check runs did not end within %d pages", ciCheckRunPages)
	}
	read.err = err
	return read
}

// ciRunReplaces reports whether the run of id named name that started at started takes the place of
// held, nil for none, the run of that name kept at one head so far, as the run that decides a
// check: the one of the higher id, since GitHub keeps every attempt of a run and the newest
// decides; but a run of ci-ok's that proves nothing (ciOKRunProvesNothing) never takes the place of
// one that can, and one that can always takes the place of one that cannot. So the newest run of
// ci-ok's that started before contracts.CIOKEvidenceEnd decides, whatever later run of the name the
// head holds, such as the plain ci-ok a pull request's run posts at a head it tested before; with
// none, a later run decides and derives no result. The check states settler keeps the same run
// from the listener's record (checkStatesCIAt).
func ciRunReplaces(name string, id int64, started time.Time, held *ciRun) bool {
	if held == nil {
		return true
	}
	if proves, heldProves := !ciOKRunProvesNothing(name, started), !ciOKRunProvesNothing(held.name, held.startedAt); proves != heldProves {
		return proves
	}
	return id > held.id
}

// ciUnreadDetail is the detail of a check whose runs at head GitHub could not be read for, err
// the read's error, worded by gitHubErrorText: where GitHub refused or rate-limited the read, the
// error's text ends with GitHub's body as githubapp.ShownBody shows it, its first 512 characters
// of a page of check runs that may take 16 MiB, and that gives way to GitHub's `message`, read
// from the whole body, so the status stays. The sentence is then cut to ciUnreadDetailRunes.
func ciUnreadDetail(head delivery.NewestHead, err error) string {
	return text.HeadRunes(fmt.Sprintf("GitHub could not be read for the check runs of %s at %s: %s.",
		head.Repo, head.HeadSHA, gitHubErrorText(err, false)), ciUnreadDetailRunes)
}

// gitHubErrorText uses GitHub's message from a structured refusal rather than showing its JSON.
// Request refusals can show a bounded gateway page and its size. Check results omit the page.
func gitHubErrorText(err error, keepPage bool) string {
	var refused *githubapp.StatusError
	if errors.As(err, &refused) {
		message := refused.Message()
		if keepPage && message == "" && !json.Valid([]byte(refused.Body)) {
			return err.Error()
		}
		return withGitHubMessage(err.Error(), githubapp.ShownBody(refused.Body), message)
	}
	if limited, ok := githubapp.AsRateLimit(err); ok {
		return withGitHubMessage(err.Error(), githubapp.ShownBody(limited.Body), limited.Message())
	}
	return err.Error()
}

// gitHubReason is err's text as a refusal sentence carries it: gitHubErrorText, cut to its first
// gitHubReasonBytes at a whole character (text.HeadBytes) where it is longer, saying so. The cut
// is the one bound of every 502 GITHUB_UNREADABLE that names GitHub's error (linkedReadRefusal,
// getAppInstallation) on the whole reason: an error GitHub answered with a page that is no JSON
// carries the page as githubapp.ShownBody shows it, its first 512 characters, which may take
// 2,048 bytes, and its size, after the request's own text, and an error of any other package
// carries whatever text it holds.
func gitHubReason(err error) string {
	reason := gitHubErrorText(err, true)
	head, cut := text.HeadBytes(reason, gitHubReasonBytes)
	if !cut {
		return reason
	}
	return fmt.Sprintf("%s… (GitHub's error, cut to its first %d of %d bytes)", head, len(head), len(reason))
}

// gitHubReasonBytes is the most bytes of GitHub's error gitHubReason keeps, about a kilobyte:
// room for the status and a message as GitHub writes one, while the refusal stays a sentence a
// caller prints whole.
const gitHubReasonBytes = 1024

// withGitHubMessage is reason, an error's text, with body, which ends it after ": ", replaced by
// ": " and message, or by nothing where message is "". A text that does not end so is kept.
func withGitHubMessage(reason, body, message string) string {
	kept, ends := strings.CutSuffix(reason, body)
	if !ends {
		return reason
	}
	if kept, ends = strings.CutSuffix(kept, ": "); !ends {
		return reason
	}
	if message == "" {
		return kept
	}
	return kept + ": " + message
}

// ciRunOf keeps the parts of a typed GitHub check run a result uses. An
// unfinished run may have no conclusion or completion time.
func ciRunOf(object *github.CheckRun) *ciRun {
	return &ciRun{
		id: object.GetID(), name: object.GetName(), status: object.GetStatus(),
		conclusion: object.GetConclusion(), htmlURL: object.GetHTMLURL(),
		startedAt:   object.GetStartedAt().Time,
		completedAt: object.GetCompletedAt().Time,
		title:       object.Output.GetTitle(), summary: object.Output.GetSummary(),
		appSlug: object.App.GetSlug(),
	}
}

// ciAnswerOf decides one check CI proves from run, the run named name at head, nil where head
// carries none: the `ci` member, which names head and, for a pass or a fail, the id of the result
// derived from run, and that derived result, nil for every other case. A run of ci-ok's that
// proves nothing (ciOKProvesNothing) is the case absent, as no run is, whatever its status and
// conclusion. recorded says that the
// check's CI job recorded a result of its own for the check at head: a run that passed or failed
// there is then the case job_recorded and derives nothing, since its conclusion is the whole
// job's. words controls how the pull-request body line displays the run's name and the check's
// words.
func ciAnswerOf(check displaymodel.CheckBlock, name string, head delivery.NewestHead, run *ciRun, recorded bool, words lineWords) (*model.CheckCI, *displaymodel.CheckResult) {
	at := fmt.Sprintf("%s, the head of %s#%d", head.HeadSHA, head.Repo, head.Number)
	switch {
	case run == nil:
		return ciUnconcluded(check, name, &head, model.CIStateNoResult, ciCaseAbsent,
			fmt.Sprintf("No CI run named %s is on %s.", name, at), words), nil
	case ciOKProvesNothing(head.Repo, run):
		detail := fmt.Sprintf("CI run %s at %s can pass without testing this check.", run.name, at)
		if run.name != "ci" {
			detail = ciOKProvesNothingDetail(run, at)
		}
		return ciUnconcluded(check, name, &head, model.CIStateNoResult, ciCaseAbsent, detail, words), nil
	case run.status != ciRunCompleted:
		return ciUnconcluded(check, name, &head, model.CIStateNoResult, ciCaseNotCompleted,
			fmt.Sprintf("CI run %s is %s at %s, and has not concluded.", run.name, run.status, at), words), nil
	}
	proof := delivery.ProofOfCheckRun(run.conclusion)
	switch {
	case proof.Case == ciCaseNotCompleted:
		return ciUnconcluded(check, name, &head, model.CIStateNoResult, ciCaseNotCompleted,
			fmt.Sprintf("CI run %s completed at %s with the conclusion %q, which is none yet.", run.name, at, run.conclusion), words), nil
	case proof.Verdict == "":
		return ciUnconcluded(check, name, &head, model.CIStateNoResult, proof.Case,
			fmt.Sprintf("CI run %s concluded %s at %s, which proves nothing.", run.name, run.conclusion, at), words), nil
	}
	if recorded {
		return ciUnconcluded(check, name, &head, model.CIStateNoResult, ciCaseJobRecorded,
			fmt.Sprintf("CI run %s concluded %s at %s, and its job recorded its own result of %s there: the conclusion of the whole job decides no check its job records.",
				run.name, run.conclusion, at, check.BlockID), words), nil
	}
	verdict := proof.Verdict
	result := displaymodel.CheckResult{
		ID:       ciResultIDPrefix + strconv.FormatInt(run.id, 10),
		IssueKey: check.IssueKey, CheckIssueKey: check.IssueKey,
		CheckArtifactID: check.ArtifactID, CheckBlockID: check.BlockID,
		CheckVersion: check.Version, CheckSHA256: check.SHA256,
		Role: ciResultRole, Surface: check.Surface, Run: run.name, Observed: ciObserved(*run),
		CommitSHA: head.HeadSHA, NegativeControl: check.NegativeControl, Verdict: verdict,
		Screenshots: []string{}, Actor: model.Actor{Kind: ciResultActorKind, ID: run.appSlug},
		CreatedAt: run.completedAt,
	}
	answer := &model.CheckCI{
		Run: run.name, State: verdict, Case: run.conclusion,
		Detail: fmt.Sprintf("CI run %s concluded %s at %s.", run.name, run.conclusion, at),
		Line:   ciVerdictLine(check, name, verdict, head.HeadSHA, words),
		Commit: head.HeadSHA, Repo: head.Repo, Result: result.ID,
	}
	// Keep the repository that actually produced this result, including on a named read
	// whose comparison has no head subjects. Reuse the CI answer's retained name.
	result.CommitRepo = &answer.Repo
	return answer, &result
}

func ciOKProvesNothing(repo string, run *ciRun) bool {
	return contracts.IsLegionCI(repo, run.name) || ciOKRunProvesNothing(run.name, run.startedAt)
}

func ciOKRunProvesNothing(name string, started time.Time) bool {
	return contracts.NamesCIOK(name) && !contracts.CIOKRunProves(started)
}

// ciOKProvesNothingDetail is the detail of a run of ci-ok's at at that proves nothing
// (ciOKProvesNothing).
func ciOKProvesNothingDetail(run *ciRun, at string) string {
	if run.startedAt.IsZero() {
		return fmt.Sprintf("CI run %s at %s holds no start, so nothing shows it started before %s, from when ci-ok proves no check: a check names the job or the test target that proves it, and ci-ok, which judges every job of its run, names neither.",
			run.name, at, ciOKEvidenceEndText)
	}
	return fmt.Sprintf("CI run %s at %s started at %s, at or after %s, from when ci-ok proves no check: a check names the job or the test target that proves it, and ci-ok, which judges every job of its run, names neither.",
		run.name, at, run.startedAt.UTC().Format(time.RFC3339), ciOKEvidenceEndText)
}

// ciUnconcluded is the `ci` member of a check its run, the one named name, did not decide, for
// the case given, at head, nil where Dispatch read no head.
func ciUnconcluded(check displaymodel.CheckBlock, name string, head *delivery.NewestHead, state, ciCase, detail string, words lineWords) *model.CheckCI {
	ci := &model.CheckCI{
		Run: name, State: state, Case: ciCase, Detail: detail,
		Line: fmt.Sprintf("- Check %s (%s): %s has no result (%s)", check.BlockID, check.When, ciRunOfLine(name, words), ciCase),
	}
	if head != nil {
		ci.Commit, ci.Repo = head.HeadSHA, head.Repo
	}
	return ci
}

// ciRunOfLine is the run a check's ci_check names as a pull-request body line names it: `CI run`
// and the name's words joined by single blanks, when the line drops none of them (lineWords.drops).
// The name is text the check's author wrote, so where the line drops any of its words, or the name
// has none, the line says `the CI run the check names` instead. The words left of a name that lost
// some are a run nobody can find (`0)` of `unit_tests (test_x.py, 0)`), and two such runs can read
// the same.
func ciRunOfLine(name string, words lineWords) string {
	fields := strings.Fields(name)
	if len(fields) == 0 {
		return "the CI run the check names"
	}
	for _, word := range fields {
		if words.drops(word) {
			return "the CI run the check names"
		}
	}
	return "CI run " + strings.Join(fields, " ")
}

// ciVerdictLine is the pull-request body line of a derived result: the recorded line's grammar,
// with the run that proved it (ciRunOfLine), where a recorded line names its recorder, and the
// check's own words where a recorded line carries the role's reading, since no role read anything.
// The words go through the same keepThrough and cut path as checkResultLine's reading: each run
// of consecutive dropped words leaves one `…` in its place. They are check.Text, from which
// blockWords already left out every word that writes a URL with a scheme, so such a URL leaves no
// mark here, while a dispatch:// address, which blockWords keeps, does. A check of whose words
// only marks or nothing remain after the cut ends the line at the run, as a check with no words
// does.
func ciVerdictLine(check displaymodel.CheckBlock, name, verdict, sha string, words lineWords) string {
	line := fmt.Sprintf("- Check %s (%s): %s at %s, from %s.", check.BlockID, check.When, verdict, sha, ciRunOfLine(name, words))
	tail := words.cut(words.keepThrough(check.Text, checkResultReadingRunes))
	if tail == "" {
		return line
	}
	return line + " " + tail
}

// ciObserved is what a derived result says was observed, one part a line: the run's conclusion,
// then its output title and summary together cut to ciObservedOutputRunes, then the run's URL. A
// part GitHub left empty is left out.
func ciObserved(run ciRun) string {
	parts := []string{"conclusion: " + run.conclusion}
	output := run.title
	if output != "" && run.summary != "" {
		output += "\n"
	}
	output += run.summary
	if output != "" {
		parts = append(parts, text.HeadRunes(output, ciObservedOutputRunes))
	}
	if run.htmlURL != "" {
		parts = append(parts, run.htmlURL)
	}
	return strings.Join(parts, "\n")
}
