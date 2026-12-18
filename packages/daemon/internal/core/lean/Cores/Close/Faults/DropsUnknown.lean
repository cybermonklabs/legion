import Cores.Close.Faults.RuleFaults

/-!
# DropsUnknown: a filter drops a check that does not pass

The planted fault lists a check that counts for the newest merge only where its state is known:
a check whose answer Dispatch could not place (`unknown`, `not_placed`) is left out of the wait,
as a filter of a removed task's checks or of the checks of unknown state would leave it.
`refutes` shows that the ruled statement 1 (`Rules.Sound`) does not hold of it: on `witness` its
wait is done while the check Dispatch answered unknown for does not pass. `control`: the close's
judge's own wait on `witness` is not done.
-/

namespace Close.Faults.DropsUnknown

open Close Close.Rules

/-- The check rules' `waitingChecks` with the filter: a check of unknown state is not listed. -/
def waitingChecks (f : Facts) (answer : CheckReadAnswer) : List CheckWait :=
  answer.results.filterMap fun check =>
    let (state, fresh) := f.checking.checkAtNewestMerge check answer
    if fresh && state.state != CheckStatePass && state.state != CheckStateUnknown then some state else none

/-- The close's judge with the filter. -/
def judge (f : Facts) : Wait :=
  match f.fresh with
  | none => Rules.closeWaitOf f
  | some answer => { Rules.closeWaitOf f with checks := waitingChecks f answer }

/-- An after_merge check whose basis names the recorded merge, which Dispatch could not place. -/
def unplaced : CheckBlock :=
  ⟨"check-1", CheckAfterMerge, [], "", [⟨BasisBranch, "", "", "main", "m1", false⟩],
    ⟨PassStandsUnknown, "not_placed", [], [], ""⟩⟩

def answer : CheckReadAnswer := ⟨[unplaced], none, none, []⟩

/-- `RuleFaults.clean`, whose newest read, of its generation after its entry, lists the unplaced
check alone. -/
def witness : Facts := { RuleFaults.clean with read := some ⟨2, ⟨5, 0⟩, "", .decoded answer⟩ }

theorem refutes : ¬ Rules.Sound judge := by
  intro h
  obtain ⟨⟨r, a, hr, -, ha, -, -, -, -, hchecks, -⟩, -⟩ := h witness (by decide)
  simp only [witness, Option.some.injEq] at hr
  subst hr
  simp only [Answer.decoded.injEq] at ha
  subst ha
  obtain ⟨x, hx, -, hyes⟩ := hchecks unplaced (by decide)
  have hread : witness.checking.readAtNewestMerge unplaced answer = (some unplaced, true) := by decide
  rw [hread] at hx
  simp only [Prod.mk.injEq, Option.some.injEq, and_true] at hx
  subst hx
  revert hyes
  decide

theorem control : (Rules.closeWaitOf witness).done = false := by decide

/-- info: 'Close.Faults.DropsUnknown.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Close.Faults.DropsUnknown.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Close.Faults.DropsUnknown
