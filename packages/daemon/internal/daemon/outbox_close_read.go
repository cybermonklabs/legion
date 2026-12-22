package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/claim"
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
// The read's time precedes its first evidence read, including the stored task and merge heads.
// Its generation comes from the issue snapshot, not from the queued payload. A read in flight
// across an entry into verifying cannot count as starting after the entry.
// The read is:
//   - the issue's results (dispatch.Client.IssueResults);
//   - the results at each actual merge's final head where an unscoped before_merge check's
//     subjects lack that head (IssueResultsAt, ReadAtMergeHead). One merge's pass does not
//     replace another merge's proof;
//   - the issue's children (IssueChildren), which the close reads beside its record;
//   - the Verification document's newest approved version and its latest version, each version's
//     blocks as Dispatch reads them from its own text (Approval, ApprovedVersionBefore and
//     VersionBlocks), so the close can tell a check removed or reworded since the approval;
//   - GitHub's directed comparison of each check's recorded repository merge with its selected
//     different after_merge basis, binding positive ancestry to this read;
//   - GitHub's comparison of each passed head of a task of the issue's plan in force with the head
//     of each merge of the issue's set and of each earlier task merge of the run, naming each
//     passed head no merged head holds (readUnmergedHeads), which the close never closes over.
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
// A read nothing will use is not made (workflow.ChecksReadUsed). The row finishes before any
// call to GitHub or Dispatch. After a failed read whose fact committed, the same question is asked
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
		r.closeReads.ended(row.ID)
		log.Warn("outbox close read found no record of its issue; the row finishes", "outcome", "no_record")
		return nil
	}
	generation := issue.Generation
	readAt := r.closeReadStartedAt()
	heads, err := r.closeHeadsOf(ctx, *issue, earlier)
	if err != nil {
		err = fmt.Errorf("read the passed heads and merges of %s for the read of its checks: %w", row.Issue, err)
		log.Info(ended, "outcome", "record_failed", "error", storetext.FarSideError(err.Error()))
		return err
	}
	answer, readErr := r.readCloseChecks(ctx, *issue, earlier, heads)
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

func (r *outbox) closeReadStartedAt() time.Time {
	if r.closeReadClock != nil {
		return r.closeReadClock().UTC()
	}
	return r.now().UTC()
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

type closeHeads struct {
	candidates  []record.UnmergedHead
	carried     []record.UnmergedHead
	mergedHeads []string
}

// closeHeadsOf reads the passed heads the close compares and the merged heads that may hold them:
// the issue's newest merge, each merged pull request of its set, and each earlier task merge of
// the run (earlier), since a run of several merges holds a task's head in that task's own merge.
func (r *outbox) closeHeadsOf(ctx context.Context, issue record.Issue, earlier []record.Merge) (closeHeads, error) {
	var heads closeHeads
	err := store.TransactWith(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		heads = closeHeads{}
		issues := []string{issue.Key}
		plans, err := r.records.PlansOf(ctx, tx, issues)
		if err != nil {
			return err
		}
		if plan := plans[issue.Key]; plan != nil && plan.Version.Generation == issue.Generation && len(plan.Tasks) > 0 {
			phases, err := r.records.Phases(ctx, tx, issue.Key)
			if err != nil {
				return err
			}
			pulls, err := r.records.TaskPullRequestRows(ctx, tx, issue.Key)
			if err != nil {
				return err
			}
			completions := firstImplementerCompletions(phases)
			// The plan comes in the database's collation and the rows in byte order, so they join by
			// task id. The store puts each task's own pull request first among its rows.
			own := make(map[string]*record.PullRequest, len(pulls))
			for at := range pulls {
				if _, seen := own[pulls[at].Task]; !seen {
					own[pulls[at].Task] = &pulls[at]
				}
			}
			for _, task := range plan.Tasks {
				if task.PassedHead != "" {
					heads.candidates = append(heads.candidates, record.UnmergedHead{Task: task.Task, Head: task.PassedHead})
				}
				pr := own[task.Task]
				if pr == nil || !record.IssueMerged(pr) {
					continue
				}
				held := completions[task.Task]
				if held == pr.HeadSHA {
					continue
				}
				if held != "" && held != task.PassedHead {
					heads.candidates = append(heads.candidates, record.UnmergedHead{Task: task.Task, Head: held})
				}
			}
		}
		carried, err := r.records.CarriedUnmergedHeads(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return err
		}
		heads.candidates = append(heads.candidates, carried...)
		heads.carried = carried
		sets, err := r.records.PullRequestSetsOf(ctx, tx, issues)
		if err != nil {
			return err
		}
		keepHead := func(merge record.Merge) {
			head := cmp.Or(merge.Head, merge.SHA)
			if head != "" && merge.Merged() && r.sameRepository(merge.Repo, issue.Repo) && !slices.Contains(heads.mergedHeads, head) {
				heads.mergedHeads = append(heads.mergedHeads, head)
			}
		}
		keepHead(issue.Merge)
		for _, merge := range earlier {
			keepHead(merge)
		}
		pulls := sets[issue.Key]
		for i := range pulls {
			if record.IssueMerged(&pulls[i]) {
				keepHead(pulls[i].MergeSnapshot())
			}
		}
		return nil
	})
	return heads, err
}

