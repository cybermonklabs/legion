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
	_, err = st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	architect := supervise.Claim{Token: owner, Project: r.project, Issue: custodyTestIssue, Tree: custodyTestIssue,
		Role: claim.RoleArchitect, State: supervise.StateQueued}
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

// TestTaskImportOrdersCustodyWithAReleasedArchitectStart imports a captured launch against each state its claim can hold
// at the import. A located claim carries the working repository its launch wrote: supervise.Machine sets it at each
// start (machine.go:1267-1268 and :2783-2784), workingRepository (machine.go:3448-3466) returns one on every path, and
// the machine clears it only together with the locator (machine.go:3919-3922). So the rows model a located claim with a
// working repository, in tmux and in a pod, and a launching claim with neither, never a located claim without one.
func TestTaskImportOrdersCustodyWithAReleasedArchitectStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		continuation   bool
		delivery       bool
		retired        bool
		unrelated      bool
		settles        bool
		unproved       string
		live           string
		release        string
		laterDelete    bool
		refused        bool
		admission      string
		worker         bool
		over           string
		bootWake       bool
		daemonStop     bool
		retried        bool
		cluster        string
		workingFirst   bool
		unread         bool
		repositoryless bool
		pod            bool
		registers      bool
		owed           bool
	}{
		{name: "first_import", delivery: true},
		{name: "boot_wake_of_an_unfinished_release_restart", delivery: true, bootWake: true},
		{name: "continuation", continuation: true, delivery: true},
		{name: "live_first_import_after_same_session_advances", live: "advanced"},
		{name: "live_first_import_after_another_session_takes_the_claim", live: "replaced"},
		{name: "released_import_after_a_refused_restart_advanced_the_generation", refused: true},
		{name: "refused_restart_after_a_release_left_the_sandbox", refused: true, unproved: "left"},
		{name: "live_continuation_after_same_session_advances", continuation: true, live: "advanced"},
		{name: "live_continuation_after_another_session_takes_the_claim", continuation: true, live: "replaced"},
		{name: "live_first_import_after_the_claim_fell_behind_the_captured_generation", live: "behind"},
		{name: "live_continuation_after_the_claim_fell_behind_the_captured_generation", continuation: true, live: "behind"},
		{name: "worker_live_first_import_after_same_session_advances", worker: true, live: "advanced"},
		{name: "worker_live_first_import_after_another_session_takes_the_claim", worker: true, live: "replaced"},
		{name: "worker_live_continuation_after_same_session_advances", worker: true, continuation: true, live: "advanced"},
		{name: "worker_live_continuation_after_another_session_takes_the_claim", worker: true, continuation: true, live: "replaced"},
		{name: "live_first_import_while_the_same_session_launches_again", live: "relaunching"},
		{name: "worker_live_first_import_while_the_same_session_launches_again", worker: true, live: "relaunching"},
		{name: "worker_live_continuation_while_the_same_session_launches_again", worker: true, continuation: true, live: "relaunching"},
		{name: "live_first_import_on_the_captured_generation_keeps_its_process", live: "held"},
		{name: "worker_live_first_import_on_the_captured_generation_keeps_its_process", worker: true, live: "held"},
		{name: "worker_live_continuation_on_the_captured_generation_keeps_its_process", worker: true, continuation: true, live: "held"},
		{name: "live_first_import_after_same_session_advances_in_a_pod", live: "advanced", pod: true},
		{name: "worker_live_first_import_after_same_session_advances_in_a_pod", worker: true, live: "advanced", pod: true},
		{name: "worker_live_continuation_after_same_session_advances_in_a_pod", worker: true, continuation: true, live: "advanced",
			pod: true},
		{name: "control_worker_live_first_import_while_the_same_session_launches_again_with_no_working_repository", worker: true,
			live: "relaunching", repositoryless: true},
		{name: "control_worker_live_first_import_while_the_same_session_launches_again_then_the_roster_resumes_it",
			worker: true, live: "relaunching", repositoryless: true, registers: true},
		{name: "worker_live_first_import_while_the_boot_owes_the_same_session_a_relaunch", worker: true, live: "relaunching",
			repositoryless: true, registers: true, owed: true},
		{name: "released_continuation_after_a_refused_restart_advanced_the_generation", continuation: true, refused: true},
		{name: "left_sandbox_deleted_by_a_later_release", delivery: true, laterDelete: true},
		{name: "daemon_stopped_left_sandbox_deleted_by_a_later_release", delivery: true, laterDelete: true, daemonStop: true},
		{name: "left_sandbox_deleted_by_a_later_release_after_a_start_elsewhere", laterDelete: true, unproved: "elsewhere"},
		{name: "daemon_stopped_left_sandbox_deleted_by_a_later_release_after_a_start_elsewhere", laterDelete: true, daemonStop: true,
			unproved: "elsewhere"},
		{name: "daemon_stopped_left_sandbox_retried_and_deleted_on_its_cluster", delivery: true, laterDelete: true, daemonStop: true,
			retried: true, cluster: "same"},
		{name: "daemon_stopped_left_sandbox_retried_and_deleted_on_another_cluster", laterDelete: true, daemonStop: true,
			unproved: "elsewhere", cluster: "other"},
		{name: "daemon_stopped_left_sandbox_deleted_on_another_cluster_with_no_start_after", laterDelete: true, daemonStop: true,
			unproved: "other_cluster", cluster: "other"},
		{name: "left_sandbox_deleted_by_a_later_release_no_boot_has_ended", laterDelete: true, unproved: "unended"},
		{name: "daemon_stopped_retried_and_deleted_on_the_cluster_of_a_release_that_read_no_sandbox_of_the_issue", laterDelete: true,
			daemonStop: true, unproved: "elsewhere", cluster: "same", unread: true},
		{name: "daemon_stopped_deleted_on_the_cluster_of_a_release_that_read_no_sandbox_of_the_issue_with_no_start_after", delivery: true,
			laterDelete: true, daemonStop: true, cluster: "same", unread: true},
		{name: "listed_working_by_a_release_then_stopped_and_deleted_by_the_next", delivery: true, workingFirst: true},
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
		{name: "deleted_sandbox_after_the_claim_lost_its_release_mark", unproved: "unmarked"},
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
			if _, err := st.OpenTreeLifecycle(ctx, r.project, owner.Tree, treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatal(err)
			}
			if tc.admission == "" {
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
				if tc.live != "held" {
					current.Generation++
				}
				if tc.live == "behind" {
					current.Generation = owner.Generation - 1
				}
				if !tc.repositoryless {
					working := ghrepo.MustParse(repository)
					current.WorkingRepository = &working
				}
				if tc.pod {
					pod := "pod-" + strings.ToLower(owner.Issue)
					current.Locator = &runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: owner.Token,
						Incarnation: runtime.SandboxIncarnation(pod, current.Generation),
						Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "sandbox-" + strings.ToLower(owner.Issue), PodUID: pod,
							Container: runtime.IssuePodContainer, Generation: current.Generation}}
				}
				if tc.live == "replaced" {
					current.Session = "ses-replacement"
				}
				if tc.live == "relaunching" {
					current.State, current.Locator = supervise.StateLaunching, nil
				}
			}
			if tc.refused {
				current.Generation++
			}
			const probe = 7 * time.Second
			clock := &heldClock{}
			if tc.bootWake {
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
				if _, err := store.CompleteTaskWorkflowImportCustody(ctx, st.Pool(), owner.Issue, id, json.RawMessage(original), nil); err != nil {
					t.Fatal(err)
				}
				next := fmt.Sprintf(`{"import_id":%q,"plan_id":%q,"generation":1,"start":1,"attempt":%s}`, id, id, attempt)
				if _, err := st.Pool().Exec(ctx, `insert into task_workflow_continuations (issue, run, legacy, request)
					values ($1, $2::uuid, $3::jsonb, $4::jsonb)`, owner.Issue, custodyTestAttempt, legacy, next); err != nil {
					t.Fatal(err)
				}
			}
			now := time.Now()
			recordRelease := func(started, finished, ended time.Time, outcome api.ReleaseOutcome, listed supervise.Claim) {
				t.Helper()
				release, _, err := st.StartProjectRelease(ctx, "LEGION", func() time.Time { return started }, time.Minute)
				if err != nil {
					t.Fatal(err)
				}
				if !finished.IsZero() {
					sandboxes := []api.ReleasedSandbox{{Name: "old-issue-sandbox", Kind: runtime.ProjectSandboxIssue,
						Issue: owner.Issue, Outcome: outcome}}
					if tc.unread {
						sandboxes = []api.ReleasedSandbox{}
					}
					result, err := json.Marshal(api.ProjectReleaseResult{
						Sandboxes: sandboxes,
						Claims: []api.ReleasedClaim{{Token: listed.Token, Issue: listed.Issue, Role: listed.Role,
							Session: listed.Session, Ended: api.ReleasedClaimEndOf(listed), BootStarts: listed.ProjectReleased()}},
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
					if tc.workingFirst {
						working := owner
						working.State, working.ProjectReleaseStopped = supervise.StateWorking, false
						recordRelease(now.Add(-100*time.Minute), now.Add(-95*time.Minute), now.Add(-90*time.Minute), api.ReleaseLeft, working)
					}
					recordRelease(now.Add(-time.Hour), finishedAt, now.Add(-50*time.Minute), deleted, owner)
					if tc.unproved == "elsewhere" || tc.retried {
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
						ended := now.Add(-30 * time.Minute)
						if tc.unproved == "unended" {
							ended = time.Time{}
						}
						recordLaterSandboxDeletion(t, st, r.project, owner.Issue, now.Add(-40*time.Minute), now.Add(-35*time.Minute), ended)
					}
					if tc.cluster != "" {
						later := "crd-a/legion"
						if tc.cluster == "other" {
							later = "crd-b/legion"
						}
						if _, err := st.Pool().Exec(ctx, `update project_releases set cluster = case when id = (select min(id) from project_releases)
							then $1 else $2 end`, "crd-a/legion", later); err != nil {
							t.Fatal(err)
						}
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
			// A worker row's task is the worker's own. A live session takes only a task of its own role
			// (taskSessionMismatch), and a task of the owner runs as the architect.
			agent := "owner"
			if tc.worker {
				agent = string(claim.RoleImplementer)
			}
			task := dispatch.WorkflowTask{ID: "build", Role: "implementer", Agent: agent, Repository: repository}
			slot := dispatch.WorkflowTaskSlot{ID: task.ID, Key: "build", TeamRun: team, Attempt: custodyTestAttempt, LaunchReady: true,
				ReadinessRevision: 6}
			snapshot := dispatch.WorkflowSnapshot{Issue: owner.Issue, Project: "LEGION", Status: "in_progress", Revision: 1, Open: true,
				Labeled: true, Repository: new(repository), Plan: &dispatch.WorkflowPlan{ID: id, Tasks: []dispatch.WorkflowTask{task}},
				Tasks: []dispatch.WorkflowTaskSlot{slot}, Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "build",
					TeamRun: team, Current: true, PlanID: id, Definition: task}}}
			snapshot.Admission.Eligible = tc.admission == "waits"
			importedPlace := &report.Placement{Workspace: "issue", PlaceKey: claim.IssueBranch(owner.Issue), Repository: repository}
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
			if tc.over != "" {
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
			if tc.live == "relaunching" {
				if tc.owed {
					if released, err := machine.ReleaseUnfinishedLaunch(ctx); err != nil || !released {
						t.Fatalf("the premise: the boot requeues the unfinished launch it owes again: %t, %v", released, err)
					}
				}
				for range 2 {
					if err := w.prepareTaskWorkflow(ctx, owner.Issue); err != nil {
						t.Fatalf("import the captured launch while its claim launches the captured session again: %v", err)
					}
				}
				held, found, err := st.LatestTaskLaunch(ctx, owner.Issue, "build", custodyTestAttempt)
				got := machine.Claim()
				if err != nil || !found || held.Launch != owner.Generation || held.Claim != owner.Token || held.Session != owner.Session ||
					held.BindingID != binding || held.ProcessGeneration != 0 || held.ProcessLocator != nil || held.EndedAt != nil ||
					imports.Load() != 1 || starts() != 0 || got.Session != current.Session || got.Generation != current.Generation ||
					!tc.owed && got.State != supervise.StateLaunching ||
					tc.owed && (got.State != supervise.StateQueued || !got.BootRelaunchOwed) || got.Locator != nil {
					t.Fatalf("a claim that launches the captured session again must hold the captured launch for the process that resumes it: "+
						"launch %+v (found %t, %v), claim %+v, starts %d, imports %d", held, found, err, got, starts(), imports.Load())
				}
				if !tc.registers {
					return
				}
				if !tc.owed {
					if released, err := machine.ReleaseUnfinishedLaunch(ctx); err != nil || !released {
						t.Fatalf("the boot requeues the unfinished launch it owes again: %t, %v", released, err)
					}
				}
				relaunch := supervise.RequestSpawn{Claim: owner.Token, Unfinished: true, UnfinishedGeneration: new(current.Generation)}
				if err := machine.Handle(ctx, relaunch); err != nil && !errors.Is(err, supervise.ErrLaunchWaits) || starts() != 0 {
					t.Fatalf("the boot's relaunch must leave the claim to the task custody that holds the captured launch: %v, starts %d",
						err, starts())
				}
				client.holdsCaptured = true
				snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: owner.Generation, Session: owner.Session,
					Agent: string(owner.Token), BindingID: binding, Placement: importedPlace}}
				boots, unknown := forecastStarts(t)
				if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
					t.Fatalf("roster pass that resumes the captured session on the held launch: %v", err)
				}
				snapshot.Attempts[0].Launches[0].Placement = client.placement
				snapshot.Attempts[0].Launches[0].ReportWriteRoute = report.DurableWriteRoute
				if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
					t.Fatalf("roster pass after Dispatch placed the captured launch: %v", err)
				}
				kept, found, err := st.LatestTaskLaunch(ctx, owner.Issue, "build", custodyTestAttempt)
				got = machine.Claim()
				resumes := r.rt.CallsOf("Resume")
				if err != nil || !found || kept.TaskLaunch != held.TaskLaunch || kept.Claim != owner.Token || kept.Session != owner.Session ||
					kept.EndedAt != nil || got.Generation != current.Generation+1 || kept.ProcessGeneration != got.Generation ||
					got.Session != owner.Session || got.Locator == nil || imports.Load() != 1 || starts() != 1 || len(resumes) != 1 ||
					resumes[0].Spec.ResumeSessionID != owner.Session || client.retired || client.confirmations == 0 {
					t.Fatalf("the roster must resume the captured session once, on the launch the import held: "+
						"held %+v, kept %+v (found %t, %v), claim %+v, starts %d, resumes %d, retired %t, confirmations %d, imports %d",
						held, kept, found, err, got, starts(), len(resumes), client.retired, client.confirmations, imports.Load())
				}
				if rosterStarts := found && kept.Claim == owner.Token; boots != rosterStarts || unknown != "" {
					t.Fatalf("the release's forecast of the next boot (%t, %q) must match the roster, which gave the claim the task: %t",
						boots, unknown, rosterStarts)
				}
				return
			}
			if tc.live == "held" {
				for range 2 {
					if err := w.prepareTaskWorkflow(ctx, owner.Issue); err != nil {
						t.Fatalf("import the captured launch while its claim runs the captured process: %v", err)
					}
				}
				held, found, err := st.LatestTaskLaunch(ctx, owner.Issue, "build", custodyTestAttempt)
				got := machine.Claim()
				if err != nil || !found || held.Launch != owner.Generation || held.Claim != owner.Token || held.Session != owner.Session ||
					held.BindingID != binding || held.ProcessGeneration != current.Generation || held.ProcessLocator == nil ||
					held.ProcessLocator.Claim != current.Locator.Claim || held.ProcessLocator.Incarnation != current.Locator.Incarnation ||
					held.EndedAt != nil || imports.Load() != 1 || starts() != 0 || got.Generation != current.Generation || got.Locator == nil {
					t.Fatalf("a claim that runs the captured process must keep the captured launch bound to that process; the "+
						"import binds a held launch only to a process at the captured generation, and holds it unbound, at process "+
						"generation 0, where the claim runs the captured session at a later generation: launch %+v (found %t, %v), "+
						"claim %+v, starts %d, imports %d",
						held, found, err, got, starts(), imports.Load())
				}
				return
			}
			if tc.live == "advanced" {
				for range 2 {
					if err := w.prepareTaskWorkflow(ctx, owner.Issue); err != nil {
						t.Fatalf("import the captured launch while its claim runs the captured session again: %v", err)
					}
				}
				imported, found, err := st.LatestTaskLaunch(ctx, owner.Issue, "build", custodyTestAttempt)
				got := machine.Claim()
				if err != nil || !found || imported.Launch != owner.Generation || imported.Claim != owner.Token ||
					imported.Session != owner.Session || imported.BindingID != binding || imported.ProcessGeneration != 0 ||
					imported.ProcessLocator != nil || imported.EndedAt != nil || imports.Load() != 1 || starts() != 0 ||
					got.Session != current.Session || got.Generation != current.Generation || got.State != current.State ||
					got.ProjectReleaseStopped || got.Locator == nil || got.Locator.Incarnation != current.Locator.Incarnation {
					t.Fatalf("a claim that runs the captured session again at a later generation must hold the captured launch "+
						"open for that process: launch %+v (found %t, %v), claim %+v, starts %d, imports %d",
						imported, found, err, got, starts(), imports.Load())
				}
				client.holdsCaptured = true
				snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: owner.Generation, Session: owner.Session,
					Agent: string(owner.Token), BindingID: binding, Placement: importedPlace}}
				boots, unknown := forecastStarts(t)
				if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
					t.Fatalf("roster pass after the import: %v", err)
				}
				snapshot.Attempts[0].Launches[0].Placement = client.placement
				snapshot.Attempts[0].Launches[0].ReportWriteRoute = report.DurableWriteRoute
				if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
					t.Fatalf("roster pass after Dispatch placed the captured launch: %v", err)
				}
				kept, found, err := st.LatestTaskLaunch(ctx, owner.Issue, "build", custodyTestAttempt)
				got = machine.Claim()
				if err != nil || !found || kept.TaskLaunch != imported.TaskLaunch || kept.Claim != owner.Token ||
					kept.Session != current.Session || kept.ProcessGeneration != current.Generation || kept.EndedAt != nil ||
					imports.Load() != 1 || starts() != 0 || client.retired || client.confirmations != 1 ||
					got.Session != current.Session || got.Generation != current.Generation ||
					got.Pending == nil || got.Pending.TaskLaunch == nil || *got.Pending.TaskLaunch != kept.TaskLaunch {
					t.Fatalf("the live claim must take the captured launch it runs again, with no second start: "+
						"captured %+v, kept %+v (found %t, %v), claim pending %+v, starts %d, retired %t, confirmations %d, imports %d",
						imported, kept, found, err, got.Pending, starts(), client.retired, client.confirmations, imports.Load())
				}
				if rosterStarts := found && kept.Claim == owner.Token; boots != rosterStarts || unknown != "" {
					t.Fatalf("the release's forecast of the next boot (%t, %q) must match the roster, which gave the claim the task: %t",
						boots, unknown, rosterStarts)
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
				boots, unknown := forecastStarts(t)
				for pass := range 2 {
					if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
						t.Fatalf("roster pass %d after the import: %v", pass, err)
					}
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
				if rosterStarts := found && next.Claim == owner.Token; boots != rosterStarts || unknown != "" {
					t.Fatalf("the release's forecast of the next boot (%t, %q) must match the roster, which gave the claim the task: %t",
						boots, unknown, rosterStarts)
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
				if _, err := store.CompleteTaskWorkflowImportCustody(ctx, st.Pool(), owner.Issue, id, nil, nil); err != nil {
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
			if boots, unknown := forecastStarts(t); boots || unknown == "" {
				t.Fatalf("the release must report the start of an architect whose task import is pending as not known: %t, %q", boots, unknown)
			}
			messenger := &outbox{pool: st.Pool(), records: record.NewStore(), dispatchProject: "LEGION", taskStore: st, now: time.Now,
				log: quietLogger(), supervisor: r.sup, dispatch: releasedImportForecastClient{releasedImportRosterClient: client, snapshot: snapshot}}
			if waited := messenger.awaitsBootStart(ctx, machine.View(), "the role message"); waited != nil {
				t.Fatalf("a message to an architect whose task import is pending waits for a start the release reports as not known: %v", waited)
			}
			if tc.unproved != "" {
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
			switch tc.admission {
			case "":
				if !boots || unknown != "" {
					t.Fatalf("the release must forecast the roster's start of the imported architect: %t, %q", boots, unknown)
				}
			case "waits":
				if boots || !strings.Contains(unknown, "admission") {
					t.Fatalf("the release must report the start of an architect whose issue waits for admission as not known: %t, %q", boots, unknown)
				}
			default:
				if boots || unknown != "" {
					t.Fatalf("the release forecasts a start of the architect of an issue admission does not hold: %t, %q", boots, unknown)
				}
			}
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
	releaser.stopAndDelete(ctx, run, inventory[0])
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
	if ended.IsZero() {
		return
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
	holdsCaptured bool
	confirmations int
	placement     *report.Placement
}

func (c *releasedImportRosterClient) RetireReportLaunch(ctx context.Context, issue, attempt string, number uint64) (report.Retirement, error) {
	if c.holdsCaptured {
		c.retired = true
		return report.Retirement{}, fmt.Errorf("retire launch %d of %s attempt %s, which the live claim holds", number, issue, attempt)
	}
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
	if c.holdsCaptured {
		if err != nil || !found || next.Claim != c.claim || next.Launch != number || number != c.generation || next.EndedAt != nil ||
			binding.TeamRun != c.team || binding.BindingID != c.oldBinding || binding.ReadinessRevision != 6 || c.retired {
			return report.Confirmation{}, fmt.Errorf("confirm launch %d other than the held captured launch: %+v, found %t, %v", number, next, found, err)
		}
	} else if err != nil || !found || next.Claim != c.claim || next.Launch != number || number != c.generation+1 ||
		binding.TeamRun != c.team || binding.BindingID != next.BindingID || binding.BindingID == c.oldBinding ||
		binding.ReadinessRevision != 6 || !c.retired {
		return report.Confirmation{}, fmt.Errorf("confirm launch %d before exact retirement or reservation: %+v, found %t, %v", number, next, found, err)
	}
	c.confirmations++
	c.placement = &report.Placement{Workspace: "issue", PlaceKey: issue, Repository: binding.Repository}
	return report.Confirmation{Placement: c.placement, ReportWriteRoute: report.DurableWriteRoute}, nil
}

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

// TestAHeldImportOfAQueuedArchitectLeavesItsOneStartToTheRoster imports the open run of a root architect that the
// daemon stopped: queued on its kept session, with no process and no release's mark, and no project release after its
// launch lists it. The import holds the captured launch for the claim, and since the claim has no process at the
// captured generation, it records the launch at process generation 0. The release's forecast reads that launch as the
// roster does: the next boot starts the architect, and nothing about the start is unknown. The boot's release restart
// leaves the claim to task custody, and the roster resumes the kept session once, on the same launch, so the architect
// keeps its task.
func TestAHeldImportOfAQueuedArchitectLeavesItsOneStartToTheRoster(t *testing.T) {
	t.Parallel()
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
	owner.ProjectReleaseStopped = false
	if _, err := st.OpenTreeLifecycle(ctx, r.project, owner.Tree, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, owner.Issue); err != nil {
		t.Fatal(err)
	}
	live := owner
	live.State = supervise.StateIdle
	live.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: owner.Token, Incarnation: "1234:5678",
		Tmux: &runtime.TmuxLocator{Window: "@101", Pane: "%101"}}
	machine, _, err := createPinnedForTest(t, r.sup, ctx, live)
	if err != nil {
		t.Fatal(err)
	}
	if err := machine.Handle(ctx, supervise.RequestStop{Claim: owner.Token, By: supervise.AskedByDaemon}); err != nil {
		t.Fatal(err)
	}
	stopped, found, err := st.ReadClaim(ctx, owner.Token)
	if err != nil || !found || stopped.State != supervise.StateQueued || stopped.ProjectReleaseStopped || stopped.Locator != nil ||
		stopped.Generation != owner.Generation || stopped.Session != owner.Session || stopped.StopHolds() {
		t.Fatalf("the premise: the daemon's stop leaves the architect queued on its kept session with no process, no mark and no held stop: %+v, found %t, %v",
			stopped, found, err)
	}

	const repository = "acme/widgets"
	const id = "7d0c9a4e-51b2-4f6a-8e3d-2c1b0a9f8e7d"
	const binding = "c4e5f6a7-b8c9-4d0e-9f1a-2b3c4d5e6f70"
	team, err := store.ReserveImportedTaskTeam(ctx, st.Pool(), owner.Issue)
	if err != nil {
		t.Fatal(err)
	}
	legacy := fmt.Sprintf(`{
		"claims":[{"token":%q,"role":%q,"state":"queued","session":%q,"generation":%d}],
		"runs":[{"task":"build","kind":"step","run":"open","generation":1,"entry":7,
			"role":"implementer","claim":%q,"record":{"id":%q}}]
	}`, owner.Token, owner.Role, owner.Session, owner.Generation, owner.Token, custodyTestAttempt)
	payload := fmt.Sprintf(`{"import_id":%q,"plan":{"id":%q,"generation":1,
		"tasks":[{"id":"build","block_id":"build","role":"implementer","agent_key":"owner","repository":%q}]},
		"attempts":[{"id":%q,"task":"build","team_run":%q,"current":true,
			"launches":[{"number":%d,"session":%q,"agent_key":%q,"binding_id":%q,"retired":false}]}]}`,
		id, id, repository, custodyTestAttempt, team, owner.Generation, owner.Session, owner.Token, binding)
	if _, err := st.Pool().Exec(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, payload)
		values ($1, 'LEGION', $2::uuid, 1, '[]', $3::jsonb, $4::jsonb)`, owner.Issue, id, legacy, payload); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into processed_events (source, event_id, processed_at) values ($1, $2, $3)`,
		terminalSource, launchEventID(owner.Token, owner.Generation), time.Now().Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	var imports atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPut || req.URL.Path != "/api/v2/issues/"+owner.Issue+"/workflow/import" {
			http.NotFound(w, req)
			return
		}
		imports.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(dispatch.TaskWorkflowImportReceipt{ID: id, Plan: id})
	}))
	t.Cleanup(server.Close)
	client := &heldImportRosterClient{HTTPClient: dispatch.New(server.URL, api.DaemonAPIVersion(), nil), team: team, binding: binding}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project,
		log: quietLogger(), outbox: &outbox{supervisor: r.sup}}
	w.overSupervisor.Store(r.sup)
	starts := func() int { return len(r.rt.CallsOf("Spawn")) + len(r.rt.CallsOf("Resume")) }
	task := dispatch.WorkflowTask{ID: "build", Role: "implementer", Agent: "owner", Repository: repository}
	slot := dispatch.WorkflowTaskSlot{ID: task.ID, Key: "build", TeamRun: team, Attempt: custodyTestAttempt, LaunchReady: true,
		ReadinessRevision: 6}
	snapshot := dispatch.WorkflowSnapshot{Issue: owner.Issue, Project: "LEGION", Status: "in_progress", Revision: 1, Open: true,
		Labeled: true, Repository: new(repository), Plan: &dispatch.WorkflowPlan{ID: id, Tasks: []dispatch.WorkflowTask{task}},
		Tasks: []dispatch.WorkflowTaskSlot{slot}, Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "build",
			TeamRun: team, Current: true, PlanID: id, Definition: task, Launches: []dispatch.WorkflowLaunch{{Number: owner.Generation,
				Session: owner.Session, Agent: string(owner.Token), BindingID: binding}}}}}

	for range 2 {
		if err := w.prepareTaskWorkflow(ctx, owner.Issue); err != nil {
			t.Fatalf("import the architect's open run: %v", err)
		}
	}
	if got := imports.Load(); got != 1 {
		t.Fatalf("writes of the import = %d, want one", got)
	}
	held, found, err := st.LatestTaskLaunch(ctx, owner.Issue, "build", custodyTestAttempt)
	if err != nil || !found || held.Launch != owner.Generation || held.Claim != owner.Token || held.Session != owner.Session ||
		held.BindingID != binding || held.ProcessGeneration != 0 || held.ProcessLocator != nil || held.EndedAt != nil {
		t.Fatalf("the premise: the import holds the captured launch for the architect at process generation 0, with no process and no end: %+v, found %t, %v",
			held, found, err)
	}
	if pending, err := pendingArchitectTaskImport(ctx, st, machine.Claim()); err != nil || pending {
		t.Fatalf("the finished import still holds the architect's start: pending %t, %v", pending, err)
	}

	forecaster := &outbox{pool: st.Pool(), records: record.NewStore(), dispatchProject: "LEGION", taskStore: st, now: time.Now,
		log: quietLogger(), dispatch: heldImportForecastClient{heldImportRosterClient: client, snapshot: snapshot}}
	forecast, err := forecaster.bootLeaves(ctx, []store.ProjectReleaseClaim{{Token: owner.Token, Tree: owner.Tree,
		Issue: owner.Issue, Role: owner.Role, Session: owner.Session, State: supervise.StateWorking}})
	if err != nil {
		t.Fatalf("forecast the next boot's start of the architect: %v", err)
	}
	if boots, unknown := forecast.starts(owner.Token); !boots || unknown != "" {
		t.Fatalf("the release must forecast the roster's start of the architect whose held launch records no process: %t, %q", boots, unknown)
	}

	restart := supervise.RequestSpawn{Claim: owner.Token, ReleaseStart: &supervise.ReleaseStart{Generation: 0, Row: 12}}
	if err := machine.Handle(ctx, restart); err != nil && !errors.Is(err, supervise.ErrLaunchWaits) || starts() != 0 {
		t.Fatalf("the boot's release restart must leave the architect to task custody: %v, starts %d", err, starts())
	}
	if err := w.applyTaskSnapshot(ctx, snapshot, nil, nil); err != nil {
		t.Fatalf("resume the architect's held task: %v", err)
	}
	snapshot.Attempts[0].Launches[0].Placement, snapshot.Attempts[0].Launches[0].ReportWriteRoute = client.placement, report.DurableWriteRoute
	if err := w.applyTaskSnapshot(ctx, snapshot, nil, nil); err != nil {
		t.Fatalf("read the task again while the architect registers: %v", err)
	}
	if err := machine.Handle(ctx, restart); err != nil {
		t.Fatalf("repeat the boot's release restart: %v", err)
	}
	bound, found, err := st.LatestTaskLaunch(ctx, owner.Issue, "build", custodyTestAttempt)
	got := machine.Claim()
	resumes := r.rt.CallsOf("Resume")
	if err != nil || !found || bound.TaskLaunch != held.TaskLaunch || bound.BindingID != binding || bound.Claim != owner.Token ||
		bound.Session != owner.Session || bound.EndedAt != nil || got.Generation != owner.Generation+1 ||
		bound.ProcessGeneration != got.Generation || got.Session != owner.Session || got.Locator == nil || starts() != 1 ||
		len(resumes) != 1 || resumes[0].Spec.ResumeSessionID != owner.Session || client.retired != 0 || len(client.confirmed) == 0 {
		t.Fatalf("the roster must resume the kept session once, on the held launch: launch %+v (found %t, %v), claim %+v, starts %d, retired %d, confirmed %v",
			bound, found, err, got, starts(), client.retired, client.confirmed)
	}
	for _, confirmed := range client.confirmed {
		if confirmed != held.Launch {
			t.Fatalf("the roster confirmed launches %v, want only the held launch %d", client.confirmed, held.Launch)
		}
	}
}

