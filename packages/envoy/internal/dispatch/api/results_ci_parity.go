package api

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/metrics"
)

// results_ci_parity.go compares each results read's CI answer from GitHub with the answer from
// Dispatch's copy of the CI evidence Envoy's webhook intake publishes (delivery.ReadCIHeadCopies),
// for intake's parity run. The read reads the copy of its heads and names in one statement, beside
// its reads of GitHub and under their one bound (readCIHeads, readCICopy). At each head of each
// check CI proves it gives the comparison one outcome (ciParityOutcome): where both are read, it
// derives the copy's answer by the rule GitHub's is derived by (ciAnswerAtHead) from the run the
// same choice takes (newerCIRun), and compares the two on each field of the parity list
// (ciParityFieldNames). It counts each outcome (envoy_dispatch_ci_parity_total, and the hour's line
// ci_parity_hour), and once its answer is made hands each difference and each head the copy lacks
// to one record on the server's background work (recordCIParity), which logs one line
// ci_parity_mismatch for each difference that is new or changed. The read serves GitHub's answer
// whatever the copy holds: the copy's answer is compared and never served, and a copy that cannot
// be read is an outcome of the comparison, never an error of the read.

// ciParityOutcome is the one outcome of the comparison of one check CI proves at one head.
type ciParityOutcome int

const (
	// ciParityMatched: each compared field is equal.
	ciParityMatched ciParityOutcome = iota
	// ciParityMismatched: one or more fields differ, each with a row of its own.
	ciParityMismatched
	// ciParityCopyBehind: GitHub's chosen run of the name is newer than the copy's (ciCopyBehind),
	// so the copy has not yet received the revision that holds it.
	ciParityCopyBehind
	// ciParityHeadAbsent: the copy holds no revision of the head, which the read enrolls where the
	// copy has no row of it.
	ciParityHeadAbsent
	// ciParityIncomplete: the head's newest revision is not complete, and it holds no run of the name.
	ciParityIncomplete
	// ciParityUnresolved: the copy's chosen run is unresolved, and the copy derives no pass from it.
	ciParityUnresolved
	// ciParityCopyUnreadable: the read of the copy failed or ran out of time.
	ciParityCopyUnreadable
	// ciParityGitHubUnreadable: the read of GitHub failed (ciCaseUnreadable), and nothing is compared.
	ciParityGitHubUnreadable
	ciParityOutcomes
)

// ciParityOutcomeNames is each outcome as the counter's label, the hour's line and a row of
// ci_parity_mismatches name it.
var ciParityOutcomeNames = [ciParityOutcomes]string{
	"match", "mismatch", "copy_behind", "head_absent", "incomplete", "unresolved", "copy_unreadable", "github_unreadable",
}

// ciParityFieldNames is the parity list's compared fields, as a row of ci_parity_mismatches names
// each: the `ci` member's state, case and result (model.CheckCI), and the derived result's verdict,
// observed text, actor and time, and the URL of the run it was derived from, compared apart from
// the observed text that carries it, so a missing passing-run URL is named in a row of its own.
var ciParityFieldNames = [...]string{
	"ci.state", "ci.case", "ci.result", "result.verdict", "result.observed", "result.actor_id", "result.created_at", "run.url",
}

// ciParityValues is the value of each of ciParityFieldNames in one answer at one head: answer, its
// `ci`, and result, the result derived from run there, nil where none is. The fields of a result
// are "" where none is derived.
func ciParityValues(answer *model.CheckCI, result *model.CheckResult, run *ciRun) [len(ciParityFieldNames)]string {
	values := [len(ciParityFieldNames)]string{answer.State, answer.Case, answer.Result}
	if result != nil {
		values[3], values[4], values[5], values[6], values[7] = result.Verdict, result.Observed, result.Actor.ID,
			result.CreatedAt.UTC().Format(time.RFC3339Nano), run.htmlURL
	}
	return values
}

// ciCopyRun is the copy's chosen run of one name at one head (newerCIRun), and whether the copy
// holds it unresolved.
type ciCopyRun struct {
	run        *ciRun
	unresolved bool
}

// ciCopyRead is what a results read read of the copy: each head's copy by its key in the copy
// (delivery.CIHeadOf), and the chosen run of each name there, or the error that made the read fail.
type ciCopyRead struct {
	heads map[delivery.CIHead]delivery.CopiedHead
	runs  map[delivery.CIHead]map[string]ciCopyRun
	err   error
}

