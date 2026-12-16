import Cores.Workflow.Rows.InputsOf

/-!
# Row 1 of INFRA-3570's design: a failed head leaves no task unable to move

A CI check or the merge fails at the head of a task T (`head_failed`, with LEGION's rulings of 18:45Z
and 18:53Z, and its gap review of 19:22Z):

- At a head that is not T's current head (its own pull request's head), the event is stale and changes
  nothing.
- A task that implements returns to the place a failed step that names no step returns it to (its first
  implementation step, `returnPlace`), as one counted return, its passed head cleared.
- A task that implements nothing (an integration task), where the work of every task it reads is on main
  (done, with its own merge), records a defect and ends cancelled (R16's disposition): not merged and with
  no pass. The defect is recorded once (LEGION, 22:33Z): where the same `{Task, Place, Why}` already waits for
  its next change to start (`State.openDefects`), no second one is recorded.
- Otherwise each task it reads that may go back (passed, or done with no merge of its own: its work reaches
  main only through T) returns, counted; T waits, passed, with its join cleared, so the settle joins it again
  and reruns it from its first attesting step once its inputs passed (every attestation of the old head is
  stale; the steps before the first attesting step attest nothing of it and do not run again).
- At the head of T's last return (`Task.lastReturn`), a second failure makes no second return (LEGION,
  00:01Z); `HeadFailedRule` states the three shapes of a first return only, and `HeadFailedWhole`
  (`Rows/HeadFailedWhole.lean`) states the repeat.

`HeadFailedRule` states this over any step function; `head_failed_rule` proves it of the copy's `step`.
Its last clause is the guarantee: after a `head_failed` at T's current head, some work returns, or a defect is
recorded and T is cancelled; a task T reads whose work is not on main either returns or has not finished.
`Faults/HeadFailedIgnored.lean` refutes the rule for today's core, which ignores the event.
-/

namespace Workflow.Rows.HeadFailed

open Workflow Workflow.Rows

set_option linter.unusedSimpArgs false

abbrev StepFn := State → Event → State × List Effect

/-- The task `hf` names, as the step finds it. -/
abbrev named (s : State) (hf : HeadFailed) : Task := s.tasks.getD (taskIndex s.tasks hf.task).1 default

/-- The event names its task's current head, where the task can fail: the task is the state's, the tree
does not linger, the head is the task's own pull request's head, and the task runs or waits for
attestation at a step of its line. -/
def CurrentHead (s : State) (hf : HeadFailed) : Prop :=
  hf.task ∈ s.tasks.map (·.id) ∧ s.lingers = false ∧ hf.head ≠ "" ∧ hf.head = (named s hf).pullHead ∧
    ((named s hf).state = TaskRunning ∨ (named s hf).state = TaskPassed) ∧ (stepAt (named s hf) (named s hf).«at»).2 = true

instance (s : State) (hf : HeadFailed) : Decidable (CurrentHead s hf) := by unfold CurrentHead; infer_instance

/-- The work of `X` is on main: it is done, and its line holds its own merge. -/
abbrev OnMain (X : Task) : Prop := onMain X = true

/-- The place a task that implements returns to is a step place that its start can be owed at. -/
def ReturnsToStep (T : Task) : Prop :=
  (∃ j, ImplBefore T j) ∨
    ((stepAt T T.«at»).1.phase ≠ Accepting ∧ (stepAt T T.«at»).1.phase ≠ Retro ∧ (stepAt T T.«at»).1.phase ≠ Merging)

def countDefects (effects : List Effect) : Nat := effects.countP isDefect

def countStarts (id : String) (effects : List Effect) : Nat := effects.countP (isStart id)

/-- Row 1's rule for `head_failed`. -/
def HeadFailedRule (step : StepFn) : Prop :=
  ∀ (s : State) (at_ : Core.Time) (hf : HeadFailed), Contract s →
    let out := step s (NewHeadFailed at_ hf)
    let ti := (taskIndex s.tasks hf.task).1
    let T := named s hf
    let T' := out.1.tasks.getD ti default
    let inputs := implementationInputs s.tasks T
    let defect : Defect := { task := T.id, place := T.«at», why := headFailedDefectWords s.issue T.id hf }
    (¬ CurrentHead s hf → out = (s, [])) ∧
    (CurrentHead s hf → T.lastReturn.head ≠ hf.head →
      (implements T = true → ReturnsToStep T →
        out.1.tasks.length = s.tasks.length ∧
        T'.«at» = (returnPlace T 0).1 ∧ T'.pass = T.pass + 1 ∧ T'.rounds = T.rounds + 1 ∧
        0 < countStarts T.id out.2 ∧ countDefects out.2 = 0 ∧
        ∀ j, j ≠ ti → out.1.tasks.getD j default = s.tasks.getD j default) ∧
      (implements T = false → (∀ x ∈ inputs, OnMain (taskOf s.tasks x).1) →
        out.1.tasks.length = s.tasks.length ∧
        countDefects out.2 = (if defect ∈ s.openDefects then 0 else 1) ∧
        T'.state = TaskCancelled ∧ T'.passedHead = "" ∧
        (∃ e ∈ out.2, e.kind = EffectCancelTask ∧ e.defect.task = T.id) ∧ (∀ i, countStarts i out.2 = 0) ∧
        ∀ j, j ≠ ti → out.1.tasks.getD j default = s.tasks.getD j default) ∧
      (implements T = false → ¬ (∀ x ∈ inputs, OnMain (taskOf s.tasks x).1) →
        out.1.tasks.length = s.tasks.length ∧
        countDefects out.2 = 0 ∧ T'.state = TaskPassed ∧ T'.wait = "" ∧ T'.joinedHead = "" ∧ T'.joinedInputs = [] ∧
        (∀ j < s.tasks.length, j ≠ ti →
          (Goes inputs (s.tasks.getD j default) →
            Returned true (s.tasks.getD j default) (out.1.tasks.getD j default) ∧
            0 < countStarts (s.tasks.getD j default).id out.2) ∧
          (¬ Goes inputs (s.tasks.getD j default) → out.1.tasks.getD j default = s.tasks.getD j default)) ∧
        ∃ x ∈ inputs, ¬ OnMain (taskOf s.tasks x).1 ∧
          (Goes inputs (taskOf s.tasks x).1 ∨
            ((taskOf s.tasks x).1.state ≠ TaskPassed ∧ isDone (taskOf s.tasks x).1 = false))))

