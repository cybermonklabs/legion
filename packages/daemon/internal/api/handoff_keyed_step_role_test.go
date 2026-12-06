package api

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A keyed agent works every step of its key in one claim, whatever the step's role: here the key's
// agent, named tester, works task a's tester step and task b's reviewer step, and its claim is the
// tester's. With task a at its implementer's step and task b at its reviewer's, that claim runs the
// reviewer's step, so its completion is of that step's role (completionPosition.stepRole): it is
// judged by the reviewer's rules — no verdict, which the tester's rule would require — on task b's
// reviewing, and the fact carries the reviewer's role, task b and its entry 2. The claim first took
// the tester's entry 4, then took and retired the reviewer's entry 2 through the live machine.
// After retirement it still owes the reviewing phase, and its completion must use entry 2, not 4.
//
// The fault it catches is the completion judged as the role the claim was made for (its control:
// stepRole's `if p.agentRole != "" {` read as `if false {`, under which the reviewer's completion
// with no verdict is refused 400 TESTER_VERDICT_REQUIRED, and with one, 409
// HANDOFF_NOT_CURRENT_PHASE).
//
// Reading the claim's own ServedEntry after retirement instead refuses this completion with 409
// HANDOFF_STALE_ENTRY: "this completion is of entry 4 of phase reviewing of LEGION-212, and the
// reviewer's phases row is on entry 2". The owed route wrongly answers owes=false and no work.
func TestAKeyedClaimCompletesTheStepOfItsOtherRoleAsThatRole(t *testing.T) {
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const key = "LEGION-212"
	seedIssueAt(t, h, key, phase.Implementing)
	ctx, records := context.Background(), record.NewStore()
	v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: "owner", GivenAt: time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)}
	tasks := []record.PlanTask{
		{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Task a.", State: record.TaskWaiting},
		{Issue: key, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Task b.", State: record.TaskWaiting},
	}
	steps := []record.PlanStep{
		{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
		{Issue: key, Generation: 1, Task: "a", Position: 2, Role: "tester", Type: "testing", AgentKey: "k", Agent: "tester"},
		{Issue: key, Generation: 1, Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
		{Issue: key, Generation: 1, Task: "b", Position: 2, Role: "reviewer", Type: "review", AgentKey: "k", Agent: "tester"},
	}
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		for _, at := range []struct {
			task  string
			place int
		}{{"a", 1}, {"b", 2}} {
			if err := records.MoveTask(ctx, tx, key, 1, at.task, record.TaskPlace{Kind: record.PlaceStep, Position: at.place}, record.TaskRunning); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}

	keyed := newLiveClaim(t, h, key, claim.RoleTester)
	takeTask(t, h, keyed.token, "outbox:tester-entry-4", "test task a", 4, 1)
	machine := machineOf(t, keyed)
	if err := machine.Handle(ctx, supervise.StreamTurnEnd{Claim: keyed.token}); err != nil {
		t.Fatalf("retire the tester's entry 4: %v", err)
	}
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: keyed.token,
			StepTask: "b", StepPlace: 2, Entry: 2, EntryTask: "Review task b."})
	}); err != nil {
		t.Fatalf("seed the reviewer's entry 2: %v", err)
	}
	for _, event := range []supervise.Event{
		supervise.RequestDeliver{Claim: keyed.token, ID: "outbox:reviewer-entry-2", Task: "Review task b.",
			Phase: phase.Reviewing, Generation: 1, Entry: 2, Role: claim.RoleReviewer, PlanTask: "b"},
		supervise.StreamTurnStart{Claim: keyed.token, DeliveryID: "outbox:reviewer-entry-2"},
		supervise.StreamTurnEnd{Claim: keyed.token},
	} {
		if err := machine.Handle(ctx, event); err != nil {
			t.Fatalf("handle the reviewer's %T: %v", event, err)
		}
	}
	// Both the in-memory machine and a restarted reader have no pending delivery to hide a
	// role-blind retired fallback behind.
	for _, c := range []supervise.Claim{machine.Claim(), h.stored(keyed.token)} {
		if c.Pending != nil || c.ServedEntry != 4 || c.RoleEntries[claim.RoleReviewer] != (supervise.RoleEntry{Given: 2, Served: 2}) {
			t.Fatalf("after the reviewer task retired the claim holds %+v, own served entry %d, reviewer %+v; want no task, own 4, reviewer given 2 served 2",
				c.Pending, c.ServedEntry, c.RoleEntries[claim.RoleReviewer])
		}
	}
	keyed.owes(t, "the reviewing phase of "+key)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: keyed.grant(t), Summary: "reviewed",
		HandoffID: keyed.writeHandoff("review", 1), HandoffVersion: 1}))
	applied := facts.recorded()
	fact, ok := applied[len(applied)-1].(intake.HandoffComplete)
	if !ok || fact.Role != claim.RoleReviewer || fact.Task != "b" || fact.Entry != 2 {
		t.Fatalf("the keyed claim's completion applied %#v, want the reviewer's completion of task b at entry 2", applied[len(applied)-1])
	}
}

