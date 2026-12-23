import Engine.Proofs.FairContinuation.All

namespace Engine.V7.Contracts.Proofs.R12b2

open Engine.V6 FairContinuation

theorem noOfferingWithoutArchitect {rules : Rules} (s : RuleRunner.State)
    (empty : ∀ key id, ¬ (world s).currentArchitect key id)
    (sender : RuleRunner.SenderState) (duty : NativeDuties.Duty) (attempt : SessionId) :
    ¬ DutyOffer rules ⟨s, sender⟩ duty attempt := by
  rintro ⟨⟨_, _, _, delivered, _⟩, _⟩
  cases delivered
  exact empty _ _ (by assumption)

private theorem opaqueFinishesOnlyDraining {v s t p epoch target}
    (step : OpaqueModeDrain.Step v s p (.finishSwitch epoch target) t) :
    ∃ old, s.phase = .draining old target := by
  cases step
  exact ⟨_, by assumption⟩

private theorem opaqueAbortsOnlyDraining {v s t p epoch}
    (step : OpaqueModeDrain.Step v s p (.abortSwitch epoch) t) :
    ∃ old target, s.phase = .draining old target := by
  cases step
  exact ⟨_, _, by assumption⟩

theorem noRejectionWithoutDecision (s : RuleRunner.State) (empty : ∀ id, (world s).agents.decisions id = none)
    (id : Nat) (d : AuthoredDecision) : ¬ (fleet s).work.mayRejectDecision id d := by
  intro reject
  have found : (world s).agents.decisions id = some d := reject.2.1
  rw [empty] at found
  cases found

theorem noScopedHandlerOutsideDrain {rules : Rules} (s : RuleRunner.State)
    (native : ∀ i old target, (s.native.drain.ledger s.fleet i).phase ≠ .draining old target)
    (attached : ∀ old target, s.mode.phase ≠ .draining old target)
    (noReject : ∀ id d, ¬ (fleet s).work.mayRejectDecision id d)
    {selects} (need : ScopedNeed selects) :
    ¬ ∃ e t, selects s e ∧ RuleRunner.Step rules s .dispatch e t ∧ RuleRunner.NativeUrgency.permits rules s e := by
  rintro ⟨e, t, selected, step, _⟩
  cases need with
  | nativeDisposition i ep addr effect =>
    obtain ⟨⟨old, target, draining⟩, _⟩ := selected
    exact native i old target draining
  | attachedDisposition i ep effect =>
    obtain ⟨_, ⟨old, target, draining⟩, _⟩ := selected
    exact attached old target draining
  | dutyDisposition i ep duty =>
    obtain ⟨_, _, allowed⟩ := selected
    obtain ⟨_, _, _, _, target, draining, _⟩ := allowed
    exact native i .a2 target draining
  | preTicketCancellation i attempt source =>
    obtain ⟨_, _, allowed⟩ := selected
    obtain ⟨_, old, target, draining⟩ := allowed.1
    exact native i old target draining
  | rejectDecision id d => exact noReject id d selected.1
  | conclusion i ep =>
    change (∃ target, e = .drain (.finishSwitch i ep target)) ∨ e = .drain (.abortSwitch i ep) ∨
      (s.modeIssue = some i ∧ ((∃ target, e = .mode (.finishSwitch ep target)) ∨ e = .mode (.abortSwitch ep)))
      at selected
    rcases selected with ⟨target, rfl⟩ | rfl | ⟨_, ⟨target, rfl⟩ | rfl⟩
    · cases step
      cases ‹NativeDrain.Step _ _ _ _ _ _›
      exact native i _ target (by assumption)
    · cases step
      cases ‹NativeDrain.Step _ _ _ _ _ _›
      exact native i _ _ (by assumption)
    · cases step
      obtain ⟨old, phase⟩ := opaqueFinishesOnlyDraining (by assumption)
      exact attached old target phase
    · cases step
      obtain ⟨old, target, phase⟩ := opaqueAbortsOnlyDraining (by assumption)
      exact attached old target phase

#print axioms noOfferingWithoutArchitect
#print axioms noScopedHandlerOutsideDrain
#print axioms noRejectionWithoutDecision


