package store

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// retroBesideMergeVersion is the version of the migration this file tests, so the test can
// migrate through everything before it whatever lands beside it.
const retroBesideMergeVersion = 20261201090000

// retroBesideMergeRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const retroBesideMergeRelease = "the release that runs the retro beside the merge"

// The column the migration adds, as the tests of this file read it: whether it stands, and each
// run's mark by its issue.
const (
	retroBesideMergeColumn = `select count(*)::text from information_schema.columns where table_name = 'run_retros' and column_name = 'retro_beside_merge'`
	retroBesideMergeMarks  = `select issue || ' ' || retro_beside_merge::text from run_retros order by issue`
)

// wayBackDroppedTheMark fails t unless the way back dropped the column and deleted the migration's
// version row, so that the roll-forward's Migrate applies the file again.
func wayBackDroppedTheMark(t *testing.T, store *Store) {
	t.Helper()
	if got := rowsAsText(t, store, retroBesideMergeColumn+` union all select count(*)::text from schema_version where version = $1`,
		retroBesideMergeVersion); !reflect.DeepEqual(got, []string{"0", "0"}) {
		t.Fatalf("the column and the version row after the way back = %v, want neither", got)
	}
}

// insertRun inserts the run_retros row of issue's generation 1, in the tree of its own key, naming
// every column a run's start names but retro_beside_merge: the row takes the default the store
// stands at, none before the migration.
func insertRun(t *testing.T, store *Store, issue string) {
	t.Helper()
	if _, err := store.Pool().Exec(t.Context(), `insert into run_retros (issue, generation, tree, started_at) values ($1, 1, $1, now())`, issue); err != nil {
		t.Fatalf("start the run of %s: %v", issue, err)
	}
}

// putTaskAt writes the plan of key's generation, one task of an implementation and a review step,
// moves that task to place, running, as record.Postgres.MoveTask writes the move, and answers the
// task's stored identity.
func putTaskAt(ctx context.Context, tx pgx.Tx, records *record.Postgres, key string, generation uint64, given time.Time, place record.TaskPlace) (record.TaskID, error) {
	version := record.PlanVersion{Issue: key, Generation: generation, Version: 1, ArtifactID: "artifact-plan", Source: record.PlanSourceOwner,
		GivenBy: "legion-legion-legion-208-architect", GivenAt: given}
	task := record.PlanTask{Issue: key, Generation: generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting}
	steps := []record.PlanStep{
		{Issue: key, Generation: generation, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: key, Generation: generation, Task: "a", Position: 2, Role: "reviewer", Type: "review"},
	}
	if err := records.PutPlan(ctx, tx, version, []record.PlanTask{task}, steps); err != nil {
		return record.TaskID{}, err
	}
	id, err := recordtest.TaskOf(ctx, tx, records, key, generation, "a")
	if err != nil {
		return record.TaskID{}, err
	}
	return id, records.MoveTask(ctx, tx, id, place, record.TaskRunning)
}

// rowsByFirstWord is each row query answers on store, as rowsAsText reads it, by its first word:
// the rest of the row after that word's space.
func rowsByFirstWord(t *testing.T, store *Store, query string) map[string]string {
	t.Helper()
	rows := map[string]string{}
	for _, row := range rowsAsText(t, store, query) {
		key, rest, _ := strings.Cut(row, " ")
		rows[key] = rest
	}
	return rows
}

// retroBesideMergeHolds is where each issue with a task stands and where that task stands, by the
// issue's key: the issue's phase, the phase its hold is from and why, then the task's place, its
// state and, for a held task, the reason it is held (plan_tasks.hold_reason): what the release
// before reads to release a parent held for its children.
func retroBesideMergeHolds(t *testing.T, store *Store) map[string]string {
	t.Helper()
	return rowsByFirstWord(t, store, `select i.key || ' ' || i.phase || ' ' || coalesce(i.held_from, '') || ' ' || coalesce(i.hold_reason, '')
		|| ' ' || t.running_kind || ' ' || t.position::text || ' ' || t.state || coalesce(nullif(' ' || t.hold_reason, ' '), '')
		from issues i join plan_tasks t on t.issue = i.key and t.generation = i.generation order by i.key`)
}

