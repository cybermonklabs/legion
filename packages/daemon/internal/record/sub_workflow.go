package record

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// SubWorkflow binds a child issue's workflow to the task of a selected plan that declares it with
// `owner` (the role of its sub-owner, Owner) and `issue` (Child). A parent reference and the child
// issue name one workflow, so the store holds one binding for each child (R28, R31).
type SubWorkflow struct {
	Child      string
	Issue      string
	Generation uint64
	Task       string
	BlockID    string
	Owner      string
}

const subWorkflowInForce = `select b.child, b.issue, b.generation, b.task, t.block_id, b.owner from sub_workflows b
	join issues i on i.key = b.issue and i.generation = b.generation
	join plan_tasks t on t.issue = b.issue and t.generation = b.generation and t.task = b.task`

// PutSubWorkflows writes bindings as the whole set the plan of issue declares at generation: a
// binding of that plan that bindings leave out is gone. It writes in the transaction that records
// the version which declares them, so no reader sees a selected version without its bindings.
func (s *Postgres) PutSubWorkflows(ctx context.Context, tx pgx.Tx, issue string, generation uint64, bindings []SubWorkflow) error {
	describe := fmt.Sprintf("put the sub-workflows the plan of %s declares at generation %d", issue, generation)
	children := make([]string, len(bindings))
	for i, b := range bindings {
		if b.Issue != issue || b.Generation != generation {
			return fmt.Errorf("%s: %s is declared by %s at generation %d", describe, b.Child, b.Issue, b.Generation)
		}
		children[i] = b.Child
	}
	tag, err := tx.Exec(ctx, `delete from sub_workflows where issue = $1 and generation = $2 and child <> all($3::text[])`,
		issue, int64(generation), children)
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	noteRowsWritten(ctx, tag)
	for _, b := range bindings {
		tag, err := tx.Exec(ctx, `insert into sub_workflows (child, issue, generation, task, owner) values ($1, $2, $3, $4, $5)
			on conflict (child) do update set issue = excluded.issue, generation = excluded.generation, task = excluded.task,
			owner = excluded.owner
			where (sub_workflows.issue, sub_workflows.generation, sub_workflows.task, sub_workflows.owner) is distinct from
			(excluded.issue, excluded.generation, excluded.task, excluded.owner)`,
			b.Child, b.Issue, int64(b.Generation), b.Task, b.Owner)
		if err != nil {
			return fmt.Errorf("%s: %s: %w", describe, b.Child, err)
		}
		noteRowsWritten(ctx, tag)
	}
	return nil
}

// SubWorkflows is the binding in force of each of issues that is a bound child, by child, and the
// binding in force of each issue that declares one of those, up the chain, so Supplier walks the
// read to the issue that holds the allocation. In force: the declaring issue's current generation
// holds the declaring task.
func (s *Postgres) SubWorkflows(ctx context.Context, tx pgx.Tx, issues []Issue) (map[string]SubWorkflow, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	keys := make([]string, len(issues))
	for i, issue := range issues {
		keys[i] = issue.Key
	}
	rows, err := tx.Query(ctx, `with recursive bound as (
			select b.child, b.issue, b.generation, b.task, b.owner from sub_workflows b
			join issues i on i.key = b.issue and i.generation = b.generation
			where b.child = any($1::text[])
		union
			select b.child, b.issue, b.generation, b.task, b.owner from sub_workflows b
			join issues i on i.key = b.issue and i.generation = b.generation
			join bound on b.child = bound.issue
		)
		select bound.child, bound.issue, bound.generation, bound.task, t.block_id, bound.owner from bound
		join plan_tasks t on t.issue = bound.issue and t.generation = bound.generation and t.task = bound.task`, keys)
	if err != nil {
		return nil, fmt.Errorf("read the sub-workflow bindings of %d issues: %w", len(keys), err)
	}
	bound, err := pgx.CollectRows(rows, scanSubWorkflow)
	if err != nil {
		return nil, fmt.Errorf("read the sub-workflow bindings of %d issues: %w", len(keys), err)
	}
	if len(bound) == 0 {
		return nil, nil
	}
	byChild := make(map[string]SubWorkflow, len(bound))
	for _, b := range bound {
		byChild[b.Child] = b
	}
	return byChild, nil
}

// SubWorkflowOf is the binding in force of child, and false where it is bound by none.
func (s *Postgres) SubWorkflowOf(ctx context.Context, tx pgx.Tx, child string) (SubWorkflow, bool, error) {
	rows, err := tx.Query(ctx, subWorkflowInForce+` where b.child = $1`, child)
	if err != nil {
		return SubWorkflow{}, false, fmt.Errorf("read the sub-workflow binding of %s: %w", child, err)
	}
	b, err := pgx.CollectExactlyOneRow(rows, scanSubWorkflow)
	if errors.Is(err, pgx.ErrNoRows) {
		return SubWorkflow{}, false, nil
	}
	if err != nil {
		return SubWorkflow{}, false, fmt.Errorf("read the sub-workflow binding of %s: %w", child, err)
	}
	return b, true, nil
}

func scanSubWorkflow(row pgx.CollectableRow) (SubWorkflow, error) {
	var b SubWorkflow
	err := row.Scan(&b.Child, &b.Issue, &b.Generation, &b.Task, &b.BlockID, &b.Owner)
	return b, err
}

// Supplier is the issue whose admitted run supplies issue's execution allocation: issue itself
// where no binding of bindings names it, else the supplier of the issue that declares it. A child
// sub-workflow runs inside its parent's admitted run and holds no allocation of its own (R31, R39),
// so capacity counts each binding once, at its supplier.
func Supplier(bindings map[string]SubWorkflow, issue string) string {
	seen := map[string]bool{issue: true}
	for {
		b, bound := bindings[issue]
		if !bound || seen[b.Issue] {
			return issue
		}
		issue = b.Issue
		seen[issue] = true
	}
}
