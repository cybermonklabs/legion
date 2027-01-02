import Cores.AgentSession.Props

namespace AgentSession.Faults.LostReportCounts
open AgentSession

def faulty (s : State) (e : Event) : State × List Effect :=
  match e with
  | .processesEnded q i g cutoff .generation => step s (.processesEnded q i g cutoff .sessionCgroup)
  | _ => step s e

def wait : EvidenceWait := ⟨⟨"executor", "incarnation"⟩, 5, 0, true⟩
def state : State := { (default : State) with awaitingEvidence := [wait] }

theorem breaks_noStaleEvidence : ¬ NoStaleEvidence faulty := by
  intro h
  have he := h state wait 1 wait.incarnation 1 5 .generation (by decide) rfl (Or.inr ⟨by decide, rfl⟩)
  obtain ⟨w', hw', _⟩ := he
  have actual : (faulty state (.processesEnded 1 wait.incarnation 1 5 .generation)).1.awaitingEvidence = [] := by decide
  rw [actual] at hw'
  simp at hw'

theorem valid : (faulty state (.processesEnded 1 wait.incarnation 1 5 .generation)).1.awaitingEvidence = [] := by decide

/-- info: 'AgentSession.Faults.LostReportCounts.breaks_noStaleEvidence' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms breaks_noStaleEvidence
/-- info: 'AgentSession.Faults.LostReportCounts.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.LostReportCounts
