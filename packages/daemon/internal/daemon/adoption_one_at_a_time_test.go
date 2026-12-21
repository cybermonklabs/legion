package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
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

// The first adoption can release the clone while its prompt's turn starts before its
// acknowledgement. A task waiting to adopt another copy must still go without waiting for that
// turn to end.
func TestAnAdoptionOfAnotherCopyGoesWhenATurnStartsBeforeAcknowledgement(t *testing.T) {
	t.Parallel()
	rig := newIssueRig(t)
	gate := rig.gateAdoptions()
	rig.sup.deps.Timeouts.RPC = stepRecordsWait
	woken, retry := make(chan struct{}), make(chan struct{})
	var firstWake sync.Once
	rig.sup.beforeDecision = func(_ claim.Token, ev supervise.Event) {
		if _, ok := ev.(supervise.IssueTurnEnded); ok {
			firstWake.Do(func() {
				close(woken)
				select {
				case <-retry:
				case <-t.Context().Done():
				}
			})
		}
	}
	gated := newGatedPrompt()
	implementer, writing := rig.ready(claim.RoleImplementer, gated)
	testerConn := fake.NewConn()
	tester, waiting := rig.ready(claim.RoleTester, testerConn)
	deliver := func(token claim.Token, machine *supervise.Machine, p phase.Phase, id, branch, message string) {
		t.Helper()
		if err := machine.Handle(rig.ctx, supervise.RequestDeliver{Claim: token, Task: message,
			ID: id, Phase: p, Generation: 1, Branch: branch}); err != nil {
			t.Fatalf("deliver %s: %v", id, err)
		}
	}
	const holderID, nextID = "outbox:1", "outbox:2"
	deliver(implementer, writing, phase.Implementing, holderID, "legion/LEGION-209.b", "implement task b")
	testwait.Receive(t, "task b's adoption at the runtime", gate.entered)
	deliver(tester, waiting, phase.Testing, nextID, "legion/LEGION-209.c", "test task c")
	close(gate.release)
	testwait.Receive(t, "the adoption release waking task c", woken)
	testwait.Receive(t, "task b's prompt awaiting acknowledgement", gated.entered)
	if err := writing.Handle(rig.ctx, supervise.StreamTurnStart{Claim: implementer, DeliveryID: holderID}); err != nil {
		t.Fatalf("start task b's turn before acknowledging its prompt: %v", err)
	}
	if v := writing.View(); v.State != supervise.StateWorking || !v.SendInFlight {
		t.Fatalf("task b's claim is %s with send in flight %v, want a turn before acknowledgement", v.State, v.SendInFlight)
	}
	close(retry)
	drain := func(what string) {
		t.Helper()
		drained := make(chan struct{})
		rig.sup.drained(tester, drained)
		testwait.Receive(t, what, drained)
	}
	drain("task c to handle the adoption release")
	close(gated.release)
	writing.Wait()

	if v := writing.View(); v.State != supervise.StateWorking || v.SendInFlight || v.AgentCopy != "legion/LEGION-209.b" {
		t.Fatalf("task b's claim is %s in %q with send in flight %v, want its acknowledged turn still open", v.State, v.AgentCopy, v.SendInFlight)
	}
	drain("task c to handle events posted by the acknowledgement")
	waiting.Wait()
	if prompts := testerConn.Prompts(); len(prompts) != 1 || prompts[0].Message != "test task c" {
		t.Fatalf("task c's prompts = %+v after task b acknowledged its prompt in a different copy, want task c's prompt without ending task b's turn", prompts)
	}
}

// repositorySpecs launches each claim on the repository of its issue, which its launch records as
// the repository its process works (supervise.Claim.WorkingRepository).
type repositorySpecs map[string]ghrepo.Repository

func (r repositorySpecs) SpawnSpec(_ context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	return runtime.SpawnSpec{Repository: r[c.Issue]}, nil
}

// sendTwoIssues readies a planner of LEGION-209 and an implementer of LEGION-210, launched on the
// repositories repositories names for their issues, and sends each a phase task of a working copy
// of its own.
func sendTwoIssues(t *testing.T, rig *issueRig, repositories repositorySpecs) []*adoptingWorker {
	t.Helper()
	rig.sup.deps.Specs = repositories
	workers := []*adoptingWorker{
		{role: claim.RolePlanner, phase: phase.Planning, branch: "legion/LEGION-209.gateway"},
		{role: claim.RoleImplementer, phase: phase.Implementing, branch: "legion/LEGION-210.rows"},
	}
	for i, w := range workers {
		w.conn = fake.NewConn()
		w.token, w.machine = rig.readyOn(fmt.Sprintf("LEGION-%d", 209+i), w.role, w.conn)
		if err := w.machine.Handle(rig.ctx, supervise.RequestDeliver{Claim: w.token, Task: "work " + w.branch,
			ID: fmt.Sprintf("outbox:%d", i+1), Phase: w.phase, Generation: 1, Branch: w.branch}); err != nil {
			t.Fatalf("deliver the task of %s: %v", w.branch, err)
		}
	}
	return workers
}

