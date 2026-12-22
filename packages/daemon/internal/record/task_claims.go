package record

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

const TakeInKindSubset TakeInKind = "subset"

type TaskClaim struct {
	Operation, Issue, Tree, Session string
	Architect                       claim.Token
	Tasks, BlockIDs                 []string
	Generation                      uint64
	State                           TakeInState
	RefusalCode, RefusalMessage     string
}

func (c TaskClaim) Matches(issue, tree, session string, architect claim.Token, tasks []string) bool {
	return c.Issue == issue && c.Tree == tree && c.Session == session && c.Architect == architect && slices.Equal(c.Tasks, tasks)
}

const taskClaimColumns = `operation::text, issue, tree, session, architect, tasks, block_ids, generation,
	state, refusal_code, refusal_message`

func readTaskClaim(row pgx.Row) (TaskClaim, error) {
	var c TaskClaim
	err := row.Scan(&c.Operation, &c.Issue, &c.Tree, &c.Session, &c.Architect, &c.Tasks, &c.BlockIDs, &c.Generation,
		&c.State, &c.RefusalCode, &c.RefusalMessage)
	return c, err
}

func (s *Postgres) TaskClaim(ctx context.Context, tx pgx.Tx, operation string) (*TaskClaim, error) {
	c, err := readTaskClaim(tx.QueryRow(ctx, `select `+taskClaimColumns+` from task_claims where operation = $1`, operation))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read task claim %s: %w", operation, err)
	}
	return &c, nil
}

