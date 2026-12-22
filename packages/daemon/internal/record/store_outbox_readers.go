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
	"github.com/sjawhar/legion/daemon/internal/store/raises"
)

// ControllerNoticePending reads the project's unpublished notices of this kind, narrowed to one
// issue when the caller named one and to one claim of that issue when it named a role or a claim
// as well: a claim token to the raises that name it (Notice.Claim), and a role with no token to
// that role's raises that name no claim, which are its own claim's, a raise the release before
// wrote among them. It is the same read every way, with the issue, the role and the claim as more
// terms that an empty string leaves out, so a project-wide wake's answer is what it always was. A
// published notice's raise is finished and deleted, so any raise it finds is still to publish.
func (s *Postgres) ControllerNoticePending(ctx context.Context, tx pgx.Tx, project string, kind NoticeKind, issue string, role claim.Role, token claim.Token) (bool, error) {
	var pending bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from message_raises
		where kind = '`+string(OutboxKindControllerNotice)+`' and project = $1 and sub_kind = $2
		and ($3 = '' or issue = $3) and ($4 = '' or role = $4)
		and (($4 = '' and $5 = '') or claim = $5))`,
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
	rows, err := tx.Query(ctx, `select distinct issue from message_raises
		where kind = $1 and project = $2 and sub_kind = $3
		and issue = any($4) and ($5 = '' or role = $5)`,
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

// OwnerStepPending reads whether issue still holds an unpublished owner-step raise of the run step
// names. A published raise is finished and deleted, so any such raise is one still to publish. An
// owner-step of another run of the place, or of another place, is not that telling: the executor
// finishes it undelivered when it runs (the daemon's ownerStepRuns).
func (s *Postgres) OwnerStepPending(ctx context.Context, tx pgx.Tx, issue string, step NoticeStep) (bool, error) {
	var pending bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from message_raises where kind = $1 and issue = $2 and sub_kind = $3
		and refs->'ownerStep'->>'task' = $4 and refs->'ownerStep'->>'kind' = $5
		and (refs->'ownerStep'->>'place')::int = $6 and (refs->'ownerStep'->>'starts')::bigint = $7)`,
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

// QueuedMergeForwardAsk is Store.QueuedMergeForwardAsk: a delivered or ended raise is finished and
// deleted, so any merge-forward raise of the ask's step, role and head still standing is queued.
func (s *Postgres) QueuedMergeForwardAsk(ctx context.Context, tx pgx.Tx, issue string, role claim.Role, head string) (bool, error) {
	var queued bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from message_raises where kind = $1 and issue = $2
		and sub_kind = $3 and role = $4 and refs->>'head' = $5)`,
		string(OutboxKindMergeForward), issue, string(MergeForwardAsk), string(role), head).Scan(&queued); err != nil {
		return false, fmt.Errorf("read the queued merge-forward asks of %s: %w", issue, err)
	}
	return queued, nil
}

// QueuedConflictNotice is Store.QueuedConflictNotice: a delivered or ended raise is finished and
// deleted, so any role_message raise to owner whose conflict names the same generation, phase, pull
// request and head still standing is queued, whatever launch it was sent at.
func (s *Postgres) QueuedConflictNotice(ctx context.Context, tx pgx.Tx, issue string, owner claim.Token, conflict ConflictDelivery) (bool, error) {
	var queued bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from message_raises where kind = $1 and issue = $2 and role = $3
		and refs->'conflict'->>'generation' = $4 and refs->'conflict'->>'phase' = $5
		and refs->'conflict'->>'repo' = $6 and refs->'conflict'->>'number' = $7 and refs->'conflict'->>'head' = $8)`,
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

