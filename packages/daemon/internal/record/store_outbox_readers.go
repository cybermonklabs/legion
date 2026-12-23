package record

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// ControllerNoticePending reads the project's unpublished notices of this kind, narrowed to one
// issue when the caller named one and to one claim of that issue when it named a role or a claim
// as well: a claim token to the rows that name it (Notice.Claim), and a role with no token to that
// role's rows that name no claim, which are its own claim's, a row the release before wrote among
// them. It is the same read every way, with the issue, the role and the claim as more terms that
// an empty string leaves out, so a project-wide wake's answer is what it always was.
func (s *Postgres) ControllerNoticePending(ctx context.Context, tx pgx.Tx, project string, kind NoticeKind, issue string, role claim.Role, token claim.Token) (bool, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return false, err
	}
	var pending bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from outbox
		where kind = '`+string(OutboxKindControllerNotice)+`' and project = $1 and payload->>'kind' = $2
		and ($3 = '' or issue = $3) and ($4 = '' or payload->>'role' = $4)
		and (($4 = '' and $5 = '') or coalesce(payload->>'claim', '') = $5))`,
		project, string(kind), issue, string(role), string(token)).Scan(&pending); err != nil {
		return false, fmt.Errorf("read whether %s has a %s controller notice pending: %w", project, kind, err)
	}
	return pending, nil
}

// ControllerNoticesPending reads that same row for many issues in one query: the statement above
// with the issue term taken as a list rather than one key, and with the project and the role
// terms exactly as they stand there, so each issue's answer is the answer the single read gives
// it and a caller asking of a hundred roots makes one round trip instead of a hundred. It names
// the issues a row was found for, which is the set a caller filtering its own roots asks for; an
// issue with no unpublished notice is simply absent, and no issues at all reads nothing — the
// query is not made.
//
// Distinct, because a kind that stands per claim can have a row per role of one issue
// (NoticePerClaim) and the caller asks about issues; a project-wide ask names no issue and is
// ControllerNoticePending's, which this does not serve.
func (s *Postgres) ControllerNoticesPending(ctx context.Context, tx pgx.Tx, project string, kind NoticeKind, issues []string, role claim.Role) (map[string]struct{}, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `select distinct issue from outbox
		where kind = $1 and project = $2 and payload->>'kind' = $3
		and issue = any($4) and ($5 = '' or payload->>'role' = $5)`,
		string(OutboxKindControllerNotice), project, string(kind), issues, string(role))
	if err != nil {
		return nil, fmt.Errorf("read which of %v have a %s controller notice pending: %w", issues, kind, err)
	}
	defer rows.Close()
	pending := make(map[string]struct{}, len(issues))
	for rows.Next() {
		var issue string
		if err := rows.Scan(&issue); err != nil {
			return nil, fmt.Errorf("read which of %v have a %s controller notice pending: %w", issues, kind, err)
		}
		pending[issue] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read which of %v have a %s controller notice pending: %w", issues, kind, err)
	}
	return pending, nil
}

// OwnerStepPending reads whether issue's outbox still holds an unpublished owner-step of the run
// step names. A published row is finished and deleted, so any such row is one still to publish. An
// owner-step of another run of the place, or of another place, is not that telling: the executor
// finishes it undelivered when it runs (the daemon's ownerStepRuns).
func (s *Postgres) OwnerStepPending(ctx context.Context, tx pgx.Tx, issue string, step NoticeStep) (bool, error) {
	var pending bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from outbox where kind = $1 and issue = $2 and payload->>'kind' = $3
		and payload->'ownerStep'->>'task' = $4 and payload->'ownerStep'->>'kind' = $5
		and (payload->'ownerStep'->>'place')::int = $6 and (payload->'ownerStep'->>'starts')::bigint = $7)`,
		string(OutboxKindNotice), issue, string(OwnerStepNotice), step.Task, step.Kind, step.Place, step.Starts).Scan(&pending); err != nil {
		return false, fmt.Errorf("read whether %s has an owner-step of %s/%s/%d run %d pending: %w", issue, step.Task, step.Kind, step.Place, step.Starts, err)
	}
	return pending, nil
}

func (s *Postgres) PersonHandoverPending(ctx context.Context, tx pgx.Tx, issue string) (bool, error) {
	var pending bool
	if err := tx.QueryRow(ctx, "select exists (select 1 from outbox where kind = $1 and issue = $2 and payload->>'kind' = $3)",
		string(OutboxKindDispatchStatus), issue, string(PersonHandoverStatusRow)).Scan(&pending); err != nil {
		return false, fmt.Errorf("read whether %s has a person's handover pending: %w", issue, err)
	}
	return pending, nil
}

