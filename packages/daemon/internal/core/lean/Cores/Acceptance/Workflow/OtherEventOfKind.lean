import Cores.Workflow.Proofs
import Cores.Workflow.SettleRules
import Cores.Workflow.SettlePasses

/-!
# Acceptance: a step that answers another event of the right kind wrongly

The copy's `step` reads an event's kind and then only the fields of that kind (`step_settle_kind`,
`step_settleStart_kind`, `step_report_eq`). Before INFRA-6532 restated them, `SettlePassesAt`, `SettleStartRunsEnd` and
`ValidReportAdvances` read a step function only at one constructor of the kind (`NewSettle t`,
`NewSettleStart t task place`, `NewReport t r`), so a step that answered another event of the same kind wrongly met
them. Each planted step below is the copy everywhere but at one state and one event of the right kind that is not the
constructor: the constructor's event with `effect := 1`. There it answers with the copy's output with one field
changed.

- `AtSettle.plant`: at a `Settle` of `SettleRules.startState`, the copy ends the implementer's run of Generation 2 and
  keeps the tester's owed task; the plant drops every owed task.
- `AtSettleStart.plant`: at the `SettleStart` of `a`'s place 2 in `SettleRules.startState`, the copy moots the tester's
  owed task as run end; the plant keeps it owed.
- `AtReport.plant`: at the tester's valid report with no verdict on `Witness.at_ 3`, which moves nothing, the copy
  leaves `MergerOwed` false; the plant sets it.

For each: `copy_same`, the control, shows the copy answers the other event exactly as the constructor; `old_holds`
shows the plant meets the current statement read only at the constructor; `refutes` shows the statement over
every event of the kind refuses it (and `refutes_rule` its doc.go reading, for the report).
-/

namespace AccWf.OtherEventOfKind

open Workflow

namespace AtSettle

open SettleRules SettleKeeps SettlePasses

/-- A `Settle` at 300 that is not `NewSettle 300`. -/
def junk : Event := { NewSettle 300 with effect := 1 }

/-- The copy, but at `junk` on `startState`, where it drops every owed task. -/
def plant (s : State) (e : Event) : State × List Effect :=
  if s = startState ∧ e = junk then ({ (step s e).1 with owed := [] }, (step s e).2) else step s e

theorem plant_at : plant startState junk = ({ (step startState junk).1 with owed := [] }, (step startState junk).2) := by
  simp only [plant, and_self, ↓reduceIte]

theorem plant_other {s : State} {e : Event} (h : ¬ (s = startState ∧ e = junk)) : plant s e = step s e := by
  simp only [plant, h, ↓reduceIte]

theorem junk_ne (t : Core.Time) : NewSettle t ≠ junk :=
  fun h => by
    have h0 : (0 : Core.EffectID) = 1 := congrArg Event.effect h
    exact absurd h0 (by decide)

/-- The control: the copy answers `junk` exactly as `NewSettle 300`. -/
theorem copy_same (s : State) : step s junk = step s (NewSettle 300) :=
  (step_settle_kind (s := s) (e := junk) rfl).trans (step_settle_at s 300).symm

/-- The plant meets the current `SettlePassesAt` read only at `NewSettle t`: there it is the copy. -/
theorem old_holds : ∀ (s : State) (t : Core.Time), (s.tasks.map (·.id)).Nodup →
<<<<<<< HEAD
    ∃ A B C D E F : Stepping,
      AttestationsRepeated { s, effects := [], «at» := t } A ∧ RunsEnded none A B ∧ HeldReleased B C ∧
        JoinedAgain C D ∧ AgentsReleased (returnLacking D) E ∧ RunsEnded none E F ∧
          plant s (NewSettle t) = (F.s, F.effects) := by
||||||| 78952305fa53
    ∃ A B C D : Stepping,
      AttestationsRepeated { s, effects := [], «at» := t } A ∧ RunsEnded none A B ∧ HeldReleased B C ∧
        JoinedAgain C D ∧ plant s (NewSettle t) = ((returnLacking D).s, (returnLacking D).effects) := by
