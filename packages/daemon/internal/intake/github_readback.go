package intake

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"

	"github.com/sjawhar/legion/daemon/internal/ghanswer"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// A GitHub delivery is a hint, as a Dispatch delivery is (readDispatchFact). Any session that can
// publish to the notification stream can have a message stored there, through a reply subject or a
// JetStream answer that no grant checks, so before a merge, a review, a checks settlement or a
// failed run of a watched workflow applies, intake reads that pull request, review, commit's checks
// or run from GitHub and applies GitHub's answer, never the delivery's. A delivery GitHub
// contradicts costs one read and applies nothing; a read that fails leaves the fact unapplied and
// its message delivered again.

// GitHubContradictionLine is the one line a read-back writes where GitHub's answer contradicts the
// delivery: what the delivery said and what GitHub answers, and whether the fact applies as GitHub
// answers it or not at all.
const GitHubContradictionLine = "intake: GitHub's answer contradicts a GitHub delivery"

// GitHubAnswer is a delivered fact as GitHub answers it: Fact is GitHub's form of it, Applies
// whether it applies at all, and Contradiction what GitHub's answer contradicts of the delivery,
// "" where it contradicts nothing. A fact that does not apply always names its contradiction.
type GitHubAnswer[F any] struct {
	Fact          F
	Applies       bool
	Contradiction string
}

// noAnswer is the answer of a delivery GitHub contradicts whole: nothing applies.
func noAnswer[F any](contradiction string) GitHubAnswer[F] {
	return GitHubAnswer[F]{Contradiction: contradiction}
}

// ReadPullRequestFunc reads pull request number of repo from GitHub, found false where GitHub
// holds none (ConsumerSpec.ReadGitHubPullRequest).
type ReadPullRequestFunc func(ctx context.Context, repo string, number int) (ghanswer.PullRequest, bool, error)

// ReadReviewFunc reads review id of pull request number of repo from GitHub, found false where
// GitHub holds no such review on that pull request (ConsumerSpec.ReadGitHubReview).
type ReadReviewFunc func(ctx context.Context, repo string, number int, id int64) (ghanswer.Review, bool, error)

// ReadChecksFunc reads commit sha's check runs and commit statuses from GitHub, found false where
// GitHub holds no such commit in repo (ConsumerSpec.ReadGitHubChecks).
type ReadChecksFunc func(ctx context.Context, repo, sha string) (ghanswer.Checks, bool, error)

// ReadWorkflowRunFunc reads attempt of workflow run id of repo from GitHub, found false where GitHub
// holds no such run or attempt (ConsumerSpec.ReadGitHubWorkflowRun).
type ReadWorkflowRunFunc func(ctx context.Context, repo string, id, attempt int) (ghanswer.WorkflowRun, bool, error)

// GitHubReader is a consumer spec's four GitHub readers as one value (ConsumerSpec.WithGitHub).
type GitHubReader interface {
	PullRequest(ctx context.Context, repo string, number int) (ghanswer.PullRequest, bool, error)
	Review(ctx context.Context, repo string, number int, id int64) (ghanswer.Review, bool, error)
	Checks(ctx context.Context, repo, sha string) (ghanswer.Checks, bool, error)
	WorkflowRun(ctx context.Context, repo string, id, attempt int) (ghanswer.WorkflowRun, bool, error)
}

// WithGitHub is s with github's readers as its four GitHub readers.
func (s ConsumerSpec) WithGitHub(github GitHubReader) ConsumerSpec {
	s.ReadGitHubPullRequest, s.ReadGitHubReview, s.ReadGitHubChecks, s.ReadGitHubWorkflowRun = github.PullRequest, github.Review, github.Checks, github.WorkflowRun
	return s
}

