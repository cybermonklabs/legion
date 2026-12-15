import Cores.Acceptance.Delivery.TriggerNarrow

/-!
# Acceptance: the deliver bound rule is stated only at a covered `task_ready`

The plan's rule (t-lean-delivery) and `delivery/doc.go`: a deliver obligation opens under
DeliverBound while the agent's session is up, else under StartBound. `OpensShaped` allows either
bound at every deliver Open; `OpensAtTrigger` fixes the bound only at a `task_ready` of an agent
holding no task (`TriggerNarrow.Covered`).

`stepWrongBound` is the copy's step with the bound of every deliver Open swapped (Deliver for Start,
Start for Deliver) at every event other than a `task_ready` or a `notice_ready`. It satisfies both
registered statements that read the bound (`wrong_opens_shaped`, `wrong_opens_at_trigger`).
`wrong_differs_at_facts`: an agent told of after its task was ready and while its session is up gets
its deliver obligation under StartBound from `stepWrongBound`, under DeliverBound from the copy.
-/

namespace Delivery.Acceptance.WrongBound

open Delivery Delivery.Witness Delivery.Faults.C5 Delivery.Acceptance.TriggerNarrow

def swap (b : Core.Bound) : Core.Bound := if b = Core.DeliverBound then Core.StartBound else Core.DeliverBound

def flip (x : Effect) : Effect :=
  if x.kind = EffectOpen ∧ x.«open».kind = KindDeliver then
    { x with «open» := { x.«open» with workLimit := swap x.«open».workLimit } }
  else x

def trig (e : Event) : Bool := e.kind == EventTaskReady || e.kind == EventNoticeReady

def wrongOf (e : Event) (r : State × List Effect) : State × List Effect :=
  if trig e then r else (r.1, r.2.map flip)

def stepWrongBound : StepFn := fun l s e => wrongOf e (step l s e)

theorem wrongOf_fst (e : Event) (r : State × List Effect) : (wrongOf e r).1 = r.1 := by
  unfold wrongOf; split <;> rfl

theorem wrongOf_trig {e : Event} (h : trig e = true) (r : State × List Effect) : wrongOf e r = r := by
  unfold wrongOf; simp [h]

theorem wrongOf_snd {e : Event} (h : trig e = false) (r : State × List Effect) :
    (wrongOf e r).2 = r.2.map flip := by
  unfold wrongOf; simp [h]

theorem wrong_fst (l : Limits) (s : State) (e : Event) : (stepWrongBound l s e).1 = (step l s e).1 :=
  wrongOf_fst e (step l s e)

theorem reach_wrong {l : Limits} {s : State} (h : Reach stepWrongBound l s) : Reach step l s := by
  induction h with
  | init => exact Reach.init
  | step e _ ih => rw [wrong_fst]; exact Reach.step e ih

theorem flip_kind (x : Effect) : (flip x).kind = x.kind := by unfold flip; split <;> rfl

theorem flip_episode (x : Effect) : (flip x).«open».episode = x.«open».episode := by
  unfold flip; split <;> rfl

theorem opens_map_flip (xs : List Effect) : opens (xs.map flip) = (opens xs).map flip := by
  unfold opens
  rw [List.filter_map]
  have hp : ((fun x : Effect => x.kind == EffectOpen) ∘ flip) = fun x => x.kind == EffectOpen :=
    funext fun x => by simp [flip_kind]
  rw [hp]

theorem wrong_opens_shaped : OpensShaped stepWrongBound := by
  intro l s e hr
  have hr' := reach_wrong hr
  cases ht : trig e
  · rw [show (stepWrongBound l s e).2 = (step l s e).2.map flip from wrongOf_snd ht (step l s e), wrong_fst]
    have h := delivery_opens_shaped l s e hr'
    -- The step's result as a variable: no tactic below evaluates `step`.
    generalize step l s e = r at h ⊢
    obtain ⟨h1, h2⟩ := h
    refine ⟨fun x hx hk => ?_, ?_⟩
    · obtain ⟨y, hy, rfl⟩ := List.mem_map.1 hx
      have hyk : y.kind = EffectOpen := by rw [← flip_kind]; exact hk
      have hs := h1 y hy hyk
      unfold flip
      split
      · rename_i hd
        refine ⟨hs.1, Or.inl ⟨hd.2, ?_⟩⟩
        unfold swap; split
        · exact Or.inr rfl
        · exact Or.inl rfl
      · exact hs
    · rw [opens_map_flip, List.map_map]
      have hf : (fun x : Effect => x.«open».episode) ∘ flip = fun x => x.«open».episode :=
        funext flip_episode
      rw [hf]
      exact h2
  · rw [show stepWrongBound l s e = step l s e from wrongOf_trig ht (step l s e)]
    exact delivery_opens_shaped l s e hr'

theorem wrong_opens_at_trigger : OpensAtTrigger stepWrongBound :=
  trig_of_agree _ fun l s e h => by
    have ht : trig e = true := by
      rcases h with h | h
      · simp [trig, h.1]
      · simp [trig, h]
    exact wrongOf_trig ht (step l s e)

/-- A task ready before the sessions core told of its agent, whose session is up. -/
def lateFacts : List Event := [taskReadyOf 1000 "T1" worker, upOf 1000 worker]

def factsEv : Event := factsOf 1500 worker readyFacts

set_option maxRecDepth 100000 in
theorem wrong_differs_at_facts :
    ((runOf step defaults default lateFacts).sessOf worker).up = true ∧
    ((step defaults (runOf step defaults default lateFacts) factsEv).2.filter (·.kind == EffectOpen)).map
      (·.«open».workLimit) = [Core.DeliverBound] ∧
    ((runOf stepWrongBound defaults default lateFacts).sessOf worker).up = true ∧
    ((stepWrongBound defaults (runOf stepWrongBound defaults default lateFacts) factsEv).2.filter
      (·.kind == EffectOpen)).map (·.«open».workLimit) = [Core.StartBound] := by
  decide +kernel

#print axioms wrong_opens_shaped
#print axioms wrong_opens_at_trigger
#print axioms wrong_differs_at_facts

end Delivery.Acceptance.WrongBound