theorem noSenderWithoutRequests {rules : Rules} (s : RuleRunner.State)
    (unrecorded : ∀ req, ¬ RuleRunner.RequestRecorded s req)
    {part action} : ¬ SenderOffer rules ⟨s, {}⟩ part action := by
  rintro ⟨_, move, _⟩
  cases move <;> try exact unrecorded _ (by assumption)
  case arrive =>
    expose_names
    cases offered

theorem noSenderAfterSettlingNonWorkRequests {rules : Rules} (s : RuleRunner.State) (sender : RuleRunner.SenderState)
    (quiet : ∀ req, sender.offered req = none)
    (settled : ∀ req, (∀ id, req ≠ .work id) → RuleRunner.RequestRecorded s req → sender.reply req ≠ none)
    {part action} : ¬ SenderOffer rules ⟨s, sender⟩ part action := by
  rintro ⟨_, move, _⟩
  cases move <;> expose_names
  all_goals first
    | exact settled _ nonWork recorded fresh
    | (rw [quiet] at offered; cases offered)

theorem noSenderAfterSettlingRequests {rules : Rules} (s : RuleRunner.State) (sender : RuleRunner.SenderState)
    (quiet : ∀ req, sender.offered req = none)
    (settled : ∀ req, RuleRunner.RequestRecorded s req → sender.reply req ≠ none)
    {part action} : ¬ SenderOffer rules ⟨s, sender⟩ part action :=
  noSenderAfterSettlingNonWorkRequests s sender quiet (fun req _ => settled req)

#print axioms noSenderAfterSettlingNonWorkRequests
#print axioms noSenderAfterSettlingRequests

#print axioms noSenderWithoutRequests

/-- A helper for concrete settled tails. These are exclusions over the full
runner, not over the chosen tick policy; an enabled duty cannot be hidden by
leaving it out of the policy's labels. -/
structure SettledCuts (rules : Rules) (view : Nat → Cut) where
  tick : ∀ n, ComposedStep rules (view n).state (view n).sender .daemon (.fleet .tick) none
    (view (n + 1)).state (view (n + 1)).sender
  increases : ∀ n, (view n).state.fleet.now < (view (n + 1)).state.fleet.now
  noNative : ∀ n {part selects}, NativeNeed part selects → ¬ NativeOffer rules (view n) part selects
  noScoped : ∀ n {selects}, ScopedNeed selects → ¬ ∃ e t, selects (view n).state e ∧
    RuleRunner.Step rules (view n).state .dispatch e t ∧ RuleRunner.NativeUrgency.permits rules (view n).state e
  noSender : ∀ n {part action}, SenderNeed part action → ¬ SenderOffer rules (view n) part action
  noDuty : ∀ n duty attempt, ¬ DutyOffer rules (view n) duty attempt
  noRelease : ∀ n ep, (fleet (view n).state).release ≠ .active ep

private def clockSchedule : Schedule Nat Unit where
  legal n _ next := next = n + 1
  serves id n _ next := id = 0 ∧ next = n + 1
  next n := ⟨(), n + 1, rfl⟩

private theorem clockEnabled (n : Nat) : clockSchedule.Enabled n 0 := ⟨(), n + 1, rfl, rfl, rfl⟩

/-- Both projections use the same lawful clock schedule after their own
finite prefixes discharge every actual outstanding service. -/
def settledTickPolicy {rules : Rules} {view : Nat → Cut} (cuts : SettledCuts rules view) : Policy rules Nat Unit where
  view := view
  choice _ := ⟨.daemon, .fleet .tick, none, none⟩
  scheduler := clockSchedule
  sound n _ next legal := by
    change next = n + 1 at legal
    subst next
    exact cuts.tick n
  native needed := ⟨1, fun n offered => (cuts.noNative n needed offered).elim,
    fun _ _ _ served => (Nat.noConfusion served.1)⟩
  stateService needed := ⟨1, fun n offered => (cuts.noScoped n needed offered).elim,
    fun _ _ _ served => (Nat.noConfusion served.1)⟩
  sender needed := ⟨1, fun n offered => (cuts.noSender n needed offered).elim,
    fun _ _ _ served => (Nat.noConfusion served.1)⟩
  duty duty attempt := ⟨1, fun n offered => (cuts.noDuty n duty attempt offered).elim,
    fun _ _ _ served => (Nat.noConfusion served.1)⟩
  clock := ⟨0, fun states _ _ n => ⟨n, Nat.le_refl n, clockEnabled (states n)⟩, fun n _ t served => by
    change 0 = 0 ∧ t = n + 1 at served
    rw [served.2]
    exact cuts.increases n⟩
  clockFrame n _ t legal := by
    change t = n + 1 at legal
    subst t
    exact Nat.le_of_lt (cuts.increases n)
  release ep := ⟨1, fun n active _ => (cuts.noRelease n ep active).elim,
    fun _ _ _ served => (Nat.noConfusion served.1)⟩
  carryRelease ep n _ _ _ active _ _ := (cuts.noRelease n ep active).elim

