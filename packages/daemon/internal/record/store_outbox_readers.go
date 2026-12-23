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

func (s *Postgres) QueuedMergeForwardAsk(ctx context.Context, tx pgx.Tx, issue string, role claim.Role, head string) (bool, error) {
	var queued bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from outbox where kind = $1 and issue = $2
		and payload->>'step' = $3 and payload->>'role' = $4 and payload->>'head' = $5)`,
		string(OutboxKindMergeForward), issue, string(MergeForwardAsk), string(role), head).Scan(&queued); err != nil {
		return false, fmt.Errorf("read the queued merge-forward asks of %s: %w", issue, err)
	}
	return queued, nil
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

func outboxDueArgs(now time.Time, own ...any) []any {
	return append([]any{now, string(OutboxKindDispatchStatus), string(OutboxKindSupervise), string(OutboxKindIssueBranch),
		lifecycleKindNames, string(OutboxKindIssueRelease), stateKindNames}, own...)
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

func (s *Postgres) BranchQueued(ctx context.Context, tx pgx.Tx, issue string) (bool, error) {
	return s.OutboxQueued(ctx, tx, issue, OutboxKindIssueBranch)
}

func (s *Postgres) OutboxQueued(ctx context.Context, tx pgx.Tx, issue string, kind OutboxKind) (bool, error) {
	var queued bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from outbox where issue = $1 and kind = $2)`,
		issue, string(kind)).Scan(&queued); err != nil {
		return false, fmt.Errorf("read whether a %s row of %s is still queued: %w", kind, issue, err)
	}
	return queued, nil
}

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

func (s *Postgres) TaskBranchQueued(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, attempt int) (bool, error) {
	var queued bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from outbox where issue = $1 and kind = $2
		and (payload->>'generation')::bigint = $3 and payload->>'task' = $4 and coalesce((payload->>'attempt')::int, 0) = $5)`,
		issue, string(OutboxKindTaskBranch), int64(generation), task, attempt).Scan(&queued); err != nil {
		return false, fmt.Errorf("read whether the branch row of task %s of %s at generation %d, attempt %d, is still queued: %w", task, issue, generation, attempt, err)
	}
	return queued, nil
}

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

func (s *Postgres) ForwardMergeReadQueued(ctx context.Context, tx pgx.Tx, issue, id string) (bool, error) {
	var queued bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from outbox where issue = $1 and kind = $2
		and payload->>'id' = $3)`, issue, string(OutboxKindForwardMergeRead), id).Scan(&queued); err != nil {
		return false, fmt.Errorf("read whether the forward-merge read %s of %s is queued: %w", id, issue, err)
	}
	return queued, nil
}

func (s *Postgres) StepStopQueued(ctx context.Context, tx pgx.Tx, issue string, before int64) (bool, error) {
	var queued bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from outbox where issue = $1 and kind = $2
		and payload->>'op' = 'step_stop' and id < $3)`,
		issue, string(OutboxKindSupervise), before).Scan(&queued); err != nil {
		return false, fmt.Errorf("read whether a step stop of %s queued before row %d is still in the outbox: %w", issue, before, err)
	}
	return queued, nil
}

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
	var payload, first []byte
	var stateSeq, stateTx *int64
	var stateAt *time.Time
	if err := row.Scan(append([]any{&out.ID, &kind, &out.Issue, &payload, &out.Attempts, &out.NextAt, &out.LastError,
		&out.CreatedAt, &out.LeaseToken, &out.LeaseUntil, &out.HeldByPause, &out.AwaitsPodSince, &stateSeq, &stateAt, &stateTx, &first, &out.WriteMark}, extra...)...); err != nil {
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

type StatePublication struct {
	Seq     int64
	StateID string
}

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