// OlderRoleMessageQueued says whether issue still holds a role_message raise for role, other than a
// conflict notice, older than raise id, due, running or backing off. Role messages reach a role in
// the order they were made (internal/daemon's roleMessage): each retries on its own backoff, so a
// newer one can come due first. A conflict notice keeps its own lane of rules (internal/daemon's
// conflictRoleMessage) and is not ordered with them.
func (s *Postgres) OlderRoleMessageQueued(ctx context.Context, tx pgx.Tx, issue, role string, id int64) (bool, error) {
	var queued bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from message_raises
		where issue = $1 and id < $3 and kind = `+sqlText(string(OutboxKindRoleMessage))+`
			and role = $2 and refs->'conflict' is null)`,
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

// OldestRoleMessage is the oldest role_message raise of issue for role, other than a conflict
// notice and raise except, still standing, and whether there is one: the one the order of role
// messages lets run once except, a role message that finishes, is gone (OlderRoleMessageQueued).
// except is read past because a finish may write before its delete. Its NextAt is the moment the
// carrier holds it due at, zero for one it holds no words of.
func (s *Postgres) OldestRoleMessage(ctx context.Context, tx pgx.Tx, issue, role string, except int64) (OutboxRow, bool, error) {
	var row OutboxRow
	err := tx.QueryRow(ctx, `select id, kind, issue, created_at from message_raises
		where issue = $1 and id <> $3 and kind = `+sqlText(string(OutboxKindRoleMessage))+`
			and role = $2 and refs->'conflict' is null
		order by id limit 1`, issue, role, except).Scan(&row.ID, &row.Kind, &row.Issue, &row.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return OutboxRow{}, false, nil
	}
	if err != nil {
		return OutboxRow{}, false, fmt.Errorf("read the oldest role message of %s for %s: %w", issue, role, err)
	}
	if entry, ok := raises.Held(tx, row.ID); ok {
		row.NextAt = entry.NextAt
	}
	return row, true, nil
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

// UnfinishedLanes is every lane of project's issues with a row still in the outbox — due, running,
// backing off or held — by issue then lane: the lanes the runner needs an executor for. The kinds
// left are read and sorted into lanes here (LaneOf), rather than mapped in SQL, so laneKinds stays
// the one place a kind's lane is written down however many lanes there are. A kind this binary has
// no lane for — a row a newer release's daemon queued, left in place across a rollback, or queued
// in the seconds before this daemon's check found that daemon holding the project — is left out:
// this daemon has no executor for it either, and a daemon of the release that wrote it runs it.
func (s *Postgres) UnfinishedLanes(ctx context.Context, tx pgx.Tx, project string) ([]LaneKey, error) {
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
// issue's pod was built without the slot its claim runs in or the role of its step, or, for a start
// on a task's own branch, by a daemon whose shim cannot adopt that branch
// (pods.StartWaitsForPodSQL), one for each role, claim and task branch and in the order of its
// oldest row, each with the claim and slot it acts on (claim.ResolveSlot), its task branch
// ("" for the issue's own), and when its wait began: the oldest awaits_pod_since of its rows
// that wait. RetryOutbox writes that column, by the daemon's clock, at the first try of a row that
// ends in the wait and keeps it at each later one, so it is the moment the wait began; a row's
// created_at is not, since a start may begin to wait long after its row was queued. It is the
// daemon's one read of the starts that wait: the served state names each by its claim
// (internal/projection), and the walk and a launch ask the pod for its slot, and whether it can
// adopt the branch (internal/daemon's startsWaitingForPod). A name no role need have
// (`implementer-2`) is the slot of a start a second agent of a role brings up.
func (s *Postgres) StartsWaitingForPodSince(ctx context.Context, tx pgx.Tx, project string) (map[string][]WaitingStart, error) {
	token, err := claim.ProjectToken(project)
	if err != nil {
		return nil, fmt.Errorf("read when the starts of %s that wait for their pod began to wait: %w", project, err)
	}
	rows, err := tx.Query(ctx, `select issue, payload->>'role', coalesce(payload->>'claim', ''), coalesce(payload->>'branch', ''), awaits_pod_since from outbox
		where project = $1 and `+pods.StartWaitsForPodSQL("outbox")+` order by id`, project)
	if err != nil {
		return nil, fmt.Errorf("read when the starts of %s that wait for their pod began to wait: %w", project, err)
	}
	defer rows.Close()
	waiting := map[string][]WaitingStart{}
	for rows.Next() {
		var issue, claimed string
		var start WaitingStart
		if err := rows.Scan(&issue, &start.Role, &claimed, &start.Branch, &start.Since); err != nil {
			return nil, fmt.Errorf("read when the starts of %s that wait for their pod began to wait: %w", project, err)
		}
		if start.Token, start.Slot, err = claim.ResolveSlot(token, issue, start.Role, claim.Token(claimed)); err != nil {
			return nil, fmt.Errorf("read when the starts of %s that wait for their pod began to wait: %w", project, err)
		}
		// The rows come ordered by id; the starts that resolve to one (role, claim, branch) — an
		// unnamed start and one naming the role's own token among them — are merged here, at the
		// oldest row's place and the earliest wait, so this loop is the one statement of the
		// grouping, order and earliest Since.
		if at := slices.IndexFunc(waiting[issue], func(w WaitingStart) bool {
			return w.Role == start.Role && w.Token == start.Token && w.Branch == start.Branch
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
// (outboxPauseFree negated) and that is due and under no live lease, and every raise of a kind a
// pause holds that the carrier holds due and no run holds (pauseHeldRaises), by next_at then id:
// what the state lists under the pause (decision 25 of dispatch://INFRA-3759). It is the lanes' own
// rule read back, so what it lists is exactly what the lanes hold for the pause, and it lists
// nothing while no pause is open. A row not yet due waits on its own time and is listed once it
// comes due; a row a lane leased before the pause runs to its end and is not listed. project is the
// Dispatch key.
func (s *Postgres) PauseHeldRows(ctx context.Context, tx pgx.Tx, project string, now time.Time) ([]PauseHeldRow, error) {
	held, err := pauseHeldRows(ctx, tx, string(pauseHeldRowsSQL), project, now)
	if err != nil {
		return nil, err
	}
	raised, err := pauseHeldRaises(ctx, tx, project, now, 0)
	if err != nil {
		return nil, err
	}
	return byDue(append(held, raised...)), nil
}

// MarkPauseHeldRows is PauseHeldRows for the resume of pause, the project's open pause, run in
// the resume's own transaction before it ends that pause (store's ResumeRequest.MarkHeld): the
// one statement that lists the rows the pause holds writes pause on each of them
// (OutboxRow.HeldByPause), and the raises it holds take the same mark in the book once the
// resume commits (raises.Entry.HeldByPause, never stored), so the rows it marks are the rows the
// resume logs as released, and each carries the pause when it runs after the resume, whatever
// its kind or due time. No lane runs a held row before that statement or between it and the
// resume's commit: the pause stands until that commit, and its rule holds every such row. A
// restart while the project is paused changes nothing of it, since the marks are written by the
// resume alone.
func (s *Postgres) MarkPauseHeldRows(ctx context.Context, tx pgx.Tx, project string, pause int64, now time.Time) ([]PauseHeldRow, error) {
	held, err := pauseHeldRows(ctx, tx, string(markPauseHeldRowsSQL), project, now, pause)
	if err != nil {
		return nil, err
	}
	raised, err := pauseHeldRaises(ctx, tx, project, now, pause)
	if err != nil {
		return nil, err
	}
	return byDue(append(held, raised...)), nil
}

// byDue is rows by next_at then id, the order the lanes run them in.
func byDue(rows []PauseHeldRow) []PauseHeldRow {
	slices.SortStableFunc(rows, func(x, y PauseHeldRow) int {
		if c := x.NextAt.Compare(y.NextAt); c != 0 {
			return c
		}
		return cmp.Compare(x.ID, y.ID)
	})
	return rows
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

// pauseHeldRaiseKinds is the message kinds a pause holds (pauseHolds), as the store spells them.
var pauseHeldRaiseKinds = func() []string {
	var held []string
	for _, hold := range pauseHolds {
		if hold.op == "" && raises.IsMessage(string(hold.kind)) {
			held = append(held, string(hold.kind))
		}
	}
	return held
}()

// pauseHeldRaises is the raises of project's issues that the project's open pause holds at now:
// each raise of a kind a pause holds while an open pause names the project, that the carrier holds
// due at now and no run holds, the lanes' own rule read back. A pause above 0 is the resume's mark,
// which the carrier's entry of each takes once tx commits: it is the lane's state, held in memory
// as the rest of it is, and a start of the raise's role wakes it under that pause.
func pauseHeldRaises(ctx context.Context, tx pgx.Tx, project string, now time.Time, pause int64) ([]PauseHeldRow, error) {
	token, err := claim.ProjectToken(project)
	if err != nil {
		return nil, fmt.Errorf("list the raises %s's pause holds: %w", project, err)
	}
	rows, err := tx.Query(ctx, `select id, kind, issue, role, claim, created_at from message_raises
		where project = $1 and kind = any($2)
			and exists (select 1 from project_pauses pause where pause.project = $1 and pause.ended_at is null)
		order by id`, project, pauseHeldRaiseKinds)
	if err != nil {
		return nil, fmt.Errorf("list the raises %s's pause holds: %w", project, err)
	}
	defer rows.Close()
	held := []PauseHeldRow{}
	var marked []int64
	for rows.Next() {
		var row PauseHeldRow
		var role, named string
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &role, &named, &row.CreatedAt); err != nil {
			return nil, fmt.Errorf("list the raises %s's pause holds: %w", project, err)
		}
		entry, ok := raises.Held(tx, row.ID)
		if !ok || entry.Running || entry.NextAt.After(now) {
			continue
		}
		row.Payload, row.NextAt, row.Attempts, row.LastError, row.HeldByPause = entry.Payload, entry.NextAt, entry.Attempts, entry.LastError, entry.HeldByPause
		if pause > 0 {
			row.HeldByPause = pause
			marked = append(marked, row.ID)
		}
		row.Claim = pauseHeldClaim(token, row.OutboxRow, role, claim.Token(named))
		row.WaitedSeconds = max(0, int64(now.Sub(row.NextAt).Seconds()))
		held = append(held, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the raises %s's pause holds: %w", project, err)
	}
	for _, id := range marked {
		raises.AmendOnCommit(ctx, tx, id, func(e *raises.Entry) { e.HeldByPause = pause })
	}
	return held, nil
}

// pauseHeldClaim is the claim a held row is for, where the row names one, and "" where it names
// none (PauseHeldRow). project is the project token, role the payload's `role` and named its
// `claim`, as a raise's identity holds them. A start, a phase-ended message, a hook's words, an
// update ask and a merge forward's message are for the claim they name, which their writer names
// wherever it is not the role's own token, and otherwise for the role's own claim on the row's own
// issue, as the executors read it (ClaimOrOwn, SuperviseRequest.ClaimOf). The merge-queue message
// goes to the issue's merger, whose token its executor builds (the daemon's mergeQueueRemoval); a
// role message names the claim's token itself (record.RoleMessage.Role); and a kept prompt to an
// agent of a task names the claim it carries, the worker on that agent's step, which can be another
// role's claim (record.CapPrompt.Claim, the daemon's capPrompt).
func pauseHeldClaim(project string, row OutboxRow, role string, named claim.Token) claim.Token {
	switch row.Kind {
	case OutboxKindSupervise, OutboxKindPhaseEnded, OutboxKindHookPrompt, OutboxKindUpdateAsk, OutboxKindMergeForward:
		if named != "" {
			return named
		}
	case OutboxKindMergeQueueRemoval:
		role = string(claim.RoleMerger)
	case OutboxKindRoleMessage:
		if _, ok := claim.Token(role).Slot(); ok {
			return claim.Token(role)
		}
		return ""
	case OutboxKindCapPrompt:
		return named
	default:
		return ""
	}
	token, err := claim.NewToken(project, row.Issue, claim.Role(role))
	if err != nil {
		return ""
	}
	return token
}

// WaitingNotices is every notice raise of project the carrier holds due after now, by id, with its
// words: a held catch-up the wake pacing has not let out, and a notice that waits on its backoff or
// on Envoy's answer. A raise whose words this process never had is none of them.
func (s *Postgres) WaitingNotices(ctx context.Context, tx pgx.Tx, project string, now time.Time) ([]OutboxRow, error) {
	rows, err := tx.Query(ctx, `select id, kind, issue, created_at from message_raises
		where kind = '`+string(OutboxKindNotice)+`' and project = $1 order by id`, project)
	if err != nil {
		return nil, fmt.Errorf("list waiting notices: %w", err)
	}
	defer rows.Close()
	waiting := []OutboxRow{}
	for rows.Next() {
		var row OutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.CreatedAt); err != nil {
			return nil, fmt.Errorf("list waiting notices: %w", err)
		}
		entry, ok := raises.Held(tx, row.ID)
		if !ok || entry.Lost || !entry.NextAt.After(now) {
			continue
		}
		row.Payload, row.NextAt, row.Attempts, row.LastError, row.HeldByPause = entry.Payload, entry.NextAt, entry.Attempts, entry.LastError, entry.HeldByPause
		waiting = append(waiting, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list waiting notices: %w", err)
	}
	return waiting, nil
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

// PendingStatusWrites lists every Dispatch status write of project's issues the outbox has not
// finished: due now, in flight, backing off after a failed attempt, or waiting behind an older
// write for the same issue. Finishing deletes the row, so each one left is a write the outbox has
// not finished; a write that reached Dispatch whose finish failed stays listed until its lease
// expires and the rerun finishes it. Oldest first: the order one issue's statuses run in
// (outboxInOrder).
func (s *Postgres) PendingStatusWrites(ctx context.Context, tx pgx.Tx, project string) ([]OutboxRow, error) {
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
	var payload []byte
	var stateSeq, stateTx *int64
	var stateAt *time.Time
	if err := row.Scan(append([]any{&out.ID, &kind, &out.Issue, &payload, &out.Attempts, &out.NextAt, &out.LastError,
		&out.CreatedAt, &out.LeaseToken, &out.LeaseUntil, &out.HeldByPause, &out.AwaitsPodSince, &stateSeq, &stateAt, &stateTx}, extra...)...); err != nil {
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
