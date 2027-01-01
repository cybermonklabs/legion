//envoyboundary:allow import github.com/sjawhar/envoy/internal/cistore dispatch://INFRA-7401
package checkkit

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/go-github/v93/github"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const CiReadDeadline = 10 * time.Second

func (s *Server) CiReadBound(ctx context.Context) (context.Context, context.CancelFunc) {
	if s.CiReadHold != nil {
		return s.CiReadHold(ctx)
	}
	return s.Clock().WithTimeout(ctx, CiReadDeadline)
}

const ciHeadReadConcurrency = 8

const ciCheckRunPages = 100

const ciResultActorKind = "github_app"

const CiObservedOutputRunes = cievidence.OutputRunes

const CiUnreadDetailRunes = CiObservedOutputRunes

const (
	ciCaseNotCompleted    = delivery.CICaseNotCompleted
	CiCaseAbsent          = cichecks.CaseAbsent
	ciCaseNoHead          = "no_head"
	ciCaseJobRecorded     = "job_recorded"
	ciCaseNotDerivedAt    = "not_derived_at"
	CiCaseReadFailed      = model.ReasonReadFailed
	ciCaseRecordUndecided = PassStandsReasonRecordUndecided
	ciCaseUnreadable      = "github_unreadable"
)

const CiRunCompleted = "completed"

// ResultsCaller is the caller kind for GitHub reads made by the results routes. A caller that
// already has a narrower kind, such as the merge bot, keeps that kind.
const ResultsCaller = "results"

var CiOKEvidenceEndText = contracts.CIOKEvidenceEnd.Format(time.RFC3339)

type CiGate struct {
	Heads         *GateOpenHeads  `json:"-" dispatch:"private"`
	CiOKAbsent    map[string]bool `json:"-" dispatch:"private"`
	Records       []string        `json:"-" dispatch:"private"`
	ListenerHeads int             `json:"-" dispatch:"private"`
}

func (g *CiGate) noteAbsent(check string, ciOK bool) {
	if g.CiOKAbsent == nil {
		g.CiOKAbsent = make(map[string]bool)
	}
	prior, seen := g.CiOKAbsent[check]
	g.CiOKAbsent[check] = ciOK && (!seen || prior)
}

func (s *Server) readLineWordsAndCIServing(ctx context.Context) (LineWords, bool, error) {
	if !s.Deps.StagedCI {
		words, err := s.ReadLineWords(ctx, s.Deps.Store.Pool)
		return words, true, err
	}
	var keys []string
	var event bool
	if err := s.Deps.Store.Pool.QueryRow(ctx, `select array(select key from projects), `+cievents.ServingSelect).Scan(&keys, &event); err != nil {
		return LineWords{}, false, fmt.Errorf("read the CI serving mode: %w", err)
	}
	return lineWordsFor(keys, s.Deps.Origins), event, nil
}

