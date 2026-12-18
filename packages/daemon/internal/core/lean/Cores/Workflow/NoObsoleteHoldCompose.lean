import Cores.Workflow.NoObsoleteHold

/-!
# No obsolete hold: the parts of a fact, and how they compose

A fact as the runner applies it is its acts, then its close: the `Settle`, the engine's acts at the end of that apply
(`Progress.CloseAct`), then the `AgentAvailable` of the issue's generation (`Progress.factOf`, `Fact.lean`). The
guarantee splits along it:

- `ContractKept`: every event that mints ids above 0 at a time of the runner keeps the loader's contract
  (`HoldContract`); each engine write leaves it by `HoldActsOK`;
- `SettleLeaves`: after a `Settle`, every task the core holds, but one waiting for its agent, has a reason the spec
  names, or the settle's next pass would act on it (`Unsettled`, the one exclusion, LEGION 2026-12-18 01:41Z);
- `CloseActKeeps`: each engine act inside the close keeps the issue's generation and whether it is in the workflow,
  and leaves every task not waiting for its agent either running and waiting for nothing, or as it was with its
  reasons and exclusion (`KeepsReasons`);
- `HandOnLeaves`: after the `AgentAvailable` of the generation, every task waiting for its agent has a held start that
  cannot start (`AgentBusy`), and every other task was released or is as it was, its reasons and exclusion kept.

`fact_keeps_of` composes them into `FactKeepsNoObsoleteHoldExcept step`. `NoObsoleteHoldContract.lean`,
`NoObsoleteHoldSettle.lean` and `NoObsoleteHoldHand.lean` prove the parts; `NoObsoleteHoldProof.lean` states
`fact_keeps_no_obsolete_hold` and `run_keeps_no_obsolete_hold` from them.
-/

namespace Workflow.NoObsoleteHold

/-- Every event meeting the runner's guard, at a time of the runner, that mints ids above 0 keeps the loader's
contract. -/
def ContractKept : Prop :=
  ∀ (s : State) (e : Event), HoldContract s → EventGuard s e → e.«at» ≠ 0 → Progress.IdsPositive (step s e).2 →
    HoldContract (step s e).1

/-- After a `Settle`, every task the core holds, but one waiting for its agent, has a reason the spec names, or the
settle's next pass would act on it. -/
def SettleLeaves : Prop :=
  ∀ (x : State) (at_ : Core.Time), at_ ≠ 0 → HoldContract x → HoldContract (step x (NewSettle at_)).1 →
    ∀ t ∈ (step x (NewSettle at_)).1.tasks, Held (step x (NewSettle at_)).1 t →
      ¬ (t.state = TaskRunning ∧ t.wait = WaitAgent) →
        HoldReason (step x (NewSettle at_)).1 t ∨ Unsettled (step x (NewSettle at_)).1 t

/-- From `p` to `q` the generation and whether the issue is in the workflow stay, and every task of `q` not waiting for
its agent is running and waiting for nothing, or a task of `p` as it was, whose reasons and exclusion hold on. -/
def KeepsReasons (p q : State) : Prop :=
  q.generation = p.generation ∧ q.outOfWorkflow = p.outOfWorkflow ∧
    ∀ t ∈ q.tasks, ¬ (t.state = TaskRunning ∧ t.wait = WaitAgent) →
      (t.state = TaskRunning ∧ t.wait = "") ∨ Finished t ∨
        (t ∈ p.tasks ∧ (HoldReason p t → HoldReason q t) ∧ (Unsettled p t → Unsettled q t))

theorem KeepsReasons.refl (p : State) : KeepsReasons p p :=
  ⟨rfl, rfl, fun t ht _ => Or.inr (Or.inr ⟨ht, id, id⟩)⟩

theorem KeepsReasons.trans {p q r : State} (h1 : KeepsReasons p q) (h2 : KeepsReasons q r) : KeepsReasons p r := by
  refine ⟨h2.1.trans h1.1, h2.2.1.trans h1.2.1, fun t ht hw => ?_⟩
  rcases h2.2.2 t ht hw with hi | hf | ⟨hq, hr2, hu2⟩
  · exact Or.inl hi
  · exact Or.inr (Or.inl hf)
  · rcases h1.2.2 t hq hw with hi | hf | ⟨hp, hr1, hu1⟩
    · exact Or.inl hi
    · exact Or.inr (Or.inl hf)
    · exact Or.inr (Or.inr ⟨hp, hr2 ∘ hr1, hu2 ∘ hu1⟩)

/-- Each engine act inside a close, a hand-off meeting the runner's guard, from a state that meets the contract to one
that meets it, keeps the reasons. -/
def CloseActKeeps : Prop :=
  ∀ (p : State) (a : Progress.Act), HoldContract p → Progress.CloseAct p a →
    (∀ e, a = .event e → EventGuard p e) →
    HoldContract (Progress.applyAct step p a) → KeepsReasons p (Progress.applyAct step p a)