// Claims of two issues of two repositories adopt working copies of two clones, so neither holds the
// other: both adoptions run at once.
func TestAdoptionsOfTwoIssuesRunAtOnce(t *testing.T) {
	t.Parallel()
	rig := newIssueRig(t)
	gate := rig.gateAdoptions()
	workers := sendTwoIssues(t, rig, repositorySpecs{"LEGION-209": ghrepo.MustParse("acme/gateway"), "LEGION-210": ghrepo.MustParse("acme/rows")})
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

// On the tmux runtime every issue of a repository works one clone of that repository under the
// daemon's state directory, so two issues of one repository adopt working copies of one clone, and
// jj's one lock of it is theirs to share: one adoption runs at a time, as for two tasks of one
// issue, and the other is sent when it ends.
func TestAdoptionsOfTwoIssuesOfOneRepositoryRunOneAtATimeOnTheTmuxRuntime(t *testing.T) {
	t.Parallel()
	rig := newIssueRig(t)
	gate := rig.gateAdoptions()
	widgets := ghrepo.MustParse("acme/widgets")
	workers := sendTwoIssues(t, rig, repositorySpecs{"LEGION-209": widgets, "LEGION-210": widgets})
	first := testwait.Receive(t, "the first adoption to reach the runtime", gate.entered)
	if sending := inFlight(workers); len(sending) != 1 || sending[0] != first {
		t.Fatalf("sends in flight = %v, want only the one adopting %s: the clone is one", sending, first)
	}
	gate.release <- struct{}{}
	testwait.Receive(t, "the second adoption once the first ended", gate.entered)
	gate.release <- struct{}{}
	testwait.Eventually(t, "each worker to be sent its own task", func() bool {
		return len(workers[0].conn.Prompts()) == 1 && len(workers[1].conn.Prompts()) == 1
	})
	if most := gate.mostAtOnce(); most != 1 {
		t.Fatalf("adoptions running at one time reached %d, want 1", most)
	}
}

// settledAdoptions waits until at least want adoptions were asked for, then one second more, and
// answers how many were asked for in all. Nothing in the rig sweeps, says hello, ends a turn or
// says ready after the start, so every adoption past want is a retry nothing asked for.
func settledAdoptions(t *testing.T, rig *issueRig, want int) int {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("%d adoptions to be asked for", want), func() bool { return rig.adoptions() >= want })
	time.Sleep(time.Second)
	return rig.adoptions()
}

