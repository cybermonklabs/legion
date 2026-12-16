package supervise

import (
	"context"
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
// session kept, as the daemon's own suspension, and the next start or delivery of its step starts
// it. A daemon that relaunched every claim of a pod starts the idle reviewer too, and one whose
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