// QueuedMergeForwardAsk is Store.QueuedMergeForwardAsk: a delivered or ended row has left the
// outbox, so any merge-forward row of the ask's step, role and head still there is queued.
func (s *Postgres) QueuedMergeForwardAsk(ctx context.Context, tx pgx.Tx, issue string, role claim.Role, head string) (bool, error) {
	var queued bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from outbox where kind = $1 and issue = $2
		and payload->>'step' = $3 and payload->>'role' = $4 and payload->>'head' = $5)`,
		string(OutboxKindMergeForward), issue, string(MergeForwardAsk), string(role), head).Scan(&queued); err != nil {
		return false, fmt.Errorf("read the queued merge-forward asks of %s: %w", issue, err)
	}
	return queued, nil
}

// QueuedConflictNotice is Store.QueuedConflictNotice: a delivered or ended row has left the
// outbox, so any role_message row to owner whose conflict names the same generation, phase, pull
// request and head still there is queued, whatever launch it was sent at.
func (s *Postgres) QueuedConflictNotice(ctx context.Context, tx pgx.Tx, issue string, owner claim.Token, conflict ConflictDelivery) (bool, error) {
	var queued bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from outbox where kind = $1 and issue = $2 and payload->>'role' = $3
		and payload->'conflict'->>'generation' = $4 and payload->'conflict'->>'phase' = $5
		and payload->'conflict'->>'repo' = $6 and payload->'conflict'->>'number' = $7 and payload->'conflict'->>'head' = $8)`,
		string(OutboxKindRoleMessage), issue, string(owner), strconv.FormatUint(conflict.Generation, 10), string(conflict.Phase),
		conflict.Repo, strconv.Itoa(conflict.Number), conflict.Head).Scan(&queued); err != nil {
		return false, fmt.Errorf("read the queued conflict notices of %s: %w", issue, err)
	}
	return queued, nil
}

// outboxDueArgs is the parameters of a statement that embeds the predicates: now, the ordering
// rules' kinds and the lifecycle lane's kinds first, then the teardown rule's kind, then the
// state lane's kinds, then the statement's own.
func outboxDueArgs(now time.Time, own ...any) []any {
	return append([]any{now, string(OutboxKindDispatchStatus), string(OutboxKindSupervise), string(OutboxKindIssueBranch),
		lifecycleKindNames, string(OutboxKindIssueRelease), stateKindNames}, own...)
}

// kindNames is kinds as the text the outbox stores them in, an empty list for none.
func kindNames(kinds []OutboxKind) []string {
	names := make([]string, len(kinds))
	for i, kind := range kinds {
		names[i] = string(kind)
	}
	return names
}

// DueRows lists the rows a lane may run at now (outboxClaimable), oldest first, leasing none: a
// lane reads what is due, then claims each by id (ClaimRow). Issue "" is every issue of project,
// kinds nil every kind. The database is shared by the daemons of several projects, and a row
// belongs to its issue's project: an issue key is `<project>-<n>`, and a project key has no hyphen
// (the configuration's projects keys, claim.IsIssueKey). A project-level row — the deployment's
// gated-steps publish — carries that bare project key in place of an issue, and the generated
// project column scopes it to its own daemon. The scope is in the select, and ClaimRow
// claims only an id a list gave it, because a lease taken on another project's row is what would
// take it from its own daemon.
//
// A list of one issue's rows of the state lane's kinds alone (onlyStateKinds) reads the lane's head
// and nothing behind it (stateHeadSQL). The general list of one issue (dueRowsOfIssueSQL) offers
// the same row, but it reads every state row the lane has queued and probes each for a state row
// of its project with a lower sequence (outboxInOrder), to keep the lowest alone: each list costs
// one probe for each queued row, so a lane that drains its backlog one message at a time spends a
// number of probes that grows with the square of that backlog.
func (s *Postgres) DueRows(ctx context.Context, tx pgx.Tx, project, issue string, kinds []OutboxKind, now time.Time) ([]OutboxRow, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	var statement builtSQL
	var args []any
	switch {
	case issue == "":
		statement, args = dueRowsSQL, outboxDueArgs(now, project, kindNames(kinds))
	case onlyStateKinds(kinds):
		statement, args = stateHeadSQL, []any{now, project, issue, kindNames(kinds), stateKindNames}
	default:
		statement, args = dueRowsOfIssueSQL, outboxDueArgs(now, project, kindNames(kinds), issue)
	}
	rows, err := tx.Query(ctx, string(statement), args...)
	if err != nil {
		return nil, fmt.Errorf("list due outbox rows: %w", err)
	}
	defer rows.Close()
	due := []OutboxRow{}
	for rows.Next() {
		row, err := scanOutbox(rows)
		if err != nil {
			return nil, fmt.Errorf("list due outbox rows: %w", err)
		}
		due = append(due, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list due outbox rows: %w", err)
	}
	return due, nil
}

func onlyStateKinds(kinds []OutboxKind) bool {
	if len(kinds) == 0 {
		return false
	}
	for _, kind := range kinds {
		if !slices.Contains(laneKinds[LaneState], kind) {
			return false
		}
	}
	return true
}

// NextDue is the earliest moment after now one of issue's rows of kinds comes due: the least
// next_at after now among the rows no live lease holds, so a lane with nothing to run sleeps until
// it rather than polls. A row due already is not it, nor one another lane is running whose lease
// outlasts its next_at. False is none; kinds nil is every kind.
func (s *Postgres) NextDue(ctx context.Context, tx pgx.Tx, issue string, kinds []OutboxKind, now time.Time) (time.Time, bool, error) {
	var next *time.Time
	if err := tx.QueryRow(ctx, `select min(next_at) from outbox
		where issue = $1 and (cardinality($2::text[]) = 0 or kind = any($2::text[]))
		and next_at > $3 and (lease_until is null or lease_until <= $3)`, issue, kindNames(kinds), now).Scan(&next); err != nil {
		return time.Time{}, false, fmt.Errorf("read when %s's outbox is next due: %w", issue, err)
	}
	if next == nil {
		return time.Time{}, false, nil
	}
	return *next, true, nil
}

// BranchQueued says whether the outbox still holds an issue_branch row of issue — due, running or
// backing off — so the branch that row creates may not exist on GitHub yet. The ordering rule
// (outboxInOrder) holds a start behind an older branch row of its issue; this is the read for a
// start older than the branch row it must wait for (the outbox's first start of a child's own
// architect, which can outlast a re-admission that queues the child's branch row again).
func (s *Postgres) BranchQueued(ctx context.Context, tx pgx.Tx, issue string) (bool, error) {
	return s.OutboxQueued(ctx, tx, issue, OutboxKindIssueBranch)
}

// OutboxQueued says whether the outbox still holds a row of kind for issue — due, running or
// backing off. BranchQueued is its read of the issue_branch kind, whose row's branch may not
// exist on GitHub yet while the row is running too.
func (s *Postgres) OutboxQueued(ctx context.Context, tx pgx.Tx, issue string, kind OutboxKind) (bool, error) {
	var queued bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from outbox where issue = $1 and kind = $2)`,
		issue, string(kind)).Scan(&queued); err != nil {
		return false, fmt.Errorf("read whether a %s row of %s is still queued: %w", kind, issue, err)
	}
	return queued, nil
}

// OlderRoleMessageQueued says whether the outbox still holds a role_message row of issue for role,
// other than a conflict notice, older than row id, due, running or backing off. Role messages reach
// a role in the order they were made (internal/daemon's roleMessage): each retries on its own
// backoff, so a newer one can come due first. A conflict notice keeps its own lane of rules
// (internal/daemon's conflictRoleMessage) and is not ordered with them. An issue's rows all have
// its project, and outbox_issue serves the read.
func (s *Postgres) OlderRoleMessageQueued(ctx context.Context, tx pgx.Tx, issue, role string, id int64) (bool, error) {
	var queued bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from outbox
		where issue = $1 and id < $3 and kind = `+sqlText(string(OutboxKindRoleMessage))+`
			and payload->>'role' = $2 and payload->'conflict' is null)`,
		issue, role, id).Scan(&queued); err != nil {
		return false, fmt.Errorf("read whether an older role message of %s for %s is still queued: %w", issue, role, err)
	}
	return queued, nil
}