func (s *Server) DeriveCIResults(ctx context.Context, reader *ComparisonReader, issueKey string, checks []displaymodel.CheckBlock, gate *CiGate) (map[string]map[CiHeadKey]*model.CheckCI, error) {
	var proved []provedCI
	for index := range checks {
		if ValidCICheck(checks[index], HasOrdinaryResult(checks[index].Results)) {
			if err := reader.words.Annotate(ctx, s.Deps.Store.Pool, &checks[index]); err != nil {
				return nil, err
			}
			attributes := docs.CheckAttributesOfBlock(checks[index])
			proved = append(proved, provedCI{check: &checks[index], name: attributes.CICheck, repo: attributes.CIRepo, scope: CiRepoScopeOf(attributes.CIRepo)})
		}
	}
	if len(proved) == 0 {
		return nil, nil
	}
	if reader.at != NoCommitNamed {
		sets, err := s.ciHeadSetsOf(ctx, issueKey, reader, proved)
		if err != nil {
			return nil, err
		}
		for i := range proved {
			set := sets[proved[i].scope]
			proved[i].heads, proved[i].unordered, proved[i].listings = slices.Clone(set.heads), !set.ordered, set.listings
			proved[i].mainListings = set.mainListings
		}
	} else {
		for {
			generation := reader.Fills.Generation
			for i := range proved {
				p := &proved[i]
				compared := reader.comparedWith(ctx, *p.check)
				if compared.headReadErr != nil {
					return nil, compared.headReadErr
				}
				p.reason, p.unordered = compared.reason, compared.unordered
				p.heads, p.listings = ciHeadsOf(compared.subjects)
				p.mainListings = compared.mainListings
			}
			if generation == reader.Fills.Generation {
				break
			}
		}
	}
	var heads []ciRecordSelection
	headIndex := make(map[ciRecordReadKey]int)
	names := make(map[string]struct{})
	ordinaryHeads := make(map[CiHeadKey]bool)
	unrecordedHeads := make(map[CiHeadKey]bool)
	var bridgeSubjects map[CiHeadKey]CheckStateHead
	for _, p := range proved {
		if slices.ContainsFunc(p.check.Results, func(result displaymodel.CheckResult) bool { return result.CIAbsent }) {
			var err error
			bridgeSubjects, err = s.bridgeCIHeads(ctx, issueKey, reader)
			if err != nil {
				return nil, err
			}
			break
		}
	}
	words, event, err := s.readLineWordsAndCIServing(ctx)
	if err != nil {
		return nil, err
	}
	if windowEvent, ok := mergebot.WindowCIServingOf(ctx); gate != nil && ok && windowEvent != event {
		return nil, errors.New("the CI serving mode changed after the merge window read the head")
	}
	records := ciRecordHeads{reader: reader, issueKey: issueKey, inGate: gate != nil}
	var listenerPulls CiRecordPullRequests
	if event {
		records.evidence = s.Deps.CiEvidence()
	} else {
		records.listener = true
		if gate == nil && len(bridgeSubjects) > 0 {
			listenerPulls = make(CiRecordPullRequests)
			if reader.at != NoCommitNamed {
				records.namedFallbackSubjects = bridgeSubjects
			}
			for _, subject := range bridgeSubjects {
				listenerPulls.Add(subject.Repo, subject.Sha, subject.PullRequests)
			}
		}
	}
	for i := range proved {
		p := &proved[i]
		if reader.at != NoCommitNamed {
			for key, subject := range bridgeSubjects {
				if head, found := ciUnscopedBridgeHead(p.check, p.scope, subject); key.commit == reader.at && found {
					p.heads = withCIRowHead(p.heads, head)
				} else if key.commit == reader.at && (p.scope == "" || p.scope == key.repo) &&
					HasCIAbsenceAt(p.check, key.repo, key.commit) {
					p.heads = withCIHead(p.heads, delivery.NewestHead{Repo: subject.Repo, Number: subject.PullRequests[0].Number, HeadSHA: key.commit})
				} else if head, found := ciScopedBridgeHead(p.check, p.scope, subject); key.commit == reader.at && found {
					p.heads = withCIRowHead(p.heads, head)
				}
			}
			sortCIHeads(p.heads)
		}
		names[p.name] = struct{}{}
		p.records = make([][]ciRecordSelection, len(p.heads))
		for index, head := range p.heads {
			selected, err := records.selections(ctx, head, p.scope, *p.check)
			if err != nil {
				return nil, err
			}
			p.records[index] = selected
			for _, record := range selected {
				if HasCIAbsenceAt(p.check, head.CommitRepo(), head.HeadSHA, record.CommitRepo()) {
					if p.fallbackHeads == nil {
						p.fallbackHeads = make(map[CiHeadKey]bool)
					}
					p.fallbackHeads[ciHeadKeyOf(head.CommitRepo(), head.HeadSHA)] = true
				}
			}
		}
		// A record lists GitHub's check runs where main lists them: in the ordinary CI repository of
		// a pull request row the check is decided at (p.listings). Another row at the same commit,
		// such as a merged fork's pull request beside the parent's open one, reads its stored record.
		// Where main decided a scoped check at another row (p.mainListings), such as the fork's merged
		// pull request beside the parent's open one whose head is the fork's commit, the record lists
		// only where the listener holds none of it (withUnrecordedHeads).
		for index, head := range p.heads {
			subject := ciHeadKeyOf(head.CommitRepo(), head.HeadSHA)
			for _, record := range p.records[index] {
				key := record.readKey()
				if record.ordinary && !p.fallbackHeads[subject] && !cichecks.IsWholeSuiteJob(p.name) {
					switch {
					case p.listings.lists(subject, record.CommitRepo()):
						ordinaryHeads[key.head] = true
					case p.mainListings.lists(subject, record.CommitRepo()):
						unrecordedHeads[key.head] = true
					}
				}
				if _, held := headIndex[key]; !held {
					headIndex[key] = len(heads)
					heads = append(heads, record)
				}
				if record.ordinary {
					heads[headIndex[key]].ordinary = true
				}
			}
		}
	}
	asked := slices.Sorted(maps.Keys(names))
	var atHeads []ciAtHead
	switch {
	case len(heads) == 0:
	case event:
		atHeads, err = s.readCIRecordAt(ctx, reader, issueKey, heads, asked, gate)
	case gate != nil:
		atHeads, err = s.readCIRecordsAt(ctx, reader, issueKey, heads, asked, gate, bridgeSubjects)
		gate.ListenerHeads = len(heads)
	default:
		atHeads, err = s.readCIAtHeads(ctx, reader, issueKey, heads, asked, ordinaryHeads, unrecordedHeads, listenerPulls)
	}
	if err != nil {
		return nil, err
	}
	answers := make(map[string]map[CiHeadKey]*model.CheckCI, len(proved))
	reader.ciFallbackRepos = make(map[string]map[CiHeadKey][]string)
	supersessions := ciSupersessionReads{proved: proved}
	type diagnosticKey struct {
		record   ciRecordReadKey
		name     string
		fallback bool
	}
	var diagnostics map[diagnosticKey]bool
	logCannotDecide := func(record ciRecordSelection, name string, fallback bool, selected cichecks.Answer, pulls []int, gap string) {
		if gate == nil || event {
			return
		}
		key := diagnosticKey{record.readKey(), name, fallback}
		if diagnostics[key] {
			return
		}
		if gap == "" {
			gap = "suite facts missing"
		}
		if fact, ok := ciRecordCannotDecide(selected, gap); ok {
			s.Log().Info("dispatch: merge gate: the listener's CI record cannot decide a check", "issue", issueKey,
				"repo", record.CommitRepo(), "pull_requests", pulls, "head", record.HeadSHA, "check_run", name, "fact", fact,
				"missing_suites", selected.Missing, "detail", selected.Detail)
			if diagnostics == nil {
				diagnostics = make(map[diagnosticKey]bool)
			}
			diagnostics[key] = true
		}
	}
	var gateKey *CiHeadKey
	if reader.gateHeads != nil {
		_, key, err := reader.namedBasis(ctx, issueKey)
		if err != nil {
			return nil, err
		}
		gateKey = key
	}
	for _, p := range proved {
		if p.unordered {
			detail := fmt.Sprintf("Dispatch holds no time of merge for a merged pull request of %s, so it cannot tell which of them merged last, and read no head.", ciIssueIn(issueKey, p.repo))
			if reader.at == NoCommitNamed && len(p.check.Branches) != 0 {
				detail = fmt.Sprintf("Dispatch holds no time of merge for a merged pull request on the check's branches%s, so it cannot tell which merged last, and read no head.", ciInRepo(p.repo))
			}
			p.check.CI = CiUnconcluded(*p.check, p.name, nil, model.CIStateUnread, CiCaseReadFailed, detail, words)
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
			p.check.CI = CiUnconcluded(*p.check, p.name, nil, model.CIStateNoResult, ciCaseNoHead,
				detail, words)
			p.check.CI.Repo = p.repo
			continue
		}
		read := func(head delivery.NewestHead, record ciRecordSelection) (CheckStateCI, error) {
			key := ciHeadKeyOf(head.CommitRepo(), head.HeadSHA)
			recordKey := record.readKey()
			at := &atHeads[headIndex[recordKey]]
			fallback := p.fallbackHeads[key]
			matchFallback := func(answer CheckStateCI) CheckStateCI {
				if answer.Ci == nil && !HasCIAbsenceAt(p.check, key.repo, key.commit, record.CommitRepo()) {
					answer.Ci = CiUnconcluded(*p.check, p.name, &head, model.CIStateNoResult, CiCaseAbsent,
						"This CI record does not verify a stored result at this head.", words)
					answer.FallbackRepos = nil
				}
				return answer
			}
			unreadCase := cmp.Or(at.undecided, CiCaseReadFailed)
			if !fallback && cichecks.IsWholeSuiteJob(p.name) {
				return CheckStateCI{Ci: CiUnconcluded(*p.check, p.name, &head, model.CIStateNoResult, CiCaseAbsent,
					WholeCIJobAbsentText, words)}, nil
			}
			selected := at.answers[p.name]
			listed := at.listed && at.read.Err == nil && (!fallback || len(record.choice.Siblings) == 0)
			if fallback && !event && at.mapErr == nil {
				subject, found := bridgeSubjects[key]
				if !found {
					return bridgeUnreadCase(*p.check, p.name, head, "Dispatch has no verified listener record for this head in the requested read.", words, unreadCase), nil
				}
				if gate == nil {
					pulls := listenerPulls.ForChoice(record.choice, subject.PullRequests)
					subject = CheckStateHead{Repo: record.CommitRepo(), Sha: head.HeadSHA, PullRequests: pulls,
						KeepExpired: !slices.ContainsFunc(pulls, func(pr CheckStatePullRequest) bool { return !pr.IsFormer })}
				} else {
					subject = subject.recordAt(record.CommitRepo())
					if gate.Heads != nil {
						subject.KeepExpired = !at.recordOpen
					}
				}
				answer, err := s.readBridgeCIAt(ctx, subject, at, *p.check, p.name, head, record.NewestHead, listed, gate == nil, &supersessions, words, unreadCase)
				if err != nil {
					return CheckStateCI{}, err
				}
				if gate != nil && answer.cannotDecide.Case != "" {
					logCannotDecide(record, p.name, true, answer.cannotDecide,
						at.bridgePulls, at.bucket.gap(s.Deps.CIRecords == nil))
				}
				answer.Missing = answer.Ci != nil && answer.Ci.State == model.CIStateUnread && at.bucket.Missing
				return matchFallback(answer), nil
			}
			switch {
			case at.mapErr != nil:
				return bridgeUnreadCase(*p.check, p.name, head, ciMapUnreadDetail(head, at.mapErr), words, CiCaseReadFailed), nil
			case at.read.Err != nil:
				return bridgeUnreadCase(*p.check, p.name, head, text.HeadRunes(ciUnreadDetail(head, at.read.Err), CiUnreadDetailRunes), words, ciCaseUnreadable), nil
			case at.recordErr != nil:
				detail := ciRecordUnreadDetail(record.CommitRepo()+"#"+strconv.Itoa(record.Number), head.HeadSHA, at.recordErr)
				return bridgeUnreadCase(*p.check, p.name, head, text.HeadRunes(detail, CiUnreadDetailRunes), words, CiCaseReadFailed), nil
			}
			if at.undecided == ciCaseRecordUndecided {
				logCannotDecide(record, p.name, false, selected, at.recordPulls, at.recordGap)
			}
			if fallback {
				bridge, err := EventBridgeCIAnswer(ctx, s.Deps.Store.Pool, at.absenceVerified, selected, at.read.ByID, *p.check, p.name, head, record.CommitRepo(), false, &supersessions, words, unreadCase)
				bridge.Missing = at.missing
				return matchFallback(bridge), err
			}
			answer, result := CiAnswerOfSelection(*p.check, p.name, head, selected, at.read.ByID, words, unreadCase)
			if gate != nil && answer.Case == CiCaseAbsent {
				gate.noteAbsent(p.check.BlockID, selected.CIOKProvesNothing)
			}
			return CheckStateCI{Ci: answer, Result: result, Missing: at.missing}, nil
		}
		selectedAt := make(map[CiHeadKey]CheckStateCI, len(p.heads))
		for index, head := range p.heads {
			if gate != nil && gate.skips(reader.at, head) {
				continue
			}
			key := ciHeadKeyOf(head.CommitRepo(), head.HeadSHA)
			merge := func(answer CheckStateCI) {
				if prior, held := selectedAt[key]; held {
					answer = CombineCIAnswer(prior, answer)
				}
				selectedAt[key] = answer
			}
			if len(p.records[index]) == 0 {
				merge(bridgeUnreadCase(*p.check, p.name, head, CiScopedRecordMissing, words, CiCaseReadFailed))
			}
			for _, record := range p.records[index] {
				answer, err := read(head, record)
				if err != nil {
					return nil, err
				}
				if gate == nil && record.listener && len(record.choice.Siblings) > 0 && !cichecks.IsWholeSuiteJob(p.name) {
					at := &atHeads[headIndex[record.readKey()]]
					if at.mapErr == nil {
						failures, _, err := ReadListenerSiblingFailures(ctx, s.Deps.CIRecords, record.NewestHead, record.choice.Siblings, at.ciMap, []string{p.name})
						if failure, found := failures[p.name]; found {
							answer = CombineCIAnswer(answer, failure.Answer(*p.check, p.name, head, words))
						} else if err != nil {
							detail := ciRecordUnreadDetail(record.CommitRepo(), head.HeadSHA, err)
							answer = CombineCIAnswer(answer, bridgeUnreadCase(*p.check, p.name, head, detail, words, CiCaseReadFailed))
						}
					}
				}
				merge(answer)
			}
		}
		atHead := make(map[CiHeadKey]*model.CheckCI, len(selectedAt))
		fallbackRepos := make(map[CiHeadKey][]string)
		for key, answer := range selectedAt {
			atHead[key] = answer.Ci
			if answer.Ci == nil && len(answer.FallbackRepos) > 0 {
				fallbackRepos[key] = answer.FallbackRepos
			}
			if answer.Result != nil {
				p.check.Results = append(p.check.Results, *answer.Result)
			}
		}
		annotateBridgeCI(p.check.Results, atHead, fallbackRepos)
		reader.ciFallbackRepos[p.check.BlockID] = fallbackRepos
		p.check.Results = newestResultsFirst(p.check.Results)
		p.check.CI = gateCI(gateKey, atHead, ciAt(*p.check, p.name, reader.at, p.heads, atHead, words))
		answers[p.check.BlockID] = atHead
	}
	return answers, nil
}

type ciAtHead struct {
	skipped         bool
	listed          bool
	mapErr          error
	ciMap           cichecks.Map
	absenceVerified bool
	missing         bool
	bucket          *HeadCIRecords
	read            core.CiHeadRead
	recordErr       error
	answers         map[string]cichecks.Answer
	recordPulls     []int
	recordOpen      bool
	bridgePulls     []int
	recordGap       string
	undecided       string
}