/-- After the `AgentAvailable` of the issue's generation: the issue is as much in the workflow as it was; every task
waiting for its agent has a held start that cannot start; and every other task was released (running, waiting for
nothing) or is a task as it was, whose reasons and exclusion the hand-on keeps. -/
def HandOnLeaves : Prop :=
  ∀ (x : State) (at_ : Core.Time), HoldContract x → HoldContract (step x (NewAgentAvailable at_ x.generation)).1 →
    (step x (NewAgentAvailable at_ x.generation)).1.outOfWorkflow = x.outOfWorkflow ∧
    (∀ t ∈ (step x (NewAgentAvailable at_ x.generation)).1.tasks, t.state = TaskRunning → t.wait = WaitAgent →
      AgentBusy (step x (NewAgentAvailable at_ x.generation)).1 t) ∧
    (∀ t ∈ (step x (NewAgentAvailable at_ x.generation)).1.tasks, ¬ (t.state = TaskRunning ∧ t.wait = WaitAgent) →
      (t.state = TaskRunning ∧ t.wait = "") ∨
      (t ∈ x.tasks ∧ (HoldReason x t → HoldReason (step x (NewAgentAvailable at_ x.generation)).1 t) ∧
        (Unsettled x t → Unsettled (step x (NewAgentAvailable at_ x.generation)).1 t)))

/-- A fact's acts keep the contract. -/
theorem acts_contract (hA : ContractKept) {guard : State → Progress.Act → Prop} :
    ∀ (s : State) (acts : List Progress.Act), HoldContract s → HoldActsOK step guard s acts →
      HoldContract (Progress.runActs step s acts)
  | _, [], hs, _ => hs
  | s, .event e :: acts, hs, ⟨_, hg, he, hp, hrest⟩ => acts_contract hA (step s e).1 acts (hA s e hs hg he hp) hrest
  | _, .write s' :: acts, _, ⟨_, _, hs', hrest⟩ => acts_contract hA s' acts hs' hrest

