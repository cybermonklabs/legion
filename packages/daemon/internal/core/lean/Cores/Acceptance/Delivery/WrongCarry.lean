import Cores.Delivery.C5Triggers
import Cores.Delivery.SendProofs
import Cores.Delivery.Faults.C5Common

/-!
# Acceptance: no registered statement constrains the obligation a `notice_carried` ends

`delivery/doc.go`: `notice_carried` "names the obligation it ends by that Subject and its Episode.
The composed step applies a carriage to its obligation table." `CarriedOnlyAtShow`,
`CarriedMatchesAttempt` and `ShowCarries` read the carriage's `notice`, `agent` and `launch` only.

`stepWrongCarry` is the copy's step with every `notice_carried` naming the episode after the one it
should. Its next state is the copy's. It satisfies all nine registered statements of
`step-delivery` (`wrongCarry_*`). `wrongCarry_differs`: at the worker's show of notice `N1`, the copy
names `N1`'s obligation (its subject, episode 1); `stepWrongCarry` names episode 2, which the core
never opened for `N1`, so the composed table would end no obligation, or another one.
-/

namespace Delivery.Acceptance.WrongCarry

open Delivery Delivery.Witness Delivery.Faults.C5

def g (x : Effect) : Effect :=
  if x.kind = EffectNoticeCarried then
    { x with noticeCarried := { x.noticeCarried with episode := x.noticeCarried.episode + 1 } }
  else x

def wrongOf (r : State × List Effect) : State × List Effect := (r.1, r.2.map g)

def stepWrongCarry : StepFn := fun l s e => wrongOf (step l s e)

theorem wrongOf_fst (r : State × List Effect) : (wrongOf r).1 = r.1 := rfl
theorem wrongOf_snd (r : State × List Effect) : (wrongOf r).2 = r.2.map g := rfl

/-- The two projections, stated so that no proof below compares `stepWrongCarry` with `step` whole. -/
theorem wc_fst (l : Limits) (s : State) (e : Event) : (stepWrongCarry l s e).1 = (step l s e).1 :=
  wrongOf_fst (step l s e)

theorem wc_snd (l : Limits) (s : State) (e : Event) : (stepWrongCarry l s e).2 = (step l s e).2.map g :=
  wrongOf_snd (step l s e)

theorem reach_wc {l : Limits} {s : State} (h : Reach stepWrongCarry l s) : Reach step l s := by
  induction h with
  | init => exact Reach.init
  | step e _ ih => rw [wc_fst]; exact Reach.step e ih

theorem g_kind (x : Effect) : (g x).kind = x.kind := by unfold g; split <;> rfl

theorem g_of {x : Effect} (h : x.kind ≠ EffectNoticeCarried) : g x = x := by unfold g; simp [h]

theorem g_carried (x : Effect) :
    (g x).noticeCarried.notice = x.noticeCarried.notice ∧ (g x).noticeCarried.agent = x.noticeCarried.agent ∧
      (g x).noticeCarried.launch = x.noticeCarried.launch := by
  unfold g; split <;> exact ⟨rfl, rfl, rfl⟩

theorem open_ne_carried : EffectOpen ≠ EffectNoticeCarried := by decide
theorem close_ne_carried : EffectClose ≠ EffectNoticeCarried := by decide
theorem moot_ne_carried : EffectMoot ≠ EffectNoticeCarried := by decide

/-- An effect of the map, with the kind `k` that is not a carriage, is the copy's own. -/
theorem mem_map_g {xs : List Effect} {x : Effect} {k : String} (hx : x ∈ xs.map g) (hk : x.kind = k)
    (hne : k ≠ EffectNoticeCarried) : x ∈ xs := by
  obtain ⟨y, hy, rfl⟩ := List.mem_map.1 hx
  rw [g_kind] at hk
  rw [g_of (hk ▸ hne)]
  exact hy

theorem opens_map_g (xs : List Effect) : opens (xs.map g) = opens xs := by
  unfold opens
  rw [List.filter_map]
  have hp : ((fun x : Effect => x.kind == EffectOpen) ∘ g) = fun x => x.kind == EffectOpen :=
    funext fun x => by simp [g_kind]
  rw [hp]
  have hid : ∀ y ∈ xs.filter (fun x => x.kind == EffectOpen), g y = y := by
    intro y hy
    have hk : y.kind = EffectOpen := by simpa using (List.mem_filter.1 hy).2
    exact g_of (hk ▸ open_ne_carried)
  exact (List.map_congr_left hid).trans (List.map_id _)

theorem wrongCarry_send_not_held : SendNotHeld stepWrongCarry := by
  intro l s e a _ hf hr
  rw [wc_fst] at hf hr ⊢
  exact Classical.byContradiction fun hin => send_not_held_by_any_state l s e a ⟨hf, hr, hin⟩

theorem wrongCarry_opens_shaped : OpensShaped stepWrongCarry := by
  intro l s e hr
  rw [wc_snd, wc_fst, opens_map_g]
  have h := delivery_opens_shaped l s e (reach_wc hr)
  -- The step's result as a variable: no tactic below evaluates `step`.
  generalize step l s e = r at h ⊢
  obtain ⟨h1, h2⟩ := h
  exact ⟨fun x hx hk => h1 x (mem_map_g hx hk open_ne_carried) hk, h2⟩