// readCICopy reads what the copy holds of heads and of their checks named in names, in one
// statement (delivery.ReadCIHeadCopies) on a hold mark of its own (store.ForConcurrentRead), since
// it runs beside the reads of GitHub, and chooses the run of each name at each head by the choice
// the read of GitHub makes (newerCIRun). The copy keys each head by its row's repository,
// lower-cased, and its commit, and stores each run under its canonical name, as a check names it.
func (s *server) readCICopy(ctx context.Context, heads []delivery.NewestHead, names map[string]struct{}) ciCopyRead {
	reading, err := store.ForConcurrentRead(ctx)
	if err != nil {
		return ciCopyRead{err: err}
	}
	keys := make([]delivery.CIHead, len(heads))
	for index, head := range heads {
		keys[index] = delivery.CIHeadOf(head.Repo, head.HeadSHA)
	}
	copies, err := delivery.ReadCIHeadCopies(reading, s.deps.Store.Pool, keys, slices.Sorted(maps.Keys(names)))
	if err != nil {
		return ciCopyRead{err: err}
	}
	runs := make(map[delivery.CIHead]map[string]ciCopyRun, len(copies))
	for key, copied := range copies {
		chosen := make(map[string]ciCopyRun, len(names))
		for _, check := range copied.Checks {
			run := ciRunOfCopy(check)
			if newerCIRun(chosen[check.Name].run, &run) {
				kept := run
				chosen[check.Name] = ciCopyRun{run: &kept, unresolved: check.Unresolved}
			}
		}
		runs[key] = chosen
	}
	return ciCopyRead{heads: copies, runs: runs}
}

// ciRunOfCopy is check, a run as the copy holds it, as the read of GitHub reads a run (ciRunOf).
func ciRunOfCopy(check delivery.CopiedCheck) ciRun {
	return ciRun{
		id: check.ID, name: check.Name, status: string(check.Status), conclusion: string(check.Conclusion),
		completedAt: check.CompletedAt, htmlURL: check.URL, title: check.Output.Title, summary: check.Output.Summary,
		appSlug: check.AppSlug,
	}
}

// ciParity is one results read's comparison: the copy it read, the outcomes it counted, and the rows
// of ci_parity_mismatches and the heads to enroll it hands to the record (recordCIParity). A nil
// one, a read's with the comparison left out (ciParityState.off), compares and counts nothing.
type ciParity struct {
	issueKey string
	copied   ciCopyRead
	counts   [ciParityOutcomes]int64
	rows     []delivery.CIParityRow
	enroll   []delivery.CIHead
}

// add counts outcome, and keeps rows for the record.
func (c *ciParity) add(outcome ciParityOutcome, rows ...delivery.CIParityRow) {
	c.counts[outcome]++
	c.rows = append(c.rows, rows...)
}

// row is the row of ci_parity_mismatches of p's check at head for field, with the copy's value and
// GitHub's.
func (c *ciParity) row(p provedCI, head delivery.CIHead, field, copyValue, githubValue string) delivery.CIParityRow {
	return delivery.CIParityRow{IssueKey: c.issueKey, CheckBlockID: p.check.BlockID, Head: head, Field: field, CopyValue: copyValue, GitHubValue: githubValue}
}

// githubUnreadable counts a comparison at a head whose read of GitHub failed: nothing is compared.
func (c *ciParity) githubUnreadable() {
	if c == nil {
		return
	}
	c.add(ciParityGitHubUnreadable)
}

// compare gives the comparison of p at head one outcome, in this order: the copy could not be read;
// it holds no revision of head, which is enrolled where the copy has no row of it; its head's
// newest revision is not complete and holds no run of p's name; its chosen run is unresolved;
// GitHub's chosen run is newer than its own (ciCopyBehind), or its complete head holds no run of a
// name GitHub has; and else the copy's answer, derived by the rule GitHub's answer is
// (ciAnswerAtHead), matches GitHub's on every field of the parity list or differs on some. GitHub's
// answer there is answer, with result, derived from run, GitHub's chosen run of p's name, nil where
// it has none. Each outcome but a match and copy_unreadable is recorded: the fields that differ
// each in a row of its own, and the other outcomes each as a row whose field names it, holding each
// side's run (ciParityRunValue).
//
// Two observations of one run, one check-run id both hold, are compared field by field where the CI
// evidence contract's order finds them equal, finds that neither settles the other, as of two
// completed observations that differ, or finds the copy's further on.
func (c *ciParity) compare(p provedCI, head delivery.NewestHead, job jobAtHead, words lineWords, run *ciRun, answer *model.CheckCI, result *model.CheckResult) {
	if c == nil {
		return
	}
	if c.copied.err != nil {
		c.add(ciParityCopyUnreadable)
		return
	}
	key := delivery.CIHeadOf(head.Repo, head.HeadSHA)
	copied := c.copied.heads[key]
	if !copied.Held {
		// A head whose row the copy holds with no revision is enrolled already: only the retention
		// deletes a row, and only one that holds a revision.
		if !copied.Known {
			c.enroll = append(c.enroll, key)
		}
		c.add(ciParityHeadAbsent, c.row(p, key, ciParityOutcomeNames[ciParityHeadAbsent], "", ciParityRunValue(run)))
		return
	}
	chosen := c.copied.runs[key][p.name]
	outcome := ciParityMatched
	switch {
	case chosen.run == nil && !copied.Complete:
		outcome = ciParityIncomplete
	case chosen.run != nil && chosen.unresolved:
		outcome = ciParityUnresolved
	case run != nil && ciCopyBehind(chosen.run, run):
		outcome = ciParityCopyBehind
	}
	if outcome != ciParityMatched {
		c.add(outcome, c.row(p, key, ciParityOutcomeNames[outcome], ciParityRunValue(chosen.run), ciParityRunValue(run)))
		return
	}
	copyAnswer, copyResult := ciAnswerAtHead(c.issueKey, p, head, chosen.run, job, words)
	ours, theirs := ciParityValues(copyAnswer, copyResult, chosen.run), ciParityValues(answer, result, run)
	var rows []delivery.CIParityRow
	for index, field := range ciParityFieldNames {
		if ours[index] != theirs[index] {
			rows = append(rows, c.row(p, key, field, ours[index], theirs[index]))
		}
	}
	if len(rows) > 0 {
		outcome = ciParityMismatched
	}
	c.add(outcome, rows...)
}

