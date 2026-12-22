import Cores.Close.Faults.RuleFaults

/-!
# ReadBeforeEntry: a read from before the issue's newest entry into verifying is counted

The planted fault takes the newest read's answer whenever it began: a pass read before the
issue's newest entry, of the run it left, counts for the run it entered. Every other test of the
close's judge (`Facts.fresh`) stays. `refutes` shows that the ruled statement 1 (`Rules.Sound`)
does not hold of it: on `witness`, whose one read began at second 1 and whose newest entry is at
second 5, both in its generation, its wait is done. `control`: the close's judge's own wait on
`witness` is not done, since that read is not fresh.
-/

namespace Close.Faults.ReadBeforeEntry

open Close Close.Rules

/-- `Facts.fresh` without the test of the read's time. -/
def fresh (f : Facts) : Option CheckReadAnswer :=
  match f.read with
  | none => none
  | some r =>
    if r.failure != "" || f.entered.isZero || f.enteredGeneration != f.generation || r.generation != f.generation then none
    else match r.answer with
      | .decoded a => some a
      | _ => none

/-- The close's judge over that reading of the read. -/
def judge : Facts → Wait := closeWaitBy fresh

/-- An after_merge check of the recorded merge that Dispatch answered yes for. -/
def passed : CheckBlock :=
  ⟨"check-1", CheckAfterMerge, [], "", [⟨BasisBranch, "", "", "main", "m1", false⟩],
    ⟨PassStandsYes, "", [], ["result-1"], "m1"⟩⟩

/-- `RuleFaults.clean`, whose newest entry (second 5) came after its newest read (second 1),
which passed. -/
def witness : Facts :=
  { RuleFaults.clean with entered := ⟨5, 0⟩, read := some ⟨2, ⟨1, 0⟩, "", .decoded ⟨[passed], none, none, []⟩⟩ }

theorem refutes : ¬ Rules.Sound judge := by
  intro h
  obtain ⟨⟨r, -, hr, -, -, hafter, -⟩, -⟩ := h witness (by decide)
  simp only [witness, Option.some.injEq] at hr
  subst hr
  revert hafter
  decide

theorem control : (Rules.closeWaitOf witness).done = false := by decide

/-- info: 'Close.Faults.ReadBeforeEntry.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Close.Faults.ReadBeforeEntry.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Close.Faults.ReadBeforeEntry
