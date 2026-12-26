package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestArchitectResumesAStandingLegacyBootstrapAfterItsExactTaskEnds(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.TaskClaim = st.HasTaskClaim
	const bootstrap = "bootstrap"
	r.sup.deps.StepStands = func(_ context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
		return c.Issue == custodyTestIssue && d.Phase == phase.Admitted && d.Generation == 1 && d.PlanTask == bootstrap, nil
	}
	owner, err := claim.NewToken(r.project, custodyTestIssue, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	lifetime, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	architect := supervise.Claim{Token: owner, Project: r.project, Issue: custodyTestIssue, Tree: custodyTestIssue,
		TreeEpoch: lifetime.Epoch, Role: claim.RoleArchitect, State: supervise.StateQueued}
	machine, _, err := createPinnedForTest(t, r.sup, ctx, architect)
	if err != nil {
		t.Fatal(err)
	}
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: owner}); err != nil {
		t.Fatal(err)
	}
	r.sayReady(owner, machine)
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	client := &taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6}
	w := &workflowRuntime{bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun,
			Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Agent: "owner"}, Current: true}}}
	slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "build", custodyTestAttempt)
	if err != nil || !found || launch.Claim != owner || launch.Session == "" || launch.ProcessGeneration == 0 || launch.ProcessLocator == nil {
		t.Fatalf("the original architect's exact task was not delivered: %+v, found %t, %v", launch, found, err)
	}
	snapshot.Attempts[0].Report = &report.Receipt{ID: "the-architects-implementation-receipt", Issue: custodyTestIssue,
		Run: launch.Attempt, Launch: launch.Launch, Session: launch.Session, Status: report.Accepted}
	if err := w.settleTaskDeliveries(ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	if p := machine.View().Claim.Pending; p != nil {
		t.Fatalf("the exact task's delivery remained queued after its receipt: %+v", p)
	}
	r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	if err := machine.StopTaskProcess(ctx, launch.ProcessGeneration); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskProcessExit(ctx, launch); err != nil {
		t.Fatal(err)
	}

	start := supervise.StartWork{Phase: phase.Admitted, Generation: 2, PlanTask: bootstrap}
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: owner, Start: start}); !errors.Is(err, supervise.ErrStartLeft) {
		t.Fatalf("start a superseded phase = %v, want refusal before launch", err)
	}
	if c := machine.View().Claim; c.Generation != launch.ProcessGeneration || c.State != supervise.StateQueued ||
		c.ProcessEndedAt().IsZero() || c.ProcessEnded.Incarnation != launch.ProcessLocator.Incarnation {
		t.Fatalf("a superseded bootstrap did not leave the exact architect process ended and queued: %+v", c)
	}
	start.Generation = 1
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: owner, Start: start}); err != nil {
		t.Fatalf("start the standing legacy bootstrap: %v", err)
	}
	if c := machine.View().Claim; c.Generation == launch.ProcessGeneration || c.Locator == nil || c.State != supervise.StateLaunching {
		t.Fatalf("the standing legacy bootstrap left the architect at generation %d, state %s, locator %+v", c.Generation, c.State, c.Locator)
	}
}

func TestFencedImportedReviewerEndsBeforeFreshCompatibleCheckout(t *testing.T) {
	t.Parallel()
	checkFencedImportedReviewerReplacement(t, false, 0)
}

func TestFencedImportedReviewerDoesNotReuseANewerLegacyCheckout(t *testing.T) {
	t.Parallel()
	checkFencedImportedReviewerReplacement(t, true, 0)
}

func TestRetainedReviewerRecoversAfterLaterDeaths(t *testing.T) {
	for _, deaths := range []int{1, 2} {
		t.Run(fmt.Sprintf("%d_deaths", deaths), func(t *testing.T) {
			checkFencedImportedReviewerReplacement(t, false, deaths)
		})
	}
}

