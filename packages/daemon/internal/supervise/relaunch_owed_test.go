package supervise

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

// podClaim is token's claim, the role of issue, ready with a process and the session a relaunch
// resumes, at the daemon's own plugin contract.
func podClaim(token claim.Token, issue string, role claim.Role, contract int) Claim {
	c := wakeClaim(token, StateReady)
	c.Issue, c.Tree, c.Role, c.PluginContract = issue, issue, role, contract
	c.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: "pod-of-" + string(token),
		Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}
	return c
}

// endFromOutside is the runtime's report that m's process went with a pod something outside it
// ended (runtime.PodEndNotOurs): an eviction, a node that went down, a delete no act of the
// daemon's accounts for.
func (h *harness) endFromOutside(m *Machine) {
	h.t.Helper()
	ended := *h.claimOf(m).Locator
	h.mustPostTo(m, RuntimeObservation{Observation: runtime.Observation{Locator: ended, Kind: runtime.Gone, At: h.clock.Now(),
		EndReading: runtime.PodEndNotOurs}})
}

// When pods go, the daemon relaunches only the claims that owe work, and the relaunches wait in the
// pacing in the rank of their issues: the relaunch of the higher-ranked issue runs first though its
// pod went last. The claim that owes nothing is not relaunched: its process is let go with its
// session kept, as the daemon's own suspension, and the daemon's next start of its role starts it.
// A daemon that relaunched every claim of a pod starts the idle reviewer too, and one whose
// pacing ignored rank starts the lower-ranked worker first.
func TestWhenPodsGoOnlyClaimsThatOweWorkAreRelaunchedInTheRankOfTheirIssues(t *testing.T) {
	const (
		lowWorker  claim.Token = "legion-legion-legion-301-implementer"
		lowIdle    claim.Token = "legion-legion-legion-301-reviewer"
		highWorker claim.Token = "legion-legion-legion-302-implementer"
	)
	issues := map[claim.Token]string{lowWorker: "LEGION-301", lowIdle: "LEGION-301", highWorker: "LEGION-302"}
	roles := map[claim.Token]claim.Role{lowWorker: claim.RoleImplementer, lowIdle: claim.RoleReviewer, highWorker: claim.RoleImplementer}
	owes := map[claim.Token]bool{lowWorker: true, highWorker: true}
	ranks := map[string]wakepace.Rank{
		"LEGION-301": {Ranked: true, Band: 2, Board: "a"},
		"LEGION-302": {Ranked: true, Band: 0, Board: "z"},
	}
	asked := map[claim.Token]int{}
	h := pacedHarness(t, wakeRate, func(d *Deps) {
		d.OwesWork = func(_ context.Context, c Claim) (bool, error) {
			asked[c.Token]++
			return owes[c.Token], nil
		}
		d.IssueRank = func(_ context.Context, issue string) (wakepace.Rank, error) { return ranks[issue], nil }
	})
	h.deps.WakePace.Pacer.Join(wakepace.Second, wakepace.Rank{})
	machines := map[claim.Token]*Machine{}
	for _, token := range []claim.Token{lowWorker, lowIdle, highWorker} {
		machines[token] = h.machineFor(podClaim(token, issues[token], roles[token], h.deps.PluginContract))
	}
	for _, token := range []claim.Token{lowWorker, lowIdle, highWorker} {
		h.endFromOutside(machines[token])
	}

	for _, token := range []claim.Token{lowWorker, lowIdle, highWorker} {
		if n := asked[token]; n != 1 {
			t.Fatalf("%s was asked whether it owes work %d times, want once", token, n)
		}
	}
	h.clock.Advance(wakeInterval + wakePart)
	h.settle(machines[highWorker])
	h.settle(machines[lowWorker])
	h.wantStarts(highWorker, 1)
	h.wantStarts(lowWorker, 0)
	h.clock.Advance(wakeInterval + wakePart)
	h.settle(machines[lowWorker])
	h.wantStarts(lowWorker, 1)

	h.wantStarts(lowIdle, 0)
	for whose, c := range map[string]Claim{"machine": h.claimOf(machines[lowIdle]), "store": h.store.load(lowIdle)} {
		if c.State != StateSuspended || c.SuspendedBy != SuspendedByDaemon || c.Locator != nil ||
			c.Session != "ses_"+string(lowIdle) || c.SessionFile == "" {
			t.Fatalf("the %s holds the idle reviewer %s by %q at %+v on session %q, want it suspended by the daemon with no process and its session kept",
				whose, c.State, c.SuspendedBy, c.Locator, c.Session)
		}
	}
	if waiting := machines[lowIdle].View().WakeWaiting; waiting != nil {
		t.Fatalf("the idle reviewer holds wake %+v, want none", waiting)
	}
}

