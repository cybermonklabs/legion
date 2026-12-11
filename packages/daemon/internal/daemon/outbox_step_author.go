package daemon

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// authorshipReadAttempts bounds the attempts of a step_author row whose GitHub read fails
// (stepAuthor). A failed attempt is retried on the outbox's ordinary backoff (record.RetryBackoff),
// or after GitHub's Retry-After where that is longer (retry), so seven attempts wait 1, 2, 4, 8, 16
// and 32 seconds between them, about a minute in all: the waits before the backoff reaches its cap
// (record.RetryBackoffMost). That rides out a GitHub answer that fails for a moment, and past it
// each retry would hold the attesting step another full minute for an outage that has lasted one
// already. The last attempt's failed read is decided undecidable, which starts a fresh agent and
// never the candidate, so what the bound trades is one fresh agent's start against a step held
// longer, never a review by the author of the work. The row's attempts count every failed run, one
// a store read or the fact's apply ended included, as the merge-queue read's do (mergeQueueRead).
const authorshipReadAttempts = 7

// stepAuthor runs a step_author row (record.StepAuthor): the read of the commits that decides
// whether the row's candidate authored the work its attesting step judges, for the start that waits
// for it (workflow's waitForAuthor), applied as an intake.StepAuthorRead.
//
// It first reads, in one read-only transaction outside every fact, the issue, its plan at the
// row's generation, the start count of the step's place, every run of the issue and its phases
// rows, and takes from them the judged heads, whether they are recorded, and the fence of the row's
// task, position, attempt and candidate (record.AuthorshipSnapshot, the gate's own computation). A
// snapshot whose heads are not recorded, or whose fence is not the row's, reads nothing of GitHub
// and applies the row's read all the same, undecidable: the workflow fences it again under the fact
// lock, finds it stale and sends the waiting start through its gate again, which queues the read
// the store asks for now, or decides without one. So a row the store moved past is never finished
// in silence, since nothing else would wake the start that waits on it, and one whose start waits
// no longer applies a fact the workflow takes as nothing.
//
// Otherwise the reads are those record.ScreenAuthorship names (compareAuthorship), none where the
// screen decides without them, and record.DecideAuthorship decides on their answers: a list shorter
// than GitHub's ahead_by, or a judged commit outside every recorded implementation range, is
// undecidable at once. A read that fails ends the attempt: below authorshipReadAttempts the row
// fails, and the outbox retries it on its ordinary backoff; at the last attempt the failure is the
// answer, which DecideAuthorship decides undecidable. No empty list stands in for a failed read.
//
// The fact names the row's identity and fence, the verdict, its reason and the default branch's
// commit the reads compared from, under an event id that names the row, so a row run again after
// its finish was lost applies none a second time. The workflow starts a fresh agent on an author or
// undecidable verdict and the candidate on not_author (workflow's stepAuthorRead). A store read or
// an apply that fails is the row's error, retried, and never a decision. A daemon's stop cancels
// ctx, which fails the reads and the apply alike, so a stop applies no decision it cut short, and
// the row reads again at the next boot.
func (r *outbox) stepAuthor(ctx context.Context, row record.OutboxRow, payload record.StepAuthor) error {
	var issue *record.Issue
	var stored *record.StoredPlan
	var runs []record.Run
	var heads []string
	var ready bool
	var fence string
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if issue, err = r.records.Issue(ctx, tx, row.Issue); err != nil || issue == nil || issue.Generation != payload.Generation {
			return err
		}
		if stored, err = r.records.Plan(ctx, tx, issue.Key, issue.Generation); err != nil {
			return err
		}
		task, ok := stored.TaskOf(payload.Task)
		if !ok {
			return nil
		}
		starts, err := r.records.RunStarts(ctx, tx, task.ID, record.TaskPlace{Kind: record.PlaceStep, Position: payload.Position})
		if err != nil {
			return err
		}
		if runs, err = r.records.AllRuns(ctx, tx, issue.Key); err != nil {
			return err
		}
		rows, err := r.records.Phases(ctx, tx, issue.Key)
		if err != nil {
			return err
		}
		heads, ready, fence = record.AuthorshipSnapshot(stored, rows, runs, starts, payload.Task, payload.Position, payload.Attempt, payload.Candidate)
		return nil
	}); err != nil {
		return fmt.Errorf("read the authorship snapshot of task %s of %s: %w", payload.Task, row.Issue, err)
	}
	attempt := row.Attempts + 1
	attributes := []any{"row", row.ID, "issue", row.Issue, "task", payload.Task, "position", payload.Position,
		"candidate", payload.Candidate, "attempt", attempt}
	current := ready && fence == payload.Fence
	result := record.AuthorshipResult{Verdict: record.AuthorshipUndecidable, Reason: "the store no longer matches the queued authorship read"}
	var defaultCommit string
	var failed error
	if current {
		var reads []record.AuthorshipRead
		if result, reads = record.ScreenAuthorship(stored, payload.Task, payload.Position, payload.Candidate, runs, heads); result.Verdict == record.AuthorshipReadNeeded {
			var answers []record.AuthorshipAnswer
			defaultCommit, answers, failed = r.compareAuthorship(ctx, *issue, reads)
			if failed != nil && attempt < authorshipReadAttempts {
				r.log.Warn("outbox authorship read: a read of GitHub failed; it reads again", append(attributes, "attempts", authorshipReadAttempts, "error", failed)...)
				return fmt.Errorf("the authorship read of task %s of %s reads GitHub again after attempt %d of %d failed: %w",
					payload.Task, row.Issue, attempt, authorshipReadAttempts, failed)
			}
			result = record.DecideAuthorship(reads, answers)
		}
	}
	fact := intake.StepAuthorRead{Issue: row.Issue, Generation: payload.Generation, Task: payload.Task, Position: payload.Position,
		Attempt: payload.Attempt, Candidate: payload.Candidate, Fence: payload.Fence, Verdict: result.Verdict, Reason: result.Reason,
		DefaultCommit: defaultCommit}
	applied, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("step-author:%s:%d", row.Issue, row.ID), fact, r.handlers...)
	if err != nil {
		return fmt.Errorf("apply the authorship read of task %s of %s: %w", payload.Task, row.Issue, err)
	}
	if applied.Refusal != nil {
		return fmt.Errorf("the authorship read of task %s of %s was refused: %s", payload.Task, row.Issue, applied.Refusal.Message)
	}
	attributes = append(attributes, "verdict", result.Verdict, "reason", result.Reason, "default_commit", defaultCommit)
	switch {
	case !current:
		r.log.Info("outbox authorship read: the store moved past the queued read, which is applied for the workflow to send its start through the gate again",
			append(attributes, "ready", ready, "fence", fence, "row_fence", payload.Fence)...)
	case failed != nil:
		r.log.Error("outbox authorship read: the read of the last attempt failed, so it is applied undecidable and a fresh agent starts",
			append(attributes, "attempts", authorshipReadAttempts, "error", failed)...)
	default:
		r.log.Info("outbox authorship read applied", attributes...)
	}
	return nil
}

