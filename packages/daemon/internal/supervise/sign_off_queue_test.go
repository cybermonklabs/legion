package supervise

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

func (h *harness) startedBy(m *Machine, row int64) {
	h.t.Helper()
	if err := m.StartedBy(h.ctx, StartRow{ID: row}); err != nil {
		h.t.Fatalf("record start row %d against %s: %v", row, m.Claim().Token, err)
	}
}

func (h *harness) signOffStart(m *Machine, row int64) {
	h.t.Helper()
	h.startedBy(m, row)
	h.mustPostTo(m, SignOffMarked{Claim: m.Claim().Token, Row: row, At: h.clock.Now()})
}

const mergerToken claim.Token = "legion-legion-legion-209-merger"

func mergerClaim(token claim.Token, state ClaimState) Claim {
	c := wakeClaim(token, state)
	c.Role = claim.RoleMerger
	return c
}

func pacedHarnessOf(t *testing.T, c Claim) *harness {
	t.Helper()
	h := newBareHarness(t)
	h.pace = pacedDeps(wakeRate)
	h.pace(&h.deps)
	h.token = c.Token
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	return h
}

func wantNoReason(t *testing.T, line string) {
	t.Helper()
	if strings.Contains(line, "reason=") {
		t.Fatalf("the wake's line names a reason, want none: %s", line)
	}
}

