package supervise

// An agent's first start in its issue's run, as the wake pacing and the claim's record see it
// (dispatch://INFRA-9073/spec#b-r-first-start-first): the launch of a claim that has run no
// process in its issue's run waits in the pacing's new queue, ahead of every restart, whatever
// mark the claim carries, and the claim records each run it ran a process in where its process
// starts, is first found gone and is let go alive (Claim.ProcessRun). The machines here run over
// the package's harness, on the real pacer (internal/wakepace) and the harness's own clock, with a
// stub of the daemon's reader of the issue's run (Deps.IssueRun).

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

// issueRuns stands in for the daemon's reader of the run of a claim's issue (Deps.IssueRun): it
// answers each read with the next of runs, the last again once they run out, or with err where
// it is set, and counts its reads.
type issueRuns struct {
	mu    sync.Mutex
	runs  []uint64
	err   error
	reads int
}

func (r *issueRuns) read(context.Context, Claim) (uint64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reads++
	if r.err != nil {
		return 0, r.err
	}
	run := r.runs[0]
	if len(r.runs) > 1 {
		r.runs = r.runs[1:]
	}
	return run, nil
}

// readsSoFar is how many reads the stub has answered.
func (r *issueRuns) readsSoFar() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reads
}

// issueRunHarness is newHarnessOf over c whose machines read their issue's run through runs, with
// no pacing: every launch runs where it is raised.
func issueRunHarness(t *testing.T, c Claim, runs *issueRuns) *harness {
	t.Helper()
	h := newBareHarness(t)
	h.deps.IssueRun = runs.read
	h.token = c.Token
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	return h
}

// wantProcessRun is the claim's record of the newest run it ran a process in, in memory and in
// the store alike.
func (h *harness) wantProcessRun(when string, want uint64) {
	h.t.Helper()
	for whose, c := range map[string]Claim{"machine": h.claim(), "store": h.store.load(h.token)} {
		if c.ProcessRun != want {
			h.t.Fatalf("%s, the %s's claim records run %d as the newest it ran a process in, want %d", when, whose, c.ProcessRun, want)
		}
	}
}

// The rule over every shape of claim: a launch of a claim that has run no process in its issue's
// run is a first start, in the new queue whatever its mark; a claim that ran one in the run, or
// that records a process alive now, restarts in the queue its reason names; a plugin refresh and a
// launch of no run read are never first starts.
//
// Negative controls: FirstStart reading the claim's Generation or its launches in place of
// ProcessRun fails the re-admitted row and the rows of a claim that never ran; a mark ahead of the
// class fails the marked rows; a live process read by ProcessRun alone fails the live rows.
func TestAFirstStartIsALaunchOfAClaimThatRanNoProcessInItsIssuesRun(t *testing.T) {
	t.Parallel()
	alive := func(c *Claim) {
		c.Generation = 3
		c.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: c.Token, Incarnation: "4242:77"}
	}
	ended := func(c *Claim) {
		alive(c)
		c.ProcessEnded = EndedProcess{At: epoch, Generation: c.Generation, Incarnation: c.Locator.Incarnation}
	}
	messaged := func(c *Claim) { c.MessageMarkAt = epoch }
	signedOff := func(c *Claim) { c.SignOffMarkRow, c.LastStartRow, c.SignOffMarkAt = 41, 41, epoch }
	for _, row := range []struct {
		name       string
		set        []func(*Claim)
		processRun uint64
		kind       WakeKind
		run        uint64
		want       wakepace.Queue
	}{
		{name: "a claim that never ran, at run 1", kind: WakeLaunch, run: 1, want: wakepace.New},
		{name: "a claim that never ran, with a message mark", set: []func(*Claim){messaged}, kind: WakeLaunch, run: 1, want: wakepace.New},
		{name: "a claim that never ran, with a sign-off mark", set: []func(*Claim){signedOff}, kind: WakeLaunch, run: 1, want: wakepace.New},
		{name: "a claim that ran in run 1, at the re-admitted run 2", processRun: 1, kind: WakeLaunch, run: 2, want: wakepace.New},
		{name: "a claim that ran in run 2, at run 2", processRun: 2, kind: WakeLaunch, run: 2, want: wakepace.Second},
		{name: "a claim that ran in run 2, at run 2, with a message mark", set: []func(*Claim){messaged}, processRun: 2, kind: WakeLaunch, run: 2, want: wakepace.First},
		{name: "a claim that ran in run 2, at run 2, with a sign-off mark", set: []func(*Claim){signedOff}, processRun: 2, kind: WakeLaunch, run: 2, want: wakepace.First},
		{name: "a claim recording a live process, at run 1", set: []func(*Claim){alive}, kind: WakeLaunch, run: 1, want: wakepace.Second},
		{name: "a claim recording a live process, at run 9, with a message mark", set: []func(*Claim){alive, messaged}, kind: WakeLaunch, run: 9, want: wakepace.First},
		{name: "a claim recording a process whose end is recorded, at a later run", set: []func(*Claim){ended}, processRun: 1, kind: WakeLaunch, run: 2, want: wakepace.New},
		{name: "a claim recording a process whose end is recorded, at its run", set: []func(*Claim){ended}, processRun: 2, kind: WakeLaunch, run: 2, want: wakepace.Second},
		{name: "a plugin refresh of a claim that never ran", kind: WakePluginRefresh, run: 1, want: wakepace.Second},
		{name: "a plugin refresh of a claim that never ran, with a message mark", set: []func(*Claim){messaged}, kind: WakePluginRefresh, run: 1, want: wakepace.First},
		{name: "a launch of a claim that never ran, at no run read", kind: WakeLaunch, run: 0, want: wakepace.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := wakeClaim(secondToken, StateSuspended)
			c.ProcessRun = row.processRun
			for _, set := range row.set {
				set(&c)
			}
			if got := WakeQueue(&c, row.kind, row.run); got != row.want {
				t.Errorf("a %s wake waits in the %s queue, want the %s", row.kind, got, row.want)
			}
			if got, want := FirstStart(&c, row.kind, row.run), row.want == wakepace.New; got != want {
				t.Errorf("FirstStart = %t, want %t", got, want)
			}
		})
	}
}

