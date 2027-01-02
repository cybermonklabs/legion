import Cores.AgentSession.Props

namespace AgentSession.Faults.ResultCountsAsEvidence
open AgentSession

def faulty (s : State) (e : Event) : State × List Effect :=
  match e with
  | .toolResult .. => ({ (step s e).1 with awaitingEvidence := [] }, (step s e).2)
  | _ => step s e

def waiting : EvidenceWait := ⟨⟨"executor", "incarnation"⟩, 3, 0, false⟩
def running : State := { (default : State) with awaitingEvidence := [waiting] }

theorem breaks_stopAfterWork : ¬ StopAfterWork faulty := by
  intro h
  have he := h.2 running 1 "call" .ok
  simp [faulty, step, toolResult, advance, known, running] at he

theorem valid : (faulty running (.toolResult 1 "call" .ok)).1.awaitingEvidence = [] := by decide

/--
info: 'AgentSession.Faults.ResultCountsAsEvidence.breaks_stopAfterWork' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms breaks_stopAfterWork
/-- info: 'AgentSession.Faults.ResultCountsAsEvidence.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.ResultCountsAsEvidence
