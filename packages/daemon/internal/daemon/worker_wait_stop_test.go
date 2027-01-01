package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The wait that a worker declared comes to its end under a person's stop of that worker, or just before the stop. The
// worker stays stopped until a person lifts the stop, and then hears of the end once.

const (
	waiterWait = "live-wait"
	waiterTask = "Carry on with the first part."
)

// stoppedWaiters is the whole daemon with an implementer for each of some issues that one blocker blocks.
type stoppedWaiters struct {
	*pauseDaemonRig
	blocker string
	// wordPassed runs once, as the outbox has read that no stop holds against a start of an issue and before it records it.
	wordPassed atomic.Pointer[func(issue string)]
}

func newStoppedWaiters(t *testing.T, issues int) (*stoppedWaiters, []supervise.Claim) {
	t.Helper()
	r := &stoppedWaiters{pauseDaemonRig: newPauseDaemonRig(t, nil)}
	r.blocker = r.issue(9)
	var workers []supervise.Claim
	for n := range issues {
		issue := r.issue(n + 1)
		worker := r.running(issue, claim.RoleImplementer, supervise.StateIdle)
		// A relaunch on another role profile than the first launch starts the step again, and the wait ends with the old run.
		worker.LaunchProfile = runtime.RebuiltRoleProfile
		worker.SessionRun.Profile = worker.LaunchProfile
		workers = append(workers, worker)
		r.seed(r.root(issue, phase.Implementing), workers[n], r.running(issue, claim.RoleArchitect, supervise.StateIdle))
		r.startsBlockedBy(issue, r.blocker)
	}
	r.o.passedStartStop = func(_ context.Context, row record.OutboxRow) {
		if passed := r.wordPassed.Swap(nil); passed != nil {
			(*passed)(row.Issue)
		}
	}
	r.boot()
	for n, worker := range workers {
		run := openRunOf(t, r.pool, r.records, worker.Issue, worker.Token)
		now := r.clock.Now().UTC()
		r.applyFact("api", "wait-declared:"+worker.Issue, intake.WaitDeclared{Run: run.Ref, Claim: worker.Token, Generation: worker.Generation,
			Session: worker.Session, ID: waitOfWorker(n), WaitingOn: "the merge window", At: now, WakeAt: now.Add(time.Hour), TakenEntry: run.Entry.Entry})
	}
	return r, workers
}

// waitOfWorker is the ID of the wait of worker n: no two runs of a project hold one ID.
func waitOfWorker(n int) string {
	if n == 0 {
		return waiterWait
	}
	return fmt.Sprintf("%s-%d", waiterWait, n+1)
}

func (r *stoppedWaiters) stops(worker supervise.Claim) {
	r.t.Helper()
	r.handle(worker.Token, supervise.RequestStop{Claim: worker.Token, By: supervise.AskedByOperator, Asked: true})
	r.eventually("the stop of the implementer", func() bool {
		held := r.claim(worker.Token)
		return held.State == supervise.StateQueued && held.StopHolds()
	})
}

func (r *stoppedWaiters) timeComes() {
	r.t.Helper()
	r.clock.advance(time.Hour + time.Second)
}

func (r *stoppedWaiters) blockerFinishes() {
	r.t.Helper()
	r.board.place(r.blocker, "done", "", false)
	r.board.sequence(r.blocker, "V", 100)
	r.applyFact("dispatch", "blocker-done", intake.DispatchIssue{Key: r.blocker, Seq: 100, Type: "issue.closed", Status: "done",
		Title: r.blocker, Rank: "V"})
}

func (r *stoppedWaiters) waitOf(worker supervise.Claim) *record.RunWait {
	r.t.Helper()
	return openRunOf(r.t, r.pool, r.records, worker.Issue, worker.Token).Wait
}

func (r *stoppedWaiters) rowsDue(worker supervise.Claim) {
	r.t.Helper()
	r.makeDue(record.OutboxKindWaitDue, worker.Issue)
	r.makeDue(record.OutboxKindSupervise, worker.Issue)
}

