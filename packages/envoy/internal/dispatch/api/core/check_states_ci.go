package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type CheckStateHead struct {
	Repo, Sha    string                         `json:"-" dispatch:"private"`
	Checks       []displaymodel.CheckBlock      `json:"-" dispatch:"private"`
	PullRequests []checkStatePullRequest        `json:"-" dispatch:"private"`
	PullChecks   []workflowstore.PullCheckScope `json:"-" dispatch:"private"`
	RecordPulls  CiRecordPullRequests           `json:"-" dispatch:"private"`
	CiMaps       map[string]cichecks.Map        `json:"-" dispatch:"private"`
	CiMap        cichecks.Map                   `json:"-" dispatch:"private"`
	KeepExpired  bool                           `json:"-" dispatch:"private"`
	ResultStore  *store.Pool                    `json:"-" dispatch:"private"`
}

type CheckStatePullRequest = checkStatePullRequest

// checkStatePullRequest stays comparable (groups match pull requests with slices.Equal):
// ScopedReads points at the scoped reads one read of the row found, shared by every copy of the
// entry, and is nil where the row holds none.
type checkStatePullRequest struct {
	Number    int    `json:"-" dispatch:"private"`
	Branch    string `json:"-" dispatch:"private"`
	HeadRef   string `json:"-" dispatch:"private"`
	IsFormer  bool   `json:"-" dispatch:"private"`
	RowRepo   string `json:"-" dispatch:"private"`
	WholeRead string `json:"-" dispatch:"private"`
	WholeAsks int64  `json:"-" dispatch:"private"`
	// OrdinaryRepo is the repository the row's own whole read (WholeRead) repairs: its read_via,
	// else its ordinary CI record repository (ciOrdinaryRepo).
	OrdinaryRepo string                  `json:"-" dispatch:"private"`
	ScopedReads  *delivery.ScopedCIReads `json:"-" dispatch:"private"`
	// OutsideMain is whether main's read of the issue's heads did not return the row
	// (delivery.AttributedHead.OutsideMain): the settle asks, keeps and clears no whole read of it.
	OutsideMain bool `json:"-" dispatch:"private"`
}

type CheckStateCI struct {
	Ci            *model.CheckCI            `json:"-" dispatch:"private"`
	Result        *displaymodel.CheckResult `json:"-" dispatch:"private"`
	Fallback      bool                      `json:"-" dispatch:"private"`
	FallbackRepos []string                  `json:"-" dispatch:"private"`
	RecordRepos   []string                  `json:"-" dispatch:"private"`
	Failure       ciSupersedingRun          `json:"-" dispatch:"private"`
	Missing       bool                      `json:"-" dispatch:"private"`
	FailedJobs    cichecks.FailedRuns       `json:"-" dispatch:"private"`
	cannotDecide  cichecks.Answer
}

type CiRecordPullRequests map[ciHeadKey][]checkStatePullRequest

func (r CiRecordPullRequests) Add(repo, sha string, pulls []checkStatePullRequest) {
	for _, pr := range pulls {
		key := ciHeadKeyOf(cmp.Or(pr.RowRepo, repo), sha)
		r[key] = append(r[key], pr)
	}
}

func (r CiRecordPullRequests) at(record delivery.NewestHead, aliases []checkStatePullRequest) []checkStatePullRequest {
	pulls := r[ciHeadKeyOf(record.Repo, record.HeadSHA)]
	withAlias := pulls
	for _, pr := range aliases {
		if pr.Number == record.Number && pr.RowRepo != "" && !strings.EqualFold(pr.RowRepo, record.Repo) {
			if len(withAlias) == len(pulls) {
				withAlias = slices.Clone(pulls)
			}
			withAlias = append(withAlias, pr)
		}
	}
	return withAlias
}

func (r CiRecordPullRequests) ForChoice(record CiRecordChoice, pulls []checkStatePullRequest) []checkStatePullRequest {
	at := record.NewestHead
	var aliases []checkStatePullRequest
	if record.alias.Repo != "" {
		at.Number = record.alias.Number
		for _, pr := range pulls {
			if pr.Number == at.Number && strings.EqualFold(pr.RowRepo, record.alias.Repo) {
				aliases = append(aliases, pr)
			}
		}
	}
	return r.at(at, aliases)
}

// SupplementalPullRequests gives the rows whose listener records can contribute failure or expiry
// evidence without asking for a whole read.
func (r CiRecordChoice) SupplementalPullRequests(pulls []CheckStatePullRequest) []CheckStatePullRequest {
	var matched []CheckStatePullRequest
	for _, pr := range pulls {
		if slices.ContainsFunc(r.Siblings, func(sibling CiListenerSibling) bool {
			return sibling.number == pr.Number && strings.EqualFold(sibling.repo, pr.RowRepo)
		}) {
			matched = append(matched, pr)
		}
	}
	return matched
}

