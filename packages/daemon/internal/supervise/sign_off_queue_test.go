package supervise

// The queue the merger's start after the owner's sign-off waits in, as a consumer of the wake
// pacing sees it (dispatch://INFRA-8036): the daemon marks the merger's claim before it runs that
// start (SignOffMarked), and the launch the start raises waits in the pacing's first queue until
// the merger's session is ready or takes a turn; every other start waits in the queue it waited in
// before, and the pacing lets the two queues out at the rate and in the share it did before. The
// machines here run over the package's harness, on the real pacer (internal/wakepace) and the
// harness's own clock, so the queue a launch is read from is the queue it actually joined: the
// line its wake writes names the queue its place came out of (wakeRan, WakeRanFields).

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

// mergerToken is the merger's claim of the issue the harness's claims are of.
const mergerToken claim.Token = "legion-legion-legion-209-merger"

// mergerClaim is the merger's claim token in state, as wakeClaim builds a claim of the daemon.
func mergerClaim(token claim.Token, state ClaimState) Claim {
	c := wakeClaim(token, state)
	c.Role = claim.RoleMerger
	return c
}

// pacedHarnessOf is pacedHarness whose own claim is c, queued in the store, so the harness's
// helpers walk c's machine (launch, connect, register, ready, reach).
func pacedHarnessOf(t *testing.T, c Claim) *harness {
	t.Helper()
	h := newBareHarness(t)
	h.pace = pacedDeps(wakeRate)
	h.pace(&h.deps)
	h.token = c.Token
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	return h
}

// wantNoReason fails the test unless line, a wake's line, names no reason: a wake the second queue
// let out, or one no pacing held, says nothing of why it would go ahead.
func wantNoReason(t *testing.T, line string) {
	t.Helper()
	if strings.Contains(line, "reason=") {
		t.Fatalf("the wake's line names a reason, want none: %s", line)
	}
}

