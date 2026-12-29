package daemon

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestTaskLaunchConfirmsRoleType(t *testing.T) {
	t.Parallel()
	const repository = "acme/widgets"
	const customRole, customType = "prober", "fuzzing"
	const oldSession = "ses-previous"
	const oldGeneration = 1
	const pull, merge = 42, "afc27ea4919b09d87d4eded8c9fd40ff2636f666"
	for _, tc := range []struct {
		name                           string
		role                           claim.Role
		leaseType, priorType, wantType string
		reuse, owner                   bool
	}{
		{name: "fresh-implementer", role: claim.RoleImplementer, wantType: "implementation"},
		{name: "fresh-tester", role: claim.RoleTester, wantType: "testing"},
		{name: "reused-implementer", role: claim.RoleImplementer, wantType: "implementation", reuse: true},
		{name: "reused-tester", role: claim.RoleTester, wantType: "testing", reuse: true},
		{name: "owner-implementer", role: claim.RoleImplementer, wantType: "implementation", owner: true, reuse: true},
		{name: "owner-acceptance", role: "acceptance", wantType: "review", owner: true, reuse: true},
		{name: "authored-production-tester", role: claim.RoleTester, leaseType: "production"},
		{name: "fresh-repository-role", role: customRole, wantType: customType},
		{name: "reused-repository-role", role: customRole, priorType: customType, wantType: customType, reuse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			r := newIssueRig(t)
			r.sup.store, r.sup.deps.Store = st, st
			r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
			stateDir := t.TempDir()
			composer, err := prompts.New(stateDir)
			if err != nil {
				t.Fatal(err)
			}
			r.sup.deps.Specs = specs{stateDir: stateDir, project: r.project, prompts: composer,
				repositoryRoles: func(context.Context, ghrepo.Repository, string) ([]stepplan.PlanRole, error) {
					return []stepplan.PlanRole{{Name: customRole, Type: customType, Prompt: "Fuzz the parser."}}, nil
				},
			}
			const dedicatedAgent = "same-worker"
			assignedAgent, agent, processRole := dedicatedAgent, dedicatedAgent, tc.role
			if tc.owner {
				assignedAgent, agent, processRole = "owner", string(claim.RoleArchitect), claim.RoleArchitect
			}
			definition := dispatch.WorkflowTask{ID: "work", Role: string(tc.role), Agent: assignedAgent, Repository: repository, Type: tc.leaseType}
			snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true}
			var wantPull int
			var wantRevision string
			if tc.leaseType == "production" {
				definition.ID, definition.PullRequest = "verify-deployment", pull
				snapshot.PullRequests = []dispatch.WorkflowPull{{Repository: repository, Number: pull,
					Head: "819d175de2086317629b607cb1a5481a5bbf8aef", Merge: merge, State: "merged", Base: "main", Protected: true}}
				wantPull, wantRevision = pull, merge
			}
			wantSession, wantSpawns := "", 1
			if tc.reuse {
				life, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
				if err != nil {
					t.Fatal(err)
				}
				worker, err := claim.AgentToken(r.project, custodyTestIssue, claim.Agent(agent))
				if err != nil {
					t.Fatal(err)
				}
				repo, err := ghrepo.Parse("working repository", repository)
				if err != nil {
					t.Fatal(err)
				}
				prior := supervise.Claim{Token: worker, Project: r.project, Issue: custodyTestIssue, Tree: custodyTestIssue, TreeEpoch: life.Epoch,
					Role: processRole, State: supervise.StateReady, Generation: oldGeneration, Session: oldSession, Locator: workingPane(worker),
					WorkingRepository: &repo, PluginContract: r.sup.deps.PluginContract,
					SessionRun: supervise.SessionRun{Role: processRole, Backend: runtime.BackendOmp, RoleType: tc.priorType}}
				r.conns.Register(worker, fake.NewConn())
				m, _, err := createPinnedForTest(t, r.sup, ctx, prior)
				if err != nil {
					t.Fatal(err)
				}
				previous := definition
				previous.ID = "previous"
				placement := &report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: repository}
				snapshot.Attempts = append(snapshot.Attempts, recordReadyTaskLaunch(t, st, m.Claim(), previous, placement))
				wantSession, wantSpawns = oldSession, 0
			}
			const revision = 6
			take, err := st.ReserveTaskTake(ctx, custodyTestIssue, definition.ID, revision)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
				t.Fatal(err)
			}
			snapshot.Attempts = append(snapshot.Attempts, dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: definition.ID,
				TeamRun: take.TeamRun, Definition: definition, Current: true})
			slot := dispatch.WorkflowTaskSlot{Key: definition.ID, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: revision}
			client := &taskRoleTypeConfirmation{taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: revision}}
			w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project, outbox: &outbox{supervisor: r.sup}}
			if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
				t.Fatalf("launch the selected %s task: %v", tc.role, err)
			}
			launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, definition.ID, custodyTestAttempt)
			if err != nil || !found || launch.ProcessGeneration == 0 || launch.Session != wantSession ||
				tc.reuse && launch.ProcessGeneration != oldGeneration {
				t.Fatalf("saved launch = %+v, found %t, error %v, want a process bound to session %q", launch, found, err, wantSession)
			}
			if spawns, resumes, stops := len(r.rt.CallsOf("Spawn")), len(r.rt.CallsOf("Resume")), len(r.rt.CallsOf("Stop")); spawns != wantSpawns || resumes != 0 || stops != 0 {
				t.Fatalf("runtime saw %d spawns, %d resumes and %d stops, want %d spawns and no resumes or stops", spawns, resumes, stops, wantSpawns)
			}
			if len(client.bindings) == 0 {
				t.Fatal("the selected launch reached no accepted Dispatch confirmation")
			}
			if tc.owner && client.bindings[0].RoleType != tc.wantType {
				t.Errorf("the owner %s task first confirmed role type %q, want %q", tc.role, client.bindings[0].RoleType, tc.wantType)
			}
			var confirmedType string
			for _, binding := range client.bindings {
				if binding.BindingID != launch.BindingID || binding.Session != wantSession || binding.AgentKey != agent ||
					binding.Repository != repository || binding.PullRequest != wantPull || binding.Revision != wantRevision {
					t.Fatalf("confirmation %+v does not match the saved launch %s and its placement", binding, launch.BindingID)
				}
				if binding.RoleType != "" {
					confirmedType = binding.RoleType
					if confirmedType != tc.wantType {
						t.Errorf("confirmation sent role type %q for %s with task type %q, want %q", confirmedType, tc.role, tc.leaseType, tc.wantType)
					}
				}
			}
			if confirmedType == "" && tc.wantType != "" {
				t.Errorf("all confirmations sent a blank role type for %s, want %q", tc.role, tc.wantType)
			}
			t.Logf("Dispatch confirmation for %s on launch %d bound session %q with role type %q and task type %q",
				tc.role, launch.Launch, wantSession, confirmedType, tc.leaseType)
		})
	}
}

type taskRoleTypeConfirmation struct {
	taskConfirmationTestClient
	bindings []report.Binding
}

func (c *taskRoleTypeConfirmation) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	answer, err := c.taskConfirmationTestClient.ConfirmTaskLaunch(ctx, issue, attempt, number, binding)
	if err == nil {
		c.bindings = append(c.bindings, binding)
	}
	return answer, err
}
