package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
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
// The read's time precedes its first evidence read, including the stored task and merge heads.
// Its generation comes from the issue snapshot, not from the queued payload. A read in flight
// across an entry into verifying cannot count as starting after the entry.
// The read is:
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
//     different after_merge basis, binding positive ancestry to this read;
//   - GitHub's comparison of each passed head of a task of the issue's plan in force with the head
//     of each merge of the issue's set, naming each passed head no merged head holds
//     (readUnmergedHeads), which the close never closes over.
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
	readAt := r.closeReadStartedAt()
	heads, err := r.closeHeadsOf(ctx, *issue)
	if err != nil {
		err = fmt.Errorf("read the passed heads and merges of %s for the read of its checks: %w", row.Issue, err)
		log.Info(ended, "outcome", "record_failed", "error", storetext.FarSideError(err.Error()))
		return err
	}
	answer, readErr := r.readCloseChecks(ctx, *issue, heads)
	fact := intake.CloseChecksRead{Issue: row.Issue, Generation: generation, ReadAt: readAt}
	if readErr != nil {
		fact.Failure = storetext.FarSideError(readErr.Error())
	} else {
		fact.Answer = &answer
	}
	result, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("close-read:%s:%d:%d", row.Issue, row.ID, row.Attempts+1), fact, r.handlers...)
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

func (r *outbox) closeReadStartedAt() time.Time {
	if r.closeReadClock != nil {
		return r.closeReadClock().UTC()
	}
	return r.now().UTC()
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

type closeHeads struct {
	candidates  []record.UnmergedHead
	mergedHeads []string
}

func (r *outbox) closeHeadsOf(ctx context.Context, issue record.Issue) (closeHeads, error) {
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

// The primary-head supplement always uses the recorded merge's head.
func (r *outbox) readCloseChecks(ctx context.Context, issue record.Issue, heads closeHeads) (record.CheckReadAnswer, error) {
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
	if answer.Unmerged, err = r.readUnmergedHeads(ctx, issue, heads); err != nil {
		return record.CheckReadAnswer{}, err
	}
	return answer, nil
}

// readUnmergedHeads is each of heads' passed heads and held commits (closeHeadsOf) that no merged
// head holds, in plan order, each commit once, under the first task that names it: a head equal to
// a merged head is held, and so is one GitHub's compare answers that a merged head holds
// (ghbranch.Holds), asked through the implement App of the issue's repository as served now. A
// merged head is the head of a merged pull request, which holds every commit the pull request
// carried, however it merged. Each head with no merged head is unmerged with no call. A failed
// compare fails the read, so the outbox reads again on its backoff.
func (r *outbox) readUnmergedHeads(ctx context.Context, issue record.Issue, heads closeHeads) ([]record.UnmergedHead, error) {
	var unmerged []record.UnmergedHead
	judged := make(map[string]bool, len(heads.candidates))
	if len(heads.mergedHeads) == 0 {
		for _, candidate := range heads.candidates {
			if !judged[candidate.Head] {
				judged[candidate.Head] = true
				unmerged = append(unmerged, candidate)
			}
		}
		return unmerged, nil
	}
	var github githubrest.Client
	var repository ghrepo.Repository
	var reading context.Context
	for _, candidate := range heads.candidates {
		if !commitid.Valid(candidate.Head) {
			return nil, fmt.Errorf("compare the passed head of task %q of %s: the recorded head is not a GitHub commit ID", candidate.Task, issue.Key)
		}
		if judged[candidate.Head] || slices.Contains(heads.mergedHeads, candidate.Head) {
			continue
		}
		judged[candidate.Head] = true
		if reading == nil {
			if r.tokens == nil {
				return nil, errors.New("the outbox has no GitHub App token manager")
			}
			recorded, err := ghrepo.Parse("the repository of "+issue.Key, issue.Repo)
			if err != nil {
				return nil, err
			}
			var cancel context.CancelFunc
			reading, cancel = context.WithTimeout(ctx, branchRowTimeout)
			defer cancel()
			repository = r.repositories.serving(recorded)
			if github, err = implementClient(reading, r.tokens, r.githubAPI, repository); err != nil {
				return nil, fmt.Errorf("mint the implement App token for %s: %w", repository.Owner(), err)
			}
		}
		held := false
		for _, merged := range heads.mergedHeads {
			if !commitid.Valid(merged) {
				return nil, fmt.Errorf("compare the merged head of %s: the recorded head is not a GitHub commit ID", issue.Key)
			}
			var err error
			if held, err = ghbranch.Holds(reading, github, repository, merged, candidate.Head); err != nil {
				return nil, err
			}
			if held {
				break
			}
		}
		if !held {
			unmerged = append(unmerged, candidate)
		}
	}
	return unmerged, nil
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
