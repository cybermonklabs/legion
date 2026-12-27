package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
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

const ciResultRole = "ci"

const ciResultActorKind = "github_app"

const ciResultIDPrefix = "ci-run:"

const ciObservedOutputRunes = cievidence.OutputRunes

const ciUnreadDetailRunes = ciObservedOutputRunes

const (
	ciCaseNotCompleted      = delivery.CICaseNotCompleted
	ciCaseAbsent            = cichecks.CaseAbsent
	ciCaseNoHead            = "no_head"
	ciCaseJobRecorded       = "job_recorded"
	ciCaseNotDerivedAt      = "not_derived_at"
	ciCaseReadFailed        = model.ReasonReadFailed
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
	startedAt   time.Time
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

func (s *server) deriveCIResults(ctx context.Context, reader *comparisonReader, issueKey string, checks []displaymodel.CheckBlock, gate *ciGate) (map[string]map[ciHeadKey]*model.CheckCI, error) {
	var proved []provedCI
	for index := range checks {
		if validCICheck(checks[index], hasOrdinaryResult(checks[index].Results)) {
			if err := reader.words.annotate(ctx, s.deps.Store.Pool, &checks[index]); err != nil {
				return nil, err
			}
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
			if reader.captureItemIdentities {
				proved[i].itemHidden = maps.Clone(set.itemHidden)
			}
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
				if reader.captureItemIdentities {
					p.itemHidden = make(map[ciHeadKey]bool, len(p.heads))
					for _, subject := range compared.subjects {
						key := ciHeadKeyOf(subject.repo, subject.basis.Commit)
						if _, selected := p.itemHidden[key]; !selected {
							p.itemHidden[key] = subject.itemHidden
						}
					}
				}
			}
			if generation == reader.fills.generation {
				break
			}
		}
	}
	var heads []delivery.NewestHead
	headIndex := make(map[ciHeadKey]int)
	var selectedItems map[ciHeadKey]bool
	if reader.captureItemIdentities {
		selectedItems = make(map[ciHeadKey]bool)
	}
	names := make(map[string]struct{})
	ordinaryHeads := make(map[ciHeadKey]bool)
	var bridgeSubjects map[ciHeadKey]checkStateHead
	var bridgeReads map[ciHeadKey]headCIRecords
	for _, p := range proved {
		if slices.ContainsFunc(p.check.Results, func(result displaymodel.CheckResult) bool { return result.CIAbsent }) {
			var err error
			bridgeSubjects, err = s.bridgeCIHeads(ctx, issueKey, reader)
			if err != nil {
				return nil, err
			}
			bridgeReads = make(map[ciHeadKey]headCIRecords)
			break
		}
	}
	for i := range proved {
		p := &proved[i]
		if reader.at != noCommitNamed {
			for key, subject := range bridgeSubjects {
				if key.commit == reader.at && (p.scope == "" || p.scope == key.repo) &&
					hasCIAbsenceAt(p.check, key.repo, key.commit) {
					before := len(p.heads)
					p.heads = withCIHead(p.heads, delivery.NewestHead{Repo: subject.repo, Number: subject.pullRequests[0].number, HeadSHA: key.commit})
					if reader.captureItemIdentities && len(p.heads) != before {
						if p.itemHidden == nil {
							p.itemHidden = make(map[ciHeadKey]bool)
						}
						p.itemHidden[key] = reader.itemSubjects[issueKey].hidden[key]
					}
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
				if reader.captureItemIdentities {
					hidden, found := p.itemHidden[key]
					if !found {
						return nil, errors.New("selected result CI head has no captured item decision")
					}
					selectedItems[key] = hidden
				}
			}
			if !hasCIAbsenceAt(p.check, head.Repo, head.HeadSHA) && !cichecks.IsWholeSuiteJob(p.name) {
				ordinaryHeads[key] = true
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
		view := mergebot.LegacySnapshotChecks(ctx)
		if view.Repo != "" && view.Event != event {
			return nil, errors.New("the CI serving mode changed after the merge window read the head")
		}
	}
	if len(heads) > 0 {
		if !event {
			legacy = s.readLegacyCIHeads(ctx, heads, names, gate, ordinaryHeads)
		} else if atHeads, err = s.readCIRecordAt(ctx, reader, issueKey, heads, names, gate); err != nil {
			return nil, err
		}
	}
	if reader.captureItemIdentities {
		if reader.itemCI == nil {
			reader.itemCI = make(map[string]map[ciHeadKey]bool, len(proved))
		}
		for _, p := range proved {
			if event {
				for key, hidden := range p.itemHidden {
					p.itemHidden[key] = hidden || selectedItems[key]
				}
			}
			if !event {
				for _, head := range p.heads {
					key := ciHeadKeyOf(head.Repo, head.HeadSHA)
					if hidden := reader.itemSubjects[issueKey].hidden[key]; hidden && hasCIAbsenceAt(p.check, key.repo, key.commit) {
						if p.itemHidden == nil {
							p.itemHidden = make(map[ciHeadKey]bool)
						}
						p.itemHidden[key] = true
					}
				}
			}
			reader.itemCI[p.check.BlockID] = p.itemHidden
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
			if gate != nil && gate.skips(reader.at, head) {
				continue
			}
			fallback := hasCIAbsenceAt(p.check, head.Repo, head.HeadSHA)
			if !fallback && cichecks.IsWholeSuiteJob(p.name) {
				atHead[key] = ciUnconcluded(*p.check, p.name, &head, model.CIStateNoResult, ciCaseAbsent,
					wholeCIJobAbsentText, words)
				continue
			}
			if !event {
				at := legacy[headIndex[key]]
				run := at.runs[p.name]
				blocksFallback := gate != nil && run != nil && !cichecks.IsWholeSuiteJob(p.name) &&
					(run.status != ciRunCompleted || delivery.ProofOfCheckRun(run.conclusion).Verdict == model.CIStateFail)
				if fallback && !blocksFallback {
					subject, found := bridgeSubjects[key]
					if !found {
						atHead[key] = bridgeUnread(*p.check, p.name, head, "Dispatch has no verified listener record for this head in the requested read.", words).ci
						continue
					}
					answer, err := s.readBridgeCIAt(ctx, reader, bridgeReads, subject, *p.check, p.name, head, words)
					if err != nil {
						return nil, err
					}
					atHead[key] = answer.ci
					if answer.result != nil {
						p.check.Results = append(p.check.Results, *answer.result)
					}
					continue
				}
				var result *displaymodel.CheckResult
				switch {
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
				if fallback {
					bridge, err := eventBridgeCIAnswer(ctx, s.deps.Store.Pool, at.absenceVerified, selected, at.runs, *p.check, p.name, head, false, words)
					if err != nil {
						return nil, err
					}
					atHead[key] = bridge.ci
					if bridge.result != nil {
						p.check.Results = append(p.check.Results, *bridge.result)
					}
					continue
				}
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
		annotateBridgeCI(p.check.Results, atHead)
		p.check.Results = newestResultsFirst(p.check.Results)
		p.check.CI = ciAt(*p.check, p.name, reader.at, p.heads, atHead, words)
		answers[p.check.BlockID] = atHead
	}
	return answers, nil
}

type ciAtHead struct {
	skipped         bool
	mapErr          error
	absenceVerified bool
	recordErr       error
	answers         map[string]cichecks.Answer
	runs            map[int64]*ciRun
}

func (*ciGate) skips(at string, head delivery.NewestHead) bool {
	return head.HeadSHA != at
}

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
	ciMaps, ownMaps, err := reader.facts.ciMaps(ctx, s.deps.Store.Pool, repos)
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
	for index, head := range heads {
		at := &atHeads[index]
		if at.skipped {
			continue
		}
		recorded, hidden, err := reader.facts.ciRecord(ctx, head.Repo, head.HeadSHA)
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
		current, key := ciOpenCurrent(head, attributed), refs.RepoKey(head.Repo)
		at.absenceVerified = eventAbsenceVerified(recorded)
		at.answers, at.runs = ciSelect(recorded, s.deps.DispatchChecks, ciMaps[key], asked, current, head)
		if !hidden && !reflect.DeepEqual(ciMaps[key], ownMaps[key]) {
			own, _ := ciSelect(recorded, s.deps.DispatchChecks, ownMaps[key], asked, current, head)
			hidden = !reflect.DeepEqual(own, at.answers)
		}
		if hidden {
			reader.hideCI(head)
		}
		if gate != nil {
			s.logRecordCannotDecide(issueKey, head, at.answers)
		}
	}
	return atHeads, nil
}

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
	heads      []delivery.NewestHead
	ordered    bool
	itemHidden map[ciHeadKey]bool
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
			set, err := s.issueCIHeads(ctx, issueKey, p.scope, reader)
			if err != nil {
				return nil, err
			}
			if len(sets) > 0 && reader.fills.generation != settled {
				moved = true
			}
			settled = reader.fills.generation
			sets[p.scope] = set
		}
		if !moved {
			return sets, nil
		}
	}
}

func (s *server) issueCIHeads(ctx context.Context, issueKey, scope string, reader *comparisonReader) (ciHeadSet, error) {
	for {
		generation := reader.fills.generation
		attributed, err := reader.attributedHeads(ctx, issueKey)
		if err != nil {
			return ciHeadSet{}, err
		}
		if scope != "" {
			attributed = repositoryHeads(attributed, scope)
		}
		set := ciHeadSet{ordered: true}
		for _, head := range attributed {
			if head.Open {
				set = reader.withItemCIHead(set, delivery.NewestHead{Repo: head.Repo, Number: head.Number, HeadSHA: head.HeadSHA}, reader.itemHeads[head])
			}
		}
		if len(set.heads) > 0 {
			sortCIHeads(set.heads)
			return reader.withNamedCommitHeads(set, attributed), nil
		}
		ordered := reader.mergedInOrder(ctx, attributed)
		if generation != reader.fills.generation {
			continue
		}
		if !ordered {
			return ciHeadSet{}, nil
		}
		if scope != "" || reader.gateHeads != nil {
			if newest := newestMergedHead(attributed); newest >= 0 {
				head := attributed[newest]
				set = reader.withItemCIHead(set, delivery.NewestHead{Repo: head.Repo, Number: head.Number, HeadSHA: head.HeadSHA}, reader.itemHeads[head])
			}
			return reader.withNamedCommitHeads(set, attributed), nil
		}
		if reader.captureItemIdentities {
			newest, captured := reader.itemNewest[issueKey]
			if !captured {
				return ciHeadSet{}, errors.New("newest result CI head has no captured item decision")
			}
			if newest.found {
				set = reader.withItemCIHead(set, newest.head, newest.hidden)
			}
		} else {
			newest, err := reader.facts.newestHead(ctx, s.deps.Store.Pool, issueKey, reader.answers)
			if err != nil {
				return ciHeadSet{}, err
			}
			if newest.found {
				set.heads = append(set.heads, newest.head)
			}
		}
		return reader.withNamedCommitHeads(set, attributed), nil
	}
}

func (c *comparisonReader) withNamedCommitHeads(set ciHeadSet, attributed []delivery.AttributedHead) ciHeadSet {
	for _, head := range attributed {
		if head.HeadSHA == c.at {
			set = c.withItemCIHead(set, delivery.NewestHead{Repo: head.Repo, Number: head.Number, HeadSHA: head.HeadSHA}, c.itemHeads[head])
		}
	}
	return set
}

func (c *comparisonReader) withItemCIHead(set ciHeadSet, head delivery.NewestHead, hidden bool) ciHeadSet {
	before := len(set.heads)
	set.heads = withCIHead(set.heads, head)
	if c.captureItemIdentities && len(set.heads) != before {
		if set.itemHidden == nil {
			set.itemHidden = make(map[ciHeadKey]bool)
		}
		set.itemHidden[ciHeadKeyOf(head.Repo, head.HeadSHA)] = hidden
	}
	return set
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
	check      *displaymodel.CheckBlock
	name       string
	repo       string
	scope      string
	heads      []delivery.NewestHead
	reason     string
	unordered  bool
	itemHidden map[ciHeadKey]bool
}

func ciRepoScope(check displaymodel.CheckBlock) string {
	return ciRepoScopeOf(check.CIRepo)
}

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
		result, jobURL := ciMappedResult(check, head, mapped, proof.Verdict)
		return ciVerdict(check, name, head, proof.Verdict, answer.Conclusion, answer.Detail, jobURL, result, words)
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
		fmt.Sprintf("CI run %s concluded %s at %s.", run.name, run.conclusion, at), run.htmlURL, result, words)
}

