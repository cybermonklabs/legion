package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// Before cutover and after rollback the results routes read GitHub check runs,
// and the merge gate reads its snapshot. In event mode all CI readers decide
// from Dispatch's CI record and the repository's CI checks map.

const ciResultRole = "ci"

const ciResultActorKind = "github_app"

const ciResultIDPrefix = "ci-run:"

const ciObservedOutputRunes = cievidence.OutputRunes

const ciUnreadDetailRunes = ciObservedOutputRunes

const (
	ciCaseNotCompleted = delivery.CICaseNotCompleted
	ciCaseAbsent       = cichecks.CaseAbsent
	ciCaseNoHead       = "no_head"
	// ciCaseJobRecorded is a run that passed or failed at a head where the check's CI job
	// recorded a result of its own for the check: no_result, since the run's conclusion is the
	// whole job's.
	ciCaseJobRecorded = "job_recorded"
	// ciCaseNotDerivedAt is the no_result answer when a named commit does not match any of
	// the heads read for the check. A run at another head is no answer at that commit.
	ciCaseNotDerivedAt = "not_derived_at"
	// ciCaseReadFailed means Dispatch could not decide the check from what it holds: the read of the
	// CI checks maps of the read's repositories (cichecks.ReadHeads) or of its CI record failed; a
	// gap of the record touches the run's name, or the record holds no row of the head
	// (cichecks.CaseReadFailed); or Dispatch could not order the merges (issueCIHeads or
	// comparison.unordered), in the repository the check names in `ci_repo` where it names one, and
	// read no head because it cannot tell which pull request in scope merged last.
	ciCaseReadFailed = model.ReasonReadFailed
	// ciCaseRecordUndecided is the merge bot gate's answer where the selection answers read_failed
	// from the record: unread, so no pass stands at its commit, but for
	// passStandsReasonRecordUndecided, which the gate does not take for a failed read. The results
	// routes answer the same record read_failed.
	ciCaseRecordUndecided   = passStandsReasonRecordUndecided
	ciCaseUnreadable        = "github_unreadable"
	ciCaseSnapshotUndecided = passStandsReasonSnapshotUndecided
)

const ciRunCompleted = "completed"

// ResultsCaller is the caller kind for GitHub reads made by the results routes. A caller that
// already has a narrower kind, such as the merge bot, keeps that kind.
const ResultsCaller = "results"

var ciOKEvidenceEndText = contracts.CIOKEvidenceEnd.Format(time.RFC3339)

type ciRun struct {
	id          int64
	name        string
	status      string
	conclusion  string
	completedAt time.Time
	htmlURL     string
	title       string
	summary     string
	app         ciApp
}

type ciApp struct {
	id   int64
	slug string
}

// ciGate marks the merge bot's read. ciOKAbsent is true for a check only if each of its absent
// answers came from a ci-ok run that proves no check. Results route reads do not use this state.
type ciGate struct {
	ciOKAbsent map[string]bool
	at         string
}

func (g *ciGate) noteAbsent(check string, ciOK bool) {
	if g.ciOKAbsent == nil {
		g.ciOKAbsent = make(map[string]bool)
	}
	prior, seen := g.ciOKAbsent[check]
	g.ciOKAbsent[check] = ciOK && (!seen || prior)
}