// readGitHubFact reads decoded, a GitHub merge, review or checks settlement whose pull request the
// daemon records, back from GitHub before its transaction, and answers the message to handle in
// decoded's place, or the outcome that ends the handling, and done. Every other fact passes
// through untouched.
//
//  1. A fact already recorded (Applied) is a duplicate: recordDuplicate keeps a duplicate's
//     bookkeeping, and the handling ends on duplicateOutcome with no read, as a Dispatch fact's
//     does (readDispatchFact).
//  2. The read, within AckWait. A failed read naks the message.
//  3. A fact GitHub contradicts whole applies nothing: its open failure is deleted, it is
//     acknowledged with no mark (notStoredOutcome), so the real event of its id applies when it
//     comes, and its one line names the contradiction.
//  4. Otherwise GitHub's answer takes the delivered fact's place, and a contradiction GitHub's
//     answer overrules is the one line.
func readGitHubFact(work context.Context, log messageLog, position *streamPosition, spec ConsumerSpec, pool store.TxPool, decoded decodedMessage) (decodedMessage, messageOutcome, bool) {
	if decoded.Source != "github" {
		return decoded, messageOutcome{}, false
	}
	switch decoded.Fact.(type) {
	case PullRequestMerged, PullRequestReview, PullRequestChecks:
	default:
		return decoded, messageOutcome{}, false
	}
	applied, err := Applied(work, pool, decoded.Source, []string{decoded.EventID})
	if err != nil {
		return decoded, nakOutcome("read whether the GitHub fact is applied", "nak the GitHub fact's applied read", err), true
	}
	if applied[decoded.EventID] {
		duplicate, err := recordDuplicate(withStreamPosition(work, position), pool, decoded.Source, decoded.EventID)
		if err != nil {
			return decoded, nakOutcome("record the GitHub fact applied already", "nak the GitHub fact applied already", err), true
		}
		if duplicate {
			return decoded, duplicateOutcome(), true
		}
	}
	read, cancel := context.WithTimeout(work, spec.AckWait)
	defer cancel()
	var answered Fact
	var applies bool
	var contradiction string
	switch fact := decoded.Fact.(type) {
	case PullRequestMerged:
		var answer GitHubAnswer[PullRequestMerged]
		answer, err = ReadMergeBack(read, spec.ReadGitHubPullRequest, fact)
		answered, applies, contradiction = answer.Fact, answer.Applies, answer.Contradiction
	case PullRequestReview:
		var answer GitHubAnswer[PullRequestReview]
		answer, err = ReadReviewBack(read, spec.ReadGitHubReview, fact)
		answered, applies, contradiction = answer.Fact, answer.Applies, answer.Contradiction
	case PullRequestChecks:
		var answer GitHubAnswer[PullRequestChecks]
		answer, err = readChecksAt(read, pool, spec.ReadGitHubChecks, fact)
		answered, applies, contradiction = answer.Fact, answer.Applies, answer.Contradiction
	}
	if err != nil {
		return decoded, nakOutcome("read the GitHub fact back from GitHub", "nak the GitHub fact GitHub did not answer for", err), true
	}
	if !applies {
		if err := position.clearFailure(work, pool); err != nil {
			return decoded, nakOutcome("delete the open failure of a GitHub fact GitHub contradicts", "nak the GitHub fact GitHub contradicts", err), true
		}
		log(slog.LevelWarn, GitHubContradictionLine, "event_id", decoded.EventID, "applies", false, "contradiction", contradiction)
		return decoded, notStoredOutcome(), true
	}
	if contradiction != "" {
		log(slog.LevelWarn, GitHubContradictionLine, "event_id", decoded.EventID, "applies", true, "contradiction", contradiction)
	}
	decoded.Fact = answered
	return decoded, messageOutcome{}, false
}

