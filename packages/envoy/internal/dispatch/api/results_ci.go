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

	"github.com/sjawhar/envoy/cievidence"
	"golang.org/x/sync/errgroup"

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

const (
	dependencyCIChecksMap = "the CI checks map of a head's repository"
	dependencyCIRecord    = "Dispatch's CI record of a head"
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
		if validCICheck(checks[index], len(checks[index].Results) > 0) {
			attributes := docs.CheckAttributesOfBlock(checks[index])
			proved = append(proved, provedCI{check: &checks[index], name: attributes.CICheck, repo: attributes.CIRepo, scope: ciRepoScopeOf(attributes.CIRepo)})
		}
	}
	if len(proved) == 0 {
		return nil, nil
	}
	if reader.at != noCommitNamed {
		var sets map[string]ciHeadSet
		var err error
		causes := reader.capture(func() { sets, err = s.ciHeadSetsOf(ctx, issueKey, reader, proved) })
		if err != nil {
			return nil, err
		}
		if _, learned := reader.docs[issueKey]; !learned {
			reader.learnDocs(checks)
		}
		attributed, _ := reader.attributedHeads(ctx, issueKey)
		for i := range proved {
			set := sets[proved[i].scope]
			proved[i].heads, proved[i].unordered, proved[i].causes = set.heads, !set.ordered, causes
			proved[i].heads = applyingCIHeads(reader, issueKey, proved[i].check.BlockID, proved[i].heads, attributed)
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
				p.reason, p.unordered, p.causes = compared.reason, compared.unordered, compared.causes
				p.heads = ciHeadsOf(compared.subjects)
			}
			if generation == reader.fills.generation {
				break
			}
		}
	}
	names := make(map[string]struct{})
	for _, p := range proved {
		names[p.name] = struct{}{}
	}
	words, err := s.readLineWords(ctx, s.deps.Store.Pool)
	if err != nil {
		return nil, err
	}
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
	records, err := s.newCIRecords(ctx, reader, issueKey, proved, names, gate, event)
	if err != nil {
		return nil, err
	}
	defer records.done()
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
		for _, head := range ciHeadsChosen(p.heads, p.scope) {
			key := ciHeadKeyAt(head)
			if gate != nil && gate.skips(reader.at, head) {
				continue
			}
			if unprovenHere, unprovenHead := unproven[key]; unprovenHead {
				atHead[key] = ciUnconcluded(*p.check, p.name, &head, model.CIStateUnread, ciCaseReadFailed,
					fmt.Sprintf("Dispatch could not read the whole history of %s#%d, so it cannot tell whether it is %s's.", head.Repo, head.Number, issueKey), words)
				for _, row := range unprovenHere {
					reader.ciCauses[p.check.BlockID] = append(reader.ciCauses[p.check.BlockID], reader.unprovenCause(row.Repo, row.Number, row.Incomplete))
				}
				continue
			}
			record, repo := records.forCheck(head, p.scope)
			// The record's answer names the repository it was read from (CheckCI.Repo, the derived
			// result's CommitRepo): the pull request's or its head commit's.
			recordHead := head
			recordHead.Repo = repo
			if !event {
				var result *displaymodel.CheckResult
				switch run := record.legacyRuns[p.name]; {
				case record.legacyErr != nil:
					atHead[key] = ciUnconcluded(*p.check, p.name, &recordHead, model.CIStateUnread, ciCaseUnreadable,
						text.HeadRunes(ciUnreadDetail(recordHead, record.legacyErr), ciUnreadDetailRunes), words)
					reader.metCIHead(p.check.BlockID, dependencyCheckRuns, recordHead, record.legacyErr)
				case record.unread[p.name] != "":
					atHead[key] = ciUnconcluded(*p.check, p.name, &recordHead, model.CIStateUnread, ciCaseSnapshotUndecided, record.unread[p.name], words)
				case run != nil && legacyCIOKProvesNothing(run.name, run.startedAt):
					if gate != nil {
						gate.noteAbsent(p.check.BlockID, true)
					}
					atHead[key] = ciUnconcluded(*p.check, p.name, &recordHead, model.CIStateNoResult, ciCaseAbsent, legacyCIOKDetail(run, ciHeadPlace(recordHead)), words)
				case run == nil:
					atHead[key] = ciUnconcluded(*p.check, p.name, &recordHead, model.CIStateNoResult, ciCaseAbsent,
						fmt.Sprintf("No CI run named %s is on %s.", p.name, ciHeadPlace(recordHead)), words)
					if gate != nil {
						gate.noteAbsent(p.check.BlockID, false)
					}
				default:
					atHead[key], result = ciAnswerOf(*p.check, p.name, recordHead, &run.ciRun, false, words)
				}
				if result != nil {
					p.check.Results = append(p.check.Results, *result)
				}
				continue
			}
			switch {
			case record.mapErr != nil:
				atHead[key] = ciUnconcluded(*p.check, p.name, &recordHead, model.CIStateUnread, ciCaseReadFailed,
					ciMapUnreadDetail(recordHead, record.mapErr), words)
				reader.metCIHead(p.check.BlockID, dependencyCIChecksMap, recordHead, record.mapErr)
			case record.recordErr != nil:
				atHead[key] = ciUnconcluded(*p.check, p.name, &recordHead, model.CIStateUnread, ciCaseReadFailed,
					text.HeadRunes(ciRecordUnreadDetail(recordSubject(head, repo), head.HeadSHA, record.recordErr), ciUnreadDetailRunes), words)
				reader.metCIHead(p.check.BlockID, dependencyCIRecord, recordHead, record.recordErr)
			default:
				unreadCase := ciCaseReadFailed
				if gate != nil {
					unreadCase = ciCaseRecordUndecided
				}
				selected := record.answers[p.name]
				answer, result := ciAnswerOfSelection(*p.check, p.name, recordHead, selected, record.runs, words, unreadCase)
				if gate != nil && answer.Case == ciCaseAbsent {
					gate.noteAbsent(p.check.BlockID, selected.CIOKProvesNothing)
				}
				for _, failed := range selected.FailedReads {
					reader.metCIHead(p.check.BlockID, dependencyCheckRuns, recordHead, errors.New(failed))
				}
				atHead[key] = answer
				if result != nil {
					p.check.Results = append(p.check.Results, *result)
				}
			}
		}
		p.check.Results = newestResultsFirst(p.check.Results)
		p.check.CI = ciAt(*p.check, p.name, reader.at, gateHeadFirst(reader, p.heads), atHead, words)
		answers[p.check.BlockID] = atHead
	}
	return answers, nil
}