// compareAuthorship makes reads, record.ScreenAuthorship's, on GitHub for issue within
// branchRowTimeout, with the implement App's client of the repository GitHub serves the issue's
// under now (branchClient): first the head of the issue's default branch, read once, the one
// immutable commit every read from record.AuthorshipDefaultBase compares from, the empty start of a
// task's first implementation run included, and then each comparison's every page
// (githubrest.Client.CompareCommits), in order. It answers that commit, one answer for each read,
// and the first failure, the token's mint and the default branch's read among them: the read that
// failed and every read after it, which it does not make, answer that failure
// (record.AuthorshipAnswer.Err), so no read is answered with a list GitHub did not give.
func (r *outbox) compareAuthorship(ctx context.Context, issue record.Issue, reads []record.AuthorshipRead) (string, []record.AuthorshipAnswer, error) {
	ctx, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	answers := make([]record.AuthorshipAnswer, len(reads))
	failed := func(from int, err error) error {
		for i := from; i < len(answers); i++ {
			answers[i].Err = err
		}
		return err
	}
	github, repo, err := r.branchClient(ctx, issue)
	if err != nil {
		return "", answers, failed(0, err)
	}
	defaultCommit, err := ghbranch.Head(ctx, github, repo, issue.DefaultBranch)
	if err != nil {
		return "", answers, failed(0, fmt.Errorf("read the head of the default branch of %s: %w", repo, err))
	}
	for i, read := range reads {
		base := read.Base
		if base == record.AuthorshipDefaultBase {
			base = defaultCommit
		}
		comparison, err := github.CompareCommits(ctx, base, read.Head)
		if err != nil {
			return defaultCommit, answers, failed(i, fmt.Errorf("compare %s with %s on %s: %w", read.Head, base, repo, err))
		}
		commits := make([]string, 0, len(comparison.Commits))
		for _, commit := range comparison.Commits {
			commits = append(commits, commit.SHA)
		}
		answers[i] = record.AuthorshipAnswer{Commits: commits, AheadBy: comparison.AheadBy}
	}
	return defaultCommit, answers, nil
}
