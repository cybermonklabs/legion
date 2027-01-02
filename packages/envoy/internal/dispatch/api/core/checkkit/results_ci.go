package checkkit

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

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
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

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
)

const CiRunCompleted = "completed"

// ResultsCaller is the caller kind for GitHub reads made by the results routes. A caller that
// already has a narrower kind, such as the merge bot, keeps that kind.
const ResultsCaller = "results"

var CiOKEvidenceEndText = contracts.CIOKEvidenceEnd.Format(time.RFC3339)

type CiGate struct {
	Heads      *GateOpenHeads  `json:"-" dispatch:"private"`
	CiOKAbsent map[string]bool `json:"-" dispatch:"private"`
}

func (g *CiGate) noteAbsent(check string, ciOK bool) {
	if g.CiOKAbsent == nil {
		g.CiOKAbsent = make(map[string]bool)
	}
	prior, seen := g.CiOKAbsent[check]
	g.CiOKAbsent[check] = ciOK && (!seen || prior)
}

func (s *Server) DeriveCIResults(ctx context.Context, reader *ComparisonReader, issueKey string, checks []displaymodel.CheckBlock, gate *CiGate) (map[string]map[CiHeadKey]*model.CheckCI, error) {
	var proved []provedCI
	for index := range checks {
		if !docs.CarriesCICheck(docs.CheckAttributesOfBlock(checks[index])) {
			continue
		}
		if err := reader.words.Annotate(ctx, s.Deps.Store.Pool, &checks[index]); err != nil {
			return nil, err
		}
		if ValidCICheck(checks[index], HasOrdinaryResult(checks[index].Results)) {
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
	var bridgeSubjects map[CiHeadKey]CheckStateHead
	if reader.at != NoCommitNamed && slices.ContainsFunc(proved, func(p provedCI) bool {
		return slices.ContainsFunc(p.check.Results, func(result displaymodel.CheckResult) bool { return result.CIAbsent })
	}) {
		var err error
		bridgeSubjects, err = s.bridgeCIHeads(ctx, issueKey, reader)
		if err != nil {
			return nil, err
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
		}
	}
	var atHeads []ciAtHead
	if len(heads) > 0 {
		var err error
		atHeads, err = s.readCIRecordAt(ctx, reader, issueKey, heads, slices.Sorted(maps.Keys(names)), gate)
		if err != nil {
			return nil, err
		}
	}
	answers := make(map[string]map[CiHeadKey]*model.CheckCI, len(proved))
	supersessions := ciSupersessionReads{proved: proved}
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
			switch {
			case at.skipped:
				continue
			case at.mapErr != nil:
				atHead[key] = CiUnconcluded(*p.check, p.name, &head, model.CIStateUnread, CiCaseReadFailed,
					ciMapUnreadDetail(head, at.mapErr))
			case at.recordErr != nil:
				atHead[key] = CiUnconcluded(*p.check, p.name, &head, model.CIStateUnread, CiCaseReadFailed,
					text.HeadRunes(ciRecordUnreadDetail(head.Repo+"#"+strconv.Itoa(head.Number), head.HeadSHA, at.recordErr), CiUnreadDetailRunes))
			default:
				if fallback {
					bridge, err := EventBridgeCIAnswer(ctx, s.Deps.Store.Pool, at.absenceVerified, selected, at.byID, *p.check, p.name, head, false, &supersessions, unreadCase)
					if err != nil {
						return nil, err
					}
					atHead[key] = bridge.Ci
					if bridge.Result != nil {
						p.check.Results = append(p.check.Results, *bridge.Result)
					}
					continue
				}
				answer, result := CiAnswerOfSelection(*p.check, p.name, head, selected, at.byID, unreadCase)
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
	absenceVerified bool
	byID            map[int64]*core.CiRun
	recordErr       error
	answers         map[string]cichecks.Answer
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
		at.answers, at.byID = CiSelect(recorded, s.Deps.DispatchChecks, ciMaps[refs.RepoKey(head.Repo)], asked, ciOpenCurrent(head, attributed), head)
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
