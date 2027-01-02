package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The wait that a worker declared comes to its end under a person's stop of that worker, or just before the stop. The
// worker stays stopped until a person lifts the stop, and then hears of the end once.

const (
	waiterWait        = "live-wait"
	waiterTask        = "Carry on with the first part."
	waiterOutboxTries = 5
)

// stoppedWaiters is the whole daemon with an implementer for each of some issues, which one blocker can block.
type stoppedWaiters struct {
	*pauseDaemonRig
	blocker  string
	sequence int64
	ticks    int
	// wordPassed runs once, as the outbox has read that no stop holds against a start of an issue and before it records it.
	wordPassed atomic.Pointer[func(issue string)]
}

func newStoppedWaiters(t *testing.T, issues int, blocked bool) (*stoppedWaiters, []supervise.Claim) {
	t.Helper()
	r := &stoppedWaiters{pauseDaemonRig: newPauseDaemonRig(t, nil), sequence: 99}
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
		if blocked {
			r.startsBlockedBy(issue, r.blocker)
		}
		// A retry keeps the run of a step that was entered, and the seeded run was not.
		if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := recordtest.SeedEntry(ctx, tx, r.records, issue, claim.RoleImplementer, record.RunEntry{Entry: 1, Task: "Implement " + issue + "."}, time.Time{})
			return err
		}); err != nil {
			t.Fatalf("enter the step of %s: %v", issue, err)
		}
	}
	r.o.passedStartStop = func(_ context.Context, row record.OutboxRow) {
		if passed := r.wordPassed.Swap(nil); passed != nil {
			(*passed)(row.Issue)
		}
	}
	r.o.outboxSweep = 50 * time.Millisecond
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
	r.sequence++
	r.board.place(r.blocker, "done", "", false)
	r.board.sequence(r.blocker, "V", r.sequence)
	r.applyFact("dispatch", fmt.Sprintf("blocker-done-%d", r.sequence), intake.DispatchIssue{Key: r.blocker, Seq: r.sequence,
		Type: "issue.closed", Status: "done", Title: r.blocker, Rank: "V"})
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

func (r *stoppedWaiters) rowsTried(worker supervise.Claim) bool {
	r.t.Helper()
	kinds := []record.OutboxKind{record.OutboxKindWaitDue, record.OutboxKindSupervise}
	untried := 0
	if err := store.TransactWith(r.ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		due, err := r.records.DueRows(ctx, tx, r.cfg.Project, worker.Issue, kinds, r.later())
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `select count(*) from outbox where kind = any($1) and issue = $2 and lease_token <> ''`,
			[]string{string(kinds[0]), string(kinds[1])}, worker.Issue).Scan(&untried); err != nil {
			return err
		}
		untried += len(due)
		return nil
	}); err != nil {
		r.t.Fatal(err)
	}
	return untried == 0
}

func (r *stoppedWaiters) whileTried(worker supervise.Claim, check func()) {
	r.t.Helper()
	r.ticks++
	r.applyFact("test", fmt.Sprintf("controller-tick-%d", r.ticks), intake.ControllerTick{})
	for range waiterOutboxTries {
		r.rowsDue(worker)
		r.eventually("the outbox to try each row of "+worker.Issue+" that it can take", func() bool { return r.rowsTried(worker) })
		r.settled(worker.Token)
		check()
	}
}

func (r *stoppedWaiters) restart() {
	r.t.Helper()
	boot := r.awaitBootSettled(r.t, 0)
	r.pauseDaemonRig.restart()
	r.awaitBootSettled(r.t, boot)
}

func (r *stoppedWaiters) staysStopped(worker supervise.Claim, launches int) {
	r.t.Helper()
	r.whileTried(worker, func() {
		held, launched := r.claim(worker.Token), len(r.rt.launchesOf(worker.Token))
		if held.State != supervise.StateQueued || !held.StopHolds() || launched != launches {
			r.t.Fatalf("the stopped implementer is %s, its stop holds: %t, and it was launched %d times, want it queued and stopped, and %d launches",
				held.State, held.StopHolds(), launched, launches)
		}
	})
}