// firstImplementerCompletions retains the first implementer's handoff for each task, even if it
// has no commit, matching the order in which Phases returns the rows.
func firstImplementerCompletions(phases []record.PhaseRow) map[string]string {
	var commits map[string]string
	for _, row := range phases {
		if row.Role == claim.RoleImplementer && row.StepPlace > 0 {
			if _, seen := commits[row.StepTask]; !seen {
				if commits == nil {
					commits = make(map[string]string)
				}
				commits[row.StepTask] = row.HandoffCommit
			}
		}
	}
	return commits
}

// sameRepository says whether recorded names repository, the issue's own, under the name each is
// served by now (repositories.serving), compared without case. A merge snapshot that names no
// repository is of the issue's own, as a release before wrote one.
func (r *outbox) sameRepository(recorded, repository string) bool {
	if recorded == "" {
		return true
	}
	one, err := ghrepo.Parse("the merge's repository", recorded)
	if err != nil {
		return false
	}
	other, err := ghrepo.Parse("the issue's repository", repository)
	if err != nil {
		return false
	}
	return strings.EqualFold(r.repositories.serving(one).String(), r.repositories.serving(other).String())
}

// readCloseChecks reads Dispatch and directed ancestry for the captured run's merges, and GitHub's
// comparison of the passed heads with the merged heads (readUnmergedHeads).
// A failed supplemental read still carries the document the ordinary results named.
func (r *outbox) readCloseChecks(ctx context.Context, issue record.Issue, earlier []record.Merge, heads closeHeads) (record.CheckReadAnswer, error) {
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
	if answer.Unmerged, answer.HeldCarriedHeads, err = r.readUnmergedHeads(ctx, issue, heads); err != nil {
		return record.CheckReadAnswer{Results: results}, err
	}
	return answer, nil
}

// The pull request's final head holds its commits even when the base records only a squash commit.
func (r *outbox) readUnmergedHeads(ctx context.Context, issue record.Issue, heads closeHeads) (unmerged []record.UnmergedHead, heldCarried []string, err error) {
	judged := make(map[string]bool, len(heads.candidates))
	var github githubrest.Client
	var repository ghrepo.Repository
	var reading context.Context
	for _, candidate := range heads.candidates {
		if _, seen := judged[candidate.Head]; seen {
			continue
		}
		if len(heads.mergedHeads) > 0 && !commitid.Valid(candidate.Head) {
			return nil, nil, fmt.Errorf("compare the passed head of task %q of %s: the recorded head is not a GitHub commit ID", candidate.Task, issue.Key)
		}
		held := slices.Contains(heads.mergedHeads, candidate.Head)
		if !held && len(heads.mergedHeads) > 0 {
			if reading == nil {
				if r.tokens == nil {
					return nil, nil, errors.New("the outbox has no GitHub App token manager")
				}
				recorded, err := ghrepo.Parse("the repository of "+issue.Key, issue.Repo)
				if err != nil {
					return nil, nil, err
				}
				repository = r.repositories.serving(recorded)
				var cancel context.CancelFunc
				reading, cancel = context.WithTimeout(ctx, branchRowTimeout)
				defer cancel()
				if github, err = implementClient(reading, r.tokens, r.githubAPI, repository); err != nil {
					return nil, nil, err
				}
			}
			for _, merged := range heads.mergedHeads {
				if !commitid.Valid(merged) {
					return nil, nil, fmt.Errorf("compare the merged head of %s: the recorded head is not a GitHub commit ID", issue.Key)
				}
				if held, err = ghbranch.Holds(reading, github, repository, merged, candidate.Head); err != nil {
					return nil, nil, err
				}
				if held {
					break
				}
			}
		}
		judged[candidate.Head] = held
		if !held {
			unmerged = append(unmerged, candidate)
		}
	}
	for _, carried := range heads.carried {
		if judged[carried.Head] {
			heldCarried = append(heldCarried, carried.Head)
		}
	}
	return unmerged, heldCarried, nil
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
	current, err := r.dispatch.VersionBlocks(ctx, artifactID, approval.LatestVersion)
	if err != nil {
		return record.CheckApproval{}, fmt.Errorf("read version %d: %w", approval.LatestVersion, err)
	}
	read := record.CheckApproval{Version: approved, Current: current}
	if approved > 0 {
		earlier, err := r.dispatch.VersionBlocks(ctx, artifactID, approved)
		if err != nil {
			return record.CheckApproval{}, fmt.Errorf("read the approved version %d: %w", approved, err)
		}
		read.Approved = earlier
	}
	return read, nil
}
