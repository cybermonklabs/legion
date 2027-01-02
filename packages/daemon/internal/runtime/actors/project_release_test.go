package actors

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
)

// runningController creates the project's controller actor and resumes it, with no role started.
func (g *rig) runningController() Owner {
	g.t.Helper()
	defer g.r.lock(testProject)()
	owner, err := g.r.ensureActor(g.ctx, OwnerController, testProject)
	if err != nil {
		g.t.Fatal(err)
	}
	if _, err := g.r.ensureRunning(g.ctx, owner); err != nil {
		g.t.Fatal(err)
	}
	owner, ok, err := g.owners.Live(g.ctx, OwnerController, testProject)
	if err != nil || !ok {
		g.t.Fatalf("the controller's record: %v (found %t)", err, ok)
	}
	return owner
}

// requireSuspendedKept fails unless the record holds the actor suspended with no transition, Agent
// Substrate holds it suspended, and the record stays live and not intended deleted.
func (g *rig) requireSuspendedKept(owner Owner, what string) {
	g.t.Helper()
	if sleep := g.owners.sleepOf(owner.UID); !sleep.Suspended || sleep.Transition != "" {
		g.t.Errorf("%s: the record of actor %s holds %+v, want it suspended with no transition", what, owner.Name, sleep)
	}
	if actor, ok := g.actorState(owner); !ok || actor.State != substrate.StateSuspended {
		g.t.Errorf("%s: Agent Substrate holds actor %s %s (found %t), want it suspended", what, owner.Name, actor.State, ok)
	}
	if current, ok, err := g.owners.ByUID(g.ctx, owner.UID); err != nil || !ok || current.Deleting() {
		g.t.Errorf("%s: the record of actor %s is live %t, deleting %t (%v); want it live and kept", what, owner.Name, ok, current.Deleting(), err)
	}
}

// The project release reads an actor runtime's pods through runtime.ProjectPods, as it reads the
// Agent Sandbox runtime's: it lists each issue actor and the controller's from the owner records
// (ProjectSandboxes, and the same again as ProjectSandboxesFromAPI), suspends each issue's actor once
// its authorize allows and its settle hooks pass (SuspendIssue), and releases the controller's
// (ReleaseProjectController). An actor keeps its volume through the release: it is suspended, not
// deleted, and DeleteProjectSandbox, the delete of a cache or a probe pod, refuses an actor. A
// refused authorize, or a tree that does not hold the issue, changes nothing; an issue with no actor
// still runs its authorize. The control is an actor runtime with no ProjectPods: the daemon's release
// then answers that it runs no pod, and the test fails at its first line.
func TestAProjectReleaseSuspendsEachActorAndKeepsItsVolume(t *testing.T) {
	t.Parallel()
	g, issue, paths := idle(t)
	pods, ok := any(g.r).(runtime.ProjectPods)
	if !ok {
		t.Fatal("the actor runtime is no runtime.ProjectPods, so a project release runs no pod")
	}
	controller := g.runningController()
	want := []runtime.ProjectSandbox{
		{Name: issue.Name, Kind: runtime.ProjectSandboxIssue, Issue: testIssue, PodUID: issue.UID, ConfiguredImage: true},
		{Name: controller.Name, Kind: runtime.ProjectSandboxController, PodUID: controller.UID, ConfiguredImage: true},
	}
	slices.SortFunc(want, func(a, b runtime.ProjectSandbox) int { return strings.Compare(a.Name, b.Name) })
	for name, list := range map[string]func(context.Context) ([]runtime.ProjectSandbox, error){
		"ProjectSandboxes": pods.ProjectSandboxes, "ProjectSandboxesFromAPI": pods.ProjectSandboxesFromAPI,
	} {
		if listed, err := list(g.ctx); err != nil || !slices.Equal(listed, want) {
			t.Fatalf("%s = %+v, %v; want %+v", name, listed, err, want)
		}
	}

	refuse := func(context.Context) (bool, error) { return false, nil }
	if err := pods.SuspendIssue(g.ctx, testIssue, testTree, refuse); err != nil {
		t.Fatalf("a suspend whose authorize refuses = %v, want nil", err)
	}
	if err := pods.SuspendIssue(g.ctx, testIssue, "LEGION-209", func(context.Context) (bool, error) { return true, nil }); err == nil {
		t.Fatal("a suspend that names a tree that does not hold the issue was taken")
	}
	if sleep := g.owners.sleepOf(issue.UID); sleep.Suspended || sleep.Transition != "" {
		t.Fatalf("a refused suspend left the record holding %+v, want it running", sleep)
	}

	authorized, read := 0, runtime.ActUncertain
	err := pods.SuspendIssue(g.ctx, testIssue, testTree, func(context.Context) (bool, error) {
		authorized++
		return true, nil
	}, func(ctx context.Context, act runtime.ActRead) error {
		var err error
		read, err = act(ctx, runtime.PodAct("a-pod-of-the-issue"))
		return err
	})
	if err != nil || authorized != 1 || read != runtime.ActNotMade {
		t.Fatalf("the release's suspend = %v, authorized %d times, a recorded act read %d; want nil, once, ActNotMade", err, authorized, read)
	}
	g.requireSuspendedKept(issue, "the release's suspend of the issue's actor")
	if _, err := os.Stat(paths.Volume); err != nil {
		t.Errorf("the suspended issue actor's volume %s: %v, want it kept", paths.Volume, err)
	}

	if err := pods.ReleaseProjectController(g.ctx, g.claimOf("", claim.Agent(claim.RoleController))); err != nil {
		t.Fatalf("ReleaseProjectController = %v, want the controller's actor suspended", err)
	}
	g.requireSuspendedKept(controller, "the release of the controller")

	if err := pods.DeleteProjectSandbox(g.ctx, issue.Name); err == nil || !strings.Contains(err.Error(), "does not delete") {
		t.Errorf("DeleteProjectSandbox of an issue actor = %v, want it refused", err)
	}
	if err := pods.DeleteProjectSandbox(g.ctx, "legion-cache-gone"); err != nil {
		t.Errorf("DeleteProjectSandbox of a name no actor holds = %v, want nil", err)
	}
	called := false
	if err := pods.SuspendIssue(g.ctx, otherIssue, "LEGION-209", func(context.Context) (bool, error) { called = true; return true, nil }); err != nil || !called {
		t.Errorf("a suspend of an issue with no actor = %v with authorize called %t, want nil after authorize", err, called)
	}
}
