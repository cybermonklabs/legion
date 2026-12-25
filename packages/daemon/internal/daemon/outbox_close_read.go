package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

// closeRead reads Dispatch's states of the row's issue's checks for the judge of its close
// (record.CloseRead) and carries them back as one intake.CloseChecksRead fact of the issue, which
// the workflow stores as the issue's newest read and judges the close on. It never runs inside a
// fact's transaction, as the merge-queue read does not.
//
// Where the issue's merge snapshot names its pull request and is not complete
// (record.Merge.Complete), it first reads that pull request from GitHub and applies the answer
// (completeSnapshotFromGitHub), which fills the fields the snapshot lacks, and reads the issue
// again, so the read below is made at the merge's final head and the close judged on it can
// count it. That step is not part of the read's time.
//
// The read's time is the moment the row begins its first Dispatch call, so a read in flight across
// an entry into verifying is not taken as one after it. Its generation comes from the last issue
// snapshot read before readAt, after any merge metadata completion, not from the queued payload.
// A waiting row may predate a next change; a generation change after that snapshot never relabels
// the read. The read is:
//   - the issue's results (dispatch.Client.IssueResults);
//   - the results at the recorded merge's final head (IssueResultsAt, the record's Merge.Head),
//     only where a due before_merge check that carries no ci_repo and names no branch has
//     subjects and none is at that head in the merge's repository: another pull request supplies
//     its subjects, but its pass cannot replace the recorded primary proof (needsReadAtHead);
//   - the issue's children (IssueChildren), which the close reads beside its record;
//   - the Verification document's newest approved version and its latest version, each version's
//     blocks as Dispatch reads them from its own text (Approval, ApprovedVersionBefore and
//     PlanDocument), so the close can tell a check removed or reworded since the approval;
//   - GitHub's directed comparison of each check's recorded repository merge with its selected
//     different after_merge basis, binding positive ancestry to this read.
//
// A failed Dispatch read or GitHub comparison carries the fact with the failure and no answer,
// so the record says the read failed, and fails the row, so the outbox reads again on its backoff.
// The failure is kept as the daemon stores a far side's error text (storetext.FarSideError): an
// upstream error page is cut to its start, since the record, the close's wait and its notices all
// carry it.
//
// It logs its start, with the row, the issue and the attempt, and its end, by its outcome: no
// Dispatch client, a record it could not read, no record (the row finishes), a fact that committed,
// or a fact whose apply failed. A committed fact's line says whether the read answered or failed
// and what the apply answered (refusal, duplicate, unspent); that the fact committed says neither
// that the workflow kept the read nor what it judged, which the workflow logs itself.
func (r *outbox) closeRead(ctx context.Context, row record.OutboxRow) error {
	const ended = "outbox close read ended"
	log := r.log.With("row", row.ID, "issue", row.Issue)
	log.Info("outbox close read starts", "attempt", row.Attempts+1)
	if r.dispatch == nil {
		err := errors.New("close read executor has no Dispatch client")
		log.Info(ended, "outcome", "no_client", "error", err)
		return err
	}
	issue, err := r.recordedIssue(ctx, row.Issue)
	if err == nil && issue != nil && issue.Merge.Merged() && !issue.Merge.Complete() && r.completeSnapshotFromGitHub(ctx, row, *issue) {
		issue, err = r.recordedIssue(ctx, row.Issue)
	}
	if err != nil {
		err = fmt.Errorf("read the record of %s for the read of its checks: %w", row.Issue, err)
		log.Info(ended, "outcome", "record_failed", "error", storetext.FarSideError(err.Error()))
		return err
	}
	if issue == nil {
		log.Warn("outbox close read found no record of its issue; the row finishes", "outcome", "no_record")
		return nil
	}
	generation := issue.Generation
	readAt := r.now().UTC()
	readID := fmt.Sprintf("close-read:%s:%d:%d", row.Issue, row.ID, row.Attempts+1)
	answer, readErr := r.readCloseChecks(ctx, *issue, readID)
	fact := intake.CloseChecksRead{Issue: row.Issue, Generation: generation, ReadAt: readAt}
	if readErr != nil {
		fact.Failure = storetext.FarSideError(readErr.Error())
	} else {
		fact.Answer = &answer
	}
	result, err := intake.ApplyFact(ctx, r.pool, "outbox", readID, fact, r.handlers...)
	if err != nil {
		err = fmt.Errorf("apply the read of the checks of %s: %w", row.Issue, err)
		log.Info(ended, "outcome", "apply_failed", "generation", generation, "read_at", readAt,
			"answered", readErr == nil, "failure", fact.Failure, "error", storetext.FarSideError(err.Error()))
		return errors.Join(readErr, err)
	}
	refusal := ""
	if result.Refusal != nil {
		refusal = result.Refusal.Code
	}
	log.Info(ended, "outcome", "fact_committed", "generation", generation, "read_at", readAt,
		"answered", readErr == nil, "failure", fact.Failure, "refusal", refusal, "duplicate", result.Duplicate, "unspent", result.Unspent)
	return readErr
}

