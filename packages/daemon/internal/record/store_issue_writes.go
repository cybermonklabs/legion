package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func (s *Postgres) PutStanding(ctx context.Context, tx pgx.Tx, issue Issue, standing PhaseCopy) error {
	_, err := s.PutStandingNotingGatewayClass(ctx, tx, issue, standing)
	return err
}

type StandingWrite struct {
	GatewayKey string
	OverMoved  bool
}

func (s *Postgres) PutStandingNotingGatewayClass(ctx context.Context, tx pgx.Tx, issue Issue, standing PhaseCopy) (StandingWrite, error) {
	if standing.Phase == "" {
		return StandingWrite{}, fmt.Errorf("put issue %s: the standing it is put at names no phase", issue.Key)
	}
	switch {
	case issue.Repo == "":
		return StandingWrite{}, fmt.Errorf("record issue %s: repository is required", issue.Key)
	case issue.DefaultBranch == "":
		return StandingWrite{}, fmt.Errorf("record issue %s: default branch is required", issue.Key)
	case issue.GitHubRepo == "":
		return StandingWrite{}, fmt.Errorf("record issue %s: GitHub's spelling of its repository is required", issue.Key)
	case !strings.EqualFold(issue.GitHubRepo, issue.Repo):
		return StandingWrite{}, fmt.Errorf("record issue %s: GitHub's spelling %s names another repository than %s", issue.Key, issue.GitHubRepo, issue.Repo)
	case issue.Generation > maxInt64:
		return StandingWrite{}, fmt.Errorf("put issue %s: generation %d does not fit a bigint", issue.Key, issue.Generation)
	case issue.NextChange > maxInt64 || issue.TreeGeneration > maxInt64 || issue.ReadmittedGeneration > maxInt64:
		return StandingWrite{}, fmt.Errorf("put issue %s: next change %d, tree generation %d or re-admitted generation %d does not fit a bigint",
			issue.Key, issue.NextChange, issue.TreeGeneration, issue.ReadmittedGeneration)
	}
	noteIssueWrite(ctx, issue.Key)
	state := s.state.Load()
	before, err := lockedIssueBeforeWrite(ctx, tx, issue.Key, state != nil)
	if err != nil {
		return StandingWrite{}, fmt.Errorf("put issue %s: read the existing row: %w", issue.Key, err)
	}
	if err := treelock.CheckIssueCopy(ctx, issue.Key, issue.RowVersion, before.version); err != nil {
		return StandingWrite{}, fmt.Errorf("put issue %s: %w", issue.Key, err)
	}
	var heldFrom any
	var holdReason HoldReason
	if standing.Hold != nil {
		heldFrom, holdReason = nullableText(string(standing.Hold.From)), standing.Hold.Reason
	}
	var awaitingAsk, awaitingGate, awaitingArtifact, answeredAt, answeredDocumentAt, sinceSeq, since any
	var answeredBy Answer
	var answeredDetail string
	var answeredDocument AnsweredDocument
	if issue.Awaiting != nil {
		if issue.Awaiting.Ask != "" {
			awaitingAsk = issue.Awaiting.Ask
		}
		if issue.Awaiting.GateVersion != 0 {
			awaitingGate = issue.Awaiting.GateVersion
		}
		if issue.Awaiting.Artifact != "" {
			awaitingArtifact = issue.Awaiting.Artifact
		}
		if issue.Awaiting.AnsweredAt != nil {
			answeredAt = *issue.Awaiting.AnsweredAt
			if issue.Awaiting.AnsweredDocument != nil {
				answeredDocument, answeredDocumentAt = *issue.Awaiting.AnsweredDocument, answeredAt
			}
		}
		answeredBy, answeredDetail = issue.Awaiting.AnsweredBy, issue.Awaiting.AnsweredDetail
		sinceSeq, since = markValues(issue.Awaiting.Since)
	}
	var childrenWaitStart, childrenWaitTask, childrenWaitReason, childrenWaitSince, childrenWaitOwner any
	var childrenWaitChildren []string
	var childrenWaitReadmission []byte
	var childrenWaitPull PullRequestSnapshot
	if wait := issue.ChildrenWait; wait != nil {
		if owner := wait.Owner; owner.zero() || owner.issue != issue.Key || owner.generation != issue.Generation {
			return StandingWrite{}, fmt.Errorf("put issue %s at generation %d: its wait on its children holds the start of task %q of %q at generation %d, and a wait holds the start of a task of its own issue's generation alone",
				issue.Key, issue.Generation, owner.id, owner.issue, owner.generation)
		}
		childrenWaitStart = nullableText(string(wait.Start))
		childrenWaitTask = nullableText(wait.Task)
		childrenWaitReason = nullableText(wait.Reason)
		if !wait.Since.IsZero() {
			childrenWaitSince = wait.Since
		}
		childrenWaitChildren = wait.Children
		childrenWaitReadmission = readmissionColumn(wait.Readmission)
		childrenWaitOwner = wait.Owner.id
		childrenWaitPull = wait.TaskPull
	}
	var resolvedLevel *int
	if issue.Resolved.Known {
		resolvedLevel = issue.Resolved.Priority.Level()
	}
	var closeWait any
	if len(issue.CloseWait) > 0 {
		closeWait = []byte(issue.CloseWait)
	}
	args := []any{issue.Key, issue.Tree, issue.Project, issue.Title, issue.Parent, string(standing.Phase), int64(issue.Generation), issue.Status,
		issue.Rank, issue.HandedOver, issue.TakenBack, issue.LingerUntil, heldFrom, issue.LastDispatchSeq, string(holdReason), issue.DispatchStatus,
		issue.Repo, issue.DefaultBranch, issue.GitHubRepo, awaitingAsk, awaitingGate, awaitingArtifact, answeredAt, string(answeredBy), answeredDetail,
		sinceSeq, since, issue.Ancestry, issue.HandedOverFrom, issue.ToldParent, answeredDocument.Version, answeredDocumentAt,
		answeredDocument.Artifact, string(answeredDocument.Step), issue.ViewOf,
		childrenWaitStart, childrenWaitTask, childrenWaitReason, childrenWaitSince, childrenWaitChildren, issue.ChildrenWaitedAt,
		issue.Priority.Level(), issue.Resolved.Known, resolvedLevel, issue.Resolved.From,
		issue.CloseWaitSince, closeWait, issue.ClosedOnChecksAt, int64(issue.NextChange), issue.NextChangeFollows, issue.NextChanges, issue.MergerCompletionOwed, issue.StandingToldAt,
		StandsAtOf(standing.Phase, standing.Hold) == phase.Step, int64(issue.TreeGeneration), int64(issue.ReadmittedGeneration), issue.ReadmittedSeq, childrenWaitReadmission,
		string(issue.OwnState), issue.NextChangeFollowsRepo, issue.NextChangeStart.Number, issue.NextChangeStart.Base, issue.NextChangeStart.Head,
		childrenWaitOwner, childrenWaitPull.Known, childrenWaitPull.Repo, childrenWaitPull.Number}
	writtenHigh := issue.StartsNow()
	raiseGatewaySeq := before.existed && before.high != writtenHigh
	written := StandingWrite{OverMoved: LeftWorkflowForGood(before.status) != LeftWorkflowForGood(issue.Status)}
	args = append(args, raiseGatewaySeq, issue.TodoMoveSeq, issue.PrioritySeq, issue.ResumedGoalSpec)
	var due time.Time
	after, err := scanObservedIssue(tx.QueryRow(ctx, string(putIssueSQL), args...), &due)
	if err != nil {
		return StandingWrite{}, fmt.Errorf("put issue %s: %w", issue.Key, err)
	}
	if (!before.existed && writtenHigh) || raiseGatewaySeq {
		target := GatewayClass{Issue: issue.Key}
		row, err := NewOutboxRow(GatewayClassKey(issue.Project, target), target, due)
		if err != nil {
			return StandingWrite{}, fmt.Errorf("put issue %s: build its gateway-class row: %w", issue.Key, err)
		}
		if err := s.Enqueue(ctx, tx, row); err != nil {
			return StandingWrite{}, fmt.Errorf("put issue %s: queue its gateway-class row: %w", issue.Key, err)
		}
		written.GatewayKey = row.Issue
	}
	if state == nil {
		return written, nil
	}
	changes, err := issueChanges(before.observed, after)
	if err != nil {
		return StandingWrite{}, fmt.Errorf("put issue %s: %w", issue.Key, err)
	}
	if err := s.queueStateChange(ctx, tx, state, issue.Project, issue.Key, changes, due); err != nil {
		return StandingWrite{}, err
	}
	return written, nil
}

