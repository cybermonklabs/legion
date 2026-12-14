import Cores.Sessions.Proofs.Holds

/-!
# Agent keys stay distinct, and holds stay with agents of an issue, in every reachable state
-/

namespace Sessions

theorem if_neg' {α : Sort _} {p : Prop} [Decidable p] (h : ¬p) {a b : α} : (if p then a else b) = b := by
  simp [h]

theorem ND.putNew (c : Ctx) (A : Agent) (hnone : ¬ ((c.s.agent? A.key).isSome = true)) (hnd : ND c) :
    ND (c.setS { c.s with agents := putBy (·.key) A c.s.agents }) := by
  have hnot : ∀ x ∈ c.s.agents, x.key ≠ A.key := by
    intro x hx hk
    apply hnone
    have : (c.s.agents.find? (·.key == A.key)).isSome := by
      rw [List.find?_isSome]; exact ⟨x, hx, by simp [hk]⟩
    simpa [State.agent?] using this
  show ((putBy (·.key) A c.s.agents).map (·.key)).Nodup
  unfold putBy
  rw [if_neg' (by simpa using hnot)]
  refine nodup_insertBy ?_ hnd
  intro hk
  obtain ⟨x, hx, hxk⟩ := List.mem_map.1 hk
  exact hnot x hx hxk

theorem ND.ite {c₁ c₂ : Ctx} {p : Prop} [Decidable p] (h₁ : p → ND c₁) (h₂ : ¬p → ND c₂) :
    ND (if p then c₁ else c₂) := by
  split
  · exact h₁ ‹_›
  · exact h₂ ‹_›

theorem ND.desired (c : Ctx) (ev : Desired) (hnd : ND c) : ND (c.desired ev) := by
  have hm : ∀ {d : Ctx} (k : String) (f : Agent → Agent), ND d →
      (∀ a, (f a).key = a.key ∧ ((f a).proc == ProcWaiting) = (a.proc == ProcWaiting)) → ND (d.modAgent k f) :=
    fun k f hd hf => hd.of_pk (pk_modAgent _ _ _ hf)
  unfold Ctx.desired
  try dsimp only
  split
  · exact hnd
  · try dsimp only
    have h1 : ∀ (A : Agent), A.key = ev.agent → ND (if (c.s.agent? ev.agent).isSome = true then c else
        c.setS { c.s with agents := putBy (·.key) A c.s.agents }) := by
      intro A hA
      split
      · exact hnd
      · rename_i hn
        exact ND.putNew c A (hA ▸ hn) hnd
    split
    · refine hm _ _ (h1 _ ?_) ?_
      · rfl
      · pks
    · refine ND.ite (fun _ => ?_) (fun _ => ?_)
      · refine hm _ _ (hm _ _ (h1 _ ?_) ?_) ?_
        · rfl
        · pks
        · pks
      · refine hm _ _ (h1 _ ?_) ?_
        · rfl
        · pks

theorem ND.apply (c : Ctx) (e : Event) (hnd : ND c) : ND (c.apply e) := by
  unfold Ctx.apply
  dsimp only
  refine ND.ite (fun _ => ND.desired _ _ hnd) fun _ => ?_
  refine ND.ite (fun _ => hnd.of_pk (Ctx.pk_issueFacts _ _)) fun _ => ?_
  refine ND.ite (fun _ => hnd.of_pk (Ctx.pk_admitted _ _)) fun _ => ?_
  refine ND.ite (fun _ => hnd.of_pk (Ctx.pk_pauseSet _ _)) fun _ => ?_
  refine ND.ite (fun _ => hnd.of_pk (Ctx.pk_replacePod _ _)) fun _ => ?_
  refine ND.ite (fun _ => hnd.of_pk (Ctx.pk_drift _ _)) fun _ => ?_
  refine ND.ite (fun _ => hnd.of_pk (Ctx.pk_podSeen _ _)) fun _ => ?_
  refine ND.ite (fun _ => hnd.of_pk (Ctx.pk_need _ _ _)) fun _ => ?_
  refine ND.ite (fun _ => hnd.of_pk (Ctx.pk_need _ _ _)) fun _ => ?_
  refine ND.ite (fun _ => hnd.of_pk (Ctx.pk_retry _ _ hnd)) fun _ => ?_
  refine ND.ite (fun _ => hnd.of_pk (Ctx.pk_waitDeclared _ _)) fun _ => ?_
  refine ND.ite (fun _ => hnd.of_pk (Ctx.pk_waitEnded _ _)) fun _ => ?_
  refine ND.ite (fun _ => hnd.of_pk (Ctx.pk_workPoint _ _)) fun _ => ?_
  refine ND.ite (fun _ => hnd.of_pk (Ctx.pk_forget _ _)) fun _ => ?_
  refine ND.ite (fun _ => hnd.of_pk (Ctx.pk_stopAsked _ _ hnd)) fun _ => ?_
  refine ND.ite (fun _ => hnd.of_pk (Ctx.pk_ended _ _ hnd)) fun _ => ?_
  refine ND.ite (fun _ => hnd.of_pk (Ctx.pk_endedFold _ _ hnd)) fun _ => ?_
  refine ND.ite (fun _ => hnd.of_pk (Ctx.pk_inventory _ _ hnd)) fun _ => ?_
  refine ND.ite (fun _ => hnd.of_pk (Ctx.pk_stale _ _ hnd)) fun _ => ?_
  refine ND.ite (fun _ => hnd.of_pk (Ctx.pk_registered _ _ hnd)) fun _ => ?_
  refine ND.ite (fun _ => hnd.of_pk (Ctx.pk_registerRefused _ _ hnd)) fun _ => ?_
  refine ND.ite (fun _ => hnd.of_pk (Ctx.pk_ready _ _ hnd)) fun _ => ?_
  refine ND.ite (fun _ => hnd.of_pk (Ctx.pk_begin _ _)) fun _ => ?_
  refine ND.ite (fun _ => hnd.of_pk (Ctx.pk_result _ _ hnd)) fun _ => ?_
  refine ND.ite (fun _ => hnd.of_pk (Ctx.pk_replace _ _)) fun _ => ?_
  refine ND.ite (fun _ => hnd.of_pk (Ctx.pk_fail _ _ hnd)) fun _ => ?_
  refine ND.ite (fun _ => hnd.of_pk (Ctx.pk_progress _ _)) fun _ => ?_
  refine ND.ite (fun _ => hnd.of_pk (Ctx.pk_work _ _ _)) fun _ => ?_
  refine ND.ite (fun _ => hnd.of_pk (Ctx.pk_releaseKept _ _)) fun _ => ?_
  exact hnd

/-- The settle loop starts with distinct agent keys. -/
theorem nd_c0 (l : Limits) (s : State) (e : Event) (hnd : (s.agents.map (·.key)).Nodup) :
    ND (({ l, s := { s with now := max s.now e.at } } : Ctx).expire.apply e) :=
  have hnd0 : ND ({ l, s := { s with now := max s.now e.at } } : Ctx) := hnd
  ND.apply _ e (hnd0.of_pk (Ctx.pk_expire _ hnd0))

theorem keys_settle : ∀ (n : Nat) (c : Ctx), ND c →
    (Ctx.settle n c).s.agents.map (·.key) = c.s.agents.map (·.key)
  | 0, _, _ => rfl
  | n + 1, c, hnd => by
    unfold Ctx.settle
    dsimp only
    have h1 := keys_reconcile c hnd
    split
    · exact h1
    · rw [keys_settle n _ (by unfold ND; rw [h1]; exact hnd), h1]

/-- The context the settle loop starts in. -/
def startC (l : Limits) (s : State) (e : Event) : Ctx := ({ l, s := { s with now := max s.now e.at } } : Ctx).expire.apply e

/-- The context a step ends in: the settle loop's, after the facts and the alarm. -/
def stepC (l : Limits) (s : State) (e : Event) : Ctx :=
  (Ctx.settle (3 * (startC l s e).s.agents.length + 2 * (startC l s e).s.issues.length + 2) (startC l s e)).tellFacts.updateAlarm

theorem step_def (l : Limits) (s : State) (e : Event) : step l s e = ((stepC l s e).s, (stepC l s e).out) := rfl

theorem step_fst (l : Limits) (s : State) (e : Event) : (step l s e).1 = (stepC l s e).s := by rw [step_def]
theorem step_snd (l : Limits) (s : State) (e : Event) : (step l s e).2 = (stepC l s e).out := by rw [step_def]

theorem nd_stepC (l : Limits) (s : State) (e : Event) (hnd : (s.agents.map (·.key)).Nodup) : ND (stepC l s e) := by
  have hnd0 : ND (startC l s e) := nd_c0 l s e hnd
  unfold stepC ND
  rw [keys_of_agIss (congrArg (·.1) (Ctx.ahq_updateAlarm _)), keys_of_agIss (congrArg (·.1) (Ctx.ahq_tellFacts _)),
    keys_settle _ _ hnd0]
  exact hnd0

theorem nd_of_reach (l : Limits) : ∀ {s : State}, Reach step l s → (s.agents.map (·.key)).Nodup
  | _, .init => by simp
  | _, @Reach.step _ _ s e h => by
    rw [step_fst]
    exact nd_stepC l s e (nd_of_reach l h)

theorem hi_stepC (l : Limits) (s : State) (e : Event) (hnd : (s.agents.map (·.key)).Nodup) (hs : HI s) :
    HI (stepC l s e).s := by
  have hnd0 : ND (startC l s e) := nd_c0 l s e hnd
  unfold stepC
  exact HI.of_HR (hs : HI ({ l, s := { s with now := max s.now e.at } } : Ctx).s)
    (((HR.expire _).trans (HR.apply _ e)).trans
      (((HR.settle _ _ hnd0).trans_eq (Ctx.ahq_tellFacts _)).trans_eq (Ctx.ahq_updateAlarm _)))

theorem hi_of_reach (l : Limits) : ∀ {s : State}, Reach step l s → HI s
  | _, .init => by intro k hk; simp [hag] at hk
  | _, @Reach.step _ _ s e h => by
    rw [step_fst]
    exact hi_stepC l s e (nd_of_reach l h) (hi_of_reach l h)

end Sessions