// completeSnapshotFromGitHub reads from GitHub the pull request that issue's incomplete merge
// snapshot names (record.Merge.Complete), in the repository the snapshot names
// (snapshotPullRequestOnGitHub), and applies the answer as one intake.MergeSnapshotRead fact of the
// issue at the generation it was read at, with the head branch GitHub answers it from, which fills
// the fields the snapshot lacks where GitHub answers that pull request merged, as one of the
// issue's set, into no other issue's branch (workflow's mergeSnapshotRead). It answers whether the
// fact applied, so the caller reads the issue again.
// A read or an apply that fails is logged and answers false: the read of the checks goes on, with
// the reads of the merge the incomplete snapshot leaves unread, and the close's own backoff reads
// again (workflow's closeReadAgain), which makes this read again too.
func (r *outbox) completeSnapshotFromGitHub(ctx context.Context, row record.OutboxRow, issue record.Issue) bool {
	number := issue.Merge.Number
	pull, repo, err := r.snapshotPullRequestOnGitHub(ctx, issue)
	if err != nil {
		r.log.Warn("outbox close read could not read the pull request of an incomplete merge snapshot from GitHub; the checks are read without it",
			"row", row.ID, "issue", row.Issue, "pullRequest", number, "error", err)
		return false
	}
	fact := intake.MergeSnapshotRead{Issue: row.Issue, Generation: issue.Generation, Merged: pull.Merged, Branch: pull.Head.Ref,
		Merge: record.Merge{Number: number, Head: pull.Head.SHA, SHA: pull.MergeCommitSHA, Base: pull.Base.Ref, Repo: repo.String(),
			MergedAt: pull.MergedAt.UTC()}}
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("merge-snapshot-read:%s:%d:%d", row.Issue, row.ID, row.Attempts+1), fact, r.handlers...); err != nil {
		r.log.Warn("outbox close read could not apply GitHub's answer for the pull request of an incomplete merge snapshot; the checks are read without it",
			"row", row.ID, "issue", row.Issue, "pullRequest", number, "error", err)
		return false
	}
	return true
}

// snapshotPullRequestOnGitHub reads from GitHub the pull request issue's merge snapshot names: in
// the repository the snapshot names, a linked pull request's of another repository among them, as
// the implement App GitHub holds that repository under now, as the read of a link reads one
// (pullRequestOnGitHubIn), and in the issue's own repository where the snapshot names none, a
// snapshot a release before wrote of the issue's own pull request (pullRequestOnGitHub).
func (r *outbox) snapshotPullRequestOnGitHub(ctx context.Context, issue record.Issue) (githubPullRequest, ghrepo.Repository, error) {
	if issue.Merge.Repo == "" {
		return r.pullRequestOnGitHub(ctx, issue, issue.Merge.Number)
	}
	recorded, err := ghrepo.Parse("the repository of "+issue.Key+"'s merge snapshot", issue.Merge.Repo)
	if err != nil {
		return githubPullRequest{}, ghrepo.Repository{}, err
	}
	return r.pullRequestOnGitHubIn(ctx, recorded, issue.Merge.Number)
}