// ciCopyBehind reports whether run, GitHub's chosen run of a name at a head, is newer than held, the
// copy's chosen run there, nil where the copy holds none: of a higher check-run id (newerCIRun), or
// the same run further on in the CI evidence contract's order (cievidence.CompareRun), such as one
// completed that the copy holds queued or in progress.
func ciCopyBehind(held, run *ciRun) bool {
	return newerCIRun(held, run) || cievidence.CompareRun(ciEvidenceRun(held), ciEvidenceRun(run)) == cievidence.Newer
}

// ciEvidenceRun is run as the CI evidence contract orders it (cievidence.CompareRun): the fields a
// ciRun holds of its id, name, status, conclusion and completion time.
func ciEvidenceRun(run *ciRun) cievidence.CheckRun {
	return cievidence.CheckRun{
		ID: run.id, Name: run.name, Status: cievidence.RunStatus(run.status),
		Conclusion: cievidence.Conclusion(run.conclusion), CompletedAt: run.completedAt,
	}
}

// ciParityRunValue is a run as a row of an outcome names it: its check-run id, status and
// conclusion, and "" where there is no run.
func ciParityRunValue(run *ciRun) string {
	if run == nil {
		return ""
	}
	if run.conclusion == "" {
		return fmt.Sprintf("%d %s", run.id, run.status)
	}
	return fmt.Sprintf("%d %s %s", run.id, run.status, run.conclusion)
}

// ciParityMismatchLine is the message of the line each difference new or changed logs, and
// ciParityHourLine that of the line of each hour's counts.
const (
	ciParityMismatchLine = "ci_parity_mismatch"
	ciParityHourLine     = "ci_parity_hour"
)

// recordCIParity counts parity's outcomes, and hands its rows and its heads to enroll to one record
// (delivery.RecordCIParity): the upsert of ci_parity_mismatches and the insert into ci_heads, in
// one transaction, on the server's background work, which shutdown waits for, so the read does not
// wait for it. It is handed once the read's CI answer is made, and the read reads nothing the record
// writes after that. A read whose copy matches hands nothing, and writes nothing.
//
// The record runs on ctx detached from its cancellation and its access-log line (detachedFrom), so
// a read whose client went away still records what it found, on a hold mark of its own
// (store.ForConcurrentWorker), as every detached run of this server takes one, bounded by
// githubapp.LimitRecordTimeout, which bounds the one-statement write of GitHub's rate limit on the
// same kind of context. Each row it answers new or changed logs one line ci_parity_mismatch at INFO
// with both values, each cut to ciObservedOutputRunes: the lines are the parity run's record for a
// reader with no read of the database, and no fault of Dispatch's, whose read served GitHub's
// answer, so they log at the level of the access log every such reader reads. A record that fails
// is logged at WARN and changes nothing the read answered; a copy that could not be read is logged
// at WARN with its error beside its count.
func (s *server) recordCIParity(ctx context.Context, parity *ciParity) {
	s.ciParity.count(parity.counts)
	if err := parity.copied.err; err != nil {
		s.ciParity.log().Warn("dispatch: a results read could not read the copy of intake's CI evidence; it compared nothing and answered from GitHub",
			"issue", parity.issueKey, "error", err)
	}
	if len(parity.rows) == 0 && len(parity.enroll) == 0 {
		return
	}
	recording := store.ForConcurrentWorker(detachedFrom(ctx))
	now := s.clock().Now()
	issueKey, rows, enroll := parity.issueKey, parity.rows, parity.enroll
	s.detached.goDetached(func() {
		ctx, cancel := context.WithTimeout(recording, githubapp.LimitRecordTimeout)
		defer cancel()
		changed, err := delivery.RecordCIParity(ctx, s.deps.Store.Pool, rows, enroll, now)
		if err != nil {
			s.ciParity.log().Warn("dispatch: a results read's CI parity could not be recorded; the read answered as it would have",
				"issue", issueKey, "rows", len(rows), "heads", len(enroll), "error", err)
			return
		}
		for _, row := range changed {
			s.ciParity.log().Info(ciParityMismatchLine, "issue", row.IssueKey, "check", row.CheckBlockID,
				"repo", row.Head.Repo, "head", row.Head.HeadSHA, "field", row.Field,
				"copy", text.HeadRunes(row.CopyValue, ciObservedOutputRunes), "github", text.HeadRunes(row.GitHubValue, ciObservedOutputRunes))
		}
	})
}

