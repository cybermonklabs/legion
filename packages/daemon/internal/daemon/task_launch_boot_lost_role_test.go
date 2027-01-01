package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	stepplan "github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/prompts"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

// The daemon boots again after the role of a later task left the repository, or its model left
// the deployment. The boot restores the running task, starts the other ready task, and fails the
// later task's launch alone. The reason goes to the issue's architect, and the controller gets no
// copy of it.
func TestABootWithoutALaterTasksRoleOrModelStartsTheOtherTasksAndTellsOnlyTheArchitect(t *testing.T) {
	t.Parallel()
	const listed, retired = "test-provider/listed", "test-provider/retired"
	const buildAttempt, testAttempt, checkAttempt = "00000000-0000-4000-8000-0000000000b1", "00000000-0000-4000-8000-0000000000b2", "00000000-0000-4000-8000-0000000000b3"
	for _, tc := range []struct {
		name                string
		later               dispatch.WorkflowTask
		before, after       []stepplan.PlanRole
		modelsAfter, reason string
	}{
		{name: "the later role left the repository",
			later:  dispatch.WorkflowTask{ID: "check", Role: "auditor"},
			before: []stepplan.PlanRole{{Name: "auditor", Type: stepplan.TypeTesting, Model: listed, Prompt: "Audit the build."}},
			reason: `task role "auditor" is undefined for ` + custodyTestIssue},
		{name: "the later role's model left the deployment",
			later:       dispatch.WorkflowTask{ID: "check", Role: "checker"},
			before:      []stepplan.PlanRole{{Name: "checker", Type: stepplan.TypeTesting, Model: retired, Prompt: "Check the build."}},
			after:       []stepplan.PlanRole{{Name: "checker", Type: stepplan.TypeTesting, Model: retired, Prompt: "Check the build."}},
			modelsAfter: listed,
			reason:      `task role "checker" uses unavailable model "` + retired + `"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			gated := taskImportGatedOutboxPool(t, st.Pool())
			r := newIssueRig(t)
			r.sup.store, r.sup.deps.Store = st, st
			r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
			r.sup.deps.Limits.LaunchFailures = 1
			stateDir := t.TempDir()
			composer, err := prompts.New(stateDir)
			if err != nil {
				t.Fatal(err)
			}
			deployment := func(models []string, roles []stepplan.PlanRole) specs {
				return specs{stateDir: stateDir, project: r.project, runtimeName: "tmux", prompts: composer, models: models,
					repository: func(context.Context, string) (launchRepository, error) {
						return launchRepository{Repo: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, nil
					},
					repositoryRoles: func(context.Context, ghrepo.Repository, string) ([]stepplan.PlanRole, error) { return roles, nil }}
			}
			after := []string{listed}
			if tc.modelsAfter == "" {
				after = []string{listed, retired}
			}
			r.sup.deps.Specs = deployment([]string{listed, retired}, tc.before)
			client := &bootRoleDispatch{}
			runtimeOn := func(sup *supervisor) *workflowRuntime {
				return &workflowRuntime{bootStore: st, pool: gated, records: record.NewStore(), dispatch: client, dispatchProject: "LEGION",
					projectID: r.project, outbox: &outbox{supervisor: sup}, limits: r.sup.deps.Limits, log: quietLogger()}
			}

			snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true}
			slots := map[string]dispatch.WorkflowTaskSlot{}
			for _, task := range []struct {
				attempt    string
				definition dispatch.WorkflowTask
			}{
				{buildAttempt, dispatch.WorkflowTask{ID: "build", Role: "implementer"}},
				{testAttempt, dispatch.WorkflowTask{ID: "test", Role: "tester"}},
				{checkAttempt, tc.later},
			} {
				take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task.definition.ID, 5)
				if err != nil {
					t.Fatal(err)
				}
				if err := st.RecordTaskTake(ctx, take, task.attempt); err != nil {
					t.Fatal(err)
				}
				snapshot.Attempts = append(snapshot.Attempts, dispatch.WorkflowAttempt{ID: task.attempt, TaskKey: task.definition.ID,
					TeamRun: take.TeamRun, Definition: task.definition, Current: true})
				slots[task.definition.ID] = dispatch.WorkflowTaskSlot{Key: task.definition.ID, TeamRun: take.TeamRun, Attempt: task.attempt,
					LaunchReady: true, ReadinessRevision: 6}
			}

			if err := runtimeOn(r.sup).launchSelectedTask(ctx, snapshot, slots["build"]); err != nil {
				t.Fatalf("start the implementer before the boot: %v", err)
			}
			built, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "build", buildAttempt)
			if err != nil || !found || built.ProcessGeneration == 0 || len(r.rt.CallsOf("Spawn")) != 1 {
				t.Fatalf("the implementer's launch before the boot = %+v (found %t, %v) after %d starts, want one process",
					built, found, err, len(r.rt.CallsOf("Spawn")))
			}
			running, found, err := st.ReadClaim(ctx, built.Claim)
			if err != nil || !found {
				t.Fatalf("read the implementer's claim before the boot: found %t, %v", found, err)
			}

			r.sup.stop()
			booted := newSupervisor(ctx, st, "legion", "LEGION", t.TempDir(), quietLogger())
			booted.deps = r.sup.deps
			booted.deps.Specs = deployment(after, tc.after)
			t.Cleanup(booted.stop)
			if _, err := booted.restore(ctx, []supervise.Claim{running}); err != nil {
				t.Fatalf("the boot without the later task's role or model failed: %v", err)
			}
			w := runtimeOn(booted)

			launched := w.launchSelectedTask(ctx, snapshot, slots["check"])
			refused, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "check", checkAttempt)
			if err != nil || !found {
				t.Fatalf("the later task has no launch (launch error %v): found %t, %v", launched, found, err)
			}
			failed, found, err := st.ReadClaim(ctx, refused.Claim)
			if err != nil || !found || failed.State != supervise.StateExhausted || failed.FailureCause != supervise.CauseLaunchRefused ||
				!strings.Contains(failed.Failure, tc.reason) || len(r.rt.CallsOf("Spawn")) != 1 {
				t.Fatalf("the later task's launch left claim %+v (found %t, %v) after %d starts, launch error %v; want it exhausted before any process as launch_refused naming %q",
					failed, found, err, len(r.rt.CallsOf("Spawn")), launched, tc.reason)
			}
			for _, key := range []string{"test", "build", "check"} {
				if err := w.launchSelectedTask(ctx, snapshot, slots[key]); err != nil {
					t.Fatalf("reconcile task %s after the boot: %v", key, err)
				}
			}
			spawned := r.rt.CallsOf("Spawn")
			if len(spawned) != 2 || spawned[1].Spec.Role != claim.RoleTester || spawned[1].Spec.Claim == refused.Claim {
				t.Fatalf("after the boot the runtime started %+v, want the implementer of before the boot and the tester alone", spawned)
			}
			if again, found, err := st.ReadClaim(ctx, built.Claim); err != nil || !found || again.Locator == nil ||
				running.Locator == nil || again.Locator.Incarnation != running.Locator.Incarnation {
				t.Fatalf("the implementer after the boot = %+v (found %t, %v), want the process of before the boot", again, found, err)
			}

			var controllerRows int
			if err := st.Pool().QueryRow(ctx, `select count(*) from outbox where kind = $1`, string(record.OutboxKindControllerNotice)).Scan(&controllerRows); err != nil {
				t.Fatalf("count the controller notices: %v", err)
			}
			if controllerRows != 0 {
				t.Fatalf("the refused launch queued %d controller notices, want none: its reason goes to the issue's architect alone", controllerRows)
			}
			var payload []byte
			if err := st.Pool().QueryRow(ctx, `select min(payload::text) from outbox
				where issue = $1 and kind = 'notice' and payload->>'kind' = 'worker-died'
				having count(*) = 1`, custodyTestIssue).Scan(&payload); err != nil {
				t.Fatalf("expected one failed-launch notice for the architect: %v", err)
			}
			var notice record.Notice
			if err := json.Unmarshal(payload, &notice); err != nil {
				t.Fatal(err)
			}
			if notice.Role != claim.Role(tc.later.Role) || notice.Failure == nil || notice.Failure.Cause != string(supervise.CauseLaunchRefused) ||
				!strings.Contains(notice.Failure.Detail, tc.reason) {
				t.Fatalf("the architect's notice = %+v with failure %+v, want the %s launch refused for %q", notice, notice.Failure, tc.later.Role, tc.reason)
			}

			const architectSession = "ses_boot_architect"
			architects, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architect := mustClaimToken(t, custodyTestIssue, claim.RoleArchitect)
			if _, _, err := createPinnedForTest(t, architects, ctx, supervise.Claim{
				Token: architect, Project: "legion", Tree: custodyTestIssue, Issue: custodyTestIssue, Role: claim.RoleArchitect,
				State: supervise.StateWorking, Session: architectSession,
			}); err != nil {
				t.Fatalf("create the working architect: %v", err)
			}
			controller := claim.ControllerToken(r.project)
			listener := newNoticeListener()
			listener.holds(string(architect), architectSession)
			listener.holds(string(controller), "ses_controller")
			server := httptest.NewServer(listener)
			t.Cleanup(server.Close)
			runner := &outbox{
				pool: gated, records: record.NewStore(), now: time.Now, dispatchProject: "LEGION", project: "legion", log: quietLogger(),
				notices: notify.New(server.URL, "test-token"), supervisor: architects,
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
			}
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatalf("send the queued notices: %v", err)
			}
			toArchitect := listener.acceptedOn(architectTopic(t, custodyTestIssue))
			toController := listener.acceptedOn(notify.RoleTopicPrefix + string(controller))
			if len(toArchitect) != 1 || toArchitect[0].Message != "worker-died on "+custodyTestIssue || len(toController) != 0 {
				t.Fatalf("the architect got %+v and the controller got %+v, want the failed launch's notice sent to the architect alone", toArchitect, toController)
			}
		})
	}
}

type bootRoleDispatch struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
}

func (*bootRoleDispatch) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	return dispatch.WorkflowSnapshot{}, &dispatch.Error{Status: http.StatusNotFound}
}

func (*bootRoleDispatch) ConfirmTaskLaunch(_ context.Context, issue, _ string, _ uint64, _ report.Binding) (report.Confirmation, error) {
	return report.Confirmation{Placement: &report.Placement{Workspace: "issue", PlaceKey: issue}}, nil
}
