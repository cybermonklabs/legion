import Cores.Close.Doors

/-!
# `Close.Unmerged`: no close over a passed head that no merged head holds, and the next change that carries it

LEGION's decision of 2026-12-18 15:49Z (INFRA-3570), on ProgressProof's `mainGate` (INFRA-6532): a task's passed head
that no merged head of the issue holds is never closed over, since the close would lose that work (R16, "no work is
lost", and cybermonklabs/legion#10349's refusal). The close does not close while the facts hold such a head; the issue
moves on to a next change (R22) whose input is that head, and the architect plans it.

The fact is the loader's (`Rules.Facts.unmerged`): each task of the plan in force whose passed head is an ancestor of
no merged head of the issue, with that head. No Go reads it yet: `record.CloseFacts` has no such field, and the close's
loader (`workflow/close_wait.go` `closeWaitFrom`) reads no task (the module's Go note names the missing reads).

- `ruled_no_close_unmerged`: the judge's wait is done only where the facts hold no such head (`NoCloseOverUnmerged`).
- `no_close_over_unmerged`: no door but a person's close writes done for a merged issue whose facts hold one. A
  person's move out of the workflow stays a person's close (`Doors.decide`).
- `judged`: what the engine does after the judge for a merged issue in verifying (Go's `judgeCloseNoting`, then
  `startChangeIfDue` and `StartNextChange`), as far as such a head decides it: it closes on a done wait; where the wait
  holds such a head, no run of the issue is open, its tree does not linger and no next change of it is open, it starts
  the next change carrying each such head as its input; else it waits. A change for another reason (a defect, a
  failed check) is Go's `changeReasons`, which this module does not state.
- `judged_never_closes`, `unmerged_starts_change` and `unmerged_waits_for_runs`: the three cases over every facts.
- `mainGateFacts` and `main_gate_change`: the close facts of `mainGate`'s end state by the loader's mapping (Go note):
  `m`'s own pull request #12 merged at `hm`, the read of the issue's checks counted and empty, and `t` passed at `h1`,
  which no merged head holds (`m`'s merged head `hm` joined `t` at `h0`). The judge refuses the close, and the next
  change carries `t@h1`; with that head merged the same facts close.
-/

namespace Close.Unmerged

open Close Close.Rules Close.Doors

/-! ## No close over an unmerged head -/

/-- The statement over a judge: a done wait holds no task's passed head that no merged head holds. -/
def NoCloseOverUnmerged (judge : Facts → Wait) : Prop := ∀ f, (judge f).done = true → f.unmerged = []

/-- **No close while a task's passed head is on no merged head**: the judge's wait is done only where the facts hold no
such head (from guarantee 7b's first statement, `ruled_sound`, whose `DoneMeans` now ends with it). -/
theorem ruled_no_close_unmerged : NoCloseOverUnmerged Rules.closeWaitOf := fun f h =>
  (ruled_sound f h).2.2.2.2.2.2.2

/-- **No door closes over an unmerged head**: a door writes done for a merged issue whose facts hold a task's passed head
that no merged head holds only as a person's close. -/
theorem no_close_over_unmerged (d : Door) (f : Facts) (by_ : DoneBy) (h : writesDone (Doors.decide d) f = some by_)
    (hu : f.unmerged ≠ []) : by_ = .personsClose ∧ ∃ s, d = .status .person s := by
  rcases doors_sound d f by_ h with ⟨-, hdone⟩ | hp
  · exact absurd (ruled_no_close_unmerged f hdone) hu
  · exact hp

/-- The judge's wait lists the facts' unmerged heads, whether or not the read counts. -/
theorem closeWaitOf_unmerged (f : Facts) : (Rules.closeWaitOf f).unmerged = f.unmerged := by
  simp only [Rules.closeWaitOf, closeWaitBy]
  cases f.fresh <;> rfl

/-! ## The next change -/

/-- What the engine does after the judge for a merged issue in verifying. -/
inductive Judged where
  /-- The close on its checks (`closeOnChecks`). -/
  | close
  /-- The next change starts (`StartNextChange`), carrying these heads as its input. -/
  | change (inputs : List UnmergedHead)
  /-- The close waits, its wait stored. -/
  | waits
  deriving DecidableEq, Repr

/-- Go's `judgeCloseNoting` (`workflow/close_wait.go:1265-1304`) and `startChangeIfDue` (`workflow/next_change.go:749-789`)
for a merged issue in verifying, in the workflow, after the boot, as far as a task's unmerged head decides it:
`runsOpen` says a run of the issue is open (`record.Store.OpenRuns`), `lingers` that its tree lingers
(`record.TreeLingers`); a next change already open (`f.openChange`) is `StartNextChange`'s one guard. -/
def judged (f : Facts) (runsOpen lingers : Bool) : Judged :=
  if (Rules.closeWaitOf f).done then .close
  else if !(Rules.closeWaitOf f).unmerged.isEmpty && !runsOpen && !lingers && !f.openChange then
    .change (Rules.closeWaitOf f).unmerged
  else .waits

/-- The engine never closes over an unmerged head. -/
theorem judged_never_closes (f : Facts) (runsOpen lingers : Bool) (hu : f.unmerged ≠ []) :
    judged f runsOpen lingers ≠ .close := by
  intro h
  unfold judged at h
  split at h
  · exact hu (ruled_no_close_unmerged f ‹_›)
  · split at h <;> cases h

/-- **The issue moves on to the next change whose input is the unmerged head**: where the facts hold a task's passed
head that no merged head holds, no run of the issue is open, its tree does not linger and no next change of it is
open, the engine starts the next change, and its input is each such head. -/
theorem unmerged_starts_change (f : Facts) (hu : f.unmerged ≠ []) (hr : f.openChange = false) :
    judged f false false = .change f.unmerged := by
  have hnd : (Rules.closeWaitOf f).done = false := by
    cases h : (Rules.closeWaitOf f).done
    · rfl
    · exact absurd (ruled_no_close_unmerged f h) hu
  have he : f.unmerged.isEmpty = false := by
    cases hf : f.unmerged with
    | nil => exact absurd hf hu
    | cons _ _ => rfl
  simp only [judged, hnd, closeWaitOf_unmerged, he, hr, Bool.false_eq_true, ↓reduceIte, Bool.not_false,
    Bool.and_self]

/-- The change waits for the issue's open runs, and for a tree that lingers (R22, D10). -/
theorem unmerged_waits_for_runs (f : Facts) (lingers : Bool) (hu : f.unmerged ≠ []) :
    judged f true lingers = .waits ∧ judged f false true = .waits := by
  have hnd : (Rules.closeWaitOf f).done = false := by
    cases h : (Rules.closeWaitOf f).done
    · rfl
    · exact absurd (ruled_no_close_unmerged f h) hu
  simp [judged, hnd]

/-- What the next change's notice says of each head it carries, to the owning architect, who plans it
(`next-change`, `nextChangeReason`). -/
def reasonText (u : UnmergedHead) : String :=
  s!"task {u.task} passed at {u.head}, which no merged head holds: this change carries that head as its input, so its work is not lost"

/-- The lines of the next change's notice for the heads it carries; none where no change starts. -/
def changeNotice : Judged → List String
  | .change inputs => inputs.map reasonText
  | _ => []

/-! ## `mainGate`'s close -/

/-- The close facts of `mainGate`'s end state by the loader's mapping: the issue's merge is `m`'s own pull request #12
at `hm`, the read of its checks counts and lists none (entered at second 1 of generation 2, read at second 5), and
`t`'s passed head `h1` is on no merged head (`hm` joined `t` at `h0`). -/
def mainGateFacts : Facts :=
  ⟨"o/r", ⟨12, "hm", "m12", "main", "o/r", Time.zero⟩, [], [], ⟨1, 0⟩, 2, [], [], [],
    some ⟨2, ⟨5, 0⟩, "", .decoded ⟨[], none, none, []⟩⟩, 2, [], false, [], false, 0, "", [], [⟨"t", "h1"⟩]⟩

/-- **`mainGate`'s close**: the judge's wait holds `t@h1` alone and is not done; the engine starts the next change with
`t@h1` as its input, whose notice names it. Control: the same facts with that head merged close. -/
theorem main_gate_change :
    (Rules.closeWaitOf mainGateFacts).done = false ∧ (Rules.closeWaitOf mainGateFacts).unmerged = [⟨"t", "h1"⟩] ∧
      judged mainGateFacts false false = .change [⟨"t", "h1"⟩] ∧
      changeNotice (judged mainGateFacts false false) =
        ["task t passed at h1, which no merged head holds: this change carries that head as its input, so its work is not lost"] ∧
      judged mainGateFacts true false = .waits ∧
      (Rules.closeWaitOf { mainGateFacts with unmerged := [] }).done = true ∧
      judged { mainGateFacts with unmerged := [] } false false = .close := by
  decide

/-- No door but a person's close writes done for `mainGate`'s issue. -/
theorem main_gate_no_door_closes (d : Door) (by_ : DoneBy) (h : writesDone (Doors.decide d) mainGateFacts = some by_) :
    by_ = .personsClose ∧ ∃ s, d = .status .person s :=
  no_close_over_unmerged d mainGateFacts by_ h (by decide)

/-! ## The axioms check -/

/-- info: 'Close.Unmerged.ruled_no_close_unmerged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ruled_no_close_unmerged
/-- info: 'Close.Unmerged.no_close_over_unmerged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms no_close_over_unmerged
/-- info: 'Close.Unmerged.closeWaitOf_unmerged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms closeWaitOf_unmerged
/-- info: 'Close.Unmerged.judged_never_closes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms judged_never_closes
/-- info: 'Close.Unmerged.unmerged_starts_change' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unmerged_starts_change
/-- info: 'Close.Unmerged.unmerged_waits_for_runs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unmerged_waits_for_runs
/-- info: 'Close.Unmerged.main_gate_change' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms main_gate_change
/-- info: 'Close.Unmerged.main_gate_no_door_closes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms main_gate_no_door_closes

end Close.Unmerged
