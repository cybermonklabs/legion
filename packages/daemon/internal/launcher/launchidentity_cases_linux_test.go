//go:build linux

package launcher

import (
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/launchreport"
	"github.com/sjawhar/legion/daemon/internal/memoryguard"
	"github.com/sjawhar/legion/daemon/internal/sessionproxy"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const identityBound = 30 * time.Second

func identityHolds(t *testing.T, what string, holds func() bool) {
	t.Helper()
	if !testwait.Holds(min(waitBound(t), identityBound), testwait.Poll, holds) {
		t.Fatalf("never %s", what)
	}
}

func (g *identityGeneration) shim() identityShimRecord {
	var record identityShimRecord
	g.record("shim", &record)
	return record
}

func (g *identityGeneration) prepare() identitySlotRecord {
	var record identitySlotRecord
	g.record("slot", &record)
	return record
}

func (g *identityGeneration) reported() (slot *launchreport.Message, later []launchreport.Kind, refused []string) {
	return g.active().report.reported()
}

func (g *identityGeneration) requireRefusedSlot(what, cause string) {
	g.r.t.Helper()
	identityHolds(g.r.t, "refused "+what, func() bool {
		_, _, refused := g.reported()
		return slices.ContainsFunc(refused, func(line string) bool { return strings.Contains(line, cause) })
	})
}

func (g *identityGeneration) requireDisposal(what, cause string) {
	g.r.t.Helper()
	state := g.state()
	identityHolds(g.r.t, "set aside "+what, func() bool {
		return slices.ContainsFunc(state.Snapshot().disposals, func(line string) bool { return strings.Contains(line, cause) })
	})
}

// requireReportedAs checks the decision named pid as its agent and the receiver took the four
// phases from the generation's shim, slot and child in order.
func (g *identityGeneration) requireReportedAs(pid int) {
	g.r.t.Helper()
	snap := g.snapshotUntil("reported", func(snap launchSnapshot) bool { return snap.decision != decisionPending })
	if snap.decision != decisionReported || snap.agentPID != pid {
		g.r.t.Fatalf("generation %d decided %s for pid %d (%q), want reported for pid %d", g.generation, snap.decision, snap.agentPID, snap.reason, pid)
	}
	shim := g.shim()
	slot, later, _ := g.reported()
	if slot == nil || slot.Sender.PID != shim.PID || slot.Value != int64(shim.Slot) {
		g.r.t.Errorf("the accepted slot = %+v, want the shim %d naming %d", slot, shim.PID, shim.Slot)
	}
	if want := []launchreport.Kind{launchreport.Arm, launchreport.Prepare, launchreport.Commit}; !slices.Equal(later, want) && len(snap.disposals) == 0 {
		g.r.t.Errorf("the receiver took %v after the slot, want %v", later, want)
	}
}

// requireNoReportedBits checks that a fresh scan gives no process the generation's report.
func (g *identityGeneration) requireNoReportedBits(why string) {
	g.r.t.Helper()
	if agent, _, decided := g.reportedNow(); agent != 0 || !decided {
		g.r.t.Errorf("%s: a fresh scan reads the report as agent %d (decided %t), want no agent and a decided report", why, agent, decided)
	}
}

// requireFreshRefusal checks that a fresh session peer of the generation refuses pid.
func (g *identityGeneration) requireFreshRefusal(pid int) {
	g.r.t.Helper()
	active := g.active()
	fresh, err := sessionPeerForAgent(g.r.m, g.generation, active.agent, false)
	if err != nil {
		g.r.t.Fatal(err)
	}
	fresh.lifetime = active.lifetime
	if err := fresh.admit(sessionproxy.Peer{PID: pid}); err == nil {
		g.r.t.Errorf("a fresh session peer of generation %d admitted pid %d", g.generation, pid)
	}
}

func (g *identityGeneration) awaitParent(pid, parent int) {
	g.r.t.Helper()
	identityHolds(g.r.t, "pid "+strconv.Itoa(pid)+" adopted by "+strconv.Itoa(parent), func() bool { return parentOf(pid) == parent })
}

func awaitGone(t *testing.T, pid int) {
	t.Helper()
	identityHolds(t, "pid "+strconv.Itoa(pid)+" ended", func() bool {
		fields, err := statFields(pid)
		return err != nil || fields[0] == "Z"
	})
}

func (r *identityRig) requireDials(want int) {
	r.t.Helper()
	if dials := r.dialer.count(); dials != want {
		r.t.Errorf("the proxy dialed %d times, want %d", dials, want)
	}
}

// requireStep waits until pid's connection reaches step.
func (r *identityRig) requireStep(pid int, step sessionproxy.Step) {
	r.t.Helper()
	identityHolds(r.t, "pid "+strconv.Itoa(pid)+" reached "+string(step), func() bool { return slices.Contains(r.stepsOf(pid), step) })
}

func TestLaunchIdentityLiveReported(t *testing.T) {
	t.Parallel()
	t.Run("first-writer", func(t *testing.T) {
		t.Parallel()
		r := newIdentityRig(t, true)
		g := r.start(1, identityPlan{Gated: []string{"prepare", "commit"}})
		agent := g.result("agent-connected")
		if agent.ConnectErr != "" || agent.Inode == 0 {
			t.Fatalf("the agent did not open its socket: %q", agent.ConnectErr)
		}
		wait := g.waiting(agent.PID)
		if g.has("agent-result") || len(r.upstream.connections()) != 1 {
			t.Fatal("the agent's request was answered or dialed before its report")
		}
		g.open("prepare")
		identityHolds(t, "prepared the agent", func() bool { return g.prepared() == agent.PID })
		if g.has("agent-result") {
			t.Fatal("the agent's request was answered before its commit")
		}
		g.open("commit")
		result := g.requireAdmitted("agent-result")
		if result.Inode != agent.Inode {
			t.Errorf("the answer came on socket %d, want the original %d", result.Inode, agent.Inode)
		}
		if elapsed := result.Responded.Sub(wait.at); elapsed > reportWindow+5*time.Second {
			t.Errorf("the admission's wait took %s of wall time", elapsed)
		}
		g.requireReportedAs(agent.PID)
		r.requireOneAgentConnection(agent.PID)
	})
	t.Run("receiver-in-bound", func(t *testing.T) {
		t.Parallel()
		r := newIdentityRig(t, true)
		r.holdReceiver(1)
		g := r.start(1, identityPlan{})
		agent := g.result("agent-committed")
		shim, prepared := g.shim(), g.prepare()
		if sends := []string{shim.SlotErr, prepared.ArmErr, prepared.PrepareErr, agent.CommitErr, agent.ConnectErr}; slices.ContainsFunc(sends, func(s string) bool { return s != "" }) {
			t.Fatalf("a send failed: slot %q, arm %q, prepare %q, commit %q, connect %q", sends[0], sends[1], sends[2], sends[3], sends[4])
		}
		g.waiting(agent.PID)
		if slot, _, _ := g.reported(); slot != nil {
			t.Fatal("the receiver read the slot while its read was held")
		}
		if g.has("agent-result") {
			t.Fatal("the agent's request was answered while the receiver's read was held")
		}
		r.openReceiver(1)
		g.requireAdmitted("agent-result")
		g.requireReportedAs(agent.PID)
		r.requireOneAgentConnection(agent.PID)
	})
	t.Run("warm-slot-exit", func(t *testing.T) {
		t.Parallel()
		r := newIdentityRig(t, true)
		g := r.start(1, identityPlan{})
		agent := g.requireAdmitted("agent-result")
		if reported, _, _ := g.reportedNow(); reported != agent.PID {
			t.Fatalf("a fresh scan reads agent %d, want %d", reported, agent.PID)
		}
		g.open("slot-exit")
		shim := g.shim()
		g.awaitParent(agent.PID, shim.PID)
		if tick, err := startTick(agent.PID); err != nil || tick != agent.Tick {
			t.Fatalf("the adopted actor's start tick = %d (%v), want the same actor's %d", tick, err, agent.Tick)
		}
		g.open("agent-again")
		if again := g.result("agent-again"); !strings.HasPrefix(again.Result, "refused") {
			t.Fatalf("the adopted agent's new connection to the original proxy = %q, want refused", again.Result)
		}
		if line := r.refusedLine(agent.PID); !strings.Contains(line, "slot") {
			t.Errorf("the refusal names no slot: %s", line)
		}
		g.requireNoReportedBits("after the slot exited")
	})
	t.Run("warm-exec-change", func(t *testing.T) {
		t.Parallel()
		r := newIdentityRig(t, true)
		g := r.start(1, identityPlan{})
		agent := g.requireAdmitted("agent-result")
		g.open("agent-exec")
		changed := g.result("reexec-result")
		if changed.PID != agent.PID || changed.Tick != agent.Tick || changed.Exe != r.other || changed.Parent != agent.Parent {
			t.Fatalf("the exec changed the actor: %+v, want pid %d tick %d parent %d running %s", changed, agent.PID, agent.Tick, agent.Parent, r.other)
		}
		if !strings.HasPrefix(changed.Result, "refused") {
			t.Fatalf("the same actor running another file = %q, want refused", changed.Result)
		}
		if line := r.refusedLine(agent.PID); !strings.Contains(line, "runs "+r.other) {
			t.Errorf("the refusal names no changed executable: %s", line)
		}
		g.requireNoReportedBits("after the exec")
	})
	t.Run("helpers", func(t *testing.T) {
		t.Parallel()
		r := newIdentityRig(t, true)
		g := r.start(1, identityPlan{Shim: []string{"secrets-helper"}, Slot: []string{"extra"}}, "--agent-secrets-bin="+r.secrets)
		g.requireAdmitted("agent-result")
		var helper struct{ PID int }
		g.record("helper", &helper)
		shim, slot := g.shim(), g.prepare()
		if shim.Secrets == 0 || slot.Extra == 0 || helper.PID == 0 {
			t.Fatalf("the fixture lacks a process: secrets %d, extra %d, helper %d", shim.Secrets, slot.Extra, helper.PID)
		}
	})
}

func TestLaunchIdentityLiveRefusals(t *testing.T) {
	t.Parallel()
	t.Run("report-deadline", func(t *testing.T) {
		t.Parallel()
		r := newIdentityRig(t, true)
		g := r.start(1, identityPlan{Gated: []string{"prepare", "commit"}})
		agent := g.result("agent-connected")
		slot := g.slot()
		g.waiting(agent.PID)
		g.advancePast(slot.Arm + reportWindow.Nanoseconds())
		g.requireRefused("agent-result")
		decided := g.snapshotUntil("fell back", func(snap launchSnapshot) bool { return snap.decision != decisionPending })
		if decided.decision != decisionFallback {
			t.Fatalf("the expired report decided %s (%q), want fallback", decided.decision, decided.reason)
		}
		g.open("prepare")
		g.open("commit")
		if committed := g.result("agent-committed"); committed.CommitErr != "" {
			t.Fatalf("the late commit was not sent: %s", committed.CommitErr)
		}
		g.requireDisposal("the late commit", "kind 4 from pid "+strconv.Itoa(agent.PID)+": processed after the decision (fallback)")
		g.requireDisposal("the late prepare", "kind 3 from pid "+strconv.Itoa(g.shim().Slot)+": processed after the decision (fallback)")
		if final := g.state().Snapshot(); final.decision != decisionFallback || final.reason != decided.reason {
			t.Errorf("the decision moved from fallback (%q) to %s (%q)", decided.reason, final.decision, final.reason)
		}
		r.requireDials(1)
	})
	t.Run("receiver-past-client-bound", func(t *testing.T) {
		t.Parallel()
		r := newIdentityRig(t, true)
		r.holdReceiver(1)
		g := r.start(1, identityPlan{})
		agent := g.result("agent-committed")
		shim, prepared := g.shim(), g.prepare()
		if shim.SlotErr != "" || prepared.ArmErr != "" || prepared.PrepareErr != "" || agent.CommitErr != "" {
			t.Fatalf("a send failed: %+v %+v %+v", shim, prepared, agent)
		}
		wait := g.waiting(agent.PID)
		now, err := launchreport.MonotonicNow()
		if err != nil {
			t.Fatal(err)
		}
		g.advancePast(now + reportWindow.Nanoseconds())
		g.requireRefused("agent-result")
		if line := r.refusedLine(agent.PID); !strings.Contains(line, "wait for it ended") {
			t.Errorf("the refusal is not the end of the client's wait: %s", line)
		}
		if slot, _, _ := g.reported(); slot != nil {
			t.Fatal("the receiver read the slot while its read was held")
		}
		t.Logf("admission waited at %s; refused with the decision clock %d ns ahead of the monotonic clock; arm at %d",
			wait.at.Format(time.RFC3339Nano), r.offset.Load(), prepared.Arm)
		r.openReceiver(1)
		decided := g.snapshotUntil("decided", func(snap launchSnapshot) bool { return snap.decision != decisionPending })
		if decided.decision != decisionFallback || !strings.Contains(decided.reason, "after its report window") {
			t.Fatalf("the late stream decided %s (%q), want fallback for an expired arm", decided.decision, decided.reason)
		}
		g.requireDisposal("the late commit", "kind 4 from pid "+strconv.Itoa(agent.PID)+": processed after the decision (fallback)")
		r.requireDials(1)
	})
	t.Run("cancel-wait", func(t *testing.T) {
		t.Parallel()
		r := newIdentityRig(t, true)
		g := r.start(1, identityPlan{Gated: []string{"prepare", "commit"}})
		agent := g.result("agent-connected")
		g.waiting(agent.PID)
		g.active().retire()
		g.requireRefused("agent-result")
		if line := r.refusedLine(agent.PID); !strings.Contains(line, "ended before its launch report admitted") {
			t.Errorf("the refusal is not the generation's end: %s", line)
		}
		r.requireDials(1)
	})
	t.Run("cancel-before-dial", func(t *testing.T) {
		t.Parallel()
		r := newIdentityRig(t, true)
		reached, release := r.holdStep(sessionproxy.StepAdmitted)
		g := r.start(1, identityPlan{})
		agent := g.agent()
		testwait.Receive(t, "the agent's admitted connection", reached)
		g.active().retire()
		release()
		r.requireStep(agent.PID, sessionproxy.StepEndedBeforeDial)
		g.requireRefused("agent-result")
		r.requireDials(1)
	})
	t.Run("cancel-in-dial", func(t *testing.T) {
		t.Parallel()
		r := newIdentityRig(t, true)
		held := make(chan struct{})
		r.dialer.mu.Lock()
		r.dialer.holdAt, r.dialer.held = 1, held
		r.dialer.mu.Unlock()
		g := r.start(1, identityPlan{})
		agent := g.agent()
		testwait.Receive(t, "the agent's dial", held)
		g.active().retire()
		r.requireStep(agent.PID, sessionproxy.StepEndedInDial)
		g.requireRefused("agent-result")
		r.dialer.mu.Lock()
		cancelled, returned := r.dialer.cancelled, r.dialer.returned
		r.dialer.mu.Unlock()
		if !cancelled || !returned {
			t.Fatalf("the held dial: cancelled %t, returned a connection %t", cancelled, returned)
		}
		identityHolds(t, "the returned connection closed", func() bool {
			conns := r.upstream.connections()
			return len(conns) == 2 && conns[1].closed.Load()
		})
		if sent := r.upstream.connections()[1].bytes.Load(); sent != 0 {
			t.Errorf("the cancelled dial's connection forwarded %d bytes", sent)
		}
	})
	t.Run("cancel-before-forward", func(t *testing.T) {
		t.Parallel()
		r := newIdentityRig(t, true)
		reached, release := r.holdStep(sessionproxy.StepDialed)
		g := r.start(1, identityPlan{})
		agent := g.agent()
		testwait.Receive(t, "the agent's dialed connection", reached)
		g.active().retire()
		release()
		r.requireStep(agent.PID, sessionproxy.StepEndedBeforeForward)
		g.requireRefused("agent-result")
		identityHolds(t, "the dialed connection closed", func() bool {
			conns := r.upstream.connections()
			return len(conns) == 2 && conns[1].closed.Load()
		})
		if sent := r.upstream.connections()[1].bytes.Load(); sent != 0 {
			t.Errorf("the connection ended before forwarding sent %d bytes", sent)
		}
		r.requireDials(2)
	})
	t.Run("committed-drain", func(t *testing.T) {
		t.Parallel()
		r := newIdentityRig(t, true)
		g := r.start(1, identityPlan{})
		agent := g.requireAdmitted("agent-result")
		active := g.active()
		active.retire()
		g.open("agent-ping2")
		if again := g.result("agent-ping2"); again.Result != "admitted" {
			t.Fatalf("the committed connection's next request after the end = %q, want it forwarded", again.Result)
		}
		if conns := r.upstream.connections(); len(conns) != 2 || conns[1].bytes.Load() != 8 {
			t.Fatalf("the upstream saw %d connections, want the proof's and the agent's with its two requests", len(conns))
		}
		began := time.Now()
		_ = active.proxy.Close()
		if elapsed := time.Since(began); elapsed > sessionDrain+5*time.Second {
			t.Errorf("the proxy took %s to close a drained connection, want about %s", elapsed, sessionDrain)
		}
		identityHolds(t, "the committed connection closed", func() bool { return r.upstream.connections()[1].closed.Load() })
		if steps := r.stepsOf(agent.PID); !slices.Equal(steps, []sessionproxy.Step{sessionproxy.StepAdmitted, sessionproxy.StepDialed, sessionproxy.StepForwarding}) {
			t.Errorf("the agent's connection reached %q, want one admitted, dialed and forwarding", steps)
		}
	})
	t.Run("stale-receiver", func(t *testing.T) {
		t.Parallel()
		r := newIdentityRig(t, true)
		reached, release := r.holdTake(launchreport.Commit)
		g := r.start(1, identityPlan{Gated: []string{"commit"}})
		agent := g.result("agent-connected")
		g.waiting(agent.PID)
		state := g.state()
		g.open("commit")
		testwait.Receive(t, "the receiver holding the commit it read", reached)
		stopped := make(chan struct{})
		go func() {
			r.m.stopActive()
			close(stopped)
		}()
		identityHolds(t, "the stop marked the generation's report", func() bool {
			snap := state.Snapshot()
			return snap.decision == decisionFallback && strings.Contains(snap.reason, "the generation ended")
		})
		release()
		testwait.Receive(t, "the end of generation 1", stopped)
		final := state.Snapshot()
		if final.decision != decisionFallback || !slices.Contains(final.disposals, "kind 4 from pid "+strconv.Itoa(agent.PID)+": processed after the decision (fallback)") {
			t.Fatalf("the held commit decided %s (%q), disposals %q; want it set aside after the generation ended", final.decision, final.reason, final.disposals)
		}
		next := r.start(2, identityPlan{})
		replacement := next.requireAdmitted("agent-result")
		next.requireReportedAs(replacement.PID)
	})
	t.Run("agent-exit-survivor", func(t *testing.T) {
		t.Parallel()
		r := newIdentityRig(t, true)
		g := r.start(1, identityPlan{})
		agent := g.requireAdmitted("agent-result")
		g.open("agent-survivor")
		survivor := g.result("agent-survivor").Survivor
		g.result("survivor-start")
		g.open("agent-exit")
		awaitGone(t, agent.PID)
		g.awaitParent(survivor, g.shim().PID)
		g.open("survivor-connect")
		if got := g.result("survivor-result"); !strings.HasPrefix(got.Result, "refused") {
			t.Fatalf("the survivor's connection to the original proxy = %q, want refused", got.Result)
		}
		r.refusedLine(survivor)
		g.requireFreshRefusal(survivor)
		g.requireNoReportedBits("after the reported agent exited")
	})
	t.Run("same-tick-adoption", func(t *testing.T) {
		t.Parallel()
		r := newIdentityRig(t, true)
		g := r.start(1, identityPlan{Slot: []string{"twin"}})
		agent := g.requireAdmitted("agent-result")
		slot := g.prepare()
		if slot.Twin == 0 || slot.ChildTick != slot.TwinTick {
			t.Fatalf("no survivor started in the agent's tick after %d tries: agent tick %d, survivor tick %d", slot.Tries, slot.ChildTick, slot.TwinTick)
		}
		t.Logf("original pid %d tick %d; survivor pid %d tick %d", agent.PID, slot.ChildTick, slot.Twin, slot.TwinTick)
		shim := g.shim()
		g.open("slot-exit")
		g.awaitParent(slot.Twin, shim.PID)
		g.open("agent-exit")
		awaitGone(t, agent.PID)
		g.open("twin-connect")
		if got := g.result("twin-result"); !strings.HasPrefix(got.Result, "refused") {
			t.Fatalf("the adopted survivor in the agent's tick = %q, want refused", got.Result)
		}
		g.requireFreshRefusal(slot.Twin)
		g.requireNoReportedBits("after the reported agent exited")
	})
	t.Run("malformed-delivered", func(t *testing.T) {
		t.Parallel()
		r := newIdentityRig(t, true)
		g := r.start(1, identityPlan{Slot: []string{"malformed"}})
		if slot := g.prepare(); slot.MalformedErr != "" {
			t.Fatalf("the malformed packet was not sent: %s", slot.MalformedErr)
		}
		agent := g.requireAdmitted("agent-result")
		g.requireDisposal("the malformed packet", "kind 3 from pid "+strconv.Itoa(g.shim().Slot)+": invalid: ")
		g.requireReportedAs(agent.PID)
	})
	t.Run("rejected-commit", func(t *testing.T) {
		t.Parallel()
		r := newIdentityRig(t, true)
		g := r.start(1, identityPlan{Shim: []string{"legacy-decoy"}, Child: []string{"invalid-commit"}})
		committed := g.result("agent-committed")
		if committed.CommitErr != "" {
			t.Fatalf("the invalid commit was not sent: %s", committed.CommitErr)
		}
		decided := g.snapshotUntil("decided", func(snap launchSnapshot) bool { return snap.decision != decisionPending })
		if decided.decision != decisionRefused {
			t.Fatalf("the invalid commit decided %s (%q), want refused", decided.decision, decided.reason)
		}
		g.requireRefused("agent-result")
		if line := r.refusedLine(committed.PID); !strings.Contains(line, "launch report was refused") {
			t.Errorf("the agent's refusal is not the report's: %s", line)
		}
		decoy := g.shim().Decoy
		if parentOf(decoy) != g.shim().PID {
			t.Fatalf("the legacy decoy %d is not the shim's direct child", decoy)
		}
		g.open("decoy-connect")
		if got := g.result("decoy-result"); !strings.HasPrefix(got.Result, "refused") {
			t.Fatalf("the legacy decoy = %q, want refused under a refused report", got.Result)
		}
		t.Logf("the reporting child %d: marker %q, dumpable %d", committed.PID, committed.Marker, committed.Dumpable)
	})
}

func TestLaunchIdentityLiveWrongSenders(t *testing.T) {
	t.Parallel()
	t.Run("genuine-slot", func(t *testing.T) {
		t.Parallel()
		r := newIdentityRig(t, true)
		g := r.start(1, identityPlan{})
		agent := g.requireAdmitted("agent-result")
		g.requireReportedAs(agent.PID)
		if _, _, refused := g.reported(); len(refused) != 0 {
			t.Errorf("the genuine report had refusals: %q", refused)
		}
		if disposals := g.state().Snapshot().disposals; len(disposals) != 0 {
			t.Errorf("the genuine report had packets set aside: %q", disposals)
		}
	})
	t.Run("second-direct-slot", func(t *testing.T) {
		t.Parallel()
		r := newIdentityRig(t, true)
		g := r.start(1, identityPlan{Shim: []string{"second-direct-slot"}, Gated: []string{"arm"}})
		second := g.result("second-agent-committed")
		if shim := g.shim(); shim.SecondErr != "" || second.CommitErr != "" {
			t.Fatalf("the second slot's sends failed: slot %q, commit %q", shim.SecondErr, second.CommitErr)
		}
		g.requireRefusedSlot("the second slot", "a second slot")
		g.requireDisposal("the second child's commit", "kind 4 from pid "+strconv.Itoa(second.PID))
		g.open("arm")
		agent := g.requireAdmitted("agent-result")
		g.requireReportedAs(agent.PID)
		g.requireRefused("second-agent-result")
	})
	t.Run("grandchild-slot", func(t *testing.T) {
		t.Parallel()
		r := newIdentityRig(t, true)
		g := r.start(1, identityPlan{Shim: []string{"grandchild-slot"}})
		var impostor struct{ PID, Named int }
		g.record("impostor-sent", &impostor)
		g.requireRefusedSlot("the grandchild's slot", "pid "+strconv.Itoa(impostor.PID)+" sent the slot")
		agent := g.requireAdmitted("agent-result")
		g.requireReportedAs(agent.PID)
	})
	t.Run("sibling-generation", func(t *testing.T) {
		t.Parallel()
		b := newIdentityRig(t, true)
		gb := b.start(1, identityPlan{})
		sibling := gb.requireAdmitted("agent-result")
		r := newIdentityRig(t, true)
		g := r.start(1, identityPlan{Slot: []string{"sibling"}, Gated: []string{"commit"}})
		g.write("sibling", strconv.Itoa(sibling.PID))
		var wrong identitySlotRecord
		g.record("slot-wrong", &wrong)
		if wrong.WrongErr != "" {
			t.Fatalf("the prepare naming the sibling generation's agent was not sent: %s", wrong.WrongErr)
		}
		g.requireDisposal("the sibling's prepare", "prepare names no live child of the slot")
		g.open("slot-correct")
		identityHolds(t, "prepared the agent", func() bool { return g.prepared() != 0 })
		g.open("commit")
		agent := g.requireAdmitted("agent-result")
		g.requireReportedAs(agent.PID)
		gb.write("foreign", g.socket())
		gb.open("agent-foreign")
		if got := gb.result("agent-foreign"); !strings.HasPrefix(got.Result, "refused") {
			t.Fatalf("the sibling generation's agent at this generation's socket = %q, want refused", got.Result)
		}
	})
	t.Run("translated-live", func(t *testing.T) {
		t.Parallel()
		r := newIdentityRig(t, true)
		g := r.start(1, identityPlan{NestedPID: true, Late: true, ConnectGate: true})
		committed := g.result("agent-committed")
		prepared := g.snapshotUntil("decided", func(snap launchSnapshot) bool { return snap.decision != decisionPending }).agentPID
		g.requireReportedAs(prepared)
		g.open("agent-connect")
		agent := g.requireAdmitted("agent-result")
		if agent.PID != committed.PID {
			t.Fatalf("the connecting process %d is not the committed one %d", agent.PID, committed.PID)
		}
		shim := g.shim()
		slotIDs, childIDs := nsPIDs(shim.Slot), nsPIDs(prepared)
		t.Logf("slot NSpid %q, child NSpid %q, child's own pid %d", slotIDs, childIDs, agent.PID)
		if !strings.HasSuffix(slotIDs, " 1") || !strings.HasSuffix(childIDs, " "+strconv.Itoa(agent.PID)) || prepared == agent.PID {
			t.Fatalf("the slot and child are not in a nested PID namespace: slot %q, child %q", slotIDs, childIDs)
		}
		g.requireReportedAs(prepared)
		r.requireOneAgentConnection(prepared)
	})
	t.Run("non-shim-slot", func(t *testing.T) {
		t.Parallel()
		r := newIdentityRig(t, true)
		g := r.start(1, identityPlan{Shim: []string{"non-shim-slot"}})
		var impostor struct{ PID, Named int }
		g.record("impostor-sent", &impostor)
		if parentOf(impostor.PID) != g.shim().PID {
			t.Fatalf("the impostor %d is not the shim's child", impostor.PID)
		}
		g.requireRefusedSlot("the non-shim's slot", "pid "+strconv.Itoa(impostor.PID)+" sent the slot")
		agent := g.requireAdmitted("agent-result")
		g.requireReportedAs(agent.PID)
	})
	t.Run("kernel-credential-refused", func(t *testing.T) {
		t.Parallel()
		r := newIdentityRig(t, true)
		g := r.start(1, identityPlan{Child: []string{"kernel-credential"}})
		committed := g.result("agent-committed")
		if !strings.Contains(committed.ForgedErr, "operation not permitted") || committed.CommitErr != "" {
			t.Fatalf("the substituted credential: %q, the own one: %q; want the kernel to refuse only the substituted one", committed.ForgedErr, committed.CommitErr)
		}
		agent := g.requireAdmitted("agent-result")
		g.requireReportedAs(agent.PID)
		if disposals := g.state().Snapshot().disposals; len(disposals) != 0 {
			t.Errorf("a packet was set aside: %q", disposals)
		}
	})
	t.Run("wrong-slot-descriptor", func(t *testing.T) {
		t.Parallel()
		r := newIdentityRig(t, true)
		g := r.start(1, identityPlan{Shim: []string{"wrong-slot-descriptor"}})
		var wrong identityShimRecord
		g.record("shim-wrong", &wrong)
		if wrong.WrongErr != "" {
			t.Fatalf("the slot with another child's descriptor was not sent: %s", wrong.WrongErr)
		}
		g.requireRefusedSlot("the slot with another child's descriptor", "the slot names pid "+strconv.Itoa(wrong.Slot))
		if slot, _, _ := g.reported(); slot != nil {
			t.Fatal("the receiver accepted a slot with another child's descriptor")
		}
		g.open("shim-correct")
		agent := g.requireAdmitted("agent-result")
		g.requireReportedAs(agent.PID)
	})
	t.Run("wrong-child-descriptor", func(t *testing.T) {
		t.Parallel()
		r := newIdentityRig(t, true)
		g := r.start(1, identityPlan{Slot: []string{"wrong-child-descriptor"}, Gated: []string{"commit"}})
		var wrong identitySlotRecord
		g.record("slot-wrong", &wrong)
		if wrong.WrongErr != "" {
			t.Fatalf("the prepare with another child's descriptor was not sent: %s", wrong.WrongErr)
		}
		g.requireDisposal("the prepare with another child's descriptor", "prepare names no live child of the slot")
		if prepared := g.prepared(); prepared != 0 {
			t.Fatalf("the decision prepared pid %d from a wrong descriptor", prepared)
		}
		g.open("slot-correct")
		identityHolds(t, "prepared the agent", func() bool { return g.prepared() != 0 })
		g.open("commit")
		agent := g.requireAdmitted("agent-result")
		g.requireReportedAs(agent.PID)
	})
}

func TestLaunchIdentityController(t *testing.T) {
	t.Parallel()
	t.Run("no-writer-report", func(t *testing.T) {
		t.Parallel()
		r := newIdentityRig(t, false)
		g := r.start(1, identityPlan{Late: true})
		agent := g.result("agent-committed")
		g.requireReportedAs(agent.PID)
		shim := g.shim()
		if reported, slot, _ := g.reportedNow(); reported != agent.PID || slot != shim.Slot {
			t.Fatalf("a fresh scan reads agent %d and slot %d, want %d and %d", reported, slot, agent.PID, shim.Slot)
		}
	})
	t.Run("no-writer-expiry", func(t *testing.T) {
		t.Parallel()
		r := newIdentityRig(t, false)
		g := r.start(1, identityPlan{Gated: []string{"prepare"}})
		slot := g.slot()
		armed := g.snapshotUntil("armed", func(snap launchSnapshot) bool { return snap.armed })
		if armed.decision != decisionPending || armed.deadline != slot.Arm+reportWindow.Nanoseconds() {
			t.Fatalf("the armed report: %s, deadline %d; want pending until %d", armed.decision, armed.deadline, slot.Arm+reportWindow.Nanoseconds())
		}
		g.advancePast(slot.Arm + reportWindow.Nanoseconds())
		decided := g.snapshotUntil("fell back", func(snap launchSnapshot) bool { return snap.decision != decisionPending })
		if decided.decision != decisionFallback || !strings.Contains(decided.reason, "report window ended") {
			t.Fatalf("the expired report decided %s (%q), want fallback at its deadline", decided.decision, decided.reason)
		}
		if agent, _, decidedHere := g.reportedNow(); agent != 0 || !decidedHere {
			t.Errorf("a fresh scan reads agent %d (decided %t), want no agent: the slot prepared no child", agent, decidedHere)
		}
	})
	t.Run("no-writer-eof", func(t *testing.T) {
		t.Parallel()
		r := newIdentityRig(t, false)
		g := r.start(1, identityPlan{Slot: []string{"close"}})
		var closed identitySlotRecord
		g.record("slot-closed", &closed)
		decided := g.snapshotUntil("fell back", func(snap launchSnapshot) bool { return snap.decision != decisionPending })
		if decided.decision != decisionFallback || decided.armed || !strings.Contains(decided.reason, "ended before a commit") {
			t.Fatalf("the closed report decided %s (armed %t, %q), want an unarmed fallback at its end", decided.decision, decided.armed, decided.reason)
		}
		if _, later, _ := g.reported(); len(later) != 0 {
			t.Errorf("the receiver took %v from a slot that only closed", later)
		}
	})
}

// TestPodClassifierTakesTheAgentFromTheReportDecision checks the classes the pod classifier gives a
// role whose generation reports. The agent is the held slot's prepared child while it runs the agent's
// executable, whether the report committed, has not decided yet or fell back. A refused report, a slot
// that prepared no child, and a prepared child that runs another program give the agent's bits to no
// process. The shim's direct child that runs the agent's executable never has them and is not
// protected, and the slot's other child that runs it never has them either. A launch without a report
// keeps its rule: the shim's child that runs the agent's executable. The process table is a fixture
// and the report state is built directly; its descriptors name this test process and its parent, which
// live for the whole test, so no process starts and no other test's processes are read.
func TestPodClassifierTakesTheAgentFromTheReportDecision(t *testing.T) {
	t.Parallel()
	const agentExe = "/opt/legion/agent/bin/omp"
	// PIDs from guardSelf (1<<22, the kernel's PID limit) up never name a real process.
	const (
		initPID = guardSelf + 1 + iota
		shimPID
		lookalikePID
		slotDecoyPID
	)
	slotPID, agentPID := os.Getppid(), os.Getpid()
	slotFD, agentFD := reportPidfd(t, slotPID), reportPidfd(t, agentPID)
	exe := launcherExe(t)
	role := memoryguard.Class{Role: "tester"}
	held := memoryguard.Class{Role: "tester", Protected: true, Session: true}
	agent := memoryguard.Class{Role: "tester", Protected: true, Session: true, Agent: true}
	lookalike := memoryguard.Class{Role: "tester", Session: true}
	for _, tc := range []struct {
		name string
		// decision is the report's decision; noReport is a launch without a report; noPrepare is a
		// slot that prepared no child.
		decision            launchDecision
		noReport, noPrepare bool
		// runs is the executable the table shows for the prepared child.
		runs                 string
		wantAgent, wantAlike memoryguard.Class
	}{
		{name: "reported-live", decision: decisionReported, runs: agentExe, wantAgent: agent, wantAlike: lookalike},
		{name: "refused", decision: decisionRefused, runs: agentExe, wantAgent: role, wantAlike: lookalike},
		{name: "reported-agent-changed", decision: decisionReported, runs: "/bin/sh", wantAgent: role, wantAlike: lookalike},
		{name: "pending", decision: decisionPending, runs: agentExe, wantAgent: agent, wantAlike: lookalike},
		{name: "pending-agent-changed", decision: decisionPending, runs: "/bin/sh", wantAgent: role, wantAlike: lookalike},
		{name: "pending-no-prepare", decision: decisionPending, noPrepare: true, runs: agentExe, wantAgent: role, wantAlike: lookalike},
		{name: "fell-back", decision: decisionFallback, runs: agentExe, wantAgent: agent, wantAlike: lookalike},
		{name: "fell-back-agent-changed", decision: decisionFallback, runs: "/bin/sh", wantAgent: role, wantAlike: lookalike},
		{name: "fell-back-no-prepare", decision: decisionFallback, noPrepare: true, runs: agentExe, wantAgent: role, wantAlike: lookalike},
		{name: "no-report", noReport: true, runs: agentExe, wantAgent: role, wantAlike: agent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pod := newGuardPod(t)
			pod.addLauncher(exe, 0)
			pod.add(
				guardProcess{pid: initPID, ppid: guardSelf, exe: exe, args: []string{"legion", "launcher", "role-init"}},
				guardProcess{pid: shimPID, ppid: initPID, exe: exe, args: []string{"legion", shimArgument}},
				guardProcess{pid: slotPID, ppid: shimPID, exe: exe, args: []string{"legion", "launch-slot"}},
				guardProcess{pid: agentPID, ppid: slotPID, exe: tc.runs, args: []string{tc.runs}},
				guardProcess{pid: lookalikePID, ppid: shimPID, exe: agentExe, args: []string{agentExe}},
				guardProcess{pid: slotDecoyPID, ppid: slotPID, exe: agentExe, args: []string{agentExe}},
			)
			generation := &child{pid: initPID, agent: agentExe}
			if !tc.noReport {
				state := newLaunchState(1, func() (int64, error) { return 0, nil })
				state.decision, state.slot, state.slotPID = tc.decision, slotFD, slotPID
				if !tc.noPrepare {
					state.prepared, state.childPID = agentFD, agentPID
				}
				generation.report = &launchReceiver{generation: 1, state: state}
			}
			m := &manager{cfg: Config{peerProc: pod.proc}, role: "tester", child: generation}
			classes := newPodClassifier(t.TempDir(), []*manager{m}, &pidGuard{}, guardSelf).classify(scanTable(t, pod))
			for _, want := range []struct {
				what  string
				pid   int
				class memoryguard.Class
			}{
				{"role-init", initPID, held},
				{"shim", shimPID, held},
				{"slot", slotPID, held},
				{"prepared child", agentPID, tc.wantAgent},
				{"shim's child that runs the agent's executable", lookalikePID, tc.wantAlike},
				{"slot's other child that runs the agent's executable", slotDecoyPID, role},
			} {
				if got := classes[want.pid]; got != want.class {
					t.Errorf("the %s (pid %d) is %+v, want %+v", want.what, want.pid, got, want.class)
				}
			}
			var agents []int
			for pid, class := range classes {
				if class.Agent {
					agents = append(agents, pid)
				}
			}
			if len(agents) > 1 {
				t.Errorf("%d processes have the agent's bits: %v", len(agents), agents)
			}
		})
	}
}