// A claim whose owed-work read fails is relaunched: the read is no word that the claim owes nothing,
// and a claim left stopped on an open step is the loss the relaunch exists against.
func TestAClaimWhoseOwedWorkReadFailsIsRelaunched(t *testing.T) {
	h := pacedHarness(t, 0, func(d *Deps) {
		d.OwesWork = func(context.Context, Claim) (bool, error) { return false, context.DeadlineExceeded }
	})
	const token claim.Token = "legion-legion-legion-303-implementer"
	m := h.machineFor(podClaim(token, "LEGION-303", claim.RoleImplementer, h.deps.PluginContract))

	h.endFromOutside(m)

	h.wantStarts(token, 1)
	if c := h.claimOf(m); c.State != StateLaunching {
		t.Fatalf("the claim is %s after its owed-work read failed, want launching", c.State)
	}
}

// The boot's replay of an end from outside the pod that a daemon decided before it stopped asks
// whether the claim owes work, as a report of that end asks: a claim that owes work is relaunched,
// and one whose step closed while no daemon ran is let go with its session kept. A replay that
// relaunched every such end relaunches the second too.
func TestTheBootsReplayOfAnEndFromOutsideRelaunchesOnlyAClaimThatOwesWork(t *testing.T) {
	const token claim.Token = "legion-legion-legion-305-reviewer"
	for _, owes := range []bool{true, false} {
		t.Run(map[bool]string{true: "owing work", false: "owing nothing"}[owes], func(t *testing.T) {
			h := pacedHarness(t, 0, func(d *Deps) {
				d.OwesWork = func(context.Context, Claim) (bool, error) { return owes, nil }
			})
			c := podClaim(token, "LEGION-305", claim.RoleReviewer, h.deps.PluginContract)
			c.DeathCharged, c.EndedWork = true, EndedWork{Cause: endFromOutside, FromOutside: true, Generation: c.Generation}
			m := h.machineFor(c)

			h.mustPostTo(m, RecordedDeath{Claim: token, Generation: c.Generation})

			if owes {
				h.wantStarts(token, 1)
				return
			}
			h.wantStarts(token, 0)
			if got := h.claimOf(m); got.State != StateSuspended || got.SuspendedBy != SuspendedByDaemon || got.Locator != nil || got.Session != c.Session {
				t.Fatalf("the replay left the claim %s by %q at %+v on session %q, want it suspended by the daemon with no process and its session kept",
					got.State, got.SuspendedBy, got.Locator, got.Session)
			}
			if lines := h.logs.lines(owesNothingLine, "claim="+string(token)); len(lines) != 1 {
				t.Fatalf("the replay wrote %v, want %q once", lines, owesNothingLine)
			}
		})
	}
}

// A claim of a pod that went logs what it got once it is decided: one that owes work that it is
// relaunched (continuedFromOutsideLine, for an end from outside the pod), and one that owes nothing
// that it is not (owesNothingLine), with no line of its own saying that it is continued or
// relaunched, whether the daemon replaced its pod or something outside ended it. A daemon that
// logged the continue or the relaunch before it asked logs it for every claim.
func TestAClaimOfAPodThatWentLogsWhetherItIsRelaunched(t *testing.T) {
	const (
		owing     claim.Token = "legion-legion-legion-304-implementer"
		idle      claim.Token = "legion-legion-legion-304-reviewer"
		displaced claim.Token = "legion-legion-legion-304-tester"
	)
	roles := map[claim.Token]claim.Role{owing: claim.RoleImplementer, idle: claim.RoleReviewer, displaced: claim.RoleTester}
	h := pacedHarness(t, 0, func(d *Deps) {
		d.OwesWork = func(_ context.Context, c Claim) (bool, error) { return c.Token == owing, nil }
	})
	for _, token := range []claim.Token{owing, idle, displaced} {
		m := h.machineFor(podClaim(token, "LEGION-304", roles[token], h.deps.PluginContract))
		if token != displaced {
			h.endFromOutside(m)
			continue
		}
		h.mustPostTo(m, RuntimeObservation{Observation: runtime.Observation{Locator: *h.claimOf(m).Locator, Kind: runtime.Gone,
			At: h.clock.Now(), Displaced: true}})
	}

	for _, want := range []struct {
		token     claim.Token
		line      string
		written   int
		forbidden []string
	}{
		{owing, continuedFromOutsideLine, 1, []string{owesNothingLine}},
		{idle, owesNothingLine, 1, []string{continuedFromOutsideLine, "relaunching"}},
		{displaced, owesNothingLine, 1, []string{"relaunching"}},
	} {
		if got := len(h.logs.lines(want.line, "claim="+string(want.token))); got != want.written {
			t.Errorf("%s wrote %q %d times, want %d", want.token, want.line, got, want.written)
		}
		for _, line := range want.forbidden {
			if got := h.logs.lines(line, "claim="+string(want.token)); len(got) != 0 {
				t.Errorf("%s wrote %v, want no line holding %q", want.token, got, line)
			}
		}
	}
}