func (*CiGate) skips(at string, head delivery.NewestHead) bool {
	return head.HeadSHA != at
}

func (s *Server) ciAtHeadsOf(ctx context.Context, at string, heads []ciRecordSelection, gate *CiGate) ([]ciAtHead, map[string]cichecks.Map, int, error) {
	atHeads := make([]ciAtHead, len(heads))
	var repos []string
	read := 0
	for index, head := range heads {
		if gate != nil && gate.skips(at, head.NewestHead) {
			atHeads[index].skipped = true
			continue
		}
		read++
		if key := refs.RepoKey(head.CommitRepo()); !slices.Contains(repos, key) {
			repos = append(repos, key)
		}
	}
	if read == 0 {
		return atHeads, nil, 0, nil
	}
	ciMaps, err := cichecks.ReadHeads(ctx, s.Deps.Store.Pool, repos)
	if err != nil {
		for index := range atHeads {
			if !atHeads[index].skipped {
				atHeads[index].mapErr = err
			}
		}
	}
	for index, head := range heads {
		atHeads[index].ciMap = ciMaps[refs.RepoKey(head.CommitRepo())]
	}
	return atHeads, ciMaps, read, err
}

func (s *Server) readCIRecordAt(ctx context.Context, reader *ComparisonReader, issueKey string, heads []ciRecordSelection, asked []string, gate *CiGate) ([]ciAtHead, error) {
	atHeads, ciMaps, read, err := s.ciAtHeadsOf(ctx, reader.at, heads, gate)
	if read == 0 {
		return atHeads, nil
	}
	var counts accesslog.CIHeads
	defer func() { accesslog.NoteCIHeads(ctx, counts) }()
	if err != nil {
		counts.Failed = read
		return atHeads, nil
	}
	attributed, err := reader.attributedHeads(ctx, issueKey)
	if err != nil {
		return nil, err
	}
	asks := make([]cievents.HeadRef, 0, read)
	for index, head := range heads {
		if !atHeads[index].skipped {
			asks = append(asks, cievents.HeadRef{Repo: head.CommitRepo(), SHA: head.HeadSHA})
		}
	}
	records, err := s.Deps.CiEvidence().ReadHeads(ctx, asks)
	for index, record := range heads {
		head := record.NewestHead
		at := &atHeads[index]
		if at.skipped {
			continue
		}
		if err != nil {
			at.recordErr = err
			counts.Failed++
			continue
		}
		recorded := records[0]
		records = records[1:]
		switch {
		case !recorded.Known:
			counts.Unknown++
		case recorded.Whole():
			counts.Whole++
		default:
			counts.NotWhole++
		}
		at.missing = !recorded.Known
		at.absenceVerified = EventAbsenceVerified(recorded)
		at.answers, at.read.ByID = CiSelect(recorded, s.Deps.DispatchChecks, ciMaps[refs.RepoKey(head.CommitRepo())], asked, ciOpenCurrent(head, attributed), head)
		if gate != nil {
			at.undecided = ciCaseRecordUndecided
			s.logEventRecordCannotDecide(issueKey, head, at.answers)
		}
	}
	return atHeads, nil
}

func ciRecordCannotDecide(answer cichecks.Answer, gap string) (string, bool) {
	switch {
	case answer.Case == cichecks.CaseAmbiguous && answer.AttemptsUnrecorded:
		return "earlier attempts not recorded", true
	case answer.Case == cichecks.CaseReadFailed:
		return gap, true
	}
	return "", false
}

func (s *Server) logEventRecordCannotDecide(issueKey string, head delivery.NewestHead, answers map[string]cichecks.Answer) {
	for _, name := range slices.Sorted(maps.Keys(answers)) {
		if fact, ok := ciRecordCannotDecide(answers[name], "a gap of the record"); ok {
			s.Log().Info("dispatch: merge gate: Dispatch's CI record cannot decide a check", "issue", issueKey,
				"repo", head.CommitRepo(), "head", head.HeadSHA, "check_run", name, "fact", fact, "detail", answers[name].Detail)
		}
	}
}

// ciOpenCurrent reports whether an open pull request has its head at head: a row at head's commit
// whose commit repository or own repository is head's (a parent's pull request, whose CI record a
// read takes: ciRecordHeads).
func ciOpenCurrent(head delivery.NewestHead, attributed []delivery.AttributedHead) bool {
	return slices.ContainsFunc(attributed, func(row delivery.AttributedHead) bool {
		return row.Open && ciRowAt(row, head)
	})
}

func ciRowAt(row delivery.AttributedHead, head delivery.NewestHead) bool {
	return row.HeadSHA == head.HeadSHA && row.Names(head.CommitRepo())
}

func (s *Server) readCIRecordsAt(ctx context.Context, reader *ComparisonReader, issueKey string, heads []ciRecordSelection, asked []string, gate *CiGate, bridgeSubjects map[CiHeadKey]CheckStateHead) ([]ciAtHead, error) {
	atHeads, ciMaps, read, err := s.ciAtHeadsOf(ctx, reader.at, heads, gate)
	if read == 0 || err != nil {
		return atHeads, nil
	}
	attributed, err := reader.attributedHeads(ctx, issueKey)
	if err != nil {
		return nil, err
	}
	for index, head := range heads {
		if atHeads[index].skipped {
			continue
		}
		s.readListenerCIAt(ctx, &atHeads[index], head, attributed, asked, ciMaps, bridgeSubjects, gate, nil)
	}
	return atHeads, nil
}

func (s *Server) readListenerCIAt(ctx context.Context, at *ciAtHead, record ciRecordSelection, attributed []delivery.AttributedHead, asked []string, ciMaps map[string]cichecks.Map, bridgeSubjects map[CiHeadKey]CheckStateHead, gate *CiGate, recordPulls []CheckStatePullRequest) {
	head := record.NewestHead
	subject := bridgeSubjects[ciHeadKeyOf(head.CommitRepo(), head.HeadSHA)]
	scoped := gate != nil && gate.Heads != nil
	if scoped {
		subject = CheckStateHead{}
		repo := head.CommitRepo()
		if record.legacyAlias != nil {
			attributed = []delivery.AttributedHead{*record.legacyAlias}
		} else {
			attributed = slices.DeleteFunc(slices.Clone(attributed), func(row delivery.AttributedHead) bool {
				return !strings.EqualFold(row.Repo, repo)
			})
			for key, bridge := range bridgeSubjects {
				if key.commit != head.HeadSHA {
					continue
				}
				for _, pr := range bridge.PullRequests {
					if strings.EqualFold(pr.RowRepo, repo) {
						subject.PullRequests = append(subject.PullRequests, pr)
					}
				}
			}
			slices.SortFunc(subject.PullRequests, func(a, b CheckStatePullRequest) int {
				return cmp.Compare(a.Number, b.Number)
			})
		}
	}
	if gate == nil {
		subject.PullRequests = recordPulls
	}
	var pulls ciPulls
	if scoped {
		pulls = ciPullsFromRows(head, attributed, ciRowAt)
		if len(pulls.numbers) == 0 {
			number := head.Number
			if len(subject.PullRequests) > 0 && !slices.ContainsFunc(subject.PullRequests, func(pr CheckStatePullRequest) bool {
				return pr.Number == number
			}) {
				number = subject.PullRequests[0].Number
			}
			pulls.numbers = []int{number}
		}
	} else {
		pulls = ciPullsAt(head, attributed)
	}
	numbers := ciRecordNumbers(pulls.numbers, subject)
	if len(numbers) > 0 && !slices.Contains(numbers, head.Number) {
		head.Number = numbers[0]
	}
	var recorded ciRecordedHead
	var bucket HeadCIRecords
	owner, repo, recordErr := refs.SplitGitHubRepo(head.CommitRepo())
	if recordErr != nil {
		bucket = HeadCIRecordsOf(nil, recordErr)
	} else {
		if gate != nil {
			gate.noteRecords(owner, repo, numbers, head.HeadSHA)
		}
		if s.Deps.CIRecords == nil {
			bucket = HeadCIRecords{Problem: "Dispatch runs with no CI bucket, so it holds no verified listener record."}
		} else {
			var reads []CiRecordRead
			reads, recordErr = ReadCIRecords(ctx, s.Deps.CIRecords, owner, repo, pulls.numbers, head.HeadSHA)
			if recordErr == nil {
				recorded = CiRecordedHeadOf(reads)
			}
			extra, extraErr := ReadCIRecords(ctx, s.Deps.CIRecords, owner, repo, numbers[len(pulls.numbers):], head.HeadSHA)
			bucket = HeadCIRecordsOf(append(reads, extra...), errors.Join(recordErr, extraErr))
		}
	}
	at.bucket = &bucket
	at.missing = bucket.Missing
	if gate != nil {
		at.undecided = ciCaseRecordUndecided
	}
	if note := CiRecordNote(head, pulls.numbers, s.Deps.CIRecords == nil, recorded, recordErr); note != "" {
		if recordErr != nil && gate != nil {
			at.undecided = CiCaseReadFailed
		}
		at.answers = make(map[string]cichecks.Answer, len(asked))
		for _, name := range asked {
			at.answers[name] = cichecks.Answer{Case: cichecks.CaseReadFailed, Detail: note}
		}
	} else {
		at.answers, at.read.ByID = CiSelectRecorded(recorded, ciMaps[refs.RepoKey(head.CommitRepo())], asked, len(pulls.open) > 0, head)
	}
	at.recordPulls = pulls.numbers
	at.recordOpen = len(pulls.open) > 0
	at.bridgePulls = numbers
	at.recordGap = ciRecordGap(recorded, s.Deps.CIRecords == nil, true)
}

