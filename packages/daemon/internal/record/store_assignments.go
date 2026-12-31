package record

import (
	"context"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
	"github.com/jackc/pgx/v5"
)

type Assignment struct {
	Experiment        string
	Unit              string
	Variant           string
	Mode              string
	DrawnAt           *time.Time
	Carried           bool
	Plan              string
	OwnerPlanSelected bool
}

// OwnerAlone reports whether the selected assignment gives this issue the owner-alone plan.
func (a Assignment) OwnerAlone() bool {
	return a.Unit == "issue" && !a.Carried && a.Plan == "owner-alone"
}

type DeclaredExperiment struct {
	Experiment string
	Unit       string
}

const assignmentColumns = `experiment_assignments.issue_key, experiment, unit, variant, mode, drawn_at, carried, plan`

func scanAssignment(row scanner) (string, Assignment, error) {
	var issue string
	var assignment Assignment
	var drawnAt *time.Time
	if err := row.Scan(&issue, &assignment.Experiment, &assignment.Unit, &assignment.Variant,
		&assignment.Mode, &drawnAt, &assignment.Carried, &assignment.Plan, &assignment.OwnerPlanSelected); err != nil {
		return "", Assignment{}, err
	}
	if drawnAt != nil {
		utc := drawnAt.UTC()
		assignment.DrawnAt = &utc
	}
	return issue, assignment, nil
}

func (s *Postgres) PutAssignments(ctx context.Context, tx pgx.Tx, issue string, rows []Assignment) (int, error) {
	if len(rows) == 0 {
		return 0, nil
	}
	experiments := make([]string, len(rows))
	units := make([]string, len(rows))
	variants := make([]string, len(rows))
	modes := make([]string, len(rows))
	drawnAt := make([]*time.Time, len(rows))
	carried := make([]bool, len(rows))
	plans := make([]string, len(rows))
	for i, row := range rows {
		experiments[i], units[i] = row.Experiment, row.Unit
		variants[i], modes[i] = row.Variant, row.Mode
		drawnAt[i], carried[i] = row.DrawnAt, row.Carried
		plans[i] = row.Plan
	}
	tag, err := tx.Exec(ctx, `insert into experiment_assignments (issue_key, experiment, unit, variant, mode, drawn_at, carried, plan)
		select target.key, drawn.experiment, drawn.unit, drawn.variant, drawn.mode, drawn.drawn_at, drawn.carried, drawn.plan
		from issues target
		cross join unnest($2::text[], $3::text[], $4::text[], $5::text[], $6::timestamptz[], $7::boolean[], $8::text[])
			as drawn(experiment, unit, variant, mode, drawn_at, carried, plan)
		where target.key = $1
		on conflict (issue_key, experiment) do nothing`,
		issue, experiments, units, variants, modes, drawnAt, carried, plans)
	if err != nil {
		return 0, fmt.Errorf("record %d experiment assignments of %s: %w", len(rows), issue, err)
	}
	return int(tag.RowsAffected()), nil
}

func (s *Postgres) CarryAssignments(ctx context.Context, tx pgx.Tx, project, key, from string, settled []DeclaredExperiment) (int, error) {
	tag, err := tx.Exec(ctx, `insert into experiment_assignments (issue_key, experiment, unit, variant, mode, drawn_at, carried)
		select target.key, source.experiment, source.unit, source.variant, source.mode, source.drawn_at, true
		from tree_lifecycles life
		join issues target on target.key = $2
		join experiment_assignments source on source.issue_key = $3 and source.unit = 'tree'
		where life.project = $1 and life.tree = $3
		on conflict (issue_key, experiment) do nothing`, project, key, from)
	if err != nil {
		return 0, fmt.Errorf("carry the experiment assignments of %s to %s: %w", from, key, err)
	}
	written := int(tag.RowsAffected())
	if len(settled) == 0 {
		return written, nil
	}
	experiments := make([]string, len(settled))
	units := make([]string, len(settled))
	for i, row := range settled {
		experiments[i], units[i] = row.Experiment, row.Unit
	}
	tag, err = tx.Exec(ctx, `insert into experiment_assignments (issue_key, experiment, unit, variant, mode, drawn_at, carried)
		select target.key, declared.experiment, declared.unit, '', '', null::timestamptz, true
		from tree_lifecycles life
		join issues target on target.key = $2
		cross join unnest($4::text[], $5::text[]) as declared(experiment, unit)
		where life.project = $1 and life.tree = $3
		on conflict (issue_key, experiment) do nothing`, project, key, from, experiments, units)
	if err != nil {
		return 0, fmt.Errorf("settle %d experiments of %s at the hand-over out of %s: %w", len(settled), key, from, err)
	}
	return written + int(tag.RowsAffected()), nil
}

