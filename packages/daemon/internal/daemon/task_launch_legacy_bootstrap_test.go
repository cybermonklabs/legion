package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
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
	const repository = "acme/widgets"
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
	r.rt.ScriptPodRepository(owner, repository)
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: owner}); err != nil {
		t.Fatal(err)
	}
	r.sayReady(owner, machine)
	releasedGeneration := machine.Claim().Generation
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	client := &taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
	if got := machine.Claim().WorkingRepository; got == nil || got.StringOrEmpty() != repository {
		t.Fatalf("the running architect's recorded repository = %v, want %q", got, repository)
	}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Repository: new(repository), Open: true,
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun,
			Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Agent: "owner", Repository: repository}, Current: true}}}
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

	before := machine.Claim()
	if before.State != supervise.StateQueued || before.ProjectReleaseStopped || before.Generation != launch.ProcessGeneration ||
		before.ProcessEndedAt().IsZero() || before.ProcessEnded.Incarnation != launch.ProcessLocator.Incarnation {
		t.Fatalf("the native launch did not leave its ended process queued: %+v", before)
	}
	starts := len(r.rt.CallsOf("Spawn")) + len(r.rt.CallsOf("Resume"))
	for _, generation := range []uint64{releasedGeneration, 0} {
		if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: owner, Start: supervise.StartWork{Generation: 1},
			ReleaseStart: &supervise.ReleaseStart{Generation: generation, Row: 123}}); err != nil {
			t.Fatalf("finish a delayed release restart for generation %d: %v", generation, err)
		}
		if after := machine.Claim(); after.Generation != before.Generation || after.LastStartRow != before.LastStartRow ||
			after.ProcessEnded != before.ProcessEnded || !after.ProcessEndedAt().Equal(before.ProcessEndedAt()) ||
			after.State != before.State || len(r.rt.CallsOf("Spawn"))+len(r.rt.CallsOf("Resume")) != starts {
			t.Fatalf("the delayed release restart for generation %d changed the ended native claim: before %+v, after %+v",
				generation, before, after)
		}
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