// R2 of dispatch://INFRA-8036: every start but the merger's after the owner's sign-off waits in the
// queue it waited in before, and the pacing keeps its interval and its share. A paced wake of a
// claim with no mark waits in the second queue whatever its role — an implementer's, a planner's,
// a tester's, a reviewer's, an architect's, and a merger's whose start the workflow did not mark,
// as the start of a task with no `acceptance:owner` step is not — and a wake for a waiting message
// and the relaunch of a role whose own process died still wait in the first (dispatch://INFRA-5682
// R1, R2). A later start of the merger in merging, a merge forward or a CI settlement, waits in the
// second queue once the merger's session has been ready since the sign-off marked its claim, or
// has taken a turn since: the merger cases are driven through a machine, the mark, then the ready
// or the turn, then a paced launch, so the queue read is the one the launch joined. And with both
// queues holding places the pacing lets them out first, first, first, second, over and over, each
// let-out exactly one interval after the one before, at the interval of the shipped default of 8
// wakes a minute (config's defaultWorkerWakesPerMinute).
//
// Negative controls: WakeQueue answering the first queue for every merger claim fails the merger
// rows; answering it for a tester's claim fails the tester's row and the pace; and a share that
// lets four first-queue wakes out in a row (wakepace's firstRun at 4) fails the pace.
func TestEveryOtherStartKeepsItsQueueAndThePace(t *testing.T) {
	t.Run("a claim with no mark waits in the second queue whatever its role", func(t *testing.T) {
		for _, role := range []claim.Role{claim.RoleImplementer, claim.RolePlanner, claim.RoleTester, claim.RoleReviewer,
			claim.RoleArchitect, claim.RoleMerger} {
			c := wakeClaim(claim.Token("legion-legion-legion-209-"+string(role)), StateSuspended)
			c.Role = role
			if got := WakeQueue(&c); got != wakepace.Second {
				t.Errorf("a paced wake of the %s's claim with no mark waits in the %s queue, want the second (other)", role, got)
			}
		}
	})

	t.Run("a standing message mark and a charged death still wait in the first queue", func(t *testing.T) {
		messaged := wakeClaim(secondToken, StateSuspended)
		messaged.MessageMarkAt = epoch
		died := wakeClaim(thirdToken, StateWorking)
		died.DeathCharged = true
		for _, c := range []Claim{messaged, died} {
			if got := WakeQueue(&c); got != wakepace.First {
				t.Errorf("a paced wake of %s (message mark %s, death charged %t) waits in the %s queue, want the first (message)",
					c.Token, c.MessageMarkAt, c.DeathCharged, got)
			}
		}
	})

	t.Run("a merger's start the workflow did not mark waits in the second queue", func(t *testing.T) {
		h := pacedHarness(t, wakeRate)
		merger := h.machineFor(mergerClaim(mergerToken, StateQueued))
		h.must(RequestSpawn{Claim: h.token})
		h.mustPostTo(merger, RequestSpawn{Claim: mergerToken})
		h.wantStarts(mergerToken, 0)
		h.clock.Advance(wakeInterval + wakePart)
		merger.Wait()
		h.wantStarts(mergerToken, 1)
		wantNoReason(t, h.wantWakeLine(mergerToken, "queue=other", "turnsWaited=1"))
	})

	t.Run("a later start of the merger after its session was ready waits in the second queue", func(t *testing.T) {
		h := pacedHarnessOf(t, mergerClaim(mergerToken, StateQueued))
		h.must(SignOffMarked{Claim: h.token, At: h.clock.Now()})
		h.clock.Advance(time.Second)
		h.launch()
		h.wantWakeLine(h.token, "queue=message", "turnsWaited=0", "reason=sign-off")
		h.connect()
		h.register()
		h.ready()
		if c := h.claim(); c.SignOffMarked() {
			t.Fatalf("the merger's ready at %s left its sign-off mark of %s standing", c.LastReady, c.SignOffMarkAt)
		}
		// A merge forward or a CI settlement starts the merger again in merging: the start row
		// finds the claim the daemon stopped and resumes it by rule.
		h.must(RequestSuspend{Claim: h.token, By: SuspendedByDaemon, Reason: "its pod was released"})
		h.must(RequestRuleResume{Claim: h.token, Reason: "a merge forward's start"})
		h.wantStarts(h.token, 1)
		h.clock.Advance(wakeInterval + wakePart)
		h.m.Wait()
		h.wantStarts(h.token, 2)
		wantNoReason(t, h.wantWakeLine(h.token, "queue=other", "turnsWaited=1"))
	})

	t.Run("a later start of the merger after its session took a turn waits in the second queue", func(t *testing.T) {
		h := pacedHarnessOf(t, mergerClaim(mergerToken, StateQueued))
		h.reach(StateReady)
		// The sign-off's start meets the merger's live session, so it asks for no launch, and the
		// mark stands until the turn that start's task begins.
		h.clock.Advance(time.Second)
		h.must(SignOffMarked{Claim: h.token, At: h.clock.Now()})
		if c := h.claim(); !c.SignOffMarked() || WakeQueue(&c) != wakepace.First {
			t.Fatalf("the sign-off's mark of %s over a session ready at %s does not stand", c.SignOffMarkAt, c.LastReady)
		}
		h.clock.Advance(time.Second)
		h.reach(StateIdle)
		if c := h.claim(); c.SignOffMarked() {
			t.Fatalf("the merger's turn at %s left its sign-off mark of %s standing", c.LastTurnStart, c.SignOffMarkAt)
		}
		h.must(RequestSuspend{Claim: h.token, By: SuspendedByDaemon, Reason: "its pod was released"})
		h.must(RequestRuleResume{Claim: h.token, Reason: "a CI settlement's start"})
		h.wantStarts(h.token, 1)
		h.clock.Advance(wakeInterval + wakePart)
		h.m.Wait()
		h.wantStarts(h.token, 2)
		wantNoReason(t, h.wantWakeLine(h.token, "queue=other", "turnsWaited=1"))
	})

	t.Run("the pacing lets out three of the first queue to one of the second, an interval apart", func(t *testing.T) {
		h := newBareHarness(t)
		// The pace of the shipped default rate, with no jitter, so each let-out is read at its
		// exact moment: the jitter is the limiter's, and spreads a release past its turn.
		limiter := wakepace.New(wakeRate, 1, nil)
		interval := limiter.Interval()
		if want := 7500 * time.Millisecond; interval != want {
			t.Fatalf("the interval at the shipped default of %d wakes a minute is %s, want %s", wakeRate, interval, want)
		}
		h.deps.WakePace = WakePace{Pacer: NewPacer(limiter, h.deps.Clock), Interval: interval, Rate: wakeRate, Burst: 1}
		own := queuedClaim()
		if err := h.store.PutClaim(h.ctx, own); err != nil {
			t.Fatal(err)
		}
		h.start(own)
		// The harness's own launch takes the fresh bucket's token, so every launch below waits.
		h.must(RequestSpawn{Claim: h.token})

		// The places join in an order that mixes the queues: the queue, not the join, decides.
		type joined struct {
			token claim.Token
			role  claim.Role
			first bool
		}
		order := []joined{{"legion-legion-legion-210-tester", claim.RoleTester, false},
			{"legion-legion-legion-211-merger", claim.RoleMerger, true},
			{"legion-legion-legion-212-tester", claim.RoleTester, false},
			{"legion-legion-legion-213-merger", claim.RoleMerger, true},
			{"legion-legion-legion-214-reviewer", claim.RoleReviewer, true},
			{"legion-legion-legion-215-tester", claim.RoleTester, false},
			{"legion-legion-legion-216-merger", claim.RoleMerger, true},
			{"legion-legion-legion-217-planner", claim.RolePlanner, true},
			{"legion-legion-legion-218-merger", claim.RoleMerger, true}}
		machines := map[claim.Token]*Machine{}
		for _, j := range order {
			c := wakeClaim(j.token, StateQueued)
			c.Role = j.role
			m := h.machineFor(c)
			machines[j.token] = m
			switch {
			case j.first && c.Role == claim.RoleMerger:
				h.mustPostTo(m, SignOffMarked{Claim: j.token, At: h.clock.Now()})
			case j.first:
				h.mustPostTo(m, MessageMarked{Claim: j.token, At: h.clock.Now()})
			}
			h.mustPostTo(m, RequestSpawn{Claim: j.token})
		}
		started := map[claim.Token]int{}
		newly := func() []claim.Token {
			var out []claim.Token
			for _, j := range order {
				machines[j.token].Wait()
				if n := h.starts(j.token); n != started[j.token] {
					started[j.token] = n
					out = append(out, j.token)
				}
			}
			return out
		}
		if got := newly(); len(got) != 0 {
			t.Fatalf("%v launched as they joined, want each to wait for its turn", got)
		}
		// First, first, first, second, and again; the second queue's last place goes out once the
		// first has drained.
		want := []claim.Token{"legion-legion-legion-211-merger", "legion-legion-legion-213-merger", "legion-legion-legion-214-reviewer",
			"legion-legion-legion-210-tester", "legion-legion-legion-216-merger", "legion-legion-legion-217-planner",
			"legion-legion-legion-218-merger", "legion-legion-legion-212-tester", "legion-legion-legion-215-tester"}
		for turn, token := range want {
			h.clock.Advance(interval - time.Nanosecond)
			if got := newly(); len(got) != 0 {
				t.Fatalf("turn %d: %v launched before a whole interval had passed since the turn before", turn+1, got)
			}
			h.clock.Advance(time.Nanosecond)
			if got := newly(); len(got) != 1 || got[0] != token {
				t.Fatalf("turn %d, one interval after the turn before, launched %v; want %s alone (the let-outs go first, first, first, second): %s",
					turn+1, got, token, strings.Join(h.logs.lines("supervise: wake ran"), " | "))
			}
		}
		for _, j := range order {
			queue := "queue=other"
			if j.first {
				queue = "queue=message"
			}
			h.wantWakeLine(j.token, queue)
		}
	})
}