// readCloseChecks reads Dispatch and directed ancestry for the captured issue snapshot.
// Its primary-head supplement always uses the recorded merge's head.
func (r *outbox) readCloseChecks(ctx context.Context, issue record.Issue, readID string) (record.CheckReadAnswer, error) {
	results, err := r.dispatch.IssueResults(ctx, issue.Key)
	if err != nil {
		return record.CheckReadAnswer{}, fmt.Errorf("read the results of %s: %w", issue.Key, err)
	}
	answer := record.CheckReadAnswer{Results: results}
	facts := record.CloseFacts{Repo: issue.Repo, Merge: issue.Merge}
	if r.repositories != nil {
		facts.Renames = r.repositories.renames
	}
	if needsReadAtHead(results, facts) {
		atHead, err := r.dispatch.IssueResultsAt(ctx, issue.Key, issue.Merge.Head)
		if err != nil {
			return record.CheckReadAnswer{}, fmt.Errorf("read the results of %s at its merge head %s: %w", issue.Key, issue.Merge.Head, err)
		}
		answer.AtMergeHead = &atHead
	}
	children, err := r.dispatch.IssueChildren(ctx, issue.Key)
	if err != nil {
		return record.CheckReadAnswer{}, fmt.Errorf("read the children of %s: %w", issue.Key, err)
	}
	answer.Children = children
	if results.VerificationArtifactID != "" {
		approval, err := r.readCheckApproval(ctx, issue.Key, results.VerificationArtifactID)
		if err != nil {
			return record.CheckReadAnswer{}, fmt.Errorf("read the approval of %s's Verification document: %w", issue.Key, err)
		}
		answer.Approval = &approval
	}
	ancestry, err := r.readMergeAncestry(ctx, issue, results)
	if err != nil {
		return record.CheckReadAnswer{}, err
	}
	answer.MergeAncestry = ancestry
	if issue.Phase == phase.Verifying && results.Issue == issue.Key {
		answer.TaskHeadProofs, err = r.readTaskHeadProofs(ctx, issue, readID)
		if err != nil {
			return record.CheckReadAnswer{}, err
		}
	}
	return answer, nil
}

