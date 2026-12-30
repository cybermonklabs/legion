package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/stateevent"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

const maxInt64 = uint64(^uint64(0) >> 1)

type builtSQL string

type Postgres struct {
	state atomic.Pointer[statePublication]
}

type statePublication struct {
	run    string
	queued func(ctx context.Context)
}

var _ Store = (*Postgres)(nil)

func NewStore() *Postgres { return &Postgres{} }

func (s *Postgres) PublishState(run string, queued func(ctx context.Context)) {
	if queued == nil {
		queued = func(context.Context) {}
	}
	s.state.Store(&statePublication{run: run, queued: queued})
}

func (s *Postgres) StatePublished() bool { return s.state.Load() != nil }

var judgedTables = []string{"issues", "issue_holds", "slots", "slot_waits", "tree_lifecycles", "design_gates", "outbox",
	"dispatch_issues", "dispatch_claims", "issue_plans", "plan_tasks", "retained_task_roles", "claims", "step_starts", "admission_rank",
	"dispatch_recovery_generations", "dispatch_recovery_rows", "admission_blockers"}

func (s *Postgres) JudgedWrites(ctx context.Context, tx pgx.Tx) (count int64, ok bool, err error) {
	if err = tx.QueryRow(ctx, `select current_setting('track_counts')::boolean,
			coalesce(sum(pg_stat_get_xact_tuples_inserted(t) + pg_stat_get_xact_tuples_updated(t) + pg_stat_get_xact_tuples_deleted(t)), 0)::bigint
		from unnest($1::regclass[]) as t`, judgedTables).Scan(&ok, &count); err != nil {
		return 0, false, fmt.Errorf("count the rows this transaction wrote to what an admission judgement reads: %w", err)
	}
	if !ok {
		return 0, false, nil
	}
	return count, true, nil
}

func (s *Postgres) MarkProcessed(ctx context.Context, tx pgx.Tx, source, eventID string) (bool, error) {
	tag, err := tx.Exec(ctx, markProcessed, source, eventID)
	if err != nil {
		return false, fmt.Errorf("mark %s event %s processed: %w", source, eventID, err)
	}
	return tag.RowsAffected() == 1, nil
}

func (s *Postgres) ForgetProcessed(ctx context.Context, tx pgx.Tx, source, eventID string) error {
	if _, err := tx.Exec(ctx, forgetProcessed, source, eventID); err != nil {
		return fmt.Errorf("forget processed event %s/%s: %w", source, eventID, err)
	}
	return nil
}

func (s *Postgres) Processed(ctx context.Context, tx pgx.Tx, source, eventID string) (bool, error) {
	var marked bool
	if err := tx.QueryRow(ctx, "select exists (select 1 from processed_events where source = $1 and event_id = $2)",
		source, eventID).Scan(&marked); err != nil {
		return false, fmt.Errorf("read whether %s event %s is processed: %w", source, eventID, err)
	}
	return marked, nil
}