func (s *Postgres) AssignmentsOf(ctx context.Context, tx pgx.Tx, issue string) ([]Assignment, error) {
	assignments, err := s.AssignmentsFor(ctx, tx, []string{issue})
	return assignments[issue], err
}

func (s *Postgres) MarkOwnerPlanSelected(ctx context.Context, tx pgx.Tx, issue string, generation uint64) error {
	if _, err := tx.Exec(ctx, `insert into experiment_owner_plan_selections (issue_key, generation)
		values ($1, $2) on conflict (issue_key) do nothing`, issue, int64(generation)); err != nil {
		return fmt.Errorf("record the owner-plan selection of %s at generation %d: %w", issue, generation, err)
	}
	return nil
}

func (s *Postgres) AssignmentsFor(ctx context.Context, tx pgx.Tx, issues []string) (map[string][]Assignment, error) {
	if len(issues) == 0 {
		return map[string][]Assignment{}, nil
	}
	rows, err := tx.Query(ctx, `select `+assignmentColumns+`, false from experiment_assignments
		where issue_key = any($1) order by issue_key, experiment`, issues)
	return assignmentsByIssue(rows, err, fmt.Sprintf("%d issues", len(issues)), len(issues))
}

func (s *Postgres) Assignments(ctx context.Context, tx pgx.Tx, project string) (map[string][]Assignment, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, selectedAssignmentsSQL(""), project)
	return assignmentsByIssue(rows, err, "every issue of "+project, 0)
}

// AssignmentsOfIssues reads of the named issues what Assignments reads of a project: AssignmentsFor leaves out whether the owner's plan was selected.
func (s *Postgres) AssignmentsOfIssues(ctx context.Context, tx pgx.Tx, project string, issues []string) (map[string][]Assignment, error) {
	rows, err := tx.Query(ctx, selectedAssignmentsSQL(" and issues.key = any($2)"), project, issues)
	return assignmentsByIssue(rows, err, fmt.Sprintf("%d issues", len(issues)), len(issues))
}

func selectedAssignmentsSQL(of string) string {
	return `select ` + assignmentColumns + `, selected.issue_key is not null
		from experiment_assignments
		join issues on issues.key = experiment_assignments.issue_key
		left join experiment_owner_plan_selections selected
			on selected.issue_key = experiment_assignments.issue_key and experiment_assignments.plan = 'default'
		where issues.project = $1` + of + `
		order by experiment_assignments.issue_key, experiment`
}

func assignmentsByIssue(rows pgx.Rows, err error, what string, size int) (map[string][]Assignment, error) {
	if err != nil {
		return nil, fmt.Errorf("read the experiment assignments of %s: %w", what, err)
	}
	defer rows.Close()
	assignments := make(map[string][]Assignment, size)
	for rows.Next() {
		issue, assignment, err := scanAssignment(rows)
		if err != nil {
			return nil, fmt.Errorf("read the experiment assignments of %s: %w", what, err)
		}
		assignments[issue] = append(assignments[issue], assignment)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the experiment assignments of %s: %w", what, err)
	}
	return assignments, nil
}
