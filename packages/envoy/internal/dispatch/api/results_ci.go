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
	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const ciReadDeadline = 10 * time.Second

func (s *server) ciReadBound(ctx context.Context) (context.Context, context.CancelFunc) {
	if s.ciReadHold != nil {
		return s.ciReadHold(ctx)
	}
	return s.clock().WithTimeout(ctx, ciReadDeadline)
}

const ciHeadReadConcurrency = 8

const ciCheckRunPages = 100

const ciResultRole = "ci"

const ciResultActorKind = "github_app"

const ciResultIDPrefix = "ci-run:"

const ciObservedOutputRunes = cievidence.OutputRunes

const ciUnreadDetailRunes = ciObservedOutputRunes

const (
	ciCaseNotCompleted      = delivery.CICaseNotCompleted
	ciCaseAbsent            = "absent"
	ciCaseNoHead            = "no_head"
	ciCaseUnreadable        = "github_unreadable"
	ciCaseJobRecorded       = "job_recorded"
	ciCaseNotDerivedAt      = "not_derived_at"
	ciCaseReadFailed        = model.ReasonReadFailed
	ciCaseSnapshotUndecided = passStandsReasonSnapshotUndecided
)

const ciRunCompleted = "completed"

// ResultsCaller separates an API route's CI results reads from its other GitHub calls. A caller
// that already has a narrower kind, such as the merge bot, keeps that kind.
const ResultsCaller = "results"

var ciOKEvidenceEndText = contracts.CIOKEvidenceEnd.Format(time.RFC3339)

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

