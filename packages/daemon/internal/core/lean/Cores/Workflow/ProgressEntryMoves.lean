import Cores.Workflow.ProofsBase

namespace Workflow

def targetOf (T : Task) (rt : Int64) : Int64 :=
  if rt > 0 then rt else if returnTarget T = 0 then T.«at» else returnTarget T

theorem returnAttested_off {st : Stepping} {ti : Nat} {c : Handoff} (h : st.s.attests = false) :
    returnAttested st ti c = (false, st) := by
  unfold returnAttested returnAttestedAt
  simp only [h, Bool.not_false, Bool.true_or, ↓reduceIte, Id.run_pure]

theorem returnPlace_eq (t : Task) (rt : Int64) : returnPlace t rt = targetOf t rt := by
  unfold returnPlace targetOf
  by_cases hp : rt > 0
  · simp [hp]
  · by_cases hr : returnTarget t = 0 <;> simp [hp, hr]

theorem id_run {α : Type} (x : Id α) : Id.run x = x := rfl

theorem id_pure {α : Type} (x : α) : (pure x : Id α) = x := rfl

theorem id_bind {α β : Type} (x : Id α) (f : α → Id β) : x >>= f = f x := rfl
end Workflow

namespace Workflow.ProgressEntry

theorem returnWork_zero {st : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String} {n : Notice}
    {w : StepRecord} (h : returnAttested st ti c = (false, st)) (h0 : targetOf (st.s.tasks.getD ti default) rt = 0) :
    returnWork st ti rt c reason n w =
      match st.group with
      | none => st
      | some g => { st with group := some { g with reported := true, failed := true, returnTo := rt, reason } } := by
  cases hg : st.group
  case some g => exact returnWork_group st ti rt c reason n w hg
  unfold returnWork
  simp only [hg, Id.run_bind, Id.run_pure, id_run, id_pure, id_bind]
  rw [h]
  have h0' : (targetOf (st.s.tasks.getD ti default) rt == 0) = true := by rw [h0]; decide
  simp only [Bool.false_eq_true, ↓reduceIte, returnPlace_eq, h0'] <;> rfl

namespace ReturnZeroTake

def serial : Stepping := { s := { (default : State) with attests := false }, effects := [], «at» := 0 }
def joined : Stepping := { serial with group := some { place := 1 } }

/-- The take records the requested return even though the line has no destination. -/
theorem witness :
    returnAttested joined 0 default = (false, joined) ∧
      targetOf (joined.s.tasks.getD 0 default) 0 = 0 ∧
      (returnWork joined 0 0 default "" default default).group =
        some { place := 1, reported := true, failed := true } := by
  exact ⟨returnAttested_off rfl, by decide +kernel, by decide +kernel⟩

/-- With the same empty line but no take, a request to return to no place changes nothing. -/
theorem control :
    returnAttested serial 0 default = (false, serial) ∧ targetOf (serial.s.tasks.getD 0 default) 0 = 0 ∧
      returnWork serial 0 0 default "" default default = serial := by
  have hR : returnAttested serial 0 default = (false, serial) := returnAttested_off rfl
  have hZ : targetOf (serial.s.tasks.getD 0 default) 0 = 0 := by decide +kernel
  exact ⟨hR, hZ, returnWork_zero hR hZ⟩

end ReturnZeroTake

/-- info: 'Workflow.ProgressEntry.ReturnZeroTake.witness' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ReturnZeroTake.witness
/-- info: 'Workflow.ProgressEntry.ReturnZeroTake.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ReturnZeroTake.control


/-- info: 'Workflow.ProgressEntry.returnWork_zero' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnWork_zero

end Workflow.ProgressEntry
