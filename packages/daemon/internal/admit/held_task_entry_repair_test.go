package admit

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// entryRepairTask is one task of putEntryRepairPlan: its id, the roles of its steps in order, where
// it stands and its state there. Each step's agent is named for its role and its task, and each
// task merges, so it has a retro, whose agent is that of its implementer's step.
type entryRepairTask struct {
	id    string
	roles []string
	place record.TaskPlace
	state record.TaskState
}

// putEntryRepairPlan writes key's plan at generation 1 of tasks, each written in its state at its
// place, and rows, the phases rows of key, and gives task b a branch of its own, which a start of
// its step names.
func putEntryRepairPlan(t *testing.T, pool *pgxpool.Pool, key string, tasks []entryRepairTask, rows []record.PhaseRow) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		project, err := claim.ProjectToken(testProject)
		if err != nil {
			t.Fatal(err)
		}
		architect, err := claim.NewToken(project, key, claim.RoleArchitect)
		if err != nil {
			t.Fatal(err)
		}
		v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: architect, GivenAt: fixedNow}
		var planTasks []record.PlanTask
		var steps []record.PlanStep
		for _, task := range tasks {
			planTasks = append(planTasks, record.PlanTask{Issue: key, Generation: 1, Task: task.id, PlanVersion: 1, BlockText: "Do " + task.id + ".",
				Merges: true, State: task.state, Place: task.place})
			for position, role := range task.roles {
				steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: task.id, Position: position + 1, Role: role,
					Type: plan.BuiltinRoles()[role].Type, Agent: claim.Agent(role + "-" + task.id)})
			}
		}
		if err := records.PutPlan(ctx, tx, v, planTasks, steps); err != nil {
			t.Fatalf("seed the plan of %s: %v", key, err)
		}
		if len(tasks) > 1 {
			if _, err := records.AssignTaskBranch(ctx, tx, key, 1, "b"); err != nil {
				t.Fatal(err)
			}
		}
		for _, row := range rows {
			row.Issue, row.EntryRaisedAt = key, fixedNow
			if err := records.PutPhase(ctx, tx, row); err != nil {
				t.Fatal(err)
			}
		}
	})
}

// The entry repair weighs and sends the worker of each step that takes work by that step's own
// phases row, whatever another task holds the issue in or runs beside it: with task a held at its
// reviewer's step, which holds the member from reviewing, beside task b's retro, b's implementer is
// sent the entry its retro's row names, at retro on b's copy, and the held reviewer nothing; with a
// held or stopped at its retro beside b's, a's retro row standing above b's at a later entry, b's
// implementer is sent b's row's entry, not a's; and the reviewer of a plan of one task is sent the
// entry of its one step's row.
//
// The faults it catches are a candidate gated on the issue's own phase (its control: phaseWorkersOf
// gating every open step on record.AtWork of the held member itself, under which b's implementer is
// sent nothing) and the entry of the role's latest row (its control: owedOf weighing and sending the
// entry of the role's latest phases row, whatever task it names, under which b's implementer is
// sent a's entry on b's copy).
func TestTheEntryRepairSendsEachStepTheEntryOfItsOwnRow(t *testing.T) {
	retro := record.TaskPlace{Kind: record.PlaceRetro}
	atStep := func(position int) record.TaskPlace {
		return record.TaskPlace{Kind: record.PlaceStep, Position: position}
	}
	for _, tc := range []struct {
		name  string
		key   string
		at    phase.Phase
		hold  *record.Hold
		slot  bool
		tasks []entryRepairTask
		rows  []record.PhaseRow
		// role is the role sent its entry, at the phase phase on task's copy; held is a role sent
		// nothing.
		role   claim.Role
		phase  phase.Phase
		task   string
		held   claim.Role
		branch string
	}{
		{name: "a held at its reviewer's step beside b's retro", key: "LEGION-761", at: phase.Held, hold: &record.Hold{From: phase.Reviewing}, slot: true,
			tasks: []entryRepairTask{
				{id: "a", roles: []string{"implementer", "reviewer"}, place: atStep(2), state: record.TaskHeld},
				{id: "b", roles: []string{"implementer"}, place: retro, state: record.TaskRunning}},
			rows: []record.PhaseRow{
				{Role: claim.RoleReviewer, StepTask: "a", StepPlace: 2, Entry: seededEntry},
				{Role: claim.RoleImplementer, StepTask: "b", StepPlace: 0, Entry: seededEntry}},
			role: claim.RoleImplementer, phase: phase.Retro, task: "b", held: claim.RoleReviewer, branch: "legion/LEGION-761.b"},
		{name: "a held at its retro beside b's, a's row above", key: "LEGION-762", at: phase.Retro,
			tasks: []entryRepairTask{
				{id: "a", roles: []string{"implementer"}, place: retro, state: record.TaskHeld},
				{id: "b", roles: []string{"implementer"}, place: retro, state: record.TaskRunning}},
			rows: []record.PhaseRow{
				{Role: claim.RoleImplementer, StepTask: "b", StepPlace: 0, Entry: seededEntry},
				{Role: claim.RoleImplementer, StepTask: "a", StepPlace: 0, Entry: seededEntry + 2}},
			role: claim.RoleImplementer, phase: phase.Retro, task: "b", branch: "legion/LEGION-762.b"},
		{name: "a stopped at its retro beside b's, a's row above", key: "LEGION-763", at: phase.Retro,
			tasks: []entryRepairTask{
				{id: "a", roles: []string{"implementer"}, place: retro, state: record.TaskStopped},
				{id: "b", roles: []string{"implementer"}, place: retro, state: record.TaskRunning}},
			rows: []record.PhaseRow{
				{Role: claim.RoleImplementer, StepTask: "b", StepPlace: 0, Entry: seededEntry},
				{Role: claim.RoleImplementer, StepTask: "a", StepPlace: 0, Entry: seededEntry + 2}},
			role: claim.RoleImplementer, phase: phase.Retro, task: "b", branch: "legion/LEGION-763.b"},
		{name: "a plan of one task at its reviewer's step", key: "LEGION-764", at: phase.Reviewing, slot: true,
			tasks: []entryRepairTask{{id: "a", roles: []string{"implementer", "reviewer"}, place: atStep(2), state: record.TaskRunning}},
			rows:  []record.PhaseRow{{Role: claim.RoleReviewer, StepTask: "a", StepPlace: 2, Entry: seededEntry}},
			role:  claim.RoleReviewer, phase: phase.Reviewing, task: "a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			const root = "LEGION-760"
			stands := tc.at
			if tc.hold != nil {
				stands = tc.hold.From
			}
			seedTreeAndMember(t, pool, root, tc.key, stands, 1, false)
			if tc.hold != nil {
				member := issue(t, pool, tc.key)
				member.Phase, member.Hold = phase.Held, tc.hold
				putIssue(t, pool, member)
			}
			if tc.slot {
				takeSlot(t, pool, tc.key)
			}
			putEntryRepairPlan(t, pool, tc.key, tc.tasks, tc.rows)

			tick(t, pool, quiet(t, 1), "converge-pass-1")
			starts := roleStarts(t, pool, tc.key, tc.role)
			if len(starts) != 1 || starts[0].Phase != tc.phase || starts[0].Entry != seededEntry || starts[0].PlanTask != tc.task ||
				tc.branch != "" && starts[0].Branch != tc.branch {
				t.Fatalf("the entry repair queued %+v for the %s, want one start of task %s's step at %s at entry %d", starts, tc.role, tc.task, tc.phase, seededEntry)
			}
			if tc.held != "" {
				if starts := roleStarts(t, pool, tc.key, tc.held); len(starts) != 0 {
					t.Fatalf("the entry repair queued %+v for the %s, whose step is held", starts, tc.held)
				}
			}
		})
	}
}

