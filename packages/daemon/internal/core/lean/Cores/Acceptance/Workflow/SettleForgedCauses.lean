import Cores.Workflow.C5
import Cores.Workflow.SettleDetermined

/-!
# Acceptance at af57033c8b83: a `Settle` that withdraws owed work beside a forged join or owe

Each planted step function agrees with the copy except at one (state, `Settle`) input. There it emits
the copy's effects, then withdraws a run the copy keeps owed and adds a forged join or owe:

- `joinsRunning`: on `joinState` task `b` runs its auditor step and is owed that run; its join is current, so the
  copy's settle pass does not rejoin it and the `Settle` changes nothing. The plant moots `b`'s run beside a join of
  `b`. C5's join cause holds (`C5Frames.JoinedByEvent` reads the event and the task's line, not the pass's guards).
- `owesRetro`: on `retroState`, `z` runs its retro and is owed that run. The copy changes nothing; the
  plant withdraws `z`'s run beside an owe of it again.
- `owesRetroHeld`: `z` is owed the same run, but another task awaits its children at its retro and the
  copy emits real run-end and carried-join effects. The plant appends the same forgery to those effects.

`settle_fixed` proves that `SettlePassesAt` fixes the copy's answer for any event of kind `Settle` on a
state whose task ids are distinct. It uses the equations of the release of verifying waits, run end,
carried joins and return pass, and `AttestationsRepeated.is_the_copy` for the combined rounds. The
controls also plant each forgery at `settleJunk = { NewSettle 300 with effect := 1 }`: the earlier
statement at `NewSettle t` alone could not see that different event of the same kind.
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
  obtain ⟨R, A, B, D, hR0, hA, hB, hD, hfo⟩ := hf s e he hN
  obtain ⟨R', A', B', D', hR0', hA', hB', hD', hso⟩ := settle_passes_step s e he hN
  rw [show R = releaseVerifying { s, effects := [], «at» := e.«at» } from hR0] at hA
  rw [show R' = releaseVerifying { s, effects := [], «at» := e.«at» } from hR0'] at hA'
  have hNR : ((releaseVerifying { s, effects := [], «at» := e.«at» }).s.tasks.map (·.id)).Nodup := by
    rw [releaseVerifying_ids]
    exact hN
  have hAA : A' = A := (hA'.is_the_copy hNR).trans (hA.is_the_copy hNR).symm
  subst A'
  have hB1 : B = _ := hB
  have hB2 : B' = _ := hB'
  have hBB : B' = B := hB2.trans hB1.symm
  subst B'
  have hDD : D' = D := by
    cases hl : B.s.lingers
    · exact (hD'.2 hl).trans (hD.2 hl).symm
    · exact (hD'.1 hl).trans (hD.1 hl).symm
  subst D'
  exact hfo.trans hso.symm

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
  · exact ⟨Or.inr (Or.inl rfl), rfl, rfl, joinState.tasks.getD 0 default, by decide +kernel, rfl, by decide +kernel,
      by decide +kernel⟩

theorem refutes_join_running : ¬ SettlePassesAt joinsRunning := by
  intro h
  have hfix : joinsRunning joinState settleE = step joinState settleE :=
    settle_fixed h joinState settleE rfl (by decide +kernel)
  have he := congrArg Prod.snd hfix
  rw [joinsRunning_withdraws.2.2.2.1, joinsRunning_withdraws.1] at he
  exact List.cons_ne_nil _ _ he

/-! ## An owe forged at a running retro -/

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

/-- The copy changes nothing. The plant withdraws `z`'s owed retro run and emits a new owe and open. -/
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

/-! ## The same forged owe after genuine settle effects

`a` awaits its children at its retro, and the copy leaves that wait in place. The copy ends `a`'s old
run and restarts `c`'s carried join, but leaves `z`'s running retro owed. -/

def heldState : State :=
  { settleState with tasks := settleState.tasks ++ [zRetroTask], owed := [zRetroOwed], lastEffect := 9 }

def owesRetroHeld : StepFn :=
  plant heldState settleE
    ((step heldState settleE).1.owed.filter (· != zRetroOwed) ++
      [{ effect := 101, claim := "r", task := "z", place := 1, role := "retro", entry := 2 }])
    [zRetroMoot, zRetroOwe, zRetroOpen]

/-- The copy keeps both `a`'s saved start and `z`'s owed run while emitting a run end and a carried
join. The plant appends a forged withdrawal and owe of `z`. -/
theorem owesRetroHeld_withdraws :
    ((step heldState settleE).1.tasks.getD 0 default).state = TaskAwaitingChildren ∧
    (step heldState settleE).1.childrenWait = heldState.childrenWait ∧
    (step heldState settleE).2.map (·.kind) = [EffectEndStep, EffectJoin] ∧
    zRetroOwed ∈ (step heldState settleE).1.owed ∧
    zRetroOwed ∉ (owesRetroHeld heldState settleE).1.owed ∧
    (owesRetroHeld heldState settleE).2 = (step heldState settleE).2 ++ [zRetroMoot, zRetroOwe, zRetroOpen] := by
  refine ⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, ?_, ?_⟩
  · unfold owesRetroHeld; rw [planted]; decide +kernel
  · unfold owesRetroHeld; rw [planted]

theorem refutes_owe_retro_held : ¬ SettlePassesAt owesRetroHeld := by
  intro h
  have hfix : owesRetroHeld heldState settleE = step heldState settleE :=
    settle_fixed h heldState settleE rfl (by decide +kernel)
  have he := congrArg (fun x => x.2.length) hfix
  simp only [owesRetroHeld_withdraws.2.2.2.2.2, List.length_append, List.length_cons, List.length_nil] at he
  omega

/-! ## The same three plants at an event of kind `Settle` the copy answers alike

A reader moved the three plants to `settleJunk`, an event of kind `Settle` with a field set that `NewSettle` leaves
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

def owesRetroHeldJunk : StepFn :=
  plant heldState settleJunk
    ((step heldState settleJunk).1.owed.filter (· != zRetroOwed) ++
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
    (owesRetroJunk retroState settleJunk).2 = [zRetroMoot, zRetroOwe, zRetroOpen] ∧
    zRetroOwed ∈ (step heldState settleJunk).1.owed ∧
    zRetroOwed ∉ (owesRetroHeldJunk heldState settleJunk).1.owed ∧
    (owesRetroHeldJunk heldState settleJunk).2 =
      (step heldState settleJunk).2 ++ [zRetroMoot, zRetroOwe, zRetroOpen] := by
  have hj := settleJunk_facts.2.2
  refine ⟨by rw [hj]; exact joinsRunning_withdraws.1, by rw [hj]; decide +kernel, ?_, ?_,
    by rw [hj]; exact owesRetro_withdraws.1, by rw [hj]; decide +kernel, ?_, ?_,
    by rw [hj]; exact owesRetroHeld_withdraws.2.2.2.1, ?_, ?_⟩
  · unfold joinsRunningJunk; rw [planted, hj]; decide +kernel
  · unfold joinsRunningJunk; rw [planted]; decide +kernel
  · unfold owesRetroJunk; rw [planted, hj]; decide +kernel
  · unfold owesRetroJunk; rw [planted]; decide +kernel
  · unfold owesRetroHeldJunk; rw [planted, hj]; decide +kernel
  · unfold owesRetroHeldJunk; rw [planted]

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
  rw [junk_withdraws.2.2.2.2.2.2.2.1, junk_withdraws.2.2.2.2.1] at he
  exact List.cons_ne_nil _ _ he

theorem refutes_owe_retro_held_junk : ¬ SettlePassesAt owesRetroHeldJunk := by
  intro h
  have hfix : owesRetroHeldJunk heldState settleJunk = step heldState settleJunk :=
    settle_fixed h heldState settleJunk rfl (by decide +kernel)
  have he := congrArg (fun x => x.2.length) hfix
  simp only [junk_withdraws.2.2.2.2.2.2.2.2.2.2, List.length_append, List.length_cons, List.length_nil] at he
  omega

/-- Each plant is the copy at every `NewSettle t`: the earlier form of the settle statement, read there alone, met
them, and only the every-event form refuses them. -/
theorem junk_at_newSettle (s : State) (t : Core.Time) :
    joinsRunningJunk s (NewSettle t) = step s (NewSettle t) ∧
    owesRetroJunk s (NewSettle t) = step s (NewSettle t) ∧
    owesRetroHeldJunk s (NewSettle t) = step s (NewSettle t) := by
  have hne : ∀ S : State, ¬ (s = S ∧ NewSettle t = settleJunk) := by
    intro S h
    have h1 : (NewSettle t).effect = settleJunk.effect := congrArg Event.effect h.2
    simp only [NewSettle, settleJunk] at h1
    exact absurd h1 (by decide)
  exact ⟨by simp only [joinsRunningJunk, plant, hne, ↓reduceIte],
    by simp only [owesRetroJunk, plant, hne, ↓reduceIte],
    by simp only [owesRetroHeldJunk, plant, hne, ↓reduceIte]⟩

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
/--
info: 'AccWf.SettleForgedCauses.owesRetroHeld_withdraws' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms owesRetroHeld_withdraws
/--
info: 'AccWf.SettleForgedCauses.refutes_owe_retro_held' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_owe_retro_held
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
/--
info: 'AccWf.SettleForgedCauses.refutes_owe_retro_held_junk' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_owe_retro_held_junk

end AccWf.SettleForgedCauses