// TestSessionPeerAdmitsTheHeldSlotChildAlone checks the session writer's admission in a reporting
// generation. The held slot's prepared child is admitted while it runs the agent's executable, whether
// the report committed, is still pending when the client's wait ends, or fell back. The shim's direct
// child that runs the agent's executable, and the slot's other child that runs it, are refused in every
// state; a refused report, a slot that prepared no child and a prepared child that runs another program
// admit no process. The process table is a fixture, as in
// TestPodClassifierTakesTheAgentFromTheReportDecision, and the admission's clock moves 3 s at each
// read, so the wait of a client under a pending report ends at once.
func TestSessionPeerAdmitsTheHeldSlotChildAlone(t *testing.T) {
	t.Parallel()
	const agentExe = "/opt/legion/agent/bin/omp"
	const (
		initPID = guardSelf + 1 + iota
		shimPID
		lookalikePID
		slotDecoyPID
	)
	slotPID, agentPID := os.Getppid(), os.Getpid()
	slotFD, agentFD := reportPidfd(t, slotPID), reportPidfd(t, agentPID)
	exe := launcherExe(t)
	for _, tc := range []struct {
		name      string
		decision  launchDecision
		noPrepare bool
		// runs is the executable the table shows for the prepared child.
		runs     string
		admitted bool
	}{
		{name: "reported", decision: decisionReported, runs: agentExe, admitted: true},
		{name: "pending", decision: decisionPending, runs: agentExe, admitted: true},
		{name: "pending-agent-changed", decision: decisionPending, runs: "/bin/sh"},
		{name: "pending-no-prepare", decision: decisionPending, noPrepare: true, runs: agentExe},
		{name: "fell-back", decision: decisionFallback, runs: agentExe, admitted: true},
		{name: "fell-back-agent-changed", decision: decisionFallback, runs: "/bin/sh"},
		{name: "fell-back-no-prepare", decision: decisionFallback, noPrepare: true, runs: agentExe},
		{name: "refused", decision: decisionRefused, runs: agentExe},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pod := newGuardPod(t)
			pod.addLauncher(exe, 0)
			pod.add(
				guardProcess{pid: initPID, ppid: guardSelf, exe: exe, args: []string{"legion", "launcher", "role-init"}},
				guardProcess{pid: shimPID, ppid: initPID, exe: exe, args: []string{"legion", shimArgument}},
				guardProcess{pid: slotPID, ppid: shimPID, exe: exe, args: []string{"legion", "launch-slot"}},
				guardProcess{pid: agentPID, ppid: slotPID, exe: tc.runs, args: []string{tc.runs}},
				guardProcess{pid: lookalikePID, ppid: shimPID, exe: agentExe, args: []string{agentExe}},
				guardProcess{pid: slotDecoyPID, ppid: slotPID, exe: agentExe, args: []string{agentExe}},
			)
			state := newLaunchState(1, func() (int64, error) { return 0, nil })
			state.decision, state.reason, state.slot, state.slotPID = tc.decision, "the fixture's decision", slotFD, slotPID
			if !tc.noPrepare {
				state.prepared, state.childPID = agentFD, agentPID
			}
			var clock atomic.Int64
			m := &manager{
				cfg:  Config{peerProc: pod.proc, launchClock: func() (int64, error) { return clock.Add(int64(3 * time.Second)), nil }},
				role: "tester", namespaced: true,
				child: &child{generation: 1, pid: initPID, agent: agentExe, report: &launchReceiver{generation: 1, state: state}},
			}
			peer := &sessionPeer{m: m, generation: 1, launcher: guardSelf, proc: pod.proc, shim: exe, agent: agentExe}
			for _, c := range []struct {
				what     string
				pid      int
				admitted bool
			}{
				{"the shim's direct child that runs the agent's executable", lookalikePID, false},
				{"the slot's other child that runs the agent's executable", slotDecoyPID, false},
				{"the held slot's prepared child", agentPID, tc.admitted},
			} {
				if err := peer.admit(sessionproxy.Peer{PID: c.pid}); (err == nil) != c.admitted {
					t.Errorf("%s (pid %d): admit = %v, want admitted %t", c.what, c.pid, err, c.admitted)
				}
			}
		})
	}
}