// A claim whose held suspension an end from outside its pod ends is suspended, not continued, so it
// writes no line saying it is continued in its own session. The suspension is the daemon's, asked
// mid-turn, which holds until the turn ends. A gate that wrote the continue for every claim it did
// not let go writes it here too.
func TestAHeldSuspensionEndedFromOutsideItsPodWritesNoContinue(t *testing.T) {
	h := newHarness(t)
	h.reach(StateWorking)
	if err := h.handle(RequestSuspend{Claim: testToken, By: SuspendedByDaemon, Deadline: h.clock.Now().Add(time.Hour)}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("the daemon's suspend mid-turn returned %v, want ErrSuspendHeld", err)
	}

	h.must(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
		EndReading: runtime.PodEndNotOurs}})

	h.wantState(StateSuspended)
	if lines := h.logs.lines(continuedFromOutsideLine, "claim="+string(testToken)); len(lines) != 0 {
		t.Fatalf("the held suspension's end wrote %v, want no line saying the claim is continued", lines)
	}
}

// A relaunch that has waited startOwedBound since its start was first owed leaves the pacing at
// once, outside the rate, while ninety-nine places still wait ahead of it, and the daemon says so
// at Warn, naming the claim, its issue and how long the start waited. A pacing with no bound starts
// it at its turn, some eighteen minutes on.
func TestAnOwedRelaunchPastItsBoundLeavesThePacingAtOnce(t *testing.T) {
	h := pacedHarness(t, wakeRate)
	for range 100 {
		h.deps.WakePace.Pacer.Join(wakepace.Second, wakepace.Rank{})
	}
	const token claim.Token = "legion-legion-legion-304-implementer"
	m := h.machineFor(podClaim(token, "LEGION-304", claim.RoleImplementer, h.deps.PluginContract))

	h.endFromOutside(m)
	owed := h.claimOf(m).StartOwedSince
	if owed.IsZero() {
		t.Fatal("the relaunch raised no owed start")
	}
	h.clock.Advance(startOwedBound - time.Second)
	h.settle(m)
	h.wantStarts(token, 0)
	h.clock.Advance(time.Second)
	h.settle(m)

	h.wantStarts(token, 1)
	if _, second := h.deps.WakePace.Pacer.Lengths(); second == 0 {
		t.Fatal("no place waits in the pacing any more, want the queue ahead of the relaunch still waiting: the case's own premise")
	}
	lines := h.logs.lines(startOverdueLine, "level=WARN", "claim="+string(token), "issue=LEGION-304", "waited="+startOwedBound.String())
	if len(lines) != 1 {
		t.Fatalf("lines of the start past its bound = %q, want one at Warn naming the claim, its issue and the wait", lines)
	}
}

// A start already owed past its bound when its launch reaches the wake gate — a launch the boot
// restores, first owed before the restart — is let out there by that bound, with places still
// waiting ahead of it, and the gate's line says the bound let it out: no turn came for it. A line
// that named its turn would send a reader looking for a turn of the pacing that never came.
func TestAStartPastItsBoundAtTheGateSaysItsBoundLetItOut(t *testing.T) {
	h := pacedHarness(t, wakeRate)
	for range 100 {
		h.deps.WakePace.Pacer.Join(wakepace.Second, wakepace.Rank{})
	}
	const token claim.Token = "legion-legion-legion-306-implementer"
	c := wakeClaim(token, StateQueued)
	c.StartOwedSince, c.StartOwedGeneration = h.clock.Now().Add(-startOwedBound-time.Minute), c.Generation
	m := h.machineFor(c)

	h.mustPostTo(m, RequestSpawn{Claim: token})

	h.wantStarts(token, 1)
	if turn := h.logs.lines("its turn came before the gate bound it", "claim="+string(token)); len(turn) != 0 {
		t.Fatalf("the gate wrote %v, want no line naming a turn of the start its bound let out", turn)
	}
	if bound := h.logs.lines("the bound of its owed start let it out before the gate bound it", "claim="+string(token)); len(bound) != 1 {
		t.Fatalf("the gate wrote %v, want one line saying the start's bound let it out", bound)
	}
}