func TestEveryOtherStartKeepsItsQueueAndThePace(t *testing.T) {
	t.Parallel()
	t.Run("a claim with no mark waits in the second queue whatever its role", func(t *testing.T) {
		for _, role := range []claim.Role{claim.RoleImplementer, claim.RolePlanner, claim.RoleTester, claim.RoleReviewer,
			claim.RoleArchitect, claim.RoleMerger} {
			c := endedClaim(claim.Token("legion-legion-legion-209-" + string(role)))
			c.Role = role
			if got := WakeQueue(&c); got != wakepace.Second {
				t.Errorf("a paced wake of the %s's claim with no mark waits in the %s queue, want the second (other)", role, got)
			}
		}
	})

	t.Run("a standing message mark and a charged death still wait in the first queue", func(t *testing.T) {
		messaged := endedClaim(secondToken)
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
		h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})
		h.mustPostTo(merger, RequestSpawn{Claim: mergerToken, From: AutomaticLaunch()})
		h.wantStarts(mergerToken, 0)
		h.clock.Advance(wakeInterval + wakePart)
		testwait.Returns(t, "the merger's decisions in flight to end", merger.Wait)
		h.wantStarts(mergerToken, 1)
		wantNoReason(t, h.wantWakeLine(mergerToken, "queue=other", "turnsWaited=1"))
	})

	t.Run("a later start of the merger after its session was ready waits in the second queue", func(t *testing.T) {
		h := pacedHarnessOf(t, mergerClaim(mergerToken, StateQueued))
		h.signOffStart(h.m, 41)
		h.clock.Advance(time.Second)
		h.launch()
		h.wantWakeLine(h.token, "queue=message", "turnsWaited=0", "reason=sign-off")
		h.connect()
		h.register()
		h.ready()
		if c := h.claim(); c.SignOffMarked() {
			t.Fatalf("the merger's ready at %s left its sign-off mark of %s standing", c.LastReady, c.SignOffMarkAt)
		}
		h.must(RequestEnd{Claim: h.token, Reason: "its pod was released"})
		h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})
		h.wantStarts(h.token, 1)
		h.clock.Advance(wakeInterval + wakePart)
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		h.wantStarts(h.token, 2)
		wantNoReason(t, h.wantWakeLine(h.token, "queue=other", "turnsWaited=1"))
	})

	t.Run("a later start of the merger after its session took a turn waits in the second queue", func(t *testing.T) {
		h := pacedHarnessOf(t, mergerClaim(mergerToken, StateQueued))
		h.reach(StateReady)
		h.clock.Advance(time.Second)
		h.signOffStart(h.m, 41)
		if c := h.claim(); !c.SignOffMarked() || WakeQueue(&c) != wakepace.First {
			t.Fatalf("the sign-off's mark of %s over a session ready at %s does not stand", c.SignOffMarkAt, c.LastReady)
		}
		h.clock.Advance(time.Second)
		h.reach(StateIdle)
		if c := h.claim(); c.SignOffMarked() {
			t.Fatalf("the merger's turn at %s left its sign-off mark of %s standing", c.LastTurnStart, c.SignOffMarkAt)
		}
		h.must(RequestEnd{Claim: h.token, Reason: "its pod was released"})
		h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})
		h.wantStarts(h.token, 1)
		h.clock.Advance(wakeInterval + wakePart)
		testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
		h.wantStarts(h.token, 2)
		wantNoReason(t, h.wantWakeLine(h.token, "queue=other", "turnsWaited=1"))
	})

	budgetSpentThenRetried := func(t *testing.T, row int64) *harness {
		t.Helper()
		h := pacedHarnessOf(t, mergerClaim(mergerToken, StateQueued))
		at := h.clock.Now()
		h.signOffStart(h.m, 41)
		h.rt.ScriptSpawn(fake.SpawnResult{Err: errBoom}, fake.SpawnResult{Err: errBoom}, fake.SpawnResult{Err: errBoom})
		if err := h.handle(RequestSpawn{Claim: h.token, From: AutomaticLaunch()}); !errors.Is(err, errBoom) {
			t.Fatalf("the marked start's launch = %v, want the runtime's last refusal", err)
		}
		h.wantState(StateFailed)
		h.wantWakeLine(h.token, "queue=message", "turnsWaited=0", "reason=sign-off")
		if c := h.claim(); c.SignOffMarked() || c.SignOffMarkRow != 41 || !c.SignOffMarkAt.IsZero() {
			t.Fatalf("the failed claim holds the mark of row %d at %s, standing %t; want the mark of row 41 ended and its row kept",
				c.SignOffMarkRow, c.SignOffMarkAt, c.SignOffMarked())
		}
		if stored := h.store.load(h.token); stored.SignOffMarkRow != 41 || !stored.SignOffMarkAt.IsZero() {
			t.Fatalf("the failed claim's write holds the mark of row %d at %s; want the mark of row 41 ended", stored.SignOffMarkRow, stored.SignOffMarkAt)
		}
		h.advance(time.Hour)
		h.startedBy(h.m, row)
		if row == 41 {
			h.mustPostTo(h.m, SignOffMarked{Claim: h.token, Row: 41, At: at})
		}
		h.must(RequestRetry{Claim: h.token, From: WorkflowLaunch(42)})
		h.wantStarts(h.token, 4)
		return h
	}

	t.Run("the held merge's retry after the marked launch spent its budget waits in the second queue", func(t *testing.T) {
		h := budgetSpentThenRetried(t, 42)
		wantNoReason(t, h.wantWakeLine(h.token, "queue=other", "turnsWaited=0"))
	})

	t.Run("the marked row run again after its launch spent its budget waits in the second queue", func(t *testing.T) {
		h := budgetSpentThenRetried(t, 41)
		wantNoReason(t, h.wantWakeLine(h.token, "queue=other", "turnsWaited=0"))
	})

	t.Run("the control: the marked row run again after its record of the row was owed keeps the first queue", func(t *testing.T) {
		h := pacedHarnessOf(t, mergerClaim(mergerToken, StateQueued))
		h.store.fail("PutClaim", brokenConnection())
		if err := h.m.StartedBy(h.ctx, StartRow{ID: 41}); err == nil {
			t.Fatal("the start row's record was written with the store away; want it owed and the row failed for its retry")
		}
		h.store.fail("PutClaim", nil)
		if stored := h.store.load(h.token); stored.LastStartRow == 41 {
			t.Fatal("the store holds the row whose record the machine owes, so the case owes nothing")
		}
		h.startedBy(h.m, 41)
		h.mustPostTo(h.m, SignOffMarked{Claim: h.token, Row: 41, At: h.clock.Now()})
		h.clock.Advance(time.Second)
		h.launch()
		h.wantWakeLine(h.token, "queue=message", "turnsWaited=0", "reason=sign-off")
	})

	leftDuringItsWait := func(t *testing.T) (*harness, *Machine, StartWork, time.Time) {
		t.Helper()
		holds := true
		h := pacedHarness(t, wakeRate, stepStandsAnswering(&holds, nil))
		merger := h.machineFor(mergerClaim(mergerToken, StateQueued))
		work := StartWork{Phase: phase.Merging, Generation: 1}
		h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})
		at := h.clock.Now()
		h.signOffStart(merger, 41)
		h.mustPostTo(merger, RequestSpawn{Claim: mergerToken, Start: work, From: WorkflowLaunch(41)})
		h.wantStarts(mergerToken, 0)
		holds = false
		h.clock.Advance(wakeInterval + wakePart)
		h.settle(merger)
		h.wantStarts(mergerToken, 0)
		if c := h.claimOf(merger); c.State != StateQueued || c.SignOffMarked() || c.SignOffMarkRow != 41 || !c.SignOffMarkAt.IsZero() {
			t.Fatalf("the left start's claim is %s with the mark of row %d at %s, standing %t; want it queued with the mark of row 41 ended and its row kept",
				c.State, c.SignOffMarkRow, c.SignOffMarkAt, c.SignOffMarked())
		}
		holds = true
		return h, merger, work, at
	}

	t.Run("a re-entry after the marked start's work was left during its wait waits in the second queue", func(t *testing.T) {
		h, merger, work, _ := leftDuringItsWait(t)
		h.startedBy(merger, 42)
		h.mustPostTo(merger, RequestSpawn{Claim: mergerToken, Start: work, From: WorkflowLaunch(42)})
		h.wantStarts(mergerToken, 0)
		h.clock.Advance(wakeInterval + wakePart)
		h.settle(merger)
		h.wantStarts(mergerToken, 1)
		wantNoReason(t, h.wantWakeLine(mergerToken, "queue=other"))
	})

	t.Run("the left start's own row run again late waits in the second queue", func(t *testing.T) {
		h, merger, work, at := leftDuringItsWait(t)
		h.startedBy(merger, 41)
		h.mustPostTo(merger, SignOffMarked{Claim: mergerToken, Row: 41, At: at})
		h.mustPostTo(merger, RequestSpawn{Claim: mergerToken, Start: work, From: WorkflowLaunch(41)})
		h.wantStarts(mergerToken, 0)
		h.clock.Advance(wakeInterval + wakePart)
		h.settle(merger)
		h.wantStarts(mergerToken, 1)
		wantNoReason(t, h.wantWakeLine(mergerToken, "queue=other"))
	})

	t.Run("the control: the boot's relaunch of the marked start's unfinished launch keeps the first queue", func(t *testing.T) {
		h := pacedHarnessOf(t, mergerClaim(mergerToken, StateQueued))
		other := h.machineFor(wakeClaim(secondToken, StateQueued))
		h.mustPostTo(other, RequestSpawn{Claim: secondToken, From: AutomaticLaunch()})
		h.signOffStart(h.m, 41)
		h.must(RequestSpawn{Claim: h.token, From: WorkflowLaunch(41)})
		h.wantStarts(h.token, 0)
		if stored := h.store.load(h.token); !stored.UnfinishedLaunch() || stored.LaunchFrom != (LaunchFrom{Origin: "started", StartRow: 41}) {
			t.Fatalf("the paced spawn left %s with locator %v and launch pair %+v, want unfinished workflow row 41",
				stored.State, stored.Locator, stored.LaunchFrom)
		}
		h.restart()
		if released, err := h.m.ReleaseUnfinishedLaunch(h.ctx); err != nil || !released {
			t.Fatalf("the boot's release = %t, %v; want the uncertain launch released", released, err)
		}
		h.must(RequestSpawn{Claim: h.token, Unfinished: true})
		h.wantStarts(h.token, 1)
		h.wantWakeLine(h.token, "queue=message", "turnsWaited=0", "reason=sign-off")
	})

	t.Run("the pacing lets out three of the first queue to one of the second, an interval apart", func(t *testing.T) {
		h := newBareHarness(t)
		limiter := wakepace.New(wakeRate, 1, nil)
		interval := limiter.Interval()
		if want := 7500 * time.Millisecond; interval != want {
			t.Fatalf("the interval at %d wakes a minute is %s, want %s", wakeRate, interval, want)
		}
		h.deps.WakePace = WakePace{Pacer: NewPacer(limiter, h.deps.Clock), Interval: interval, Rate: wakeRate, Burst: 1}
		own := queuedClaim()
		if _, err := h.store.PutClaim(h.ctx, own); err != nil {
			t.Fatal(err)
		}
		h.start(own)
		h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})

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
				h.signOffStart(m, 41)
			case j.first:
				h.markMessage(m, h.clock.Now())
			}
			h.mustPostTo(m, RequestSpawn{Claim: j.token, From: AutomaticLaunch()})
		}
		started := map[claim.Token]int{}
		newly := func() []claim.Token {
			var out []claim.Token
			for _, j := range order {
				testwait.Returns(t, "the decisions in flight of "+string(j.token)+" to end", machines[j.token].Wait)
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

func TestASignOffMarkMovesAWaitingWakeToTheFirstQueueAndItsLineNamesTheReason(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	tester := h.machineFor(wakeClaim(secondToken, StateQueued))
	merger := h.machineFor(mergerClaim(mergerToken, StateQueued))
	messaged := h.machineFor(endedClaim(thirdToken))

	h.must(RequestSpawn{Claim: h.token, From: AutomaticLaunch()})
	h.mustPostTo(tester, RequestSpawn{Claim: secondToken, From: AutomaticLaunch()})
	h.startedBy(merger, 40)
	h.mustPostTo(merger, RequestSpawn{Claim: mergerToken, From: WorkflowLaunch(40)})
	h.signOffStart(merger, 41)
	if moved := h.logs.lines("its paced wake moves to the first queue", "claim="+string(mergerToken)); len(moved) != 1 {
		t.Fatalf("the merger's mark wrote %d lines of its waiting wake's move, want 1: %s", len(moved),
			strings.Join(h.logs.lines("claim="+string(mergerToken)), " | "))
	}
	h.markMessage(messaged, h.clock.Now())
	h.mustPostTo(messaged, RequestSpawn{Claim: thirdToken, From: AutomaticLaunch()})

	order := []claim.Token{mergerToken, thirdToken, secondToken}
	for turn := range order {
		h.clock.Advance(wakeInterval + wakePart)
		for _, m := range []*Machine{tester, merger, messaged} {
			testwait.Returns(t, "the decisions in flight of "+string(m.Published().Token)+" to end", m.Wait)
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