// This database-free control exercises the same entry fence and owed decision as the routes, on
// the run the completion route reads (completionPosition.run), so a fault in that read fails it.
// It also holds the idle reminder and daemon backstop's serving reader to that role-local rule.
func TestARetiredKeyedClaimsCompletionAndOwedReadTheStepEntry(t *testing.T) {
	const key = "LEGION-212"
	token, err := claim.NewToken(testProject, key, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	at := record.TaskPlace{Kind: record.PlaceStep, Position: 2}
	issue := record.Issue{Key: key, Generation: 1, Phase: phase.Reviewing,
		Running: []record.RunningStep{{Task: "b", Place: at, Role: claim.RoleReviewer, Phase: phase.Reviewing, Agent: "tester", RunsAsAgent: "tester"}}}
	c := supervise.Claim{Token: token, Role: claim.RoleTester, ServingGeneration: 1, GivenEntry: 4, ServedEntry: 4,
		RoleEntries: supervise.RoleEntries{claim.RoleReviewer: {Given: 2, Served: 2}}}
	position := completionPosition{issue: &issue, agentRole: claim.RoleReviewer, stepClaim: token, task: "b", at: at,
		steps: []record.PlanStep{{Task: "b", Position: 2, Role: "reviewer", Type: "review", Agent: "tester"}},
		rows:  []record.PhaseRow{{Issue: key, Role: claim.RoleReviewer, Claim: token, StepTask: "b", StepPlace: 2, Entry: 2}}}
	role := position.stepRole(c.Role)
	serving, entry, _ := claimServes(c, issue, role)
	if serving != 1 || entry != 2 {
		t.Errorf("the completion serves run %d entry %d, want run 1 entry 2", serving, entry)
	}
	run, err := position.run(role, entry)
	if err != nil {
		t.Fatal(err)
	}
	if refusal := intake.EntryFence(issue, role, entry, run.row, run.otherStepsEntry, "", nil, c.Pending); refusal != nil {
		t.Errorf("completion refused %d %s: %s", refusal.Status, refusal.Code, refusal.Message)
	}
	if owed := owedBy(c, position, ""); !owed.Owes || owed.Work != "the reviewing phase of "+key {
		t.Errorf("owed answer = %+v, want owes=true and the reviewing phase of %s", owed, key)
	}
	for _, tc := range []struct {
		role  claim.Role
		entry int64
	}{{claim.RoleTester, 4}, {claim.RoleReviewer, 2}} {
		idle := pods.IdleClaim{Role: tc.role}
		idle.ReadServing(c, 1, phase.Reviewing)
		if idle.ServingGeneration != 1 || idle.ServingEntry != tc.entry {
			t.Errorf("the %s's idle/backstop read serves run %d entry %d, want run 1 entry %d",
				tc.role, idle.ServingGeneration, idle.ServingEntry, tc.entry)
		}
	}
}
