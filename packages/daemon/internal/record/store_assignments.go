package record

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Assignment is what one unit ran one experiment under: the arm drawn for it, the mode in force
// when it was drawn and the instant, and how the issue drawn is done where the arm says so (Plan),
// recorded once for that unit and never changed
// (Store.PutAssignments). It is the declared experiments' record, and the only one: the four
// issues.memory_* columns the single hard-coded experiment was kept in are written by nothing
// from this release on, are read by nothing this release's daemon runs but the back-fill of
// 20261111045636_experiment_assignments, and by the copy by hand an operator runs on a roll
// forward (docs/kubernetes/pinning-a-release-that-drops-what-a-running-pod-still-uses.md), and Issue carries none of them. A project declares as many
// experiments as it likes (config.Project.ExperimentsDeclared), so each answer is a row named by
// its experiment rather than a column named after it.
//
// The unit the row belongs to is the issue it is keyed by, read as that issue's tree where Unit is
// `tree` — the key is then the tree's root — and as that issue alone where Unit is `issue`.
type Assignment struct {
	// Experiment is the name the project declares the experiment under (config.Experiment.Name).
	Experiment string
	// Unit is what the draw covered, a config.ExperimentUnit word: `tree` or `issue`. It is taken
	// as a string because internal/config imports this package itself (the design gate's steps are
	// record.DesignStep), so an import of config here would close a cycle.
	Unit string
	// Variant is empty for a disabled experiment or a legacy assignment with no draw.
	Variant string
	// Mode is empty in a legacy assignment with no draw.
	Mode string
	// DrawnAt is when the draw was made, nil where a hand-over settled the row with no draw.
	DrawnAt *time.Time
	// Carried marks a legacy assignment that did not draw for this tree.
	Carried bool
	// Plan is the group of the arm drawn (`owner` or `default`). The issue keeps this draw
	// for its whole life, regardless of the settings or plan it later runs. It is empty where
	// the arm names none, the draw was off, or the row predates the column or settles a hand-over.
	Plan string
	// OwnerPlanSelected is read alongside the draw for state and record. It marks a default
	// draw for which a first step selected an owner plan, including before a worker starts.
	// Once recorded, it applies to the whole life of the issue, not just that generation.
	OwnerPlanSelected bool
}

const DefaultPlanGroup = "default"

func (a Assignment) UsesDefaultPlan() bool { return a.Plan == DefaultPlanGroup }

func PlanGroupOf(rows []Assignment) Assignment {
	for _, row := range rows {
		if row.Plan != "" {
			return row
		}
	}
	return Assignment{}
}

const assignmentColumns = `experiment_assignments.issue_key, experiment, unit, variant, mode, drawn_at, carried, plan`

// scanAssignment reads an assignment row with the issue it is keyed by, since the readers of many
// issues' rows group by that key and the reader of one issue's rows already knows it.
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

// PutAssignments records what issue's unit runs each of rows' experiments under, once: the insert
// does nothing where a row for that issue and experiment stands, so an experiment the unit has
// been running under keeps the arm, the mode, the instant and the plan it was drawn with, whatever
// the project's file says by now. Nothing here ever updates a row. It reports how many rows it
// wrote.
//
// The write is guarded by the issue's own record, which it selects from: a key the daemon holds no
// record for writes no row and raises nothing, where the row's foreign key would otherwise refuse
// the write. Its one production caller, experiment.DrawAndRecord, reads that record first and
// draws nothing for a key without one — an operator's spawn of a tree whose root the daemon never
// recorded — so in production the guard is a second check behind that read, not the first.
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

// AssignmentsOf is every assignment recorded for issue, in experiment order, so two reads of one
// unit agree. An issue with no assignment gives none. It is the one-unit read of AssignmentsFor,
// and no method of the Store interface: nothing the daemon runs reads one unit's rows alone — a
// launch reads a tree's and an issue's in one call, the state reads its project's rows — so the
// tests that check what one unit was recorded read the store itself.
func (s *Postgres) AssignmentsOf(ctx context.Context, tx pgx.Tx, issue string) ([]Assignment, error) {
	assignments, err := s.AssignmentsFor(ctx, tx, []string{issue})
	return assignments[issue], err
}

// MarkOwnerPlanSelected records the first owner-plan selection for an issue drawn into the
// default group. The workflow calls it in the same transaction that makes the choice.
func (s *Postgres) MarkOwnerPlanSelected(ctx context.Context, tx pgx.Tx, issue string, generation uint64) error {
	if _, err := tx.Exec(ctx, `insert into experiment_owner_plan_selections (issue_key, generation)
		values ($1, $2) on conflict (issue_key) do nothing`, issue, int64(generation)); err != nil {
		return fmt.Errorf("record the owner-plan selection of %s at generation %d: %w", issue, generation, err)
	}
	return nil
}

// AssignmentsFor is the assignments of each of issues, by issue and then experiment, in one read;
// an issue with no assignment has no entry, and an empty list reads nothing. It is the read of one
// or two keys a launch makes; a reader of every issue's answers asks Assignments.
func (s *Postgres) AssignmentsFor(ctx context.Context, tx pgx.Tx, issues []string) (map[string][]Assignment, error) {
	if len(issues) == 0 {
		return map[string][]Assignment{}, nil
	}
	rows, err := tx.Query(ctx, `select `+assignmentColumns+`, false from experiment_assignments
		where issue_key = any($1) order by issue_key, experiment`, issues)
	return assignmentsByIssue(rows, err, fmt.Sprintf("%d issues", len(issues)), len(issues))
}

// Assignments is every experiment assignment the record holds for the issues of the Dispatch
// project, by issue and then experiment, in one read. The database is shared by every project's
// daemon (internal/daemon's workflow), and a row is keyed by an issue of it
// (experiment_assignments.issue_key references issues(key) on delete cascade), so the issue's own
// record is where its project is written and the join is what keeps one daemon's state out of
// another's rows. The state's projection asks this rather than AssignmentsFor over every issue it
// has in hand: the join selects the same rows and costs no parameter the size of the table.
func (s *Postgres) Assignments(ctx context.Context, tx pgx.Tx, project string) (map[string][]Assignment, error) {
	rows, err := tx.Query(ctx, `select `+assignmentColumns+`, selected.issue_key is not null
		from experiment_assignments
		join issues on issues.key = experiment_assignments.issue_key
		left join experiment_owner_plan_selections selected
			on selected.issue_key = experiment_assignments.issue_key and experiment_assignments.plan = 'default'
		where issues.project = $1
		order by experiment_assignments.issue_key, experiment`, project)
	return assignmentsByIssue(rows, err, "every issue of "+project, 0)
}

// assignmentsByIssue groups the rows of an assignment query under the issue each is keyed by,
// keeping the query's order within each issue. err is the query's own failure, read here so each
// reader above is one statement; what names the rows a failure is about, and size is the number
// of issues the caller expects.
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
