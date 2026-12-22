package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// PutStanding records issue with stands, where the workflow's one function puts it, as the copy of
// its phase and its hold for Dispatch's status and Dispatch's API (PhaseCopy), in one statement
// (putIssueSQL): the one write of an issue, and of issues.phase, held_from, hold_reason and
// observed_step_role, none of which a field of issue gives. Its one caller is the workflow's one
// writer (workflow's putStanding).
func (s *Postgres) PutStanding(ctx context.Context, tx pgx.Tx, issue Issue, standing PhaseCopy) error {
	_, err := s.PutStandingNotingGatewayClass(ctx, tx, issue, standing)
	return err
}

// PutStandingNotingGatewayClass writes issue as PutStanding does, and answers the outbox key
// (OutboxRow.Issue) of the gateway_class row it queued, or "" when the write queued none. The
// daemon's projectRecords wrapper calls it so only a write that actually queued a gateway_class
// row wakes LaneGatewayClass on commit.
func (s *Postgres) PutStandingNotingGatewayClass(ctx context.Context, tx pgx.Tx, issue Issue, standing PhaseCopy) (string, error) {
	if standing.Phase == "" {
		return "", fmt.Errorf("put issue %s: the standing it is put at names no phase", issue.Key)
	}
	switch {
	case issue.Repo == "":
		return "", fmt.Errorf("record issue %s: repository is required", issue.Key)
	case issue.DefaultBranch == "":
		return "", fmt.Errorf("record issue %s: default branch is required", issue.Key)
	case issue.GitHubRepo == "":
		return "", fmt.Errorf("record issue %s: GitHub's spelling of its repository is required", issue.Key)
	case !strings.EqualFold(issue.GitHubRepo, issue.Repo):
		return "", fmt.Errorf("record issue %s: GitHub's spelling %s names another repository than %s", issue.Key, issue.GitHubRepo, issue.Repo)
	case issue.Generation > maxInt64:
		return "", fmt.Errorf("put issue %s: generation %d does not fit a bigint", issue.Key, issue.Generation)
	case issue.NextChange > maxInt64 || issue.TreeGeneration > maxInt64 || issue.ReadmittedGeneration > maxInt64:
		return "", fmt.Errorf("put issue %s: next change %d, tree generation %d or re-admitted generation %d does not fit a bigint",
			issue.Key, issue.NextChange, issue.TreeGeneration, issue.ReadmittedGeneration)
	}
	noteIssueWrite(ctx, issue.Key)
	// A hold whose origin the record does not know (Hold.From "") writes held_from as null, as the
	// release before it left the hold, and never the empty text, which names no phase the table
	// takes; the trigger issues_hold_reason_follows_hold keeps its reason while the issue stands in
	// held (store migration 20261207052831_step_runs).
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
		// The wait holds the start of one task of this row's run: its owner is a task of this issue
		// at this generation, which the row's own key and generation name again when it is read
		// (scanIssue). A write that opens another generation clears the wait with its owner
		// (Issue.SetChildrenWait), so a wait carried over to it, which would name a task of the
		// same name at the new generation on its read, is refused here, before anything is written.
		if owner := wait.Owner; owner.zero() || owner.issue != issue.Key || owner.generation != issue.Generation {
			return "", fmt.Errorf("put issue %s at generation %d: its wait on its children holds the start of task %q of %q at generation %d, and a wait holds the start of a task of its own issue's generation alone",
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
	// The priority is written as Dispatch's own level, the record's Priority.Level, null for
	// NoPriority, as issueColumns reads it back, and the resolved priority beside it the same way,
	// with resolved_known and priority_from: its level is null wherever Dispatch sent none, as the
	// column's check holds it.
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
	// Before the upsert, read the existing row with `for update` so concurrent writers serialize on
	// it: always the priority columns, which say whether the write moves the gateway class, so
	// whether the upsert raises gateway_class_seq and a gateway_class row is queued, and with the
	// state events on (PublishState), the observed columns in that same read
	// (lockedIssueBeforeWrite). The read and the upsert are two statements on purpose: in one
	// statement the old row is read only while a CTE that locks it runs ahead of the upsert, and
	// Postgres keeps no such order on its own — read after the upsert, the CTE skips the row the
	// upsert replaced and answers no row, so the write would read as a first write with no error.
	// The upsert returns the observed columns as Postgres stores them — its times at microseconds —
	// and the transaction's own time, now(), read with the write since the store has no clock.
	state := s.state.Load()
	before, err := lockedIssueBeforeWrite(ctx, tx, issue.Key, state != nil)
	if err != nil {
		return "", fmt.Errorf("put issue %s: read the existing row: %w", issue.Key, err)
	}
	writtenHigh := issue.StartsNow()
	raiseGatewaySeq := before.existed && before.high != writtenHigh
	args = append(args, raiseGatewaySeq, issue.NextChangeRequestID)
	var due time.Time
	after, err := scanObservedIssue(tx.QueryRow(ctx, string(putIssueSQL), args...), &due)
	if err != nil {
		return "", fmt.Errorf("put issue %s: %w", issue.Key, err)
	}
	var gatewayKey string
	if (!before.existed && writtenHigh) || raiseGatewaySeq {
		target := GatewayClass{Issue: issue.Key}
		row, err := NewOutboxRow(GatewayClassKey(issue.Project, target), target, due)
		if err != nil {
			return "", fmt.Errorf("put issue %s: build its gateway-class row: %w", issue.Key, err)
		}
		if err := s.Enqueue(ctx, tx, row); err != nil {
			return "", fmt.Errorf("put issue %s: queue its gateway-class row: %w", issue.Key, err)
		}
		gatewayKey = row.Issue
	}
	if state == nil {
		return gatewayKey, nil
	}
	changes, err := issueChanges(before.observed, after)
	if err != nil {
		return "", fmt.Errorf("put issue %s: %w", issue.Key, err)
	}
	if err := s.queueStateChange(ctx, tx, state, issue.Project, issue.Key, changes, due); err != nil {
		return "", err
	}
	return gatewayKey, nil
}

// issueBeforeWrite is what PutStanding reads from the locked existing issues row before its upsert:
// whether a row existed, its gateway class (Issue.StartsNow), and, when state events are on, what
// Dispatch observes of it (IssueObservation).
type issueBeforeWrite struct {
	existed  bool
	high     bool
	observed *IssueObservation
}

// lockedIssueBeforeWrite locks the issues row of key (`for update`) until tx ends and reads its
// priority columns; when withObserved is true it reads observedIssueColumns in the same statement
// so PutStanding never issues a second lock read.
func lockedIssueBeforeWrite(ctx context.Context, tx pgx.Tx, key string, withObserved bool) (issueBeforeWrite, error) {
	var priority, resolvedPriority *int
	var resolvedKnown bool
	var observed *IssueObservation
	var err error
	if withObserved {
		var obs IssueObservation
		row := tx.QueryRow(ctx, "select "+observedIssueColumns+", priority, resolved_known, resolved_priority from issues where key = $1 for update", key)
		obs, err = scanObservedIssue(row, &priority, &resolvedKnown, &resolvedPriority)
		observed = &obs
	} else {
		err = tx.QueryRow(ctx, "select priority, resolved_known, resolved_priority from issues where key = $1 for update", key).
			Scan(&priority, &resolvedKnown, &resolvedPriority)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return issueBeforeWrite{}, nil
	}
	if err != nil {
		return issueBeforeWrite{}, err
	}
	own, _ := DispatchPriority(priority)
	resolved, _ := DispatchPriority(resolvedPriority)
	high := (Issue{Priority: own, Resolved: Resolved{Priority: resolved, Known: resolvedKnown}}).StartsNow()
	return issueBeforeWrite{existed: true, high: high, observed: observed}, nil
}

// SetObservedCloseWaits writes the decision after its inputs have been written.
// A null column still needs its first evaluation but is the same as false on the wire.
func (s *Postgres) SetObservedCloseWaits(ctx context.Context, tx pgx.Tx, key string, waits bool, requester string) error {
	var due time.Time
	var before bool
	var priorRequester string
	var project string
	err := tx.QueryRow(ctx, `with prior as (
		select observed_close_waits, observed_close_wait_requester from issues where key = $1 and
			(observed_close_waits is distinct from $2 or observed_close_wait_requester is distinct from nullif($3, ''))
		for update
	) update issues set observed_close_waits = $2, observed_close_wait_requester = nullif($3, '') from prior where key = $1
		returning issues.project, coalesce(prior.observed_close_waits, false), coalesce(prior.observed_close_wait_requester, ''), now()`,
		key, waits, requester).Scan(&project, &before, &priorRequester, &due)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("record whether the close of %s waits: %w", key, err)
	}
	state := s.state.Load()
	if state == nil || before == waits && priorRequester == requester {
		return nil
	}
	changes := make([]StateFieldChange, 0, 2)
	if before != waits {
		changes = append(changes, StateFieldChange{Field: StateFieldCloseWaits, Old: closeWaitsValue(before), New: closeWaitsValue(waits)})
	}
	if priorRequester != requester {
		changes = append(changes, StateFieldChange{Field: StateFieldCloseWaitRequester,
			Old: closeWaitRequesterValue(priorRequester), New: closeWaitRequesterValue(requester)})
	}
	return s.queueStateChange(ctx, tx, state, project, key, changes, due)
}

// CloseWaitInput is the issue-row input of the status guard and observed close decision.
// The two merge identities name pull requests; the decision does not read their heads,
// bases, or times from the issue row.
type CloseWaitInput struct {
	Key, Tree, Project    string
	Phase                 phase.Phase
	HoldReason            HoldReason
	Status                string
	Generation            uint64
	MergeNumber           int
	MergeRepo             string
	NextChange            uint64
	NextChangeFollows     int
	NextChangeFollowsRepo string
	NextChangeRequestID   int64
}

func CloseWaitInputOf(issue Issue) CloseWaitInput {
	var reason HoldReason
	if issue.Hold != nil {
		reason = issue.Hold.Reason
	}
	return CloseWaitInput{
		Key: issue.Key, Tree: issue.Tree, Project: issue.Project, Phase: issue.Phase, HoldReason: reason, Status: issue.Status,
		Generation: issue.Generation, MergeNumber: issue.Merge.Number, MergeRepo: issue.Merge.Repo,
		NextChange: issue.NextChange, NextChangeFollows: issue.NextChangeFollows,
		NextChangeFollowsRepo: issue.NextChangeFollowsRepo, NextChangeRequestID: issue.NextChangeRequestID,
	}
}

func (i CloseWaitInput) OnNextChange() bool {
	return onNextChange(i.NextChange, i.Generation)
}

const closeWaitInputColumns = `key, tree, project, phase, coalesce(hold_reason, ''), generation, status, coalesce(merge_number, 0),
	coalesce(merge_repo, ''), coalesce(next_change, 0), coalesce(next_change_follows, 0),
	coalesce(next_change_follows_repo, ''), coalesce(next_change_request_id, 0)`

func scanCloseWaitInput(row pgx.Row) (CloseWaitInput, error) {
	var input CloseWaitInput
	err := row.Scan(&input.Key, &input.Tree, &input.Project, &input.Phase, &input.HoldReason, &input.Generation, &input.Status,
		&input.MergeNumber, &input.MergeRepo, &input.NextChange, &input.NextChangeFollows,
		&input.NextChangeFollowsRepo, &input.NextChangeRequestID)
	return input, err
}

func (s *Postgres) CloseWaitInput(ctx context.Context, tx pgx.Tx, key string) (*CloseWaitInput, error) {
	input, err := scanCloseWaitInput(tx.QueryRow(ctx, "select "+closeWaitInputColumns+" from issues where key = $1", key))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read close decision input for %s: %w", key, err)
	}
	return &input, nil
}