func ciRecordGap(recorded ciRecordedHead, noBucket, whole bool) string {
	switch {
	case noBucket:
		return "no CI bucket"
	case recorded.Overflowed:
		return "record overflowed"
	case !recorded.Found:
		return "no record"
	case whole && !recorded.RunsWhole:
		return "runs not whole"
	}
	return ""
}

func CiSelectRecorded(recorded ciRecordedHead, ciMap cichecks.Map, names []string, current bool, head delivery.NewestHead) (map[string]cichecks.Answer, map[int64]*core.CiRun) {
	input, byID := CiRecordedSelectionInput(recorded, ciMap, names, current, head)
	return cichecks.Select(input, names), byID
}

func CiRecordedSelectionInput(recorded ciRecordedHead, ciMap cichecks.Map, names []string, current bool, head delivery.NewestHead) (cichecks.Head, map[int64]*core.CiRun) {
	wanted := map[string]string{}
	for name := range ciMap.RunNames(names) {
		wanted[contracts.CheckNameKey(name)] = name
	}
	var runs []cichecks.Run
	byID := map[int64]*core.CiRun{}
	for _, run := range recorded.Runs {
		if name, ok := wanted[run.Name]; ok {
			run.Name = name
			runs = append(runs, run)
			byID[run.ID] = ciRunOfSelection(run)
		}
	}
	return cichecks.Head{Map: ciMap, Runs: runs, Suites: recorded.Suites, OpenCurrent: current,
		RunsWhole: recorded.RunsWhole, Repo: head.CommitRepo(), Place: ciHeadPlace(head)}, byID
}

func (s *Server) readCIAtHeads(ctx context.Context, reader *ComparisonReader, issueKey string, records []ciRecordSelection, asked []string, ordinaryHeads, unrecordedHeads map[CiHeadKey]bool, recordPulls CiRecordPullRequests) ([]ciAtHead, error) {
	atHeads, ciMaps, _, err := s.ciAtHeadsOf(ctx, reader.at, records, nil)
	if err != nil {
		return atHeads, nil
	}
	attributed, err := reader.attributedHeads(ctx, issueKey)
	if err != nil {
		return nil, err
	}
	ordinaryHeads = s.withUnrecordedHeads(ctx, records, attributed, ordinaryHeads, unrecordedHeads, recordPulls)
	heads := make([]delivery.NewestHead, len(records))
	for index, record := range records {
		heads[index] = record.NewestHead
	}
	reads := reader.readCIHeads(ctx, heads, asked, ciMaps, ordinaryHeads)
	var wholeReads []delivery.CIWholeRead
	primaryReads := make(map[CiHeadKey]bool)
	for index, head := range heads {
		key := ciHeadKeyOf(head.CommitRepo(), head.HeadSHA)
		record := records[index]
		rows := slices.DeleteFunc(slices.Clone(attributed), func(row delivery.AttributedHead) bool {
			return !strings.EqualFold(row.Repo, head.CommitRepo()) && !record.choice.HasPull(row.Repo, row.Number)
		})
		if !record.ordinary || !ordinaryHeads[key] {
			s.readListenerCIAt(ctx, &atHeads[index], record, rows, asked, ciMaps, nil, nil, recordPulls[key])
			continue
		}
		schedule := !primaryReads[key]
		primaryReads[key] = true
		read := reads[index]
		atHeads[index].read = read
		atHeads[index].listed = true
		if read.Err != nil {
			continue
		}
		// Main's read of the issue's heads returned no row it did not hold (OutsideMain), so such a
		// row neither opens the commit's CI nor takes a whole read main did not ask.
		pulls := ciPullsFromRows(head, attributed, func(row delivery.AttributedHead, head delivery.NewestHead) bool {
			return !row.OutsideMain && row.HeadSHA == head.HeadSHA && strings.EqualFold(ciOrdinaryRepo(row), head.CommitRepo())
		})
		if !slices.Contains(pulls.numbers, head.Number) {
			pulls.numbers = append(pulls.numbers, head.Number)
		}
		numbers := ciRecordNumbers(pulls.numbers, CheckStateHead{PullRequests: recordPulls[key]})
		owner, repo, _ := refs.SplitGitHubRepo(head.CommitRepo())
		recordReads, recordErr := ReadCIRecords(ctx, s.Deps.CIRecords, owner, repo, pulls.numbers, head.HeadSHA)
		var recorded ciRecordedHead
		if recordErr == nil {
			recorded = CiRecordedHeadOf(recordReads)
		}
		extra, extraErr := ReadCIRecords(ctx, s.Deps.CIRecords, owner, repo, numbers[len(pulls.numbers):], head.HeadSHA)
		bucket := HeadCIRecordsOf(append(recordReads, extra...), errors.Join(recordErr, extraErr))
		atHeads[index].bucket = &bucket
		atHeads[index].bridgePulls = numbers
		answers := cichecks.Select(cichecks.Head{
			Map: ciMaps[refs.RepoKey(head.CommitRepo())], Runs: read.Runs, Suites: recorded.Suites,
			OpenCurrent: len(pulls.open) > 0, RunsWhole: true, Repo: head.CommitRepo(), Place: ciHeadPlace(head),
		}, asked)
		if note := CiRecordNote(head, pulls.numbers, s.Deps.CIRecords == nil, recorded, recordErr); note != "" {
			for name, answer := range answers {
				if answer.Case == cichecks.CaseReadFailed {
					answer.Detail += " " + note
					answers[name] = answer
				}
			}
		}
		atHeads[index].answers = answers
		if !schedule || reader.ReadOnly || s.Deps.CIRecords == nil || len(pulls.open) == 0 {
			continue
		}
		open, _ := ciOpenRowOf(pulls, head)
		if recordErr == nil && !recorded.Overflowed && ciListsUnheldSuite(read.Runs, recorded.HeldSuites) {
			wholeReads = append(wholeReads, delivery.CIWholeRead{Repo: open.Repo, Number: open.Number, SHA: head.HeadSHA, ListingRepo: head.CommitRepo()})
		}
	}
	reader.WholeReads = wholeReads
	return atHeads, nil
}

// withUnrecordedHeads is ordinaryHeads with each head of unrecorded whose listener record the read
// cannot take whole: none held at the head's pull requests, one that overflowed or does not hold
// the head's runs whole (ciRecordGap), a failed read, or no CI bucket. Those heads list GitHub's
// check runs, once each (readCIHeads), as main listed them where it decided the check at another
// row (mainScopedListings); a head whose whole record the listener holds reads it and asks GitHub
// nothing. The listener reads ask GitHub nothing.
func (s *Server) withUnrecordedHeads(ctx context.Context, records []ciRecordSelection, attributed []delivery.AttributedHead, ordinaryHeads, unrecordedHeads map[CiHeadKey]bool, recordPulls CiRecordPullRequests) map[CiHeadKey]bool {
	if len(unrecordedHeads) == 0 {
		return ordinaryHeads
	}
	listed := maps.Clone(ordinaryHeads)
	if listed == nil {
		listed = make(map[CiHeadKey]bool)
	}
	probed := make(map[CiHeadKey]bool)
	for _, record := range records {
		head := record.NewestHead
		key := ciHeadKeyOf(head.CommitRepo(), head.HeadSHA)
		if !record.ordinary || !unrecordedHeads[key] || listed[key] || probed[key] {
			continue
		}
		probed[key] = true
		rows := slices.DeleteFunc(slices.Clone(attributed), func(row delivery.AttributedHead) bool {
			return !strings.EqualFold(row.Repo, head.CommitRepo()) && !record.choice.HasPull(row.Repo, row.Number)
		})
		pulls := ciPullsAt(head, rows)
		numbers := ciRecordNumbers(pulls.numbers, CheckStateHead{PullRequests: recordPulls[key]})
		owner, repo, err := refs.SplitGitHubRepo(head.CommitRepo())
		if err != nil || s.Deps.CIRecords == nil {
			listed[key] = true
			continue
		}
		reads, err := ReadCIRecords(ctx, s.Deps.CIRecords, owner, repo, numbers, head.HeadSHA)
		if err != nil || ciRecordGap(CiRecordedHeadOf(reads), false, true) != "" {
			listed[key] = true
		}
	}
	return listed
}

func ciOrdinaryRepo(row delivery.AttributedHead) string {
	return cmp.Or(row.CIOrdinaryRepo, row.Repo)
}

// ciOpenRowOf is the open pull request row of head whose whole-read request a read asks or
// clears: the row of head's own number where the read holds it, else the first open row.
func ciOpenRowOf(pulls ciPulls, head delivery.NewestHead) (delivery.AttributedHead, bool) {
	if len(pulls.open) == 0 {
		return delivery.AttributedHead{}, false
	}
	open := pulls.open[0]
	if i := slices.IndexFunc(pulls.open, func(row delivery.AttributedHead) bool { return row.Number == head.Number }); i >= 0 {
		open = pulls.open[i]
	}
	return open, true
}

type ciPulls struct {
	numbers []int
	open    []delivery.AttributedHead
}

func ciPullsAt(head delivery.NewestHead, attributed []delivery.AttributedHead) ciPulls {
	pulls := ciPullsFromRows(head, attributed, ciRowAt)
	if !slices.Contains(pulls.numbers, head.Number) {
		pulls.numbers = append(pulls.numbers, head.Number)
	}
	return pulls
}

