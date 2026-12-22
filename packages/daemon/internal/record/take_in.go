package record

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

type TakeInKind string

const (
	TakeInKindTakeIn   TakeInKind = "take_in"
	TakeInKindTakeover TakeInKind = "takeover"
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
	Kind                           TakeInKind
	Revision                       uint64
	Acknowledged                   []string
	RefusalCode, RefusalMessage    string
}

func (t *TakeIn) MatchesTarget(issue, tree, parent string) bool {
	return t.Issue == issue && t.Tree == tree && t.Parent == parent
}

func (t *TakeIn) MatchesRequest(issue, tree, parent, session, task string, includeChildren bool) bool {
	return t.MatchesTarget(issue, tree, parent) && t.Session == session && t.Task == task && t.IncludeChildren == includeChildren
}

type TakeoverAcknowledgement struct {
	Operation, Issue, Tree, Parent, Session string
	Revision                                uint64
}

func (a TakeoverAcknowledgement) MatchesTarget(issue, tree, parent string) bool {
	return a.Issue == issue && a.Tree == tree && a.Parent == parent
}

func TakeoverAcknowledgements(ctx context.Context, tx pgx.Tx, operation string) ([]TakeoverAcknowledgement, error) {
	rows, err := tx.Query(ctx, `select issue, tree, parent, session, revision
		from takeover_acknowledgements where operation = $1 order by session`, operation)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (TakeoverAcknowledgement, error) {
		a := TakeoverAcknowledgement{Operation: operation}
		err := row.Scan(&a.Issue, &a.Tree, &a.Parent, &a.Session, &a.Revision)
		return a, err
	})
}

func TakeoverAcknowledgedBy(ctx context.Context, tx pgx.Tx, operation, session string) (bool, error) {
	var found bool
	err := tx.QueryRow(ctx, `select exists (select from takeover_acknowledgements where operation = $1 and session = $2)`,
		operation, session).Scan(&found)
	return found, err
}

func PutTakeoverAcknowledgement(ctx context.Context, tx pgx.Tx, a TakeoverAcknowledgement) error {
	tag, err := tx.Exec(ctx, `insert into takeover_acknowledgements (operation, session, issue, tree, parent, revision)
		values ($1, $2, $3, $4, $5, $6) on conflict (operation, session) do nothing`,
		a.Operation, a.Session, a.Issue, a.Tree, a.Parent, a.Revision)
	noteRowsWritten(ctx, tag)
	return err
}

func TakeoverPlanVersion(ctx context.Context, tx pgx.Tx, issue string, generation uint64) (int, bool, error) {
	var version int
	err := tx.QueryRow(ctx, `select version from (
		select version, source from issue_plans
		where issue = $1 and generation = $2 order by version desc limit 1
	) latest where source = 'owner'`, issue, int64(generation)).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("read the plans in force of %s: %w", issue, err)
	}
	return version, true, nil
}

func (s *Postgres) TakeIn(ctx context.Context, tx pgx.Tx, operation string) (*TakeIn, error) {
	t := TakeIn{Operation: operation}
	err := tx.QueryRow(ctx, `select issue, tree, coalesce(parent, ''), expected_parent, session, task, block_id, include_children, issues,
		state, kind, revision, acknowledged, refusal_code, refusal_message from take_ins where operation = $1`, operation).Scan(
		&t.Issue, &t.Tree, &t.Parent, &t.ExpectedParent, &t.Session, &t.Task, &t.BlockID, &t.IncludeChildren, &t.Issues,
		&t.State, &t.Kind, &t.Revision, &t.Acknowledged, &t.RefusalCode, &t.RefusalMessage)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read take-in %s: %w", operation, err)
	}
	return &t, nil
}