// TestLaunchReportFallsBackWhenTheSlotDoesNotArm checks the deadline before the arm: a report whose
// slot keeps the endpoint and does not arm stays pending until armWindow after the generation's
// start, then falls back, and an arm read after that is set aside. A slot that arms in time is held
// to its own report window instead, past armWindow too. The clock is the test's own.
func TestLaunchReportFallsBackWhenTheSlotDoesNotArm(t *testing.T) {
	t.Parallel()
	slotPID := os.Getppid()
	slotFD := reportPidfd(t, slotPID)
	arm := func(value int64) launchreport.Message {
		return launchreport.Message{Kind: launchreport.Arm, Value: value, Sender: launchreport.Sender{PID: slotPID}}
	}
	t.Run("no-arm", func(t *testing.T) {
		t.Parallel()
		var now atomic.Int64
		state := newLaunchState(1, func() (int64, error) { return now.Load(), nil })
		t.Cleanup(state.close)
		state.setSlot(slotFD, slotPID)
		now.Store(armWindow.Nanoseconds() - 1)
		if snap := state.Snapshot(); snap.decision != decisionPending {
			t.Fatalf("1 ns before the arm's deadline the report is %s (%q), want pending", snap.decision, snap.reason)
		}
		now.Store(armWindow.Nanoseconds())
		snap := state.Snapshot()
		if snap.decision != decisionFallback || !strings.Contains(snap.reason, "did not arm within") {
			t.Fatalf("at the arm's deadline the report is %s (%q), want fallback because the slot did not arm", snap.decision, snap.reason)
		}
		state.observe(arm(now.Load()))
		late := "kind " + strconv.Itoa(int(launchreport.Arm)) + " from pid " + strconv.Itoa(slotPID) + ": processed after the decision (fallback)"
		if final := state.Snapshot(); final.decision != decisionFallback || final.armed || !slices.Contains(final.disposals, late) {
			t.Fatalf("a late arm left the report %s (armed %t), disposals %q; want it set aside", final.decision, final.armed, final.disposals)
		}
	})
	t.Run("armed-in-time", func(t *testing.T) {
		t.Parallel()
		var now atomic.Int64
		state := newLaunchState(1, func() (int64, error) { return now.Load(), nil })
		t.Cleanup(state.close)
		state.setSlot(slotFD, slotPID)
		at := armWindow.Nanoseconds() - 1
		now.Store(at)
		state.observe(arm(at))
		now.Store(armWindow.Nanoseconds() + 1)
		if snap := state.Snapshot(); snap.decision != decisionPending || !snap.armed || snap.deadline != at+reportWindow.Nanoseconds() {
			t.Fatalf("past armWindow a report armed in time is %s (armed %t, deadline %d, %q), want pending until %d",
				snap.decision, snap.armed, snap.deadline, snap.reason, at+reportWindow.Nanoseconds())
		}
		now.Store(at + reportWindow.Nanoseconds())
		if snap := state.Snapshot(); snap.decision != decisionFallback || !strings.Contains(snap.reason, "report window ended") {
			t.Fatalf("at its report window's end the report is %s (%q), want fallback for the window", snap.decision, snap.reason)
		}
	})
}

