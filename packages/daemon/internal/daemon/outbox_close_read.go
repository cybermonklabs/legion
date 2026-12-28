package daemon

import (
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
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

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
	heads, err := r.closeHeadsOf(ctx, *issue)
	if err != nil {
		err = fmt.Errorf("read the passed heads and merges of %s for the read of its checks: %w", row.Issue, err)
		log.Info(ended, "outcome", "record_failed", "error", storetext.FarSideError(err.Error()))
		return err
	}
	answer, readErr := r.readCloseChecks(ctx, row, *issue, heads)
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

type answeredMeanwhile struct{ error }

func (e answeredMeanwhile) Unwrap() error { return e.error }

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

func (s *closeReadStreaks) failed(row record.OutboxRow, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail(row, now)
}

func (s *closeReadStreaks) failedSoon(row record.OutboxRow, began, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	chosenAt, chosen := s.chosen[row.ID]
	delete(s.chosen, row.ID)
	_, held := s.failing[row.ID]
	s.fail(row, now)
	return chosen && chosenAt.After(began) || !held && s.answeredAt.After(began)
}

func (s *closeReadStreaks) fail(row record.OutboxRow, now time.Time) {
	if _, held := s.failing[row.ID]; held {
		return
	}
	if s.failing == nil {
		s.failing = map[int64]closeReadStreak{}
	}
	s.failing[row.ID] = closeReadStreak{issue: row.Issue, since: now}
}

func (s *closeReadStreaks) ended(id int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.failing, id)
	delete(s.chosen, id)
}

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

func (r *outbox) prepareCloseMergeEvidence(ctx context.Context, row record.OutboxRow, issue record.Issue, heads closeHeads, checks []dispatch.CheckBlock) (record.Issue, closeHeads, error) {
	merge := issue.Merge
	if !merge.Merged() || merge.Complete() && merge.HeadConfirmed {
		return issue, heads, nil
	}
	facts := r.closeReadFacts(issue, heads)
	required := len(heads.candidates) != 0 && r.sameRepository(merge.Repo, issue.Repo) ||
		slices.ContainsFunc(checks, func(check dispatch.CheckBlock) bool {
			if check.When != dispatch.CheckBeforeMerge {
				return false
			}
			selected, known := facts.CheckMerge(check)
			return known && selected == merge
		})
	if merge.Complete() && !required {
		return issue, heads, nil
	}
	pull, repo, err := r.snapshotPullRequestOnGitHub(ctx, issue)
	if err == nil {
		var confirmed record.Merge
		confirmed, err = confirmedCloseMerge(merge, pull)
		if err == nil {
			confirmed.Repo = repo.String()
			confirmed.SHA = pull.MergeCommitSHA
			fact := intake.MergeSnapshotRead{Issue: row.Issue, Generation: issue.Generation, Merged: true, Branch: pull.Head.Ref, Merge: confirmed}
			_, err = intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("merge-snapshot-read:%s:%d:%d", row.Issue, row.ID, row.Attempts+1), fact, r.handlers...)
		}
	}
	if err != nil {
		err = fmt.Errorf("read the merge snapshot of %s from GitHub: %w", issue.Key, err)
		if required {
			return issue, heads, err
		}
		r.log.Warn("outbox close read could not complete the issue merge snapshot", "row", row.ID, "issue", issue.Key, "error", err)
		return issue, heads, nil
	}
	current, err := r.recordedIssue(ctx, issue.Key)
	if err != nil {
		return issue, heads, err
	}
	if current == nil || current.Generation != issue.Generation || current.Merge.Number != merge.Number ||
		!r.sameRepository(current.Merge.Repo, repo.String()) ||
		merge.SHA != "" && !strings.EqualFold(current.Merge.SHA, merge.SHA) {
		return issue, heads, fmt.Errorf("the merge snapshot of %s changed while GitHub was read", issue.Key)
	}
	if required && (!current.Merge.HeadConfirmed || !validCloseCommit(current.Merge.Head) || !validCloseCommit(current.Merge.SHA)) {
		return issue, heads, fmt.Errorf("check merge coverage for %s#%d: the confirmed merge evidence is unavailable", repo, merge.Number)
	}
	heads, err = r.closeHeadsOf(ctx, *current)
	heads.snapshotRead = &closeMergeRead{repo: repo.String(), pull: pull}
	return *current, heads, err
}

