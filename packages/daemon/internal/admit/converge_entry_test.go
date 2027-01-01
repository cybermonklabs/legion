package admit

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

const convergeGeneration = 1

type convergeRow struct {
	name              string
	root, key         string
	flipRoot, flipKey string
	flip              func(*convergeRow)
	stands            phase.Phase
	lingers           bool
	unslotted         bool
	claimed           bool
	state             supervise.ClaimState
	given             int64
	holdsTask         bool
	started           bool
	why               string
}

func convergeRows() []convergeRow {
	return []convergeRow{
		{
			name: "a live claim behind its entry", root: "LEGION-900", key: "LEGION-901", stands: phase.Testing,
			flipRoot: "LEGION-904", flipKey: "LEGION-905", flip: func(r *convergeRow) { r.state, r.started = supervise.StateQueued, true },
			claimed: true, state: supervise.StateWorking, given: seededEntry - 1,
			why: "the claim's agent runs, and a live agent behind its entry is sent nothing again: the plugin's own ask recovers its task",
		},
		{
			name: "a role the daemon holds no claim of", root: "LEGION-902", key: "LEGION-903", stands: phase.Testing,
			started: true,
			why:     "a role with no claim row was given nothing, so it is behind every entry its run stands on, and the start creates the claim (workflow.StartOrOwe)",
		},
		{
			name: "a claim level with its entry", root: "LEGION-910", key: "LEGION-911", stands: phase.Testing,
			flipRoot: "LEGION-912", flipKey: "LEGION-913", flip: func(r *convergeRow) { r.given, r.started = seededEntry-1, true },
			claimed: true, state: supervise.StateQueued, given: seededEntry,
			why: "the claim was queued this entry's task already, and a second start would give the phase two tasks of one entry",
		},
		{
			name: "a queued claim already holding the work of its entry", root: "LEGION-914", key: "LEGION-915", stands: phase.Testing,
			flipRoot: "LEGION-916", flipKey: "LEGION-917", flip: func(r *convergeRow) { r.given, r.started = seededEntry-1, true },
			claimed: true, state: supervise.StateQueued, given: seededEntry, holdsTask: true,
			why: "the outbox held the start's task back because the claim already holds its phase's task and recorded the entry as given (supervise's EntryGiven), so the record says the work arrived and no second copy is sent",
		},
		{
			name: "a queued claim behind its entry", root: "LEGION-920", key: "LEGION-921", stands: phase.Testing,
			claimed: true, state: supervise.StateQueued, given: seededEntry - 1, started: true,
			why: "a queued claim is a session the daemon ended, and its issue is still in the workflow: a person stops work by moving the issue to backlog or removing its label, so nothing holds this role back from its entry's work",
		},
		{
			name: "a failed claim behind its entry", root: "LEGION-924", key: "LEGION-925", stands: phase.Testing,
			flipRoot: "LEGION-926", flipKey: "LEGION-927", flip: func(r *convergeRow) { r.state, r.started = supervise.StateQueued, true },
			claimed: true, state: supervise.StateFailed, given: seededEntry - 1,
			why: "a claim that spent its launch budget is no missing agent: the repair starts it no more, so its launch failures stay bounded",
		},
		{
			name: "a member of a tree that lingers", root: "LEGION-934", key: "LEGION-935", stands: phase.Testing,
			flipRoot: "LEGION-936", flipKey: "LEGION-937", flip: func(r *convergeRow) { r.lingers, r.started = false, true },
			lingers: true, claimed: true, state: supervise.StateQueued, given: seededEntry - 1,
			why: "this row changes the root's own record alone, to the one a park left: nothing of a tree that has left the workflow is started again until its re-admission",
		},
		{
			name: "a member in merging, the phase that was the exception", root: "LEGION-940", key: "LEGION-941", stands: phase.Merging,
			claimed: true, state: supervise.StateQueued, given: seededEntry - 1, started: true,
			why: "merging is a worker's phase on this release, so its merger is sent the work of the entry its run stands on as any other phase worker is (record.AtWork)",
		},
		{
			name: "a child's own sub-architect", root: "LEGION-944", key: "LEGION-945", stands: phase.Accepting,
			flipRoot: "LEGION-946", flipKey: "LEGION-947", flip: func(r *convergeRow) { r.stands, r.started = phase.Testing, true },
			claimed: true, state: supervise.StateQueued, given: seededEntry - 1,
			why: "this row changes the phase alone, to one a phase worker works: the member is no tree root, so its own sub-architect claim is the one claim the architect's reach leaves out (workflow.ArchitectAtWork), since its start carries no task and raises no entry",
		},
		{
			name: "an issue at work holding no slot", root: "LEGION-950", key: "LEGION-951", stands: phase.Testing,
			flipRoot: "LEGION-952", flipKey: "LEGION-953", flip: func(r *convergeRow) { r.unslotted, r.started = false, true },
			unslotted: true, claimed: true, state: supervise.StateQueued, given: seededEntry - 1,
			why: "this row changes the member's slot alone: the convergence walks the cap's slots, so an issue the daemon holds no slot for is given no delivery whatever its entry says",
		},
	}
}