func (c *comparisonReader) metCIHead(check, dependency string, head delivery.NewestHead, err error) {
	c.ciCauses[check] = append(c.ciCauses[check], readCause{key: causeKey{dependency: dependency, repo: head.Repo, commit: head.HeadSHA}, err: err})
}

func (*ciGate) skips(at string, head delivery.NewestHead) bool {
	return head.HeadSHA != at
}

// recordSubject names the record an unread detail is of: the pull request where the record is its
// own repository's, and else the record's repository for it.
func recordSubject(head delivery.NewestHead, repo string) string {
	place := head.Repo + "#" + strconv.Itoa(head.Number)
	if strings.EqualFold(repo, head.Repo) {
		return place
	}
	return repo + " for " + place
}

// ciHeadsChosen is, for one check, the one head of each commit among heads whose CI record answers
// it (delivery.CIHeadFor): heads are already the check's own (its scope and applicability), all
// current, proven heads first, then the lowest number. Commits keep their first order in heads.
func ciHeadsChosen(heads []delivery.NewestHead, scope string) []delivery.NewestHead {
	var chosen []delivery.NewestHead
	seen := map[ciHeadKey]bool{}
	all := func(delivery.NewestHead) bool { return true }
	proven := func(head delivery.NewestHead) bool { return head.Proven }
	for _, head := range heads {
		key := ciHeadKeyAt(head)
		if seen[key] {
			continue
		}
		seen[key] = true
		var atCommit []delivery.NewestHead
		for _, other := range heads {
			if ciHeadKeyAt(other) == key {
				atCommit = append(atCommit, other)
			}
		}
		if picked, found := delivery.CIHeadFor(atCommit, scope, all, all, proven); found {
			chosen = append(chosen, picked)
		}
	}
	return chosen
}

