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

	"github.com/google/go-github/v93/github"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// results_ci.go answers a check CI proves (validCICheck) on the read of an issue's results. No
// role records a result for such a check (refuseCheckProvedByCI), and nothing is stored for it
// either. A check that is not yet due reads no CI. Each other check uses every open head in
// scope, or if none is open, the final head of the pull request in scope that merged last.
// The comparison supplies the scope when the document names branches and the read names no
// commit. Otherwise issueCIHeads uses the issue's attributed pull requests. A check that names
// the repository its CI runs in (`ci_repo`) takes its heads from the issue's pull requests in
// that repository alone, compared without case (R3), and no check run of another repository is
// read for it. The routes' reads read check runs once per repository and commit, and one selection
// (cichecks.Select) decides each check at each head from them: every run of the name `ci_check`
// names and of each name the CI checks map of its repository gives it in its place
// (.dispatch/ci-checks.yaml: the version the repository's row of ci_check_map_heads names), of
// every App, with the facts of each GitHub Actions suite that the listener's CI record of the
// issue's pull requests at the head holds (readCIRecordedHead). The check-state settler and both of
// the merge bot gate's reads give the same selection the record's runs (checkStatesCIAt,
// readCIRecordsAt), so all three answer alike from the same runs; the gate reads no check run. A
// derived result comes from the run or runs the selection chose (ciAnswerOfSelection). The same
// comparisonReader judges where derived and recorded results stand.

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

// ciResultIDPrefix is what a derived result's id begins with, before the check run's own id, or
// the ids of the mapped runs it is made of joined with `+` (ciMappedResult), so no derived id can
// be read as a stored row's uuid.
const ciResultIDPrefix = "ci-run:"

// ciObservedOutputRunes is how much of the run's output title and summary, taken together, a
// derived result's observed text carries: the bound of the CI evidence contract's record
// (cievidence.OutputRunes), so the record holds what the results read shows. A result derived
// from several mapped runs carries as much of all their outputs together, each run an equal share
// (ciMappedResult).
const ciObservedOutputRunes = cievidence.OutputRunes

// ciUnreadDetailRunes is how long the detail of a check whose runs GitHub could not be read for
// is, at most: the bound ciObservedOutputRunes puts on a run's output.
const ciUnreadDetailRunes = ciObservedOutputRunes

// The cases that name why a check CI proves holds no derived result, beside the conclusions GitHub
// writes. A conclusion decides by its class (delivery.ProofOfCheckRun): a pass or a fail derives a
// result, and every other conclusion is its own case, which proves nothing.
const (
	ciCaseNotCompleted = delivery.CICaseNotCompleted
	ciCaseAbsent       = cichecks.CaseAbsent
	ciCaseNoHead       = "no_head"
	ciCaseUnreadable   = "github_unreadable"
	// ciCaseJobRecorded is a run that passed or failed at a head where the check's CI job
	// recorded a result of its own for the check: no_result, since the run's conclusion is the
	// whole job's.
	ciCaseJobRecorded = "job_recorded"
	// ciCaseNotDerivedAt is the no_result answer when a named commit does not match any of
	// the heads read for the check. A run at another head is no answer at that commit.
	ciCaseNotDerivedAt = "not_derived_at"
	// ciCaseReadFailed means a Dispatch read failed before a run could decide the check: the read
	// of the CI checks maps of the read's repositories (cichecks.ReadHeads); the listener's CI
	// record, which lacks the facts of a GitHub Actions suite the selection needs
	// (cichecks.CaseReadFailed), or which the gate's read could not read; or the order of the
	// merges (issueCIHeads or comparison.unordered), in the repository the check names in
	// `ci_repo` where it names one, where Dispatch reads no head because it cannot tell which pull
	// request in scope merged last.
	ciCaseReadFailed = model.ReasonReadFailed
	// ciCaseRecordUndecided is the merge bot gate's answer where the listener's record of a head
	// lacks the facts of a GitHub Actions suite the selection needs, an overflowed record among
	// them, or, at the head the gate is asked about, is missing or not whole: unread, so no pass
	// stands at its commit, but for passStandsReasonRecordUndecided, which the gate does not take
	// for a failed read. The results routes answer the same record read_failed.
	ciCaseRecordUndecided = passStandsReasonRecordUndecided
)

