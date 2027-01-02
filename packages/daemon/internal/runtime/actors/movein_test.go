package actors

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	ateapi "go.ate.dev/substrate/api/ateapi/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// fakeMoveIn is the daemon's move of the project's old Sandboxes. At each move it reads whether the
// actor of the issue, or of the controller, has an owner record yet.
type fakeMoveIn struct {
	g *rig

	mu            sync.Mutex
	issues        []string
	actorAtMove   bool
	issueErr      error
	controllerKey string
	controllers   int
	controllerErr error
	// oldDisk is what the move read of the controller's old disk, by path under /legion: the
	// daemon's move reads the old disk's saved reports before it deletes the Sandbox.
	oldDisk map[string]string
}

// OldDisk answers what the move read of the controller's old disk. The runtime never asks for it:
// nothing of the old disk reaches the controller actor.
func (f *fakeMoveIn) OldDisk() map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.oldDisk)
}

func (f *fakeMoveIn) Issue(ctx context.Context, issue string) error {
	_, live, err := f.g.owners.Live(ctx, OwnerIssue, issue)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.issues = append(f.issues, issue)
	f.actorAtMove = f.actorAtMove || live || err != nil
	return f.issueErr
}

func (f *fakeMoveIn) Controller(ctx context.Context) error {
	f.mu.Lock()
	key := f.controllerKey
	f.mu.Unlock()
	_, live, err := f.g.owners.Live(ctx, OwnerController, key)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.controllers++
	f.actorAtMove = f.actorAtMove || live || err != nil
	return f.controllerErr
}

func (f *fakeMoveIn) moved() ([]string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.issues), f.actorAtMove
}

func movingRig(t *testing.T) (*rig, *fakeMoveIn) {
	t.Helper()
	move := &fakeMoveIn{}
	g := newRig(t, func(o *Options) { o.MoveIn = move })
	move.g = g
	return g, move
}

func sandboxProcess(token claim.Token, pod string, generation uint64) runtime.Locator {
	container := "roles"
	if token.IsController() {
		container = runtime.ControllerPodContainer
	}
	return runtime.Locator{
		Runtime: runtime.RuntimeSandbox, Claim: token, Incarnation: runtime.SandboxIncarnation(pod, generation),
		Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "legion-old-" + pod, PodUID: pod, Container: container, Generation: generation},
	}
}

