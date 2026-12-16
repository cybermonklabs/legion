import Cores.Workflow.C5
import Cores.Workflow.SettleDetermined

/-!
# Acceptance at af57033c8b83: a `Settle` that withdraws owed work beside a forged join or owe

A fresh reader planted two step functions that are the copy everywhere but at one (state, `Settle`) input, where they
emit the copy's effects, then a moot of owed work the copy keeps beside a forged cause:

- `joinsRunning`: on `joinState` task `b` runs its auditor step and is owed that run; its join is current, so the
  copy's settle pass does not rejoin it and the `Settle` changes nothing. The plant moots `b`'s run beside a join of
  `b`. C5's join cause holds (`C5Frames.JoinedByEvent` reads the event and the task's line, not the pass's guards).
- `owesRetro`: on `retroState` task `z` runs its retro step, not held for its children, and is owed its retro run.
  The copy releases only tasks held for their children, so the `Settle` changes nothing. The plant moots `z`'s run
  beside an owe of it again. C5's owe cause holds (`C5Frames.ReleaseEntry` names every task's retro place).

Both met all twenty-one statements of `AccWf.Transport.AllC5` at af57033c8b83. The settle statement `SettlePassesAt`
(`SettlePasses.lean`) refuses both: at every input with distinct task ids, its four passes fix a step function's answer
to the `Settle` `NewSettle t`, the event it reads, as the copy's (`settle_fixed`): the attestation pass by `settled_determines`, the run end and the joins
by their equations, and the release pass by `heldReleased_unique`, whose `ReleaseOne` states each release whole: a
task not held at its retro left, a hold that still holds it told (`HoldTold`), or its place entered (`entry_unique`).
`refutes_join_running` and `refutes_owe_retro` are the refutations; `joinsRunning_withdraws` and `owesRetro_withdraws`
are their controls: the copy keeps the work the plant withdraws, and C5's cause holds, so the settle statement is what
tells each plant from the copy. `refutes_owe_retro_held` is the same owe on `heldState`, where a task is held at its
retro and released, so the release pass's entry case is the one the refutation reads.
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

theorem stepping_ext {Y Z : Stepping} (h1 : Y.s = Z.s) (h2 : Y.effects = Z.effects) (h3 : Y.«at» = Z.«at») : Y = Z := by
  cases Y; cases Z
  simp only at h1 h2 h3
  subst h1 h2 h3
  rfl

/-- A release states its output whole: two outputs of one task's release are one. -/
theorem releaseOne_unique {k : Nat} {X Y1 Y2 : Stepping} (h1 : ReleaseOne k X Y1) (h2 : ReleaseOne k X Y2) :
    Y1 = Y2 := by
  by_cases hh : HeldAtRetro (X.s.tasks.getD k default)
  · cases hr : (retroHoldOf X.s (X.s.tasks.getD k default)).2
    · obtain ⟨ha1, -, he1⟩ := h1.2.2 hh hr
      obtain ⟨ha2, -, he2⟩ := h2.2.2 hh hr
      obtain ⟨hs, he⟩ := entry_unique he1 he2
      exact stepping_ext hs he (ha1.trans ha2.symm)
    · obtain ⟨ha1, hs1, he1⟩ := h1.2.1 hh hr
      obtain ⟨ha2, hs2, he2⟩ := h2.2.1 hh hr
      exact stepping_ext (hs1.trans hs2.symm) (he1.trans he2.symm) (ha1.trans ha2.symm)
  · exact (h1.1 hh).trans (h2.1 hh).symm

