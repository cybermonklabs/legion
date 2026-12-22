import Cores.ProgressLine.Workflow.Rows.StartsExact
import Cores.ProgressLine.Workflow.Rows.EnterFields
import Cores.ProgressLine.Workflow.Rows.LastImpl

namespace ProgressLine
open _root_.Workflow

/-!
# What a return of an input writes

`returnInput` (`Step.lean`) sends one input back to its last implementing place; `returnInputs` does
so for each input of a list that passed. `returnInput_spec` says what one return leaves: the input
stands at the place, its count of returns raised, no other task changed, and the input's start owed
or held. `returnInputs_spec` lifts that over the list, for a state whose task ids are distinct.
-/

namespace Workflow.Rows

open Workflow

set_option linter.unusedSimpArgs false

/-- A step of the type implementation is a step place: never the acceptance, the retro or the merge.
The adapter sets `Implements` only on a step place (`corerun/workflowcore/line.go`, `lineSteps`). -/
def ImplementsAtSteps (u : Task) : Prop :=
  ∀ step ∈ u.line, step.implements = true →
    step.phase ≠ Accepting ∧ step.phase ≠ Retro ∧ step.phase ≠ Merging

/-! ## One input -/

/-- `returnInput` from where it has the input it writes: it writes `input` at `id`'s index, enters it
moved back and marks its owed start failed by `why`. -/
def inputTail (st : Stepping) (id : String) (input : Task) (why : FailedInput) (carried : Handoff) :
    Stepping := Id.run do
  let mut st := { st with s.tasks := putTask st.s.tasks (taskIndex st.s.tasks id).1 input }
  let owed := st.effects.length
  st := enter st input true carried "" default
  st := { st with effects := oweFailedFrom st.effects owed id why }
  for e in (st.effects.drop owed).reverse do
    if (e.kind == EffectOweTask || e.kind == EffectAwaitAgent) && e.owe.task == id then
      if e.kind == EffectAwaitAgent then st := setAgentWaitFailure st e.id why
      break
  return st

/-- `returnInput` withdraws the place the input leaves, then enters it at the returned place. -/
theorem returnInput_eq (st : Stepping) (id : String) (place : Int64) (why : FailedInput) (carried : Handoff) :
    returnInput st id place why carried =
      let X := st.s.tasks.getD (taskIndex st.s.tasks id).1 default
      inputTail (leftFrom st X place) id { X with «at» := place, state := TaskRunning, wait := "", pass := X.pass + 1 }
        why carried := by sorry

theorem setAgentWaitFailure_tasks (st : Stepping) (ep : Core.EffectID) (why : FailedInput) :
    (setAgentWaitFailure st ep why).s.tasks = st.s.tasks ∧ (setAgentWaitFailure st ep why).effects = st.effects := by sorry

/-- Marking an owed start failed keeps every count of effects that reads only their kind and task. -/
theorem countP_oweFailedFrom (p : Effect → Bool) (hp : ∀ (e : Effect) (w : FailedInput), p { e with owe.failed := w } = p e)
    (effects : List Effect) (from_ : Nat) (id : String) (why : FailedInput) :
    (oweFailedFrom effects from_ id why).countP p = effects.countP p := by sorry

theorem isStart_failed (i : String) (e : Effect) (w : FailedInput) :
    isStart i { e with owe.failed := w } = isStart i e := by sorry

/-- Leaving appends only moots, so it preserves counts that exclude them. -/
theorem count_leftFrom (p : Effect → Bool) (hm : ∀ e : Effect, e.kind = EffectMoot → p e = false)
    (st : Stepping) (T : Task) (P : Int64) : count p (leftFrom st T P) = count p st := by sorry

/-- What one input's tail leaves: only the input's index written, its key the one it was written with,
the input's start owed or held, and no task's start removed. -/
theorem inputTail_spec (st : Stepping) (id : String) (input : Task) (why : FailedInput) (carried : Handoff)
    (k : Nat) (hkk : (taskIndex st.s.tasks id).1 = k)
    (hk : k < st.s.tasks.length) (hid : (st.s.tasks.getD k default).id = id) (hin : input.id = id)
    (ha : (stepAt input input.«at»).1.phase ≠ Accepting) (hr : (stepAt input input.«at»).1.phase ≠ Retro)
    (hm : (stepAt input input.«at»).1.phase ≠ Merging) :
    let out := inputTail st id input why carried
    Frame k (putTask st.s.tasks k input) out.s.tasks ∧ key (out.s.tasks.getD k default) = key input ∧
      starts id st < starts id out ∧ (∀ i, starts i st ≤ starts i out) ∧
      Entered input (out.s.tasks.getD k default) := by sorry

theorem stepAt_congr {a b : Task} (hl : a.line = b.line) (p : Int64) : stepAt a p = stepAt b p := by sorry

/-- `u` is the returned input `X` as its entry leaves it: running or waiting on its children, with no wait or
the agent's wait, its passed head kept. -/
def InputEntered (X u : Task) : Prop :=
  u.passedHead = X.passedHead ∧ (u.state = TaskRunning ∨ u.state = TaskAwaitingChildren) ∧
    (u.wait = "" ∨ u.wait = WaitAgent)

