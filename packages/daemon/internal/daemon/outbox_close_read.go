package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// closeRead reads Dispatch's states of the row's issue's checks for the judge of its close
// (record.CloseRead) and carries them back as one intake.CloseChecksRead fact of the issue, which
// the workflow stores as the issue's newest read and judges the close on. It never runs inside a
// fact's transaction, as the merge-queue read does not.
//
// It first completes any incomplete recorded merge from GitHub, including older task merges,
// then reads the record again. The metadata calls are not part of the checks read's time.
//
// The read's time is the moment the row begins its first Dispatch call, so a read in flight across
// an entry into verifying is not taken as one after it. Its generation comes from the last issue
// snapshot read before readAt, after any merge metadata completion, not from the queued payload.
// A waiting row may predate a next change; a generation change after that snapshot never relabels
// the read. The read is:
//   - the issue's results (dispatch.Client.IssueResults);
//   - the results at each actual merge's final head where an unscoped before_merge check's
//     subjects lack that head (IssueResultsAt, ReadAtMergeHead). One merge's pass does not
//     replace another merge's proof;
//   - the issue's children (IssueChildren), which the close reads beside its record;
//   - the Verification document's newest approved version and its latest version, each version's
//     blocks as Dispatch reads them from its own text (Approval, ApprovedVersionBefore and
//     PlanDocument), so the close can tell a check removed or reworded since the approval;
//   - GitHub's directed comparison of each check's recorded repository merge with its selected
//     different after_merge basis, binding positive ancestry to this read.
//
// A failed Dispatch read or GitHub comparison carries the fact with the failure and no answer,
// so the record says the read failed, and fails the row, so the outbox reads again on its backoff,
// which doubles from a second to an hour (retryDelay, workflow.ReadAgainMost): an event that
// changes what the close waits for makes the row due at once (workflow's askCloseReadAt). A read
// that failed after Dispatch's results answered carries the Verification document they named, by
// which a version or an approval of that document is such an event while the reads fail.
// The failure is kept as the daemon stores a far side's error text (storetext.FarSideError): an
// upstream error page is cut to its start, since the record, the close's wait and its notices all
// carry it.
//
// A read nothing will use is not made (workflow.ChecksReadUsed): one of an issue that neither a
// judge nor an open production check's next look reads. The row finishes before any call, of
// GitHub or of Dispatch, and after a failed read whose fact committed the same question is asked
// again, so the row a runner held when its issue left the workflow ends with the attempt that was
// in flight rather than retrying.
//
// A read that answers makes due now each failing read of the project whose run of failures began
// after the previous read that answered (closeReadStreaks): a read whose route recovered then reads
// again at once rather than at the end of its hour's backoff, while a read that kept failing as
// others answered, as one issue's route can, keeps its hour. A read that fails after another read
// of the project answered during its attempt retries on the short backoff where that answer would
// have made it due (answeredMeanwhile, closeReadStreaks.failedSoon): its sweep could not move a row
// whose attempt was in flight.
//
// It logs its start, with the row, the issue and the attempt, and its end, by its outcome: no
// Dispatch client, a record it could not read, no record (the row finishes), a read nothing uses
// (unused; the row finishes), a fact that committed, or a fact whose apply failed. A committed
// fact's line says whether the read answered or failed and what the apply answered (refusal,
// duplicate, unspent); that the fact committed says neither that the workflow kept the read nor
// what it judged, which the workflow logs itself.
func (r *outbox) closeRead(ctx context.Context, row record.OutboxRow) error {
	const ended = "outbox close read ended"
	log := r.log.With("row", row.ID, "issue", row.Issue)
	began := r.now()
	log.Info("outbox close read starts", "attempt", row.Attempts+1)
	if r.dispatch == nil {
		err := errors.New("close read executor has no Dispatch client")
		log.Info(ended, "outcome", "no_client", "error", err)
		return err
	}
	issue, used, err := r.checksReadUsed(ctx, row.Issue)
	if err == nil && issue != nil && !used {
		r.closeReads.ended(row.ID)
		log.Info(ended, "outcome", "unused", "phase", issue.Phase, "status", issue.Status, "change", issue.NextChange, "open_checks", 0)
		return nil
	}
	var earlier []record.Merge
	if err == nil && issue != nil && issue.Merge.Merged() {
		earlier, err = r.recordedEarlierTaskMerges(ctx, *issue)
		if err == nil {
			recovered := !issue.Merge.Complete() && r.completeSnapshotFromGitHub(ctx, row, *issue, issue.Merge, false)
			for _, merge := range earlier {
				if !merge.Complete() && r.completeSnapshotFromGitHub(ctx, row, *issue, merge, true) {
					recovered = true
				}
			}
			if recovered {
				issue, err = r.recordedIssue(ctx, row.Issue)
				if err == nil && issue != nil {
					earlier, err = r.recordedEarlierTaskMerges(ctx, *issue)
				}
			}
		}
	}
	if err != nil {
		err = fmt.Errorf("read the record of %s for the read of its checks: %w", row.Issue, err)
		log.Info(ended, "outcome", "record_failed", "error", storetext.FarSideError(err.Error()))
		return err
	}
	if issue == nil {
		view, err := r.completedSubWorkflowView(ctx, row.Issue)
		if err != nil {
			return err
		}
		if view != nil {
			return r.readSubWorkflowViewChecks(ctx, row, *view)
		}
		r.closeReads.ended(row.ID)
		log.Warn("outbox close read found no record of its issue; the row finishes", "outcome", "no_record")
		return nil
	}
	generation := issue.Generation
	readAt := r.now().UTC()
	answer, readErr := r.readCloseChecks(ctx, *issue, earlier)
	fact := intake.CloseChecksRead{Issue: row.Issue, Generation: generation, ReadAt: readAt}
	if readErr != nil {
		fact.Failure = storetext.FarSideError(readErr.Error())
		fact.VerificationArtifactID = answer.Results.VerificationArtifactID
	} else {
		fact.Answer = &answer
	}
	result, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("close-read:%s:%d:%d", row.Issue, row.ID, row.Attempts+1), fact, r.handlers...)
	if err != nil {
		err = fmt.Errorf("apply the read of the checks of %s: %w", row.Issue, err)
		log.Info(ended, "outcome", "apply_failed", "generation", generation, "read_at", readAt,
			"answered", readErr == nil, "failure", fact.Failure, "error", storetext.FarSideError(err.Error()))
		if readErr != nil {
			r.closeReads.failed(row, r.now())
		}
		return errors.Join(readErr, err)
	}
	refusal := ""
	if result.Refusal != nil {
		refusal = result.Refusal.Code
	}
	log.Info(ended, "outcome", "fact_committed", "generation", generation, "read_at", readAt,
		"answered", readErr == nil, "failure", fact.Failure, "refusal", refusal, "duplicate", result.Duplicate, "unspent", result.Unspent)
	if readErr == nil {
		r.makeFailedReadsDue(ctx, row)
		return nil
	}
	if left, used, err := r.checksReadUsed(ctx, row.Issue); err == nil && left != nil && !used {
		r.closeReads.ended(row.ID)
		log.Info("outbox close read finishes after its failed read: nothing reads its issue's checks now", "phase", left.Phase, "status", left.Status)
		return nil
	}
	if r.closeReads.failedSoon(row, began, r.now()) {
		log.Info("outbox close read failed after another read of the project answered; it retries on the short backoff", "attempt", row.Attempts+1)
		return answeredMeanwhile{readErr}
	}
	return readErr
}