// ReadMergeBack is merged as GitHub answers its pull request: a merge only where GitHub holds the
// pull request merged, with GitHub's merge commit, head, base and merged_at.
func ReadMergeBack(ctx context.Context, read ReadPullRequestFunc, merged PullRequestMerged) (GitHubAnswer[PullRequestMerged], error) {
	pull, found, err := read(ctx, merged.Repo, merged.Number)
	if err != nil {
		return GitHubAnswer[PullRequestMerged]{}, fmt.Errorf("read %s#%d back from GitHub: %w", merged.Repo, merged.Number, err)
	}
	if !found {
		return noAnswer[PullRequestMerged](fmt.Sprintf("the delivery says %s#%d merged, and GitHub holds no such pull request", merged.Repo, merged.Number)), nil
	}
	if !pull.Merged {
		return noAnswer[PullRequestMerged](fmt.Sprintf("the delivery says %s#%d merged, and GitHub answers it %s and not merged", merged.Repo, merged.Number, pull.State)), nil
	}
	answered := PullRequestMerged{Repo: merged.Repo, Number: merged.Number, MergeSHA: pull.MergeCommitSHA, HeadSHA: pull.HeadSHA, Base: pull.Base, MergedAt: pull.MergedAt}
	var differs differences
	differs.text("merge_commit_sha", merged.MergeSHA, answered.MergeSHA)
	differs.text("head_sha", merged.HeadSHA, answered.HeadSHA)
	differs.text("base_ref", merged.Base, answered.Base)
	differs.time("merged_at", merged.MergedAt, answered.MergedAt)
	return GitHubAnswer[PullRequestMerged]{Fact: answered, Applies: true, Contradiction: differs.of(fmt.Sprintf("%s#%d's merge", merged.Repo, merged.Number))}, nil
}

// ReadReviewBack is review as GitHub answers it: GitHub's state, commit, author, body and
// submission time, read by the review's id on its pull request. A review GitHub does not hold
// there, and one whose delivery names no id to read it by, applies nothing.
//
// A person's review decides on the commit_id its webhook carried, which GitHub has not yet moved
// to a later head (workflow's reviewHead). Where GitHub's commit_id agrees with the delivery's,
// the delivery's word for the commit is GitHub's own and the review decides as a webhook's does.
// Where it differs, GitHub's commit_id is the one applied, and it is no evidence of the code the
// review read, so the review carries CommitFromRead, as the daemon's read of the pull request's
// reviews does.
func ReadReviewBack(ctx context.Context, read ReadReviewFunc, review PullRequestReview) (GitHubAnswer[PullRequestReview], error) {
	if review.ID == 0 {
		return noAnswer[PullRequestReview](fmt.Sprintf("the delivery names no review id on %s#%d, so GitHub's review cannot be read", review.Repo, review.Number)), nil
	}
	answer, found, err := read(ctx, review.Repo, review.Number, review.ID)
	if err != nil {
		return GitHubAnswer[PullRequestReview]{}, fmt.Errorf("read review %d of %s#%d back from GitHub: %w", review.ID, review.Repo, review.Number, err)
	}
	if !found {
		return noAnswer[PullRequestReview](fmt.Sprintf("the delivery names review %d of %s#%d, and GitHub holds no such review", review.ID, review.Repo, review.Number)), nil
	}
	answered := review
	answered.State = strings.ToLower(answer.State)
	answered.CommitID = answer.CommitID
	answered.Author = answer.Author
	answered.Body, answered.BodyTruncated = answer.Body, false
	answered.SubmittedAt = answer.SubmittedAt
	answered.CommitFromRead = review.CommitFromRead || answer.CommitID != review.CommitID
	var differs differences
	differs.text("state", strings.ToLower(review.State), answered.State)
	differs.text("commit_id", review.CommitID, answered.CommitID)
	differs.text("author", review.Author, answered.Author)
	if !review.BodyTruncated && review.Body != answered.Body {
		differs = append(differs, "body differs")
	}
	differs.time("submitted_at", review.SubmittedAt, answered.SubmittedAt)
	return GitHubAnswer[PullRequestReview]{Fact: answered, Applies: true, Contradiction: differs.of(fmt.Sprintf("review %d of %s#%d", review.ID, review.Repo, review.Number))}, nil
}

