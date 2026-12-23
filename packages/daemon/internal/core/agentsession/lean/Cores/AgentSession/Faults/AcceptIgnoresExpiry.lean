import Cores.AgentSession.Props

/-! Planted fault: the log's fenced write judges the epoch and not the lease's expiry, so a writer
paused past its lease commits (R3; the spec's "Crash and recovery": "Each write carries the fencing
token and fails if the token is old or the lease expired"). -/

namespace AgentSession.Faults.AcceptIgnoresExpiry

open AgentSession

def acceptIgnoresExpiry (h : Head) (w : Write) (_now : Int64) : Bool :=
  w.epoch == h.epoch

theorem breaks_noStaleWrite : ¬ NoStaleWrite acceptIgnoresExpiry := by
  intro h
  have := (h ⟨1, 10⟩ ⟨1⟩ 10).mp (by decide)
  revert this
  decide

/-- The control: at the lease's expiry the copy refuses the write and the fault commits it. -/
theorem valid : accept ⟨1, 10⟩ ⟨1⟩ 10 = false ∧ acceptIgnoresExpiry ⟨1, 10⟩ ⟨1⟩ 10 = true := by
  decide

/-- info: 'AgentSession.Faults.AcceptIgnoresExpiry.breaks_noStaleWrite' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms breaks_noStaleWrite
/-- info: 'AgentSession.Faults.AcceptIgnoresExpiry.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end AgentSession.Faults.AcceptIgnoresExpiry