// seedChildrenHold writes the hold for its children (record.HoldForChildren) over key's issue and
// its held tasks at generation, which tx's seed held for a failed claim first: no writer of this
// release holds an issue for its children, and its seeds refuse that hold (recordtest.SeedAt,
// recordtest.SeedHeldTask), so a test of an earlier migration, whose rows the releases before
// 20261223082430_obsolete_holds wrote, writes the reason itself, as those releases stored it.
func seedChildrenHold(ctx context.Context, tx pgx.Tx, key string, generation uint64) error {
	tasks, err := tx.Exec(ctx, `update plan_tasks set hold_reason = 'children' where issue = $1 and generation = $2 and state = 'held'`, key, int64(generation))
	if err != nil {
		return fmt.Errorf("hold the tasks of %s at generation %d for their children: %w", key, generation, err)
	}
	issue, err := tx.Exec(ctx, `update issues set hold_reason = 'children' where key = $1 and generation = $2 and phase = 'held'`, key, int64(generation))
	if err != nil {
		return fmt.Errorf("hold %s at generation %d for its children: %w", key, generation, err)
	}
	if tasks.RowsAffected() == 0 || issue.RowsAffected() != 1 {
		return fmt.Errorf("hold %s at generation %d for its children: %d held tasks and %d held issues, want the seed's held task and issue",
			key, generation, tasks.RowsAffected(), issue.RowsAffected())
	}
	return nil
}

// 20261201090000 adds run_retros.retro_beside_merge (record.RunRetro.RetroBesideMerge): false on
// every row the table holds, each a run that started before the release and walks the line it
// started on, and true on each row inserted after it that names no value, as a run's start writes
// its row (record.Postgres.MarkRunStarted). The negative control is the store before the
// migration, whose table holds no such column. Its way back, the last paragraph of the migration's
// header (migrations.WayBack), drops the column and deletes the migration's version row, so the
// roll-forward's Migrate applies the file again, which writes false on every row, the rows the
// release before inserted meanwhile among them.
func TestTheRunsBeforeTheRetroBesideTheMergeKeepTheirLineAndItsWayBackDropsTheMark(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, retroBesideMergeVersion-1)
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	insertRun(t, store, "LEGION-208")
	if got := rowsAsText(t, store, retroBesideMergeColumn); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("the column before the migration = %v, want none", got)
	}

	migrateThrough(t, store, retroBesideMergeVersion)
	insertRun(t, store, "LEGION-209")
	if got, want := rowsAsText(t, store, retroBesideMergeMarks), []string{"LEGION-208 false", "LEGION-209 true"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the marks after the migration = %v, want %v: the run that started before it on its line, a run that starts after it beside the merge", got, want)
	}

	exec(wayBackOf(t, retroBesideMergeVersion, retroBesideMergeRelease))
	wayBackDroppedTheMark(t, store)
	insertRun(t, store, "LEGION-210")

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward after the way back: %v", err)
	}
	if got, want := rowsAsText(t, store, retroBesideMergeMarks), []string{"LEGION-208 false", "LEGION-209 false", "LEGION-210 false"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the marks after the roll-forward = %v, want %v: every run the table held then on the line it started on", got, want)
	}
}

