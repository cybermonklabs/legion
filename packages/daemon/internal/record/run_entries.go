package record

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

func (s *Postgres) EntryRuns(ctx context.Context, tx pgx.Tx, issues []string) ([]Run, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	runs, err := queryRuns(ctx, tx, `select distinct on (issue, `+string(runRole)+`, task, kind, place) `+string(runColumns)+`
		from step_starts where issue = any($1) and entry > 0 order by issue, `+string(runRole)+`, task, kind, place, entry desc, starts desc`, issues)
	if err != nil {
		return nil, fmt.Errorf("read the entry runs of %v: %w", issues, err)
	}
	return runs, nil
}

// ProjectedRun is a run as the daemon's state reads it, several times a second over every issue. It
// leaves out the run's task text, which can hold a whole handoff report: Run holds that.
type ProjectedRun struct {
	Ref   StepRef
	Claim claim.Token
	Role  claim.Role
	Entry int64
}

func (s *Postgres) ProjectionEntryRuns(ctx context.Context, tx pgx.Tx, issues []string) ([]ProjectedRun, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `select distinct on (issue, `+string(runRole)+`, task, kind, place)
		issue, generation, task, kind, place, starts, claim, entry, `+string(runRole)+`
		from step_starts where issue = any($1) and entry > 0 order by issue, `+string(runRole)+`, task, kind, place, entry desc, starts desc`, issues)
	if err != nil {
		return nil, fmt.Errorf("read the entry runs for the projection of %v: %w", issues, err)
	}
	runs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ProjectedRun, error) {
		var run ProjectedRun
		var generation int64
		err := row.Scan(&run.Ref.task.issue, &generation, &run.Ref.task.id, &run.Ref.kind, &run.Ref.place, &run.Ref.starts,
			&run.Claim, &run.Entry, &run.Role)
		run.Ref.task.generation = uint64(generation)
		return run, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the entry runs for the projection of %v: %w", issues, err)
	}
	return runs, nil
}

type projectable interface{ projected() ProjectedRun }

func (r Run) projected() ProjectedRun {
	return ProjectedRun{Ref: r.Ref, Claim: r.Claim, Role: r.Role, Entry: r.Entry.Entry}
}

func (r ProjectedRun) projected() ProjectedRun { return r }

func (r ProjectedRun) ClaimOf(project string) (claim.Token, bool) {
	if of, ok := r.Claim.Project(); ok && of == project {
		return r.Claim, true
	}
	return "", false
}

func (r ProjectedRun) Phase() (phase.Phase, bool) { return pods.RunPhase(r.Ref.kind, r.Role) }

// EntryRaisedAt is when run's entry was first raised, zero where no run records it: a step started
// again keeps its entry and starts later.
func (s *Postgres) EntryRaisedAt(ctx context.Context, tx pgx.Tx, run Run) (time.Time, error) {
	var at *time.Time
	if err := tx.QueryRow(ctx, `select min(started_at) from step_starts where issue = $1 and generation = $2 and role = $3 and entry = $4`,
		run.Ref.task.issue, int64(run.Ref.task.generation), string(run.Role), run.Entry.Entry).Scan(&at); err != nil {
		return time.Time{}, fmt.Errorf("read when entry %d of %s was raised: %w", run.Entry.Entry, run.Ref.describe(), err)
	}
	if at == nil {
		return time.Time{}, nil
	}
	return at.UTC(), nil
}

func RoleEntryRun[R projectable](runs []R, issue string, role claim.Role) (R, bool) {
	var now R
	var latest ProjectedRun
	found := false
	for i := range runs {
		run := runs[i].projected()
		if run.Ref.Issue() == issue && run.Role == role && (!found || run.Entry > latest.Entry ||
			run.Entry == latest.Entry && (run.Ref.Task().String() > latest.Ref.Task().String() ||
				run.Ref.Task().String() == latest.Ref.Task().String() && run.Ref.Position() > latest.Ref.Position())) {
			now, latest, found = runs[i], run, true
		}
	}
	return now, found
}

func EntryRunAt(runs []Run, issue string, generation uint64, role claim.Role, place StepPlace, placed bool) Run {
	var at Run
	raised := false
	for _, run := range runs {
		if run.Ref.Issue() != issue || run.Role != role || run.Ref.Generation() != generation {
			continue
		}
		raised = true
		if placed && run.Ref.Place() == place && run.Entry.Entry > at.Entry.Entry {
			at = run
		}
	}
	if !placed || !raised {
		now, _ := RoleEntryRun(runs, issue, role)
		return now
	}
	return at
}

func (r Run) GivenFor(generation uint64) (string, bool) {
	if r.Entry.Given == "" || r.Ref.Generation() != generation {
		return "", false
	}
	return r.Entry.Given, true
}

func PhaseRowsEntry(rows []PhaseRow, role claim.Role) int64 {
	var entry int64
	for _, row := range rows {
		if row.Role == role && row.Entry > entry {
			entry = row.Entry
		}
	}
	return entry
}

func TaskRowNow[R projectable](rows []PhaseRow, runs []R, issue, task string, role claim.Role) PhaseRow {
	var run ProjectedRun
	ran := false
	for i := range runs {
		r := runs[i].projected()
		if r.Ref.Issue() == issue && r.Role == role && r.Ref.Task().String() == task &&
			(!ran || r.Entry > run.Entry || r.Entry == run.Entry && r.Ref.Position() > run.Ref.Position()) {
			run, ran = r, true
		}
	}
	legacy, now := int64(0), -1
	for i, row := range rows {
		if row.Role != role || row.StepTask != task && row.StepTask != "" {
			continue
		}
		if now < 0 || row.Entry > legacy || row.Entry == legacy &&
			(row.StepTask > rows[now].StepTask || row.StepTask == rows[now].StepTask && row.StepPlace > rows[now].StepPlace) {
			legacy, now = row.Entry, i
		}
	}
	if ran && run.Entry >= legacy {
		row, _ := StepRowOf(rows, role, task, run.Ref.Position())
		return row
	}
	if now < 0 {
		return PhaseRow{Role: role}
	}
	return rows[now]
}

func RoleRowNowRun[R projectable](rows []PhaseRow, runs []R, issue string, role claim.Role) (PhaseRow, R, bool) {
	held, ran := RoleEntryRun(runs, issue, role)
	legacy := PhaseRowsEntry(rows, role)
	if run := held.projected(); ran && run.Entry >= legacy {
		row, _ := StepRowOf(rows, role, run.Ref.Task().String(), run.Ref.Position())
		return row, held, true
	}
	var none R
	now := -1
	for i, row := range rows {
		if row.Role != role || row.Entry != legacy {
			continue
		}
		if now < 0 || row.StepTask > rows[now].StepTask || row.StepTask == rows[now].StepTask && row.StepPlace > rows[now].StepPlace {
			now = i
		}
	}
	if now < 0 {
		return PhaseRow{Role: role}, none, false
	}
	return rows[now], none, false
}

func RoleRowOfNoStep(rows []PhaseRow, role claim.Role) PhaseRow {
	row, _ := StepRowOf(rows, role, "", 0)
	return row
}

func ArchitectRow(rows []PhaseRow) PhaseRow {
	return RoleRowOfNoStep(rows, claim.RoleArchitect)
}

func (r Run) AcceptedEntry() bool {
	return AcceptedPhase(r.Entry.From)
}