// ReadChecksBack is checks, a settlement the listener says it reached for its head, as GitHub
// answers that commit's checks: settled from GitHub's check runs, check suites and commit statuses
// by the listener's own rules (settleFromGitHub). A commit GitHub does not hold, one with no check
// run, one with a check run that has not ended, and one a suite holds applies nothing: GitHub says
// it has not settled. The answer's generation is left zero for the caller to set from the read's
// start (readChecksAt), since the delivery's generation is the delivery's word and orders nothing.
func ReadChecksBack(ctx context.Context, read ReadChecksFunc, checks PullRequestChecks) (GitHubAnswer[PullRequestChecks], error) {
	answer, found, err := read(ctx, checks.Repo, checks.HeadSHA)
	if err != nil {
		return GitHubAnswer[PullRequestChecks]{}, fmt.Errorf("read the checks of %s at %s back from GitHub: %w", checks.Repo, checks.HeadSHA, err)
	}
	what := fmt.Sprintf("the checks of %s#%d at %s", checks.Repo, checks.Number, checks.HeadSHA)
	if !found {
		return noAnswer[PullRequestChecks](fmt.Sprintf("the delivery settles %s, and GitHub holds no such commit", what)), nil
	}
	settled, unsettled := settleFromGitHub(checks, answer)
	if unsettled != "" {
		return noAnswer[PullRequestChecks](fmt.Sprintf("the delivery settles %s, and GitHub's checks have not settled: %s", what, unsettled)), nil
	}
	var differs differences
	differs.list("check_runs", attemptRunsText(checks.CheckRuns), attemptRunsText(settled.CheckRuns))
	differs.list("failed", strings.Join(checks.Failing, ","), strings.Join(settled.Failing, ","))
	differs.list("cancelled", strings.Join(checks.Cancelled, ","), strings.Join(settled.Cancelled, ","))
	differs.list("concluded_runs", attemptRunsText(checks.Concluded), attemptRunsText(settled.Concluded))
	if !checks.StatusesUnread {
		differs.list("statuses", statusesText(checks.Statuses), statusesText(settled.Statuses))
	}
	return GitHubAnswer[PullRequestChecks]{Fact: settled, Applies: true, Contradiction: differs.of(what)}, nil
}

// readChecksAt is ReadChecksBack, the answer's generation the read's start on the database's clock
// (databaseNow) in microseconds. Two reads of one commit's checks are ordered by when each started,
// on the one clock every daemon process shares, so a later read is the newer settlement where the
// two name the same check runs (classify.ClassifySettlement), whatever generation any delivery
// claimed.
func readChecksAt(ctx context.Context, pool store.TxPool, read ReadChecksFunc, checks PullRequestChecks) (GitHubAnswer[PullRequestChecks], error) {
	started, err := databaseNow(ctx, pool)
	if err != nil {
		return GitHubAnswer[PullRequestChecks]{}, err
	}
	answer, err := ReadChecksBack(ctx, read, checks)
	answer.Fact.Generation = started.UnixMicro()
	return answer, err
}

// databaseNow is the database's clock, read in a read-only transaction of its own.
func databaseNow(ctx context.Context, pool store.TxPool) (time.Time, error) {
	return store.ReadOnly(ctx, pool, "read the database's clock", func(ctx context.Context, tx pgx.Tx) (time.Time, error) {
		var now time.Time
		err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&now)
		return now, err
	})
}