const replacedIssueColumns = "priority, resolved_known, resolved_priority, status, row_version"

type issueBeforeWrite struct {
	existed  bool
	high     bool
	version  int64
	status   string
	observed *IssueObservation
}

func lockedIssueBeforeWrite(ctx context.Context, tx pgx.Tx, key string, withObserved bool) (issueBeforeWrite, error) {
	var priority, resolvedPriority *int
	var replaced Issue
	before := issueBeforeWrite{existed: true}
	targets := []any{&priority, &replaced.Resolved.Known, &resolvedPriority, &before.status, &before.version}
	var err error
	if withObserved {
		var observed IssueObservation
		observed, err = scanObservedIssue(tx.QueryRow(ctx, "select "+observedIssueColumns+", "+replacedIssueColumns+" from issues where key = $1 for update", key), targets...)
		before.observed = &observed
	} else {
		err = tx.QueryRow(ctx, "select "+replacedIssueColumns+" from issues where key = $1 for update", key).Scan(targets...)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return issueBeforeWrite{}, nil
	}
	if err != nil {
		return issueBeforeWrite{}, err
	}
	replaced.Priority, _ = DispatchPriority(priority)
	replaced.Resolved.Priority, _ = DispatchPriority(resolvedPriority)
	before.high = replaced.StartsNow()
	return before, nil
}

