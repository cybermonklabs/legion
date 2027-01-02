package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/prompts"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

const (
	bootStoreImportID       = "0b1f8d2e-6c3a-4f57-9e41-2a7d5c8b9f60"
	bootStoreQueuedDelivery = "c2a9e4b7-3d58-4f1a-8b6e-91f0d7a3c5e2"
)

// TestTaskLaunchReadsTheImportThroughTheBootStore builds the runtime as the task launch tests build it: a
// boot store and no other pool. A booted daemon holds one store for both, so the launch reads the issue's
// task workflow import through that store. The earlier release queued this attempt's start for its own
// claim, so the launch is reserved for that claim. Without the import the same launch goes to the task
// agent's claim.
func TestTaskLaunchReadsTheImportThroughTheBootStore(t *testing.T) {
	t.Parallel()
	queued := mustClaimToken(t, custodyTestIssue, claim.RoleImplementer)
	t.Run("imported queued start", func(t *testing.T) {
		t.Parallel()
		st, launch := launchOnTheBootStoreAlone(t, queued, true)
		if launch.Claim != queued {
			t.Fatalf("the launch was reserved for claim %s, want %s, whose start the imported task workflow queued", launch.Claim, queued)
		}
		if _, found, err := st.ReadClaim(t.Context(), queued); err != nil || !found {
			t.Fatalf("the queued claim %s was not admitted for the launch: found %t, %v", queued, found, err)
		}
	})
	t.Run("no import", func(t *testing.T) {
		t.Parallel()
		st, launch := launchOnTheBootStoreAlone(t, queued, false)
		// The attempt names no agent, so the task agent is "task-" and the first 12 bytes of the
		// SHA-256 of the task key in hex. That name is a valid role name, so the claim uses it as is.
		sum := sha256.Sum256([]byte("build"))
		want, err := claim.AgentToken("legion", custodyTestIssue, claim.Agent(fmt.Sprintf("task-%x", sum[:12])))
		if err != nil {
			t.Fatal(err)
		}
		if launch.Claim != want || launch.Claim == queued {
			t.Fatalf("without an import the launch was reserved for claim %s, want the task agent's claim %s", launch.Claim, want)
		}
		if _, found, err := st.ReadClaim(t.Context(), queued); err != nil || found {
			t.Fatalf("without an import the launch admitted claim %s: found %t, %v", queued, found, err)
		}
	})
}

func launchOnTheBootStoreAlone(t *testing.T, queued claim.Token, imported bool) (*store.Store, store.SavedTaskLaunch) {
	t.Helper()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	if imported {
		recordImportedQueuedStart(t, st, queued, claim.RoleImplementer, take.TeamRun)
	}
	client := &taskConfirmationTestClient{team: take.TeamRun}
	w := &workflowRuntime{bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun, Current: true,
			Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer"}}}}
	slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	func() {
		defer func() {
			if p := recover(); p != nil {
				t.Fatalf("the launch on a runtime that holds only the boot store panicked: %v", p)
			}
		}()
		if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
			t.Fatalf("launch the selected task: %v", err)
		}
	}()
	launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "build", custodyTestAttempt)
	if err != nil || !found || launch.Launch != 1 || launch.TeamRun != take.TeamRun || launch.BindingID == "" || launch.ProcessGeneration != 0 {
		t.Fatalf("the launch reservation = %+v, found %t, %v; want launch 1 of team run %s with a binding and no process", launch, found, err, take.TeamRun)
	}
	if spawns := len(r.rt.CallsOf("Spawn")); client.confirmations != 0 || spawns != 0 {
		t.Fatalf("the refused confirmation counted %d confirmations and started %d processes, want none", client.confirmations, spawns)
	}
	admitted, found, err := st.ReadClaim(ctx, launch.Claim)
	if err != nil || !found || admitted.Token != launch.Claim || admitted.Issue != custodyTestIssue || admitted.Role != claim.RoleImplementer {
		t.Fatalf("the admitted claim of the launch = %+v, found %t, %v; want %s of %s as the implementer", admitted, found, err, launch.Claim, custodyTestIssue)
	}
	return st, launch
}

