import Cores.Close.Guarantee

/-!
# DropsUnknown: a filter drops a check that does not pass

The planted fault lists a check that counts for the newest merge only where its state is known:
a check whose answer Dispatch could not place (`unknown`, `not_placed`) is left out of the wait,
as a filter of a removed task's checks or of the checks of unknown state would leave it.
`refutes` shows that statement 1 does not hold of it: on `witness` its wait is done while the
check Dispatch answered unknown for does not pass. `control`: the copy's own wait on `witness` is
not done.
-/

namespace Close.Faults.DropsUnknown

open Close

/-- `waitingChecks` with the filter: a check of unknown state is not listed. -/
def waitingChecks (f : CloseFacts) (answer : CheckReadAnswer) : List CheckWait :=
  answer.results.filterMap fun check =>
    let (state, fresh) := f.checkAtNewestMerge check answer
    if fresh && state.state != CheckStatePass && state.state != CheckStateUnknown then some state else none

/-- `closeWaitOf` with the filter. -/
def closeWaitOf (f : CloseFacts) : CloseWait :=
  match f.freshAnswer with
  | none => Close.closeWaitOf f
  | some answer => { Close.closeWaitOf f with checks := waitingChecks f answer }

/-- An after_merge check whose basis names the recorded merge, which Dispatch could not place. -/
def unplaced : CheckBlock :=
  ⟨"check-1", CheckAfterMerge, [], "", [⟨BasisBranch, "", "", "main", "m1", false⟩],
    ⟨PassStandsUnknown, "not_placed", [], [], ""⟩⟩

def answer : CheckReadAnswer := ⟨[unplaced], none, none, []⟩

/-- An issue merged as `m1` into `main` of `o/r`, whose newest read, after its entry into
verifying, lists the unplaced check alone. -/
def witness : CloseFacts :=
  ⟨"o/r", ⟨1, "h1", "m1", "main", "o/r", Time.zero⟩, [], [], Time.zero, [], [], [],
    some ⟨⟨1, 0⟩, "", some answer⟩, 1, [], false, [], false⟩

theorem refutes : ¬ Sound closeWaitOf := by
  intro h
  obtain ⟨⟨r, a, hr, -, ha, -, hchecks, -⟩, -⟩ := h witness (by decide)
  simp only [witness, Option.some.injEq] at hr
  subst hr
  simp only [Option.some.injEq] at ha
  subst ha
  obtain ⟨x, hx, -, hyes⟩ := hchecks unplaced (by decide)
  have hread : witness.readAtNewestMerge unplaced answer = (some unplaced, true) := by decide
  rw [hread] at hx
  simp only [Prod.mk.injEq, Option.some.injEq, and_true] at hx
  subst hx
  revert hyes
  decide

theorem control : (Close.closeWaitOf witness).done = false := by decide

/-- info: 'Close.Faults.DropsUnknown.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Close.Faults.DropsUnknown.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Close.Faults.DropsUnknown
