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

func (s *Postgres) OwnerStepPending(ctx context.Context, tx pgx.Tx, issue string, step NoticeStep) (bool, error) {
	var pending bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from outbox where issue = $2
		and ((kind = $1 and payload->>'kind' = $3) or (kind = $8 and payload->>'op' = 'start'))
		and payload->'ownerStep'->>'task' = $4 and payload->'ownerStep'->>'kind' = $5
		and (payload->'ownerStep'->>'place')::int = $6 and (payload->'ownerStep'->>'starts')::bigint = $7)`,
		string(OutboxKindNotice), issue, string(OwnerStepNotice), step.Task, step.Kind, step.Place, step.Starts,
		string(OutboxKindSupervise)).Scan(&pending); err != nil {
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

// outboxDueArgs are the parameters $1 to $7 that outboxClaimable names, then own from $8: the time,
// the kinds outboxInOrder orders (dispatch_status, supervise, the state lane's kinds, worker_event
// and attestation_record) and the lifecycle lane's kinds that outboxLaneFree reads.
func outboxDueArgs(now time.Time, own ...any) []any {
	return append([]any{now, string(OutboxKindDispatchStatus), string(OutboxKindSupervise),
		lifecycleKindNames, stateKindNames, string(OutboxKindWorkerEvent), string(OutboxKindAttestationRecord)}, own...)
}

func kindNames(kinds []OutboxKind) []string {
	names := make([]string, len(kinds))
	for i, kind := range kinds {
		names[i] = string(kind)
	}
	return names
}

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

// backing off.
func (s *Postgres) OutboxQueued(ctx context.Context, tx pgx.Tx, issue string, kind OutboxKind) (bool, error) {
	var queued bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from outbox where issue = $1 and kind = $2)`,
		issue, string(kind)).Scan(&queued); err != nil {
		return false, fmt.Errorf("read whether a %s row of %s is still queued: %w", kind, issue, err)
	}
	return queued, nil
}

const roleMessageOrders = `first_publish->'task_notice_target'->>'waiting_for_failure' is distinct from 'true'
	and send_fault->>'` + taskBriefWaitKey + `' is distinct from 'true'`

func (s *Postgres) OlderRoleMessageQueued(ctx context.Context, tx pgx.Tx, issue, role string, check *TaskCheckFailure, id int64, session string) (bool, error) {
	var failure TaskCheckFailure
	if check != nil {
		failure = *check
	}
	var queued bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from outbox
		where issue = $1 and id < $3 and kind = $8
			and coalesce(first_publish->'task_notice_target'->>'role', payload->>'role') = $2 and payload->'conflict' is null
			and `+roleMessageOrders+`
			and ($7 = '' or coalesce(first_publish->'task_notice_target'->>'session', '') in ('', $7))
			and not ($6 <> '' and task_check_failure is null and starts_with(payload->>'body', 'The CI job for check '))
			and (lower(task_check_failure->>'repository') = lower($4)
				and task_check_failure->>'pull' = $5
				and task_check_failure->>'head' <> $6) is not true)`,
		issue, role, id, failure.Repository, strconv.Itoa(failure.Pull), failure.Head, session, string(OutboxKindRoleMessage)).Scan(&queued); err != nil {
		return false, fmt.Errorf("read whether an older role message of %s for %s is still queued: %w", issue, role, err)
	}
	return queued, nil
}

func (s *Postgres) OldestRoleMessage(ctx context.Context, tx pgx.Tx, issue, role string, except int64) (OutboxRow, bool, error) {
	row, err := scanOutbox(tx.QueryRow(ctx, `select `+outboxColumns+` from outbox
		where issue = $1 and id <> $3 and kind = $4
			and payload->>'role' = $2 and payload->'conflict' is null
			and `+roleMessageOrders+`
		order by id limit 1`, issue, role, except, string(OutboxKindRoleMessage)))
	if errors.Is(err, pgx.ErrNoRows) {
		return OutboxRow{}, false, nil
	}
	if err != nil {
		return OutboxRow{}, false, fmt.Errorf("read the oldest role message of %s for %s: %w", issue, role, err)
	}
	return row, true, nil
}

// CloseRequestQueued states whether the issue's close request of the given generation still waits
// in the outbox: the daemon asked Dispatch's verified close and has not yet taken Dispatch's close.
// A close queued before generations fenced it carries none and counts for every generation.
// A CloseLook asks for no close and does not count.
func (s *Postgres) CloseRequestQueued(ctx context.Context, tx pgx.Tx, issue string, generation uint64) (bool, error) {
	var queued bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from outbox where `+closeRequestSQL+`)`, issue, int64(generation)).Scan(&queued); err != nil {
		return false, fmt.Errorf("read the queued close request of %s: %w", issue, err)
	}
	return queued, nil
}