func ciPullsFromRows(head delivery.NewestHead, attributed []delivery.AttributedHead, matches func(delivery.AttributedHead, delivery.NewestHead) bool) ciPulls {
	var pulls ciPulls
	for _, row := range attributed {
		if !matches(row, head) {
			continue
		}
		if !slices.Contains(pulls.numbers, row.Number) {
			pulls.numbers = append(pulls.numbers, row.Number)
		}
		if row.Open && !slices.ContainsFunc(pulls.open, func(open delivery.AttributedHead) bool {
			return open.Number == row.Number && strings.EqualFold(open.Repo, row.Repo)
		}) {
			pulls.open = append(pulls.open, row)
		}
	}
	return pulls
}

type ciRecordSelection struct {
	delivery.NewestHead
	legacyAlias  *delivery.AttributedHead
	choice       CiRecordChoice
	supplemental bool
	listener     bool
	ordinary     bool
}

type ciRecordReadKey struct {
	head         CiHeadKey
	number       int
	legacyPull   string
	supplemental bool
}

func (r ciRecordSelection) readKey() ciRecordReadKey {
	key := ciRecordReadKey{head: ciHeadKeyOf(r.CommitRepo(), r.HeadSHA)}
	if r.listener {
		key.number = r.Number
		if alias := r.choice.alias; alias.Repo != "" {
			key.legacyPull = ciPullKey(alias.Repo, alias.Number)
		}
		key.supplemental = r.supplemental
	}
	return key
}

type ciRecordHeads struct {
	reader                *ComparisonReader
	issueKey              string
	inGate                bool
	evidence              cievents.Reader
	listener              bool
	namedFallbackSubjects map[CiHeadKey]CheckStateHead
	rows                  []delivery.AttributedHead
	rowsRead              bool
	known                 map[CiHeadKey]bool
}

const CiScopedRecordMissing = "Dispatch holds no pull request that identifies the check's CI repository at this commit."

func (r *ciRecordHeads) of(ctx context.Context, head delivery.NewestHead, scope string, check displaymodel.CheckBlock) (ciRecordSelection, error) {
	records, err := r.selections(ctx, head, scope, check)
	if len(records) == 0 {
		return ciRecordSelection{}, err
	}
	return records[0], err
}

func (r *ciRecordHeads) selections(ctx context.Context, head delivery.NewestHead, scope string, check displaymodel.CheckBlock) ([]ciRecordSelection, error) {
	if !r.rowsRead {
		rows, err := r.reader.attributedHeads(ctx, r.issueKey)
		if err != nil {
			return nil, err
		}
		r.rows, r.rowsRead = rows, true
	}
	filterBranches := check.When == docs.CheckWhenBeforeMerge && (r.reader.at == NoCommitNamed || r.inGate)
	var candidates []delivery.NewestHead
	open := map[string]bool{}
	ordinaryRepos := map[string]string{}
	heldAtCommit := false
	for _, row := range r.rows {
		if row.HeadSHA == head.HeadSHA && strings.EqualFold(row.CommitRepo(), head.CommitRepo()) {
			heldAtCommit = heldAtCommit || row.Number == head.Number && strings.EqualFold(row.Repo, head.Repo)
			if filterBranches && !slices.Contains(
				r.reader.appliesTo(r.issueKey, row.Repo, row.HeadRepo, row.ApplicabilityBranch(), row.HeadRef), check.BlockID) {
				continue
			}
			candidates = append(candidates, row.Newest())
			open[ciPullKey(row.Repo, row.Number)] = open[ciPullKey(row.Repo, row.Number)] || row.Open
			ordinaryRepos[ciPullKey(row.Repo, row.Number)] = ciOrdinaryRepo(row)
		}
	}
	current := func(candidate delivery.NewestHead) bool { return open[ciPullKey(candidate.Repo, candidate.Number)] }
	if !heldAtCommit {
		subject, found := r.namedFallbackSubjects[ciHeadKeyOf(head.CommitRepo(), head.HeadSHA)]
		switch {
		case found && HasCIAbsenceAt(&check, subject.Repo, subject.Sha, head.Repo, scope):
			candidates, current = CiRecordCandidates(subject)
		case !strings.EqualFold(head.CommitRepo(), head.Repo) && head.Number != 0:
			candidates = []delivery.NewestHead{head}
			open[ciPullKey(head.Repo, head.Number)] = true
		}
	}
	row, target := r.gateRow(head)
	if target {
		head = row.Newest()
		candidates = []delivery.NewestHead{head}
	}
	hasFact := func(repo string) (bool, error) {
		if r.evidence == nil {
			if !r.listener {
				return false, nil
			}
			return r.fact(ctx, repo, head.HeadSHA, candidates)
		}
		key := ciHeadKeyOf(repo, head.HeadSHA)
		if fact, held := r.known[key]; held {
			return fact, nil
		}
		fact, err := r.fact(ctx, repo, head.HeadSHA, candidates)
		if err != nil {
			return true, err
		}
		if r.known == nil {
			r.known = make(map[CiHeadKey]bool)
		}
		r.known[key] = fact
		return fact, nil
	}
	choices := SelectCIRecords(head, scope, candidates, nil, current, hasFact)
	ordinaryRepo := func(row delivery.NewestHead) string { return ordinaryRepos[ciPullKey(row.Repo, row.Number)] }
	if r.listener && !r.inGate && scope == "" && !cichecks.IsWholeSuiteJob(docs.CheckAttributesOfBlock(check).CICheck) &&
		!slices.ContainsFunc(choices, func(choice CiRecordChoice) bool {
			return HasCIAbsenceAt(&check, head.CommitRepo(), head.HeadSHA, choice.CommitRepo())
		}) {
		choices = selectCIRecords(head, scope, candidates, nil, current, hasFact, ordinaryRepo)
	}
	selected := make([]ciRecordSelection, 0, len(choices))
	for index, choice := range choices {
		if r.inGate && index > 0 {
			break
		}
		record := ciRecordSelection{NewestHead: choice.NewestHead, choice: choice, supplemental: index > 0, listener: r.listener}
		// The record is ordinary where it is the ordinary CI record of one of its rows, or of a row
		// that only names it (a sibling): a parent's pull request read through the fork, beside the
		// parent's open one at the fork's commit, was main's row of the fork, and main listed the
		// fork's check runs where it decided the check there (p.listings, p.mainListings).
		record.ordinary = slices.ContainsFunc(choice.Rows, func(row delivery.NewestHead) bool {
			return strings.EqualFold(choice.CommitRepo(), ordinaryRepo(row))
		}) || slices.ContainsFunc(choice.Siblings, func(sibling CiListenerSibling) bool {
			return strings.EqualFold(choice.CommitRepo(), ordinaryRepos[ciPullKey(sibling.repo, sibling.number)])
		})
		if r.listener && target && choice.alias.Repo != "" {
			record.legacyAlias = &row
		}
		selected = append(selected, record)
	}
	return selected, nil
}

// fact reports whether the parent's event record holds check evidence at sha, or, before the
// switch, a pull request keyed under repo is one the App is installed on (ListenerCIFacts).
func (r *ciRecordHeads) fact(ctx context.Context, repo, sha string, candidates []delivery.NewestHead) (bool, error) {
	if r.evidence != nil {
		return ParentCheckEvidence(ctx, r.evidence, repo, sha)
	}
	fact, err := ListenerCIFacts(ctx, r.reader.server.Deps.Store.Pool, candidates)(repo)
	if err != nil {
		r.reader.server.Log().Warn("dispatch: could not read the CI record's repository", "repo", repo, "head", sha, "error", err)
	}
	return fact, err
}

func ciPullKey(repo string, number int) string {
	return strings.ToLower(repo) + "#" + strconv.Itoa(number)
}

// gateRow is, in the gate's read, the row of the pull request the gate reads for (its repository and
// number) where that row's head is head, at the gate's commit; false in every other read and at
// every other head.
func (r *ciRecordHeads) gateRow(head delivery.NewestHead) (delivery.AttributedHead, bool) {
	g := r.reader.gateHeads
	if g == nil || head.HeadSHA != r.reader.at {
		return delivery.AttributedHead{}, false
	}
	for _, row := range r.rows {
		if row.Number == g.Number && strings.EqualFold(row.Repo, g.Repo) && row.HeadSHA == head.HeadSHA &&
			strings.EqualFold(row.CommitRepo(), head.CommitRepo()) {
			return row, true
		}
	}
	return delivery.AttributedHead{}, false
}

type CiListenerSibling struct {
	repo    string
	number  int
	current bool
}

type CiRecordChoice struct {
	delivery.NewestHead
	Rows     []delivery.NewestHead `json:"-" dispatch:"private"`
	alias    delivery.NewestHead
	Siblings []CiListenerSibling `json:"-" dispatch:"private"`
}

func (r CiRecordChoice) HasPull(repo string, number int) bool {
	return slices.ContainsFunc(r.Rows, func(row delivery.NewestHead) bool {
		return row.Number == number && strings.EqualFold(row.Repo, repo)
	})
}

// SelectCIRecords groups eligible pull requests by CI repository, preferring current rows and
// then low pull request numbers. A read-through row can supply the selected legacy listener key.
// Other read-through rows supply stored failure evidence only.
func SelectCIRecords(head delivery.NewestHead, scope string, candidates []delivery.NewestHead, applies, current func(delivery.NewestHead) bool,
	hasFact func(repo string) (bool, error),
) []CiRecordChoice {
	return selectCIRecords(head, scope, candidates, applies, current, hasFact, nil)
}