// readWatchedRunBack is run, a failed run of a watched workflow a delivery names, as GitHub answers
// that attempt of it: a run of the watched repository's workflow file and event, on the
// repository's default branch from the repository itself, completed with a conclusion that fails
// (failedConclusions). Any other answer alerts nothing.
func readWatchedRunBack(ctx context.Context, read ReadWorkflowRunFunc, run WatchedRun) (GitHubAnswer[WatchedRun], error) {
	repo := run.Workflow.Repository.String()
	if run.RunID == 0 {
		return noAnswer[WatchedRun](fmt.Sprintf("the delivery names no run of %s/%s, so GitHub's run cannot be read", repo, run.Workflow.File)), nil
	}
	answer, found, err := read(ctx, repo, run.RunID, run.Attempt)
	if err != nil {
		return GitHubAnswer[WatchedRun]{}, fmt.Errorf("read attempt %d of run %d of %s back from GitHub: %w", run.Attempt, run.RunID, repo, err)
	}
	what := fmt.Sprintf("attempt %d of run %d of %s/%s", run.Attempt, run.RunID, repo, run.Workflow.File)
	path := ".github/workflows/" + run.Workflow.File
	var refused string
	switch {
	case !found:
		refused = "GitHub holds no such run"
	case !strings.EqualFold(answer.Repository, repo):
		refused = "GitHub answers a run of " + answer.Repository
	case answer.Path != path:
		refused = "GitHub answers a run of " + answer.Path
	case answer.Event != run.Event:
		refused = "GitHub answers a run started by " + answer.Event + ", not " + run.Event
	case !strings.EqualFold(answer.HeadRepository, repo) || answer.HeadBranch == "" || answer.HeadBranch != answer.DefaultBranch:
		refused = fmt.Sprintf("GitHub answers a run on %s of %s, not on the default branch %s of %s", answer.HeadBranch, answer.HeadRepository, answer.DefaultBranch, repo)
	case answer.Status != "completed" || !slices.Contains(failedConclusions, answer.Conclusion):
		refused = fmt.Sprintf("GitHub answers the run %s with the conclusion %q, which is not a failure", answer.Status, answer.Conclusion)
	}
	if refused != "" {
		return noAnswer[WatchedRun](fmt.Sprintf("the delivery says %s failed, and %s", what, refused)), nil
	}
	answered := run
	answered.Conclusion, answered.Branch, answered.EndedAt = answer.Conclusion, answer.HeadBranch, answer.UpdatedAt
	var differs differences
	differs.text("conclusion", run.Conclusion, answered.Conclusion)
	differs.text("head_branch", run.Branch, answered.Branch)
	differs.time("updated_at", run.EndedAt, answered.EndedAt)
	return GitHubAnswer[WatchedRun]{Fact: answered, Applies: true, Contradiction: differs.of(what)}, nil
}

