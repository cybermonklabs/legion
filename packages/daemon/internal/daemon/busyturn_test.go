package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// aliveObservation is the runtime's sweep finding the claim's process running, as the daemon
// posts it.
func aliveObservation(m *supervise.Machine) supervise.RuntimeObservation {
	return supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *m.Claim().Locator, Kind: runtime.Alive, At: time.Now()}}
}

// The stall backstop takes every working claim whose last step is past its role's bound
// (backstopStalledTurns). A busy answer records an idle worker working, and that worker's last
// step is the one its previous turn left, which can be older than the bound: the record writes a
// step of its own, the start of the turn it stands for (supervise's recordBusyTurn), so the next
// minute's sweep leaves the claim alone, whether it reads the claims as the store holds them now or
// read them before that step was written and leaves the machine to judge (supervise's
// backstopStalledTurn).
func TestABusyRecordedClaimIsNotBackstopped(t *testing.T) {
	t.Parallel()
	rig := newBackstopRig(t)
	idle := rig.claim(claim.RoleImplementer, "LEGION-209", backstopBound+30*time.Minute, true)
	idle.State, idle.Pending = supervise.StateReady, nil
	rig.supervising(idle)
	m, ok := rig.sup.Machine(idle.Token)
	if !ok {
		t.Fatal("the idle claim is not supervised")
	}
	conn := fake.NewConn()
	conn.SetStreaming(true)
	conn.FailPrompt(keptBusy)
	rig.sup.deps.Conns.(*fake.Conns).Register(idle.Token, conn)

	if err := m.Handle(context.Background(), supervise.RequestDeliver{Claim: idle.Token, Task: "work the phase", ID: "outbox:3"}); err != nil {
		t.Fatalf("deliver the task: %v", err)
	}
	m.Wait()
	held := m.Claim()
	if held.State != supervise.StateWorking {
		t.Fatalf("the claim is %s after the busy answer, want it recorded working", held.State)
	}
	if last := held.Step.LastStep(); !last.Add(backstopBound).Before(time.Now()) {
		t.Fatalf("the machine's own copy of the step reads %v, want the earlier turn's, past the bound: the sweep below must post", last)
	}
	written := rig.claimStore()
	written.mu.Lock()
	stored := written.claims[idle.Token]
	written.mu.Unlock()
	if last := stored.Step.LastStep(); last.Add(backstopBound).Before(time.Now()) {
		t.Fatalf("the stored step reads %v after the busy answer, want the start of the turn it recorded", last)
	}

	// The sweep reads the claims as the store holds them, and as a sweep that read them before the
	// record's step was written holds them.
	rig.sweep([]supervise.Claim{stored})
	rig.sweep([]supervise.Claim{held})
	rig.settled(idle)

	if resumes := rig.resumes(idle.Token); len(resumes) != 0 {
		t.Fatalf("the backstop relaunched the claim %d times, want it left alone: its busy turn began a moment ago", len(resumes))
	}
	if told := rig.reported(); told != 0 {
		t.Fatalf("the machines' reports = %d, want none: no turn was ended", told)
	}
}
