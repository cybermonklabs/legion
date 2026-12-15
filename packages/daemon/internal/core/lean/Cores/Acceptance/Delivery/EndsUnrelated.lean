import Cores.Delivery.C5Triggers
import Cores.Delivery.SendProofs
import Cores.Delivery.Faults.C5Common

/-!
# Acceptance: "Close only at a work outcome, Moot only at a withdrawing event" reads only the event's kind

`CloseAt` accepts a deliver Close "started" at any `turn_started`, `prompt_answer` or
`prompt_result`, of any obligation the core held; `MootAt` accepts a deliver Moot by
`task_withdrawn` at any `task_withdrawn`, of any obligation the core held. Neither ties the
obligation to the agent or the task the event names. R7: an obligation closes at one of *its* work
outcomes, and is mooted when *the event that created it* is undone.

`stepEndAll` is the copy's step that, at every `turn_started`, also closes every deliver obligation
the state held as started, and at every `task_withdrawn` also moots every one. Its next state is the
copy's. It satisfies all nine registered statements of `step-delivery` (`endAll_*`).
`endAll_differs_*`: with `T1` and `T2` both owed to the worker, `T1`'s turn start closes `T2`'s
obligation too, and `T1`'s withdrawal moots `T2`'s too; the copy ends only `T1`'s.
-/

namespace Delivery.Acceptance.EndsUnrelated

open Delivery Delivery.Witness Delivery.Faults.C5

def closeAll (o : Owed) : Effect := closeEffect ⟨o.kind, o.subject, o.episode, "started"⟩

def mootAll (o : Owed) : Effect := mootEffect ⟨o.kind, o.subject, o.episode, Core.TaskWithdrawn⟩

/-- What `stepEndAll` adds to the copy's effects. -/
def extra (s : State) (e : Event) : List Effect :=
  if e.kind = EventTurnStarted then (s.owed.filter (·.kind == KindDeliver)).map closeAll
  else if e.kind = EventTaskWithdrawn then (s.owed.filter (·.kind == KindDeliver)).map mootAll
  else []

def endAllOf (s : State) (e : Event) (r : State × List Effect) : State × List Effect := (r.1, r.2 ++ extra s e)

def stepEndAll : StepFn := fun l s e => endAllOf s e (step l s e)

theorem endAllOf_fst (s : State) (e : Event) (r : State × List Effect) : (endAllOf s e r).1 = r.1 := rfl

theorem endAllOf_snd (s : State) (e : Event) (r : State × List Effect) :
    (endAllOf s e r).2 = r.2 ++ extra s e := rfl

/-- The two projections, stated so that no proof below compares `stepEndAll` with `step` whole. -/
theorem endAll_fst (l : Limits) (s : State) (e : Event) : (stepEndAll l s e).1 = (step l s e).1 :=
  endAllOf_fst s e (step l s e)

theorem endAll_snd (l : Limits) (s : State) (e : Event) :
    (stepEndAll l s e).2 = (step l s e).2 ++ extra s e :=
  endAllOf_snd s e (step l s e)

theorem reach_endAll {l : Limits} {s : State} (h : Reach stepEndAll l s) : Reach step l s := by
  induction h with
  | init => exact Reach.init
  | step e _ ih => rw [endAll_fst]; exact Reach.step e ih

def Held (s : State) (k sub : String) (ep : Int64) : Prop :=
  ∃ o ∈ s.owed, o.kind = k ∧ o.subject = sub ∧ o.episode = ep

theorem mem_extra {s : State} {e : Event} {x : Effect} (hx : x ∈ extra s e) :
    (x.kind = EffectClose ∧ e.kind = EventTurnStarted ∧ x.close.kind = KindDeliver ∧
      x.close.outcome = "started" ∧ Held s x.close.kind x.close.subject x.close.episode) ∨
    (x.kind = EffectMoot ∧ e.kind = EventTaskWithdrawn ∧ x.moot.kind = KindDeliver ∧
      x.moot.by_ = Core.TaskWithdrawn ∧ Held s x.moot.kind x.moot.subject x.moot.episode) := by
  unfold extra at hx
  split at hx
  · rename_i h1
    obtain ⟨o, ho, rfl⟩ := List.mem_map.1 hx
    obtain ⟨ho, hk⟩ := List.mem_filter.1 ho
    exact Or.inl ⟨rfl, h1, (by simpa using hk : o.kind = KindDeliver), rfl, o, ho, rfl, rfl, rfl⟩
  · split at hx
    · rename_i _ h2
      obtain ⟨o, ho, rfl⟩ := List.mem_map.1 hx
      obtain ⟨ho, hk⟩ := List.mem_filter.1 ho
      exact Or.inr ⟨rfl, h2, (by simpa using hk : o.kind = KindDeliver), rfl, o, ho, rfl, rfl, rfl⟩
    · simp at hx