// PersistFailure marks compatible fallback results at the repositories this check reads.
func (a CheckStateCI) PersistFailure(ctx context.Context, pool *store.Pool, check *displaymodel.CheckBlock, sha string) error {
	if a.Failure.Id == 0 {
		return nil
	}
	for _, repo := range a.RecordRepos {
		if !HasCIAbsenceAt(check, repo, sha) {
			continue
		}
		if err := markCISupersession(ctx, pool, check, repo, sha, a.Failure); err != nil {
			return err
		}
	}
	return nil
}

func (a CheckStateCI) priority() int {
	switch {
	case a.Missing:
		return 0
	case a.Ci == nil:
		return 1
	case a.Ci.State == model.CIStatePass:
		return 2
	case a.Ci.State == model.CIStateFail:
		return 5
	case a.Ci.State == model.CIStateUnread:
		return 4
	default:
		return 3
	}
}

// CombineCIAnswer keeps the answer that determines whether the check can pass. An eligible record
// with no stored evidence does not displace an answer from a record Dispatch could read.
func CombineCIAnswer(a, b CheckStateCI) CheckStateCI {
	if b.priority() > a.priority() {
		a, b = b, a
	}
	if a.Ci == nil && b.Ci == nil {
		a.FallbackRepos = mergeCIRepoKeys(a.FallbackRepos, b.FallbackRepos)
	}
	a.RecordRepos = mergeCIRepoKeys(a.RecordRepos, b.RecordRepos)
	if b.Failure.Id > a.Failure.Id {
		a.Failure = b.Failure
	}
	if len(a.FailedJobs.IDs) == 0 {
		a.FailedJobs = b.FailedJobs
	} else if len(b.FailedJobs.IDs) > 0 {
		a.FailedJobs.IDs = slices.Clone(a.FailedJobs.IDs)
		for _, id := range b.FailedJobs.IDs {
			if !slices.Contains(a.FailedJobs.IDs, id) {
				a.FailedJobs.IDs = append(a.FailedJobs.IDs, id)
			}
		}
	}
	return a
}

func mergeCIRepoKeys(keys, more []string) []string {
	merged := keys
	for _, repo := range more {
		if slices.Contains(merged, repo) {
			continue
		}
		if len(merged) == len(keys) {
			merged = slices.Clone(keys)
		}
		merged = append(merged, repo)
	}
	return merged
}

func ParentCheckEvidence(ctx context.Context, evidence cievents.Reader, repo, sha string) (bool, error) {
	recorded, err := evidence.Read(ctx, repo, sha)
	return recorded.Checks().Known, err
}

// CiRecordCandidates gives each pull request its row repository and the repository holding the
// commit. Current identifies pull requests that still hold the commit as their head.
func CiRecordCandidates(head CheckStateHead) (candidates []delivery.NewestHead, current func(delivery.NewestHead) bool) {
	open := map[delivery.NewestHead]bool{}
	for _, pr := range head.PullRequests {
		candidate := delivery.NewestHead{Repo: cmp.Or(pr.RowRepo, head.Repo), HeadRepo: head.Repo, Number: pr.Number, HeadSHA: head.Sha}
		if _, held := open[candidate]; !held {
			candidates = append(candidates, candidate)
		}
		open[candidate] = open[candidate] || !pr.IsFormer
	}
	return candidates, func(candidate delivery.NewestHead) bool { return open[candidate] }
}

// ListenerCIFacts reports whether a candidate pull request uses the parent's installation.
// An unscoped check then uses the parent's listener record even when that record is missing.
// It reads each repository once and returns lookup errors so the check can report an unread record.
func ListenerCIFacts(ctx context.Context, pool *store.Pool, candidates []delivery.NewestHead) func(repo string) (bool, error) {
	known := map[string]bool{}
	return func(repo string) (bool, error) {
		if fact, held := known[refs.RepoKey(repo)]; held {
			return fact, nil
		}
		var numbers []int
		for _, candidate := range candidates {
			if strings.EqualFold(candidate.Repo, repo) && !slices.Contains(numbers, candidate.Number) {
				numbers = append(numbers, candidate.Number)
			}
		}
		if pool == nil || len(numbers) == 0 {
			return false, nil
		}
		var fact bool
		if err := pool.QueryRow(ctx, `select exists (select from pull_request_heads
			where lower(repo) = lower($1) and number = any($2) and read_via is null)`, repo, numbers).Scan(&fact); err != nil {
			return true, fmt.Errorf("read whether the App is installed on %s's pull requests %v: %w", repo, numbers, err)
		}
		known[refs.RepoKey(repo)] = fact
		return fact, nil
	}
}

func CiSelectionInput(recorded cievents.Head, dispatch cievents.DispatchChecks, ciMap cichecks.Map, current bool, head delivery.NewestHead) (cichecks.Head, []string) {
	input, writtenOnly := cievents.SelectionInput(recorded, dispatch)
	input.Map, input.OpenCurrent, input.Repo, input.Place = ciMap, current, head.CommitRepo(), ciHeadPlace(head)
	return input, writtenOnly
}

