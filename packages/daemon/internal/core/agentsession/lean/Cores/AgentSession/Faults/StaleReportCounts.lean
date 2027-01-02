import Cores.AgentSession.Props

namespace AgentSession.Faults.StaleReportCounts
open AgentSession

def faulty (s : State) (e : Event) : State × List Effect :=
  match e with
  | .processesEnded q i g _ scope => step s (.processesEnded q i g 5 scope)
  | _ => step s e

def wait : EvidenceWait := ⟨⟨"executor", "incarnation"⟩, 5, 0, false⟩
def state : State := { (default : State) with awaitingEvidence := [wait] }

theorem breaks_noStaleEvidence : ¬ NoStaleEvidence faulty := by
  intro h
  have he := h state wait 1 wait.incarnation 1 4 .generation (by decide) rfl (Or.inl (by decide))
  obtain ⟨w', hw', _⟩ := he
  have actual : (faulty state (.processesEnded 1 wait.incarnation 1 4 .generation)).1.awaitingEvidence = [] := by decide
  rw [actual] at hw'
  simp at hw'

theorem valid : (faulty state (.processesEnded 1 wait.incarnation 1 4 .generation)).1.awaitingEvidence = [] := by decide

/--
info: 'AgentSession.Faults.StaleReportCounts.breaks_noStaleEvidence' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms breaks_noStaleEvidence
/-- info: 'AgentSession.Faults.StaleReportCounts.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.StaleReportCounts