const closeRequestSQL = `issue = $1 and kind = '` + string(OutboxKindDispatchStatus) + `' and payload->>'kind' = '` + string(CloseStatusRow) + `'
	and coalesce((payload->>'closeGeneration')::bigint, 0) in (0, $2) and (` + onlyLooksSQL + `) is not true`

// QueuedCloseRequest is a close request that waits in the outbox, or that a run holds under a live lease.
type QueuedCloseRequest struct {
	Reason string
	Held   bool
}

// NewestCloseRequest is the newest of the issue's close requests that CloseRequestQueued counts, nil
// where there is none. The requests of an issue run in order, so a held newest one is the only one.
// No run claims or ends it before the caller's transaction is over.
func (s *Postgres) NewestCloseRequest(ctx context.Context, tx pgx.Tx, issue string, generation uint64) (*QueuedCloseRequest, error) {
	var newest QueuedCloseRequest
	err := tx.QueryRow(ctx, `select coalesce(payload->>'reason', ''), coalesce(lease_token <> '' and lease_until > now(), false)
		from outbox where `+closeRequestSQL+` order by id desc limit 1 for update`, issue, int64(generation)).Scan(&newest.Reason, &newest.Held)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the newest queued close request of %s: %w", issue, err)
	}
	return &newest, nil
}

