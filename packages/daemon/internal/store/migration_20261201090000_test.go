package store

import (
	"context"
	"encoding/json"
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

const retroBesideMergeVersion = 20261201090000

const retroBesideMergeRelease = "the release that runs the retro beside the merge"

const (
	retroBesideMergeColumn = `select count(*)::text from information_schema.columns where table_name = 'run_retros' and column_name = 'retro_beside_merge'`
	retroBesideMergeMarks  = `select issue || ' ' || retro_beside_merge::text from run_retros order by issue`
)

func wayBackDroppedTheMark(t *testing.T, store *Store) {
	t.Helper()
	if got := rowsAsText(t, store, retroBesideMergeColumn+` union all select count(*)::text from schema_version where version = $1`,
		retroBesideMergeVersion); !reflect.DeepEqual(got, []string{"0", "0"}) {
		t.Fatalf("the column and the version row after the way back = %v, want neither", got)
	}
}

func insertRun(t *testing.T, store *Store, issue string) {
	t.Helper()
	if _, err := store.Pool().Exec(t.Context(), `insert into run_retros (issue, generation, tree, started_at) values ($1, 1, $1, now())`, issue); err != nil {
		t.Fatalf("start the run of %s: %v", issue, err)
	}
}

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

func rowsByFirstWord(t *testing.T, store *Store, query string) map[string]string {
	t.Helper()
	rows := map[string]string{}
	for _, row := range rowsAsText(t, store, query) {
		key, rest, _ := strings.Cut(row, " ")
		rows[key] = rest
	}
	return rows
}

func retroBesideMergeHolds(t *testing.T, store *Store) map[string]string {
	t.Helper()
	return rowsByFirstWord(t, store, `select i.key || ' ' || i.phase || ' ' || coalesce(i.held_from, '') || ' ' || coalesce(i.hold_reason, '')
		|| ' ' || t.running_kind || ' ' || t.position::text || ' ' || t.state || coalesce(nullif(' ' || t.hold_reason, ' '), '')
		from issues i join plan_tasks t on t.issue = i.key and t.generation = i.generation order by i.key`)
}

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

// seedClaimRow writes the claims row of c, and the pending delivery d of it where d has an ID, in
// SQL: a claim write of this binary needs columns that migrations above lastVersionWithRetroBounds
// add, and a store that holds retro bounds stops there.
func seedClaimRow(ctx context.Context, tx pgx.Tx, c supervise.Claim, d supervise.Delivery) error {
	locator, err := json.Marshal(c.Locator)
	if err != nil {
		return fmt.Errorf("encode the locator of %s: %w", c.Token, err)
	}
	if _, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, state, session, session_file, locator,
		launch_failures, deaths, prompt_failures, prompt_retires, uncertain_streak, serving_generation, serving_retro_run)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)`,
		string(c.Token), c.Project, c.Tree, c.Issue, string(c.Role), int64(c.Generation), string(c.State), c.Session, c.SessionFile, locator,
		c.Budgets.LaunchFailures, c.Budgets.Deaths, c.Budgets.PromptFailures, c.Budgets.PromptRetires, c.UncertainStreak,
		int64(c.ServingGeneration), int64(c.ServingRetroRun)); err != nil {
		return fmt.Errorf("seed the claim %s: %w", c.Token, err)
	}
	if d.ID == "" {
		return nil
	}
	if _, err := tx.Exec(ctx, `insert into pending_task_deliveries (claim_token, delivery_id, task, phase, generation, retro_run, queued_at)
		values ($1, $2, $3, $4, $5, $6, $7)`,
		string(c.Token), d.ID, d.Task, string(d.Phase), int64(d.Generation), int64(d.RetroRun), d.QueuedAt); err != nil {
		return fmt.Errorf("seed the pending delivery %s of %s: %w", d.ID, c.Token, err)
	}
	return nil
}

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
	restorePositionalStorage(t, store)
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

func TestTheWayBackOfTheRetroBesideTheMergeTakesEachRetroOpenedInTheWorkflowOffItsRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, lastVersionWithRetroBounds)
	records := record.NewStore()
	given := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	openedAt, boundAt := given.Add(time.Hour), given.Add(25*time.Hour)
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
			if err := records.MarkRetroStarted(ctx, tx, key, 1, openedAt); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `update run_retros set opened_at = $2, bound_at = $3, agent = $4
				where issue = $1 and generation = 1`, key, openedAt, boundAt, string(agent(key))); err != nil {
				return fmt.Errorf("seed the opened retro of %s: %w", key, err)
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
		if _, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
			('retro_bound', 'LEGION-214', '{"generation":1}', 0, $1, ''),
			('retro_bound', 'LEGION-216', '{"generation":1}', 0, $1, ''),
			('retro_bound', 'LEGION-217', '{"generation":1}', 0, $1, '')`, boundAt); err != nil {
			return fmt.Errorf("seed the queued retro bounds: %w", err)
		}
		for _, queued := range []struct {
			key     string
			payload record.OutboxPayload
		}{
			{"LEGION-214", record.SuperviseRequest{Op: "start", Tree: "LEGION-214", Role: claim.RoleMerger, Generation: 1, Phase: phase.Merging,
				Task: "Merge LEGION-214."}},
			{"LEGION-215", record.SuperviseRequest{Op: "start", Tree: "LEGION-215", Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing,
				Task: "Implement LEGION-215."}},
			{"LEGION-215", record.SuperviseRequest{Op: "start", Tree: "LEGION-215", Role: claim.RoleImplementer, Generation: 1, RetroRun: 1,
				Task: "The retro beside the merge of LEGION-215."}},
			{"LEGION-216", record.SuperviseRequest{Op: "start", Tree: "LEGION-216", Role: claim.RoleImplementer, Generation: 1, RetroRun: 1,
				Task: "The retro after the close of LEGION-216."}},
			{"LEGION-217", record.SuperviseRequest{Op: "start", Tree: "LEGION-217", Role: claim.RoleImplementer, Generation: 1, RetroRun: 1,
				Task: "The retro after the close of LEGION-217's first run."}},
		} {
			if err := enqueue(queued.key, queued.payload); err != nil {
				return err
			}
		}
		if err := seedClaimRow(ctx, tx, implementer("LEGION-214", 1), supervise.Delivery{}); err != nil {
			return err
		}
		ended := implementer("LEGION-215", 0)
		ended.State = supervise.StateQueued
		if err := seedClaimRow(ctx, tx, ended, supervise.Delivery{ID: "delivery-1", Task: "The retro beside the merge of LEGION-215.",
			Generation: 1, RetroRun: 1, QueuedAt: given.Add(time.Hour)}); err != nil {
			return err
		}
		merger := tmuxClaim("legion-LEGION-212-merger")
		merger.Tree, merger.Issue, merger.Role = "LEGION-212", "LEGION-212", claim.RoleMerger
		if err := seedClaimRow(ctx, tx, merger, supervise.Delivery{ID: "delivery-2", Task: "Merge LEGION-212.", Phase: phase.Merging,
			Generation: 1, QueuedAt: given.Add(2 * time.Hour)}); err != nil {
			return err
		}
		if err := seedClaimRow(ctx, tx, implementer("LEGION-216", 1), supervise.Delivery{}); err != nil {
			return err
		}
		return seedClaimRow(ctx, tx, implementer("LEGION-217", 1), supervise.Delivery{ID: "delivery-3",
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

	restorePositionalStorage(t, store)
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
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward after the way back: %v", err)
	}
	if got, want := rowsAsText(t, store, queued), []string{"LEGION-214 supervise merger generation 1", "LEGION-215 supervise implementer generation 1",
		"LEGION-216 supervise implementer retro 1", "LEGION-217 supervise implementer retro 1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the queued rows after roll-forward = %v, want only the preserved supervise starts %v", got, want)
	}
	forward := rowsByFirstWord(t, store, runs)
	for _, run := range []string{"LEGION-219/1", "LEGION-220/1"} {
		if forward[run] != before[run] {
			t.Errorf("%s after roll-forward = %q, want %q", run, forward[run], before[run])
		}
	}
}