func (s *Postgres) ProcessedOf(ctx context.Context, tx pgx.Tx, source string, eventIDs []string) ([]string, error) {
	rows, err := tx.Query(ctx, `select event_id from processed_events where source = $1 and event_id = any($2::text[])`, source, eventIDs)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

var issueColumns = builtSQL(`key, tree, project, title, parent, phase, issues.issue_state, generation, status, rank, handed_over, taken_back, linger_until, held_from, last_dispatch_seq, coalesce(hold_reason, ''), dispatch_status, repo, default_branch, github_repo, repo_before, repo_corrected_at, repo_change_pending, repo_change_reason, awaiting_ask, awaiting_gate_version, coalesce(awaiting_artifact, ''), awaiting_answered_at, coalesce(awaiting_answered_by, ''), coalesce(awaiting_answered_detail, ''), coalesce(awaiting_answered_document_at = awaiting_answered_at, false), coalesce(awaiting_answered_version, 0), coalesce(awaiting_answered_artifact, ''), coalesce(awaiting_answered_step, ''), awaiting_since_seq, awaiting_since, handout_seq, coalesce(declared_seq, 0), declared_at, nullif(ancestry, '{}'), handed_over_from, coalesce(told_parent, ''), moved_at, released_for_wait_at, coalesce(view_of, ''), children_wait_start, children_wait_task, children_wait_reason, children_wait_since, nullif(children_wait_children, '{}'), children_waited_at, members_owed, priority, resolved_known, resolved_priority, priority_from, ` +
	`coalesce(merge_number, 0), coalesce(merge_head, ''), merge_head_confirmed, coalesce(merge_sha, ''), coalesce(merge_base, ''), coalesce(merge_repo, ''), merged_at, ` +
	`close_wait_since, close_wait, closed_on_checks_at, coalesce(next_change, 0), coalesce(next_change_follows, 0), coalesce(next_change_follows_repo, ''), coalesce(next_change_start_number, 0), coalesce(next_change_start_base, ''), coalesce(next_change_start_head, ''), next_changes, merger_completion_owed, standing_told_at, ` + string(observedStepRoleColumn) + `, tree_generation, readmitted_generation, readmitted_seq, todo_move_seq, children_wait_readmission, children_wait_owner, claim_left, ` +
	`children_wait_pull_known, children_wait_pull_repo, children_wait_pull_number, ` +
	`slot_binding_tree, slot_binding_generation, slot_binding_task, slot_binding_pr, slot_binding_entry, ` +
	`slot_binding_head, slot_binding_at, slot_binding_owed, ` +
	`case when held_from is not null then (select held_at from issue_holds where issue_holds.issue = issues.key) end, ` +
	pods.JoinedReviewColumn("issues.key", "issues.generation") + `, ` +
	pods.RunningColumn("issues.key", "issues.generation") + `, stopped_by, stop_seq, priority_seq, row_version, resumed_goal_spec`)

var observedStepRoleColumn = builtSQL(`case when ` + standsAtStepSQL("issues") + ` then ` +
	stepRoleSQL("issues.key", "issues.generation") + ` else '' end`)

var issueByKeySQL builtSQL = "select " + issueColumns + " from issues where key = $1"

var issuesSQL builtSQL = "select " + issueColumns + " from issues order by key"

var projectIssuesSQL builtSQL = "select " + issueColumns + " from issues where project = $1 order by key"

var liveIssuesSQL builtSQL = "select " + issueColumns + ` from issues
		where project = $1 and (phase <> 'done' or status = 'todo')
		union all select ` + issueColumns + ` from issues
		where project = $1 and phase = 'done' and status <> 'todo' and key in (select issue from slots)
		order by key`

var publicationIssuesSQL builtSQL = `select ` + issueColumns + ` from issues
	where project = $1 and (dispatch_status <> 'done' or key in
		(select tree from issues where project = $1 and dispatch_status <> 'done'))
	order by key`

var issuesOfSQL builtSQL = "select " + issueColumns + " from issues where project = $1 and key = any($2) order by key"

var issuesByKeySQL builtSQL = "select " + issueColumns + " from issues where key = any($1) order by key"

var ancestorsOfSQL builtSQL = `with recursive chain as (
			select key, parent from issues where project = $1 and key = any($2)
			union
			select above.key, above.parent from issues above
				join chain on above.key = chain.parent and above.project = $1
		)
		select ` + issueColumns + ` from issues where project = $1 and key in (select key from chain) order by key`

// rootsBeneathSQL follows parent links through this daemon's records from $2 and from each key of
// $3, the descendants of $2 a walk of Dispatch's children read (WithDispatchDescendants), so a tree
// beneath an issue this daemon does not record is reached as well.
var rootsBeneathSQL builtSQL = `with recursive below as (
			select key from issues where project = $1 and (parent = $2 or key = any($3))
			union
			select under.key from issues under
				join below on under.parent = below.key and under.project = $1
		)
		select ` + issueColumns + ` from issues where project = $1 and key = tree and key in (select key from below) order by key`

var queuedRootsUnderSQL builtSQL = "select " + issueColumns + ` from issues
		where status = 'todo' and handed_over and key = tree and $1 = any(ancestry)
		order by key`

var slottedIssuesSQL builtSQL = `select ` + issueColumns + ` from issues
		join (select index, issue from slots) slot (slot_index, slot_issue) on slot.slot_issue = issues.key
		where issues.project = $1 order by slot.slot_index, slot.slot_issue`

var putIssueSQL = builtSQL(`insert into issues (key, tree, project, title, parent, phase, generation, status, rank, handed_over, taken_back, linger_until, held_from, last_dispatch_seq, hold_reason, dispatch_status, repo, default_branch, github_repo,
		awaiting_ask, awaiting_gate_version, awaiting_artifact, awaiting_answered_at, awaiting_answered_by, awaiting_answered_detail, awaiting_since_seq, awaiting_since,
		ancestry, handed_over_from, told_parent, awaiting_answered_version, awaiting_answered_document_at, awaiting_answered_artifact, awaiting_answered_step, view_of,
		children_wait_start, children_wait_task, children_wait_reason, children_wait_since, children_wait_children, children_waited_at, priority,
		resolved_known, resolved_priority, priority_from,
		close_wait_since, close_wait, closed_on_checks_at, next_change, next_change_follows, next_changes, merger_completion_owed, standing_told_at, tree_generation,
		observed_step_role, readmitted_generation, readmitted_seq, children_wait_readmission, issue_state, next_change_follows_repo,
		next_change_start_number, next_change_start_base, next_change_start_head, children_wait_owner,
		children_wait_pull_known, children_wait_pull_repo, children_wait_pull_number, newest_next_change, todo_move_seq, priority_seq, resumed_goal_spec)
		values ($1, $2, $3, $4, $5, $6::text, $7, $8, $9, $10, $11, $12, $13::text, $14,
		nullif($15::text, ''), $16, $17, $18, $19, $20, $21, $22, $23, nullif($24::text, ''), nullif($25::text, ''), $26, $27,
		coalesce($28::text[], '{}'), $29, nullif($30::text, ''), nullif($31::integer, 0), $32, nullif($33::text, ''), nullif($34::text, ''), nullif($35::text, ''),
		$36, $37, $38, $39, nullif($40::text[], '{}'), $41, $42, $43, $44, $45, $46, $47, $48, nullif($49::bigint, 0), nullif($50::integer, 0), $51, $52, $53,
		coalesce(nullif($55::bigint, 0), $7),
		case when $54::boolean then ` + stepRoleSQL("$1", "$7") + ` else '' end, $56, $57, $58, $59, nullif($60::text, ''),
		nullif($61::integer, 0), case when $61::integer > 0 then nullif($62::text, '') end, case when $61::integer > 0 then nullif($63::text, '') end,
		$64::text, $65::boolean, $66::text, $67::integer, $49::bigint, case when $16::text = 'todo' then $69::bigint else 0 end, $70, $71::text)
		on conflict (key) do update set tree = excluded.tree, project = excluded.project, title = excluded.title,
		parent = excluded.parent, phase = excluded.phase, generation = excluded.generation,
		status = excluded.status, rank = excluded.rank, handed_over = excluded.handed_over, taken_back = excluded.taken_back,
		linger_until = excluded.linger_until,
		held_from = excluded.held_from, last_dispatch_seq = excluded.last_dispatch_seq,
		hold_reason = excluded.hold_reason, dispatch_status = excluded.dispatch_status,
		awaiting_ask = excluded.awaiting_ask, awaiting_gate_version = excluded.awaiting_gate_version,
		awaiting_artifact = excluded.awaiting_artifact,
		awaiting_answered_at = excluded.awaiting_answered_at, awaiting_answered_by = excluded.awaiting_answered_by,
		awaiting_answered_detail = excluded.awaiting_answered_detail,
		awaiting_answered_version = excluded.awaiting_answered_version, awaiting_answered_document_at = excluded.awaiting_answered_document_at,
		awaiting_answered_artifact = excluded.awaiting_answered_artifact, awaiting_answered_step = excluded.awaiting_answered_step,
		awaiting_since_seq = excluded.awaiting_since_seq, awaiting_since = excluded.awaiting_since,
		ancestry = excluded.ancestry, handed_over_from = excluded.handed_over_from, told_parent = excluded.told_parent,
		view_of = excluded.view_of,
		children_wait_start = excluded.children_wait_start, children_wait_task = excluded.children_wait_task,
		children_wait_reason = excluded.children_wait_reason, children_wait_since = excluded.children_wait_since,
		children_wait_children = excluded.children_wait_children, children_waited_at = excluded.children_waited_at,
		priority = excluded.priority, resolved_known = excluded.resolved_known, resolved_priority = excluded.resolved_priority,
		priority_from = excluded.priority_from, priority_seq = excluded.priority_seq,
		close_wait_since = excluded.close_wait_since, close_wait = excluded.close_wait, closed_on_checks_at = excluded.closed_on_checks_at,
		next_change = excluded.next_change, next_change_follows = excluded.next_change_follows,
		next_change_follows_repo = excluded.next_change_follows_repo, next_changes = excluded.next_changes,
		newest_next_change = greatest(issues.newest_next_change, excluded.newest_next_change),
		merger_completion_owed = excluded.merger_completion_owed,
		standing_told_at = excluded.standing_told_at,
		tree_generation = case when issues.tree = excluded.tree then issues.tree_generation else excluded.generation end,
		observed_step_role = excluded.observed_step_role,
		readmitted_generation = excluded.readmitted_generation,
		readmitted_seq = excluded.readmitted_seq,
		todo_move_seq = case when excluded.dispatch_status is distinct from 'todo' then 0
			when issues.dispatch_status = 'todo' then greatest(issues.todo_move_seq, excluded.todo_move_seq) else excluded.todo_move_seq end,
		children_wait_readmission = excluded.children_wait_readmission,
		issue_state = excluded.issue_state, children_wait_owner = excluded.children_wait_owner,
		children_wait_pull_known = excluded.children_wait_pull_known, children_wait_pull_repo = excluded.children_wait_pull_repo,
		children_wait_pull_number = excluded.children_wait_pull_number,
		row_version = issues.row_version + 1,
		resumed_goal_spec = excluded.resumed_goal_spec,
		gateway_class_seq = case when $68::boolean then issues.gateway_class_seq + 1 else issues.gateway_class_seq end
		returning ` + observedIssueColumns + `, now()`)

func (s *Postgres) queueStateChange(ctx context.Context, tx pgx.Tx, state *statePublication, project, issue string, changes []StateFieldChange, due time.Time) error {
	if len(changes) == 0 {
		return nil
	}
	if err := s.EnqueueStateChange(ctx, tx, stateevent.Change{Project: project, Run: state.run, Issue: issue, Changes: changes}, due); err != nil {
		return err
	}
	state.queued(ctx)
	return nil
}

func (s *Postgres) EnqueueStateChange(ctx context.Context, tx pgx.Tx, change stateevent.Change, due time.Time) error {
	row, err := NewOutboxRow(change.Project, StateChange(change), due)
	if err != nil {
		return fmt.Errorf("queue the state change of %s: %w", change.Issue, err)
	}
	return s.Enqueue(ctx, tx, row)
}

var unfilledIssuesSQL builtSQL = "select " + issueColumns + " from issues where project = $1 and (repo = '' or default_branch = '') order by key"

var unnamedIssuesSQL builtSQL = "select " + issueColumns + " from issues where project = $1 and repo <> '' and github_repo = '' order by key"

var handedOffSQL = builtSQL(("select issue.*, " + planTaskColumns +
	", run.kind, run.place, run.starts, run.pr_repo, run.pr_number, f.handoff_commit, steps.roles, steps.keys" +
	" from (select " + string(issueColumns) + " from issues where project = $1 and github_repo <> '') issue") +
	(" join plan_tasks on plan_tasks.issue = issue.key and plan_tasks.generation = issue.generation" +
		" join lateral (select r.kind, r.place, r.starts, r.role, r.pr_repo, r.pr_number, r.started_at from retained_runs r" +
		" where r.issue = plan_tasks.issue and r.generation = plan_tasks.generation and r.task = plan_tasks.task" +
		" and r.kind = plan_tasks.running_kind and r.place = (plan_tasks.progress).position order by r.starts desc limit 1) run on true" +
		" join retained_phases f on f.issue = plan_tasks.issue and f.role = " + runRoleSQL("run") +
		" and f.step_task = plan_tasks.task and f.step_place = run.place") +
	(" join lateral (select coalesce(array_agg(s.role order by s.position), '{}') roles," +
		" coalesce(array_agg(s.agent_key order by s.position), '{}') keys from retained_roles s where s.issue = plan_tasks.issue" +
		" and s.generation = plan_tasks.generation and s.task = plan_tasks.task) steps on true") +
	(" where plan_tasks.state = '" + string(TaskRunning) + "' and plan_tasks.running_kind = '" + PlaceStep + "'" +
		" and plan_tasks.step_wait = '" + string(StepWaitNone) + "' and " + runRoleSQL("run") + " = '" + string(claim.RoleImplementer) + "'" +
		" and f.handoff_commit <> '' and (f.completed_at = $2 or run.started_at is null or f.completed_at >= run.started_at)" +
		" order by issue.key, plan_tasks.task"))

func scanIssue(row scanner) (*Issue, error) {
	var issue Issue
	var phaseValue string
	var generation int64
	var heldFrom *string
	var holdReason string
	var awaitingAsk *string
	var awaitingGate *int
	var awaitingArtifact string
	var answeredAt *time.Time
	var answeredBy, answeredDetail string
	var answeredFenced bool
	var answeredDocument AnsweredDocument
	var answeredStep string
	var repoBefore, repoChangePending, repoChangeReason string
	var sinceSeq *int64
	var since, declaredAt, repoCorrectedAt, releasedForWaitAt, childrenWaitSince, childrenWaitedAt, heldSince *time.Time
	var childrenWaitStart, childrenWaitTask, childrenWaitReason, childrenWaitOwner *string
	var childrenWaitChildren []string
	var childrenWaitPull PullRequestSnapshot
	var priority, resolvedPriority *int
	var claimLeft, running []byte
	var observedStepRole string
	var mergedAt *time.Time
	var closeWait, childrenWaitReadmission []byte
	var nextChange, treeGeneration, readmittedGeneration int64
	var bindingTree, bindingTask, bindingHead *string
	var bindingGeneration, bindingEntry *int64
	var bindingPR *int
	var bindingAt *time.Time
	var bindingOwed *bool
	if err := row.Scan(&issue.Key, &issue.Tree, &issue.Project, &issue.Title, &issue.Parent, &phaseValue, &issue.OwnState, &generation, &issue.Status,
		&issue.Rank, &issue.HandedOver, &issue.TakenBack, &issue.LingerUntil, &heldFrom, &issue.LastDispatchSeq, &holdReason, &issue.DispatchStatus,
		&issue.Repo, &issue.DefaultBranch, &issue.GitHubRepo, &repoBefore, &repoCorrectedAt, &repoChangePending, &repoChangeReason,
		&awaitingAsk, &awaitingGate, &awaitingArtifact, &answeredAt, &answeredBy, &answeredDetail,
		&answeredFenced, &answeredDocument.Version, &answeredDocument.Artifact, &answeredStep,
		&sinceSeq, &since, &issue.HandoutSeq, &issue.DeclaredSeq, &declaredAt, &issue.Ancestry, &issue.HandedOverFrom,
		&issue.ToldParent, &issue.MovedAt, &releasedForWaitAt,
		&issue.ViewOf, &childrenWaitStart, &childrenWaitTask, &childrenWaitReason, &childrenWaitSince, &childrenWaitChildren,
		&childrenWaitedAt, &issue.MembersOwed, &priority, &issue.Resolved.Known, &resolvedPriority, &issue.Resolved.From,
		&issue.Merge.Number, &issue.Merge.Head, &issue.Merge.HeadConfirmed, &issue.Merge.SHA, &issue.Merge.Base, &issue.Merge.Repo, &mergedAt,
		&issue.CloseWaitSince, &closeWait, &issue.ClosedOnChecksAt, &nextChange, &issue.NextChangeFollows, &issue.NextChangeFollowsRepo,
		&issue.NextChangeStart.Number, &issue.NextChangeStart.Base, &issue.NextChangeStart.Head, &issue.NextChanges, &issue.MergerCompletionOwed, &issue.StandingToldAt,
		&observedStepRole, &treeGeneration, &readmittedGeneration, &issue.ReadmittedSeq, &issue.TodoMoveSeq, &childrenWaitReadmission, &childrenWaitOwner, &claimLeft,
		&childrenWaitPull.Known, &childrenWaitPull.Repo, &childrenWaitPull.Number,
		&bindingTree, &bindingGeneration, &bindingTask, &bindingPR, &bindingEntry,
		&bindingHead, &bindingAt, &bindingOwed, &heldSince, &issue.JoinedReviewTasks, &running, &issue.StoppedBy, &issue.StopSeq, &issue.PrioritySeq, &issue.RowVersion, &issue.ResumedGoalSpec); err != nil {
		return nil, err
	}
	issue.Merge.MergedAt = utcOrZero(mergedAt)
	inUTC(issue.CloseWaitSince)
	inUTC(issue.ClosedOnChecksAt)
	inUTC(issue.StandingToldAt)
	if len(closeWait) > 0 {
		issue.CloseWait = json.RawMessage(closeWait)
	}
	if nextChange < 0 {
		return nil, fmt.Errorf("issue %s has negative next change %d: %w", issue.Key, nextChange, ErrIssueUnreadable)
	}
	issue.NextChange = uint64(nextChange)
	if treeGeneration < 0 {
		return nil, fmt.Errorf("issue %s has negative tree generation %d: %w", issue.Key, treeGeneration, ErrIssueUnreadable)
	}
	issue.TreeGeneration = uint64(treeGeneration)
	if readmittedGeneration < 0 {
		return nil, fmt.Errorf("issue %s has negative re-admitted generation %d: %w", issue.Key, readmittedGeneration, ErrIssueUnreadable)
	}
	issue.ReadmittedGeneration = uint64(readmittedGeneration)
	issue.Priority, _ = DispatchPriority(priority)
	issue.Resolved.Priority, _ = DispatchPriority(resolvedPriority)
	if declaredAt != nil {
		issue.DeclaredAt = declaredAt.UTC()
	}
	if repoCorrectedAt != nil {
		issue.RepoCorrection = &RepositoryCorrection{Before: repoBefore, At: repoCorrectedAt.UTC()}
	}
	if repoChangePending != "" {
		issue.RepoChange = &RepositoryChange{Pending: repoChangePending, Reason: repoChangeReason}
	}
	issue.MovedAt = issue.MovedAt.UTC()
	if releasedForWaitAt != nil {
		utc := releasedForWaitAt.UTC()
		issue.ReleasedForWaitAt = &utc
	}
	if bindingTree != nil {
		issue.SlotBinding = &SlotBinding{Tree: *bindingTree, Generation: uint64(*bindingGeneration), Task: *bindingTask,
			PullRequest: *bindingPR, ReviewEntry: *bindingEntry, Head: *bindingHead, ApprovedAt: bindingAt.UTC(), Owed: *bindingOwed}
	}
	if generation < 0 {
		return nil, fmt.Errorf("issue %s has negative generation %d: %w", issue.Key, generation, ErrIssueUnreadable)
	}
	issue.Phase = phase.Phase(phaseValue)
	if heldFrom != nil || issue.Phase == phase.Held {
		issue.Hold = &Hold{Reason: HoldReason(holdReason)}
		if heldFrom != nil {
			issue.Hold.From = phase.Phase(*heldFrom)
		}
		if heldSince != nil {
			utc := heldSince.UTC()
			issue.Hold.Since = &utc
		}
	}
	issue.Awaiting = awaitingOf(awaitingAsk, awaitingGate, awaitingArtifact, answeredAt, answeredBy, answeredDetail, sinceSeq, since)
	if issue.Awaiting != nil && answeredFenced {
		answeredDocument.Step = DesignStep(answeredStep)
		issue.Awaiting.AnsweredDocument = new(answeredDocument)
	}
	if childrenWaitStart != nil {
		if childrenWaitOwner == nil {
			return nil, fmt.Errorf("issue %s's wait on its children names no task whose start it holds: %w", issue.Key, ErrIssueUnreadable)
		}
		owner := TaskID{issue: issue.Key, generation: uint64(generation), id: *childrenWaitOwner}
		wait := ChildrenWait{Owner: owner, Start: phase.Phase(*childrenWaitStart), Children: childrenWaitChildren, TaskPull: childrenWaitPull}
		if childrenWaitTask != nil {
			wait.Task = *childrenWaitTask
		}
		if childrenWaitReason != nil {
			wait.Reason = *childrenWaitReason
		}
		if childrenWaitSince != nil {
			wait.Since = childrenWaitSince.UTC()
		}
		readmission, err := readmissionFrom(childrenWaitReadmission)
		if err != nil {
			return nil, fmt.Errorf("issue %s's wait on its children: %w: %w", issue.Key, err, ErrIssueUnreadable)
		}
		wait.Readmission = readmission
		issue.SetChildrenWait(&wait)
	}
	if childrenWaitedAt != nil {
		utc := childrenWaitedAt.UTC()
		issue.ChildrenWaitedAt = &utc
	}
	if claimLeft != nil {
		var left ClaimLeft
		if err := json.Unmarshal(claimLeft, &left); err != nil {
			return nil, fmt.Errorf("issue %s: decode the claim a release left: %w", issue.Key, err)
		}
		left.At = left.At.UTC()
		issue.ClaimLeft = &left
	}
	issue.Generation = uint64(generation)
	issue.ObservedStepRole = claim.Role(observedStepRole)
	if standsAtStep(StandsAt(issue)) {
		rows, planned, err := pods.DecodeRunning(running)
		if err != nil {
			return nil, fmt.Errorf("issue %s: %w", issue.Key, err)
		}
		issue.Running = issue.besidesChildrenWait(RunningOf(PhaseCopy{Phase: issue.Phase, Hold: issue.Hold}, planned, rows))
	}
	return &issue, nil
}

var (
	runningStepsSQL = builtSQL("select " + pods.RunningColumn("$1::text", "$2::bigint"))
	stoppedStepSQL  = builtSQL("select " + pods.StoppedColumn("$1::text", "$2::bigint"))
)

func (s *Postgres) RunningSteps(ctx context.Context, tx pgx.Tx, issue Issue, stands PhaseCopy) ([]RunningStep, error) {
	rows, planned, err := readStepRows(ctx, tx, runningStepsSQL, "the running steps", issue)
	if err != nil {
		return nil, err
	}
	return issue.besidesChildrenWait(RunningOf(stands, planned, rows)), nil
}

func readStepRows(ctx context.Context, tx pgx.Tx, query builtSQL, what string, issue Issue) ([]pods.RunningRow, bool, error) {
	var raw []byte
	if err := tx.QueryRow(ctx, string(query), issue.Key, int64(issue.Generation)).Scan(&raw); err != nil {
		return nil, false, fmt.Errorf("read %s of %s at generation %d: %w", what, issue.Key, issue.Generation, err)
	}
	rows, planned, err := pods.DecodeRunning(raw)
	if err != nil {
		return nil, false, fmt.Errorf("read %s of %s at generation %d: %w", what, issue.Key, issue.Generation, err)
	}
	return rows, planned, nil
}

func (s *Postgres) StoppedStep(ctx context.Context, tx pgx.Tx, issue Issue, task string) (step RunningStep, ok bool, err error) {
	if task == "" && !HeldFor(issue, HoldTaskStopped) {
		return RunningStep{}, false, nil
	}
	rows, planned, err := readStepRows(ctx, tx, stoppedStepSQL, "the stopped step", issue)
	if err != nil {
		return RunningStep{}, false, err
	}
	if !planned {
		if task != "" {
			return RunningStep{}, false, nil
		}
		standing := RunningOf(PhaseCopy{Phase: issue.Hold.From}, false, nil)
		if len(standing) == 0 {
			return RunningStep{}, false, nil
		}
		return standing[0], true, nil
	}
	for _, row := range rows {
		step := stepOfRow(row)
		if task == "" && step.Phase == issue.Hold.From || task != "" && step.Task == task {
			return step, true, nil
		}
	}
	return RunningStep{}, false, nil
}

func (s *Postgres) TaskActsOf(ctx context.Context, tx pgx.Tx, project string) (map[string]map[string]RunningStep, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	return taskActs(ctx, tx, "every issue of "+project, "i.project = $1", project)
}

// TaskActsOfIssue reads of one issue what TaskActsOf reads of a project.
func (s *Postgres) TaskActsOfIssue(ctx context.Context, tx pgx.Tx, issue string) (map[string]map[string]RunningStep, error) {
	return taskActs(ctx, tx, issue, "i.key = $1", issue)
}

func taskActs(ctx context.Context, tx pgx.Tx, what, of, arg string) (map[string]map[string]RunningStep, error) {
	rows, err := tx.Query(ctx, `select i.key, `+pods.ActsColumn("i.key", "i.generation")+`
		from issues i where `+of+` and exists (
			select 1 from plan_tasks t where t.issue = i.key and t.generation = i.generation and t.running_kind <> ''
		)`, arg)
	if err != nil {
		return nil, fmt.Errorf("list the task acts of %s: %w", what, err)
	}
	defer rows.Close()
	acts := make(map[string]map[string]RunningStep)
	for rows.Next() {
		var key string
		var raw []byte
		if err := rows.Scan(&key, &raw); err != nil {
			return nil, fmt.Errorf("read the task acts of %s: %w", what, err)
		}
		steps, _, err := pods.DecodeRunning(raw)
		if err != nil {
			return nil, fmt.Errorf("decode the task acts of %s: %w", key, err)
		}
		if len(steps) == 0 {
			continue
		}
		byTask := make(map[string]RunningStep, len(steps))
		for _, row := range steps {
			byTask[row.Task] = stepOfRow(row)
		}
		acts[key] = byTask
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the task acts of %s: %w", what, err)
	}
	return acts, nil
}

func WorkingRoles(ctx context.Context, s Store, tx pgx.Tx, issue Issue, p phase.Phase) ([]claim.Role, error) {
	roles := issue.RolesAt(p)
	if StandsAt(issue) != p {
		return roles, nil
	}
	stopped, ok, err := s.StoppedStep(ctx, tx, issue, "")
	if err != nil || !ok {
		return roles, err
	}
	return append(roles, stopped.Role), nil
}

func WorksAt(ctx context.Context, s Store, tx pgx.Tx, issue Issue, p phase.Phase, role claim.Role) (bool, error) {
	roles, err := WorkingRoles(ctx, s, tx, issue, p)
	return slices.Contains(roles, role), err
}

var ErrIssueUnreadable = errors.New("the stored issue record is unreadable")

func keptCounts(row, owner string) string {
	return `(` + row + `.claimed_by is null or not exists (
		select 1 from outbox claimer join issues claimed on claimed.key = claimer.issue
		where claimer.id = ` + row + `.claimed_by and claimed.tree = ` + owner + `.tree))
		and (` + row + `.held_by_claim is null or not exists (
		select 1 from claims holder join pending_task_deliveries held on held.claim_token = holder.token
		where holder.token = ` + row + `.held_by_claim and held.delivery_id = ` + row + `.held_by_delivery
		and held.confirmed_at is null and holder.tree = ` + owner + `.tree))`
}

var (
	keptNameable     = builtSQL(keptCounts("kept", "owner"))
	approvalNameable = builtSQL(keptCounts("readmitted_approvals", "owner"))
)

func (s *Postgres) AddParkedDecision(ctx context.Context, tx pgx.Tx, decision ParkedDecision) error {
	return keepDecision(ctx, tx, decision, true)
}

// OweDecisionAgain keeps a decision that a catch-up told and nobody read. Where the same decision is
// kept again already, it stays as it is, with the row that claims it or the start that holds it.
func (s *Postgres) OweDecisionAgain(ctx context.Context, tx pgx.Tx, decision ParkedDecision) error {
	return keepDecision(ctx, tx, decision, false)
}

func keepDecision(ctx context.Context, tx pgx.Tx, decision ParkedDecision, anew bool) error {
	if _, err := tx.Exec(ctx, `insert into parked_decisions (issue, ref, decision, actor, at, seq, artifact, version)
		values ($1, $2, $3, $4, $5, nullif($6::bigint, 0), $7, nullif($8::integer, 0))
		on conflict (issue, ref) do update set decision = excluded.decision, actor = excluded.actor,
		at = excluded.at, seq = excluded.seq, artifact = excluded.artifact, version = excluded.version,
		claimed_by = null, held_by_claim = null, held_by_delivery = null
		where parked_decisions.at < excluded.at or ($9 and parked_decisions.at = excluded.at)`,
		decision.Issue, decision.Ref, string(decision.Decision), decision.Actor, decision.At, decision.Seq,
		decision.Artifact, decision.Version, anew); err != nil {
		return fmt.Errorf("keep the decision %s on %s: %w", decision.Ref, decision.Issue, err)
	}
	return nil
}

func (s *Postgres) ParkedDecisions(ctx context.Context, tx pgx.Tx, tree string) ([]ParkedDecision, error) {
	return parkedDecisions(ctx, tx, tree, false)
}

func (s *Postgres) UnclaimedKept(ctx context.Context, tx pgx.Tx, tree string) ([]ParkedDecision, KeptApproval, error) {
	if _, err := tx.Exec(ctx, `select 1 from parked_decisions kept join issues owner on owner.key = kept.issue
		where owner.tree = $1 order by kept.issue, kept.ref for update of kept`, tree); err != nil {
		return nil, KeptApproval{}, fmt.Errorf("lock the decisions owed to %s: %w", tree, err)
	}
	if _, err := tx.Exec(ctx, `select 1 from readmitted_approvals where issue = $1 for update`, tree); err != nil {
		return nil, KeptApproval{}, fmt.Errorf("lock the approval kept for %s: %w", tree, err)
	}
	decisions, err := parkedDecisions(ctx, tx, tree, true)
	if err != nil {
		return nil, KeptApproval{}, err
	}
	var approval KeptApproval
	err = tx.QueryRow(ctx, `select step, readmitted_approvals.artifact, approved_version, latest_version from readmitted_approvals
		join issues owner on owner.key = readmitted_approvals.issue
		where readmitted_approvals.issue = $1 and `+string(approvalNameable), tree).Scan(&approval.Step, &approval.Artifact,
		&approval.Approved, &approval.Latest)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, KeptApproval{}, fmt.Errorf("read the approval kept for %s: %w", tree, err)
	}
	// kept for one release: design-gate-rows
	if err == nil && !approval.Step.Valid() {
		approval = KeptApproval{}
	}
	return decisions, approval, nil
}

