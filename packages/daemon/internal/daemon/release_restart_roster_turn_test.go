package daemon

import (
	"context"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// TestTheRosterAndAReleaseRestartTakeTheArchitectsClaimInTurn races the task roster's launch of a released root
// architect's task (launchSelectedTask) against the release restart of the same claim (a RequestSpawn with its
// ReleaseStart). The roster reserves the architect's native launch under the claim's lock (Machine.ReserveTaskClaim),
// and the restart reads native custody and starts the process under the same lock, so one of them goes wholly first:
// a restart that read no custody starts the architect before the roster reserves, and a reservation that came first
// makes the restart yield to the roster. Either way the architect starts exactly once.
//
// Each case holds one side inside its critical step and lets the other run: the restart inside its custody read
// (Deps.TaskClaim), or the roster inside the write of its reservation, which waits on a held row of the same launch.
// The case then waits until the other side acts or waits on the claim's lock, as the goroutine's stack shows.
func TestTheRosterAndAReleaseRestartTakeTheArchitectsClaimInTurn(t *testing.T) {
	t.Parallel()
	t.Run("the_release_restart_reads_custody_first", func(t *testing.T) {
		t.Parallel()
		var armed atomic.Bool
		read, let := make(chan bool, 1), make(chan struct{})
		g := newClaimTurnRig(t, func(st *store.Store, token claim.Token) func(context.Context, claim.Token) (bool, error) {
			return func(ctx context.Context, asked claim.Token) (bool, error) {
				held, err := st.HasTaskClaim(ctx, asked)
				if asked == token && err == nil && armed.CompareAndSwap(true, false) {
					read <- held
					select {
					case <-let:
					case <-ctx.Done():
						return false, ctx.Err()
					}
				}
				return held, err
			}
		})
		release := sync.OnceFunc(func() { close(let) })
		t.Cleanup(release)
		ctx := t.Context()

		armed.Store(true)
		restarted := make(chan error, 1)
		go func() { restarted <- g.machine.Handle(ctx, g.start) }()
		var custody, returned bool
		var restartErr error
		testwait.Eventually(t, "the release restart to read the architect's native custody", func() bool {
			select {
			case custody = <-read:
				return true
			case restartErr = <-restarted:
				returned = true
				return true
			default:
				return false
			}
		})
		if returned || custody {
			t.Fatalf("the premise: the release restart of %s reads native custody before the roster reserves anything, and finds none; returned %t (%v), custody %t",
				g.owner.Token, returned, restartErr, custody)
		}

		header, rostered := make(chan string, 1), make(chan error, 1)
		go func() {
			header <- goroutineHeader()
			rostered <- g.w.launchSelectedTask(ctx, g.snapshot, g.slot)
		}()
		roster := testwait.Receive(t, "the roster's goroutine to start", header)
		var rosterErr error
		testwait.Eventually(t, "the roster's pass to wait on the architect's claim", func() bool {
			select {
			case rosterErr = <-rostered:
				returned = true
				return true
			default:
				return waitsOnTheMachine(roster)
			}
		})
		if returned {
			t.Fatalf("the roster's pass returned (%v) while the release restart held the architect's claim in its custody read", rosterErr)
		}
		if reserved, err := g.st.HasTaskClaim(ctx, g.owner.Token); err != nil || reserved {
			t.Errorf("the roster reserved a native launch of %s (%t, %v) while the release restart that read no native custody had still to start it: "+
				"the roster reserves outside the claim's lock, so the restart and the roster can both start the architect",
				g.owner.Token, reserved, err)
		}

		release()
		if err := testwait.Receive(t, "the release restart", restarted); err != nil {
			t.Fatalf("the release restart of %s: %v", g.owner.Token, err)
		}
		if err := testwait.Receive(t, "the roster's pass", rostered); err != nil {
			t.Fatalf("the roster's pass over %s: %v", g.owner.Issue, err)
		}
		mine, others := g.starts()
		if c := g.machine.Claim(); mine != 1 || len(others) != 0 || c.Generation != g.owner.Generation+1 || c.Session != g.owner.Session ||
			c.Locator == nil {
			t.Errorf("the release restart and the roster started the architect %d times and others %v, leaving it at generation %d on session %q (locator %v); "+
				"want the release restart's one start of the kept session %q at generation %d",
				mine, others, c.Generation, c.Session, c.Locator, g.owner.Session, g.owner.Generation+1)
		}
		if launch, found, err := g.st.LatestTaskLaunch(ctx, g.owner.Issue, g.slot.Key, custodyTestAttempt); err != nil || !found ||
			launch.Claim != g.owner.Token {
			t.Errorf("the roster's pass after the release restart reserved %+v (found %t, %v), want its launch of the task for %s",
				launch, found, err, g.owner.Token)
		}
	})

	t.Run("the_roster_reserves_first", func(t *testing.T) {
		t.Parallel()
		var armed atomic.Bool
		reads := make(chan bool, 8)
		g := newClaimTurnRig(t, func(st *store.Store, token claim.Token) func(context.Context, claim.Token) (bool, error) {
			return func(ctx context.Context, asked claim.Token) (bool, error) {
				held, err := st.HasTaskClaim(ctx, asked)
				if asked == token && err == nil && armed.Load() {
					select {
					case reads <- held:
					default:
					}
				}
				return held, err
			}
		})
		ctx := t.Context()
		gate, err := g.st.Pool().BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		open := sync.OnceFunc(func() { _ = gate.Rollback(context.WithoutCancel(ctx)) })
		t.Cleanup(open)
		if _, err := gate.Exec(ctx, `insert into task_agent_launches (issue, task_key, team_run, attempt, launch, claim_token)
			values ($1, $2, $3::uuid, $4::uuid, 1, $5)`, g.owner.Issue, g.slot.Key, g.team, custodyTestAttempt, g.owner.Token); err != nil {
			t.Fatalf("hold a row of the roster's launch 1 open: %v", err)
		}

		rosterHeader, rostered := make(chan string, 1), make(chan error, 1)
		go func() {
			rosterHeader <- goroutineHeader()
			rostered <- g.w.launchSelectedTask(ctx, g.snapshot, g.slot)
		}()
		roster := testwait.Receive(t, "the roster's goroutine to start", rosterHeader)
		var returned bool
		var rosterErr, gateErr error
		testwait.Eventually(t, "the roster's reservation to wait on the held row of its launch", func() bool {
			select {
			case rosterErr = <-rostered:
				returned = true
				return true
			default:
			}
			var waits bool
			gateErr = gate.QueryRow(ctx, `select exists (select from pg_locks where not granted and pg_backend_pid() = any(pg_blocking_pids(pid)))`).Scan(&waits)
			return gateErr != nil || waits
		})
		if stack := goroutineStack(roster); returned || gateErr != nil || !strings.Contains(stack, frameOf((*store.Store).ReserveTaskLaunch)) {
			t.Fatalf("the premise: the roster's reservation of the launch of %s waits on the held row; the pass returned %t (%v), the wait read %v, the roster's stack:\n%s",
				g.owner.Token, returned, rosterErr, gateErr, stack)
		}

		armed.Store(true)
		header, restarted := make(chan string, 1), make(chan error, 1)
		go func() {
			header <- goroutineHeader()
			restarted <- g.machine.Handle(ctx, g.start)
		}()
		restart := testwait.Receive(t, "the release restart's goroutine to start", header)
		var early []bool
		var restartErr error
		testwait.Eventually(t, "the release restart to wait on the architect's claim, or to read its native custody", func() bool {
			select {
			case held := <-reads:
				early = append(early, held)
				return true
			default:
			}
			select {
			case restartErr = <-restarted:
				returned = true
				return true
			default:
				return waitsOnTheMachine(restart)
			}
		})
		if len(early) != 0 {
			t.Errorf("the release restart read native custody of %s (%v) while the roster's reservation of its launch was still being written: "+
				"the roster reserves outside the claim's lock, so the restart starts the architect whose task the roster takes",
				g.owner.Token, early)
		} else if returned {
			t.Fatalf("the release restart of %s returned (%v) without reading native custody", g.owner.Token, restartErr)
		}

		open()
		if err := testwait.Receive(t, "the roster's pass", rostered); err != nil {
			t.Fatalf("the roster's pass over %s: %v", g.owner.Issue, err)
		}
		if err := testwait.Receive(t, "the release restart", restarted); err != nil {
			t.Fatalf("the release restart of %s: %v", g.owner.Token, err)
		}
		armed.Store(false)
		var late []bool
		for len(reads) > 0 {
			late = append(late, <-reads)
		}
		if slices.Contains(late, false) {
			t.Errorf("the release restart read no native custody of %s after the roster reserved its launch: reads %v", g.owner.Token, late)
		}
		mine, others := g.starts()
		c := g.machine.Claim()
		launch, found, err := g.st.LatestTaskLaunch(ctx, g.owner.Issue, g.slot.Key, custodyTestAttempt)
		if mine != 1 || len(others) != 0 || err != nil || !found || launch.Claim != g.owner.Token || launch.ProcessGeneration != c.Generation ||
			c.Generation != g.owner.Generation+1 || c.Locator == nil {
			t.Errorf("the roster and the release restart started the architect %d times and others %v, leaving it at generation %d (locator %v) "+
				"and the roster's launch %+v (found %t, %v); want the roster's one start, of its launch at generation %d",
				mine, others, c.Generation, c.Locator, launch, found, err, g.owner.Generation+1)
		}
	})
}

type claimTurnRig struct {
	st       *store.Store
	r        *issueRig
	owner    supervise.Claim
	machine  *supervise.Machine
	team     string
	w        *workflowRuntime
	snapshot dispatch.WorkflowSnapshot
	slot     dispatch.WorkflowTaskSlot
	start    supervise.RequestSpawn
}

func newClaimTurnRig(t *testing.T, custody func(*store.Store, claim.Token) func(context.Context, claim.Token) (bool, error)) *claimTurnRig {
	t.Helper()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	owner := stoppedByRelease(t, claim.RoleArchitect)
	owner.Token, owner.Issue, owner.Tree = mustClaimToken(t, custodyTestIssue, claim.RoleArchitect), custodyTestIssue, custodyTestIssue
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = custody(st, owner.Token), st.TaskProcessHeld
	lifetime, err := st.OpenTreeLifecycle(ctx, r.project, owner.Tree, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	owner.TreeEpoch = lifetime.Epoch
	if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, owner.Issue); err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, r.sup, ctx, owner)
	if err != nil {
		t.Fatalf("supervise %s: %v", owner.Token, err)
	}
	var team string
	if err := st.Pool().QueryRow(ctx, `insert into task_issue_custody (issue) values ($1) returning team_run::text`, owner.Issue).Scan(&team); err != nil {
		t.Fatal(err)
	}
	stored, found, err := st.ReadClaim(ctx, owner.Token)
	held, heldErr := st.HasTaskClaim(ctx, owner.Token)
	if err != nil || heldErr != nil || !found || !stored.ProjectReleased() || stored.StopHolds() || stored.Session != owner.Session || held {
		t.Fatalf("the premise: the stored claim %s is released on its kept session, no stop holds it, and native custody does not hold it yet; "+
			"stored %+v, found %t, %v; custody %t, %v", owner.Token, stored, found, err, held, heldErr)
	}

	const repository = "acme/widgets"
	task := dispatch.WorkflowTask{ID: "build", Role: "implementer", Agent: "owner", Repository: repository}
	slot := dispatch.WorkflowTaskSlot{ID: task.ID, Key: "build", TeamRun: team, Attempt: custodyTestAttempt, LaunchReady: true,
		ReadinessRevision: 1}
	snapshot := dispatch.WorkflowSnapshot{Issue: owner.Issue, Project: "LEGION", Status: "in_progress", Revision: 1, Open: true,
		Labeled: true, Repository: new(repository), Plan: &dispatch.WorkflowPlan{ID: "plan", Tasks: []dispatch.WorkflowTask{task}},
		Tasks: []dispatch.WorkflowTaskSlot{slot}, Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, Task: task.ID,
			TaskKey: slot.Key, TeamIssue: owner.Issue, TeamRun: team, PlanID: "plan", Definition: task, Current: true}}}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: newRosterParityDispatch(t, snapshot), dispatchProject: "LEGION",
		projectID: r.project, log: quietLogger(), outbox: &outbox{supervisor: r.sup}}
	w.overSupervisor.Store(r.sup)
	return &claimTurnRig{st: st, r: r, owner: owner, machine: machine, team: team, w: w, snapshot: snapshot, slot: slot,
		start: supervise.RequestSpawn{Claim: owner.Token, ReleaseStart: &supervise.ReleaseStart{Generation: owner.Generation, Row: 12}}}
}

func (g *claimTurnRig) starts() (mine int, others []claim.Token) {
	for _, method := range []string{"Spawn", "Resume"} {
		for _, call := range g.r.rt.CallsOf(method) {
			if call.Spec.Claim == g.owner.Token {
				mine++
			} else {
				others = append(others, call.Spec.Claim)
			}
		}
	}
	return mine, others
}

var machineMethodFrame = strings.TrimSuffix(frameOf((*supervise.Machine).Claim), "Claim(")

func waitsOnTheMachine(header string) bool {
	g := goroutineStack(header)
	return strings.HasPrefix(g, header+"sync.Mutex.Lock") && strings.Contains(g, machineMethodFrame)
}

func goroutineStack(header string) string {
	buf := make([]byte, 1<<20)
	n := goruntime.Stack(buf, true)
	for n == len(buf) {
		buf = make([]byte, 2*len(buf))
		n = goruntime.Stack(buf, true)
	}
	for _, g := range strings.Split(string(buf[:n]), "\n\n") {
		if strings.HasPrefix(g, header) {
			return g
		}
	}
	return ""
}
