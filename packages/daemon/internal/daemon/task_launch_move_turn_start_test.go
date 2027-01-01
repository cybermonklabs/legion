package daemon

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// A direct message, such as a person's answer, begins a turn of a worker of a child in the tree the child then
// leaves. The start of that turn (StreamTurnStart) still waits in the worker's inbox when the move's stop comes:
// the stop goes to the worker's machine at once, and the claim is not yet working. The stop waits for the events
// already in the inbox (supervisor.drained, with a bound) and then ends no worker in a turn, so the turn runs to its
// end, and the move ends the worker after it. The child has two workers in the tree it leaves: the worker of its next
// task, and its architect. To the architect no task prompt follows, so a message that begins its turn waits there
// longest. The stop of the launch ends the other worker, and after the turn's end both, and the task then starts in
// the child's own tree.
func TestAMoveLetsATurnWhoseStartWaitsInTheWorkersInboxRunToItsEnd(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		architect bool
	}{
		{name: "a turn of the worker of the child's next task"},
		{name: "a turn of the child's architect, to which no task prompt follows", architect: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := newClosingTreeLaunch(t, closingTreeSetup{childOf: closingTreeMovedTo, sameModel: true})
			architect, architectMachine := moveTurnArchitect(t, f)
			f.earlier = movedTaskMark(f.r.rt)
			held, heldMachine, other := f.worker, f.m, architect
			if row.architect {
				held, heldMachine, other = architect, architectMachine, f.worker
			}

			reached, letGo := make(chan struct{}), make(chan struct{})
			reach, release := sync.OnceFunc(func() { close(reached) }), sync.OnceFunc(func() { close(letGo) })
			t.Cleanup(release)
			f.r.sup.beforeDecision = func(token claim.Token, ev supervise.Event) {
				if _, starts := ev.(supervise.StreamTurnStart); starts && token == held {
					reach()
					<-letGo
				}
			}
			if !f.r.sup.post(held, supervise.StreamTurnStart{Claim: held}) {
				t.Fatalf("setup: the supervisor took no event for %s", held)
			}
			testwait.Receive(t, "the start of the turn of "+string(held)+" to reach its machine", reached)
			if _, err := f.st.Pool().Exec(f.ctx, `update issues set tree = key, parent = null where key = $1`, custodyTestIssue); err != nil {
				t.Fatal(err)
			}

			err := f.w.launchSelectedTask(f.ctx, f.snapshot, f.slot)
			testwait.Returns(t, "the task worker to settle", f.m.Wait)
			if stops := closingTreeStops(f.r.rt, held); stops != 0 || heldMachine.Claim().RunsNothing() {
				t.Fatalf("the launch after the move answered %v, stopped %s %d times and left it %s while the start of its turn waited in its inbox; want no stop: the stop cuts off the turn a direct message began",
					err, held, stops, heldMachine.Claim().State)
			}
			if !errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), string(held)) || closingTreeStops(f.r.rt, other) != 1 ||
				len(movedTaskStarts(f.r.rt, f.earlier)) != 0 {
				t.Fatalf("the launch after the move answered %v, stopped %s %d times and started workers in trees %v; want a wait that names %s, one stop of %s and no start",
					err, other, closingTreeStops(f.r.rt, other), movedTaskTrees(movedTaskStarts(f.r.rt, f.earlier)), held, other)
			}

			release()
			moveTurnDecided(t, f.r.sup, held)
			if state := heldMachine.Claim().State; state != supervise.StateWorking {
				t.Fatalf("after the start of its turn %s is %s, want it working", held, state)
			}
			err = f.w.launchSelectedTask(f.ctx, f.snapshot, f.slot)
			testwait.Returns(t, "the task worker to settle", f.m.Wait)
			if stops := closingTreeStops(f.r.rt, held); !errors.Is(err, wait.ErrWaiting) || stops != 0 {
				t.Fatalf("the launch during the turn answered %v and stopped %s %d times; want a wait and no stop", err, held, stops)
			}
			if !f.r.sup.post(held, supervise.StreamTurnEnd{Claim: held}) {
				t.Fatalf("the supervisor took no turn end for %s", held)
			}
			moveTurnDecided(t, f.r.sup, held)
			if stops := closingTreeStops(f.r.rt, held); stops != 0 || heldMachine.Claim().State == supervise.StateWorking {
				t.Fatalf("at the end of its turn %s is %s and was stopped %d times; want the turn ended and no stop before it", held,
					heldMachine.Claim().State, stops)
			}

			starts, answers := f.launchUntilStarted(t, nil)
			if len(starts) != 1 || starts[0].Spec.Tree != custodyTestIssue || closingTreeStops(f.r.rt, held) != 1 ||
				closingTreeStops(f.r.rt, other) != 1 || heldMachine.Claim().Tree != custodyTestIssue {
				t.Errorf("after the turn's end the passes answered %v and started workers in trees %v; %s was stopped %d times and is in tree %s, %s %d times; want one stop of each, then one start in tree %s",
					answers, movedTaskTrees(starts), held, closingTreeStops(f.r.rt, held), heldMachine.Claim().Tree, other,
					closingTreeStops(f.r.rt, other), custodyTestIssue)
			}
		})
	}
}

// moveTurnArchitect starts the child's architect, ready in the tree the child's workers run in.
func moveTurnArchitect(t *testing.T, f *closingTreeLaunch) (claim.Token, *supervise.Machine) {
	t.Helper()
	token, err := claim.NewToken(f.r.project, custodyTestIssue, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	m, _, err := createPinnedForTest(t, f.r.sup, f.ctx, supervise.Claim{Token: token, Project: f.r.project, Issue: custodyTestIssue,
		Tree: closingTreeMovedTo, Role: claim.RoleArchitect, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	f.r.conns.Register(token, fake.NewConn())
	// The fixture's specs build a start only from a task's model: the architect's is the model the child's workers run.
	prior := dispatch.WorkflowTask{ID: "architect", Role: string(claim.RoleArchitect), Agent: string(claim.RoleArchitect),
		Model: "old-provider/old-model", Repository: f.place.Repository}
	if err := m.Handle(withTaskLaunch(f.ctx, taskLaunchSpec{Definition: prior, Placement: f.place}), supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatal(err)
	}
	f.r.sayReady(token, m)
	if c := m.Claim(); c.State != supervise.StateReady || c.Tree != closingTreeMovedTo {
		t.Fatalf("setup: the architect is %s in tree %s, want it ready in tree %s", c.State, c.Tree, closingTreeMovedTo)
	}
	return token, m
}

func moveTurnDecided(t *testing.T, sup *supervisor, token claim.Token) {
	t.Helper()
	done := make(chan struct{})
	sup.drained(token, done)
	testwait.Receive(t, "the machine of "+string(token)+" to decide the events posted to it", done)
}