// ciRunCompleted is the status of a check run that has concluded.
const ciRunCompleted = "completed"

// resultsCaller separates an API route's CI results reads from its other GitHub calls. A caller
// that already has a narrower kind, such as the merge bot, keeps that kind.
const resultsCaller = "results"

// ciOKEvidenceEndText is contracts.CIOKEvidenceEnd, from which a run of ci-ok's proves no check
// (cichecks), as the route descriptions write it: 2026-12-19T02:00:00Z.
var ciOKEvidenceEndText = contracts.CIOKEvidenceEnd.Format(time.RFC3339)

// ciRun is one GitHub check run, with the fields a derived result is made of. app is the App that
// created it, whose slug names the derived result's actor.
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

// ciApp is the GitHub App that created a check run, as GitHub lists it: its numeric id, which never
// changes and which the selection compares with the App the CI checks map gives the run's name
// (cichecks.Select), and its slug, which names it as a derived result's actor.
type ciApp struct {
	id   int64
	slug string
}

// ciGate is a read of the merge bot gate (GateReader.ResultsAt), judging the pull request whose
// repository and head commit judged names, and whose repository's open heads its reads take from
// the explicit claims (heads). A route's read has none. ciOKAbsent holds each check the read
// answered absent at a head, true where each such answer stood for a ci-ok run that proves no
// check (cichecks.Answer.CIOKProvesNothing): the owner's interim takes absent for that cause alone
// (gateResultsOf).
type ciGate struct {
	judged     ciHeadKey
	heads      *gateOpenHeads
	ciOKAbsent map[string]bool
}

// newCIGate is the gate's read of pull request number of repo at head.
func newCIGate(repo, head string, number int) *ciGate {
	return &ciGate{judged: ciHeadKeyOf(repo, head), heads: &gateOpenHeads{repo: repo, number: number}}
}

// again is another read of the same pull request, with no absent answer noted yet.
func (g *ciGate) again() *ciGate {
	return &ciGate{judged: g.judged, heads: g.heads}
}