/-- The release pass fixes its output: two outputs of one stepping are one. -/
theorem heldReleased_unique {B C1 C2 : Stepping} (h1 : HeldReleased B C1) (h2 : HeldReleased B C2) : C1 = C2 := by
  by_cases hs : B.s.outOfWorkflow = true ∨ B.s.lingers = true ∨ B.s.treeWaits = true
  · exact (h1.2.1 hs).trans (h2.2.1 hs).symm
  · simp only [not_or, Bool.not_eq_true] at hs
    obtain ⟨X, hx0, hxn, hX⟩ := h1.2.2 hs.1 hs.2.1 hs.2.2
    obtain ⟨Z, hz0, hzn, hZ⟩ := h2.2.2 hs.1 hs.2.1 hs.2.2
    have key : ∀ k, k ≤ B.s.tasks.length → X k = Z k := by
      intro k
      induction k with
      | zero => intro _; rw [hx0, hz0]
      | succ k ih =>
        intro hk
        have hk' := ih (by omega)
        have hz := hZ k (by omega)
        rw [← hk'] at hz
        exact releaseOne_unique (hX k (by omega)) hz
    rw [← hxn, ← hzn]
    exact key _ (Nat.le_refl _)

/-- Where the input's task ids are distinct, the settle statement fixes a step function's answer to the `Settle`
`NewSettle t`: it is the copy's. -/
theorem settle_fixed {f : StepFn} (hf : SettlePassesAt f) (s : State) (t : Core.Time)
    (hN : (s.tasks.map (·.id)).Nodup) : f s (NewSettle t) = step s (NewSettle t) := by
  obtain ⟨A, B, C, D, hA, hB, hC, hD, hfo⟩ := hf s t hN
  obtain ⟨A', B', C', D', hA', hB', hC', hD', hso⟩ := settle_passes_step s t hN
  have hAA : A' = A := settled_determines hA' hA
  subst hAA
  have hB1 : B = _ := hB
  have hB2 : B' = _ := hB'
  have hBB : B' = B := hB2.trans hB1.symm
  subst hBB
  have hCC : C' = C := heldReleased_unique hC' hC
  subst hCC
  have hDD : D' = D := by
    cases hl : C'.s.lingers
    · exact (hD'.2 hl).trans (hD.2 hl).symm
    · exact (hD'.1 hl).trans (hD.1 hl).symm
  subst hDD
  rw [hfo, hso]

/-! ## A join of a task whose join is current -/

def joinState : State := { cancelling with attests := true }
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
  · exact ⟨Or.inr rfl, rfl, rfl, joinState.tasks.getD 0 default, by decide +kernel, rfl, by decide +kernel,
      by decide +kernel⟩

theorem refutes_join_running : ¬ SettlePassesAt joinsRunning := by
  intro h
  have hfix : joinsRunning joinState settleE = step joinState settleE :=
    settle_fixed h joinState 300 (by decide +kernel)
  have he := congrArg Prod.snd hfix
  rw [joinsRunning_withdraws.2.2.2.1, joinsRunning_withdraws.1] at he
  exact List.cons_ne_nil _ _ he

/-! ## An owe at the retro place of a task not held for its children -/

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

/-- The control: the copy's `Settle` changes nothing; `owesRetro` withdraws `z`'s retro run beside an owe of it, and
C5's owe cause holds (the release names `z`'s retro place), so only the settle statement tells it from the copy. -/
theorem owesRetro_withdraws :
    step retroState settleE = (retroState, []) ∧ zRetroOwed ∈ retroState.owed ∧
    zRetroOwed ∉ (owesRetro retroState settleE).1.owed ∧
    (owesRetro retroState settleE).2 = [zRetroMoot, zRetroOwe, zRetroOpen] ∧
    C5Frames.ReleaseEntry retroState "z" 1 := by
  refine ⟨by decide +kernel, by decide +kernel, ?_, ?_, ?_⟩
  · unfold owesRetro; rw [planted]; decide +kernel
  · unfold owesRetro; rw [planted]; decide +kernel
  · unfold C5Frames.ReleaseEntry; decide +kernel

theorem refutes_owe_retro : ¬ SettlePassesAt owesRetro := by
  intro h
  have hfix : owesRetro retroState settleE = step retroState settleE :=
    settle_fixed h retroState 300 (by decide +kernel)
  have he := congrArg Prod.snd hfix
  rw [owesRetro_withdraws.2.2.2.1, owesRetro_withdraws.1] at he
  exact List.cons_ne_nil _ _ he

/-! ## The same owe where a task is held at its retro and released

`heldState`: task `h` is held for its children at its retro (place 1), and no hold on the acceptance still holds it,
so the copy's `Settle` releases it: it runs again and its retro is entered (`ReleaseOne`'s entry case). Task `z` runs
its retro step, not held, and is owed its retro run, which the copy keeps. `owesRetroHeld` moots that run beside an owe
of it again. -/

def hHeldTask : Task := { zRetroTask with id := "h", state := TaskHeldForChildren }
def heldState : State := { at_ 1 with tasks := [hHeldTask, zRetroTask], owed := [zRetroOwed], lastEffect := 9 }

def owesRetroHeld : StepFn :=
  plant heldState settleE
    ((step heldState settleE).1.owed.filter (· != zRetroOwed) ++
      [{ effect := 101, claim := "r", task := "z", place := 1, role := "retro", entry := 2 }])
    [zRetroMoot, zRetroOwe, zRetroOpen]

/-- The control: `h` is held at its retro and released (no hold still holds it), so the copy's `Settle` emits the
release's effects; it keeps `z`'s retro run owed; `owesRetroHeld` withdraws it beside an owe of it, and C5's owe cause
holds, so only the settle statement tells it from the copy. -/
theorem owesRetroHeld_withdraws :
    HeldAtRetro (heldState.tasks.getD 0 default) ∧
    (retroHoldOf heldState (heldState.tasks.getD 0 default)).2 = false ∧
    (step heldState settleE).2 ≠ [] ∧
    zRetroOwed ∈ (step heldState settleE).1.owed ∧
    zRetroOwed ∉ (owesRetroHeld heldState settleE).1.owed ∧
    (owesRetroHeld heldState settleE).2 = (step heldState settleE).2 ++ [zRetroMoot, zRetroOwe, zRetroOpen] ∧
    C5Frames.ReleaseEntry heldState "z" 1 := by
  refine ⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, ?_, ?_, ?_⟩
  · unfold owesRetroHeld; rw [planted]; decide +kernel
  · unfold owesRetroHeld; rw [planted]
  · unfold C5Frames.ReleaseEntry; decide +kernel

theorem refutes_owe_retro_held : ¬ SettlePassesAt owesRetroHeld := by
  intro h
  have hfix : owesRetroHeld heldState settleE = step heldState settleE :=
    settle_fixed h heldState 300 (by decide +kernel)
  have he := congrArg (fun x => x.2.length) hfix
  simp only [owesRetroHeld_withdraws.2.2.2.2.2.1, List.length_append, List.length_cons, List.length_nil] at he
  omega

/-- info: 'AccWf.SettleForgedCauses.planted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms planted
/-- info: 'AccWf.SettleForgedCauses.stepping_ext' does not depend on any axioms -/
#guard_msgs in #print axioms stepping_ext
/-- info: 'AccWf.SettleForgedCauses.releaseOne_unique' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms releaseOne_unique
/-- info: 'AccWf.SettleForgedCauses.heldReleased_unique' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms heldReleased_unique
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
/--
info: 'AccWf.SettleForgedCauses.owesRetroHeld_withdraws' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms owesRetroHeld_withdraws
/--
info: 'AccWf.SettleForgedCauses.refutes_owe_retro_held' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_owe_retro_held

end AccWf.SettleForgedCauses