// IssuesForCloseWaitBackfill rechecks old observations too: writes before the observer was
// installed can leave them stale. A done issue never waits, so skip it only if its stored
// decision already says it does not wait and names no requester.
func (s *Postgres) IssuesForCloseWaitBackfill(ctx context.Context, tx pgx.Tx, project string) ([]CloseWaitInput, error) {
	rows, err := tx.Query(ctx, "select "+closeWaitInputColumns+
		` from issues where project = $1
		and not (phase = 'done' and observed_close_waits is false and observed_close_wait_requester is null)
		order by key`, project)
	if err != nil {
		return nil, fmt.Errorf("read close decision inputs for project %s: %w", project, err)
	}
	inputs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (CloseWaitInput, error) {
		return scanCloseWaitInput(row)
	})
	if err != nil {
		return nil, fmt.Errorf("read close decision inputs for project %s: %w", project, err)
	}
	return inputs, nil
}

// MarkIssueMoved records at as when the daemon last saw key move. It is the one writer of
// moved_at: PutStanding names the column nowhere, so the write sites can hold a copy of the issue
// read before their own fact and still record that fact's movement.
//
// The statement is monotone — `moved_at <= $2` — so a time at or before the recorded one changes
// no row. The facts that move an issue do not arrive in the order they were made: a GitHub
// webhook can be delivered behind a later one, a boot applies a listing beside live events, and
// a redelivery replays a fact the record already took. Without the condition any of those would
// take the record back to an older moment, and a tree would read as quieter than it is, which is
// the one error this measure must not make.
//
// A key with no record matches no row and writes nothing, which is right: a fact of an issue the
// daemon does not run moves nothing, and the caller has no record to tell apart from a stale
// one. The write is the caller's own transaction, so the movement commits with the fact that
// made it or with neither.
func (s *Postgres) MarkIssueMoved(ctx context.Context, tx pgx.Tx, key string, at time.Time) error {
	tag, err := tx.Exec(ctx, "update issues set moved_at = $2 where key = $1 and moved_at <= $2", key, at)
	if err != nil {
		return fmt.Errorf("mark issue %s moved at %s: %w", key, at, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

// MarkHoldBegan records at as when key's hold began (Hold.Since), the time the slots reading
// dates a held holder by. It is the one writer of issue_holds, and its callers are the engine's
// four moves of an issue into held from a phase that is not held (workflow's holdBegan): a failed
// claim's hold (claimFailed), the stop of a task (stopTask), a parent's hold before its retro
// (holdBeforeRetro) and the move of a task that leaves the issue held for another task's hold
// (arrive), each in the transaction that writes the hold. A later hold of the same issue replaces
// the time, so the row always dates the hold the issue stands in, and a hold's end deletes nothing,
// since an issue that is not held never reads the row (issueColumns). The row goes with its issue
// (issue_holds' foreign key), and a key with no record has no row to hold and fails the write.
func (s *Postgres) MarkHoldBegan(ctx context.Context, tx pgx.Tx, key string, at time.Time) error {
	if _, err := tx.Exec(ctx, `insert into issue_holds (issue, held_at) values ($1, $2)
		on conflict (issue) do update set held_at = excluded.held_at`, key, at); err != nil {
		return fmt.Errorf("mark the hold of %s begun at %s: %w", key, at, err)
	}
	return nil
}

// MarkTreeStalledTold records at as the movement the daemon told root's tree stopped for. It is
// the one writer of tree_stalled_told_at: PutStanding names the column nowhere, so the pass can
// hold a copy of the root read before the telling and still mark it.
//
// The write is not monotone, unlike MarkIssueMoved's, because the column is not a movement of
// the tree but the movement a notice was written for. The rule writes it only where it has
// just told the controller of a tree whose newest movement stands after the mark (admit's
// tellStalledTrees), so every write carries the row forwards; a statement that compared the
// two would say the same thing in SQL and hide the rule's own condition.
//
// A key with no record matches no row and writes nothing. The write is the caller's own
// transaction, so the mark commits with the notice it was written for or with neither: a stall
// told to nobody is a stall the next pass tells.
func (s *Postgres) MarkTreeStalledTold(ctx context.Context, tx pgx.Tx, root string, at time.Time) error {
	tag, err := tx.Exec(ctx, "update issues set tree_stalled_told_at = $2 where key = $1", root, at)
	if err != nil {
		return fmt.Errorf("mark the tree of %s told stalled at %s: %w", root, at, err)
	}
	noteRowsWritten(ctx, tag)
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
	pg.TouchIssue(ctx, key)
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
	pg.TouchIssue(ctx, key)
	return nil
}

// CorrectIssueRepository's one statement matches only a row that is on another repository, so a
// pass that reads the same correction twice writes nothing the second time: the repository the
// record held is kept once, as repo_before, rather than being overwritten with the new one by a
// repeat. The row's current repo is read into repo_before in the same statement that writes the
// new one, because every expression of an update reads the row as it stands. Nor does it match a
// row that holds no repository (Issue.Unfilled): that row is the backfill's to fill, and a
// correction of it would record the issue leaving a repository it never held.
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
	if tag.RowsAffected() != 0 {
		pg.TouchIssue(ctx, key)
	}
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

// OweMembers and ClearMembersOwed are the two writers of members_owed: PutStanding names the column
// nowhere, so a copy of the root read before either never writes it back. A key with no record
// matches no row and writes nothing.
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

// RecordClaimLeft is the one writer of claim_left: PutStanding names the column nowhere, so a copy
// of the issue read before a claim release wrote its entry never writes it away or writes an older
// one back. A nil entry writes null, which clears it. The statement matches the row only where it
// changes the entry, so a clear of an issue that holds none writes nothing, while an entry always
// differs from the one before it, since its `at` moves. A key with no record matches no row and
// writes nothing. The column is no observed column (observedIssueColumns), so the write queues no
// state change. It keeps the record mark as every writer of an issues row does where its statement
// matches a row, and names no issue among IssuesWritten, since the end of a step's run reads
// nothing of it.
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