// ciRecord is one CI record read at one commit of one repository, read once whatever the number of
// checks that take it: the event record's answers and runs, or the older mode's listing.
type ciRecord struct {
	head              delivery.NewestHead
	known, whole      bool
	answers           map[string]cichecks.Answer
	runs              map[int64]*ciRun
	recordErr, mapErr error
	legacyRuns        map[string]*legacyCIRun
	legacyErr         error
	unread            map[string]string
	// legacyListingsRuns is whether the older mode's listing held any check run at the head, of any
	// name, before the asked names are kept (the fact CIRecordRepo asks of the pull request's
	// repository, as the settler asks whether the listener holds any state of the head).
	legacyListingsRuns bool
}

// ciRecords memoizes the CI records one results read takes, by repository and commit.
type ciRecords struct {
	s          *server
	ctx        context.Context
	reader     *comparisonReader
	issueKey   string
	names      map[string]struct{}
	asked      []string
	gate       *ciGate
	event      bool
	attributed []delivery.AttributedHead
	ciMaps     map[string]cichecks.Map
	mapsErr    error
	read       map[[2]string]*ciRecord
	counts     accesslog.CIHeads
	// legacyCtx bounds every older-mode listing of one results read (ciReadBound), as one check-run
	// read; cancel ends it.
	legacyCtx context.Context
	cancel    context.CancelFunc
}

func (s *server) newCIRecords(ctx context.Context, reader *comparisonReader, issueKey string, proved []provedCI, names map[string]struct{}, gate *ciGate, event bool) (*ciRecords, error) {
	records := &ciRecords{s: s, ctx: ctx, reader: reader, issueKey: issueKey, names: names, gate: gate, event: event,
		asked: slices.Sorted(maps.Keys(names)), read: map[[2]string]*ciRecord{}}
	if !event {
		if gate == nil {
			records.prefetchLegacy(proved)
		}
		return records, nil
	}
	var repos []string
	for _, p := range proved {
		for _, head := range p.heads {
			for _, repo := range []string{head.Repo, cmp.Or(head.HeadRepo, head.Repo)} {
				if key := refs.RepoKey(repo); !slices.Contains(repos, key) {
					repos = append(repos, key)
				}
			}
		}
	}
	if len(repos) == 0 {
		return records, nil
	}
	records.ciMaps, records.mapsErr = cichecks.ReadHeads(ctx, s.deps.Store.Pool, repos)
	attributed, err := reader.attributedHeads(ctx, issueKey)
	if err != nil {
		return nil, err
	}
	records.attributed = attributed
	return records, nil
}

func (r *ciRecords) done() {
	if r.cancel != nil {
		r.cancel()
	}
	if r.event {
		accesslog.NoteCIHeads(r.ctx, r.counts)
	}
}

// prefetchLegacy lists, ciHeadReadConcurrency at once, the check runs of the record each chosen head
// of each check reads first: the scope's repository, or the pull request's (CIRecordRepo asks it
// before the head commit's). A head commit's listing a check still needs is read when it asks.
func (r *ciRecords) prefetchLegacy(proved []provedCI) {
	type want struct {
		head delivery.NewestHead
		repo string
	}
	var wants []want
	seen := map[[2]string]bool{}
	for _, p := range proved {
		for _, head := range ciHeadsChosen(p.heads, p.scope) {
			repo := head.Repo
			if p.scope != "" {
				repo = head.ScopedRepo(p.scope)
			}
			if key := [2]string{refs.RepoKey(repo), head.HeadSHA}; !seen[key] {
				seen[key] = true
				wants = append(wants, want{head, repo})
			}
		}
	}
	if len(wants) == 0 {
		return
	}
	r.legacyCtx, r.cancel = r.s.ciReadBound(r.ctx)
	read := make([]*ciRecord, len(wants))
	group, readCtx := errgroup.WithContext(r.legacyCtx)
	group.SetLimit(ciHeadReadConcurrency)
	for index, w := range wants {
		group.Go(func() error {
			read[index] = r.s.readLegacyCIRecord(readCtx, w.head, w.repo, r.names, nil)
			return nil
		})
	}
	_ = group.Wait()
	for index, w := range wants {
		r.read[[2]string{refs.RepoKey(w.repo), w.head.HeadSHA}] = read[index]
	}
}

