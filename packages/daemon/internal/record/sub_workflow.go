package record

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// A bound child carries its original workflow records. An inline view instead points to the
// declaring plan's records and keeps the Dispatch revision of its creation receipt.
type SubWorkflow struct {
	Child              string
	Issue              string
	Generation         uint64
	Task               string
	BlockID            string
	Owner              string
	View               bool
	Started            bool
	Revision           int64
	ReportedGeneration uint64
	ReportedVersion    int
	ReportedHeads      map[string]string
	ReportedTasks      map[string]SubWorkflowTaskFence
	ReportedNested     map[string]SubWorkflowNestedFence
	ReportCurrent      bool
	ReportRevision     int64
}

type SubWorkflowTaskFence struct {
	Place      StepPlace `json:"place"`
	Starts     int64     `json:"starts"`
	PassedHead string    `json:"passed_head"`
}

type SubWorkflowNestedFence struct {
	Child          string `json:"child"`
	ReportRevision int64  `json:"report_revision"`
}

type SubWorkflowMilestone struct {
	Binding    SubWorkflow
	Generation uint64
	Version    int
	Tasks      map[string]SubWorkflowTaskFence
	Nested     map[string]SubWorkflowNestedFence
	Inputs     []SubWorkflowInput
	Pending    []string
}

const subWorkflowInForce = `select b.child, b.issue, b.generation, b.task, t.block_id, b.owner,
	b.view, b.started, b.revision, b.reported_generation, b.reported_version, b.reported_heads, b.reported_tasks,
	b.reported_nested, b.report_current, b.report_revision
	from sub_workflows b
	left join issues i on i.key = b.issue and i.generation = b.generation
	join plan_tasks t on t.issue = b.issue and t.generation = b.generation and t.task = b.task
		and (b.generation = 0 or i.key is not null)`

// PutSubWorkflows replaces the references in a version. A view is the result of a separate
// Dispatch receipt; only removal of its declaring task can take it away here.
func (s *Postgres) PutSubWorkflows(ctx context.Context, tx pgx.Tx, issue string, generation uint64, bindings []SubWorkflow) error {
	describe := fmt.Sprintf("put the sub-workflows the plan of %s declares at generation %d", issue, generation)
	children := make([]string, len(bindings))
	for i, b := range bindings {
		if b.Issue != issue || b.Generation != generation || b.View {
			return fmt.Errorf("%s: %s does not name a reference of this plan", describe, b.Child)
		}
		children[i] = b.Child
	}
	tag, err := tx.Exec(ctx, `delete from sub_workflows where issue = $1 and generation = $2 and not view and child <> all($3::text[])`,
		issue, int64(generation), children)
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	noteRowsWritten(ctx, tag)
	for _, b := range bindings {
		// Keep the receipt and report only for the declaration that received them.
		tag, err := tx.Exec(ctx, `delete from sub_workflows where child = $1
			and (issue, generation, task, view) <> ($2, $3, $4, false)`, b.Child, b.Issue, int64(b.Generation), b.Task)
		if err != nil {
			return fmt.Errorf("%s: clear the earlier binding of %s: %w", describe, b.Child, err)
		}
		noteRowsWritten(ctx, tag)
		tag, err = tx.Exec(ctx, `insert into sub_workflows (child, issue, generation, task, owner, revision)
			values ($1, $2, $3, $4, $5, $6) on conflict (child) do update set
			owner = excluded.owner, revision = greatest(sub_workflows.revision, excluded.revision)
			where sub_workflows.owner <> excluded.owner or sub_workflows.revision < excluded.revision`,
			b.Child, b.Issue, int64(b.Generation), b.Task, b.Owner, b.Revision)
		if err != nil {
			return fmt.Errorf("%s: %s: %w", describe, b.Child, err)
		}
		noteRowsWritten(ctx, tag)
	}
	return nil
}