// sendTwoTasks readies a planner and an implementer of LEGION-209 and sends each a phase task of a
// working copy of its own, as the tasks of a plan of several do.
func sendTwoTasks(t *testing.T, rig *issueRig) []*adoptingWorker {
	t.Helper()
	workers := []*adoptingWorker{
		{role: claim.RolePlanner, phase: phase.Planning, branch: "legion/LEGION-209.gateway"},
		{role: claim.RoleImplementer, phase: phase.Implementing, branch: "legion/LEGION-209.rows"},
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
	return workers
}

// Every retry of a failed send waits for the next sweep, hello, turn end or ready (supervise's
// refused). The end of an adoption wakes only the claims whose sends it held, so two claims of one
// issue whose adoptions fail with no answer (a transport loss, charged nothing) are each tried
// once when none of those comes, rather than retrying each other with no pause.
func TestFailedAdoptionsOfTwoClaimsAreNotRetriedOnTheSpot(t *testing.T) {
	t.Parallel()
	rig := newIssueRig(t)
	rig.rt.FailAdoptWorkingCopy(errors.New("worker-stream: the connection closed"))
	sendTwoTasks(t, rig)
	if got := settledAdoptions(t, rig, 2); got != 2 {
		t.Fatalf("adoptions asked for after one task each and no sweep, hello, turn end or ready = %d, want 2", got)
	}
}

// The same with the shim's refusal, a charged failure as the shim's own command timeout is: each
// claim is charged once, and neither is retired by retries nothing asked for.
func TestRefusedAdoptionsOfTwoClaimsAreChargedOnce(t *testing.T) {
	t.Parallel()
	rig := newIssueRig(t)
	rig.rt.FailAdoptWorkingCopy(fmt.Errorf("%w: command timed out: jj workspace update-stale", runtime.ErrAdoptRefused))
	workers := sendTwoTasks(t, rig)
	got := settledAdoptions(t, rig, 2)
	for _, w := range workers {
		c := w.machine.Claim()
		if c.Budgets.PromptFailures != 1 || c.Budgets.PromptRetires != 0 || c.State != supervise.StateReady {
			t.Errorf("%s after one refused adoption: state %s, prompt failures %d, retires %d; want ready, 1, 0 (adoptions asked for in all: %d)",
				w.role, c.State, c.Budgets.PromptFailures, c.Budgets.PromptRetires, got)
		}
	}
	if got != 2 {
		t.Fatalf("adoptions asked for after one task each and no sweep, hello, turn end or ready = %d, want 2", got)
	}
}

// A send that adopts writes its prompt while a claim's admission is in flight (Create holds the
// supervisor's lock across the store's admission, which takes no deadline): nothing between an
// adoption and its prompt waits on that lock, the release's wake included.
func TestAnAdoptingSendPromptsWhileAnAdmissionHoldsTheSupervisorsLock(t *testing.T) {
	t.Parallel()
	rig := newIssueRig(t)
	conn := fake.NewConn()
	token, machine := rig.ready(claim.RolePlanner, conn)
	rig.sup.mu.Lock()
	held := true
	defer func() {
		if held {
			rig.sup.mu.Unlock()
		}
	}()
	if err := machine.Handle(rig.ctx, supervise.RequestDeliver{Claim: token, Task: "plan the gateway", ID: "outbox:1",
		Phase: phase.Planning, Generation: 1, Branch: "legion/LEGION-209.gateway"}); err != nil {
		t.Fatalf("deliver the planner's task: %v", err)
	}
	until := time.Now().Add(3 * time.Second)
	for len(conn.Prompts()) == 0 && time.Now().Before(until) {
		time.Sleep(10 * time.Millisecond)
	}
	sent, adopted := len(conn.Prompts()), rig.adoptions()
	rig.sup.mu.Unlock()
	held = false
	if sent != 1 {
		t.Fatalf("prompts written within 3s while an admission held the supervisor's lock = %d (adoptions made: %d), want 1", sent, adopted)
	}
}

// An operator suspends a claim while its adoption runs. The suspension lets the process go and
// clears the repository its launch recorded, before the adoption ends and gives its slot back. The
// slot is the clone's the send named when it took it, so the release gives back that slot, and a
// claim of another issue of the same repository is sent its task, at most one retry later (as the
// next sweep makes). The control subtest makes no suspension.
func TestASuspensionDuringAnAdoptionLeavesTheCloneFree(t *testing.T) {
	t.Parallel()
	for _, suspend := range []bool{false, true} {
		t.Run(fmt.Sprintf("suspend=%v", suspend), func(t *testing.T) {
			t.Parallel()
			rig := newIssueRig(t)
			gate := rig.gateAdoptions()
			widgets := ghrepo.MustParse("acme/widgets")
			rig.sup.deps.Specs = repositorySpecs{"LEGION-209": widgets, "LEGION-210": widgets}
			implementerConn := fake.NewConn()
			planner, planning := rig.readyOn("LEGION-209", claim.RolePlanner, fake.NewConn())
			implementer, implementing := rig.readyOn("LEGION-210", claim.RoleImplementer, implementerConn)
			if repo := planning.View().WorkingRepository; repo == nil || repo.StringOrEmpty() != "acme/widgets" {
				t.Fatalf("SETUP: the planner's launch recorded the repository %v, want acme/widgets", repo)
			}

			if err := planning.Handle(rig.ctx, supervise.RequestDeliver{Claim: planner, Task: "plan the gateway", ID: "outbox:1",
				Phase: phase.Planning, Generation: 1, Branch: "legion/LEGION-209.gateway"}); err != nil {
				t.Fatalf("SETUP: deliver the planner's task: %v", err)
			}
			testwait.Receive(t, "the planner's adoption to reach the runtime", gate.entered)
			if suspend {
				if err := planning.Handle(rig.ctx, supervise.RequestSuspend{Claim: planner, Reason: "an operator suspends the planner",
					By: supervise.SuspendedByOperator, Asked: true}); err != nil && !errors.Is(err, supervise.ErrSuspendHeld) {
					t.Fatalf("SETUP: suspend the planner: %v", err)
				}
				if v := planning.View(); v.State != supervise.StateSuspended || v.WorkingRepository != nil {
					t.Fatalf("SETUP: the planner is %s with repository %v after its suspension, want suspended with none", v.State, v.WorkingRepository)
				}
			}
			close(gate.release)
			planning.Wait()

			if err := implementing.Handle(rig.ctx, supervise.RequestDeliver{Claim: implementer, Task: "build the rows", ID: "outbox:2",
				Phase: phase.Implementing, Generation: 1, Branch: "legion/LEGION-210.rows"}); err != nil {
				t.Fatalf("SETUP: deliver the implementer's task: %v", err)
			}
			implementing.Wait()
			if len(implementerConn.Prompts()) == 0 {
				// One retry, as the next sweep makes.
				if err := implementing.Handle(rig.ctx, supervise.IssueTurnEnded{Claim: implementer}); err != nil {
					t.Fatalf("SETUP: retry the implementer's task: %v", err)
				}
				implementing.Wait()
			}
			if sent := len(implementerConn.Prompts()); sent != 1 {
				t.Fatalf("the implementer of LEGION-210 was sent %d prompts after the planner's adoption ended and one retry, want 1: the clone's slot is still held", sent)
			}
		})
	}
}

// waitsForTheSlot is whether the clone's slot of adoption is held and keeps waiter among the
// claims its release wakes.
func waitsForTheSlot(rig *issueRig, adoption supervise.AdoptionCopy, waiter claim.Token) bool {
	clone := rig.sup.adoptionClone(adoption)
	rig.sup.adoptingMu.Lock()
	defer rig.sup.adoptingMu.Unlock()
	slot, held := rig.sup.adopting[clone]
	_, waiting := slot.waiting[waiter]
	return held && waiting
}

// A let-go or a rebuild during a claim's adoption clears the claim's send while that adoption
// still runs, and the claim can start its next send before the old one gives the clone's slot
// back. That send's take is refused, as any other claim's is, and kept for the old send's release
// to wake: a second take by the holder would have the old send's release free the slot while the
// new adoption runs, and a third claim adopt beside it. The control: a single take by a claim, then
// another claim's, is as it was.
func TestAClaimHoldingTheAdoptionSlotCannotTakeItAgain(t *testing.T) {
	t.Parallel()
	t.Run("a second take by the holder is refused until its first adoption ends", func(t *testing.T) {
		t.Parallel()
		rig := newIssueRig(t)
		planner, _ := rig.ready(claim.RolePlanner, fake.NewConn())
		implementer, _ := rig.ready(claim.RoleImplementer, fake.NewConn())
		planning := supervise.AdoptionCopy{Issue: "LEGION-209", Branch: "legion/LEGION-209.gateway", Claim: planner}
		if _, taken := rig.sup.takeAdoption(planning); !taken {
			t.Fatal("SETUP: the planner's first take of a free slot was refused")
		}
		if holder, taken := rig.sup.takeAdoption(planning); taken || holder != planner {
			t.Fatalf("the planner's second take while its first adoption runs = %s, %v; want refused, held by the planner", holder, taken)
		}
		if !waitsForTheSlot(rig, planning, planner) {
			t.Fatal("the planner's refused second take is not kept for the release to wake")
		}
		rig.sup.releaseAdoption(planning)
		if _, taken := rig.sup.takeAdoption(planning); !taken {
			t.Fatal("the planner's take once its first adoption gave the slot back was refused")
		}
		implementing := supervise.AdoptionCopy{Issue: "LEGION-209", Branch: "legion/LEGION-209.rows", Claim: implementer}
		if holder, taken := rig.sup.takeAdoption(implementing); taken || holder != planner {
			t.Fatalf("the implementer's take while the planner's second adoption runs = %s, %v; want refused, held by the planner", holder, taken)
		}
	})
	t.Run("control: a single take, then another claim's", func(t *testing.T) {
		t.Parallel()
		rig := newIssueRig(t)
		planner, _ := rig.ready(claim.RolePlanner, fake.NewConn())
		implementer, _ := rig.ready(claim.RoleImplementer, fake.NewConn())
		planning := supervise.AdoptionCopy{Issue: "LEGION-209", Branch: "legion/LEGION-209.gateway", Claim: planner}
		implementing := supervise.AdoptionCopy{Issue: "LEGION-209", Branch: "legion/LEGION-209.rows", Claim: implementer}
		if _, taken := rig.sup.takeAdoption(planning); !taken {
			t.Fatal("the planner's take of a free slot was refused")
		}
		if holder, taken := rig.sup.takeAdoption(implementing); taken || holder != planner {
			t.Fatalf("the implementer's take while the planner adopts = %s, %v; want refused, held by the planner", holder, taken)
		}
		rig.sup.releaseAdoption(planning)
		if _, taken := rig.sup.takeAdoption(implementing); !taken {
			t.Fatal("the implementer's take once the planner gave the slot back was refused")
		}
	})
}