/-- The engine's acts inside a close keep the contract and the reasons. -/
theorem close_acts_keep (hA : ContractKept) (hK : CloseActKeeps) :
    ∀ (s : State) (acts : List Progress.Act), HoldContract s → HoldActsOK step Progress.CloseAct s acts →
      HoldContract (Progress.runActs step s acts) ∧ KeepsReasons s (Progress.runActs step s acts)
  | s, [], hs, _ => ⟨hs, KeepsReasons.refl s⟩
  | s, .event e :: acts, hs, ⟨hg, hgd, he, hp, hrest⟩ => by
      have hs1 := hA s e hs hgd he hp
      obtain ⟨hc, hk⟩ := close_acts_keep hA hK (step s e).1 acts hs1 hrest
      exact ⟨hc, (hK s (.event e) hs hg (fun _ he' => by cases he'; exact hgd) hs1).trans hk⟩
  | s, .write s' :: acts, hs, ⟨hg, _, hs', hrest⟩ => by
      obtain ⟨hc, hk⟩ := close_acts_keep hA hK s' acts hs' hrest
      exact ⟨hc, (hK s (.write s') hs hg (fun _ he' => by cases he') hs').trans hk⟩

/-- The parts give the guarantee with its one exclusion. -/
theorem fact_keeps_of (hA : ContractKept) (hC : SettleLeaves) (hK : CloseActKeeps) (hB : HandOnLeaves) :
    FactKeepsNoObsoleteHoldExcept step := by
  intro s acts a mid hs ha hc
  have h0 := acts_contract hA s acts hs ha
  unfold Progress.factOf Progress.closeFact
  dsimp only
  generalize Progress.runActs step s acts = s0 at h0 hc ⊢
  obtain ⟨ha0, hp1, hmid, hp2⟩ := hc
  have hz := hA s0 (NewSettle a) h0 (EventGuard.of_kind (by show EventSettle ≠ EventAwaitAgent; decide)) ha0 hp1
  generalize hzdef : (step s0 (NewSettle a)).1 = z at hz hmid hp2 ⊢
  obtain ⟨hx, hzx⟩ := close_acts_keep hA hK z mid hz hmid
  generalize hxdef : Progress.runActs step z mid = x at hx hzx hp2 ⊢
  have hgen : x.generation = z.generation := hzx.1
  have hy := hA x (NewAgentAvailable a z.generation) hx
    (EventGuard.of_kind (by show EventAgentAvailable ≠ EventAwaitAgent; decide)) ha0 hp2
  refine ⟨?_, hy⟩
  rw [← hgen] at hy ⊢
  obtain ⟨hw, hT, hR⟩ := hB x a hx hy
  intro t ht hh
  by_cases hwa : t.state = TaskRunning ∧ t.wait = WaitAgent
  · exact Or.inl (Or.inl (hT t ht hwa.1 hwa.2))
  · rcases hR t ht hwa with hrun | ⟨hmx, hkr, hku⟩
    · exact absurd hh.2.2 (by rw [hrun.1, hrun.2]; simp)
    · rcases hzx.2.2 t hmx hwa with hrun | hfin | ⟨hmz, hkr', hku'⟩
      · exact absurd hh.2.2 (by rw [hrun.1, hrun.2]; simp)
      · exact absurd hfin hh.2.1
      · have hhz : Held z t := by
          refine ⟨?_, hh.2.1, hh.2.2⟩
          have := hh.1
          unfold Wants at this ⊢
          rw [← hzx.2.1, ← hw]; exact this
        rw [← hzdef] at hmz hhz
        rcases hC s0 a ha0 h0 (hzdef ▸ hz) t hmz hhz hwa with hr | hu
        · rw [hzdef] at hr; exact Or.inl (hkr (hkr' hr))
        · rw [hzdef] at hu; exact Or.inr (hku (hku' hu))

/-- info: 'Workflow.NoObsoleteHold.fact_keeps_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fact_keeps_of

/-! ## The guarantee itself, once the settle repeats its pass (LEGION 2026-12-18 01:41Z) -/

/-- After a `Settle`, every task the core holds, but one waiting for its agent, has a reason the spec names: the
settle repeats its pass until it changes nothing, so no next pass would act on a task it leaves. -/
def SettleLeavesAll : Prop :=
  ∀ (x : State) (at_ : Core.Time), at_ ≠ 0 → HoldContract x → HoldContract (step x (NewSettle at_)).1 →
    ∀ t ∈ (step x (NewSettle at_)).1.tasks, Held (step x (NewSettle at_)).1 t →
      ¬ (t.state = TaskRunning ∧ t.wait = WaitAgent) → HoldReason (step x (NewSettle at_)).1 t

/-- The parts give the guarantee with no exclusion, where the settle leaves every held task a reason. -/
theorem fact_keeps_all_of (hA : ContractKept) (hC : SettleLeavesAll) (hK : CloseActKeeps) (hB : HandOnLeaves) :
    FactKeepsNoObsoleteHold step := by
  intro s acts a mid hs ha hc
  have h0 := acts_contract hA s acts hs ha
  unfold Progress.factOf Progress.closeFact
  dsimp only
  generalize Progress.runActs step s acts = s0 at h0 hc ⊢
  obtain ⟨ha0, hp1, hmid, hp2⟩ := hc
  have hz := hA s0 (NewSettle a) h0 (EventGuard.of_kind (by show EventSettle ≠ EventAwaitAgent; decide)) ha0 hp1
  generalize hzdef : (step s0 (NewSettle a)).1 = z at hz hmid hp2 ⊢
  obtain ⟨hx, hzx⟩ := close_acts_keep hA hK z mid hz hmid
  generalize hxdef : Progress.runActs step z mid = x at hx hzx hp2 ⊢
  have hgen : x.generation = z.generation := hzx.1
  have hy := hA x (NewAgentAvailable a z.generation) hx
    (EventGuard.of_kind (by show EventAgentAvailable ≠ EventAwaitAgent; decide)) ha0 hp2
  refine ⟨?_, hy⟩
  rw [← hgen] at hy ⊢
  obtain ⟨hw, hT, hR⟩ := hB x a hx hy
  intro t ht hh
  by_cases hwa : t.state = TaskRunning ∧ t.wait = WaitAgent
  · exact Or.inl (hT t ht hwa.1 hwa.2)
  · rcases hR t ht hwa with hrun | ⟨hmx, hkr, -⟩
    · exact absurd hh.2.2 (by rw [hrun.1, hrun.2]; simp)
    · rcases hzx.2.2 t hmx hwa with hrun | hfin | ⟨hmz, hkr', -⟩
      · exact absurd hh.2.2 (by rw [hrun.1, hrun.2]; simp)
      · exact absurd hfin hh.2.1
      · have hhz : Held z t := by
          refine ⟨?_, hh.2.1, hh.2.2⟩
          have := hh.1
          unfold Wants at this ⊢
          rw [← hzx.2.1, ← hw]; exact this
        rw [← hzdef] at hmz hhz
        have hr := hC s0 a ha0 h0 (hzdef ▸ hz) t hmz hhz hwa
        rw [hzdef] at hr
        exact hkr (hkr' hr)

/-- info: 'Workflow.NoObsoleteHold.fact_keeps_all_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fact_keeps_all_of

end Workflow.NoObsoleteHold
