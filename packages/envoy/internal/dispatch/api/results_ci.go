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

	"github.com/google/go-github/v93/github"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/cievidence"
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
	words, event, err := s.readLineWordsAndCIServing(ctx)
	if err != nil {
		return nil, err
	}
	if windowEvent, ok := mergebot.WindowCIServingOf(ctx); gate != nil && ok && windowEvent != event {
		return nil, errors.New("the CI serving mode changed after the merge window read the head")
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
		atHeads, err = s.readCIAtHeads(ctx, reader, issueKey, heads, asked, ordinaryHeads, bridgeSubjects)
	}
	if err != nil {
		return nil, err
	}
	if reader.captureItemIdentities {
		if reader.itemCI == nil {
			reader.itemCI = make(map[string]map[ciHeadKey]bool, len(proved))
		}
		for _, p := range proved {
			for key, hidden := range p.itemHidden {
				p.itemHidden[key] = hidden || selectedItems[key]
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
	supersessions := ciSupersessionReads{proved: proved}
	type diagnosticKey struct {
		head     ciHeadKey
		name     string
		fallback bool
	}
	var diagnostics map[diagnosticKey]bool
	logCannotDecide := func(head delivery.NewestHead, name string, fallback bool, selected cichecks.Answer, pulls []int, gap string) {
		if gate == nil || event {
			return
		}
		key := diagnosticKey{ciHeadKeyOf(head.Repo, head.HeadSHA), name, fallback}
		if diagnostics[key] {
			return
		}
		if gap == "" {
			gap = "suite facts missing"
		}
		if fact, ok := ciRecordCannotDecide(selected, gap); ok {
			s.log().Info("dispatch: merge gate: the listener's CI record cannot decide a check", "issue", issueKey,
				"repo", head.Repo, "pull_requests", pulls, "head", head.HeadSHA, "check_run", name, "fact", fact,
				"missing_suites", selected.Missing, "detail", selected.Detail)
			if diagnostics == nil {
				diagnostics = make(map[diagnosticKey]bool)
			}
			diagnostics[key] = true
		}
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
		for _, head := range p.heads {
			key := ciHeadKeyOf(head.Repo, head.HeadSHA)
			if gate != nil && gate.skips(reader.at, head) {
				continue
			}
			at := atHeads[headIndex[key]]
			fallback := hasCIAbsenceAt(p.check, head.Repo, head.HeadSHA)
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
			listed := gate == nil && ordinaryHeads[key] && at.read.err == nil
			if fallback && !event && at.mapErr == nil {
				subject, found := bridgeSubjects[key]
				if !found {
					atHead[key] = bridgeUnreadCase(*p.check, p.name, head, "Dispatch has no verified listener record for this head in the requested read.", words, unreadCase).ci
					continue
				}
				answer, err := s.readBridgeCIAt(ctx, reader, bridgeReads, subject, at, *p.check, p.name, head, listed, &supersessions, words, unreadCase)
				if err != nil {
					return nil, err
				}
				atHead[key] = answer.ci
				if gate != nil && answer.cannotDecide.Case != "" {
					bucket := bridgeReads[key]
					logCannotDecide(head, p.name, true, answer.cannotDecide,
						ciRecordNumbers(nil, subject), bucket.gap(s.deps.CIRecords == nil))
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
					text.HeadRunes(ciRecordUnreadDetail(head.Repo+"#"+strconv.Itoa(head.Number), head.HeadSHA, at.recordErr), ciUnreadDetailRunes), words)
			default:
				if at.undecided == ciCaseRecordUndecided {
					logCannotDecide(head, p.name, false, selected, at.recordPulls, at.recordGap)
				}
				if fallback {
					bridge, err := eventBridgeCIAnswer(ctx, s.deps.Store.Pool, at.absenceVerified, selected, at.read.byID, *p.check, p.name, head, false, &supersessions, words, unreadCase)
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
		p.check.CI = ciAt(*p.check, p.name, reader.at, p.heads, atHead, words)
		answers[p.check.BlockID] = atHead
	}
	if reader.captureItemIdentities {
		if err := s.withholdCIOutput(ctx, proved); err != nil {
			return nil, err
		}
	}
	return answers, nil
}

type ciAtHead struct {
	skipped         bool
	mapErr          error
	ciMap, ownMap   cichecks.Map
	absenceVerified bool
	bucket          *headCIRecords
	read            ciHeadRead
	recordErr       error
	answers         map[string]cichecks.Answer
	recordPulls     []int
	recordGap       string
	undecided       string
}

func (*ciGate) skips(at string, head delivery.NewestHead) bool {
	return head.HeadSHA != at
}

func (s *server) ciAtHeadsOf(ctx context.Context, reader *comparisonReader, heads []delivery.NewestHead, gate *ciGate) ([]ciAtHead, int, error) {
	atHeads := make([]ciAtHead, len(heads))
	var repos []string
	read := 0
	for index, head := range heads {
		if gate != nil && gate.skips(reader.at, head) {
			atHeads[index].skipped = true
			continue
		}
		read++
		if key := refs.RepoKey(head.Repo); !slices.Contains(repos, key) {
			repos = append(repos, key)
		}
	}
	if read == 0 {
		return atHeads, 0, nil
	}
	ciMaps, ownMaps, err := reader.facts.ciMaps(ctx, s.deps.Store.Pool, repos)
	if err != nil {
		for index := range atHeads {
			if !atHeads[index].skipped {
				atHeads[index].mapErr = err
			}
		}
	}
	for index, head := range heads {
		key := refs.RepoKey(head.Repo)
		atHeads[index].ciMap, atHeads[index].ownMap = ciMaps[key], ownMaps[key]
	}
	return atHeads, read, err
}

func (s *server) readCIRecordAt(ctx context.Context, reader *comparisonReader, issueKey string, heads []delivery.NewestHead, asked []string, gate *ciGate) ([]ciAtHead, error) {
	atHeads, read, err := s.ciAtHeadsOf(ctx, reader, heads, gate)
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
			asks = append(asks, cievents.HeadRef{Repo: head.Repo, SHA: head.HeadSHA})
		}
	}
	records := reader.facts.ciRecords(ctx, asks)
	for index, head := range heads {
		at := &atHeads[index]
		if at.skipped {
			continue
		}
		recorded, hidden, err := records[0].Head, records[0].hidden, records[0].err
		records = records[1:]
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
		current := ciOpenCurrent(head, attributed)
		at.absenceVerified = eventAbsenceVerified(recorded)
		at.answers, at.read.byID = ciSelect(recorded, s.deps.DispatchChecks, at.ciMap, asked, current, head)
		if !hidden && !reflect.DeepEqual(at.ciMap, at.ownMap) {
			own, _ := ciSelect(recorded, s.deps.DispatchChecks, at.ownMap, asked, current, head)
			hidden = !reflect.DeepEqual(own, at.answers)
		}
		if hidden {
			reader.hideCI(head)
		}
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
				"repo", head.Repo, "head", head.HeadSHA, "check_run", name, "fact", fact, "detail", answers[name].Detail)
		}
	}
}

func ciOpenCurrent(head delivery.NewestHead, attributed []delivery.AttributedHead) bool {
	key := ciHeadKeyOf(head.Repo, head.HeadSHA)
	return slices.ContainsFunc(attributed, func(row delivery.AttributedHead) bool {
		return row.Open && ciHeadKeyOf(row.Repo, row.HeadSHA) == key
	})
}

// hidesPullAt says whether the listener's record at head is also read for a pull request that the caller may not
// read, whose number the answer's detail can name.
func (c *comparisonReader) hidesPullAt(head delivery.NewestHead, attributed []delivery.AttributedHead) bool {
	key := ciHeadKeyOf(head.Repo, head.HeadSHA)
	return slices.ContainsFunc(attributed, func(row delivery.AttributedHead) bool {
		return c.itemHeads[row] && ciHeadKeyOf(row.Repo, row.HeadSHA) == key
	})
}

func (s *server) readCIRecordsAt(ctx context.Context, reader *comparisonReader, issueKey string, heads []delivery.NewestHead, asked []string, gate *ciGate, bridgeSubjects map[ciHeadKey]checkStateHead) ([]ciAtHead, error) {
	atHeads, read, err := s.ciAtHeadsOf(ctx, reader, heads, gate)
	if read == 0 || err != nil {
		return atHeads, nil
	}
	attributed, err := reader.attributedHeads(ctx, issueKey)
	if err != nil {
		return nil, err
	}
	for index, head := range heads {
		at := &atHeads[index]
		if at.skipped {
			continue
		}
		pulls := ciPullsAt(head, attributed)
		numbers := ciRecordNumbers(pulls.numbers, bridgeSubjects[ciHeadKeyOf(head.Repo, head.HeadSHA)])
		var recorded ciRecordedHead
		var bucket headCIRecords
		owner, repo, recordErr := refs.SplitGitHubRepo(head.Repo)
		if recordErr != nil {
			bucket = headCIRecordsOf(nil, recordErr)
		} else {
			gate.noteRecords(owner, repo, numbers, head.HeadSHA)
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
		at.undecided = ciCaseRecordUndecided
		if note := ciRecordNote(head, pulls.numbers, s.deps.CIRecords == nil, recorded, recordErr); note != "" {
			if recordErr != nil {
				at.undecided = ciCaseReadFailed
			}
			at.answers = make(map[string]cichecks.Answer, len(asked))
			for _, name := range asked {
				at.answers[name] = cichecks.Answer{Case: cichecks.CaseReadFailed, Detail: note}
			}
		} else {
			at.answers, at.read.byID = ciSelectRecorded(recorded, at.ciMap, asked, len(pulls.open) > 0, head)
		}
		at.recordPulls = pulls.numbers
		at.recordGap = ciRecordGap(recorded, s.deps.CIRecords == nil, true)
	}
	return atHeads, nil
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
		RunsWhole: recorded.RunsWhole, Repo: head.Repo, Place: ciHeadPlace(head)}, byID
}

func (s *server) readCIAtHeads(ctx context.Context, reader *comparisonReader, issueKey string, heads []delivery.NewestHead, asked []string, ordinaryHeads map[ciHeadKey]bool, bridgeSubjects map[ciHeadKey]checkStateHead) ([]ciAtHead, error) {
	atHeads, _, err := s.ciAtHeadsOf(ctx, reader, heads, nil)
	if err != nil {
		return atHeads, nil
	}
	reads := s.readCIHeads(ctx, heads, asked, atHeads, ordinaryHeads)
	attributed, err := reader.attributedHeads(ctx, issueKey)
	if err != nil {
		return nil, err
	}
	var wholeReads []delivery.CIWholeRead
	for index, head := range heads {
		read := reads[index]
		if !ordinaryHeads[ciHeadKeyOf(head.Repo, head.HeadSHA)] {
			continue
		}
		at := &atHeads[index]
		at.read = read
		if read.err != nil {
			continue
		}
		pulls := ciPullsAt(head, attributed)
		numbers := ciRecordNumbers(pulls.numbers, bridgeSubjects[ciHeadKeyOf(head.Repo, head.HeadSHA)])
		owner, repo, _ := refs.SplitGitHubRepo(head.Repo)
		recordReads, recordErr := readCIRecords(ctx, s.deps.CIRecords, owner, repo, pulls.numbers, head.HeadSHA)
		var recorded ciRecordedHead
		if recordErr == nil {
			recorded = ciRecordedHeadOf(recordReads)
		}
		extra, extraErr := readCIRecords(ctx, s.deps.CIRecords, owner, repo, numbers[len(pulls.numbers):], head.HeadSHA)
		bucket := headCIRecordsOf(append(recordReads, extra...), errors.Join(recordErr, extraErr))
		at.bucket = &bucket
		selectWith := func(ciMap cichecks.Map) map[string]cichecks.Answer {
			return cichecks.Select(cichecks.Head{
				Map: ciMap, Runs: read.runs, Suites: recorded.Suites,
				OpenCurrent: len(pulls.open) > 0, RunsWhole: true, Repo: head.Repo, Place: ciHeadPlace(head),
			}, asked)
		}
		answers := selectWith(at.ciMap)
		if reader.hidesPullAt(head, attributed) ||
			!reflect.DeepEqual(at.ciMap, at.ownMap) && !reflect.DeepEqual(selectWith(at.ownMap), answers) {
			reader.hideCI(head)
		}
		if note := ciRecordNote(head, pulls.numbers, s.deps.CIRecords == nil, recorded, recordErr); note != "" {
			for name, answer := range answers {
				if answer.Case == cichecks.CaseReadFailed {
					answer.Detail += " " + note
					answers[name] = answer
				}
			}
		}
		at.answers = answers
		if reader.readOnly || s.deps.CIRecords == nil || len(pulls.open) == 0 || recordErr != nil || recorded.Overflowed ||
			!ciListsUnheldSuite(read.runs, recorded.HeldSuites) {
			continue
		}
		open := pulls.open[0]
		if i := slices.IndexFunc(pulls.open, func(row delivery.AttributedHead) bool { return row.Number == head.Number }); i >= 0 {
			open = pulls.open[i]
		}
		wholeReads = append(wholeReads, delivery.CIWholeRead{Repo: open.RowRepo(), Number: open.Number, SHA: head.HeadSHA})
	}
	reader.wholeReads = wholeReads
	return atHeads, nil
}

type ciPulls struct {
	numbers []int
	open    []delivery.AttributedHead
}

func ciPullsAt(head delivery.NewestHead, attributed []delivery.AttributedHead) ciPulls {
	var pulls ciPulls
	key := ciHeadKeyOf(head.Repo, head.HeadSHA)
	for _, row := range attributed {
		if ciHeadKeyOf(row.Repo, row.HeadSHA) != key {
			continue
		}
		if !slices.Contains(pulls.numbers, row.Number) {
			pulls.numbers = append(pulls.numbers, row.Number)
		}
		if row.Open && !slices.ContainsFunc(pulls.open, func(open delivery.AttributedHead) bool {
			return open.Number == row.Number && strings.EqualFold(open.RowRepo(), row.RowRepo())
		}) {
			pulls.open = append(pulls.open, row)
		}
	}
	if !slices.Contains(pulls.numbers, head.Number) {
		pulls.numbers = append(pulls.numbers, head.Number)
	}
	return pulls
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
	subject := head.Repo + " " + joinAnd(named)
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

type ciHeadRead struct {
	runs []cichecks.Run
	byID map[int64]*ciRun
	err  error
}

func (s *server) readCIHeads(ctx context.Context, heads []delivery.NewestHead, asked []string, atHeads []ciAtHead, ordinaryHeads map[ciHeadKey]bool) []ciHeadRead {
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
			reads[index] = s.readCIRuns(groupCtx, head, atHeads[index].ciMap.RunNames(asked))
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
		head.Repo, head.HeadSHA, gitHubErrorText(err, false))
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
	observed, withoutOutput := ciObserved(*run, ciObservedOutputRunes)
	result := ciDerivedResult(check, head, ciResultIDPrefix+strconv.FormatInt(run.id, 10), run.name,
		observed, withoutOutput, proof.Verdict, run.app.slug, run.completedAt)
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
	withoutOutput := make([]string, len(concluded))
	var createdAt time.Time
	for index, run := range concluded {
		ids[index] = strconv.FormatInt(run.id, 10)
		names[index] = run.name
		whole, bare := ciObserved(*run, share)
		observed[index], withoutOutput[index] = "CI run "+run.name+"\n"+whole, "CI run "+run.name+"\n"+bare
		if run.completedAt.After(createdAt) {
			createdAt = run.completedAt
		}
	}
	var jobURL string
	if len(concluded) == 1 {
		jobURL = concluded[0].htmlURL
	}
	return ciDerivedResult(check, head, ciResultIDPrefix+strings.Join(ids, "+"), strings.Join(names, " + "),
		strings.Join(observed, "\n\n"), strings.Join(withoutOutput, "\n\n"), verdict, concluded[0].app.slug, createdAt), jobURL
}

func ciDerivedResult(check displaymodel.CheckBlock, head delivery.NewestHead, id, run, observed, withoutOutput, verdict, appSlug string, createdAt time.Time) displaymodel.CheckResult {
	return displaymodel.CheckResult{
		ID:       id,
		IssueKey: check.IssueKey, CheckIssueKey: check.IssueKey,
		CheckArtifactID: check.ArtifactID, CheckBlockID: check.BlockID,
		CheckVersion: check.Version, CheckSHA256: check.SHA256,
		Role: ciResultRole, Surface: check.Surface, Run: run, Observed: observed, ObservedWithoutOutput: withoutOutput,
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

// ciObserved is what a result from run observes: whole, and without the output that the run's App wrote.
func ciObserved(run ciRun, outputRunes int) (whole, withoutOutput string) {
	conclusion, address := "conclusion: "+run.conclusion, ""
	if run.htmlURL != "" {
		address = "\n" + run.htmlURL
	}
	output := run.title
	if output != "" && run.summary != "" {
		output += "\n"
	}
	output += run.summary
	if output == "" {
		return conclusion + address, conclusion + address
	}
	return conclusion + "\n" + text.HeadRunes(output, outputRunes) + address, conclusion + address
}
