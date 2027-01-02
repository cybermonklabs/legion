package actors

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
)

// controllerActors are the controller actors Agent Substrate holds in the project's atespace.
func (g *rig) controllerActors() []substrate.Actor {
	g.t.Helper()
	atespace, err := Atespace(testProject)
	if err != nil {
		g.t.Fatal(err)
	}
	all, err := g.client.ListActors(g.ctx, atespace)
	if err != nil {
		g.t.Fatalf("list the actors of %s: %v", atespace, err)
	}
	var controllers []substrate.Actor
	for _, actor := range all {
		if strings.HasPrefix(actor.Name, controllerPrefix+"-") {
			controllers = append(controllers, actor)
		}
	}
	return controllers
}

// v-controller, the CI block: the daemon restarts, finds the controller actor by its UID, and no
// second controller actor starts. A Legion daemon with `controller: daemon` starts its project's
// controller in one actor. A new Runtime over the same owner records and the same Agent Substrate
// is the restarted daemon: the controller's launcher says hello to it again with its actor token,
// and the restarted daemon admits it by the owner record of that UID; then it launches the
// controller's next generation, as after a process it did not find, in the same actor. Agent
// Substrate then holds one controller actor, the one of the recorded UID, and the daemon neither
// created nor resumed an actor. The control is a plant of the runtime that drops the lookup of
// the recorded actor at a launch and creates one: it starts a second controller actor at the
// restart, and the test fails at the count of controller actors.
func TestADaemonRestartFindsTheControllerActorByItsUIDAndStartsNoSecond(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.activation = "act-1"
	first, err := g.r.Spawn(g.ctx, g.controllerSpec(1))
	if err != nil {
		t.Fatal(err)
	}
	c := g.controllerOwner()
	g.rolesConnected(c.UID)
	if before := g.controllerActors(); len(before) != 1 || before[0].UID != c.UID {
		t.Fatalf("before the restart Agent Substrate holds controller actors %+v, want the one of UID %s", before, c.UID)
	}
	if first.Actor == nil || first.Actor.UID != c.UID {
		t.Fatalf("the controller's first locator names actor %+v, want UID %s", first.Actor, c.UID)
	}
	resumes := g.resumes.Load()

	restarted, err := New(g.options)
	if err != nil {
		t.Fatal(err)
	}
	// The controller's launcher connects to the restarted daemon: PID 1 says hello again with its
	// actor token, and its role says hello once the restarted daemon adopts it.
	g.mu.Lock()
	g.r, g.resolve = restarted, restarted.LauncherResolver()
	g.launched[c.UID] = false
	g.mu.Unlock()
	g.launch(substrate.Actor{Ref: substrate.Ref{Atespace: c.Atespace, Name: c.Name, UID: c.UID}, ActivationUID: c.Activation})

	next, spawnErr := restarted.Spawn(g.ctx, g.controllerSpec(2))
	after := g.controllerActors()
	if len(after) != 1 || after[0].UID != c.UID {
		t.Fatalf("after the restart Agent Substrate holds %d controller actors %+v, want one, of the recorded UID %s", len(after), after, c.UID)
	}
	if spawnErr != nil {
		t.Fatalf("the restarted daemon's launch of the controller: %v", spawnErr)
	}
	if next.Actor == nil || next.Actor.UID != c.UID || next.Actor.Name != c.Name {
		t.Fatalf("the restarted daemon launched the controller in actor %+v, want %s of UID %s", next.Actor, c.Name, c.UID)
	}
	if got := g.resumes.Load(); got != resumes {
		t.Fatalf("the restarted daemon resumed the running controller actor %d times, want none", got-resumes)
	}
	if now := g.controllerOwner(); now.UID != c.UID || now.Name != c.Name {
		t.Fatalf("after the restart the controller's record names %s of UID %s, want %s of UID %s", now.Name, now.UID, c.Name, c.UID)
	}
}