func (r *outbox) completedSubWorkflowView(ctx context.Context, child string) (*record.SubWorkflow, error) {
	return store.ReadOnly(ctx, r.pool, "read the completed task of the view", func(ctx context.Context, tx pgx.Tx) (*record.SubWorkflow, error) {
		binding, found, err := r.records.SubWorkflowOf(ctx, tx, child)
		if err != nil || !found || !binding.View {
			return nil, err
		}
		stored, err := r.records.Plan(ctx, tx, binding.Issue, binding.Generation)
		if err != nil {
			return nil, err
		}
		task, found := stored.TaskOf(binding.Task)
		if !found || task.State != record.TaskDone {
			return nil, nil
		}
		return &binding, nil
	})
}

func (r *outbox) readSubWorkflowViewChecks(ctx context.Context, row record.OutboxRow, binding record.SubWorkflow) error {
	at := r.now().UTC()
	view, err := r.dispatch.IssueRow(ctx, binding.Child)
	if err != nil || !view.SubWorkflowView {
		return err
	}
	results, err := r.dispatch.IssueResults(ctx, binding.Child)
	if err != nil {
		return err
	}
	answer := record.CheckReadAnswer{Results: results}
	if results.VerificationArtifactID != "" {
		approval, err := r.readCheckApproval(ctx, binding.Child, results.VerificationArtifactID)
		if err != nil {
			return err
		}
		answer.Approval = &approval
	}
	_, err = intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("close-read:%s:%d:%d", row.Issue, row.ID, row.Attempts+1),
		intake.CloseChecksRead{Issue: binding.Child, Generation: binding.Generation, ReadAt: at, ViewStatus: view.Status, Answer: &answer}, r.handlers...)
	return err
}