// TaskBranchQueued says whether the outbox still holds a task_branch row (TaskBranch) of task of
// issue at generation that serves the join of attempt — due, running or backing off — so that join
// has not ended: a row finishes when its join ends, or when it serves a generation the issue has
// left or a join that is not the task's current one, which it then joins nothing of.
func (s *Postgres) TaskBranchQueued(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, attempt int) (bool, error) {
	var queued bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from outbox where issue = $1 and kind = $2
		and (payload->>'generation')::bigint = $3 and payload->>'task' = $4 and coalesce((payload->>'attempt')::int, 0) = $5)`,
		issue, string(OutboxKindTaskBranch), int64(generation), task, attempt).Scan(&queued); err != nil {
		return false, fmt.Errorf("read whether the branch row of task %s of %s at generation %d, attempt %d, is still queued: %w", task, issue, generation, attempt, err)
	}
	return queued, nil
}

// OldestRoleMessage is the oldest role_message row of issue for role, other than a conflict
// notice and row except, the outbox still holds, and whether it holds one: the one the order of
// role messages lets run once except, a role message that finishes, is gone
// (OlderRoleMessageQueued). except is read past because a finish may write before its delete.
// outbox_issue serves the read.
func (s *Postgres) OldestRoleMessage(ctx context.Context, tx pgx.Tx, issue, role string, except int64) (OutboxRow, bool, error) {
	row, err := scanOutbox(tx.QueryRow(ctx, `select `+outboxColumns+` from outbox
		where issue = $1 and id <> $3 and kind = `+sqlText(string(OutboxKindRoleMessage))+`
			and payload->>'role' = $2 and payload->'conflict' is null
		order by id limit 1`, issue, role, except))
	if errors.Is(err, pgx.ErrNoRows) {
		return OutboxRow{}, false, nil
	}
	if err != nil {
		return OutboxRow{}, false, fmt.Errorf("read the oldest role message of %s for %s: %w", issue, role, err)
	}
	return row, true, nil
}

// ForwardMergeReadQueued says whether the outbox still holds the forward_merge_read row of issue
// whose observation is id, whatever its lease or its next_at: that read has not finished. The
// outbox deletes a row once it finishes, so a read the fence dropped, whose row finished with no
// answer, is not queued.
func (s *Postgres) ForwardMergeReadQueued(ctx context.Context, tx pgx.Tx, issue, id string) (bool, error) {
	var queued bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from outbox where issue = $1 and kind = $2
		and payload->>'id' = $3)`, issue, string(OutboxKindForwardMergeRead), id).Scan(&queued); err != nil {
		return false, fmt.Errorf("read whether the forward-merge read %s of %s is queued: %w", id, issue, err)
	}
	return queued, nil
}

