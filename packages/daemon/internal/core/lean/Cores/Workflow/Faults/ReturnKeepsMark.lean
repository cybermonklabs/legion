import Cores.Workflow.VersionRules

/-!
# ReturnKeepsMark: a carried task sent back to its own work keeps its carried mark

A return that keeps the returned task's mark as carried unmerged (`returnKeeping`: `returnInput` without its end of the
mark) leaves the task carried after its rework: once it passes again at a new head, the join of a task that needs it
skips it (`carriedUnmerged`), and no tester attests it, so its new work is neither joined nor attested.

- `ReturnRule ret`: after a return the join reads the task's next pass unless the task has no work and passed
  without naming a head. Every attesting step whose unfiltered inputs name the task still reads it.
- `return_rule`: the copy's `returnInput` meets it (`VersionRules.returned_pass_read`).
- `plant_omits`: the rework's case (`VersionRules.rework_case`): under the plant `a` stays marked, and once it passes at
  `new-head` `x`'s join reads nothing of it and takes the base, and `t` attests nothing. `refutes`: `return_rule`'s
  statement refuses the plant.
- `control`: a need of the running change, unmarked, returned and passed again: both returns leave the same state, `x`
  joining it at `new-head` and `t` attesting it.
-/

namespace Workflow.Faults.ReturnKeepsMark

open Workflow Workflow.VersionRules

/-- `returnInput` that keeps the returned task's carried mark. -/
def returnKeeping (st : Stepping) (id : String) (place : Int64) (why : FailedInput) (carried : Handoff) :
    Stepping := Id.run do
  let mut st := st
  let (ii, _) := taskIndex st.s.tasks id
  let mut input := st.s.tasks.getD ii default
  st := leftFrom st input place
  input := { input with «at» := place, state := TaskRunning, wait := "", pass := input.pass + 1 }
  st := { st with s.tasks := putTask st.s.tasks ii input }
  let owed := st.effects.length
  st := enter st input true carried "" default
  st := { st with effects := oweFailedFrom st.effects owed id why }
  for e in (st.effects.drop owed).reverse do
    if (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id then
      if e.kind == EffectAwaitAgent then st := setAgentWaitFailure st e.id why
      break
  return st

/-- A task returned to its own work and passed again at `h` is read by the join of each task that
needs it, except when it passes with no work and an empty head. The attestation rule is unchanged. -/
def ReturnRule (ret : Stepping → String → Int64 → FailedInput → Handoff → Stepping) : Prop :=
  ∀ (st : Stepping) (id : String) (place : Int64) (why : FailedInput) (carried : Handoff) (h : String),
    (taskIndex st.s.tasks id).2 = true →
    (stepAt (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) place).1.phase ≠ Accepting →
    (stepAt (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) place).1.phase ≠ Retro →
    (stepAt (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) place).1.phase ≠ Merging →
    (∀ x : Task, id ∈ x.needs →
      ¬ (noWork (taskOf (passedAgain ret st id place why carried h).tasks id).1 = true ∧ h = "") →
      id ∈ joinIds (passedAgain ret st id place why carried h).tasks x) ∧
    ∀ (X : Task) (p : Int64), id ∈ attestedInputsUnfiltered (passedAgain ret st id place why carried h) X p →
      id ∈ attestedInputs (passedAgain ret st id place why carried h) X p

/-- The copy's `returnInput` meets the rule. -/
theorem return_rule : ReturnRule returnInput := fun st id place why carried h hf ha hr hm =>
  have hb := returned_pass_read st id place why carried h hf ha hr hm
  ⟨fun x hx hw => (hb.2.2.2.2.1 x).mpr ⟨List.mem_append_left _ hx, hw⟩,
    fun X p hX => (hb.2.2.2.2.2 X p).mpr hX⟩

/-- **The plant omits the rework**: under the plant `a` stays marked after its return; once it passes at `new-head`,
`x`'s join reads nothing of it and takes the base, and `t`, whose unfiltered attested inputs name `a`, attests
nothing. -/
theorem plant_omits :
    ((returnKeeping (reworkCase aCarriedDone) "a" 1 default default).s.tasks.getD 0 default).endedUnmerged = true ∧
      joinIds (passedAgain returnKeeping (reworkCase aCarriedDone) "a" 1 default default "new-head").tasks xJoining =
        [] ∧
      joinInputs (passedAgain returnKeeping (reworkCase aCarriedDone) "a" 1 default default "new-head").tasks
        xJoining = ([], true) ∧
      attestedInputs (passedAgain returnKeeping (reworkCase aCarriedDone) "a" 1 default default "new-head")
        tTesting 1 = [] ∧
      attestedInputsUnfiltered (passedAgain returnKeeping (reworkCase aCarriedDone) "a" 1 default default "new-head")
        tTesting 1 = ["a"] := by
  refine ⟨?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- `return_rule`'s statement refuses the plant, at the rework's case. -/
theorem refutes : ¬ ReturnRule returnKeeping := by
  intro h
  have hhead : ("new-head" : String) ≠ "" := by decide
  have := (h (reworkCase aCarriedDone) "a" 1 default default "new-head" (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by decide +kernel)).1 xJoining (by decide +kernel) (fun hw => hhead hw.2)
  rw [plant_omits.2.1] at this
  exact List.not_mem_nil this

/-- `a` of the running change, passed at `h1`: unmarked. -/
def aOwn : Task := { aEnded "h1" with state := TaskPassed }

/-- **Control**: a need of the running change, unmarked, returned and passed again at `new-head`: both returns leave
the same state, where `x` joins `a` at `new-head` and `t` attests `a`. -/
theorem control :
    passedAgain returnInput (reworkCase aOwn) "a" 1 default default "new-head" =
        passedAgain returnKeeping (reworkCase aOwn) "a" 1 default default "new-head" ∧
      joinInputs (passedAgain returnInput (reworkCase aOwn) "a" 1 default default "new-head").tasks xJoining =
        ([{ key := "a", head := "new-head" }], true) ∧
      attestedInputs (passedAgain returnInput (reworkCase aOwn) "a" 1 default default "new-head") tTesting 1 =
        ["a"] := by
  refine ⟨?_, ?_, ?_⟩ <;> decide +kernel

/-- info: 'Workflow.Faults.ReturnKeepsMark.return_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms return_rule
/-- info: 'Workflow.Faults.ReturnKeepsMark.plant_omits' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms plant_omits
/-- info: 'Workflow.Faults.ReturnKeepsMark.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.ReturnKeepsMark.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.ReturnKeepsMark