type closeMergeRead struct {
	repo string
	pull githubPullRequest
}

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
	candidates []record.UnmergedHead
	live       []record.UnmergedHead
	// merges are the merges of the issue, whatever base each went into. The issue's own merge is
	// its merge, so a head one of them holds is no unmerged head, and a live reason for it ends: a
	// child merged into its parent's branch never counts the parent's later merge into the default
	// branch among its own, so nothing else could ever end that reason.
	merges       []closeMerge
	snapshotRead *closeMergeRead
	// openHeads are the heads the issue's own pull requests still hold open. A head in flight, in
	// the merge queue or not, is not a head no merge holds: it is work on its way in.
	openHeads []string
}

type closeMerge struct {
	record.Merge
	fromPullRequest bool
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
				if held != "" && held != task.PassedHead {
					heads.candidates = append(heads.candidates, record.UnmergedHead{Task: task.Task, Head: held})
				}
			}
		}
		live, err := r.records.LiveUnmergedHeads(ctx, tx, issue.Key)
		if err != nil {
			return err
		}
		heads.candidates = append(heads.candidates, live...)
		heads.live = live
		sets, err := r.records.PullRequestSetsOf(ctx, tx, issues)
		if err != nil {
			return err
		}
		keepMerge := func(merge record.Merge, fromPullRequest bool) {
			if merge.Merged() {
				heads.merges = append(heads.merges, closeMerge{Merge: merge, fromPullRequest: fromPullRequest})
			}
		}
		keepMerge(issue.Merge, false)
		pulls := sets[issue.Key]
		for i := range pulls {
			if record.IssueMerged(&pulls[i]) {
				keepMerge(pulls[i].MergeSnapshot(), true)
				continue
			}
			head := pulls[i].HeadSHA
			if pulls[i].State == record.PullRequestOpen && head != "" && r.sameRepository(pulls[i].Repo, issue.Repo) &&
				!slices.Contains(heads.openHeads, head) {
				heads.openHeads = append(heads.openHeads, head)
			}
		}
		return nil
	})
	return heads, err
}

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

