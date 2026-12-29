package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// ReadTaskImportPreparedBasis reads the live legacy plan and its branch inputs after recovery migrations.
// The retained_tasks view predates the legacy_join_evidence column.
func ReadTaskImportPreparedBasis(ctx context.Context, pool TxPool, issue string, generation int64) (json.RawMessage, error) {
	return ReadOnly(ctx, pool, "read the durable basis of legacy branch preparation", func(ctx context.Context, tx pgx.Tx) (json.RawMessage, error) {
		return readTaskImportPreparedBasis(ctx, tx, issue, generation, false)
	})
}

func readTaskImportPreparedBasis(ctx context.Context, tx pgx.Tx, issue string, generation int64, lock bool) (json.RawMessage, error) {
	clause := ""
	if lock {
		clause = " for share"
	}
	query := fmt.Sprintf(`with own as materialized (
		select tree, generation, repo, github_repo, default_branch from issues
		where key = $1 and generation = $2%s
	), task as materialized (
		select t.*, (t.progress).* from plan_tasks t where t.issue = $1 and t.generation = $2 order by t.task%s
	), step as materialized (
		select s.* from retained_roles s where s.issue = $1 and s.generation = $2 order by s.task, s.position%s
	), run as materialized (
		select r.* from retained_runs r where r.issue = $1 and r.generation = $2 order by r.task, r.kind, r.place, r.starts%s
	), pull as materialized (
		select p.number, p.repo, p.branch, p.generation, p.state, p.head_sha from pull_requests p
		where p.issue = $1 order by p.repo, p.number%s
	)
	select jsonb_build_object('issue', to_jsonb(i),
		'tasks', (select jsonb_agg(to_jsonb(t) - 'progress' order by t.task) from task t),
		'steps', (select jsonb_agg(to_jsonb(s) order by s.task, s.position) from step s),
		'runs', (select jsonb_agg(to_jsonb(r) - 'attempt' order by r.task, r.kind, r.place, r.starts) from run r),
		'pull_requests', (select jsonb_agg(to_jsonb(p) order by p.repo, p.number) from pull p))
	from own i`, clause, clause, clause, clause, clause)
	var basis json.RawMessage
	if err := tx.QueryRow(ctx, query, issue, generation).Scan(&basis); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrTaskWorkflowImportSourceChanged
		}
		return nil, err
	}
	return basis, nil
}