// The first start of a claim in its issue's run joins the new queue and goes out before a restart
// that joined ahead of it, and a message mark that comes while it waits leaves it there; its
// join's line and its let-out's line name the queue new, the let-out naming no reason. The launch
// try that starts its process records the run its start serves, from memory.
//
// Negative controls: WakeQueue answering the first queue for a marked claim before the class, or
// markMessage moving a new-queue place, fails the queue read after the mark; placeFor reading
// WakeQueue with no run fails the first read; a launch try that records no run fails the last.
func TestAFirstStartWaitsInTheNewQueueAheadOfARestartWhateverItsMark(t *testing.T) {
	t.Parallel()
	runs := &issueRuns{runs: []uint64{4}}
	h := pacedHarness(t, wakeRate, func(d *Deps) { d.IssueRun = runs.read })
	pacer := h.deps.WakePace.Pacer
	pacer.Join(wakepace.Second) // Spend the burst.
	restarted := wakeClaim(secondToken, StateSuspended)
	restarted.ProcessRun = 4
	restart := h.machineFor(restarted)
	h.mustPostTo(restart, RequestRuleResume{Claim: secondToken, Reason: "a CI settlement's start"})
	if place := waitingPlace(t, restart); place.Queue() != wakepace.Second {
		t.Fatalf("the restart of a claim that ran in the run waits in the %s queue, want the second", place.Queue())
	}

	h.must(RequestSpawn{Claim: h.token, Start: StartWork{Phase: phase.Implementing, Generation: 4}})
	place := waitingPlace(t, h.m)
	if place.Queue() != wakepace.New || !place.Before(waitingPlace(t, restart)) {
		t.Fatalf("the first start waits in the %s queue, before the restart %t; want the new queue ahead of it",
			place.Queue(), place.Before(waitingPlace(t, restart)))
	}
	if lines := h.logs.lines("supervise: this launch waits for its turn in the wake pacing", "claim="+string(h.token), "queue=new", "newQueue=1"); len(lines) != 1 {
		t.Fatalf("the first start's join lines naming the new queue = %v, want one", h.logs.lines("supervise: this launch waits for its turn"))
	}

	h.must(MessageMarked{Claim: h.token, At: h.clock.Now()})
	if !h.claim().MessageMarked() || waitingPlace(t, h.m) != place || place.Queue() != wakepace.New {
		t.Fatalf("after the message mark (standing %t) the first start waits at another place or in the %s queue, want its place in the new queue",
			h.claim().MessageMarked(), place.Queue())
	}
	if lines := h.logs.lines("its paced wake moves"); len(lines) != 0 {
		t.Fatalf("the mark wrote a move line over a first start's place: %v", lines)
	}

	h.advanceToTurn(h.m)
	h.wantStarts(h.token, 1)
	h.wantStarts(secondToken, 0)
	wantNoReason(t, h.wantWakeLine(h.token, "queue=new", "turnsWaited=1"))
	h.wantProcessRun("after the first start's process started", 4)
	h.advanceToTurn(restart)
	h.wantStarts(secondToken, 1)
	wantNoReason(t, h.wantWakeLine(secondToken, "queue=other"))
}