// staysStopped looks for some seconds, in which every row of the outbox that waits is tried again.
func (r *stoppedWaiters) staysStopped(worker supervise.Claim, launches int) {
	r.t.Helper()
	var wrong string
	if testwait.Holds(5*time.Second, 250*time.Millisecond, func() bool {
		r.rowsDue(worker)
		held, launched := r.claim(worker.Token), len(r.rt.launchesOf(worker.Token))
		if held.State != supervise.StateQueued || !held.StopHolds() || launched != launches {
			wrong = fmt.Sprintf("the stopped implementer is %s, its stop holds: %t, and it was launched %d times, want it queued and stopped, and %d launches",
				held.State, held.StopHolds(), launched, launches)
		}
		return wrong != ""
	}) {
		r.t.Fatal(wrong)
	}
}

// retries lifts the stop, plays the agent's new process in its old session, and answers each prompt with a turn. It
// returns what the agent was prompted until nothing came for some seconds.
func (r *stoppedWaiters) retries(worker supervise.Claim) []string {
	r.t.Helper()
	launches := len(r.rt.launchesOf(worker.Token))
	r.handle(worker.Token, supervise.RequestAskedRetry{Claim: worker.Token, By: supervise.AskedByOperator})
	r.eventually("the launch of the retry", func() bool { return len(r.rt.launchesOf(worker.Token)) == launches+1 })
	launch := lastLaunch(r.t, r.rt.Runtime, worker.Token)
	agent := r.dialShim(launch.BootToken)
	r.awaitState(worker.Token, supervise.StateShimConnected, "the implementer's shim said hello")
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{BootToken: launch.BootToken,
		SessionID: worker.Session, OmpSessionFile: worker.SessionFile, AgentID: worker.Session, PluginContract: api.DaemonAPIVersion()}, false)
	if status != http.StatusOK {
		r.t.Fatalf("register the implementer = %d; body %s", status, body)
	}
	var registration claim.RegisterResponse
	if err := json.Unmarshal(body, &registration); err != nil {
		r.t.Fatalf("decode the registration %s: %v", body, err)
	}
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{ClaimToken: worker.Token,
		SessionID: worker.Session, Secret: registration.Secret, Generation: launch.Generation}, false); status != http.StatusNoContent {
		r.t.Fatalf("the implementer's ready = %d; body %s", status, body)
	}
	return r.hears(agent, worker)
}

func (r *stoppedWaiters) hears(agent *shim, worker supervise.Claim) []string {
	r.t.Helper()
	var heard []string
	var line []byte
	for quiet := 0; quiet < 10; {
		if err := agent.conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond)); err != nil {
			r.t.Fatal(err)
		}
		part, err := agent.lines.ReadBytes('\n')
		if line = append(line, part...); err != nil {
			quiet++
			r.rowsDue(worker)
			continue
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			r.t.Fatalf("decode %q: %v", line, err)
		}
		line, quiet = nil, 0
		switch f := frame.(type) {
		case shimwire.NegotiateProtocol:
			agent.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			agent.answerState(f.ID, agent.inTurn.Load())
		case shimwire.Prompt:
			r.t.Logf("OBSERVED: the implementer is prompted %.300q", f.Message)
			heard = append(heard, f.Message)
			agent.send(shimwire.Response{ID: f.ID, Command: shimwire.TypePrompt, Success: true})
			agent.send(shimwire.AgentStart{})
			agent.send(shimwire.AgentEnd{})
			agent.send(shimwire.PromptResult{ID: f.ID, AgentInvoked: true})
		}
	}
	return heard
}

func (r *stoppedWaiters) heardOnce(worker supervise.Claim, heard []string, want string) {
	r.t.Helper()
	times := 0
	for _, text := range heard {
		times += strings.Count(text, want)
	}
	if times != 1 {
		r.t.Errorf("the implementer heard %q %d times after the retry, want once", want, times)
	}
	if held := r.claim(worker.Token); held.Pending != nil || held.StopHolds() {
		r.t.Errorf("after the retry the implementer holds %+v and its stop holds: %t, want no task and no stop", held.Pending, held.StopHolds())
	}
}