func TestImportedReviewerStaysFencedUntilACompatibleLaunch(t *testing.T) {
	imported := dispatch.WorkflowLaunch{Number: 1, Session: "old-review", Retired: true, EndResult: report.CheckoutMismatch}
	unregistered := dispatch.WorkflowLaunch{Number: 2}
	failedBeforeRegistration := dispatch.WorkflowLaunch{Number: 2, Retired: true, EndResult: report.CheckoutMismatch}
	compatible := dispatch.WorkflowLaunch{Number: 3, Session: "compatible-review", Retired: true}
	for _, tc := range []struct {
		name     string
		next     uint64
		retired  uint64
		launches []dispatch.WorkflowLaunch
		want     uint64
	}{
		{"first replacement", 2, 0, []dispatch.WorkflowLaunch{imported}, 1},
		{"retry before registration", 3, 0, []dispatch.WorkflowLaunch{imported, failedBeforeRegistration}, 1},
		{"retired since the snapshot", 3, 2, []dispatch.WorkflowLaunch{imported, unregistered}, 1},
		{"still active", 3, 0, []dispatch.WorkflowLaunch{imported, unregistered}, 0},
		{"after the compatible process", 4, 0, []dispatch.WorkflowLaunch{imported, failedBeforeRegistration, compatible}, 0},
		{"without the immediate predecessor", 3, 0, []dispatch.WorkflowLaunch{imported}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := fencedImportedPredecessor(tc.next, tc.retired, tc.launches); got != tc.want {
				t.Fatalf("imported predecessor of launch %d = %d, want %d", tc.next, got, tc.want)
			}
		})
	}
}

