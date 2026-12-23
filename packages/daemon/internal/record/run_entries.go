package record

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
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

func (s *Postgres) GiveRunTask(ctx context.Context, tx pgx.Tx, ref StepRef, task string, pull PullRequestSnapshot) error {
	if ref.zero() {
		return fmt.Errorf("give a task to %s: %w", ref.describe(), errNoRun)
	}
	tag, err := tx.Exec(ctx, `update step_starts set given_task = $7,
		given_pull_known = $8, given_pull_repo = $9, given_pull_number = $10 where `+runKey,
		ref.keyArgs(storetext.Text(task), pull.Known, pull.Repo, pull.Number)...)
	if err != nil {
		return fmt.Errorf("give a task to %s: %w", ref.describe(), err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("give a task to %s: the store holds no such run", ref.describe())
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func RoleEntryRun(runs []Run, issue string, role claim.Role) (Run, bool) {
	var now Run
	found := false
	for _, run := range runs {
		if run.Ref.Issue() == issue && run.Role == role && (!found || run.Entry.Entry > now.Entry.Entry ||
			run.Entry.Entry == now.Entry.Entry && (run.Ref.Task().String() > now.Ref.Task().String() ||
				run.Ref.Task().String() == now.Ref.Task().String() && run.Ref.Position() > now.Ref.Position())) {
			now, found = run, true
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

func TaskRowNow(rows []PhaseRow, runs []Run, issue, task string, role claim.Role) PhaseRow {
	var run Run
	ran := false
	for _, r := range runs {
		if r.Ref.Issue() == issue && r.Role == role && r.Ref.Task().String() == task &&
			(!ran || r.Entry.Entry > run.Entry.Entry || r.Entry.Entry == run.Entry.Entry && r.Ref.Position() > run.Ref.Position()) {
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
	if ran && run.Entry.Entry >= legacy {
		row, _ := StepRowOf(rows, role, task, run.Ref.Position())
		return row
	}
	if now < 0 {
		return PhaseRow{Role: role}
	}
	return rows[now]
}

func RoleRowNowRun(rows []PhaseRow, runs []Run, issue string, role claim.Role) (PhaseRow, Run, bool) {
	run, ran := RoleEntryRun(runs, issue, role)
	legacy := PhaseRowsEntry(rows, role)
	if ran && run.Entry.Entry >= legacy {
		row, _ := StepRowOf(rows, role, run.Ref.Task().String(), run.Ref.Position())
		return row, run, true
	}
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
		return PhaseRow{Role: role}, Run{}, false
	}
	return rows[now], Run{}, false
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