func (s *Postgres) PutTakeIn(ctx context.Context, tx pgx.Tx, t TakeIn) error {
	if t.Kind == "" {
		t.Kind = TakeInKindTakeIn
	}
	if t.State == "" {
		t.State = TakeInPending
	}
	tag, err := tx.Exec(ctx, `insert into take_ins (operation, issue, tree, parent, expected_parent, session, task,
		block_id, include_children, issues, state, kind, revision, acknowledged)
		values ($1, $2, $3, nullif($4, ''), $5, $6, $7, $8, $9, $10, $11, $12, $13, coalesce($14::text[], '{}'))
		on conflict (operation) do nothing`,
		t.Operation, t.Issue, t.Tree, t.Parent, t.ExpectedParent, t.Session, t.Task, t.BlockID, t.IncludeChildren,
		t.Issues, t.State, t.Kind, t.Revision, t.Acknowledged)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("take-in operation %s already recorded", t.Operation)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) SettleTakeIn(ctx context.Context, tx pgx.Tx, t TakeIn, moved map[string]uint64) error {
	if moved == nil {
		moved = map[string]uint64{}
	}
	tag, err := tx.Exec(ctx, `update take_ins set state = $2, moved = $3,
		refusal_code = $4, refusal_message = $5,
		issues = case when $2 <> 'taken' then issues when kind = 'takeover' then $6::text[]
			else array(select unnest(issues) union select jsonb_object_keys($3) order by 1) end
		where operation = $1 and state = 'pending'`,
		t.Operation, t.State, moved, t.RefusalCode, t.RefusalMessage, t.Issues)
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
		where t.issues && $1::text[] and i.key = any($1::text[]) and t.kind = 'take_in' and t.state in ('pending','taken')
		and (t.state = 'pending' or (i.tree = t.tree and (t.moved->>i.key)::bigint <= i.generation
			and i.phase = 'admitted' and coalesce(i.next_change, 0) <> i.generation))`, keys)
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
	if OnNextChange(issue) {
		return false, nil
	}
	var taken bool
	err := tx.QueryRow(ctx, `select exists (select 1 from take_ins
		where kind = 'take_in' and state = 'taken' and issues @> array[$1::text] and tree = $2 and (moved->>$1)::bigint <= $3)`,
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

func (s *Postgres) ManagementRevision(ctx context.Context, tx pgx.Tx, issue string) (uint64, error) {
	var revision uint64
	err := tx.QueryRow(ctx, `select count(*) from take_ins where kind = 'takeover' and state = 'taken'
		and issues @> array[$1::text]`, issue).Scan(&revision)
	return revision, err
}

func (s *Postgres) PutTakeoverReading(ctx context.Context, tx pgx.Tx, issue, parent, status string, seq int64) error {
	tag, err := tx.Exec(ctx, `update issues set parent = nullif($2, ''), status = $3, dispatch_status = $3, last_dispatch_seq = $4
		where key = $1 and last_dispatch_seq <= $4`, issue, parent, status, seq)
	if err == nil && tag.RowsAffected() != 0 {
		noteIssueWrite(ctx, issue)
	}
	return err
}

func (s *Postgres) MoveTakeoverEnvironment(ctx context.Context, tx pgx.Tx, issue Issue, tree, project string) error {
	oldTree := issue.Tree
	tag, err := tx.Exec(ctx, `update issues set tree = $2, project = $3, linger_until = null, ancestry = '{}',
		slot_binding_tree = case when slot_binding_tree = $4 and slot_binding_generation = generation then $2 else slot_binding_tree end
		where key = $1 and tree = $4`, issue.Key, tree, project, oldTree)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 0 {
		noteIssueWrite(ctx, issue.Key)
	}
	architectGeneration := issue.GenerationOf("start", claim.RoleArchitect)
	issue.Tree = tree
	// A plain start of the superseded root must still name that tree so the outbox drops it.
	_, err = tx.Exec(ctx, `update outbox
		set payload = payload || jsonb_build_object('tree', $2::text, 'generation', $4::bigint)
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'tree' = $3
		  and payload->>'generation' = case when payload->>'role' = 'architect' then $5 else $6 end
		  and not ($7 and payload->>'role' = 'architect' and coalesce(payload->>'phase', '') = ''
		    and coalesce((payload->>'retroRun')::bigint, 0) = 0
		    and not coalesce((payload->>'retroWake')::boolean, false))`,
		issue.Key, tree, oldTree, issue.GenerationOf("start", claim.RoleArchitect),
		fmt.Sprint(architectGeneration), fmt.Sprint(issue.Generation), claim.IsTreeRoot(issue.Key, oldTree))
	return err
}

func (s *Postgres) DeleteIssueManagers(ctx context.Context, tx pgx.Tx, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	tag, err := tx.Exec(ctx, `delete from issue_managers where issue = any($1)`, keys)
	noteRowsWritten(ctx, tag)
	return err
}

func (s *Postgres) TakeoversWaitingFor(ctx context.Context, tx pgx.Tx, issues []string) ([]string, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `select distinct operation::text from (
		select operation from issue_managers where issue = any($1::text[])
		union all
		select operation from issue_managers where tree = any($1::text[])
		union all
		select m.operation from issues i join issue_managers m on m.issue = i.tree
			where i.key = any($1::text[])
		union all
		select m.operation from issue_managers member join issue_managers m on m.issue = member.tree
			where member.issue = any($1::text[]) and member.managed_away
	) as candidates order by 1`, issues)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (s *Postgres) TakeoverClaimsEnding(ctx context.Context, tx pgx.Tx, issues []string) ([]string, error) {
	rows, err := tx.Query(ctx, `select distinct o.issue from outbox o join claims c on c.token = o.payload->>'claim'
		where o.issue = any($1::text[]) and o.kind = 'supervise' and o.payload->>'op' = 'forget_session'
		  and c.session = o.payload->>'session'`, issues)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