// Reopens must reach the workflow before a check answer can close the issue. For recorded
// open heads, the check answer binds each ancestry proof to the ref revision and task tuple. A task
// pull request recorded closed and not merged counts only once GitHub has shown its state here: a
// reopen whose webhook is late would hold the close, so a read that cannot see it fails the whole
// read, which the outbox runs again.
func (r *outbox) readTaskHeadProofs(ctx context.Context, issue record.Issue, readID string) ([]record.CloseTaskHeadProof, error) {
	if issue.Generation == 0 || r.tokens == nil {
		return nil, nil
	}
	var candidates []record.PullRequest
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		now, err := r.records.Issue(ctx, tx, issue.Key)
		if err != nil || now == nil || now.Generation != issue.Generation || now.Phase != phase.Verifying ||
			now.Repo != issue.Repo || now.DefaultBranch != issue.DefaultBranch {
			return err
		}
		candidates, err = record.OwnTaskPullRequests(ctx, r.records, tx, issue.Key)
		return err
	}); err != nil {
		return nil, err
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	githubCtx, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	var renames ghrepo.Renames
	if r.repositories != nil {
		renames = r.repositories.renames
	}
	var proved []record.CloseTaskHeadProof
	var lastRepo ghrepo.Repository
	var github githubrest.Client
	var clientErr error
	var ref record.CloseDefaultRef
	for _, pr := range candidates {
		if pr.State == record.PullRequestMerged {
			continue
		}
		closed := pr.State == record.PullRequestClosed
		unobserved := func(err error) error {
			return fmt.Errorf("read %s#%d, recorded closed, on GitHub before the close read counts: %w", pr.Repo, pr.Number, err)
		}
		head := record.CloseHeadOf(issue, pr, renames)
		recorded, err := ghrepo.Parse("the task's pull request repository", pr.Repo)
		if err != nil {
			if closed {
				return nil, unobserved(err)
			}
			continue
		}
		repo := r.repositories.serving(recorded)
		if repo != lastRepo {
			lastRepo = repo
			ref = record.CloseDefaultRef{}
			github, clientErr = implementClient(githubCtx, r.tokens, r.githubAPI, repo)
			if clientErr != nil {
				r.log.Warn("outbox could not open a GitHub client for the task pull requests", "issue", issue.Key, "repo", repo, "error", clientErr)
			}
		}
		if clientErr != nil {
			if closed {
				return nil, unobserved(clientErr)
			}
			continue
		}
		canProve := pr.State == record.PullRequestOpen && head.Complete()
		if canProve && head.Repo != ref.Repo {
			ref = record.CloseDefaultRef{Repo: head.Repo, Branch: head.DefaultBranch}
			if err := store.Transact(githubCtx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				ref.Revision, err = record.ObserveDefaultRef(ctx, tx, ref.Repo, ref.Branch)
				return err
			}); err != nil {
				return nil, err
			}
			ref.Tip, err = ghbranch.Head(githubCtx, github, repo, ref.Branch)
			if err != nil {
				r.log.Warn("outbox could not read the default branch for task ancestry", "issue", issue.Key, "repo", repo, "error", err)
			}
		}
		var pull githubrest.PullRequest
		if err := github.Get(githubCtx, fmt.Sprintf("/pulls/%d", head.Number), &pull); err != nil {
			if closed {
				return nil, unobserved(err)
			}
			r.log.Warn("outbox close read could not read a task pull request", "issue", issue.Key, "repo", repo, "pullRequest", head.Number, "error", err)
			continue
		}
		if pull.Number != head.Number || !renames.Same(pull.BaseRepository(), head.Repo) {
			if closed {
				return nil, unobserved(fmt.Errorf("GitHub answered for %s#%d", pull.BaseRepository(), pull.Number))
			}
			continue
		}
		if pull.State != "open" {
			continue
		}
		if pr.State == record.PullRequestClosed {
			fact := intake.PullRequestOpened{Repo: pr.Repo, Number: pr.Number, Branch: pull.Head.Ref, Base: pull.Base.Ref,
				HeadSHA: pull.Head.SHA, UpdatedAt: pull.UpdatedAt, Reopened: true}
			eventID := fmt.Sprintf("%s:reopen:%s#%d", readID, head.Repo, head.Number)
			if _, err := intake.ApplyFact(ctx, r.pool, "github", eventID, fact, r.handlers...); err != nil {
				return nil, fmt.Errorf("apply the reopen of %s#%d before the close read: %w", repo, pr.Number, err)
			}
			continue
		}
		if !canProve || ref.Tip == "" || pull.Head.SHA != head.Head {
			continue
		}
		holds, err := ghbranch.Holds(githubCtx, github, repo, ref.Tip, head.Head)
		if err != nil {
			r.log.Warn("outbox could not prove a task head on its default branch", "issue", issue.Key, "pullRequest", head.Number, "error", err)
		} else if holds {
			proved = append(proved, record.CloseTaskHeadProof{Head: head, Ref: ref})
		}
	}
	return proved, nil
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
func needsReadAtHead(results dispatch.IssueResults, facts record.CloseFacts) bool {
	for _, check := range results.Checks {
		if len(check.PassStands.Subjects) > 0 && facts.ReadAtMergeHead(check) {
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