// forCheck is the record a check with ci_repo scope reads at head, and its repository: the scope's
// own record where it names one (ScopedRepo), and else the pull request's where it holds a fact of
// the head, else the head commit's (CIRecordRepo); never both.
func (r *ciRecords) forCheck(head delivery.NewestHead, scope string) (*ciRecord, string) {
	repo := head.ScopedRepo(scope)
	if scope == "" {
		repo = head.CIRecordRepo(func(repo string) (bool, error) {
			record := r.record(head, repo)
			if r.event {
				return record.known, cmp.Or(record.recordErr, record.mapErr)
			}
			return legacyHoldsFact(record)
		})
	}
	return r.record(head, repo), repo
}

func (r *ciRecords) record(head delivery.NewestHead, repo string) *ciRecord {
	key := [2]string{refs.RepoKey(repo), head.HeadSHA}
	if record, held := r.read[key]; held {
		return record
	}
	var record *ciRecord
	if r.event {
		record = r.s.readCIRecord(r.ctx, r.s.deps.ciEvidence(), r.ciMaps, r.mapsErr, r.asked, ciOpenCurrent(head, r.attributed), head, repo, r.gate)
		switch {
		case record.mapErr != nil, record.recordErr != nil:
			r.counts.Failed++
		case !record.known:
			r.counts.Unknown++
		case record.whole:
			r.counts.Whole++
		default:
			r.counts.NotWhole++
		}
		if r.gate != nil && record.answers != nil {
			r.s.logRecordCannotDecide(r.issueKey, record.head, record.answers)
		}
	} else {
		record = r.s.readLegacyCIRecord(cmp.Or(r.legacyCtx, r.ctx), head, repo, r.names, r.gate)
	}
	r.read[key] = record
	return record
}

