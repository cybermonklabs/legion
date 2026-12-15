import Cores.Delivery.C5Triggers
import Cores.Delivery.SendProofs
import Cores.Delivery.Faults.C5Common

/-!
# Acceptance: a delivery step that never ends an obligation satisfies every registered theorem

`stepNoEnd` is the copy's step with every `close` and `moot` effect removed. It never tells the
composed step that a task was delivered (R7's work outcome, C5's `Close` "emitted by the step that
applies the work outcome") or withdrawn (C5's `Moot` "emitted by the step that applies a withdrawing
event"), so the composed table would keep each deliver obligation of a started or withdrawn task
open until its work point, and tell its owner of delivered work.

Its next state is the copy's, so it reaches exactly the copy's states, and each of the nine
registered statements of `step-delivery` holds for it (`noEnd_*` below). `Close` and `Moot` appear
in the statements only as permissions ("only at"); no statement requires either.

`noEnd_differs_*` show that the step differs from the copy on reachable sequences: the copy closes
`T1`'s deliver obligation at its turn's start, and moots it at its withdrawal; `stepNoEnd` emits
neither.
-/

namespace Delivery.Acceptance.NoEnd

open Delivery Delivery.Witness Delivery.Faults.C5

def keep (x : Effect) : Bool := x.kind != EffectClose && x.kind != EffectMoot

/-- A step's result with its `close` and `moot` effects removed. -/
def noEndOf : State × List Effect → State × List Effect
  | (s, fx) => (s, fx.filter keep)

def stepNoEnd : StepFn := fun l s e => noEndOf (step l s e)

theorem noEndOf_fst (r : State × List Effect) : (noEndOf r).1 = r.1 := by cases r; rfl

theorem noEndOf_snd (r : State × List Effect) : (noEndOf r).2 = r.2.filter keep := by cases r; rfl

/-- The two projections, stated so that no proof below compares `stepNoEnd` with `step` whole. -/
theorem noEnd_fst (l : Limits) (s : State) (e : Event) : (stepNoEnd l s e).1 = (step l s e).1 :=
  noEndOf_fst (step l s e)

theorem noEnd_snd (l : Limits) (s : State) (e : Event) :
    (stepNoEnd l s e).2 = (step l s e).2.filter keep :=
  noEndOf_snd (step l s e)

theorem reach_noEnd {l : Limits} {s : State} (h : Reach stepNoEnd l s) : Reach step l s := by
  induction h with
  | init => exact Reach.init
  | step e _ ih => rw [noEnd_fst]; exact Reach.step e ih

theorem opens_keep (xs : List Effect) : opens (xs.filter keep) = opens xs := by
  induction xs with
  | nil => rfl
  | cons x xs ih =>
    by_cases ho : x.kind = EffectOpen
    · have hk : keep x = true := by
        simp [keep, ho, EffectOpen, EffectClose, EffectMoot]
      simp [opens, hk, ho] at ih ⊢
      exact ih
    · by_cases hk : keep x = true
      · simp [opens, hk, ho] at ih ⊢
        exact ih
      · simp [opens, hk, ho] at ih ⊢
        exact ih

theorem noEnd_send_not_held : SendNotHeld stepNoEnd := by
  intro l s e a _ hf hr
  rw [noEnd_fst] at hf hr ⊢
  exact Classical.byContradiction fun hin => send_not_held_by_any_state l s e a ⟨hf, hr, hin⟩

theorem noEnd_opens_shaped : OpensShaped stepNoEnd := by
  intro l s e hr
  have h := delivery_opens_shaped l s e (reach_noEnd hr)
  rw [noEnd_snd, noEnd_fst, opens_keep]
  -- `Consecutive` reduces by its list argument, so its terms are stated over a variable for the
  -- step's result: no tactic below evaluates `step`.
  generalize step l s e = r at h ⊢
  exact ⟨fun x hx hk => h.1 x (List.mem_filter.1 hx).1 hk, h.2⟩

theorem noEnd_close_at_outcome : CloseAtOutcome stepNoEnd := by
  intro l s e _ x hx hk
  rw [noEnd_snd] at hx
  have := (List.mem_filter.1 hx).2
  simp [keep, hk] at this

theorem noEnd_moot_at_withdrawing : MootAtWithdrawing stepNoEnd := by
  intro l s e _ x hx hk
  rw [noEnd_snd] at hx
  have := (List.mem_filter.1 hx).2
  simp [keep, hk] at this

theorem noEnd_carried_only_at_show : CarriedOnlyAtShow stepNoEnd := by
  intro l s e hr x hx hk
  rw [noEnd_snd] at hx
  exact delivery_carried_only_at_show l s e (reach_noEnd hr) x (List.mem_filter.1 hx).1 hk

theorem noEnd_work_point_keeps : WorkPointKeeps stepNoEnd := by
  intro l s e hr hk
  have h := delivery_work_point_keeps l s e (reach_noEnd hr) hk
  rw [noEnd_snd, noEnd_fst]
  refine ⟨fun x hx => ?_, h.2⟩
  have := (List.mem_filter.1 hx).2
  simp only [keep, Bool.and_eq_true, bne_iff_ne, ne_eq] at this
  exact this

theorem noEnd_opens_at_trigger : OpensAtTrigger stepNoEnd := by
  intro l s e hr
  obtain ⟨h1, h2, h3⟩ := delivery_opens_at_trigger l s e (reach_noEnd hr)
  rw [noEnd_snd, opens_keep]
  exact ⟨h1, h2, fun hk a x hx => h3 hk a x (List.mem_filter.1 hx).1⟩

theorem noEnd_show_carries : ShowCarries stepNoEnd := by
  intro l s e hr hk n hf hp ha hrr hl
  obtain ⟨x, hx, hxk, hc⟩ := delivery_show_carries l s e (reach_noEnd hr) hk n hf hp ha hrr hl
  rw [noEnd_snd]
  refine ⟨x, List.mem_filter.2 ⟨hx, ?_⟩, hxk, hc⟩
  simp [keep, hxk, EffectNoticeCarried, EffectClose, EffectMoot]

theorem noEnd_carried_matches_attempt : CarriedMatchesAttempt stepNoEnd := by
  intro l s e x hx hk
  rw [noEnd_snd] at hx
  exact delivery_carried_matches_attempt l s e x (List.mem_filter.1 hx).1 hk

/-! ## The step differs from the copy on reachable sequences -/

def renderedT1 : Event :=
  { (default : Event) with kind := EventRendered, «at» := 2100, rendered := ⟨4, false, "d"⟩ }

def answerT1 : Event :=
  { (default : Event) with kind := EventPromptAnswer, «at» := 2200, promptAnswer := ⟨6, default, AnswerAccepted⟩ }

def startT1 : Event := turnStartedOf 2300 worker 1

/-- `T1` rendered and its prompt accepted: the next event is its turn's start. -/
def promptedT1 : List Event := oneTask ++ [renderedT1, answerT1]

def ends (x : Effect) : Bool := x.kind == EffectClose || x.kind == EffectMoot

set_option maxRecDepth 100000 in
/-- At `T1`'s turn start the copy closes `T1`'s deliver obligation as started; `stepNoEnd`, on the
same sequence, ends nothing. -/
theorem noEnd_differs_at_start :
    ((step defaults (runOf step defaults default promptedT1) startT1).2.filter (·.kind == EffectClose)).map
      (·.close) = [⟨KindDeliver, deliverSubject worker "T1", 1, "started"⟩] ∧
    (stepNoEnd defaults (runOf stepNoEnd defaults default promptedT1) startT1).2.any ends = false := by
  decide +kernel

set_option maxRecDepth 100000 in
/-- At `T1`'s withdrawal the copy moots its deliver obligation; `stepNoEnd` ends nothing. -/
theorem noEnd_differs_at_withdrawal :
    (step defaults (runOf step defaults default oneTask) withdrawT1).2.any (·.kind == EffectMoot) = true ∧
    (stepNoEnd defaults (runOf stepNoEnd defaults default oneTask) withdrawT1).2.any ends = false := by
  decide +kernel

#print axioms noEnd_send_not_held
#print axioms noEnd_opens_shaped
#print axioms noEnd_close_at_outcome
#print axioms noEnd_moot_at_withdrawing
#print axioms noEnd_carried_only_at_show
#print axioms noEnd_work_point_keeps
#print axioms noEnd_opens_at_trigger
#print axioms noEnd_show_carries
#print axioms noEnd_carried_matches_attempt
#print axioms noEnd_differs_at_start
#print axioms noEnd_differs_at_withdrawal

end Delivery.Acceptance.NoEnd
