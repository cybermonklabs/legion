import Cores.Sessions.Proofs.Keys
import Cores.Sessions.Proofs.LineOrder
import Cores.Sessions.Proofs.NoIdlePodStop

/-!
# Sessions started in a step: of wanted agents, never of an issue in backlog
-/

namespace Sessions

theorem sv_start (l : Limits) (s : State) (e : Event) : SV (startC l s e) := by
  intro x hx hk
  have : x ∈ sq (startC l s e) := List.mem_filter.2 ⟨hx, by simp [isStart, hk]⟩
  unfold startC at this
  rw [Ctx.sq_apply, Ctx.sq_expire] at this
  simp [sq] at this

theorem sv_step (l : Limits) (s : State) (e : Event) (hr : Reach step l s) : SV (stepC l s e) := by
  have hnd0 : ND (startC l s e) := nd_c0 l s e (nd_of_reach l hr)
  unfold stepC
  exact (SV.settle _ hnd0 (sv_start l s e)).2.of_SR (SR.updateAlarm (SR.tellFacts (SR.refl _)))
    ((Ctx.sq_updateAlarm _).trans (Ctx.sq_tellFacts _))

theorem relaunch_started_wanted (l : Limits) (s : State) (e : Event) (hr : Reach step l s) :
    ∀ x ∈ (step l s e).2, x.kind = EffectStartSession → (step l s e).1.startedWanted x.startSession.agent := by
  intro x hx hk
  rw [step_snd] at hx
  obtain ⟨a, ha, hka, -, hwa⟩ := sv_step l s e hr x hx hk
  rw [step_fst]
  exact ⟨a, ha, hka, hwa⟩

theorem wanted_not_backlog (s : State) (a : Agent) (h : s.wanted a = true) (hi : a.issue ≠ "") :
    (s.issueOf a).status ≠ Backlog := by
  unfold State.wanted at h
  obtain ⟨w, -, hw⟩ := List.any_eq_true.1 h
  revert hw
  unfold State.eligible State.recipient State.blocked
  repeat' split
  all_goals simp_all

theorem State.issueOf_of_mem {s : State} {a : Agent} {i : Issue} (hnd : (s.issues.map (·.key)).Nodup)
    (hi : i ∈ s.issues) (hk : i.key = a.issue) (hne : a.issue ≠ "") : s.issueOf a = i := by
  unfold State.issueOf
  rw [← hk, State.issue?_of_mem hnd hi]
  have : i.key ≠ "" := hk ▸ hne
  simp [this]

theorem backlog_starts_nothing : ∀ l s e, Reach step l s →
    ∀ x ∈ (step l s e).2, x.kind = EffectStartSession → x.startSession.issue ≠ "" →
      ∀ i ∈ (step l s e).1.issues, i.key = x.startSession.issue → i.status ≠ Backlog := by
  intro l s e hr x hx hk hne i hi hik
  have hinv : Inv (step l s e).1 := inv_of_reach l (Reach.step e hr)
  rw [step_snd] at hx
  rw [step_fst] at hi hinv
  obtain ⟨a, ha, -, hia, hwa⟩ := sv_step l s e hr x hx hk
  rw [← State.issueOf_of_mem hinv.1 hi (hik.trans hia.symm) (hia ▸ hne)]
  exact wanted_not_backlog _ a hwa (hia ▸ hne)

end Sessions
