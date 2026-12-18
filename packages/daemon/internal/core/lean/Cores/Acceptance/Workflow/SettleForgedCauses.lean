import Cores.Workflow.C5
import Cores.Workflow.SettleDetermined

/-!
# Acceptance at af57033c8b83: a `Settle` that withdraws owed work beside a forged join or owe

A fresh reader planted two step functions that are the copy everywhere but at one (state, `Settle`) input, where they
emit the copy's effects, then a moot of owed work the copy keeps beside a forged cause:

- `joinsRunning`: on `joinState` task `b` runs its auditor step and is owed that run; its join is current, so the
  copy's settle pass does not rejoin it and the `Settle` changes nothing. The plant moots `b`'s run beside a join of
  `b`. C5's join cause holds (`C5Frames.JoinedByEvent` reads the event and the task's line, not the pass's guards).
- `owesRetro`: on `retroState` task `z` runs its retro step and is owed its retro run; the `Settle` changes nothing.
  The plant moots `z`'s run beside an owe of it again. At af57033c8b83 C5's owe cause held (the release pass's entry
  named every task's retro place).

Both met all twenty-one statements of `AccWf.Transport.AllC5` at af57033c8b83. The settle statement `SettlePassesAt`
(`SettlePasses.lean`) refuses both: at every input with distinct task ids and every event of kind `Settle`, whatever
its other fields, its passes fix a step function's answer as the copy's (`settle_fixed`): the attestation pass by
`settled_determines`, the run end and the joins by their equations. `refutes_join_running` and `refutes_owe_retro` are
the refutations; `joinsRunning_withdraws` and `owesRetro_withdraws` are their controls: the copy keeps the work the
plant withdraws. `refutes_join_running_junk` and `refutes_owe_retro_junk` are the two plants at
`settleJunk = { NewSettle 300 with effect := 1 }`, a reader's event of kind `Settle` that the statement's earlier form,
read at `NewSettle t` alone, did not reach.

LEGION's decision of 2026-12-17 22:45Z removed the release of a task held for its children at its retro, and with it
the release pass, its uniqueness (`releaseOne_unique`, `heldReleased_unique`), the owe cause it gave C5
(`C5Frames.ReleaseEntry`), and the third plant, `owesRetroHeld`, on a state whose held task the release entered.
-/

namespace AccWf.SettleForgedCauses

open Workflow C5Witness SettlePasses SettleDetermined SettleAttest

abbrev StepFn := State → Event → State × List Effect

/-- The copy, but at `(S, E)` it emits the copy's effects, then `extra`, and leaves `X` owed. -/
def plant (S : State) (E : Event) (X : List Owed) (extra : List Effect) : StepFn :=
  fun s e => if s = S ∧ e = E then ({ (step s e).1 with owed := X }, (step s e).2 ++ extra) else step s e

theorem planted (S : State) (E : Event) (X : List Owed) (extra : List Effect) :
    plant S E X extra S E = ({ (step S E).1 with owed := X }, (step S E).2 ++ extra) := by
  simp only [plant, and_self, ↓reduceIte]

/-- Where the input's task ids are distinct, the settle statement fixes a step function's answer to every event of
kind `Settle`, whatever its other fields: it is the copy's. -/
theorem settle_fixed {f : StepFn} (hf : SettlePassesAt f) (s : State) (e : Event) (he : e.kind = EventSettle)
    (hN : (s.tasks.map (·.id)).Nodup) : f s e = step s e := by
  obtain ⟨A, B, C, hA, hB, hC, hfo⟩ := hf s e he hN
  obtain ⟨A', B', C', hA', hB', hC', hso⟩ := settle_passes_step s e he hN
  have hAA : A' = A := (hA'.is_the_copy hN).trans (hA.is_the_copy hN).symm
  subst hAA
  have hB1 : B = _ := hB
  have hB2 : B' = _ := hB'
  have hBB : B' = B := hB2.trans hB1.symm
  subst hBB
  have hCC : C' = C := hC'.trans hC.symm
  subst hCC
  rw [hfo, hso]

/-! ## A join of a task whose join is current -/

/-- Task `b`, at an auditor's step on a line with no implementing step, reading no task, owed its run (entry 1), its
own pull request at head `h9`, and that run open. -/
def joinBase : State :=
  { owing auditing (owedAt 1 "auditor" "x" "b") with
    tasks := auditing.tasks.map fun t => { t with pullHead := "h9", line := t.line.take 1 }
    openRuns := [{ generation := 3, task := "b", place := 1, role := "auditor", claim := "x", entry := 1,
                   retroOpen := false }] }

def joinState : State := { joinBase with attests := true }
def settleE : Event := NewSettle 300
def bOwed : Owed := owedAt 1 "auditor" "x" "b"
def bMoot : Effect := { mootOf joinState.issue Core.EntrySuperseded bOwed with id := 100 }
def bJoin : Effect := { (default : Effect) with id := 101, kind := EffectJoin, join := { (default : Join) with task := "b" } }