func selectCIRecords(head delivery.NewestHead, scope string, candidates []delivery.NewestHead, applies, current func(delivery.NewestHead) bool,
	hasFact func(repo string) (bool, error), ordinaryRepo func(delivery.NewestHead) string,
) []CiRecordChoice {
	eligible := make([]delivery.NewestHead, 0, len(candidates))
	for _, candidate := range candidates {
		if (applies == nil || applies(candidate)) && (scope == "" || candidate.Names(scope)) {
			eligible = append(eligible, candidate)
		}
	}
	if len(eligible) == 0 {
		if scope != "" && !strings.EqualFold(scope, head.CommitRepo()) {
			return nil
		}
		return []CiRecordChoice{{NewestHead: delivery.NewestHead{Repo: head.CommitRepo(), Number: head.Number, HeadSHA: head.HeadSHA}}}
	}
	slices.SortStableFunc(eligible, func(a, b delivery.NewestHead) int {
		if current != nil && current(a) != current(b) {
			if current(a) {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(a.Number, b.Number), strings.Compare(a.Repo, b.Repo))
	})
	if hasFact == nil {
		hasFact = func(string) (bool, error) { return false, nil }
	}
	parentFacts := make(map[string]bool)
	parentHasFact := func(repo string) (bool, error) {
		key := refs.RepoKey(repo)
		if fact, held := parentFacts[key]; held {
			return fact, nil
		}
		fact, err := hasFact(repo)
		parentFacts[key] = fact || err != nil
		return fact, err
	}
	var records []CiRecordChoice
	for _, row := range eligible {
		repo := row.ScopedRepo(scope)
		if scope == "" {
			repo = ""
			if ordinaryRepo != nil {
				repo = ordinaryRepo(row)
			}
			if repo == "" {
				repo = row.CIRecordRepo(parentHasFact)
			}
		}
		if strings.EqualFold(repo, head.CommitRepo()) {
			repo = head.CommitRepo()
		}
		index := slices.IndexFunc(records, func(record CiRecordChoice) bool { return strings.EqualFold(record.Repo, repo) })
		if index < 0 {
			index = len(records)
			records = append(records, CiRecordChoice{NewestHead: delivery.NewestHead{Repo: repo, Number: row.Number, HeadSHA: head.HeadSHA}})
		}
		record := &records[index]
		if !strings.EqualFold(row.Repo, repo) {
			if len(record.Rows) != 0 {
				record.Siblings = append(record.Siblings, CiListenerSibling{repo: row.Repo, number: row.Number, current: current != nil && current(row)})
				continue
			}
			record.alias = row
		}
		record.Rows = append(record.Rows, row)
	}
	return records
}

func ciRecordNumbers(numbers []int, subject CheckStateHead) []int {
	all := numbers
	for _, pr := range subject.PullRequests {
		if !slices.Contains(all, pr.Number) {
			if len(all) == len(numbers) {
				all = slices.Clone(numbers)
			}
			all = append(all, pr.Number)
		}
	}
	return all
}

func ciListsUnheldSuite(runs []cichecks.Run, held map[int64]bool) bool {
	return slices.ContainsFunc(runs, func(run cichecks.Run) bool {
		return run.AppID == cichecks.GitHubActionsAppID && run.SuiteID != 0 && !held[run.SuiteID]
	})
}

func CiRecordNote(head delivery.NewestHead, numbers []int, noBucket bool, recorded ciRecordedHead, err error) string {
	named := make([]string, len(numbers))
	for index, number := range numbers {
		named[index] = "#" + strconv.Itoa(number)
	}
	subject := head.CommitRepo() + " " + JoinAnd(named)
	switch {
	case noBucket:
		return fmt.Sprintf("Dispatch runs with no CI bucket, so it holds no record of %s at %s.", subject, head.HeadSHA)
	case err != nil:
		return fmt.Sprintf("Dispatch could not read the listener's CI record of %s at %s: %v.", subject, head.HeadSHA, err)
	case recorded.Overflowed:
		return fmt.Sprintf("The listener's CI record of %s at %s overflowed, so it holds no facts of its suites.", subject, head.HeadSHA)
	case !recorded.Found:
		return fmt.Sprintf("The listener's CI bucket holds no record of %s at %s.", subject, head.HeadSHA)
	}
	return ""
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

func ciAt(check displaymodel.CheckBlock, name, at string, heads []delivery.NewestHead, atHead map[CiHeadKey]*model.CheckCI, words LineWords) *model.CheckCI {
	if at == NoCommitNamed {
		return atHead[ciHeadKeyOf(heads[0].CommitRepo(), heads[0].HeadSHA)]
	}
	for _, head := range heads {
		if head.HeadSHA == at {
			return atHead[ciHeadKeyOf(head.CommitRepo(), head.HeadSHA)]
		}
	}
	derivedAt := make([]string, len(heads))
	for index, head := range heads {
		derivedAt[index] = "at " + ciHeadPlace(head)
	}
	ci := CiUnconcluded(check, name, nil, model.CIStateNoResult, ciCaseNotDerivedAt,
		fmt.Sprintf("Dispatch holds no result of this check at %s, since it derives the check only %s.", at, JoinAnd(derivedAt)), words)
	ci.Commit = at
	return ci
}

type CiHeadKey struct {
	repo   string
	commit string
}

func ciHeadKeyOf(repo, commit string) CiHeadKey {
	return CiHeadKey{repo: strings.ToLower(repo), commit: commit}
}

// ciListings is, for each subject head of a check (its commit repository and commit), the
// repositories main lists GitHub's check runs in for the pull request rows the head stands for:
// each row's ordinary CI repository (ciOrdinaryRepo), lowercased. Rows at one commit share one
// subject head (withCIHead), so a head can stand for two rows, such as a parent's open pull request
// and the fork's own open pull request at the fork's commit, and main lists both repositories.
type ciListings map[CiHeadKey][]string

func (l ciListings) add(head delivery.NewestHead, repo string) {
	key, repo := ciHeadKeyOf(head.CommitRepo(), head.HeadSHA), strings.ToLower(repo)
	if !slices.Contains(l[key], repo) {
		l[key] = append(l[key], repo)
	}
}

func (l ciListings) lists(head CiHeadKey, repo string) bool {
	return slices.Contains(l[head], strings.ToLower(repo))
}

func ciHeadsOf(subjects []headSubject) ([]delivery.NewestHead, ciListings) {
	named := make([]delivery.NewestHead, 0, len(subjects))
	listings := make(ciListings, len(subjects))
	for _, subject := range subjects {
		head := delivery.NewestHead{Repo: subject.repo, Number: *subject.basis.PullRequest, HeadSHA: subject.basis.Commit}
		named = append(named, head)
		// A row main did not hold reads the record Dispatch stored, as no listing of main's (ciListings).
		if !subject.outsideMain {
			listings.add(head, cmp.Or(subject.listing, subject.repo))
		}
	}
	return distinctCIHeads(named), listings
}

func distinctCIHeads(named []delivery.NewestHead) []delivery.NewestHead {
	sortCIHeads(named)
	heads := make([]delivery.NewestHead, 0, len(named))
	for _, head := range named {
		heads = withCIHead(heads, head)
	}
	return heads
}

func sortCIHeads(heads []delivery.NewestHead) {
	slices.SortFunc(heads, func(a, b delivery.NewestHead) int {
		return cmp.Or(b.Number-a.Number, strings.Compare(a.Repo, b.Repo))
	})
}

type ciHeadSet struct {
	heads    []delivery.NewestHead
	listings ciListings
	// mainListings is, for a scoped check, the listings main made at the rows it matched
	// (mainScopedListings); nil where they are listings.
	mainListings ciListings
	ordered      bool
}

// add takes row as a subject head of the set: its head, one per commit as withCIHead keeps them,
// and its ordinary CI repository as a listing (ciListings), where main held the row; a row main did
// not hold (AttributedHead.OutsideMain) reads the record Dispatch stored.
func (set *ciHeadSet) add(row delivery.AttributedHead) {
	head := row.Newest()
	set.heads = withCIHead(set.heads, head)
	if !row.OutsideMain {
		set.listings.add(head, ciOrdinaryRepo(row))
	}
}

// withNamedCommit adds every row at the named commit at to the set. Where a read scoped to scope
// matches rows main did not (mainListings), a row main matched (mainMatches) lists its repository
// only where main listed it at that commit, as main took the rows at a named commit only where it
// had their order (mainScopedListings); elsewhere the row is a subject head whose record is read as
// stored.
func (set ciHeadSet) withNamedCommit(attributed []delivery.AttributedHead, at, scope string) ciHeadSet {
	for _, row := range attributed {
		if row.HeadSHA != at {
			continue
		}
		if head := row.Newest(); set.mainListings != nil && mainMatches(row, scope) &&
			!set.mainListings.lists(ciHeadKeyOf(head.CommitRepo(), head.HeadSHA), ciOrdinaryRepo(row)) {
			set.heads = withCIHead(set.heads, head)
			continue
		}
		set.add(row)
	}
	return set
}

func (s *Server) ciHeadSetsOf(ctx context.Context, issueKey string, reader *ComparisonReader, proved []provedCI) (map[string]ciHeadSet, error) {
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
			if len(sets) > 0 && reader.Fills.Generation != settled {
				moved = true
			}
			settled = reader.Fills.Generation
			sets[p.scope] = set
		}
		if !moved {
			return sets, nil
		}
	}
}

