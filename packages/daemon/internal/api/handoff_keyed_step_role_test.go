package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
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
// Ignoring the completing run's stored role instead judges this as the claim's tester role:
// without a verdict it is refused 400 TESTER_VERDICT_REQUIRED, and with one, 409
// HANDOFF_NOT_CURRENT_PHASE. Reading the claim's own ServedEntry after retirement instead
// refuses the reviewer completion with 409 HANDOFF_STALE_ENTRY, comparing tester entry 4 with
// the reviewer's run entry 2. The owed route would wrongly answer owes=false and no work.
func TestAKeyedClaimCompletesTheStepOfItsOtherRoleAsThatRole(t *testing.T) {
	h, facts, keyed := retiredKeyedReviewer(t)
	keyed.owes(t, "the reviewing phase of "+keyed.issue)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: keyed.grant(t), Summary: "reviewed",
		Report: keyed.report("review", 1)}))
	applied := facts.recorded()
	fact, ok := applied[len(applied)-1].(intake.HandoffComplete)
	if !ok || fact.Issue != keyed.issue || fact.Claim != keyed.token || fact.Role != claim.RoleReviewer || fact.Task != "b" || fact.Entry != 2 || fact.Verdict != "" {
		t.Fatalf("the keyed claim's completion applied %#v, want its reviewer's completion of task b at entry 2 without a verdict", applied[len(applied)-1])
	}
}

// retiredKeyedReviewer uses the handoff harness to record both tasks and their run entries, then
// retires the tester claim's tester and reviewer deliveries through its live machine.
func retiredKeyedReviewer(t *testing.T) (*harness, *factRecorder, liveClaim) {
	t.Helper()
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const key = "LEGION-212"
	seedIssueAt(t, h, key, phase.Implementing)
	keyed := newLiveClaim(t, h, key, claim.RoleTester)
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
		stored, err := records.Plan(ctx, tx, key, 1)
		if err != nil {
			return err
		}
		for _, at := range []struct {
			task  string
			place int
		}{{"a", 1}, {"b", 2}} {
			task, _ := stored.TaskOf(at.task)
			if err := records.MoveTask(ctx, tx, task.ID, record.TaskPlace{Kind: record.PlaceStep, Position: at.place}, record.TaskRunning); err != nil {
				return err
			}
		}
		for _, step := range []struct {
			task  string
			role  claim.Role
			entry int64
			text  string
		}{{"a", claim.RoleTester, 4, "Test task a."}, {"b", claim.RoleReviewer, 2, "Review task b."}} {
			task, _ := stored.TaskOf(step.task)
			run, err := records.StartRun(ctx, tx, task.ID, record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.RunStart{
				Claim: keyed.token, StartedAt: v.GivenAt, Entry: record.RunEntry{Entry: step.entry, Task: step.text},
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: workflow.StepID(key, 1, ref.Place(), ref.Starts()), Task: step.task, Step: 2,
						Kind: record.PlaceStep, Role: string(step.role), Agent: string(keyed.token), Generation: 1, StartedAt: &v.GivenAt}
				},
			})
			if err != nil {
				return err
			}
			if step.role == claim.RoleTester {
				if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
					return err
				}
			}
			if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: step.role, Claim: keyed.token,
				StepTask: step.task, StepPlace: 2}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}

	keyed.worksTask(t, supervise.RequestDeliver{ID: "outbox:tester-entry-4", Task: "Test task a.",
		Phase: phase.Testing, Generation: 1, Entry: 4, Role: claim.RoleTester, PlanTask: "a"})
	machine := keyed.worksTask(t, supervise.RequestDeliver{ID: "outbox:reviewer-entry-2", Task: "Review task b.",
		Phase: phase.Reviewing, Generation: 1, Entry: 2, Role: claim.RoleReviewer, PlanTask: "b"})
	if err := machine.Handle(ctx, supervise.StreamTurnEnd{Claim: keyed.token}); err != nil {
		t.Fatalf("retire the reviewer's entry 2: %v", err)
	}
	// Both the in-memory machine and a restarted reader have no pending delivery to hide a
	// role-blind retired fallback behind.
	for _, c := range []supervise.Claim{machine.Claim(), h.stored(keyed.token)} {
		if c.Pending != nil || c.ServedEntry != 4 || c.RoleEntries[claim.RoleReviewer] != (supervise.RoleEntry{Given: 2, Served: 2}) {
			t.Fatalf("after the reviewer task retired the claim holds %+v, own served entry %d, reviewer %+v; want no task, own 4, reviewer given 2 served 2",
				c.Pending, c.ServedEntry, c.RoleEntries[claim.RoleReviewer])
		}
	}
	return h, facts, keyed
}