// A place the boot took outside the new queue for what is now a first start is given up, and the
// launch joins the new queue afresh, saying so; a first start the boot placed in the new queue
// keeps that place.
//
// Negative control: placeFor's carried branch left as it was leaves the first row waiting in the
// second queue.
func TestAFirstStartGivesUpACarriedPlaceOutsideTheNewQueue(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		carried wakepace.Queue
	}{
		{name: "a carried place in the second queue", carried: wakepace.Second},
		{name: "a carried place in the new queue", carried: wakepace.New},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			runs := &issueRuns{runs: []uint64{1}}
			h := pacedHarness(t, wakeRate, func(d *Deps) { d.IssueRun = runs.read })
			pacer := h.deps.WakePace.Pacer
			pacer.Join(wakepace.Second) // Spend the burst.
			carried := pacer.Join(row.carried)
			h.must(RequestSpawn{Claim: h.token, Place: carried})
			place := waitingPlace(t, h.m)
			gaveUp := h.logs.lines("supervise: the place this first start's caller took waits outside the new queue", "carriedQueue="+row.carried.String())
			switch row.carried {
			case wakepace.New:
				if place != carried || len(gaveUp) != 0 {
					t.Fatalf("the first start waits at another place than the new-queue place it carried, or wrote %v", gaveUp)
				}
			default:
				if place == carried || place.Queue() != wakepace.New || !carried.Estimate().IsZero() || len(gaveUp) != 1 {
					t.Fatalf("the first start waits at the carried place %t in the %s queue, the carried place still waiting %t, lines %v; want a new-queue place and the carried one given up with its line",
						place == carried, place.Queue(), !carried.Estimate().IsZero(), gaveUp)
				}
			}
		})
	}
}

// The let-go of a process the claim records alive stamps the run of its issue read then, and the
// first gone verdict of a process stamps the run read at that verdict, which the let-go of that
// dead process then leaves standing: the claim ran its process in the run the verdict read, and
// nothing is read again. A launch try that starts a process records the run its start serves,
// read from memory, and no stamp lowers the record.
//
// Negative controls: letGo stamping nothing fails the first row; markProcessEnded stamping nothing
// fails the second's first read; letGo stamping a process whose end is recorded fails the second
// row's last read; a stamp that overwrites in place of keeping the larger fails the third.
func TestAClaimRecordsTheRunsItRanAProcessIn(t *testing.T) {
	t.Parallel()
	t.Run("the let-go of a live process stamps the run read then", func(t *testing.T) {
		t.Parallel()
		runs := &issueRuns{runs: []uint64{3}}
		h := issueRunHarness(t, queuedClaim(), runs)
		h.reach(StateIdle)
		h.wantProcessRun("before the let-go", 0)
		h.must(RequestSuspend{Claim: h.token, By: SuspendedByDaemon, Reason: "its pod was released"})
		h.wantState(StateSuspended)
		h.wantProcessRun("after the let-go of its live process", 3)
	})

	t.Run("the first gone verdict stamps the run, and the let-go of the dead process keeps it", func(t *testing.T) {
		t.Parallel()
		runs := &issueRuns{runs: []uint64{2, 9}}
		h := issueRunHarness(t, queuedClaim(), runs)
		h.reach(StateReady)
		h.observe(runtime.Gone)
		h.relaunched()
		if got := runs.readsSoFar(); got != 1 {
			t.Fatalf("the death and its relaunch read the run %d times, want once, at the gone verdict", got)
		}
		h.wantProcessRun("after the death's relaunch", 2)
	})

	t.Run("a launch try that starts a process records its start's run", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.must(RequestSpawn{Claim: h.token, Start: StartWork{Phase: phase.Implementing, Generation: 5}})
		h.wantProcessRun("after the start's process started", 5)
		h.relaunched()
		h.must(RequestSuspend{Claim: h.token, By: SuspendedByDaemon, Reason: "its pod was released"})
		h.must(RequestRuleResume{Claim: h.token, Reason: "an older run's retry", Start: StartWork{Phase: phase.Implementing, Generation: 2}})
		h.wantStarts(h.token, 2)
		h.wantProcessRun("after an older run's start", 5)
	})
}