/-- Splice one real fair matched stop-tail into both exact prefixes. Script
fitting remains local to the finite effects which precede the settled tails. -/
theorem joinSettledPair {left right : Rules} {cut : Nat} {lview rview : Nat → Cut}
    (leftPrefix : Prefix left cut) (rightPrefix : Prefix right cut)
    (leftTail : SettledCuts left lview) (rightTail : SettledCuts right rview)
    (leftFrame : (lview 0).state = leftPrefix.state cut ∧ (lview 0).sender = leftPrefix.sender cut)
    (rightFrame : (rview 0).state = rightPrefix.state cut ∧ (rview 0).sender = rightPrefix.sender cut)
    (leftCarry : leftPrefix.ReleaseCarry) (rightCarry : rightPrefix.ReleaseCarry) :
    ∃ (l : Runner left) (r : Runner right), Temporal l ∧ Temporal r ∧
      l.originalUntil = 0 ∧ r.originalUntil = 0 ∧
      (∀ n ≤ cut, l.state n = leftPrefix.state n ∧ r.state n = rightPrefix.state n ∧
        l.sender n = leftPrefix.sender n ∧ r.sender n = rightPrefix.sender n) ∧
      (∀ n < cut, l.event n = leftPrefix.event n ∧ r.event n = rightPrefix.event n ∧
        l.owner n = leftPrefix.owner n ∧ r.owner n = rightPrefix.owner n ∧
        l.senderEvent n = leftPrefix.senderEvent n ∧ r.senderEvent n = rightPrefix.senderEvent n) ∧
      (∀ n, l.event (cut + n) = .fleet .tick ∧ r.event (cut + n) = .fleet .tick ∧
        l.owner (cut + n) = .daemon ∧ r.owner (cut + n) = .daemon ∧
        l.senderEvent (cut + n) = none ∧ r.senderEvent (cut + n) = none) ∧
      (∀ n, l.state (cut + n) = (lview n).state ∧ r.state (cut + n) = (rview n).state) := by
  let pl := settledTickPolicy leftTail
  let pr := settledTickPolicy rightTail
  obtain ⟨l, r, states, actions, first, fl, fr, fairL, fairR⟩ := pl.pairedFairRun pr rfl 0
  have ls := (fl.2 0).1.trans ((congrArg (fun n => (lview n).state) first).trans leftFrame.1)
  have rs := (fr.2 0).1.trans ((congrArg (fun n => (rview n).state) first).trans rightFrame.1)
  have lg := (fl.2 0).2.1.trans ((congrArg (fun n => (lview n).sender) first).trans leftFrame.2)
  have rg := (fr.2 0).2.1.trans ((congrArg (fun n => (rview n).sender) first).trans rightFrame.2)
  have beforeL := leftPrefix.joinBefore l fl.1 ls lg
  have beforeR := rightPrefix.joinBefore r fr.1 rs rg
  refine ⟨leftPrefix.join l fl.1 ls lg, rightPrefix.join r fr.1 rs rg,
    leftPrefix.temporalJoin l fl.1 ls lg leftCarry fairL,
    rightPrefix.temporalJoin r fr.1 rs rg rightCarry fairR, rfl, rfl, ?_, ?_, ?_, ?_⟩
  · intro n early
    exact ⟨(beforeL.1 n early).1, (beforeR.1 n early).1, (beforeL.1 n early).2, (beforeR.1 n early).2⟩
  · intro n early
    obtain ⟨lo, le, ls⟩ := beforeL.2 n early
    obtain ⟨ro, re, rs⟩ := beforeR.2 n early
    exact ⟨le, re, lo, ro, ls, rs⟩
  · intro n
    simp only [Prefix.joinEventAtTail, Prefix.joinOwnerAtTail, Prefix.joinSenderEventAtTail]
    exact ⟨(fl.2 n).2.2.2.1, (fr.2 n).2.2.2.1, (fl.2 n).2.2.1, (fr.2 n).2.2.1,
      (fl.2 n).2.2.2.2.1, (fr.2 n).2.2.2.2.1⟩
  · have sample (n : Nat) : states n = n := by
      induction n with
      | zero => exact first
      | succ n previous =>
        have legal : states (n + 1) = states n + 1 := (fl.2 n).2.2.2.2.2
        rw [legal, previous]
    intro n
    simp only [Prefix.joinStateAtTail]
    exact ⟨(fl.2 n).1.trans (congrArg (fun i => (lview i).state) (sample n)),
      (fr.2 n).1.trans (congrArg (fun i => (rview i).state) (sample n))⟩

