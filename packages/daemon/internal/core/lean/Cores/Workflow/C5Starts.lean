import Cores.Workflow.C5Answers
import Cores.Workflow.C5Settle
import Cores.Workflow.C5Queue
import Cores.Workflow.Rows.EnterExact

/-!
# C5 for a held start: it leaves `AgentWaiters` only where the step ends it

R7 and `doc.go:308-312`: an obligation ends at its close or at its moot; `doc.go:109-110`: "The runner keeps a
core-owned await_agent until its Close or Moot". The acceptance worker's review (`infra-6532/accept-core` e1dda6a7,
`AwaitAcceptForgets` and `AwaitMoveForgets`) planted steps that drop another task's held start on an entry path,
with no close and no moot, and C5 as it stood accepted them: every statement of the entry said what a step may emit,
none which held starts it may forget.

`HeldStartsKept` (`held_starts_kept`) states the rule over a step function: at every event, a core-owned held start
(episode above 0) of the input that the output no longer holds as it was is ended by the step: its `Moot`, or its
`Close` `started`, as a start, of its subject and episode (`EndsStart`), is among the step's effects. "As it was"
(`HeldAs`) allows one write, and only where the step holds a start of that episode (an `await_agent` of that id
among its effects): the input a return of attested work failed, which the step records in the start the input's entry
held (its `Failed`, doc.go's `await_agent`; `setAgentWaitFailure`, `Step.lean`). A start that leaves, a start whose
task, place, role, claim, agents, episode, since or payload the step rewrites, and a start whose failed input it
rewrites without holding that start, must be ended. The statement implies the reading by episode (no held start of the
output carries the episode). It assumes the runner's id contract (`HeldStartsKept`'s note): every held start's episode
is at or below the input's `LastEffect` (`Rows.IdsBelow`), and the ids the step mints do not wrap past the largest
Int64. Without either, a return that runs a task again with a fresh agent marks fresh another task's held start of
the episode it mints (`held_starts_need_ids_below`, `held_starts_need_no_wrap`).

The proof is a frame, `KeepsStarts a b`: `b` keeps `a`'s issue and every effect of `a` (up to the failed input and the
fresh mark an owe may carry, `strip`), ends every held start of `a` it no longer holds as it was up to a return's marks
(`HeldAsF`: its failed input and fresh mark may change where an `await_agent` among the effects holds its episode),
and numbers the effects it adds after `a`'s, one after another from its allocator (`IdChain`). The functions of the copy
that write `AgentWaiters` keep it by their own lemmas: `removeAgentWait` after the emit of its end
(`KeepsStarts.endAt`, as `mootAgentWait` and `agentAvailable`'s start do), `mootAgentTask` (by `mootAgentTask_spec`),
`waitAgent` (which adds), and `setAgentWaitFailure` and `setAgentWaitFresh` (which write in place the start of an
`await_agent` among the effects, `KeepsStarts.setAt`; through `markAgentWait` and the return's trace,
`returnAttested_input_trace`, and through the episode `oweFreshFrom` finds, `oweFreshFrom_waited`). `keeps_step`
carries the frame through every other function by the head of each term of its body, as `adds_step`
(`C5Settle.lean`) carries `AddsOwes`. Under the id contract the step's effects are numbered above `LastEffect`
without wrapping (`idChain_above`), so no `await_agent` of the step holds an episode of the input, and a held start
held as it was up to a return's marks is held as it was (`held_of_heldF`).

`Cores/Acceptance/Workflow/AwaitAcceptForgetsClosed.lean` and `AwaitMoveForgetsClosed.lean` refute the statement
with the worker's three planted steps, and `AwaitAcceptForgetsClosed.refutes_rewrite` with a step that keeps the held
start's episode but rewrites the start; each planted input keeps the id contract.

The same frame carries the queue's order (`WaitersKeepOrder`, `C5Queue.lean`, `doc.go:108-109`): `KeepsStarts a b`
also says that `b` holds its held starts in order by (Since, Task, Episode) where `a` holds them so. A removal keeps
the order, the failed input written in place keeps each start's Since, task and episode, and `waitAgent`'s insert is
`put_waitersOrdered`. `waiters_keep_order` proves the rule of the copy; `Faults/QueueReversed.lean` refutes it with a
step that reverses the queue, which meets `HeldStartsKept`, `StartPointRule` and `AgentAvailableRule`.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

/-- `f` ends the held start `w` of the issue `issue`: its `Moot`, or its `Close` `started`, as a start, of `w`'s
subject and episode. -/
def EndsStart (f : Effect) (issue : String) (w : AgentWaiter) : Prop :=
  f.kind = EffectMoot ∧ f.moot.kind = "start" ∧ f.moot.subject = agentWaitSubject issue w ∧
    f.moot.episode = w.episode ∨
  f.kind = EffectClose ∧ f.close.kind = "start" ∧ f.close.subject = agentWaitSubject issue w ∧
    f.close.episode = w.episode ∧ f.close.outcome = Core.Started

/-- `x` is the held start `w` as it was: `w` itself, or `w` with only the failed input in its start changed where
`effs` hold a start of `w`'s episode (an `await_agent` of that id). -/
def HeldAs (effs : List Effect) (x w : AgentWaiter) : Prop :=
  x = w ∨ x = { w with start.failed := x.start.failed } ∧ ∃ g ∈ effs, g.kind = EffectAwaitAgent ∧ g.id = w.episode

/-- C5 for a held start (R7, `doc.go:308-312` and `109-110`): at every event, a core-owned held start of the input
(episode above 0) that the output no longer holds as it was (`HeldAs`) is ended by the step: its `Moot`, or its
`Close` `started`, as a start, of its subject and episode, is among the step's effects.

The statement assumes the runner's id contract, under which the `await_agent` a return mints (the input's
`LastEffect` + 1) names exactly the new waiter, so the start a return marks fresh or failed is never a held start of
the input:

* every held start's episode is at or below the input's `LastEffect` (`Rows.IdsBelow`, `Rows/EnterExact.lean:166`);
* the ids the step mints do not wrap past the largest Int64: `LastEffect` plus the number of the step's effects stays
  below 2^63.

The runner keeps the contract: `mintedInOrder` (`packages/daemon/internal/corerun/apply.go:389-392,448-465` at
`b833e401`) refuses a step whose effect ids do not rise from the id the subject minted before it, or whose next
state's last minted id is below one it emitted, and `TestAReloadsMintedIsNeverBelowTheHighestCommittedId`
(`packages/daemon/internal/corerun/workflowcore/minted_test.go:10-34`) checks that a reload's minted id is never below
an id the store keeps. The bound differs from `Rows.IdsRoom` (`Rows/Rerun.lean:63`): `IdsRoom` bounds the input
(`LastEffect` plus one id per owed task and one per held start), while this bound covers the ids the step mints, and a
return can mint more effects than that, such as the round cap's tells. Without either half the copy marks another
task's held start fresh and the rule fails (`held_starts_need_ids_below`, `held_starts_need_no_wrap`). -/
def HeldStartsKept (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), Rows.IdsBelow { s, effects := [], «at» := e.«at» } →
    s.lastEffect.toInt + (stepFn s e).2.length < 2 ^ 63 →
    ∀ w ∈ s.agentWaiters, w.episode ≠ 0 →
    (∀ x ∈ (stepFn s e).1.agentWaiters, ¬ HeldAs (stepFn s e).2 x w) →
      ∃ f ∈ (stepFn s e).2, EndsStart f s.issue w

theorem HeldAs.refl (effs : List Effect) (w : AgentWaiter) : HeldAs effs w w := Or.inl rfl

/-- A held start as it was keeps the fields its subject and episode read. -/
theorem HeldAs.keys {effs : List Effect} {x w : AgentWaiter} (h : HeldAs effs x w) :
    x.task = w.task ∧ x.place = w.place ∧ x.role = w.role ∧ x.episode = w.episode := by
  rcases h with h | ⟨h, -⟩ <;> rw [h] <;> exact ⟨rfl, rfl, rfl, rfl⟩

theorem HeldAs.trans {effs : List Effect} {y x w : AgentWaiter} (h1 : HeldAs effs y x) (h2 : HeldAs effs x w) :
    HeldAs effs y w := by
  rcases h2 with h2 | ⟨h2, g, hg, hk, hi⟩
  · subst h2
    exact h1
  · rcases h1 with h1 | ⟨h1, -⟩
    · subst h1
      exact Or.inr ⟨h2, g, hg, hk, hi⟩
    · rw [h2] at h1
      exact Or.inr ⟨h1, g, hg, hk, hi⟩