// An earlier release queued this attempt's start for its own claim, and that claim has failed since. Only
// the first launch of an attempt the daemon took itself queues a failed claim again, so the imported start
// leaves it failed and starts no process.
func TestAnImportedQueuedStartLeavesItsFailedClaimFailed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	queued := mustClaimToken(t, custodyTestIssue, claim.RoleImplementer)
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	recordImportedQueuedStart(t, st, queued, claim.RoleImplementer, take.TeamRun)
	failed := supervise.Claim{Token: queued, Project: "legion", Issue: custodyTestIssue, Tree: custodyTestIssue,
		Role: claim.RoleImplementer, State: supervise.StateFailed, Generation: 1,
		Failure: "launch failures ran out", FailureCause: supervise.CauseDied, FailedAt: time.Now().UTC()}
	if _, err := st.PutClaim(ctx, failed); err != nil {
		t.Fatal(err)
	}
	w := &workflowRuntime{bootStore: st, dispatch: &taskConfirmationTestClient{team: take.TeamRun}, dispatchProject: "LEGION",
		projectID: "legion", outbox: &outbox{supervisor: r.sup}}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun, Current: true,
			Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer"}}}}
	slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	launchErr := w.launchSelectedTask(ctx, snapshot, slot)
	after, found, err := st.ReadClaim(ctx, queued)
	if err != nil || !found || after.State != supervise.StateFailed || after.Failure != failed.Failure {
		t.Fatalf("after the imported start (launch error %v) the claim is %s failing with %q, found %t, %v; want it failed as it was",
			launchErr, after.State, after.Failure, found, err)
	}
	if spawns := len(r.rt.CallsOf("Spawn")); spawns != 0 {
		t.Fatalf("the imported start of a failed claim started %d processes, want none", spawns)
	}
}

func recordImportedQueuedStart(t *testing.T, st *store.Store, queued claim.Token, role claim.Role, team string) {
	t.Helper()
	queuedAt := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)
	legacy := fmt.Sprintf(`{"runs":[{"generation":1,"task":"build","kind":"step","place":1,"starts":1,"entry":7,"claim":%q,`+
		`"role":%q,"run":"open","record":{"id":%q}}],"claims":[{"token":%q,"role":%q,"state":"queued","generation":1}],`+
		`"deliveries":[{"claim_token":%q,"delivery_id":%q,"generation":1,"entry":7,"role":%q,"plan_task":"build","queued_at":%q}]}`,
		queued, role, custodyTestAttempt, queued, role, queued, bootStoreQueuedDelivery, role, queuedAt)
	payload := fmt.Sprintf(`{"import_id":%q,"attempts":[{"id":%q,"task":"build","team_run":%q,"current":true}]}`,
		bootStoreImportID, custodyTestAttempt, team)
	tag, err := st.Pool().Exec(t.Context(), `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, payload, imported_at)
		values ($1, 'LEGION', $2, 1, '[]', $3::jsonb, $4::jsonb, now())`, custodyTestIssue, bootStoreImportID, legacy, payload)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record the imported task workflow that queued %s's start: %v", queued, err)
	}
	var source store.LegacyTaskSource
	stage, err := store.ReadTaskWorkflowImport(t.Context(), st.Pool(), custodyTestIssue)
	if err == nil && stage.Imported {
		err = json.Unmarshal(stage.Legacy, &source)
	}
	if err != nil || !stage.Imported {
		t.Fatalf("read back the recorded import: imported %t, %v", stage.Imported, err)
	}
	starts, err := source.QueuedTaskRuns(custodyTestIssue)
	if got := starts[custodyTestAttempt]; err != nil || len(starts) != 1 || got.ID != bootStoreQueuedDelivery || got.Claim != string(queued) {
		t.Fatalf("the recorded import queues %+v, %v; want delivery %s of %s for attempt %s", starts, err, bootStoreQueuedDelivery, queued, custodyTestAttempt)
	}
}