func changeIssue(ctx context.Context, tx pgx.Tx, key string, set, where builtSQL, args ...any) (bool, error) {
	var found int64
	err := tx.QueryRow(ctx, string("update issues set row_version = row_version + 1, "+set+" where key = $1 and "+where+" returning row_version - 1"),
		append([]any{key}, args...)...).Scan(&found)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	treelock.HoldIssue(ctx, key, found)
	noteRecordWrite(ctx)
	return true, nil
}

// LockCurrentIssue locks the row of an issue where the row is still the one that this copy was read from and no other
// transaction holds it, and says whether it did.
func (s *Postgres) LockCurrentIssue(ctx context.Context, tx pgx.Tx, copied Issue) (bool, error) {
	var found int64
	err := tx.QueryRow(ctx, "select row_version from issues where key = $1 and row_version = $2 for update skip locked", copied.Key, copied.RowVersion).Scan(&found)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("lock issue %s at the version of its copy: %w", copied.Key, err)
	}
	treelock.HoldIssue(ctx, copied.Key, found)
	return true, nil
}

// KeepIssue locks the row of an issue for a decision that rests on this copy and writes no such row. Like PutStanding, it
// refuses a copy that is older than the row.
func (s *Postgres) KeepIssue(ctx context.Context, tx pgx.Tx, copied Issue) error {
	var found int64
	err := tx.QueryRow(ctx, "select row_version from issues where key = $1 for update", copied.Key).Scan(&found)
	if err == nil {
		err = treelock.CheckIssueCopy(ctx, copied.Key, copied.RowVersion, found)
	}
	if err != nil {
		return fmt.Errorf("keep issue %s as this copy has it: %w", copied.Key, err)
	}
	return nil
}