func parkedDecisions(ctx context.Context, tx pgx.Tx, tree string, nameable bool) ([]ParkedDecision, error) {
	rows, err := tx.Query(ctx, `select kept.issue, kept.ref, kept.decision, kept.actor, kept.at,
		coalesce(kept.seq, 0), kept.artifact, coalesce(kept.version, 0), coalesce(kept.claimed_by, 0),
		coalesce(kept.held_by_claim, ''), coalesce(kept.held_by_delivery, '')
		from parked_decisions kept join issues owner on owner.key = kept.issue
		where owner.tree = $1 and (not $2 or (`+string(keptNameable)+`)) order by kept.at desc, kept.ref`, tree, nameable)
	if err != nil {
		return nil, fmt.Errorf("read the decisions owed to %s: %w", tree, err)
	}
	defer rows.Close()
	var decisions []ParkedDecision
	for rows.Next() {
		var decision ParkedDecision
		if err := rows.Scan(&decision.Issue, &decision.Ref, &decision.Decision, &decision.Actor,
			&decision.At, &decision.Seq, &decision.Artifact, &decision.Version, &decision.ClaimedBy,
			&decision.HeldBy.Claim, &decision.HeldBy.Delivery); err != nil {
			return nil, fmt.Errorf("scan a decision owed to %s: %w", tree, err)
		}
		decisions = append(decisions, decision)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the decisions owed to %s: %w", tree, err)
	}
	return decisions, nil
}