// readCIRecord reads the event record of repo at head's commit and selects each asked check's
// answer from it.
func (s *server) readCIRecord(ctx context.Context, evidence cievents.Reader, ciMaps map[string]cichecks.Map, mapsErr error, asked []string, current bool, head delivery.NewestHead, repo string, gate *ciGate) *ciRecord {
	record := &ciRecord{head: head}
	if mapsErr != nil {
		record.mapErr = mapsErr
		return record
	}
	key := refs.RepoKey(repo)
	recorded, err := evidence.Read(ctx, repo, head.HeadSHA)
	if err != nil {
		record.recordErr = err
		return record
	}
	record.known, record.whole = recorded.Known, recorded.Whole()
	record.answers, record.runs = ciSelect(recorded, s.deps.DispatchChecks, ciMaps[key], asked, current, record.head, repo)
	return record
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

// ciOpenCurrent is whether head's own row, (Repo, Number), is open at its commit.
func ciOpenCurrent(head delivery.NewestHead, attributed []delivery.AttributedHead) bool {
	return slices.ContainsFunc(attributed, func(row delivery.AttributedHead) bool {
		return row.Open && row.Number == head.Number && strings.EqualFold(row.Repo, head.Repo) && row.HeadSHA == head.HeadSHA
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
		return atHead[ciHeadKeyAt(heads[0])]
	}
	for _, head := range heads {
		if head.HeadSHA == at {
			return atHead[ciHeadKeyAt(head)]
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

// ciHeadKey is a check's one CI answer at a commit of one head repository (delivery.CIHeadFor chooses
// the head among the pull requests whose head is that repository's commit).
type ciHeadKey struct {
	headRepo string
	commit   string
}

// ciHeadKeyOf is the one key constructor: the repository of the head's commit (headRepo, lower-cased)
// and the commit. A parent's pull request and its fork's own one at a commit share it, so a check takes
// one answer there (delivery.CIHeadFor); two repositories' own pull requests at one commit keep two.
func ciHeadKeyOf(headRepo, commit string) ciHeadKey {
	return ciHeadKey{headRepo: strings.ToLower(headRepo), commit: commit}
}

// ciHeadKeyAt is head's key: its head commit's repository, else its own (Repo).
func ciHeadKeyAt(head delivery.NewestHead) ciHeadKey {
	return ciHeadKeyOf(cmp.Or(head.HeadRepo, head.Repo), head.HeadSHA)
}

// ciHeadKeyOfSubject is a subject's key, as ciHeadKeyAt is a head's.
func ciHeadKeyOfSubject(subject headSubject) ciHeadKey {
	return ciHeadKeyOf(cmp.Or(subject.headRepo, subject.repo), subject.basis.Commit)
}

func ciHeadsOf(subjects []headSubject) []delivery.NewestHead {
	heads := make([]delivery.NewestHead, 0, len(subjects))
	for _, subject := range subjects {
		heads = withCIHead(heads, delivery.NewestHead{Repo: subject.repo, HeadRepo: subject.headRepo, Number: *subject.basis.PullRequest,
			HeadSHA: subject.basis.Commit, Proven: subject.proven})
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

// gateHeadFirst is heads with, in the gate, the pull request the gate reads for (gateOpenHeads)
// first where it heads the named commit, so the check's answer there (ciAt) is that pull request's
// head repository's at the commit: another repository's pull request at the same commit answers
// its own head, not the gate's.
func gateHeadFirst(reader *comparisonReader, heads []delivery.NewestHead) []delivery.NewestHead {
	g := reader.gateHeads
	if g == nil {
		return heads
	}
	at := slices.IndexFunc(heads, func(head delivery.NewestHead) bool {
		return head.Number == g.number && strings.EqualFold(head.Repo, g.repo) && head.HeadSHA == reader.at
	})
	if at <= 0 {
		return heads
	}
	ordered := append([]delivery.NewestHead{heads[at]}, heads[:at]...)
	return append(ordered, heads[at+1:]...)
}

// applyingCIHeads is, in a read at a named commit, the heads among heads that check applies to
// (comparisonReader.appliesTo, by the stored row of each head), so delivery.CIHeadFor chooses among
// them as it does in a read that names no commit, whose heads are already the check's. A head whose
// row is not among attributed stays; where the check applies to none, heads stay as they are.
func applyingCIHeads(reader *comparisonReader, issueKey, check string, heads []delivery.NewestHead, attributed []delivery.AttributedHead) []delivery.NewestHead {
	kept := slices.DeleteFunc(slices.Clone(heads), func(head delivery.NewestHead) bool {
		at := slices.IndexFunc(attributed, func(row delivery.AttributedHead) bool {
			return row.Number == head.Number && strings.EqualFold(row.Repo, head.Repo) && row.HeadSHA == head.HeadSHA
		})
		if at < 0 {
			return false
		}
		row := attributed[at]
		return !slices.Contains(reader.appliesTo(issueKey, row.Repo, row.HeadRepo, row.ApplicabilityBranch(), row.HeadRef), check)
	})
	if len(kept) == 0 {
		return heads
	}
	return kept
}

// withCIHead adds head to heads once by its own row (Repo, Number) and commit; the choice among the
// heads of one commit is each check's (ciHeadsChosen). A row met twice (the gate's claimed head and
// the attributed one) is proven where either says so, and keeps the head repository either names.
func withCIHead(heads []delivery.NewestHead, head delivery.NewestHead) []delivery.NewestHead {
	if at := slices.IndexFunc(heads, func(held delivery.NewestHead) bool {
		return held.Number == head.Number && strings.EqualFold(held.Repo, head.Repo) && held.HeadSHA == head.HeadSHA
	}); at >= 0 {
		heads[at].Proven = heads[at].Proven || head.Proven
		heads[at].HeadRepo = cmp.Or(heads[at].HeadRepo, head.HeadRepo)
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
	causes    []readCause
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
