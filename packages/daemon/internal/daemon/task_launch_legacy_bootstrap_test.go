package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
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
		live         string
		release      string
		laterDelete  bool
		refused      bool
		admission    string
		worker       bool
		over         string
		bootWake     bool
		daemonStop   bool
	}{
		{name: "first_import", delivery: true},
		// The boot found the release restart unfinished: its wake goes through the supervisor, which posts it again
		// while the import is pending, and the real import then ends the captured launch.
		{name: "boot_wake_of_an_unfinished_release_restart", delivery: true, bootWake: true},
		{name: "continuation", continuation: true, delivery: true},
		{name: "live_first_import_after_same_session_advances", live: "advanced"},
		{name: "live_first_import_after_another_session_takes_the_claim", live: "replaced"},
		{name: "released_import_after_a_refused_restart_advanced_the_generation", refused: true},
		{name: "refused_restart_after_a_release_left_the_sandbox", refused: true, unproved: "left"},
		{name: "live_continuation_after_same_session_advances", continuation: true, live: "advanced"},
		{name: "live_continuation_after_another_session_takes_the_claim", continuation: true, live: "replaced"},
		// The claim is at a generation below the captured process's, so it never held that process: the pending check
		// and both imports decide alike that the import ends the captured launch and the claim's own launch goes on.
		{name: "live_first_import_after_the_claim_fell_behind_the_captured_generation", live: "behind"},
		{name: "live_continuation_after_the_claim_fell_behind_the_captured_generation", continuation: true, live: "behind"},
		// A run's claim may be any role's: the import ends the captured launch of whichever claim moved on.
		{name: "worker_live_first_import_after_same_session_advances", worker: true, live: "advanced"},
		{name: "worker_live_first_import_after_another_session_takes_the_claim", worker: true, live: "replaced"},
		{name: "worker_live_continuation_after_same_session_advances", worker: true, continuation: true, live: "advanced"},
		{name: "worker_live_continuation_after_another_session_takes_the_claim", worker: true, continuation: true, live: "replaced"},
		{name: "released_continuation_after_a_refused_restart_advanced_the_generation", continuation: true, refused: true},
		{name: "left_sandbox_deleted_by_a_later_release", delivery: true, laterDelete: true},
		// A release that leaves the Sandbox gives its claims the daemon's stop, which clears the release's mark, so the
		// line says queued (project_release_settle_test.go). The operator gave the claim's unpushed work up, a later
		// release deleted the Sandbox, and a boot ended that release.
		{name: "daemon_stopped_left_sandbox_deleted_by_a_later_release", delivery: true, laterDelete: true, daemonStop: true},
		// A role of the issue started after the release that left the Sandbox, so a Sandbox of the issue may stand on
		// another cluster: a later release's deletion of it proves nothing of the process left in the first one.
		{name: "left_sandbox_deleted_by_a_later_release_after_a_start_elsewhere", laterDelete: true, unproved: "elsewhere"},
		{name: "daemon_stopped_left_sandbox_deleted_by_a_later_release_after_a_start_elsewhere", laterDelete: true, daemonStop: true,
			unproved: "elsewhere"},
		{name: "deleted_sandbox_with_forecast_absent", delivery: true, release: "no_forecast"},
		{name: "deleted_sandbox_before_release_interruption", continuation: true, delivery: true, release: "interrupted"},
		{name: "deleted_sandbox_before_an_unrelated_release", delivery: true, release: "superseded"},
		{name: "first_import_with_a_deleted_sandbox_before_release_interruption", delivery: true, release: "interrupted"},
		{name: "first_import_of_an_issue_waiting_for_admission", delivery: true, admission: "waits"},
		{name: "first_import_of_an_issue_out_of_admission", delivery: true, admission: "out"},
		{name: "non_native", retired: true},
		{name: "unrelated_open_run", unrelated: true},
		{name: "interrupted_release", unproved: "interrupted"},
		{name: "stage_settles_without_custody", settles: true},
		{name: "left_sandbox", unproved: "left"},
		{name: "left_sandbox_without_release_mark", unproved: "left_unmarked"},
		{name: "earlier_generation", unproved: "earlier"},
		// The release listed the claim it stopped and deleted the Sandbox, but the claim no longer holds the release's
		// mark, so the release's evidence no longer speaks for its process.
		{name: "deleted_sandbox_after_the_claim_lost_its_release_mark", unproved: "unmarked"},
		// The issue left the workflow, so the claim is over: the import ends no process of an over claim.
		{name: "deleted_sandbox_of_an_over_claim", delivery: true, over: "claim"},
		{name: "deleted_sandbox_of_a_claim_the_store_marks_over", delivery: true, over: "stored"},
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
			role := claim.RoleArchitect
			if tc.worker {
				role = claim.RoleImplementer
			}
			owner := stoppedByRelease(t, role)
			owner.Token, owner.Issue, owner.Tree = mustClaimToken(t, custodyTestIssue, role), custodyTestIssue, custodyTestIssue
			if tc.unproved == "earlier" {
				owner.Generation++
			}
			if tc.live == "behind" {
				owner.Generation = 2
			}
			if tc.unproved == "left_unmarked" || tc.daemonStop {
				owner.ProjectReleaseStopped = false
			}
			lifetime, err := st.OpenTreeLifecycle(ctx, r.project, owner.Tree, treelifecycle.AuthorityWorkflow)
			if err != nil {
				t.Fatal(err)
			}
			owner.TreeEpoch = lifetime.Epoch
			if tc.admission == "" {
				// A project release frees no admission slot, so the issue keeps the slot it ran with.
				if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, owner.Issue); err != nil {
					t.Fatal(err)
				}
			}
			const repository = "acme/widgets"
			current := owner
			if tc.unproved == "unmarked" {
				current.ProjectReleaseStopped = false
			}
			if tc.live != "" || tc.release != "" || tc.daemonStop {
				current.State, current.ProjectReleaseStopped = supervise.StateIdle, false
				current.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: owner.Token, Incarnation: "1234:5678",
					Tmux: &runtime.TmuxLocator{Window: "@101", Pane: "%101"}}
			}
			if tc.live != "" {
				current.Generation++
				if tc.live == "behind" {
					current.Generation = owner.Generation - 1
				}
				// The live process works in the task's repository, so the roster can give it the task.
				working := ghrepo.MustParse(repository)
				current.WorkingRepository = &working
				if tc.live == "replaced" {
					current.Session = "ses-replacement"
				}
			}
			if tc.refused {
				// A release restart that custody refused before it started a process advanced the generation and
				// requeued the released claim on its kept session (supervise's requeueReleaseRestart).
				current.Generation++
			}
			const probe = 7 * time.Second
			clock := &heldClock{}
			if tc.bootWake {
				// The boot requeued the unfinished release restart and still owes its relaunch (ReleaseUnfinishedLaunch).
				current.BootRelaunchOwed = true
				r.sup.deps.Clock, r.sup.deps.Timeouts.Probe = clock, probe
			}
			const deliveryID = "retained-build-delivery"
			var deliveries string
			if tc.delivery {
				queuedAt := time.Now()
				delivery := supervise.Delivery{ID: deliveryID, Task: "Build the fixture", Phase: phase.Implementing,
					Generation: 1, Entry: 7, Role: claim.RoleImplementer, PlanTask: "build",
					QueuedAt: queuedAt, DeliveredAt: queuedAt, ConfirmedAt: queuedAt}
				if _, err := st.PutClaimAndDelivery(ctx, current, delivery); err != nil {
					t.Fatal(err)
				}
				// The legacy capture is to_jsonb of the pending_task_deliveries row, so the delivery's key is delivery_id.
				deliveries = fmt.Sprintf(`, "deliveries":[{"delivery_id":%q,"claim_token":%q,"role":"implementer",
					"generation":1,"entry":7,"plan_task":"build"}]`, deliveryID, owner.Token)
			}
			machine, _, err := createPinnedForTest(t, r.sup, ctx, current)
			if err != nil {
				t.Fatal(err)
			}
			if tc.bootWake && !machine.Claim().BootRelaunchOwed {
				t.Fatalf("the premise: the boot owes the relaunch of %s: %+v", owner.Token, machine.Claim())
			}
			// supervisorDrained waits until the supervisor decided each event posted to the claim before it.
			supervisorDrained := func() {
				done := make(chan struct{})
				r.sup.drained(owner.Token, done)
				<-done
			}
			if tc.delivery {
				if p := machine.Claim().Pending; p == nil || p.ID != deliveryID || p.TaskLaunch != nil {
					t.Fatalf("keep the exact positional delivery on the booted machine: %+v", p)
				}
			}
			if tc.daemonStop {
				// The release left the issue's Sandbox, so it gave the claim the daemon's stop (projectReleaser.stopHeld). The
				// stop clears the release's mark, so the release's line says queued and no boot starts the claim.
				if err := machine.Handle(ctx, supervise.RequestStop{Claim: owner.Token, By: supervise.AskedByDaemon}); err != nil {
					t.Fatal(err)
				}
				stopped, found, err := st.ReadClaim(ctx, owner.Token)
				if err != nil || !found || stopped.State != supervise.StateQueued || stopped.ProjectReleaseStopped || stopped.Locator != nil ||
					stopped.Generation != owner.Generation || stopped.Session != owner.Session ||
					api.ReleasedClaimEndOf(stopped) != api.ReleasedClaimEndOf(owner) || api.ReleasedClaimEndOf(owner) != "queued" {
					t.Fatalf("the premise: the daemon's stop leaves the claim queued with no release mark and no process, as R1's line says: %+v, found %t, %v",
						stopped, found, err)
				}
			}
			const id = "2a706e82-b0d4-49e3-b7f6-a98c5a5d499d"
			const binding = "651c1741-84e5-4161-bdd2-e1b40c4835ef"
			team, err := store.ReserveImportedTaskTeam(ctx, st.Pool(), owner.Issue)
			if err != nil {
				t.Fatal(err)
			}
			legacy := fmt.Sprintf(`{
				"claims":[{"token":%q,"role":%q,"state":"queued","session":%q,"generation":%d}],
				"runs":[{"task":"build","kind":"step","run":"open","generation":1,"entry":7,
					"role":"implementer","claim":%q,"record":{"id":%q}}]%s
			}`, owner.Token, owner.Role, owner.Session, owner.Generation, owner.Token, custodyTestAttempt, deliveries)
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
			if tc.laterDelete {
				deleted = api.ReleaseLeft
			}
			if tc.live == "" {
				if _, err := st.Pool().Exec(ctx, `insert into processed_events (source, event_id, processed_at) values ($1, $2, $3)`,
					terminalSource, launchEventID(owner.Token, owner.Generation), launchedAt); err != nil {
					t.Fatal(err)
				}
				if tc.release != "" {
					recordDeletedImportSandbox(t, st, r, current, tc.release)
				} else {
					recordRelease(now.Add(-time.Hour), finishedAt, now.Add(-50*time.Minute), deleted)
					if tc.unproved == "elsewhere" {
						// The issue's implementer started after the release, on the cluster the daemon then ran on, and its
						// process ended there before the later release, which deleted that cluster's Sandbox of the issue.
						worker := owner
						worker.Token, worker.Role, worker.Session = mustClaimToken(t, owner.Issue, claim.RoleImplementer), claim.RoleImplementer, "ses-implementer"
						worker.State, worker.ProjectReleaseStopped = supervise.StateIdle, false
						worker.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: worker.Token, Incarnation: "4321:8765",
							Tmux: &runtime.TmuxLocator{Window: "@102", Pane: "%102"}}
						if _, err := st.PutClaim(ctx, worker); err != nil {
							t.Fatal(err)
						}
						if _, err := st.Pool().Exec(ctx, `insert into processed_events (source, event_id, processed_at) values ($1, $2, $3)`,
							terminalSource, launchEventID(worker.Token, worker.Generation), now.Add(-45*time.Minute)); err != nil {
							t.Fatal(err)
						}
						worker.State, worker.Locator = supervise.StateQueued, nil
						if _, err := st.PutClaim(ctx, worker); err != nil {
							t.Fatal(err)
						}
					}
					if tc.laterDelete {
						recordLaterSandboxDeletion(t, st, r.project, owner.Issue, now.Add(-40*time.Minute), now.Add(-35*time.Minute), now.Add(-30*time.Minute))
					}
				}
			}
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
			starts := func() int { return len(r.rt.CallsOf("Spawn")) + len(r.rt.CallsOf("Resume")) }
			// The Dispatch state the roster pass reads, with the plan Dispatch returns beside it. The release's forecast
			// of the next boot reads the same state, and says the boot starts the architect only where the roster's
			// pass over it does.
			task := dispatch.WorkflowTask{ID: "build", Role: "implementer", Agent: "owner", Repository: repository}
			slot := dispatch.WorkflowTaskSlot{ID: task.ID, Key: "build", TeamRun: team, Attempt: custodyTestAttempt, LaunchReady: true,
				ReadinessRevision: 6}
			snapshot := dispatch.WorkflowSnapshot{Issue: owner.Issue, Project: "LEGION", Status: "in_progress", Revision: 1, Open: true,
				Labeled: true, Repository: new(repository), Plan: &dispatch.WorkflowPlan{ID: id, Tasks: []dispatch.WorkflowTask{task}},
				Tasks: []dispatch.WorkflowTaskSlot{slot}, Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "build",
					TeamRun: team, Current: true, PlanID: id, Definition: task}}}
			snapshot.Admission.Eligible = tc.admission == "waits"
			forecastStarts := func(t *testing.T) (bool, string) {
				t.Helper()
				forecaster := &outbox{pool: st.Pool(), records: record.NewStore(), dispatchProject: "LEGION", taskStore: st, now: time.Now,
					log: quietLogger(), dispatch: releasedImportForecastClient{releasedImportRosterClient: client, snapshot: snapshot}}
				forecast, err := forecaster.bootLeaves(ctx, []store.ProjectReleaseClaim{{Token: owner.Token, Tree: owner.Tree,
					Issue: owner.Issue, Role: owner.Role, Session: owner.Session, State: supervise.StateWorking}})
				if err != nil {
					t.Fatalf("forecast the next boot's start of the imported architect: %v", err)
				}
				return forecast.starts(owner.Token)
			}
			// PROBE (tester3a55): what a message to the architect waits for, beside the forecast.
			startComes := func(t *testing.T) string {
				t.Helper()
				messenger := &outbox{pool: st.Pool(), records: record.NewStore(), dispatchProject: "LEGION", taskStore: st, now: time.Now,
					log: quietLogger(), supervisor: r.sup,
					dispatch: releasedImportForecastClient{releasedImportRosterClient: client, snapshot: snapshot}}
				_, comes, err := messenger.bootStartComing(ctx, machine.View())
				var native bool
				if txErr := store.TransactWith(ctx, st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
					var err error
					native, err = store.TaskClaimHeldTx(ctx, tx, owner.Token)
					return err
				}); txErr != nil {
					return fmt.Sprintf("native read error %v", txErr)
				}
				return fmt.Sprintf("messageWaits=%t err=%v native=%t", comes, err, native)
			}
			if tc.over != "" {
				// A queued claim of an issue that left the workflow is over (claims_over_in).
				if _, err := st.Pool().Exec(ctx, `update issues set status = 'done' where key = $1`, owner.Issue); err != nil {
					t.Fatal(err)
				}
				var over bool
				if err := st.Pool().QueryRow(ctx, `select over from claims where token = $1`, owner.Token).Scan(&over); err != nil || !over {
					t.Fatalf("the premise: the stored claim %s is over: %t, %v", owner.Token, over, err)
				}
				if tc.over == "claim" {
					if err := machine.Handle(ctx, supervise.OverMoved{Claim: owner.Token}); err != nil {
						t.Fatal(err)
					}
					if c := machine.Claim(); !supervise.ClaimOver(&c) {
						t.Fatalf("the premise: the machine of %s reads its claim over: state %s, over %t", owner.Token, c.State, c.Over)
					}
				}
				for range 2 {
					if err := w.prepareTaskWorkflow(ctx, owner.Issue); err != nil {
						t.Fatalf("the import of an over claim's captured launch must settle: %v", err)
					}
				}
				if got := imports.Load(); got != 1 {
					t.Fatalf("writes of the over claim's import = %d, want one", got)
				}
				if old, found, err := st.LatestTaskLaunch(ctx, owner.Issue, "build", custodyTestAttempt); err != nil || found {
					t.Fatalf("the import ended the captured launch of an over claim: %+v, found %t, %v", old, found, err)
				}
				stored, found, err := st.ReadClaim(ctx, owner.Token)
				if err != nil || !found || stored.Pending != nil && stored.Pending.TaskLaunch != nil {
					t.Fatalf("the import bound the over claim's delivery to a launch it wrote no row of: %+v, found %t, %v", stored.Pending, found, err)
				}
				if held := machine.Claim().Pending; held != nil && held.TaskLaunch != nil {
					t.Fatalf("the loaded claim holds a delivery binding the import did not write: %+v", held)
				}
				if pending, err := pendingArchitectTaskImport(ctx, st, machine.Claim()); err != nil || pending {
					t.Fatalf("the settled import of an over claim still holds its start: pending %t, %v", pending, err)
				}
				return
			}
			if tc.live != "" {
				if pending, err := pendingArchitectTaskImport(ctx, st, machine.Claim()); err != nil || pending {
					t.Fatalf("a claim that no longer answers for the captured process must not wait for its import: pending %t, %v", pending, err)
				}
				for range 2 {
					if err := w.prepareTaskWorkflow(ctx, owner.Issue); err != nil {
						t.Fatalf("import the captured launch while its claim serves another process: %v", err)
					}
				}
				if got := machine.Claim(); got.Session != current.Session || got.Generation != current.Generation ||
					got.State != current.State || got.ProjectReleaseStopped != current.ProjectReleaseStopped ||
					(got.Locator == nil) != (current.Locator == nil) ||
					got.Locator != nil && got.Locator.Incarnation != current.Locator.Incarnation {
					t.Fatalf("the import changed the live replacement: %+v", got)
				}
				for pass := range 2 {
					if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
						t.Fatalf("roster pass %d after the import: %v", pass, err)
					}
				}
				if boots, unknown := forecastStarts(t); true {
					t.Logf("PROBE live forecast after the import and two roster passes: boots=%t unknown=%q starts=%d %s", boots, unknown, starts(), startComes(t))
				}
				old, oldErr := st.ReadTaskLaunch(ctx, claim.TaskLaunch{Issue: owner.Issue, Task: "build", Attempt: custodyTestAttempt,
					Launch: owner.Generation}, team)
				next, found, err := st.LatestTaskLaunch(ctx, owner.Issue, "build", custodyTestAttempt)
				got := machine.Claim()
				if oldErr != nil || old.Claim != owner.Token || old.Session != owner.Session || old.ProcessGeneration != owner.Generation ||
					old.BindingID != binding || old.ProcessLocator != nil || old.EndedAt == nil || imports.Load() != 1 ||
					err != nil || !found || next.Launch != old.Launch+1 || next.Claim != owner.Token || next.Session != current.Session ||
					next.ProcessGeneration != current.Generation || next.EndedAt != nil || starts() != 0 ||
					!client.retired || client.confirmations != 1 || got.Session != current.Session || got.Generation != current.Generation ||
					got.Pending == nil || got.Pending.TaskLaunch == nil || *got.Pending.TaskLaunch != next.TaskLaunch {
					t.Fatalf("the live claim must take the imported task once the import ends the captured launch it left: "+
						"captured %+v (%v), next %+v (found %t, %v), claim pending %+v, starts %d, retired %t, confirmations %d, imports %d",
						old, oldErr, next, found, err, got.Pending, starts(), client.retired, client.confirmations, imports.Load())
				}
				return
			}
			generation := current.Generation
			if !current.ProjectReleased() {
				generation = 0
			}
			start := supervise.RequestSpawn{Claim: owner.Token, ReleaseStart: &supervise.ReleaseStart{Generation: generation, Row: 12}}
			var startErr error
			if tc.bootWake {
				start = supervise.RequestSpawn{Claim: owner.Token, Unfinished: true, UnfinishedGeneration: new(current.Generation)}
				if !r.sup.post(owner.Token, start) {
					t.Fatalf("no machine of %s took the boot's wake", owner.Token)
				}
				supervisorDrained()
			} else {
				startErr = machine.Handle(ctx, start)
			}
			if tc.retired || tc.unrelated {
				if startErr != nil {
					t.Fatal(startErr)
				}
			} else if tc.bootWake {
				if live, _ := clock.armed(probe); live != 1 || !machine.Claim().BootRelaunchOwed {
					t.Errorf("the pending import must leave the boot's wake owed, with the supervisor's re-post armed: armed %d, owed %t",
						live, machine.Claim().BootRelaunchOwed)
				}
			} else if !errors.Is(startErr, supervise.ErrLaunchWaits) {
				t.Errorf("the pending import must leave the bare restart owed: %v", startErr)
			}
			if tc.retired || tc.unrelated {
				if got := machine.Claim(); starts() != 1 || got.Generation != owner.Generation+1 || got.Session != owner.Session {
					t.Fatalf("the release must resume the retained non-native architect once: starts %d, claim %+v", starts(), got)
				}
				return
			}
			wantReleased := owner.ProjectReleased()
			if tc.unproved == "unmarked" {
				wantReleased = false
			}
			if got := machine.Claim(); starts() != 0 || got.Generation != current.Generation || got.LastStartRow != owner.LastStartRow ||
				got.ProjectReleased() != wantReleased || got.Session != owner.Session {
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
				if boots, unknown := forecastStarts(t); true {
					t.Logf("PROBE unproved forecast before the import: boots=%t unknown=%q starts=%d %s", boots, unknown, starts(), startComes(t))
				}
				r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
				err := w.prepareTaskWorkflow(ctx, owner.Issue)
				if !errors.Is(err, errReleasedImportWaits) || imports.Load() != 0 || len(r.rt.CallsOf("Probe")) != 0 {
					t.Fatalf("an unproved release must leave the exact old launch pending on its wait: import error %v, writes %d, probes %d",
						err, imports.Load(), len(r.rt.CallsOf("Probe")))
				}
				if old, found, err := st.LatestTaskLaunch(ctx, owner.Issue, "build", custodyTestAttempt); err != nil || found {
					t.Fatalf("unproved release wrote local native custody: %+v, found %t, %v", old, found, err)
				}
				if err := machine.Handle(ctx, start); !errors.Is(err, supervise.ErrLaunchWaits) || starts() != 0 {
					t.Fatalf("no bare or native start may pass the unproved exact launch: %v, starts %d", err, starts())
				}
				return
			}
			if boots, unknown := forecastStarts(t); true {
				t.Logf("PROBE released forecast before the import: boots=%t unknown=%q starts=%d %s", boots, unknown, starts(), startComes(t))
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
			if tc.release != "" {
				// The release took back the delivery's confirmation and kept it, so only the import's binding retires it.
				stored, found, err := st.ReadClaim(ctx, owner.Token)
				if err != nil || !found || stored.Pending == nil || stored.Pending.ID != deliveryID || stored.Pending.TaskLaunch == nil ||
					*stored.Pending.TaskLaunch != old.TaskLaunch || stored.Pending.TaskLaunchProof != old.TaskLaunchProof {
					t.Fatalf("the import must bind the kept positional delivery to the ended launch: %+v, found %t, %v", stored.Pending, found, err)
				}
				if held := machine.Claim().Pending; held == nil || held.ID != deliveryID || held.TaskLaunch == nil ||
					*held.TaskLaunch != old.TaskLaunch || held.TaskLaunchProof != old.TaskLaunchProof {
					t.Fatalf("the loaded claim must hold the delivery binding the import wrote: %+v", held)
				}
			}
			boots, unknown := forecastStarts(t)
			t.Logf("PROBE released forecast after the import: admission=%q boots=%t unknown=%q starts=%d %s", tc.admission, boots, unknown, starts(), startComes(t))
			switch tc.admission {
			case "":
				if !boots || unknown != "" {
					t.Fatalf("the release must forecast the roster's start of the imported architect: %t, %q", boots, unknown)
				}
			case "waits":
				// Admission decides when the issue gets a slot, so only it can tell whether the boot starts the architect.
				if boots || !strings.Contains(unknown, "admission") {
					t.Fatalf("the release must report the start of an architect whose issue waits for admission as not known: %t, %q", boots, unknown)
				}
			default:
				if boots || unknown != "" {
					t.Fatalf("the release forecasts a start of the architect of an issue admission does not hold: %t, %q", boots, unknown)
				}
			}
			// The task roster's pass over the issue, as the boot runs it.
			if err := w.applyTaskSnapshot(ctx, snapshot, nil, nil); err != nil {
				t.Fatalf("resume the imported native task: %v", err)
			}
			if tc.admission != "" {
				latest, found, err := st.LatestTaskLaunch(ctx, owner.Issue, "build", custodyTestAttempt)
				if err != nil || !found || latest.Launch != old.Launch || starts() != 0 || client.confirmations != 0 {
					t.Fatalf("the roster must not start the architect of an issue without an admission slot: latest %+v (found %t, %v), starts %d, confirmations %d",
						latest, found, err, starts(), client.confirmations)
				}
				return
			}
			snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: old.Launch + 1,
				Placement: client.placement, ReportWriteRoute: report.DurableWriteRoute}}
			if err := w.applyTaskSnapshot(ctx, snapshot, nil, nil); err != nil {
				t.Fatalf("read the task again while the replacement registers: %v", err)
			}
			if tc.bootWake {
				if fired := clock.fire(probe); fired != 1 {
					t.Fatalf("the supervisor's re-post of the boot's wake fired %d times, want once", fired)
				}
				supervisorDrained()
				if live, _ := clock.armed(probe); live != 0 || machine.Claim().BootRelaunchOwed {
					t.Fatalf("the re-posted boot's wake must settle once the import ended the captured launch: armed %d, owed %t",
						live, machine.Claim().BootRelaunchOwed)
				}
			} else if err := machine.Handle(ctx, start); err != nil {
				t.Fatalf("finish the repeated bare release restart: %v", err)
			}
			next, found, err := st.LatestTaskLaunch(ctx, owner.Issue, "build", custodyTestAttempt)
			got := machine.Claim()
			resumes := r.rt.CallsOf("Resume")
			if err != nil || !found || next.Launch != old.Launch+1 || next.Claim != owner.Token || next.ProcessGeneration != current.Generation+1 ||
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