func (r *outbox) readCloseChecks(ctx context.Context, row record.OutboxRow, issue record.Issue, heads closeHeads) (record.CheckReadAnswer, error) {
	results, err := r.dispatch.IssueResults(ctx, issue.Key)
	if err != nil {
		return record.CheckReadAnswer{}, fmt.Errorf("read the results of %s: %w", issue.Key, err)
	}
	answer := record.CheckReadAnswer{Results: results}
	issue, heads, err = r.prepareCloseMergeEvidence(ctx, row, issue, heads, results.Checks)
	if err != nil {
		return answer, err
	}
	facts := r.closeReadFacts(issue, heads)
	if err := r.confirmScopedCloseHeads(ctx, issue, heads, facts, results.Checks); err != nil {
		return answer, err
	}
	if needsReadAtHead(results, facts) {
		atHead, err := r.dispatch.IssueResultsAt(ctx, issue.Key, issue.Merge.Head)
		if err != nil {
			return record.CheckReadAnswer{Results: results}, fmt.Errorf("read the results of %s at its merge head %s: %w", issue.Key, issue.Merge.Head, err)
		}
		answer.AtMergeHead = &atHead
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
	if answer.Unmerged, answer.InFlight, answer.HeldLiveHeads, err = r.readUnmergedHeads(ctx, issue, heads); err != nil {
		return record.CheckReadAnswer{Results: results}, err
	}
	return answer, nil
}

// readUnmergedHeads judges each candidate head against every merged head of the issue. The heads of
// the live reasons it finds held are the reasons the read ends.
func (r *outbox) readUnmergedHeads(ctx context.Context, issue record.Issue, heads closeHeads) (unmerged, inFlight []record.UnmergedHead, heldLive []string, err error) {
	var mergedHeads []string
	var github githubrest.Client
	var repository ghrepo.Repository
	reading := ctx
	if len(heads.candidates) != 0 {
		heads.merges = slices.DeleteFunc(slices.Clone(heads.merges), func(merge closeMerge) bool {
			return !r.sameRepository(merge.Repo, issue.Repo)
		})
	}
	if len(heads.candidates) != 0 && len(heads.merges) != 0 {
		for _, candidate := range heads.candidates {
			if !commitid.Valid(candidate.Head) {
				return nil, nil, nil, fmt.Errorf("compare the passed head of task %q of %s: the recorded head is not a GitHub commit ID", candidate.Task, issue.Key)
			}
		}
		if r.tokens == nil {
			return nil, nil, nil, errors.New("the outbox has no GitHub App token manager")
		}
		recorded, err := ghrepo.Parse("the repository of "+issue.Key, issue.Repo)
		if err != nil {
			return nil, nil, nil, err
		}
		repository = r.repositories.serving(recorded)
		var cancel context.CancelFunc
		reading, cancel = context.WithTimeout(ctx, branchRowTimeout)
		defer cancel()
		if github, err = implementClient(reading, r.tokens, r.githubAPI, repository); err != nil {
			return nil, nil, nil, err
		}
		if mergedHeads, err = r.readCloseMergedHeads(reading, github, repository, issue, heads); err != nil {
			return nil, nil, nil, err
		}
	}
	judged := make(map[string]bool, len(heads.candidates))
	for _, candidate := range heads.candidates {
		if _, seen := judged[candidate.Head]; seen {
			continue
		}
		held := slices.Contains(mergedHeads, candidate.Head)
		for _, merged := range mergedHeads {
			if held {
				break
			}
			if held, err = ghbranch.Holds(reading, github, repository, merged, candidate.Head); err != nil {
				return nil, nil, nil, err
			}
		}
		judged[candidate.Head] = held
		if held {
			continue
		}
		if slices.Contains(heads.openHeads, candidate.Head) {
			// No merge of the issue holds the head, and an open pull request of the issue still
			// does. The read says nothing about it: it is not work no merge holds, it is work on its
			// way in. No reason is recorded for it, and one already recorded stays as it is, but the
			// head is reported in flight so it holds the close until a read classifies it.
			// The stored answer names it among the unmerged heads as well. A release before this
			// change reads that field and nothing else, so a rollback holds the close and records
			// the reason exactly as it did before; the reader of this release subtracts the pending
			// heads from them.
			inFlight = append(inFlight, candidate)
		}
		unmerged = append(unmerged, candidate)
	}
	for _, reason := range heads.live {
		if judged[reason.Head] {
			heldLive = append(heldLive, reason.Head)
		}
	}
	return unmerged, inFlight, heldLive, nil
}

// readCloseMergedHeads names the final head and the merge commit of every merge of the issue,
// whatever base it went into, once GitHub has confirmed both. A squash merge's commit is outside the
// pull request's history, so its final head alone cannot hold work that passed at the merge commit.
func (r *outbox) readCloseMergedHeads(ctx context.Context, github githubrest.Client, repository ghrepo.Repository, issue record.Issue, evidence closeHeads) ([]string, error) {
	reads := make(map[int]githubPullRequest)
	if read := evidence.snapshotRead; read != nil && r.sameRepository(read.repo, repository.String()) {
		reads[read.pull.Number] = read.pull
	}
	var heads []string
	for _, merge := range evidence.merges {
		if merge.fromPullRequest && (!merge.HeadConfirmed || merge.SHA == "") {
			pull, read := reads[merge.Number]
			if !read {
				if err := github.Get(ctx, fmt.Sprintf("/pulls/%d", merge.Number), &pull); err != nil {
					return nil, fmt.Errorf("read the merged pull request %s#%d: %w", merge.Repo, merge.Number, err)
				}
				reads[merge.Number] = pull
			}
			completed, err := r.completeClosePullRequest(ctx, issue, merge.Merge, pull)
			if err != nil {
				return nil, err
			}
			merge.Merge = completed
		}
		if !merge.HeadConfirmed || !validCloseCommit(merge.Head) {
			return nil, fmt.Errorf("check merge coverage for %s#%d: GitHub has not confirmed the final head", repository, merge.Number)
		}
		if !validCloseCommit(merge.SHA) {
			return nil, fmt.Errorf("check merge coverage for %s#%d: the recorded merge is not a GitHub commit ID", repository, merge.Number)
		}
		for _, head := range [2]string{merge.Head, merge.SHA} {
			if !slices.Contains(heads, head) {
				heads = append(heads, head)
			}
		}
	}
	return heads, nil
}

func (r *outbox) confirmScopedCloseHeads(ctx context.Context, issue record.Issue, heads closeHeads, facts record.CloseFacts, checks []dispatch.CheckBlock) error {
	for _, check := range checks {
		if check.When != dispatch.CheckBeforeMerge || strings.TrimSpace(check.CIRepo) == "" {
			continue
		}
		merge, known := facts.CheckMerge(check)
		if !known || merge.HeadConfirmed {
			continue
		}
		repo, err := ghrepo.Parse("the check's merge repository", merge.Repo)
		if err != nil {
			return err
		}
		pull, _, err := r.pullRequestOnGitHubIn(ctx, repo, merge.Number)
		if err != nil {
			return fmt.Errorf("read the merged pull request %s#%d: %w", merge.Repo, merge.Number, err)
		}
		confirmed, err := r.completeClosePullRequest(ctx, issue, merge, pull)
		if err != nil {
			return err
		}
		for at := range facts.Merges {
			if facts.Merges[at] == merge {
				facts.Merges[at] = confirmed
			}
		}
		for at := range heads.merges {
			if heads.merges[at].fromPullRequest && heads.merges[at].Merge == merge {
				heads.merges[at].Merge = confirmed
			}
		}
	}
	return nil
}

func (r *outbox) closeReadFacts(issue record.Issue, heads closeHeads) record.CloseFacts {
	facts := record.CloseFacts{Repo: issue.Repo, Merge: issue.Merge}
	if r.repositories != nil {
		facts.Renames = r.repositories.renames
	}
	for _, merge := range heads.merges {
		if merge.fromPullRequest {
			facts.Merges = append(facts.Merges, merge.Merge)
		}
	}
	return facts
}

func (r *outbox) completeClosePullRequest(ctx context.Context, issue record.Issue, merge record.Merge, pull githubPullRequest) (record.Merge, error) {
	confirmed, err := confirmedCloseMerge(merge, pull)
	if err != nil {
		return record.Merge{}, err
	}
	var stored record.Merge
	err = store.TransactScoped(ctx, r.pool, "confirm a merged pull request for close", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.CompletePullRequestMerge(ctx, tx, issue.Key, issue.Generation, confirmed); err != nil {
			return err
		}
		pr, err := r.records.PullRequestByNumber(ctx, tx, merge.Repo, merge.Number)
		if err != nil {
			return err
		}
		if !record.IssueMerged(pr) || pr.Issue != issue.Key {
			return fmt.Errorf("the merged pull request %s#%d no longer belongs to %s", merge.Repo, merge.Number, issue.Key)
		}
		stored = pr.MergeSnapshot()
		return nil
	})
	return stored, err
}

