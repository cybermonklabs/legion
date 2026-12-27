import Cores.AgentSession.Props

namespace AgentSession.Faults.CompleteWithoutEvidence
open AgentSession

def faulty (s : State) (e : Event) : State × List Effect :=
  match e with
  | .retryStops => ({ (tryComplete { s with awaitingEvidence := [] }).1 with awaitingEvidence := s.awaitingEvidence },
      (tryComplete { s with awaitingEvidence := [] }).2)
  | _ => step s e

def wait : EvidenceWait := ⟨⟨"executor", "incarnation"⟩, 1, 0, false⟩
def waiting : State := { (default : State) with stops := [⟨2, true, false, []⟩], awaitingEvidence := [wait] }

theorem breaks_stopAfterWork : ¬ StopAfterWork faulty := by
  intro h
  have bad := (h.1 waiting .retryStops 2 [] (by unfold StopInvariant; decide) (by decide)).2.2.2.2.2.1
  have actual : (faulty waiting .retryStops).1.awaitingEvidence = [wait] := by decide
  rw [actual] at bad
  simp at bad

theorem valid : (faulty waiting .retryStops).2 = [.completeStop 2 []] := by decide

/--
info: 'AgentSession.Faults.CompleteWithoutEvidence.breaks_stopAfterWork' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms breaks_stopAfterWork
/-- info: 'AgentSession.Faults.CompleteWithoutEvidence.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.CompleteWithoutEvidence