func CiSelect(recorded cievents.Head, dispatch cievents.DispatchChecks, ciMap cichecks.Map, names []string, current bool, head delivery.NewestHead) (map[string]cichecks.Answer, map[int64]*CiRun) {
	input, writtenOnly := CiSelectionInput(recorded, dispatch, ciMap, current, head)
	byID := make(map[int64]*CiRun, len(recorded.Runs))
	for _, run := range recorded.Runs {
		byID[run.ID] = ciRunOfRecord(run)
	}
	answers := cichecks.Select(input, names)
	for _, name := range writtenOnly {
		if answer, asked := answers[name]; asked && answer.Case == cichecks.CaseAbsent {
			answer.Detail += " " + ciDispatchWritesNoProof
			answers[name] = answer
		}
	}
	return answers, byID
}

const ciDispatchWritesNoProof = "Its only runs there are ones Dispatch writes itself, and a run Dispatch writes proves no check."

func ciRunOfRecord(run cievidence.CheckRun) *CiRun {
	return &CiRun{
		id: run.ID, name: run.Name, status: string(run.Status), conclusion: string(run.Conclusion),
		startedAt: run.StartedAt, completedAt: run.CompletedAt, htmlURL: run.URL, title: run.Output.Title, summary: run.Output.Summary,
		app: ciApp{id: run.AppID, slug: run.AppSlug},
	}
}

func ciRecordUnreadDetail(subject, sha string, err error) string {
	return fmt.Sprintf("Dispatch could not read its CI record of %s at %s: %v.", subject, sha, err)
}

type ciRecordedHead struct {
	Found      bool
	Overflowed bool
	RunsWhole  bool
	Runs       []cichecks.Run
	Suites     map[int64]cichecks.Suite
	HeldSuites map[int64]bool
}

func (g *CiGate) noteRecords(owner, repo string, numbers []int, sha string) {
	for _, number := range numbers {
		if key := cistore.RevisionKey(owner, repo, strconv.Itoa(number), sha); !slices.Contains(g.Records, key) {
			g.Records = append(g.Records, key)
		}
	}
}

type CiRecordRead struct {
	Number   int                    `json:"-" dispatch:"private"`
	State    cistore.State          `json:"-" dispatch:"private"`
	Held     bool                   `json:"-" dispatch:"private"`
	Overflow *cistore.OverflowError `json:"-" dispatch:"private"`
}

func ReadCIRecords(ctx context.Context, records delivery.CIRecords, owner, repo string, numbers []int, sha string) ([]CiRecordRead, error) {
	if records == nil {
		return nil, nil
	}
	reads := make([]CiRecordRead, 0, len(numbers))
	var failed error
	for _, number := range numbers {
		state, held, err := records.Head(ctx, owner, repo, strconv.Itoa(number), sha)
		var overflow *cistore.OverflowError
		switch {
		case errors.As(err, &overflow):
			reads = append(reads, CiRecordRead{Number: number, Overflow: overflow})
		case err != nil:
			if failed == nil {
				failed = err
			}
		default:
			reads = append(reads, CiRecordRead{Number: number, State: state, Held: held})
		}
	}
	return reads, failed
}

func CiRecordedHeadOf(reads []CiRecordRead) ciRecordedHead {
	var states []cistore.State
	for _, read := range reads {
		switch {
		case read.Overflow != nil:
			return ciRecordedHead{Overflowed: true}
		case read.Held:
			states = append(states, read.State)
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
	for key, check := range record.Checks {
		add(key, check)
	}
	for key, runs := range record.Runs {
		for _, check := range runs {
			add(key, check)
		}
	}
	slices.SortFunc(head.Runs, func(a, b cichecks.Run) int { return cmp.Compare(a.ID, b.ID) })
	for key := range record.TrimmedSuites() {
		if id, err := strconv.ParseInt(key, 10, 64); err == nil {
			head.HeldSuites[id] = true
		}
	}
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
func verifiedCIRecord(state *cistore.State) bool {
	return !state.Overflowed && state.RunsWhole && state.SettledHash != "" && state.SettledHash == state.Hash()
}
func listenerAbsenceVerified(reads []CiRecordRead) bool {
	if len(reads) == 0 {
		return false
	}
	for _, read := range reads {
		if !read.Held || read.Overflow != nil {
			return false
		}
		if len(read.State.HeadRecords) == 0 {
			if !verifiedCIRecord(&read.State) {
				return false
			}
		} else {
			for i := range read.State.HeadRecords {
				if !verifiedCIRecord(&read.State.HeadRecords[i]) {
					return false
				}
			}
		}
	}
	return true
}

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

func bridgeUnreadCase(check displaymodel.CheckBlock, name string, at delivery.NewestHead, detail string, words LineWords, unreadCase string) CheckStateCI {
	return CheckStateCI{Ci: CiUnconcluded(check, name, &at, model.CIStateUnread, unreadCase, detail, words)}
}

func recordedStart(started string, observed time.Time) time.Time {
	if at, err := time.Parse(time.RFC3339Nano, started); err == nil {
		return at
	}
	return observed
}