=======
    ∃ R A B C D : Stepping,
      VerifyingReleased { s, effects := [], «at» := t } R ∧
      AttestationsRepeated R A ∧ RunsEnded none A B ∧ HeldReleased B C ∧
        JoinedAgain C D ∧ plant s (NewSettle t) = ((returnLacking D).s, (returnLacking D).effects) := by
>>>>>>> origin/main
  intro s t hN
  rw [plant_other fun h => junk_ne t h.2]
  exact settle_passes_step.at_newSettle s t hN

/-- `SettlePassesAt` refuses the plant at `junk`: on `startState`, which does not attest and holds no task at its retro,
the passes leave the tester's owed task owed, and the plant owes nothing. -/
theorem refutes : ¬ SettlePassesAt plant := by
  intro h
<<<<<<< HEAD
  obtain ⟨A, B, C, D, E, F, hA, hB, hC, hD, hE, hF, hS⟩ := h startState junk rfl (by decide)
||||||| 78952305fa53
  obtain ⟨A, B, C, D, hA, hB, hC, hD, hS⟩ := h startState junk rfl (by decide)
  have hK := hA.kept
=======
  obtain ⟨R, A, B, C, D, hR0, hA, hB, hC, hD, hS⟩ := h startState junk rfl (by decide)
  rw [show R = releaseVerifying { s := startState, effects := [], «at» := 300 } from hR0,
    releaseVerifying_of_none _ (by decide +kernel)] at hA
  have hK := hA.kept
>>>>>>> origin/main
  have hA0 : A = { s := startState, effects := [], «at» := 300 } := hA.idle (Or.inl rfl)
  subst hA0
  have hB0 : B = endOverRuns { s := startState, effects := [], «at» := 300 } none :=
    hB.trans (runsEnded_endOverRuns _ none).symm
  subst B
  have hC0 : C = releaseHeldRetro (endOverRuns { s := startState, effects := [], «at» := 300 } none) :=
    HeldReleased.unique hC (heldReleased_releaseHeldRetro _ (by decide +kernel))
  subst C
  have hD0 : D = joinCarried
      (releaseHeldRetro (endOverRuns { s := startState, effects := [], «at» := 300 } none)) := by
    have hc := joinedAgain_joinCarried
      (releaseHeldRetro (endOverRuns { s := startState, effects := [], «at» := 300 } none))
    cases hl : (releaseHeldRetro (endOverRuns { s := startState, effects := [], «at» := 300 } none)).s.lingers
    · exact (hD.2 hl).trans (hc.2 hl).symm
    · exact (hD.1 hl).trans (hc.1 hl).symm
  subst D
  have hDa :
      (joinCarried (releaseHeldRetro (endOverRuns { s := startState, effects := [], «at» := 300 } none))).s.attests =
        false := by decide +kernel
  rw [returnLacking_not_attests hDa] at hE
  have hE0 := hE.eq_of_not_attests hDa
  subst E
  have hF0 : F = endOverRuns
      (joinCarried (releaseHeldRetro (endOverRuns { s := startState, effects := [], «at» := 300 } none))) none :=
    hF.trans (runsEnded_endOverRuns _ none).symm
  subst F
  rw [plant_at] at hS
  have ho := congrArg (fun p => p.1.owed) hS
  exact absurd ho (by decide +kernel)

/-- info: 'AccWf.OtherEventOfKind.AtSettle.plant_at' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms plant_at
/-- info: 'AccWf.OtherEventOfKind.AtSettle.plant_other' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms plant_other
/-- info: 'AccWf.OtherEventOfKind.AtSettle.junk_ne' does not depend on any axioms -/
#guard_msgs in #print axioms junk_ne
/-- info: 'AccWf.OtherEventOfKind.AtSettle.copy_same' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_same
/-- info: 'AccWf.OtherEventOfKind.AtSettle.old_holds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms old_holds
/-- info: 'AccWf.OtherEventOfKind.AtSettle.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end AtSettle