type heldImportRosterClient struct {
	*dispatch.HTTPClient
	team      string
	binding   string
	retired   int
	confirmed []uint64
	placement *report.Placement
}

func (c *heldImportRosterClient) RetireReportLaunch(_ context.Context, issue, attempt string, number uint64) (report.Retirement, error) {
	c.retired++
	return report.Retirement{}, fmt.Errorf("retire launch %d of %s attempt %s, which the architect holds", number, issue, attempt)
}

func (c *heldImportRosterClient) ConfirmTaskLaunch(_ context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	if issue != custodyTestIssue || attempt != custodyTestAttempt || binding.TeamRun != c.team || binding.BindingID != c.binding {
		return report.Confirmation{}, fmt.Errorf("confirm launch %d of %s attempt %s with another binding: %+v", number, issue, attempt, binding)
	}
	c.confirmed = append(c.confirmed, number)
	c.placement = &report.Placement{Workspace: "issue", PlaceKey: issue, Repository: binding.Repository}
	return report.Confirmation{Placement: c.placement, ReportWriteRoute: report.DurableWriteRoute}, nil
}

type heldImportForecastClient struct {
	*heldImportRosterClient
	snapshot dispatch.WorkflowSnapshot
}

func (c heldImportForecastClient) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	return c.snapshot, nil
}

func (c heldImportForecastClient) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	return dispatch.Issue{Key: key, Project: c.snapshot.Project, Status: c.snapshot.Status, LastSeq: c.snapshot.Revision,
		HandedOver: c.snapshot.Labeled}, nil
}