func confirmedCloseMerge(merge record.Merge, pull githubPullRequest) (record.Merge, error) {
	describe := fmt.Sprintf("read the merged pull request %s#%d", merge.Repo, merge.Number)
	if pull.Number != merge.Number || !pull.Merged {
		return record.Merge{}, fmt.Errorf("%s: GitHub did not confirm the pull request merged", describe)
	}
	if sha := pull.MergeCommitSHA; sha != "" {
		if !validCloseCommit(sha) || merge.SHA != "" && !strings.EqualFold(merge.SHA, sha) {
			return record.Merge{}, fmt.Errorf("%s: GitHub returned a different or invalid merge commit", describe)
		}
		merge.SHA = sha
	}
	if !validCloseCommit(merge.SHA) {
		return record.Merge{}, fmt.Errorf("%s: GitHub did not confirm the merge commit", describe)
	}
	if head := pull.Head.SHA; head != "" {
		if !validCloseCommit(head) || merge.HeadConfirmed && !strings.EqualFold(merge.Head, head) {
			return record.Merge{}, fmt.Errorf("%s: GitHub returned a different or invalid final head", describe)
		}
		merge.Head, merge.HeadConfirmed = head, true
	}
	if !merge.HeadConfirmed || !validCloseCommit(merge.Head) {
		return record.Merge{}, fmt.Errorf("%s: GitHub did not confirm the final head", describe)
	}
	if pull.Base.Ref != "" {
		merge.Base = pull.Base.Ref
	}
	if !pull.MergedAt.IsZero() {
		merge.MergedAt = pull.MergedAt.UTC()
	}
	return merge, nil
}

func validCloseCommit(sha string) bool {
	return commitid.Valid(sha) && !commitid.Zero(sha)
}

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

func needsReadAtHead(results dispatch.IssueResults, facts record.CloseFacts) bool {
	for _, check := range results.Checks {
		if len(check.PassStands.Subjects) > 0 && facts.ReadAtMergeHead(check) {
			return true
		}
	}
	return false
}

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