// settleFromGitHub is the settlement GitHub's answer for delivered's commit comes to, by the rules
// the listener settles its record by (packages/envoy/internal/cistore): each check name's latest run
// is its run with the greatest id; the commit has settled only when it has a check run, each name's
// latest run has ended (cievidence.Conclusion.Class, where a conclusion GitHub does not document is
// a failure) and no suite holds it (suiteHolds); a run of the fail class is failed, of the cancelled
// class cancelled, and of the no-result class skipped; a check whose latest run concluded skipped
// keeps the newest older run of its name that concluded otherwise; and each commit status context
// keeps its newest status in success, failure or error, a pending one recording nothing.
// unsettled says why GitHub's checks have not settled, "" where they have. The snapshot is a digest
// of the runs, suites and statuses GitHub answered.
func settleFromGitHub(delivered PullRequestChecks, answer ghanswer.Checks) (PullRequestChecks, string) {
	byName := map[string][]ghanswer.CheckRun{}
	for _, run := range answer.Runs {
		if run.Name != "" && run.ID > 0 {
			byName[run.Name] = append(byName[run.Name], run)
		}
	}
	if len(byName) == 0 {
		return PullRequestChecks{}, "GitHub holds no check run of the commit"
	}
	names := slices.Sorted(func(yield func(string) bool) {
		for name := range byName {
			if !yield(name) {
				return
			}
		}
	})
	var running []string
	for _, name := range names {
		runs := byName[name]
		slices.SortFunc(runs, func(a, b ghanswer.CheckRun) int { return cmp.Compare(b.ID, a.ID) })
		if !runEnded(runs[0]) {
			running = append(running, fmt.Sprintf("%s is %s", name, runs[0].Status))
		}
	}
	for _, suite := range answer.Suites {
		if suiteHolds(suite) {
			running = append(running, fmt.Sprintf("check suite %d of GitHub Actions is %s with the conclusion %q", suite.ID, suite.Status, suite.Conclusion))
		}
	}
	if len(running) > 0 {
		return PullRequestChecks{}, strings.Join(running, "; ")
	}
	settled := PullRequestChecks{Repo: delivered.Repo, Number: delivered.Number, HeadSHA: delivered.HeadSHA,
		CheckRuns: make([]record.AttemptRun, 0, len(names)), Failing: []string{}, Cancelled: []string{}}
	snapshot := sha256.New()
	for _, name := range names {
		runs := byName[name]
		latest := runs[0]
		run := record.AttemptRun{Name: name, ID: latest.ID, GitHubConclusion: conclusionWordOf(latest.Conclusion)}
		switch cievidence.Conclusion(latest.Conclusion).Class() {
		case cievidence.ClassFail:
			settled.Failing = append(settled.Failing, name)
		case cievidence.ClassCancelled:
			settled.Cancelled = append(settled.Cancelled, name)
		case cievidence.ClassNoResult:
			run.Conclusion = record.RunSkipped
		}
		settled.CheckRuns = append(settled.CheckRuns, run)
		fmt.Fprintf(snapshot, "check\x00%s\x00%d\x00%s\x00%s\x01", name, latest.ID, latest.Status, latest.Conclusion)
		if !cievidence.Conclusion(latest.Conclusion).RanNothing() {
			continue
		}
		at := slices.IndexFunc(runs[1:], runConcludes)
		if at < 0 {
			continue
		}
		older := runs[1+at]
		settled.Concluded = append(settled.Concluded, record.AttemptRun{Name: name, ID: older.ID, Conclusion: concludedConclusion(older.Conclusion),
			GitHubConclusion: conclusionWordOf(older.Conclusion)})
		fmt.Fprintf(snapshot, "concluded\x00%s\x00%d\x00%s\x01", name, older.ID, older.Conclusion)
	}
	suites := slices.Clone(answer.Suites)
	slices.SortFunc(suites, func(a, b ghanswer.CheckSuite) int { return cmp.Compare(a.ID, b.ID) })
	for _, suite := range suites {
		fmt.Fprintf(snapshot, "suite\x00%d\x00%d\x00%s\x00%s\x01", suite.ID, suite.AppID, suite.Status, suite.Conclusion)
	}
	settled.Statuses = newestTerminalStatuses(answer.Statuses)
	for _, status := range settled.Statuses {
		fmt.Fprintf(snapshot, "status\x00%s\x00%s\x01", status.Context, status.State)
	}
	settled.Snapshot = hex.EncodeToString(snapshot.Sum(nil))
	return settled, ""
}

// githubActionsApp is the id of GitHub Actions' App, whose suites alone can hold a head.
const githubActionsApp = 15368

// suiteHolds is whether suite holds its head from settling, the listener's rule
// (packages/envoy/internal/cistore's suiteHolds): a suite of GitHub Actions, or of no App GitHub
// names, that has not completed, or that completed action_required with no pull request listed on
// it, which is a workflow run waiting for a person to approve it and has no check run yet. Another
// App's suite holds nothing: GitHub makes a suite for each App that may write checks on every push,
// and the suite of an App that adds no run stays queued for ever, while every run any App adds
// holds the head until it ends.
func suiteHolds(suite ghanswer.CheckSuite) bool {
	if suite.AppID != 0 && suite.AppID != githubActionsApp {
		return false
	}
	if suite.Status != "completed" {
		return true
	}
	return suite.Conclusion == "action_required" && suite.PullRequests == 0
}

// runEnded is whether a check run has ended as the listener's record reads one: completed, with a
// conclusion that is not one of a check still running (none, pending or waiting).
func runEnded(run ghanswer.CheckRun) bool {
	return run.Status == "completed" && cievidence.Conclusion(run.Conclusion).Class() != cievidence.ClassNotCompleted
}

// runConcludes is whether run concluded with a word other than skipped (the listener's concludes):
// the run a check keeps beside a newer run of its name that ran nothing.
func runConcludes(run ghanswer.CheckRun) bool {
	return runEnded(run) && !cievidence.Conclusion(run.Conclusion).RanNothing()
}