func ciVerdict(check displaymodel.CheckBlock, name string, head delivery.NewestHead, verdict, ciCase, detail, jobURL string, result displaymodel.CheckResult, words lineWords) (*model.CheckCI, *displaymodel.CheckResult) {
	answer := &model.CheckCI{
		Run: name, State: verdict, Case: ciCase, Detail: detail,
		Line:   ciVerdictLine(check, name, verdict, head.HeadSHA, words),
		Commit: head.HeadSHA, Repo: head.Repo, Result: result.ID, URL: jobURL,
	}
	result.CommitRepo = &answer.Repo
	return answer, &result
}

func ciMappedResult(check displaymodel.CheckBlock, head delivery.NewestHead, runs []*ciRun, verdict string) (displaymodel.CheckResult, string) {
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
	var jobURL string
	if len(concluded) == 1 {
		jobURL = concluded[0].htmlURL
	}
	return ciDerivedResult(check, head, ciResultIDPrefix+strings.Join(ids, "+"), strings.Join(names, " + "),
		strings.Join(observed, "\n\n"), verdict, concluded[0].app.slug, createdAt), jobURL
}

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

func ciConcluded(run *ciRun) bool {
	return run.status == ciRunCompleted && delivery.ProofOfCheckRun(run.conclusion).Case != ciCaseNotCompleted
}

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
