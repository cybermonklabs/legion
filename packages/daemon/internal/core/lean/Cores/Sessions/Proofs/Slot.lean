import Cores.Sessions.Proofs.Grow
import Cores.Sessions.Proofs.Rank
import Cores.Sessions.Proofs.SlotInv

/-!
# `slot_holders_justified`
-/

namespace Sessions

theorem Ctx.apply_admitted (c : Ctx) (e : Event) (he : e.kind = EventAdmitted) :
    c.apply e = c.admitted e.admitted := by
  unfold Ctx.apply; simp [he]

theorem late_admission_returned : ∀ l s e, Reach step l s →
    e.kind = EventAdmitted → e.admitted.admission ≠ 0 → (s.issue? e.admitted.issue).any (·.status != Workflow) →
      ∃ x ∈ (step l s e).2, x.kind = EffectReturnSlot ∧ x.returnSlot = e.admitted := by
  intro l s e _ he _ hlate
  let ci : Ctx := { l, s := { s with now := max s.now e.at } }
  obtain ⟨is, hfind, hst⟩ : ∃ is, s.issue? e.admitted.issue = some is ∧ (is.status != Workflow) = true := by
    cases h : s.issue? e.admitted.issue with
    | none => rw [h] at hlate; simp at hlate
    | some is => rw [h] at hlate; exact ⟨is, rfl, by simpa using hlate⟩
  have hfind' : ci.expire.s.issue? e.admitted.issue = some is := by
    rw [State.issue?_congr (rf_issues (Ctx.rf_expire ci))]
    exact hfind
  have hstart : startC l s e = ci.expire.emit_ { kind := EffectReturnSlot, returnSlot := e.admitted } := by
    show ci.expire.apply e = _
    rw [Ctx.apply_admitted _ _ he]
    unfold Ctx.admitted
    rw [hfind']
    simp only [hst, ↓reduceIte]
  let y : Effect := { kind := EffectReturnSlot, returnSlot := e.admitted, id := ci.expire.s.lastEffect + 1 }
  have hy : y ∈ (startC l s e).out := by
    rw [hstart, Ctx.emit__out]
    exact List.mem_append_right _ (List.mem_singleton_self _)
  refine ⟨y, ?_, rfl, rfl⟩
  rw [step_snd]
  exact (OG.step l s e).mem y hy

theorem slot_holders_justified : SlotHoldersJustified step := fun l s e hr =>
  ⟨backlog_slots_justified l s e hr, late_admission_returned l s e hr, backlog_starts_nothing l s e hr⟩

end Sessions