namespace AtSettleStart

open SettleRules

/-- The `SettleStart` of `a`'s place 2 at 300 that is not `NewSettleStart 300 "a" 2`. -/
def junk : Event := { NewSettleStart 300 "a" 2 with effect := 1 }

/-- The copy, but at `junk` on `startState`, where it keeps every task owed as the state had it. -/
def plant (s : State) (e : Event) : State × List Effect :=
  if s = startState ∧ e = junk then ({ (step s e).1 with owed := s.owed }, (step s e).2) else step s e

theorem plant_at :
    plant startState junk = ({ (step startState junk).1 with owed := startState.owed }, (step startState junk).2) := by
  simp only [plant, and_self, ↓reduceIte]

theorem plant_other {s : State} {e : Event} (h : ¬ (s = startState ∧ e = junk)) : plant s e = step s e := by
  simp only [plant, h, ↓reduceIte]

theorem junk_ne (t : Core.Time) (task : String) (place : Int64) : NewSettleStart t task place ≠ junk :=
  fun h => by
    have h0 : (0 : Core.EffectID) = 1 := congrArg Event.effect h
    exact absurd h0 (by decide)

/-- The control: the copy answers `junk` exactly as `NewSettleStart 300 "a" 2`. -/
theorem copy_same (s : State) : step s junk = step s (NewSettleStart 300 "a" 2) :=
  (step_settleStart_kind (s := s) (e := junk) rfl).trans (step_settleStart_at s 300 "a" 2).symm

/-- The plant meets `SettleStartRunsEnd` as it stood, read at `NewSettleStart t task place`: there it is the copy. -/
theorem old_holds : ∀ (s : State) (t : Core.Time) (task : String) (place : Int64),
    ∃ B, RunsEnded (some { task, place }) { s, effects := [], «at» := t } B ∧
      plant s (NewSettleStart t task place) = (B.s, B.effects) := by
  intro s t task place
  rw [plant_other fun h => junk_ne t task place h.2]
  exact settle_start_runs_end_step.at_newSettleStart s t task place

/-- `SettleStartRunsEnd` refuses the plant at `junk`: the run end moots the tester's owed task, as its run is over, and
the plant keeps it owed. -/
theorem refutes : ¬ SettleStartRunsEnd plant := by
  intro h
  obtain ⟨B, hB, hS⟩ := h startState junk rfl
  unfold RunsEnded at hB
  subst hB
  rw [plant_at] at hS
  have ho := congrArg (fun p => p.1.owed) hS
  exact absurd ho (by decide +kernel)

/-- info: 'AccWf.OtherEventOfKind.AtSettleStart.plant_at' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms plant_at
/--
info: 'AccWf.OtherEventOfKind.AtSettleStart.plant_other' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms plant_other
/-- info: 'AccWf.OtherEventOfKind.AtSettleStart.junk_ne' does not depend on any axioms -/
#guard_msgs in #print axioms junk_ne
/-- info: 'AccWf.OtherEventOfKind.AtSettleStart.copy_same' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_same
/-- info: 'AccWf.OtherEventOfKind.AtSettleStart.old_holds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms old_holds
/-- info: 'AccWf.OtherEventOfKind.AtSettleStart.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end AtSettleStart

namespace AtReport

open Witness

/-- The tester's report with no verdict at 200 that is not `NewReport 200 (tester "")`. -/
def junk : Event := { NewReport 200 (tester "") with effect := 1 }

/-- The copy, but at `junk` on `at_ 3`, where it sets `MergerOwed`. -/
def plant (s : State) (e : Event) : State × List Effect :=
  if s = at_ 3 ∧ e = junk then ({ (step s e).1 with mergerOwed := true }, (step s e).2) else step s e