func (s *Server) issueCIHeads(ctx context.Context, issueKey, scope string, reader *ComparisonReader) (ciHeadSet, error) {
	for {
		generation := reader.Fills.Generation
		attributed, err := reader.attributedHeads(ctx, issueKey)
		if err != nil {
			return ciHeadSet{}, err
		}
		if scope != "" {
			attributed = repositoryHeads(attributed, scope)
		}
		set := ciHeadSet{listings: make(ciListings), ordered: true}
		if scope != "" {
			// Main's listings at the rows it matched, for the finding-6 fallback (DeriveCIResults).
			set.mainListings = reader.mainScopedListings(ctx, attributed, scope)
			if generation != reader.Fills.Generation {
				continue
			}
		}
		// Main takes the first open row at each commit after it sorts them (distinctCIHeads).
		open := slices.DeleteFunc(slices.Clone(attributed), func(head delivery.AttributedHead) bool { return !head.Open })
		slices.SortFunc(open, func(a, b delivery.AttributedHead) int {
			return cmp.Or(b.Number-a.Number, strings.Compare(a.Repo, b.Repo))
		})
		for _, head := range open {
			set.add(head)
		}
		if len(set.heads) > 0 {
			sortCIHeads(set.heads)
			return set.withNamedCommit(attributed, reader.at, scope), nil
		}
		ordered := reader.mergedInOrderAsMain(ctx, attributed, scope)
		if generation != reader.Fills.Generation {
			continue
		}
		if !ordered {
			return ciHeadSet{}, nil
		}
		if scope != "" || reader.gateHeads != nil {
			if newest := newestMergedHead(attributed); newest >= 0 {
				set.add(attributed[newest])
			}
			return set.withNamedCommit(attributed, reader.at, scope), nil
		}
		head, found, err := delivery.NewestPullRequestHead(ctx, s.Deps.Store.Pool, issueKey, reader.Answers)
		if err != nil {
			return set, err
		}
		if found {
			// The newest pull request is one of the issue's rows; its ordinary CI repository is where
			// main lists its check runs.
			listing := head.CommitRepo()
			if row := slices.IndexFunc(attributed, func(row delivery.AttributedHead) bool {
				return row.Number == head.Number && strings.EqualFold(row.Repo, head.Repo) && row.HeadSHA == head.HeadSHA
			}); row >= 0 {
				listing = ciOrdinaryRepo(attributed[row])
			}
			set.heads = append(set.heads, head)
			set.listings.add(head, listing)
		}
		return set.withNamedCommit(attributed, reader.at, scope), nil
	}
}

// gateCI is, in the gate's read for a parent's pull request at its head (gateKey, namedBasis), that
// head's CI where atHead holds it, so that only that head's CI decides the check
// (namedCommitStands), whatever other heads hold the same commit; ci, the CI ciAt chose, elsewhere.
func gateCI(gateKey *CiHeadKey, atHead map[CiHeadKey]*model.CheckCI, ci *model.CheckCI) *model.CheckCI {
	if gateKey == nil {
		return ci
	}
	if held, found := atHead[*gateKey]; found {
		return held
	}
	return ci
}

func withCIHead(heads []delivery.NewestHead, head delivery.NewestHead) []delivery.NewestHead {
	key := ciHeadKeyOf(head.CommitRepo(), head.HeadSHA)
	if slices.ContainsFunc(heads, func(held delivery.NewestHead) bool { return ciHeadKeyOf(held.CommitRepo(), held.HeadSHA) == key }) {
		return heads
	}
	return append(heads, head)
}

// withCIRowHead keeps a former parent head separate from other pull requests at the same commit.
func withCIRowHead(heads []delivery.NewestHead, head delivery.NewestHead) []delivery.NewestHead {
	key := ciHeadKeyOf(head.Repo, head.HeadSHA)
	if slices.ContainsFunc(heads, func(held delivery.NewestHead) bool { return ciHeadKeyOf(held.Repo, held.HeadSHA) == key }) {
		return heads
	}
	return append(heads, head)
}

func (c *ComparisonReader) readCIHeads(ctx context.Context, heads []delivery.NewestHead, asked []string, ciMaps map[string]cichecks.Map, ordinaryHeads map[CiHeadKey]bool) []core.CiHeadRead {
	keys := make([]string, len(heads))
	unread := maps.Clone(ordinaryHeads)
	for index, head := range heads {
		names := slices.Sorted(maps.Keys(ciMaps[refs.RepoKey(head.CommitRepo())].RunNames(asked)))
		keys[index] = strings.Join(append([]string{refs.RepoKey(head.CommitRepo()), head.HeadSHA}, names...), "\n")
		if _, held := c.CiRuns[keys[index]]; held {
			delete(unread, ciHeadKeyOf(head.CommitRepo(), head.HeadSHA))
		}
	}
	reads := Of(c.server).readCIHeads(ctx, heads, asked, ciMaps, unread)
	for index, head := range heads {
		if unread[ciHeadKeyOf(head.CommitRepo(), head.HeadSHA)] {
			c.CiRuns[keys[index]] = reads[index]
		} else if held, ok := c.CiRuns[keys[index]]; ok {
			reads[index] = held
		}
	}
	return reads
}

func (s *Server) readCIHeads(ctx context.Context, heads []delivery.NewestHead, asked []string, ciMaps map[string]cichecks.Map, ordinaryHeads map[CiHeadKey]bool) []core.CiHeadRead {
	ctx, cancel := s.CiReadBound(ctx)
	defer cancel()
	reads := make([]core.CiHeadRead, len(heads))
	listings := make(map[CiHeadKey]int, len(ordinaryHeads))
	group, groupCtx := duty.NewGroup(ctx, ciHeadReadConcurrency)
	for index, head := range heads {
		key := ciHeadKeyOf(head.CommitRepo(), head.HeadSHA)
		if !ordinaryHeads[key] {
			continue
		}
		if _, listed := listings[key]; listed {
			continue
		}
		listings[key] = index
		group.Go(func() error {
			reads[index] = s.ReadCIRuns(groupCtx, head, ciMaps[refs.RepoKey(head.CommitRepo())].RunNames(asked))
			return nil
		})
	}
	_ = group.Wait()
	for index, head := range heads {
		if first, listed := listings[ciHeadKeyOf(head.CommitRepo(), head.HeadSHA)]; listed && first != index {
			reads[index] = reads[first]
		}
	}
	return reads
}

func ciMapUnreadDetail(head delivery.NewestHead, err error) string {
	return text.HeadRunes(fmt.Sprintf("Dispatch could not read the CI checks maps of the repositories it reads, so it decided no check at %s: %v.",
		ciHeadPlace(head), err), CiUnreadDetailRunes)
}

func newestResultsFirst(results []displaymodel.CheckResult) []displaymodel.CheckResult {
	slices.SortStableFunc(results, newerResultFirst)
	return results
}

func newerResultFirst(a, b displaymodel.CheckResult) int {
	if order := b.OrderTime().Compare(a.OrderTime()); order != 0 {
		return order
	}
	return strings.Compare(b.ID, a.ID)
}

type provedCI struct {
	check         *displaymodel.CheckBlock
	name          string
	repo          string
	scope         string
	heads         []delivery.NewestHead
	listings      ciListings
	mainListings  ciListings
	records       [][]ciRecordSelection
	fallbackHeads map[CiHeadKey]bool
	reason        string
	unordered     bool
}

func CiRepoScope(check displaymodel.CheckBlock) string {
	return CiRepoScopeOf(check.CIRepo)
}

func CiRepoScopeOf(repo string) string {
	scope, _ := checkapply.RepoScope(repo)
	return scope
}

func (s *Server) ReadCIRuns(ctx context.Context, head delivery.NewestHead, names map[string]struct{}) core.CiHeadRead {
	owner, repo, err := refs.SplitGitHubRepo(head.CommitRepo())
	if err != nil {
		return core.CiHeadRead{Err: fmt.Errorf("the pull request row's %w", err)}
	}
	ctx, cancel := s.CiReadBound(ctx)
	defer cancel()
	read := s.readCIRunPages(ctx, owner, repo, head.HeadSHA, names)
	if read.Err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		read.Err = fmt.Errorf("no answer within %s: %w", CiReadDeadline, read.Err)
	}
	return read
}

func (s *Server) readCIRunPages(ctx context.Context, owner, repo, sha string, names map[string]struct{}) core.CiHeadRead {
	token, err := s.Deps.GitHub.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return core.CiHeadRead{Err: fmt.Errorf("mint an installation token: %w", err)}
	}
	read := core.CiHeadRead{ByID: make(map[int64]*core.CiRun)}
	err = s.Deps.GitHub.ScanCommitCheckRuns(ctx, token, owner, repo, sha, ciCheckRunPages, func(runs []github.CheckRun) {
		for i := range runs {
			run := &runs[i]
			if _, asked := names[run.GetName()]; !asked {
				continue
			}
			if _, held := read.ByID[run.GetID()]; held {
				continue
			}
			kept := ciRunOf(run)
			read.ByID[kept.Id] = kept
			read.Runs = append(read.Runs, cichecks.Run{
				ID: kept.Id, Name: kept.Name, AppID: kept.App.Id, AppSlug: kept.App.Slug, SuiteID: run.GetCheckSuite().GetID(),
				Status: kept.Status, Conclusion: kept.Conclusion, StartedAt: run.GetStartedAt().Time, CompletedAt: kept.CompletedAt,
				URL: kept.HtmlURL,
			})
		}
	})
	if errors.Is(err, githubapp.PageLimitError(ciCheckRunPages)) {
		return core.CiHeadRead{Err: fmt.Errorf("the check runs did not end within %d pages", ciCheckRunPages)}
	}
	if err != nil {
		return core.CiHeadRead{Err: err}
	}
	return read
}