func (s *Postgres) KeepReadmittedApproval(ctx context.Context, tx pgx.Tx, root string, approval KeptApproval) error {
	if _, err := tx.Exec(ctx, `insert into readmitted_approvals (issue, step, artifact, approved_version, latest_version)
		values ($1, $2, $3, $4, $5)
		on conflict (issue) do update set step = excluded.step, artifact = excluded.artifact,
		approved_version = excluded.approved_version, latest_version = excluded.latest_version,
		claimed_by = null, held_by_claim = null, held_by_delivery = null`,
		root, string(approval.Step), approval.Artifact, approval.Approved, approval.Latest); err != nil {
		return fmt.Errorf("keep the approval of %s's %s step at version %d below version %d: %w",
			root, approval.Step, approval.Approved, approval.Latest, err)
	}
	return nil
}

func (s *Postgres) OweApprovalAgain(ctx context.Context, tx pgx.Tx, root string, approval KeptApproval) error {
	if _, err := tx.Exec(ctx, `insert into readmitted_approvals (issue, step, artifact, approved_version, latest_version)
		values ($1, $2, $3, $4, $5)
		on conflict (issue) do nothing`,
		root, string(approval.Step.OrSpec()), approval.Artifact, approval.Approved, approval.Latest); err != nil {
		return fmt.Errorf("owe the approval of %s's %s step at version %d again: %w", root, approval.Step.OrSpec(), approval.Approved, err)
	}
	return nil
}

