package record

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

type TakeInState string

const (
	TakeInPending TakeInState = "pending"
	TakeInTaken   TakeInState = "taken"
	TakeInRefused TakeInState = "refused"
)

type TakeIn struct {
	Operation, Issue, Tree, Parent string
	ExpectedParent                 *string
	Session, Task, BlockID         string
	IncludeChildren                bool
	Issues                         []string
	State                          TakeInState
	RefusalCode, RefusalMessage    string
}

func (s *Postgres) TakeIn(ctx context.Context, tx pgx.Tx, operation string) (*TakeIn, error) {
	t := TakeIn{Operation: operation}
	err := tx.QueryRow(ctx, `select issue, tree, parent, expected_parent, session, task, block_id, include_children, issues,
		state, refusal_code, refusal_message from take_ins where operation = $1`, operation).Scan(
		&t.Issue, &t.Tree, &t.Parent, &t.ExpectedParent, &t.Session, &t.Task, &t.BlockID, &t.IncludeChildren, &t.Issues,
		&t.State, &t.RefusalCode, &t.RefusalMessage)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read take-in %s: %w", operation, err)
	}
	return &t, nil
}

func (s *Postgres) PutTakeIn(ctx context.Context, tx pgx.Tx, t TakeIn) error {
	tag, err := tx.Exec(ctx, `insert into take_ins (operation, issue, tree, parent, expected_parent, session, task,
		block_id, include_children, issues, state) values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 'pending')`,
		t.Operation, t.Issue, t.Tree, t.Parent, t.ExpectedParent, t.Session, t.Task, t.BlockID, t.IncludeChildren, t.Issues)
	noteRowsWritten(ctx, tag)
	return err
}

func (s *Postgres) SettleTakeIn(ctx context.Context, tx pgx.Tx, t TakeIn, moved map[string]uint64) error {
	var generation *uint64
	if t.State == TakeInTaken {
		g := moved[t.Issue]
		generation = &g
	}
	if moved == nil {
		moved = map[string]uint64{}
	}
	tag, err := tx.Exec(ctx, `update take_ins set state = $2, generation = $3, moved = $4,
		refusal_code = $5, refusal_message = $6,
		issues = case when $2 = 'taken' then array(select unnest(issues) union select jsonb_object_keys($4) order by 1) else issues end
		where operation = $1 and state = 'pending'`,
		t.Operation, t.State, generation, moved, t.RefusalCode, t.RefusalMessage)
	noteRowsWritten(ctx, tag)
	return err
}

func (s *Postgres) TakeInHolds(ctx context.Context, tx pgx.Tx, issues []Issue) (pending map[string]string, taken map[string]struct{}, err error) {
	if len(issues) == 0 {
		return nil, nil, nil
	}
	keys := make([]string, len(issues))
	for i, issue := range issues {
		keys[i] = issue.Key
	}
	rows, err := tx.Query(ctx, `select i.key, t.tree, t.state from take_ins t
		cross join unnest(t.issues) k(key) join issues i using (key)
		where t.issues && $1::text[] and i.key = any($1::text[]) and t.state in ('pending','taken')
		and (t.state = 'pending' or (i.tree = t.tree and (t.moved->>i.key)::bigint <= i.generation and i.phase = 'admitted'))`, keys)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key, tree string
		var state TakeInState
		if err := rows.Scan(&key, &tree, &state); err != nil {
			return nil, nil, err
		}
		if state == TakeInPending {
			if pending == nil {
				pending = make(map[string]string)
			}
			pending[key] = tree
		} else {
			if taken == nil {
				taken = make(map[string]struct{})
			}
			taken[key] = struct{}{}
		}
	}
	return pending, taken, rows.Err()
}

func (s *Postgres) TakenIn(ctx context.Context, tx pgx.Tx, issue Issue) (bool, error) {
	var taken bool
	err := tx.QueryRow(ctx, `select exists (select 1 from take_ins
		where state = 'taken' and issues @> array[$1::text] and tree = $2 and (moved->>$1)::bigint <= $3)`,
		issue.Key, issue.Tree, issue.Generation).Scan(&taken)
	return taken, err
}

type TakeInStart struct {
	Role       claim.Role
	Generation uint64
	Acting     bool
}

func (s *Postgres) TakeInStarts(ctx context.Context, tx pgx.Tx, issue string) ([]TakeInStart, error) {
	rows, err := tx.Query(ctx, `select payload->>'role', (payload->>'generation')::bigint,
		coalesce(lease_token <> '' and lease_until > now(), false)
		from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' order by id`, issue)
	if err != nil {
		return nil, fmt.Errorf("read queued starts of %s: %w", issue, err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (TakeInStart, error) {
		var start TakeInStart
		err := row.Scan(&start.Role, &start.Generation, &start.Acting)
		return start, err
	})
}