// A read of the issue's run that fails at a stamp logs a Warn line and stamps the newest run the
// claim itself knows of: here the run it last served.
//
// Negative control: a failed read that stamps nothing fails the record; one that stamps in
// silence fails the line.
func TestAStampWhoseReadFailsTakesTheRunTheClaimKnows(t *testing.T) {
	t.Parallel()
	runs := &issueRuns{err: errors.New("the record did not answer")}
	c := queuedClaim()
	c.ServingGeneration = 6
	h := issueRunHarness(t, c, runs)
	h.reach(StateReady)
	h.must(RequestSuspend{Claim: h.token, By: SuspendedByDaemon, Reason: "its pod was released"})
	h.wantProcessRun("after a let-go whose read failed", 6)
	lines := h.logs.lines("could not read the run of the claim's issue", "at=let-go", "run=6", "the record did not answer")
	if len(lines) != 1 || !strings.Contains(lines[0], "level=WARN") {
		t.Fatalf("the failed read's lines = %v, want one Warn line naming the let-go, the run stamped and the error", lines)
	}
}

// The controller's suspension of a first start that waits in the new queue keeps its position, and
// the resume takes it back in the new queue, with its original join, ahead of a first start that
// joined while it was suspended; its let-out's line names the kept place and the queue new.
//
// Negative control: a resume that joins the back of its queue lets the later first start out
// first.
func TestAKeptFirstStartReturnsToTheNewQueueAheadOfALaterOne(t *testing.T) {
	t.Parallel()
	runs := &issueRuns{runs: []uint64{1}}
	h := pacedHarness(t, wakeRate, func(d *Deps) { d.IssueRun = runs.read })
	pacer := h.deps.WakePace.Pacer
	pacer.Join(wakepace.Second) // Spend the burst.
	h.must(RequestSpawn{Claim: h.token})
	original := waitingPlace(t, h.m)
	if original.Queue() != wakepace.New {
		t.Fatalf("the first start waits in the %s queue, want the new", original.Queue())
	}
	joined := original.JoinedAt()
	h.must(RequestSuspend{Claim: h.token, By: SuspendedByController, Reason: "restart this agent"})
	h.wantState(StateSuspended)
	// Stay suspended beyond the old turn: the kept position spends no turn.
	h.clock.Advance(2 * (wakeInterval + wakePart))
	pacer.Join(wakepace.Second) // Spend the refilled burst.
	later := h.machineFor(wakeClaim(secondToken, StateQueued))
	h.mustPostTo(later, RequestSpawn{Claim: secondToken})
	if place := waitingPlace(t, later); place.Queue() != wakepace.New {
		t.Fatalf("the later first start waits in the %s queue, want the new", place.Queue())
	}

	h.must(RequestResume{Claim: h.token, By: SuspendedByController})
	returned := waitingPlace(t, h.m)
	if returned.Queue() != wakepace.New || !returned.Before(waitingPlace(t, later)) || !returned.JoinedAt().Equal(joined) {
		t.Fatalf("the returned place waits in the %s queue, joined %s, before the later first start %t; want the new queue, the old join %s, ahead of it",
			returned.Queue(), returned.JoinedAt(), returned.Before(waitingPlace(t, later)), joined)
	}
	h.advanceToTurn(h.m)
	h.wantStarts(h.token, 1)
	h.wantStarts(secondToken, 0)
	h.wantWakeLine(h.token, "keptPlace=true", "queue=new",
		"joinedAt="+joined.Truncate(time.Millisecond).Format("2006-01-02T15:04:05.000Z07:00"))
	h.advanceToTurn(later)
	h.wantStarts(secondToken, 1)
	h.wantWakeLine(secondToken, "queue=new")
}