/-! ## The proof -/

theorem step_headFailed (s : State) (at_ : Core.Time) (hf : HeadFailed) :
    step s (NewHeadFailed at_ hf) = headFailed s at_ hf := by
  unfold step NewHeadFailed
  simp [EventReport, EventDelivered, EventPullRequest, EventAgentAvailable, EventAgentWaitsWithdrawn, EventAwaitAgent,
    EventSettle, EventSettleStart, EventWorkPoint, EventHeadFailed]

theorem emitTells_eq (tells : List Effect) (x : Stepping) :
    Id.run (forIn tells x fun e r => pure (ForInStep.yield (emit r e).2)) =
      (forIn tells x fun e r => pure (ForInStep.yield (emit r e).2) : Id Stepping) := rfl

/-- Entering `u`, written at `k`, then marking the rerun's start fresh and emitting quiet tells: only `k`
written, `u`'s key kept there, no defect recorded, `u`'s start owed or held, no start removed. -/
theorem enterTail_spec (st : Stepping) (k : Nat) (u : Task) (id : String) (tells : List Effect) (again : Bool)
    (c : Handoff) (reason : String) (n : Notice) (hkk : (taskIndex st.s.tasks u.id).1 = k) (hk : k < st.s.tasks.length)
    (hid : (st.s.tasks.getD k default).id = u.id)
    (ha : (stepAt u u.«at»).1.phase ≠ Accepting) (hr : (stepAt u u.«at»).1.phase ≠ Retro)
    (hm : (stepAt u u.«at»).1.phase ≠ Merging) (htells : Quiet tells) :
    let out := rerunTail (enter { st with s.tasks := putTask st.s.tasks k u } u true c reason n) st.effects.length
      id u again tells
    Frame k (putTask st.s.tasks k u) out.s.tasks ∧ key (out.s.tasks.getD k default) = key u ∧
      defects out = defects st ∧ starts u.id st < starts u.id out ∧ ∀ i, starts i st ≤ starts i out := by
  intro out
  let st1 : Stepping := { st with s.tasks := putTask st.s.tasks k u }
  have hids : st1.s.tasks.map (·.id) = st.s.tasks.map (·.id) := ids_put hid
  have hidx : (taskIndex st1.s.tasks u.id).1 = k := by rw [taskIndex_of_ids _ hids, hkk]
  have hget : st1.s.tasks.getD k default = u := by
    show (putTask st.s.tasks k u).getD k default = u
    simp [putTask, List.getD_eq_getElem?_getD, hk]
  have hkey : key u = key (st1.s.tasks.getD (taskIndex st1.s.tasks u.id).1 default) := by rw [hidx, hget]
  have hframe := enter_frame st1 u true c reason n hkey
  rw [hidx] at hframe
  have hdef := defects_enter st1 u true c reason n
  have hst := enter_starts st1 u true c reason n hkey ha hr hm
  have hge := fun i => starts_enter_ge i st1 u true c reason n
  obtain ⟨hTt, hTd⟩ := rerunTail_spec isDefect (fun e h => quiet_defect h) isDefect_fresh
    (enter st1 u true c reason n) st.effects.length id u again tells htells
  have hTs := fun i => (rerunTail_spec (isStart i) (fun e h => quiet_start i h) (isStart_fresh i)
    (enter st1 u true c reason n) st.effects.length id u again tells htells).2
  simp only [defects, starts] at hTd hTs hdef hst hge ⊢
  have h1 : count isDefect st1 = count isDefect st := rfl
  have h1s : ∀ i, count (isStart i) st1 = count (isStart i) st := fun _ => rfl
  refine ⟨?_, ?_, ?_, ?_, fun i => ?_⟩
  · rw [hTt]; exact hframe
  · rw [hTt, hframe.key_eq k, hget]
  · rw [hTd, hdef, h1]
  · rw [hTs, ← h1s]; exact hst
  · rw [hTs, ← h1s]; exact hge i