// concludedConclusion is the conclusion an older run a check keeps comes to: its class, as the
// listener's group of it is read (concludedGroups).
func concludedConclusion(conclusion string) record.RunConclusion {
	switch cievidence.Conclusion(conclusion).Class() {
	case cievidence.ClassPass:
		return record.RunSucceeded
	case cievidence.ClassCancelled:
		return record.RunCancelled
	case cievidence.ClassNoResult:
		return record.RunSkipped
	default:
		return record.RunFailed
	}
}

// conclusionWordOf is GitHub's conclusion word as a role may read it (conclusionWord), "" for any
// other text.
func conclusionWordOf(conclusion string) string {
	if conclusionWord.MatchString(conclusion) {
		return conclusion
	}
	return ""
}

// newestTerminalStatuses is each context's newest commit status in success, failure or error,
// sorted by context: GitHub lists a commit's statuses newest first, and created_at orders two of
// one context, the first listed winning at an equal time.
func newestTerminalStatuses(statuses []ghanswer.CommitStatus) []record.CommitStatus {
	newest := map[string]record.CommitStatus{}
	for _, status := range statuses {
		state := record.CommitStatusState(status.State)
		switch state {
		case record.CommitStatusSuccess, record.CommitStatusFailure, record.CommitStatusError:
		default:
			continue
		}
		if status.Context == "" {
			continue
		}
		if held, ok := newest[status.Context]; ok && !status.CreatedAt.After(held.CreatedAt) {
			continue
		}
		newest[status.Context] = record.CommitStatus{Context: status.Context, State: state, CreatedAt: status.CreatedAt.UTC()}
	}
	kept := make([]record.CommitStatus, 0, len(newest))
	for _, status := range newest {
		kept = append(kept, status)
	}
	slices.SortFunc(kept, func(a, b record.CommitStatus) int { return strings.Compare(a.Context, b.Context) })
	return kept
}

// attemptRunsText is runs as the contradiction line names them: each name and id, since a
// settlement's groups (failed, cancelled), not its runs, carry what each run came to.
func attemptRunsText(runs []record.AttemptRun) string {
	parts := make([]string, len(runs))
	for i, run := range runs {
		parts[i] = run.Name + "#" + strconv.FormatInt(run.ID, 10)
	}
	return strings.Join(parts, ",")
}

// statusesText is statuses as the contradiction line names them.
func statusesText(statuses []record.CommitStatus) string {
	parts := make([]string, len(statuses))
	for i, status := range statuses {
		parts[i] = status.Context + ":" + string(status.State)
	}
	return strings.Join(parts, ",")
}

// differences is each field of a delivery GitHub's answer contradicts, as the contradiction line
// names it.
type differences []string

// text notes field where the delivery said delivered and GitHub answers answered. A delivery that
// said nothing of the field contradicts nothing.
func (d *differences) text(field, delivered, answered string) {
	if delivered != "" && delivered != answered {
		*d = append(*d, fmt.Sprintf("%s is %q in the delivery and %q on GitHub", field, delivered, answered))
	}
}

// list notes field, a list the delivery carried whole, where its text in the delivery is not
// GitHub's: an empty list says that nothing is in it.
func (d *differences) list(field, delivered, answered string) {
	if delivered != answered {
		*d = append(*d, fmt.Sprintf("%s is %q in the delivery and %q on GitHub", field, delivered, answered))
	}
}

// time notes field where the delivery said delivered and GitHub answers answered.
func (d *differences) time(field string, delivered, answered time.Time) {
	if !delivered.IsZero() && !delivered.Equal(answered) {
		*d = append(*d, fmt.Sprintf("%s is %s in the delivery and %s on GitHub", field, delivered.UTC().Format(time.RFC3339), answered.UTC().Format(time.RFC3339)))
	}
}

// of is the contradiction of what the differences make, "" for none.
func (d differences) of(what string) string {
	if len(d) == 0 {
		return ""
	}
	return fmt.Sprintf("GitHub's answer for %s differs from the delivery's, and applies: %s", what, strings.Join(d, "; "))
}