func recordDeletedImportSandbox(t *testing.T, st *store.Store, rig *issueRig, live supervise.Claim, variant string) {
	t.Helper()
	ctx := t.Context()
	release, stop, err := st.StartProjectRelease(ctx, "LEGION", time.Now, time.Minute)
	if err != nil || len(stop) != 1 || stop[0].Token != live.Token || stop[0].Session != live.Session {
		t.Fatalf("start the release with the old live process in its stop set: %+v, %v", stop, err)
	}
	pods := &releasePods{}
	releaser := &projectReleaser{project: rig.project, dispatchProject: "LEGION", mark: &projectRelease{},
		store: releasingStore{st}, machines: rig.sup, pods: pods, stopTimeout: time.Second,
		poll: time.Millisecond, reread: time.Millisecond, log: quietLogger()}
	run := &releaseRun{id: release.ID, bound: release.BoundAt, stop: stop}
	inventory, _ := releaser.inventory(run, []runtime.ProjectSandbox{{Name: "old-issue-sandbox", Issue: live.Issue,
		Tree: live.Tree, Kind: runtime.ProjectSandboxIssue}})
	releaser.stopAndDelete(ctx, run, inventory[0], releaseRead{read: true})
	stops := rig.rt.CallsOf("Stop")
	stored, found, err := st.ReadClaim(ctx, live.Token)
	if err != nil || !found || !stored.ProjectReleased() || stored.Locator != nil || stored.Generation != live.Generation ||
		stored.Session != live.Session || len(stops) != 1 || stops[0].Locator.Claim != live.Token ||
		stops[0].Locator.Incarnation != live.Locator.Incarnation || !slices.Equal(pods.deleted, []string{live.Issue}) {
		t.Fatalf("the release did not durably stop only the captured process and delete its sandbox: %+v, stops %+v, deleted %v, found %t, %v",
			stored, stops, pods.deleted, found, err)
	}
	recorded, found, err := st.ReadProjectRelease(ctx, rig.project)
	if err != nil || !found || recorded.ID != release.ID || !recorded.FinishedAt.IsZero() {
		t.Fatalf("read the incremental release before finish: %+v, found %t, %v", recorded, found, err)
	}
	view, err := api.ProjectReleaseResponseOf(recorded)
	if err != nil || len(view.Result.Sandboxes) != 1 || !view.Result.Sandboxes[0].Deleted() || len(view.Result.Claims) != 1 ||
		view.Result.Claims[0].Ended != "" || view.Result.Claims[0].BootStarts {
		t.Fatalf("the incremental release must record the deletion before the claim forecast: %+v, %v", view, err)
	}
	if variant != "interrupted" {
		if variant == "superseded" {
			releaser.writeClaims(ctx, run, nil)
		}
		if err := st.FinishProjectRelease(ctx, release.ID, run.snapshot(), time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if ended, err := st.EndProjectReleasesAtBoot(ctx, rig.project, time.Now()); err != nil || ended != 1 {
		t.Fatalf("end the release at boot: ended %d, %v", ended, err)
	}
	if variant == "superseded" {
		later, stop, err := st.StartProjectRelease(ctx, "LEGION", time.Now, time.Minute)
		if err != nil || later.ID <= release.ID || len(stop) != 0 {
			t.Fatalf("a later release cannot list the already queued architect: %+v, stop %+v, %v", later, stop, err)
		}
		laterRun := &releaseRun{id: later.ID, bound: later.BoundAt, stop: stop}
		releaser.inventory(laterRun, nil)
		if err := st.FinishProjectRelease(ctx, later.ID, laterRun.snapshot(), time.Now()); err != nil {
			t.Fatal(err)
		}
		if ended, err := st.EndProjectReleasesAtBoot(ctx, rig.project, time.Now()); err != nil || ended != 1 {
			t.Fatalf("end the unrelated release at boot: ended %d, %v", ended, err)
		}
	}
}

// recordLaterSandboxDeletion records an operator's second release after the first one left the issue's
// Sandbox: the queued architect is in no later stop set, so the later result lists only the deleted Sandbox.
func recordLaterSandboxDeletion(t *testing.T, st *store.Store, project, issue string, started, finished, ended time.Time) {
	t.Helper()
	ctx := t.Context()
	release, stop, err := st.StartProjectRelease(ctx, "LEGION", func() time.Time { return started }, time.Minute)
	if err != nil || len(stop) != 0 {
		t.Fatalf("a later release cannot list the already queued architect: %+v, %v", stop, err)
	}
	result, err := json.Marshal(api.ProjectReleaseResult{Sandboxes: []api.ReleasedSandbox{{Name: "old-issue-sandbox",
		Kind: runtime.ProjectSandboxIssue, Issue: issue, Outcome: api.ReleaseDeletedClean}}, Claims: []api.ReleasedClaim{}})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.FinishProjectRelease(ctx, release.ID, result, finished); err != nil {
		t.Fatal(err)
	}
	if count, err := st.EndProjectReleasesAtBoot(ctx, project, ended); err != nil || count != 1 {
		t.Fatalf("end the later release at boot: ended %d, %v", count, err)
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

// releasedImportForecastClient answers the release's forecast with the Dispatch state the roster pass reads.
type releasedImportForecastClient struct {
	*releasedImportRosterClient
	snapshot dispatch.WorkflowSnapshot
}

func (c releasedImportForecastClient) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	return c.snapshot, nil
}

func (c releasedImportForecastClient) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	return dispatch.Issue{Key: key, Project: c.snapshot.Project, Status: c.snapshot.Status, LastSeq: c.snapshot.Revision,
		HandedOver: c.snapshot.Labeled}, nil
}
