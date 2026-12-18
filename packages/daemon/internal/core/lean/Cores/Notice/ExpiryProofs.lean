import Cores.Notice.KeptProofs

/-!
# The exactly-one pair at each stage, and Envoy's take receipt

`exactly_one_on_expiry` and `exactly_one_at_controller`: under Envoy's contract for a target's copy,
a session of that target takes it, and the daemon hears of the take, only before the copy's end;
Envoy's dead letter of that copy and a refusal of it come no earlier than that end; and the end comes
no later than the publish's time plus the keep plus the lag. In a run whose runner time never goes
back, a take after the first move from the target therefore comes before the copy's end, so that
move came before it too: not at the dead letter, not at a refusal, and before the bound.
`controller_only_when_due` leaves one cause for it: after the move the target no longer took the
notice, the at-once move (R14 at the recipient, R42 at the controller).

`no_escalation_after_take`: Envoy's receipt that a session took a kept copy ends the notice in its
step, with no effect, and from then on the core holds no notice of that id until a producer raises it
afresh, so no step publishes it to the controller or writes it into the outage item.
-/

namespace Notice

theorem refusedAt_event {l : Limits} {evs : List Event} {m : Nat} {n : Id}
    (h : RefusedAt step l evs m n) : ∃ a w te, evs[m]? = some (.result n a (.refused w) te) := by
  unfold RefusedAt at h
  split at h
  · rename_i n' a w te x he hx
    have hxn := (find_some hx).2
    exact ⟨a, w, te, by rw [he, h.1, hxn]⟩
  · exact h.elim

theorem expiredAt_event {evs : List Event} {m : Nat} {n : Id} {t : Target}
    (h : ExpiredAt evs m n t) : ∃ te, evs[m]? = some (.expired n t te) := by
  unfold ExpiredAt at h
  split at h
  · rename_i n' t' te he
    obtain ⟨rfl, rfl⟩ := h
    exact ⟨te, he⟩
  · exact h.elim

theorem takeAt_event {l : Limits} {evs : List Event} {i j : Nat} {n : Id} {t : Target}
    (h : TakeAt step l evs i j n t) : ∃ e, evs[j]? = some e := by
  rcases h with ⟨a, tk, p, hj, -⟩ | ⟨tk, hj⟩
  · exact ⟨_, hj⟩
  · exact ⟨_, hj⟩

