import Cores.AgentSession.Props

/-! Planted fault: the gateway acknowledges an input with a seq other than its entry's, as one that
answers before its commit can only guess the seq (R1: "It saves each input ... before it acts on
them"; the spec's "Crash and recovery": "An input is committed before it is acknowledged"). -/

namespace AgentSession.Faults.AckNextSeq

open AgentSession

def admitNext (e : Entry) : Ack := ⟨e.seq + 1, e.dup⟩

theorem breaks_ackAfterCommit : ¬ AckAfterCommit admitNext := by
  intro h
  have := (h ⟨1, false⟩).1
  revert this
  decide

/-- The control: the copy acks entry 1 with seq 1, the fault with seq 2. -/
theorem valid : admit ⟨1, false⟩ = ⟨1, false⟩ ∧ admitNext ⟨1, false⟩ = ⟨2, false⟩ := by
  decide

/-- info: 'AgentSession.Faults.AckNextSeq.breaks_ackAfterCommit' does not depend on any axioms -/
#guard_msgs in #print axioms breaks_ackAfterCommit
/-- info: 'AgentSession.Faults.AckNextSeq.valid' does not depend on any axioms -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.AckNextSeq