/-- One input's return: only its index written, there at `place` with its count of returns raised, on its
line; its start owed or held; no start removed. -/
theorem returnInput_spec (st : Stepping) (id : String) (place : Int64) (why : FailedInput) (carried : Handoff)
    (k : Nat) (hkk : (taskIndex st.s.tasks id).1 = k)
    (hk : k < st.s.tasks.length) (hid : (st.s.tasks.getD k default).id = id)
    (ha : (stepAt (st.s.tasks.getD k default) place).1.phase ≠ Accepting)
    (hr : (stepAt (st.s.tasks.getD k default) place).1.phase ≠ Retro)
    (hm : (stepAt (st.s.tasks.getD k default) place).1.phase ≠ Merging) :
    let out := returnInput st id place why carried
    let X := st.s.tasks.getD k default
    out.s.tasks.length = st.s.tasks.length ∧
      (∀ j, j ≠ k → out.s.tasks.getD j default = st.s.tasks.getD j default) ∧
      key (out.s.tasks.getD k default) = (X.id, place, X.pass + 1, X.line) ∧
      starts id st < starts id out ∧ (∀ i, starts i st ≤ starts i out) ∧
      InputEntered X (out.s.tasks.getD k default) := by sorry

/-! ## Every input of a list -/

/-- A loop whose every pass goes on, read over the part of the list done so far. -/
theorem forIn_prefix {α β : Type} (l : List α) (init : β) (f : α → β → Id (ForInStep β)) (P : List α → β → Prop)
    (h0 : P [] init)
    (hs : ∀ done a rest b, l = done ++ a :: rest → P done b → ∃ b', f a b = ForInStep.yield b' ∧ P (done ++ [a]) b') :
    P l (forIn l init f) := by sorry

/-- With distinct ids, the task at `j` is the one `taskIndex` finds by its id. -/
theorem taskIndex_nodup {l : List Task} (hnd : (l.map (·.id)).Nodup) {j : Nat} (hj : j < l.length) :
    (taskIndex l (l.getD j default).id).1 = j := by sorry

/-- A step of the type implementation that `stepAt` answers is a step of the line. -/
theorem mem_of_stepAt {t : Task} {p : Int64} (h : (stepAt t p).1.implements = true) : (stepAt t p).1 ∈ t.line := by sorry

/-- The rows' contract on a state's tasks: their ids are distinct (`plan.FromBlocks` refuses a plan that
names one id twice, and `plan_tasks`' key is (issue, generation, task)); each step of the type
implementation is a step place (the adapter's `lineSteps` sets `Implements` only there); and each line is
shorter than `2 ^ 62` steps, the proofs' bound on a place as an `Int64`. -/
def Contract (s : State) : Prop :=
  (s.tasks.map (·.id)).Nodup ∧ (∀ u ∈ s.tasks, ImplementsAtSteps u) ∧ (∀ u ∈ s.tasks, u.line.length < 2 ^ 62)

/-- `Y` is the input `X` returned: its id, its last implementing place, its count of returns raised by one,
and its line. -/
def Returned (X Y : Task) : Prop :=
  key Y = (X.id, lastImplementation X, X.pass + 1, X.line)

/-- An input `returnInputs` sends back: one the list names that is revocable (its steps passed, its work not on main
by its own pull request) and has an implementing place. -/
def Goes (ids : List String) (X : Task) : Prop :=
  X.id ∈ ids ∧ revocable X = true ∧ lastImplementation X ≠ 0

instance (ids : List String) (X : Task) : Decidable (Goes ids X) := by unfold Goes; infer_instance

theorem getD_mem {l : List Task} {j : Nat} (h : j < l.length) : l.getD j default ∈ l := by sorry

/-- An id of a task of `l` is found by `taskIndex`, at an index of a task with that id. -/
theorem taskIndex_mem {l : List Task} {id : String} (h : id ∈ l.map (·.id)) :
    (taskIndex l id).1 < l.length ∧ (l.getD (taskIndex l id).1 default).id = id := by sorry

/-- Two lists of tasks whose every index holds the same id have the same ids. -/
theorem ids_of_getD {a b : List Task} (hl : a.length = b.length) (h : ∀ j < b.length, (a.getD j default).id = (b.getD j default).id) :
    a.map (·.id) = b.map (·.id) := by sorry

/-- What `returnInputs` leaves, for distinct ids of tasks of the state: each task the list names that is revocable
stands returned, its start owed or held; every other task is as it was; no start is removed. -/
theorem returnInputs_spec (st : Stepping) (ids : List String) (base : FailedInput) (carried : Handoff)
    (hc : Contract st.s) (hids : ids.Nodup) (hin : ∀ id ∈ ids, id ∈ st.s.tasks.map (·.id)) :
    let out := returnInputs st ids base carried
    out.s.tasks.length = st.s.tasks.length ∧
    (∀ j < st.s.tasks.length,
      (Goes ids (st.s.tasks.getD j default) →
        Returned (st.s.tasks.getD j default) (out.s.tasks.getD j default) ∧
        starts (st.s.tasks.getD j default).id st < starts (st.s.tasks.getD j default).id out ∧
        InputEntered (st.s.tasks.getD j default) (out.s.tasks.getD j default)) ∧
      (¬ Goes ids (st.s.tasks.getD j default) → out.s.tasks.getD j default = st.s.tasks.getD j default)) ∧
    ∀ i, starts i st ≤ starts i out := by sorry

end Workflow.Rows

end ProgressLine