func TestTheImportedLaunchKeepsItsExistingTaskBranch(t *testing.T) {
	t.Parallel()
	const (
		branch = "legion/" + custodyTestIssue + ".build"
		head   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		repo   = "acme/widgets"
	)
	ctx := t.Context()
	const team = "91ee8f51-4dcd-4e38-8583-7471d86ba08f"
	st := taskCustodyTestStore(t)
	worker := mustClaimToken(t, custodyTestIssue, claim.RoleImplementer)
	execution := supervise.Claim{Token: worker, Project: "legion", Issue: custodyTestIssue, Tree: custodyTestIssue, Role: claim.RoleImplementer}
	w := &workflowRuntime{bootStore: st}
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	factory := specs{runtimeName: "tmux", hostWorkspaces: true, stateDir: t.TempDir(), project: "legion", prompts: composer}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue}
	old := store.LegacyTaskRun{Generation: 1, Task: "build", Kind: "step", Place: 1, StartCommit: head,
		Starts: 1, Claim: string(worker), Role: "implementer", Branch: branch, State: "open"}
	withoutHead := old
	withoutHead.Starts, withoutHead.StartCommit = 2, ""
	source := legacyTaskWorkflow{LegacyTaskSource: store.LegacyTaskSource{Runs: []store.LegacyTaskRun{old, withoutHead}}}
	input := dispatch.TaskWorkflowImport{ID: bootStoreImportID,
		Plan: &dispatch.TaskImportPlan{WorkflowPlan: dispatch.WorkflowPlan{ID: bootStoreImportID, Generation: 1}}}
	for _, run := range source.Runs {
		place := source.placement(custodyTestIssue, legacyTaskDefinition{}, run)
		place.Repository = repo
		input.Attempts = append(input.Attempts, dispatch.TaskImportAttempt{
			ID: run.ID(custodyTestIssue), Task: "build", TeamRun: team, Current: true,
			Launches: []dispatch.TaskImportLaunch{{BindingID: bootStoreQueuedDelivery, WorkflowLaunch: dispatch.WorkflowLaunch{
				Number: 1, Agent: string(worker), Placement: place,
			}}},
		})
	}
	recordSealedTaskWorkspaceImport(t, st, source, input)
	for _, row := range []struct {
		name, attempt, key, revision string
		imported                     bool
	}{
		{"recorded starting commit", old.ID(custodyTestIssue), branch, head, true},
		{"missing starting commit", withoutHead.ID(custodyTestIssue), branch, "", true},
		{"native branch-like key", custodyTestAttempt, custodyTestIssue + "/" + branch, head, false},
		{"native exact branch text", custodyTestAttempt, branch, head, false},
		{"retained task with a different key", old.ID(custodyTestIssue), "legion/" + custodyTestIssue + ".another", head, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			attempt := dispatch.WorkflowAttempt{ID: row.attempt, Task: "build", TeamRun: team,
				PlanID: bootStoreImportID, Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer"}}
			place := report.Placement{Workspace: "worktree", PlaceKey: row.key, Revision: row.revision, Repository: repo}
			launch, err := w.selectedTaskLaunchSpec(ctx, snapshot, attempt, custodyTestIssue, place)
			if err != nil {
				t.Fatal(err)
			}
			spawn, err := factory.workerSpawnSpec(withTaskLaunch(ctx, launch), execution)
			if err != nil {
				t.Fatal(err)
			}
			if spawn.TaskWorktree == nil || spawn.TaskWorktree.Revision != row.revision || spawn.ReviewHead != row.revision {
				t.Fatalf("got worktree %+v and review revision %q, want the confirmed revision %q", spawn.TaskWorktree, spawn.ReviewHead, row.revision)
			}
			if name := spawn.TaskWorktree.Name; row.imported && name != branch || !row.imported &&
				(name == row.key || name == branch || name == claim.IssueBranch(custodyTestIssue)) {
				t.Fatalf("got %q for place key %q, imported=%t, existing branch=%q", name, row.key, row.imported, branch)
			}
		})
	}
}