// A runtime that moves its project off the Agent Sandbox runtime reports each process that runtime
// recorded as displaced: Probe at once, and Observe once for each such process the daemon's boot
// reconciliation named. It stops nothing of one, since the move stops the old Sandbox. The control
// is the same runtime with no move: it refuses the Agent Sandbox runtime's locator as another
// runtime's, and its Observe reports nothing, so the claim would never start in an actor.
func TestAMovingRuntimeReportsEachSandboxProcessDisplacedAndStopsNothingOfIt(t *testing.T) {
	t.Parallel()
	g, _ := movingRig(t)
	tester := sandboxProcess(g.claimOf(testIssue, claim.Agent(claim.RoleTester)), "pod-old-issue", 4)
	controller := sandboxProcess(g.claimOf(testProject, claim.Agent(claim.RoleController)), "pod-old-controller", 2)
	for _, loc := range []runtime.Locator{tester, controller} {
		if err := loc.Validate(); err != nil {
			t.Fatalf("the test's locator %s is malformed: %v", loc.Claim, err)
		}
		obs, err := g.r.Probe(g.ctx, loc)
		if err != nil || obs.Kind != runtime.Gone || !obs.Displaced || obs.Locator != loc {
			t.Fatalf("Probe of the Agent Sandbox runtime's %s = %+v, %v; want it gone and displaced", loc.Claim, obs, err)
		}
		if err := g.r.Stop(g.ctx, loc); err != nil {
			t.Fatalf("Stop of the Agent Sandbox runtime's %s = %v, want nothing to stop", loc.Claim, err)
		}
		if err := g.r.Release(g.ctx, runtime.Known{Claim: loc.Claim, Locator: &loc}); err != nil {
			t.Fatalf("Release of the Agent Sandbox runtime's %s = %v, want nothing to stop", loc.Claim, err)
		}
	}
	known := []runtime.Known{{Claim: tester.Claim, Locator: &tester}, {Claim: controller.Claim, Locator: &controller}}
	if err := g.r.ReconcileOrphans(g.ctx, known, 0); err != nil {
		t.Fatalf("ReconcileOrphans at the boot = %v", err)
	}
	ctx, cancel := context.WithCancel(g.ctx)
	defer cancel()
	out, err := g.r.Observe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var reported []claim.Token
	for len(reported) < 2 {
		select {
		case obs := <-out:
			if obs.Kind != runtime.Gone || !obs.Displaced {
				t.Fatalf("Observe reported %+v, want each Agent Sandbox process gone and displaced", obs)
			}
			reported = append(reported, obs.Locator.Claim)
		case <-time.After(10 * time.Second):
			t.Fatalf("Observe reported %v within 10s, want both Agent Sandbox processes", reported)
		}
	}
	if want := []claim.Token{controller.Claim, tester.Claim}; !slices.Equal(reported, want) && !slices.Equal(reported, []claim.Token{want[1], want[0]}) {
		t.Fatalf("Observe reported %v, want %v", reported, want)
	}
	select {
	case obs := <-out:
		t.Fatalf("Observe reported %+v again, want each displaced process once", obs)
	case <-time.After(300 * time.Millisecond):
	}

	plain := newRig(t)
	if _, err := plain.r.Probe(plain.ctx, tester); err == nil || !strings.Contains(err.Error(), "sandbox locator") {
		t.Fatalf("Probe with no move = %v, want the Agent Sandbox runtime's locator refused", err)
	}
	if err := plain.r.ReconcileOrphans(plain.ctx, known, 0); err != nil {
		t.Fatal(err)
	}
	plainOut, err := plain.r.Observe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case obs := <-plainOut:
		t.Fatalf("Observe with no move reported %+v, want nothing", obs)
	case <-time.After(300 * time.Millisecond):
	}
}

// Before an issue's first start in an actor, the runtime moves the issue's old Sandbox, before it
// makes the issue's actor; a move that fails holds the start, with no actor made and no process
// started, and the next start moves it again. The control is a relaunch that moves the old Sandbox
// after it made the actor: the move finds the actor's owner record and this test fails.
func TestAMovingRuntimeMovesTheIssuesOldSandboxBeforeItsActorAndHoldsTheStartOnAFailure(t *testing.T) {
	t.Parallel()
	g, move := movingRig(t)
	prev := sandboxProcess(g.claimOf(testIssue, claim.Agent(claim.RoleTester)), "pod-old-issue", 4)
	spec := g.spec(testIssue, claim.RoleTester, 5)
	spec.ResumeSession = "0194c3a0-7e21-7f00-8000-00000000a208"
	move.mu.Lock()
	move.issueErr = errors.New("the old Sandbox holds a saved report with no answer")
	move.mu.Unlock()
	_, err := g.r.Resume(g.ctx, &prev, spec)
	if err == nil || !strings.Contains(err.Error(), "saved report with no answer") || !errors.Is(err, runtime.ErrNoProcessStarted) {
		t.Fatalf("Resume while the move holds = %v, want the move's hold, with no process started", err)
	}
	if _, live, err := g.owners.Live(g.ctx, OwnerIssue, testIssue); err != nil || live {
		t.Fatalf("the issue's actor has an owner record (%t, %v) while its move holds, want none", live, err)
	}
	move.mu.Lock()
	move.issueErr = nil
	move.mu.Unlock()
	loc, err := g.r.Resume(g.ctx, &prev, spec)
	if err != nil || loc.Runtime != runtime.RuntimeActors {
		t.Fatalf("Resume after the move = %+v, %v; want a start in an actor", loc, err)
	}
	if issues, actorFirst := move.moved(); !slices.Equal(issues, []string{testIssue, testIssue}) || actorFirst {
		t.Fatalf("the moves were %v, the actor made before one: %t; want two moves of %s, each before its actor", issues, actorFirst, testIssue)
	}
}

