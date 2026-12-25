import Engine.Proofs.R12b.Quiet

/-! # Pointwise service for a tail whose offers change

`R12b.Quiet` needs one fixed pulse for the whole tail. The productive holder
offers a different worker, request and obligation in every cycle, so this
file asks instead that each selected offer at a tail sample be taken at that
sample or later. A Dispatch commit request and a worker-failure source may be
taken under a different fresh identifier: every `Temporal` selector of those
two families quantifies the identifier away. -/

namespace Engine.V7.Proofs.R12_20.Productive

open Engine.V6 Contracts R12b
open RuleRunner (SenderAction SenderStep SenderState)

/-- Labels that every `Temporal` selector treats alike. -/
def SameService (e e' : RuleRunner.Event) : Prop :=
  e = e' ∨
    (∃ q q' d, e = .fleet (.base (.work (.enqueue q d))) ∧ e' = .fleet (.base (.work (.enqueue q' d)))) ∨
    (∃ a s o o', e = .duties (.session a s o) ∧ e' = .duties (.session a s o'))

/-- `DutyDeliveryEnabled` for a runner with a uniform policy. -/
def DeliveryOpen (rules : Rules) (s : RuleRunner.State) (duty : NativeDuties.Duty) (attempt : SessionId) :
    Prop :=
  (∃ next fleet finalization,
    NativeDuties.Step s.native.duties s.fleet s.native.finalization .daemon (.delivery duty attempt)
      next fleet finalization ∧ s.keepsMode fleet ∧
      (∀ key, next.reads (duty, attempt) = some key → ActiveDeliveryReader s key attempt)) ∧
    RuleRunner.NativeUrgency.permits rules s (.dutyInput duty attempt)

/-- Every selected offer at sample `k` is taken at `k` or later. -/
structure ServedAt (rules : Rules) (state : Nat → RuleRunner.State) (sender : Nat → SenderState)
    (owner : Nat → Part) (event : Nat → RuleRunner.Event) (k : Nat) : Prop where
  daemon : ∀ e t, RuleRunner.Step rules (state k) .daemon e t → daemonSelected e →
    ∃ m ≥ k, owner m = .daemon ∧ SameService e (event m)
  dispatch : ∀ e t, RuleRunner.Step rules (state k) .dispatch e t → dispatchSelected e →
    ∃ m ≥ k, owner m = .dispatch ∧ SameService e (event m)
  transport : ∀ p e next, SenderStep (state k) (sender k) p e next → ¬ senderSelected e
  duty : ∀ duty attempt, DeliveryOpen rules (state k) duty attempt →
    ∃ m ≥ k, owner m = .daemon ∧ event m = .dutyInput duty attempt ∧ DeliveryOpen rules (state m) duty attempt
  scopedOffers : ∀ e t, RuleRunner.Step rules (state k) .dispatch e t → ¬ scopedDispatchSelected (state k) e

section Lift

variable {rules : Rules} (r : Runner rules) (uniform : r.originalUntil = 0) {finish : Nat}
  (served : ∀ k ≥ finish, ServedAt rules r.state r.sender r.owner r.event k)

include uniform in
private theorem policyUniform (k : Nat) : r.policy k = rules := by
  simp [Runner.policy, uniform]

include uniform served in
private theorem servedDaemon {selects : RuleRunner.Event → Prop}
    (selectedBy : ∀ e, selects e → daemonSelected e)
    (closed : ∀ e e', selects e → SameService e e' → selects e') : Services r .daemon selects := by
  intro n enabled
  obtain ⟨k, later, e, t, selected, offered, _⟩ := enabled (max n finish) (Nat.le_max_left ..)
  rw [policyUniform r uniform] at offered
  obtain ⟨m, after, owned, same⟩ :=
    (served k (Nat.le_trans (Nat.le_max_right ..) later)).daemon e t offered (selectedBy e selected)
  exact ⟨m, Nat.le_trans (Nat.le_trans (Nat.le_max_left ..) later) after, owned, closed e _ selected same⟩

include uniform served in
private theorem servedDispatch {selects : RuleRunner.Event → Prop}
    (selectedBy : ∀ e, selects e → dispatchSelected e)
    (closed : ∀ e e', selects e → SameService e e' → selects e') : Services r .dispatch selects := by
  intro n enabled
  obtain ⟨k, later, e, t, selected, offered, _⟩ := enabled (max n finish) (Nat.le_max_left ..)
  rw [policyUniform r uniform] at offered
  obtain ⟨m, after, owned, same⟩ :=
    (served k (Nat.le_trans (Nat.le_max_right ..) later)).dispatch e t offered (selectedBy e selected)
  exact ⟨m, Nat.le_trans (Nat.le_trans (Nat.le_max_left ..) later) after, owned, closed e _ selected same⟩

include served in
private theorem servedSender (p : Part) (action : SenderAction) (selected : senderSelected action) :
    SenderService r p action := by
  intro n enabled
  obtain ⟨k, later, next, move, _⟩ := enabled (max n finish) (Nat.le_max_left ..)
  exact ((served k (Nat.le_trans (Nat.le_max_right ..) later)).transport p action next move selected).elim

include uniform served in
private theorem servedScoped {selects : RuleRunner.State → RuleRunner.Event → Prop}
    (selectedBy : ∀ s e, selects s e → scopedDispatchSelected s e) : ServicesAt r .dispatch selects := by
  intro n enabled
  obtain ⟨k, later, e, t, chosen, move, _⟩ := enabled (max n finish) (Nat.le_max_left ..)
  rw [policyUniform r uniform] at move
  exact ((served k (Nat.le_trans (Nat.le_max_right ..) later)).scopedOffers e t move
    (selectedBy _ _ chosen)).elim

include uniform served in
private theorem servedDuty (duty : NativeDuties.Duty) (attempt : SessionId) : DutyService r duty attempt := by
  have same (m : Nat) : DutyDeliveryEnabled r m duty attempt ↔ DeliveryOpen rules (r.state m) duty attempt := by
    simp only [DutyDeliveryEnabled, DeliveryOpen, policyUniform r uniform]
  intro n enabled
  obtain ⟨k, later, offered⟩ := enabled (max n finish) (Nat.le_max_left ..)
  obtain ⟨m, after, owned, label, open'⟩ :=
    (served k (Nat.le_trans (Nat.le_max_right ..) later)).duty duty attempt ((same k).mp offered)
  exact ⟨m, Nat.le_trans (Nat.le_trans (Nat.le_max_left ..) later) after, owned, label, (same m).mpr open'⟩

/-- A selector that never names a Dispatch commit request or a worker-failure
source is closed under `SameService`. -/
private theorem closedOfDisjoint {selects : RuleRunner.Event → Prop}
    (noRequest : ∀ q d, ¬ selects (.fleet (.base (.work (.enqueue q d)))))
    (noSource : ∀ a s o, ¬ selects (.duties (.session a s o))) :
    ∀ e e', selects e → SameService e e' → selects e' := by
  rintro e e' selected (rfl | ⟨q, _, d, rfl, rfl⟩ | ⟨a, s, o, _, rfl, rfl⟩)
  · exact selected
  · exact (noRequest q d selected).elim
  · exact (noSource a s o selected).elim

private theorem timedClosed {e₀ : TimedFleet.Event}
    (notRequest : ∀ q d, e₀ ≠ .base (.work (.enqueue q d))) :
    ∀ e e', timedEvent e = some e₀ → SameService e e' → timedEvent e' = some e₀ := by
  apply closedOfDisjoint
  · intro q d seen
    exact notRequest q d (Option.some.inj seen).symm
  · intro a s o seen
    cases seen

include uniform served in
theorem temporalFromServed (clock : ClockRuns r) (release : ReleaseOperatorService r)
    (unattached : (r.state 0).modeIssue = none) : Temporal r := by
  have notDaemonRequest (e₀ : TimedFleet.Event) (h : DaemonHandler e₀) :
      ∀ q d, e₀ ≠ .base (.work (.enqueue q d)) := by
    rintro q d rfl; exact h
  have notDispatchRequest (e₀ : TimedFleet.Event) (h : DispatchHandler e₀) :
      ∀ q d, e₀ ≠ .base (.work (.enqueue q d)) := by
    rintro q d rfl; exact h
  have eqClosed {target : RuleRunner.Event}
      (noRequest : ∀ q d, target ≠ .fleet (.base (.work (.enqueue q d))))
      (noSource : ∀ a s o, target ≠ .duties (.session a s o)) :
      ∀ e e', e = target → SameService e e' → e' = target :=
    closedOfDisjoint (fun q d h => noRequest q d h.symm) (fun a s o h => noSource a s o h.symm)
  refine ⟨?_, ?_, ?_, clock, release⟩
  · refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
    · intro selected ok
      exact servedDaemon r uniform served (fun _ hit => Or.inl ⟨selected, hit, ok⟩)
        (timedClosed (notDaemonRequest _ ok))
    · intro key
      refine servedDaemon r uniform served (fun _ ⟨id, hit⟩ => Or.inr (Or.inl ⟨key, id, hit⟩)) ?_
      apply closedOfDisjoint
      · rintro q d ⟨_, h⟩; cases h
      · rintro a s o ⟨_, h⟩; cases h
    · intro id
      exact servedDaemon r uniform served (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial)))
        (eqClosed (fun _ _ h => by cases h) (fun _ _ _ h => by cases h))
    · intro id
      exact servedDaemon r uniform served (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial)))
        (eqClosed (fun _ _ h => by cases h) (fun _ _ _ h => by cases h))
    · intro req
      exact servedSender r served _ (.retry req) trivial
    · intro id
      exact servedDaemon r uniform served (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial)))
        (eqClosed (fun _ _ h => by cases h) (fun _ _ _ h => by cases h))
    · intro id since
      exact servedDaemon r uniform served (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial)))
        (eqClosed (fun _ _ h => by cases h) (fun _ _ _ h => by cases h))
    · intro id
      exact servedDaemon r uniform served (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial)))
        (eqClosed (fun _ _ h => by cases h) (fun _ _ _ h => by cases h))
    · intro owed attempt
      exact servedDaemon r uniform served (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial)))
        (eqClosed (fun _ _ h => by cases h) (fun _ _ _ h => by cases h))
    · intro id attempt
      exact servedDuty r uniform served (.work id) attempt
    · intro id attempt
      exact servedDuty r uniform served (.refusal id) attempt
    · intro duty
      refine servedDaemon r uniform served (fun _ ⟨id, hit⟩ => Or.inr (Or.inr (Or.inl ⟨id, duty, hit⟩))) ?_
      rintro e e' ⟨id, seen⟩ (rfl | ⟨q, q', d, rfl, rfl⟩ | ⟨a, s, o, o', rfl, rfl⟩)
      · exact ⟨id, seen⟩
      · have same : TimedFleet.Event.base (.work (.enqueue q d)) = .base (.work (.enqueue id duty)) :=
          Option.some.inj seen
        cases same
        exact ⟨q', rfl⟩
      · cases seen
    · intro key attempt
      exact servedDuty r uniform served (.parent key) attempt
    · intro issue attempt
      exact servedDaemon r uniform served (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial)))
        (eqClosed (fun _ _ h => by cases h) (fun _ _ _ h => by cases h))
    · intro attempt
      exact servedDaemon r uniform served (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial)))
        (eqClosed (fun _ _ h => by cases h) (fun _ _ _ h => by cases h))
    · intro attempt
      exact servedDaemon r uniform served (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial)))
        (eqClosed (fun _ _ h => by cases h) (fun _ _ _ h => by cases h))
    · intro attempt
      exact servedDaemon r uniform served (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial)))
        (eqClosed (fun _ _ h => by cases h) (fun _ _ _ h => by cases h))
    · intro attempt owed
      exact servedDaemon r uniform served (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial)))
        (eqClosed (fun _ _ h => by cases h) (fun _ _ _ h => by cases h))
  · refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
    · intro selected ok
      exact servedDispatch r uniform served (fun _ hit => Or.inl ⟨selected, hit, ok⟩)
        (timedClosed (notDispatchRequest _ ok))
    · intro id
      exact servedDispatch r uniform served (fun _ hit => Or.inr (Or.inl ⟨id, hit⟩))
        (timedClosed (fun _ _ h => by cases h))
    · intro attempt sequence
      refine servedDispatch r uniform served (fun _ ⟨_, hit⟩ => hit.symm ▸ Or.inr (Or.inr trivial)) ?_
      rintro e e' ⟨o, seen⟩ (rfl | ⟨q, q', d, rfl, rfl⟩ | ⟨a, s, o₁, o₂, rfl, rfl⟩)
      · exact ⟨o, seen⟩
      · cases seen
      · cases seen
        exact ⟨o₂, rfl⟩
    · intro attempt since
      refine servedDispatch r uniform served (fun _ ⟨_, hit⟩ => hit.symm ▸ Or.inr (Or.inr trivial)) ?_
      apply closedOfDisjoint
      · rintro q d ⟨_, h⟩; cases h
      · rintro a s o ⟨_, h⟩; cases h
    · intro key outcome
      refine servedDispatch r uniform served (fun _ ⟨_, hit⟩ => hit.symm ▸ Or.inr (Or.inr trivial)) ?_
      apply closedOfDisjoint
      · rintro q d ⟨_, h⟩; cases h
      · rintro a s o ⟨_, h⟩; cases h
    · intro key outcome
      exact servedDispatch r uniform served (fun _ hit => hit.symm ▸ Or.inr (Or.inr trivial))
        (eqClosed (fun _ _ h => by cases h) (fun _ _ _ h => by cases h))
    · intro issue
      exact servedDispatch r uniform served (fun _ hit => hit.symm ▸ Or.inr (Or.inr trivial))
        (eqClosed (fun _ _ h => by cases h) (fun _ _ _ h => by cases h))
    · intro _ attached
      rw [unattached] at attached
      cases attached
    · intro key
      refine servedDispatch r uniform served (fun _ ⟨_, hit⟩ => hit.symm ▸ Or.inr (Or.inr trivial)) ?_
      apply closedOfDisjoint
      · rintro q d ⟨_, h⟩; cases h
      · rintro a s o ⟨_, h⟩; cases h
    · intro issue attempt
      exact servedDispatch r uniform served (fun _ hit => hit.symm ▸ Or.inr (Or.inr trivial))
        (eqClosed (fun _ _ h => by cases h) (fun _ _ _ h => by cases h))
    · intro issue epoch
      refine servedDispatch r uniform served ?_ ?_
      · intro e choice
        rcases choice with ⟨_, rfl⟩ | rfl | ⟨attached, _⟩
        · exact Or.inr (Or.inr trivial)
        · exact Or.inr (Or.inr trivial)
        · rw [unattached] at attached
          cases attached
      · apply closedOfDisjoint
        · rintro q d (⟨_, h⟩ | h | ⟨_, ⟨_, h⟩ | h⟩) <;> cases h
        · rintro a s o (⟨_, h⟩ | h | ⟨_, ⟨_, h⟩ | h⟩) <;> cases h
    · refine ⟨?_, ?_, ?_, ?_⟩
      · intro issue epoch address source
        exact servedScoped r uniform served (fun _ _ h => Or.inl ⟨issue, epoch, address, source, h⟩)
      · intro issue epoch source
        exact servedScoped r uniform served (fun _ _ h => Or.inr (Or.inl ⟨issue, epoch, source, h⟩))
      · intro issue epoch duty
        exact servedScoped r uniform served (fun _ _ h => Or.inr (Or.inr (Or.inl ⟨issue, epoch, duty, h⟩)))
      · intro issue attempt source
        exact servedScoped r uniform served
          (fun _ _ h => Or.inr (Or.inr (Or.inr (Or.inr ⟨issue, attempt, source, h⟩))))
    · intro obligation decision
      exact servedScoped r uniform served
        (fun _ _ h => Or.inr (Or.inr (Or.inr (Or.inl ⟨obligation, decision, h⟩))))
  · refine ⟨?_, ?_, ?_, ?_⟩
    · intro id
      exact servedDaemon r uniform served (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial)))
        (eqClosed (fun _ _ h => by cases h) (fun _ _ _ h => by cases h))
    · intro id
      exact servedDispatch r uniform served (fun _ hit => hit.symm ▸ Or.inr (Or.inr trivial))
        (eqClosed (fun _ _ h => by cases h) (fun _ _ _ h => by cases h))
    · refine servedDaemon r uniform served (fun _ ⟨_, hit⟩ => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial))) ?_
      apply closedOfDisjoint
      · rintro q d ⟨_, h⟩; cases h
      · rintro a s o ⟨_, h⟩; cases h
    · intro req
      exact ⟨servedSender r served _ (.offer req) trivial,
        servedSender r served _ (.arrive req) trivial,
        servedSender r served _ (.receive req) trivial⟩

end Lift

#print axioms SameService
#print axioms ServedAt
#print axioms temporalFromServed

end Engine.V7.Proofs.R12_20.Productive
