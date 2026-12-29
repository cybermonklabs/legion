package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/go-github/v93/github"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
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
	ciCaseNotCompleted    = delivery.CICaseNotCompleted
	ciCaseAbsent          = cichecks.CaseAbsent
	ciCaseNoHead          = "no_head"
	ciCaseJobRecorded     = "job_recorded"
	ciCaseNotDerivedAt    = "not_derived_at"
	ciCaseReadFailed      = model.ReasonReadFailed
	ciCaseRecordUndecided = passStandsReasonRecordUndecided
	ciCaseUnreadable      = "github_unreadable"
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
	heads         *gateOpenHeads
	ciOKAbsent    map[string]bool
	records       []string
	listenerHeads int
}

func newCIGate(repo string, number int) *ciGate {
	return &ciGate{heads: &gateOpenHeads{repo: repo, number: number}}
}

func (g *ciGate) noteAbsent(check string, ciOK bool) {
	if g.ciOKAbsent == nil {
		g.ciOKAbsent = make(map[string]bool)
	}
	prior, seen := g.ciOKAbsent[check]
	g.ciOKAbsent[check] = ciOK && (!seen || prior)
}

func (s *server) readLineWordsAndCIServing(ctx context.Context) (lineWords, bool, error) {
	if !s.deps.StagedCI {
		words, err := s.readLineWords(ctx, s.deps.Store.Pool)
		return words, true, err
	}
	var keys []string
	var event bool
	if err := s.deps.Store.Pool.QueryRow(ctx, `select array(select key from projects), `+cievents.ServingSelect).Scan(&keys, &event); err != nil {
		return lineWords{}, false, fmt.Errorf("read the CI serving mode: %w", err)
	}
	return lineWordsFor(keys, s.deps.Origins), event, nil
}