func (s *server) deriveCIResults(ctx context.Context, reader *comparisonReader, issueKey string, checks []displaymodel.CheckBlock, snapshot *ciSnapshotEvidence) (map[string]map[ciHeadKey]*model.CheckCI, int, error) {
	if githubrate.CallerOf(ctx) == GitHubCaller {
		ctx = githubrate.WithCaller(ctx, ResultsCaller)
	}
	var proved []provedCI
	for index := range checks {
		if validCICheck(checks[index], len(checks[index].Results) > 0) {
			attributes := docs.CheckAttributesOfBlock(checks[index])
			proved = append(proved, provedCI{check: &checks[index], name: attributes.CICheck, repo: attributes.CIRepo, scope: ciRepoScopeOf(attributes.CIRepo)})
		}
	}
	if len(proved) == 0 {
		return nil, 0, nil
	}
	if reader.at != noCommitNamed {
		var sets map[string]ciHeadSet
		var err error
		causes := reader.capture(func() { sets, err = s.ciHeadSetsOf(ctx, issueKey, reader, proved) })
		if err != nil {
			return nil, 0, err
		}
		for i := range proved {
			set := sets[proved[i].scope]
			proved[i].heads, proved[i].unordered, proved[i].causes = set.heads, !set.ordered, causes
		}
	} else {
		for {
			generation := reader.fills.generation
			for i := range proved {
				p := &proved[i]
				compared := reader.comparedWith(ctx, *p.check)
				if compared.headReadErr != nil {
					return nil, 0, compared.headReadErr
				}
				p.reason, p.unordered, p.causes = compared.reason, compared.unordered, compared.causes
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
	for _, p := range proved {
		names[p.name] = struct{}{}
		for _, head := range p.heads {
			key := ciHeadKeyOf(head.Repo, head.HeadSHA)
			if _, held := headIndex[key]; !held {
				headIndex[key] = len(heads)
				heads = append(heads, head)
			}
		}
	}
	words, err := s.readLineWords(ctx, s.deps.Store.Pool)
	if err != nil {
		return nil, 0, err
	}
	var reads []ciHeadRead
	switch {
	case snapshot != nil:
		reads = ciSnapshotReads(heads, reader.at, *snapshot, names)
	case len(heads) > 0:
		reads = s.readCIHeads(ctx, heads, names)
	}
	answers := make(map[string]map[ciHeadKey]*model.CheckCI, len(proved))
	unproven := reader.unprovenCIHeads(ctx, issueKey)
	for _, p := range proved {
		if p.unordered {
			detail := fmt.Sprintf("Dispatch holds no time of merge for a merged pull request of %s, so it cannot tell which of them merged last, and read no head.", ciIssueIn(issueKey, p.repo))
			if reader.at == noCommitNamed && len(p.check.Branches) != 0 {
				detail = fmt.Sprintf("Dispatch holds no time of merge for a merged pull request on the check's branches%s, so it cannot tell which merged last, and read no head.", ciInRepo(p.repo))
			}
			p.check.CI = ciUnconcluded(*p.check, p.name, nil, model.CIStateUnread, ciCaseReadFailed, detail, words)
			reader.ciCauses[p.check.BlockID] = append(reader.ciCauses[p.check.BlockID], p.causes...)
			continue
		}
		if len(p.heads) == 0 {
			detail := fmt.Sprintf("Dispatch holds no open or merged pull request head of %s.", ciIssueIn(issueKey, p.repo))
			if p.reason == model.ReasonNoPullRequestOnBranches {
				if len(p.check.Branches) == 0 {
					detail = fmt.Sprintf("Dispatch holds no open or merged pull request%s on a branch that no check names.", ciInRepo(p.repo))
				} else {
					detail = fmt.Sprintf("Dispatch holds no open or merged pull request on the check's branches%s.", ciInRepo(p.repo))
				}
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
			unprovenHere, unprovenHead := unproven[key]
			switch detail, unread := read.unread[p.name]; {
			case read.skipped:
				continue
			case unprovenHead:
				atHead[key] = ciUnconcluded(*p.check, p.name, &head, model.CIStateUnread, ciCaseReadFailed,
					fmt.Sprintf("Dispatch could not read the whole history of %s#%d, so it cannot tell whether it is %s's.", head.Repo, head.Number, issueKey), words)
				for _, row := range unprovenHere {
					reader.ciCauses[p.check.BlockID] = append(reader.ciCauses[p.check.BlockID], reader.unprovenCause(row.RowRepo(), row.Number, row.Incomplete))
				}
				continue
			case read.err != nil:
				atHead[key] = ciUnconcluded(*p.check, p.name, &head, model.CIStateUnread, ciCaseUnreadable,
					ciUnreadDetail(head, read.err), words)
				reader.ciCauses[p.check.BlockID] = append(reader.ciCauses[p.check.BlockID],
					readCause{key: causeKey{dependency: dependencyCheckRuns, repo: head.Repo, commit: head.HeadSHA}, err: read.err})
				continue
			case unread:
				atHead[key] = ciUnconcluded(*p.check, p.name, &head, model.CIStateUnread, ciCaseSnapshotUndecided, detail, words)
				continue
			}
			answer, result := ciAnswerOf(*p.check, p.name, head, read.runs[p.name], false, words)
			atHead[key] = answer
			if result != nil {
				p.check.Results = append(p.check.Results, *result)
			}
		}
		p.check.Results = newestResultsFirst(p.check.Results)
		p.check.CI = ciAt(*p.check, p.name, reader.at, p.heads, atHead, words)
		answers[p.check.BlockID] = atHead
	}
	return answers, len(heads), nil
}

func ciIssueIn(issueKey, repo string) string {
	return issueKey + ciInRepo(repo)
}

func ciInRepo(repo string) string {
	if repo == "" {
		return ""
	}
	return " in " + repo
}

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

type ciHeadKey struct {
	repo   string
	commit string
}

func ciHeadKeyOf(repo, commit string) ciHeadKey {
	return ciHeadKey{repo: strings.ToLower(repo), commit: commit}
}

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

type ciHeadSet struct {
	heads   []delivery.NewestHead
	ordered bool
}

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
		if scope != "" || reader.gateHeads != nil {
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

func withNamedCommitHeads(heads []delivery.NewestHead, attributed []delivery.AttributedHead, at string) []delivery.NewestHead {
	for _, head := range attributed {
		if head.HeadSHA == at {
			heads = withCIHead(heads, delivery.NewestHead{Repo: head.Repo, Number: head.Number, HeadSHA: head.HeadSHA})
		}
	}
	return heads
}

func withCIHead(heads []delivery.NewestHead, head delivery.NewestHead) []delivery.NewestHead {
	key := ciHeadKeyOf(head.Repo, head.HeadSHA)
	if slices.ContainsFunc(heads, func(held delivery.NewestHead) bool { return ciHeadKeyOf(held.Repo, held.HeadSHA) == key }) {
		return heads
	}
	return append(heads, head)
}

type ciHeadRead struct {
	runs    map[string]*ciRun
	err     error
	skipped bool
	unread  map[string]string
}

func (s *server) readCIHeads(ctx context.Context, heads []delivery.NewestHead, names map[string]struct{}) []ciHeadRead {
	ctx, cancel := s.ciReadBound(ctx)
	defer cancel()
	reads := make([]ciHeadRead, len(heads))
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(ciHeadReadConcurrency)
	for index, head := range heads {
		group.Go(func() error {
			runs, err := s.readCIRuns(groupCtx, head, names)
			reads[index] = ciHeadRead{runs: runs, err: err}
			return nil
		})
	}
	_ = group.Wait()
	return reads
}

type ciSnapshotEvidence struct {
	repo   string
	checks mergebot.SnapshotChecks
}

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

func newestResultsFirst(results []displaymodel.CheckResult) []displaymodel.CheckResult {
	slices.SortStableFunc(results, newerResultFirst)
	return results
}

func newerResultFirst(a, b displaymodel.CheckResult) int {
	if order := b.CreatedAt.Compare(a.CreatedAt); order != 0 {
		return order
	}
	return strings.Compare(b.ID, a.ID)
}

type provedCI struct {
	check     *displaymodel.CheckBlock
	name      string
	repo      string
	scope     string
	heads     []delivery.NewestHead
	reason    string
	unordered bool
	causes    []readCause
}

func ciRepoScope(check displaymodel.CheckBlock) string {
	return ciRepoScopeOf(check.CIRepo)
}

func ciRepoScopeOf(repo string) string {
	scope, _ := checkapply.RepoScope(repo)
	return scope
}

func (s *server) readCIRuns(ctx context.Context, head delivery.NewestHead, names map[string]struct{}) (map[string]*ciRun, error) {
	owner, repo, err := refs.SplitGitHubRepo(head.Repo)
	if err != nil {
		return nil, fmt.Errorf("the pull request row's %w", err)
	}
	ctx, cancel := s.ciReadBound(ctx)
	defer cancel()
	call, done := delivery.GitHubCall(ctx)
	runs, err := s.readCIRunPages(call, owner, repo, head.HeadSHA, names)
	if err = done(err); err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, fmt.Errorf("no answer within %s: %w", ciReadDeadline, err)
	}
	return runs, err
}

func (s *server) readCIRunPages(ctx context.Context, owner, repo, sha string, names map[string]struct{}) (map[string]*ciRun, error) {
	token, err := s.deps.GitHub.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return nil, fmt.Errorf("mint an installation token: %w", err)
	}
	release, err := s.resultsCalls().take(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	newest := make(map[string]*ciRun)
	err = s.deps.GitHub.ScanCommitCheckRuns(ctx, token, owner, repo, sha, ciCheckRunPages, func(runs []github.CheckRun) {
		for i := range runs {
			run := &runs[i]
			name := run.GetName()
			if _, wanted := names[name]; !wanted {
				continue
			}
			if ciRunReplaces(name, run.GetID(), run.GetStartedAt().Time, newest[name]) {
				newest[name] = ciRunOf(run)
			}
		}
	})
	if errors.Is(err, githubapp.PageLimitError(ciCheckRunPages)) {
		return nil, fmt.Errorf("the check runs did not end within %d pages", ciCheckRunPages)
	}
	if err != nil {
		return nil, err
	}
	return newest, nil
}

func ciRunReplaces(name string, id int64, started time.Time, held *ciRun) bool {
	if held == nil {
		return true
	}
	if proves, heldProves := !ciOKRunProvesNothing(name, started), !ciOKProvesNothing(held); proves != heldProves {
		return proves
	}
	return id > held.id
}

func ciUnreadDetail(head delivery.NewestHead, err error) string {
	return text.HeadRunes(fmt.Sprintf("GitHub could not be read for the check runs of %s at %s: %s.",
		head.Repo, head.HeadSHA, gitHubErrorText(err, false)), ciUnreadDetailRunes)
}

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

func gitHubReason(err error) string {
	reason := gitHubErrorText(err, true)
	head, cut := text.HeadBytes(reason, gitHubReasonBytes)
	if !cut {
		return reason
	}
	return fmt.Sprintf("%s… (GitHub's error, cut to its first %d of %d bytes)", head, len(head), len(reason))
}

const gitHubReasonBytes = 1024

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

func ciAnswerOf(check displaymodel.CheckBlock, name string, head delivery.NewestHead, run *ciRun, recorded bool, words lineWords) (*model.CheckCI, *displaymodel.CheckResult) {
	at := fmt.Sprintf("%s, the head of %s#%d", head.HeadSHA, head.Repo, head.Number)
	switch {
	case run == nil:
		return ciUnconcluded(check, name, &head, model.CIStateNoResult, ciCaseAbsent,
			fmt.Sprintf("No CI run named %s is on %s.", name, at), words), nil
	case ciOKProvesNothing(run):
		return ciUnconcluded(check, name, &head, model.CIStateNoResult, ciCaseAbsent, ciOKProvesNothingDetail(run, at), words), nil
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
		Commit: head.HeadSHA, Repo: head.Repo, Result: result.ID, URL: run.htmlURL,
	}
	result.CommitRepo = &answer.Repo
	return answer, &result
}

func ciOKProvesNothing(run *ciRun) bool {
	return ciOKRunProvesNothing(run.name, run.startedAt)
}

func ciOKRunProvesNothing(name string, started time.Time) bool {
	return contracts.NamesCIOK(name) && !contracts.CIOKRunProves(started)
}

func ciOKProvesNothingDetail(run *ciRun, at string) string {
	if run.startedAt.IsZero() {
		return fmt.Sprintf("CI run %s at %s holds no start, so nothing shows it started before %s, from when ci-ok proves no check: a check names the job or the test target that proves it, and ci-ok, which judges every job of its run, names neither.",
			run.name, at, ciOKEvidenceEndText)
	}
	return fmt.Sprintf("CI run %s at %s started at %s, at or after %s, from when ci-ok proves no check: a check names the job or the test target that proves it, and ci-ok, which judges every job of its run, names neither.",
		run.name, at, run.startedAt.UTC().Format(time.RFC3339), ciOKEvidenceEndText)
}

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

func ciVerdictLine(check displaymodel.CheckBlock, name, verdict, sha string, words lineWords) string {
	line := fmt.Sprintf("- Check %s (%s): %s at %s, from %s.", check.BlockID, check.When, verdict, sha, ciRunOfLine(name, words))
	tail := words.cut(words.keepThrough(check.Text, checkResultReadingRunes))
	if tail == "" {
		return line
	}
	return line + " " + tail
}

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