// Before the controller's first start in an actor, the runtime moves the controller's old Sandbox,
// before it makes the controller's actor, and copies nothing of it: the actor starts fresh and
// continues the conversation the spec names from the session store. A move that fails holds the
// start, with no actor made and no process started. The control is a relaunch that moves the
// controller's old Sandbox after it made the actor, as the cut seed did: the move finds the
// actor's owner record and this test fails.
func TestAMovingRuntimeMovesTheControllersOldSandboxBeforeItsActorAndHoldsTheStartOnAFailure(t *testing.T) {
	t.Parallel()
	g, move := movingRig(t)
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatal(err)
	}
	spec := g.spec(testIssue, claim.RoleTester, 3)
	spec.Claim, spec.Role, spec.Issue, spec.Tree = claim.ControllerToken(project), claim.RoleController, "", ""
	spec.ResumeSession = "0194c3a0-7e21-7f00-8000-0000000c0001"
	spec.Repository, spec.DefaultBranch = ghrepo.Repository{}, ""
	prev := sandboxProcess(spec.Claim, "pod-old-controller", 2)
	kind, key, err := ownerOf(g.r.project, spec.Claim)
	if err != nil || kind != OwnerController {
		t.Fatalf("the controller's owner is %v %q, %v", kind, key, err)
	}

	move.mu.Lock()
	move.controllerKey = key
	move.controllerErr = errors.New("the session store does not hold the controller's conversation")
	move.mu.Unlock()
	_, err = g.r.Resume(g.ctx, &prev, spec)
	if err == nil || !strings.Contains(err.Error(), "does not hold the controller's conversation") || !errors.Is(err, runtime.ErrNoProcessStarted) {
		t.Fatalf("Resume while the move holds = %v, want the move's hold, with no process started", err)
	}
	if _, live, err := g.owners.Live(g.ctx, OwnerController, key); err != nil || live {
		t.Fatalf("the controller's actor has an owner record (%t, %v) while its move holds, want none", live, err)
	}

	move.mu.Lock()
	move.controllerErr = nil
	move.mu.Unlock()
	loc, err := g.r.Resume(g.ctx, &prev, spec)
	if err != nil || loc.Runtime != runtime.RuntimeActors {
		t.Fatalf("Resume after the move = %+v, %v; want a start in an actor", loc, err)
	}
	move.mu.Lock()
	defer move.mu.Unlock()
	if move.controllers != 2 || move.actorAtMove || len(move.issues) != 0 {
		t.Fatalf("%d controller moves, %v issue moves, the actor made before one: %t; want two controller moves, each before its actor",
			move.controllers, move.issues, move.actorAtMove)
	}
}