func TestTaskImportOrdersCustodyWithAReleasedArchitectStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		continuation bool
		delivery     bool
		retired      bool
		unrelated    bool
		settles      bool
		unproved     string
	}{
		{name: "first_import", delivery: true},
		{name: "continuation", continuation: true, delivery: true},
		{name: "non_native", retired: true},
		{name: "unrelated_open_run", unrelated: true},
		{name: "interrupted_release", unproved: "interrupted"},
		{name: "stage_settles_without_custody", settles: true},
		{name: "left_sandbox", unproved: "left"},
		{name: "left_sandbox_without_release_mark", unproved: "left_unmarked"},
		{name: "earlier_generation", unproved: "earlier"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			r := newIssueRig(t)
			r.sup.store, r.sup.deps.Store = st, st
			r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
			r.sup.deps.PendingTaskImport = func(ctx context.Context, c supervise.Claim) (bool, error) {
				return pendingArchitectTaskImport(ctx, st, c)
			}
			owner := stoppedByRelease(t, claim.RoleArchitect)
			owner.Token, owner.Issue, owner.Tree = mustClaimToken(t, custodyTestIssue, claim.RoleArchitect), custodyTestIssue, custodyTestIssue
			if tc.unproved == "earlier" {
				owner.Generation++
			}
			if tc.unproved == "left_unmarked" {
				owner.ProjectReleaseStopped = false
			}
			lifetime, err := st.OpenTreeLifecycle(ctx, r.project, owner.Tree, treelifecycle.AuthorityWorkflow)
			if err != nil {
				t.Fatal(err)
			}
			owner.TreeEpoch = lifetime.Epoch
			const deliveryID = "retained-build-delivery"
			var deliveries string
			if tc.delivery {
				queuedAt := time.Now()
				delivery := supervise.Delivery{ID: deliveryID, Task: "Build the fixture", Phase: phase.Implementing,
					Generation: 1, Entry: 7, Role: claim.RoleImplementer, PlanTask: "build",
					QueuedAt: queuedAt, DeliveredAt: queuedAt, ConfirmedAt: queuedAt}
				if _, err := st.PutClaimAndDelivery(ctx, owner, delivery); err != nil {
					t.Fatal(err)
				}
				deliveries = fmt.Sprintf(`, "deliveries":[{"id":%q,"claim_token":%q,"role":"implementer",
					"generation":1,"entry":7,"plan_task":"build"}]`, deliveryID, owner.Token)
			}
			machine, _, err := createPinnedForTest(t, r.sup, ctx, owner)
			if err != nil {
				t.Fatal(err)
			}
			if tc.delivery {
				if p := machine.Claim().Pending; p == nil || p.ID != deliveryID || p.TaskLaunch != nil {
					t.Fatalf("keep the exact positional delivery on the booted machine: %+v", p)
				}
			}
			const id = "2a706e82-b0d4-49e3-b7f6-a98c5a5d499d"
			const binding = "651c1741-84e5-4161-bdd2-e1b40c4835ef"
			const repository = "acme/widgets"
			team, err := store.ReserveImportedTaskTeam(ctx, st.Pool(), owner.Issue)
			if err != nil {
				t.Fatal(err)
			}
			legacy := fmt.Sprintf(`{
				"claims":[{"token":%q,"role":"architect","state":"queued","session":%q,"generation":%d}],
				"runs":[{"task":"build","kind":"step","run":"open","generation":1,"entry":7,
					"role":"implementer","claim":%q,"record":{"id":%q}}]%s
			}`, owner.Token, owner.Session, owner.Generation, owner.Token, custodyTestAttempt, deliveries)
			attempt := fmt.Sprintf(`{"id":%q,"task":"build","team_run":%q,"current":true,
				"launches":[{"number":%d,"session":%q,"agent_key":%q,"binding_id":%q,"retired":%t}]}`,
				custodyTestAttempt, team, owner.Generation, owner.Session, owner.Token, binding, tc.retired)
			attempts := fmt.Sprintf("[%s]", attempt)
			if tc.continuation {
				attempts = "[]"
			}
			payload := fmt.Sprintf(`{"import_id":%q,"plan":{"id":%q,"generation":1,
				"tasks":[{"id":"build","block_id":"build","role":"implementer","agent_key":"owner","repository":%q}]},
				"attempts":%s}`, id, id, repository, attempts)
			var sealed any = payload
			if tc.unrelated {
				worker := mustClaimToken(t, custodyTestIssue, claim.RoleImplementer)
				legacy = fmt.Sprintf(`{
					"claims":[{"token":%q,"role":"architect","state":"queued","session":%q,"generation":%d},
						{"token":%q,"role":"implementer","state":"working","session":"ses-implementer","generation":1}],
					"runs":[{"task":"build","kind":"step","run":"open","generation":1,"entry":7,
						"role":"implementer","claim":%q,"record":{"id":%q}}]
				}`, owner.Token, owner.Session, owner.Generation, worker, worker, custodyTestAttempt)
				sealed = nil
			}
			if _, err := st.Pool().Exec(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, payload)
				values ($1, 'LEGION', $2::uuid, 1, '[]', $3::jsonb, $4::jsonb)`, owner.Issue, id, legacy, sealed); err != nil {
				t.Fatal(err)
			}
			if tc.continuation {
				original := fmt.Sprintf(`{"import_id":%q,"plan_id":%q}`, id, id)
				if err := store.CompleteTaskWorkflowImport(ctx, st.Pool(), owner.Issue, id, json.RawMessage(original), nil); err != nil {
					t.Fatal(err)
				}
				next := fmt.Sprintf(`{"import_id":%q,"plan_id":%q,"generation":1,"start":1,"attempt":%s}`, id, id, attempt)
				if _, err := st.Pool().Exec(ctx, `insert into task_workflow_continuations (issue, run, legacy, request)
					values ($1, $2::uuid, $3::jsonb, $4::jsonb)`, owner.Issue, custodyTestAttempt, legacy, next); err != nil {
					t.Fatal(err)
				}
			}
			now := time.Now()
			recordRelease := func(started, finished, ended time.Time, outcome api.ReleaseOutcome) {
				t.Helper()
				release, _, err := st.StartProjectRelease(ctx, "LEGION", func() time.Time { return started }, time.Minute)
				if err != nil {
					t.Fatal(err)
				}
				if !finished.IsZero() {
					result, err := json.Marshal(api.ProjectReleaseResult{
						Sandboxes: []api.ReleasedSandbox{{Name: "old-issue-sandbox", Kind: runtime.ProjectSandboxIssue,
							Issue: owner.Issue, Outcome: outcome}},
						Claims: []api.ReleasedClaim{{Token: owner.Token, Issue: owner.Issue, Role: owner.Role,
							Session: owner.Session, Ended: api.ReleasedClaimEndOf(owner), BootStarts: owner.ProjectReleased()}},
					})
					if err != nil {
						t.Fatal(err)
					}
					if err := st.FinishProjectRelease(ctx, release.ID, result, finished); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := st.EndProjectReleasesAtBoot(ctx, r.project, ended); err != nil {
					t.Fatal(err)
				}
			}
			launchedAt := now.Add(-2 * time.Hour)
			finishedAt := now.Add(-55 * time.Minute)
			deleted := api.ReleaseDeletedClean
			switch tc.unproved {
			case "interrupted":
				finishedAt = time.Time{}
			case "left", "left_unmarked":
				deleted = api.ReleaseLeft
			case "earlier":
				launchedAt = now.Add(-45 * time.Minute)
			}
			if _, err := st.Pool().Exec(ctx, `insert into processed_events (source, event_id, processed_at) values ($1, $2, $3)`,
				terminalSource, launchEventID(owner.Token, owner.Generation), launchedAt); err != nil {
				t.Fatal(err)
			}
			recordRelease(now.Add(-time.Hour), finishedAt, now.Add(-50*time.Minute), deleted)
			var imports atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				path := "/api/v2/issues/" + owner.Issue + "/workflow/import"
				var receipt any = dispatch.TaskWorkflowImportReceipt{ID: id, Plan: id}
				if tc.continuation {
					path += "/continuation"
					receipt = dispatch.TaskContinuationReceipt{ID: id, Plan: id, Run: custodyTestAttempt}
				}
				if req.Method != http.MethodPut || req.URL.Path != path {
					http.NotFound(w, req)
					return
				}
				imports.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(receipt)
			}))
			t.Cleanup(server.Close)
			client := &releasedImportRosterClient{HTTPClient: dispatch.New(server.URL, api.DaemonAPIVersion(), nil),
				store: st, team: team, claim: owner.Token, session: owner.Session, generation: owner.Generation, oldBinding: binding}
			w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project,
				log: quietLogger(), outbox: &outbox{supervisor: r.sup}}
			w.overSupervisor.Store(r.sup)
			generation := owner.Generation
			if !owner.ProjectReleased() {
				generation = 0
			}
			start := supervise.RequestSpawn{Claim: owner.Token, ReleaseStart: &supervise.ReleaseStart{Generation: generation, Row: 12}}
			startErr := machine.Handle(ctx, start)
			if tc.retired || tc.unrelated {
				if startErr != nil {
					t.Fatal(startErr)
				}
			} else if !errors.Is(startErr, supervise.ErrLaunchWaits) {
				t.Errorf("the pending import must leave the bare restart owed: %v", startErr)
			}
			starts := func() int { return len(r.rt.CallsOf("Spawn")) + len(r.rt.CallsOf("Resume")) }
			if tc.retired || tc.unrelated {
				if got := machine.Claim(); starts() != 1 || got.Generation != owner.Generation+1 || got.Session != owner.Session {
					t.Fatalf("the release must resume the retained non-native architect once: starts %d, claim %+v", starts(), got)
				}
				return
			}
			if got := machine.Claim(); starts() != 0 || got.Generation != owner.Generation || got.LastStartRow != owner.LastStartRow ||
				got.ProjectReleased() != owner.ProjectReleased() || got.Session != owner.Session {
				t.Errorf("the bare restart advanced before pending task custody: starts %d, generation %d, start row %d, session %q",
					starts(), got.Generation, got.LastStartRow, got.Session)
			}
			if tc.settles {
				if err := store.CompleteTaskWorkflowImport(ctx, st.Pool(), owner.Issue, id, nil, nil); err != nil {
					t.Fatal(err)
				}
				if err := machine.Handle(ctx, start); err != nil {
					t.Fatal(err)
				}
				if got := machine.Claim(); starts() != 1 || got.Generation != owner.Generation+1 || got.Session != owner.Session {
					t.Fatalf("the same restart must resume the retained architect after the stage settled without custody: starts %d, claim %+v", starts(), got)
				}
				return
			}
			if tc.unproved != "" {
				r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
				if err := w.prepareTaskWorkflow(ctx, owner.Issue); err == nil || imports.Load() != 0 || len(r.rt.CallsOf("Probe")) != 0 {
					t.Fatalf("an unproved release must leave the exact old launch pending: import error %v, writes %d, probes %d",
						err, imports.Load(), len(r.rt.CallsOf("Probe")))
				}
				if old, found, err := st.LatestTaskLaunch(ctx, owner.Issue, "build", custodyTestAttempt); err != nil || found {
					t.Fatalf("unproved release wrote local native custody: %+v, found %t, %v", old, found, err)
				}
				if !owner.ProjectReleased() {
					return
				}
				recordRelease(now.Add(-30*time.Minute), now.Add(-time.Minute), now, api.ReleaseDeletedClean)
			}
			for range 2 {
				if err := w.prepareTaskWorkflow(ctx, owner.Issue); err != nil {
					t.Fatalf("finish the staged task custody: %v", err)
				}
			}
			if got := imports.Load(); got != 1 {
				t.Fatalf("writes of the staged receipt = %d, want one", got)
			}
			old, found, err := st.LatestTaskLaunch(ctx, owner.Issue, "build", custodyTestAttempt)
			if err != nil || !found || old.Claim != owner.Token || old.Session != owner.Session ||
				old.ProcessGeneration != owner.Generation || old.BindingID != binding || old.EndedAt == nil {
				t.Fatalf("the completed release did not record the exact old launch ended: %+v, found %t, %v", old, found, err)
			}
			snapshot := dispatch.WorkflowSnapshot{Issue: owner.Issue, Project: "LEGION", Repository: new(repository), Open: true,
				Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "build", TeamRun: team, Current: true,
					Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Agent: "owner", Repository: repository}}}}
			slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: team, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
			if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
				t.Fatalf("resume the imported native task: %v", err)
			}
			snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: old.Launch + 1,
				Placement: client.placement, ReportWriteRoute: report.DurableWriteRoute}}
			if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
				t.Fatalf("read the task again while the replacement registers: %v", err)
			}
			if err := machine.Handle(ctx, start); err != nil {
				t.Fatalf("finish the repeated bare release restart: %v", err)
			}
			next, found, err := st.LatestTaskLaunch(ctx, owner.Issue, "build", custodyTestAttempt)
			got := machine.Claim()
			resumes := r.rt.CallsOf("Resume")
			if err != nil || !found || next.Launch != old.Launch+1 || next.Claim != owner.Token || next.ProcessGeneration != owner.Generation+1 ||
				got.Session != owner.Session || got.Generation != next.ProcessGeneration || got.Locator == nil || starts() != 1 ||
				len(resumes) != 1 || resumes[0].Spec.ResumeSessionID != owner.Session || !client.retired || client.confirmations != 2 {
				t.Fatalf("the native roster must resume the retained task and session once: launch %+v, claim %+v, starts %d, retired %t, confirmations %d, found %t, %v",
					next, got, starts(), client.retired, client.confirmations, found, err)
			}
			if tc.delivery {
				stored, found, err := st.ReadClaim(ctx, owner.Token)
				if err != nil || !found || stored.Pending != nil || got.Pending != nil {
					t.Fatalf("the old positional delivery must be durably retired: stored %+v, supervised %+v, found %t, %v",
						stored.Pending, got.Pending, found, err)
				}
			}
		})
	}
}

type releasedImportRosterClient struct {
	*dispatch.HTTPClient
	store         *store.Store
	team          string
	claim         claim.Token
	session       string
	generation    uint64
	oldBinding    string
	retired       bool
	confirmations int
	placement     *report.Placement
}

func (c *releasedImportRosterClient) RetireReportLaunch(ctx context.Context, issue, attempt string, number uint64) (report.Retirement, error) {
	old, found, err := c.store.LatestTaskLaunch(ctx, issue, "build", attempt)
	if err != nil || !found || number != c.generation || old.Launch != number || old.ProcessGeneration != c.generation ||
		old.Claim != c.claim || old.Session != c.session || old.BindingID != c.oldBinding || old.EndedAt == nil || c.retired {
		return report.Retirement{}, fmt.Errorf("retire launch %d without its exact durable end: %+v, found %t, %v", number, old, found, err)
	}
	c.retired = true
	return report.Retirement{}, nil
}

func (c *releasedImportRosterClient) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	next, found, err := c.store.LatestTaskLaunch(ctx, issue, "build", attempt)
	if err != nil || !found || next.Claim != c.claim || next.Launch != number || number != c.generation+1 ||
		binding.TeamRun != c.team || binding.BindingID != next.BindingID || binding.BindingID == c.oldBinding ||
		binding.ReadinessRevision != 6 || !c.retired {
		return report.Confirmation{}, fmt.Errorf("confirm launch %d before exact retirement or reservation: %+v, found %t, %v", number, next, found, err)
	}
	c.confirmations++
	c.placement = &report.Placement{Workspace: "issue", PlaceKey: issue, Repository: binding.Repository}
	return report.Confirmation{Placement: c.placement, ReportWriteRoute: report.DurableWriteRoute}, nil
}