func TestTheEndOfAWorkersWaitReachesAStoppedWorkerOnceItIsRetried(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		ends func(*stoppedWaiters)
		text string
	}{
		"its time comes": {ends: (*stoppedWaiters).timeComes, text: "The time of your wait " + waiterWait + " came."},
		"its blocker finishes": {ends: (*stoppedWaiters).blockerFinishes,
			text: "Every issue that blocked yours when you declared your wait " + waiterWait + " is done"},
	} {
		for _, restarts := range []bool{false, true} {
			t.Run(name+map[bool]string{true: ", and the daemon starts again"}[restarts], func(t *testing.T) {
				t.Parallel()
				r, workers := newStoppedWaiters(t, 1)
				worker := workers[0]
				r.stops(worker)
				c.ends(r)
				r.staysStopped(worker, 0)
				if wait := r.waitOf(worker); wait == nil || wait.EndedAt != nil {
					t.Fatalf("the wait of the stopped implementer is %+v, want it standing", wait)
				}
				if restarts {
					r.restart()
					r.staysStopped(worker, 0)
				}
				r.heardOnce(worker, r.retries(worker), c.text)
				if wait := r.waitOf(worker); wait == nil || wait.EndedAt == nil {
					t.Errorf("after the retry the wait is %+v, want it ended", wait)
				}
			})
		}
		t.Run(name+", and the stop comes while its word waits for the agent", func(t *testing.T) {
			t.Parallel()
			r, workers := newStoppedWaiters(t, 1)
			worker := workers[0]
			r.deliver(worker.Token, waiterTask)
			c.ends(r)
			r.eventually("the word of the wait behind the task that the agent has not taken", func() bool {
				r.rowsDue(worker)
				return len(r.startRows(worker.Issue, claim.RoleImplementer)) == 1
			})
			if held := r.claim(worker.Token); held.Pending == nil || held.Pending.WaitID != "" {
				t.Fatalf("UNKNOWN: the implementer holds %+v, want the task that keeps the word waiting", held.Pending)
			}
			r.stops(worker)
			r.staysStopped(worker, 0)
			r.heardOnce(worker, r.retries(worker), c.text)
		})
		t.Run(name+", and the stop comes once its word has passed the check of the stop", func(t *testing.T) {
			t.Parallel()
			r, workers := newStoppedWaiters(t, 1)
			worker := workers[0]
			stopped := make(chan string, 1)
			stop := func(issue string) {
				r.handle(worker.Token, supervise.RequestStop{Claim: worker.Token, By: supervise.AskedByOperator, Asked: true})
				stopped <- issue
			}
			r.wordPassed.Store(&stop)
			c.ends(r)
			r.eventually("the stop of the implementer, whose word passed the check", func() bool {
				r.rowsDue(worker)
				held := r.claim(worker.Token)
				return held.State == supervise.StateQueued && held.StopHolds()
			})
			if issue := testwait.Receive(t, "the start that passed the check", stopped); issue != worker.Issue {
				t.Fatalf("UNKNOWN: a start of %s passed the check first, want the word of the implementer of %s", issue, worker.Issue)
			}
			r.staysStopped(worker, 0)
			r.heardOnce(worker, r.retries(worker), c.text)
		})
		t.Run(name+", and the stop comes while the agent holds its word", func(t *testing.T) {
			t.Parallel()
			r, workers := newStoppedWaiters(t, 1)
			worker := workers[0]
			c.ends(r)
			r.eventually("the claim to hold the word of the wait", func() bool {
				r.rowsDue(worker)
				held := r.claim(worker.Token)
				return held.Pending != nil && held.Pending.WaitID == waiterWait
			})
			r.stops(worker)
			r.staysStopped(worker, 0)
			r.heardOnce(worker, r.retries(worker), c.text)
		})
	}
}

// Two workers wait for one blocker. A stop of the one does not keep the other from its work.
func TestABlockerThatFinishesWakesTheWorkerThatIsNotStopped(t *testing.T) {
	t.Parallel()
	r, workers := newStoppedWaiters(t, 2)
	stopped, other := workers[0], workers[1]
	r.stops(stopped)
	r.blockerFinishes()
	r.eventually("the other implementer to hold the word of its wait", func() bool {
		held := r.claim(other.Token)
		return held.Pending != nil && held.Pending.WaitID == waitOfWorker(1)
	})
	r.staysStopped(stopped, 0)
	if wait := r.waitOf(other); wait == nil || wait.EndCause != record.WaitBlockersFinished {
		t.Errorf("the wait of the other implementer is %+v, want it ended by its blocker", wait)
	}
}
