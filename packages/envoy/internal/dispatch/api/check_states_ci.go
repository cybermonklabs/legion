package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cicase"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// check_states_ci.go is the check states settler's one read of CI evidence (checkStatesCIAt): the
// listener's record of each head in its CI bucket, read through delivery.CIRecords, a
// cistore.Reader opened WithSettlerLookup, and never GitHub. It is the one file of the settler
// that names cistore's types, so the read can move to another copy of the record by a change of
// this file alone. The results read reads the same record through it too (readCIRecordedHead).

// checkStateHead is one subject the settler reads CI at: a commit (sha) of one repository (repo,
// `owner/name`), the checks to read there, each with the results recorded against it (validCICheck
// reads them), and each pull request of that repository whose head the commit is or was
// (pullRequests). The settler chooses the checks: a check whose `ci_repo` names another repository
// is no check of this subject's CI (R3). ciMap is the version of the CI checks map that the head
// row of repo names (cichecks.ReadHeads), and mapFailed the error of that read, nil where it
// answered.
type checkStateHead struct {
	repo, sha    string
	checks       []displaymodel.CheckBlock
	pullRequests []checkStatePullRequest
	ciMap        cichecks.Map
	mapFailed    error
}

// checkStatePullRequest is one pull request at a subject's commit. Its branch is the
// current head's applicability branch, even for a former head. Its rowRepo is where
// the pull request is stored: the parent's repository for a pull request learned
// through its fork, otherwise the subject's repository. isFormer is per pull request
// because a commit can be the former head of one and the current head of another.
// wholeRead is the commit its row's request for a whole read names
// (pull_request_heads.ci_read_whole_sha, delivery.AttributedHead.CIReadWholeSHA), "" where none
// stands or the commit is a former head.
type checkStatePullRequest struct {
	number    int
	branch    string
	isFormer  bool
	rowRepo   string
	wholeRead string
}

// checkStateCI is the read of one check CI proves at one subject: ci, its `ci` member as the
// results route writes one (ciAnswerOfSelection, ciUnconcluded), and result, the result its runs
// derived, nil unless they passed or failed there. The derived result counts at the subject's
// commit as the results route's does (deriveCIResults), and its role is ciResultRole, so a pass
// is a yes of the role `ci`.
type checkStateCI struct {
	ci     *model.CheckCI
	result *displaymodel.CheckResult
}

// ciExpiry keeps a deadline for each stored row, even when two rows share one CI record.
type ciExpiry struct {
	byPR map[checkStatePRRow]prExpiry
}

type checkStatePRRow struct {
	repo   string
	number int
}

// prExpiry is when one pull request's records at a subject's commit leave the bucket: earliest,
// when the first of its keys does, and latest, when the last does, both zero where the bucket has
// no MaxAge (cistore.State.ExpiresAt and LastExpiresAt, or the same of a cistore.OverflowError);
// multiKey says whether it holds more than one key; isFormer is specific to the stored row.
type prExpiry struct {
	earliest, latest   time.Time
	multiKey, isFormer bool
}

// ciWholeReads is what a read of a subject asks of the CI reconcile, by the row a pull request is
// keyed under (checkStatePRRow): ask, each row a request for a whole read of the subject's commit is
// to be set on (delivery.RequestCIWholeReads), and clear, each row whose request for it is to be
// cleared (delivery.ClearCIWholeRead).
type ciWholeReads struct {
	ask, clear []checkStatePRRow
}