// The entry repair weighs the claim of b's retro against the entry of b's retro's own row, whatever
// row of another task stands above it: with task a held at its retro beside b's, a's retro row at a
// later entry than b's, the implementer's claim, which the daemon suspended, is sent b's entry where
// it was given less, and nothing where it was given b's entry already, though a's row names more.
//
// The fault it catches is a repair that weighs the claim against the entry of the role's latest
// row, whatever task it names (it sends the claim given b's entry that entry's work again).
func TestTheEntryRepairWeighsAClaimGivenItsStepsEntryByThatRow(t *testing.T) {
	retro := record.TaskPlace{Kind: record.PlaceRetro}
	for _, tc := range []struct {
		name  string
		key   string
		given int64
		sent  bool
	}{
		{name: "the claim was given less than b's entry", key: "LEGION-766", given: seededEntry - 1, sent: true},
		{name: "the claim was given b's entry", key: "LEGION-767", given: seededEntry},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			const root = "LEGION-765"
			seedTreeAndMember(t, pool, root, tc.key, phase.Retro, 1, false)
			putEntryRepairPlan(t, pool, tc.key, []entryRepairTask{
				{id: "a", roles: []string{"implementer"}, place: retro, state: record.TaskHeld},
				{id: "b", roles: []string{"implementer"}, place: retro, state: record.TaskRunning},
			}, []record.PhaseRow{
				{Role: claim.RoleImplementer, StepTask: "b", StepPlace: 0, Entry: seededEntry},
				{Role: claim.RoleImplementer, StepTask: "a", StepPlace: 0, Entry: seededEntry + 2},
			})
			token := putWorkerClaim(t, pool, root, tc.key, claim.RoleImplementer, 1, supervise.StateSuspended, supervise.SuspendedByDaemon)
			markGivenEntry(t, pool, token, tc.given)

			tick(t, pool, quiet(t, 1), "converge-pass-1")
			starts := roleStarts(t, pool, tc.key, claim.RoleImplementer)
			if !tc.sent {
				if len(starts) != 0 {
					t.Fatalf("the entry repair queued %+v for the implementer, whose claim was given entry %d, b's retro's", starts, tc.given)
				}
				return
			}
			if len(starts) != 1 || starts[0].Phase != phase.Retro || starts[0].Entry != seededEntry || starts[0].PlanTask != "b" {
				t.Fatalf("the entry repair queued %+v for the implementer, want one start of b's retro at entry %d", starts, seededEntry)
			}
		})
	}
}