type convergeCase struct {
	key     string
	role    claim.Role
	started bool
	why     string
}

func seedConvergeRows(t *testing.T, pool *pgxpool.Pool, rows []convergeRow) ([]convergeCase, int) {
	t.Helper()
	var cases []convergeCase
	slots := 0
	seed := func(row convergeRow) {
		seedConvergeRow(t, pool, row)
		if !row.unslotted {
			slots++
		}
		cases = append(cases, convergeCase{key: row.key, role: recordtest.LineRole(row.stands), started: row.started, why: row.why})
	}
	for _, row := range rows {
		if row.started != (row.flip == nil) {
			t.Fatalf("the row %q is started = %t with a flip = %t, want a flip on the rows the convergence leaves alone and none on the rows it sends work to",
				row.name, row.started, row.flip != nil)
		}
		seed(row)
		if row.flip == nil {
			continue
		}
		flipped := row
		flipped.root, flipped.key, flipped.flip = row.flipRoot, row.flipKey, nil
		row.flip(&flipped)
		if !flipped.started {
			t.Fatalf("the flip of %q is not started, want the one field it changes to be what the convergence reads", row.name)
		}
		flipped.why = "the flip of " + row.name + ": " + row.why
		seed(flipped)
	}
	return cases, slots
}

func seedConvergeRow(t *testing.T, pool *pgxpool.Pool, row convergeRow) {
	t.Helper()
	seedTreeAndMember(t, pool, row.root, row.key, row.stands, convergeGeneration, row.lingers)
	if !row.unslotted {
		takeSlot(t, pool, row.key)
	}
	role := recordtest.LineRole(row.stands)
	if role == "" {
		t.Fatalf("the phase %s of %s names no role, and every row of this table stands in a phase one works", row.stands, row.key)
	}
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatalf("project token of %s: %v", testProject, err)
	}
	token, err := claim.NewToken(project, row.key, role)
	if err != nil {
		t.Fatalf("claim token of the %s of %s: %v", role, row.key, err)
	}
	if row.claimed {
		if seeded := putWorkerClaim(t, pool, row.root, row.key, role, convergeGeneration, row.state); seeded != token {
			t.Fatalf("the claim of the %s of %s is %s, want the %s its phases row names", role, row.key, seeded, token)
		}
		if row.given != 0 {
			markGivenEntry(t, pool, token, row.given)
		}
		if row.holdsTask {
			putWorkerTask(t, pool, token, convergeGeneration, row.stands, true)
		}
	}
	seedStandingEntry(t, pool, record.PhaseRow{Issue: row.key, Role: role, Claim: token}, seededEntry, seededEntryTask(row.key), fixedNow)
}

type convergeStart struct {
	id    int64
	role  claim.Role
	task  string
	entry int64
}

func convergeStarts(t *testing.T, pool *pgxpool.Pool, issue string) []convergeStart {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select id, coalesce(payload->>'role', ''), coalesce(payload->>'task', ''),
		coalesce((payload->>'entry')::bigint, 0) from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' order by id`, issue)
	if err != nil {
		t.Fatalf("list the start rows of %s: %v", issue, err)
	}
	defer rows.Close()
	var starts []convergeStart
	for rows.Next() {
		var start convergeStart
		var role string
		if err := rows.Scan(&start.id, &role, &start.task, &start.entry); err != nil {
			t.Fatalf("read a start row of %s: %v", issue, err)
		}
		start.role = claim.Role(role)
		starts = append(starts, start)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("list the start rows of %s: %v", issue, err)
	}
	return starts
}

func assertConverged(t *testing.T, pool *pgxpool.Pool, cases []convergeCase) {
	t.Helper()
	for _, c := range cases {
		starts := convergeStarts(t, pool, c.key)
		if !c.started {
			if len(starts) != 0 {
				t.Errorf("the start rows of %s = %+v, want none: %s", c.key, starts, c.why)
			}
			continue
		}
		if len(starts) != 1 {
			t.Errorf("the start rows of %s = %+v, want the one row the start is written as (workflow.StartOrOwe): %s", c.key, starts, c.why)
			continue
		}
		want := convergeStart{id: starts[0].id, role: c.role, task: seededEntryTask(c.key), entry: seededEntry}
		if starts[0] != want {
			t.Errorf("the start of %s = %+v, want %+v: the convergence sends the role the work of the entry it stands on (a phase worker's on its run, an architect's on its phases row), at that entry, so no completion in flight is refused for an entry nothing delivered. %s",
				c.key, starts[0], want, c.why)
		}
	}
}

func assertNoSecondStart(t *testing.T, pool *pgxpool.Pool, cases []convergeCase, before map[string][]convergeStart) {
	t.Helper()
	for _, c := range cases {
		got := convergeStarts(t, pool, c.key)
		want := before[c.key]
		if len(got) != len(want) {
			t.Errorf("the start rows of %s after the second run = %+v, want the %+v the first left: %s", c.key, got, want, c.why)
			continue
		}
		for i := range got {
			if got[i] != want[i] {
				t.Errorf("the start row of %s after the second run = %+v, want the %+v the first wrote: the entry the row carries is the entry the role stands on, so the run that reads it again writes nothing. %s",
					c.key, got[i], want[i], c.why)
			}
		}
	}
}

