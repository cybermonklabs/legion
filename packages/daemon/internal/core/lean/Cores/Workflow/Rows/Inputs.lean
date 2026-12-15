import Cores.Workflow.Rows.Effects

/-!
# What a return of an input writes

`returnInput` (`Step.lean`) sends one input back to its last implementing place; `returnInputs` does
so for each input of a list that may go back. `returnInput_spec` says what one return leaves: the
input stands at the place, its count of returns raised and its rounds counted where asked, no other
task changed, no defect recorded, and the input's start owed or held. `returnInputs_spec` lifts that
over the list, for a state whose task ids are distinct.
-/

namespace Workflow.Rows

open Workflow

set_option linter.unusedSimpArgs false

/-- A step of the type implementation is a step place: never the acceptance, the retro or the merge.
The adapter sets `Implements` only on a step place (`corerun/workflowcore/line.go`, `lineSteps`). -/
def ImplementsAtSteps (u : Task) : Prop :=
  ∀ step ∈ u.line, step.implements = true →
    step.phase ≠ Accepting ∧ step.phase ≠ Retro ∧ step.phase ≠ Merging

/-- A loop that appends one effect of each element keeps a property every appended effect has. -/
theorem forIn_appends {α : Type} (l : List α) (init : List Effect) (g : α → Effect) (P : Effect → Prop)
    (h0 : ∀ e ∈ init, P e) (hg : ∀ a, P (g a)) :
    ∀ e ∈ Id.run (forIn (m := Id) l init (fun a r => pure (ForInStep.yield (r ++ [g a])))), P e :=
  forIn_inv l init _ (fun r => ∀ e ∈ r, P e) h0 (fun a b hb e he => by
    have he' : e ∈ b ++ [g a] := he
    rcases List.mem_append.mp he' with he | he
    · exact hb e he
    · rw [List.mem_singleton.mp he]; exact hg a)

theorem countRound_tells (s : State) (t : Task) (pr : PullRequest) (p : Int64) :
    ∀ e ∈ (countRound s t pr p).2, e.kind = EffectPost ∨ e.kind = EffectNotice ∨ e.kind = EffectTell := by
  unfold countRound
  simp only [Id.run_bind, Id.run_pure, id_pure, id_run, id_bind]
  repeat' split
  all_goals intro e he
  all_goals simp only [List.mem_append, List.mem_singleton, List.nil_append, List.not_mem_nil, false_or] at he
  all_goals first
    | (rcases he with rfl | rfl <;> simp)
    | (subst he; simp)
    | exact forIn_appends _ _ _ (fun e => e.kind = EffectPost ∨ e.kind = EffectNotice ∨ e.kind = EffectTell)
        (fun e he => by
          simp only [List.mem_append, List.mem_singleton, List.nil_append] at he
          rcases he with rfl | rfl <;> simp)
        (fun a => by simp) e he

/-! ## One input -/

/-- `returnInput` from where it has the input it writes: it writes `input` at `id`'s index, enters it
moved back, marks its owed start failed by `why`, and emits the round's `tells`. -/
def inputTail (st : Stepping) (id : String) (input : Task) (tells : List Effect) (why : FailedInput)
    (carried : Handoff) (reason : String) : Stepping := Id.run do
  let mut st := { st with s.tasks := putTask st.s.tasks (taskIndex st.s.tasks id).1 input }
  let owed := st.effects.length
  st := enter st input true carried reason default
  st := { st with effects := oweFailedFrom st.effects owed id why }
  for e in (st.effects.drop owed).reverse do
    if (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id then
      if e.kind == EffectAwaitAgent then st := setAgentWaitFailure st e.id why
      break
  for e in tells do
    st := (emit st e).2
  return st

theorem returnInput_eq (st : Stepping) (id : String) (place : Int64) (why : FailedInput) (counts : Bool)
    (carried : Handoff) (reason : String) :
    returnInput st id place why counts carried reason =
      let X := st.s.tasks.getD (taskIndex st.s.tasks id).1 default
      let X1 := { X with «at» := place, state := TaskRunning, wait := "", pass := X.pass + 1 }
      let ct := if counts = true then countRound st.s X1 (ownPull X1) X.«at» else (X1, [])
      inputTail st id ct.1 ct.2 why carried reason := by
  unfold returnInput inputTail
  simp only [Id.run_bind, id_pure, id_run, id_bind]
  split <;> rfl

theorem setAgentWaitFailure_tasks (st : Stepping) (ep : Core.EffectID) (why : FailedInput) :
    (setAgentWaitFailure st ep why).s.tasks = st.s.tasks ∧ (setAgentWaitFailure st ep why).effects = st.effects := by
  unfold setAgentWaitFailure
  simp only [Id.run_bind, id_pure, id_run, id_bind]
  split
  · rename_i r heq
    exact (forIn_inv (β := Option Stepping × Nat) _ _ _
      (fun q => ∀ r, q.1 = some r → r.s.tasks = st.s.tasks ∧ r.effects = st.effects)
      (fun r h => by cases h)
      (fun w q _ r hr => by
        revert hr
        split
        · intro hr
          simp only [ForInStep.val, Option.some.injEq] at hr
          subst hr
          exact ⟨rfl, rfl⟩
        · intro hr
          simp [ForInStep.val] at hr)) r heq
  · exact ⟨rfl, rfl⟩

theorem countP_set_same {α : Type} [Inhabited α] (p : α → Bool) :
    ∀ (l : List α) (i : Nat) (v : α), p v = p (l.getD i default) → (l.set i v).countP p = l.countP p
  | [], _, _, _ => rfl
  | x :: xs, 0, v, h => by
    simp only [List.set_cons_zero, List.countP_cons]
    simp only [List.getD_cons_zero] at h
    rw [h]
  | x :: xs, i + 1, v, h => by
    simp only [List.set_cons_succ, List.countP_cons]
    simp only [List.getD_cons_succ] at h
    rw [countP_set_same p xs i v h]

/-- Marking an owed start failed keeps every count of effects that reads only their kind and task. -/
theorem countP_oweFailedFrom (p : Effect → Bool) (hp : ∀ (e : Effect) (w : FailedInput), p { e with owe.failed := w } = p e)
    (effects : List Effect) (from_ : Nat) (id : String) (why : FailedInput) :
    (oweFailedFrom effects from_ id why).countP p = effects.countP p := by
  unfold oweFailedFrom
  simp only [Id.run_bind, id_pure, id_run, id_bind]
  split
  · rfl
  · exact countP_set_same p _ _ _ (hp _ why)

end Workflow.Rows