/-- Under Envoy's contract, a move from the target at an event no later than a take of its copy is
no dead letter of that copy and no refusal, and comes before the copy's end. -/
theorem before_end {l : Limits} {evs : List Event} {i : Nat} {n : Id} {t : Target} {tb d : Time}
    {m j : Nat} {em : Event} (hm : Monotone evs) (hkeeps : EnvoyKeeps step l evs i n t tb d)
    (him : i ≤ m) (hmm : evs[m]? = some em) (hmj : m < j) (htake : TakeAt step l evs i j n t) :
    em.time < d ∧ ¬ ExpiredAt evs m n t ∧ ¬ RefusedAt step l evs m n := by
  obtain ⟨htakes, hexp, hrefd, -⟩ := hkeeps
  obtain ⟨ej, hej⟩ := takeAt_event htake
  have htk : ej.time < d := htakes j ej (by omega) htake hej
  have hlt : em.time < d := Nat.lt_of_le_of_lt (hm m j em ej (Nat.le_of_lt hmj) hmm hej) htk
  refine ⟨hlt, fun hx => ?_, fun hrf => ?_⟩
  · obtain ⟨te, hte⟩ := expiredAt_event hx
    rw [hmm] at hte; cases hte
    exact absurd hlt (Nat.not_lt.mpr (hexp m te him hmm))
  · obtain ⟨a', w, te, hte⟩ := refusedAt_event hrf
    rw [hmm] at hte; cases hte
    exact absurd hlt (Nat.not_lt.mpr (hrefd m a' w te him hmm))

/-- `exactly_one_on_expiry`. -/
theorem exactlyOneOnExpiry : ExactlyOneOnExpiry step := by
  intro l evs i n r kd tm d k ek j hm hi hn hkeeps hik hk hmv hfirst hkj htake
  obtain ⟨hlt, notExpired, notRefused⟩ := before_end hm hkeeps hik hk hkj htake
  have beforeBound : ek.time < tm + l.bound (.role r) := by
    show ek.time < tm + (l.keep + l.lag)
    exact Nat.lt_of_lt_of_le hlt (by rw [← Nat.add_assoc]; exact envoy_end_role hm hi hn hkeeps)
  refine ⟨notExpired, beforeBound, ?_⟩
  rcases when_due_recipient l evs i n (.role r) kd tm k ek hm hi hn hik hk hmv hfirst with
      hw | hrf | hx | hb
  · exact hw
  · exact absurd hrf notRefused
  · exact absurd hx notExpired
  · exact absurd hb (Nat.not_le.mpr beforeBound)

/-- `exactly_one_at_controller`. -/
theorem exactlyOneAtController : ExactlyOneAtController step := by
  intro l evs i n r tm k a kf ek d m em j hm hi hn hik hesc hk hfirst hkeeps hkm hmm hout hfirst2
    hmj htake
  obtain ⟨hlt, notExpired, notRefused⟩ := before_end hm hkeeps hkm hmm hmj htake
  have beforeBound : em.time < ek.time + l.bound .controller := by
    show em.time < ek.time + (l.keep + l.lag)
    exact Nat.lt_of_lt_of_le hlt (by rw [← Nat.add_assoc]; exact envoy_end_ctl hm hesc hk hkeeps)
  refine ⟨notExpired, beforeBound, ?_⟩
  rcases when_due_controller l evs i n r tm k a kf ek m em hm hi hn hik hesc hk hfirst hkm hmm hout
      hfirst2 with hw | hrf | hx | hb
  · exact hw
  · exact absurd hrf notRefused
  · exact absurd hx notExpired
  · exact absurd hb (Nat.not_le.mpr beforeBound)

/-! ## `no_escalation_after_take` -/

/-- Envoy's receipt that a session took notice `n`'s kept copy: the event's own change ends `n` with
no effect. -/
theorem mid_taken (l : Limits) (s : State) (n : Id) (t : Target) (tk : Time) (hu : Unique s) :
    find n (mid l s (.taken n t tk)).1.notices = none ∧ (mid l s (.taken n t tk)).2 = [] := by
  cases hf : find n s.notices with
  | none =>
    have hm : mid l s (.taken n t tk) = (clocked s (.taken n t tk), []) := by
      simp [mid, Rules.apply, find_clocked, hf]
    rw [hm]
    exact ⟨hf, rfl⟩
  | some x =>
    have hm : mid l s (.taken n t tk) =
        ({ clocked s (.taken n t tk) with notices := update n none s.notices }, []) := by
      simp [mid, Rules.apply, find_clocked, hf]; exact ⟨rfl, rfl⟩
    rw [hm]
    exact ⟨find_update_of_unique hu hf (fun z hz => by cases hz), rfl⟩

/-- Clause 1: the step at the receipt holds no notice `n` and names `n` in no effect. -/
theorem step_taken (l : Limits) (s : State) (n : Id) (t : Target) (tk : Time) (hu : Unique s) :
    find n (step l s (.taken n t tk)).1.notices = none ∧
      ∀ g ∈ (step l s (.taken n t tk)).2, g.id ≠ n := by
  obtain ⟨hmf, hme⟩ := mid_taken l s n t tk hu
  refine ⟨find_sweep_none (keeps_settle_id l _) hmf, fun g hg hgn => ?_⟩
  rw [step_snd, List.mem_append, hme] at hg
  rcases hg with hg | hg
  · simp at hg
  · exact sweepEffects_named_none (fun w => (keeps_settle _ _ w).2) hmf hg hgn

/-- From the receipt on, until a producer raises the id afresh, the core holds no notice `n`. -/
theorem absent_after_take {l : Limits} {evs : List Event} {j : Nat} {n : Id} {t : Target}
    {tk : Time} (hj : evs[j]? = some (.taken n t tk)) :
    ∀ d, j + 1 + d ≤ evs.length → (∀ i', j < i' → i' < j + 1 + d → ¬ RaisedFresh step l evs i' n) →
      heldAt step l evs (j + 1 + d) n = none := by
  intro d
  induction d with
  | zero =>
    intro _ _
    rw [Nat.add_zero, heldAt_succ hj]
    exact (step_taken l _ n t tk (stateAt_unique l evs j)).1
  | succ d ih =>
    intro hjl hno
    have hjlt : j + 1 + d < evs.length := by omega
    obtain ⟨e, he⟩ : ∃ e, evs[j + 1 + d]? = some e := ⟨_, List.getElem?_eq_getElem hjlt⟩
    have hn := ih (by omega) (fun i' h1 h2 => hno i' h1 (by omega))
    have hnr : ∀ t' kd tm, e ≠ .raise n t' kd tm := by
      intro t' kd tm hr
      apply hno (j + 1 + d) (by omega) (by omega)
      unfold RaisedFresh; rw [he, hr]; exact ⟨rfl, hn⟩
    rw [show j + 1 + (d + 1) = (j + 1 + d) + 1 by omega, heldAt_succ he]
    exact (step_absent hn hnr).1

/-- `no_escalation_after_take`. -/
theorem noEscalationAfterTake : NoEscalationAfterTake step := by
  refine ⟨fun l s n t tk hu => step_taken l s n t tk hu, ?_⟩
  intro l evs j n t tk k hj hjk hno f hf
  -- every effect of event `k` names some other notice
  have hother : ∀ g ∈ effectsAt step l evs k, g.id ≠ n := by
    rcases Nat.lt_or_ge k evs.length with hkl | hkl
    · obtain ⟨e, he⟩ : ∃ e, evs[k]? = some e := ⟨_, List.getElem?_eq_getElem hkl⟩
      rw [effectsAt_of he]
      rcases Nat.lt_or_eq_of_le hjk with hlt | rfl
      · have hn := absent_after_take (l := l) hj (k - (j + 1)) (by omega)
          (fun i' h1 h2 => hno i' h1 (by omega))
        rw [show j + 1 + (k - (j + 1)) = k by omega] at hn
        have hnr : ∀ t' kd tm, e ≠ .raise n t' kd tm := by
          intro t' kd tm hr
          apply hno k hlt (Nat.le_refl _)
          unfold RaisedFresh; rw [he, hr]; exact ⟨rfl, hn⟩
        exact (step_absent hn hnr).2
      · rw [hj] at he; cases he
        exact (step_taken l _ n t tk (stateAt_unique l evs j)).2
    · simp [effectsAt, List.getElem?_eq_none hkl]
  have hfn := hother f hf
  refine ⟨?_, ?_⟩
  · cases f with
    | escalate m a =>
      simp only [Effect.escalates, beq_eq_false_iff_ne]
      exact hfn
    | _ => rfl
  · rintro rfl
    exact hfn rfl

end Notice
