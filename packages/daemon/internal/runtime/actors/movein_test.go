package actors

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// fakeMoveIn is the daemon's move of the project's old Sandboxes. At each issue's move it reads
// whether the issue's actor has an owner record yet.
type fakeMoveIn struct {
	g *rig

	mu              sync.Mutex
	issues          []string
	actorAtMove     bool
	issueErr        error
	controllers     int
	archive         []byte
	seeded          string
	controllerErr   error
	controllerSteps []string
}

func (f *fakeMoveIn) Issue(ctx context.Context, issue string) error {
	_, live, err := f.g.owners.Live(ctx, OwnerIssue, issue)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.issues = append(f.issues, issue)
	f.actorAtMove = f.actorAtMove || live || err != nil
	return f.issueErr
}

func (f *fakeMoveIn) Controller(ctx context.Context, seed Seeder) error {
	f.mu.Lock()
	f.controllers++
	archive, failure := f.archive, f.controllerErr
	f.mu.Unlock()
	if failure != nil {
		return failure
	}
	sha, _, err := seed.Seed(ctx, bytes.NewReader(archive))
	f.mu.Lock()
	f.seeded = sha
	f.mu.Unlock()
	return err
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

// Before the controller's first adoption in its actor, the runtime copies the controller's old
// Sandbox into the actor through the actor's launcher, so that no role runs while its /legion is
// written; a copy that fails holds the start before the adoption. The control is a relaunch that
// copies after the adoption: the launcher takes the adoption first and this test fails.
func TestAMovingRuntimeSeedsTheControllersActorBeforeItsAdoption(t *testing.T) {
	t.Parallel()
	g, move := movingRig(t)
	g.seeds = true
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatal(err)
	}
	spec := g.spec(testIssue, claim.RoleTester, 3)
	spec.Claim, spec.Role, spec.Issue, spec.Tree = claim.ControllerToken(project), claim.RoleController, "", ""
	spec.ResumeSession = "0194c3a0-7e21-7f00-8000-0000000c0001"
	spec.Repository, spec.DefaultBranch = ghrepo.Repository{}, ""
	prev := sandboxProcess(spec.Claim, "pod-old-controller", 2)

	move.mu.Lock()
	move.controllerErr = errors.New("the session store does not hold the controller's conversation")
	move.mu.Unlock()
	if _, err := g.r.Resume(g.ctx, &prev, spec); err == nil || !strings.Contains(err.Error(), "does not hold the controller's conversation") {
		t.Fatalf("Resume while the copy fails = %v, want its failure", err)
	}
	if adoptions := g.allSteps("adopt"); adoptions != 0 {
		t.Fatalf("the controller's actor took %d adoptions while its copy failed, want none", adoptions)
	}

	archive := []byte("the controller's /legion, as a tar stream")
	move.mu.Lock()
	move.controllerErr, move.archive = nil, archive
	move.mu.Unlock()
	if _, err := g.r.Resume(g.ctx, &prev, spec); err != nil {
		t.Fatalf("Resume after the copy = %v", err)
	}
	sum := sha256.Sum256(archive)
	move.mu.Lock()
	seeded := move.seeded
	move.mu.Unlock()
	if seeded != hex.EncodeToString(sum[:]) {
		t.Fatalf("the copy answered sha256 %q, want the launcher's digest of the archive %x", seeded, sum)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for uid, steps := range g.steps {
		if len(steps) < 2 || steps[0] != "seed" || steps[1] != "adopt" {
			t.Fatalf("the controller's actor %s took %v, want the seed and then the adoption", uid, steps)
		}
		if got := g.seeded[uid]; len(got) != 1 || !bytes.Equal(got[0], archive) {
			t.Fatalf("the controller's actor %s was seeded %q, want the archive once", uid, got)
		}
	}
	if len(g.steps) == 0 {
		t.Fatal("no actor of the controller took a seed or an adoption")
	}
}

// allSteps counts the steps named step that every actor took.
func (g *rig) allSteps(step string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, steps := range g.steps {
		for _, s := range steps {
			if s == step {
				n++
			}
		}
	}
	return n
}