// CloseRequestBeside states whether another close request of the row's issue is queued beside the
// row, which is a close request of the given generation. It locks the row before it looks, so it
// sees a request that a transaction holding the row through NewestCloseRequest queues at that moment.
func (s *Postgres) CloseRequestBeside(ctx context.Context, tx pgx.Tx, row OutboxRow, generation uint64) (bool, error) {
	if _, err := tx.Exec(ctx, `select 1 from outbox where id = $1 for update`, row.ID); err != nil {
		return false, fmt.Errorf("lock the close request %d of %s: %w", row.ID, row.Issue, err)
	}
	var beside bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from outbox where `+closeRequestSQL+` and id <> $3)`,
		row.Issue, int64(generation), row.ID).Scan(&beside); err != nil {
		return false, fmt.Errorf("read the close request beside row %d of %s: %w", row.ID, row.Issue, err)
	}
	return beside, nil
}

// DropCloseRequestsBeside drops the close requests that CloseRequestBeside finds, for a run that ends
// the row with no refusal. It drops none where the row asks for no close any more: a request queued
// after another write dropped the row stands on its own.
func (s *Postgres) DropCloseRequestsBeside(ctx context.Context, tx pgx.Tx, row OutboxRow) error {
	var generation int64
	err := tx.QueryRow(ctx, `select coalesce((payload->>'closeGeneration')::bigint, 0) from outbox
		where id = $1 and issue = $2 and kind = $3 and payload->>'kind' = $4 and (`+onlyLooksSQL+`) is not true for update`,
		row.ID, row.Issue, string(OutboxKindDispatchStatus), string(CloseStatusRow)).Scan(&generation)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("lock the close request %d of %s: %w", row.ID, row.Issue, err)
	}
	if _, err := tx.Exec(ctx, `delete from outbox where `+closeRequestSQL+` and id <> $3`, row.Issue, generation, row.ID); err != nil {
		return fmt.Errorf("drop the close requests beside row %d of %s: %w", row.ID, row.Issue, err)
	}
	return nil
}

// OutboxWaiting is the issue's next row of the kind that no lane runs. A CloseLook writes nothing
// and does not count.
func (s *Postgres) OutboxWaiting(ctx context.Context, tx pgx.Tx, issue string, kind OutboxKind) (OutboxRow, bool, error) {
	row, err := scanOutbox(tx.QueryRow(ctx, `select `+outboxColumns+` from outbox
		where issue = $1 and kind = $2 and not coalesce(lease_token <> '' and lease_until > now(), false)
		and (`+onlyLooksSQL+`) is not true
		order by next_at, id limit 1 for update`, issue, string(kind)))
	if errors.Is(err, pgx.ErrNoRows) {
		return OutboxRow{}, false, nil
	}
	if err != nil {
		return OutboxRow{}, false, fmt.Errorf("read the %s row of %s that waits to run: %w", kind, issue, err)
	}
	return row, true, nil
}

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

// HeldRows lists due lifecycle rows waiting for a live lifecycle lease or an older task-finished
// notice, in due order. A notice holds a close even while the notice waits for a retry.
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

func (s *Postgres) StartsWaitingForPodSince(ctx context.Context, tx pgx.Tx, project string) (map[string][]WaitingStart, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	return startsWaitingForPod(ctx, tx, "", project)
}

// StartsOfIssueWaitingForPod reads of one issue what StartsWaitingForPodSince reads of its project.
func (s *Postgres) StartsOfIssueWaitingForPod(ctx context.Context, tx pgx.Tx, project, issue string) (map[string][]WaitingStart, error) {
	return startsWaitingForPod(ctx, tx, " and issue = $2", project, issue)
}

func startsWaitingForPod(ctx context.Context, tx pgx.Tx, of, project string, more ...any) (map[string][]WaitingStart, error) {
	token, err := claim.ProjectToken(project)
	if err != nil {
		return nil, fmt.Errorf("read when the starts of %s that wait for their pod began to wait: %w", project, err)
	}
	rows, err := tx.Query(ctx, `select issue, payload->>'role', coalesce(payload->>'claim', ''), awaits_pod_since from outbox
		where project = $1 and `+pods.StartWaitsForPodSQL("outbox")+of+` order by id`, append([]any{project}, more...)...)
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

func (s *Postgres) PauseHeldRows(ctx context.Context, tx pgx.Tx, project string, now time.Time) ([]PauseHeldRow, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	return pauseHeldRows(ctx, tx, string(pauseHeldRowsSQL), project, now)
}

func (s *Postgres) MarkPauseHeldRows(ctx context.Context, tx pgx.Tx, project string, pause int64, now time.Time) ([]PauseHeldRow, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	return pauseHeldRows(ctx, tx, string(markPauseHeldRowsSQL), project, now, pause)
}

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

func pauseHeldClaim(project string, row OutboxRow, role string, named claim.Token) claim.Token {
	switch row.Kind {
	case OutboxKindSupervise, OutboxKindPhaseEnded, OutboxKindHookPrompt, OutboxKindUpdateAsk, OutboxKindAgentMessage, OutboxKindReportReturn:
		token, err := rowClaimOf(project, row.Issue, claim.Role(role), named)
		if err != nil {
			return ""
		}
		return token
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
	}
	return ""
}

func (s *Postgres) WaitingNotices(ctx context.Context, tx pgx.Tx, project string, now time.Time) ([]OutboxRow, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	return waitingNotices(ctx, tx, "", project, now)
}

// WaitingNoticesOfIssue reads of one issue what WaitingNotices reads of its project.
func (s *Postgres) WaitingNoticesOfIssue(ctx context.Context, tx pgx.Tx, project, issue string, now time.Time) ([]OutboxRow, error) {
	return waitingNotices(ctx, tx, " and issue = $3", project, now, issue)
}

func waitingNotices(ctx context.Context, tx pgx.Tx, of, project string, now time.Time, more ...any) ([]OutboxRow, error) {
	rows, err := tx.Query(ctx, `select `+outboxColumns+` from outbox
		where kind = '`+string(OutboxKindNotice)+`' and next_at > $1 and project = $2`+of+` order by id`, append([]any{now, project}, more...)...)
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

// EarlierNotices reads the notice rows of tree before row id, in id order, and which of them carry
// the mark that they fail for what they send next (MarkNoticeFailsForItself): a row with an attempt
// behind it whose mark is the event id noticeSendState gives for the row as the same statement reads
// it.
func (s *Postgres) EarlierNotices(ctx context.Context, tx pgx.Tx, tree string, id int64) ([]OutboxRow, map[int64]bool, error) {
	rows, err := tx.Query(ctx, `select `+outboxColumns+`, o.attempts > 0 and exists (select 1 from processed_events p
			where p.source = $4 and p.event_id = `+noticeSendState+`)
		from outbox o
		where kind = $1 and id < $2 and issue in (select key from issues where tree = $3)
		order by id`, string(OutboxKindNotice), id, tree, noticeFailsForItselfSource)
	if err != nil {
		return nil, nil, fmt.Errorf("read the notices of %s before row %d: %w", tree, id, err)
	}
	defer rows.Close()
	earlier, marked := []OutboxRow{}, map[int64]bool{}
	for rows.Next() {
		var carries bool
		row, err := scanOutbox(rows, &carries)
		if err != nil {
			return nil, nil, fmt.Errorf("read the notices of %s before row %d: %w", tree, id, err)
		}
		earlier = append(earlier, row)
		if carries {
			marked[row.ID] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read the notices of %s before row %d: %w", tree, id, err)
	}
	return earlier, marked, nil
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

func scanOutbox(row scanner, extra ...any) (OutboxRow, error) {
	var out OutboxRow
	var kind string
	var payload, first, checkFailure []byte
	var stateSeq, stateTx *int64
	var stateAt *time.Time
	if err := row.Scan(append([]any{&out.ID, &kind, &out.Issue, &payload, &out.Attempts, &out.NextAt, &out.LastError,
		&out.CreatedAt, &out.LeaseToken, &out.LeaseUntil, &out.HeldByPause, &out.AwaitsPodSince, &out.Refusals, &stateSeq, &stateAt, &stateTx, &first, &checkFailure,
		&out.FirstAttemptAt}, extra...)...); err != nil {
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
		saved := new(FirstPublish)
		if err := json.Unmarshal(first, saved); err != nil {
			out.FirstPublishErr = firstPublishShapeError(err)
		} else {
			out.FirstPublish = saved
		}
	}
	if checkFailure != nil {
		if err := json.Unmarshal(checkFailure, &out.TaskCheckFailure); err != nil {
			return OutboxRow{}, fmt.Errorf("read the CI check failure of outbox row %d: %w", out.ID, err)
		}
	}
	return out, nil
}

// firstPublishShapeError names the field of a first_publish that does not fit FirstPublish and the
// JSON kind it holds, and no value: a person may have repaired the column by hand, and the payload it
// carries is the notice's text.
func firstPublishShapeError(err error) error {
	var typed *json.UnmarshalTypeError
	if !errors.As(err, &typed) {
		return fmt.Errorf("first_publish does not read as a saved publication: %w", err)
	}
	kind, _, _ := strings.Cut(typed.Value, " ")
	if typed.Field == "" {
		return fmt.Errorf("first_publish is a JSON %s, not an object of a saved publication", kind)
	}
	return fmt.Errorf("first_publish has a JSON %s as its %s, not a %s", kind, typed.Field, typed.Type)
}

// StatePublication is how far the state lane has published a project.
// ClaimsVisibleAt is the instant as of which a publishing daemon's state reads show the project's
// claims, in place of their own clock; it is zero until the first publication of claims.
type StatePublication struct {
	Seq             int64
	StateID         string
	ClaimsVisibleAt time.Time
}

func (s *Postgres) StatePublication(ctx context.Context, tx pgx.Tx, project string) (StatePublication, error) {
	var published StatePublication
	var id *string
	var visibleAt *time.Time
	if err := tx.QueryRow(ctx, `select coalesce(max(last_seq), 0), max(store_id::text), max(claims_visible_at) from state_publication where project = $1`,
		project).Scan(&published.Seq, &id, &visibleAt); err != nil {
		return StatePublication{}, fmt.Errorf("read the state publication of %s: %w", project, err)
	}
	if id != nil {
		published.StateID = *id
	}
	if visibleAt != nil {
		published.ClaimsVisibleAt = visibleAt.UTC()
	}
	return published, nil
}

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