func (r *outbox) closeSubWorkflowView(ctx context.Context, view dispatch.Issue, write record.StatusWrite) error {
	if write.Status != record.DoneStatus || view.Status == record.DoneStatus || view.Status != write.ObservedStatus ||
		view.Status == "backlog" || view.Status == "icebox" {
		return nil
	}
	binding, err := r.completedSubWorkflowView(ctx, view.Key)
	if err != nil || binding == nil {
		return err
	}
	_, err = r.dispatch.SetStatusAt(ctx, view, record.DoneStatus)
	return err
}

// answeredMeanwhile is the error of a close read that failed after another read of the project
// answered during its attempt, where that answer would have made it due (closeReadStreaks.failedSoon):
// the outbox retries it on the short backoff (fault.Backoff) rather than its climb to the hour
// (retry).
type answeredMeanwhile struct{ error }

func (e answeredMeanwhile) Unwrap() error { return e.error }

// checksReadUsed is key's record and whether anything will read a read of its checks
// (workflow.ChecksReadUsed), in one read-only transaction; a nil record answers false.
func (r *outbox) checksReadUsed(ctx context.Context, key string) (*record.Issue, bool, error) {
	var issue *record.Issue
	var used bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if issue, err = r.records.Issue(ctx, tx, key); err != nil || issue == nil {
			return err
		}
		used, err = workflow.ChecksReadUsed(ctx, r.records, tx, *issue)
		return err
	}); err != nil {
		return nil, false, fmt.Errorf("read whether anything reads the checks of %s: %w", key, err)
	}
	return issue, used, nil
}

// closeReadStreaks is what the outbox keeps in memory of its project's close reads for the sweep
// that follows a read that answers (makeFailedReadsDue): when the last read that answered did; for
// each row whose read is failing, when its current run of failures began; and, for each row a sweep
// chose, when that sweep's answer came. Each time is the outbox's clock as it answered, never
// rounded or moved to UTC, so a step of the wall clock cannot hide a row from the sweep while the
// clock keeps Go's monotonic reading. A restart forgets them, and the boot's own asks make each
// judged read due (workflow's resume).
type closeReadStreaks struct {
	mu         sync.Mutex
	answeredAt time.Time
	failing    map[int64]closeReadStreak
	chosen     map[int64]time.Time
}

type closeReadStreak struct {
	issue string
	since time.Time
}

// failed notes that row's read failed at now, and the row retries. A run of failures begins at its
// first failure: a later one moves nothing, so a row that keeps failing as other reads answer is
// never taken for one that began failing since.
func (s *closeReadStreaks) failed(row record.OutboxRow, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail(row, now)
}

// failedSoon is failed, and answers whether the row retries on the short backoff: whether a read
// of the project answered after began, the start of this attempt, where that answer would have
// made the row due. That is an answer whose sweep chose the row, which it could not move with its
// attempt in flight, or any answer where this failure is the first of the row the outbox
// remembers. A row whose run of failures began before the answer before such an answer kept
// failing while reads answered, and a row whose attempt began after the answer that chose it failed
// on a route that still fails: each keeps its climb to the hour.
func (s *closeReadStreaks) failedSoon(row record.OutboxRow, began, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	chosenAt, chosen := s.chosen[row.ID]
	delete(s.chosen, row.ID)
	_, held := s.failing[row.ID]
	s.fail(row, now)
	return chosen && chosenAt.After(began) || !held && s.answeredAt.After(began)
}

// fail notes row's failure at now under s.mu (failed).
func (s *closeReadStreaks) fail(row record.OutboxRow, now time.Time) {
	if _, held := s.failing[row.ID]; held {
		return
	}
	if s.failing == nil {
		s.failing = map[int64]closeReadStreak{}
	}
	s.failing[row.ID] = closeReadStreak{issue: row.Issue, since: now}
}

// ended forgets the row of id, which finished without a read that answered.
func (s *closeReadStreaks) ended(id int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.failing, id)
	delete(s.chosen, id)
}