func ciUnreadDetail(head delivery.NewestHead, err error) string {
	return fmt.Sprintf("GitHub could not be read for the check runs of %s at %s: %s.",
		head.CommitRepo(), head.HeadSHA, githubapp.ErrorText(err, false))
}

func ciRunOf(object *github.CheckRun) *core.CiRun {
	return &core.CiRun{
		Id: object.GetID(), Name: object.GetName(), Status: object.GetStatus(),
		Conclusion: object.GetConclusion(), HtmlURL: object.GetHTMLURL(),
		StartedAt: object.GetStartedAt().Time, CompletedAt: object.GetCompletedAt().Time,
		Title: object.Output.GetTitle(), Summary: object.Output.GetSummary(),
		App: ciAppOf(object),
	}
}

func ciAppOf(run *github.CheckRun) core.CiApp {
	return core.CiApp{Id: run.GetApp().GetID(), Slug: run.GetApp().GetSlug()}
}

func ciRunOfSelection(run cichecks.Run) *core.CiRun {
	return &core.CiRun{
		Id: run.ID, Name: run.Name, Status: run.Status, Conclusion: run.Conclusion,
		StartedAt: run.StartedAt, CompletedAt: run.CompletedAt, HtmlURL: run.URL, App: core.CiApp{Id: run.AppID, Slug: run.AppSlug},
	}
}

func CiAnswerOfSelection(check displaymodel.CheckBlock, name string, head delivery.NewestHead, answer cichecks.Answer, runs map[int64]*core.CiRun, words LineWords, unreadCase string) (*model.CheckCI, *displaymodel.CheckResult) {
	switch {
	case answer.Case == cichecks.CaseReadFailed:
		return CiUnconcluded(check, name, &head, model.CIStateUnread, unreadCase,
			text.HeadRunes(answer.Detail, CiUnreadDetailRunes), words), nil
	case answer.Case != "":
		return CiUnconcluded(check, name, &head, model.CIStateNoResult, answer.Case, answer.Detail, words), nil
	case answer.Mapped:
		proof := delivery.ProofOfCheckRun(answer.Conclusion)
		if proof.Verdict == "" {
			return CiUnconcluded(check, name, &head, model.CIStateNoResult, proof.Case, answer.Detail, words), nil
		}
		mapped := make([]*core.CiRun, len(answer.Runs))
		for index, run := range answer.Runs {
			mapped[index] = runs[run.ID]
		}
		result, jobURL := ciMappedResult(check, head, mapped, proof.Verdict)
		return ciVerdict(check, name, head, proof.Verdict, answer.Conclusion, answer.Detail, jobURL, result, words)
	}
	return ciAnswerOf(check, name, head, runs[answer.Runs[0].ID], false, words)
}

func ciAnswerOf(check displaymodel.CheckBlock, name string, head delivery.NewestHead, run *core.CiRun, recorded bool, words LineWords) (*model.CheckCI, *displaymodel.CheckResult) {
	at := ciHeadPlace(head)
	if run.Status != CiRunCompleted {
		return CiUnconcluded(check, name, &head, model.CIStateNoResult, ciCaseNotCompleted,
			fmt.Sprintf("CI run %s is %s at %s, and has not concluded.", run.Name, run.Status, at), words), nil
	}
	proof := delivery.ProofOfCheckRun(run.Conclusion)
	switch {
	case proof.Case == ciCaseNotCompleted:
		return CiUnconcluded(check, name, &head, model.CIStateNoResult, ciCaseNotCompleted,
			fmt.Sprintf("CI run %s completed at %s with the conclusion %q, which is none yet.", run.Name, at, run.Conclusion), words), nil
	case proof.Verdict == "":
		return CiUnconcluded(check, name, &head, model.CIStateNoResult, proof.Case,
			fmt.Sprintf("CI run %s concluded %s at %s, which proves nothing.", run.Name, run.Conclusion, at), words), nil
	}
	if recorded {
		return CiUnconcluded(check, name, &head, model.CIStateNoResult, ciCaseJobRecorded,
			fmt.Sprintf("CI run %s concluded %s at %s, and its job recorded its own result of %s there: the conclusion of the whole job decides no check its job records.",
				run.Name, run.Conclusion, at, check.BlockID), words), nil
	}
	result := ciDerivedResult(check, head, core.CiResultIDPrefix+strconv.FormatInt(run.Id, 10), run.Name,
		ciObserved(*run, CiObservedOutputRunes), proof.Verdict, run.App.Slug, run.CompletedAt)
	return ciVerdict(check, name, head, proof.Verdict, run.Conclusion,
		fmt.Sprintf("CI run %s concluded %s at %s.", run.Name, run.Conclusion, at), run.HtmlURL, result, words)
}

func ciVerdict(check displaymodel.CheckBlock, name string, head delivery.NewestHead, verdict, ciCase, detail, jobURL string, result displaymodel.CheckResult, words LineWords) (*model.CheckCI, *displaymodel.CheckResult) {
	answer := &model.CheckCI{
		Run: name, State: verdict, Case: ciCase, Detail: detail,
		Line:   ciVerdictLine(check, name, verdict, head.HeadSHA, words),
		Commit: head.HeadSHA, Repo: head.CommitRepo(), Result: result.ID, URL: jobURL,
	}
	result.CommitRepo = &answer.Repo
	return answer, &result
}

func ciMappedResult(check displaymodel.CheckBlock, head delivery.NewestHead, runs []*core.CiRun, verdict string) (displaymodel.CheckResult, string) {
	var concluded []*core.CiRun
	for _, run := range runs {
		if run != nil && ciConcluded(run) {
			concluded = append(concluded, run)
		}
	}
	share := CiObservedOutputRunes / len(concluded)
	ids := make([]string, len(concluded))
	names := make([]string, len(concluded))
	observed := make([]string, len(concluded))
	var createdAt time.Time
	for index, run := range concluded {
		ids[index] = strconv.FormatInt(run.Id, 10)
		names[index] = run.Name
		observed[index] = "CI run " + run.Name + "\n" + ciObserved(*run, share)
		if run.CompletedAt.After(createdAt) {
			createdAt = run.CompletedAt
		}
	}
	var jobURL string
	if len(concluded) == 1 {
		jobURL = concluded[0].HtmlURL
	}
	return ciDerivedResult(check, head, core.CiResultIDPrefix+strings.Join(ids, "+"), strings.Join(names, " + "),
		strings.Join(observed, "\n\n"), verdict, concluded[0].App.Slug, createdAt), jobURL
}

func ciDerivedResult(check displaymodel.CheckBlock, head delivery.NewestHead, id, run, observed, verdict, appSlug string, createdAt time.Time) displaymodel.CheckResult {
	return displaymodel.CheckResult{
		ID:       id,
		IssueKey: check.IssueKey, CheckIssueKey: check.IssueKey,
		CheckArtifactID: check.ArtifactID, CheckBlockID: check.BlockID,
		CheckVersion: check.Version, CheckSHA256: check.SHA256,
		Role: core.CiResultRole, Surface: check.Surface, Run: run, Observed: observed,
		CommitSHA: head.HeadSHA, NegativeControl: check.NegativeControl, Verdict: verdict,
		Screenshots: []string{}, Actor: model.Actor{Kind: ciResultActorKind, ID: appSlug},
		CreatedAt: createdAt,
	}
}

func ciConcluded(run *core.CiRun) bool {
	return run.Status == CiRunCompleted && delivery.ProofOfCheckRun(run.Conclusion).Case != ciCaseNotCompleted
}

func ciHeadPlace(head delivery.NewestHead) string {
	return fmt.Sprintf("%s, the head of %s#%d", head.HeadSHA, head.CommitRepo(), head.Number)
}

func CiUnconcluded(check displaymodel.CheckBlock, name string, head *delivery.NewestHead, state, ciCase, detail string, words LineWords) *model.CheckCI {
	ci := &model.CheckCI{
		Run: name, State: state, Case: ciCase, Detail: detail,
		Line: fmt.Sprintf("- Check %s (%s): %s has no result (%s)", check.BlockID, check.When, ciRunOfLine(name, words), ciCase),
	}
	if head != nil {
		ci.Commit, ci.Repo = head.HeadSHA, head.CommitRepo()
	}
	return ci
}

func ciRunOfLine(name string, words LineWords) string {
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

func ciVerdictLine(check displaymodel.CheckBlock, name, verdict, sha string, words LineWords) string {
	line := fmt.Sprintf("- Check %s (%s): %s at %s, from %s.", check.BlockID, check.When, verdict, sha, ciRunOfLine(name, words))
	tail := words.Cut(words.KeepThrough(check.Text, CheckResultReadingRunes))
	if tail == "" {
		return line
	}
	return line + " " + tail
}

func ciObserved(run core.CiRun, outputRunes int) string {
	parts := []string{"conclusion: " + run.Conclusion}
	output := run.Title
	if output != "" && run.Summary != "" {
		output += "\n"
	}
	output += run.Summary
	if output != "" {
		parts = append(parts, text.HeadRunes(output, outputRunes))
	}
	if run.HtmlURL != "" {
		parts = append(parts, run.HtmlURL)
	}
	return strings.Join(parts, "\n")
}
