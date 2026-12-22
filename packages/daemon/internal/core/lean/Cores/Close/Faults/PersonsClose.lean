import Cores.Close.Faults.RuleFaults

/-!
# PersonsClose: a person's close is taken as done

The planted fault reads an "issue is done" input: an issue whose status in Dispatch is done waits
for nothing, as if a person's manual close were an automatic one. `refutes_reads_facts_only`
shows that the ruled statement 3 (`Rules.ReadsFactsOnly`) does not hold of it: two issues of the
same facts, one a person closed, are judged apart. `refutes_sound` shows that the ruled statement 1
does not hold of it either: the issue a person closed, whose close has no read at all, waits for
nothing. `control`: the close's judge of that issue waits.
-/

namespace Close.Faults.PersonsClose

open Close Close.Rules

/-- The judge with the input: an issue Dispatch holds done waits for nothing. -/
def judge (i : IssueAt) : Wait :=
  if i.status == "done" then ⟨[], [], [], [], [], false, false, "", [], [], false, [], [], []⟩ else Rules.closeWaitOf i.facts

/-- An issue in verifying with no read of its checks yet. -/
def unread : Facts := { RuleFaults.clean with read := none }

/-- The issue a person closed in Dispatch. -/
def closedByPerson : IssueAt := ⟨unread, "done", "verifying", "user:person"⟩

/-- The same issue, which no one closed. -/
def stillOpen : IssueAt := ⟨unread, "in_progress", "verifying", ""⟩

theorem refutes_reads_facts_only : ¬ Rules.ReadsFactsOnly judge := by
  intro h
  have := h closedByPerson stillOpen rfl
  revert this
  decide

theorem refutes_sound : ¬ ∀ i, (judge i).done = true → Rules.DoneMeans i.facts := by
  intro h
  obtain ⟨⟨r, -, hr, -⟩, -⟩ := h closedByPerson (by decide)
  simp [closedByPerson, unread] at hr

theorem control : (Rules.closeWaitOf closedByPerson.facts).done = false := by decide

/-- info: 'Close.Faults.PersonsClose.refutes_reads_facts_only' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_reads_facts_only
/-- info: 'Close.Faults.PersonsClose.refutes_sound' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_sound
/-- info: 'Close.Faults.PersonsClose.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Close.Faults.PersonsClose
