package daemon

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	bootStopRead = "the boot looked for the stops it missed"
	bootStopLook = 20 * time.Second
)

type bootStopRig struct {
	*busRig
	root   string
	agents []claim.Token

	mu      sync.Mutex
	asked   []claim.Token
	blocked chan struct{}
	reads   int
	onRead  func(ctx context.Context, read int)
	inHold  func()
	looked  func()
}

type bootStopsAtCatchUp struct {
	ended    bool
	stops    map[claim.Token]int
	launches int
	reads    int
	root     *record.Issue
	err      error
}

func newBootStopRig(t *testing.T) *bootStopRig {
	t.Helper()
	r := &bootStopRig{busRig: newBusRig(t), blocked: make(chan struct{})}
	r.cfg.AdmissionCap, r.cfg.Linger = 16, time.Hour
	r.root = r.key(1)
	root := r.rootAt(r.root, phase.Implementing)
	root.LastDispatchSeq = 4
	r.seedRoot(root)
	r.storeQuiet(r.root, 1, 4)
	r.board.listing()
	for n, role := range []claim.Role{claim.RoleArchitect, claim.RoleImplementer} {
		token, err := claim.NewToken(r.project, r.root, role)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.st.PutClaim(t.Context(), earlierBootClaim(r.project, token, r.root, "ses_"+string(role), supervise.StateWorking, n+1)); err != nil {
			t.Fatalf("record the running %s: %v", role, err)
		}
		writePrompt(t, r.cfg, token)
		r.agents = append(r.agents, token)
	}
	planner, err := claim.NewToken(r.project, r.root, claim.RolePlanner)
	if err != nil {
		t.Fatal(err)
	}
	finished := earlierBootClaim(r.project, planner, r.root, "ses_planner", supervise.StateIdle, 3)
	finished.ProcessEnded = supervise.EndedProcess{At: time.Now().UTC().Truncate(time.Microsecond), Generation: 1, Incarnation: finished.Locator.Incarnation}
	if _, err := r.st.PutClaim(t.Context(), finished); err != nil {
		t.Fatalf("record the planner whose process ended: %v", err)
	}
	seedFixtureRank(t, r.st.Pool(), r.cfg.Project, nil, nil, []string{r.root})
	r.rt.HoldRelease(func(ended runtime.Known) {
		r.mu.Lock()
		r.asked = append(r.asked, ended.Claim)
		r.mu.Unlock()
		<-r.blocked
	})
	return r
}

func (r *bootStopRig) shows(status string, seq int64, lifecycle *report.TaskLifecycle) {
	r.t.Helper()
	r.board.show(r.root, status)
	r.board.feed(r.root, seq)
	r.board.showWorkflow(r.root, dispatch.WorkflowSnapshot{Issue: r.root, Project: r.cfg.Project, Revision: seq, Open: true, Labeled: true,
		Status: status, Admission: dispatch.WorkflowAdmission{Eligible: status != "backlog"}, Lifecycle: lifecycle})
}

func (r *bootStopRig) moves(status string, seq int64) *report.TaskLifecycleEvent {
	r.t.Helper()
	moved, _ := r.movedBy(status, seq)
	return moved
}

func (r *bootStopRig) movedBy(status string, seq int64) (*report.TaskLifecycleEvent, busEvent) {
	r.t.Helper()
	event := r.issueUpdated(r.root, status, seq)
	r.store(event)
	person := report.TaskLifecycleActor{Kind: "user", ID: "smoke"}
	if status == "backlog" {
		return &report.TaskLifecycleEvent{ID: event.ID, Seq: seq, Status: status, Labeled: true, Cause: status, By: r.root, BySeq: seq, Actor: person}, event
	}
	return &report.TaskLifecycleEvent{ID: event.ID, Seq: seq, Status: status, Labeled: true, By: r.root, BySeq: seq - 1, ClearsSeq: seq - 1, Actor: person}, event
}

func (r *bootStopRig) bootAndLook(ends int) bootStopsAtCatchUp {
	r.t.Helper()
	looked := make(chan bootStopsAtCatchUp, 1)
	r.boot(func(o *overrides) {
		o.beforeTaskSnapshot = func(ctx context.Context, issue string) {
			if issue != r.root {
				return
			}
			r.mu.Lock()
			r.reads++
			read := r.reads
			r.mu.Unlock()
			if r.onRead != nil {
				r.onRead(ctx, read)
			}
		}
		o.holdCatchUp = func(ctx context.Context) {
			if r.inHold != nil {
				r.inHold()
			}
			var at bootStopsAtCatchUp
			at.ended = testwait.Holds(bootStopLook, 10*time.Millisecond, func() bool { return r.endsAsked(ends) })
			at.stops, at.reads = r.stopsOf(), r.workflowReads()
			at.launches = len(r.rt.CallsOf("Spawn")) + len(r.rt.CallsOf("Resume"))
			at.err = store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				var err error
				at.root, err = r.records.Issue(ctx, tx, r.root)
				return err
			})
			if r.looked != nil {
				r.looked()
			}
			looked <- at
		}
	})
	at := testwait.Receive(r.t, "the boot's catch-up, with the task queue closed and the outbox not started", looked)
	if at.err != nil || at.root == nil {
		r.t.Fatalf("read %s at the boot's catch-up: %+v, %v", r.root, at.root, at.err)
	}
	testwait.Eventually(r.t, "the daemon's boot to end", func() bool { return len(r.lines("legion daemon started", nil)) == 1 })
	return at
}

func (r *bootStopRig) stopsOf() map[claim.Token]int {
	r.mu.Lock()
	defer r.mu.Unlock()
	stops := map[claim.Token]int{}
	for _, token := range r.asked {
		stops[token]++
	}
	return stops
}