// checkStatesCIAt reads the CI of head's checks CI proves from the listener's record of head, and
// answers each one's read by block id, the bucket's expiry of the records it read (ciExpiry), what
// it asks of the CI reconcile (ciWholeReads) and the read's error. A check CI proves is one
// validCICheck takes (it carries `ci_check`, keeps the rules of such a check and holds no recorded
// result); every other check is an ordinary one, whatever its `ci_check` says, and has no entry.
// Its name is the one its `ci_check` names, trimmed (docs.CheckAttributesOfBlock); the record's
// runs are matched to it by the key the listener writes that name under (ciSelectRecorded).
//
// Within the head's repository and commit, it reads the record once per pull request number
// (delivery.CIRecords.Head) and writes nothing. The records of every pull request at the commit
// are folded into one (ciRecordedHeadOf), which answers the same in any order they are read in.
// A head with no such check reads nothing. The answers are these:
//
//   - A read of the CI checks maps that failed (mapFailed) makes each check unread for the case
//     read_failed, and the error is that read's: the settle tries again (ciReadSettles).
//   - A read that failed (the bus did not answer, a record does not decode, or names another head)
//     makes each check unread for the case read_failed, and the error is the read's: the settle
//     tries again.
//   - A record that overflowed (*cistore.OverflowError) makes each check unread for read_failed,
//     and the error is that overflow, which no read mends: the settle settles (ciReadSettles), and
//     ciExpiry carries the overflow's expiry, after which the keys beside it answer alone.
//   - No record of any pull request makes each check unread for read_failed, at a current head
//     and at a former head alike, with no error. So does a nil records, a process that runs with
//     no CI bucket (NATS off).
//   - Otherwise the selection decides each check (cichecks.Select) from the record's runs of the
//     names it reads (cichecks.Map.RunNames) and its suites' facts, as the results read decides
//     one from GitHub's runs (ciAnswerOfSelection). A check whose needed suite the record lacks,
//     or whose record's runs are not whole, reads unread for read_failed. A run of ci-ok's that
//     started at or after contracts.CIOKEvidenceEnd proves nothing, by the start the record holds
//     or, where it holds none, the time it observed the run (recordedStart); of the runs of ci-ok's
//     that started before it, the selection decides, and with none the check is absent. A failing
//     conclusion the event's cases do not list is the case failure.
//
// Where the selection answered, and a check read unread for a suite the record lacks or for runs
// that are not whole, the read asks for a whole read of the commit on the row of each pull
// request the commit is the current head of whose record is not settled and whose row does not
// ask for it already. A record is settled where its runs are whole and it holds the facts, or the
// listed mark, of every GitHub Actions suite of its runs (cistore.State.HoldsEverySuite): a test
// of the whole record, so one issue's settle never clears a request another issue's checks still
// need. The read clears the request of each such pull request whose record is settled and whose
// row asks for it. Where a read failed, ciExpiry still carries each pull request whose read
// answered before or after it.
func checkStatesCIAt(ctx context.Context, records delivery.CIRecords, head checkStateHead) (map[string]checkStateCI, ciExpiry, ciWholeReads, error) {
	type provedCheck struct {
		check displaymodel.CheckBlock
		name  string
	}
	var proved []provedCheck
	for _, check := range head.checks {
		if validCICheck(check, len(check.Results) > 0) {
			name := docs.CheckAttributesOfBlock(check).CICheck
			proved = append(proved, provedCheck{check: check, name: name})
		}
	}
	if len(proved) == 0 {
		return nil, ciExpiry{}, ciWholeReads{}, nil
	}
	// The settler publishes no pull-request body line, so the `ci` lines are written with no
	// words kept (lineWords{} keeps no word that holds punctuation), and the database is not read
	// for them.
	words := lineWords{}
	at := delivery.NewestHead{Repo: head.repo, HeadSHA: head.sha}
	labels := make([]string, 0, len(head.pullRequests))
	numbers := make([]int, 0, len(head.pullRequests))
	current := false
	for _, pr := range head.pullRequests {
		current = current || !pr.isFormer
		if slices.Contains(numbers, pr.number) {
			continue
		}
		if len(numbers) == 0 || pr.number < at.Number {
			at.Number = pr.number
		}
		labels = append(labels, "#"+strconv.Itoa(pr.number))
		numbers = append(numbers, pr.number)
	}
	subject := head.repo
	if len(labels) > 0 {
		subject += " " + joinAnd(labels)
	}
	unread := func(detail string) map[string]checkStateCI {
		answers := make(map[string]checkStateCI, len(proved))
		for _, p := range proved {
			answers[p.check.BlockID] = checkStateCI{ci: ciUnconcluded(p.check, p.name, &at, model.CIStateUnread, ciCaseReadFailed,
				text.HeadRunes(detail, ciUnreadDetailRunes), words)}
		}
		return answers
	}
	var expiry ciExpiry
	if head.mapFailed != nil {
		return unread(fmt.Sprintf("Dispatch could not read the CI checks map of %s: %v.", head.repo, head.mapFailed)), expiry, ciWholeReads{}, head.mapFailed
	}
	owner, name, named := strings.Cut(head.repo, "/")
	if !named {
		err := fmt.Errorf("the repository %q names no owner", head.repo)
		return unread(fmt.Sprintf("Dispatch could not read the listener's CI record of %s at %s: %v.", subject, head.sha, err)), expiry, ciWholeReads{}, err
	}
	if records == nil {
		return unread(fmt.Sprintf("Dispatch runs with no CI bucket, so it holds no record of %s at %s.", subject, head.sha)), expiry, ciWholeReads{}, nil
	}
	reads, failed := readCIRecords(ctx, records, owner, name, numbers, head.sha)
	var overflowed error
	held := make(map[int]cistore.State, len(reads))
	deadlines := make(map[int]prExpiry, len(reads))
	for _, read := range reads {
		switch {
		case read.overflow != nil:
			deadlines[read.number] = prExpiry{earliest: read.overflow.ExpiresAt, latest: read.overflow.LastExpiresAt, multiKey: read.overflow.MultiKey}
			if overflowed == nil {
				overflowed = read.overflow
			}
		case read.held:
			deadlines[read.number] = prExpiry{earliest: read.state.ExpiresAt, latest: read.state.LastExpiresAt, multiKey: read.state.MultiKey}
			held[read.number] = read.state
		}
	}
	for _, pr := range head.pullRequests {
		deadline, read := deadlines[pr.number]
		if !read {
			continue
		}
		if expiry.byPR == nil {
			expiry.byPR = make(map[checkStatePRRow]prExpiry, len(head.pullRequests))
		}
		deadline.isFormer = pr.isFormer
		expiry.byPR[checkStatePRRow{repo: pr.rowRepo, number: pr.number}] = deadline
	}
	switch {
	case failed != nil:
		return unread(fmt.Sprintf("Dispatch could not read the listener's CI record of %s at %s: %v.", subject, head.sha, failed)), expiry, ciWholeReads{}, failed
	case overflowed != nil:
		return unread(fmt.Sprintf("The listener's CI record of %s at %s overflowed, so it holds no whole run list there.", subject, head.sha)), expiry, ciWholeReads{}, overflowed
	case len(held) == 0:
		return unread(fmt.Sprintf("The listener's CI bucket holds no record of %s at %s.", subject, head.sha)), expiry, ciWholeReads{}, nil
	}
	recorded := ciRecordedHeadOf(reads)

	names := make([]string, 0, len(proved))
	for _, p := range proved {
		names = append(names, p.name)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	selected, byID := ciSelectRecorded(recorded, head.ciMap, names, current, at)
	answers := make(map[string]checkStateCI, len(proved))
	needsRead := !recorded.RunsWhole
	for _, p := range proved {
		answer := selected[p.name]
		needsRead = needsRead || len(answer.Missing) > 0
		ci, result := ciAnswerOfSelection(p.check, p.name, at, answer, byID, words, ciCaseReadFailed)
		if ci.State == model.CIStateFail && !cicase.Ended(ci.Case) {
			// A conclusion the event's cases do not list fails, as the results route reads it,
			// and the event, whose cases are a closed list, names it failure.
			ci.Case = ciCaseFailure
		}
		answers[p.check.BlockID] = checkStateCI{ci: ci, result: result}
	}

	var whole ciWholeReads
	for _, pr := range head.pullRequests {
		if pr.isFormer {
			continue
		}
		state, found := held[pr.number]
		settled := found && state.RunsWhole && state.HoldsEverySuite()
		row := checkStatePRRow{repo: pr.rowRepo, number: pr.number}
		switch {
		case settled && pr.wholeRead == head.sha:
			whole.clear = append(whole.clear, row)
		case !settled && needsRead && pr.wholeRead != head.sha:
			whole.ask = append(whole.ask, row)
		}
	}
	return answers, expiry, whole, nil
}

// ciRecordedHead is what the listener's records of one head, across the pull requests at it, hold
// for the selection (cichecks.Select), in cichecks' types: the results read may not name
// cistore's (.golangci-boundaries.yml), so it reads the record through readCIRecordedHead alone.
type ciRecordedHead struct {
	// Found says the bucket holds a record of the head of some pull request read.
	Found bool
	// Overflowed says the record of some pull request read overflowed (cistore.OverflowError), so
	// no whole run list of the head is held: where it is set, no other member is.
	Overflowed bool
	// RunsWhole says every found record's runs are whole (cistore.State.RunsWhole).
	RunsWhole bool
	// Runs is every run the found records hold, Checks' and Runs' alike, each once, by id.
	Runs []cichecks.Run
	// Suites is each GitHub Actions suite whose facts the found records hold (SuiteKnown) or that
	// a listing of the head's workflow runs did not give (SuiteListed), by suite id. A suite
	// absent is SuiteMissing, as cichecks.Head.Suites reads it.
	Suites map[int64]cichecks.Suite
	// HeldSuites is each suite that holds one of Runs, by suite id.
	HeldSuites map[int64]bool
}

// readCIRecordedHead reads the record of owner/repo at sha of each pull request of numbers
// (readCIRecords) and folds them into one (ciRecordedHeadOf). A nil records, a process with no CI
// bucket, holds no record. The error is the first read that failed (the bus did not answer, a
// record does not decode or names another head); an overflow is no error, but Overflowed.
func readCIRecordedHead(ctx context.Context, records delivery.CIRecords, owner, repo string, numbers []int, sha string) (ciRecordedHead, error) {
	reads, err := readCIRecords(ctx, records, owner, repo, numbers, sha)
	if err != nil {
		return ciRecordedHead{}, err
	}
	return ciRecordedHeadOf(reads), nil
}

// Keep record-key construction beside the record reader so the results read names no
// listener-store type.
func (g *ciGate) noteRecords(owner, repo string, numbers []int, sha string) {
	for _, number := range numbers {
		if key := cistore.RevisionKey(owner, repo, strconv.Itoa(number), sha); !slices.Contains(g.records, key) {
			g.records = append(g.records, key)
		}
	}
}

// ciRecordReadsCounted is ctx carrying a count of the requests the record's reader sends on the CI
// bucket under it (cistore.WithReadCount), and the function that answers that count so far: the
// watches of a head's keys and the gets of a key. It sits beside readCIRecordedHead, the one file
// of this package that names cistore, so the gate's read at a head takes plain counts.
func ciRecordReadsCounted(ctx context.Context) (context.Context, func() (watches, gets int64)) {
	counted, count := cistore.WithReadCount(ctx)
	return counted, func() (int64, int64) { return count.Watches(), count.Gets() }
}

// ciRecordRead is one pull request's read of its record at a head (readCIRecords): its number, and
// the record where the bucket held one (held), or its overflow.
type ciRecordRead struct {
	number   int
	state    cistore.State
	held     bool
	overflow *cistore.OverflowError
}

// readCIRecords reads the record of owner/repo at sha of each pull request of numbers once
// (delivery.CIRecords.Head), and answers each read that answered, a record, none or an overflow,
// with the first read that failed. It reads on past a failed read, so each answer is still seen.
func readCIRecords(ctx context.Context, records delivery.CIRecords, owner, repo string, numbers []int, sha string) ([]ciRecordRead, error) {
	if records == nil {
		return nil, nil
	}
	reads := make([]ciRecordRead, 0, len(numbers))
	var failed error
	for _, number := range numbers {
		state, held, err := records.Head(ctx, owner, repo, strconv.Itoa(number), sha)
		var overflow *cistore.OverflowError
		switch {
		case errors.As(err, &overflow):
			reads = append(reads, ciRecordRead{number: number, overflow: overflow})
		case err != nil:
			if failed == nil {
				failed = err
			}
		default:
			reads = append(reads, ciRecordRead{number: number, state: state, held: held})
		}
	}
	return reads, failed
}

// ciRecordedHeadOf folds the records reads found into one (cistore.MergeStates), which answers the
// same in any order they were read in, and gives it in cichecks' types.
func ciRecordedHeadOf(reads []ciRecordRead) ciRecordedHead {
	var states []cistore.State
	for _, read := range reads {
		switch {
		case read.overflow != nil:
			return ciRecordedHead{Overflowed: true}
		case read.held:
			states = append(states, read.state)
		}
	}
	if len(states) == 0 {
		return ciRecordedHead{}
	}
	record := cistore.MergeStates(states...)
	head := ciRecordedHead{Found: true, RunsWhole: record.RunsWhole, Suites: map[int64]cichecks.Suite{}, HeldSuites: map[int64]bool{}}
	add := func(key string, check cistore.Check) {
		run := ciRecordedRun(key, check)
		head.Runs = append(head.Runs, run)
		if run.SuiteID != 0 {
			head.HeldSuites[run.SuiteID] = true
		}
	}
	// A record this build writes keeps every run of a name in Runs, so the run of ci-ok's from before
	// contracts.CIOKEvidenceEnd that Check.BeforeCIOKEnd also keeps is among the runs read here.
	for key, check := range record.Checks {
		add(key, check)
	}
	for key, runs := range record.Runs {
		for _, check := range runs {
			add(key, check)
		}
	}
	slices.SortFunc(head.Runs, func(a, b cichecks.Run) int { return cmp.Compare(a.ID, b.ID) })
	for key, facts := range record.SuiteFacts {
		id, err := strconv.ParseInt(key, 10, 64)
		if err != nil {
			continue
		}
		switch {
		case facts.Known():
			suite := cichecks.Suite{State: cichecks.SuiteKnown, Path: facts.Path, Event: facts.Event}
			suite.WorkflowRunID, _ = strconv.ParseInt(facts.RunID, 10, 64)
			for _, attempt := range facts.Attempts {
				started, _ := time.Parse(time.RFC3339, attempt.StartedAt)
				suite.Attempts = append(suite.Attempts, cichecks.Attempt{Number: attempt.Number, StartedAt: started})
			}
			head.Suites[id] = suite
		case facts.Listed:
			head.Suites[id] = cichecks.Suite{State: cichecks.SuiteListed}
		}
	}
	return head
}

// ciRecordedRun is check, a run the record holds under key (contracts.CheckNameKey of its name), as
// the selection reads a run. A field the record holds empty, or that does not read, is zero, but a
// run of ci-ok's with no start the record holds takes the time the record observed it
// (recordedStart): its start decides whether it proves a check, while for any other name a start
// places the run in its suite's attempt, which an observation's time would misplace.
func ciRecordedRun(key string, check cistore.Check) cichecks.Run {
	run := cichecks.Run{ID: int64(check.CheckRunID), Name: cmp.Or(check.Name, key), Status: check.Status,
		Conclusion: check.Conclusion, URL: check.URL}
	run.AppID, _ = strconv.ParseInt(check.AppID, 10, 64)
	run.SuiteID, _ = strconv.ParseInt(check.SuiteID, 10, 64)
	if contracts.NamesCIOK(run.Name) {
		observed, _ := time.Parse(time.RFC3339, check.ObservedAt)
		run.StartedAt = recordedStart(check.StartedAt, observed)
	} else {
		run.StartedAt, _ = time.Parse(time.RFC3339, check.StartedAt)
	}
	run.CompletedAt, _ = time.Parse(time.RFC3339, check.CompletedAt)
	return run
}

// ciCaseFailure is the case of a run that failed with a conclusion the event's cases do not list,
// one cicase.Ended does not take: GitHub's own failure.
const ciCaseFailure = string(cievidence.ConclusionFailure)

// ciReadSettles reports whether a settle whose read of CI answered err (checkStatesCIAt) settles
// the marks it read: where the read answered, and where a record overflowed, which no read mends
// (cistore.ErrRecordOverflowed). Any other failure is a read a later settle may mend, so the
// settle marks the issue again for a retry.
func ciReadSettles(err error) bool {
	return err == nil || errors.Is(err, cistore.ErrRecordOverflowed)
}

// recordedStart is a run's start as the CI record holds it: started, its StartedAt, where that
// reads, and else observed, the time the record observed the run, which is never before its start.
func recordedStart(started string, observed time.Time) time.Time {
	if at, err := time.Parse(time.RFC3339, started); err == nil {
		return at
	}
	return observed
}