func startsNow(t *testing.T, pool *pgxpool.Pool, cases []convergeCase) map[string][]convergeStart {
	t.Helper()
	held := make(map[string][]convergeStart, len(cases))
	for _, c := range cases {
		held[c.key] = convergeStarts(t, pool, c.key)
	}
	return held
}

func applyLingerDeadline(t *testing.T, pool *pgxpool.Pool, admission *Admission, eventID string) {
	t.Helper()
	if _, err := applyRankedFact(t, context.Background(), pool, "linger", eventID, intake.LingerDeadline{}, engineStub{}, admission); err != nil {
		t.Fatalf("ApplyFact %s: %v", eventID, err)
	}
}

func otherIssueFact() intake.CatchUpApplied {
	return intake.CatchUpApplied{Issue: "LEGION-9"}
}

// planned reads Dispatch's plan answer for every issue of the project, as the daemon's owed pass reads one for every
// live issue before it applies (daemon/owed_pass.go, readOwedTaskAdmission): a missing worker's retained entry is
// repaired only on a pass that holds its issue's plan answer (currentRetainedEntry). Each answer names the tasks,
// the version and the artifact of the issue's open runs, so it is the plan those runs were started under.
func planned(t *testing.T, pool *pgxpool.Pool, admission *Admission) context.Context {
	t.Helper()
	ctx := t.Context()
	views := make(map[string]dispatch.WorkflowSnapshot)
	var keys []string
	if err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select key from issues where project = $1 order by key`, testProject)
		if err != nil {
			return err
		}
		if keys, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			return err
		}
		store := record.NewStore()
		runs, err := store.OpenRuns(ctx, tx, keys)
		if err != nil {
			return err
		}
		for _, key := range keys {
			stored, err := store.Issue(ctx, tx, key)
			if err != nil || stored == nil {
				return err
			}
			plan := &dispatch.WorkflowPlan{ID: workflow.PlanID(key, stored.Generation), Generation: int64(stored.Generation),
				Source: record.PlanSourceDefault, Tasks: []dispatch.WorkflowTask{{ID: "default"}}}
			for _, run := range runs {
				if run.Ref.Issue() != key || run.Ref.Generation() != stored.Generation {
					continue
				}
				if task := run.Ref.Task().String(); !slices.ContainsFunc(plan.Tasks, func(t dispatch.WorkflowTask) bool { return t.ID == task }) {
					plan.Tasks = append(plan.Tasks, dispatch.WorkflowTask{ID: task})
				}
				if run.PlanVersion != 0 {
					plan.Version = new(run.PlanVersion)
				}
				if run.PlanArtifact != "" {
					plan.ArtifactID = new(run.PlanArtifact)
				}
			}
			views[key] = dispatch.WorkflowSnapshot{Issue: key, Project: testProject, Open: true, Status: stored.Status,
				Revision: stored.LastDispatchSeq, Labeled: stored.HandedOver, Plan: plan}
		}
		return nil
	}); err != nil {
		t.Fatalf("read the plans of the project's issues: %v", err)
	}
	admission.UseTaskAdmission(func(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
		return views[key], nil
	}, func(string) {})
	return admission.ReadTaskAdmission(ctx, keys)
}

func applyPlannedFactPass(t *testing.T, pool *pgxpool.Pool, admission *Admission, eventID string) {
	t.Helper()
	if _, err := applyRankedFact(t, planned(t, pool, admission), pool, "catch-up", eventID, otherIssueFact(), engineStub{}, admission); err != nil {
		t.Fatalf("ApplyFact %s: %v", eventID, err)
	}
}

// payPlannedOwedPasses pays each owed pass as the daemon does, with the plan answers read first.
func payPlannedOwedPasses(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	for paid := 0; ; paid++ {
		owed, settled, last := admission.OwedPasses()
		if owed <= settled {
			return
		}
		if paid == 3 {
			t.Fatalf("%d owed passes left the owed count %d above the count paid, %d", paid, owed, settled)
		}
		id := fmt.Sprintf("planned-owed-pass-%d-%d", owed, settled)
		if _, err := applyRankedFact(t, planned(t, pool, admission), pool, "owed-pass", id, intake.OwedPass{Since: last.Began}, engineStub{}, admission); err != nil {
			t.Fatalf("apply %s: %v", id, err)
		}
	}
}

func applyFactPass(t *testing.T, pool *pgxpool.Pool, admission *Admission, eventID string) {
	t.Helper()
	if _, err := applyRankedFact(t, context.Background(), pool, "catch-up", eventID, otherIssueFact(), engineStub{}, admission); err != nil {
		t.Fatalf("ApplyFact %s: %v", eventID, err)
	}
}

func sweepPlanRead(t *testing.T, pool *pgxpool.Pool, admission *Admission, keys []string, input string) context.Context {
	t.Helper()
	admission.UseTaskAdmission(func(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
		stored := issue(t, pool, key)
		view := dispatch.WorkflowSnapshot{
			Issue: key, Project: testProject, Open: true, Status: stored.Status,
			Revision: stored.LastDispatchSeq, Labeled: stored.HandedOver,
			Plan: &dispatch.WorkflowPlan{ID: workflow.PlanID(key, stored.Generation), Generation: int64(stored.Generation),
				Source: record.PlanSourceDefault, Tasks: []dispatch.WorkflowTask{{ID: "default"}}},
		}
		switch input {
		case "native-selected":
			view.Plan.Tasks[0].Role = string(claim.RoleTester)
		case "stale-plan-read":
			view.Revision--
		case "superseded-plan":
			view.Plan.Version = new(2)
		}
		return view, nil
	}, func(string) {})
	if input == "missing-plan-read" {
		return t.Context()
	}
	return admission.ReadTaskAdmission(t.Context(), keys)
}

func applyConvergence(t *testing.T, pool *pgxpool.Pool, admission *Admission, cases []convergeCase, source, id string, fact intake.Fact) {
	t.Helper()
	keys := make([]string, len(cases))
	for i, c := range cases {
		keys[i] = c.key
	}
	ctx := sweepPlanRead(t, pool, admission, keys, "")
	if _, err := applyRankedFact(t, ctx, pool, source, id, fact, engineStub{}, admission); err != nil {
		t.Fatalf("apply %s/%s: %v", source, id, err)
	}
}

func applyRepairPass(t *testing.T, ctx context.Context, pool *pgxpool.Pool, id string, engine *workflow.Engine, admission *Admission) {
	t.Helper()
	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "catch-up", id, otherIssueFact(), engine, admission); err != nil {
		t.Fatalf("apply catch-up/%s: %v", id, err)
	}
}

func TestAnAdmissionPassConvergesEveryRoleBehindTheEntryItsRunNames(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	cases, slots := seedConvergeRows(t, pool, convergeRows())
	admission := quiet(t, slots)

	applyConvergence(t, pool, admission, cases, "catch-up", "converge-pass-1", otherIssueFact())
	assertConverged(t, pool, cases)

	written := startsNow(t, pool, cases)
	applyConvergence(t, pool, admission, cases, "catch-up", "converge-pass-2", otherIssueFact())
	assertNoSecondStart(t, pool, cases, written)
}

func TestAFactsPassStartsAMissingAgentOnItsOpenTextlessStepObligation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		given int64
		send  bool
	}{
		{name: "already-given", given: 1, send: true},
		{name: "behind", given: 0, send: true},
		{name: "native-selected", given: 0},
		{name: "missing-plan-read", given: 0},
		{name: "stale-plan-read", given: 0},
		{name: "superseded-plan", given: 0},
		{name: "retired-claim", given: 0},
		{name: "queued", given: 1},
		{name: "queued-level-resume", given: 1},
		{name: "pending", given: 1},
		{name: "pending-level-resume", given: 1},
		{name: "stale-assignment", given: 1, send: true},
		{name: "other-pending-task", given: 1, send: true},
		{name: "live", given: 1},
		{name: "failed-claim", given: 1},
		{name: "declared-wait", given: 1},
		{name: "reported", given: 1},
		{name: "ended", given: 1},
		{name: "old-generation", given: 1},
		{name: "other-claim", given: 1},
		{name: "superseded-entry", given: 1},
		{name: "closed-episode", given: 1},
		{name: "paused", given: 1},
		{name: "backlog", given: 1},
		{name: "closed-tree", given: 1},
		{name: "removed-label", given: 1},
		{name: "loss-limit-before-delivery", given: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			const key, task = "LEGION-884", "default"
			const generation, entry, episode = 1, 1, 17
			const role = claim.RoleTester
			const subject = key + "/default/3/tester/1"
			ctx := t.Context()
			seedSlottedInPhase(t, pool, testProject, key, "U", phase.Testing, func(i *record.Issue) {
				i.DispatchStatus, i.LastDispatchSeq = "in_progress", 2
			})
			state := supervise.StateQueued
			switch tc.name {
			case "live":
				state = supervise.StateIdle
			case "failed-claim":
				state = supervise.StateFailed
			}
			token := putWorkerClaim(t, pool, key, key, role, generation, state)
			if _, err := pool.Exec(ctx, `update claims set given_entry = $2, served_entry = $2 where token = $1`, token, tc.given); err != nil {
				t.Fatal(err)
			}
			seedEntryRun(t, pool, key, role, record.RunEntry{Entry: entry}, fixedNow)
			run := entryRun(t, pool, key, role)
			if run.Ref.Generation() != generation || run.Ref.Task().String() != task || run.Ref.Position() != 3 ||
				run.Claim != token || run.Mark != record.RunOpen || run.Entry != (record.RunEntry{Entry: entry}) {
				t.Fatalf("seeded run = %+v; want the open, textless tester step 3 at entry 1 on %s", run, token)
			}
			if tc.name != "loss-limit-before-delivery" {
				seedOpenStepObligation(t, pool, run, subject, episode)
			}
			switch tc.name {
			case "queued", "queued-level-resume":
				start := record.SuperviseRequest{Op: "start", Tree: key, Role: role, Generation: generation,
					Phase: phase.Testing, PlanTask: task, Entry: entry, Task: "Testing work already on its way.", ResendEntry: true,
					OwedEffect: episode, ObligationGeneration: generation, Obligation: &record.ObligationRef{Kind: "step", Subject: subject, Episode: episode}}
				if tc.name == "queued-level-resume" {
					start.ResumeTask = true
					start.OwedEffect, start.ObligationGeneration, start.Obligation = 0, 0, nil
				}
				inTx(t, pool, func(tx pgx.Tx) {
					if err := workflow.StartOrOwe(ctx, tx, record.NewStore(), key, start, fixedNow); err != nil {
						t.Fatal(err)
					}
				})
			case "pending":
				putWorkerTask(t, pool, token, generation, phase.Testing, false)
				execFixture(t, pool, `update pending_task_deliveries set plan_task = 'default', entry = 1 where claim_token = $1`, token)
			case "pending-level-resume":
				putWorkerTask(t, pool, token, generation, phase.Testing, false)
				execFixture(t, pool, `update pending_task_deliveries set plan_task = 'default',
					phase_assignment_id = 'outbox:11', phase_assignment_entry = 1 where claim_token = $1`, token)
			case "stale-assignment":
				putWorkerTask(t, pool, token, generation, phase.Testing, false)
				execFixture(t, pool, `update pending_task_deliveries set plan_task = 'default',
					phase_assignment_id = 'outbox:10', phase_assignment_entry = 1 where claim_token = $1`, token)
			case "other-pending-task":
				putWorkerTask(t, pool, token, generation, phase.Testing, false)
				execFixture(t, pool, `update pending_task_deliveries set plan_task = 'other', entry = 1 where claim_token = $1`, token)
			case "declared-wait":
				inTx(t, pool, func(tx pgx.Tx) {
					if err := record.NewStore().PutRunWait(ctx, tx, run.Ref, token, record.RunWait{
						ID: "wait-1", Session: "ses_worker", WaitingOn: "external test", DeclaredAt: fixedNow, WakeAt: fixedNow.Add(time.Hour), TakenEntry: entry,
					}); err != nil {
						t.Fatal(err)
					}
				})
			case "reported":
				spSeedPhase(t, pool, record.PhaseRow{Issue: key, Role: role, Claim: token, StepTask: task, StepPlace: 3,
					HandoffRecord: "tester-report"})
			case "ended":
				inTx(t, pool, func(tx pgx.Tx) {
					if _, _, err := record.NewStore().EndRun(ctx, tx, run.Ref, ""); err != nil {
						t.Fatal(err)
					}
				})
			case "old-generation":
				execFixture(t, pool, `update core_live_obligations set generation = 0 where issue = $1`, key)
			case "other-claim":
				execFixture(t, pool, `update core_effects set effect = jsonb_set(effect, '{Workflow,Owe,Claim}', to_jsonb($2::text))
					where core = 'workflow' and subject = $1`, key, "legion-legion-legion-884-tester-2")
			case "superseded-entry":
				seedEntryRun(t, pool, key, role, record.RunEntry{Entry: 2}, fixedNow.Add(time.Second))
				execFixture(t, pool, `update claims set given_entry = 2, served_entry = 2 where token = $1`, token)
			case "closed-episode":
				execFixture(t, pool, `update core_obligation_tables set state = jsonb_set(state, '{Table,Entries}', '[]')
					where core = 'workflow' and project = $1`, testProject)
			case "paused":
				pauseTestProject(t, pool, fixedNow)
			case "backlog":
				execFixture(t, pool, `update issues set status = 'backlog', dispatch_status = 'backlog' where key = $1`, key)
			case "closed-tree":
				execFixture(t, pool, `update tree_lifecycles set cleanup_started = true where project = 'legion' and tree = $1`, key)
			case "removed-label":
				execFixture(t, pool, `update issues set handed_over = false where key = $1`, key)
			case "retired-claim":
				execFixture(t, pool, `update claims set over = true where token = $1`, token)
			}
			before := convergeStarts(t, pool, key)
			wantBefore := 0
			if tc.name == "queued" || tc.name == "queued-level-resume" {
				wantBefore = 1
			}
			if len(before) != wantBefore {
				t.Fatalf("start rows before repair = %+v; want %d", before, wantBefore)
			}

			records := record.NewStore()
			lastMove := movedAt(t, pool, key)
			passAt := lastMove.Add(time.Minute)
			engine := workflow.New(records, workflow.Config{Project: testProject, Repositories: testRepositories, LaunchFailureLimit: 1,
				Clock: func() time.Time { return passAt }}, nil, workflowtest.Core)
			if tc.name == "loss-limit-before-delivery" {
				applyUnsettled(t, pool, "supervise", "last-worker-loss", intake.ClaimFailed{
					Issue: key, Role: role, Claim: token, Reason: "the launch budget ran out", StartRow: 19,
				}, engine)
				if notices := gateNotices(t, pool, key, "worker-restarts-stopped"); len(notices) != 1 {
					t.Fatalf("at the loss limit, got %+v; want one diagnostic before admission reads the run", notices)
				}
			}
			admission := New(records, engine, 1, testProject, nil)
			admission.now = func() time.Time { return passAt }
			sweepCtx := sweepPlanRead(t, pool, admission, []string{key}, tc.name)
			applyRepairPass(t, sweepCtx, pool, "textless-owe", engine, admission)
			rows := convergeStarts(t, pool, key)
			if !tc.send {
				if !slices.Equal(rows, before) {
					t.Fatalf("starts changed from %+v to %+v; want no replay", before, rows)
				}
				if tc.name == "loss-limit-before-delivery" && len(gateNotices(t, pool, key, "worker-restarts-stopped")) != 1 {
					t.Fatal("the pass disturbed the loss-limit diagnostic")
				}
				return
			}
			if len(rows) != 1 {
				t.Fatalf("the pass queued %d starts; want one for the exact open step obligation %s/%d", len(rows), subject, episode)
			}
			var start record.SuperviseRequest
			if err := pool.QueryRow(ctx, `select payload from outbox where id = $1`, rows[0].id).Scan(&start); err != nil {
				t.Fatal(err)
			}
			gotClaim, err := start.ClaimOf("legion", key)
			want := record.ObligationRef{Kind: "step", Subject: subject, Episode: episode}
			if err != nil || gotClaim != token || start.Generation != generation || start.PlanTask != task ||
				start.Role != role || start.Entry != entry || start.Phase != phase.Testing ||
				start.OwedEffect != episode || start.ObligationGeneration != generation || start.Obligation == nil || *start.Obligation != want ||
				!start.ResendEntry || start.ResumeTask || start.FreshSession || !strings.Contains(start.Task, "Resume the existing phase work.") {
				t.Fatalf("the pass queued %+v on %s (%v); want rendered same-entry work on %s carrying %+v", start, gotClaim, err, token, want)
			}
			applyRepairPass(t, sweepCtx, pool, "textless-owe-again", engine, admission)
			if got := convergeStarts(t, pool, key); len(got) != 1 || got[0] != rows[0] {
				t.Fatalf("a second pass queued or replaced the deliverable start: before %+v, after %+v", rows, got)
			}
			var given, served int64
			if err := pool.QueryRow(ctx, `select given_entry, served_entry from claims where token = $1`, token).Scan(&given, &served); err != nil {
				t.Fatal(err)
			}
			if after := entryRun(t, pool, key, role); after.Ref != run.Ref || after.Entry != run.Entry || after.Mark != run.Mark ||
				given != tc.given || served != tc.given {
				t.Fatalf("repair changed the original run or claim counters: before %+v, after %+v, given/served %d/%d", run, after, given, served)
			}
			if got := movedAt(t, pool, key); !got.Equal(lastMove) {
				t.Fatalf("repair moved the issue at %s; want its previous move at %s", got, lastMove)
			}
			var minted int64
			if err := pool.QueryRow(ctx, `select minted from core_subjects where core = 'workflow' and subject = $1`, key).Scan(&minted); err != nil {
				t.Fatal(err)
			}
			if minted != episode+1 {
				t.Fatalf("repair minted a new effect: subject counter is %d; want %d", minted, episode+1)
			}
		})
	}
}

func seedOpenStepObligation(t *testing.T, pool *pgxpool.Pool, run record.Run, subject string, episode int64) {
	t.Helper()
	ctx := t.Context()
	key, generation := run.Ref.Issue(), int64(run.Ref.Generation())
	atPhase, ok := run.Phase()
	if !ok {
		t.Fatalf("seed owe for run without a phase: %+v", run)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		at := fixedNow.UnixMilli()
		if _, err := tx.Exec(ctx, `insert into core_obligation_tables(core, project, now, state)
			select 'workflow', $1, $4, jsonb_build_object('Table', jsonb_build_object(
				'Entries', jsonb_build_array(jsonb_build_object('ID', ref, 'Created', $4::bigint)),
				'Highest', jsonb_build_array(ref), 'LastEffect', 3))
			from (select jsonb_build_object('Kind', 'step', 'Subject', $2::text, 'Episode', $3::bigint) as ref) id
			on conflict (core, project) do update set state = jsonb_set(
				jsonb_set(core_obligation_tables.state, '{Table,Entries}',
					(core_obligation_tables.state#>'{Table,Entries}') || (excluded.state#>'{Table,Entries}')),
				'{Table,Highest}', (core_obligation_tables.state#>'{Table,Highest}') || (excluded.state#>'{Table,Highest}'))`,
			testProject, subject, episode, at); err != nil {
			t.Fatalf("seed the project's open obligation table: %v", err)
		}
		if _, err := tx.Exec(ctx, `insert into core_subjects(core, subject, now, minted) values ('workflow', $1, $2, $3)
			on conflict (core, subject) do update set minted = greatest(core_subjects.minted, excluded.minted)`,
			key, at, episode+1); err != nil {
			t.Fatalf("seed the workflow runner's subject: %v", err)
		}
		if _, err := tx.Exec(ctx, `insert into core_effects(core, subject, id, kind, effect)
			values ('workflow', $1, $2, 'owe_entry', jsonb_build_object('Part', 'workflow', 'Issue', $1::text,
				'Workflow', jsonb_build_object('ID', $2::bigint, 'Kind', 'owe_entry',
					'Owe', jsonb_build_object('Task', $4::text, 'Claim', $3::text, 'Place', $5::int,
						'Role', $6::text, 'Phase', $7::text, 'Entry', $8::bigint))))`,
			key, episode, run.Claim, run.Ref.Task().String(), run.Ref.Position(), run.Role, atPhase, run.Entry.Entry); err != nil {
			t.Fatalf("seed the workflow runner's kept owed entry: %v", err)
		}
		if _, err := tx.Exec(ctx, `insert into core_live_obligations(core, project, issue, generation, kind, subject, episode)
			values ('workflow', $1, $2, $5, 'step', $3, $4)`, testProject, key, subject, episode, generation); err != nil {
			t.Fatalf("seed the workflow runner's live obligation projection: %v", err)
		}
	})
}

func execFixture(t *testing.T, pool *pgxpool.Pool, query string, args ...any) {
	t.Helper()
	result, err := pool.Exec(t.Context(), query, args...)
	if err != nil || result.RowsAffected() != 1 {
		t.Fatalf("change the fixture: %v, %d rows changed; want one", err, result.RowsAffected())
	}
}

func TestAFactsPassStartsOnlyTheOwedJoinedMember(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                          string
		reported, technical, approved bool
	}{
		{name: "missing-reviewer"},
		{name: "reported-reviewer", reported: true},
		{name: "technical-review-undecided", technical: true},
		{name: "technical-review-approved", technical: true, approved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pool := migratedPool(t)
			const key, task, episode = "LEGION-885", "default", 18
			const subject = key + "/default/4/reviewer/4"
			const testerSubject, testerEpisode = key + "/default/3/tester/3", 17
			records := record.NewStore()
			seedSlottedInPhase(t, pool, testProject, key, "U", phase.Testing, nil)
			tester := putWorkerClaim(t, pool, key, key, claim.RoleTester, 1, supervise.StateIdle)
			reviewer := putWorkerClaim(t, pool, key, key, claim.RoleReviewer, 1, supervise.StateQueued)
			markGivenEntry(t, pool, reviewer, 4)
			execFixture(t, pool, `update retained_task_roles set member.together = true
				where issue = $1 and generation = 1 and task = 'default' and (member).position = 4`, key)
			const head = "joined-review-head"
			if tc.technical {
				execFixture(t, pool, `update claims set served_entry = given_entry where token = $1`, reviewer)
				requested := 0
				pr := record.PullRequest{Issue: key, Repo: "acme/widgets", Number: 42, Branch: claim.IssueBranch(key),
					HeadSHA: head, CheckedHead: head, State: record.PullRequestOpen, Base: "main", Generation: 1,
					Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean,
					ReviewsRequested: &requested, HeadChecks: record.HeadChecksConcluded, StateReadAt: fixedNow, EvidenceReadAt: fixedNow}
				inTx(t, pool, func(tx pgx.Tx) {
					if err := records.PutPullRequest(ctx, tx, pr); err != nil {
						t.Fatal(err)
					}
				})
				row := record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: reviewer, StepTask: task, StepPlace: 4,
					HandoffCommit: head, HandoffRecord: "joined-technical-review", HandoffVersion: 1,
					HandoffSession: "ses_reviewer", CompletedAt: fixedNow.Add(time.Second)}
				if tc.approved {
					row.Decision = &record.ReviewDecision{State: "approved", Head: head, Person: true}
					row.ReviewedHead = head
				}
				spSeedPhase(t, pool, row)
			}
			seedEntryRun(t, pool, key, claim.RoleTester, record.RunEntry{Entry: 3, Task: "Run the existing checks."}, fixedNow)
			if tc.technical {
				seedOpenStepObligation(t, pool, entryRun(t, pool, key, claim.RoleTester), testerSubject, testerEpisode)
			}
			inTx(t, pool, func(tx pgx.Tx) {
				startStepRun(t, tx, records, key, 1, task, record.TaskPlace{Kind: record.PlaceStep, Position: 4},
					reviewer, record.RunEntry{Entry: 4, Task: "Review the current joined work."}, fixedNow)
				live := record.SuperviseRequest{Op: "start", Tree: key, Role: claim.RoleTester, Generation: 1,
					Phase: phase.Testing, PlanTask: task, Entry: 3, Task: "Run the existing checks."}
				if tc.technical {
					live.OwedEffect, live.ObligationGeneration = testerEpisode, 1
					live.Obligation = &record.ObligationRef{Kind: "step", Subject: testerSubject, Episode: testerEpisode}
				}
				if err := workflow.StartOrOwe(ctx, tx, records, key, live, fixedNow); err != nil {
					t.Fatal(err)
				}
			})
			run := entryRun(t, pool, key, claim.RoleReviewer)
			if run.Ref.Position() != 4 || run.Role != claim.RoleReviewer || run.Claim != reviewer || run.Mark != record.RunOpen {
				t.Fatalf("seeded reviewer run = %+v; want the open later member at step 4", run)
			}
			if tc.technical && !run.PullRequest.Names("acme/widgets", 42) {
				t.Fatalf("the joined review run named %+v; want its own pull request acme/widgets#42", run.PullRequest)
			}
			seedOpenStepObligation(t, pool, run, subject, episode)
			if tc.reported {
				inTx(t, pool, func(tx pgx.Tx) {
					if err := records.ReportJoinedStep(ctx, tx, key, 1, task, 4, 0); err != nil {
						t.Fatal(err)
					}
				})
			}
			current := issue(t, pool, key)
			wantRunning := 2
			if tc.reported {
				wantRunning = 1
			}
			before := convergeStarts(t, pool, key)
			if current.Phase != phase.Testing || len(current.Running) != wantRunning ||
				len(before) != 1 || before[0].role != claim.RoleTester || before[0].entry != 3 {
				t.Fatalf("joined fixture phase %s, running %+v, starts %+v; want %d running and only tester queued on entry 3", current.Phase, current.Running, before, wantRunning)
			}
			if !tc.reported && !slices.ContainsFunc(current.Running, func(step record.RunningStep) bool {
				return step.Role == claim.RoleReviewer && step.Place.Position == 3 && step.At.Position == 4
			}) {
				t.Fatalf("reviewer did not stand at member step 4 of tester's group: %+v", current.Running)
			}

			engine := twoStepsEngine()
			admission := New(records, engine, 1, testProject, nil)
			sweepCtx := sweepPlanRead(t, pool, admission, []string{key}, "")
			applyRepairPass(t, sweepCtx, pool, "joined-entry-owe", engine, admission)
			if tc.technical {
				var given, served int64
				if err := pool.QueryRow(ctx, `select given_entry, served_entry from claims where token = $1`, reviewer).Scan(&given, &served); err != nil {
					t.Fatal(err)
				}
				if given != 4 || served != 4 {
					t.Fatalf("the technical review counters changed to %d/%d; want 4/4", given, served)
				}
			}
			starts := convergeStarts(t, pool, key)
			if tc.technical {
				if !slices.Equal(starts, before) {
					t.Fatalf("the pass changed the joined starts for a reviewer whose completion stands on its run: before %+v, after %+v", before, starts)
				}
				var leadUnchanged, nothingTaken, reviewOwed, testerOwed bool
				if err := pool.QueryRow(ctx, `select position = 3 and running_kind = 'step',
						coalesce(cardinality(join_reported), 0) = 0,
						exists(select 1 from core_live_obligations where core = 'workflow' and project = $2
							and issue = $1 and subject = $3 and episode = $4),
						exists(select 1 from core_live_obligations where core = 'workflow' and project = $2
							and issue = $1 and subject = $5 and episode = $6)
					from retained_tasks where issue = $1 and generation = 1 and task = 'default'`,
					key, testProject, subject, int64(episode), testerSubject, int64(testerEpisode)).
					Scan(&leadUnchanged, &nothingTaken, &reviewOwed, &testerOwed); err != nil {
					t.Fatal(err)
				}
				if !leadUnchanged || !nothingTaken || !reviewOwed || !testerOwed {
					t.Fatalf("technical member: tester still leads %t, no report taken %t, review debt live %t, tester debt live %t; want all four",
						leadUnchanged, nothingTaken, reviewOwed, testerOwed)
				}
				if told := gateNotices(t, pool, key, "review-stuck"); len(told) != 0 {
					t.Fatalf("the pass told the architect of the member's round: %+v", told)
				}
				if got := issue(t, pool, key); got.Phase != phase.Testing || len(got.Running) != 2 {
					t.Fatalf("the pass changed the group: phase %s, running %+v", got.Phase, got.Running)
				}
				applyRepairPass(t, sweepCtx, pool, "joined-entry-owe-again", engine, admission)
				if again := convergeStarts(t, pool, key); !slices.Equal(again, before) {
					t.Fatalf("another pass changed the joined starts: before %+v, after %+v", before, again)
				}
				return
			}
			if tc.reported {
				if !slices.Equal(starts, before) {
					t.Fatalf("reported joined member changed the starts: before %+v, after %+v", before, starts)
				}
				return
			}
			if len(starts) != 2 || starts[0] != before[0] {
				t.Fatalf("the joined starts = %+v; want the original tester %+v and one start of the missing reviewer", starts, before[0])
			}
			var start record.SuperviseRequest
			if err := pool.QueryRow(ctx, `select payload from outbox where id = $1`, starts[1].id).Scan(&start); err != nil {
				t.Fatal(err)
			}
			token, err := start.ClaimOf("legion", key)
			if err != nil || token != reviewer || token == tester || start.Entry != 4 || start.PlanTask != task ||
				start.Phase != phase.Testing || start.Role != claim.RoleReviewer || start.OwedEffect != episode ||
				start.ObligationGeneration != 1 || start.Obligation == nil || *start.Obligation != (record.ObligationRef{Kind: "step", Subject: subject, Episode: episode}) ||
				!start.ResendEntry || !strings.Contains(start.Task, "Review the current joined work.") {
				t.Fatalf("the pass queued %+v for %s (%v); want the exact reviewer obligation %s", start, token, err, subject)
			}
		})
	}
}