// ciParityState is what one process keeps of the results reads' comparisons: the counter of each
// comparison by outcome on Dispatch's metrics registry (envoy_dispatch_ci_parity_total), nil, which
// counts nothing, where Deps.Metrics is nil; the counts of the hour, which the hour's line logs
// (startHours), nil, which counts nothing, on a server whose hour's line never runs; and the loop
// of that line, which wait ends and waits for.
type ciParityState struct {
	total *metrics.Counter
	hour  *delivery.CIHourCounts
	// endHours ends the loop of the hour's line before lifetime does, for a background wait that
	// runs while lifetime lasts (wait).
	endHours context.CancelFunc
	hours    sync.WaitGroup
	// logs is the logger the comparison writes its lines to, and slog.Default() as it is at each
	// line while it is nil, as production's is. Only a test sets it, before its first read.
	logs *slog.Logger
	// off leaves the comparison out of every results read: no read of the copy, no count and no
	// record. Only a test sets it, to read what a results read does without the comparison.
	off bool
}

// ciParityMetric counts each comparison of one check at one head, by its outcome.
const ciParityMetric = "envoy_dispatch_ci_parity_total"

// registerCIParity adds the comparisons' counter to registry and answers it, nil for a nil registry,
// as registerSearchRecordFailures does.
func registerCIParity(registry *metrics.Registry) *metrics.Counter {
	if registry == nil {
		return nil
	}
	return registry.NewCounter(ciParityMetric,
		"Comparisons of a results read's CI answer from GitHub with the answer from the copy of intake's CI evidence, of one check at one head, by outcome")
}

// log is the logger the comparison writes its lines to: logs, and slog.Default() while that is nil.
func (c *ciParityState) log() *slog.Logger {
	if c.logs == nil {
		return slog.Default()
	}
	return c.logs
}

// count adds counts, one read's, to the counter and to the hour's counts.
func (c *ciParityState) count(counts [ciParityOutcomes]int64) {
	for outcome, count := range counts {
		if count == 0 {
			continue
		}
		c.total.Add(count, [2]string{"outcome", ciParityOutcomeNames[outcome]})
		c.hour.Add(outcome, count)
	}
}

// startHours makes the counts of the hour and starts the loop of their line on on, which runs until
// lifetime ends, or wait ends it first: one line ci_parity_hour at the end of each hour, every
// outcome named, at INFO, the level of the parity run's other lines, to the logger log answers at
// that line (delivery.CIHourCounts.Run). The loop logs nothing as it ends: wait logs the rest of
// the hour.
func (c *ciParityState) startHours(lifetime context.Context, on clock.Clock) {
	c.hour = delivery.NewCIHourCounts(ciParityHourLine, ciParityOutcomeNames[:])
	hours, end := context.WithCancel(lifetime)
	c.endHours = end
	c.hours.Go(func() { c.hour.Run(hours, on, c.log) })
}

// wait ends the loop of the hour's line where lifetime has not, waits for it, and then logs the
// part of the hour since its last line (delivery.CIHourCounts.LogTheRest). The loop ends with
// lifetime, before shutdown drains HTTP, so that part is logged here: the server's background wait
// calls wait only after shutdown's wait for the HTTP drain (waitBackground), so the line counts
// every results read that answered by then. A read still in flight when shutdown stops waiting for
// the drain counts after that line once it answers: its count is on the counter alone, since wait
// holds for no request.
func (c *ciParityState) wait() {
	c.endHours()
	c.hours.Wait()
	c.hour.LogTheRest()
}