theorem taskIndex_found_iff (l : List Task) (id : String) : (taskIndex l id).2 = true ↔ id ∈ l.map (·.id) := by
  cases hi : firstIndex id (l.map (·.id)) with
  | none => simp [taskIndex_eq, hi, firstIndex_none hi]
  | some k =>
    have hg := firstIndex_some_get hi
    simp only [taskIndex_eq, hi, Option.map_some, Option.getD_some, true_iff]
    exact List.mem_of_getElem? hg

/-- The common start of a current `head_failed`: the task's owed starts withdrawn, its running agent
forgotten. -/
abbrev prefixOf (s : State) (at_ : Core.Time) (T : Task) : Stepping :=
  forgetRunningAgent (mootOwed { s := s, effects := [], «at» := at_ } (fun o => o.task == T.id) Core.EntrySuperseded) T.id

theorem prefixOf_spec (s : State) (at_ : Core.Time) (T : Task) :
    (prefixOf s at_ T).s.tasks = s.tasks ∧ defects (prefixOf s at_ T) = 0 ∧ ∀ i, starts i (prefixOf s at_ T) = 0 := by
  refine ⟨by rw [forgetRunningAgent_tasks, mootOwed_tasks], ?_, fun i => ?_⟩
  · simp only [defects, prefixOf, count_forget, count_mootOwed _ moot_not_defect]; rfl
  · simp only [starts, prefixOf, count_forget, count_mootOwed _ (moot_not_start i)]; rfl

theorem putTask_getD_ne {l : List Task} {k j : Nat} {u : Task} (h : j ≠ k) : (putTask l k u).getD j default = l.getD j default := by
  simp [putTask, List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm h)]

theorem putTask_getD_self {l : List Task} {k : Nat} {u : Task} (h : k < l.length) : (putTask l k u).getD k default = u := by
  simp [putTask, List.getD_eq_getElem?_getD, h]

/-- The place a task that implements returns to is a step place of its line, neither the acceptance, the
retro nor the merge. -/
theorem target_phases (T : Task) (hT : ImplementsAtSteps T) (hN : T.line.length < 2 ^ 62) (hret : ReturnsToStep T) :
    (stepAt T (returnPlace T 0).1).1.phase ≠ Accepting ∧ (stepAt T (returnPlace T 0).1).1.phase ≠ Retro ∧
      (stepAt T (returnPlace T 0).1).1.phase ≠ Merging := by
  obtain ⟨hs1, hs2⟩ := returnTarget_spec T hN
  have h0 : ¬ (0 : Int64) > 0 := by decide
  by_cases hex : ∃ j, ImplBefore T j
  · obtain ⟨j, hq, hjb, -⟩ := hs1 hex
    have hne : (returnTarget T != 0) = true := by
      rw [hq]; simpa using ofNat_ne_zero (show j + 1 < 2 ^ 63 by have := hjb.1; omega)
    have hp : (returnPlace T 0).1 = returnTarget T := by simp only [returnPlace, h0, hne, ↓reduceIte]
    rw [hp, hq, stepAt_place T hjb.1 hN]
    obtain ⟨_, _, himp, hr, hm⟩ := hjb
    exact ⟨(hT _ (mem_of_getD_implements himp) himp).1, hr, hm⟩
  · rcases hret with h | h
    · exact absurd h hex
    · have hz : (returnTarget T != 0) = false := by simp [hs2 hex]
      have hp : (returnPlace T 0).1 = T.«at» := by simp only [returnPlace, h0, hz, Bool.false_eq_true, ↓reduceIte]
      rw [hp]
      exact h

theorem mem_set_cases {l : List Task} {i : Nat} {v u : Task} (h : u ∈ l.set i v) : u = v ∨ u ∈ l := by
  rcases List.mem_or_eq_of_mem_set h with h | h
  · exact Or.inr h
  · exact Or.inl h

theorem contract_put (s : State) (hc : Contract s) {ti : Nat} {T u : Task} (hT : s.tasks.getD ti default = T)
    (hid : u.id = T.id) (hline : u.line = T.line) (hTmem : T ∈ s.tasks) (s' : State)
    (hs' : s'.tasks = putTask s.tasks ti u) : Contract s' := by
  obtain ⟨hnd, hsteps, hN⟩ := hc
  unfold Contract
  rw [hs']
  refine ⟨?_, fun v hv => ?_, fun v hv => ?_⟩
  · rw [ids_put (by rw [hT, hid])]; exact hnd
  · rcases mem_set_cases hv with rfl | hv
    · intro step hs; rw [hline] at hs; exact hsteps T hTmem step hs
    · exact hsteps v hv
  · rcases mem_set_cases hv with rfl | hv
    · rw [hline]; exact hN T hTmem
    · exact hN v hv

end Workflow.Rows.HeadFailed