// deriveCIResults shares one read per repository and commit. The serving mode
// selects exactly one CI source for all applicable heads.
func (s *server) deriveCIResults(ctx context.Context, reader *comparisonReader, issueKey string, checks []displaymodel.CheckBlock, gate *ciGate) (map[string]map[ciHeadKey]*model.CheckCI, error) {
	var proved []provedCI
	for index := range checks {
		if validCICheck(checks[index], len(checks[index].Results) > 0) {
			attributes := docs.CheckAttributesOfBlock(checks[index])
			proved = append(proved, provedCI{check: &checks[index], name: attributes.CICheck, repo: attributes.CIRepo, scope: ciRepoScopeOf(attributes.CIRepo)})
		}
	}
	if len(proved) == 0 {
		return nil, nil
	}
	if reader.at != noCommitNamed {
		sets, err := s.ciHeadSetsOf(ctx, issueKey, reader, proved)
		if err != nil {
			return nil, err
		}
		for i := range proved {
			set := sets[proved[i].scope]
			proved[i].heads, proved[i].unordered = set.heads, !set.ordered
		}
	} else {
		for {
			generation := reader.fills.generation
			for i := range proved {
				p := &proved[i]
				compared := reader.comparedWith(ctx, *p.check)
				if compared.headReadErr != nil {
					return nil, compared.headReadErr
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
		return nil, err
	}
	var atHeads []ciAtHead
	var legacy []legacyCIHead
	event, err := s.deps.eventCIServing(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the CI serving mode: %w", err)
	}
	if gate != nil {
		gate.at = reader.at
		if snapshot := mergebot.LegacySnapshotChecks(ctx); snapshot.Repo != "" && snapshot.Event != event {
			return nil, errors.New("the CI serving mode changed after the merge window read the head")
		}
	}
	if len(heads) > 0 {
		if !event {
			legacy = s.readLegacyCIHeads(ctx, heads, names, gate)
		} else if atHeads, err = s.readCIRecordAt(ctx, reader, issueKey, heads, names, gate); err != nil {
			return nil, err
		}
	}
	answers := make(map[string]map[ciHeadKey]*model.CheckCI, len(proved))
	for _, p := range proved {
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
			if !event {
				at := legacy[headIndex[key]]
				if at.skipped {
					continue
				}
				var result *displaymodel.CheckResult
				switch run := at.runs[p.name]; {
				case at.err != nil:
					atHead[key] = ciUnconcluded(*p.check, p.name, &head, model.CIStateUnread, ciCaseUnreadable,
						text.HeadRunes(ciUnreadDetail(head, at.err), ciUnreadDetailRunes), words)
				case at.unread[p.name] != "":
					atHead[key] = ciUnconcluded(*p.check, p.name, &head, model.CIStateUnread, ciCaseSnapshotUndecided, at.unread[p.name], words)
				case run != nil && legacyCIOKProvesNothing(run.name, run.startedAt):
					if gate != nil {
						gate.noteAbsent(p.check.BlockID, true)
					}
					atHead[key] = ciUnconcluded(*p.check, p.name, &head, model.CIStateNoResult, ciCaseAbsent, legacyCIOKDetail(run, ciHeadPlace(head)), words)
				case run == nil:
					atHead[key] = ciUnconcluded(*p.check, p.name, &head, model.CIStateNoResult, ciCaseAbsent,
						fmt.Sprintf("No CI run named %s is on %s.", p.name, ciHeadPlace(head)), words)
					if gate != nil {
						gate.noteAbsent(p.check.BlockID, false)
					}
				default:
					atHead[key], result = ciAnswerOf(*p.check, p.name, head, &run.ciRun, false, words)
				}
				if result != nil {
					p.check.Results = append(p.check.Results, *result)
				}
				continue
			}
			at := atHeads[headIndex[key]]
			switch {
			case at.skipped:
				continue
			case at.mapErr != nil:
				atHead[key] = ciUnconcluded(*p.check, p.name, &head, model.CIStateUnread, ciCaseReadFailed,
					ciMapUnreadDetail(head, at.mapErr), words)
			case at.recordErr != nil:
				atHead[key] = ciUnconcluded(*p.check, p.name, &head, model.CIStateUnread, ciCaseReadFailed,
					text.HeadRunes(ciRecordUnreadDetail(head.Repo+"#"+strconv.Itoa(head.Number), head.HeadSHA, at.recordErr), ciUnreadDetailRunes), words)
			default:
				unreadCase := ciCaseReadFailed
				if gate != nil {
					unreadCase = ciCaseRecordUndecided
				}
				selected := at.answers[p.name]
				answer, result := ciAnswerOfSelection(*p.check, p.name, head, selected, at.runs, words, unreadCase)
				if gate != nil && answer.Case == ciCaseAbsent {
					gate.noteAbsent(p.check.BlockID, selected.CIOKProvesNothing)
				}
				atHead[key] = answer
				if result != nil {
					p.check.Results = append(p.check.Results, *result)
				}
			}
		}
		p.check.Results = newestResultsFirst(p.check.Results)
		p.check.CI = ciAt(*p.check, p.name, reader.at, p.heads, atHead, words)
		answers[p.check.BlockID] = atHead
	}
	return answers, nil
}

// ciAtHead is how the read decides the checks at one head: skipped, a head a gate's read does not
// read (ciGate.skips); mapErr, why the CI checks maps of the read's repositories could not be read;
// recordErr, why Dispatch's CI record of the head could not be read; else answers, the selection's
// answer for each name the checks write, by name, and runs, the record's runs by id with the parts
// a derived result is made of.
type ciAtHead struct {
	skipped   bool
	mapErr    error
	recordErr error
	answers   map[string]cichecks.Answer
	runs      map[int64]*ciRun
}

// skips says the gate's read decides nothing at head: a head at another commit than at, the commit
// the gate names.
func (*ciGate) skips(at string, head delivery.NewestHead) bool {
	return head.HeadSHA != at
}

// readCIRecordAt is the one read of names, the names the checks CI proves write in `ci_check`, at
// each of heads, each answer at the index of its head: the results routes' and the merge bot gate's.
// It reads the CI checks map of each repository among the heads it reads in one statement
// (cichecks.ReadHeads), each repository keyed as the importer keys its row (refs.RepoKey), so a
// row names the repository however a pull request row spells it; a repository with no head row
// reads the empty Map. Where that read fails, each head answers its error alone. Else it reads
// Dispatch's CI record of each head (Deps.CIEvidence) and decides each name there by the one
// selection the settler applies (ciSelect), a head being an open pull request's current head where
// one of the issue's open pull requests is at it. Where the record of a head cannot be read, each
// name reads read_failed there. It sends GitHub nothing and writes nothing.
//
// The gate's read (gate set) lists no check run either, and decides only the heads at the commit
// it names (ciGate.skips), since the gate reads the pass of a check at the named commit alone
// (namedCommitStands). A name the record cannot decide reads record_undecided there, which the gate
// takes for no pass and not for a failed read (logRecordCannotDecide).
//
// The read notes on its request's line how many heads it read whole, not whole, with no row, and
// failed to read (accesslog.NoteCIHeads).
func (s *server) readCIRecordAt(ctx context.Context, reader *comparisonReader, issueKey string, heads []delivery.NewestHead, names map[string]struct{}, gate *ciGate) ([]ciAtHead, error) {
	atHeads := make([]ciAtHead, len(heads))
	var repos []string
	for index, head := range heads {
		if gate != nil && gate.skips(reader.at, head) {
			atHeads[index].skipped = true
		} else if key := refs.RepoKey(head.Repo); !slices.Contains(repos, key) {
			repos = append(repos, key)
		}
	}
	if len(repos) == 0 {
		return atHeads, nil
	}
	var counts accesslog.CIHeads
	defer func() { accesslog.NoteCIHeads(ctx, counts) }()
	ciMaps, err := cichecks.ReadHeads(ctx, s.deps.Store.Pool, repos)
	if err != nil {
		for index := range atHeads {
			if !atHeads[index].skipped {
				atHeads[index].mapErr = err
				counts.Failed++
			}
		}
		return atHeads, nil
	}
	attributed, err := reader.attributedHeads(ctx, issueKey)
	if err != nil {
		return nil, err
	}
	asked := slices.Sorted(maps.Keys(names))
	evidence := s.deps.ciEvidence()
	for index, head := range heads {
		at := &atHeads[index]
		if at.skipped {
			continue
		}
		recorded, err := evidence.Read(ctx, head.Repo, head.HeadSHA)
		switch {
		case err != nil:
			at.recordErr = err
			counts.Failed++
			continue
		case !recorded.Known:
			counts.Unknown++
		case recorded.Whole():
			counts.Whole++
		default:
			counts.NotWhole++
		}
		at.answers, at.runs = ciSelect(recorded, s.deps.DispatchChecks, ciMaps[refs.RepoKey(head.Repo)], asked, ciOpenCurrent(head, attributed), head)
		if gate != nil {
			s.logRecordCannotDecide(issueKey, head, at.answers)
		}
	}
	return atHeads, nil
}

// logRecordCannotDecide writes a line for each name of answers, the gate's answers at head, that
// Dispatch's CI record there could not decide: a check it reads record_undecided, with the
// selection's detail, which names the gap, and an ambiguous one whose earlier attempts the record
// does not hold (cichecks.Answer.AttemptsUnrecorded), which a new head ends. So the share of heads
// whose record cannot decide is read from the logs.
func (s *server) logRecordCannotDecide(issueKey string, head delivery.NewestHead, answers map[string]cichecks.Answer) {
	for _, name := range slices.Sorted(maps.Keys(answers)) {
		answer := answers[name]
		var fact string
		switch {
		case answer.Case == cichecks.CaseAmbiguous && answer.AttemptsUnrecorded:
			fact = "earlier attempts not recorded"
		case answer.Case == cichecks.CaseReadFailed:
			fact = "a gap of the record"
		default:
			continue
		}
		s.log().Info("dispatch: merge gate: Dispatch's CI record cannot decide a check", "issue", issueKey,
			"repo", head.Repo, "head", head.HeadSHA, "check_run", name, "fact", fact, "detail", answer.Detail)
	}
}

// ciOpenCurrent says whether head is the current head of an open pull request of attributed, the
// issue's open and merged pull requests with the current head of each.
func ciOpenCurrent(head delivery.NewestHead, attributed []delivery.AttributedHead) bool {
	key := ciHeadKeyOf(head.Repo, head.HeadSHA)
	return slices.ContainsFunc(attributed, func(row delivery.AttributedHead) bool {
		return row.Open && ciHeadKeyOf(row.Repo, row.HeadSHA) == key
	})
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
		derivedAt[index] = "at " + ciHeadPlace(head)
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
	return ciHeadKey{repo: repo, commit: commit}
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

func ciMapUnreadDetail(head delivery.NewestHead, err error) string {
	return text.HeadRunes(fmt.Sprintf("Dispatch could not read the CI checks maps of the repositories it reads, so it decided no check at %s: %v.",
		ciHeadPlace(head), err), ciUnreadDetailRunes)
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
}

func ciRepoScope(check displaymodel.CheckBlock) string {
	return ciRepoScopeOf(check.CIRepo)
}

// ciRepoScopeOf is the scope a `ci_repo` names, by the one applicability rule
// (checkapply.RepoScope): the repository lower-cased with one trailing `.git` trimmed off its
// name, "" where it names none, and a value no GitHub repository name allows kept trimmed and
// lower-cased, so it names no stored row and the check reads no head (ciCaseNoHead). It never
// scopes an invalid value to "", which is every repository (R4).
func ciRepoScopeOf(repo string) string {
	scope, _ := checkapply.RepoScope(repo)
	return scope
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

// ciAnswerOfSelection decides one check CI proves, whose `ci_check` is name, at head from answer,
// the selection's answer for name there (cichecks.Select), and runs, the caller's runs by id, which
// hold each run answer names: the `ci` member and the result derived there, nil but for a pass or a
// fail. The selection's read_failed is unread for unreadCase, read_failed or, at the merge gate,
// record_undecided, its detail cut to ciUnreadDetailRunes; each other case it names is no result
// for that case, with its detail. A name the map resolved (Mapped)
// passes or fails by the conclusion the selection gives (delivery.ProofOfCheckRun), through the one
// result made of the mapped runs (ciMappedResult), and any other conclusion proves nothing; the
// `ci` member keeps name as its run, and the selection's detail names each mapped run with its
// state. Else the one run the selection chose decides it (ciAnswerOf). Both the results read and
// the check-state settler derive each answer here, so they word one answer alike.
func ciAnswerOfSelection(check displaymodel.CheckBlock, name string, head delivery.NewestHead, answer cichecks.Answer, runs map[int64]*ciRun, words lineWords, unreadCase string) (*model.CheckCI, *displaymodel.CheckResult) {
	switch {
	case answer.Case == cichecks.CaseReadFailed:
		return ciUnconcluded(check, name, &head, model.CIStateUnread, unreadCase,
			text.HeadRunes(answer.Detail, ciUnreadDetailRunes), words), nil
	case answer.Case != "":
		return ciUnconcluded(check, name, &head, model.CIStateNoResult, answer.Case, answer.Detail, words), nil
	case answer.Mapped:
		proof := delivery.ProofOfCheckRun(answer.Conclusion)
		if proof.Verdict == "" {
			return ciUnconcluded(check, name, &head, model.CIStateNoResult, proof.Case, answer.Detail, words), nil
		}
		mapped := make([]*ciRun, len(answer.Runs))
		for index, run := range answer.Runs {
			mapped[index] = runs[run.ID]
		}
		return ciVerdict(check, name, head, proof.Verdict, answer.Conclusion, answer.Detail,
			ciMappedResult(check, head, mapped, proof.Verdict), words)
	}
	return ciAnswerOf(check, name, head, runs[answer.Runs[0].ID], false, words)
}

func ciAnswerOf(check displaymodel.CheckBlock, name string, head delivery.NewestHead, run *ciRun, recorded bool, words lineWords) (*model.CheckCI, *displaymodel.CheckResult) {
	at := ciHeadPlace(head)
	if run.status != ciRunCompleted {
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
	result := ciDerivedResult(check, head, ciResultIDPrefix+strconv.FormatInt(run.id, 10), run.name,
		ciObserved(*run, ciObservedOutputRunes), proof.Verdict, run.app.slug, run.completedAt)
	return ciVerdict(check, name, head, proof.Verdict, run.conclusion,
		fmt.Sprintf("CI run %s concluded %s at %s.", run.name, run.conclusion, at), result, words)
}

// ciVerdict is the `ci` member of a check that verdict, a pass or a fail, decides at head for the
// case ciCase, with detail, beside result, the one result derived there, which it names. name is
// the run the `ci` member names, the check's `ci_check`.
func ciVerdict(check displaymodel.CheckBlock, name string, head delivery.NewestHead, verdict, ciCase, detail string, result displaymodel.CheckResult, words lineWords) (*model.CheckCI, *displaymodel.CheckResult) {
	answer := &model.CheckCI{
		Run: name, State: verdict, Case: ciCase, Detail: detail,
		Line:   ciVerdictLine(check, name, verdict, head.HeadSHA, words),
		Commit: head.HeadSHA, Repo: head.Repo, Result: result.ID,
	}
	result.CommitRepo = &answer.Repo
	return answer, &result
}

// ciMappedResult is the one result a pass or a fail through the CI checks map derives at head from
// the mapped runs of runs that concluded, in the file's order: its id is ciResultIDPrefix and their
// ids joined with `+`, its run names each, joined with ` + `, and its observed text holds each
// one's (ciObserved) after its name, each run's output cut to an equal share of
// ciObservedOutputRunes, so the text of up to cichecks.MaxMappedNames runs stays within the bound of
// one. It was made when the last of them concluded. Its actor is the App of the first of them, the
// CI App wherever the map gives each mapped name one App.
func ciMappedResult(check displaymodel.CheckBlock, head delivery.NewestHead, runs []*ciRun, verdict string) displaymodel.CheckResult {
	var concluded []*ciRun
	for _, run := range runs {
		if run != nil && ciConcluded(run) {
			concluded = append(concluded, run)
		}
	}
	share := ciObservedOutputRunes / len(concluded)
	ids := make([]string, len(concluded))
	names := make([]string, len(concluded))
	observed := make([]string, len(concluded))
	var createdAt time.Time
	for index, run := range concluded {
		ids[index] = strconv.FormatInt(run.id, 10)
		names[index] = run.name
		observed[index] = "CI run " + run.name + "\n" + ciObserved(*run, share)
		if run.completedAt.After(createdAt) {
			createdAt = run.completedAt
		}
	}
	return ciDerivedResult(check, head, ciResultIDPrefix+strings.Join(ids, "+"), strings.Join(names, " + "),
		strings.Join(observed, "\n\n"), verdict, concluded[0].app.slug, createdAt)
}

// ciDerivedResult is the result derived for check at head: its id, the run or runs it names, what
// they observed, its verdict, the slug of the App it names as its actor, and when it was made.
func ciDerivedResult(check displaymodel.CheckBlock, head delivery.NewestHead, id, run, observed, verdict, appSlug string, createdAt time.Time) displaymodel.CheckResult {
	return displaymodel.CheckResult{
		ID:       id,
		IssueKey: check.IssueKey, CheckIssueKey: check.IssueKey,
		CheckArtifactID: check.ArtifactID, CheckBlockID: check.BlockID,
		CheckVersion: check.Version, CheckSHA256: check.SHA256,
		Role: ciResultRole, Surface: check.Surface, Run: run, Observed: observed,
		CommitSHA: head.HeadSHA, NegativeControl: check.NegativeControl, Verdict: verdict,
		Screenshots: []string{}, Actor: model.Actor{Kind: ciResultActorKind, ID: appSlug},
		CreatedAt: createdAt,
	}
}

// ciConcluded says whether run completed with a conclusion that is one (delivery.ProofOfCheckRun).
func ciConcluded(run *ciRun) bool {
	return run.status == ciRunCompleted && delivery.ProofOfCheckRun(run.conclusion).Case != ciCaseNotCompleted
}

// ciHeadPlace is how a `ci` detail names head: its commit, and the pull request whose head it is.
func ciHeadPlace(head delivery.NewestHead) string {
	return fmt.Sprintf("%s, the head of %s#%d", head.HeadSHA, head.Repo, head.Number)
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

// ciObserved is what a derived result says was observed, one part a line: the run's conclusion,
// then its output title and summary together cut to outputRunes (ciObservedOutputRunes, or a
// mapped run's share of it), then the run's URL. A part GitHub left empty is left out.
func ciObserved(run ciRun, outputRunes int) string {
	parts := []string{"conclusion: " + run.conclusion}
	output := run.title
	if output != "" && run.summary != "" {
		output += "\n"
	}
	output += run.summary
	if output != "" {
		parts = append(parts, text.HeadRunes(output, outputRunes))
	}
	if run.htmlURL != "" {
		parts = append(parts, run.htmlURL)
	}
	return strings.Join(parts, "\n")
}