// The route's stored completion snapshot supplies the entry the workflow core's entry rule reads,
// and the owed decision, after retirement. The idle reminder and daemon backstop keep the same
// role-local served entries.
func TestARetiredKeyedClaimsCompletionAndOwedReadTheStepEntry(t *testing.T) {
	h, _, keyed := retiredKeyedReviewer(t)
	c := h.stored(keyed.token)
	s := &server{pool: h.store.Pool(), records: record.NewStore(), project: testProject}
	position, err := s.handoffPosition(h.ctx, keyed.issue, c.Role, c.Token, nil, nil, true)
	if err != nil {
		t.Fatalf("read the retired keyed claim's completion position: %v", err)
	}
	if position.issue == nil || position.noStep || !position.ran || position.task != "b" || position.phase != phase.Reviewing || position.stepClaim != keyed.token {
		t.Fatalf("the retired keyed claim's position = %+v, want its reviewer run of task b in reviewing", position)
	}
	role := position.stepRole(c.Role)
	if role != claim.RoleReviewer {
		t.Fatalf("the stored run's completing role = %s, want reviewer", role)
	}
	run := position.roleEntry(role)
	generation, entry, _ := position.claimServes(c, role, run.Entry.Entry)
	if generation != 1 || entry != 2 {
		t.Errorf("the completion serves generation %d entry %d, want generation 1 entry 2", generation, entry)
	}
	if run.Ref.Issue() != keyed.issue || run.Ref.Generation() != 1 || run.Ref.Task().String() != "b" ||
		run.Ref.Kind() != record.PlaceStep || run.Ref.Position() != 2 || run.Ref.Starts() < 1 ||
		run.Claim != keyed.token || run.Role != claim.RoleReviewer || run.Entry.Entry != 2 {
		t.Fatalf("the reviewer's entry run = %+v, want its stored run of task b step 2 at entry 2 under %s", run, keyed.token)
	}
	// The completion names the reviewer's entry, level with its run's, which the workflow core's
	// entry rule takes; the claim's own served entry, the tester's 4, is not what it names.
	if entry != run.Entry.Entry || c.ServedEntry == run.Entry.Entry {
		t.Fatalf("the completion names entry %d against the run's %d, with the claim's own served entry %d; want the run's entry, not the claim's own",
			entry, run.Entry.Entry, c.ServedEntry)
	}
	if owed := owedBy(c, position, ""); !owed.Owes || owed.Work != "the reviewing phase of "+keyed.issue {
		t.Errorf("owed answer = %+v, want owes=true and the reviewing phase of %s", owed, keyed.issue)
	}
	for _, tc := range []struct {
		role  claim.Role
		entry int64
	}{{claim.RoleTester, 4}, {claim.RoleReviewer, 2}} {
		idle := pods.IdleClaim{Role: tc.role}
		idle.ReadServing(c, position.issue.Generation, position.phase)
		if idle.ServingGeneration != 1 || idle.ServingEntry != tc.entry {
			t.Errorf("the %s's idle/backstop read serves run %d entry %d, want run 1 entry %d",
				tc.role, idle.ServingGeneration, idle.ServingEntry, tc.entry)
		}
	}
	idle := pods.IdleClaim{Role: c.Role, WorkTask: run.Ref.Task().String(), WorkRole: run.Role}
	idle.ReadServing(c, position.issue.Generation, position.phase)
	if idle.ServingGeneration != 1 || idle.ServingEntry != 2 {
		t.Errorf("the tester claim's reviewer idle/backstop read serves generation %d entry %d, want generation 1 entry 2",
			idle.ServingGeneration, idle.ServingEntry)
	}
}

// ownerTestStep seeds LEGION-208 at testing on a plan whose task a tests on its owner's step
// (`implementer tester:owner`), as the start of that step leaves it (recordtest.SeedAt): step 2's
// open run on the issue's own architect claim (record.OwnerClaim), whose start kept the step's
// role, the tester (record.HoldsOwnerSlot). It answers the harness, the recorder of the facts the
// route applied, the owner's live claim and that run as the owner-step notice names it
// (record.StepRef.Notice).
func ownerTestStep(t *testing.T) (*harness, *factRecorder, liveClaim, record.NoticeStep) {
	t.Helper()
	const key = "LEGION-208"
	h, _, facts := newEntryHarness(t)
	if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenBy: "owner"}
		task := record.PlanTask{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting}
		steps := []record.PlanStep{
			{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation},
			{Issue: key, Generation: 1, Task: "a", Position: 2, Role: "tester", Type: plan.TypeTesting, AgentKey: "owner"},
		}
		return record.NewStore().PutPlan(ctx, tx, v, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps))
	}); err != nil {
		t.Fatalf("seed the owner's test step of %s: %v", key, err)
	}
	seedIssueAt(t, h, key, phase.Testing)
	seedPullRequest(t, h, key, headSHA)
	owner := newLiveClaim(t, h, key, claim.RoleArchitect)
	var run record.Run
	if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var ran bool
		var err error
		run, ran, err = record.NewStore().RunOfClaim(ctx, tx, key, 1, owner.token)
		if err == nil && (!ran || run.Mark != record.RunOpen || run.Ref.Kind() != record.PlaceStep || run.Ref.Position() != 2 ||
			run.Kept.Role != string(claim.RoleTester) || !record.HoldsOwnerSlot(run)) {
			t.Fatalf("the owner's run of %s = %+v, found %t; want the open run of task a's step 2", key, run, ran)
		}
		return err
	}); err != nil {
		t.Fatalf("read the owner's run of %s: %v", key, err)
	}
	return h, facts, owner, run.Ref.Notice()
}