// A new controller actor, made after the move of the controller's old Sandbox, holds nothing of the
// old disk, though the move read it: Agent Substrate made the actor from its template with no source
// tag, its volume holds no file of the old disk when the controller starts, and no line the runtime
// sent to its launchers carries a path or a byte of it. The controller continues its conversation
// from the session store: its start names the session the spec names, reads it from the session
// store's SQL storage with the runtime's login, and names no session file. The control branch
// copies what the move read of the old disk into the controller's start, as a seed of the actor
// would: the check of the lines fails.
func TestANewControllerActorResumesFromTheSessionStoreWithNoCopy(t *testing.T) {
	t.Parallel()
	g, move := movingRig(t)
	const login = "postgres://legion-test:old-disk-test@sessions.test:5432/legion"
	g.setSessionLogin(login)
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatal(err)
	}
	spec := g.spec(testIssue, claim.RoleTester, 4)
	spec.Claim, spec.Role, spec.Issue, spec.Tree = claim.ControllerToken(project), claim.RoleController, "", ""
	spec.ResumeSession = "0194c3a0-7e21-7f00-8000-0000000c0004"
	spec.Repository, spec.DefaultBranch = ghrepo.Repository{}, ""
	prev := sandboxProcess(spec.Claim, "pod-old-controller", 3)
	_, key, err := ownerOf(g.r.project, spec.Claim)
	if err != nil {
		t.Fatal(err)
	}
	const marker = "old-controller-disk-5e1f0c"
	oldDisk := map[string]string{
		"scratch/state/saved/report-1.json":                                    `{"report":"` + marker + `-report"}`,
		".legion/controller.json":                                              `{"note":"` + marker + `-legion"}`,
		"home/.omp/agent/sessions/--legion--/" + spec.ResumeSession + ".jsonl": `{"type":"message","text":"` + marker + `-turn"}`,
	}
	move.mu.Lock()
	move.controllerKey, move.oldDisk = key, oldDisk
	move.mu.Unlock()

	loc, err := g.r.Resume(g.ctx, &prev, spec)
	if err != nil || loc.Runtime != runtime.RuntimeActors {
		t.Fatalf("Resume of the moved controller = %+v, %v; want a start in an actor", loc, err)
	}
	move.mu.Lock()
	moves, early := move.controllers, move.actorAtMove
	move.mu.Unlock()
	if moves != 1 || early {
		t.Fatalf("%d controller moves, the actor made before one: %t; want one move, before the actor", moves, early)
	}
	owner, live, err := g.owners.Live(g.ctx, OwnerController, key)
	if err != nil || !live {
		t.Fatalf("the controller actor's owner record: %v (found %t)", err, live)
	}
	g.rolesConnected(owner.UID)

	start, ok := g.launcherStart(spec.Claim, spec.Generation)
	if !ok {
		t.Fatalf("the controller's launcher got no start of generation %d", spec.Generation)
	}
	if start.ResumeSession != spec.ResumeSession || start.ResumeFile != "" || start.ResumeSessionID != "" {
		t.Fatalf("the start resumes session %q, file %q, file session %q; want session %s from the session store and no file",
			start.ResumeSession, start.ResumeFile, start.ResumeSessionID, spec.ResumeSession)
	}
	if string(start.SessionDSN) != login || !slices.Contains(start.Env, ompsessions.StorageVariable+"="+ompsessions.SQLStorage) {
		t.Fatalf("the start reads its conversation with login %q and env %q; want the runtime's login and %s=%s",
			start.SessionDSN, start.Env, ompsessions.StorageVariable, ompsessions.SQLStorage)
	}

	ref := &ateapi.ObjectRef{Atespace: owner.Atespace, Name: owner.Name}
	made, err := g.ate.GetActor(g.ctx, &ateapi.GetActorRequest{Actor: ref})
	if err != nil {
		t.Fatal(err)
	}
	if made.GetSourceTag() != nil {
		t.Fatalf("the controller actor was made from source tag %v, want its template alone", made.GetSourceTag())
	}
	paths, err := g.ate.Paths(ref)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{paths.Volume, paths.Share} {
		if err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, _ := filepath.Rel(dir, path)
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if _, copied := oldDisk[filepath.ToSlash(rel)]; copied || strings.Contains(string(body), marker) {
				t.Errorf("the controller actor's %s holds %s, a file of the old disk", dir, rel)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	g.mu.Lock()
	lines := slices.Clone(g.lines[owner.UID])
	g.mu.Unlock()
	if len(lines) == 0 {
		t.Fatal("the rig heard no line the runtime sent to the controller actor's launchers, so the check below could not see a copy")
	}
	for _, line := range lines {
		for path := range oldDisk {
			if strings.Contains(line, marker) || strings.Contains(line, path) {
				t.Fatalf("the runtime sent the controller actor's launcher a line that carries the old disk's %s: %.300s", path, line)
			}
		}
	}
}