func (r *stoppedWaiters) retries(worker supervise.Claim, fresh bool) []string {
	r.t.Helper()
	launches := len(r.rt.launchesOf(worker.Token))
	r.asksAgain(worker, fresh)
	return r.starts(worker, launches, fresh)
}

func (r *stoppedWaiters) asksAgain(worker supervise.Claim, fresh bool) (answer string) {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(worker.Token)+"/retry",
		api.RetryRequest{FreshSession: fresh}, true)
	if status != http.StatusAccepted {
		r.t.Fatalf("retry the implementer = %d; body %s", status, body)
	}
	return string(body)
}

func (r *stoppedWaiters) starts(worker supervise.Claim, launches int, fresh bool) []string {
	r.t.Helper()
	r.eventually("the launch of the retry", func() bool {
		r.rowsDue(worker)
		return len(r.rt.launchesOf(worker.Token)) == launches+1
	})
	launch := lastLaunch(r.t, r.rt.Runtime, worker.Token)
	agent := r.dialShim(launch.BootToken)
	r.awaitState(worker.Token, supervise.StateShimConnected, "the implementer's shim said hello")
	session, file := worker.Session, worker.SessionFile
	if fresh {
		session, file = "ses-fresh", "/sessions/fresh.jsonl"
	}
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{BootToken: launch.BootToken,
		SessionID: session, OmpSessionFile: file, AgentID: session, PluginContract: api.DaemonAPIVersion()}, false)
	if status != http.StatusOK {
		r.t.Fatalf("register the implementer = %d; body %s", status, body)
	}
	var registration claim.RegisterResponse
	if err := json.Unmarshal(body, &registration); err != nil {
		r.t.Fatalf("decode the registration %s: %v", body, err)
	}
	r.logsWait("before the ready of the new process", worker)
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{ClaimToken: worker.Token,
		SessionID: session, Secret: registration.Secret, Generation: launch.Generation}, false); status != http.StatusNoContent {
		r.t.Fatalf("the implementer's ready = %d; body %s", status, body)
	}
	r.logsWait("after the ready of the new process", worker)
	return r.hears(agent, worker)
}

func (r *stoppedWaiters) logsWait(when string, worker supervise.Claim) {
	r.t.Helper()
	if wait := r.waitOf(worker); wait == nil || wait.EndedAt == nil {
		r.t.Logf("OBSERVED: %s the wait stands: %+v", when, wait)
	} else {
		r.t.Logf("OBSERVED: %s the wait has ended, by %q", when, wait.EndCause)
	}
}