func TestImportedPullLaunchWithNoRecordedStartReachesConfirmation(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		sealed       bool
		matchBinding bool
		podRuntime   bool
		worktrees    bool
	}{
		{name: "sealed retained pull", sealed: true, matchBinding: true},
		{name: "sealed retained pull with an older Sandbox runtime", sealed: true, matchBinding: true, podRuntime: true},
		{name: "sealed retained pull with an assigned-worktree Sandbox", sealed: true, matchBinding: true, podRuntime: true, worktrees: true},
		{name: "different binding", sealed: true},
		{name: "native pull"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st, rig := taskCustodyTestStore(t), newIssueRig(t)
			rig.sup.store, rig.sup.deps.Store = st, st
			if row.podRuntime {
				pod := productionPodRuntime{Runtime: rig.rt, startPod: newProductionPod}
				rig.sup.deps.Runtime = &pod
				if row.worktrees {
					rig.sup.deps.Runtime = &assignedTaskPodRuntime{pod}
				}
			}
			rig.sup.deps.Specs = custodyPlacementSpecs{}
			const task, repo, pull = "build", "acme/widgets", 41
			worker := mustClaimToken(t, custodyTestIssue, claim.RoleImplementer)
			take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task, 5)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
				t.Fatal(err)
			}
			binding, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{
				Issue: custodyTestIssue, Task: task, Attempt: custodyTestAttempt, Launch: 1,
			}, take.TeamRun, worker)
			if err != nil {
				t.Fatal(err)
			}
			run := store.LegacyTaskRun{Generation: 1, Task: task, Place: 1, Kind: "step", Starts: 1, Role: "implementer",
				Branch: claim.TaskBranch(custodyTestIssue, task), State: "open", Claim: string(worker), PRRepo: repo, PRNumber: pull}
			run.Record.ID = custodyTestAttempt
			source := legacyTaskWorkflow{LegacyTaskSource: store.LegacyTaskSource{Runs: []store.LegacyTaskRun{run}}}
			placement := source.placement(custodyTestIssue, legacyTaskDefinition{}, run)
			prior := dispatch.WorkflowLaunch{Number: 1, Agent: string(worker), Placement: placement}
			if row.sealed {
				sealedID := binding.BindingID
				if !row.matchBinding {
					sealedID = bootStoreQueuedDelivery
				}
				recordSealedTaskWorkspaceImport(t, st, source, dispatch.TaskWorkflowImport{ID: bootStoreImportID,
					Plan: &dispatch.TaskImportPlan{WorkflowPlan: dispatch.WorkflowPlan{ID: bootStoreImportID, Generation: 1}},
					Attempts: []dispatch.TaskImportAttempt{{ID: custodyTestAttempt, Task: task, TeamRun: take.TeamRun, Current: true,
						Launches: []dispatch.TaskImportLaunch{{BindingID: sealedID, WorkflowLaunch: prior}},
					}},
				})
			}
			client := &importedPullPlacementClient{
				taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6},
				placement:                  *placement, bindingID: binding.BindingID,
			}
			w := &workflowRuntime{bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion",
				outbox: &outbox{supervisor: rig.sup}}
			attempt := dispatch.WorkflowAttempt{ID: custodyTestAttempt, Task: task, TaskKey: task, TeamRun: take.TeamRun,
				PlanID: bootStoreImportID, Current: true, Launches: []dispatch.WorkflowLaunch{prior},
				Definition: dispatch.WorkflowTask{ID: task, Role: "implementer"}}
			snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
				Attempts: []dispatch.WorkflowAttempt{attempt}}
			slot := dispatch.WorkflowTaskSlot{Key: task, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
			if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
				t.Fatal(err)
			}
			spawns := len(rig.rt.CallsOf("Spawn"))
			if row.matchBinding && (!row.podRuntime || row.worktrees) {
				if client.confirmations == 0 || spawns != 1 {
					t.Fatalf("the retained pull reached %d confirmations and %d spawns, want a confirmed launch", client.confirmations, spawns)
				}
				replacement := binding
				replacement.Launch, replacement.BindingID = 2, bootStoreQueuedDelivery
				pullBinding := report.Binding{Repository: repo, PullRequest: pull}
				allowed, err := w.revisionlessImportedPull(ctx, snapshot, attempt, custodyTestIssue, replacement, pullBinding)
				if err != nil || !allowed {
					t.Fatalf("the previous stored binding did not establish the retained pull for the replacement: %v", err)
				}
				prior.Number = replacement.Launch
				attempt.Launches = append(attempt.Launches, prior)
				allowed, err = w.revisionlessImportedPull(ctx, snapshot, attempt, custodyTestIssue, replacement, pullBinding)
				if err != nil || !allowed {
					t.Fatalf("the replacement kept the same imported pull and worktree but its new binding could not register: %v", err)
				}
			} else if client.confirmations != 0 || spawns != 0 {
				t.Fatalf("the unproved pull reached %d confirmations and %d spawns", client.confirmations, spawns)
			}
		})
	}
}