func (r *bootStopRig) workflowReads() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reads
}

func (r *bootStopRig) endsAsked(each int) bool {
	stops := r.stopsOf()
	for _, token := range r.agents {
		if stops[token] != each {
			return false
		}
	}
	return true
}

func (r *bootStopRig) noLaunchBeforeItsStop() {
	r.t.Helper()
	calls := r.rt.Calls()
	for _, token := range r.agents {
		launched := slices.IndexFunc(calls, func(call fake.Call) bool {
			return (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token
		})
		stopped := slices.IndexFunc(calls, func(call fake.Call) bool { return call.Method == "Release" && call.Released.Claim == token })
		if launched >= 0 && (stopped < 0 || launched < stopped) {
			r.t.Fatalf("the daemon launched %s before the agent of the stopped work had ended: %v", token, r.rt.Methods())
		}
	}
}

func TestTheBootEndsTheAgentsOfAnIssueStoppedWhileNoDaemonRan(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		back      bool
		afterList bool
	}{
		{name: "moved to Backlog"},
		{name: "moved to Backlog and back to Todo", back: true},
		{name: "moved to Backlog after the boot's list", afterList: true},
		{name: "moved to Backlog and back to Todo after the boot's list", back: true, afterList: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBootStopRig(t)
			r.shows("in_progress", 4, nil)
			stop, stopped := r.movedBy("backlog", 5)
			moves := []busEvent{stopped}
			show := func() { r.shows("backlog", 5, &report.TaskLifecycle{Last: stop, Holding: stop, HoldSeq: 5}) }
			if tc.back {
				resume, resumed := r.movedBy("todo", 6)
				moves = append(moves, resumed)
				show = func() { r.shows("todo", 6, &report.TaskLifecycle{Last: stop, Resumed: resume}) }
			}
			if tc.afterList {
				r.inHold = func() {
					show()
					for _, move := range moves {
						r.publish(move)
					}
				}
			} else {
				show()
			}

			at := r.bootAndLook(1)
			if !at.ended {
				t.Fatalf("before the task queue opened, the boot asked for the ends %v, want each old agent's end once", at.stops)
			}
			if got := at.root; got.StoppedBy != r.root || got.StopSeq != 5 || got.Generation != 1 || got.LastDispatchSeq != 5 {
				t.Fatalf("before the task queue opened, want the stop at 5 taken alone: %+v", got)
			}
			if at.launches != 0 {
				t.Fatalf("the boot started %d agents before the task queue opened", at.launches)
			}
			if !r.endsAsked(1) {
				t.Fatalf("the boot asked for the ends %v, want each once while the first is still in progress", r.stopsOf())
			}
			close(r.blocked)
			testwait.Eventually(t, "each old agent's claim to record its end", func() bool {
				for _, token := range r.agents {
					c, found, err := r.st.ClaimOfProject(t.Context(), r.project, token)
					if err != nil || !found || c.Generation == 1 && c.Locator != nil {
						return false
					}
				}
				return true
			})
			if tc.back {
				testwait.Eventually(t, "the work to start again as a new attempt", func() bool {
					got := r.recorded(r.root)
					return got.StoppedBy == "" && got.Generation == 2 && got.ReadmittedSeq == 6
				})
			}
			if !r.endsAsked(1) {
				t.Fatalf("the daemon asked for the ends %v, want each old agent ended once", r.stopsOf())
			}
			r.noLaunchBeforeItsStop()
		})
	}
}

func TestABootThatCannotReadAMissedStopLeavesItToTheTaskQueue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		refuses bool
	}{
		{name: "Dispatch refuses the read", refuses: true},
		{name: "Dispatch does not answer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBootStopRig(t)
			close(r.blocked)
			stop := r.moves("backlog", 5)
			r.shows("backlog", 5, &report.TaskLifecycle{Last: stop, Holding: stop, HoldSeq: 5})
			r.onRead = func(ctx context.Context, read int) {
				if read == 1 && !tc.refuses {
					<-ctx.Done()
				}
			}
			r.board.refuseWorkflowReads(r.root, tc.refuses)
			r.looked = func() { r.board.refuseWorkflowReads(r.root, false) }

			at := r.bootAndLook(0)
			if at.reads != 1 {
				t.Fatalf("the boot began %d workflow reads before its catch-up, want the one that failed", at.reads)
			}
			if len(at.stops) != 0 || at.root.LastDispatchSeq != 4 || len(r.lines(bootStopRead, nil)) != 1 {
				t.Fatalf("the boot took a stop it could not read: ends %v, record %+v", at.stops, at.root)
			}
			testwait.Eventually(t, "the task queue's own read to end each agent", func() bool { return r.endsAsked(1) })
			if got := r.recorded(r.root); got.StoppedBy != r.root || got.StopSeq != 5 {
				t.Fatalf("the task queue did not take the stop: %+v", got)
			}
		})
	}
}

func TestTheBootReadsNoWorkflowForAStopTheListingDoesNotShow(t *testing.T) {
	t.Parallel()
	for name, seq := range map[string]int64{"nothing moved": 4, "a comment came": 5} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newBootStopRig(t)
			close(r.blocked)
			if seq == 5 {
				r.storeQuiet(r.root, 5, 5)
			}
			r.shows("in_progress", seq, nil)

			at := r.bootAndLook(0)
			if at.reads != 0 || len(at.stops) != 0 {
				t.Fatalf("before its catch-up the boot read the workflow %d times and ended %v, want neither", at.reads, at.stops)
			}
			if !r.endsAsked(0) {
				t.Fatalf("the boot ended agents of an issue no one stopped: %v", r.stopsOf())
			}
		})
	}
}