// answered notes that the read of row id answered at now, forgets that row, and answers each
// failing row whose run of failures began after the previous read that answered, noting it as
// chosen at now (failedSoon) before any write of the sweep, so a failure that lands before the
// sweep's update commits finds it. Those rows stay noted as failing: forgetting them would begin a
// new run at their next failure, after this answer, and the next answer would sweep them again, so
// a row that never recovers would read again at every answer of another row.
func (s *closeReadStreaks) answered(id int64, now time.Time) map[int64]closeReadStreak {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.failing, id)
	delete(s.chosen, id)
	var due map[int64]closeReadStreak
	for failing, streak := range s.failing {
		if streak.since.After(s.answeredAt) {
			if due == nil {
				due = map[int64]closeReadStreak{}
			}
			due[failing] = streak
			if s.chosen == nil {
				s.chosen = map[int64]time.Time{}
			}
			s.chosen[failing] = now
		}
	}
	s.answeredAt = now
	return due
}

// makeFailedReadsDue makes due now, in one transaction, each close read row that began failing
// after the previous read of the project that answered (closeReadStreaks.answered), now that row's
// read answered: the route those rows failed on answers again. A row the leave dropped or a person
// deleted since moves nothing (record.Store.ExpediteOutbox), nor does a row whose attempt is in
// flight, whose failure then retries soon (closeReadStreaks.failedSoon). A failure to make them due
// is logged and fails nothing: each such row still reads at its own retry, or soon where its
// attempt was in flight.
func (r *outbox) makeFailedReadsDue(ctx context.Context, row record.OutboxRow) {
	now := r.now()
	due := r.closeReads.answered(row.ID, now)
	if len(due) == 0 {
		return
	}
	var moved []int64
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		moved = moved[:0]
		for id, streak := range due {
			expedited, err := r.records.ExpediteOutbox(ctx, tx, record.OutboxRow{ID: id, Kind: record.OutboxKindCloseRead, Issue: streak.issue}, now)
			if err != nil {
				return err
			}
			if expedited {
				moved = append(moved, id)
			}
		}
		return nil
	}); err != nil {
		r.log.Warn("outbox close read answered, and the reads that began failing since the previous answer could not be made due; each reads at its own retry",
			"row", row.ID, "issue", row.Issue, "error", err)
		return
	}
	for _, id := range moved {
		r.log.Info("outbox close read answered; a read that began failing since the previous answer is made due",
			"row", id, "issue", due[id].issue, "answered_row", row.ID, "failing_since", due[id].since)
	}
}

func (r *outbox) recordedEarlierTaskMerges(ctx context.Context, issue record.Issue) ([]record.Merge, error) {
	var earlier []record.Merge
	var renames ghrepo.Renames
	if r.repositories != nil {
		renames = r.repositories.renames
	}
	err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) (err error) {
		earlier, err = record.EarlierTaskMergesOfRun(ctx, r.records, tx, issue, renames)
		return err
	})
	return earlier, err
}

// completeSnapshotFromGitHub reads the metadata of a merge already recorded for the run.
// The fact fills only missing fields; an earlier task merge does not replace the issue's
// newest snapshot. A failed GitHub read leaves the missing evidence for the next close read.
func (r *outbox) completeSnapshotFromGitHub(ctx context.Context, row record.OutboxRow, issue record.Issue, merge record.Merge, earlierTask bool) bool {
	number := merge.Number
	pull, repo, err := r.snapshotPullRequestOnGitHub(ctx, issue, merge)
	if err != nil {
		r.log.Warn("outbox close read could not read the pull request of an incomplete merge snapshot from GitHub; the checks are read without it",
			"row", row.ID, "issue", row.Issue, "pullRequest", number, "error", err)
		return false
	}
	fact := intake.MergeSnapshotRead{Issue: row.Issue, Generation: issue.Generation, Merged: pull.Merged, Branch: pull.Head.Ref, EarlierTask: earlierTask,
		Merge: record.Merge{Number: number, Head: pull.Head.SHA, SHA: pull.MergeCommitSHA, Base: pull.Base.Ref, Repo: repo.String(),
			MergedAt: pull.MergedAt.UTC()}}
	id := fmt.Sprintf("merge-snapshot-read:%s:%d:%d:%s:%d", row.Issue, row.ID, row.Attempts+1, merge.Repo, number)
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", id, fact, r.handlers...); err != nil {
		r.log.Warn("outbox close read could not apply GitHub's answer for the pull request of an incomplete merge snapshot; the checks are read without it",
			"row", row.ID, "issue", row.Issue, "pullRequest", number, "error", err)
		return false
	}
	return true
}