// The owner completes the step its plan keys to it by naming the run its owner-step notice named
// (ownerStep): the completion is judged by the role the run's start kept, the tester's, and its
// fact is of task a's run of the issue's generation on the owner's claim. The same call again is
// answered HANDOFF_ALREADY_RECORDED and applies nothing. Before it, a completion that names another
// start of the step is refused HANDOFF_NO_RUN, one of another generation HANDOFF_STALE_GENERATION,
// one that names no run HANDOFF_NO_RUN naming ownerStep, and the tester's own claim naming the
// owner's run HANDOFF_NOT_THE_STEPS_WORKER, each recording nothing and writing no handoff record.
// The owed route reads the run as the completion route does: the owner owes the testing phase
// while that run is open, and nothing once its completion ended it.
func TestTheOwnerCompletesItsStepByNamingItsRun(t *testing.T) {
	h, facts, owner, run := ownerTestStep(t)
	complete := func(by liveClaim, step *record.NoticeStep) *httptest.ResponseRecorder {
		return h.complete(HandoffCompleteRequest{GrantID: by.grant(t), Summary: "tests pass", Verdict: "pass", Commit: headSHA,
			Report: owner.report("test", 1), OwnerStep: step})
	}
	nothingRecorded := func(after string) {
		t.Helper()
		if got := recordedCompletions(t, h, claim.RoleArchitect) + recordedCompletions(t, h, claim.RoleTester); got != 0 {
			t.Fatalf("after %s %d completions are recorded, want none", after, got)
		}
		if written := h.handoffs.written; len(written) != 0 {
			t.Fatalf("after %s the daemon wrote the handoff records %+v, want none", after, written)
		}
		assertIssuePhase(t, h, phase.Testing)
	}

	owner.owes(t, "the testing phase of "+owner.issue)
	later := run
	later.Starts++
	if message := refused(t, complete(owner, &later), http.StatusConflict, "HANDOFF_NO_RUN"); !strings.Contains(message, ownerRunWords(run)) {
		t.Fatalf("the refusal of another start = %q, want it to name the run the owner works, %s", message, ownerRunWords(run))
	}
	nothingRecorded("a completion of another start")
	another := run
	another.Generation++
	refused(t, complete(owner, &another), http.StatusConflict, "HANDOFF_STALE_GENERATION")
	nothingRecorded("a completion of another generation")
	if message := refused(t, complete(owner, nil), http.StatusConflict, "HANDOFF_NO_RUN"); !strings.Contains(message, "ownerStep") {
		t.Fatalf("the refusal of a completion naming no run = %q, want it to say to name the run as ownerStep", message)
	}
	nothingRecorded("a completion naming no run")
	tester := newLiveClaim(t, h, owner.issue, claim.RoleTester)
	refused(t, complete(tester, &run), http.StatusConflict, "HANDOFF_NOT_THE_STEPS_WORKER")
	nothingRecorded("the tester's completion naming the owner's run")

	completion(t, complete(owner, &run))
	fact := lastCompletion(t, facts)
	if fact.Claim != owner.token || fact.Role != claim.RoleTester || fact.Task != "a" || fact.Generation != 1 || fact.Serving != 1 || fact.Verdict != "pass" {
		t.Fatalf("the owner's completion applied %+v, want the tester's pass of task a's run of generation 1 on %s", fact, owner.token)
	}
	owner.owesNothing(t)
	applied := len(facts.recorded())
	refused(t, complete(owner, &run), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
	if got := len(facts.recorded()); got != applied || recordedCompletions(t, h, claim.RoleArchitect) != 1 {
		t.Fatalf("the replay applied %d facts and left %d completions recorded, want none applied and the one recorded",
			got-applied, recordedCompletions(t, h, claim.RoleArchitect))
	}
}
