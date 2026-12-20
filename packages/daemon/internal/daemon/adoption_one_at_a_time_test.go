package daemon

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// gatedAdoption holds every adoption of a working copy at the runtime until the test lets one
// through, as a shim's adoption runs for as long as its jj commands walk the tree, and counts how
// many run at one time.
type gatedAdoption struct {
	*fake.Runtime
	entered chan string
	release chan struct{}

	mu      sync.Mutex
	running int
	most    int
}

func (g *gatedAdoption) AdoptWorkingCopy(ctx context.Context, loc runtime.Locator, id runtime.GitIdentity, branch string) error {
	g.mu.Lock()
	g.running++
	g.most = max(g.most, g.running)
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		g.running--
		g.mu.Unlock()
	}()
	g.entered <- branch
	select {
	case <-g.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	return g.Runtime.AdoptWorkingCopy(ctx, loc, id, branch)
}

// mostAtOnce is the most adoptions that ran at one time so far.
func (g *gatedAdoption) mostAtOnce() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.most
}

// gateAdoptions puts a gatedAdoption in front of the rig's runtime; the rig's runtime still
// records each adoption let through.
func (r *issueRig) gateAdoptions() *gatedAdoption {
	gate := &gatedAdoption{Runtime: r.rt, entered: make(chan string, 8), release: make(chan struct{})}
	r.sup.deps.Runtime = gate
	return gate
}

// adoptingWorker is one claim of the rig sent a phase task of its own working copy.
type adoptingWorker struct {
	role    claim.Role
	phase   phase.Phase
	branch  string
	conn    *fake.Conn
	token   claim.Token
	machine *supervise.Machine
}

// inFlight names the workers whose send is in flight now, as their machines publish it.
func inFlight(workers []*adoptingWorker) []string {
	var sending []string
	for _, w := range workers {
		if w.machine.View().SendInFlight {
			sending = append(sending, w.branch)
		}
	}
	return sending
}

// Every working copy of an issue is a workspace of one clone, and jj holds one lock of that clone
// (its git_import_export.lock) through each snapshot's walk of a tree. Three planners of one issue
// sent their tasks at one sweep, each adoption of its own working copy queued on that lock behind
// the others' walks inside its own budget, and all three timed out on a large tree. So one send of
// an issue at a time adopts a working copy (supervise's Deps.TakeAdoption, the daemon's
// takeAdoption): the sends the running adoption holds are not started and are charged nothing, and
// its end wakes them (releaseAdoption, wakeIssue), one of which then adopts. Each task still
// reaches its own worker, once, behind its own adoption.
func TestOneAdoptionOfAnIssueRunsAtATime(t *testing.T) {
	t.Parallel()
	rig := newIssueRig(t)
	gate := rig.gateAdoptions()
	workers := []*adoptingWorker{
		{role: claim.RolePlanner, phase: phase.Planning, branch: "legion/LEGION-209.gateway"},
		{role: claim.RoleImplementer, phase: phase.Implementing, branch: "legion/LEGION-209.rows"},
		{role: claim.RoleTester, phase: phase.Testing, branch: "legion/LEGION-209.hawk"},
	}
	for _, w := range workers {
		w.conn = fake.NewConn()
		w.token, w.machine = rig.ready(w.role, w.conn)
	}

	for i, w := range workers {
		if err := w.machine.Handle(rig.ctx, supervise.RequestDeliver{Claim: w.token, Task: "work " + w.branch,
			ID: fmt.Sprintf("outbox:%d", i+1), Phase: w.phase, Generation: 1, Branch: w.branch}); err != nil {
			t.Fatalf("deliver the task of %s: %v", w.branch, err)
		}
	}
	first := testwait.Receive(t, "the first adoption to reach the runtime", gate.entered)
	if sending := inFlight(workers); len(sending) != 1 || sending[0] != first {
		t.Fatalf("sends in flight after one sweep's three tasks = %v, want only the one adopting %s: the others wait for its adoption's end", sending, first)
	}

	adopted := []string{first}
	for len(adopted) < len(workers) {
		gate.release <- struct{}{}
		adopted = append(adopted, testwait.Receive(t, "the next adoption once the one before it ended", gate.entered))
	}
	gate.release <- struct{}{}

	testwait.Eventually(t, "each worker to be sent its own task once", func() bool {
		for _, w := range workers {
			if len(w.conn.Prompts()) != 1 {
				return false
			}
		}
		return true
	})
	for _, w := range workers {
		if sent := w.conn.Prompts()[0]; sent.Message != "work "+w.branch {
			t.Fatalf("%s was sent %+v, want its own task", w.role, sent)
		}
	}
	if most := gate.mostAtOnce(); most != 1 {
		t.Fatalf("adoptions running at one time reached %d, want 1", most)
	}
	slices.Sort(adopted)
	if want := []string{"legion/LEGION-209.gateway", "legion/LEGION-209.hawk", "legion/LEGION-209.rows"}; !slices.Equal(adopted, want) {
		t.Fatalf("adopted %v, want each working copy once: %v", adopted, want)
	}
}

// Claims of two issues adopt working copies of two clones, so neither holds the other: both
// adoptions run at once.
func TestAdoptionsOfTwoIssuesRunAtOnce(t *testing.T) {
	t.Parallel()
	rig := newIssueRig(t)
	gate := rig.gateAdoptions()
	workers := []*adoptingWorker{
		{role: claim.RolePlanner, phase: phase.Planning, branch: "legion/LEGION-209.gateway"},
		{role: claim.RoleImplementer, phase: phase.Implementing, branch: "legion/LEGION-210.rows"},
	}
	for i, w := range workers {
		w.conn = fake.NewConn()
		issue := fmt.Sprintf("LEGION-%d", 209+i)
		w.token, w.machine = rig.readyOn(issue, w.role, w.conn)
		if err := w.machine.Handle(rig.ctx, supervise.RequestDeliver{Claim: w.token, Task: "work " + w.branch,
			ID: fmt.Sprintf("outbox:%d", i+1), Phase: w.phase, Generation: 1, Branch: w.branch}); err != nil {
			t.Fatalf("deliver the task of %s: %v", w.branch, err)
		}
	}
	testwait.Receive(t, "the first issue's adoption to reach the runtime", gate.entered)
	testwait.Receive(t, "the second issue's adoption to reach the runtime beside it", gate.entered)
	if sending := inFlight(workers); len(sending) != 2 {
		t.Fatalf("sends in flight = %v, want both issues' at once", sending)
	}
	close(gate.release)
	testwait.Eventually(t, "each worker to be sent its own task", func() bool {
		return len(workers[0].conn.Prompts()) == 1 && len(workers[1].conn.Prompts()) == 1
	})
	if most := gate.mostAtOnce(); most != 2 {
		t.Fatalf("adoptions running at one time reached %d, want the two issues' 2", most)
	}
}