// DropReadmittedApprovalOf drops the approval kept for root where it is of one of steps.
func (s *Postgres) DropReadmittedApprovalOf(ctx context.Context, tx pgx.Tx, root string, steps []DesignStep) error {
	if _, err := tx.Exec(ctx, "delete from readmitted_approvals where issue = $1 and coalesce(nullif(step, ''), $2) = any($3::text[])",
		root, string(DesignStepSpec), steps); err != nil {
		return fmt.Errorf("drop the approval kept for %s of the steps %v: %w", root, steps, err)
	}
	return nil
}

func (s *Postgres) DropReadmittedApproval(ctx context.Context, tx pgx.Tx, root string) error {
	if _, err := tx.Exec(ctx, "delete from readmitted_approvals where issue = $1", root); err != nil {
		return fmt.Errorf("drop the approval kept for %s: %w", root, err)
	}
	return nil
}

func (s *Postgres) TellChildrenFirst(ctx context.Context, tx pgx.Tx, issue, tree string, generation uint64, at time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `insert into children_first_notices (issue, tree, generation, told_at) values ($1, $2, $3, $4)
		on conflict (issue, tree, generation) do nothing`, issue, tree, int64(generation), at)
	if err != nil {
		return false, fmt.Errorf("mark %s told it waits for its children: %w", issue, err)
	}
	return tag.RowsAffected() == 1, nil
}