func (s *Postgres) MarkIssueMoved(ctx context.Context, tx pgx.Tx, key string, at time.Time) error {
	tag, err := tx.Exec(ctx, "update issues set moved_at = $2 where key = $1 and moved_at <= $2", key, at)
	if err != nil {
		return fmt.Errorf("mark issue %s moved at %s: %w", key, at, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

// ConfirmPriority raises the revision that the priorities of the issue come from to the one that shows them again, and says
// whether it did. It changes nothing where the row holds other priorities, or those of that revision or a newer one.
func (s *Postgres) ConfirmPriority(ctx context.Context, tx pgx.Tx, shown Issue) (bool, error) {
	var resolved *int
	if shown.Resolved.Known {
		resolved = shown.Resolved.Priority.Level()
	}
	confirmed, err := changeIssue(ctx, tx, shown.Key, "priority_seq = $6", `priority is not distinct from $2
		and resolved_known = $3 and resolved_priority is not distinct from $4 and priority_from = $5 and priority_seq < $6`,
		shown.Priority.Level(), shown.Resolved.Known, resolved, shown.Resolved.From, shown.PrioritySeq)
	if err != nil {
		return false, fmt.Errorf("confirm the priorities of %s at revision %d: %w", shown.Key, shown.PrioritySeq, err)
	}
	return confirmed, nil
}

// ForgetTodoMove leaves the issue's current todo with no proven move (todo_move_seq 0), which the
// upsert's greatest() cannot do while the issue stays at todo, so its next listing reads that move
// from the issue's Dispatch event log.
func (s *Postgres) ForgetTodoMove(ctx context.Context, tx pgx.Tx, key string) error {
	if _, err := changeIssue(ctx, tx, key, "todo_move_seq = 0", "todo_move_seq <> 0"); err != nil {
		return fmt.Errorf("forget the move back to todo of %s: %w", key, err)
	}
	return nil
}

// ClaimLinksSeq reports whether a fact's links are at least as recent as the links the issue holds
// (issues.links_seq), and raises that revision to
// seq. The update holds the issue's row to the end of the transaction, so of two writers of its links
// the later fact's commits last. A fact with no sequence is taken and records none. Links are not
// state that admission decides on, so the write notes no record write.
func (s *Postgres) ClaimLinksSeq(ctx context.Context, tx pgx.Tx, key string, seq int64) (bool, error) {
	if seq <= 0 {
		return true, nil
	}
	tag, err := tx.Exec(ctx, "update issues set links_seq = $2 where key = $1 and links_seq <= $2", key, seq)
	if err != nil {
		return false, fmt.Errorf("claim the links of %s at sequence %d: %w", key, seq, err)
	}
	return tag.RowsAffected() == 1, nil
}

// MarkStopped records which issue stopped each target that has no stop source yet. It names no
// actor: such a stop reads as one no session made (StopActorUnnamed).
func (s *Postgres) MarkStopped(ctx context.Context, tx pgx.Tx, keys []string, by string) ([]string, error) {
	return s.MarkStoppedBy(ctx, tx, keys, by, StopActorUnnamed)
}

// MarkStoppedBy records which issue stopped each target that has no stop source yet, and who made
// that stop (StopActor). A target a session's stop already holds, that a stop by anyone else reaches,
// loses the session's name, so that session alone cannot clear it (ResumeOwnStop).
func (s *Postgres) MarkStoppedBy(ctx context.Context, tx pgx.Tx, keys []string, by, actor string) ([]string, error) {
	rows, err := tx.Query(ctx, `update issues set stopped_by = $2, stop_actor = $3, stop_seq = 0
		where key = any($1::text[]) and stopped_by = '' returning key`, keys, by, actor)
	if err != nil {
		return nil, fmt.Errorf("mark %d issues stopped by %s (%q): %w", len(keys), by, actor, err)
	}
	changed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the issues %s's stop marked: %w", by, err)
	}
	noteRowsWritten(ctx, rows.CommandTag())
	slices.Sort(changed)
	for _, key := range changed {
		if err := ForgetPodFailures(ctx, tx, key); err != nil {
			return nil, err
		}
	}
	held := actor
	if SessionStop(actor) {
		held = StopActorDispatch
	}
	tag, err := tx.Exec(ctx, `update issues set stop_actor = $3
		where key = any($1::text[]) and stopped_by <> '' and stop_actor like 'session:%' and stop_actor <> $2`, keys, actor, held)
	if err != nil {
		return nil, fmt.Errorf("take a session's name off the stops %s's stop reached: %w", by, err)
	}
	noteRowsWritten(ctx, tag)
	return changed, nil
}

// ResumeStopped clears the stop of the explicitly resumed issue, and with it the sequence of the
// event that held it (HoldStopSeq).
func (s *Postgres) ResumeStopped(ctx context.Context, tx pgx.Tx, key string) ([]string, error) {
	tag, err := tx.Exec(ctx, `update issues set stopped_by = '', stop_seq = 0, stop_actor = '' where key = $1 and stopped_by <> ''`, key)
	if err != nil {
		return nil, fmt.Errorf("clear the stop source of %s: %w", key, err)
	}
	noteRowsWritten(ctx, tag)
	if tag.RowsAffected() == 0 {
		return nil, nil
	}
	noteStopResumed(ctx, key)
	return []string{key}, nil
}

// HoldStopSeq records seq, the sequence in key's own Dispatch event log of the stop event of by that
// holds key, while by holds it: by's own stop event where key is by, else key's own issue.stopped
// notice of by's stop. It never lowers the sequence it holds. A todo of key clears the hold only
// when it is later than that event (record.Issue.TodoClearsHold).
func (s *Postgres) HoldStopSeq(ctx context.Context, tx pgx.Tx, key, by string, seq int64) (bool, error) {
	if seq <= 0 {
		return false, fmt.Errorf("record the stop of %s by %s: the event carries no sequence of %s's own log", key, by, key)
	}
	tag, err := tx.Exec(ctx, `update issues set stop_seq = $3 where key = $1 and stopped_by = $2 and stop_seq < $3`, key, by, seq)
	if err != nil {
		return false, fmt.Errorf("record the stop of %s by %s at its own %d: %w", key, by, seq, err)
	}
	noteRowsWritten(ctx, tag)
	return tag.RowsAffected() != 0, nil
}

// ResumeOwnStop clears the stop of key only when key's own stop holds it, actor made that stop, and
// the stop is older than the todo at seq: a session resumes only the child it stopped itself, never a
// stop that reached the child from above it or that a person, the controller or Dispatch's read made
// (R35, R36), and a late todo of that session clears no newer stop that holds the child with the same
// name (HoldStopSeq raised stop_seq past the todo, as a stop notice of an ancestor's stop does).
func (s *Postgres) ResumeOwnStop(ctx context.Context, tx pgx.Tx, key, actor string, seq int64) ([]string, error) {
	if !SessionStop(actor) {
		return nil, nil
	}
	tag, err := tx.Exec(ctx, `update issues set stopped_by = '', stop_actor = ''
		where key = $1 and stopped_by = $1 and stop_actor = $2 and stop_seq < $3`, key, actor, seq)
	if err != nil {
		return nil, fmt.Errorf("clear %s's own stop of %s: %w", actor, key, err)
	}
	noteRowsWritten(ctx, tag)
	if tag.RowsAffected() == 0 {
		return nil, nil
	}
	return []string{key}, nil
}

// IssueStop reads which issue's stop holds key and who made that stop; both are empty when no stop
// holds it.
func (s *Postgres) IssueStop(ctx context.Context, tx pgx.Tx, key string) (by, actor string, err error) {
	err = tx.QueryRow(ctx, `select stopped_by, stop_actor from issues where key = $1`, key).Scan(&by, &actor)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", fmt.Errorf("read the stop of %s: %w", key, err)
	}
	if by == "" {
		actor = ""
	}
	return by, actor, nil
}

func (s *Postgres) MarkHoldBegan(ctx context.Context, tx pgx.Tx, key string, at time.Time) error {
	if _, err := tx.Exec(ctx, `insert into issue_holds (issue, held_at) values ($1, $2)
		on conflict (issue) do update set held_at = excluded.held_at`, key, at); err != nil {
		return fmt.Errorf("mark the hold of %s begun at %s: %w", key, at, err)
	}
	return nil
}

func (s *Postgres) FillIssueRepository(ctx context.Context, tx pgx.Tx, key, repo, defaultBranch, githubRepo string) error {
	if repo == "" || defaultBranch == "" || githubRepo == "" {
		return fmt.Errorf("fill the repository of %s: the repository, its default branch and GitHub's spelling of it are required", key)
	}
	if !strings.EqualFold(repo, githubRepo) {
		return fmt.Errorf("fill the repository of %s: GitHub's spelling %s names another repository than %s", key, githubRepo, repo)
	}
	tag, err := tx.Exec(ctx, "update issues set repo = $2, default_branch = $3, github_repo = $4 where key = $1 and repo = '' and default_branch = ''",
		key, repo, defaultBranch, githubRepo)
	if err != nil {
		return fmt.Errorf("fill the repository of %s: %w", key, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("fill the repository of %s: it has no unfilled record", key)
	}
	return nil
}

func (s *Postgres) NameIssueRepository(ctx context.Context, tx pgx.Tx, key, repo, githubRepo string) error {
	if !strings.EqualFold(repo, githubRepo) {
		return fmt.Errorf("name the repository of %s: GitHub's spelling %s names another repository than %s", key, githubRepo, repo)
	}
	tag, err := tx.Exec(ctx, "update issues set github_repo = $3 where key = $1 and repo = $2 and github_repo = ''", key, repo, githubRepo)
	if err != nil {
		return fmt.Errorf("name the repository of %s: %w", key, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("name the repository of %s: it has no record on %s without GitHub's spelling", key, repo)
	}
	tag, err = tx.Exec(ctx, `update pull_requests set `+unreadMergeState+` where issue = $2 and state = $3`, time.Now().UTC(), key, PullRequestOpen)
	if err != nil {
		return fmt.Errorf("mark %s's open pull requests unread after naming the repository: %w", key, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) CorrectIssueRepository(ctx context.Context, tx pgx.Tx, key, repo, defaultBranch, githubRepo string, at time.Time) (bool, error) {
	if repo == "" || defaultBranch == "" || githubRepo == "" {
		return false, fmt.Errorf("correct the repository of %s: the repository, its default branch and GitHub's spelling of it are required", key)
	}
	if !strings.EqualFold(repo, githubRepo) {
		return false, fmt.Errorf("correct the repository of %s: GitHub's spelling %s names another repository than %s", key, githubRepo, repo)
	}
	tag, err := tx.Exec(ctx, `update issues set repo = $2, default_branch = $3, github_repo = $4,
		repo_before = repo, repo_corrected_at = $5, repo_change_pending = '', repo_change_reason = ''
		where key = $1 and repo <> $2 and repo <> ''`, key, repo, defaultBranch, githubRepo, at)
	if err != nil {
		return false, fmt.Errorf("correct the repository of %s: %w", key, err)
	}
	noteRowsWritten(ctx, tag)
	return tag.RowsAffected() == 1, nil
}

func (s *Postgres) NoteIssueRepositoryChange(ctx context.Context, tx pgx.Tx, key string, change *RepositoryChange) error {
	var pending, reason string
	if change != nil {
		pending, reason = change.Pending, change.Reason
	}
	tag, err := tx.Exec(ctx, "update issues set repo_change_pending = $2, repo_change_reason = $3 where key = $1",
		key, pending, reason)
	if err != nil {
		return fmt.Errorf("note the repository change of %s: %w", key, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) PutRepoNote(ctx context.Context, tx pgx.Tx, note RepoNote) error {
	if _, err := tx.Exec(ctx, `insert into repo_notes (issue, resolved_repo, note, posted_at) values ($1, $2, $3, $4)
		on conflict (issue) do update set resolved_repo = excluded.resolved_repo, note = excluded.note, posted_at = excluded.posted_at`,
		note.Issue, note.ResolvedRepo, note.Note, note.PostedAt); err != nil {
		return fmt.Errorf("record the repository note of %s: %w", note.Issue, err)
	}
	return nil
}

func (s *Postgres) OweMembers(ctx context.Context, tx pgx.Tx, key string) error {
	tag, err := tx.Exec(ctx, "update issues set members_owed = true where key = $1", key)
	if err != nil {
		return fmt.Errorf("owe the members of %s their return: %w", key, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) ClearMembersOwed(ctx context.Context, tx pgx.Tx, key string) error {
	tag, err := tx.Exec(ctx, "update issues set members_owed = false where key = $1", key)
	if err != nil {
		return fmt.Errorf("clear the return owed to the members of %s: %w", key, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) RecordClaimLeft(ctx context.Context, tx pgx.Tx, key string, left *ClaimLeft) error {
	var entry []byte
	if left != nil {
		var err error
		if entry, err = json.Marshal(left); err != nil {
			return fmt.Errorf("record the claim left on %s: %w", key, err)
		}
	}
	tag, err := tx.Exec(ctx, "update issues set claim_left = $2 where key = $1 and claim_left is distinct from $2::jsonb", key, entry)
	if err != nil {
		return fmt.Errorf("record the claim left on %s: %w", key, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}
