package record

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/treelock"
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
	// Variant is the arm drawn (config.Variant.Name), "" for no variant: an experiment at mode
	// off, which gives every new unit no arm, and the answer a hand-over settles a child at for
	// an experiment the tree it left held no row for.
	Variant string
	// Mode is the experiment's mode when the draw was made (a config.ExperimentMode word), "" where
	// a hand-over settled the row and the old tree held none, so no draw was ever made under any
	// mode.
	Mode string
	// DrawnAt is when the draw was made, nil where a hand-over settled the row with no draw.
	DrawnAt *time.Time
	// Carried marks a row a hand-over wrote rather than a draw: the answer this unit took from the
	// tree it left, whether that answer was an arm or no arm at all (Store.CarryAssignments).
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

// DeclaredExperiment is one experiment a hand-over settles a child at: the name the project
// declares it under and the unit it covers, which together are the whole of what the settling
// write records (Store.CarryAssignments). A settled row carries no arm, no mode and no instant
// by construction, so there is no field here to pass one in.
type DeclaredExperiment struct {
	Experiment string
	Unit       string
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

// CarryAssignments settles the assignments of key, a child handed over as a tree of its own, from
// the tree it left. The copy comes first: every tree-unit assignment row of from's root, onto key
// with its arm, its mode and its instant verbatim and the carried mark set, so the work that has
// been running under those arms goes on running under them. Then each experiment of settled — the
// experiments declared at the hand-over — is written at no variant, no mode and no instant, under
// the same write-once insert, so it lands only for an experiment the copy left unwritten: an
// experiment the old tree held a tree row for keeps the copy, and one it held none for is settled
// here at no variant and is never drawn for later. A row key already holds stands either way. It
// reports how many rows the two wrote.
//
// Only the tree rows are copied. A tree row is the whole tree's answer, which every issue of the
// tree is shown (internal/projection's assignmentViews) and which a launch of any of them reads
// off the root's key, so the child takes it on as the root of its own tree. An issue row of the
// old root is that one issue's own answer, drawn for it and read back under its own key alone: it
// says nothing about the child, which held no row of its own for that experiment and so ran in no
// arm of it before the hand-over. Copied, the child would run in the old root's arm afterwards
// and be marked as having carried it, where the settling below is what answers for it — at no
// variant, as for any experiment the tree it left held no row for.
//
// The driver row is the old tree's lifecycle row, under project, the normalized runtime token
// tree_lifecycles is keyed by (issues.project is the Dispatch key). A tree with no such row was
// never opened and hands nothing over, so key is drawn for at its own first open. The old tree's
// root record is not required — an operator opened a tree the daemon recorded no root for —
// since the copy reads the assignment rows themselves, of which such a tree has none, and the
// settled rows then answer for it. key's own record is required, as PutAssignments' target is: a
// child the daemon holds no record of takes no row and raises nothing.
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
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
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