// StepStopQueued says whether the outbox still holds a supervise row of issue whose op is
// step_stop (workflow's stopTask), queued before the row before — due, running or backing off — so
// the process of the step a stopped task ran may not be stopped yet. A row of the lifecycle lane
// runs once its own turn comes, and a row that backs off holds none of its issue's later rows back
// (outboxInOrder), so this is the read for a row that must run after such a stop: the removal of a
// removed task's working copy (TaskCopyRemove), which the process of the task's step may still be
// working in. A stop queued after before holds it back from nothing.
func (s *Postgres) StepStopQueued(ctx context.Context, tx pgx.Tx, issue string, before int64) (bool, error) {
	var queued bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from outbox where issue = $1 and kind = $2
		and payload->>'op' = 'step_stop' and id < $3)`,
		issue, string(OutboxKindSupervise), before).Scan(&queued); err != nil {
		return false, fmt.Errorf("read whether a step stop of %s queued before row %d is still in the outbox: %w", issue, before, err)
	}
	return queued, nil
}

// OutboxWaiting is the row of kind for issue that no live lease holds, and whether it found one:
// one due or backing off, which reads the record when it runs. A live lease is the one the store
// reads everywhere (RoleRuns' QueuedSupervise.Running): a token that is set and a lease_until
// after now(). So a row a lane runs now is not waiting, and a row whose lane died mid-run, whose
// lease lapsed, is: the lane runs it again from the start. The read of the checks (CloseRead) and
// the publish of the stored wait (CloseWaitPublish) are queued only where this finds none. The
// close read applies its fact while its own row is leased, and that fact can owe the next read.
// The earliest waiting row is the one answered, so a caller that makes the read it asks for due
// (ExpediteOutbox) moves the row that runs first.
//
// The row answered is held until tx ends (for update): a writer that finds it waiting queues none
// and relies on it running after the writer's change commits, so a lane's claim of it (ClaimRow)
// waits for that commit. Unheld, a claim could commit between this read and the writer's commit,
// and the row would run on the record before the change and finish, leaving the change no row.
func (s *Postgres) OutboxWaiting(ctx context.Context, tx pgx.Tx, issue string, kind OutboxKind) (OutboxRow, bool, error) {
	row, err := scanOutbox(tx.QueryRow(ctx, `select `+outboxColumns+` from outbox
		where issue = $1 and kind = $2 and not coalesce(lease_token <> '' and lease_until > now(), false)
		order by next_at, id limit 1 for update`, issue, string(kind)))
	if errors.Is(err, pgx.ErrNoRows) {
		return OutboxRow{}, false, nil
	}
	if err != nil {
		return OutboxRow{}, false, fmt.Errorf("read the %s row of %s that waits to run: %w", kind, issue, err)
	}
	return row, true, nil
}

// StackedCarryReadWaiting holds the row it finds until tx ends (for update), as OutboxWaiting does:
// a writer that finds the read waiting queues none and relies on it running after the writer's
// change commits, so a lane's claim of it waits for that commit.
func (s *Postgres) StackedCarryReadWaiting(ctx context.Context, tx pgx.Tx, issue string, read StackedCarryRead) (bool, error) {
	payload, err := json.Marshal(read)
	if err != nil {
		return false, fmt.Errorf("encode the stacked carry read of %s: %w", issue, err)
	}
	var id int64
	err = tx.QueryRow(ctx, `select id from outbox
		where issue = $1 and kind = $2 and not coalesce(lease_token <> '' and lease_until > now(), false) and payload = $3::jsonb
		limit 1 for update`, issue, string(OutboxKindStackedCarryRead), string(payload)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read whether the stacked carry read of %s on %s waits to run: %w", issue, read.Base, err)
	}
	return true, nil
}

// UnfinishedLanes is every lane of project's issues with a row still in the outbox — due, running,
// backing off or held — by issue then lane: the lanes the runner needs an executor for. The kinds
// left are read and sorted into lanes here (LaneOf), rather than mapped in SQL, so laneKinds stays
// the one place a kind's lane is written down however many lanes there are. A kind this binary has
// no lane for — a row a newer release's daemon queued, left in place across a rollback, or queued
// in the seconds before this daemon's check found that daemon holding the project — is left out:
// this daemon has no executor for it either, and a daemon of the release that wrote it runs it.
func (s *Postgres) UnfinishedLanes(ctx context.Context, tx pgx.Tx, project string) ([]LaneKey, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select distinct issue, kind from outbox where project = $1`, project)
	if err != nil {
		return nil, fmt.Errorf("list the unfinished outbox lanes of %s: %w", project, err)
	}
	defer rows.Close()
	lanes := []LaneKey{}
	seen := map[LaneKey]bool{}
	for rows.Next() {
		var issue, kind string
		if err := rows.Scan(&issue, &kind); err != nil {
			return nil, fmt.Errorf("list the unfinished outbox lanes of %s: %w", project, err)
		}
		key := LaneKey{Issue: issue, Lane: LaneOf(OutboxKind(kind))}
		if key.Lane == "" || seen[key] {
			continue
		}
		seen[key] = true
		lanes = append(lanes, key)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the unfinished outbox lanes of %s: %w", project, err)
	}
	slices.SortFunc(lanes, func(a, b LaneKey) int {
		return cmp.Or(strings.Compare(a.Issue, b.Issue), strings.Compare(string(a.Lane), string(b.Lane)))
	})
	return lanes, nil
}