func checkFencedImportedReviewerReplacement(t *testing.T, startNewer bool, deaths int) {
	t.Helper()
	const headA = "a4ba76b44b4d357cb77483639d9f411355408968"
	const headB = "b4ba76b44b4d357cb77483639d9f411355408968"
	const producer = "e790adc4-ccae-4197-b13a-db7fe138f269"
	const importID = "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab"
	const issue = custodyTestIssue
	const reviewID, reviewKey = "review", "default/review"
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.Specs = retainedReviewSpecs{}
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	clock := &heldClock{}
	r.rt.Now, r.sup.deps.Clock = clock.Now, clock
	worker, err := claim.NewToken(r.project, issue, claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	lifetime, err := st.OpenTreeLifecycle(ctx, r.project, issue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	held := supervise.Claim{Token: worker, Project: r.project, Issue: issue, Tree: issue, TreeEpoch: lifetime.Epoch, Role: claim.RoleReviewer, State: supervise.StateQueued}
	m, _, err := createPinnedForTest(t, r.sup, ctx, held)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Handle(withTaskLaunch(ctx, taskLaunchSpec{Placement: report.Placement{Revision: headB}}), supervise.RequestSpawn{Claim: worker}); err != nil {
		t.Fatal(err)
	}
	r.sayReady(worker, m)
	old := m.Claim()
	if old.Locator == nil || old.Session == "" || old.Generation == 0 {
		t.Fatalf("fixture has no exact live reviewer process: %+v", old)
	}

	take, err := st.ReserveTaskTake(ctx, issue, reviewKey, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	earlier := now.Add(-time.Second)
	produced := store.LegacyTaskRun{Generation: 1, Task: "change", Place: 1, Kind: "step", Starts: 1,
		Role: "implementer", State: "ended", StartedAt: &earlier, EndCommit: headA}
	produced.Record.ID, produced.Record.Session, produced.Record.Result = producer, "implementation-session", "passed"
	review := store.LegacyTaskRun{Generation: 1, Task: "change", Place: 2, Kind: "step", Starts: 1, Entry: 4,
		Role: "reviewer", State: "open", Claim: string(worker), StartedAt: &now, StartCommit: headA}
	review.Record.ID = custodyTestAttempt
	locator, err := json.Marshal(old.Locator)
	if err != nil {
		t.Fatal(err)
	}
	source := legacyTaskWorkflow{LegacyTaskSource: store.LegacyTaskSource{
		Runs: []store.LegacyTaskRun{produced, review},
		Claims: []store.LegacyTaskClaim{{Token: string(worker), Session: old.Session, Generation: old.Generation,
			Role: "reviewer", State: string(old.State), ServingGeneration: review.Generation, ServedEntry: review.Entry,
			ReviewLaunchGeneration: old.Generation, ReviewLaunchHead: headB, Locator: new(json.RawMessage(locator))}},
	}}
	stage := store.TaskWorkflowImportStage{ID: importID, Generation: 1,
		Tasks: json.RawMessage(`[{"id":"implementation","role":"implementer","type":"implementation","generation":1,"legacy_task":"change","legacy_place":1},
			{"id":"review","role":"reviewer","type":"review","generation":1,"legacy_task":"change","legacy_place":2,"attests":["implementation"]}]`)}
	stage.Legacy, err = json.Marshal(source)
	if err != nil {
		t.Fatal(err)
	}
	input, err := convertTaskWorkflow(issue, stage, take.TeamRun, source, nil)
	if err != nil {
		t.Fatal(err)
	}
	attempt := findImportAttempt(input.Attempts, custodyTestAttempt)
	if attempt == nil || len(attempt.Launches) != 1 || !attempt.Launches[0].Retired ||
		importedLaunchResult(t, attempt.Launches[0]) != report.CheckoutMismatch {
		t.Fatalf("conversion did not produce a teardown-only launch: %+v", attempt)
	}
	fenced := attempt.Launches[0]
	stage.Payload, err = json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, payload)
		values ($1, 'LEGION', $2::uuid, 1, $3::jsonb, $4::jsonb, $5::jsonb)`, issue, importID, stage.Tasks, stage.Legacy, stage.Payload); err != nil {
		t.Fatal(err)
	}
	if err := store.CompleteTaskWorkflowImport(ctx, st.Pool(), issue, importID, nil, source.processes(issue, input)); err != nil {
		t.Fatal(err)
	}
	saved, found, err := st.LatestTaskLaunch(ctx, issue, reviewKey, custodyTestAttempt)
	if err != nil || !found || saved.Task != reviewKey || saved.BindingID != fenced.BindingID ||
		saved.ProcessGeneration != old.Generation || saved.Session != "" || saved.ProcessLocator == nil ||
		saved.ProcessLocator.Incarnation != old.Locator.Incarnation {
		t.Fatalf("import did not keep the exact teardown-only locator under task key %s: %+v, %t, %v", reviewKey, saved, found, err)
	}
	if _, found, err := st.LatestTaskLaunch(ctx, issue, reviewID, custodyTestAttempt); err != nil || found {
		t.Fatalf("the plan task ID unexpectedly selected a custody row: found %t, %v", found, err)
	}
	if held, err := store.TaskDeliveryHeld(ctx, st.Pool(), saved.TaskLaunch, saved.TaskLaunchProof, worker, old.Generation, old.Session); err != nil || held {
		t.Fatalf("the incompatible reviewer still has local delivery custody: %t, %v", held, err)
	}

	client := &fencedCheckoutClient{oldNumber: fenced.Number, revision: headA, store: st, task: reviewKey}
	w := workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project,
		outbox: &outbox{supervisor: r.sup}}
	reviewer := dispatch.WorkflowAttempt{ID: attempt.ID, Task: reviewID, TaskKey: reviewKey, TeamRun: take.TeamRun, Current: true,
		Definition: dispatch.WorkflowTask{ID: reviewID, Role: "reviewer"}, Inputs: attempt.Inputs, Launches: []dispatch.WorkflowLaunch{fenced.WorkflowLaunch}}
	snapshot := dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION", Open: true, Repository: new("acme/widgets"),
		Attempts: []dispatch.WorkflowAttempt{{ID: producer, Report: &report.Receipt{Facts: report.Facts{Commit: headA}}}, reviewer}}
	slot := dispatch.WorkflowTaskSlot{ID: reviewID, Key: reviewKey, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}

	r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Alive})
	if err := w.runSelectedTask(ctx, client, snapshot, slot, reviewer); err == nil || len(r.rt.CallsOf("Spawn")) != 1 || client.confirms != 0 {
		t.Fatalf("a replacement was tried before proof that the original process ended: %v", err)
	}
	r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	if err := w.runSelectedTask(ctx, client, snapshot, slot, reviewer); err != nil || len(r.rt.CallsOf("Spawn")) != 1 || client.confirms != 0 {
		t.Fatalf("the turn that proved the original process ended started another process: %v", err)
	}
	ended, _, err := st.LatestTaskLaunch(ctx, issue, reviewKey, custodyTestAttempt)
	if err != nil || ended.EndedAt == nil || ended.Launch != fenced.Number {
		t.Fatalf("the original launch was not durably ended: %+v, %v", ended, err)
	}
	preceding := old
	spawnCount := 1
	if startNewer {
		if err := m.EndIncompatibleTaskSession(ctx, m.Claim(), claim.RoleReviewer, "fixture: start a newer legacy process"); err != nil {
			t.Fatal(err)
		}
		if err := m.StartTaskProcess(withTaskLaunch(ctx, taskLaunchSpec{Placement: report.Placement{Revision: headB}}), nil); err != nil {
			t.Fatal(err)
		}
		const newerSession = "ses-newer-legacy-reviewer"
		generation := m.Claim().Generation
		if err := m.Handle(ctx, supervise.RequestRegister{Claim: worker, Generation: generation, Session: newerSession,
			SessionFile: "/sessions/newer-review.jsonl", PluginContract: r.sup.deps.PluginContract}); err != nil {
			t.Fatal(err)
		}
		if err := m.Handle(ctx, supervise.RequestReady{Claim: worker, Generation: generation, Session: newerSession}); err != nil {
			t.Fatal(err)
		}
		preceding = m.Claim()
		spawnCount++
		spawns := r.rt.CallsOf("Spawn")
		if len(spawns) != spawnCount || spawns[spawnCount-1].Spec.ReviewHead != headB || preceding.Locator == nil ||
			preceding.Session != newerSession || preceding.Generation <= old.Generation || preceding.State != supervise.StateReady {
			t.Fatalf("fixture did not produce a distinct newer Ready process at B: launches %+v, claim %+v", spawns, preceding)
		}
		r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Alive})
		err := w.runSelectedTask(ctx, client, snapshot, slot, reviewer)
		lastStop := r.rt.CallsOf("Stop")
		if err == nil || len(r.rt.CallsOf("Spawn")) != spawnCount || client.confirms != 1 || client.lastBinding.Session != "" ||
			len(lastStop) == 0 || lastStop[len(lastStop)-1].Locator.Incarnation != preceding.Locator.Incarnation ||
			!m.Claim().ProcessEndedAt().IsZero() {
			t.Fatalf("the newer B process was rebound or replaced without exact end proof: binding %+v, stops %+v, error %v",
				client.lastBinding, lastStop, err)
		}
		r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	}
	if err := w.runSelectedTask(ctx, client, snapshot, slot, reviewer); err != nil {
		t.Fatal(err)
	}
	spawns := r.rt.CallsOf("Spawn")
	fresh, _, err := st.LatestTaskLaunch(ctx, issue, reviewKey, custodyTestAttempt)
	if err != nil || len(spawns) != spawnCount+1 || spawns[spawnCount].Spec.ReviewHead != headA || spawns[spawnCount].Spec.ResumeSessionID != "" ||
		fresh.Launch != fenced.Number+1 || fresh.BindingID == fenced.BindingID || fresh.Session != "" ||
		fresh.ProcessGeneration <= preceding.Generation || m.Claim().Abandoned.Session != preceding.Session {
		t.Fatalf("the compatible replacement did not use a fresh session, exact A checkout and new binding: launches %+v, latest %+v, %v", spawns, fresh, err)
	}
	const freshSession = "ses-reviewer-compatible-checkout"
	client.freshSession = freshSession
	r.conns.Register(worker, fake.NewConn())
	if err := m.Handle(ctx, supervise.RequestRegister{Claim: worker, Generation: fresh.ProcessGeneration, Session: freshSession,
		SessionFile: "/sessions/fresh-review.jsonl", PluginContract: r.sup.deps.PluginContract}); err != nil {
		t.Fatal(err)
	}
	if err := m.Handle(ctx, supervise.RequestReady{Claim: worker, Generation: fresh.ProcessGeneration, Session: freshSession}); err != nil {
		t.Fatal(err)
	}
	if client.placement == nil || client.lastBinding.Session != "" {
		t.Fatalf("replacement was not confirmed with an unbound placement: %+v, %+v", client.placement, client.lastBinding)
	}
	reviewer.Launches = append(reviewer.Launches, dispatch.WorkflowLaunch{Number: fresh.Launch, Placement: client.placement})
	snapshot.Attempts[1] = reviewer
	if err := w.runSelectedTask(ctx, client, snapshot, slot, reviewer); err != nil {
		t.Fatal(err)
	}
	if owns, err := store.TaskDeliveryHeld(ctx, st.Pool(), fresh.TaskLaunch, fresh.TaskLaunchProof, worker, fresh.ProcessGeneration, freshSession); err != nil ||
		!owns || client.lastBinding.Session != freshSession || len(r.rt.CallsOf("Spawn")) != spawnCount+1 {
		t.Fatalf("the compatible fresh process did not obtain its exact report binding: owns %t, binding %+v, %v", owns, client.lastBinding, err)
	}
	if deaths == 0 {
		return
	}

	handle := func(event supervise.Event) {
		t.Helper()
		if err := m.Handle(ctx, event); err != nil {
			t.Fatalf("handle %T: %v", event, err)
		}
	}
	reconcile := func() store.SavedTaskLaunch {
		t.Helper()
		snapshot.Attempts[1] = reviewer
		if err := w.runSelectedTask(ctx, client, snapshot, slot, reviewer); err != nil {
			t.Fatal(err)
		}
		latest, found, err := st.LatestTaskLaunch(ctx, issue, reviewKey, custodyTestAttempt)
		if err != nil || !found {
			t.Fatalf("select the review's latest launch: found=%t err=%v", found, err)
		}
		return latest
	}

	active, found, err := st.LatestTaskLaunch(ctx, issue, reviewKey, custodyTestAttempt)
	if err != nil || !found || active.Session != freshSession || active.ProcessLocator == nil {
		t.Fatalf("the compatible reviewer did not acquire durable process custody: %+v found=%t err=%v", active, found, err)
	}
	if deaths == 2 {
		// Set up the native recovery process independently. The very same imported launch is restored before the second death.
		reviewer.Launches = reviewer.Launches[1:]
	}
	client.allowRecovery = true
	for death := 1; death <= deaths; death++ {
		m.Wait()
		pending := m.Claim().Pending
		if pending == nil || death == 1 && (pending.TaskLaunch == nil || *pending.TaskLaunch != active.TaskLaunch) ||
			death == 2 && (!pending.Relaunch() || pending.TaskLaunch != nil) {
			t.Fatalf("death %d needs that process's pending delivery, got %+v", death, pending)
		}
		handle(supervise.StreamTurnStart{Claim: worker, DeliveryID: pending.ID})
		clock.advance(time.Second)
		r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
		handle(supervise.RuntimeObservation{Observation: runtime.Observation{Kind: runtime.Gone, Locator: *active.ProcessLocator, At: clock.Now()}})
		ended := m.Claim()
		if ended.State != supervise.StateQueued || ended.ProcessEndedAt().IsZero() || ended.Session != freshSession ||
			death == 2 && (ended.Pending == nil || ended.Pending.ID != pending.ID) {
			t.Fatalf("death %d did not preserve the compatible session and its end: %+v", death, ended)
		}
		reviewer.Launches[len(reviewer.Launches)-1].Retired = true
		next := reconcile()
		resumes := r.rt.CallsOf("Resume")
		if next.Launch != active.Launch+1 || next.BindingID == active.BindingID || next.ProcessGeneration <= active.ProcessGeneration ||
			next.ProcessLocator == nil || len(resumes) != death || resumes[death-1].Spec.ResumeSessionID != freshSession ||
			len(r.rt.CallsOf("Spawn")) != spawnCount+1 {
			t.Fatalf("death %d did not resume the compatible reviewer: next=%+v resumes=%+v spawns=%d", death, next, resumes, len(r.rt.CallsOf("Spawn")))
		}
		if death == 2 && next.RecoveryNotice != pending.ID {
			t.Fatalf("second death started with recovery notice %q, want %q", next.RecoveryNotice, pending.ID)
		}
		r.conns.Register(worker, fake.NewConn())
		handle(supervise.RequestRegister{Claim: worker, Generation: next.ProcessGeneration, Session: freshSession,
			SessionFile: "/sessions/fresh-review.jsonl", PluginContract: r.sup.deps.PluginContract})
		handle(supervise.RequestReady{Claim: worker, Generation: next.ProcessGeneration, Session: freshSession})
		reviewer.Launches = append(reviewer.Launches, dispatch.WorkflowLaunch{Number: next.Launch, Placement: client.placement})
		if deaths == 2 && death == 1 {
			reviewer.Launches = append([]dispatch.WorkflowLaunch{fenced.WorkflowLaunch}, reviewer.Launches...)
		}
		active = next
	}
}

type retainedReviewSpecs struct{ custodyPlacementSpecs }

func (s retainedReviewSpecs) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	spec, err := s.custodyPlacementSpecs.SpawnSpec(ctx, c)
	if launch, found := taskLaunchFrom(ctx); err == nil && found && launch.Placement.Repository != "" {
		spec.Repository, err = ghrepo.Parse("retained reviewer repository", launch.Placement.Repository)
	}
	return spec, err
}

type fencedCheckoutClient struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	dispatch.RunReports
	oldNumber     uint64
	revision      string
	confirms      int
	lastBinding   report.Binding
	placement     *report.Placement
	freshSession  string
	store         *store.Store
	task          string
	retired       uint64
	allowRecovery bool
}

func (c *fencedCheckoutClient) RetireReportLaunch(ctx context.Context, issue, attempt string, launch uint64) (report.Retirement, error) {
	if launch == c.oldNumber {
		return report.Retirement{Result: report.CheckoutMismatch}, nil
	}
	key := claim.TaskLaunch{Issue: issue, Task: c.task, Attempt: attempt, Launch: launch}
	saved, err := c.store.ReadTaskLaunch(ctx, key, c.lastBinding.TeamRun)
	if !c.allowRecovery || err != nil || saved.EndedAt == nil || saved.ProcessLocator == nil || saved.ProcessGeneration == 0 {
		return report.Retirement{}, fmt.Errorf("retirement of launch %d has no exact process end: %+v, %v", launch, saved, err)
	}
	c.retired = launch
	return report.Retirement{}, nil
}

func (c *fencedCheckoutClient) ConfirmTaskLaunch(_ context.Context, issue, _ string, launch uint64, binding report.Binding) (report.Confirmation, error) {
	c.lastBinding = binding
	if launch != c.oldNumber+1 && (!c.allowRecovery || launch != c.retired+1) ||
		binding.Revision != c.revision || binding.Session != "" && binding.Session != c.freshSession {
		return report.Confirmation{}, fmt.Errorf("unexpected replacement binding: launch %d %+v", launch, binding)
	}
	c.confirms++
	c.placement = &report.Placement{Workspace: "issue", PlaceKey: issue, Repository: binding.Repository, Revision: c.revision}
	return report.Confirmation{Placement: c.placement}, nil
}