func (r *stoppedWaiters) hears(agent *shim, worker supervise.Claim) []string {
	r.t.Helper()
	var heard []string
	var line []byte
	quiet := 0
	r.rowsDue(worker)
	r.eventually("the implementer to end each turn it was given, and the outbox's tries to bring no other", func() bool {
		if err := agent.conn.SetReadDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
			r.t.Fatal(err)
		}
		part, err := agent.lines.ReadBytes('\n')
		if line = append(line, part...); err != nil {
			tried := r.rowsTried(worker)
			if held := r.claim(worker.Token); !tried || held.State != supervise.StateIdle || held.Pending != nil {
				return false
			}
			if quiet++; quiet == waiterOutboxTries {
				return true
			}
			r.rowsDue(worker)
			return false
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
		return false
	})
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

func (r *stoppedWaiters) wakesNoMore(worker supervise.Claim) {
	r.t.Helper()
	ended := r.waitOf(worker)
	if ended == nil || ended.EndedAt == nil {
		r.t.Fatalf("after the retry the wait is %+v, want it ended", ended)
	}
	again := func(time int) {
		r.applyFact("outbox", fmt.Sprintf("wait-due-again-%d", time), intake.WaitDue{Issue: worker.Issue, ID: ended.ID})
		r.blockerFinishes()
	}
	again(1)
	r.restart()
	again(2)
	woken := func() bool {
		held := r.claim(worker.Token)
		return held.Pending != nil && held.Pending.WaitID != "" ||
			r.count(`select count(*) from outbox where kind = 'supervise' and issue = $1 and payload->>'waitId' <> ''`, worker.Issue) != 0
	}
	woke := woken()
	r.whileTried(worker, func() { woke = woke || woken() })
	if woke {
		r.t.Errorf("the end of a wait that the implementer has heard of woke it once more: it holds %+v", r.claim(worker.Token).Pending)
	}
	if now := r.waitOf(worker); now == nil || now.EndedAt == nil || !now.EndedAt.Equal(*ended.EndedAt) {
		r.t.Errorf("the wait ended once more: %+v, and before %+v", now, ended)
	}
}

// A stopped worker hears of the end of its wait once it is retried. Each case runs a daemon rig of its own, side
// by side, and as one test of twelve cases they took up to 59.4 s in a shard of daemon_test. So for each end of
// the wait, the stops before its word and the stops around its word are a test of their own, in a part of its own.
func TestAWaitWhoseTimeComesReachesAStoppedWorkerOnceItIsRetried(t *testing.T) {
	t.Parallel()
	requireAWaitReachesAStoppedWorker(t, aWaitsTimeComes)
}

func TestAWaitWhoseBlockerFinishesReachesAStoppedWorkerOnceItIsRetried(t *testing.T) {
	t.Parallel()
	requireAWaitReachesAStoppedWorker(t, aWaitsBlockerFinishes)
}

func TestAWaitWhoseTimeComesReachesAWorkerStoppedAroundItsWordOnceItIsRetried(t *testing.T) {
	t.Parallel()
	requireAWaitReachesAWorkerStoppedAroundItsWord(t, aWaitsTimeComes)
}

func TestAWaitWhoseBlockerFinishesReachesAWorkerStoppedAroundItsWordOnceItIsRetried(t *testing.T) {
	t.Parallel()
	requireAWaitReachesAWorkerStoppedAroundItsWord(t, aWaitsBlockerFinishes)
}

// stoppedWaitEnd is one way a worker's wait ends. Its name begins the name of each case of it.
type stoppedWaitEnd struct {
	name    string
	blocked bool
	ends    func(*stoppedWaiters)
	text    string
}

var (
	aWaitsTimeComes       = stoppedWaitEnd{name: "its time comes", ends: (*stoppedWaiters).timeComes, text: "The time of your wait " + waiterWait + " came."}
	aWaitsBlockerFinishes = stoppedWaitEnd{name: "its blocker finishes", blocked: true, ends: (*stoppedWaiters).blockerFinishes,
		text: "Every issue that blocked yours when you declared your wait " + waiterWait + " is done"}
)

func requireAWaitReachesAStoppedWorker(t *testing.T, c stoppedWaitEnd) {
	t.Helper()
	name := c.name
	for _, restarts := range []bool{false, true} {
		t.Run(name+map[bool]string{true: ", and the daemon starts again"}[restarts], func(t *testing.T) {
			t.Parallel()
			r, workers := newStoppedWaiters(t, 1, c.blocked)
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
			r.heardOnce(worker, r.retries(worker, false), c.text)
			r.wakesNoMore(worker)
		})
	}
	t.Run(name+", and the retry asks for a fresh session", func(t *testing.T) {
		t.Parallel()
		r, workers := newStoppedWaiters(t, 1, c.blocked)
		worker := workers[0]
		r.stops(worker)
		c.ends(r)
		r.staysStopped(worker, 0)
		for _, heard := range r.retries(worker, true) {
			if strings.Contains(heard, c.text) {
				t.Errorf("an agent in a fresh session heard of the wait of the session before: %q", heard)
			}
		}
		r.wakesNoMore(worker)
	})
}

func requireAWaitReachesAWorkerStoppedAroundItsWord(t *testing.T, c stoppedWaitEnd) {
	t.Helper()
	name := c.name
	t.Run(name+", and the stop comes while its word waits for the agent", func(t *testing.T) {
		t.Parallel()
		r, workers := newStoppedWaiters(t, 1, c.blocked)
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
		r.heardOnce(worker, r.retries(worker, false), c.text)
	})
	t.Run(name+", and the stop comes once its word has passed the check of the stop", func(t *testing.T) {
		t.Parallel()
		r, workers := newStoppedWaiters(t, 1, c.blocked)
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
		r.heardOnce(worker, r.retries(worker, false), c.text)
	})
	t.Run(name+", and the stop comes while the agent holds its word", func(t *testing.T) {
		t.Parallel()
		r, workers := newStoppedWaiters(t, 1, c.blocked)
		worker := workers[0]
		c.ends(r)
		r.eventually("the claim to hold the word of the wait", func() bool {
			r.rowsDue(worker)
			held := r.claim(worker.Token)
			return held.Pending != nil && held.Pending.WaitID == waiterWait
		})
		r.stops(worker)
		r.staysStopped(worker, 0)
		r.heardOnce(worker, r.retries(worker, false), c.text)
	})
}

// Two workers wait for one blocker. A stop of the one does not keep the other from its work.
func TestABlockerThatFinishesWakesTheWorkerThatIsNotStopped(t *testing.T) {
	t.Parallel()
	r, workers := newStoppedWaiters(t, 2, true)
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
	r.heardOnce(stopped, r.retries(stopped, false), "when you declared your wait "+waiterWait+" is done")
	if launched := r.rt.launchesOf(other.Token); len(launched) != 0 {
		t.Errorf("the retry of the one implementer launched the other: %+v", launched)
	}
}

// An issue with an open blocker gets no admission slot, and the time of a wait gives no leave to start without one. So the
// worker that a person retried starts once the blocker is done, and hears then that the time of its wait came. The worker
// that nobody stopped runs, and hears of it at that time.
func TestARetriedWorkerOfABlockedIssueHearsOfItsWaitOnceTheBlockerIsDone(t *testing.T) {
	t.Parallel()
	r, workers := newStoppedWaiters(t, 2, true)
	worker, other := workers[0], workers[1]
	r.stops(worker)
	r.timeComes()
	r.eventually("the implementer that nobody stopped to hold the word of its wait", func() bool {
		r.rowsDue(other)
		held := r.claim(other.Token)
		return held.Pending != nil && held.Pending.WaitID == waitOfWorker(1)
	})
	waits := func(when string) {
		t.Helper()
		r.staysStopped(worker, 0)
		if held := r.claim(worker.Token); held.Pending != nil {
			t.Fatalf("%s the stopped implementer was given %+v, want nothing while its blocker is open", when, held.Pending)
		}
	}
	waits("before the retry")
	if answer := r.asksAgain(worker, false); !strings.Contains(answer, r.blocker) {
		t.Errorf("the retry answers %q, want it to name the blocker %s", answer, r.blocker)
	}
	waits("after the retry")
	again := func(time int) {
		r.applyFact("outbox", fmt.Sprintf("wait-due-blocked-%d", time), intake.WaitDue{Issue: worker.Issue, ID: waiterWait})
		r.applyFact("api", fmt.Sprintf("another-fact-%d", time), intake.ControllerTick{})
	}
	again(1)
	waits("after the time came again")
	r.restart()
	again(2)
	waits("after the daemon started again")
	r.blockerFinishes()
	heard := r.starts(worker, 0, false)
	r.heardOnce(worker, heard, "The time of your wait "+waiterWait+" came.")
	for _, text := range heard {
		if strings.Contains(text, "Every issue that blocked yours") {
			t.Errorf("the implementer heard of the end of one wait twice: %q", text)
		}
	}
	if launched := len(r.rt.launchesOf(worker.Token)); launched != 1 {
		t.Errorf("the retried implementer was launched %d times, want once", launched)
	}
	r.wakesNoMore(worker)
}

// A retry in a fresh session waits for the admission as the retry in the worker's own session does. The new session knows
// nothing of the wait, so it hears nothing of its end.
func TestAFreshRetryOfABlockedIssuesWorkerStartsOnceTheBlockerIsDone(t *testing.T) {
	t.Parallel()
	r, workers := newStoppedWaiters(t, 1, true)
	worker := workers[0]
	r.stops(worker)
	if answer := r.asksAgain(worker, true); !strings.Contains(answer, r.blocker) {
		t.Errorf("the fresh retry answers %q, want it to name the blocker %s", answer, r.blocker)
	}
	r.staysStopped(worker, 0)
	if held := r.claim(worker.Token); held.Session != "" {
		t.Errorf("after the fresh retry the implementer records session %q, want it left behind", held.Session)
	}
	r.timeComes()
	r.staysStopped(worker, 0)
	r.restart()
	r.staysStopped(worker, 0)
	r.blockerFinishes()
	heard := r.starts(worker, 0, true)
	for _, text := range heard {
		if strings.Contains(text, "The time of your wait") || strings.Contains(text, "Every issue that blocked yours") {
			t.Errorf("the new session heard of a wait that the old one declared: %q", text)
		}
	}
	r.heardOnce(worker, heard, "Implement "+worker.Issue+".")
	if launched := len(r.rt.launchesOf(worker.Token)); launched != 1 {
		t.Errorf("the implementer was launched %d times after the fresh retry, want once", launched)
	}
}

// The outbox reads first that no stop holds against the start of the word, and a stop can come after that read.
func TestAStopThatMeetsTheStartOfTheWordOfAWorkersWaitKeepsTheWord(t *testing.T) {
	t.Parallel()
	for name, cuts := range map[string]bool{
		"the stop took its number before the word": false,
		"the stop cuts the launch of the start":    true,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newHeldWords(t, []record.Issue{implementingRoot()}, claim.RoleImplementer)
			takeNumber := outboxStopRow(w.st)
			w.sup.deps.StopRow = takeNumber
			if !cuts {
				number, err := takeNumber(w.ctx)
				if err != nil {
					t.Fatal(err)
				}
				w.sup.deps.StopRow = func(context.Context) (int64, error) { return number, nil }
			}
			w.restores()
			stopped := make(chan error, 1)
			stop := sync.OnceFunc(func() {
				stopped <- w.machine.Handle(w.ctx, supervise.RequestStop{Claim: w.token, By: supervise.AskedByOperator, Asked: true})
			})
			cut := true
			launches := func(ctx context.Context) error {
				if !cut {
					return nil
				}
				go stop()
				<-ctx.Done()
				return ctx.Err()
			}
			if cuts {
				w.rt.OnSpawn, w.rt.OnResume = launches, launches
			} else {
				w.runner.passedStartStop = func(context.Context, record.OutboxRow) { stop() }
			}
			id := w.queue(w.waitTimeCame())
			if err := testwait.Receive(t, "the stop that meets the start", stopped); err != nil {
				t.Fatalf("stop the implementer: %v", err)
			}
			cut = false
			for range 2 {
				if held := w.machine.Claim(); held.State != supervise.StateQueued || !held.StopHolds() {
					t.Fatalf("the implementer is %s, and its stop holds: %t; want it stopped", held.State, held.StopHolds())
				}
				if _, _, waits := rowUnder(t, w.pool, id); !waits {
					t.Fatal("the word of the wait left the outbox under the stop, want it kept for the retry")
				}
				w.run(id)
			}
			if err := w.machine.Handle(w.ctx, supervise.RequestAskedRetry{Claim: w.token, By: supervise.AskedByOperator}); err != nil {
				t.Fatalf("retry the implementer: %v", err)
			}
			readyUp(w.ctx, t, w.machine, w.token)
			for range 3 {
				w.run(id)
			}
			w.said("The time of your wait wait-9 came.")
			wantRowDone(t, w.pool, id)
		})
	}
}