func (s *Postgres) PutSubWorkflowBinding(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task, child string, revision int64) error {
	if revision <= 0 {
		return fmt.Errorf("bind sub-workflow view %s: Dispatch revision must be positive", child)
	}
	tag, err := tx.Exec(ctx, `insert into sub_workflows (child, issue, generation, task, owner, view, revision, started)
		select $4, t.issue, t.generation, t.task, t.owner, true, $5, t.running_kind <> '' from plan_tasks t
		join issues i on i.key = t.issue and i.generation = t.generation
		where t.issue = $1 and t.generation = $2 and t.task = $3 and t.owner <> ''
		on conflict (child) do update set revision = excluded.revision
		where (sub_workflows.issue, sub_workflows.generation, sub_workflows.task, sub_workflows.view)
			= (excluded.issue, excluded.generation, excluded.task, excluded.view) and sub_workflows.revision < excluded.revision`,
		issue, int64(generation), task, child, revision)
	if err != nil {
		return fmt.Errorf("record the view of %s task %s: %w", issue, task, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) MarkSubWorkflowStarted(ctx context.Context, tx pgx.Tx, child string) error {
	tag, err := tx.Exec(ctx, `update sub_workflows b set started = true from issues i
		where b.child = $1 and i.key = b.issue and i.generation = b.generation and not b.started`, child)
	if err != nil {
		return fmt.Errorf("mark the sub-workflow binding of %s started: %w", child, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) PutSubWorkflowReport(ctx context.Context, tx pgx.Tx, child string, generation uint64, version int, heads map[string]string,
	tasks map[string]SubWorkflowTaskFence, nested map[string]SubWorkflowNestedFence) (bool, error) {
	tag, err := tx.Exec(ctx, `update sub_workflows b set reported_generation = $2, reported_version = $3, reported_heads = coalesce($4::jsonb, '{}'),
		reported_tasks = coalesce($5::jsonb, '{}'), reported_nested = coalesce($6::jsonb, '{}'), report_current = true, report_revision = b.report_revision + 1
		from issues i where b.child = $1 and i.key = b.issue and i.generation = b.generation
		and not b.view and b.started and (not b.report_current or
		(b.reported_generation, b.reported_version, b.reported_heads, b.reported_tasks, b.reported_nested)
		is distinct from ($2, $3, coalesce($4::jsonb, '{}'), coalesce($5::jsonb, '{}'), coalesce($6::jsonb, '{}')))`,
		child, int64(generation), version, heads, tasks, nested)
	if err != nil {
		return false, fmt.Errorf("record the sub-workflow report of %s: %w", child, err)
	}
	noteRowsWritten(ctx, tag)
	return tag.RowsAffected() > 0, nil
}

func (s *Postgres) InvalidateSubWorkflowReport(ctx context.Context, tx pgx.Tx, child string) (bool, error) {
	tag, err := tx.Exec(ctx, `update sub_workflows b set report_current = false, report_revision = b.report_revision + 1
		from issues p where b.child = $1 and p.key = b.issue and p.generation = b.generation and b.report_current`, child)
	if err != nil {
		return false, fmt.Errorf("invalidate the sub-workflow report of %s: %w", child, err)
	}
	noteRowsWritten(ctx, tag)
	return tag.RowsAffected() > 0, nil
}

func (s *Postgres) SubWorkflowOf(ctx context.Context, tx pgx.Tx, child string) (SubWorkflow, bool, error) {
	return readSubWorkflow(ctx, tx, ` where b.child = $1`, child)
}

func (s *Postgres) SubWorkflowForTask(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string) (SubWorkflow, bool, error) {
	return readSubWorkflow(ctx, tx, ` where b.issue = $1 and b.generation = $2 and b.task = $3`, issue, int64(generation), task)
}

func readSubWorkflow(ctx context.Context, tx pgx.Tx, where string, args ...any) (SubWorkflow, bool, error) {
	rows, err := tx.Query(ctx, subWorkflowInForce+where, args...)
	if err != nil {
		return SubWorkflow{}, false, fmt.Errorf("read the sub-workflow binding for %v: %w", args, err)
	}
	b, err := pgx.CollectExactlyOneRow(rows, scanSubWorkflow)
	if errors.Is(err, pgx.ErrNoRows) {
		return SubWorkflow{}, false, nil
	}
	if err != nil {
		return SubWorkflow{}, false, fmt.Errorf("read the sub-workflow binding for %v: %w", args, err)
	}
	return b, true, nil
}

func scanSubWorkflow(row pgx.CollectableRow) (SubWorkflow, error) {
	var b SubWorkflow
	err := row.Scan(&b.Child, &b.Issue, &b.Generation, &b.Task, &b.BlockID, &b.Owner, &b.View, &b.Started,
		&b.Revision, &b.ReportedGeneration, &b.ReportedVersion, &b.ReportedHeads, &b.ReportedTasks, &b.ReportedNested,
		&b.ReportCurrent, &b.ReportRevision)
	if len(b.ReportedHeads) == 0 {
		b.ReportedHeads = nil
	}
	if len(b.ReportedTasks) == 0 {
		b.ReportedTasks = nil
	}
	if len(b.ReportedNested) == 0 {
		b.ReportedNested = nil
	}
	return b, err
}

func (p *StoredPlan) hasSubWorkflowInputs() bool {
	for _, task := range p.Tasks {
		steps := p.Steps[task.Task]
		if task.Owner != "" && (len(steps) == 0 || steps[0].Role != "sub-owner") {
			return true
		}
	}
	return false
}

func loadSubWorkflowInputs(ctx context.Context, tx pgx.Tx, plans []*StoredPlan) error {
	var keys []string
	var generations []int64
	var byIssue map[string]*StoredPlan
	for _, p := range plans {
		if !p.hasSubWorkflowInputs() {
			continue
		}
		if byIssue == nil {
			byIssue = make(map[string]*StoredPlan, len(plans))
		}
		keys = append(keys, p.Version.Issue)
		generations = append(generations, int64(p.Version.Generation))
		byIssue[p.Version.Issue] = p
	}
	if len(keys) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `select b.issue, b.task, case when b.started and b.report_current
		and b.reported_generation = c.generation
		and b.reported_version = (select max(v.version) from issue_plans v where v.issue = c.key and v.generation = c.generation)
		and not exists (
			select from jsonb_each(b.reported_nested) f(task, fence)
			where not exists (
				select from sub_workflows n where n.child = f.fence->>'child'
				and n.issue = b.child and n.generation = c.generation and n.task = f.task
				and n.report_current and n.report_revision = (f.fence->>'report_revision')::bigint
			)
		)
		then b.reported_heads end
		from sub_workflows b
		join unnest($1::text[], $2::bigint[]) p(issue, generation) using (issue, generation)
		left join issues c on c.key = b.child
		where not b.view`,
		keys, generations)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var issue, task string
		var heads map[string]string
		if err := rows.Scan(&issue, &task, &heads); err != nil {
			return err
		}
		p := byIssue[issue]
		if p.SubWorkflowInputs == nil {
			p.SubWorkflowInputs = make(map[string]map[string]string)
		}
		p.SubWorkflowInputs[task] = heads
	}
	return rows.Err()
}

type SubWorkflowMerge struct {
	Child         string
	Generation    uint64
	RequiredHeads map[string]string
	Repo          string
	Number        int
	Head          string
	MergeCommit   string
}

func (s *Postgres) PutSubWorkflowMerge(ctx context.Context, tx pgx.Tx, m SubWorkflowMerge) error {
	tag, err := tx.Exec(ctx, `insert into sub_workflow_merges (child, generation, required_heads, repo, number, head, merge_commit)
		values ($1, $2, coalesce($3::jsonb, '{}'), $4, $5, $6, $7)
		on conflict (child, merge_commit) do update set required_heads = excluded.required_heads, generation = excluded.generation
		where sub_workflow_merges.required_heads = '{}' and excluded.required_heads <> '{}'
		and (sub_workflow_merges.repo, sub_workflow_merges.number, sub_workflow_merges.head)
			= (excluded.repo, excluded.number, excluded.head)`,
		m.Child, int64(m.Generation), m.RequiredHeads, m.Repo, m.Number, m.Head, m.MergeCommit)
	if err != nil {
		return fmt.Errorf("record the containing merge of %s: %w", m.Child, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) SubWorkflowMerges(ctx context.Context, tx pgx.Tx, child string) ([]SubWorkflowMerge, error) {
	rows, err := tx.Query(ctx, `select generation, required_heads, repo, number, head, merge_commit
		from sub_workflow_merges where child = $1 order by merge_commit`, child)
	if err != nil {
		return nil, fmt.Errorf("read the containing merges of %s: %w", child, err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (SubWorkflowMerge, error) {
		m := SubWorkflowMerge{Child: child}
		err := row.Scan(&m.Generation, &m.RequiredHeads, &m.Repo, &m.Number, &m.Head, &m.MergeCommit)
		return m, err
	})
}

// SubWorkflowBindQueued includes leased rows: a replay must send the original request body.
func SubWorkflowBindQueued(ctx context.Context, tx pgx.Tx, issue, block string) (bool, error) {
	var queued bool
	err := tx.QueryRow(ctx, `select exists (select 1 from outbox
		where issue = $1 and kind = 'sub_workflow_bind' and payload->>'block_id' = $2)`, issue, block).Scan(&queued)
	return queued, err
}

func SetSubWorkflowPartsOnly(ctx context.Context, tx pgx.Tx, child string, partsOnly bool) (bool, error) {
	tag, err := tx.Exec(ctx, `with selected as (
		select generation, version from issue_plans where issue = $1
		and generation = coalesce((select generation from issues where key = $1), 0)
		order by version desc limit 1
	)
	update issue_plans p set parts_only = $2 from selected s
	where p.issue = $1 and p.generation = s.generation and p.version = s.version and p.parts_only <> $2`,
		child, partsOnly)
	if err != nil {
		return false, fmt.Errorf("set merge scope of the selected plan of %s: %w", child, err)
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	noteIssueWrite(ctx, child)
	return true, nil
}