// snapshotPullRequestOnGitHub reads the named merge in its recorded repository. Old issue
// snapshots that omit the repository refer to the issue's own pull request.
func (r *outbox) snapshotPullRequestOnGitHub(ctx context.Context, issue record.Issue, merge record.Merge) (githubPullRequest, ghrepo.Repository, error) {
	if merge.Repo == "" {
		return r.pullRequestOnGitHub(ctx, issue, merge.Number)
	}
	recorded, err := ghrepo.Parse("the repository of "+issue.Key+"'s merge snapshot", merge.Repo)
	if err != nil {
		return githubPullRequest{}, ghrepo.Repository{}, err
	}
	return r.pullRequestOnGitHubIn(ctx, recorded, merge.Number)
}

// readCloseChecks reads Dispatch and directed ancestry for the captured run's merges.
// A failed supplemental read still carries the document the ordinary results named.
func (r *outbox) readCloseChecks(ctx context.Context, issue record.Issue, earlier []record.Merge) (record.CheckReadAnswer, error) {
	results, err := r.dispatch.IssueResults(ctx, issue.Key)
	if err != nil {
		return record.CheckReadAnswer{}, fmt.Errorf("read the results of %s: %w", issue.Key, err)
	}
	answer := record.CheckReadAnswer{Results: results}
	facts := record.CloseFacts{Repo: issue.Repo, Merge: issue.Merge}
	if r.repositories != nil {
		facts.Renames = r.repositories.renames
	}
	if needsReadAtHead(results, facts, issue.Merge) {
		atHead, err := r.dispatch.IssueResultsAt(ctx, issue.Key, issue.Merge.Head)
		if err != nil {
			return record.CheckReadAnswer{Results: results}, fmt.Errorf("read the results of %s at its merge head %s: %w", issue.Key, issue.Merge.Head, err)
		}
		answer.AtMergeHead = &atHead
	}
	for _, merge := range earlier {
		head := strings.ToLower(merge.Head)
		if _, read := answer.AtEarlierMergeHeads[head]; read || !needsReadAtHead(results, facts, merge) {
			continue
		}
		var atHead dispatch.IssueResults
		if answer.AtMergeHead != nil && strings.EqualFold(merge.Head, issue.Merge.Head) {
			atHead = *answer.AtMergeHead
		} else {
			atHead, err = r.dispatch.IssueResultsAt(ctx, issue.Key, merge.Head)
			if err != nil {
				return record.CheckReadAnswer{Results: results}, fmt.Errorf("read the results of %s at its merge head %s: %w", issue.Key, merge.Head, err)
			}
		}
		if answer.AtEarlierMergeHeads == nil {
			answer.AtEarlierMergeHeads = make(map[string]dispatch.IssueResults)
		}
		answer.AtEarlierMergeHeads[head] = atHead
	}
	children, err := r.dispatch.IssueChildren(ctx, issue.Key)
	if err != nil {
		return record.CheckReadAnswer{Results: results}, fmt.Errorf("read the children of %s: %w", issue.Key, err)
	}
	answer.Children = children
	if results.VerificationArtifactID != "" {
		approval, err := r.readCheckApproval(ctx, issue.Key, results.VerificationArtifactID)
		if err != nil {
			return record.CheckReadAnswer{Results: results}, fmt.Errorf("read the approval of %s's Verification document: %w", issue.Key, err)
		}
		answer.Approval = &approval
	}
	ancestry, err := r.readMergeAncestry(ctx, issue, results)
	if err != nil {
		return record.CheckReadAnswer{Results: results}, err
	}
	answer.MergeAncestry = ancestry
	return answer, nil
}