// TestLaunchReportKeepsBoundedNotes checks that the notes a generation's report keeps for its
// diagnostics are bounded: a sender end that sends without end leaves maxReportNotes refusals, kinds
// read after the slot and packets set aside, and counts the rest. A snapshot shares the packets set
// aside with the state instead of copying them on each call.
func TestLaunchReportKeepsBoundedNotes(t *testing.T) {
	t.Parallel()
	const extra = 5
	slotPID := os.Getppid()
	state := newLaunchState(1, func() (int64, error) { return 0, nil })
	t.Cleanup(state.close)
	state.setSlot(reportPidfd(t, slotPID), slotPID)
	receiver := &launchReceiver{generation: 1, state: state}
	receiver.slot = &launchreport.Message{Kind: launchreport.Slot, Sender: launchreport.Sender{PID: slotPID}}
	stranger := launchreport.Sender{PID: os.Getpid()} // never the slot, which is this process's parent
	for range maxReportNotes + extra {
		// An arm from another process: a kind read, and a packet set aside.
		receiver.take(launchreport.Message{Kind: launchreport.Arm, Sender: stranger})
		// An invalid packet: a refusal, and a packet set aside.
		receiver.refuse(launchreport.Message{Kind: launchreport.Commit, Sender: stranger}, launchreport.ErrInvalidMessage)
	}
	_, later, refused := receiver.reported()
	if len(later) != maxReportNotes || len(refused) != maxReportNotes {
		t.Errorf("after %d packets of each kind the receiver keeps %d kinds and %d refusals, want %d of each", maxReportNotes+extra, len(later), len(refused), maxReportNotes)
	}
	snap, again := state.Snapshot(), state.Snapshot()
	if len(snap.disposals) != maxReportNotes {
		t.Fatalf("after %d packets set aside the state keeps %d, want %d", 2*(maxReportNotes+extra), len(snap.disposals), maxReportNotes)
	}
	if &snap.disposals[0] != &again.disposals[0] {
		t.Error("two snapshots hold two copies of the packets set aside, want the state's list shared")
	}
	requireDropped(t, "kinds read after the slot", receiver.later.dropped, extra)
	requireDropped(t, "refusals", receiver.refused.dropped, extra)
	requireDropped(t, "packets set aside", snap.disposalsDropped, maxReportNotes+2*extra)
}

func requireDropped(t *testing.T, what string, got, want int) {
	t.Helper()
	if got != want {
		t.Errorf("the count of %s past the bound is %d, want %d", what, got, want)
	}
}

// reportPidfd opens a PID descriptor of a live process for a report state fixture.
func reportPidfd(t *testing.T, pid int) *os.File {
	t.Helper()
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		t.Fatalf("open a PID descriptor of pid %d: %v", pid, err)
	}
	file := os.NewFile(uintptr(fd), "pidfd:"+strconv.Itoa(pid))
	t.Cleanup(func() { _ = file.Close() })
	if _, err := launchreport.IdentifyProcess(file); err != nil {
		t.Fatalf("the PID descriptor of pid %d names no live process: %v", pid, err)
	}
	return file
}