// On the line of the retro beside the merge this release holds a parent for its children from
// merging, its task held for its children at its merge's place. The way back of 20261201090000
// writes each such parent as the release before holds it: held from retro, its task held for its
// children at its retro's place,
// the rows this release writes for a parent held so on a run whose row holds retro_beside_merge
// false, which the release before reads and releases. LEGION-208 is held from merging on a run
// that started after the migration, on the line of the retro beside the merge, and LEGION-209 from
// retro on a run that started before it, on the line of the release before; the record's own
// writers write both, the task's move (record.Postgres.MoveTask), its hold (recordtest.SeedHeldTask)
// and the issue's seed over its task (recordtest.SeedAt), for a failed claim, and the reason that
// release wrote goes over both rows after (seedChildrenHold), since this release's seeds refuse it.
// The store holds every migration of this release, 20261204000100_task_held's
// plan_tasks_hold_reason_held_check among them, as a rollback to the release of that migration
// keeps it, so the way back runs against that check, which a move that wrote the task running with
// its hold reason kept would
// break. After the way back LEGION-208's issue and task rows are LEGION-209's. LEGION-208 stands
// in its second generation, and the task of its first, left at its merge's place, is a row of
// another run, which the release before writes itself, so it keeps its place. A hold from merging
// for another reason is one the release before writes itself, so LEGION-210, escalated, and
// LEGION-211, whose task its owner stopped at its merge, keep theirs.
func TestTheWayBackOfTheRetroBesideTheMergeHoldsAParentForItsChildrenAsTheReleaseBeforeDoes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, retroBesideMergeVersion-1)
	insertRun(t, store, "LEGION-209")
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the retro beside the merge: %v", err)
	}
	records := record.NewStore()
	given := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	seeds := []struct {
		key        string
		generation uint64
		hold       record.Hold
		place      record.TaskPlace
	}{
		{"LEGION-208", 2, record.Hold{From: phase.Merging, Reason: record.HoldForChildren}, record.TaskPlace{Kind: record.PlaceMerge}},
		{"LEGION-209", 1, record.Hold{From: phase.Retro, Reason: record.HoldForChildren}, record.TaskPlace{Kind: record.PlaceRetro}},
		{"LEGION-210", 1, record.Hold{From: phase.Merging, Reason: record.HoldEscalated}, record.TaskPlace{Kind: record.PlaceMerge}},
		{"LEGION-211", 1, record.Hold{From: phase.Merging, Reason: record.HoldTaskStopped}, record.TaskPlace{Kind: record.PlaceMerge}},
	}
	if err := Transact(ctx, store.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := putTaskAt(ctx, tx, records, "LEGION-208", 1, given, record.TaskPlace{Kind: record.PlaceMerge}); err != nil {
			return err
		}
		for _, seed := range seeds {
			id, err := putTaskAt(ctx, tx, records, seed.key, seed.generation, given, seed.place)
			if err != nil {
				return err
			}
			hold := seed.hold
			switch hold.Reason {
			case record.HoldTaskStopped:
				if err := records.StopTask(ctx, tx, id, "The owner stopped the merge."); err != nil {
					return err
				}
			default:
				// The issue's hold holds its task for the same reason, as the move into the hold
				// wrote it in that release (workflow's arrive), and the escalation of a held claim
				// did. A hold for the children is written as a failed claim's first, and its reason
				// after the issue's seed (seedChildrenHold).
				if hold.Reason == record.HoldForChildren {
					hold.Reason = ""
				}
				if err := recordtest.SeedHeldTask(ctx, tx, id, hold.Reason); err != nil {
					return err
				}
			}
			if _, err := recordtest.SeedAt(ctx, tx, records, record.Issue{Key: seed.key, Tree: seed.key, Project: "LEGION", Title: seed.key, Hold: &hold,
				Generation: seed.generation, Status: "in_progress", Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main"}, phase.Held); err != nil {
				return err
			}
			if seed.hold.Reason == record.HoldForChildren {
				if err := seedChildrenHold(ctx, tx, seed.key, seed.generation); err != nil {
					return err
				}
			}
			if err := records.MarkRunStarted(ctx, tx, seed.key, seed.generation, seed.key, given, true); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the held issues: %v", err)
	}
	if got, want := rowsAsText(t, store, retroBesideMergeMarks), []string{"LEGION-208 true", "LEGION-209 false", "LEGION-210 true", "LEGION-211 true"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the lines of the runs = %v, want %v: LEGION-209's run started before the migration, every other run after it", got, want)
	}
	before := retroBesideMergeHolds(t, store)
	if want := map[string]string{
		"LEGION-208": "held merging children merge 0 held children",
		"LEGION-209": "held retro children retro 0 held children",
		"LEGION-210": "held merging escalated merge 0 held escalated",
		"LEGION-211": "held merging task-stopped merge 0 stopped",
	}; !reflect.DeepEqual(before, want) {
		t.Fatalf("the holds before the way back = %v, want %v", before, want)
	}
	const firstRunsTask = `select running_kind || ' ' || position::text || ' ' || state from plan_tasks where issue = 'LEGION-208' and generation = 1`
	firstRun := rowsAsText(t, store, firstRunsTask)
	if want := []string{"merge 0 running"}; !reflect.DeepEqual(firstRun, want) {
		t.Fatalf("the task of LEGION-208's first run before the way back = %v, want %v", firstRun, want)
	}
	const heldCheck = `select count(*)::text from information_schema.table_constraints
		where table_name = 'plan_tasks' and constraint_name = 'plan_tasks_hold_reason_held_check'`
	if got := rowsAsText(t, store, heldCheck); !reflect.DeepEqual(got, []string{"1"}) {
		t.Fatalf("plan_tasks_hold_reason_held_check before the way back = %v, want the check of 20261204000100_task_held standing", got)
	}

	if _, err := store.Pool().Exec(ctx, wayBackOf(t, retroEndCausesVersion, "the release that ends the retro beside the merge at each move out of it")); err != nil {
		t.Fatalf("run the way back of the retro end causes: %v", err)
	}
	if _, err := store.Pool().Exec(ctx, wayBackOf(t, retroBesideMergeVersion, retroBesideMergeRelease)); err != nil {
		t.Fatalf("run the way back on a store that holds 20261204000100_task_held's check: %v", err)
	}
	after := retroBesideMergeHolds(t, store)
	if want := "held retro children retro 0 held children"; after["LEGION-208"] != want {
		t.Errorf("LEGION-208 after the way back = %q, want %q: held from retro for its children, its task held for its children at its retro's place", after["LEGION-208"], want)
	}
	if after["LEGION-208"] != after["LEGION-209"] || after["LEGION-209"] != before["LEGION-209"] {
		t.Errorf("LEGION-208 after the way back = %q, want %q, LEGION-209's, as the release before holds a parent for its children (LEGION-209 after it: %q)",
			after["LEGION-208"], before["LEGION-209"], after["LEGION-209"])
	}
	for _, kept := range []string{"LEGION-210", "LEGION-211"} {
		if after[kept] != before[kept] {
			t.Errorf("%s after the way back = %q, want its hold from merging kept, %q", kept, after[kept], before[kept])
		}
	}
	if got := rowsAsText(t, store, firstRunsTask); !reflect.DeepEqual(got, firstRun) {
		t.Errorf("the task of LEGION-208's first run after the way back = %v, want its place kept, %v: a row of another run, which the release before writes itself", got, firstRun)
	}
	wayBackDroppedTheMark(t, store)
}

// This release opens a run's retro of no phase while its issue is in the workflow (the retro
// beside the merge, workflow's giveRetroBesideMerge), which the release before opens only at the
// done that closes the issue and refuses to open on a run that holds one (its
// OpenRetroAfterClose). The way back of 20261201090000 takes each such retro off its run, here as
// the record's and the store's own writers seed them, each run at generation 1, each issue standing
// at its phase (recordtest.SeedAt). The first issue's
// retro ended in merging and keeps its retro's start, so the release before reads a run that had
// its retro, whose close owes none. LEGION-213's ended on a parent held from merging for its
// children, its task held for its children at its merge's place as the releases before
// 20261223082430_obsolete_holds held it (seedChildrenHold writes that reason over a failed claim's),
// LEGION-214's runs in merging, and LEGION-215's is open in merging with its start and
// released claim's delivery queued: each loses that start too, so the release before reads a run
// whose retro never started, and gives it its retro at its retro phase, at the hold's end or at
// the close. LEGION-218's retro was stopped by the merger's return while the issue is back in
// implementing and keeps its retro's start like any other ended retro in the workflow. LEGION-219
// is done with its retro stopped by the merger's return and keeps its row as it is, proving the
// check stays open to 'return'. LEGION-220 stands in the second run a next change started, and its
// first run's retro beside the merge, stopped by that next change, keeps its row as it is, an
// earlier run's, proving the check stays open to 'next_change'. What this release queued for the
// in-workflow retros goes:
// LEGION-214's retro_bound row and its claim's serving retro, LEGION-215's supervise start and its
// released claim's pending delivery. LEGION-214's retro step row stays open, as the release before
// leaves a run open beside another. LEGION-216's retro after its close, open, with its queued rows
// and its claim's serving retro, and the retro of LEGION-217's first run, which a todo ended, of
// an issue now in its second, with the retro_bound row, the supervise start, the claim's serving
// retro and its pending delivery the release before queued for it after that run's close, are the
// release before's own and keep what they hold. So do the rows each statement passes over as naming
// no retro, which the release before writes itself: the phase starts of LEGION-214's merger and
// LEGION-215's implementer, and the pending merge task of LEGION-212's merger.
func TestTheWayBackOfTheRetroBesideTheMergeTakesEachRetroOpenedInTheWorkflowOffItsRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	records := record.NewStore()
	given := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	agent := func(key string) claim.Token { return claim.Token("legion-" + key + "-implementer") }
	issue := func(key string, generation uint64, at phase.Phase, hold *record.Hold, status string) record.Issue {
		return record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key, Phase: at, Hold: hold, Generation: generation, Status: status,
			Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main"}
	}
	implementer := func(key string, serving uint64) supervise.Claim {
		c := tmuxClaim(agent(key))
		c.Tree, c.Issue, c.ServingRetroRun = key, key, supervise.RetroRun(serving)
		return c
	}
	seeds := []struct {
		issue record.Issue
		ended record.RetroEndCause
	}{
		{issue("LEGION-212", 1, phase.Merging, nil, "in_progress"), record.RetroEndReport},
		{issue("LEGION-213", 1, phase.Held, &record.Hold{From: phase.Merging, Reason: record.HoldForChildren}, "in_progress"), record.RetroEndReport},
		{issue("LEGION-214", 1, phase.Merging, nil, "in_progress"), ""},
		{issue("LEGION-215", 1, phase.Merging, nil, "in_progress"), ""},
		{issue("LEGION-216", 1, phase.Done, nil, "done"), ""},
		{issue("LEGION-217", 2, phase.Implementing, nil, "in_progress"), record.RetroEndTodo},
		{issue("LEGION-218", 1, phase.Implementing, nil, "in_progress"), record.RetroEndReturn},
		{issue("LEGION-219", 1, phase.Done, nil, "done"), record.RetroEndReturn},
		{issue("LEGION-220", 2, phase.Implementing, nil, "in_progress"), record.RetroEndNextChange},
	}
	if err := Transact(ctx, store.pool, func(ctx context.Context, tx pgx.Tx) error {
		enqueue := func(key string, payload record.OutboxPayload) error {
			row, err := record.NewOutboxRow(key, payload, given)
			if err != nil {
				return err
			}
			return records.Enqueue(ctx, tx, row)
		}
		held, err := putTaskAt(ctx, tx, records, "LEGION-213", 1, given, record.TaskPlace{Kind: record.PlaceMerge})
		if err != nil {
			return err
		}
		// The task and the issue are held for a failed claim first, and the reason the earlier
		// release wrote goes over both after the issue's seed (seedChildrenHold).
		if err := recordtest.SeedHeldTask(ctx, tx, held, ""); err != nil {
			return err
		}
		for _, seed := range seeds {
			key := seed.issue.Key
			seeded := seed.issue
			children := seeded.Hold != nil && seeded.Hold.Reason == record.HoldForChildren
			if children {
				seeded.Hold = &record.Hold{From: seeded.Hold.From}
			}
			if _, err := recordtest.SeedAt(ctx, tx, records, seeded, seeded.Phase); err != nil {
				return err
			}
			if children {
				if err := seedChildrenHold(ctx, tx, key, seeded.Generation); err != nil {
					return err
				}
			}
			if err := records.MarkRunStarted(ctx, tx, key, 1, key, given, true); err != nil {
				return err
			}
			if err := records.MarkRetroStarted(ctx, tx, key, 1, given.Add(time.Hour)); err != nil {
				return err
			}
			if err := records.OpenRetroAfterClose(ctx, tx, key, 1, key, given.Add(time.Hour), given.Add(25*time.Hour), agent(key), 0); err != nil {
				return err
			}
			if seed.ended != "" {
				outcome := record.RetroOutcomeStopped
				if seed.ended == record.RetroEndReport {
					outcome = record.RetroOutcomePassed
				}
				if _, _, err := records.EndRetroAfterClose(ctx, tx, key, 1, given.Add(2*time.Hour), outcome, seed.ended); err != nil {
					return err
				}
			}
		}
		if err := records.MarkRunStarted(ctx, tx, "LEGION-217", 2, "LEGION-217", given.Add(3*time.Hour), true); err != nil {
			return err
		}
		retro, err := putTaskAt(ctx, tx, records, "LEGION-214", 1, given, record.TaskPlace{Kind: record.PlaceMerge})
		if err != nil {
			return err
		}
		retroStarted := given.Add(time.Hour)
		if _, err := records.StartRun(ctx, tx, retro, record.TaskPlace{Kind: record.PlaceRetro}, record.RunStart{
			Claim: agent("LEGION-214"), StartedAt: retroStarted, Record: func(record.StepRef) record.StepRecord {
				return record.StepRecord{ID: "the-retro-of-legion-214", Task: "a", Kind: "retro", Role: "implementer", Agent: string(agent("LEGION-214")),
					Generation: 1, StartedAt: &retroStarted}
			}}); err != nil {
			return err
		}
		for _, queued := range []struct {
			key     string
			payload record.OutboxPayload
		}{
			{"LEGION-214", record.RetroBound{Generation: 1}},
			{"LEGION-214", record.SuperviseRequest{Op: "start", Tree: "LEGION-214", Role: claim.RoleMerger, Generation: 1, Phase: phase.Merging,
				Task: "Merge LEGION-214."}},
			{"LEGION-215", record.SuperviseRequest{Op: "start", Tree: "LEGION-215", Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing,
				Task: "Implement LEGION-215."}},
			{"LEGION-215", record.SuperviseRequest{Op: "start", Tree: "LEGION-215", Role: claim.RoleImplementer, Generation: 1, RetroRun: 1,
				Task: "The retro beside the merge of LEGION-215."}},
			{"LEGION-216", record.RetroBound{Generation: 1}},
			{"LEGION-216", record.SuperviseRequest{Op: "start", Tree: "LEGION-216", Role: claim.RoleImplementer, Generation: 1, RetroRun: 1,
				Task: "The retro after the close of LEGION-216."}},
			{"LEGION-217", record.RetroBound{Generation: 1}},
			{"LEGION-217", record.SuperviseRequest{Op: "start", Tree: "LEGION-217", Role: claim.RoleImplementer, Generation: 1, RetroRun: 1,
				Task: "The retro after the close of LEGION-217's first run."}},
		} {
			if err := enqueue(queued.key, queued.payload); err != nil {
				return err
			}
		}
		if err := store.PutClaimTx(ctx, tx, implementer("LEGION-214", 1)); err != nil {
			return err
		}
		released := implementer("LEGION-215", 0)
		released.State, released.SuspendedBy = supervise.StateSuspended, supervise.SuspendedByReleased
		if err := store.PutClaimAndDeliveryTx(ctx, tx, released, supervise.Delivery{ID: "delivery-1", Task: "The retro beside the merge of LEGION-215.",
			Generation: 1, RetroRun: 1, QueuedAt: given.Add(time.Hour)}); err != nil {
			return err
		}
		merger := tmuxClaim("legion-LEGION-212-merger")
		merger.Tree, merger.Issue, merger.Role = "LEGION-212", "LEGION-212", claim.RoleMerger
		if err := store.PutClaimAndDeliveryTx(ctx, tx, merger, supervise.Delivery{ID: "delivery-2", Task: "Merge LEGION-212.", Phase: phase.Merging,
			Generation: 1, QueuedAt: given.Add(2 * time.Hour)}); err != nil {
			return err
		}
		if err := store.PutClaimTx(ctx, tx, implementer("LEGION-216", 1)); err != nil {
			return err
		}
		return store.PutClaimAndDeliveryTx(ctx, tx, implementer("LEGION-217", 1), supervise.Delivery{ID: "delivery-3",
			Task: "The retro after the close of LEGION-217's first run.", Generation: 1, RetroRun: 1, QueuedAt: given.Add(time.Hour)})
	}); err != nil {
		t.Fatalf("seed the retros of no phase: %v", err)
	}
	const (
		runs = `select issue || '/' || generation::text || ' ' || coalesce(retro_started_at::text, 'null')
			|| '|' || row(opened_at, bound_at, agent, entry, ended_at, outcome, ended_by)::text from run_retros order by issue, generation`
		unopened = `(,,"",0,,"","")`
		queued   = `select issue || ' ' || kind || ' ' || coalesce((payload->>'role') || ' ', '')
			|| coalesce('retro ' || (payload->>'retroRun'), 'generation ' || (payload->>'generation'))
			from outbox where kind in ('retro_bound', 'supervise') order by issue, kind, payload->>'retroRun' nulls first`
		served = `select c.issue || ' ' || c.serving_retro_run::text || ' ' || coalesce(d.retro_run::text, 'none')
			from claims c left join pending_task_deliveries d on d.claim_token = c.token order by c.issue`
		// The step rows the test wrote, of task a: the seeds' runs, of the task default, are the walk
		// each seed stood its issue on.
		steps = `select issue || ' ' || kind || ' ' || run from step_starts where task = 'a' order by issue, kind`
	)
	before := rowsByFirstWord(t, store, runs)
	for _, run := range []string{"LEGION-212/1", "LEGION-213/1", "LEGION-214/1", "LEGION-215/1", "LEGION-216/1", "LEGION-217/1", "LEGION-218/1", "LEGION-219/1", "LEGION-220/1"} {
		if strings.HasPrefix(before[run], "null|") || strings.HasSuffix(before[run], "|"+unopened) {
			t.Fatalf("%s before the way back = %q, want its retro started and its retro of no phase opened", run, before[run])
		}
	}
	if got, want := rowsAsText(t, store, queued), []string{"LEGION-214 retro_bound generation 1", "LEGION-214 supervise merger generation 1",
		"LEGION-215 supervise implementer generation 1", "LEGION-215 supervise implementer retro 1", "LEGION-216 retro_bound generation 1",
		"LEGION-216 supervise implementer retro 1", "LEGION-217 retro_bound generation 1", "LEGION-217 supervise implementer retro 1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the queued rows before the way back = %v, want %v", got, want)
	}
	if got, want := rowsAsText(t, store, served), []string{"LEGION-212 0 0", "LEGION-214 1 none", "LEGION-215 0 1", "LEGION-216 1 none", "LEGION-217 1 1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the claims' retros before the way back = %v, want %v", got, want)
	}

	if _, err := store.Pool().Exec(ctx, wayBackOf(t, retroEndCausesVersion, "the release that ends the retro beside the merge at each move out of it")); err != nil {
		t.Fatalf("run the way back of the retro end causes: %v", err)
	}
	if _, err := store.Pool().Exec(ctx, wayBackOf(t, retroBesideMergeVersion, retroBesideMergeRelease)); err != nil {
		t.Fatalf("run the way back: %v", err)
	}
	after := rowsByFirstWord(t, store, runs)
	retroStart, _, _ := strings.Cut(before["LEGION-212/1"], "|")
	returnStart, _, _ := strings.Cut(before["LEGION-218/1"], "|")
	neverStarted := "null|" + unopened
	for _, want := range []struct{ run, row, reading string }{
		{"LEGION-212/1", retroStart + "|" + unopened, "its retro beside the merge ended in merging, so the release before reads a run that had its retro, whose close owes none (retroAtClose's RetroHad), and opens no retro of no phase in the workflow"},
		{"LEGION-213/1", neverStarted, "a parent held for its children, whose retro the release before has not started, and starts at the hold's end"},
		{"LEGION-214/1", neverStarted, "its retro beside the merge was running, so the release before reads a run whose retro never started, whose close runs the retro after the close"},
		{"LEGION-215/1", neverStarted, "its retro beside the merge was open in merging with its start and delivery queued, so the release before reads a run whose retro never started"},
		{"LEGION-216/1", before["LEGION-216/1"], "the retro after the close of a done issue, which the release before opens itself"},
		{"LEGION-217/1", before["LEGION-217/1"], "the retro after the close of an earlier run, which the release before opens itself and the todo ended"},
		{"LEGION-217/2", before["LEGION-217/2"], "the run the todo started, whose retro the release before has not opened"},
		{"LEGION-218/1", returnStart + "|" + unopened, "its retro beside the merge ended by the merger's return while back in implementing, so it is cleared like any ended retro in the workflow and keeps retro_started_at"},
		{"LEGION-219/1", before["LEGION-219/1"], "a done issue whose retro ended by the merger's return keeps its row and cause, and the check stays open to 'return'"},
		{"LEGION-220/1", before["LEGION-220/1"], "an earlier run's retro beside the merge that a next change ended keeps its row and cause, and the check stays open to 'next_change'"},
	} {
		if after[want.run] != want.row {
			t.Errorf("%s after the way back = %q, want %q: %s", want.run, after[want.run], want.row, want.reading)
		}
	}
	if got, want := retroBesideMergeHolds(t, store)["LEGION-213"], "held retro children retro 0 held children"; got != want {
		t.Errorf("LEGION-213 after the way back = %q, want %q, as the release before holds a parent for its children before its retro", got, want)
	}
	if got, want := rowsAsText(t, store, queued), []string{"LEGION-214 supervise merger generation 1", "LEGION-215 supervise implementer generation 1",
		"LEGION-216 retro_bound generation 1", "LEGION-216 supervise implementer retro 1", "LEGION-217 retro_bound generation 1",
		"LEGION-217 supervise implementer retro 1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the queued rows after the way back = %v, want %v: the release before queues a retro's bound and its start for a retro after a close alone, so LEGION-214's bound and LEGION-215's retro start go, and the phase starts of LEGION-214's merger and LEGION-215's implementer, which name no retro, LEGION-216's rows of a done issue and LEGION-217's of its first run are its own and stay", got, want)
	}
	if got, want := rowsAsText(t, store, served), []string{"LEGION-212 0 0", "LEGION-214 0 none", "LEGION-215 0 none", "LEGION-216 1 none", "LEGION-217 1 1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the claims' retros after the way back = %v, want %v: the release before takes a completion of a claim serving a retro as that retro's report (servedRetroRun) and refuses it for a retro not open, and drops a pending task of a retro not open, so LEGION-214's and LEGION-215's go, the agents of LEGION-216's retro after its close and of LEGION-217's first run's keep theirs, and LEGION-212's merger keeps its pending merge task, of no retro", got, want)
	}
	if got, want := rowsAsText(t, store, steps), []string{"LEGION-214 retro open"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the retro step rows after the way back = %v, want %v: the release before holds several runs of an issue open at once and ends LEGION-214's retro at its next settle of the issue", got, want)
	}
	wayBackDroppedTheMark(t, store)
	// Roll-forward re-applies 20261201090000 cleanly over the kept 'return' and 'next_change' rows
	// (LEGION-219, LEGION-220).
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward after the way back: %v", err)
	}
	forward := rowsByFirstWord(t, store, runs)
	for _, run := range []string{"LEGION-219/1", "LEGION-220/1"} {
		if forward[run] != before[run] {
			t.Errorf("%s after roll-forward = %q, want %q", run, forward[run], before[run])
		}
	}
}