// R1 of dispatch://INFRA-8036: a sign-off mark that reaches a claim whose wake already waits in the
// pacing's second queue moves that wake to the first (markSignOff), as a message mark moves one,
// and the line each wake writes as the first queue lets it out names why it went ahead: the
// merger's "sign-off", the message wake's "message"; a wake of the second queue names no reason.
// The harness's own launch takes the fresh bucket's token, then a tester's launch and the merger's
// join the second queue in that order, the merger's sign-off mark moves the merger's place to the
// first queue, and a message wake joins the first queue behind it. The merger goes out at the
// first turn, the message wake at the second and the tester at the third. Negative control: a mark
// that moves no waiting wake leaves the merger behind the tester, and the message wake goes first.
func TestASignOffMarkMovesAWaitingWakeToTheFirstQueueAndItsLineNamesTheReason(t *testing.T) {
	h := pacedHarness(t, wakeRate)
	tester := h.machineFor(wakeClaim(secondToken, StateQueued))
	merger := h.machineFor(mergerClaim(mergerToken, StateQueued))
	messaged := h.machineFor(wakeClaim(thirdToken, StateSuspended))

	h.must(RequestSpawn{Claim: h.token})
	h.mustPostTo(tester, RequestSpawn{Claim: secondToken})
	h.mustPostTo(merger, RequestSpawn{Claim: mergerToken})
	h.mustPostTo(merger, SignOffMarked{Claim: mergerToken, At: h.clock.Now()})
	if moved := h.logs.lines("its paced wake moves to the first queue", "claim="+string(mergerToken)); len(moved) != 1 {
		t.Fatalf("the merger's mark wrote %d lines of its waiting wake's move, want 1: %s", len(moved),
			strings.Join(h.logs.lines("claim="+string(mergerToken)), " | "))
	}
	h.mustPostTo(messaged, MessageMarked{Claim: thirdToken, At: h.clock.Now()})
	h.mustPostTo(messaged, RequestRuleResume{Claim: thirdToken, Reason: "it owns its issue's phase"})

	order := []claim.Token{mergerToken, thirdToken, secondToken}
	for turn := range order {
		h.clock.Advance(wakeInterval + wakePart)
		for _, m := range []*Machine{tester, merger, messaged} {
			m.Wait()
		}
		for i, token := range order {
			want := 0
			if i <= turn {
				want = 1
			}
			if got := h.starts(token); got != want {
				t.Fatalf("after turn %d %s has launched %d times, want %d: the turns go to %v in that order: %s", turn+1, token, got, want, order,
					strings.Join(h.logs.lines("supervise: wake ran"), " | "))
			}
		}
	}
	h.wantWakeLine(mergerToken, "queue=message", "turnsWaited=1", "reason=sign-off")
	h.wantWakeLine(thirdToken, "queue=message", "turnsWaited=2", "reason=message")
	wantNoReason(t, h.wantWakeLine(secondToken, "queue=other", "turnsWaited=3"))
	wantNoReason(t, h.wantWakeLine(h.token, "queue=other", "turnsWaited=0"))
}