func (d Deps) eventCIServing(ctx context.Context) (bool, error) {
	if !d.StagedCI {
		return true, nil
	}
	return cievents.Serving(ctx, d.Store.Pool)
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
			proved[i].heads, proved[i].unordered = slices.Clone(set.heads), !set.ordered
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
	var heads []ciRecordSelection
	headIndex := make(map[ciRecordReadKey]int)
	names := make(map[string]struct{})
	ordinaryHeads := make(map[ciHeadKey]bool)
	comparedHeads := make(map[ciHeadKey]bool)
	var bridgeSubjects map[ciHeadKey]checkStateHead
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
	var listenerPulls ciRecordPullRequests
	if event {
		records.evidence = s.deps.ciEvidence()
	} else {
		records.listener = true
		if gate == nil && len(bridgeSubjects) > 0 {
			listenerPulls = make(ciRecordPullRequests)
			for _, subject := range bridgeSubjects {
				listenerPulls.add(subject.repo, subject.sha, subject.pullRequests)
			}
		}
	}
	for i := range proved {
		p := &proved[i]
		if reader.at != noCommitNamed {
			for key, subject := range bridgeSubjects {
				if head, found := ciUnscopedBridgeHead(p.check, p.scope, subject); key.commit == reader.at && found {
					p.heads = withCIRowHead(p.heads, head)
				} else if key.commit == reader.at && (p.scope == "" || p.scope == key.repo) &&
					hasCIAbsenceAt(p.check, key.repo, key.commit) {
					p.heads = withCIHead(p.heads, delivery.NewestHead{Repo: subject.repo, Number: subject.pullRequests[0].number, HeadSHA: key.commit})
				} else if head, found := ciScopedBridgeHead(p.check, p.scope, subject); key.commit == reader.at && found {
					p.heads = withCIRowHead(p.heads, head)
				}
			}
			sortCIHeads(p.heads)
		}
		names[p.name] = struct{}{}
		recordOf := make(map[delivery.NewestHead]ciRecordSelection, len(p.heads))
		for _, head := range p.heads {
			record, err := records.of(ctx, head, p.scope, *p.check)
			if err != nil {
				return nil, err
			}
			recordOf[head] = record
			carryCIAbsence(p.check, preRollCIAbsenceRepo(head.CommitRepo(), record.CommitRepo()), head.CommitRepo(), head.HeadSHA)
		}
		if reader.at != noCommitNamed {
			ciFallbackRowLast(p.check, p.heads)
		}
		p.records = make([]ciRecordSelection, len(p.heads))
		for index, head := range p.heads {
			record := recordOf[head]
			p.records[index] = record
			if record.Repo == "" {
				continue
			}
			key := record.readKey()
			comparedHeads[ciHeadKeyOf(head.CommitRepo(), head.HeadSHA)] = true
			if _, held := headIndex[key]; !held {
				headIndex[key] = len(heads)
				heads = append(heads, record)
			}
			if !hasCIAbsenceAt(p.check, head.CommitRepo(), head.HeadSHA) && !cichecks.IsWholeSuiteJob(p.name) {
				ordinaryHeads[key.head] = true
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
		gate.listenerHeads = len(heads)
	default:
		atHeads, err = s.readCIAtHeads(ctx, reader, issueKey, heads, asked, ordinaryHeads, comparedHeads, listenerPulls)
	}
	if err != nil {
		return nil, err
	}
	answers := make(map[string]map[ciHeadKey]*model.CheckCI, len(proved))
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
			s.log().Info("dispatch: merge gate: the listener's CI record cannot decide a check", "issue", issueKey,
				"repo", record.CommitRepo(), "pull_requests", pulls, "head", record.HeadSHA, "check_run", name, "fact", fact,
				"missing_suites", selected.Missing, "detail", selected.Detail)
			if diagnostics == nil {
				diagnostics = make(map[diagnosticKey]bool)
			}
			diagnostics[key] = true
		}
	}
	var gateKey *ciHeadKey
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
		for index, head := range p.heads {
			key := ciHeadKeyOf(head.CommitRepo(), head.HeadSHA)
			if gate != nil && gate.skips(reader.at, head) {
				continue
			}
			record := p.records[index]
			if record.Repo == "" {
				atHead[key] = ciUnconcluded(*p.check, p.name, &head, model.CIStateUnread, ciCaseReadFailed, ciScopedRecordMissing, words)
				continue
			}
			recordKey := record.readKey()
			at := &atHeads[headIndex[recordKey]]
			fallback := hasCIAbsenceAt(p.check, head.CommitRepo(), head.HeadSHA)
			unreadCase := ciCaseReadFailed
			if at.undecided != "" {
				unreadCase = at.undecided
			}
			if !fallback && cichecks.IsWholeSuiteJob(p.name) {
				atHead[key] = ciUnconcluded(*p.check, p.name, &head, model.CIStateNoResult, ciCaseAbsent,
					wholeCIJobAbsentText, words)
				continue
			}
			selected := at.answers[p.name]
			listed := gate == nil && ordinaryHeads[recordKey.head] && comparedHeads[recordKey.head] && at.read.err == nil
			if fallback && !event && at.mapErr == nil {
				subject, found := bridgeSubjects[key]
				if !found {
					atHead[key] = bridgeUnreadCase(*p.check, p.name, head, "Dispatch has no verified listener record for this head in the requested read.", words, unreadCase).ci
					continue
				}
				if gate == nil {
					var aliases []checkStatePullRequest
					if strings.EqualFold(subject.repo, record.CommitRepo()) {
						aliases = subject.pullRequests
					}
					pulls := listenerPulls.at(record.NewestHead, aliases)
					subject = checkStateHead{repo: record.CommitRepo(), sha: head.HeadSHA, pullRequests: pulls,
						keepExpired: !slices.ContainsFunc(pulls, func(pr checkStatePullRequest) bool { return !pr.isFormer })}
				} else {
					subject = subject.recordAt(record.CommitRepo())
					if gate.heads != nil {
						subject.keepExpired = !at.recordOpen
					}
				}
				answer, err := s.readBridgeCIAt(ctx, subject, at, *p.check, p.name, head, record.NewestHead, listed, gate == nil, &supersessions, words, unreadCase)
				if err != nil {
					return nil, err
				}
				atHead[key] = answer.ci
				if gate != nil && answer.cannotDecide.Case != "" {
					logCannotDecide(record, p.name, true, answer.cannotDecide,
						at.bridgePulls, at.bucket.gap(s.deps.CIRecords == nil))
				}
				if answer.result != nil {
					p.check.Results = append(p.check.Results, *answer.result)
				}
				continue
			}
			switch {
			case at.skipped:
				continue
			case at.mapErr != nil:
				atHead[key] = ciUnconcluded(*p.check, p.name, &head, model.CIStateUnread, ciCaseReadFailed,
					ciMapUnreadDetail(head, at.mapErr), words)
			case at.read.err != nil:
				atHead[key] = ciUnconcluded(*p.check, p.name, &head, model.CIStateUnread, ciCaseUnreadable,
					text.HeadRunes(ciUnreadDetail(head, at.read.err), ciUnreadDetailRunes), words)
			case at.recordErr != nil:
				atHead[key] = ciUnconcluded(*p.check, p.name, &head, model.CIStateUnread, ciCaseReadFailed,
					text.HeadRunes(ciRecordUnreadDetail(record.CommitRepo()+"#"+strconv.Itoa(record.Number), head.HeadSHA, at.recordErr), ciUnreadDetailRunes), words)
			default:
				if at.undecided == ciCaseRecordUndecided {
					logCannotDecide(record, p.name, false, selected, at.recordPulls, at.recordGap)
				}
				if fallback {
					bridge, err := eventBridgeCIAnswer(ctx, s.deps.Store.Pool, at.absenceVerified, selected, at.read.byID, *p.check, p.name, head, record.CommitRepo(), false, &supersessions, words, unreadCase)
					if err != nil {
						return nil, err
					}
					atHead[key] = bridge.ci
					if bridge.result != nil {
						p.check.Results = append(p.check.Results, *bridge.result)
					}
					continue
				}
				answer, result := ciAnswerOfSelection(*p.check, p.name, head, selected, at.read.byID, words, unreadCase)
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
		p.check.CI = gateCI(gateKey, atHead, ciAt(*p.check, p.name, reader.at, p.heads, atHead, words))
		answers[p.check.BlockID] = atHead
	}
	return answers, nil
}

type ciAtHead struct {
	skipped         bool
	mapErr          error
	ciMap           cichecks.Map
	absenceVerified bool
	bucket          *headCIRecords
	read            ciHeadRead
	recordErr       error
	answers         map[string]cichecks.Answer
	recordPulls     []int
	recordOpen      bool
	bridgePulls     []int
	recordGap       string
	undecided       string
}

func (*ciGate) skips(at string, head delivery.NewestHead) bool {
	return head.HeadSHA != at
}

func (s *server) ciAtHeadsOf(ctx context.Context, at string, heads []ciRecordSelection, gate *ciGate) ([]ciAtHead, map[string]cichecks.Map, int, error) {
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
	ciMaps, err := cichecks.ReadHeads(ctx, s.deps.Store.Pool, repos)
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

func (s *server) readCIRecordAt(ctx context.Context, reader *comparisonReader, issueKey string, heads []ciRecordSelection, asked []string, gate *ciGate) ([]ciAtHead, error) {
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
	evidence := s.deps.ciEvidence()
	for index, record := range heads {
		head := record.NewestHead
		at := &atHeads[index]
		if at.skipped {
			continue
		}
		recorded, err := evidence.Read(ctx, head.CommitRepo(), head.HeadSHA)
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
		at.absenceVerified = eventAbsenceVerified(recorded)
		at.answers, at.read.byID = ciSelect(recorded, s.deps.DispatchChecks, ciMaps[refs.RepoKey(head.CommitRepo())], asked, ciOpenCurrent(head, attributed), head)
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

func (s *server) logEventRecordCannotDecide(issueKey string, head delivery.NewestHead, answers map[string]cichecks.Answer) {
	for _, name := range slices.Sorted(maps.Keys(answers)) {
		if fact, ok := ciRecordCannotDecide(answers[name], "a gap of the record"); ok {
			s.log().Info("dispatch: merge gate: Dispatch's CI record cannot decide a check", "issue", issueKey,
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

func (s *server) readCIRecordsAt(ctx context.Context, reader *comparisonReader, issueKey string, heads []ciRecordSelection, asked []string, gate *ciGate, bridgeSubjects map[ciHeadKey]checkStateHead) ([]ciAtHead, error) {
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

// readListenerCIAt fills at, the read at head, from the listener's CI record of head's pull requests
// in head's repository: the gate's read of every head, and the results read's of a head whose record
// is a parent's, which it lists at GitHub nowhere (readCIAtHeads). Only the gate (gate non-nil) notes
// the records it read and reads a record it could not decide as undecided; the results read reads it
// as read_failed, as the settler does (checkStatesListenerCIAt).
// Each gate record collects current and former heads of the record's repository.
// A parent pull request reading its fork's legacy record uses the selected pull request alone.
func (s *server) readListenerCIAt(ctx context.Context, at *ciAtHead, record ciRecordSelection, attributed []delivery.AttributedHead, asked []string, ciMaps map[string]cichecks.Map, bridgeSubjects map[ciHeadKey]checkStateHead, gate *ciGate, recordPulls []checkStatePullRequest) {
	head := record.NewestHead
	subject := bridgeSubjects[ciHeadKeyOf(head.CommitRepo(), head.HeadSHA)]
	scoped := gate != nil && gate.heads != nil
	if scoped {
		subject = checkStateHead{}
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
				for _, pr := range bridge.pullRequests {
					if strings.EqualFold(pr.rowRepo, repo) {
						subject.pullRequests = append(subject.pullRequests, pr)
					}
				}
			}
			slices.SortFunc(subject.pullRequests, func(a, b checkStatePullRequest) int {
				return cmp.Compare(a.number, b.number)
			})
		}
	}
	if gate == nil {
		subject.pullRequests = recordPulls
	}
	var pulls ciPulls
	if scoped {
		pulls = ciPullsFromRows(head, attributed)
		if len(pulls.numbers) == 0 {
			number := head.Number
			if len(subject.pullRequests) > 0 && !slices.ContainsFunc(subject.pullRequests, func(pr checkStatePullRequest) bool {
				return pr.number == number
			}) {
				number = subject.pullRequests[0].number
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
	var bucket headCIRecords
	owner, repo, recordErr := refs.SplitGitHubRepo(head.CommitRepo())
	if recordErr != nil {
		bucket = headCIRecordsOf(nil, recordErr)
	} else {
		if gate != nil {
			gate.noteRecords(owner, repo, numbers, head.HeadSHA)
		}
		if s.deps.CIRecords == nil {
			bucket = headCIRecords{problem: "Dispatch runs with no CI bucket, so it holds no verified listener record."}
		} else {
			var reads []ciRecordRead
			reads, recordErr = readCIRecords(ctx, s.deps.CIRecords, owner, repo, pulls.numbers, head.HeadSHA)
			if recordErr == nil {
				recorded = ciRecordedHeadOf(reads)
			}
			extra, extraErr := readCIRecords(ctx, s.deps.CIRecords, owner, repo, numbers[len(pulls.numbers):], head.HeadSHA)
			bucket = headCIRecordsOf(append(reads, extra...), errors.Join(recordErr, extraErr))
		}
	}
	at.bucket = &bucket
	if gate != nil {
		at.undecided = ciCaseRecordUndecided
	}
	if note := ciRecordNote(head, pulls.numbers, s.deps.CIRecords == nil, recorded, recordErr); note != "" {
		if recordErr != nil && gate != nil {
			at.undecided = ciCaseReadFailed
		}
		at.answers = make(map[string]cichecks.Answer, len(asked))
		for _, name := range asked {
			at.answers[name] = cichecks.Answer{Case: cichecks.CaseReadFailed, Detail: note}
		}
	} else {
		at.answers, at.read.byID = ciSelectRecorded(recorded, ciMaps[refs.RepoKey(head.CommitRepo())], asked, len(pulls.open) > 0, head)
	}
	at.recordPulls = pulls.numbers
	at.recordOpen = len(pulls.open) > 0
	at.bridgePulls = numbers
	at.recordGap = ciRecordGap(recorded, s.deps.CIRecords == nil, true)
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

func ciSelectRecorded(recorded ciRecordedHead, ciMap cichecks.Map, names []string, current bool, head delivery.NewestHead) (map[string]cichecks.Answer, map[int64]*ciRun) {
	input, byID := ciRecordedSelectionInput(recorded, ciMap, names, current, head)
	return cichecks.Select(input, names), byID
}

func ciRecordedSelectionInput(recorded ciRecordedHead, ciMap cichecks.Map, names []string, current bool, head delivery.NewestHead) (cichecks.Head, map[int64]*ciRun) {
	wanted := map[string]string{}
	for name := range ciMap.RunNames(names) {
		wanted[contracts.CheckNameKey(name)] = name
	}
	var runs []cichecks.Run
	byID := map[int64]*ciRun{}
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

// readCIAtHeads is the results read's CI read before the CI serving switch. It lists at GitHub the
// check runs of each ordinary head the read compares a check with (compared), at the head's commit
// repository, and of no other head. A head that is only the record a check reads there, a parent's
// (ciRecordHeads), reads the listener's record of the parent's pull requests at the head
// (readListenerCIAt), as the gate and the settler do: the read looks up no parent's installation and
// lists none of its check runs.
func (s *server) readCIAtHeads(ctx context.Context, reader *comparisonReader, issueKey string, records []ciRecordSelection, asked []string, ordinaryHeads, compared map[ciHeadKey]bool, recordPulls ciRecordPullRequests) ([]ciAtHead, error) {
	atHeads, ciMaps, _, err := s.ciAtHeadsOf(ctx, reader.at, records, nil)
	if err != nil {
		return atHeads, nil
	}
	listed := make(map[ciHeadKey]bool, len(ordinaryHeads))
	for key, ordinary := range ordinaryHeads {
		listed[key] = ordinary && compared[key]
	}
	heads := make([]delivery.NewestHead, len(records))
	for index, record := range records {
		heads[index] = record.NewestHead
	}
	reads := s.readCIHeads(ctx, heads, asked, ciMaps, listed)
	attributed, err := reader.attributedHeads(ctx, issueKey)
	if err != nil {
		return nil, err
	}
	var wholeReads []delivery.CIWholeRead
	for index, head := range heads {
		key := ciHeadKeyOf(head.CommitRepo(), head.HeadSHA)
		if !ordinaryHeads[key] {
			continue
		}
		rows := slices.DeleteFunc(slices.Clone(attributed), func(row delivery.AttributedHead) bool {
			return !strings.EqualFold(row.Repo, head.CommitRepo()) && row.Number != head.Number
		})
		if !compared[key] {
			s.readListenerCIAt(ctx, &atHeads[index], records[index], rows, asked, ciMaps, nil, nil, recordPulls[key])
			// The read of a row keyed under another repository, a parent's installed row, reads
			// that repository's record and schedules its repair: no listing of the head's commit
			// repository asks one for this row, since the row's head is in the fork.
			if open, found := ciOpenRowOf(ciPullsAt(head, rows), head); found && !reader.readOnly &&
				!strings.EqualFold(open.CommitRepo(), head.CommitRepo()) &&
				ciRecordPartialAt(ctx, s.deps.CIRecords, head.CommitRepo(), open.Number, head.HeadSHA) {
				wholeReads = append(wholeReads, delivery.CIWholeRead{Repo: open.Repo, Number: open.Number, SHA: head.HeadSHA})
			}
			continue
		}
		read := reads[index]
		atHeads[index].read = read
		if read.err != nil {
			continue
		}
		pulls := ciPullsAt(head, rows)
		numbers := ciRecordNumbers(pulls.numbers, checkStateHead{pullRequests: recordPulls[key]})
		owner, repo, _ := refs.SplitGitHubRepo(head.CommitRepo())
		recordReads, recordErr := readCIRecords(ctx, s.deps.CIRecords, owner, repo, pulls.numbers, head.HeadSHA)
		var recorded ciRecordedHead
		if recordErr == nil {
			recorded = ciRecordedHeadOf(recordReads)
		}
		extra, extraErr := readCIRecords(ctx, s.deps.CIRecords, owner, repo, numbers[len(pulls.numbers):], head.HeadSHA)
		bucket := headCIRecordsOf(append(recordReads, extra...), errors.Join(recordErr, extraErr))
		atHeads[index].bucket = &bucket
		atHeads[index].bridgePulls = numbers
		answers := cichecks.Select(cichecks.Head{
			Map: ciMaps[refs.RepoKey(head.CommitRepo())], Runs: read.runs, Suites: recorded.Suites,
			OpenCurrent: len(pulls.open) > 0, RunsWhole: true, Repo: head.CommitRepo(), Place: ciHeadPlace(head),
		}, asked)
		if note := ciRecordNote(head, pulls.numbers, s.deps.CIRecords == nil, recorded, recordErr); note != "" {
			for name, answer := range answers {
				if answer.Case == cichecks.CaseReadFailed {
					answer.Detail += " " + note
					answers[name] = answer
				}
			}
		}
		atHeads[index].answers = answers
		if reader.readOnly || s.deps.CIRecords == nil || len(pulls.open) == 0 {
			continue
		}
		open, _ := ciOpenRowOf(pulls, head)
		if recordErr == nil && !recorded.Overflowed && ciListsUnheldSuite(read.runs, recorded.HeldSuites) ||
			ciRowRecordPartial(ctx, s.deps.CIRecords, open, head) {
			wholeReads = append(wholeReads, delivery.CIWholeRead{Repo: open.Repo, Number: open.Number, SHA: head.HeadSHA})
		}
	}
	reader.wholeReads = wholeReads
	return atHeads, nil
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

// ciRowRecordPartial says whether open's row, keyed under another repository than head's commit
// repository (a parent's, read with its own installation), holds a record of head under its key
// that a whole read repairs (ciRecordPartialAt): the reconcile reads that record under the row's
// key (cireconcile ownRecordPartial). A row with no record there asks nothing of it.
func ciRowRecordPartial(ctx context.Context, records delivery.CIRecords, open delivery.AttributedHead, head delivery.NewestHead) bool {
	if strings.EqualFold(open.Repo, head.CommitRepo()) {
		return false
	}
	return ciRecordPartialAt(ctx, records, open.Repo, open.Number, head.HeadSHA)
}

// ciRecordPartialAt says whether repo's record of the pull request number at sha is one a whole
// read repairs: the record is there, it did not overflow, and it holds no whole run list
// (RunsWhole) or lacks the facts of a suite it holds (HoldsEverySuite), the two the settler's
// repair asks for. A head with no record asks nothing: a read of the head's commit repository
// makes the first record of it.
func ciRecordPartialAt(ctx context.Context, records delivery.CIRecords, repo string, number int, sha string) bool {
	owner, name, err := refs.SplitGitHubRepo(repo)
	if err != nil {
		return false
	}
	reads, err := readCIRecords(ctx, records, owner, name, []int{number}, sha)
	if err != nil {
		return false
	}
	recorded := ciRecordedHeadOf(reads)
	if !recorded.Found || recorded.Overflowed {
		return false
	}
	var states []cistore.State
	for _, read := range reads {
		if read.held {
			states = append(states, read.state)
		}
	}
	held := cistore.MergeStates(states...)
	return !held.RunsWhole || !held.HoldsEverySuite()
}

type ciPulls struct {
	numbers []int
	open    []delivery.AttributedHead
}

func ciPullsAt(head delivery.NewestHead, attributed []delivery.AttributedHead) ciPulls {
	pulls := ciPullsFromRows(head, attributed)
	if !slices.Contains(pulls.numbers, head.Number) {
		pulls.numbers = append(pulls.numbers, head.Number)
	}
	return pulls
}

func ciPullsFromRows(head delivery.NewestHead, attributed []delivery.AttributedHead) ciPulls {
	var pulls ciPulls
	for _, row := range attributed {
		if !ciRowAt(row, head) {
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
	legacyAlias *delivery.AttributedHead
}

type ciRecordReadKey struct {
	head         ciHeadKey
	legacyNumber int
}

func (r ciRecordSelection) readKey() ciRecordReadKey {
	key := ciRecordReadKey{head: ciHeadKeyOf(r.CommitRepo(), r.HeadSHA)}
	if r.legacyAlias != nil {
		key.legacyNumber = r.legacyAlias.Number
	}
	return key
}

// ciRecordHeads answers, for a check and a head the results read compares it with, the head whose
// CI record the check reads there (ciRecordHead), from the rows of the issue's pull requests at the
// head and whether a parent's record holds a fact of the head in the read's CI serving (fact):
// Dispatch's own record (evidence) after the switch, and before it (listener) whether the App is
// installed on the parent's pull request.
type ciRecordHeads struct {
	reader   *comparisonReader
	issueKey string
	inGate   bool
	evidence cievents.Reader
	listener bool
	rows     []delivery.AttributedHead
	rowsRead bool
	known    map[ciHeadKey]bool
}

const ciScopedRecordMissing = "Dispatch holds no pull request that identifies the check's CI repository at this commit."

func (r *ciRecordHeads) of(ctx context.Context, head delivery.NewestHead, scope string, check displaymodel.CheckBlock) (ciRecordSelection, error) {
	if !r.rowsRead {
		rows, err := r.reader.attributedHeads(ctx, r.issueKey)
		if err != nil {
			return ciRecordSelection{}, err
		}
		r.rows, r.rowsRead = rows, true
	}
	filterBranches := check.When == docs.CheckWhenBeforeMerge && (r.reader.at == noCommitNamed || r.inGate)
	var candidates []delivery.NewestHead
	open := map[string]bool{}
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
		}
	}
	// A former head admitted for CI absence keeps its parent's pull request record.
	// A different pull request at the same commit cannot replace that record.
	// See ciScopedBridgeHead and ciUnscopedBridgeHead.
	if !strings.EqualFold(head.CommitRepo(), head.Repo) && head.Number != 0 && !heldAtCommit {
		candidates = []delivery.NewestHead{head}
		open[ciPullKey(head.Repo, head.Number)] = true
	}
	row, target := r.gateRow(head)
	if target {
		head = row.Newest()
		candidates = []delivery.NewestHead{head}
	}
	current := func(candidate delivery.NewestHead) bool { return open[ciPullKey(candidate.Repo, candidate.Number)] }
	record := ciRecordHead(head, scope, candidates, nil, current, func(repo string) (bool, error) {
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
			r.known = make(map[ciHeadKey]bool)
		}
		r.known[key] = fact
		return fact, nil
	})
	selected := ciRecordSelection{NewestHead: record}
	if r.listener && target && !strings.EqualFold(row.Repo, row.CommitRepo()) && strings.EqualFold(record.Repo, row.CommitRepo()) {
		selected.legacyAlias = &row
	}
	return selected, nil
}

// fact reports whether the parent's event record holds check evidence at sha, or, before the
// switch, a pull request keyed under repo is one the App is installed on (listenerCIFacts).
func (r *ciRecordHeads) fact(ctx context.Context, repo, sha string, candidates []delivery.NewestHead) (bool, error) {
	if r.evidence != nil {
		return parentCheckEvidence(ctx, r.evidence, repo, sha)
	}
	return listenerCIFacts(ctx, r.reader.server.deps.Store.Pool, candidates)(repo)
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
		if row.Number == g.number && strings.EqualFold(row.Repo, g.repo) && row.HeadSHA == head.HeadSHA &&
			strings.EqualFold(row.CommitRepo(), head.CommitRepo()) {
			return row, true
		}
	}
	return delivery.AttributedHead{}, false
}

// ciRecordHead is the head whose CI record a check whose ci_repo scopes it to scope reads at head,
// of the pull requests at its commit (candidates, each with its row's key as Repo and the commit's
// repository as HeadRepo; current says which have the commit as their head now): the one
// delivery.CIHeadFor takes (current first, then the lowest number), where the check's ci_repo names
// none or names one of its repositories. Its repository is the record's where it is the commit's;
// else, for a parent's pull request, the parent's where ci_repo names the parent
// (NewestHead.ScopedRepo), or where it names none and the parent's record holds a fact of the
// commit (NewestHead.CIRecordRepo: GitHub runs a fork pull request's pull_request workflows in the
// parent). If no candidate matches, the commit repository can supply the record only within scope.
// A zero head means no record can be selected. A nil hasFact holds no fact of any parent.
func ciRecordHead(head delivery.NewestHead, scope string, candidates []delivery.NewestHead, applies, current func(delivery.NewestHead) bool,
	hasFact func(repo string) (bool, error),
) delivery.NewestHead {
	own := delivery.NewestHead{Repo: head.CommitRepo(), Number: head.Number, HeadSHA: head.HeadSHA}
	if scope != "" && strings.EqualFold(scope, own.Repo) {
		return own
	}
	if applies == nil {
		applies = func(delivery.NewestHead) bool { return true }
	}
	chosen, found := delivery.CIHeadFor(candidates, scope, applies, current)
	if !found {
		if scope != "" {
			return delivery.NewestHead{}
		}
		return own
	}
	repo := chosen.ScopedRepo(scope)
	if scope == "" {
		if hasFact == nil {
			hasFact = func(string) (bool, error) { return false, nil }
		}
		repo = chosen.CIRecordRepo(hasFact)
	}
	if strings.EqualFold(repo, own.Repo) {
		return own
	}
	return delivery.NewestHead{Repo: repo, Number: chosen.Number, HeadSHA: head.HeadSHA}
}

func ciRecordNumbers(numbers []int, subject checkStateHead) []int {
	all := numbers
	for _, pr := range subject.pullRequests {
		if !slices.Contains(all, pr.number) {
			if len(all) == len(numbers) {
				all = slices.Clone(numbers)
			}
			all = append(all, pr.number)
		}
	}
	return all
}

func ciListsUnheldSuite(runs []cichecks.Run, held map[int64]bool) bool {
	return slices.ContainsFunc(runs, func(run cichecks.Run) bool {
		return run.AppID == cichecks.GitHubActionsAppID && run.SuiteID != 0 && !held[run.SuiteID]
	})
}

func ciRecordNote(head delivery.NewestHead, numbers []int, noBucket bool, recorded ciRecordedHead, err error) string {
	named := make([]string, len(numbers))
	for index, number := range numbers {
		named[index] = "#" + strconv.Itoa(number)
	}
	subject := head.CommitRepo() + " " + joinAnd(named)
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

func ciAt(check displaymodel.CheckBlock, name, at string, heads []delivery.NewestHead, atHead map[ciHeadKey]*model.CheckCI, words lineWords) *model.CheckCI {
	if at == noCommitNamed {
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

// ciFallbackRowLast puts the parent row that verified a CI-absent result last.
// The results read keeps one answer per commit repository and commit.
func ciFallbackRowLast(check *displaymodel.CheckBlock, heads []delivery.NewestHead) {
	slices.SortStableFunc(heads, func(a, b delivery.NewestHead) int {
		return ciFallbackRowRank(check, a) - ciFallbackRowRank(check, b)
	})
}

func ciFallbackRowRank(check *displaymodel.CheckBlock, head delivery.NewestHead) int {
	if !strings.EqualFold(head.Repo, head.CommitRepo()) && hasCIAbsenceAt(check, head.CommitRepo(), head.HeadSHA) {
		return 1
	}
	return 0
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
				heads = withCIHead(heads, head.Newest())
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
				heads = append(heads, head.Newest())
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
			heads = withCIHead(heads, head.Newest())
		}
	}
	return heads
}

// gateCI is, in the gate's read for a parent's pull request at its head (gateKey, namedBasis), that
// head's CI where atHead holds it, so that only that head's CI decides the check
// (namedCommitStands), whatever other heads hold the same commit; ci, the CI ciAt chose, elsewhere.
func gateCI(gateKey *ciHeadKey, atHead map[ciHeadKey]*model.CheckCI, ci *model.CheckCI) *model.CheckCI {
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

type ciHeadRead struct {
	runs []cichecks.Run
	byID map[int64]*ciRun
	err  error
}

func (s *server) readCIHeads(ctx context.Context, heads []delivery.NewestHead, asked []string, ciMaps map[string]cichecks.Map, ordinaryHeads map[ciHeadKey]bool) []ciHeadRead {
	ctx, cancel := s.ciReadBound(ctx)
	defer cancel()
	reads := make([]ciHeadRead, len(heads))
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(ciHeadReadConcurrency)
	for index, head := range heads {
		if !ordinaryHeads[ciHeadKeyOf(head.CommitRepo(), head.HeadSHA)] {
			continue
		}
		group.Go(func() error {
			reads[index] = s.readCIRuns(groupCtx, head, ciMaps[refs.RepoKey(head.CommitRepo())].RunNames(asked))
			return nil
		})
	}
	_ = group.Wait()
	return reads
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
	if order := b.OrderTime().Compare(a.OrderTime()); order != 0 {
		return order
	}
	return strings.Compare(b.ID, a.ID)
}

// provedCI is one check a CI job proves, as the results read derives it: heads, the heads it is
// compared with, and records, at each of them, the head whose CI record it reads (ciRecordHeads).
type provedCI struct {
	check     *displaymodel.CheckBlock
	name      string
	repo      string
	scope     string
	heads     []delivery.NewestHead
	records   []ciRecordSelection
	reason    string
	unordered bool
}

func ciRepoScope(check displaymodel.CheckBlock) string {
	return ciRepoScopeOf(check.CIRepo)
}

func ciRepoScopeOf(repo string) string {
	scope, _ := checkapply.RepoScope(repo)
	return scope
}

func (s *server) readCIRuns(ctx context.Context, head delivery.NewestHead, names map[string]struct{}) ciHeadRead {
	owner, repo, err := refs.SplitGitHubRepo(head.CommitRepo())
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
	read := ciHeadRead{byID: make(map[int64]*ciRun)}
	err = s.deps.GitHub.ScanCommitCheckRuns(ctx, token, owner, repo, sha, ciCheckRunPages, func(runs []github.CheckRun) {
		for i := range runs {
			run := &runs[i]
			if _, asked := names[run.GetName()]; !asked {
				continue
			}
			if _, held := read.byID[run.GetID()]; held {
				continue
			}
			kept := ciRunOf(run)
			read.byID[kept.id] = kept
			read.runs = append(read.runs, cichecks.Run{
				ID: kept.id, Name: kept.name, AppID: kept.app.id, AppSlug: kept.app.slug, SuiteID: run.GetCheckSuite().GetID(),
				Status: kept.status, Conclusion: kept.conclusion, StartedAt: run.GetStartedAt().Time, CompletedAt: kept.completedAt,
				URL: kept.htmlURL,
			})
		}
	})
	if errors.Is(err, githubapp.PageLimitError(ciCheckRunPages)) {
		return ciHeadRead{err: fmt.Errorf("the check runs did not end within %d pages", ciCheckRunPages)}
	}
	if err != nil {
		return ciHeadRead{err: err}
	}
	return read
}

func ciUnreadDetail(head delivery.NewestHead, err error) string {
	return fmt.Sprintf("GitHub could not be read for the check runs of %s at %s: %s.",
		head.CommitRepo(), head.HeadSHA, gitHubErrorText(err, false))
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
		if limited.Incomplete {
			return err.Error()
		}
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
		startedAt: object.GetStartedAt().Time, completedAt: object.GetCompletedAt().Time,
		title: object.Output.GetTitle(), summary: object.Output.GetSummary(),
		app: ciAppOf(object),
	}
}

func ciAppOf(run *github.CheckRun) ciApp {
	return ciApp{id: run.GetApp().GetID(), slug: run.GetApp().GetSlug()}
}

func ciRunOfSelection(run cichecks.Run) *ciRun {
	return &ciRun{
		id: run.ID, name: run.Name, status: run.Status, conclusion: run.Conclusion,
		startedAt: run.StartedAt, completedAt: run.CompletedAt, htmlURL: run.URL, app: ciApp{id: run.AppID, slug: run.AppSlug},
	}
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
		Commit: head.HeadSHA, Repo: head.CommitRepo(), Result: result.ID, URL: jobURL,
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
	return fmt.Sprintf("%s, the head of %s#%d", head.HeadSHA, head.CommitRepo(), head.Number)
}

func ciUnconcluded(check displaymodel.CheckBlock, name string, head *delivery.NewestHead, state, ciCase, detail string, words lineWords) *model.CheckCI {
	ci := &model.CheckCI{
		Run: name, State: state, Case: ciCase, Detail: detail,
		Line: fmt.Sprintf("- Check %s (%s): %s has no result (%s)", check.BlockID, check.When, ciRunOfLine(name, words), ciCase),
	}
	if head != nil {
		ci.Commit, ci.Repo = head.HeadSHA, head.CommitRepo()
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