// readMergeAncestry compares only each check's first selected after_merge basis.
// Identical comparisons share one answer within this read, with no retained cache.
func (r *outbox) readMergeAncestry(ctx context.Context, issue record.Issue, results dispatch.IssueResults) ([]record.MergeAncestry, error) {
	var renames ghrepo.Renames
	if r.repositories != nil {
		renames = r.repositories.renames
	}
	facts := record.CloseFacts{Repo: issue.Repo, Merge: issue.Merge, Renames: renames}
	for _, check := range results.Checks {
		if check.When != dispatch.CheckAfterMerge || strings.TrimSpace(check.CIRepo) == "" {
			continue
		}
		if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			facts, err = record.CloseCheckFacts(ctx, r.records, tx, issue, renames, results.Checks)
			return err
		}); err != nil {
			return nil, err
		}
		break
	}
	var ancestry []record.MergeAncestry
	var compared map[[3]string]struct{}
	var clients map[string]githubrest.Client
	reading := ctx
	for _, check := range results.Checks {
		basis, exact := facts.AfterMergeBasis(check, nil)
		if exact || basis.MergeCommit == "" {
			continue
		}
		merge, known := facts.CheckMerge(check)
		if !known {
			continue
		}
		key := [3]string{strings.ToLower(merge.Repo), strings.ToLower(merge.SHA), strings.ToLower(basis.MergeCommit)}
		if _, seen := compared[key]; seen {
			continue
		}
		if compared == nil {
			if r.tokens == nil {
				return nil, errors.New("the outbox has no GitHub App token manager")
			}
			var cancel context.CancelFunc
			reading, cancel = context.WithTimeout(ctx, branchRowTimeout)
			defer cancel()
			compared = make(map[[3]string]struct{})
			clients = make(map[string]githubrest.Client)
		}
		recorded, err := ghrepo.Parse("the check's merge repository", merge.Repo)
		if err != nil {
			return nil, err
		}
		repository := r.repositories.serving(recorded)
		github, held := clients[key[0]]
		if !held {
			github, err = implementClient(reading, r.tokens, r.githubAPI, repository)
			if err != nil {
				return nil, fmt.Errorf("mint the implement App token for %s: %w", repository.Owner(), err)
			}
			clients[key[0]] = github
		}
		holds, err := ghbranch.Holds(reading, github, repository, basis.MergeCommit, merge.SHA)
		if err != nil {
			return nil, err
		}
		compared[key] = struct{}{}
		if holds {
			ancestry = append(ancestry, record.MergeAncestry{Repo: merge.Repo, Base: merge.Base,
				RecordedMerge: merge.SHA, BasisMerge: basis.MergeCommit})
		}
	}
	return ancestry, nil
}

// needsReadAtHead says whether a check of results has subjects and is one the close judges by its
// state at the recorded merge's final head (record.CloseFacts.ReadAtMergeHead), so that the state
// at that head is read with ?at=.
func needsReadAtHead(results dispatch.IssueResults, facts record.CloseFacts, merge record.Merge) bool {
	for _, check := range results.Checks {
		if len(check.PassStands.Subjects) > 0 && facts.ReadAtMergeHead(check, merge) {
			return true
		}
	}
	return false
}

// readCheckApproval reads the Verification document artifactID of issue: its newest version a
// person approved and its latest version, with the blocks of each: Version 0 and no approved blocks
// where no person approved a version. Each approval Dispatch does not record as a person's, which
// the read passed over, is logged right after the read (intake.NotAPersonsApprovalLine), with read
// `close_checks`.
func (r *outbox) readCheckApproval(ctx context.Context, issue, artifactID string) (record.CheckApproval, error) {
	approval, err := r.dispatch.Approval(ctx, artifactID)
	if err != nil {
		return record.CheckApproval{}, err
	}
	if approval.LatestVersion < 1 {
		return record.CheckApproval{}, fmt.Errorf("Dispatch names no latest version of %s", artifactID)
	}
	approved, passed, err := r.dispatch.ApprovedVersionBefore(ctx, artifactID, approval.LatestVersion+1)
	for _, review := range passed {
		intake.LogRefusedReview(r.log, issue, artifactID, review, "read", "close_checks")
	}
	if err != nil {
		return record.CheckApproval{}, err
	}
	current, err := r.dispatch.PlanDocument(ctx, artifactID, approval.LatestVersion)
	if err != nil {
		return record.CheckApproval{}, fmt.Errorf("read version %d: %w", approval.LatestVersion, err)
	}
	read := record.CheckApproval{Version: approved, Current: current.Blocks}
	if approved > 0 {
		earlier, err := r.dispatch.PlanDocument(ctx, artifactID, approved)
		if err != nil {
			return record.CheckApproval{}, fmt.Errorf("read the approved version %d: %w", approved, err)
		}
		read.Approved = earlier.Blocks
	}
	return read, nil
}