theorem wrongCarry_close_at_outcome : CloseAtOutcome stepWrongCarry := by
  intro l s e hr x hx hk
  rw [wc_snd] at hx
  exact delivery_close_at_outcome l s e (reach_wc hr) x (mem_map_g hx hk close_ne_carried) hk

theorem wrongCarry_moot_at_withdrawing : MootAtWithdrawing stepWrongCarry := by
  intro l s e hr x hx hk
  rw [wc_snd] at hx
  exact delivery_moot_at_withdrawing l s e (reach_wc hr) x (mem_map_g hx hk moot_ne_carried) hk

theorem wrongCarry_carried_only_at_show : CarriedOnlyAtShow stepWrongCarry := by
  intro l s e hr x hx hk
  rw [wc_snd] at hx
  obtain ⟨y, hy, rfl⟩ := List.mem_map.1 hx
  rw [g_kind] at hk
  obtain ⟨h1, h2, h3, h4⟩ := delivery_carried_only_at_show l s e (reach_wc hr) y hy hk
  obtain ⟨g1, g2, g3⟩ := g_carried y
  exact ⟨h1, g1.trans h2, g2.trans h3, g3.trans h4⟩

theorem wrongCarry_work_point_keeps : WorkPointKeeps stepWrongCarry := by
  intro l s e hr hk
  rw [wc_snd, wc_fst]
  obtain ⟨h1, h2⟩ := delivery_work_point_keeps l s e (reach_wc hr) hk
  refine ⟨fun x hx => ?_, h2⟩
  obtain ⟨y, hy, rfl⟩ := List.mem_map.1 hx
  rw [g_kind]
  exact h1 y hy

theorem wrongCarry_opens_at_trigger : OpensAtTrigger stepWrongCarry := by
  intro l s e hr
  rw [wc_snd, opens_map_g]
  obtain ⟨h1, h2, h3⟩ := delivery_opens_at_trigger l s e (reach_wc hr)
  exact ⟨h1, h2, fun hk hc x hx hkx => h3 hk hc x (mem_map_g hx hkx open_ne_carried) hkx⟩

theorem wrongCarry_show_carries : ShowCarries stepWrongCarry := by
  intro l s e hr hk n hf hp ha hrr hl
  obtain ⟨x, hx, hxk, h1, h2, h3⟩ := delivery_show_carries l s e (reach_wc hr) hk n hf hp ha hrr hl
  rw [wc_snd]
  obtain ⟨g1, g2, g3⟩ := g_carried x
  exact ⟨g x, List.mem_map_of_mem hx, (g_kind x).trans hxk, g1.trans h1, g2.trans h2, g3.trans h3⟩

theorem wrongCarry_carried_matches_attempt : CarriedMatchesAttempt stepWrongCarry := by
  intro l s e x hx hk
  rw [wc_snd] at hx
  obtain ⟨y, hy, rfl⟩ := List.mem_map.1 hx
  rw [g_kind] at hk
  obtain ⟨h1, h2, h3, h4, h5⟩ := delivery_carried_matches_attempt l s e y hy hk
  obtain ⟨g1, g2, g3⟩ := g_carried y
  exact ⟨h1, h2, g1.trans h3, g2.trans h4, g3.trans h5⟩

/-! ## The show of a notice published to the worker -/

def noticeToWorker : Event :=
  { (default : Event) with
    kind := EventNoticeReady, «at» := 2000, noticeReady := ⟨"N1", worker, "LEG-7", "overdue", false⟩ }

def shown : Event :=
  { (default : Event) with kind := EventNoticeShown, «at» := 2500, noticeShown := ⟨worker, 1, "N1", 1⟩ }

def published : List Event := upPrefix ++ [noticeToWorker]

def carriedKeys (fx : List Effect) : List (String × Int64) :=
  (fx.filter (·.kind == EffectNoticeCarried)).map fun x => (x.noticeCarried.subject, x.noticeCarried.episode)

set_option maxRecDepth 100000 in
theorem wrongCarry_differs :
    (runOf step defaults default published).owed.map (fun o => (o.subject, o.episode)) =
      [(Core.deliveryNoticeSubject worker "N1", 1)] ∧
    carriedKeys (step defaults (runOf step defaults default published) shown).2 =
      [(Core.deliveryNoticeSubject worker "N1", 1)] ∧
    carriedKeys (stepWrongCarry defaults (runOf stepWrongCarry defaults default published) shown).2 =
      [(Core.deliveryNoticeSubject worker "N1", 2)] := by
  decide +kernel

#print axioms wrongCarry_send_not_held
#print axioms wrongCarry_opens_shaped
#print axioms wrongCarry_close_at_outcome
#print axioms wrongCarry_moot_at_withdrawing
#print axioms wrongCarry_carried_only_at_show
#print axioms wrongCarry_work_point_keeps
#print axioms wrongCarry_opens_at_trigger
#print axioms wrongCarry_show_carries
#print axioms wrongCarry_carried_matches_attempt
#print axioms wrongCarry_differs

end Delivery.Acceptance.WrongCarry
