package record

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

// A phase worker's entry is its run's: each start of a worker's step raises the entry one above
// the highest entry the role holds and writes the entry facts on the run it inserts
// (RunStart.Entry, workflow's enter). Every reader of a worker's entry reads it from the run of
// the step it means. The numbering stays one count for each issue
// and role, as deployed clients compare it (a claim's given and served entries, a submitted
// review's record, a start's payload). The architect runs no step, and its entry stays on its own phases row
// (ArchitectRow). A worker's phases row keeps the entry columns a release before this one wrote
// (PhaseRowsEntry, read by the raise and row-now selection). No write of this release changes
// them (Postgres.PutPhase).

// EntryRuns is, of each of issues, each run whose start raised the highest entry its role raised
// at its place (Run.Role, Run.Entry), one for each issue, role, task, kind and place, whatever its
// mark and its generation, in one read: the runs a reader of a phase worker's entry reads it from
// (RoleEntryRun, EntryRunAt, RoleRowNow). A run whose start raised no entry (the zero RunEntry: the
// owner's acceptance, a promotion's start of a step whose worker it does not start, a retro after
// a close) is none of them, so the place keeps the entry an earlier run raised. No issues read
// nothing.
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

// GiveRunTask writes task on the run ref names as the task its role was given for the entry the
// run's start raised, as it was composed (RunEntry.Given): a retry of that entry hands the role the
// entry its run stands on with a task of its own, which names the retry's reason (workflow's
// restart), and the admission pass's hold of a parent keeps that task (workflow's entryWork).
// The selection composed with it is written beside it (RunEntry.GivenPull). It writes nothing
// else of the run, and refuses a run the store does not hold.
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

// RoleEntryRun is the run of issue, among runs (Store.EntryRuns), whose start raised the highest
// entry role holds, and true: the run of the step role's last raise started, whatever its mark,
// which is role's entry now; the zero Run and false where no run of role raised one. Equal entries
// prefer the later task in byte order, then the later place, as rowNowOrder does. The role that
// works a run is the one the run stores (Run.Role).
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

// EntryRunAt is the run whose start raised the entry role stands on at place, the place of role's
// step where a task of issue stands (RunPlaceAt), among runs (Store.EntryRuns): the run of that
// place at generation, the issue's, whose start raised the place's latest entry, which is the
// entry of that step's run as its phases row's was. Where placed is false, the task giving role no
// place or the issue holding no plan rows, and where role raised no entry at generation, as a new
// generation's first raise of the role has not yet, it is role's entry now (RoleEntryRun), the
// number that raise rises above. It is the zero Run where role raised an entry at generation but
// none at place: the step's own run has not started yet.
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

// GivenFor is the task r's role was given for the entry r's start raised, in the issue's generation
// generation, as it was composed (RunEntry.Given: the raise's work, or a retry's, GiveRunTask), and
// false where r keeps none: where its given task is empty, as a new generation's clear leaves it
// (Store.ClearGeneration), or r is a run of another generation. Its one reader is the admission
// pass's stop of a parent whose start is written and not delivered or whose worker is in the middle
// of its phase (workflow's entryWork, StopForChildren): the hold keeps the task, after the turn that
// took it has ended too, and the return decorates it once.
func (r Run) GivenFor(generation uint64) (string, bool) {
	if r.Entry.Given == "" || r.Ref.Generation() != generation {
		return "", false
	}
	return r.Entry.Given, true
}

// PhaseRowsEntry is the highest entry role's phases rows among rows hold, 0 where they hold none:
// the number a release before this one raised on a row, before the runs held entries. The raise
// of a phase worker's entry (workflow's enter) rises one above it where the role's runs hold none
// above it. Row-now selection (rowNowOrder, RoleRowNow) also reads it.
func PhaseRowsEntry(rows []PhaseRow, role claim.Role) int64 {
	var entry int64
	for _, row := range rows {
		if row.Role == role && row.Entry > entry {
			entry = row.Entry
		}
	}
	return entry
}

// RoleRowNow is role's row now among rows, issue's phases rows, read with no walk: the row of the
// step of the run whose start raised role's highest entry (RoleEntryRun among runs,
// Store.EntryRuns; StepRowOf at its task and place), the row of the step role works now or worked
// last; where role's runs hold no entry above the highest its rows hold (PhaseRowsEntry), the row
// of that entry, which a release before this one raised there, of rows level on it the later step,
// by task and then place; and the zero row stamped with role where rows hold none of role. The
// store's statements that read a role's row now among many issues' rows, and the fold of a new
// generation, order a role's rows by the same rule (rowNowOrder). RoleRowNowRun answers the same
// row with the run that chose it.
func RoleRowNow(rows []PhaseRow, runs []Run, issue string, role claim.Role) PhaseRow {
	row, _, _ := RoleRowNowRun(rows, runs, issue, role)
	return row
}

// RoleRowNowRun is RoleRowNow's row with the run that chose it, and true: the run of role's highest
// entry (RoleEntryRun) where its entry is no lower than the highest role's rows hold, the row being
// StepRowOf's at that run's task and place, which is role's row of no step where that step's own row
// does not stand, a row a new generation folded or a release before wrote. It answers the zero Run
// and false where the rows chose the row: where role's runs raised no entry, or none as high as an
// entry a release before this one raised on a row of role, and where rows hold none of role. It is
// the one place the choice is made, so a reader that needs the task the row now stands for reads it
// off the run that chose the row (Run.Ref), and never off role's highest run alone, which a higher
// row of a release before may outrank.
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

// RoleRowOfNoStep is role's row with no task or place, or the zero row stamped with role.
func RoleRowOfNoStep(rows []PhaseRow, role claim.Role) PhaseRow {
	row, _ := StepRowOf(rows, role, "", 0)
	return row
}

// ArchitectRow is the architect's phases row among rows, an issue's: the architect runs no step,
// so it keeps one row, of no step, which holds its entry (workflow's EnterArchitect), the work of
// that entry and the wait a resume raised it on (PhaseRow.EntryAwaiting); the zero row stamped with
// the architect's role where rows hold none.
func ArchitectRow(rows []PhaseRow) PhaseRow {
	return RoleRowOfNoStep(rows, claim.RoleArchitect)
}

// AcceptedEntry says whether run's start was a move out of retro or merging, the phases past the
// daemon's acceptance of the issue (RunEntry.From, AcceptedPhase): a role's move back out of one of
// them, whose start a hold for children does not keep.
func (r Run) AcceptedEntry() bool {
	return AcceptedPhase(r.Entry.From)
}