func (s *Postgres) ReadmittedApproval(ctx context.Context, tx pgx.Tx, root string) (approved, latest int, err error) {
	err = tx.QueryRow(ctx, "select approved_version, latest_version from readmitted_approvals where issue = $1", root).Scan(&approved, &latest)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, fmt.Errorf("read the approval kept for %s: %w", root, err)
	}
	return approved, latest, nil
}

func keptMarks(kept KeptDecisions) ([]string, []time.Time) {
	refs := make([]string, 0, len(kept.Decisions))
	at := make([]time.Time, 0, len(kept.Decisions))
	for _, named := range kept.Decisions {
		refs = append(refs, named.Ref)
		at = append(at, named.At)
	}
	return refs, at
}

func (s *Postgres) ClaimKeptDecisions(ctx context.Context, tx pgx.Tx, tree string, kept KeptDecisions, row int64) error {
	if len(kept.Decisions) > 0 {
		refs, at := keptMarks(kept)
		claimed, err := tx.Exec(ctx, `update parked_decisions kept set claimed_by = $4, held_by_claim = null, held_by_delivery = null
			from unnest($2::text[], $3::timestamptz[]) as named (ref, at), issues owner
			where owner.key = kept.issue and owner.tree = $1 and kept.ref = named.ref
			and kept.at = named.at and `+string(keptNameable), tree, refs, at, row)
		if err != nil {
			return fmt.Errorf("claim the decisions named to %s for outbox row %d: %w", tree, row, err)
		}
		if claimed.RowsAffected() != int64(len(kept.Decisions)) {
			return fmt.Errorf("outbox row %d names %d decisions owed to %s and could claim %d: a row names only what it claims",
				row, len(kept.Decisions), tree, claimed.RowsAffected())
		}
	}
	if kept.Approved > 0 {
		claimed, err := tx.Exec(ctx, `update readmitted_approvals set claimed_by = $4, held_by_claim = null, held_by_delivery = null
			from issues owner
			where owner.key = readmitted_approvals.issue and readmitted_approvals.issue = $1
			and approved_version = $2 and latest_version = $3 and `+string(approvalNameable),
			tree, kept.Approved, kept.Latest, row)
		if err != nil {
			return fmt.Errorf("claim the approval named to %s for outbox row %d: %w", tree, row, err)
		}
		if claimed.RowsAffected() != 1 {
			return fmt.Errorf("outbox row %d names the approval kept for %s and could not claim it: a row names only what it claims", row, tree)
		}
	}
	return nil
}

func (s *Postgres) MoveKeptClaims(ctx context.Context, tx pgx.Tx, from, to int64) error {
	for _, table := range []string{"parked_decisions", "readmitted_approvals"} {
		if _, err := tx.Exec(ctx, "update "+table+" set claimed_by = $2 where claimed_by = $1", from, to); err != nil {
			return fmt.Errorf("move the claims of outbox row %d to %d: %w", from, to, err)
		}
	}
	return nil
}

func (s *Postgres) ReleaseKeptClaims(ctx context.Context, tx pgx.Tx, row int64) ([]string, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	trees, err := releasedTrees(ctx, tx, `with decisions as (
		update parked_decisions set claimed_by = null where claimed_by = $1 returning issue
	), approvals as (
		update readmitted_approvals set claimed_by = null where claimed_by = $1 returning issue
	), released as (
		select issue from decisions union all select issue from approvals
	)`, row)
	if err != nil {
		return nil, fmt.Errorf("release the claims of outbox row %d: %w", row, err)
	}
	return trees, nil
}

// ReleaseNoticeClaims releases what outbox row source of issue, or a copy of it, claims of named. A
// claim of any other row stands. It locks what is named before it reads the copies: a copy that takes
// the claims over at that moment has either committed, and is read, or finds none left to take.
func (s *Postgres) ReleaseNoticeClaims(ctx context.Context, tx pgx.Tx, issue string, source int64, named KeptDecisions) error {
	if err := treelock.ProjectRead(ctx); err != nil {
		return err
	}
	refs, _ := keptMarks(named)
	if _, err := tx.Exec(ctx, `select 1 from parked_decisions where ref = any($1::text[]) order by issue, ref for update`, refs); err != nil {
		return fmt.Errorf("lock the decisions that the notice of outbox row %d names: %w", source, err)
	}
	if _, err := tx.Exec(ctx, `select 1 from readmitted_approvals where issue = $1 for update`, issue); err != nil {
		return fmt.Errorf("lock the approval that the notice of outbox row %d names: %w", source, err)
	}
	for _, table := range []string{"parked_decisions", "readmitted_approvals"} {
		if _, err := tx.Exec(ctx, `update `+table+` set claimed_by = null where claimed_by in (select id from outbox
			where kind = $1 and issue = $2 and coalesce((payload->>'resend_of')::bigint, id) = $3)`,
			string(OutboxKindNotice), issue, source); err != nil {
			return fmt.Errorf("release the claims of the notice of outbox row %d and its copies: %w", source, err)
		}
	}
	return nil
}

func (s *Postgres) ReleaseHeldDecisions(ctx context.Context, tx pgx.Tx, token claim.Token, delivery string,
	marks []DecisionMark) ([]string, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	if len(marks) == 0 {
		return nil, nil
	}
	refs := make([]string, 0, len(marks))
	for _, mark := range marks {
		refs = append(refs, mark.Ref)
	}
	trees, err := releasedTrees(ctx, tx, `with released as (
		update parked_decisions set held_by_claim = null, held_by_delivery = null
		where held_by_claim = $1 and held_by_delivery = $3 and ref = any($2::text[]) returning issue
	)`, string(token), refs, delivery)
	if err != nil {
		return nil, fmt.Errorf("release what the task %s held for %s names of another tree: %w", delivery, token, err)
	}
	return trees, nil
}

func (s *Postgres) ReleaseHeldApproval(ctx context.Context, tx pgx.Tx, token claim.Token, delivery, tree string,
	approval KeptApproval) error {
	if _, err := tx.Exec(ctx, `update readmitted_approvals set held_by_claim = null, held_by_delivery = null
		where issue = $1 and approved_version = $2 and latest_version = $3 and held_by_claim = $4 and held_by_delivery = $5`,
		tree, approval.Approved, approval.Latest, string(token), delivery); err != nil {
		return fmt.Errorf("release the approval of %s the task %s held for %s names: %w", tree, delivery, token, err)
	}
	return nil
}

