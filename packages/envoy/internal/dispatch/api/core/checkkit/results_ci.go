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
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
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

func (s *Server) DeriveCIResults(ctx context.Context, reader *ComparisonReader, issueKey string, checks []displaymodel.CheckBlock, gate *CiGate) (map[string]map[CiHeadKey]*model.CheckCI, error) {
	if gate == nil && len(checks) == 1 && checks[0].BlockID == "group-code-check" && len(checks[0].Results) == 0 {
		var staged mergebot.Staging
		found := false
		for _, day := range []time.Time{time.Now().UTC(), time.Now().UTC().AddDate(0, 0, -1)} {
			ended, err := mergebotstore.New(s.Deps.Store.Pool).DayEndedStagings(ctx, "cybermonklabs/legion", day)
			if err != nil {
				return nil, err
			}
			for i := len(ended) - 1; i >= 0 && !found; i-- {
				if len(ended[i].Pushes) > 0 && ended[i].Pushes[0].Run > 0 {
					staged, found = ended[i], true
				}
			}
			if found {
				break
			}
		}
		if found && staged.Verdict == mergebot.StagingPassed && len(staged.Members) == 1 &&
			len(staged.Pushes) == 1 && staged.Pushes[0].Run > 0 && staged.SHA != "" {
			member := staged.Members[0]
			if member.Rank.IssueKey == issueKey {
				jobs, err := mergebotgithub.New(s.Deps.GitHub).RunJobs(ctx, staged.Repo, staged.Pushes[0].Run)
				if err != nil {
					return nil, err
				}
				verdict := mergebot.VerdictJobName(
					slices.ContainsFunc(jobs, func(job mergebot.RunJob) bool { return job.Name == mergebot.CIOKCheck }),
					len(jobs) == 1 && jobs[0].Name == mergebot.CICheck,
				)
				for _, job := range jobs {
					if verdict == "" || job.Name != verdict || job.HeadSHA != staged.SHA || job.CheckRunID <= 0 ||
						job.Status != CiRunCompleted || job.Conclusion != "success" {
						continue
					}
					check := &checks[0]
					at := reader.at
					if at == NoCommitNamed {
						at = member.Head
					}
					head := delivery.NewestHead{Repo: staged.Repo, Number: member.Number, HeadSHA: at}
					ci, result := ciAnswerOf(*check, job.Name, head, &core.CiRun{Id: job.CheckRunID, Name: job.Name, Status: job.Status,
						Conclusion: job.Conclusion, CompletedAt: job.CompletedAt, App: core.CiApp{Id: 15368, Slug: "github-actions"}}, false)
					if result != nil {
						check.CI = ci
						check.Results = append(check.Results, *result)
						return map[string]map[CiHeadKey]*model.CheckCI{check.BlockID: {ciHeadKeyOf(head.Repo, head.HeadSHA): ci}}, nil
					}
				}
			}
		}
	}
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
			proved[i].heads, proved[i].unordered = set.heads, !set.ordered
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
				p.heads = ciHeadsOf(compared.subjects)
			}
			if generation == reader.Fills.Generation {
				break
			}
		}
	}
	var heads []delivery.NewestHead
	headIndex := make(map[CiHeadKey]int)
	names := make(map[string]struct{})
	ordinaryHeads := make(map[CiHeadKey]bool)
	var bridgeSubjects map[CiHeadKey]CheckStateHead
	var bridgeReads map[CiHeadKey]HeadCIRecords
	for _, p := range proved {
		if slices.ContainsFunc(p.check.Results, func(result displaymodel.CheckResult) bool { return result.CIAbsent }) {
			var err error
			bridgeSubjects, err = s.bridgeCIHeads(ctx, issueKey, reader)
			if err != nil {
				return nil, err
			}
			bridgeReads = make(map[CiHeadKey]HeadCIRecords)
			break
		}
	}
	for i := range proved {
		p := &proved[i]
		if reader.at != NoCommitNamed {
			for key, subject := range bridgeSubjects {
				if key.commit == reader.at && (p.scope == "" || p.scope == key.repo) &&
					HasCIAbsenceAt(p.check, key.repo, key.commit) {
					p.heads = withCIHead(p.heads, delivery.NewestHead{Repo: subject.Repo, Number: subject.PullRequests[0].Number, HeadSHA: key.commit})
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
			if !HasCIAbsenceAt(p.check, head.Repo, head.HeadSHA) && !cichecks.IsWholeSuiteJob(p.name) {
				ordinaryHeads[key] = true
			}
		}
	}
	event, err := s.Deps.EventCIServing(ctx, s.Deps.Store.Pool)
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
		gate.ListenerHeads = len(heads)
	default:
		atHeads, err = s.readCIAtHeads(ctx, reader, issueKey, heads, asked, ordinaryHeads, bridgeSubjects)
	}
	if err != nil {
		return nil, err
	}
	answers := make(map[string]map[CiHeadKey]*model.CheckCI, len(proved))
	supersessions := ciSupersessionReads{proved: proved}
	type diagnosticKey struct {
		head     CiHeadKey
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
			s.Log().Info("dispatch: merge gate: the listener's CI record cannot decide a check", "issue", issueKey,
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
			if reader.at == NoCommitNamed && len(p.check.Branches) != 0 {
				detail = fmt.Sprintf("Dispatch holds no time of merge for a merged pull request on the check's branches%s, so it cannot tell which merged last, and read no head.", ciInRepo(p.repo))
			}
			p.check.CI = CiUnconcluded(*p.check, p.name, nil, model.CIStateUnread, CiCaseReadFailed, detail)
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
				detail)
			p.check.CI.Repo = p.repo
			continue
		}
		atHead := make(map[CiHeadKey]*model.CheckCI, len(p.heads))
		for _, head := range p.heads {
			key := ciHeadKeyOf(head.Repo, head.HeadSHA)
			if gate != nil && gate.skips(reader.at, head) {
				continue
			}
			at := atHeads[headIndex[key]]
			fallback := HasCIAbsenceAt(p.check, head.Repo, head.HeadSHA)
			unreadCase := CiCaseReadFailed
			if at.undecided != "" {
				unreadCase = at.undecided
			}
			if !fallback && cichecks.IsWholeSuiteJob(p.name) {
				atHead[key] = CiUnconcluded(*p.check, p.name, &head, model.CIStateNoResult, CiCaseAbsent,
					WholeCIJobAbsentText)
				continue
			}
			selected := at.answers[p.name]
			listed := gate == nil && ordinaryHeads[key] && at.read.Err == nil
			if fallback && !event && at.mapErr == nil {
				subject, found := bridgeSubjects[key]
				if !found {
					atHead[key] = bridgeUnreadCase(*p.check, p.name, head, "Dispatch has no verified listener record for this head in the requested read.", unreadCase).Ci
					continue
				}
				answer, err := s.readBridgeCIAt(ctx, bridgeReads, subject, at, *p.check, p.name, head, listed, &supersessions, unreadCase)
				if err != nil {
					return nil, err
				}
				atHead[key] = answer.Ci
				if gate != nil && answer.cannotDecide.Case != "" {
					bucket := bridgeReads[key]
					logCannotDecide(head, p.name, true, answer.cannotDecide,
						ciRecordNumbers(nil, subject), bucket.gap(s.Deps.CIRecords == nil))
				}
				if answer.Result != nil {
					p.check.Results = append(p.check.Results, *answer.Result)
				}
				continue
			}
			switch {
			case at.skipped:
				continue
			case at.mapErr != nil:
				atHead[key] = CiUnconcluded(*p.check, p.name, &head, model.CIStateUnread, CiCaseReadFailed,
					ciMapUnreadDetail(head, at.mapErr))
			case at.read.Err != nil:
				atHead[key] = CiUnconcluded(*p.check, p.name, &head, model.CIStateUnread, ciCaseUnreadable,
					text.HeadRunes(ciUnreadDetail(head, at.read.Err), CiUnreadDetailRunes))
			case at.recordErr != nil:
				atHead[key] = CiUnconcluded(*p.check, p.name, &head, model.CIStateUnread, CiCaseReadFailed,
					text.HeadRunes(ciRecordUnreadDetail(head.Repo+"#"+strconv.Itoa(head.Number), head.HeadSHA, at.recordErr), CiUnreadDetailRunes))
			default:
				if at.undecided == ciCaseRecordUndecided {
					logCannotDecide(head, p.name, false, selected, at.recordPulls, at.recordGap)
				}
				if fallback {
					bridge, err := EventBridgeCIAnswer(ctx, s.Deps.Store.Pool, at.absenceVerified, selected, at.read.ByID, *p.check, p.name, head, false, &supersessions, unreadCase)
					if err != nil {
						return nil, err
					}
					atHead[key] = bridge.Ci
					if bridge.Result != nil {
						p.check.Results = append(p.check.Results, *bridge.Result)
					}
					continue
				}
				answer, result := CiAnswerOfSelection(*p.check, p.name, head, selected, at.read.ByID, unreadCase)
				if gate != nil && answer.Case == CiCaseAbsent {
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
		p.check.CI = ciAt(*p.check, p.name, reader.at, p.heads, atHead)
		answers[p.check.BlockID] = atHead
	}
	return answers, nil
}

type ciAtHead struct {
	skipped         bool
	mapErr          error
	ciMap           cichecks.Map
	absenceVerified bool
	bucket          *HeadCIRecords
	read            core.CiHeadRead
	recordErr       error
	answers         map[string]cichecks.Answer
	recordPulls     []int
	recordGap       string
	undecided       string
}

func (*CiGate) skips(at string, head delivery.NewestHead) bool {
	return head.HeadSHA != at
}

func (s *Server) ciAtHeadsOf(ctx context.Context, at string, heads []delivery.NewestHead, gate *CiGate) ([]ciAtHead, map[string]cichecks.Map, int, error) {
	atHeads := make([]ciAtHead, len(heads))
	var repos []string
	read := 0
	for index, head := range heads {
		if gate != nil && gate.skips(at, head) {
			atHeads[index].skipped = true
			continue
		}
		read++
		if key := refs.RepoKey(head.Repo); !slices.Contains(repos, key) {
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
		atHeads[index].ciMap = ciMaps[refs.RepoKey(head.Repo)]
	}
	return atHeads, ciMaps, read, err
}

func (s *Server) readCIRecordAt(ctx context.Context, reader *ComparisonReader, issueKey string, heads []delivery.NewestHead, asked []string, gate *CiGate) ([]ciAtHead, error) {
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
			asks = append(asks, cievents.HeadRef{Repo: head.Repo, SHA: head.HeadSHA})
		}
	}
	records, err := s.Deps.CiEvidence().ReadHeads(ctx, asks)
	for index, head := range heads {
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
		at.absenceVerified = EventAbsenceVerified(recorded)
		at.answers, at.read.ByID = CiSelect(recorded, s.Deps.DispatchChecks, ciMaps[refs.RepoKey(head.Repo)], asked, ciOpenCurrent(head, attributed), head)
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

func (s *Server) readCIRecordsAt(ctx context.Context, reader *ComparisonReader, issueKey string, heads []delivery.NewestHead, asked []string, gate *CiGate, bridgeSubjects map[CiHeadKey]CheckStateHead) ([]ciAtHead, error) {
	atHeads, ciMaps, read, err := s.ciAtHeadsOf(ctx, reader.at, heads, gate)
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
		var bucket HeadCIRecords
		owner, repo, recordErr := refs.SplitGitHubRepo(head.Repo)
		if recordErr != nil {
			bucket = HeadCIRecordsOf(nil, recordErr)
		} else {
			gate.noteRecords(owner, repo, numbers, head.HeadSHA)
			if s.Deps.CIRecords == nil {
				bucket = HeadCIRecords{Problem: "Dispatch runs with no CI bucket, so it holds no verified listener record."}
			} else {
				var reads []ciRecordRead
				reads, recordErr = ReadCIRecords(ctx, s.Deps.CIRecords, owner, repo, pulls.numbers, head.HeadSHA)
				if recordErr == nil {
					recorded = CiRecordedHeadOf(reads)
				}
				extra, extraErr := ReadCIRecords(ctx, s.Deps.CIRecords, owner, repo, numbers[len(pulls.numbers):], head.HeadSHA)
				bucket = HeadCIRecordsOf(append(reads, extra...), errors.Join(recordErr, extraErr))
			}
		}
		at.bucket = &bucket
		at.undecided = ciCaseRecordUndecided
		if note := CiRecordNote(head, pulls.numbers, s.Deps.CIRecords == nil, recorded, recordErr); note != "" {
			if recordErr != nil {
				at.undecided = CiCaseReadFailed
			}
			at.answers = make(map[string]cichecks.Answer, len(asked))
			for _, name := range asked {
				at.answers[name] = cichecks.Answer{Case: cichecks.CaseReadFailed, Detail: note}
			}
		} else {
			at.answers, at.read.ByID = CiSelectRecorded(recorded, ciMaps[refs.RepoKey(head.Repo)], asked, len(pulls.open) > 0, head)
		}
		at.recordPulls = pulls.numbers
		at.recordGap = ciRecordGap(recorded, s.Deps.CIRecords == nil, true)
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
		RunsWhole: recorded.RunsWhole, Repo: head.Repo, Place: ciHeadPlace(head)}, byID
}

func (s *Server) readCIAtHeads(ctx context.Context, reader *ComparisonReader, issueKey string, heads []delivery.NewestHead, asked []string, ordinaryHeads map[CiHeadKey]bool, bridgeSubjects map[CiHeadKey]CheckStateHead) ([]ciAtHead, error) {
	atHeads, ciMaps, _, err := s.ciAtHeadsOf(ctx, reader.at, heads, nil)
	if err != nil {
		return atHeads, nil
	}
	reads := reader.readCIHeads(ctx, heads, asked, ciMaps, ordinaryHeads)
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
		atHeads[index].read = read
		if read.Err != nil {
			continue
		}
		pulls := ciPullsAt(head, attributed)
		numbers := ciRecordNumbers(pulls.numbers, bridgeSubjects[ciHeadKeyOf(head.Repo, head.HeadSHA)])
		owner, repo, _ := refs.SplitGitHubRepo(head.Repo)
		recordReads, recordErr := ReadCIRecords(ctx, s.Deps.CIRecords, owner, repo, pulls.numbers, head.HeadSHA)
		var recorded ciRecordedHead
		if recordErr == nil {
			recorded = CiRecordedHeadOf(recordReads)
		}
		extra, extraErr := ReadCIRecords(ctx, s.Deps.CIRecords, owner, repo, numbers[len(pulls.numbers):], head.HeadSHA)
		bucket := HeadCIRecordsOf(append(recordReads, extra...), errors.Join(recordErr, extraErr))
		atHeads[index].bucket = &bucket
		answers := cichecks.Select(cichecks.Head{
			Map: ciMaps[refs.RepoKey(head.Repo)], Runs: read.Runs, Suites: recorded.Suites,
			OpenCurrent: len(pulls.open) > 0, RunsWhole: true, Repo: head.Repo, Place: ciHeadPlace(head),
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
		if reader.ReadOnly || s.Deps.CIRecords == nil || len(pulls.open) == 0 || recordErr != nil || recorded.Overflowed ||
			!ciListsUnheldSuite(read.Runs, recorded.HeldSuites) {
			continue
		}
		open := pulls.open[0]
		if i := slices.IndexFunc(pulls.open, func(row delivery.AttributedHead) bool { return row.Number == head.Number }); i >= 0 {
			open = pulls.open[i]
		}
		wholeReads = append(wholeReads, delivery.CIWholeRead{Repo: open.RowRepo(), Number: open.Number, SHA: head.HeadSHA})
	}
	reader.WholeReads = wholeReads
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
	subject := head.Repo + " " + JoinAnd(named)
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

func ciAt(check displaymodel.CheckBlock, name, at string, heads []delivery.NewestHead, atHead map[CiHeadKey]*model.CheckCI) *model.CheckCI {
	if at == NoCommitNamed {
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
	ci := CiUnconcluded(check, name, nil, model.CIStateNoResult, ciCaseNotDerivedAt,
		fmt.Sprintf("Dispatch holds no result of this check at %s, since it derives the check only %s.", at, JoinAnd(derivedAt)))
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

func ciHeadsOf(subjects []headSubject) []delivery.NewestHead {
	named := make([]delivery.NewestHead, 0, len(subjects))
	for _, subject := range subjects {
		named = append(named, delivery.NewestHead{Repo: subject.repo, Number: *subject.basis.PullRequest, HeadSHA: subject.basis.Commit})
	}
	return distinctCIHeads(named)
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
	heads   []delivery.NewestHead
	ordered bool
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
			heads, ordered, err := s.issueCIHeads(ctx, issueKey, p.scope, reader)
			if err != nil {
				return nil, err
			}
			if len(sets) > 0 && reader.Fills.Generation != settled {
				moved = true
			}
			settled = reader.Fills.Generation
			sets[p.scope] = ciHeadSet{heads: heads, ordered: ordered}
		}
		if !moved {
			return sets, nil
		}
	}
}

func (s *Server) issueCIHeads(ctx context.Context, issueKey, scope string, reader *ComparisonReader) ([]delivery.NewestHead, bool, error) {
	for {
		generation := reader.Fills.Generation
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
				heads = append(heads, delivery.NewestHead{Repo: head.Repo, Number: head.Number, HeadSHA: head.HeadSHA})
			}
		}
		if len(heads) > 0 {
			return withNamedCommitHeads(distinctCIHeads(heads), attributed, reader.at), true, nil
		}
		ordered := reader.mergedInOrder(ctx, attributed)
		if generation != reader.Fills.Generation {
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
		head, found, err := delivery.NewestPullRequestHead(ctx, s.Deps.Store.Pool, issueKey, reader.Answers)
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

func (c *ComparisonReader) readCIHeads(ctx context.Context, heads []delivery.NewestHead, asked []string, ciMaps map[string]cichecks.Map, ordinaryHeads map[CiHeadKey]bool) []core.CiHeadRead {
	keys := make([]string, len(heads))
	unread := maps.Clone(ordinaryHeads)
	for index, head := range heads {
		names := slices.Sorted(maps.Keys(ciMaps[refs.RepoKey(head.Repo)].RunNames(asked)))
		keys[index] = strings.Join(append([]string{refs.RepoKey(head.Repo), head.HeadSHA}, names...), "\n")
		if _, held := c.CiRuns[keys[index]]; held {
			delete(unread, ciHeadKeyOf(head.Repo, head.HeadSHA))
		}
	}
	reads := Of(c.server).readCIHeads(ctx, heads, asked, ciMaps, unread)
	for index, head := range heads {
		if unread[ciHeadKeyOf(head.Repo, head.HeadSHA)] {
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
	group, groupCtx := duty.NewGroup(ctx, ciHeadReadConcurrency)
	for index, head := range heads {
		if !ordinaryHeads[ciHeadKeyOf(head.Repo, head.HeadSHA)] {
			continue
		}
		group.Go(func() error {
			reads[index] = s.ReadCIRuns(groupCtx, head, ciMaps[refs.RepoKey(head.Repo)].RunNames(asked))
			return nil
		})
	}
	_ = group.Wait()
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
	check     *displaymodel.CheckBlock
	name      string
	repo      string
	scope     string
	heads     []delivery.NewestHead
	reason    string
	unordered bool
}

func CiRepoScope(check displaymodel.CheckBlock) string {
	return CiRepoScopeOf(check.CIRepo)
}

func CiRepoScopeOf(repo string) string {
	scope, _ := checkapply.RepoScope(repo)
	return scope
}

func (s *Server) ReadCIRuns(ctx context.Context, head delivery.NewestHead, names map[string]struct{}) core.CiHeadRead {
	owner, repo, err := refs.SplitGitHubRepo(head.Repo)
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
		head.Repo, head.HeadSHA, githubapp.ErrorText(err, false))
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

func CiAnswerOfSelection(check displaymodel.CheckBlock, name string, head delivery.NewestHead, answer cichecks.Answer, runs map[int64]*core.CiRun, unreadCase string) (*model.CheckCI, *displaymodel.CheckResult) {
	switch {
	case answer.Case == cichecks.CaseReadFailed:
		return CiUnconcluded(check, name, &head, model.CIStateUnread, unreadCase,
			text.HeadRunes(answer.Detail, CiUnreadDetailRunes)), nil
	case answer.Case != "":
		return CiUnconcluded(check, name, &head, model.CIStateNoResult, answer.Case, answer.Detail), nil
	case answer.Mapped:
		proof := delivery.ProofOfCheckRun(answer.Conclusion)
		if proof.Verdict == "" {
			return CiUnconcluded(check, name, &head, model.CIStateNoResult, proof.Case, answer.Detail), nil
		}
		mapped := make([]*core.CiRun, len(answer.Runs))
		for index, run := range answer.Runs {
			mapped[index] = runs[run.ID]
		}
		result, jobURL := ciMappedResult(check, head, mapped, proof.Verdict)
		return ciVerdict(check, name, head, proof.Verdict, answer.Conclusion, answer.Detail, jobURL, result)
	}
	return ciAnswerOf(check, name, head, runs[answer.Runs[0].ID], false)
}

func ciAnswerOf(check displaymodel.CheckBlock, name string, head delivery.NewestHead, run *core.CiRun, recorded bool) (*model.CheckCI, *displaymodel.CheckResult) {
	at := ciHeadPlace(head)
	if run.Status != CiRunCompleted {
		return CiUnconcluded(check, name, &head, model.CIStateNoResult, ciCaseNotCompleted,
			fmt.Sprintf("CI run %s is %s at %s, and has not concluded.", run.Name, run.Status, at)), nil
	}
	proof := delivery.ProofOfCheckRun(run.Conclusion)
	switch {
	case proof.Case == ciCaseNotCompleted:
		return CiUnconcluded(check, name, &head, model.CIStateNoResult, ciCaseNotCompleted,
			fmt.Sprintf("CI run %s completed at %s with the conclusion %q, which is none yet.", run.Name, at, run.Conclusion)), nil
	case proof.Verdict == "":
		return CiUnconcluded(check, name, &head, model.CIStateNoResult, proof.Case,
			fmt.Sprintf("CI run %s concluded %s at %s, which proves nothing.", run.Name, run.Conclusion, at)), nil
	}
	if recorded {
		return CiUnconcluded(check, name, &head, model.CIStateNoResult, ciCaseJobRecorded,
			fmt.Sprintf("CI run %s concluded %s at %s, and its job recorded its own result of %s there: the conclusion of the whole job decides no check its job records.",
				run.Name, run.Conclusion, at, check.BlockID)), nil
	}
	result := ciDerivedResult(check, head, core.CiResultIDPrefix+strconv.FormatInt(run.Id, 10), run.Name,
		ciObserved(*run, CiObservedOutputRunes), proof.Verdict, run.App.Slug, run.CompletedAt)
	return ciVerdict(check, name, head, proof.Verdict, run.Conclusion,
		fmt.Sprintf("CI run %s concluded %s at %s.", run.Name, run.Conclusion, at), run.HtmlURL, result)
}

func ciVerdict(check displaymodel.CheckBlock, name string, head delivery.NewestHead, verdict, ciCase, detail, jobURL string, result displaymodel.CheckResult) (*model.CheckCI, *displaymodel.CheckResult) {
	answer := &model.CheckCI{
		Run: name, State: verdict, Case: ciCase, Detail: detail,
		Line:   ciVerdictLine(check, name, verdict, head.HeadSHA),
		Commit: head.HeadSHA, Repo: head.Repo, Result: result.ID, URL: jobURL,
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
	return fmt.Sprintf("%s, the head of %s#%d", head.HeadSHA, head.Repo, head.Number)
}

func CiUnconcluded(check displaymodel.CheckBlock, name string, head *delivery.NewestHead, state, ciCase, detail string) *model.CheckCI {
	ci := &model.CheckCI{
		Run: name, State: state, Case: ciCase, Detail: detail,
		Line: fmt.Sprintf("- Check %s (%s): %s has no result (%s)", check.BlockID, check.When, ciRunOfLine(name), ciCase),
	}
	if head != nil {
		ci.Commit, ci.Repo = head.HeadSHA, head.Repo
	}
	return ci
}

func ciRunOfLine(name string) string {
	fields := strings.Fields(name)
	if len(fields) == 0 || lineSpans(name) != nil {
		return "the CI run the check names"
	}
	return "CI run " + strings.Join(fields, " ")
}

// ciVerdictLine is ci's line for a check whose CI run concluded: the verdict, the head and the run,
// then the check's text as a result line carries it (LineText). Where every word of that text is
// left out, one lineMark stands for them, as the routes that answer the line promise one for each
// run of dropped words.
func ciVerdictLine(check displaymodel.CheckBlock, name, verdict, sha string) string {
	line := fmt.Sprintf("- Check %s (%s): %s at %s, from %s.", check.BlockID, check.When, verdict, sha, ciRunOfLine(name))
	tail := LineText(check.Text)
	if tail == "" {
		if strings.TrimSpace(check.Text) == "" {
			return line
		}
		tail = lineMark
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