type assignedTaskPodRuntime struct{ productionPodRuntime }

func (*assignedTaskPodRuntime) SupportsTaskWorktrees() bool { return true }

func TestTmuxRevisionlessImportRetiresWithoutChargingWorker(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, rig := taskCustodyTestStore(t), newIssueRig(t)
	const task, repo, pull = "legacy-copy", "acme/widgets", 41
	layout := fixturegit.NewIssueLayout(t, claim.IssueBranch(custodyTestIssue), strings.ToLower(custodyTestIssue))
	stateDir := filepath.Join(layout.Root, "state")
	repository := ghrepo.MustParse(repo)
	issue, err := workspace.Location(stateDir, repository, custodyTestIssue)
	if err != nil {
		t.Fatal(err)
	}
	branch := claim.TaskBranch(custodyTestIssue, task)
	copy, err := workspace.TaskLocation(issue, branch)
	if err != nil {
		t.Fatal(err)
	}
	layout.Do(layout.Clone, layout.JJ, "workspace", "add", copy.Dir, "--name", filepath.Base(copy.Dir), "-r", "main", "-R", layout.Clone)
	layout.Do(copy.Dir, "git", "switch", "-c", "retained-work")
	layout.Do(copy.Dir, "git", "commit", "--allow-empty", "-m", "retained local commit")
	head := layout.Do(copy.Dir, "git", "rev-parse", "HEAD")
	const dirty = "unsaved imported work\n"
	if err := os.WriteFile(filepath.Join(copy.Dir, "base.txt"), []byte(dirty), 0o600); err != nil {
		t.Fatal(err)
	}
	parked := filepath.Join(layout.Root, "parked-copy")
	if err := os.Rename(copy.Dir, parked); err != nil {
		t.Fatal(err)
	}
	composer, err := prompts.New(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	rig.sup.store, rig.sup.deps.Store, rig.sup.deps.Runtime = st, st, nativeTaskPlacementTmux(t, st, rig, layout, task)
	rig.sup.deps.Specs = specs{stateDir: stateDir, project: rig.project, runtimeName: "tmux", hostWorkspaces: true, prompts: composer,
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: repository, DefaultBranch: "main"}, nil
		}}
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	worker, err := claim.AgentToken(rig.project, custodyTestIssue, task)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{
		Issue: custodyTestIssue, Task: task, Attempt: custodyTestAttempt, Launch: 1,
	}, take.TeamRun, worker)
	if err != nil {
		t.Fatal(err)
	}
	worktree := "worktree"
	placement := report.Placement{Workspace: worktree, PlaceKey: branch, Repository: repo, PullRequest: pull}
	prior := dispatch.WorkflowLaunch{Number: 1, Agent: string(worker), Placement: &placement}
	recordSealedTaskWorkspaceImport(t, st, legacyTaskWorkflow{}, dispatch.TaskWorkflowImport{ID: bootStoreImportID,
		Plan: &dispatch.TaskImportPlan{WorkflowPlan: dispatch.WorkflowPlan{ID: bootStoreImportID, Generation: 1}},
		Attempts: []dispatch.TaskImportAttempt{{ID: custodyTestAttempt, Task: task, TeamRun: take.TeamRun, Current: true,
			Launches: []dispatch.TaskImportLaunch{{BindingID: binding.BindingID, WorkflowLaunch: prior}},
		}},
	})
	client := &nativeTaskPlacementClient{placements: map[string]report.Placement{custodyTestAttempt: placement}}
	w := &workflowRuntime{bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: rig.project,
		outbox: &outbox{supervisor: rig.sup}, log: quietLogger()}
	attempt := dispatch.WorkflowAttempt{ID: custodyTestAttempt, Task: task, TaskKey: task, TeamRun: take.TeamRun,
		PlanID: bootStoreImportID, Current: true, Launches: []dispatch.WorkflowLaunch{prior},
		Definition: dispatch.WorkflowTask{ID: task, Role: "implementer", Workspace: &worktree, Repository: repo}}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		PullRequests: []dispatch.WorkflowPull{{Repository: repo, Number: pull}}, Attempts: []dispatch.WorkflowAttempt{attempt}}
	slot := dispatch.WorkflowTaskSlot{Key: task, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	startErr := w.launchSelectedTask(ctx, snapshot, slot)
	stored, err := st.ReadTaskLaunch(ctx, binding.TaskLaunch, binding.TeamRun)
	if err != nil {
		t.Fatal(err)
	}
	c, found, err := st.ReadClaim(ctx, worker)
	if err != nil || !found {
		t.Fatalf("read claim %s: found=%t, %v", worker, found, err)
	}
	if startErr != nil || client.mismatch != task || stored.EndedAt == nil || stored.ProcessGeneration != 0 ||
		stored.ProcessLocator != nil || c.Locator != nil || c.Budgets != (supervise.Budgets{}) {
		t.Fatalf("missing revisionless checkout: error=%v retirement=%q ended=%t generation=%d pane=%v budget=%+v",
			startErr, client.mismatch, stored.EndedAt != nil, stored.ProcessGeneration, c.Locator, c.Budgets)
	}
	if _, err := os.Lstat(copy.Dir); !os.IsNotExist(err) {
		t.Fatalf("refusal changed the absent path %s: %v", copy.Dir, err)
	}
	if err := os.Rename(parked, copy.Dir); err != nil {
		t.Fatal(err)
	}
	snapshot.Attempts[0].Launches[0].Retired = true
	snapshot.Attempts[0].Launches[0].EndResult = report.CheckoutMismatch
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	latest, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, task, custodyTestAttempt)
	if err != nil || !found || latest.Launch != 2 || latest.ProcessGeneration == 0 {
		t.Fatalf("retry did not start a replacement on the retained copy: %+v, found=%t, %v", latest, found, err)
	}
	var started string
	testwait.WithinPolling(t, testwait.DefaultSpan, testwait.Poll, "the recovered pane to record its checkout", func() bool {
		data, _ := os.ReadFile(filepath.Join(layout.Root, string(worker)+".started"))
		started = string(data)
		return strings.Count(started, "\n") == 4
	})
	data, err := os.ReadFile(filepath.Join(copy.Dir, "base.txt"))
	if !strings.HasPrefix(started, copy.Dir+"\n"+head+"\n") || err != nil || string(data) != dirty {
		t.Fatalf("retry did not preserve the exact checkout's work: process %q, dirty file %q, %v", started, data, err)
	}
	t.Logf("retired missing launch and reopened %s at its unpushed %s", copy.Dir, head)
}

type importedPullPlacementClient struct {
	taskConfirmationTestClient
	placement report.Placement
	bindingID string
}

func (c *importedPullPlacementClient) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	if binding.BindingID != c.bindingID || binding.Repository != c.placement.Repository ||
		binding.PullRequest != c.placement.PullRequest || binding.Revision != c.placement.Revision {
		return report.Confirmation{}, &dispatch.Error{Status: http.StatusConflict}
	}
	confirmed, err := c.taskConfirmationTestClient.ConfirmTaskLaunch(ctx, issue, attempt, number, binding)
	if err == nil {
		confirmed.Placement = &c.placement
	}
	return confirmed, err
}

func recordSealedTaskWorkspaceImport(t *testing.T, st *store.Store, source legacyTaskWorkflow, input dispatch.TaskWorkflowImport) {
	t.Helper()
	legacy, err := json.Marshal(source.LegacyTaskSource)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(t.Context(), `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, payload, imported_at)
		values ($1, 'LEGION', $2, 1, '[]', $3::jsonb, $4::jsonb, now())`, custodyTestIssue, input.ID, legacy, payload); err != nil {
		t.Fatal(err)
	}
}