def joinsRunning : StepFn :=
  plant joinState settleE ((step joinState settleE).1.owed.filter (· != bOwed)) [bMoot, bJoin]

/-- The control: the copy's `Settle` changes nothing; `joinsRunning` withdraws `b`'s run beside a join of `b`, and C5's
join cause holds, so only the settle statement tells it from the copy. -/
theorem joinsRunning_withdraws :
    step joinState settleE = (joinState, []) ∧ bOwed ∈ joinState.owed ∧
    bOwed ∉ (joinsRunning joinState settleE).1.owed ∧ (joinsRunning joinState settleE).2 = [bMoot, bJoin] ∧
    C5Frames.JoinedByEvent joinState settleE "b" := by
  refine ⟨by decide +kernel, by decide +kernel, ?_, ?_, ?_⟩
  · unfold joinsRunning; rw [planted]; decide +kernel
  · unfold joinsRunning; rw [planted]; decide +kernel
  · exact ⟨Or.inr rfl, rfl, joinState.tasks.getD 0 default, by decide +kernel, rfl, by decide +kernel,
      by decide +kernel⟩

theorem refutes_join_running : ¬ SettlePassesAt joinsRunning := by
  intro h
  have hfix : joinsRunning joinState settleE = step joinState settleE :=
    settle_fixed h joinState settleE rfl (by decide +kernel)
  have he := congrArg Prod.snd hfix
  rw [joinsRunning_withdraws.2.2.2.1, joinsRunning_withdraws.1] at he
  exact List.cons_ne_nil _ _ he

/-! ## An owe at the retro place of a running task -/

def retroStep : LineStep := { (default : LineStep) with phase := Retro, role := "retro", claim := "r" }
def zRetroTask : Task := { (default : Task) with id := "z", «at» := 1, state := TaskRunning, line := [retroStep] }
def zRetroOwed : Owed := { effect := 9, claim := "r", task := "z", place := 1, role := "retro", entry := 1 }
def retroState : State := { at_ 1 with tasks := [zRetroTask], owed := [zRetroOwed], lastEffect := 9 }

def zRetroMoot : Effect := { mootOf retroState.issue Core.EntrySuperseded zRetroOwed with id := 100 }
def zRetroOwe : Effect := { (default : Effect) with
  id := 101, kind := EffectOweTask,
  owe := { (default : Owe) with claim := "r", task := "z", place := 1, role := "retro", entry := 2 } }
def zRetroOpen : Effect :=
  { (default : Effect) with id := 102, kind := EffectOpen, «open» := (expects retroState zRetroOwe).getD default }

def owesRetro : StepFn :=
  plant retroState settleE
    ((step retroState settleE).1.owed.filter (· != zRetroOwed) ++
      [{ effect := 101, claim := "r", task := "z", place := 1, role := "retro", entry := 2 }])
    [zRetroMoot, zRetroOwe, zRetroOpen]

/-- The control: the copy's `Settle` changes nothing; `owesRetro` withdraws `z`'s retro run beside an owe of it. The
control no longer names the release pass's owe cause, `C5Frames.ReleaseEntry`, which LEGION's decision of 2026-12-17
22:45Z removed with the release. -/
theorem owesRetro_withdraws :
    step retroState settleE = (retroState, []) ∧ zRetroOwed ∈ retroState.owed ∧
    zRetroOwed ∉ (owesRetro retroState settleE).1.owed ∧
    (owesRetro retroState settleE).2 = [zRetroMoot, zRetroOwe, zRetroOpen] := by
  refine ⟨by decide +kernel, by decide +kernel, ?_, ?_⟩
  · unfold owesRetro; rw [planted]; decide +kernel
  · unfold owesRetro; rw [planted]; decide +kernel

theorem refutes_owe_retro : ¬ SettlePassesAt owesRetro := by
  intro h
  have hfix : owesRetro retroState settleE = step retroState settleE :=
    settle_fixed h retroState settleE rfl (by decide +kernel)
  have he := congrArg Prod.snd hfix
  rw [owesRetro_withdraws.2.2.2, owesRetro_withdraws.1] at he
  exact List.cons_ne_nil _ _ he

/-! ## The same two plants at an event of kind `Settle` the copy answers alike

A reader moved the plants to `settleJunk`, an event of kind `Settle` with a field set that `NewSettle` leaves
at its default. The copy answers it as it answers `NewSettle 300` (`SettlePasses.step_settle_kind`: it reads the kind
and the time, no other field), and the statement, now over every event of its kind, refuses the plants there too. The
earlier form, read at `NewSettle t` alone, did not: each plant is the copy at every `NewSettle t` (`junk_at_newSettle`),
so it met that form. -/

def settleJunk : Event := { NewSettle 300 with effect := 1 }

theorem settleJunk_facts : settleJunk.kind = EventSettle ∧ settleJunk ≠ NewSettle 300 ∧
    ∀ s : State, step s settleJunk = step s (NewSettle 300) := by
  refine ⟨rfl, by decide, fun s => ?_⟩
  rw [step_settle_kind (s := s) (e := settleJunk) rfl, step_settle_at]
  rfl

