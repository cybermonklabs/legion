import Cores.Workflow.ProgressCloseAvail
import Cores.Workflow.Progress
import Cores.Workflow.Proofs
import Cores.Workflow.AgentWaitRules
import Cores.Workflow.C5Frames
set_option maxErrors 100000

/-!
# The release of a held start (M2): what `AgentAvailable` does with a start nothing blocks

INFRA-6532. `held_releases` is M2's release lemma (`ProgressRelease.lean` lists every release lemma): where `t` waits
for its agent on its held start `i` and nothing blocks it (no `OccupantHolds`, no `EarlierHolds`), the close's
`AgentAvailable` at the issue's generation (`Step.lean:769-808`) releases it. `held_moves` reads the result as a next
move (M1 or M7) or a finished task.

The proof reads `agentAvailable`'s two loops as iterations (`forIn_iter`, `agentAvailable_iter`): the first keeps
exactly the held starts of no episode or valid (`moot_result`), so `t`'s stays, at place `i1 s i` of those kept
(`Setup.L1_split`); the second (`startStep`) either skips a held start or releases it (`releaseFree_spec`: the task at
its index released, its start owed or its merge taken or in the issue's base, at most its occupant put, the held start
withdrawn, the fields it reads kept). `SInv` is what the second loop keeps: before `t`'s turn, `t` unreleased and no
occupant of another task, not held for its children, holding its agent (`Unblocked`): an earlier release records its
occupant under the agents its held start recorded, which no earlier held start shares with `t` (no `EarlierHolds`); no
occupant names a task that waits for its agent (`Occupants`), so no release reads another occupant's claim agent; at
`t`'s turn its held start is valid and may start (`sinv_ready`), so it is released; once released (`Final`) it stays
so. `HeldOccupantCx` is the state that breaks the release where `Occupants` skips occupants held for their children
(as it did before LEGION's decision 11): it is now outside `Inv`.
-/

namespace Workflow
namespace Progress
namespace Release

open Close

set_option linter.unusedSimpArgs false

/-! ## A loop that never stops early is an iteration -/

/-- `G` applied `n` times, the first application innermost. -/
def iter {β : Type} (G : β → β) : Nat → β → β
  | 0, b => b
  | n + 1, b => iter G n (G b)

theorem iter_add {β : Type} (G : β → β) : ∀ (m n : Nat) (b : β), iter G (m + n) b = iter G n (iter G m b)
  | 0, n, b => by simp [iter]
  | m + 1, n, b => by
    rw [Nat.add_right_comm, iter, iter, iter_add G m n (G b)]

theorem iter_succ' {β : Type} (G : β → β) (n : Nat) (b : β) : iter G (n + 1) b = G (iter G n b) := by
  rw [iter_add G n 1]; rfl

theorem forIn_iter {α β : Type} (l : List α) (b : β) (G : β → β) (f : α → β → Id (ForInStep β))
    (hf : ∀ a b, f a b = ForInStep.yield (G b)) : forIn (m := Id) l b f = iter G l.length b := by
  induction l generalizing b with
  | nil => rfl
  | cons x l ih =>
    rw [List.forIn_cons, hf]
    exact ih (G b)

/-! ## The first pass: the stale held starts withdrawn (`Step.lean:773-782`) -/

/-- One pass of the first loop. -/
def mootStep (b : Stepping × Nat) : Stepping × Nat :=
  if ((b.1.s.agentWaiters.getD b.2 default).episode != 0) = true then
    if (invalidAgentWait b.1.s (b.1.s.agentWaiters.getD b.2 default) != "") = true then
      (mootAgentWait b.1 b.2 (invalidAgentWait b.1.s (b.1.s.agentWaiters.getD b.2 default)), b.2)
    else (b.1, b.2 + 1)
  else (b.1, b.2 + 1)

/-- A held start the first pass keeps: of no episode, or valid. -/
def keepW (s : State) (w : AgentWaiter) : Bool := !(w.episode != 0 && invalidAgentWait s w != "")

theorem invalidAgentWait_congr {a b : State} (hg : b.generation = a.generation) (ht : b.tasks = a.tasks)
    (ho : b.ownArchitect = a.ownArchitect) (w : AgentWaiter) : invalidAgentWait b w = invalidAgentWait a w := by
  unfold invalidAgentWait claimOf
  rw [hg, ht, ho]

theorem getD_append_length {α : Type} [Inhabited α] (A D : List α) (x : α) :
    (A ++ x :: D).getD A.length default = x := by
  simp [List.getD_eq_getElem?_getD]

theorem remove_append_length {α : Type} (A D : List α) (x : α) :
    (A ++ x :: D).take A.length ++ (A ++ x :: D).drop (A.length + 1) = A ++ D := by
  simp [List.take_append_of_le_length, List.drop_append_of_le_length]

/-- What the first pass has done after `k` passes: the held starts it kept of the first `k`, then the rest; nothing
else of the state but the counter. -/
def MootInv (s : State) (k : Nat) (b : Stepping × Nat) : Prop :=
  (∃ e, b.1.s = { s with agentWaiters := (s.agentWaiters.take k).filter (keepW s) ++ s.agentWaiters.drop k,
                         lastEffect := e }) ∧
    b.2 = ((s.agentWaiters.take k).filter (keepW s)).length

theorem mootInv_step {s : State} {k : Nat} {b : Stepping × Nat} (h : MootInv s k b) (hk : k < s.agentWaiters.length) :
    MootInv s (k + 1) (mootStep b) := by
  obtain ⟨⟨e, hs⟩, hi⟩ := h
  have hd : s.agentWaiters.drop k = s.agentWaiters[k] :: s.agentWaiters.drop (k + 1) :=
    List.drop_eq_getElem_cons hk
  have ht : s.agentWaiters.take (k + 1) = s.agentWaiters.take k ++ [s.agentWaiters[k]] := by
    rw [List.take_add_one, List.getElem?_eq_getElem hk]; rfl
  generalize hA : (s.agentWaiters.take k).filter (keepW s) = A at hs hi
  generalize hx : s.agentWaiters[k] = x at hd ht
  rw [hd] at hs
  have hw : b.1.s.agentWaiters.getD b.2 default = x := by rw [hs, hi]; exact getD_append_length A _ x
  have hv : invalidAgentWait b.1.s x = invalidAgentWait s x := by
    rw [hs]; exact invalidAgentWait_congr rfl rfl rfl x
  unfold mootStep
  rw [hw, hv]
  by_cases he : (x.episode != 0) = true <;> by_cases hn : (invalidAgentWait s x != "") = true
  · have hkeep : keepW s x = false := by simp [keepW, he, hn]
    simp only [he, hn, ↓reduceIte]
    have hf : (s.agentWaiters.take (k + 1)).filter (keepW s) = A := by rw [ht, List.filter_append, hA]; simp [hkeep]
    refine ⟨⟨e + 1, ?_⟩, by rw [hf]; exact hi⟩
    obtain ⟨⟨ss, eff, at_⟩, n⟩ := b
    dsimp only at hs hi ⊢
    subst hs hi
    simp [mootAgentWait, removeAgentWait, emit, hf]
  all_goals
    have hkeep : keepW s x = true := by simp_all [keepW]
    have hf : (s.agentWaiters.take (k + 1)).filter (keepW s) = A ++ [x] := by
      rw [ht, List.filter_append, hA]; simp [hkeep]
    simp only [he, hn, ↓reduceIte, Bool.false_eq_true]
    refine ⟨⟨e, ?_⟩, by rw [hf, hi]; simp⟩
    rw [hs, hf]
    simp

theorem mootInv_iter {s : State} {b0 : Stepping × Nat} (h0 : MootInv s 0 b0) :
    ∀ k, k ≤ s.agentWaiters.length → MootInv s k (iter mootStep k b0)
  | 0, _ => h0
  | k + 1, hk => by
    rw [iter_succ']
    exact mootInv_step (mootInv_iter h0 k (Nat.le_of_succ_le hk)) hk

/-- After the first pass the held starts are those it keeps, and nothing else of the state but the counter changed. -/
theorem moot_result (s : State) (b0 : Stepping × Nat) (h0 : b0.1.s = s) (h1 : b0.2 = 0) :
    ∃ e, (iter mootStep s.agentWaiters.length b0).1.s =
      { s with agentWaiters := s.agentWaiters.filter (keepW s), lastEffect := e } := by
  have h0' : MootInv s 0 b0 := ⟨⟨s.lastEffect, by rw [h0]; simp⟩, by rw [h1]; rfl⟩
  obtain ⟨⟨e, he⟩, -⟩ := mootInv_iter h0' s.agentWaiters.length (Nat.le_refl _)
  exact ⟨e, by rw [he]; simp⟩

/-! ## The second pass: the release of each held start that may start (`Step.lean:784-807`)

A release is `ProgressCloseAvail`'s `Close.released`, `Close.heldHold`, `Close.releaseHeld` and `Close.releaseFree`
(the held start `Close.heldW`, its task `Close.heldT` at `Close.heldIdx`). -/

/-- One pass of the second loop, with no work point (`AgentAvailable`). -/
def startStep (g : Int64) (b : Stepping × Nat) : Stepping × Nat :=
  if ((b.1.s.agentWaiters.getD b.2 default).episode == 0 || (b.1.s.agentWaiters.getD b.2 default).generation != g ||
      invalidAgentWait b.1.s (b.1.s.agentWaiters.getD b.2 default) != "" ||
      (none : Option WorkPoint).any (fun p => p.episode != (b.1.s.agentWaiters.getD b.2 default).episode ||
        p.subject != agentWaitSubject b.1.s.issue (b.1.s.agentWaiters.getD b.2 default)) ||
      !agentWaitReady b.1.s b.2) = true then (b.1, b.2 + 1)
  else if memberStanding (heldT b.1 b.2) (heldW b.1 b.2).place then (startMemberWait b.1 (heldIdx b.1 b.2) b.2, b.2)
  else if (heldHold b.1 b.2).1 = true then (releaseHeld b.1 b.2, b.2)
  else (releaseFree b.1 b.2, b.2)

theorem ite_yield_moot {β : Type} {c d : Prop} [Decidable c] [Decidable d] (x y z : β) :
    (if c then (if d then ForInStep.yield x else ForInStep.yield y) else ForInStep.yield z : Id (ForInStep β)) =
      ForInStep.yield (if c then (if d then x else y) else z) := by
  split <;> (try split) <;> rfl

theorem ite_yield2 {β : Type} {c d e : Prop} [Decidable c] [Decidable d] [Decidable e] (w x y z : β) :
    (if c then ForInStep.yield w else if d then ForInStep.yield x else if e then ForInStep.yield y
      else ForInStep.yield z : Id (ForInStep β)) =
      ForInStep.yield (if c then w else if d then x else if e then y else z) := by
  split <;> (try split) <;> (try split) <;> rfl
/-- `AgentAvailable` at the issue's generation, where the tree does not linger, is the first pass's iteration and then
the second's over the held starts the first kept. -/
theorem agentAvailable_iter (s : State) (at_ : Core.Time) (hl : s.lingers = false) :
    (agentAvailable s at_ s.generation none).1 =
      (iter (startStep s.generation)
        (iter mootStep s.agentWaiters.length ({ s, effects := [], «at» := at_ }, 0)).1.s.agentWaiters.length
        ((iter mootStep s.agentWaiters.length ({ s, effects := [], «at» := at_ }, 0)).1, 0)).1.s := by
  obtain ⟨e, he⟩ := moot_result s ({ s, effects := [], «at» := at_ }, 0) rfl rfl
  have hl' : (iter mootStep s.agentWaiters.length ({ s, effects := [], «at» := at_ }, 0)).1.s.lingers = false := by
    rw [he]; exact hl
  unfold agentAvailable
  dsimp only [Id.run, pure, bind]
  simp only [bne_self_eq_false, Bool.false_eq_true, ↓reduceIte, Option.isNone_none]
  rw [forIn_iter s.agentWaiters _ mootStep _ (fun a b => ite_yield_moot _ _ _)]
  simp only [hl', Bool.false_eq_true, ↓reduceIte]
  exact congrArg (fun p : Stepping × Nat => p.1.s)
    (forIn_iter _ _ (startStep s.generation) _ (fun a b => ite_yield2 _ _ _ _))

/-! ## What one release writes -/

/-- Where no tree hold stands, the hold of a release holds nothing: the stepping is the release's first writes, the
released task's told holds maybe reset. -/
theorem heldHold_eq {st : Stepping} {i : Nat} (hb : st.s.beneath = []) (hr : st.s.resting = [])
    (hc : st.s.openChildren = []) (hf : (taskIndex st.s.tasks (heldW st i).task).2 = true) :
    (heldHold st i).1 = false ∧ ∃ r, (heldHold st i).2 =
      { released st i with s.tasks := st.s.tasks.set (heldIdx st i) { heldT st i with wait := "", retroHeldTold := r } } := by
  obtain ⟨hlt, -, hid⟩ := C5Frames.taskIndex_found hf
  obtain ⟨h1, h2⟩ := holdsStart_free (released st i) { heldT st i with wait := "" } (heldW st i).start.movedBack
    (heldW st i).start.report default hb hr hc
  refine ⟨h1, ?_⟩
  rcases h2 with h | h
  · exact ⟨(heldT st i).retroHeldTold, by rw [h]; rfl⟩
  · refine ⟨[], ?_⟩
    rw [h]
    have hids : (released st i).s.tasks.map (·.id) = st.s.tasks.map (·.id) :=
      C5Frames.map_id_set (l := st.s.tasks) (x := { heldT st i with wait := "" }) rfl
    have hti : taskIndex (released st i).s.tasks ({ heldT st i with wait := "" } : Task).id = taskIndex st.s.tasks (heldW st i).task := by
      rw [C5Frames.taskIndex_ids hids]; exact congrArg _ hid
    rw [hti]
    have e : putTask (released st i).s.tasks (heldIdx st i) { { heldT st i with wait := "" } with retroHeldTold := [] } =
        st.s.tasks.set (heldIdx st i) { heldT st i with wait := "", retroHeldTold := [] } := by
      show (st.s.tasks.set (heldIdx st i) _).set (heldIdx st i) _ = _
      rw [List.set_set]
    rw [e]

/-- The fields of the state the second pass reads and no release writes. -/
structure Kept (a b : State) : Prop where
  generation : b.generation = a.generation
  architect : b.ownArchitect = a.ownArchitect
  known : b.runningAgentsKnown = a.runningAgentsKnown
  beneath : b.beneath = a.beneath
  resting : b.resting = a.resting
  children : b.openChildren = a.openChildren

theorem Kept.refl (a : State) : Kept a a := ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem Kept.trans {a b c : State} (h1 : Kept a b) (h2 : Kept b c) : Kept a c :=
  ⟨h2.1.trans h1.1, h2.2.trans h1.2, h2.3.trans h1.3, h2.4.trans h1.4, h2.5.trans h1.5, h2.6.trans h1.6⟩

/-- The occupant `rememberRunningAgent` records for the task `y` it starts at `step` on `claim`. -/
def occOf (s : State) (y : Task) (step : LineStep) (claim : String) : AgentOccupant :=
  { task := y.id, place := y.«at», agent := (startIdentity s y step claim).planned,
    claimAgent := (startIdentity s y step claim).claim, childrenHeld := false }

theorem startIdentity_congr {a b : State} {t u : Task} (step : LineStep) (claim : String)
    (hk : b.runningAgentsKnown = a.runningAgentsKnown) (hr : b.runningAgents = a.runningAgents) (hid : u.id = t.id)
    (hat : u.«at» = t.«at») : startIdentity b u step claim = startIdentity a t step claim := by
  unfold startIdentity
  rw [hk, hr, hid, hat]

theorem occOf_congr {a b : State} {t u : Task} (step : LineStep) (claim : String)
    (hk : b.runningAgentsKnown = a.runningAgentsKnown) (hr : b.runningAgents = a.runningAgents) (hid : u.id = t.id)
    (hat : u.«at» = t.«at») : occOf b u step claim = occOf a t step claim := by
  unfold occOf
  rw [startIdentity_congr step claim hk hr hid hat, hid, hat]

theorem ite_emit_s (c : Prop) [Decidable c] (X : Stepping) (e : Effect) :
    (if c then (emit X e).2 else X).s = { X.s with lastEffect := (if c then (emit X e).2 else X).s.lastEffect } := by
  split <;> rfl

theorem startedAgents_cases (s : State) (t : Task) (step : LineStep) (claim : String) :
    startedAgents s t step claim = s.runningAgents ∨
      startedAgents s t step claim = put s.runningAgents (occOf s t step claim)
        (fun a b => (compare a.task b.task).then (compare a.place b.place)) := by
  unfold startedAgents
  split
  · exact Or.inr rfl
  · exact Or.inl rfl

theorem tellEnded_default (st : Stepping) : tellEnded st default = st := by
  unfold tellEnded
  rfl

/-- **What an entry from a held start writes** (`enterReady` with `fromAgent`, its tell empty): none of the fields the
pass reads, nor the held starts; the owed starts of other tasks kept; at most the task's occupant put in the running
steps; and the task verifying where its merge is taken, or the tasks as they were, with the task's own pull request
already merged into the issue's base or its start owed. -/
theorem enterReady_agent_spec (H : Stepping) (Y : Task) (step : LineStep) (claim reason : String) (mb : Bool)
    (c : Handoff) (failed : FailedInput) {k : Nat} (hti : taskIndex H.s.tasks Y.id = (k, true)) :
    Kept H.s (enterReady H Y step claim mb c reason default true failed).s ∧
      (enterReady H Y step claim mb c reason default true failed).s.agentWaiters = H.s.agentWaiters ∧
      (∀ o ∈ H.s.owed, o.task ≠ Y.id → o ∈ (enterReady H Y step claim mb c reason default true failed).s.owed) ∧
      ((enterReady H Y step claim mb c reason default true failed).s.runningAgents = H.s.runningAgents ∨
        (enterReady H Y step claim mb c reason default true failed).s.runningAgents =
          put H.s.runningAgents (occOf H.s Y step claim)
            (fun a b => (compare a.task b.task).then (compare a.place b.place))) ∧
      (((enterReady H Y step claim mb c reason default true failed).s.tasks =
          H.s.tasks.set k { Y with state := TaskVerifying } ∧ step.phase = Merging) ∨
       ((enterReady H Y step claim mb c reason default true failed).s.tasks = H.s.tasks ∧ step.phase = Merging ∧
          Y.pullState = PullRequestMerged ∧ Y.pullMergedIntoIssueBase = true) ∨
       ((enterReady H Y step claim mb c reason default true failed).s.tasks = H.s.tasks ∧
          ∃ o ∈ (enterReady H Y step claim mb c reason default true failed).s.owed, o.task = Y.id ∧
            o.place = Y.«at»)) := by
  have hne : ∀ o ∈ H.s.owed, o.task ≠ Y.id →
      o ∈ H.s.owed.filter (fun o => !(fun o => o.task == Y.id && o.place == Y.«at» && o.role == step.role) o) := by
    intro o ho hne
    simp [ho, hne]
  cases hT : (step.phase == Merging && takesMergeAtMove H.s Y)
  · cases hmb : (step.phase == Merging && Y.pullState == PullRequestMerged && Y.pullMergedIntoIssueBase)
    · rw [enterReady_agent_owe H Y step _ _ _ _ default _ hT hmb, ite_emit_s]
      rw [tellEnded_default, rememberRunningAgent_started]
      exact ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl⟩, rfl, fun o ho h => List.mem_append_left _ (hne o ho h),
        startedAgents_cases _ _ _ _,
        Or.inr (Or.inr ⟨rfl, _, List.mem_append_right _ (List.mem_singleton_self _), rfl, rfl⟩)⟩
    · rw [enterReady_agent_mergedBase H Y step _ _ _ _ default _ hT hmb, tellEnded_default]
      simp only [Bool.and_eq_true, beq_iff_eq] at hmb
      exact ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl⟩, rfl, hne, Or.inl rfl,
        Or.inr (Or.inl ⟨rfl, hmb.1.1, hmb.1.2, hmb.2⟩)⟩
  · rw [enterReady_agent_take H Y step _ _ _ _ default _ hT, takeMerge_eq, tellEnded_default]
    simp only [Bool.and_eq_true, beq_iff_eq] at hT
    refine ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl⟩, rfl, hne, Or.inl rfl, Or.inl ⟨?_, hT.1⟩⟩
    show putTask H.s.tasks (taskIndex H.s.tasks Y.id).1 _ = _
    rw [hti]
    rfl

/-- **What a release writes** where no tree hold stands: the held start withdrawn; the task written at its index,
released from its wait for its agent, and verifying where its merge is taken; the owed starts of other tasks kept, and
the released task's start owed, unless its merge is taken or its own pull request is already in the issue's base; at
most its occupant put in the running steps; and none of the fields the pass reads. -/
theorem releaseFree_spec {st : Stepping} {i : Nat} (hb : st.s.beneath = []) (hr : st.s.resting = [])
    (hc : st.s.openChildren = []) (hf : (taskIndex st.s.tasks (heldW st i).task).2 = true) :
    ∃ r, Kept st.s (releaseFree st i).s ∧
      (releaseFree st i).s.agentWaiters = st.s.agentWaiters.take i ++ st.s.agentWaiters.drop (i + 1) ∧
      (∀ o ∈ st.s.owed, o.task ≠ (heldT st i).id → o ∈ (releaseFree st i).s.owed) ∧
      ((releaseFree st i).s.runningAgents = st.s.runningAgents ∨
        (releaseFree st i).s.runningAgents = put st.s.runningAgents
          (occOf st.s (heldT st i) (stepAt (heldT st i) (heldT st i).«at»).1 (heldW st i).claim)
          (fun a b => (compare a.task b.task).then (compare a.place b.place))) ∧
      (((releaseFree st i).s.tasks =
          st.s.tasks.set (heldIdx st i) { heldT st i with wait := "", retroHeldTold := r, state := TaskVerifying } ∧
          (stepAt (heldT st i) (heldT st i).«at»).1.phase = Merging) ∨
       ((releaseFree st i).s.tasks = st.s.tasks.set (heldIdx st i) { heldT st i with wait := "", retroHeldTold := r } ∧
          (stepAt (heldT st i) (heldT st i).«at»).1.phase = Merging ∧
          (heldT st i).pullState = PullRequestMerged ∧ (heldT st i).pullMergedIntoIssueBase = true) ∨
       ((releaseFree st i).s.tasks = st.s.tasks.set (heldIdx st i) { heldT st i with wait := "", retroHeldTold := r } ∧
          ∃ o ∈ (releaseFree st i).s.owed, o.task = (heldT st i).id ∧ o.place = (heldT st i).«at»)) := by
  obtain ⟨hlt, -, hid⟩ := C5Frames.taskIndex_found hf
  obtain ⟨-, r, hH⟩ := heldHold_eq (i := i) hb hr hc hf
  refine ⟨r, ?_⟩
  generalize hY : ({ heldT st i with wait := "", retroHeldTold := r } : Task) = Y at hH
  have hR : (releaseFree st i).s = (enterReady
      { released st i with s.tasks := st.s.tasks.set (heldIdx st i) Y, carry := (heldW st i).start.groupReports } Y
      (stepAt (heldT st i) (heldT st i).«at»).1 (heldW st i).claim (heldW st i).start.movedBack
      (heldW st i).start.report (heldW st i).start.reason default true (heldW st i).start.failed).s := by
    simp only [releaseFree, hH]
    rw [show (st.s.tasks.set (heldIdx st i) Y).getD (heldIdx st i) default = Y from C5Frames.getD_set_self hlt]
  rw [hR]
  have hYid : Y.id = (heldT st i).id := by rw [← hY]
  have hYat : Y.«at» = (heldT st i).«at» := by rw [← hY]
  have hti : taskIndex (st.s.tasks.set (heldIdx st i) Y) Y.id = (heldIdx st i, true) := by
    rw [C5Frames.taskIndex_ids (C5Frames.map_id_set (by rw [hYid])), hYid, hid]
    exact Prod.ext rfl hf
  generalize hH0 : ({ released st i with s.tasks := st.s.tasks.set (heldIdx st i) Y,
    carry := (heldW st i).start.groupReports } : Stepping) = H
  have hHs : H.s = { st.s with
      lastEffect := st.s.lastEffect + 1,
      agentWaiters := st.s.agentWaiters.take i ++ st.s.agentWaiters.drop (i + 1),
      tasks := st.s.tasks.set (heldIdx st i) Y } := by rw [← hH0]; rfl
  have hti' : taskIndex H.s.tasks Y.id = (heldIdx st i, true) := by rw [hHs]; exact hti
  obtain ⟨hK, hW, hO, hRA, hT⟩ := enterReady_agent_spec H Y (stepAt (heldT st i) (heldT st i).«at»).1
    (heldW st i).claim (heldW st i).start.reason (heldW st i).start.movedBack (heldW st i).start.report
    (heldW st i).start.failed hti'
  have hHK : Kept st.s H.s := by rw [hHs]; exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
  have hHt : H.s.tasks = st.s.tasks.set (heldIdx st i) Y := by rw [hHs]
  have hHo : H.s.owed = st.s.owed := by rw [hHs]
  have hHr : H.s.runningAgents = st.s.runningAgents := by rw [hHs]
  have hHw : H.s.agentWaiters = st.s.agentWaiters.take i ++ st.s.agentWaiters.drop (i + 1) := by rw [hHs]
  refine ⟨hHK.trans hK, by rw [hW, hHw], fun o ho hne => hO o (by rw [hHo]; exact ho) (by rw [hYid]; exact hne),
    ?_, ?_⟩
  · rw [occOf_congr _ _ hHK.known hHr hYid hYat, hHr] at hRA
    exact hRA
  · rw [hHt] at hT
    subst hY
    rcases hT with ⟨h1, h2⟩ | ⟨h1, h2, h3, h4⟩ | ⟨h1, h2⟩
    · refine Or.inl ⟨?_, h2⟩
      rw [h1, List.set_set]
    · exact Or.inr (Or.inl ⟨h1, h2, h3, h4⟩)
    · exact Or.inr (Or.inr ⟨h1, h2⟩)

private def memberRelease (st : Stepping) (i : Nat) : Stepping := startMemberWait st (heldIdx st i) i

private theorem memberRelease_spec {st : Stepping} {i : Nat} (hf : (taskIndex st.s.tasks (heldW st i).task).2 = true)
    (hm : memberStanding (heldT st i) (heldW st i).place = true) :
    Kept st.s (memberRelease st i).s ∧ (memberRelease st i).s.tasks = st.s.tasks ∧
      (memberRelease st i).s.agentWaiters = st.s.agentWaiters.take i ++ st.s.agentWaiters.drop (i + 1) ∧
      (∀ o ∈ st.s.owed, o.task ≠ (heldT st i).id → o ∈ (memberRelease st i).s.owed) ∧
      (∀ o ∈ (memberRelease st i).s.runningAgents, o ∈ st.s.runningAgents ∨
        o = occOf st.s (memberView (heldT st i) (heldW st i).place)
          (stepAt (heldT st i) (heldW st i).place).1 (heldW st i).claim) := by
  let t := heldT st i
  let w := heldW st i
  let v := memberView t w.place
  let f : Effect := { (default : Effect) with kind := EffectClose, close := {
    kind := "start", subject := agentWaitSubject st.s.issue w, episode := w.episode, outcome := Core.Started } }
  let b : Stepping := { removeAgentWait (emit st f).2 i with carry := w.start.groupReports }
  let step := (stepAt t w.place).1
  let out := enterReady b v step w.claim w.start.movedBack w.start.report w.start.reason default true w.start.failed
  have hidx : taskIndex b.s.tasks v.id = (heldIdx st i, true) := by
    obtain ⟨-, -, hid⟩ := C5Frames.taskIndex_found hf
    change taskIndex st.s.tasks t.id = _
    rw [hid]
    exact Prod.ext rfl hf
  have hn : step.phase ≠ Merging :=
    (isStepPlace_eq_true (mem_groupOf_isStepPlace (C5Frames.isStepPlace_of_grouped
      (C5Frames.memberStanding_parts hm).2.2.1) (C5Frames.memberStanding_parts hm).2.2.2)).2.2
  have hs : (memberRelease st i).s = out.s := rfl
  rw [hs]
  obtain ⟨hK, hW, hO, hR, hT⟩ := enterReady_agent_spec b v step w.claim w.start.reason w.start.movedBack
    w.start.report w.start.failed hidx
  refine ⟨(show Kept st.s b.s from ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩).trans hK, ?_, hW, hO, ?_⟩
  · rcases hT with ⟨-, h⟩ | ⟨-, h, -⟩ | ⟨h, -⟩
    · exact (hn h).elim
    · exact (hn h).elim
    · exact h
  · intro o ho
    rcases hR with h | h
    · rw [h] at ho; exact Or.inl ho
    · rw [h] at ho; exact mem_put_cases ho

/-! ## Reading a held start -/

/-- A valid held start (`invalidAgentWait`'s rule, `AgentWaitRules.staleWait`): of the generation, its task found by
its id, waiting for its agent at the wait's place or a standing member, its step there the wait's (`WantsWait`). -/
theorem valid_wait {s : State} {w : AgentWaiter} (h : invalidAgentWait s w = "") :
    w.generation = s.generation ∧ (taskIndex s.tasks w.task).2 = true ∧
      (KeepsWaitAt (s.tasks.getD (taskIndex s.tasks w.task).1 default) w.place ∨
        memberStanding (s.tasks.getD (taskIndex s.tasks w.task).1 default) w.place = true) ∧
      WantsWait s (s.tasks.getD (taskIndex s.tasks w.task).1 default) w := by
  rw [← Workflow.staleWait_eq] at h
  unfold staleWait at h
  split at h
  · simp [Core.RunEnd] at h
  · rename_i hg
    rw [taskWithId_eq] at h
    cases hf : (taskIndex s.tasks w.task).2
    · simp [hf, Core.TaskWithdrawn] at h
    · simp only [hf, ↓reduceIte] at h
      split at h
      · simp [Core.EntrySuperseded] at h
      · rename_i hk
        split at h
        · simp [Core.NoLongerWanted] at h
        · rename_i hw
          refine ⟨by simpa using hg, rfl, ?_, ?_⟩
          · by_cases hc : KeepsWaitAt (s.tasks.getD (taskIndex s.tasks w.task).1 default) w.place ∨
                memberStanding (s.tasks.getD (taskIndex s.tasks w.task).1 default) w.place = true
            · exact hc
            · exact absurd hc hk
          · by_cases hc : WantsWait s (s.tasks.getD (taskIndex s.tasks w.task).1 default) w
            · exact hc
            · exact absurd hc hw

theorem valid_wait_of_not_member {s : State} {w : AgentWaiter} (h : invalidAgentWait s w = "")
    (hn : memberStanding (s.tasks.getD (taskIndex s.tasks w.task).1 default) w.place = false) :
    w.generation = s.generation ∧ (taskIndex s.tasks w.task).2 = true ∧
      KeepsWaitAt (s.tasks.getD (taskIndex s.tasks w.task).1 default) w.place ∧
      WantsWait s (s.tasks.getD (taskIndex s.tasks w.task).1 default) w := by
  obtain ⟨hg, hf, hm, hw⟩ := valid_wait h
  rcases hm with hs | hs
  · exact ⟨hg, hf, hs, hw⟩
  · rw [hn] at hs
    cases hs

/-- A held start's validity reads, of the state, its generation, the owner's architect, the tasks' ids and the task of
its id. -/
theorem invalidAgentWait_task {a b : State} (hg : b.generation = a.generation) (ho : b.ownArchitect = a.ownArchitect)
    (hids : b.tasks.map (·.id) = a.tasks.map (·.id)) (w : AgentWaiter)
    (ht : b.tasks.getD (taskIndex a.tasks w.task).1 default = a.tasks.getD (taskIndex a.tasks w.task).1 default) :
    invalidAgentWait b w = invalidAgentWait a w := by
  have hi : taskIndex b.tasks w.task = taskIndex a.tasks w.task := C5Frames.taskIndex_ids hids w.task
  unfold invalidAgentWait claimOf
  rw [hi, hg, ho]
  generalize taskIndex a.tasks w.task = p at ht ⊢
  obtain ⟨ti, ok⟩ := p
  dsimp only at ht ⊢
  rw [ht]

/-- With distinct ids, the task at an index with a task's id is that task. -/
theorem getD_eq_of_id {l : List Task} (hN : (l.map (·.id)).Nodup) {j : Nat} (hj : j < l.length) {u : Task}
    (hu : u ∈ l) (hid : (l.getD j default).id = u.id) : l.getD j default = u := by
  obtain ⟨m, hm, rfl⟩ := List.mem_iff_getElem.mp hu
  have hjm : j = m := by
    have h1 : (l.map (·.id))[j]'(by simpa using hj) = (l.map (·.id))[m]'(by simpa using hm) := by
      simp only [List.getElem_map]
      rw [← hid]
      simp [List.getD_eq_getElem?_getD, hj]
    exact hN.getElem_inj.mp h1
  subst hjm
  simp [List.getD_eq_getElem?_getD, hj]

/-- With distinct ids, two indices of tasks of one id are one. -/
theorem index_eq_of_id {l : List Task} (hN : (l.map (·.id)).Nodup) {j m : Nat} (hj : j < l.length)
    (hm : m < l.length) (hid : (l.getD j default).id = (l.getD m default).id) : j = m := by
  have h1 : (l.map (·.id))[j]'(by simpa using hj) = (l.map (·.id))[m]'(by simpa using hm) := by
    simp only [List.getElem_map]
    simpa [List.getD_eq_getElem?_getD, hj, hm] using hid
  exact hN.getElem_inj.mp h1

/-- Where no occupant names the task, a start of it runs under the agents its line gives the step. -/
theorem startIdentity_none {s : State} {t : Task} (h : ∀ a ∈ s.runningAgents, a.task ≠ t.id) (step : LineStep)
    (claim : String) : startIdentity s t step claim = agentOfStep step claim := by
  unfold startIdentity
  have hn : s.runningAgents.find? (fun o => o.task == t.id && o.place == t.«at» && o.claimAgent != "") = none := by
    rw [List.find?_eq_none]
    intro a ha
    simp [h a ha]
  cases s.runningAgentsKnown <;> simp [hn]

theorem mem_take_succ {α : Type} {l : List α} {k : Nat} {a : α} (h : a ∈ l.take k) : a ∈ l.take (k + 1) := by
  rw [List.take_add_one]
  exact List.mem_append_left _ h

theorem mem_put_cases {α : Type} [Inhabited α] {l : List α} {v y : α} {cmp : α → α → Ordering}
    (h : y ∈ put l v cmp) : y ∈ l ∨ y = v := by
  unfold put at h
  generalize binarySearchFunc l v cmp = r at h
  obtain ⟨i, found⟩ := r
  cases found
  · simp only [Bool.false_eq_true, ↓reduceIte, List.mem_append, List.mem_cons] at h
    rcases h with h | h | h
    · exact Or.inl (List.mem_of_mem_take h)
    · exact Or.inr h
    · exact Or.inl (List.mem_of_mem_drop h)
  · simp only [↓reduceIte] at h
    exact List.mem_or_eq_of_mem_set h

/-! ## The second pass, read from the held start `i` of `t` -/

/-- What the release lemma reads of the state (`Inv` and the case's hypotheses). -/
structure Setup (s : State) (t : Task) (i : Nat) : Prop where
  nodup : (s.tasks.map (·.id)).Nodup
  known : s.runningAgentsKnown = true
  lingers : s.lingers = false
  beneath : s.beneath = []
  resting : s.resting = []
  children : s.openChildren = []
  unheld : ∀ u ∈ s.tasks, u.agentHeldByChildren = false
  waitersFree : ∀ w ∈ s.agentWaiters, w.childrenHeld = false
  occupantsFree : ∀ a ∈ s.runningAgents, a.childrenHeld = false
  noGroupedWait : HeldRelease.NoGroupedTaskAgentWait s
  mem : t ∈ s.tasks
  running : t.state = TaskRunning
  waiting : t.wait = WaitAgent
  held : HeldStart s t i
  noOcc : ∀ a, ¬ OccupantHolds s i a
  noEarlier : ∀ j, ¬ EarlierHolds s i j
  occTasks : ∀ a ∈ s.runningAgents,
    ∃ u ∈ s.tasks, u.id = a.task ∧ (Idle u ∨ u.state = TaskRunning ∧ u.wait = WaitJoin)

/-- The index of `t`'s id. -/
abbrev kt (s : State) (t : Task) : Nat := (taskIndex s.tasks t.id).1

/-- The held starts the first pass keeps. -/
def L1 (s : State) : List AgentWaiter := s.agentWaiters.filter (keepW s)

/-- The place of the held start `i` among those the first pass keeps. -/
def i1 (s : State) (i : Nat) : Nat := ((s.agentWaiters.take i).filter (keepW s)).length

/-- `t` released: running and waiting for nothing with its start owed or its own pull request merged into the issue's
base, or verifying at its merge. -/
def Final (s : State) (t : Task) (b : State) : Prop :=
  ∃ r, (b.tasks.getD (kt s t) default = { t with wait := "", retroHeldTold := r, state := TaskVerifying } ∧
        phaseAt t = Merging) ∨
       (b.tasks.getD (kt s t) default = { t with wait := "", retroHeldTold := r } ∧
        ((∃ o ∈ b.owed, o.task = t.id ∧ o.place = t.«at») ∨
         phaseAt t = Merging ∧ t.pullState = PullRequestMerged ∧ t.pullMergedIntoIssueBase = true))

/-- No running step of another task, not held for its children, holds the agent the held start `i` waits for (an
occupant held for its children holds no agent: `agentRunning`, `Step.lean:39-45`). -/
def Unblocked (s : State) (t : Task) (i : Nat) (b : State) : Prop :=
  ∀ a ∈ b.runningAgents, a.task ≠ t.id → a.childrenHeld = false →
    agentsMatch (heldIdentity s i) ⟨a.agent, a.claimAgent⟩ = false

/-- What the second pass keeps after `k` passes. -/
structure SInv (s : State) (t : Task) (i k : Nat) (b : Stepping × Nat) : Prop where
  waiters : ∃ A, b.1.s.agentWaiters = A ++ (L1 s).drop k ∧ b.2 = A.length ∧ ∀ a ∈ A, a ∈ (L1 s).take k
  kept : Kept s b.1.s
  ids : b.1.s.tasks.map (·.id) = s.tasks.map (·.id)
  tasks : ∀ j, b.1.s.tasks.getD j default = s.tasks.getD j default ∨
    (b.1.s.tasks.getD j default).wait = "" ∧ grouped (b.1.s.tasks.getD j default) = false
  occ : ∀ a ∈ b.1.s.runningAgents,
    ∀ j < b.1.s.tasks.length, (b.1.s.tasks.getD j default).id = a.task → (b.1.s.tasks.getD j default).wait ≠ WaitAgent
  free : ∀ a ∈ b.1.s.runningAgents, a.childrenHeld = false
  status : (k ≤ i1 s i ∧ b.1.s.tasks.getD (kt s t) default = t ∧ Unblocked s t i b.1.s) ∨ Final s t b.1.s

theorem Setup.found {s : State} {t : Task} {i : Nat} (hS : Setup s t i) :
    taskIndex s.tasks t.id = (kt s t, true) ∧ kt s t < s.tasks.length ∧ s.tasks.getD (kt s t) default = t := by
  have hin : t.id ∈ s.tasks.map (·.id) := List.mem_map_of_mem hS.mem
  obtain ⟨hf, hlt, hid⟩ := Workflow.taskIndex_found hin
  refine ⟨Prod.ext rfl hf, hlt, getD_eq_of_id hS.nodup hlt hS.mem hid⟩

theorem Setup.wait {s : State} {t : Task} {i : Nat} (hS : Setup s t i) :
    (s.agentWaiters.getD i default).task = t.id ∧ t.wait = WaitAgent ∧ t.«at» = (s.agentWaiters.getD i default).place ∧
      WantsWait s t (s.agentWaiters.getD i default) := by
  obtain ⟨-, htask, -, -, -, hv, -⟩ := hS.held
  obtain ⟨-, -, ht⟩ := hS.found
  have hn : memberStanding (s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD i default).task).1 default)
      (s.agentWaiters.getD i default).place = false := by
    rw [htask, ht]
    simp [memberStanding, hS.waiting, WaitAgent]
  obtain ⟨-, -, ⟨-, hat, -⟩, hwant⟩ := valid_wait_of_not_member hv hn
  rw [htask, ht] at hat hwant
  exact ⟨htask, hS.waiting, hat, hwant⟩

private theorem Setup.grouped_false {s : State} {t : Task} {i : Nat} (hS : Setup s t i) : grouped t = false :=
  hS.noGroupedWait t hS.mem hS.waiting

private theorem SInv.valid_task_eq {s : State} {t : Task} {i k : Nat} {b : Stepping × Nat} (h : SInv s t i k b)
    {w : AgentWaiter} (hv : invalidAgentWait b.1.s w = "") :
    b.1.s.tasks.getD (taskIndex b.1.s.tasks w.task).1 default =
      s.tasks.getD (taskIndex b.1.s.tasks w.task).1 default := by
  rcases h.tasks (taskIndex b.1.s.tasks w.task).1 with he | ⟨hw, hg⟩
  · exact he
  · rcases (valid_wait hv).2.2.1 with hwait | hm
    · exact ((by decide : WaitAgent ≠ "") (hwait.1.symm.trans hw)).elim
    · simp [memberStanding, hg] at hm

theorem Setup.keep {s : State} {t : Task} {i : Nat} (hS : Setup s t i) : keepW s (s.agentWaiters.getD i default) = true := by
  obtain ⟨-, -, -, -, -, hv, -⟩ := hS.held
  unfold keepW
  rw [hv]
  simp

/-- The held starts the first pass keeps: those before the held start `i`, it, and those after. -/
theorem Setup.L1_split {s : State} {t : Task} {i : Nat} (hS : Setup s t i) :
    L1 s = (s.agentWaiters.take i).filter (keepW s) ++
      s.agentWaiters.getD i default :: (s.agentWaiters.drop (i + 1)).filter (keepW s) := by
  have hi : i < s.agentWaiters.length := hS.held.1
  have hd : s.agentWaiters.drop i = s.agentWaiters.getD i default :: s.agentWaiters.drop (i + 1) := by
    rw [List.drop_eq_getElem_cons hi]; simp [List.getD_eq_getElem?_getD, hi]
  unfold L1
  conv => lhs; rw [← List.take_append_drop i s.agentWaiters, hd]
  rw [List.filter_append, List.filter_cons_of_pos hS.keep]

theorem Setup.i1_lt {s : State} {t : Task} {i : Nat} (hS : Setup s t i) : i1 s i < (L1 s).length := by
  rw [hS.L1_split, i1]; simp

theorem Setup.L1_at {s : State} {t : Task} {i : Nat} (hS : Setup s t i) :
    (L1 s)[i1 s i]'hS.i1_lt = s.agentWaiters.getD i default := by
  simp only [hS.L1_split, i1]
  simp

/-- A held start the first pass kept before the held start `i` is one of the state's before it. -/
theorem Setup.earlier {s : State} {t : Task} {i : Nat} (hS : Setup s t i) {k : Nat} (hk : k ≤ i1 s i)
    {a : AgentWaiter} (ha : a ∈ (L1 s).take k) : ∃ j, j < i ∧ s.agentWaiters.getD j default = a := by
  have ha' : a ∈ (L1 s).take (i1 s i) := (List.take_prefix_take_left hk).subset ha
  rw [hS.L1_split, i1, List.take_left'] at ha'
  · obtain ⟨ha'', -⟩ := List.mem_filter.mp ha'
    obtain ⟨j, hj, hja⟩ := List.mem_iff_getElem.mp ha''
    simp only [List.length_take, List.getElem_take] at hj hja
    refine ⟨j, by omega, ?_⟩
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (by omega)]
    simpa using hja
  · rfl

/-- The second pass starts from what the first left. -/
theorem sinv_zero {s : State} {t : Task} {i : Nat} (hS : Setup s t i) (b : Stepping × Nat)
    (hb : ∃ e, b.1.s = { s with agentWaiters := L1 s, lastEffect := e }) (h2 : b.2 = 0) : SInv s t i 0 b := by
  obtain ⟨e, he⟩ := hb
  obtain ⟨-, -, ht⟩ := hS.found
  have hT : b.1.s.tasks = s.tasks := by rw [he]
  have hR : b.1.s.runningAgents = s.runningAgents := by rw [he]
  refine ⟨⟨[], by rw [he]; simp, by rw [h2]; rfl, by simp⟩, by rw [he]; exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩,
    by rw [hT], fun j => Or.inl (by rw [hT]), ?_, fun a ha => hS.occupantsFree a (hR ▸ ha),
    Or.inl ⟨Nat.zero_le _, by rw [hT, ht], ?_⟩⟩
  · intro a ha
    rw [hR] at ha
    intro j hj hid
    rw [hT] at hj hid ⊢
    obtain ⟨u, hu, huid, hidle⟩ := hS.occTasks a ha
    rw [getD_eq_of_id hS.nodup hj hu (hid.trans huid.symm)]
    rcases hidle with ⟨-, hw⟩ | ⟨-, hw⟩ <;> rw [hw] <;> decide
  · intro a ha hne hch
    rw [hR] at ha
    cases hm : agentsMatch (heldIdentity s i) ⟨a.agent, a.claimAgent⟩
    · rfl
    · exact absurd ⟨ha, by rw [hS.wait.1]; exact hne, hch, hm⟩ (hS.noOcc a)

/-- No occupant of the state names `t`: an occupant's task waits for nothing or for a join. -/
theorem Setup.no_occupant {s : State} {t : Task} {i : Nat} (hS : Setup s t i) : ∀ a ∈ s.runningAgents, a.task ≠ t.id := by
  intro a ha he
  obtain ⟨u, hu, huid, hidle⟩ := hS.occTasks a ha
  obtain ⟨-, hlt, ht⟩ := hS.found
  have hut : u = t := by
    rw [← getD_eq_of_id hS.nodup hlt hu (by rw [ht, huid, he]), ht]
  subst hut
  rcases hidle with ⟨-, hw⟩ | ⟨-, hw⟩ <;> rw [hS.wait.2.1] at hw <;> exact absurd hw (by decide)

/-- Unreleased at its turn, the agent the held start `i` waits for, read in the pass's state, is `heldIdentity s i`. -/
theorem waitAgentOf_eq {s : State} {t : Task} {i : Nat} (hS : Setup s t i) {b : State}
    (hids : b.tasks.map (·.id) = s.tasks.map (·.id)) (ht : b.tasks.getD (kt s t) default = t)
    (hocc : ∀ a ∈ b.runningAgents,
      ∀ j < b.tasks.length, (b.tasks.getD j default).id = a.task → (b.tasks.getD j default).wait ≠ WaitAgent) :
    WaitAgentOf b (s.agentWaiters.getD i default) = heldIdentity s i := by
  obtain ⟨hti, hlt, hst⟩ := hS.found
  obtain ⟨htask, hw, -, -⟩ := hS.wait
  have hlt' : kt s t < b.tasks.length := by rw [SettleFrame.length_of_ids hids]; exact hlt
  have hb : ∀ a ∈ b.runningAgents, a.task ≠ t.id := by
    intro a ha he
    exact hocc a ha (kt s t) hlt' (by rw [ht, he]) (by rw [ht]; exact hw)
  have htib : taskIndex b.tasks (s.agentWaiters.getD i default).task = (kt s t, true) := by
    rw [C5Frames.taskIndex_ids hids, htask, hti]
  unfold WaitAgentOf heldIdentity
  rw [taskWithId_eq, htib]
  have hm : memberStanding t (s.agentWaiters.getD i default).place = false := by
    simp [memberStanding, hS.grouped_false]
  simp only [htask, hti, ht, hst, ↓reduceIte, waitView, hm, Bool.false_eq_true,
    startIdentity_none hb, startIdentity_none hS.no_occupant]

theorem SInv.getD {s : State} {t : Task} {i k : Nat} {b : Stepping × Nat} (h : SInv s t i k b)
    (hk : k < (L1 s).length) : b.1.s.agentWaiters.getD b.2 default = (L1 s)[k] := by
  obtain ⟨A, hA, hidx, -⟩ := h.waiters
  rw [hA, hidx, List.drop_eq_getElem_cons hk]
  exact getD_append_length A _ _

/-- A pass that skips its held start keeps the invariant, where the held start `i` unreleased is not the one it
skips. -/
theorem sinv_skip {s : State} {t : Task} {i k : Nat} {b : Stepping × Nat} (h : SInv s t i k b)
    (hk : k < (L1 s).length)
    (hne : (k ≤ i1 s i ∧ b.1.s.tasks.getD (kt s t) default = t ∧ Unblocked s t i b.1.s) → k < i1 s i) :
    SInv s t i (k + 1) (b.1, b.2 + 1) := by
  obtain ⟨A, hA, hidx, hAm⟩ := h.waiters
  refine ⟨⟨A ++ [(L1 s)[k]], ?_, ?_, ?_⟩, h.kept, h.ids, h.tasks, h.occ, h.free, ?_⟩
  · show b.1.s.agentWaiters = _
    rw [hA, List.drop_eq_getElem_cons hk]
    simp
  · show b.2 + 1 = _
    rw [hidx]; simp
  · intro a ha
    rcases List.mem_append.mp ha with ha | ha
    · exact mem_take_succ (hAm a ha)
    · rw [List.mem_singleton.mp ha]
      exact List.mem_iff_getElem.mpr ⟨k, by simp; omega, by simp⟩
  · rcases h.status with hu | hF
    · exact Or.inl ⟨hne hu, hu.2.1, hu.2.2⟩
    · exact Or.inr hF

/-- A pass that releases its held start keeps the invariant: the held start `i`, unreleased, is released at its turn
or by another held start of its task; no other release puts an occupant of the agent it waits for. -/
theorem sinv_release {s : State} {t : Task} {i k : Nat} {b : Stepping × Nat} (hS : Setup s t i)
    (h : SInv s t i k b) (hk : k < (L1 s).length)
    (hg : (heldW b.1 b.2).generation = s.generation) (hep : (heldW b.1 b.2).episode ≠ 0)
    (hv : invalidAgentWait b.1.s (heldW b.1 b.2) = "") (hre : agentWaitReady b.1.s b.2 = true)
    (hm : memberStanding (heldT b.1 b.2) (heldW b.1 b.2).place = false) :
    SInv s t i (k + 1) (releaseFree b.1 b.2, b.2) := by
  obtain ⟨A, hA, hidx, hAm⟩ := h.waiters
  have hx : heldW b.1 b.2 = (L1 s)[k] := h.getD hk
  obtain ⟨-, hf, ⟨hTw, hTat, -⟩, hwant⟩ := valid_wait_of_not_member hv hm
  obtain ⟨-, hTrun⟩ := ready_running hre
  obtain ⟨hlt', -, -⟩ := C5Frames.taskIndex_found hf
  have hNb : (b.1.s.tasks.map (·.id)).Nodup := by rw [h.ids]; exact hS.nodup
  have hTs : heldT b.1 b.2 = s.tasks.getD (heldIdx b.1 b.2) default := h.valid_task_eq hv
  have hlt0 : heldIdx b.1 b.2 < s.tasks.length := by rw [← SettleFrame.length_of_ids h.ids]; exact hlt'
  have hgT : grouped (heldT b.1 b.2) = false := by
    rw [hTs]
    exact hS.noGroupedWait _ (Rows.getD_mem hlt0) (hTs ▸ hTw)
  obtain ⟨r', hK, hW, hO, hRA, hT⟩ := releaseFree_spec (st := b.1) (i := b.2)
    (h.kept.beneath.trans hS.beneath) (h.kept.resting.trans hS.resting) (h.kept.children.trans hS.children) hf
  have hZ : ∃ Z, (releaseFree b.1 b.2).s.tasks = b.1.s.tasks.set (heldIdx b.1 b.2) Z ∧ Z.wait = "" ∧
      Z.id = (heldT b.1 b.2).id ∧ grouped Z = false := by
    rcases hT with ⟨e, -⟩ | ⟨e, -⟩ | ⟨e, -⟩ <;>
      exact ⟨_, e, rfl, rfl, (grouped_congr rfl rfl).trans hgT⟩
  obtain ⟨Z, hZt, hZw, hZid, hZg⟩ := hZ
  have hlenZ : (releaseFree b.1 b.2).s.tasks.length = b.1.s.tasks.length := by rw [hZt, List.length_set]
  have hgetZ : ∀ j, (releaseFree b.1 b.2).s.tasks.getD j default =
      if j = heldIdx b.1 b.2 then Z else b.1.s.tasks.getD j default := by
    intro j
    rw [hZt]
    split
    · rename_i e; subst e; exact C5Frames.getD_set_self hlt'
    · rename_i e; exact SettleFrame.getD_set_ne e
  have hnoT : ∀ a ∈ b.1.s.runningAgents, a.task ≠ (heldT b.1 b.2).id := fun a ha he =>
    h.occ a ha (heldIdx b.1 b.2) hlt' he.symm hTw
  have hocc : occOf b.1.s (heldT b.1 b.2) (stepAt (heldT b.1 b.2) (heldT b.1 b.2).«at»).1 (heldW b.1 b.2).claim =
      { task := (heldT b.1 b.2).id, place := (heldT b.1 b.2).«at», agent := (heldW b.1 b.2).agent,
        claimAgent := (heldW b.1 b.2).claimAgent, childrenHeld := false } := by
    obtain ⟨-, -, -, hag⟩ := hwant
    obtain ⟨h1, h2, -⟩ := hag hep
    unfold occOf
    rw [startIdentity_none hnoT, hTat, ← h1, ← h2]
  have hRA' : ∀ a ∈ (releaseFree b.1 b.2).s.runningAgents, a ∈ b.1.s.runningAgents ∨
      a = { task := (heldT b.1 b.2).id, place := (heldT b.1 b.2).«at», agent := (heldW b.1 b.2).agent,
            claimAgent := (heldW b.1 b.2).claimAgent, childrenHeld := false } := by
    intro a ha
    rcases hRA with e | e
    · rw [e] at ha; exact Or.inl ha
    · rw [e, hocc] at ha; exact mem_put_cases ha
  obtain ⟨hti, -, -⟩ := hS.found
  have htib : taskIndex b.1.s.tasks t.id = (kt s t, true) := by rw [C5Frames.taskIndex_ids h.ids, hti]
  refine ⟨⟨A, ?_, hidx, fun a ha => mem_take_succ (hAm a ha)⟩, h.kept.trans hK, ?_, ?_, ?_, ?_, ?_⟩
  · show (releaseFree b.1 b.2).s.agentWaiters = _
    rw [hW, hA, hidx, List.drop_eq_getElem_cons hk, remove_append_length]
  · show (releaseFree b.1 b.2).s.tasks.map (·.id) = _
    rw [hZt, C5Frames.map_id_set hZid.symm, h.ids]
  · intro j
    show (releaseFree b.1 b.2).s.tasks.getD j default = _ ∨ _
    rw [hgetZ]
    split
    · exact Or.inr ⟨hZw, hZg⟩
    · exact h.tasks j
  · intro a ha
    show ∀ j < (releaseFree b.1 b.2).s.tasks.length, _
    rcases hRA' a ha with ha' | rfl
    · intro j hj hid
      by_cases hj' : j = heldIdx b.1 b.2
      · simp only [hgetZ, hj', ↓reduceIte] at hid ⊢
        rw [hZw]; decide
      · simp only [hgetZ, hj', ↓reduceIte] at hid ⊢
        exact h.occ a ha' j (by rw [← hlenZ]; exact hj) hid
    · intro j hj hid
      by_cases hj' : j = heldIdx b.1 b.2
      · simp only [hgetZ, hj', ↓reduceIte] at hid ⊢
        rw [hZw]; decide
      · simp only [hgetZ, hj', ↓reduceIte] at hid ⊢
        exact absurd (index_eq_of_id hNb (by rw [← hlenZ]; exact hj) hlt' hid) hj'
  · intro a ha
    rcases hRA' a ha with ha | rfl
    · exact h.free a ha
    · rfl
  · show (k + 1 ≤ i1 s i ∧ (releaseFree b.1 b.2).s.tasks.getD (kt s t) default = t ∧
        Unblocked s t i (releaseFree b.1 b.2).s) ∨ Final s t (releaseFree b.1 b.2).s
    rcases h.status with ⟨hkle, hkt, hU⟩ | ⟨r, ⟨hF, hph⟩ | ⟨hF, hown⟩⟩
    · by_cases hkk : heldIdx b.1 b.2 = kt s t
      · have hT't : heldT b.1 b.2 = t := by
          show b.1.s.tasks.getD (heldIdx b.1 b.2) default = t
          rw [hkk, hkt]
        right
        refine ⟨r', ?_⟩
        rcases hT with ⟨e, hph⟩ | ⟨e, hph, hpr, hmib⟩ | ⟨e, o, ho, hot, hop⟩
        · refine Or.inl ⟨by rw [e, ← hkk, C5Frames.getD_set_self hlt', hT't], ?_⟩
          rw [← hT't]; exact hph
        · refine Or.inr ⟨by rw [e, ← hkk, C5Frames.getD_set_self hlt', hT't], Or.inr ⟨?_, ?_, ?_⟩⟩
          · rw [← hT't]; exact hph
          · rw [← hT't]; exact hpr
          · rw [← hT't]; exact hmib
        · refine Or.inr ⟨by rw [e, ← hkk, C5Frames.getD_set_self hlt', hT't], Or.inl ⟨o, ho, ?_, ?_⟩⟩
          · rw [hot, hT't]
          · rw [hop, hT't]
      · have hklt : k < i1 s i := by
          rcases Nat.lt_or_eq_of_le hkle with hlt | heq
          · exact hlt
          · exfalso
            apply hkk
            subst heq
            have hxw : heldW b.1 b.2 = s.agentWaiters.getD i default := hx.trans hS.L1_at
            show (taskIndex b.1.s.tasks (heldW b.1 b.2).task).1 = _
            rw [hxw, hS.wait.1, htib]
        left
        refine ⟨hklt, by simp only [hgetZ, Ne.symm hkk, ↓reduceIte]; exact hkt, ?_⟩
        intro a ha hne hch
        rcases hRA' a ha with ha' | rfl
        · exact hU a ha' hne hch
        · have hxm : (L1 s)[k] ∈ (L1 s).take (i1 s i) :=
            List.mem_iff_getElem.mpr ⟨k, by simp; omega, by simp⟩
          obtain ⟨j, hj, hjx⟩ := hS.earlier (Nat.le_refl _) hxm
          have hjw : s.agentWaiters.getD j default = heldW b.1 b.2 := hjx.trans hx.symm
          have hjlt : j < s.agentWaiters.length := Nat.lt_trans hj hS.held.1
          have hwm : heldW b.1 b.2 ∈ s.agentWaiters := by
            rw [← hjw, List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hjlt]; exact List.getElem_mem hjlt
          have htie : taskIndex s.tasks (heldW b.1 b.2).task = taskIndex b.1.s.tasks (heldW b.1 b.2).task :=
            (C5Frames.taskIndex_ids h.ids _).symm
          have hfs : (taskIndex s.tasks (heldW b.1 b.2).task).2 = true := by rw [htie]; exact hf
          have hTmem : heldT b.1 b.2 ∈ s.tasks := by
            rw [hTs]; exact (C5Frames.taskIndex_found hfs).2.1 |> fun hm => by rw [htie] at hm; exact hm
          show agentsMatch (heldIdentity s i) ⟨(heldW b.1 b.2).agent, (heldW b.1 b.2).claimAgent⟩ = false
          cases hm : agentsMatch (heldIdentity s i) ⟨(heldW b.1 b.2).agent, (heldW b.1 b.2).claimAgent⟩
          · rfl
          · exfalso
            apply hS.noEarlier j
            unfold EarlierHolds
            rw [hjw, htie]
            refine ⟨hj, hg, hS.waitersFree _ hwm, ?_, hf, by rw [← hTs]; exact hTrun,
              by rw [← hTs]; exact hS.unheld _ hTmem, hm⟩
            rw [← invalidAgentWait_task h.kept.generation h.kept.architect h.ids _ (by rw [htie]; exact hTs)]
            exact hv
    all_goals
      have hkk : heldIdx b.1 b.2 ≠ kt s t := by
        intro e
        have : (heldT b.1 b.2).wait = "" := by
          show (b.1.s.tasks.getD (heldIdx b.1 b.2) default).wait = ""
          rw [e, hF]
        exact absurd (hTw.symm.trans this) (by decide)
      have hget : (releaseFree b.1 b.2).s.tasks.getD (kt s t) default = b.1.s.tasks.getD (kt s t) default := by
        simp only [hgetZ, Ne.symm hkk, ↓reduceIte]
      right
      refine ⟨r, ?_⟩
    · exact Or.inl ⟨hget.trans hF, hph⟩
    · refine Or.inr ⟨hget.trans hF, ?_⟩
      rcases hown with ⟨o, ho, hot, hop⟩ | hmb
      · refine Or.inl ⟨o, hO o ho fun he => hkk ?_, hot, hop⟩
        have hlt : kt s t < b.1.s.tasks.length := by
          rw [SettleFrame.length_of_ids h.ids]; exact hS.found.2.1
        refine index_eq_of_id hNb hlt' hlt ?_
        show (heldT b.1 b.2).id = _
        rw [← he, hot, hF]
      · exact Or.inr hmb

private theorem member_occupant_unblocked {s : State} {t : Task} {i k : Nat} {b : Stepping × Nat}
    (h : SInv s t i k b) (hU : Unblocked s t i b.1.s) (hk : b.1.s.runningAgentsKnown = true)
    (hv : invalidAgentWait b.1.s (heldW b.1 b.2) = "") (hep : (heldW b.1 b.2).episode ≠ 0)
    (hw : agentsMatch (heldIdentity s i) ⟨(heldW b.1 b.2).agent, (heldW b.1 b.2).claimAgent⟩ = false)
    (hd : (heldT b.1 b.2).id ≠ t.id) :
    let w := heldW b.1 b.2
    let u := heldT b.1 b.2
    let o := occOf b.1.s (memberView u w.place) (stepAt u w.place).1 w.claim
    agentsMatch (heldIdentity s i) ⟨o.agent, o.claimAgent⟩ = false := by
  obtain ⟨-, -, -, hwant⟩ := valid_wait hv
  obtain ⟨ha, hc, -⟩ := hwant hep
  let w := heldW b.1 b.2
  let u := heldT b.1 b.2
  let a := heldIdentity s i
  let step := (stepAt u w.place).1
  let v := memberView u w.place
  let I := startIdentity b.1.s v step w.claim
  change agentsMatch a ⟨I.planned, I.claim⟩ = false
  have hplan : I.planned = w.agent := (StartAgent.startIdentity_planned _ _ _ _).trans ha.symm
  rw [hplan]
  simp only [agentsMatch, Bool.or_eq_false] at hw ⊢
  refine ⟨hw.1, ?_⟩
  have hknown : (!b.1.s.runningAgentsKnown) = false := by rw [hk]; rfl
  unfold I startIdentity
  rw [hknown]
  simp only [Bool.false_eq_true, ↓reduceIte]
  cases hfind : b.1.s.runningAgents.find? (fun o => o.task == v.id && o.place == v.«at» && o.claimAgent != "") with
  | none =>
    have hclaim : (agentOfStep step w.claim).claim = w.claimAgent := hc.symm
    simp only [hclaim]
    exact hw.2
  | some old =>
    have hom := List.mem_of_find?_eq_some hfind
    have hid : old.task = u.id := by
      have hp := _root_.List.find?_some hfind
      simp only [Bool.and_eq_true, beq_iff_eq] at hp
      exact hp.1.1
    have ho := hU old hom (hid ▸ hd) (h.free old hom)
    simp only [agentsMatch, Bool.or_eq_false] at ho
    exact ho.2

/-- A member release keeps the ordinary waiting task unchanged and cannot give away its agent. -/
private theorem sinv_member {s : State} {t : Task} {i k : Nat} {b : Stepping × Nat} (hS : Setup s t i)
    (h : SInv s t i k b) (hk : k < (L1 s).length)
    (hg : (heldW b.1 b.2).generation = s.generation) (hep : (heldW b.1 b.2).episode ≠ 0)
    (hv : invalidAgentWait b.1.s (heldW b.1 b.2) = "") (hre : agentWaitReady b.1.s b.2 = true)
    (hm : memberStanding (heldT b.1 b.2) (heldW b.1 b.2).place = true) :
    SInv s t i (k + 1) (memberRelease b.1 b.2, b.2) := by
  obtain ⟨A, hA, hidx, hAm⟩ := h.waiters
  have hf := (valid_wait hv).2.1
  obtain ⟨hlt, hmem, hid⟩ := C5Frames.taskIndex_found hf
  obtain ⟨-, hrun⟩ := ready_running hre
  obtain ⟨-, hwait, hgroup, -⟩ := C5Frames.memberStanding_parts hm
  obtain ⟨hK, ht, hW, hO, hR⟩ := memberRelease_spec hf hm
  have hx : heldW b.1 b.2 = (L1 s)[k] := h.getD hk
  have hN : (b.1.s.tasks.map (·.id)).Nodup := by rw [h.ids]; exact hS.nodup
  have hkl : kt s t < b.1.s.tasks.length := by rw [SettleFrame.length_of_ids h.ids]; exact hS.found.2.1
  have hT := h.valid_task_eq hv
  have hne : heldIdx b.1 b.2 ≠ kt s t := by
    intro he
    have he' : heldT b.1 b.2 = t := by rw [hT]; exact he ▸ hS.found.2.2
    rw [he', hS.grouped_false] at hgroup
    cases hgroup
  have hnever : ∀ j < b.1.s.tasks.length,
      (b.1.s.tasks.getD j default).id = (heldT b.1 b.2).id → (b.1.s.tasks.getD j default).wait ≠ WaitAgent := by
    intro j hj he
    have hj' := index_eq_of_id hN hj hlt he
    subst j
    rw [show (b.1.s.tasks.getD (heldIdx b.1 b.2) default).wait = "" from hwait]
    decide
  refine ⟨⟨A, ?_, hidx, fun a ha => mem_take_succ (hAm a ha)⟩, h.kept.trans hK, by rw [ht, h.ids],
    fun j => by rw [ht]; exact h.tasks j, ?_, ?_, ?_⟩
  · show (memberRelease b.1 b.2).s.agentWaiters = _
    rw [hW, hA, hidx, List.drop_eq_getElem_cons hk, remove_append_length]
  · intro o ho
    change ∀ j < (memberRelease b.1 b.2).s.tasks.length, _
    rw [ht]
    rcases hR o ho with ho | rfl
    · exact h.occ o ho
    · exact hnever
  · intro o ho
    rcases hR o ho with ho | rfl
    · exact h.free o ho
    · rfl
  · rcases h.status with ⟨hle, hkt, hU⟩ | ⟨r, ⟨hF, hph⟩ | ⟨hF, hOwe⟩⟩
    · have hklt : k < i1 s i := by
        rcases Nat.lt_or_eq_of_le hle with hlt | hEq
        · exact hlt
        · subst k
          have hi := (C5Frames.taskIndex_ids h.ids t.id).trans hS.found.1
          have hw : (heldW b.1 b.2).task = t.id := by rw [hx, hS.L1_at, hS.wait.1]
          exact (hne (by unfold heldIdx; rw [hw, hi])).elim
      have hd : (heldT b.1 b.2).id ≠ t.id := by
        intro he
        exact hne (index_eq_of_id hN hlt hkl (by rw [hkt]; exact he))
      have hno : agentsMatch (heldIdentity s i) ⟨(heldW b.1 b.2).agent, (heldW b.1 b.2).claimAgent⟩ = false := by
        apply Bool.eq_false_iff.mpr
        intro hyes
        have hwMem : (heldW b.1 b.2) ∈ (L1 s).take (i1 s i) :=
          List.mem_iff_getElem.mpr ⟨k, by simp; omega, by simp [hx]⟩
        obtain ⟨j, hj, hjx⟩ := hS.earlier (Nat.le_refl _) hwMem
        have hsIdx := C5Frames.taskIndex_ids h.ids (heldW b.1 b.2).task
        have hjl : j < s.agentWaiters.length := Nat.lt_trans hj hS.held.1
        have hjmem : heldW b.1 b.2 ∈ s.agentWaiters := by rw [← hjx]; exact Rows.getD_mem hjl
        have htOld : s.tasks.getD (taskIndex s.tasks (heldW b.1 b.2).task).1 default ∈ s.tasks := by
          obtain ⟨-, ht', -⟩ := C5Frames.taskIndex_found (show (taskIndex s.tasks (heldW b.1 b.2).task).2 = true by
            rw [← hsIdx]; exact hf)
          exact ht'
        apply hS.noEarlier j
        unfold EarlierHolds
        rw [hjx, ← hsIdx]
        refine ⟨hj, hg, hS.waitersFree _ hjmem, ?_, hf, ?_, ?_, hyes⟩
        · exact (invalidAgentWait_task h.kept.generation h.kept.architect h.ids _ (by rw [← hsIdx]; exact hT)).symm.trans hv
        · rw [hsIdx, ← hT]
          exact hrun
        · rw [hsIdx]
          exact hS.unheld _ htOld
      left
      refine ⟨hklt, by rw [ht]; exact hkt, ?_⟩
      intro o ho hneO hheld
      rcases hR o ho with ho | rfl
      · exact hU o ho hneO hheld
      · exact member_occupant_unblocked h hU (h.kept.known.trans hS.known) hv hep hno hd
    · exact Or.inr ⟨r, Or.inl ⟨by rw [ht]; exact hF, hph⟩⟩
    · right
      refine ⟨r, Or.inr ⟨by rw [ht]; exact hF, ?_⟩⟩
      rcases hOwe with ⟨o, ho, hot, hop⟩ | hmb
      · refine Or.inl ⟨o, hO o ho ?_, hot, hop⟩
        intro he
        exact hne (index_eq_of_id hN hlt hkl (by rw [← he, hot, hF]))
      · exact Or.inr hmb

/-- At its turn, unreleased, the held start `i` is valid and may start. -/
theorem sinv_ready {s : State} {t : Task} {i : Nat} {b : Stepping × Nat} (hS : Setup s t i)
    (h : SInv s t i (i1 s i) b) (hkt : b.1.s.tasks.getD (kt s t) default = t) (hU : Unblocked s t i b.1.s) :
    heldW b.1 b.2 = s.agentWaiters.getD i default ∧ invalidAgentWait b.1.s (heldW b.1 b.2) = "" ∧
      agentWaitReady b.1.s b.2 = true := by
  have hx : heldW b.1 b.2 = s.agentWaiters.getD i default := (h.getD hS.i1_lt).trans hS.L1_at
  obtain ⟨hti, -, hst⟩ := hS.found
  obtain ⟨htask, -, -, -⟩ := hS.wait
  obtain ⟨-, -, -, -, -, hv0, hch0⟩ := hS.held
  have htib : taskIndex b.1.s.tasks t.id = (kt s t, true) := by rw [C5Frames.taskIndex_ids h.ids, hti]
  have hinv : invalidAgentWait b.1.s (s.agentWaiters.getD i default) = "" := by
    rw [invalidAgentWait_task h.kept.generation h.kept.architect h.ids _ (by rw [htask, hti]; exact hkt.trans hst.symm)]
    exact hv0
  refine ⟨hx, by rw [hx]; exact hinv, ?_⟩
  rw [← waitReady_iff]
  obtain ⟨A, hA, hidx, hAm⟩ := h.waiters
  have hgw : b.1.s.agentWaiters.getD b.2 default = s.agentWaiters.getD i default := hx
  unfold WaitReady
  rw [hgw]
  refine ⟨?_, hch0, ?_, ?_, ?_⟩
  · rw [taskWithId_any, htask, htib]
    dsimp only
    rw [hkt]
    simp [hS.running, hS.unheld t hS.mem]
  · unfold RunsUnder
    simp only [h.kept.known, hS.known, ↓reduceIte]
    rintro ⟨o, ho, hne, hch, hsame⟩
    rw [waitAgentOf_eq hS h.ids hkt h.occ, sameAgent_iff] at hsame
    rw [htask] at hne
    rw [hU o ho hne hch] at hsame
    exact absurd hsame (by decide)
  · unfold MemberHolds
    rw [taskWithId_eq, htask, htib]
    simp [hkt, memberStanding, hS.grouped_false]
  · intro e he hge hche hste hany hsame
    rw [hA, hidx, List.take_left' rfl] at he
    obtain ⟨j, hj, hje⟩ := hS.earlier (Nat.le_refl _) (hAm e he)
    rw [staleWait_eq] at hste
    obtain ⟨-, hfe, -⟩ := valid_wait hste
    rw [taskWithId_any] at hany
    have hUe : b.1.s.tasks.getD (taskIndex b.1.s.tasks e.task).1 default =
        s.tasks.getD (taskIndex b.1.s.tasks e.task).1 default := by
      exact h.valid_task_eq hste
    rw [waitAgentOf_eq hS h.ids hkt h.occ, sameAgent_iff] at hsame
    have htie : taskIndex s.tasks e.task = taskIndex b.1.s.tasks e.task := (C5Frames.taskIndex_ids h.ids e.task).symm
    simp only [Bool.and_eq_true, beq_iff_eq, Bool.not_eq_true'] at hany
    apply hS.noEarlier j
    unfold EarlierHolds
    rw [hje, htie]
    refine ⟨hj, hge.trans h.kept.generation, hche, ?_, hfe, by rw [← hUe]; exact hany.2.1, by rw [← hUe]; exact hany.2.2,
      hsame⟩
    rw [← invalidAgentWait_task h.kept.generation h.kept.architect h.ids e (by rw [htie]; exact hUe)]
    exact hste

/-- Each pass of the second loop keeps the invariant. -/
theorem sinv_step {s : State} {t : Task} {i k : Nat} {b : Stepping × Nat} (hS : Setup s t i) (h : SInv s t i k b)
    (hk : k < (L1 s).length) : SInv s t i (k + 1) (startStep s.generation b) := by
  unfold startStep
  split
  · rename_i hc
    refine sinv_skip h hk fun ⟨hkle, hkt, hU⟩ => ?_
    rcases Nat.lt_or_eq_of_le hkle with hlt | heq
    · exact hlt
    · exfalso
      subst heq
      obtain ⟨hx, hv, hre⟩ := sinv_ready hS h hkt hU
      have hep : (b.1.s.agentWaiters.getD b.2 default).episode ≠ 0 := by
        show (heldW b.1 b.2).episode ≠ 0
        rw [hx]; exact hS.held.2.2.2.2.1
      have hg : (b.1.s.agentWaiters.getD b.2 default).generation = s.generation := by
        show (heldW b.1 b.2).generation = _
        rw [hx]; exact hS.held.2.2.2.1
      have hv' : invalidAgentWait b.1.s (b.1.s.agentWaiters.getD b.2 default) = "" := hv
      have e1 : ((b.1.s.agentWaiters.getD b.2 default).episode == 0) = false := beq_eq_false_iff_ne.mpr hep
      have e2 : ((b.1.s.agentWaiters.getD b.2 default).generation != s.generation) = false := by
        rw [hg]; exact bne_self_eq_false _
      have e3 : (invalidAgentWait b.1.s (b.1.s.agentWaiters.getD b.2 default) != "") = false := by rw [hv']; rfl
      rw [e1, e2, e3, hre] at hc
      simp at hc
  · rename_i hc
    simp only [Bool.or_eq_true, beq_iff_eq, bne_iff_ne, ne_eq, Bool.not_eq_true', not_or, Decidable.not_not,
      Bool.not_eq_false] at hc
    obtain ⟨⟨⟨⟨hep, hg⟩, hv⟩, -⟩, hre⟩ := hc
    have hf : (taskIndex b.1.s.tasks (heldW b.1 b.2).task).2 = true := (valid_wait hv).2.1
    by_cases hm : memberStanding (heldT b.1 b.2) (heldW b.1 b.2).place = true
    · rw [if_pos hm]
      exact sinv_member hS h hk hg hep hv hre hm
    · have hmf := Bool.eq_false_iff.mpr hm
      have hh := (heldHold_eq (h.kept.beneath.trans hS.beneath) (h.kept.resting.trans hS.resting)
        (h.kept.children.trans hS.children) hf).1
      simp only [hmf, hh, Bool.false_eq_true, ↓reduceIte]
      exact sinv_release hS h hk hg hep hv hre hmf

theorem sinv_iter {s : State} {t : Task} {i : Nat} (hS : Setup s t i) {b0 : Stepping × Nat}
    (h0 : SInv s t i 0 b0) : ∀ k, k ≤ (L1 s).length → SInv s t i k (iter (startStep s.generation) k b0)
  | 0, _ => h0
  | k + 1, hk => by
    rw [iter_succ']
    exact sinv_step hS (sinv_iter hS h0 k (Nat.le_of_succ_le hk)) hk

/-- **The close's `AgentAvailable` releases the held start nothing blocks**: the task at its index is released, the
fields the pass reads kept, the tasks' ids kept. -/
theorem release_loop (s : State) (at_ : Core.Time) (t : Task) (i : Nat) (hS : Setup s t i) :
    Final s t (agentAvailable s at_ s.generation none).1 ∧ Kept s (agentAvailable s at_ s.generation none).1 ∧
      (agentAvailable s at_ s.generation none).1.tasks.map (·.id) = s.tasks.map (·.id) := by
  rw [agentAvailable_iter s at_ hS.lingers]
  obtain ⟨e, he⟩ := moot_result s ({ s, effects := [], «at» := at_ }, 0) rfl rfl
  have hL : (iter mootStep s.agentWaiters.length ({ s, effects := [], «at» := at_ }, 0)).1.s.agentWaiters = L1 s := by
    rw [he]; rfl
  rw [hL]
  have h0 : SInv s t i 0 ((iter mootStep s.agentWaiters.length ({ s, effects := [], «at» := at_ }, 0)).1, 0) :=
    sinv_zero hS _ ⟨e, he⟩ rfl
  have hN := sinv_iter hS h0 (L1 s).length (Nat.le_refl _)
  refine ⟨?_, hN.kept, hN.ids⟩
  rcases hN.status with ⟨hle, -⟩ | hF
  · exact absurd hS.i1_lt (Nat.not_lt.mpr hle)
  · exact hF

end Release

open Release in
/-- **M2, the release of a held start nothing blocks.** Where the invariant holds, `t` runs and waits for its agent
on its held start `i`, and no occupant of the running steps and no earlier held start holds that agent
(`OccupantHolds`, `EarlierHolds`: the case M2 with no blocker), the close's `AgentAvailable` at the issue's generation
releases `t`: the task at its index, of its id, place and line, waits for nothing, and is verifying at its merge
(finished), or runs with its start owed (M1) or with its own pull request already merged into another issue's branch
(M7 `mergedIntoIssueBase`); no held start of it stands. The release is `t`'s own held start's, or that of an earlier
held start of the same task. `Occupants` gives that no occupant names a task that waits for its agent, which the proof
needs (`HeldOccupantCx`). -/
theorem held_releases (s : State) (at_ : Core.Time) (t : Task) (i : Nat) (hI : Inv s) (ht : t ∈ s.tasks)
    (hrun : t.state = TaskRunning) (hwait : t.wait = WaitAgent) (hH : HeldStart s t i) (hO : ∀ a, ¬ OccupantHolds s i a)
    (hE : ∀ j, ¬ EarlierHolds s i j) :
    let s' := (step s (NewAgentAvailable at_ s.generation)).1
    let t' := s'.tasks.getD (taskIndex s.tasks t.id).1 default
    t' ∈ s'.tasks ∧ t'.id = t.id ∧ t'.«at» = t.«at» ∧ t'.line = t.line ∧ t'.wait = "" ∧
      (t'.state = TaskVerifying ∧ Finished t' = true ∨
        t'.state = TaskRunning ∧ (StartOwed s' t' ∨
          phaseAt t' = Merging ∧ t'.pullState = PullRequestMerged ∧
            t'.pullMergedIntoIssueBase = true)) ∧
      ∀ j, ¬ HeldStart s' t' j := by
  intro s' t'
  have hng := hI.1.members.2.2.2
  obtain ⟨⟨⟨hN, -, -⟩, hk, -⟩, ⟨hl, hb, hr, hc, hu, hw, ho⟩, -, ⟨-, hocc⟩⟩ := hI
  have hS : Setup s t i :=
    { nodup := hN, known := hk, lingers := hl, beneath := hb, resting := hr, children := hc,
      unheld := fun v hv => (hu v hv).2.2.2, waitersFree := hw, occupantsFree := ho, noGroupedWait := hng,
      mem := ht, running := hrun, waiting := hwait, held := hH, noOcc := hO, noEarlier := hE,
      occTasks := fun a ha => by
        obtain ⟨v, hv, h1, h2⟩ := hocc a ha
        exact ⟨v, hv, h1, h2.imp (fun h => h.1) id⟩ }
  have hstep : s' = (agentAvailable s at_ s.generation none).1 := by
    show (step s (NewAgentAvailable at_ s.generation)).1 = _
    simp [step, NewAgentAvailable, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable]
  obtain ⟨hF, hK, hids⟩ := release_loop s at_ t i hS
  rw [← hstep] at hF hK hids
  obtain ⟨hti, hlt, -⟩ := hS.found
  have hlt' : kt s t < s'.tasks.length := by rw [SettleFrame.length_of_ids hids]; exact hlt
  have hmem : t' ∈ s'.tasks := by
    show s'.tasks.getD (kt s t) default ∈ s'.tasks
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hlt']; exact List.getElem_mem hlt'
  have hti' : taskIndex s'.tasks t.id = (kt s t, true) := by rw [C5Frames.taskIndex_ids hids, hti]
  have hph : ∀ r, phaseAt { t with wait := "", retroHeldTold := r } = phaseAt t := fun _ => rfl
  -- no held start of a task of `t`'s id that waits for nothing
  have hnone : t'.id = t.id → t'.wait = "" → grouped t' = false → ∀ j, ¬ HeldStart s' t' j := by
    intro hid hw0 hg0 j hj
    obtain ⟨-, htask, -, -, -, hv, -⟩ := hj
    have hm : memberStanding (s'.tasks.getD (taskIndex s'.tasks (s'.agentWaiters.getD j default).task).1 default)
        (s'.agentWaiters.getD j default).place = false := by
      rw [htask, hid, hti']
      change memberStanding t' _ = false
      simp [memberStanding, hg0]
    obtain ⟨-, -, ⟨hwa, -, -⟩, -⟩ := valid_wait_of_not_member hv hm
    rw [htask, hid, hti'] at hwa
    exact absurd (hwa.symm.trans hw0) (by decide)
  obtain ⟨r, ⟨hT, -⟩ | ⟨hT, hown⟩⟩ := hF
  · have e : t' = { t with wait := "", retroHeldTold := r, state := TaskVerifying } := hT
    refine ⟨hmem, by rw [e], by rw [e], by rw [e], by rw [e], Or.inl ⟨by rw [e], by rw [e]; rfl⟩,
      hnone (by rw [e]) (by rw [e]) (by rw [e]; exact (grouped_congr rfl rfl).trans hS.grouped_false)⟩
  · have e : t' = { t with wait := "", retroHeldTold := r } := hT
    refine ⟨hmem, by rw [e], by rw [e], by rw [e], by rw [e], Or.inr ⟨by rw [e]; exact hrun, ?_⟩,
      hnone (by rw [e]) (by rw [e]) (by rw [e]; exact (grouped_congr rfl rfl).trans hS.grouped_false)⟩
    rcases hown with ⟨o, ho, hot, hop⟩ | ⟨hm, hpr, hmib⟩
    · exact Or.inl ⟨o, ho, by rw [e]; exact hot, by rw [e]; exact hop⟩
    · exact Or.inr ⟨by rw [e, hph]; exact hm, by rw [e]; exact hpr, by rw [e]; exact hmib⟩

/-- **M2 is a move**: under `held_releases`' hypotheses, after the close's `AgentAvailable` the task of `t`'s id is
finished or has a next move (M1, or M7 where the notice owed reaches its recipient). -/
theorem held_moves (reaches : Notice → Prop) (s : State) (at_ : Core.Time) (t : Task) (i : Nat) (hI : Inv s)
    (ht : t ∈ s.tasks) (hrun : t.state = TaskRunning) (hwait : t.wait = WaitAgent) (hH : HeldStart s t i)
    (hO : ∀ a, ¬ OccupantHolds s i a)
    (hE : ∀ j, ¬ EarlierHolds s i j)
    (hreach : ∀ u n, NoticeOwed (step s (NewAgentAvailable at_ s.generation)).1 u n → reaches n) :
    let s' := (step s (NewAgentAvailable at_ s.generation)).1
    let t' := s'.tasks.getD (taskIndex s.tasks t.id).1 default
    Finished t' = true ∨ NextMove reaches s' t' := by
  intro s' t'
  obtain ⟨-, -, -, -, hw, hcase, -⟩ := held_releases s at_ t i hI ht hrun hwait hH hO hE
  rcases hcase with ⟨-, hf⟩ | ⟨hr, hown | ⟨hm, hpr, hmib⟩⟩
  · exact Or.inl hf
  · exact Or.inr (NextMove.owed ⟨hr, hw⟩ hown)
  · exact Or.inr (NextMove.notice _ (NoticeOwed.mergedIntoIssueBase ⟨hr, hw⟩ hm hpr hmib)
      (hreach _ _ (NoticeOwed.mergedIntoIssueBase ⟨hr, hw⟩ hm hpr hmib)))

/-! ## The occupant held for its children: outside the invariant

`cx`: tasks `u` and `t` wait for their agents (`u`'s implementer on claim `cu`, `t`'s reviewer on claim `ct`), on held
starts 0 and 1, and `u`'s running step is recorded held for its children under the claim agent `ct`. `t`'s held start
has no blocker (the occupant is held for its children, and `u`'s held start records claim agent `cu`), yet the close's
`AgentAvailable` releases `u` first, whose entry records `u`'s occupant under the stored claim agent `ct`
(`startIdentity`), and that occupant holds `t`'s agent: `t` still waits for it. Before LEGION's decision 11 of
2026-12-18 08:34Z `Occupants` read only occupants not held for children, so `cx` kept `Inv` and `held_releases` needed a
hypothesis that no occupant is held for its children. `Occupants` now reads every occupant (the loader never hands one
held for its children: `record/record_holds.go:341-347`), so `cx`, which keeps every other part of `Inv` (`cx_kept`),
is outside it in `Occupants` alone (`cx_unreleased`). The control (`control`, no occupant) keeps `Inv` and releases
both (`control_released`). -/

namespace HeldOccupantCx

def stepU : LineStep := { (default : LineStep) with phase := Implementing, role := Implementer, claim := "cu" }
def stepT : LineStep := { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "ct" }
def u : Task := { (default : Task) with id := "u", line := [stepU], «at» := 1, state := TaskRunning, wait := WaitAgent }
def t : Task := { (default : Task) with id := "t", line := [stepT], «at» := 1, state := TaskRunning, wait := WaitAgent }

/-- The held start of `x` at place 1 on `step`, episode `ep`. -/
def waitOf (x : Task) (step : LineStep) (ep : Int64) : AgentWaiter :=
  { (default : AgentWaiter) with
    generation := 3, task := x.id, place := 1, role := step.role, claim := step.claim, agent := "",
    claimAgent := step.claim, episode := ep, childrenHeld := false,
    start := { (default : Owe) with task := x.id, place := 1, role := step.role, claim := step.claim,
                                    phase := step.phase } }

/-- `u`'s running step, held for its children, recorded under the claim agent `ct`, `t`'s step's claim. -/
def heldOcc : AgentOccupant := { task := "u", place := 1, agent := "", claimAgent := "ct", childrenHeld := true }

def cx : State :=
  { (default : State) with
    issue := "LEG-1", generation := 3, tasks := [u, t], runningAgentsKnown := true,
    agentWaiters := [waitOf u stepU 1, waitOf t stepT 2], runningAgents := [heldOcc] }

/-- `cx` with no occupant. -/
def control : State := { cx with runningAgents := [] }

/-- The state meets the loader contract, its ledger, and the non-occupant clauses of `NoHolds`. -/
theorem cx_kept : Contract cx ∧ NoHolds { cx with runningAgents := [] } ∧ Ledger [] cx := by
  refine ⟨by
    unfold Contract
    refine ⟨?_, ?_, ?_, ⟨fun _ => 0, ?_⟩, ?_⟩ <;> (try unfold MemberContract) <;> decide +kernel,
    by unfold NoHolds; decide +kernel, ?_⟩
  intro x hx
  have hx' : x = u ∨ x = t := by simpa [cx] using hx
  rcases hx' with rfl | rfl
  · refine ⟨by decide, fun _ _ => ⟨0, by decide +kernel⟩, fun _ => ⟨by decide, by decide, by decide, by decide,
      by decide, by decide, fun h => absurd h.2 (by decide), fun h => absurd h.2 (by decide),
      fun _ _ => ⟨0, by decide +kernel⟩⟩⟩
  · refine ⟨by decide, fun _ _ => ⟨1, by decide +kernel⟩, fun _ => ⟨by decide, by decide, by decide, by decide,
      by decide, by decide, fun h => absurd h.2 (by decide), fun h => absurd h.2 (by decide),
      fun _ _ => ⟨1, by decide +kernel⟩⟩⟩

/-- The control keeps the invariant: it is `cx` without its occupant. -/
theorem control_inv : Inv control :=
  ⟨by
    unfold Contract
    refine ⟨?_, ?_, ?_, ⟨fun _ => 0, ?_⟩, ?_⟩ <;> (try unfold MemberContract) <;> decide +kernel,
    cx_kept.2.1, cx_kept.2.2, by unfold Occupants; decide +kernel⟩

/-- **`cx` is outside the invariant in `Occupants` alone**: it keeps the contract, no hold and every task's history
(`cx_kept`), but its occupant names `u`, which waits for its agent, and `Occupants` now reads every occupant (before
LEGION's decision 11 it skipped this one, held for its children, and `cx` kept `Inv`). `t`'s held start has no blocker,
and after `AgentAvailable` at the generation `t` (index 1) still waits for its agent: the state `held_releases` would
fail on, which `Inv` now excludes. -/
theorem cx_unreleased :
    Contract cx ∧ NoHolds { cx with runningAgents := [] } ∧ Ledger [] cx ∧ ¬ NoHolds cx ∧ ¬ Occupants cx ∧
      ¬ Inv cx ∧ HeldStart cx t 1 ∧
      (∀ a, ¬ OccupantHolds cx 1 a) ∧ (∀ j, ¬ EarlierHolds cx 1 j) ∧
      ((step cx (NewAgentAvailable 300 cx.generation)).1.tasks.getD 1 default).wait = WaitAgent := by
  have hocc : ¬ Occupants cx := by unfold Occupants; decide +kernel
  refine ⟨cx_kept.1, cx_kept.2.1, cx_kept.2.2, by decide +kernel, hocc, fun h => hocc h.2.2.2,
    by decide +kernel, fun a h => ?_, fun j h => ?_, by decide +kernel⟩
  · have hm : a = heldOcc := by simpa [cx] using h.1
    subst hm
    exact absurd h.2.2.1 (by decide)
  · have hj : j = 0 := by have := h.1; omega
    subst hj
    exact absurd h (by decide +kernel)

/-- The control: with no occupant the state keeps the invariant, `t`'s held start has no blocker, and `AgentAvailable`
releases `t` (`held_releases` applies). -/
theorem control_released :
    Inv control ∧ HeldStart control t 1 ∧ (∀ a, ¬ OccupantHolds control 1 a) ∧
      (∀ j, ¬ EarlierHolds control 1 j) ∧
      ((step control (NewAgentAvailable 300 control.generation)).1.tasks.getD 1 default).wait = "" := by
  refine ⟨control_inv, by decide +kernel, fun a h => ?_, fun j h => ?_, by decide +kernel⟩
  · have : a ∈ ([] : List AgentOccupant) := h.1
    simp at this
  · have hj : j = 0 := by have := h.1; omega
    subst hj
    exact absurd h (by decide +kernel)

end HeldOccupantCx

/--
info: 'Workflow.Progress.held_releases' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms held_releases
/--
info: 'Workflow.Progress.held_moves' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms held_moves
/--
info: 'Workflow.Progress.HeldOccupantCx.cx_unreleased' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms HeldOccupantCx.cx_unreleased
/--
info: 'Workflow.Progress.HeldOccupantCx.control_released' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms HeldOccupantCx.control_released

end Progress
end Workflow