/-- A held start as it was over effects kept up to `strip` is one over the effects that keep them. -/
theorem HeldAs.mono {effs effs' : List Effect} {x w : AgentWaiter}
    (hm : ∀ f ∈ effs, ∃ g ∈ effs', strip g = strip f) (h : HeldAs effs x w) : HeldAs effs' x w := by
  rcases h with h | ⟨h, g, hg, hk, hi⟩
  · exact Or.inl h
  · obtain ⟨g', hg', hs⟩ := hm g hg
    have hk' : g'.kind = g.kind := by have hc := congrArg Effect.kind hs; exact hc
    have hi' : g'.id = g.id := by have hc := congrArg Effect.id hs; exact hc
    exact Or.inr ⟨h, g', hg', hk'.trans hk, hi'.trans hi⟩

/-- `x` is the held start `w` as it was, up to the marks a return writes into its start: `w` itself, or `w` with its
start's failed input and fresh mark changed where `effs` hold a start of `w`'s episode (an `await_agent` of that id).
The proof's frame: under the id contract no effect of the step holds an episode of its input, so the second case does
not arise for a held start of the input (`held_of_heldF`). -/
def HeldAsF (effs : List Effect) (x w : AgentWaiter) : Prop :=
  x = w ∨ x = { w with start.failed := x.start.failed, start.fresh := x.start.fresh } ∧
    ∃ g ∈ effs, g.kind = EffectAwaitAgent ∧ g.id = w.episode

theorem HeldAsF.refl (effs : List Effect) (w : AgentWaiter) : HeldAsF effs w w := Or.inl rfl

theorem HeldAsF.keys {effs : List Effect} {x w : AgentWaiter} (h : HeldAsF effs x w) :
    x.task = w.task ∧ x.place = w.place ∧ x.role = w.role ∧ x.episode = w.episode := by
  rcases h with h | ⟨h, -⟩ <;> rw [h] <;> exact ⟨rfl, rfl, rfl, rfl⟩

theorem HeldAsF.trans {effs : List Effect} {y x w : AgentWaiter} (h1 : HeldAsF effs y x) (h2 : HeldAsF effs x w) :
    HeldAsF effs y w := by
  rcases h2 with h2 | ⟨h2, g, hg, hk, hi⟩
  · subst h2
    exact h1
  · rcases h1 with h1 | ⟨h1, -⟩
    · subst h1
      exact Or.inr ⟨h2, g, hg, hk, hi⟩
    · rw [h2] at h1
      exact Or.inr ⟨h1, g, hg, hk, hi⟩

theorem HeldAsF.mono {effs effs' : List Effect} {x w : AgentWaiter}
    (hm : ∀ f ∈ effs, ∃ g ∈ effs', strip g = strip f) (h : HeldAsF effs x w) : HeldAsF effs' x w := by
  rcases h with h | ⟨h, g, hg, hk, hi⟩
  · exact Or.inl h
  · obtain ⟨g', hg', hs⟩ := hm g hg
    have hk' : g'.kind = g.kind := by have hc := congrArg Effect.kind hs; exact hc
    have hi' : g'.id = g.id := by have hc := congrArg Effect.id hs; exact hc
    exact Or.inr ⟨h, g', hg', hk'.trans hk, hi'.trans hi⟩

/-- Where no `await_agent` of `effs` holds `w`'s episode, a held start as it was up to a return's marks is `w`. -/
theorem HeldAsF.eq {effs : List Effect} {x w : AgentWaiter} (h : HeldAsF effs x w)
    (hn : ∀ g ∈ effs, g.kind = EffectAwaitAgent → g.id ≠ w.episode) : x = w := by
  rcases h with h | ⟨-, g, hg, hk, hi⟩
  · exact h
  · exact absurd hi (hn g hg hk)

/-! ### The ids a step mints -/

/-- `effs` are numbered one after another from `L + 1`, and `L'` is the last number given. -/
def idChain : Core.EffectID → List Effect → Core.EffectID → Bool
  | L, [], L' => L' == L
  | L, f :: fs, L' => f.id == L + 1 && idChain (L + 1) fs L'

/-- The stepping's effects are numbered from `L + 1` on, and its allocator holds the last number given. -/
def IdChain (L : Core.EffectID) (st : Stepping) : Prop := idChain L st.effects st.s.lastEffect = true

theorem idChain_append : ∀ (L : Core.EffectID) (a : List Effect) (L1 : Core.EffectID) (b : List Effect)
    (L2 : Core.EffectID), idChain L a L1 = true → idChain L1 b L2 = true → idChain L (a ++ b) L2 = true
  | L, [], L1, b, L2, h1, h2 => by
    simp only [idChain, beq_iff_eq] at h1
    subst h1
    exact h2
  | L, f :: fs, L1, b, L2, h1, h2 => by
    simp only [idChain, List.cons_append, Bool.and_eq_true, beq_iff_eq] at h1 ⊢
    exact ⟨h1.1, idChain_append (L + 1) fs L1 b L2 h1.2 h2⟩

theorem idChain_ids : ∀ (L : Core.EffectID) (a b : List Effect) (L' : Core.EffectID), a.map (·.id) = b.map (·.id) →
    idChain L a L' = idChain L b L'
  | L, [], [], L', _ => rfl
  | L, f :: fs, g :: gs, L', h => by
    simp only [List.map_cons, List.cons.injEq] at h
    simp only [idChain, h.1, idChain_ids (L + 1) fs gs L' h.2]
  | _, [], _ :: _, _, h => by simp at h
  | _, _ :: _, [], _, h => by simp at h

theorem idChain_emitted (mk : Owed → Effect) : ∀ (L : Core.EffectID) (l : List Owed),
    idChain L (emitted mk L l) (lastAfter L l) = true
  | L, [] => by simp [emitted, lastAfter, idChain]
  | L, o :: os => by
    simp only [emitted, lastAfter, idChain, beq_self_eq_true, Bool.true_and]
    exact idChain_emitted mk (L + 1) os

theorem ofNat_succ_add (L : Core.EffectID) (n : Nat) : L + 1 + Int64.ofNat n = L + Int64.ofNat (n + 1) := by
  rw [Int64.ofNat_add, Int64.add_assoc, Int64.add_comm 1]
  rfl

theorem idChain_withdrawals {issue : String} {gen : Int64} {task : String} {by_ : Core.Withdrawal} :
    ∀ (L : Core.EffectID) (l : List AgentWaiter),
      idChain L (startWithdrawals issue gen task by_ L l)
        (L + Int64.ofNat (startWithdrawals issue gen task by_ L l).length) = true
  | L, [] => by simp [startWithdrawals, idChain]
  | L, w :: ws => by
    unfold startWithdrawals
    split
    · have ih := idChain_withdrawals (issue := issue) (gen := gen) (task := task) (by_ := by_) (L + 1) ws
      simp only [List.length_cons, idChain, beq_self_eq_true, Bool.true_and]
      rw [← ofNat_succ_add]
      exact ih
    · exact idChain_withdrawals L ws

theorem IdChain.emit {L : Core.EffectID} {x : Stepping} {f : Effect} (h : IdChain L x) : IdChain L (emit x f).2 := by
  unfold IdChain at h ⊢
  rw [emit_eq]
  exact idChain_append _ _ _ _ _ h (by simp [idChain])

theorem toInt_succ (a : Int64) (h : a.toInt + 1 < 2 ^ 63) : (a + 1).toInt = a.toInt + 1 := by
  have h1 := Int64.le_toInt a
  rw [Int64.toInt_add]
  have h2 : (1 : Int64).toInt = 1 := rfl
  rw [h2]
  unfold Int.bmod
  dsimp only
  split <;> omega

/-- Ids numbered from `L + 1` that do not wrap past the largest Int64 are each above `L`. -/
theorem idChain_above : ∀ (L : Core.EffectID) (effs : List Effect) (L' : Core.EffectID),
    idChain L effs L' = true → L.toInt + effs.length < 2 ^ 63 → ∀ g ∈ effs, L.toInt < g.id.toInt
  | _, [], _, _, _, g, hg => absurd hg List.not_mem_nil
  | L, f :: fs, L', h, hb, g, hg => by
    simp only [idChain, Bool.and_eq_true, beq_iff_eq] at h
    simp only [List.length_cons] at hb
    have hL : (L + 1).toInt = L.toInt + 1 := toInt_succ L (by omega)
    rcases List.mem_cons.mp hg with rfl | hg
    · rw [h.1, hL]
      omega
    · have := idChain_above (L + 1) fs L' h.2 (by rw [hL]; omega) g hg
      rw [hL] at this
      omega

theorem EndsStart.congr {f : Effect} {issue : String} {x w : AgentWaiter}
    (hk : x.task = w.task ∧ x.place = w.place ∧ x.role = w.role ∧ x.episode = w.episode)
    (h : EndsStart f issue x) : EndsStart f issue w := by
  obtain ⟨ht, hp, hr, he⟩ := hk
  unfold EndsStart agentWaitSubject at *
  rw [ht, hp, hr, he] at h
  exact h

/-! ## The frame -/

/-- `effs` end the held start `w` of the issue `issue`. -/
def StartEnded (effs : List Effect) (issue : String) (w : AgentWaiter) : Prop := ∃ f ∈ effs, EndsStart f issue w

theorem StartEnded.mono {effs effs' : List Effect} {issue : String} {w : AgentWaiter}
    (hm : ∀ f ∈ effs, ∃ g ∈ effs', strip g = strip f) (h : StartEnded effs issue w) : StartEnded effs' issue w := by
  obtain ⟨f, hf, hr⟩ := h
  obtain ⟨g, hg, hs⟩ := hm f hf
  refine ⟨g, hg, ?_⟩
  have h1 : EndsStart (strip f) issue w := hr
  rw [← hs] at h1
  exact h1

theorem StartEnded.congr {effs : List Effect} {issue : String} {x w : AgentWaiter}
    (hk : x.task = w.task ∧ x.place = w.place ∧ x.role = w.role ∧ x.episode = w.episode)
    (h : StartEnded effs issue x) : StartEnded effs issue w := by
  obtain ⟨f, hf, hr⟩ := h
  exact ⟨f, hf, hr.congr hk⟩

/-- `b` keeps `a`'s issue and every effect of `a`, up to the failed input and fresh mark an owe may carry (`strip`),
ends every core-owned held start of `a` that it no longer holds as it was up to a return's marks (`HeldAsF`), holds its
held starts in the queue's order where `a` holds them so, and numbers the effects it adds after `a`'s. -/
def KeepsStarts (a b : Stepping) : Prop :=
  b.s.issue = a.s.issue ∧ (∀ f ∈ a.effects, ∃ g ∈ b.effects, strip g = strip f) ∧
  (∀ w ∈ a.s.agentWaiters, w.episode ≠ 0 → (∀ x ∈ b.s.agentWaiters, ¬ HeldAsF b.effects x w) →
    StartEnded b.effects a.s.issue w) ∧
  (WaitersOrdered a.s.agentWaiters → WaitersOrdered b.s.agentWaiters) ∧
  (∀ L, IdChain L a → IdChain L b)

/-- Effects numbered after `x`'s, which `y` holds after `x`'s with its allocator at the last number given, keep the
numbering. -/
theorem IdChain.extend {L : Core.EffectID} {x y : Stepping} {l : List Effect} (h : IdChain L x)
    (he : y.effects = x.effects ++ l) (hl : idChain x.s.lastEffect l y.s.lastEffect = true) : IdChain L y := by
  unfold IdChain at h ⊢
  rw [he]
  exact idChain_append _ _ _ _ _ h hl

/-- Effects kept up to `strip` keep their ids, so their numbering. -/
theorem idChain_strip {a b : List Effect} (h : a.map strip = b.map strip) (L L' : Core.EffectID) :
    idChain L a L' = idChain L b L' := by
  apply idChain_ids
  have hc := congrArg (List.map Effect.id) h
  simp only [List.map_map] at hc
  exact hc

theorem KeepsStarts.refl (a : Stepping) : KeepsStarts a a :=
  ⟨rfl, fun f hf => ⟨f, hf, rfl⟩, fun w hw _ hmiss => (hmiss w hw (HeldAsF.refl _ w)).elim, id, fun _ h => h⟩

theorem KeepsStarts.trans {a b c : Stepping} (h1 : KeepsStarts a b) (h2 : KeepsStarts b c) : KeepsStarts a c := by
  refine ⟨h2.1.trans h1.1, fun f hf => ?_, fun w hw hep hmiss => ?_, fun ho => h2.2.2.2.1 (h1.2.2.2.1 ho),
    fun L hL => h2.2.2.2.2 L (h1.2.2.2.2 L hL)⟩
  · obtain ⟨g, hg, hs⟩ := h1.2.1 f hf
    obtain ⟨g', hg', hs'⟩ := h2.2.1 g hg
    exact ⟨g', hg', hs'.trans hs⟩
  by_cases hb : ∃ x ∈ b.s.agentWaiters, HeldAsF b.effects x w
  · obtain ⟨x, hx, hxw⟩ := hb
    have hk := hxw.keys
    have hc := h2.2.2.1 x hx (by rw [hk.2.2.2]; exact hep) fun y hy hyx => hmiss y hy (hyx.trans (hxw.mono h2.2.1))
    rw [h1.1] at hc
    exact hc.congr hk
  · exact (h1.2.2.1 w hw hep fun y hy hyw => hb ⟨y, hy, hyw⟩).mono h2.2.1

/-- A stepping that keeps the issue, every held start and every effect of `x`, the queue's order and the numbering
of the effects. -/
theorem KeepsStarts.of_sub {x y : Stepping} (hi : y.s.issue = x.s.issue)
    (hw : ∀ w ∈ x.s.agentWaiters, w ∈ y.s.agentWaiters) (he : ∀ f ∈ x.effects, f ∈ y.effects)
    (ho : WaitersOrdered x.s.agentWaiters → WaitersOrdered y.s.agentWaiters)
    (hc : ∀ L, IdChain L x → IdChain L y) : KeepsStarts x y :=
  ⟨hi, fun f hf => ⟨f, he f hf, rfl⟩, fun w hww _ hmiss => (hmiss w (hw w hww) (HeldAsF.refl _ w)).elim, ho, hc⟩

theorem KeepsStarts.of_eq {x y : Stepping} (hi : y.s.issue = x.s.issue) (hw : y.s.agentWaiters = x.s.agentWaiters)
    (he : ∃ l, y.effects = x.effects ++ l ∧ idChain x.s.lastEffect l y.s.lastEffect = true) : KeepsStarts x y := by
  obtain ⟨l, hl, hc⟩ := he
  exact KeepsStarts.of_sub hi (fun w h => by rw [hw]; exact h) (fun f hf => by rw [hl]; exact List.mem_append_left _ hf)
    (fun h => by rw [hw]; exact h) (fun _ h => h.extend hl hc)

/-! ### The functions that keep `AgentWaiters` -/

theorem KeepsStarts.emit {a x : Stepping} {f : Effect} (h : KeepsStarts a x) : KeepsStarts a (emit x f).2 :=
  h.trans (KeepsStarts.of_eq (by rw [emit_eq]) (by rw [emit_eq])
    ⟨[{ f with id := x.s.lastEffect + 1 }], by rw [emit_eq], by simp [emit_eq, idChain]⟩)

/-- A record update that keeps the issue, the held starts, the effects and the allocator. -/
theorem KeepsStarts.mk {a x : Stepping} {S : State} {E : List Effect} {t : Core.Time} (h : KeepsStarts a x)
    (he : E = x.effects) (hw : S.agentWaiters = x.s.agentWaiters) (hi : S.issue = x.s.issue)
    (hl : S.lastEffect = x.s.lastEffect := by rfl) :
    KeepsStarts a { s := S, effects := E, «at» := t } :=
  h.trans (KeepsStarts.of_eq hi hw ⟨[], by rw [he, List.append_nil], by simp [idChain, hl]⟩)

theorem KeepsStarts.spend {a x : Stepping} {r : Report} (h : KeepsStarts a x) : KeepsStarts a (spend x r) :=
  KeepsStarts.mk h rfl rfl rfl

theorem KeepsStarts.owe {a x : Stepping} {k : EffectKind} {o : Owe} (h : KeepsStarts a x) :
    KeepsStarts a (owe x k o) :=
  h.trans (KeepsStarts.of_eq (by rw [owe_eq]) (by rw [owe_eq])
    ⟨owedEffects x.s k (x.s.lastEffect + 1) o, by rw [owe_eq], by rw [owe_eq]; simp [owedEffects, idChain]⟩)

theorem KeepsStarts.mootOwed {a x : Stepping} {m : Owed → Bool} {by_ : Core.Withdrawal} (h : KeepsStarts a x) :
    KeepsStarts a (mootOwed x m by_) :=
  h.trans (KeepsStarts.of_eq (by rw [mootOwed_eq]) (by rw [mootOwed_eq])
    ⟨emitted (mootOf x.s.issue by_) x.s.lastEffect (x.s.owed.filter m), by rw [mootOwed_eq],
      by rw [mootOwed_eq]; exact idChain_emitted _ _ _⟩)

theorem KeepsStarts.closeOwed {a x : Stepping} {m : Owed → Bool} {outcome : Core.Outcome} (h : KeepsStarts a x) :
    KeepsStarts a (closeOwed x m outcome) :=
  h.trans (KeepsStarts.of_eq (by rw [closeOwed_eq]) (by rw [closeOwed_eq])
    ⟨emitted (closeOf x.s.issue outcome) x.s.lastEffect (x.s.owed.filter m), by rw [closeOwed_eq],
      by rw [closeOwed_eq]; exact idChain_emitted _ _ _⟩)

theorem KeepsStarts.tellEnded {a x : Stepping} {n : Notice} (h : KeepsStarts a x) : KeepsStarts a (tellEnded x n) := by
  unfold Workflow.tellEnded
  split
  · exact KeepsStarts.emit h
  · exact h

theorem KeepsStarts.forgetRunningAgent {a x : Stepping} {task : String} (h : KeepsStarts a x) :
    KeepsStarts a (forgetRunningAgent x task) := by
  obtain ⟨ra, hra⟩ := forgetRunningAgent_eq x task
  rw [hra]
  exact KeepsStarts.mk h rfl rfl rfl

theorem KeepsStarts.rememberRunningAgent {a x : Stepping} {t : Task} {step : LineStep} {claim : String}
    (h : KeepsStarts a x) : KeepsStarts a (rememberRunningAgent x t step claim) := by
  obtain ⟨ra, hra⟩ := rememberRunningAgent_eq x t step claim
  rw [hra]
  exact KeepsStarts.mk h rfl rfl rfl

theorem KeepsStarts.rememberHeldRetroAgent {a x : Stepping} {task : String} (h : KeepsStarts a x) :
    KeepsStarts a (rememberHeldRetroAgent x task) := by
  obtain ⟨ra, hra⟩ := rememberHeldRetroAgent_eq x task
  rw [hra]
  exact KeepsStarts.mk h rfl rfl rfl

/-- The reset of a task's count of runs again (design row 4) writes only that task's `reruns`. -/
theorem KeepsStarts.resetReruns {a x : Stepping} {ti : Nat} (h : KeepsStarts a x) :
    KeepsStarts a (resetReruns x ti) :=
  KeepsStarts.mk h rfl rfl rfl

/-- A defect is recorded once (`recordDefect`): an emit, and the defect joins the open defects. -/
theorem KeepsStarts.recordDefect {a x : Stepping} {d : Defect} (h : KeepsStarts a x) :
    KeepsStarts a (recordDefect x d) := by
  unfold Workflow.recordDefect
  split
  · exact h
  · exact KeepsStarts.mk (KeepsStarts.emit h) rfl rfl rfl

/-- The mark that the start the wait on open children holds begins a new session writes only that wait. -/
theorem KeepsStarts.setChildrenWaitFresh {a x : Stepping} {task : String} (h : KeepsStarts a x) :
    KeepsStarts a (setChildrenWaitFresh x task) := by
  unfold Workflow.setChildrenWaitFresh
  split
  · exact KeepsStarts.mk h rfl rfl rfl
  · exact h

/-- A rewrite of the effects that keeps each of them up to `strip`. -/
theorem KeepsStarts.of_strip {a x : Stepping} {l : List Effect} (h : KeepsStarts a x)
    (hm : x.effects.map strip = l.map strip) : KeepsStarts a { x with effects := l } :=
  h.trans ⟨rfl, fun _ hf => mem_strip hm hf, fun w hw _ hmiss => (hmiss w hw (HeldAsF.refl _ w)).elim,
    fun ho => ho, fun L hL => (idChain_strip hm L _).symm.trans hL⟩

/-- The return's rewrite of an emitted owe's failed input keeps every effect up to `strip`. -/
theorem KeepsStarts.oweFailedFrom {a x : Stepping} {«from» : Nat} {id : String} {why : FailedInput}
    (h : KeepsStarts a x) : KeepsStarts a { x with effects := oweFailedFrom x.effects «from» id why } :=
  KeepsStarts.of_strip h (oweFailedFrom_strip x.effects «from» id why).symm

/-- The mark that the last start of a task begins a new session (`oweFreshFrom`, design row 4) keeps every effect up
to `strip`. -/
theorem KeepsStarts.oweFreshFrom {a x : Stepping} {«from» : Nat} {id : String} (h : KeepsStarts a x) :
    KeepsStarts a { x with effects := (oweFreshFrom x.effects «from» id).1 } :=
  KeepsStarts.of_strip h (oweFreshFrom_strip x.effects «from» id).symm

/-! ### The functions that write `AgentWaiters` -/

/-- A held start of `l` is one of `l` without its `i`th, or is its `i`th. -/
theorem mem_removeAt {l : List AgentWaiter} {w : AgentWaiter} (i : Nat) (hw : w ∈ l) :
    w ∈ l.take i ++ l.drop (i + 1) ∨ w = l.getD i default := by
  have h2 : w ∈ l.take i ++ l.drop i := by rwa [List.take_append_drop]
  rcases List.mem_append.mp h2 with h | h
  · exact Or.inl (List.mem_append_left _ h)
  · rcases Nat.lt_or_ge i l.length with hi | hi
    · rw [List.drop_eq_getElem_cons hi] at h
      rcases List.mem_cons.mp h with h | h
      · refine Or.inr ?_
        rw [h, List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
      · exact Or.inl (List.mem_append_right _ h)
    · rw [List.drop_eq_nil_of_le hi] at h
      exact absurd h List.not_mem_nil

/-- The held start at `i` leaves after the emit of its end: `mootAgentWait`, and `agentAvailable`'s start. -/
theorem KeepsStarts.endAt {a x : Stepping} {f : Effect} {i : Nat} (h : KeepsStarts a x)
    (hf : EndsStart f x.s.issue (x.s.agentWaiters.getD i default)) :
    KeepsStarts a (removeAgentWait (Workflow.emit x f).2 i) := by
  refine h.trans ⟨rfl, fun g hg => ⟨g, ?_, rfl⟩, fun w hw hep hmiss => ?_, fun ho => ?_, fun _ hL => IdChain.emit hL⟩
  · simp only [removeAgentWait, emit_eq]
    exact List.mem_append_left _ hg
  · rcases mem_removeAt i hw with hk | hk
    · exact (hmiss w (by simpa only [removeAgentWait, emit_eq] using hk) (HeldAsF.refl _ w)).elim
    · refine ⟨{ f with id := x.s.lastEffect + 1 }, ?_, ?_⟩
      · simp only [removeAgentWait, emit_eq]
        exact List.mem_append_right _ (List.mem_singleton_self _)
      · rw [hk]
        exact hf
  · simp only [removeAgentWait, emit_eq]
    rw [← List.eraseIdx_eq_take_drop_succ]
    exact ho.sublist (List.eraseIdx_sublist _ _)

theorem KeepsStarts.mootAgentWait {a x : Stepping} {i : Nat} {by_ : Core.Withdrawal} (h : KeepsStarts a x) :
    KeepsStarts a (mootAgentWait x i by_) := by
  unfold Workflow.mootAgentWait
  exact KeepsStarts.endAt h (Or.inl ⟨rfl, rfl, rfl, rfl⟩)

/-- The withdrawals of `task`'s held starts end each held start of `task` with an episode. -/
theorem startWithdrawals_ends {issue : String} {gen : Int64} {task : String} {by_ : Core.Withdrawal} :
    ∀ {last : Core.EffectID} {l : List AgentWaiter} {w : AgentWaiter}, w ∈ l → w.task = task → w.episode ≠ 0 →
      StartEnded (startWithdrawals issue gen task by_ last l) issue w
  | _, [], _, h, _, _ => absurd h List.not_mem_nil
  | last, y :: l, w, h, ht, hep => by
    unfold startWithdrawals
    rcases List.mem_cons.mp h with h | h
    · subst h
      rw [ite_eq_left (by simp [ht, hep])]
      exact ⟨_, List.mem_cons_self, Or.inl ⟨rfl, rfl, rfl, rfl⟩⟩
    · split
      · obtain ⟨f, hf, hr⟩ := startWithdrawals_ends (last := last + 1) h ht hep
        exact ⟨f, List.mem_cons_of_mem _ hf, hr⟩
      · exact startWithdrawals_ends h ht hep

theorem KeepsStarts.mootAgentTask {a x : Stepping} {task : String} {by_ : Core.Withdrawal} (h : KeepsStarts a x) :
    KeepsStarts a (mootAgentTask x task by_) := by
  have hspec := mootAgentTask_spec x task by_
  refine h.trans ⟨by rw [hspec], fun g hg => ⟨g, ?_, rfl⟩, fun w hw hep hmiss => ?_, fun ho => ?_, fun L hL => ?_⟩
  · rw [hspec]
    exact List.mem_append_left _ hg
  · rw [hspec] at hmiss ⊢
    by_cases ht : w.task = task
    · obtain ⟨f, hf, hr⟩ := startWithdrawals_ends (issue := x.s.issue) (gen := x.s.generation) (by_ := by_)
        (last := x.s.lastEffect) hw ht hep
      exact ⟨f, List.mem_append_right _ hf, hr⟩
    · exact (hmiss w (List.mem_filter.mpr ⟨hw, by simpa using ht⟩) (HeldAsF.refl _ w)).elim
  · rw [hspec]
    exact List.Pairwise.filter _ ho
  · rw [hspec]
    exact hL.extend rfl (idChain_withdrawals _ _)

/-- `waitAgent` withdraws the task's own held starts, which `mootAgentTask` ends, and adds one, keeping the rest. -/
theorem KeepsStarts.waitAgent {a x : Stepping} {t : Task} {step : LineStep} {start : Owe} {since : Core.Time}
    (h : KeepsStarts a x) : KeepsStarts a (waitAgent x t step start since) := by
  refine (KeepsStarts.mootAgentTask (task := t.id) (by_ := Core.EntrySuperseded) h).trans ?_
  have hspec := mootAgentTask_spec x t.id Core.EntrySuperseded
  generalize hmid : Workflow.mootAgentTask x t.id Core.EntrySuperseded = mid at hspec
  have hw : mid.s.agentWaiters = x.s.agentWaiters.filter (·.task != t.id) := by rw [hspec]
  unfold Workflow.waitAgent
  simp only [Id.run_bind, Id.run_pure, hmid, emit_eq]
  refine KeepsStarts.of_sub rfl (fun y hy => ?_) (fun f hf => ?_) (fun ho => put_waitersOrdered ho _) (fun L hL => ?_)
  · dsimp only
    refine mem_put_of_mem hy fun hcmp => ?_
    have hyt := waiterOrder_task hcmp
    rw [hw, List.mem_filter] at hy
    exact absurd hyt (by simpa using hy.2)
  · dsimp only
    simp only [List.mem_append]
    exact Or.inl (Or.inl hf)
  · exact hL.extend (List.append_assoc _ _ _) (by simp [idChain])

/-- A loop that may leave early, read at its place in the list: it leaves early with a value `Q` holds of, or runs
to its end with one `P` holds of at the list's length. -/
theorem forIn_pos_early {α β : Type} [Inhabited α] (l : List α) (init : β) (f : α → β → Id (ForInStep β))
    (P : Nat → β → Prop) (Q : β → Prop) (h0 : P 0 init)
    (hs : ∀ n, n < l.length → ∀ b, P n b →
      (∃ b', f (l.getD n default) b = pure (ForInStep.yield b') ∧ P (n + 1) b') ∨
      (∃ b', f (l.getD n default) b = pure (ForInStep.done b') ∧ Q b')) :
    Q (forIn l init f).run ∨ P l.length (forIn l init f).run := by
  suffices key : ∀ (rest pre : List α) (b : β), pre ++ rest = l → P pre.length b →
      Q (forIn rest b f).run ∨ P l.length (forIn rest b f).run from key l [] init rfl h0
  intro rest
  induction rest with
  | nil =>
    intro pre b hl hb
    simp only [List.append_nil] at hl
    subst hl
    exact Or.inr hb
  | cons y rest ih =>
    intro pre b hl hb
    have hn : pre.length < l.length := by rw [← hl]; simp
    have hy : l.getD pre.length default = y := by rw [← hl]; simp
    rcases hs pre.length hn b hb with ⟨b', hf, hb'⟩ | ⟨b', hf, hq⟩
    · rw [hy] at hf
      rw [List.forIn_cons, hf]
      exact ih (pre ++ [y]) b' (by rw [← hl]; simp) (by simpa using hb')
    · rw [hy] at hf
      rw [List.forIn_cons, hf]
      exact Or.inl hq

/-- `setAgentWaitFailure` writes, in place, the first held start of the episode it names. -/
theorem setAgentWaitFailure_spec (st : Stepping) (episode : Core.EffectID) (failed : FailedInput) :
    setAgentWaitFailure st episode failed = st ∨
      ∃ j w, st.s.agentWaiters[j]? = some w ∧ w.episode = episode ∧
        setAgentWaitFailure st episode failed =
          { st with s.agentWaiters := st.s.agentWaiters.set j { w with start.failed := failed } } := by
  unfold setAgentWaitFailure
  simp only [Id.run_bind]
  generalize hr : (forIn st.s.agentWaiters ((none : Option Stepping), 0) _ : Id (Option Stepping × Nat)) = r
  have key : (∀ q, r.1 = some q → ∃ j w, st.s.agentWaiters[j]? = some w ∧ w.episode = episode ∧
      q = { st with s.agentWaiters := st.s.agentWaiters.set j { w with start.failed := failed } }) ∨
      (r.1 = none ∧ r.2 = st.s.agentWaiters.length) := by
    rw [← hr]
    refine forIn_pos_early st.s.agentWaiters ((none : Option Stepping), 0) _
      (fun (n : Nat) (b : Option Stepping × Nat) => b.1 = none ∧ b.2 = n)
      (fun (b : Option Stepping × Nat) => ∀ q, b.1 = some q → ∃ j w, st.s.agentWaiters[j]? = some w ∧
        w.episode = episode ∧
        q = { st with s.agentWaiters := st.s.agentWaiters.set j { w with start.failed := failed } })
      ⟨rfl, rfl⟩ ?_
    intro n hn b ⟨hb1, hb2⟩
    have hg : st.s.agentWaiters.getD n default = st.s.agentWaiters[n] := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hn, Option.getD_some]
    by_cases he : ((st.s.agentWaiters.getD n default).episode == episode) = true
    · refine Or.inr ⟨_, ite_eq_left he, fun q hq => ?_⟩
      obtain rfl := Option.some.inj hq
      refine ⟨n, st.s.agentWaiters.getD n default, by rw [hg, List.getElem?_eq_getElem hn],
        beq_iff_eq.mp he, ?_⟩
      rw [hb2]
    · exact Or.inl ⟨_, ite_eq_right he, rfl, by rw [hb2]⟩
  rcases key with hq | hp
  · split
    · rename_i q hq'
      obtain ⟨j, w, h1, h2, h3⟩ := hq q hq'
      exact Or.inr ⟨j, w, h1, h2, h3⟩
    · exact Or.inl rfl
  · split
    · rename_i q hq'
      have hc : (none : Option Stepping) = some q := hp.1.symm.trans hq'
      cases hc
    · exact Or.inl rfl

theorem setAgentWaitFailure_effects (st : Stepping) (episode : Core.EffectID) (failed : FailedInput) :
    (setAgentWaitFailure st episode failed).effects = st.effects := by
  rcases setAgentWaitFailure_spec st episode failed with h | ⟨_, _, _, _, h⟩ <;> rw [h]

/-- `setAgentWaitFresh` writes, in place, the first held start of the episode it names. -/
theorem setAgentWaitFresh_spec (st : Stepping) (episode : Core.EffectID) :
    setAgentWaitFresh st episode = st ∨
      ∃ j w, st.s.agentWaiters[j]? = some w ∧ w.episode = episode ∧
        setAgentWaitFresh st episode =
          { st with s.agentWaiters := st.s.agentWaiters.set j { w with start.fresh := true } } := by
  unfold setAgentWaitFresh
  simp only [Id.run_bind]
  generalize hr : (forIn st.s.agentWaiters ((none : Option Stepping), 0) _ : Id (Option Stepping × Nat)) = r
  have key : (∀ q, r.1 = some q → ∃ j w, st.s.agentWaiters[j]? = some w ∧ w.episode = episode ∧
      q = { st with s.agentWaiters := st.s.agentWaiters.set j { w with start.fresh := true } }) ∨
      (r.1 = none ∧ r.2 = st.s.agentWaiters.length) := by
    rw [← hr]
    refine forIn_pos_early st.s.agentWaiters ((none : Option Stepping), 0) _
      (fun (n : Nat) (b : Option Stepping × Nat) => b.1 = none ∧ b.2 = n)
      (fun (b : Option Stepping × Nat) => ∀ q, b.1 = some q → ∃ j w, st.s.agentWaiters[j]? = some w ∧
        w.episode = episode ∧
        q = { st with s.agentWaiters := st.s.agentWaiters.set j { w with start.fresh := true } })
      ⟨rfl, rfl⟩ ?_
    intro n hn b ⟨hb1, hb2⟩
    have hg : st.s.agentWaiters.getD n default = st.s.agentWaiters[n] := by
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hn, Option.getD_some]
    by_cases he : ((st.s.agentWaiters.getD n default).episode == episode) = true
    · refine Or.inr ⟨_, ite_eq_left he, fun q hq => ?_⟩
      obtain rfl := Option.some.inj hq
      refine ⟨n, st.s.agentWaiters.getD n default, by rw [hg, List.getElem?_eq_getElem hn],
        beq_iff_eq.mp he, ?_⟩
      rw [hb2]
    · exact Or.inl ⟨_, ite_eq_right he, rfl, by rw [hb2]⟩
  rcases key with hq | hp
  · split
    · rename_i q hq'
      obtain ⟨j, w, h1, h2, h3⟩ := hq q hq'
      exact Or.inr ⟨j, w, h1, h2, h3⟩
    · exact Or.inl rfl
  · split
    · rename_i q hq'
      have hc : (none : Option Stepping) = some q := hp.1.symm.trans hq'
      cases hc
    · exact Or.inl rfl

/-- A held start written in place that changes only its start's failed input and fresh mark, where an `await_agent`
among the effects holds its episode: every other held start stays, and the written one is held as it was up to a
return's marks. -/
theorem KeepsStarts.setAt {x : Stepping} {j : Nat} {w v : AgentWaiter} (hj : x.s.agentWaiters[j]? = some w)
    (hv : v = { w with start.failed := v.start.failed, start.fresh := v.start.fresh })
    (hg : ∃ g ∈ x.effects, g.kind = EffectAwaitAgent ∧ g.id = w.episode) :
    KeepsStarts x { x with s.agentWaiters := x.s.agentWaiters.set j v } := by
  refine ⟨rfl, fun f hf => ⟨f, hf, rfl⟩, fun y hy _ hmiss => ?_, fun ho => ho.set_keys hj ?_, fun _ hL => hL⟩
  · obtain ⟨k, hk⟩ := List.mem_iff_getElem?.mp hy
    by_cases hkj : k = j
    · subst hkj
      have hyw : w = y := Option.some.inj (hj.symm.trans hk)
      subst hyw
      obtain ⟨hlt, -⟩ := List.getElem?_eq_some_iff.mp hj
      exact (hmiss v (List.mem_iff_getElem?.mpr ⟨k, List.getElem?_set_self hlt⟩) (Or.inr ⟨hv, hg⟩)).elim
    · exact (hmiss y (List.mem_iff_getElem?.mpr ⟨k, by rw [List.getElem?_set_ne (Ne.symm hkj), hk]⟩)
        (HeldAsF.refl _ y)).elim
  · rw [hv]
    exact ⟨rfl, rfl, rfl⟩

/-- `setAgentWaitFailure` writes the failed input of the held start of `episode`, which an `await_agent` among the
effects holds, keeping every other held start. -/
theorem KeepsStarts.setAgentWaitFailure {a x : Stepping} {episode : Core.EffectID} {failed : FailedInput}
    (h : KeepsStarts a x) (hg : ∃ g ∈ x.effects, g.kind = EffectAwaitAgent ∧ g.id = episode) :
    KeepsStarts a (setAgentWaitFailure x episode failed) := by
  refine h.trans ?_
  rcases setAgentWaitFailure_spec x episode failed with he | ⟨j, w, hj, hwe, he⟩
  · rw [he]
    exact KeepsStarts.refl x
  · rw [he]
    obtain ⟨g, hgm, hgk, hgi⟩ := hg
    exact KeepsStarts.setAt hj rfl ⟨g, hgm, hgk, hgi.trans hwe.symm⟩

/-- `setAgentWaitFresh` marks fresh the start of the held start of `episode`, which an `await_agent` among the
effects holds, keeping every other held start. -/
theorem KeepsStarts.setAgentWaitFresh {a x : Stepping} {episode : Core.EffectID} (h : KeepsStarts a x)
    (hg : ∃ g ∈ x.effects, g.kind = EffectAwaitAgent ∧ g.id = episode) :
    KeepsStarts a (setAgentWaitFresh x episode) := by
  refine h.trans ?_
  rcases setAgentWaitFresh_spec x episode with he | ⟨j, w, hj, hwe, he⟩
  · rw [he]
    exact KeepsStarts.refl x
  · rw [he]
    obtain ⟨g, hgm, hgk, hgi⟩ := hg
    exact KeepsStarts.setAt hj rfl ⟨g, hgm, hgk, hgi.trans hwe.symm⟩

/-- The return's search for the start it owed writes only that start's failed input, the start of an `await_agent`
among the effects it searches. -/
theorem KeepsStarts.markAgentWait {a q : Stepping} {from_ : Nat} {id : String} {why : FailedInput}
    (h : KeepsStarts a q) : KeepsStarts a (markAgentWait q from_ id why) := by
  unfold Workflow.markAgentWait
  refine (forIn_inv (fun r : Stepping => KeepsStarts a r ∧ r.effects = q.effects) ⟨h, rfl⟩
    fun e he r hr => ?_).1
  obtain ⟨hr, hre⟩ := hr
  simp only [markStep]
  split
  · split
    · rename_i hk
      refine ⟨KeepsStarts.setAgentWaitFailure hr ⟨e, ?_, by simpa using hk, rfl⟩, ?_⟩
      · rw [hre]
        exact List.mem_of_mem_drop (List.mem_reverse.mp he)
      · exact (setAgentWaitFailure_effects r e.id why).trans hre
    · exact ⟨hr, hre⟩
  · exact ⟨hr, hre⟩

/-- Where `oweFreshFrom` names the episode of an agent wait, the start it marks fresh is an `await_agent` of that id,
among the effects it returns. -/
theorem oweFreshFrom_waited {effs : List Effect} {«from» : Nat} {id : String} {ep : Core.EffectID}
    (h : (oweFreshFrom effs «from» id).2.1 = some ep) :
    ∃ g ∈ (oweFreshFrom effs «from» id).1, g.kind = EffectAwaitAgent ∧ g.id = ep := by
  revert h
  unfold oweFreshFrom
  simp only [Id.run_bind]
  split
  · intro h
    cases h
  · rename_i at_ _
    intro h
    dsimp only [id_pure, id_run] at h ⊢
    split at h
    · rename_i hk
      cases h
      have hlt : at_ < effs.length := by
        rcases Nat.lt_or_ge at_ effs.length with hlt | hge
        · exact hlt
        · rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none hge, Option.getD_none] at hk
          exact absurd hk (by decide)
      exact ⟨_, List.mem_iff_getElem?.mpr ⟨at_, List.getElem?_set_self hlt⟩, beq_iff_eq.mp hk, rfl⟩
    · cases h

/-! ### Through the copy's `do` blocks: the steps `adds_step` takes for `AddsOwes` (`C5Settle.lean`) -/

/-- `KeepsStarts` of the stepping a `Bool × Stepping` helper returns. -/
def KeepsP (a : Stepping) (p : Bool × Stepping) : Prop := KeepsStarts a p.2

/-- `KeepsStarts` of what a loop's pass hands on. -/
def KeepsStep (a : Stepping) : ForInStep Stepping → Prop
  | .yield y => KeepsStarts a y
  | .done y => KeepsStarts a y

/-- `KeepsStarts` of the stepping of what a pass of a loop with state `Stepping × β` hands on. -/
def KeepsStepM (a : Stepping) {β : Type} : ForInStep (Stepping × β) → Prop
  | .yield z => KeepsStarts a z.1
  | .done z => KeepsStarts a z.1

/-- `KeepsStarts` of an early return a loop may hold. -/
def OptKeeps (a : Stepping) (o : Option (Bool × Stepping)) : Prop := ∀ r, o = some r → KeepsP a r

/-- `OptKeeps` of what a pass of an early-returning loop hands on. -/
def OptKeepsStep (a : Stepping) {β : Type} : ForInStep (Option (Bool × Stepping) × β) → Prop
  | .yield z => OptKeeps a z.1
  | .done z => OptKeeps a z.1

theorem keeps_ite {a x y : Stepping} {c : Prop} [Decidable c] (hx : KeepsStarts a x) (hy : KeepsStarts a y) :
    KeepsStarts a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem keeps_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id Stepping} (hm : KeepsStarts a m)
    (hk : ∀ y, KeepsStarts a y → KeepsStarts a (k y)) : KeepsStarts a (m >>= k) := hk _ hm

theorem keepsP_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (Bool × Stepping)} (hm : KeepsStarts a m)
    (hk : ∀ y, KeepsStarts a y → KeepsP a (k y)) : KeepsP a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem keeps_pure {a x : Stepping} (h : KeepsStarts a x) : KeepsStarts a (Pure.pure x : Id Stepping) := h

theorem keeps_run {a : Stepping} {x : Id Stepping} (h : KeepsStarts a x) : KeepsStarts a (Id.run x) := h

theorem keepsP_run {a : Stepping} {x : Id (Bool × Stepping)} (h : KeepsP a x) : KeepsP a (Id.run x) := h

theorem keepsP_pure {a x : Stepping} {b : Bool} (h : KeepsStarts a x) :
    KeepsP a (Pure.pure (b, x) : Id (Bool × Stepping)) := h

theorem keepsP_mk {a x : Stepping} {b : Bool} (h : KeepsStarts a x) : KeepsP a (b, x) := h

theorem keepsP_ite {a : Stepping} {x y : Id (Bool × Stepping)} {c : Prop} [Decidable c] (hx : KeepsP a x)
    (hy : KeepsP a y) : KeepsP a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem keeps_forIn {α : Type} {a init : Stepping} {l : List α} {f : α → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsStarts a init) (hf : ∀ x ∈ l, ∀ y, KeepsStarts a y → KeepsStep a (f x y)) :
    KeepsStarts a (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem keeps_forIn_range {a init : Stepping} {n : Nat} {f : Nat → Stepping → Id (ForInStep Stepping)}
    (h0 : KeepsStarts a init) (hf : ∀ x, ∀ y, KeepsStarts a y → KeepsStep a (f x y)) :
    KeepsStarts a (forIn [:n] init f) := by
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  exact keeps_forIn h0 fun x _ y hy => hf x y hy

theorem keeps_forIn_fst {α β : Type} {a : Stepping} {init : Stepping × β} {l : List α}
    {f : α → Stepping × β → Id (ForInStep (Stepping × β))} (h0 : KeepsStarts a init.1)
    (hf : ∀ x ∈ l, ∀ y : Stepping × β, KeepsStarts a y.1 → KeepsStepM a (f x y)) :
    KeepsStarts a (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem keeps_bind_fst {β : Type} {a : Stepping} {m : Id (Stepping × β)} {k : Stepping × β → Id Stepping}
    (hm : KeepsStarts a (Id.run m).1) (hk : ∀ y : Stepping × β, KeepsStarts a y.1 → KeepsStarts a (k y)) :
    KeepsStarts a (m >>= k : Id Stepping) := hk _ hm

theorem keepsStepM_yield {β : Type} {a x : Stepping} {b : β} (h : KeepsStarts a x) :
    KeepsStepM a (Pure.pure (ForInStep.yield ⟨x, b⟩) : Id _) := h

theorem keepsStepM_done {β : Type} {a x : Stepping} {b : β} (h : KeepsStarts a x) :
    KeepsStepM a (Pure.pure (ForInStep.done ⟨x, b⟩) : Id _) := h

theorem keepsStepM_yield_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsStarts a y.1) :
    KeepsStepM a (Pure.pure (ForInStep.yield y) : Id _) := h

theorem keepsStepM_done_var {β : Type} {a : Stepping} {y : Stepping × β} (h : KeepsStarts a y.1) :
    KeepsStepM a (Pure.pure (ForInStep.done y) : Id _) := h

theorem keepsStep_bind {a : Stepping} {m : Id Stepping} {k : Stepping → Id (ForInStep Stepping)}
    (hm : KeepsStarts a m) (hk : ∀ y, KeepsStarts a y → KeepsStep a (k y)) :
    KeepsStep a (m >>= k : Id (ForInStep Stepping)) := hk _ hm

theorem keepsStep_yield {a y : Stepping} (h : KeepsStarts a y) :
    KeepsStep a (Pure.pure (ForInStep.yield y) : Id _) := h

theorem keepsStep_done {a y : Stepping} (h : KeepsStarts a y) : KeepsStep a (Pure.pure (ForInStep.done y) : Id _) := h

theorem keepsStep_ite {a : Stepping} {x y : Id (ForInStep Stepping)} {c : Prop} [Decidable c] (hx : KeepsStep a x)
    (hy : KeepsStep a y) : KeepsStep a (if c then x else y) := by
  split
  · exact hx
  · exact hy

theorem optKeeps_forIn {α β : Type} {a : Stepping} {init : Option (Bool × Stepping) × β} {l : List α}
    {f : α → Option (Bool × Stepping) × β → Id (ForInStep (Option (Bool × Stepping) × β))} (h0 : OptKeeps a init.1)
    (hf : ∀ x ∈ l, ∀ y : Option (Bool × Stepping) × β, OptKeeps a y.1 → OptKeepsStep a (f x y)) :
    OptKeeps a (Id.run (forIn l init f)).1 := by
  induction l generalizing init with
  | nil => exact h0
  | cons x l ih =>
    rw [List.forIn_cons]
    have h1 := hf x List.mem_cons_self init h0
    generalize f x init = m at h1 ⊢
    cases m with
    | yield y => exact ih h1 fun b hb => hf b (List.mem_cons_of_mem _ hb)
    | done y => exact h1

theorem keepsP_bind_early {β : Type} {a : Stepping} {m : Id (Option (Bool × Stepping) × β)}
    {k : Option (Bool × Stepping) × β → Id (Bool × Stepping)} (hm : OptKeeps a (Id.run m).1)
    (hk : ∀ y : Option (Bool × Stepping) × β, OptKeeps a y.1 → KeepsP a (k y)) :
    KeepsP a (m >>= k : Id (Bool × Stepping)) := hk _ hm

theorem optKeepsStep_done {β : Type} {a x : Stepping} {b : Bool} {c : β} (h : KeepsStarts a x) :
    OptKeepsStep a (Pure.pure (ForInStep.done (some (b, x), c)) : Id _) := by
  intro r hr
  cases hr
  exact h

theorem optKeepsStep_yield_none {β : Type} {a : Stepping} {c : β} :
    OptKeepsStep a (Pure.pure (ForInStep.yield (none, c)) : Id _) := by
  intro r hr
  cases hr

theorem optKeepsStep_yield_same {β : Type} {a : Stepping} {o : Option (Bool × Stepping)} {c : β}
    (h : OptKeeps a o) : OptKeepsStep a (Pure.pure (ForInStep.yield (o, c)) : Id _) := h

theorem optKeeps_some {a : Stepping} {o : Option (Bool × Stepping)} {r : Bool × Stepping} (h : OptKeeps a o)
    (hr : o = some r) : KeepsP a (Pure.pure r : Id (Bool × Stepping)) := h r hr

theorem optKeeps_none {a : Stepping} : OptKeeps a none := by
  intro r hr
  cases hr

set_option hygiene false in
open Lean Elab Tactic Meta in
/-- One step of `KeepsStarts`, `KeepsP`, `KeepsStep`, `KeepsStepM`, `OptKeeps` or `OptKeepsStep` by the head of the
term the goal names: `adds_step`'s dispatch, with the lemma `KeepsStarts.f` for each function `f` of the copy, the
writes a body names directly: a held start removed after the emit of its end (`KeepsStarts.endAt`), and the return's
rewrites of an emitted owe (`KeepsStarts.oweFailedFrom`, `KeepsStarts.oweFreshFrom`), and the mark fresh of the held
start of the episode `oweFreshFrom` found (`KeepsStarts.setAgentWaitFresh`, from `oweFreshFrom_waited` and the
hypothesis the split of its `some` left). -/
elab "keeps_step" : tactic => withMainContext do
  let tgt := (← instantiateMVars (← getMainTarget)).consumeMData
  if tgt.isForall then
    evalTactic (← `(tactic| intros))
    return
  unless tgt.isApp do throwError "keeps_step: no step for the goal {tgt}"
  let pred := tgt.getAppFn.constName?
  unless pred == some ``Workflow.KeepsStarts || pred == some ``Workflow.KeepsP ||
      pred == some ``Workflow.KeepsStep || pred == some ``Workflow.KeepsStepM ||
      pred == some ``Workflow.OptKeeps || pred == some ``Workflow.OptKeepsStep do
    throwError "keeps_step: no step for the goal {tgt}"
  let x := tgt.appArg!.consumeMData
  if pred == some ``Workflow.KeepsStarts && tgt.appFn!.appArg!.consumeMData == x then
    evalTactic (← `(tactic| exact KeepsStarts.refl _))
    return
  if x.isFVar then
    evalTactic (← `(tactic| assumption))
    return
  if x.isLet then
    evalTactic (← `(tactic| dsimp only))
    return
  if pred == some ``Workflow.OptKeeps then
    evalTactic (← `(tactic| first | exact optKeeps_none | apply optKeeps_forIn))
    return
  if pred == some ``Workflow.KeepsStepM then
    let hd := x.getAppFn.constName?
    let y := if hd == some ``Pure.pure then x.appArg! else x
    match y.getAppFn.constName? with
    | some ``ForInStep.done =>
      evalTactic (← `(tactic| first | (apply keepsStepM_done_var; assumption) | apply keepsStepM_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | (apply keepsStepM_yield_var; assumption) | apply keepsStepM_yield))
    | _ => evalTactic (← `(tactic| split))
    return
  if pred == some ``Workflow.OptKeepsStep then
    let y := x.appArg!
    match y.getAppFn.constName? with
    | some ``ForInStep.done => evalTactic (← `(tactic| apply optKeepsStep_done))
    | some ``ForInStep.yield =>
      evalTactic (← `(tactic| first | exact optKeepsStep_yield_none | apply optKeepsStep_yield_same))
    | _ => evalTactic (← `(tactic| split))
    return
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let env ← getEnv
  let t ← (match n with
    | some ``ite =>
      if pred == some ``Workflow.KeepsStarts then `(tactic| first | apply keeps_ite | split)
      else if pred == some ``Workflow.KeepsP then `(tactic| first | apply keepsP_ite | split)
      else if pred == some ``Workflow.KeepsStep then `(tactic| first | apply keepsStep_ite | split)
      else `(tactic| split)
    | some ``dite => `(tactic| split)
    | some c =>
      if isMatcherCore env c then `(tactic| split)
      else if c == ``Bind.bind then
        if pred == some ``Workflow.KeepsP then `(tactic| first | apply keepsP_bind | apply keepsP_bind_early)
        else if pred == some ``Workflow.KeepsStep then `(tactic| apply keepsStep_bind)
        else `(tactic| first | apply keeps_bind | apply keeps_bind_fst)
      else if c == ``ForIn.forIn then `(tactic| first | apply keeps_forIn | apply keeps_forIn_range)
      else if c == ``Prod.fst then
        if x.appArg!.isFVar then `(tactic| assumption)
        else if x.appArg!.isAppOf ``Prod.mk then `(tactic| dsimp only)
        else `(tactic| apply keeps_forIn_fst)
      else if c == ``Id.run then
        if pred == some ``Workflow.KeepsP then `(tactic| apply keepsP_run) else `(tactic| apply keeps_run)
      else if c == ``Pure.pure then
        if pred == some ``Workflow.KeepsStep then
          match x.appArg!.getAppFn.constName? with
          | some ``ForInStep.yield => `(tactic| apply keepsStep_yield)
          | _ => `(tactic| apply keepsStep_done)
        else if pred == some ``Workflow.KeepsP then
          if x.appArg!.isFVar then `(tactic| (apply optKeeps_some <;> assumption)) else `(tactic| apply keepsP_pure)
        else `(tactic| apply keeps_pure)
      else if c == ``Prod.mk then `(tactic| apply keepsP_mk)
      else if c == ``Prod.snd then do
        let inner := match x with
          | .proj _ _ e => e
          | _ => x.appArg!
        match inner.getAppFn.constName? with
        | some ``Workflow.emit => `(tactic| refine KeepsStarts.emit ?_)
        | some c' =>
          let lemma := mkIdent (Name.str `Workflow.KeepsStarts c'.componentsRev.head!.toString)
          `(tactic| (show KeepsP _ _; apply $lemma))
        | none => throwError "keeps_step: no step for {x}"
      else if c == ``Workflow.Stepping.mk then do
        let eff := (x.getArg! 1).consumeMData
        let fresh := match eff with
          | .proj ``Prod 0 z => z
          | _ => if eff.isAppOfArity ``Prod.fst 3 then eff.appArg! else eff
        if eff.isAppOf ``Workflow.oweFailedFrom then `(tactic| apply KeepsStarts.oweFailedFrom)
        else if fresh.isAppOf ``Workflow.oweFreshFrom then `(tactic| apply KeepsStarts.oweFreshFrom)
        else if eff.isAppOf ``List.nil then
          `(tactic| first | exact KeepsStarts.mk (KeepsStarts.refl _) rfl rfl rfl | refine KeepsStarts.mk ?_ rfl rfl rfl)
        else `(tactic| refine KeepsStarts.mk ?_ rfl rfl rfl)
      else if c == ``Workflow.setAgentWaitFresh then
        `(tactic| refine KeepsStarts.setAgentWaitFresh ?_ (oweFreshFrom_waited (by assumption)))
      else if c == ``Workflow.removeAgentWait then
        `(tactic| refine KeepsStarts.endAt ?_
          (by first | exact Or.inr ⟨rfl, rfl, rfl, rfl, rfl⟩ | exact Or.inl ⟨rfl, rfl, rfl, rfl⟩))
      else do
        let lemma := mkIdent (Name.str `Workflow.KeepsStarts c.componentsRev.head!.toString)
        `(tactic| apply $lemma)
    | none => throwError "keeps_step: no step for {x}" : TacticM (TSyntax `tactic))
  evalTactic t

/-! ### The functions of the copy, through their bodies -/

theorem KeepsStarts.holdRetro {a x : Stepping} {ti : Nat} {t : Task} {hold : RetroHold} {n : Notice}
    (h : KeepsStarts a x) : KeepsStarts a (holdRetro x ti t hold n) := by
  ok_unfold [Workflow.holdRetro]
  repeat' keeps_step

theorem KeepsStarts.awaitChildren {a x : Stepping} {ti : Nat} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : KeepsStarts a x) : KeepsStarts a (awaitChildren x ti t mb c n) := by
  ok_unfold [Workflow.awaitChildren]
  repeat' keeps_step

theorem KeepsStarts.holdsStart {a x : Stepping} {t : Task} {mb : Bool} {c : Handoff} {n : Notice}
    (h : KeepsStarts a x) : KeepsP a (holdsStart x t mb c n) := by
  show KeepsP a _
  ok_unfold [Workflow.holdsStart]
  repeat' keeps_step

theorem KeepsStarts.takeMerge {a x : Stepping} {t : Task} {step : LineStep} {claim : String} {n : Notice}
    (h : KeepsStarts a x) : KeepsStarts a (takeMerge x t step claim n) := by
  ok_unfold [Workflow.takeMerge]
  repeat' keeps_step

theorem KeepsStarts.enterReady {a x : Stepping} {t : Task} {step : LineStep} {claim reason : String}
    {movedBack fromAgent : Bool} {carried : Handoff} {ended : Notice} {failed : FailedInput} (h : KeepsStarts a x) :
    KeepsStarts a (enterReady x t step claim movedBack carried reason ended fromAgent failed) := by
  ok_unfold [Workflow.enterReady]
  dsimp only
  gen_pre
  have hp : KeepsStarts a pre := by
    subst hpre
    repeat' keeps_step
  clear hpre
  repeat' keeps_step

theorem KeepsStarts.enter {a x : Stepping} {t : Task} {movedBack : Bool} {carried : Handoff} {reason : String}
    {ended : Notice} (h : KeepsStarts a x) : KeepsStarts a (enter x t movedBack carried reason ended) := by
  ok_unfold [Workflow.enter]
  repeat' keeps_step

theorem KeepsStarts.waitAttestation {a x : Stepping} {ti : Nat} (h : KeepsStarts a x) :
    KeepsStarts a (waitAttestation x ti) := by
  ok_unfold [Workflow.waitAttestation]
  repeat' keeps_step

theorem KeepsStarts.tellInputHead {a x : Stepping} {input source verdict head : String} (h : KeepsStarts a x) :
    KeepsStarts a (tellInputHead x input source verdict head) := by
  ok_unfold [Workflow.tellInputHead]
  repeat' keeps_step

theorem KeepsStarts.queueAttestationRead {a x : Stepping} {s' : State} {t : Task} (h : KeepsStarts a x) :
    KeepsStarts a (queueAttestationRead x s' t) := by
  ok_unfold [Workflow.queueAttestationRead]
  repeat' keeps_step

theorem KeepsStarts.finishPass {a x : Stepping} (h : KeepsStarts a x) : KeepsStarts a (finishPass x) := by
  ok_unfold [Workflow.finishPass]
  repeat' keeps_step

theorem KeepsStarts.finishRounds {a : Stepping} :
    ∀ {n : Nat} {x : Stepping}, KeepsStarts a x → KeepsStarts a (finishRounds n x)
  | 0, _, h => h
  | n + 1, x, h => by
    unfold Workflow.finishRounds
    have h1 := KeepsStarts.finishPass h
    dsimp only
    split
    · exact h1
    · exact KeepsStarts.finishRounds h1

theorem KeepsStarts.finishAttested {a x : Stepping} (h : KeepsStarts a x) : KeepsStarts a (finishAttested x) :=
  KeepsStarts.finishRounds h

theorem KeepsStarts.mergeAttested {a x : Stepping} {ti : Nat} (h : KeepsStarts a x) :
    KeepsP a (mergeAttested x ti) := by
  show KeepsP a _
  ok_unfold [Workflow.mergeAttested]
  repeat' keeps_step

theorem KeepsStarts.passAttested {a x : Stepping} {ti : Nat} (h : KeepsStarts a x) :
    KeepsP a (passAttested x ti) := by
  show KeepsP a _
  ok_unfold [Workflow.passAttested]
  repeat' keeps_step

theorem KeepsStarts.rejoinAttester {a x : Stepping} {ti : Nat} (h : KeepsStarts a x) :
    KeepsStarts a (rejoinAttester x ti) := by
  ok_unfold [Workflow.rejoinAttester]
  repeat' keeps_step

theorem KeepsStarts.moveOn {a x : Stepping} {ti : Nat} {c : Handoff} {n : Notice} {w : StepRecord}
    (h : KeepsStarts a x) : KeepsStarts a (moveOn x ti c n w) := by
  ok_unfold [Workflow.moveOn]
  repeat' keeps_step

theorem KeepsStarts.settleAttestations {a x : Stepping} (h : KeepsStarts a x) :
    KeepsStarts a (settleAttestations x) := by
  ok_unfold [Workflow.settleAttestations]
  repeat' keeps_step

theorem KeepsStarts.releaseHeldRetro {a x : Stepping} (h : KeepsStarts a x) : KeepsStarts a (releaseHeldRetro x) := by
  ok_unfold [Workflow.releaseHeldRetro]
  repeat' keeps_step

theorem KeepsStarts.joinCarried {a x : Stepping} (h : KeepsStarts a x) : KeepsStarts a (joinCarried x) := by
  ok_unfold [Workflow.joinCarried]
  repeat' keeps_step

theorem KeepsStarts.endOverRuns {a x : Stepping} {starting : Option StartPlace} (h : KeepsStarts a x) :
    KeepsStarts a (endOverRuns x starting) := by
  ok_unfold [Workflow.endOverRuns]
  repeat' keeps_step

theorem KeepsStarts.keepAttestations {a x : Stepping} {ti : Nat} {r : Report} {kept : List Attestation}
    (h : KeepsStarts a x) : KeepsStarts a (keepAttestations x ti r kept) := by
  ok_unfold [Workflow.keepAttestations]
  repeat' keeps_step

theorem KeepsStarts.mergerCompleted {a x : Stepping} {r : Report} {entry : Run} (h : KeepsStarts a x) :
    KeepsStarts a (mergerCompleted x r entry) := by
  ok_unfold [Workflow.mergerCompleted]
  repeat' keeps_step

theorem KeepsStarts.tellLateReview {a x : Stepping} {ti : Nat} {entry : Int64} {c : Handoff} {row : Row}
    (h : KeepsStarts a x) : KeepsStarts a (tellLateReview x ti entry c row) := by
  ok_unfold [Workflow.tellLateReview]
  repeat' keeps_step

theorem KeepsStarts.tellPullRequestAtAnotherHead {a x : Stepping} {t : Task} {c : String} {pr : PullRequest}
    (h : KeepsStarts a x) : KeepsStarts a (tellPullRequestAtAnotherHead x t c pr) := by
  ok_unfold [Workflow.tellPullRequestAtAnotherHead]
  repeat' keeps_step

theorem KeepsStarts.tellStuckMergeState {a x : Stepping} {t : Task} {row : Row} {r : Round} (h : KeepsStarts a x) :
    KeepsStarts a (tellStuckMergeState x t row r) := by
  ok_unfold [Workflow.tellStuckMergeState]
  repeat' keeps_step

theorem KeepsStarts.approveAttestation {a x : Stepping} {t : Task} {row : Row} (h : KeepsStarts a x) :
    KeepsP a (approveAttestation x t row) := by
  show KeepsP a _
  ok_unfold [Workflow.approveAttestation]
  repeat' keeps_step

theorem KeepsStarts.rejectedAttestation {a x : Stepping} {t : Task} {row : Row} (h : KeepsStarts a x) :
    KeepsP a (rejectedAttestation x t row) := by
  show KeepsP a _
  ok_unfold [Workflow.rejectedAttestation]
  repeat' keeps_step

/-- One failed input's return: its entry, the rewrite of its owe's failed input, the search for its start, then its
round's tells. -/
theorem KeepsStarts.returnInputStep {a p : Stepping} {t : Task} {row : Row} {carried : Handoff} {round : Bool}
    {id : String} (h : KeepsStarts a p) : KeepsStarts a (returnInputStep p t row carried round id) := by
  unfold Workflow.returnInputStep
  dsimp only
  split
  · exact h
  · refine forIn_inv (KeepsStarts a) ?_ fun _ _ q hq => KeepsStarts.emit hq
    exact KeepsStarts.markAgentWait (KeepsStarts.oweFailedFrom (KeepsStarts.enter (KeepsStarts.mk h rfl rfl rfl)))

/-- One input's return by `returnInput` (`Rows.returnInput_eq`): its entry, the rewrite of its owe's failed input, the
search that writes the failed input only into the start an `await_agent` of that entry holds, then its round's
tells. -/
theorem KeepsStarts.returnInput {a x : Stepping} {id : String} {place : Int64} {why : FailedInput} {counts : Bool}
    {c : Handoff} {reason : String} (h : KeepsStarts a x) :
    KeepsStarts a (returnInput x id place why counts c reason) := by
  have key : ∀ (u : Task) (tells : List Effect), KeepsStarts a (Rows.inputTail x id u tells why c reason) := by
    intro u tells
    have he : Rows.inputTail x id u tells why c reason =
        Id.run (forIn tells (Workflow.markAgentWait
          { (Workflow.enter ({ x with s.tasks := putTask x.s.tasks (taskIndex x.s.tasks id).1 u }) u true c reason
              default) with
            effects := Workflow.oweFailedFrom (Workflow.enter
              ({ x with s.tasks := putTask x.s.tasks (taskIndex x.s.tasks id).1 u }) u true c reason default).effects
              x.effects.length id why }
          x.effects.length id why) fun e q => pure (ForInStep.yield (Workflow.emit q e).2)) := by
      unfold Rows.inputTail
      simp only [Id.run_bind, Workflow.markAgentWait, Workflow.markStep]
      rfl
    rw [he]
    exact forIn_inv (KeepsStarts a)
      (KeepsStarts.markAgentWait (KeepsStarts.oweFailedFrom (KeepsStarts.enter (KeepsStarts.mk h rfl rfl rfl))))
      fun _ _ q hq => KeepsStarts.emit hq
  rw [Rows.returnInput_eq]
  exact key _ _

theorem KeepsStarts.returnInputs {a x : Stepping} {ids : List String} {base : FailedInput} {round : Bool}
    {c : Handoff} {reason : String} (h : KeepsStarts a x) :
    KeepsStarts a (returnInputs x ids base round c reason) := by
  unfold Workflow.returnInputs
  refine forIn_inv (KeepsStarts a) h fun _ _ q hq => ?_
  dsimp only [Id.run, pure, bind]
  split
  · exact hq
  · exact KeepsStarts.returnInput hq

/-- Each open run of a task ends failed (`endOpenRuns`): its `end_step`s, and the open runs lose the task's. -/
theorem KeepsStarts.endOpenRuns {a x : Stepping} {id : String} {place target : Int64} (h : KeepsStarts a x) :
    KeepsStarts a (endOpenRuns x id place target) := by
  ok_unfold [Workflow.endOpenRuns]
  repeat' keeps_step

/-- The return of attested work, through its trace (`returnAttested_input_trace`, `ProofsReturn.lean`): each failed
input's return is `returnInputStep`, whose search writes the failed input only into the start an `await_agent` of its
own entry holds. -/
theorem KeepsStarts.returnAttested {a x : Stepping} {ti : Nat} {c : Handoff} {round : Bool} (h : KeepsStarts a x) :
    KeepsP a (returnAttested x ti c round) := by
  show KeepsStarts a (Workflow.returnAttested x ti c round).2
  by_cases hg : (!x.s.attests || implements (x.s.tasks.getD ti default) ||
      (attestedInputs x.s (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).length == 0) = true
  · unfold Workflow.returnAttested
    simp only [Id.run_bind, Id.run_pure, hg, ↓reduceIte]
    exact h
  by_cases hf : (failedFor x ti).length == 0
  · unfold Workflow.returnAttested
    simp only [Id.run_bind, Id.run_pure, hg, Bool.false_eq_true, ↓reduceIte]
    simp only [failedFor] at hf
    simp only [hf, ↓reduceIte]
    exact h
  have hg' := Bool.of_not_eq_true hg
  simp only [Bool.or_eq_false_iff, Bool.not_eq_false', beq_eq_false_iff_ne, ne_eq, List.length_eq_zero_iff] at hg'
  obtain ⟨⟨ha, himp⟩, hins⟩ := hg'
  have hf' : failedFor x ti ≠ [] := by
    intro hn
    rw [hn] at hf
    exact hf rfl
  rw [returnAttested_input_trace x ti c round ha himp hins hf', returnInputTrace_loop]
  refine forIn_inv (KeepsStarts a) ?_ fun _ _ p hp => KeepsStarts.returnInputStep hp
  unfold failedTells
  exact forIn_inv (KeepsStarts a) (KeepsStarts.waitAttestation h) fun _ _ p hp => KeepsStarts.tellInputHead hp

theorem KeepsStarts.returnWork {a x : Stepping} {ti : Nat} {rt : Int64} {c : Handoff} {reason : String}
    {round : Bool} {n : Notice} {w : StepRecord} (h : KeepsStarts a x) :
    KeepsStarts a (returnWork x ti rt c reason round n w) := by
  ok_unfold [Workflow.returnWork]
  repeat' keeps_step

theorem KeepsStarts.settleRound {a x : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time}
    {c : Handoff} {n : Notice} {w : StepRecord} (h : KeepsStarts a x) :
    KeepsStarts a (settleRound x ti row before at' c n w) := by
  ok_unfold [Workflow.settleRound]
  repeat' keeps_step

/-! ## The events -/

/-- The held starts of `s` that `out` no longer holds as they were, up to a return's marks (`HeldAsF`), are ended
among its effects, `out` holds its held starts in the queue's order where `s` holds them so, and its effects are
numbered from `s`'s last id on, with its allocator at the last number given. -/
def KeptBy (s : State) (out : State × List Effect) : Prop :=
  (∀ w ∈ s.agentWaiters, w.episode ≠ 0 → (∀ x ∈ out.1.agentWaiters, ¬ HeldAsF out.2 x w) →
    ∃ f ∈ out.2, EndsStart f s.issue w) ∧
  (WaitersOrdered s.agentWaiters → WaitersOrdered out.1.agentWaiters) ∧
  idChain s.lastEffect out.2 out.1.lastEffect = true

theorem keptBy_same {s S : State} (hw : S.agentWaiters = s.agentWaiters) (hl : S.lastEffect = s.lastEffect := by rfl) :
    KeptBy s (S, []) :=
  ⟨fun w hw' _ hmiss => (hmiss w (by rw [hw]; exact hw') (HeldAsF.refl _ w)).elim, fun ho => by rw [hw]; exact ho,
    by simp [idChain, hl]⟩

theorem keptBy_of {s : State} {a X : Stepping} (h : KeepsStarts a X) (hw : a.s.agentWaiters = s.agentWaiters)
    (hi : a.s.issue = s.issue := by rfl) (hl : a.s.lastEffect = s.lastEffect := by rfl)
    (he : a.effects = [] := by rfl) : KeptBy s (X.s, X.effects) := by
  refine ⟨fun w hw' hep hmiss => ?_, fun ho => h.2.2.2.1 (by rw [hw]; exact ho), h.2.2.2.2 s.lastEffect ?_⟩
  · have hc := h.2.2.1 w (by rw [hw]; exact hw') hep hmiss
    rw [hi] at hc
    exact hc
  · unfold IdChain
    rw [he, hl]
    simp [idChain]

theorem keptBy_refuse {s : State} {a X : Stepping} {status : Int64} {code w : String} (h : KeepsStarts a X)
    (hw : a.s.agentWaiters = s.agentWaiters) (hi : a.s.issue = s.issue := by rfl)
    (hl : a.s.lastEffect = s.lastEffect := by rfl) (he : a.effects = [] := by rfl) :
    KeptBy s (refuse X status code w) :=
  keptBy_of (KeepsStarts.emit (f := { (default : Effect) with kind := EffectRefuse, refuse := { status, code, words := w } })
    h) hw hi hl he

theorem keptBy_refuseSpent {s : State} {a X : Stepping} {r : Report} {code w : String} (h : KeepsStarts a X)
    (hw : a.s.agentWaiters = s.agentWaiters) (hi : a.s.issue = s.issue := by rfl)
    (hl : a.s.lastEffect = s.lastEffect := by rfl) (he : a.effects = [] := by rfl) :
    KeptBy s (refuseSpent X r code w) :=
  keptBy_refuse (KeepsStarts.spend h) hw hi hl he

theorem pre_keepsStarts {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : C5Reach.Pre s t r st) :
    KeepsStarts { s, effects := [], «at» := t } st := by
  induction h with
  | base row h =>
    subst h
    unfold takenWith
    exact KeepsStarts.closeOwed (KeepsStarts.mk (KeepsStarts.refl _) rfl rfl rfl)
  | keep _ _ _ ih => exact KeepsStarts.keepAttestations ih
  | merger _ _ ih => exact KeepsStarts.mergerCompleted (KeepsStarts.mk ih rfl rfl rfl)
  | plain f _ _ ih => exact KeepsStarts.emit ih
  | rows _ _ ih => exact KeepsStarts.mk ih rfl rfl rfl
  | lateReview _ _ _ _ _ ih => exact KeepsStarts.tellLateReview ih
  | pullRequest _ _ _ _ ih => exact KeepsStarts.tellPullRequestAtAnotherHead ih
  | ite _ _ iha ihb => exact keeps_ite iha ihb

theorem reachAt_keepsStarts {s : State} {t : Core.Time} {r : Report} {st : Stepping}
    (h : C5Reach.ReachAt s t r st) : KeepsStarts { s, effects := [], «at» := t } st := by
  induction h with
  | pre hp => exact pre_keepsStarts hp
  | moveOn c n w hp => exact KeepsStarts.moveOn (pre_keepsStarts hp)
  | returnWork c reason round n w hp => exact KeepsStarts.returnWork (pre_keepsStarts hp)
  | settleRound row before at' c n w hp => exact KeepsStarts.settleRound (pre_keepsStarts hp)
  | plain f _ _ ih => exact KeepsStarts.emit ih
  | ite _ _ iha ihb => exact keeps_ite iha ihb

theorem keptBy_report (s : State) (t : Core.Time) (r : Report) : KeptBy s (report s t r) := by
  rcases report_cases s r with h | h | h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [report_invalidReturnTo h]
    exact keptBy_refuse (KeepsStarts.refl _) rfl
  · rw [report_appliedSame h]
    exact keptBy_same rfl
  · rw [report_changedRetry h]
    exact keptBy_refuse (KeepsStarts.refl _) rfl
  · rw [report_writeFailed h]
    exact keptBy_refuse (KeepsStarts.refl _) rfl
  · rw [report_noRun h]
    rcases servesNoRun_shape (s := s) (t := t) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
      with h1 | ⟨code, w, h1⟩
    · rw [h1]
      exact keptBy_same rfl
    · rw [h1]
      exact keptBy_refuse (KeepsStarts.refl _) rfl
  · obtain ⟨w, hw⟩ := report_stale (t := t) h
    rw [hw]
    exact keptBy_refuseSpent (KeepsStarts.refl _) rfl
  · obtain ⟨code, w, hw⟩ := report_noTask (t := t) h
    rw [hw]
    exact keptBy_refuseSpent (KeepsStarts.refl _) rfl
  · obtain ⟨w, hw⟩ := report_author (t := t) h
    rw [hw]
    exact keptBy_refuse (KeepsStarts.refl _) rfl
  · obtain ⟨code, w, hw⟩ := report_ahead (t := t) h
    rw [hw]
    exact keptBy_refuse (KeepsStarts.refl _) rfl
  · obtain ⟨w, hw⟩ := report_behind (t := t) h
    rw [hw]
    exact keptBy_refuse (keeps_ite (KeepsStarts.emit (KeepsStarts.refl _)) (KeepsStarts.owe (KeepsStarts.refl _))) rfl
  · rcases report_later (t := t) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]
      exact keptBy_refuseSpent (KeepsStarts.refl _) rfl
    · rw [hw]
      exact keptBy_refuse (KeepsStarts.refl _) rfl
  · obtain ⟨st, hR, hout⟩ := C5Reach.report_takenAt (t := t) h
    rw [hout]
    exact keptBy_of (KeepsStarts.settleAttestations (reachAt_keepsStarts hR)) rfl

theorem keptBy_pullRequestEvent (s : State) (t : Core.Time) (p : PullRequestEvent) :
    KeptBy s (pullRequestEvent s t p) := by
  unfold pullRequestEvent
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2, Id.run_pure,
    Id.run_bind]
  repeat' split
  all_goals first
    | exact keptBy_same rfl
    | (refine keptBy_of (a := { s := { s with pullRequest := p.pullRequest }, effects := [], «at» := t }) ?_ rfl
       repeat' keeps_step)

theorem keptBy_agentWaitsWithdrawn (s : State) (at_ : Core.Time) (g : Int64) (by_ : Core.Withdrawal) :
    KeptBy s (agentWaitsWithdrawn s at_ g by_) := by
  unfold agentWaitsWithdrawn
  split
  · exact keptBy_same rfl
  · simp only [Id.run_bind]
    refine keptBy_of (a := { s, effects := [], «at» := at_ }) ?_ rfl
    repeat' keeps_step

theorem keptBy_agentAvailable (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint) :
    KeptBy s (agentAvailable s at_ g point) := by
  unfold agentAvailable
  split
  · exact keptBy_same rfl
  · simp only [Id.run_bind, id_bind, id_pure, id_run]
    repeat' split
    all_goals first
      | exact keptBy_same rfl
      | (refine keptBy_of (a := { s, effects := [], «at» := at_ }) ?_ rfl
         repeat' keeps_step)

theorem keptBy_awaitAgent (s : State) (t : Core.Time) (start : Owe) : KeptBy s (awaitAgent s t start) := by
  have key : ∀ (f : AgentWaiter → Option (State × List Effect) × Core.Time →
        Id (ForInStep (Option (State × List Effect) × Core.Time))) (r : State × List Effect),
      (∀ a b, (Id.run (f a b)).value.1 = none ∨ (Id.run (f a b)).value.1 = some (s, [])) →
      (Id.run (forIn s.agentWaiters ((none : Option (State × List Effect)), t) f)).1 = some r → r = (s, []) := by
    intro f r hf hr
    rcases forIn_none_or s.agentWaiters t (s, []) f hf with h0 | h0 <;> rw [hr] at h0 <;> cases h0 <;> rfl
  unfold awaitAgent
  dsimp only [Id.run, pure, bind]
  repeat' split
  all_goals first
    | exact keptBy_same rfl
    | (rename_i r hr
       have hrs := key _ r (fun w b => by
         dsimp only [Id.run, pure, bind]
         repeat' split
         all_goals dsimp only [ForInStep.value]
         all_goals first | exact Or.inl rfl | exact Or.inr rfl) hr
       subst hrs
       exact keptBy_same rfl)
    | (refine keptBy_of (a := { s, effects := [], «at» := t }) ?_ rfl
       repeat' keeps_step)

/-- A `head_failed` at the head of the task's last return (`repeatHeadFailed`) writes only the task's last return
and tells the claims of the work under way. -/
theorem keptBy_repeatHeadFailed (s : State) (t : Core.Time) (ti : Nat) (T : Task) (hf : HeadFailed) :
    KeptBy s (repeatHeadFailed s t ti T hf) := by
  unfold repeatHeadFailed
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2, Id.run_pure,
    Id.run_bind]
  split
  · exact keptBy_same rfl
  · refine keptBy_of (a := { s := { s with tasks := putTask s.tasks ti ?T }, effects := [], «at» := t }) ?_ rfl
    case T => exact { T with lastReturn := { T.lastReturn with
      failing := T.lastReturn.failing ++ hf.failing.filter (fun c => !T.lastReturn.failing.contains c) } }
    repeat' keeps_step

set_option maxHeartbeats 1000000 in
theorem keptBy_headFailed (s : State) (t : Core.Time) (hf : HeadFailed) : KeptBy s (headFailed s t hf) := by
  unfold headFailed
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2, Id.run_pure,
    Id.run_bind]
  repeat' split
  all_goals first
    | exact keptBy_repeatHeadFailed _ _ _ _ _
    | exact keptBy_same rfl
    | (refine keptBy_of (a := { s, effects := [], «at» := t }) ?_ rfl
       repeat' keeps_step)

/-- Every step of the copy keeps its input's held starts, or ends them. -/
theorem step_keptBy (s : State) (e : Event) : KeptBy s (step s e) := by
  unfold step
  by_cases h1 : (e.kind == EventReport) = true
  · simp only [h1, ↓reduceIte]
    exact keptBy_report _ _ _
  by_cases h2 : (e.kind == EventDelivered) = true
  · simp only [h1, h2, Bool.false_eq_true, ↓reduceIte]
    exact keptBy_of (KeepsStarts.closeOwed (KeepsStarts.refl _)) rfl
  by_cases h3 : (e.kind == EventPullRequest) = true
  · simp only [h1, h2, h3, Bool.false_eq_true, ↓reduceIte]
    exact keptBy_pullRequestEvent _ _ _
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · simp only [h1, h2, h3, h4, Bool.false_eq_true, ↓reduceIte]
    exact keptBy_agentAvailable _ _ _ _
  by_cases h5 : (e.kind == EventAgentWaitsWithdrawn) = true
  · simp only [h1, h2, h3, h4, h5, Bool.false_eq_true, ↓reduceIte]
    exact keptBy_agentWaitsWithdrawn _ _ _ _
  by_cases h7 : (e.kind == EventAwaitAgent) = true
  · simp only [h1, h2, h3, h4, h5, h7, Bool.false_eq_true, ↓reduceIte]
    exact keptBy_awaitAgent _ _ _
  by_cases h8 : (e.kind == EventSettle) = true
  · simp only [h1, h2, h3, h4, h5, h7, h8, Bool.false_eq_true, ↓reduceIte]
    unfold settle
    exact keptBy_of (KeepsStarts.joinCarried (KeepsStarts.releaseHeldRetro
      (KeepsStarts.endOverRuns (KeepsStarts.settleAttestations (KeepsStarts.refl _))))) rfl
  by_cases h9 : (e.kind == EventSettleStart) = true
  · simp only [h1, h2, h3, h4, h5, h7, h8, h9, Bool.false_eq_true, ↓reduceIte]
    unfold settleStart
    exact keptBy_of (KeepsStarts.endOverRuns (KeepsStarts.refl _)) rfl
  by_cases h6 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
  · simp only [h1, h2, h3, h4, h5, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
    exact keptBy_agentAvailable _ _ _ _
  by_cases h10 : (e.kind == EventHeadFailed) = true
  · simp only [h1, h2, h3, h4, h5, h7, h8, h9, h6, h10, Bool.false_eq_true, ↓reduceIte]
    exact keptBy_headFailed _ _ _
  · simp only [h1, h2, h3, h4, h5, h7, h8, h9, h6, h10, Bool.false_eq_true, ↓reduceIte]
    exact keptBy_same rfl

/-- Under the id contract no `await_agent` of the step holds the episode of a held start of its input: the step's
effects are numbered from the input's `LastEffect` + 1 on (`KeptBy`), without wrapping, and every held start's episode
is at or below `LastEffect`. So a held start the output holds as it was up to a return's marks (`HeldAsF`) is the
held start itself. -/
theorem held_of_heldF {s : State} {out : State × List Effect} {t : Core.Time} {x w : AgentWaiter}
    (hk : KeptBy s out) (hids : Rows.IdsBelow { s, effects := [], «at» := t })
    (hroom : s.lastEffect.toInt + out.2.length < 2 ^ 63) (hw : w ∈ s.agentWaiters) (h : HeldAsF out.2 x w) :
    HeldAs out.2 x w := by
  have hxe : x = w := h.eq fun g hg _ hgi => by
    have hlt := idChain_above s.lastEffect _ _ hk.2.2 hroom g hg
    have hle : w.episode.toInt ≤ s.lastEffect.toInt := Int64.le_iff_toInt_le.mp (hids w hw)
    rw [hgi] at hlt
    omega
  rw [hxe]
  exact HeldAs.refl _ w

/-- C5 for a held start: under the runner's id contract, the copy leaves no core-owned held start without its
`Close` or its `Moot`. -/
theorem held_starts_kept : HeldStartsKept step := fun s e hids hroom w hw hep hmiss =>
  (step_keptBy s e).1 w hw hep fun x hx hxw => hmiss x hx (held_of_heldF (step_keptBy s e) hids hroom hw hxw)

/-- The queue's order (`doc.go:108-109`): every step of the copy leaves held starts it is given in order by (Since,
Task, Episode) in that order. -/
theorem waiters_keep_order : WaitersKeepOrder step := fun s e => (step_keptBy s e).2.1

/-- A step that, at one input that keeps the id contract, leaves the copy's state with `AgentWaiters` emptied and
emits the copy's effects, none of which ends a held start of the input, breaks the rule: the shape of the acceptance
worker's planted W-D4 steps. -/
theorem not_heldStartsKept_of_empties {stepFn : State → Event → State × List Effect} {s : State} {e : Event}
    (hb : stepFn s e = ({ (step s e).1 with agentWaiters := [] }, (step s e).2))
    (hlost : ∃ w ∈ s.agentWaiters, w.episode ≠ 0 ∧ ∀ g ∈ (step s e).2, ¬ EndsStart g s.issue w)
    (hids : Rows.IdsBelow { s, effects := [], «at» := e.«at» })
    (hroom : s.lastEffect.toInt + (step s e).2.length < 2 ^ 63) :
    ¬ HeldStartsKept stepFn := by
  intro h
  obtain ⟨w, hw, hep, hno⟩ := hlost
  obtain ⟨f, hf, hr⟩ := h s e hids (by rw [hb]; exact hroom) w hw hep
    (by rw [hb]; intro x hx; exact absurd hx List.not_mem_nil)
  rw [hb] at hf
  exact hno f hf hr

namespace C5Witness

/-- Task `a`'s implementer start at place 2, held after an `AwaitAgent` (episode 1). -/
def heldImpl : State := (step (at_ 2) (NewAwaitAgent 300 implStart)).1

/-- An agent-available fact of `heldImpl`'s generation. -/
def agentFree : Event := NewAgentAvailable 400 3

/-- `freed` with a task `c`, a copy of task `a` at place 2 that waits for nothing, and a wait of no episode of `c`'s
implementer start, of generation 3, since 100: the engine's legacy wait, before `a`'s held start (since 200). -/
def legacyC : State :=
  { freed with
    tasks := freed.tasks ++ [{ freed.tasks.getD 0 default with id := "c", wait := "" }]
    agentWaiters :=
      { freed.agentWaiters.getD 0 default with task := "c", since := 100, episode := 0, start := default } ::
        freed.agentWaiters }

/-- Task `c`'s implementer start at place 2, found busy at time 250. -/
def heldC : Event := NewAwaitAgent 250 { implStart with task := "c" }

/-- `legacyC` after `heldC`: `c`'s start held at the legacy wait's Since, before `a`'s. -/
def queued : State := (step legacyC heldC).1

/-- An implementation step whose agent is `x`. -/
def rerunStep : LineStep :=
  { (default : LineStep) with
    phase := Implementing, role := Implementer, claim := "i", implements := true, agent := "x" }

/-- Task `a` implements at its own first step, at its pull request's head `h1`. -/
def rerunA : Task :=
  { (default : Task) with id := "a", line := [rerunStep], «at» := 1, state := TaskRunning, pullHead := "h1" }

/-- Task `c`, running the same step. -/
def rerunC : Task := { (default : Task) with id := "c", line := [rerunStep], «at» := 1, state := TaskRunning }

/-- Task `c`'s held start of episode `ep`, for agent `x`, of generation 3, since 0. -/
def waiterC (ep : Core.EffectID) : AgentWaiter :=
  { (default : AgentWaiter) with
    generation := 3, task := "c", place := 1, role := Implementer, claim := "i", agent := "x", episode := ep,
    since := 0 }

/-- `a` and `c` at their first step, `c`'s start held at episode `ep`, `LastEffect` at `last`, and `rerunFreshAfter`
at 1, so `a`'s first run again starts a fresh agent. -/
def heldRerun (ep last : Core.EffectID) : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", rerunFreshAfter := 1, lastEffect := last,
    tasks := [rerunA, rerunC], agentWaiters := [waiterC ep] }

/-- `c`'s start held at episode 1, above `LastEffect` 0. -/
def heldAbove : State := heldRerun 1 0

/-- `c`'s start held at the smallest Int64, at or below `LastEffect`, the largest. -/
def heldWrap : State := heldRerun Int64.minValue Int64.maxValue

/-- A CI check failed at `a`'s current head. -/
def failsA : Event := NewHeadFailed 300 { task := "a", head := "h1", kind := HeadFailedCI }

end C5Witness

open C5Witness in
/-- `IdsBelow` is needed. In `heldAbove`, `c`'s held start has episode 1, above `LastEffect` 0, while the ids the step
mints do not wrap. At `failsA` the copy returns `a` to its own step, the run again reaches `rerunFreshAfter`, and `a`
waits for agent `x`, which `c`'s start holds: the step mints the `await_agent` 1 (`LastEffect` + 1) for `a`, and the
mark fresh lands on the first held start of episode 1, `c`'s, while `a`'s new start stays not fresh. The rule without
`IdsBelow` fails there: `c`'s start is no longer held as it was, and nothing ends it. -/
theorem held_starts_need_ids_below :
    ¬ Rows.IdsBelow { s := heldAbove, effects := [], «at» := failsA.«at» } ∧
    heldAbove.lastEffect.toInt + (step heldAbove failsA).2.length < 2 ^ 63 ∧
    (step heldAbove failsA).1.agentWaiters.map (fun w => (w.task, w.episode, w.start.fresh)) =
      [("c", 1, true), ("a", 1, false)] ∧
    ¬ ∀ (s : State) (e : Event), s.lastEffect.toInt + (step s e).2.length < 2 ^ 63 →
      ∀ w ∈ s.agentWaiters, w.episode ≠ 0 → (∀ x ∈ (step s e).1.agentWaiters, ¬ HeldAs (step s e).2 x w) →
        ∃ f ∈ (step s e).2, EndsStart f s.issue w := by
  have hc : (∀ x ∈ (step heldAbove failsA).1.agentWaiters, ¬ HeldAs (step heldAbove failsA).2 x (waiterC 1)) ∧
      ¬ ∃ f ∈ (step heldAbove failsA).2, EndsStart f heldAbove.issue (waiterC 1) := by
    unfold HeldAs EndsStart
    decide +kernel
  refine ⟨by unfold Rows.IdsBelow; decide +kernel, by decide +kernel, by decide +kernel, fun h => hc.2 ?_⟩
  exact h heldAbove failsA (by decide +kernel) (waiterC 1) (by decide +kernel) (by decide +kernel) hc.1

open C5Witness in
/-- The bound that the step's ids do not wrap is needed. In `heldWrap`, `c`'s held start has the smallest Int64 as its
episode, at or below `LastEffect`, the largest, so `IdsBelow` holds. At `failsA` the copy acts as in
`held_starts_need_ids_below`: the `await_agent` it mints for `a`, `LastEffect` + 1, wraps to the smallest Int64, `c`'s
episode, and the mark fresh lands on `c`'s start. The rule without the bound fails there. -/
theorem held_starts_need_no_wrap :
    Rows.IdsBelow { s := heldWrap, effects := [], «at» := failsA.«at» } ∧
    ¬ heldWrap.lastEffect.toInt + (step heldWrap failsA).2.length < 2 ^ 63 ∧
    (step heldWrap failsA).1.agentWaiters.map (fun w => (w.task, w.episode, w.start.fresh)) =
      [("c", Int64.minValue, true), ("a", Int64.minValue, false)] ∧
    ¬ ∀ (s : State) (e : Event), Rows.IdsBelow { s, effects := [], «at» := e.«at» } →
      ∀ w ∈ s.agentWaiters, w.episode ≠ 0 → (∀ x ∈ (step s e).1.agentWaiters, ¬ HeldAs (step s e).2 x w) →
        ∃ f ∈ (step s e).2, EndsStart f s.issue w := by
  have hc : (∀ x ∈ (step heldWrap failsA).1.agentWaiters,
        ¬ HeldAs (step heldWrap failsA).2 x (waiterC Int64.minValue)) ∧
      ¬ ∃ f ∈ (step heldWrap failsA).2, EndsStart f heldWrap.issue (waiterC Int64.minValue) := by
    unfold HeldAs EndsStart
    decide +kernel
  have hids : Rows.IdsBelow { s := heldWrap, effects := [], «at» := failsA.«at» } := by
    unfold Rows.IdsBelow
    decide +kernel
  refine ⟨hids, by decide +kernel, by decide +kernel, fun h => hc.2 ?_⟩
  exact h heldWrap failsA hids (waiterC Int64.minValue) (by decide +kernel) (by decide +kernel) hc.1

open C5Witness in
/-- The statement's case occurs on a reachable state: `heldImpl` holds one start, episode 1; at `agentFree` its agent
is free, so the step leaves no held start and closes that start, `started`. -/
theorem held_starts_kept_coverage :
    heldImpl.agentWaiters.map (·.episode) = [1] ∧ (step heldImpl agentFree).1.agentWaiters = [] ∧
    (step heldImpl agentFree).2.any (fun f => f.kind == EffectClose && f.close.kind == "start" &&
      f.close.episode == 1 && f.close.outcome == Core.Started) = true := by
  decide +kernel

open C5Witness in
/-- The rule's case occurs with an insert inside the queue: `legacyC` holds `c`'s legacy wait (since 100) before `a`'s
held start (since 200), in order. At `heldC` (time 250) the copy holds `c`'s start from the legacy wait's Since, so it
keeps its place in the queue, before `a`'s (`doc.go:399-400`), and the queue stays in order. At an agent-available
fact the copy then starts `c`, the first of the queue, and not `a`, whose agent `c` then holds. -/
theorem waiters_keep_order_coverage :
    WaitersOrdered legacyC.agentWaiters ∧
    legacyC.agentWaiters.map (fun w => (w.task, w.since, w.episode)) = [("c", 100, 0), ("a", 200, 1)] ∧
    WaitersOrdered queued.agentWaiters ∧
    queued.agentWaiters.map (fun w => (w.task, w.since)) = [("c", 100), ("a", 200)] ∧
    queued.agentWaiters.all (·.episode != 0) = true ∧
    ((step queued agentFree).2.filter (·.kind == EffectOweTask)).map (·.owe.task) = ["c"] := by
  decide +kernel

/-! ## The axioms check -/

/-- info: 'Workflow.held_starts_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_starts_kept
/-- info: 'Workflow.held_starts_kept_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_starts_kept_coverage
/-- info: 'Workflow.waiters_keep_order' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms waiters_keep_order
/-- info: 'Workflow.waiters_keep_order_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms waiters_keep_order_coverage
/-- info: 'Workflow.held_starts_need_ids_below' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_starts_need_ids_below
/-- info: 'Workflow.held_starts_need_no_wrap' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms held_starts_need_no_wrap

end Workflow