func (s *Postgres) PutTaskClaim(ctx context.Context, tx pgx.Tx, c TaskClaim) error {
	tag, err := tx.Exec(ctx, `insert into task_claims (operation, issue, tree, session, architect, tasks, block_ids, generation, state)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9)`, c.Operation, c.Issue, c.Tree, c.Session, c.Architect,
		c.Tasks, c.BlockIDs, c.Generation, c.State)
	if err != nil {
		return fmt.Errorf("put task claim %s: %w", c.Operation, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) SettleTaskClaim(ctx context.Context, tx pgx.Tx, c TaskClaim) error {
	tag, err := tx.Exec(ctx, `update task_claims set state = $2, refusal_code = $3, refusal_message = $4
		where operation = $1 and state = 'pending'`, c.Operation, c.State, c.RefusalCode, c.RefusalMessage)
	if err != nil {
		return fmt.Errorf("settle task claim %s: %w", c.Operation, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) LiveTaskClaims(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]TaskClaim, error) {
	rows, err := tx.Query(ctx, `select `+taskClaimColumns+` from task_claims
		where issue = $1 and generation = $2 and state in ('pending', 'taken') and cardinality(block_ids) <> 0 order by operation`, issue, generation)
	if err != nil {
		return nil, fmt.Errorf("read task claims of %s at generation %d: %w", issue, generation, err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (TaskClaim, error) { return readTaskClaim(row) })
}

type TaskClaimStart struct {
	ID, Entry int64
	Task      string
	Role      claim.Role
	Claim     claim.Token
	Acting    bool
}

// Outbox leasing and delivery recording happen outside the fact lock. Lock both the queued
// start and its worker (if created), so a delivery already recorded is not mistaken for a free row.
func (s *Postgres) TaskClaimStarts(ctx context.Context, tx pgx.Tx, issue string, generation uint64, tasks []string) ([]TaskClaimStart, error) {
	token := queuedStartClaimSQL("o")
	rows, err := tx.Query(ctx, `with locked as materialized (
		select id, issue, project, payload, lease_token, lease_until from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
		and (payload->>'generation')::bigint = $2 and payload->>'planTask' = any($3::text[])
		order by id for update
	)
	select o.id, o.payload->>'planTask', o.payload->>'role', coalesce((o.payload->>'entry')::bigint, 0), `+token+`,
		coalesce(o.lease_token <> '' and o.lease_until > now(), false) or coalesce(worker.given, false)
	from locked o left join lateral (
		select o.id = any(c.delivered_rows) or coalesce((o.payload->>'entry')::bigint, 0) between 1 and
			case when c.role = o.payload->>'role' then c.given_entry
				else coalesce((c.role_entries->(o.payload->>'role')->>'given')::bigint, 0) end as given
		from claims c where c.token = `+token+` for update of c
	) worker on true order by o.id`, issue, generation, tasks)
	if err != nil {
		return nil, fmt.Errorf("lock queued task starts of %s: %w", issue, err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (TaskClaimStart, error) {
		var start TaskClaimStart
		err := row.Scan(&start.ID, &start.Task, &start.Role, &start.Entry, &start.Claim, &start.Acting)
		return start, err
	})
}

func (s *Postgres) TaskClaimRuns(ctx context.Context, tx pgx.Tx, issue string, generation uint64, tasks []string) ([]Run, error) {
	runs, err := queryRuns(ctx, tx, `select `+string(runColumns)+` from step_starts
		where issue = $1 and task = any($3::text[]) and (generation = $2 or run = 'open')
		order by task, kind, place, starts`, issue, generation, tasks)
	if err != nil {
		return nil, fmt.Errorf("read runs of the claimed tasks of %s: %w", issue, err)
	}
	return runs, nil
}

func (s *Postgres) DeleteTaskClaimStarts(ctx context.Context, tx pgx.Tx, ids []int64) error {
	_, err := tx.Exec(ctx, `delete from outbox where id = any($1::bigint[])`, ids)
	return err
}

const claimAgentPrefix = "claim/"

// An expired lease does not stop its executor. Delivery must still name the currently assigned agent.
const taskClaimAllowsStartSQL = `not exists (
	select 1 from plan_tasks t
	join task_claims c on c.issue = t.issue and c.generation = t.generation and t.block_id = any(c.block_ids)
	left join plan_steps s on s.issue = t.issue and s.generation = t.generation and s.task = t.task and s.position = r.place
	where t.issue = r.issue and t.generation = r.generation and t.task = r.task and c.state in ('pending', 'taken')
	and (c.state = 'pending' or (r.kind = 'step' and coalesce(s.agent_key, '') <> 'owner' and (
		not starts_with(coalesce(s.agent_key, ''), '` + claimAgentPrefix + `' || c.operation::text || '/')
		or coalesce(s.agent, '') = ''
		or right(r.claim, length(lower(r.issue)) + length(s.agent) + 2) <> '-' || lower(r.issue) || '-' || s.agent
	))))`

// The slash is outside the plan key grammar, but survives the SessionAgent key: encoding.
func ClaimAgentKey(operation, block string, step PlanStep) string {
	if step.PlanAgent().Owner() {
		return step.AgentKey
	}
	prefix := claimAgentPrefix + operation + "/" + step.Role
	if key := AuthoredClaimKey(step.AgentKey); key != "" {
		return prefix + "/key/" + key
	}
	return prefix + "/block/" + block + "/" + strconv.Itoa(step.Position)
}

func AuthoredClaimKey(key string) string {
	rest, ok := strings.CutPrefix(key, claimAgentPrefix)
	if !ok {
		return key
	}
	_, rest, _ = strings.Cut(rest, "/")
	_, rest, _ = strings.Cut(rest, "/")
	if original, ok := strings.CutPrefix(rest, "key/"); ok {
		return original
	}
	return ""
}

func (s *Postgres) PutClaimAgents(ctx context.Context, tx pgx.Tx, c TaskClaim, steps []PlanStep) error {
	tasks, positions := make([]string, len(steps)), make([]int, len(steps))
	keys, agents := make([]string, len(steps)), make([]string, len(steps))
	for i, step := range steps {
		tasks[i], positions[i], keys[i], agents[i] = step.Task, step.Position, step.AgentKey, string(step.Agent)
	}
	tag, err := tx.Exec(ctx, `with renamed as (
		update plan_steps s set agent_key = n.agent_key, agent = n.agent
		from unnest($3::text[], $4::integer[], $5::text[], $6::text[]) n(task, position, agent_key, agent)
		where s.issue = $1 and s.generation = $2 and s.task = n.task and s.position = n.position
		returning s.agent, s.agent_key
	)
	insert into plan_key_names (issue, name, agent_key, generation)
	select distinct $1, agent, agent_key, $2 from renamed where agent <> '' and agent_key <> ''
	on conflict (issue, name) do update set agent_key = excluded.agent_key,
	generation = greatest(plan_key_names.generation, excluded.generation)`, c.Issue, c.Generation, tasks, positions, keys, agents)
	if err != nil {
		return fmt.Errorf("write agents of task claim %s: %w", c.Operation, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}
