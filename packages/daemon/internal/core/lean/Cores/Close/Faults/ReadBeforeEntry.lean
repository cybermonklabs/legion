import Cores.Close.Guarantee

/-!
# ReadBeforeEntry: a read from before the issue's newest entry into verifying is counted

The planted fault takes the newest read's answer whenever the read answered, whenever it began:
a pass read before the issue's newest entry into verifying, of the run it left, counts for the
run it entered. `refutes` shows that statement 1 does not hold of it: on `witness`, whose one
read began at second 1 and whose newest entry into verifying is at second 5, its wait is done.
`control`: the copy's own wait on `witness` is not done, since that read is not fresh.
-/

namespace Close.Faults.ReadBeforeEntry

open Close

/-- `freshAnswer` without the test of the read's time. -/
def freshAnswer (f : CloseFacts) : Option CheckReadAnswer :=
  match f.read with
  | none => none
  | some r => if r.failure != "" then none else r.answer

/-- `closeWaitOf` over that answer. -/
def closeWaitOf (f : CloseFacts) : CloseWait :=
  match freshAnswer f with
  | none => { Close.closeWaitOf f with checks := [], unread := true, unapproved := false }
  | some answer =>
    { Close.closeWaitOf f with checks := f.waitingChecks answer, unread := f.unreadCheck answer,
                               unapproved := unapprovedSince answer.approval }

/-- An after_merge check of the recorded merge that Dispatch answered yes for. -/
def passed : CheckBlock :=
  ⟨"check-1", CheckAfterMerge, [], "", [⟨BasisBranch, "", "", "main", "m1", false⟩],
    ⟨PassStandsYes, "", [], ["result-1"], "m1"⟩⟩

/-- An issue merged as `m1`, whose newest entry into verifying (second 5) came after its newest
read (second 1), which passed. -/
def witness : CloseFacts :=
  ⟨"o/r", ⟨1, "h1", "m1", "main", "o/r", Time.zero⟩, [], [], ⟨5, 0⟩, [], [], [],
    some ⟨⟨1, 0⟩, "", some ⟨[passed], none, none, []⟩⟩, 1, [], false, [], false⟩

theorem refutes : ¬ Sound closeWaitOf := by
  intro h
  obtain ⟨⟨r, -, hr, -, -, hafter, -⟩, -⟩ := h witness (by decide)
  simp only [witness, Option.some.injEq] at hr
  subst hr
  revert hafter
  decide

theorem control : (Close.closeWaitOf witness).done = false := by decide

/-- info: 'Close.Faults.ReadBeforeEntry.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Close.Faults.ReadBeforeEntry.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Close.Faults.ReadBeforeEntry