/-- Extend a configured finite prefix by one real edge, retaining both
pre-cut state histories. The appended edge supplies its own urgency proof. -/
def appendCut {rules : Rules} {cut : Nat} (base : Prefix rules cut)
    (owner : Part) (event : RuleRunner.Event) (senderLabel : Option RuleRunner.SenderAction) (next : Cut)
    (edge : ComposedStep rules (base.state cut) (base.sender cut) owner event senderLabel next.state next.sender) :
    Prefix rules (cut + 1) where
  state n := if n ≤ cut then base.state n else next.state
  sender n := if n ≤ cut then base.sender n else next.sender
  owner n := if n < cut then base.owner n else owner
  event n := if n < cut then base.event n else event
  senderEvent n := if n < cut then base.senderEvent n else senderLabel
  valid n inside := by
    by_cases early : n < cut
    · have current := Nat.le_of_lt early
      have following := Nat.succ_le_of_lt early
      simpa only [ite_eq_left current, ite_eq_left early, ite_eq_left following] using base.valid n early
    · have atCut : n = cut := by omega
      subst n
      simpa only [ite_eq_left (Nat.le_refl cut), ite_eq_right (Nat.lt_irrefl cut),
          ite_eq_right (by omega : ¬ cut + 1 ≤ cut)]
        using edge

def appendNative {rules : Rules} {cut : Nat} (base : Prefix rules cut)
    (owner : Part) (event : RuleRunner.Event) (next : RuleRunner.State)
    (move : RuleRunner.Step rules (base.state cut) owner event next)
    (selected : RuleRunner.NativeUrgency.permits rules (base.state cut) event) : Prefix rules (cut + 1) :=
  appendCut base owner event none ⟨next, base.sender cut⟩ ⟨move, rfl, selected⟩

theorem appendCutState {rules cut} (p : Prefix rules cut) {owner event label} {next : Cut}
    (edge : ComposedStep rules (p.state cut) (p.sender cut) owner event label next.state next.sender)
    {n : Nat} (early : n ≤ cut) :
    (appendCut p owner event label next edge).state n = p.state n :=
  ite_eq_left early

theorem appendCutSender {rules cut} (p : Prefix rules cut) {owner event label} {next : Cut}
    (edge : ComposedStep rules (p.state cut) (p.sender cut) owner event label next.state next.sender)
    {n : Nat} (early : n ≤ cut) :
    (appendCut p owner event label next edge).sender n = p.sender n :=
  ite_eq_left early

theorem appendNativeState {rules cut} (p : Prefix rules cut) {owner event next}
    (edge : RuleRunner.Step rules (p.state cut) owner event next)
    (allowed : RuleRunner.NativeUrgency.permits rules (p.state cut) event) {n : Nat} (early : n ≤ cut) :
    (appendNative p owner event next edge allowed).state n = p.state n :=
  ite_eq_left early

theorem appendNativeSender {rules cut} (p : Prefix rules cut) {owner event next}
    (edge : RuleRunner.Step rules (p.state cut) owner event next)
    (allowed : RuleRunner.NativeUrgency.permits rules (p.state cut) event) {n : Nat} (early : n ≤ cut) :
    (appendNative p owner event next edge allowed).sender n = p.sender n :=
  ite_eq_left early

#print axioms appendCutState
#print axioms appendCutSender
#print axioms appendNativeState
#print axioms appendNativeSender

#print axioms appendCut
#print axioms appendNative

#print axioms settledTickPolicy
#print axioms joinSettledPair

end Engine.V7.Contracts.Proofs.R12b2