// HeldRows is every due, unleased lifecycle row of project's issues a lane may not run at now
// (outboxClaimable negated) that has a lifecycle row of its issue running to wait on (outboxLaneFree
// negated), by next_at then id, each with that row: the oldest of its issue's running lifecycle
// rows. Issue "" is every issue of project. It is the lanes' own predicates read back, so what the
// state shows held is exactly what the lanes hold back. A start fenced behind an older issue_branch
// row of its issue is held while the branch row runs — issue_branch is a lifecycle kind, so the
// start waits on it — and listed by nothing while the branch row waits unleased for its retry, since
// it then waits on no running row, as it did before the lanes. A start fenced behind an
// issue_release row of its issue — an older one, or the teardown of a committed release whatever
// the start's age (outboxInOrder) — is held and listed the same way: on the release's teardown
// while it runs, and by nothing while the teardown waits for its retry. Board rows are never held by
// the lane rule: their lane runs them as they come due. A role message that an older role message to
// the same role precedes is not held here either: it runs, and its executor answers it with a wait
// (OlderRoleMessageQueued, internal/daemon's roleMessage). A row the lane rule holds fails the claim, so the claim's negation
// adds no row to the lane rule's; it is written out because Postgres types a parameter by its uses
// and refuses a statement with one it never uses, and the ordering rules' kinds are among the
// parameters every fragment shares.
func (s *Postgres) HeldRows(ctx context.Context, tx pgx.Tx, project, issue string, now time.Time) ([]HeldRow, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, string(heldRowsSQL), outboxDueArgs(now, project, issue)...)
	if err != nil {
		return nil, fmt.Errorf("list the held outbox rows of %s: %w", project, err)
	}
	defer rows.Close()
	held := []HeldRow{}
	for rows.Next() {
		var row HeldRow
		var err error
		if row.OutboxRow, err = scanOutbox(rows, &row.WaitsOn); err != nil {
			return nil, fmt.Errorf("list the held outbox rows of %s: %w", project, err)
		}
		held = append(held, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the held outbox rows of %s: %w", project, err)
	}
	return held, nil
}

// StartsWaitingForPodSince is, for each issue of project, the starts whose row waits because the
// issue's pod was built without the slot its claim runs in or the role of its step
// (pods.StartWaitsForPodSQL), one for each role and claim and in the order of its oldest row, each
// with the claim and slot it acts on (claim.ResolveSlot) and when its wait began: the oldest
// awaits_pod_since of its rows that wait. RetryOutbox writes that column, by the daemon's clock, at
// the first try of a row that ends in the wait and keeps it at each later one, so it is the moment
// the wait began; a row's created_at is not, since a start may begin to wait long after its row was
// queued. It is the daemon's one read of the starts that wait: the served state names each by its
// claim (internal/projection), and the walk and a launch ask the pod for its slot
// (internal/daemon's startsWaitingForPod). A name no role need have (`implementer-2`) is the slot
// of a start a second agent of a role brings up.
func (s *Postgres) StartsWaitingForPodSince(ctx context.Context, tx pgx.Tx, project string) (map[string][]WaitingStart, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	token, err := claim.ProjectToken(project)
	if err != nil {
		return nil, fmt.Errorf("read when the starts of %s that wait for their pod began to wait: %w", project, err)
	}
	rows, err := tx.Query(ctx, `select issue, payload->>'role', coalesce(payload->>'claim', ''), awaits_pod_since from outbox
		where project = $1 and `+pods.StartWaitsForPodSQL("outbox")+` order by id`, project)
	if err != nil {
		return nil, fmt.Errorf("read when the starts of %s that wait for their pod began to wait: %w", project, err)
	}
	defer rows.Close()
	waiting := map[string][]WaitingStart{}
	for rows.Next() {
		var issue, claimed string
		var start WaitingStart
		if err := rows.Scan(&issue, &start.Role, &claimed, &start.Since); err != nil {
			return nil, fmt.Errorf("read when the starts of %s that wait for their pod began to wait: %w", project, err)
		}
		if start.Token, start.Slot, err = claim.ResolveSlot(token, issue, start.Role, claim.Token(claimed)); err != nil {
			return nil, fmt.Errorf("read when the starts of %s that wait for their pod began to wait: %w", project, err)
		}
		// The rows come ordered by id; the starts that resolve to one (role, claim) — an unnamed
		// start and one naming the role's own token among them — are merged here, at the oldest
		// row's place and the earliest wait, so this loop is the one statement of the grouping,
		// order and earliest Since.
		if at := slices.IndexFunc(waiting[issue], func(w WaitingStart) bool {
			return w.Role == start.Role && w.Token == start.Token
		}); at >= 0 {
			if start.Since.Before(waiting[issue][at].Since) {
				waiting[issue][at].Since = start.Since
			}
			continue
		}
		waiting[issue] = append(waiting[issue], start)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read when the starts of %s that wait for their pod began to wait: %w", project, err)
	}
	return waiting, nil
}

// PauseHeldRows is every row of project's issues that the project's open pause holds at now
// (outboxPauseFree negated) and that is due and under no live lease, by next_at then id: what the
// state lists under the pause (decision 25 of dispatch://INFRA-3759). It is the lanes' own rule
// read back, so what it lists is exactly what the lanes hold for the pause, and it lists nothing
// while no pause is open. A row not yet due waits on its own time and is listed once it comes
// due; a row a lane leased before the pause runs to its end and is not listed. project is the
// Dispatch key.
func (s *Postgres) PauseHeldRows(ctx context.Context, tx pgx.Tx, project string, now time.Time) ([]PauseHeldRow, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	return pauseHeldRows(ctx, tx, string(pauseHeldRowsSQL), project, now)
}