theorem plant_at :
    plant (at_ 3) junk = ({ (step (at_ 3) junk).1 with mergerOwed := true }, (step (at_ 3) junk).2) := by
  simp only [plant, and_self, ↓reduceIte]

theorem plant_other {s : State} {e : Event} (h : ¬ (s = at_ 3 ∧ e = junk)) : plant s e = step s e := by
  simp only [plant, h, ↓reduceIte]

theorem junk_ne (t : Core.Time) (r : Report) : NewReport t r ≠ junk :=
  fun h => by
    have h0 : (0 : Core.EffectID) = 1 := congrArg Event.effect h
    exact absurd h0 (by decide)

/-- The case: the tester's report is valid and moves nothing, on a plan that does not attest, with no merger owed. -/
theorem case_facts : Valid (at_ 3) (tester "") ∧ Still (at_ 3) 200 (tester "") ∧ (at_ 3).attests = false ∧
    (at_ 3).mergerOwed = false := by
  decide

/-- The control: the copy answers `junk` exactly as `NewReport 200 (tester "")`. -/
theorem copy_same (s : State) : step s junk = step s (NewReport 200 (tester "")) :=
  (step_report_eq (s := s) (e := junk) rfl).trans (step_report s 200 (tester "")).symm

/-- The plant meets `ValidReportAdvances` as it stood, read at `NewReport t r`: there it is the copy. -/
theorem old_holds : ∀ (s : State) (t : Core.Time) (r : Report), ValidReportAdvancesAt plant s t r := by
  intro s t r
  show ValidReportAdvancesOn (plant s (NewReport t r)) s t r
  rw [plant_other fun h => junk_ne t r h.2]
  exact valid_report_advances.at s t r

/-- So does its doc.go reading. -/
theorem old_holds_rule : ∀ (s : State) (t : Core.Time) (r : Report), ValidReportAdvancesRuleAt plant s t r :=
  fun s t r => (validReportAdvancesRuleAt_iff plant s t r).2 (old_holds s t r)

/-- `ValidReportAdvances` refuses the plant at `junk`, by clause 16: a valid report that moves nothing leaves rule 17's
taken state (`Stays`), whose `MergerOwed` is the input's, and the plant sets it. -/
theorem refutes : ¬ ValidReportAdvances plant := by
  intro h
  have hc : ValidReportAdvancesOn (plant (at_ 3) junk) (at_ 3) 200 (tester "") := h (at_ 3) junk rfl
  rw [plant_at] at hc
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, -, c16, -⟩ := hc
  obtain ⟨hv, hst, hatt, hm0⟩ := case_facts
  obtain ⟨-, -, -, -, -, -, L, hs⟩ := (c16 hv hst).1 hatt
  have hm : true = (at_ 3).mergerOwed := congrArg State.mergerOwed hs
  rw [hm0] at hm
  exact Bool.false_ne_true hm.symm

/-- The statement with its cases read from doc.go refuses it too. -/
theorem refutes_rule : ¬ ValidReportAdvancesRule plant := fun h => refutes ((validReportAdvancesRule_iff plant).1 h)

/-- info: 'AccWf.OtherEventOfKind.AtReport.plant_at' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms plant_at
/-- info: 'AccWf.OtherEventOfKind.AtReport.plant_other' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms plant_other
/-- info: 'AccWf.OtherEventOfKind.AtReport.junk_ne' depends on axioms: [propext] -/
#guard_msgs in #print axioms junk_ne
/-- info: 'AccWf.OtherEventOfKind.AtReport.case_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_facts
/-- info: 'AccWf.OtherEventOfKind.AtReport.copy_same' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_same
/-- info: 'AccWf.OtherEventOfKind.AtReport.old_holds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms old_holds
/-- info: 'AccWf.OtherEventOfKind.AtReport.old_holds_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms old_holds_rule
/-- info: 'AccWf.OtherEventOfKind.AtReport.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'AccWf.OtherEventOfKind.AtReport.refutes_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_rule

end AtReport

end AccWf.OtherEventOfKind