func (s *Postgres) HeldKeptRefs(ctx context.Context, tx pgx.Tx, token claim.Token, delivery string) ([]string, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select ref from parked_decisions where held_by_claim = $1 and held_by_delivery = $2`,
		string(token), delivery)
	if err != nil {
		return nil, fmt.Errorf("read what the delivery %s on %s holds: %w", delivery, token, err)
	}
	defer rows.Close()
	var refs []string
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return nil, fmt.Errorf("scan what the delivery %s on %s holds: %w", delivery, token, err)
		}
		refs = append(refs, ref)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read what the delivery %s on %s holds: %w", delivery, token, err)
	}
	return refs, nil
}

func releasedTrees(ctx context.Context, tx pgx.Tx, release string, args ...any) ([]string, error) {
	rows, err := tx.Query(ctx, release+`
		select distinct owner.tree from issues owner
		where owner.key in (select issue from released) order by owner.tree`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var trees []string
	for rows.Next() {
		var tree string
		if err := rows.Scan(&tree); err != nil {
			return nil, err
		}
		trees = append(trees, tree)
	}
	return trees, rows.Err()
}

// ForgetKeptDecisions deletes what outbox row named to tree and answers what it deleted. A decision
// whose issue has left tree, or that another row claims, is not deleted.
func (s *Postgres) ForgetKeptDecisions(ctx context.Context, tx pgx.Tx, tree string, kept KeptDecisions, row int64) (KeptDecisions, error) {
	var forgotten KeptDecisions
	if len(kept.Decisions) > 0 {
		refs, at := keptMarks(kept)
		rows, err := tx.Query(ctx, `delete from parked_decisions kept
			using unnest($2::text[], $3::timestamptz[]) as named (ref, at), issues owner
			where owner.key = kept.issue and owner.tree = $1 and kept.ref = named.ref
			and kept.at = named.at and (kept.claimed_by = $4 or kept.claimed_by is null)
			returning kept.issue, kept.ref`,
			tree, refs, at, row)
		if err != nil {
			return KeptDecisions{}, fmt.Errorf("tell the decisions named to %s: %w", tree, err)
		}
		deleted, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Issue, Ref string }])
		if err != nil {
			return KeptDecisions{}, fmt.Errorf("tell the decisions named to %s: %w", tree, err)
		}
		for _, mark := range kept.Decisions {
			if slices.Contains(deleted, struct{ Issue, Ref string }{mark.Issue, mark.Ref}) {
				forgotten.Decisions = append(forgotten.Decisions, mark)
			}
		}
		if _, err := tx.Exec(ctx, `update parked_decisions kept set claimed_by = null
			from unnest($2::text[], $3::timestamptz[]) as named (ref, at), issues owner
			where owner.key = kept.issue and owner.tree <> $1 and kept.ref = named.ref
			and kept.at = named.at and kept.claimed_by = $4`, tree, refs, at, row); err != nil {
			return KeptDecisions{}, fmt.Errorf("leave the decisions named to %s that its tree no longer owes: %w", tree, err)
		}
	}
	if kept.Approved > 0 {
		deleted, err := tx.Exec(ctx, `delete from readmitted_approvals using issues owner
			where owner.key = readmitted_approvals.issue and owner.tree = $1 and readmitted_approvals.issue = $1
			and approved_version = $2 and latest_version = $3 and (claimed_by = $4 or claimed_by is null)
			and coalesce(nullif(step, ''), 'spec') = $5 and ($6 = '' or readmitted_approvals.artifact = $6)`,
			tree, kept.Approved, kept.Latest, row, string(kept.Step.OrSpec()), kept.Artifact)
		if err != nil {
			return KeptDecisions{}, fmt.Errorf("tell the approval named to %s: %w", tree, err)
		}
		if deleted.RowsAffected() > 0 {
			forgotten.KeptApproval = kept.KeptApproval
		}
	}
	return forgotten, nil
}

// ForgetClaimedApproval deletes the approval kept for root while outbox row claims it, and answers whether
// it did. An admission that keeps the approval for a new run clears the claim.
func (s *Postgres) ForgetClaimedApproval(ctx context.Context, tx pgx.Tx, root string, approval KeptApproval, row int64) (bool, error) {
	deleted, err := tx.Exec(ctx, `delete from readmitted_approvals
		where issue = $1 and approved_version = $2 and latest_version = $3 and claimed_by = $4`,
		root, approval.Approved, approval.Latest, row)
	if err != nil {
		return false, fmt.Errorf("tell the approval that outbox row %d claims for %s: %w", row, root, err)
	}
	return deleted.RowsAffected() > 0, nil
}

func markValues(mark EventMark) (seq, at any) {
	if mark.Seq > 0 {
		seq = mark.Seq
	}
	if !mark.At.IsZero() {
		at = mark.At
	}
	return seq, at
}

func scannedMark(seq *int64, at *time.Time) EventMark {
	var mark EventMark
	if seq != nil {
		mark.Seq = *seq
	}
	if at != nil {
		mark.At = at.UTC()
	}
	return mark
}

func nullableText(text string) any {
	if text == "" {
		return nil
	}
	return text
}

var roleHoldingStates = roleHoldingStatesOf()

func roleHoldingStatesOf() []string {
	var states []string
	for _, state := range supervise.States() {
		if supervise.HoldsRole(state) {
			states = append(states, string(state))
		}
	}
	return states
}

var joinRoles = []string{string(claim.RoleReviewer), string(claim.RoleTester)}

var owedStartsSQL = builtSQL(`select issue, created_at, id, coalesce(payload->>'role', ''),
		coalesce(payload->>'phase', ''), coalesce((payload->>'generation')::bigint, 0), lease_token,
		` + queuedStartClaimSQL("outbox") + `, ` + queuedStartStandsSQL("outbox") + `, coalesce((payload->>'owedEffect')::bigint, 0)
	from outbox where kind = '` + string(OutboxKindSupervise) + `' and project = $1
		and payload->>'op' = 'start' and payload->>'needsSlot' = 'true'
		and (lease_until is null or lease_until <= now())
	order by created_at, id`)

const outboxUnleasedDue = `outbox.next_at <= $1 and (outbox.lease_until is null or outbox.lease_until <= $1)`

var outboxInOrder = builtSQL(`not (outbox.kind = $2 and exists (select 1 from outbox older
			where older.project = outbox.project and older.kind = $2 and older.issue = outbox.issue and older.id < outbox.id))
		and not (` + string(taskFinishedHoldsClose) + `)
		and not (outbox.kind = $3 and ` + startWaitsForSlot + `)
		and not (outbox.kind = $3 and outbox.payload->>'op' = 'start'
			and (coalesce(outbox.payload->>'phase', '') <> '' or coalesce(outbox.payload->>'task', '') <> '')
			and exists (select 1 from outbox first_message
				where first_message.project = outbox.project and first_message.kind = $3 and first_message.issue = outbox.issue and first_message.id < outbox.id
				and coalesce((first_message.payload->>'firstMessage')::boolean, false)
				and coalesce(first_message.payload->>'generation', '') = coalesce(outbox.payload->>'generation', '')
				and ` + supervisedClaimSQL("first_message") + ` = ` + supervisedClaimSQL("outbox") + `))
		and not (outbox.kind = any($5::text[]) and exists (select 1 from outbox earlier
			where earlier.project = outbox.project and earlier.kind = any($5::text[]) and earlier.issue = outbox.issue and earlier.state_seq < outbox.state_seq))
		and not (outbox.kind = ` + sqlText(string(OutboxKindWorkerEvent)) + ` and exists (select 1 from outbox earlier
			where earlier.project = outbox.project and earlier.kind = ` + sqlText(string(OutboxKindWorkerEvent)) + ` and earlier.issue = outbox.issue and earlier.id < outbox.id))
		and not (outbox.kind = ` + sqlText(string(OutboxKindAttestationRecord)) + ` and exists (select 1 from outbox attested
			where attested.project = outbox.project and attested.kind = outbox.kind and attested.issue = outbox.issue
			and attested.payload->'generation' = outbox.payload->'generation' and attested.payload->>'task' = outbox.payload->>'task'
			and attested.payload->>'attester' = outbox.payload->>'attester' and attested.payload->'place' = outbox.payload->'place'
			and coalesce(attested.payload->>'task_block_id', '') = coalesce(outbox.payload->>'task_block_id', '')
			and coalesce(attested.payload->>'attester_block_id', '') = coalesce(outbox.payload->>'attester_block_id', '')
			and attested.id < outbox.id))`)

// taskFinishedHoldsClose keeps a teardown row of an issue (taskFinishedClose: the issue's
// suspension, its linger close, or an end_session or issue_close of its architect) from being
// claimed while the outbox holds a task-finished notice of the same issue whose close is not freed
// and that was queued before the teardown row, or a copy of such a notice (its resend_of names a
// row queued before the teardown row). So the close cannot end the architect's session until such
// a notice is finished or its close freed, also while its delivery waits for a retry. The rule
// reads only the order of the rows: a notice queued after the teardown row, and every copy of it,
// holds nothing, so the teardown can run first and end the architect's session before the notice
// is offered; the daemon keeps such a notice owed to the role (keepTaskEnd) for the session that
// next holds it. A notice whose close is freed (FreeTaskFinishedClose: an attempt gave the end up,
// or its delivery failed past its bound) stays queued and holds nothing.
var (
	taskFinishedClose = builtSQL(`(outbox.kind in (` + sqlText(string(OutboxKindIssueSuspend)) + `, ` + sqlText(string(OutboxKindLingerClose)) + `)
		or (outbox.kind = $3 and outbox.payload->>'op' in ('end_session', 'issue_close') and coalesce(outbox.payload->>'role', '') = 'architect'))`)
	olderTaskFinished = builtSQL(`select finished.id from outbox finished
		where finished.project = outbox.project and finished.issue = outbox.issue
			and finished.kind = ` + sqlText(string(OutboxKindNotice)) + ` and finished.payload->>'kind' = ` + sqlText(string(TaskFinishedNotice)) + `
			and not coalesce((finished.payload->'taskFinished'->>'closeFreed')::boolean, false)
			and (finished.id < outbox.id or (finished.payload->>'resend_of')::bigint < outbox.id)`)
	taskFinishedHoldsClose = taskFinishedClose + ` and exists (` + olderTaskFinished + `)`
)

const startWaitsForSlot = `outbox.payload->>'op' = 'start' and coalesce(outbox.payload->>'needsSlot', '') = 'true'
			and not exists (select 1 from slots where slots.issue = outbox.issue)`

func supervisedClaimSQL(alias string) string {
	return `coalesce(nullif(` + alias + `.payload->>'claim', ''), 'legion-' || lower(` + alias + `.project) || '-' || lower(` +
		alias + `.issue) || '-' || coalesce(` + alias + `.payload->>'role', ''))`
}

const outboxLaneFree = `not (outbox.kind = any($4::text[]) and exists (select 1 from outbox running
			where running.project = outbox.project and running.issue = outbox.issue and running.id <> outbox.id and running.kind = any($4::text[]) and running.lease_until > $1))`

var outboxPauseFree = builtSQL(pauseFreeClause(pauseHolds))

func pauseFreeClause(holds []pauseHold) string {
	var kinds, shapes []string
	for _, hold := range holds {
		if hold.op == "" {
			kinds = append(kinds, sqlText(string(hold.kind)))
			continue
		}
		shapes = append(shapes, `(outbox.kind = `+sqlText(string(hold.kind))+` and outbox.payload->>'op' = `+sqlText(string(hold.op))+`)`)
	}
	held := append([]string{`outbox.kind in (` + strings.Join(kinds, ", ") + `)`}, shapes...)
	return `not ((` + strings.Join(held, " or ") + `)
			and exists (select 1 from project_pauses pause
				where pause.project = outbox.project and pause.ended_at is null))`
}

func sqlText(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

var outboxClaimable builtSQL = outboxUnleasedDue + ` and ` + outboxInOrder + ` and ` + outboxLaneFree + ` and ` + outboxPauseFree

var lifecycleKindNames = kindNames(laneKinds[LaneLifecycle])

var lifecycleIndexKinds = []OutboxKind{OutboxKindSupervise, OutboxKindIssueSuspend,
	OutboxKindLingerClose, OutboxKindWorkspaceRemove, OutboxKindGateSeed, OutboxKindPendingBasisSeed, OutboxKindReparentSeed,
	OutboxKindCheckWake, OutboxKindCheckBound, OutboxKindWaitDue, OutboxKindSelectedClaimRefresh}

var projectKindDueKinds = append(slices.Clone(lifecycleIndexKinds), laneKinds[LaneCorePoint]...)

var lifecycleKindInList = builtSQL(func() string {
	names := make([]string, len(lifecycleIndexKinds))
	for i, kind := range lifecycleIndexKinds {
		names[i] = sqlText(string(kind))
	}
	return `(` + strings.Join(names, ", ") + `)`
}())

var stateKindNames = kindNames(laneKinds[LaneState])

var dueRowsWhere builtSQL = ` where outbox.project = $6
		and (cardinality($7::text[]) = 0 or outbox.kind = any($7::text[]))
		and ` + outboxClaimable

var dueRowsSQL = `select ` + outboxColumns + ` from outbox` + dueRowsWhere + ` order by next_at, id`

var dueRowsOfIssueSQL = `select ` + outboxColumns + ` from
		(select * from outbox where issue = $8::text offset 0) outbox` + dueRowsWhere + ` order by next_at, id`

var stateHeadSQL builtSQL = `select ` + outboxColumns + ` from (select * from outbox head
		where head.issue = $3::text and head.kind = any($5::text[]) and head.state_seq is not null
		order by head.state_seq limit 1) outbox
		where outbox.project = $2 and outbox.kind = any($4::text[]) and ` + outboxUnleasedDue

// claimRowSQL takes the row's lease and writes, once, when the outbox first took it to run it. A
// row that already has attempts and no first attempt recorded made that attempt before this column
// existed, so the claim leaves it null rather than stamping its own time over a moment that was
// earlier: a reader of the bound falls back to created_at for such a row.
var claimRowSQL builtSQL = `update outbox set lease_token = $7, lease_until = $8,
		first_attempt_at = coalesce(outbox.first_attempt_at, case when outbox.attempts = 0 then $1 end)
		where outbox.id = $6 and ` + outboxClaimable + `
		returning ` + outboxColumns

var heldRowsSQL = `select ` + outboxColumns + `,
		coalesce(case when ` + taskFinishedClose + ` then (` + olderTaskFinished + ` order by finished.id limit 1) end,
			(select min(running.id) from outbox running
			where running.project = outbox.project and running.issue = outbox.issue and running.id <> outbox.id and running.kind in ` + lifecycleKindInList + ` and running.lease_until > $1)) as waits_on
		from outbox where outbox.project = $6 and ($7::text = '' or outbox.issue = $7::text)
		and outbox.kind in ` + lifecycleKindInList + `
		and ` + outboxUnleasedDue + ` and not (` + outboxClaimable + `)
		and (not ` + outboxLaneFree + ` or (` + taskFinishedHoldsClose + `))
		order by next_at, id`

var pauseHeld builtSQL = `outbox.project = $2 and ` + outboxUnleasedDue + ` and not ` + outboxPauseFree

var (
	pauseHeldRowsSQL builtSQL = `select ` + outboxColumns + `, coalesce(outbox.payload->>'role', ''), coalesce(outbox.payload->>'claim', '') from outbox
		where ` + pauseHeld + `
		order by next_at, id`
	markPauseHeldRowsSQL builtSQL = `with held as (update outbox set held_by_pause = $3 where ` + pauseHeld + `
			returning ` + outboxColumns + `, coalesce(outbox.payload->>'role', '') as role, coalesce(outbox.payload->>'claim', '') as named)
		select * from held order by next_at, id`
)

var treeIssuesSQL builtSQL = "select " + issueColumns + " from issues where tree = $1 order by key"

var ErrOutboxLeaseLost = errors.New("outbox row lease is no longer held")

type scanner interface {
	Scan(dest ...any) error
}