// noteAbsent records an absent answer of check, whose cause was a ci-ok run that proves no check
// where ciOK holds.
func (g *ciGate) noteAbsent(check string, ciOK bool) {
	if g.ciOKAbsent == nil {
		g.ciOKAbsent = make(map[string]bool)
	}
	prior, noted := g.ciOKAbsent[check]
	g.ciOKAbsent[check] = ciOK && (prior || !noted)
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
// that head unread, while a failed Dispatch database read returns an error. With gate, the merge
// bot gate's reads list no check run: they select the same heads and answer each from the
// listener's record there (readCIRecordsAt), and a check the record cannot decide reads
// record_undecided where a route's read answers read_failed. The count it answers is the number of
// heads it selected, each of which a read that lists check runs lists once.
//
// Before GitHub is read, and only where a head is read, the CI checks maps of every repository
// among the heads are read in one statement (cichecks.ReadHeads); where that read fails, every head
// is unread for read_failed, and GitHub is read at none. Each head is read for every run of the
// names its checks write and of the names its repository's map gives them in their place, of any
// App, in the pages GitHub lists either way, and the selection decides each check there from those
// runs and the listener's record of the issue's pull requests at the head (readCIAtHeads). A head
// whose check runs GitHub could not be read for is unread for github_unreadable, and the selection
// does not read it.
//
// ciAt selects the top-level CI answer. Where Dispatch cannot order the merged heads in
// scope, the check has no CI head and answers unread for read_failed. Where its scope holds no
// head, its ci is the case no_head, and that of a check naming a repository names it as its repo.
// A pass or fail at a head adds a derived result to the check's results, newest first. The
// returned reads are keyed by block ID, then repository and commit, so each subject gets its
// own read and a pass in one repository cannot hide a fail at the same commit in another.
func (s *server) deriveCIResults(ctx context.Context, reader *comparisonReader, issueKey string, checks []displaymodel.CheckBlock, gate *ciGate) (map[string]map[ciHeadKey]*model.CheckCI, int, error) {
	if githubrate.CallerOf(ctx) == GitHubCaller {
		ctx = githubrate.WithCaller(ctx, resultsCaller)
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
	active := slices.DeleteFunc(proved, func(p provedCI) bool { return p.reason == model.ReasonNotYetDue })
	if len(active) == 0 {
		return nil, 0, nil
	}
	for _, p := range active {
		names[p.name] = struct{}{}
		for _, head := range p.heads {
			key := ciHeadKeyOf(head.Repo, head.HeadSHA)
			if _, held := headIndex[key]; !held {
				headIndex[key] = len(heads)
				heads = append(heads, head)
			}
		}
	}
	// Every case below writes a line, and every line names the run, so the rule its words are kept
	// by is read before any of them; an issue holding no check CI proves still reads nothing.
	words, err := s.readLineWords(ctx, s.deps.Store.Pool)
	if err != nil {
		return nil, 0, err
	}
	var atHeads []ciAtHead
	switch {
	case len(heads) == 0:
	case gate != nil:
		atHeads, err = s.readCIRecordsAt(ctx, reader, issueKey, heads, names, gate.judged)
	default:
		atHeads, err = s.readCIAtHeads(ctx, reader, issueKey, heads, names)
	}
	if err != nil {
		return nil, 0, err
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
			at := atHeads[headIndex[key]]
			switch {
			case at.skipped:
				continue
			case at.mapErr != nil:
				atHead[key] = ciUnconcluded(*p.check, p.name, &head, model.CIStateUnread, ciCaseReadFailed,
					ciMapUnreadDetail(head, at.mapErr), words)
			case at.read.err != nil:
				atHead[key] = ciUnconcluded(*p.check, p.name, &head, model.CIStateUnread, ciCaseUnreadable,
					ciUnreadDetail(head, at.read.err), words)
			default:
				unreadCase := ciCaseReadFailed
				if at.undecided != "" {
					unreadCase = at.undecided
				}
				answer, result := ciAnswerOfSelection(*p.check, p.name, head, at.answers[p.name], at.read.byID, words, unreadCase)
				if gate != nil && answer.Case == ciCaseAbsent {
					gate.noteAbsent(p.check.BlockID, at.answers[p.name].CIOKProvesNothing)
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
	return answers, len(heads), nil
}

// ciAtHead is how the read decides the checks at one head: skipped, a head a gate's read does not
// read (readCIRecordsAt); mapErr, why the CI checks maps of the read's repositories could not be
// read, so that no run was read at any head; else read, GitHub's answer of the head's check runs,
// or at a gate's read the record's runs by id; and, where that answer came, answers, the
// selection's answer for each name the checks write, by name. undecided, where set, is the case a
// read_failed answer of the selection reads instead: at a gate's read, record_undecided where the
// record cannot decide, or read_failed where the bucket read failed at the head.
type ciAtHead struct {
	skipped   bool
	mapErr    error
	read      ciHeadRead
	answers   map[string]cichecks.Answer
	undecided string
}

// readCIRecordsAt is each of the merge bot gate's reads (GateReader.ResultsAt), at a commit and its
// ordinary read: it decides names at each of heads, each answer at the index of its head, and lists
// no check run. At a commit, a head at another commit is skipped, since the gate reads the pass of a
// check at the named commit alone (namedCommitStands). The ordinary read, which names none, skips
// every head but judged, the head of the pull request the gate judges: the gate takes no other
// head's subject (gateResultsOf), so no other head's record is read or its gap logged. At each head
// it decides it reads the CI checks map of the head's repository, all in one statement as
// readCIAtHeads does, and the listener's record of each of the issue's pull requests there through
// the settler's reader (readCIRecordedHead), and decides each name from the record's runs and
// facts by the one selection (ciSelectRecorded). Where the bucket read fails, each name reads
// read_failed there. Where the record is missing, overflowed, not whole or lacks a needed suite's
// facts, each name it cannot decide reads record_undecided, which the gate takes for no pass and
// not for a failed read (logRecordCannotDecide). It asks for no whole read and writes nothing.
func (s *server) readCIRecordsAt(ctx context.Context, reader *comparisonReader, issueKey string, heads []delivery.NewestHead, names map[string]struct{}, judged ciHeadKey) ([]ciAtHead, error) {
	atHeads := make([]ciAtHead, len(heads))
	var repos []string
	for index, head := range heads {
		if reader.at != noCommitNamed && head.HeadSHA != reader.at ||
			reader.at == noCommitNamed && (head.HeadSHA != judged.commit || !strings.EqualFold(head.Repo, judged.repo)) {
			atHeads[index].skipped = true
		} else if key := refs.RepoKey(head.Repo); !slices.Contains(repos, key) {
			repos = append(repos, key)
		}
	}
	if len(repos) == 0 {
		return atHeads, nil
	}
	ciMaps, err := cichecks.ReadHeads(ctx, s.deps.Store.Pool, repos)
	if err != nil {
		for index := range atHeads {
			atHeads[index].mapErr = err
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
		pulls := ciPullsAt(head, attributed)
		var recorded ciRecordedHead
		owner, repo, recordErr := refs.SplitGitHubRepo(head.Repo)
		if recordErr == nil {
			recorded, recordErr = readCIRecordedHead(ctx, s.deps.CIRecords, owner, repo, pulls.numbers, head.HeadSHA)
		}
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
			at.answers, at.read.byID = ciSelectRecorded(recorded, ciMaps[refs.RepoKey(head.Repo)], asked, len(pulls.open) > 0, head)
		}
		if at.undecided == ciCaseRecordUndecided {
			s.logRecordCannotDecide(issueKey, head, pulls.numbers, at.answers, ciRecordGap(recorded, s.deps.CIRecords == nil, true))
		}
	}
	return atHeads, nil
}

// logRecordCannotDecide writes a line for each name of answers, the gate's answers at head, that
// the listener's record of pulls there could not decide, with the fact it lacks: a check it reads
// record_undecided, with gap (ciRecordGap), or "suite facts missing" where gap is "", and an
// ambiguous one whose earlier attempts the record does not hold (cichecks.Answer.AttemptsUnrecorded),
// which a whole read does not mend and a new head ends. So the share of heads whose record cannot
// decide is read from the logs.
func (s *server) logRecordCannotDecide(issueKey string, head delivery.NewestHead, pulls []int, answers map[string]cichecks.Answer, gap string) {
	for _, name := range slices.Sorted(maps.Keys(answers)) {
		answer := answers[name]
		var fact string
		switch {
		case answer.Case == cichecks.CaseAmbiguous && answer.AttemptsUnrecorded:
			fact = "earlier attempts not recorded"
		case answer.Case != cichecks.CaseReadFailed:
			continue
		case gap != "":
			fact = gap
		default:
			fact = "suite facts missing"
		}
		s.log().Info("dispatch: merge gate: the listener's CI record cannot decide a check", "issue", issueKey,
			"repo", head.Repo, "pull_requests", pulls, "head", head.HeadSHA, "check_run", name, "fact", fact,
			"missing_suites", answer.Missing, "detail", answer.Detail)
	}
}

// ciRecordGap is why recorded, the listener's record of a head, cannot decide any check there, as
// the gate logs it: "no CI bucket" (noBucket), "record overflowed", "no record" or, where the
// read decides from the record's own runs (whole), "runs not whole"; "" where none holds.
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

// ciSelectRecorded decides names at head from recorded, the listener's record there, as the settler
// and the gate's read at a commit both do: the selection (cichecks.Select) gets the record's runs
// of the names the map reads for them (cichecks.Map.RunNames), its suites' facts and whether its
// runs are whole, with current, whether head is an open pull request's current head. byID holds
// each run the selection got, by id, for the result derived from one (ciAnswerOfSelection).
//
// The record holds each run under its name's key (contracts.CheckNameKey), which cuts a name past
// the envelope's bound, so each run takes back the whole name the map and the check name it by.
func ciSelectRecorded(recorded ciRecordedHead, ciMap cichecks.Map, names []string, current bool, head delivery.NewestHead) (map[string]cichecks.Answer, map[int64]*ciRun) {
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
	return cichecks.Select(cichecks.Head{Map: ciMap, Runs: runs, Suites: recorded.Suites, OpenCurrent: current,
		RunsWhole: recorded.RunsWhole, Repo: head.Repo, Place: ciHeadPlace(head)}, names), byID
}

// readCIAtHeads is the results routes' read of names, the names the checks CI proves write in
// `ci_check`, at each of heads, each answer at the index of its head; the merge bot gate's reads take
// readCIRecordsAt. It reads the CI checks map of each repository among
// heads in one statement (cichecks.ReadHeads), each repository keyed as the importer keys its row
// (refs.RepoKey), so a row names the repository however a pull request row spells it; a
// repository with no head row reads the empty Map. Where that read fails, each head answers its
// error alone. Else it reads each head's check runs (readCIHeads), and at each head GitHub
// answered, the listener's record of each of the issue's pull requests at it (ciPullsAt,
// readCIRecordedHead), and gives the selection both. Where the record holds no facts, a read_failed
// answer's detail says why (ciRecordNote).
//
// It sends GitHub no request for a suite's facts, lists no workflow runs and writes nothing into
// the record. One write it makes: at each open pull request's current head, a writer's read whose
// record could be read and has not overflowed asks the CI reconcile for a whole read of the head
// where GitHub lists a GitHub Actions run of the names whose suite holds no run in the record
// (ciListsUnheldSuite), as for a pull request opened after its head's push runs ran or a record
// made again after the bucket's MaxAge: the settler sees only the record's runs, so without the
// whole read the head would read unread until a new one. It asks for every such head of the read
// in one statement (delivery.RequestCIWholeReads), so a read adds one statement however many heads
// it asks for. A read-only caller's read stores nothing, and a process with no CI bucket asks
// nothing, since it holds no record to judge.
func (s *server) readCIAtHeads(ctx context.Context, reader *comparisonReader, issueKey string, heads []delivery.NewestHead, names map[string]struct{}) ([]ciAtHead, error) {
	atHeads := make([]ciAtHead, len(heads))
	repos := make([]string, 0, len(heads))
	for _, head := range heads {
		if key := refs.RepoKey(head.Repo); !slices.Contains(repos, key) {
			repos = append(repos, key)
		}
	}
	ciMaps, err := cichecks.ReadHeads(ctx, s.deps.Store.Pool, repos)
	if err != nil {
		for index := range atHeads {
			atHeads[index].mapErr = err
		}
		return atHeads, nil
	}
	asked := slices.Sorted(maps.Keys(names))
	reads := s.readCIHeads(ctx, heads, asked, ciMaps)
	attributed, err := reader.attributedHeads(ctx, issueKey)
	if err != nil {
		return nil, err
	}
	var wholeReads []delivery.CIWholeRead
	for index, head := range heads {
		read := reads[index]
		atHeads[index].read = read
		if read.err != nil {
			continue
		}
		pulls := ciPullsAt(head, attributed)
		// readCIRuns read the head, so its repository splits.
		owner, repo, _ := refs.SplitGitHubRepo(head.Repo)
		recorded, recordErr := readCIRecordedHead(ctx, s.deps.CIRecords, owner, repo, pulls.numbers, head.HeadSHA)
		answers := cichecks.Select(cichecks.Head{
			Map: ciMaps[refs.RepoKey(head.Repo)], Runs: read.runs, Suites: recorded.Suites,
			OpenCurrent: len(pulls.open) > 0, RunsWhole: true, Repo: head.Repo, Place: ciHeadPlace(head),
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
		if reader.readOnly || s.deps.CIRecords == nil || len(pulls.open) == 0 || recordErr != nil || recorded.Overflowed ||
			!ciListsUnheldSuite(read.runs, recorded.HeldSuites) {
			continue
		}
		number := pulls.open[0]
		if slices.Contains(pulls.open, head.Number) {
			number = head.Number
		}
		wholeReads = append(wholeReads, delivery.CIWholeRead{Repo: head.Repo, Number: number, SHA: head.HeadSHA})
	}
	if err := delivery.RequestCIWholeReads(ctx, s.deps.Store.Pool, wholeReads); err != nil {
		return nil, err
	}
	return atHeads, nil
}

// ciPulls is the issue's pull requests at one head: numbers, each whose current head it is and the
// pull request the read names the head by, and open, those of them that are open.
type ciPulls struct {
	numbers, open []int
}

// ciPullsAt is the issue's pull requests at head, of attributed, the issue's open and merged pull
// requests with the current head of each: a head is the current head of an open pull request
// where one of them is open there, and else a merged pull request's final head.
func ciPullsAt(head delivery.NewestHead, attributed []delivery.AttributedHead) ciPulls {
	var pulls ciPulls
	key := ciHeadKeyOf(head.Repo, head.HeadSHA)
	for _, row := range attributed {
		if ciHeadKeyOf(row.Repo, row.HeadSHA) != key || slices.Contains(pulls.numbers, row.Number) {
			continue
		}
		pulls.numbers = append(pulls.numbers, row.Number)
		if row.Open {
			pulls.open = append(pulls.open, row.Number)
		}
	}
	if !slices.Contains(pulls.numbers, head.Number) {
		pulls.numbers = append(pulls.numbers, head.Number)
	}
	return pulls
}

// ciListsUnheldSuite says whether runs, GitHub's runs at a head, hold a GitHub Actions run whose
// check suite holds no run in the listener's record there (held, readCIRecordedHead's HeldSuites):
// a run the record never got, which only a whole read of the head writes into it.
func ciListsUnheldSuite(runs []cichecks.Run, held map[int64]bool) bool {
	return slices.ContainsFunc(runs, func(run cichecks.Run) bool {
		return run.AppID == cichecks.GitHubActionsAppID && run.SuiteID != 0 && !held[run.SuiteID]
	})
}

// ciRecordNote is what a read_failed answer's detail at head adds where the listener's record of
// numbers, the issue's pull requests there, held no facts: the process runs with no CI bucket
// (noBucket), the read failed (err), the record overflowed, or the bucket holds none; "" where a
// record was read, whose missing suites the selection's detail names.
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
		derivedAt[index] = "at " + ciHeadPlace(head)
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
	return ciHeadKey{repo: repo, commit: commit}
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

// ciHeadRead is GitHub's answer for the check runs at one head: every run of each name the head is
// read for, of any App (readCIRunPages), as the selection reads it (runs) and by id with the parts a
// derived result is made of (byID), or the error that made the read fail.
type ciHeadRead struct {
	runs []cichecks.Run
	byID map[int64]*ciRun
	err  error
}

// readCIHeads reads the check runs of each head (readCIRuns), at most ciHeadReadConcurrency at one
// time, all under one ciReadDeadline: a head whose read did not end by then answers its error,
// and every other head keeps its own answer. Each head is read for asked and for the names the CI
// checks map of its repository, in ciMaps by refs.RepoKey, gives them (cichecks.Map.RunNames). Each
// answer is at the index of its head.
func (s *server) readCIHeads(ctx context.Context, heads []delivery.NewestHead, asked []string, ciMaps map[string]cichecks.Map) []ciHeadRead {
	ctx, cancel := s.ciReadBound(ctx)
	defer cancel()
	reads := make([]ciHeadRead, len(heads))
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(ciHeadReadConcurrency)
	for index, head := range heads {
		group.Go(func() error {
			reads[index] = s.readCIRuns(groupCtx, head, ciMaps[refs.RepoKey(head.Repo)].RunNames(asked))
			return nil
		})
	}
	_ = group.Wait()
	return reads
}

// ciMapUnreadDetail is the detail of a check at head where the read of the CI checks maps of the
// read's repositories failed for err (cichecks.ReadHeads), cut to ciUnreadDetailRunes.
func ciMapUnreadDetail(head delivery.NewestHead, err error) string {
	return text.HeadRunes(fmt.Sprintf("Dispatch could not read the CI checks maps of the repositories it reads, so it read no check run at %s: %v.",
		ciHeadPlace(head), err), ciUnreadDetailRunes)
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

// ciRepoScopeOf is the scope a `ci_repo`, trimmed as the rules read it, names: the repository's
// key (refs.RepoKey: the form Dispatch stores one it reads, refs.ParseExternalRepo, lower-cased,
// one trailing `.git` trimmed off the name, as GitHub strips it and as the rules take it,
// refs.SplitGitHubRepo), since rows are compared with it without case (repositoryHeads); and ""
// where it names none. A value refs.ParseExternalRepo refuses, such as one with a second `/`,
// whitespace inside or a `#` in its name, breaks the repository rule of `ci_repo`, and reaches here
// all the same: validCICheck holds a check CI proves to the rules of `ci_check` alone, and a write
// from the browser keeps such a `ci_repo` until settlement deletes it. It keeps its trimmed form,
// lower-cased, so it names no stored row and the check reads no head (ciCaseNoHead). It never
// scopes to "", which is every repository (R4). Every key of a scope's heads and comparison is made
// here, so a check is read at the heads its comparison names.
func ciRepoScopeOf(repo string) string {
	return refs.RepoKey(repo)
}

// readCIRuns reads every page of the check runs of head's commit, in head's own repository,
// under one ciReadDeadline, and answers every run of each of names (readCIRunPages). A row whose
// repository is no name GitHub allows (refs.SplitGitHubRepo) is the error before any GitHub call:
// an earlier release could key a row by `acme/..`, the name a repository rename stored before the
// routes held names to that rule gave it, and its halves would go into the paths as they are. A
// deployment holding no App key, a token GitHub would not mint, an HTTP error, a rate limit and
// the deadline are each the error, worded as GitHub answered it. The token never reaches it: it is
// sent in a header, and no answer names it.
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

// readCIRunPages is readCIRuns's own read. It keeps every run of each of names, of any App, each
// once, with its App, its check suite, its start and its end: the selection chooses among them
// (cichecks.Select). The rules read only the pages the read takes, so they ask GitHub for no page
// more.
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
		completedAt: object.GetCompletedAt().Time,
		title:       object.Output.GetTitle(), summary: object.Output.GetSummary(),
		app: ciAppOf(object),
	}
}

// ciAppOf is the App that created run, as GitHub lists it. A run naming no App reads as the zero
// ciApp, whose id 0 is no App's, so its run counts for no name.
func ciAppOf(run *github.CheckRun) ciApp {
	return ciApp{id: run.GetApp().GetID(), slug: run.GetApp().GetSlug()}
}

// ciRunOfSelection is run, a run of the listener's record as the selection reads it, with the
// parts a derived result is made of that the record keeps: no output title or summary.
func ciRunOfSelection(run cichecks.Run) *ciRun {
	return &ciRun{
		id: run.ID, name: run.Name, status: run.Status, conclusion: run.Conclusion,
		completedAt: run.CompletedAt, htmlURL: run.URL, app: ciApp{id: run.AppID, slug: run.AppSlug},
	}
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

// ciAnswerOf decides one check CI proves from run, the one run of name the selection chose at
// head: the `ci` member, which names head and, for a pass or a fail, the id of the result
// derived from run, and that derived result, nil for every other case. recorded says that the
// check's CI job recorded a result of its own for the check at head: a run that passed or failed
// there is then the case job_recorded and derives nothing, since its conclusion is the whole
// job's. words controls how the pull-request body line displays the run's name and the check's
// words.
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
	// Keep the repository that actually produced this result, including on a named read
	// whose comparison has no head subjects. Reuse the CI answer's retained name.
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
