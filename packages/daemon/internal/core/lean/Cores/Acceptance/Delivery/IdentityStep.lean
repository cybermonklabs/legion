import Cores.Delivery.C5Triggers
import Cores.Delivery.SendProofs

/-!
# Acceptance: the identity step against the delivery entry's theorems

`idStep` changes nothing and emits nothing. From the empty state it reaches only the empty state,
so every statement whose hypothesis reads the reached state (`Free`, a held notice) holds for it
with nothing to show. It satisfies eight of the nine registered statements of `step-delivery`
(`SendNotHeld`, `OpensShaped`, `CloseAtOutcome`, `MootAtWithdrawing`, `CarriedOnlyAtShow`,
`WorkPointKeeps`, `ShowCarries`, `CarriedMatchesAttempt`); only `OpensAtTrigger` rejects it, by
its notice clause.
-/

namespace Delivery.Acceptance.Identity

open Delivery

def idStep : StepFn := fun _ s _ => (s, [])

theorem reach_id {l : Limits} {s : State} (h : Reach idStep l s) : s = default := by
  induction h with
  | init => rfl
  | step e _ ih => exact ih

theorem not_free_default (a : String) : ¬ Free (default : State) a := by
  rintro ⟨h, -⟩
  have hd : (default : State).sessOf a = default := rfl
  rw [hd] at h
  exact absurd h (by decide)

theorem default_notices : (default : State).notices = [] := rfl

theorem id_send_not_held : SendNotHeld idStep := by
  intro l s e a hr hf _
  rw [reach_id hr] at hf
  exact absurd hf (not_free_default a)

theorem id_opens_shaped : OpensShaped idStep := by
  intro l s e _
  exact ⟨fun x hx => by simp [idStep] at hx, by simp [idStep, opens, Consecutive]⟩

theorem id_close_at_outcome : CloseAtOutcome idStep := by
  intro l s e _ x hx
  simp [idStep] at hx

theorem id_moot_at_withdrawing : MootAtWithdrawing idStep := by
  intro l s e _ x hx
  simp [idStep] at hx

theorem id_carried_only_at_show : CarriedOnlyAtShow idStep := by
  intro l s e _ x hx
  simp [idStep] at hx

theorem id_work_point_keeps : WorkPointKeeps idStep := by
  intro l s e _ _
  exact ⟨fun x hx => by simp [idStep] at hx, fun o ho => ⟨o, ho, rfl, rfl, rfl⟩⟩

theorem id_show_carries : ShowCarries idStep := by
  intro l s e hr _ n hfind
  rw [reach_id hr, default_notices] at hfind
  simp at hfind

theorem id_carried_matches_attempt : CarriedMatchesAttempt idStep := by
  intro l s e x hx
  simp [idStep] at hx

/-- A notice that tells no obligation. -/
def noticeEv : Event :=
  { (default : Event) with kind := EventNoticeReady, noticeReady := ⟨"N1", "w", "", "", false⟩ }

/-- The one registered statement the identity step fails: a new `notice_ready` must open. -/
theorem id_not_opens_at_trigger : ¬ OpensAtTrigger idStep := by
  intro h
  have := (h (default : Limits) default noticeEv Reach.init).2.1 rfl rfl
    (fun n hn => by rw [default_notices] at hn; simp at hn)
  simp [idStep, opens] at this

#print axioms id_send_not_held
#print axioms id_opens_shaped
#print axioms id_close_at_outcome
#print axioms id_moot_at_withdrawing
#print axioms id_carried_only_at_show
#print axioms id_work_point_keeps
#print axioms id_show_carries
#print axioms id_carried_matches_attempt
#print axioms id_not_opens_at_trigger

end Delivery.Acceptance.Identity