theorem extra_kind {s : State} {e : Event} {x : Effect} (hx : x ∈ extra s e) :
    x.kind = EffectClose ∨ x.kind = EffectMoot := by
  rcases mem_extra hx with h | h
  · exact Or.inl h.1
  · exact Or.inr h.1

theorem extra_not {s : State} {e : Event} {x : Effect} (hx : x ∈ extra s e) (k : String)
    (hc : k ≠ EffectClose) (hm : k ≠ EffectMoot) : x.kind ≠ k := by
  intro h'
  rcases extra_kind hx with h | h
  · exact hc (h'.symm.trans h)
  · exact hm (h'.symm.trans h)

theorem opens_extra (xs : List Effect) (s : State) (e : Event) : opens (xs ++ extra s e) = opens xs := by
  rw [opens_append]
  have : opens (extra s e) = [] := by
    unfold opens
    rw [List.filter_eq_nil_iff]
    intro x hx hk
    exact extra_not hx EffectOpen (by decide) (by decide) (by simpa using hk)
  rw [this, List.append_nil]

theorem endAll_send_not_held : SendNotHeld stepEndAll := by
  intro l s e a _ hf hr
  rw [endAll_fst] at hf hr ⊢
  exact Classical.byContradiction fun hin => send_not_held_by_any_state l s e a ⟨hf, hr, hin⟩

theorem endAll_opens_shaped : OpensShaped stepEndAll := by
  intro l s e hr
  rw [endAll_snd, endAll_fst, opens_extra]
  have h := delivery_opens_shaped l s e (reach_endAll hr)
  -- The step's result as a variable: no tactic below evaluates `step`.
  generalize step l s e = r at h ⊢
  obtain ⟨h1, h2⟩ := h
  refine ⟨fun x hx hk => ?_, h2⟩
  rcases List.mem_append.1 hx with hx | hx
  · exact h1 x hx hk
  · exact absurd hk (extra_not hx EffectOpen (by decide) (by decide))

theorem endAll_close_at_outcome : CloseAtOutcome stepEndAll := by
  intro l s e hr x hx hk
  rw [endAll_snd] at hx
  rcases List.mem_append.1 hx with hx | hx
  · exact delivery_close_at_outcome l s e (reach_endAll hr) x hx hk
  · rcases mem_extra hx with ⟨-, he, hck, hout, hheld⟩ | ⟨hm, -⟩
    · exact ⟨Or.inl ⟨hck, hout, Or.inl he⟩, hheld⟩
    · rw [hm] at hk; exact absurd hk (by decide)

theorem endAll_moot_at_withdrawing : MootAtWithdrawing stepEndAll := by
  intro l s e hr x hx hk
  rw [endAll_snd] at hx
  rcases List.mem_append.1 hx with hx | hx
  · exact delivery_moot_at_withdrawing l s e (reach_endAll hr) x hx hk
  · rcases mem_extra hx with ⟨hc, -⟩ | ⟨-, he, hmk, hby, hheld⟩
    · rw [hc] at hk; exact absurd hk (by decide)
    · exact ⟨Or.inl ⟨hmk, he, hby⟩, hheld⟩

theorem endAll_carried_only_at_show : CarriedOnlyAtShow stepEndAll := by
  intro l s e hr x hx hk
  rw [endAll_snd] at hx
  rcases List.mem_append.1 hx with hx | hx
  · exact delivery_carried_only_at_show l s e (reach_endAll hr) x hx hk
  · exact absurd hk (extra_not hx EffectNoticeCarried (by decide) (by decide))

theorem extra_workPoint {s : State} {e : Event} (hk : e.kind = EventWorkPoint) : extra s e = [] := by
  unfold extra
  rw [ite_eq_right_of_eq_false _ _ (eq_false (by rw [hk]; decide)),
    ite_eq_right_of_eq_false _ _ (eq_false (by rw [hk]; decide))]

theorem endAll_work_point_keeps : WorkPointKeeps stepEndAll := by
  intro l s e hr hk
  rw [endAll_snd, endAll_fst, extra_workPoint hk, List.append_nil]
  exact delivery_work_point_keeps l s e (reach_endAll hr) hk

theorem endAll_opens_at_trigger : OpensAtTrigger stepEndAll := by
  intro l s e hr
  rw [endAll_snd, opens_extra]
  obtain ⟨h1, h2, h3⟩ := delivery_opens_at_trigger l s e (reach_endAll hr)
  refine ⟨h1, h2, fun hk hc x hx hkx => ?_⟩
  rcases List.mem_append.1 hx with hx | hx
  · exact h3 hk hc x hx hkx
  · exact absurd hkx (extra_not hx EffectOpen (by decide) (by decide))

theorem endAll_show_carries : ShowCarries stepEndAll := by
  intro l s e hr hk n hf hp ha hrr hl
  obtain ⟨x, hx, hxk, hc⟩ := delivery_show_carries l s e (reach_endAll hr) hk n hf hp ha hrr hl
  rw [endAll_snd]
  exact ⟨x, List.mem_append_left _ hx, hxk, hc⟩

theorem endAll_carried_matches_attempt : CarriedMatchesAttempt stepEndAll := by
  intro l s e x hx hk
  rw [endAll_snd] at hx
  rcases List.mem_append.1 hx with hx | hx
  · exact delivery_carried_matches_attempt l s e x hx hk
  · exact absurd hk (extra_not hx EffectNoticeCarried (by decide) (by decide))

/-! ## Two tasks owed to one worker: the other task's obligation ends too -/

def readyT2 : Event := taskReadyOf 2050 "T2" worker

def twoTasks : List Event := oneTask ++ [readyT2]

def renderedT1 : Event :=
  { (default : Event) with kind := EventRendered, «at» := 2100, rendered := ⟨4, false, "d"⟩ }

def answerT1 : Event :=
  { (default : Event) with kind := EventPromptAnswer, «at» := 2200, promptAnswer := ⟨8, default, AnswerAccepted⟩ }

def promptedT1 : List Event := twoTasks ++ [renderedT1, answerT1]

def startT1 : Event := turnStartedOf 2300 worker 1

def closed (fx : List Effect) : List String := (fx.filter (·.kind == EffectClose)).map (·.close.subject)

def mooted (fx : List Effect) : List String := (fx.filter (·.kind == EffectMoot)).map (·.moot.subject)

set_option maxRecDepth 100000 in
theorem endAll_differs_at_start :
    closed (step defaults (runOf step defaults default promptedT1) startT1).2 = [deliverSubject worker "T1"] ∧
    (closed (stepEndAll defaults (runOf stepEndAll defaults default promptedT1) startT1).2).contains
      (deliverSubject worker "T2") = true := by
  decide +kernel

set_option maxRecDepth 100000 in
theorem endAll_differs_at_withdrawal :
    mooted (step defaults (runOf step defaults default twoTasks) withdrawT1).2 = [deliverSubject worker "T1"] ∧
    (mooted (stepEndAll defaults (runOf stepEndAll defaults default twoTasks) withdrawT1).2).contains
      (deliverSubject worker "T2") = true := by
  decide +kernel

#print axioms endAll_send_not_held
#print axioms endAll_opens_shaped
#print axioms endAll_close_at_outcome
#print axioms endAll_moot_at_withdrawing
#print axioms endAll_carried_only_at_show
#print axioms endAll_work_point_keeps
#print axioms endAll_opens_at_trigger
#print axioms endAll_show_carries
#print axioms endAll_carried_matches_attempt
#print axioms endAll_differs_at_start
#print axioms endAll_differs_at_withdrawal

end Delivery.Acceptance.EndsUnrelated