def joinsRunningJunk : StepFn :=
  plant joinState settleJunk ((step joinState settleJunk).1.owed.filter (· != bOwed)) [bMoot, bJoin]

def owesRetroJunk : StepFn :=
  plant retroState settleJunk
    ((step retroState settleJunk).1.owed.filter (· != zRetroOwed) ++
      [{ effect := 101, claim := "r", task := "z", place := 1, role := "retro", entry := 2 }])
    [zRetroMoot, zRetroOwe, zRetroOpen]

/-- The controls at `settleJunk`: the copy answers it as it answers `NewSettle 300`, keeping the owed run, and each
plant withdraws that run. -/
theorem junk_withdraws :
    step joinState settleJunk = (joinState, []) ∧ bOwed ∈ (step joinState settleJunk).1.owed ∧
    bOwed ∉ (joinsRunningJunk joinState settleJunk).1.owed ∧
    (joinsRunningJunk joinState settleJunk).2 = [bMoot, bJoin] ∧
    step retroState settleJunk = (retroState, []) ∧ zRetroOwed ∈ (step retroState settleJunk).1.owed ∧
    zRetroOwed ∉ (owesRetroJunk retroState settleJunk).1.owed ∧
    (owesRetroJunk retroState settleJunk).2 = [zRetroMoot, zRetroOwe, zRetroOpen] := by
  have hj := settleJunk_facts.2.2
  refine ⟨by rw [hj]; exact joinsRunning_withdraws.1, by rw [hj]; decide +kernel, ?_, ?_,
    by rw [hj]; exact owesRetro_withdraws.1, by rw [hj]; decide +kernel, ?_, ?_⟩
  · unfold joinsRunningJunk; rw [planted, hj]; decide +kernel
  · unfold joinsRunningJunk; rw [planted]; decide +kernel
  · unfold owesRetroJunk; rw [planted, hj]; decide +kernel
  · unfold owesRetroJunk; rw [planted]; decide +kernel

theorem refutes_join_running_junk : ¬ SettlePassesAt joinsRunningJunk := by
  intro h
  have hfix : joinsRunningJunk joinState settleJunk = step joinState settleJunk :=
    settle_fixed h joinState settleJunk rfl (by decide +kernel)
  have he := congrArg Prod.snd hfix
  rw [junk_withdraws.2.2.2.1, junk_withdraws.1] at he
  exact List.cons_ne_nil _ _ he

theorem refutes_owe_retro_junk : ¬ SettlePassesAt owesRetroJunk := by
  intro h
  have hfix : owesRetroJunk retroState settleJunk = step retroState settleJunk :=
    settle_fixed h retroState settleJunk rfl (by decide +kernel)
  have he := congrArg Prod.snd hfix
  rw [junk_withdraws.2.2.2.2.2.2.2, junk_withdraws.2.2.2.2.1] at he
  exact List.cons_ne_nil _ _ he

/-- Each plant is the copy at every `NewSettle t`: the earlier form of the settle statement, read there alone, met
them, and only the every-event form refuses them. -/
theorem junk_at_newSettle (s : State) (t : Core.Time) :
    joinsRunningJunk s (NewSettle t) = step s (NewSettle t) ∧
    owesRetroJunk s (NewSettle t) = step s (NewSettle t) := by
  have hne : ∀ S : State, ¬ (s = S ∧ NewSettle t = settleJunk) := by
    intro S h
    have h1 : (NewSettle t).effect = settleJunk.effect := congrArg Event.effect h.2
    simp only [NewSettle, settleJunk] at h1
    exact absurd h1 (by decide)
  exact ⟨by simp only [joinsRunningJunk, plant, hne, ↓reduceIte],
    by simp only [owesRetroJunk, plant, hne, ↓reduceIte]⟩

/-- info: 'AccWf.SettleForgedCauses.planted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms planted
/-- info: 'AccWf.SettleForgedCauses.settle_fixed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_fixed
/--
info: 'AccWf.SettleForgedCauses.joinsRunning_withdraws' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms joinsRunning_withdraws
/--
info: 'AccWf.SettleForgedCauses.refutes_join_running' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_join_running
/-- info: 'AccWf.SettleForgedCauses.owesRetro_withdraws' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms owesRetro_withdraws
/-- info: 'AccWf.SettleForgedCauses.refutes_owe_retro' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_owe_retro
/-- info: 'AccWf.SettleForgedCauses.settleJunk_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleJunk_facts
/-- info: 'AccWf.SettleForgedCauses.junk_withdraws' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms junk_withdraws
/--
info: 'AccWf.SettleForgedCauses.refutes_join_running_junk' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_join_running_junk
/--
info: 'AccWf.SettleForgedCauses.refutes_owe_retro_junk' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_owe_retro_junk

end AccWf.SettleForgedCauses