// MarkPauseHeldRows is PauseHeldRows for the resume of pause, the project's open pause, run in
// the resume's own transaction before it ends that pause (store's ResumeRequest.MarkHeld): the
// one statement that lists the rows the pause holds writes pause on each of them
// (OutboxRow.HeldByPause), so the rows it marks are the rows the resume logs as released, and
// each carries the pause when it runs after the resume, whatever its kind or due time. No lane
// runs a held row before that statement or between it and the resume's commit: the pause stands
// until that commit, and its rule holds every such row. A restart while the project is paused
// changes nothing of it, since the marks are written by the resume alone.
func (s *Postgres) MarkPauseHeldRows(ctx context.Context, tx pgx.Tx, project string, pause int64, now time.Time) ([]PauseHeldRow, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	return pauseHeldRows(ctx, tx, string(markPauseHeldRowsSQL), project, now, pause)
}

// pauseHeldRows runs statement, PauseHeldRows' or MarkPauseHeldRows', with now as $1, project as
// $2 and more after them, and reads the rows it answers, each with the claim it is for and how
// long it has waited at now.
func pauseHeldRows(ctx context.Context, tx pgx.Tx, statement, project string, now time.Time, more ...any) ([]PauseHeldRow, error) {
	token, err := claim.ProjectToken(project)
	if err != nil {
		return nil, fmt.Errorf("list the rows %s's pause holds: %w", project, err)
	}
	rows, err := tx.Query(ctx, statement, append([]any{now, project}, more...)...)
	if err != nil {
		return nil, fmt.Errorf("list the rows %s's pause holds: %w", project, err)
	}
	defer rows.Close()
	held := []PauseHeldRow{}
	for rows.Next() {
		var row PauseHeldRow
		var role, named string
		if row.OutboxRow, err = scanOutbox(rows, &role, &named); err != nil {
			return nil, fmt.Errorf("list the rows %s's pause holds: %w", project, err)
		}
		row.Claim = pauseHeldClaim(token, row.OutboxRow, role, claim.Token(named))
		row.WaitedSeconds = max(0, int64(now.Sub(row.NextAt).Seconds()))
		held = append(held, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the rows %s's pause holds: %w", project, err)
	}
	return held, nil
}

// pauseHeldClaim is the claim a held row is for, where the row names one, and "" where it names
// none (PauseHeldRow). project is the project token, role the payload's `role` and named its
// `claim`. A start, a phase-ended message, a hook's words, an update ask and a merge forward's
// message are for the claim they name, which their writer names wherever it is not the role's
// own token, and otherwise for the role's own claim on the row's own issue, as the executors
// read it (claim.ResolveSlot, which SuperviseRequest.ClaimOf reads and UpdateAsk.ClaimOf reads
// through rowClaimOf), and "" for a named claim of another project, which the outbox refuses; a
// message for a released agent names that role too. The merge-queue message goes to the issue's
// merger, whose token its executor builds (the daemon's mergeQueueRemoval); a role message names
// the claim's token itself (record.RoleMessage.Role); and a kept prompt to an agent of a task
// names the claim it carries, the worker on that agent's step, which can be another role's claim
// (record.CapPrompt.Claim, the daemon's capPrompt).
func pauseHeldClaim(project string, row OutboxRow, role string, named claim.Token) claim.Token {
	switch row.Kind {
	case OutboxKindSupervise, OutboxKindPhaseEnded, OutboxKindHookPrompt, OutboxKindUpdateAsk, OutboxKindMergeForward, OutboxKindAgentMessage:
		token, err := rowClaimOf(project, row.Issue, claim.Role(role), named)
		if err != nil {
			return ""
		}
		return token
	case OutboxKindMergeQueueRemoval:
		role = string(claim.RoleMerger)
	case OutboxKindRoleMessage:
		if _, ok := claim.Token(role).Slot(); ok {
			return claim.Token(role)
		}
		return ""
	case OutboxKindCapPrompt:
		payload, err := DecodeOutboxPayload(row)
		if err != nil {
			return ""
		}
		return payload.(CapPrompt).Claim
	default:
		return ""
	}
	token, err := claim.NewToken(project, row.Issue, claim.Role(role))
	if err != nil {
		return ""
	}
	return token
}

func (s *Postgres) WaitingNotices(ctx context.Context, tx pgx.Tx, project string, now time.Time) ([]OutboxRow, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select `+outboxColumns+` from outbox
		where kind = '`+string(OutboxKindNotice)+`' and next_at > $1 and project = $2 order by id`, now, project)
	if err != nil {
		return nil, fmt.Errorf("list waiting notices: %w", err)
	}
	defer rows.Close()
	waiting := []OutboxRow{}
	for rows.Next() {
		row, err := scanOutbox(rows)
		if err != nil {
			return nil, fmt.Errorf("list waiting notices: %w", err)
		}
		waiting = append(waiting, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list waiting notices: %w", err)
	}
	return waiting, nil
}

func (s *Postgres) EarlierNotices(ctx context.Context, tx pgx.Tx, tree string, id int64) ([]OutboxRow, error) {
	rows, err := tx.Query(ctx, `select `+outboxColumns+` from outbox
		where kind = $1 and id < $2 and issue in (select key from issues where tree = $3)
		order by id`, string(OutboxKindNotice), id, tree)
	if err != nil {
		return nil, fmt.Errorf("read the notices of %s before row %d: %w", tree, id, err)
	}
	defer rows.Close()
	earlier := []OutboxRow{}
	for rows.Next() {
		row, err := scanOutbox(rows)
		if err != nil {
			return nil, fmt.Errorf("read the notices of %s before row %d: %w", tree, id, err)
		}
		earlier = append(earlier, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the notices of %s before row %d: %w", tree, id, err)
	}
	return earlier, nil
}

func (s *Postgres) TreeCloses(ctx context.Context, tx pgx.Tx, tree string) ([]OutboxRow, error) {
	rows, err := tx.Query(ctx, `select `+outboxColumns+` from outbox
		where kind = $1 and issue in (select key from issues where tree = $2)
		and payload->>'op' = 'tree_close' and payload->>'tree' = $2
		order by id`, string(OutboxKindSupervise), tree)
	if err != nil {
		return nil, fmt.Errorf("read the close rows of tree %s: %w", tree, err)
	}
	closes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (OutboxRow, error) {
		return scanOutbox(row)
	})
	if err != nil {
		return nil, fmt.Errorf("read the close rows of tree %s: %w", tree, err)
	}
	return closes, nil
}

// QueuedLookStarts is Store.QueuedLookStarts. A phase start carries no checkLook key
// (SuperviseRequest.CheckLook is omitted at 0), so the key alone tells a look's start, and each row
// found is decoded as strictly as the outbox decodes it (DecodeOutboxPayload).
func (s *Postgres) QueuedLookStarts(ctx context.Context, tx pgx.Tx, issue string, role claim.Role) ([]SuperviseRequest, error) {
	rows, err := tx.Query(ctx, `select `+outboxColumns+` from outbox
		where kind = $1 and issue = $2 and payload->>'op' = 'start' and payload->>'role' = $3 and payload ? 'checkLook'
		order by id`, string(OutboxKindSupervise), issue, string(role))
	if err != nil {
		return nil, fmt.Errorf("read the queued look starts of %s's %s: %w", issue, role, err)
	}
	queued, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (OutboxRow, error) {
		return scanOutbox(row)
	})
	if err != nil {
		return nil, fmt.Errorf("read the queued look starts of %s's %s: %w", issue, role, err)
	}
	starts := make([]SuperviseRequest, 0, len(queued))
	for _, row := range queued {
		decoded, err := DecodeOutboxPayload(row)
		if err != nil {
			return nil, err
		}
		start, ok := decoded.(SuperviseRequest)
		if !ok {
			return nil, fmt.Errorf("outbox row %d of kind %s decodes to %T", row.ID, row.Kind, decoded)
		}
		starts = append(starts, start)
	}
	return starts, nil
}

// TestingWaitBoundEventID is the event id under which the daemon applies the testing_wait_bound row
// id of issue (intake.TestingWaitBound, source "outbox"), so that a retry of the row applies its
// bound once and the loader can tell a row whose bound was applied (PendingTestingWaitBounds).
func TestingWaitBoundEventID(issue string, id int64) string {
	return fmt.Sprintf("testing-wait-bound:%s:%d", issue, id)
}

// PendingTestingWaitBounds is Store.PendingTestingWaitBounds. A row the daemon applied stays until
// its finish, so the read leaves out every row whose event the outbox source has processed; each
// row left is decoded as strictly as the outbox decodes it (DecodeOutboxPayload).
func (s *Postgres) PendingTestingWaitBounds(ctx context.Context, tx pgx.Tx, issue string) ([]TestingWait, error) {
	rows, err := tx.Query(ctx, `select `+outboxColumns+` from outbox where kind = $1 and issue = $2 order by id`,
		string(OutboxKindTestingWaitBound), issue)
	if err != nil {
		return nil, fmt.Errorf("read the pending testing wait bounds of %s: %w", issue, err)
	}
	queued, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (OutboxRow, error) {
		return scanOutbox(row)
	})
	if err != nil {
		return nil, fmt.Errorf("read the pending testing wait bounds of %s: %w", issue, err)
	}
	ids := make([]string, len(queued))
	for i, row := range queued {
		ids[i] = TestingWaitBoundEventID(row.Issue, row.ID)
	}
	var applied map[string]bool
	if len(ids) > 0 {
		rows, err := tx.Query(ctx, `select event_id from processed_events where source = 'outbox' and event_id = any($1)`, ids)
		if err != nil {
			return nil, fmt.Errorf("read which testing wait bounds of %s were applied: %w", issue, err)
		}
		processed, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, fmt.Errorf("read which testing wait bounds of %s were applied: %w", issue, err)
		}
		applied = make(map[string]bool, len(processed))
		for _, id := range processed {
			applied[id] = true
		}
	}
	waits := make([]TestingWait, 0, len(queued))
	for i, row := range queued {
		if applied[ids[i]] {
			continue
		}
		decoded, err := DecodeOutboxPayload(row)
		if err != nil {
			return nil, err
		}
		bound, ok := decoded.(TestingWaitBound)
		if !ok {
			return nil, fmt.Errorf("outbox row %d of kind %s decodes to %T", row.ID, row.Kind, decoded)
		}
		waits = append(waits, bound.TestingWait)
	}
	return waits, nil
}

// PendingStatusWrites lists every Dispatch status write of project's issues the outbox has not
// finished: due now, in flight, backing off after a failed attempt, or waiting behind an older
// write for the same issue. Finishing deletes the row, so each one left is a write the outbox has
// not finished; a write that reached Dispatch whose finish failed stays listed until its lease
// expires and the rerun finishes it. Oldest first: the order one issue's statuses run in
// (outboxInOrder).
func (s *Postgres) PendingStatusWrites(ctx context.Context, tx pgx.Tx, project string) ([]OutboxRow, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select `+outboxColumns+` from outbox
		where kind = '`+string(OutboxKindDispatchStatus)+`' and project = $1 order by id`, project)
	if err != nil {
		return nil, fmt.Errorf("list pending Dispatch status writes: %w", err)
	}
	defer rows.Close()
	pending := []OutboxRow{}
	for rows.Next() {
		row, err := scanOutbox(rows)
		if err != nil {
			return nil, fmt.Errorf("list pending Dispatch status writes: %w", err)
		}
		pending = append(pending, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list pending Dispatch status writes: %w", err)
	}
	return pending, nil
}

// scanOutbox reads one row of outboxColumns, then extra: the destinations of any columns the
// statement selects after them. The three state columns are null on every row but a committed
// state row's, and read as zero there (OutboxRow.StateSeq).
func scanOutbox(row scanner, extra ...any) (OutboxRow, error) {
	var out OutboxRow
	var kind string
	var payload, first []byte
	var stateSeq, stateTx *int64
	var stateAt *time.Time
	if err := row.Scan(append([]any{&out.ID, &kind, &out.Issue, &payload, &out.Attempts, &out.NextAt, &out.LastError,
		&out.CreatedAt, &out.LeaseToken, &out.LeaseUntil, &out.HeldByPause, &out.AwaitsPodSince, &stateSeq, &stateAt, &stateTx, &first}, extra...)...); err != nil {
		return OutboxRow{}, err
	}
	out.Kind = OutboxKind(kind)
	out.Payload = append(json.RawMessage(nil), payload...)
	if stateSeq != nil {
		out.StateSeq = *stateSeq
	}
	if stateAt != nil {
		out.StateAt = *stateAt
	}
	if stateTx != nil {
		out.StateTx = *stateTx
	}
	if first != nil {
		out.FirstPublish = new(FirstPublish)
		if err := json.Unmarshal(first, out.FirstPublish); err != nil {
			return OutboxRow{}, fmt.Errorf("read the first publish of outbox row %d: %w", out.ID, err)
		}
	}
	return out, nil
}

// StatePublication is a project's counter of its state events (state_publication, migration
// 20261126163320_state_events): Seq, the sequence of the newest state row the project's daemon
// committed, and StateID, the id of the store those events are counted in. The commit trigger
// makes StateID once, at the project's first state row, and nothing changes it after; a reader
// applies only the messages that carry its starting point's id (api.DaemonInfo.StateID). Seq is 0
// and StateID empty while the project has no state row.
type StatePublication struct {
	Seq     int64
	StateID string
}

// StatePublication reads project's counter row (state_publication), which the commit trigger of
// migration 20261126163320_state_events makes at the project's first state row and steps once for
// each state row the project's daemon commits: its last_seq and its store_id, which the state route
// serves as `daemon.stateSeq` and `daemon.stateId` (api.DaemonInfo says what each tells a reader).
// A project with no state row reads sequence 0 and no id.
func (s *Postgres) StatePublication(ctx context.Context, tx pgx.Tx, project string) (StatePublication, error) {
	var published StatePublication
	var id *string
	if err := tx.QueryRow(ctx, `select coalesce(max(last_seq), 0), max(store_id::text) from state_publication where project = $1`,
		project).Scan(&published.Seq, &id); err != nil {
		return StatePublication{}, fmt.Errorf("read the state publication of %s: %w", project, err)
	}
	if id != nil {
		published.StateID = *id
	}
	return published, nil
}

// StateRowsAfter is every state row still in the outbox that committed in head's transaction
// (OutboxRow.StateTx) with a sequence above head's, in sequence order: the rows the project's state
// lane publishes after head, in head's message or, past the message bound, in the next ones
// (internal/daemon's stateEvents). They hold the sequences that follow head's, since the commit
// trigger of migration 20261126163320_state_events takes the lock of the project's counter row at
// the transaction's commit and holds it until the commit ends, so no other transaction's row takes
// a sequence between them. None of them is leased: the lane rule (outboxInOrder) makes a state row
// claimable only while no unfinished state row of its project has a lower sequence, and head is
// one. It reads the entries of head's transaction in outbox_state_tx (issue, state_tx, state_seq)
// from the one above head's sequence, so it reads only the rows it answers: through
// outbox_state_seq_unique (issue, state_seq) it would test the transaction of every state row the
// lane has queued after head. That index holds only rows with a transaction, and the statement's
// `state_tx is not null` is its predicate as written, which a generic plan matches as a custom one
// does.
func (s *Postgres) StateRowsAfter(ctx context.Context, tx pgx.Tx, head OutboxRow) ([]OutboxRow, error) {
	rows, err := tx.Query(ctx, `select `+outboxColumns+` from outbox
		where issue = $1 and state_tx = $2 and state_seq > $3 and state_tx is not null order by state_seq`, head.Issue, head.StateTx, head.StateSeq)
	if err != nil {
		return nil, fmt.Errorf("read the state rows committed with row %d: %w", head.ID, err)
	}
	defer rows.Close()
	after := []OutboxRow{}
	for rows.Next() {
		row, err := scanOutbox(rows)
		if err != nil {
			return nil, fmt.Errorf("read the state rows committed with row %d: %w", head.ID, err)
		}
		after = append(after, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the state rows committed with row %d: %w", head.ID, err)
	}
	return after, nil
}
