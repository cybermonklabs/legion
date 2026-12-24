import Engine.Proofs.R9ADelivery.FinalOrigin

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

private def Extends {α : Type} (a b : Table ParentDutyKey α) : Prop :=
  ∀ key value, a key = some value → b key = some value

private def ParentFinalsExtend (s t : Engine.V7.State) : Prop :=
  Extends s.decisions t.decisions ∧ Extends s.cancelledChoices t.cancelledChoices

private theorem noFinalChanges {s t : Engine.V7.State}
    (decisions : t.decisions = s.decisions) (cancelled : t.cancelledChoices = s.cancelledChoices) :
    ParentFinalsExtend s t := by
  unfold ParentFinalsExtend
  rw [decisions, cancelled]
  exact ⟨fun _ _ found => found, fun _ _ found => found⟩

private theorem freshExtends {α : Type} {a : Table ParentDutyKey α} {key : ParentDutyKey} {value : α}
    (fresh : a key = none) : Extends a (put a key (some value)) := by
  intro other row found
  by_cases same : other = key
  · subst other
    rw [fresh] at found
    cases found
  · simpa only [put, same, ite_false] using found

private theorem engineParentFinalsExtend {s t : Engine.V7.State} {p e} (step : Engine.V7.Step s p e t) :
    ParentFinalsExtend s t := by
  cases step <;> try exact noFinalChanges rfl rfl
  case commitParentChoice => exact ⟨freshExtends (by assumption), fun _ _ found => found⟩
  case cancelParentChoice => exact ⟨fun _ _ found => found, freshExtends (by assumption)⟩
  case stopForChild => exact ⟨freshExtends (by assumption), fun _ _ found => found⟩

private theorem fleetParentFinalsExtend {s t : Fleet.State} {p e} (step : Fleet.Step s p e t) :
    ParentFinalsExtend s.engine t.engine := by
  cases step <;> try exact noFinalChanges rfl rfl
  case engine => exact engineParentFinalsExtend (by assumption)
  case work => cases ‹WorkStep _ _ _ _› <;> first | exact noFinalChanges rfl rfl | contradiction
  case terminal => cases ‹TerminalStep _ _ _ _› <;> first | exact noFinalChanges rfl rfl | contradiction

private theorem timedParentFinalsExtend {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t) :
    ParentFinalsExtend s.fleet.engine t.fleet.engine := fleetParentFinalsExtend (TimedFleet.projectsFleet step)

private theorem parentFinalsObserved {s t : TimedFleet.State} {e} (step : AdmissionControls.DispatchObservation s e t) :
    ParentFinalsExtend s.fleet.engine t.fleet.engine := by
  cases step <;> exact noFinalChanges rfl rfl

private theorem parentFinalsFinalization {allow} {s t : NativeFinalization.State} {a b p e}
    (step : NativeFinalization.StepWith allow s a p e t b) : ParentFinalsExtend a.fleet.engine b.fleet.engine := by
  cases step <;> try exact noFinalChanges rfl rfl
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> exact noFinalChanges rfl rfl
  case record => unfold NativeFinalization.recordFleet; split <;> exact noFinalChanges rfl rfl

private theorem parentFinalsNativeDuties {s t : NativeDuties.State} {a b za zb p e}
    (step : NativeDuties.Step s a za p e t b zb) : ParentFinalsExtend a.fleet.engine b.fleet.engine := by
  cases step <;> try exact noFinalChanges rfl rfl
  case delivery => cases ‹NativeDuties.Duty› <;> exact noFinalChanges rfl rfl
  case finalized =>
    expose_names
    have keeps := parentFinalsFinalization recorded
    exact keeps

private theorem parentFinalsNativeStep {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p e t) :
    ParentFinalsExtend s.fleet.fleet.engine t.fleet.fleet.engine := by
  cases step <;> try exact noFinalChanges rfl rfl
  case fleet => exact timedParentFinalsExtend (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact timedParentFinalsExtend (by assumption)
      | exact parentFinalsObserved (by assumption)
      | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with actual | ⟨_, observed⟩
    · exact timedParentFinalsExtend actual
    · exact parentFinalsObserved observed
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
      | exact noFinalChanges rfl rfl | exact timedParentFinalsExtend (by assumption) | contradiction
  case workerClock => cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> exact noFinalChanges rfl rfl
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _› <;> exact noFinalChanges rfl rfl
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try
      first | exact noFinalChanges rfl rfl | exact timedParentFinalsExtend (by assumption) | contradiction
    case cancelWorkerReservation => cases ‹Option Nat› <;> exact noFinalChanges rfl rfl
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;>
      first | exact noFinalChanges rfl rfl | exact parentFinalsNativeDuties (by assumption)
  case duties => exact parentFinalsNativeDuties (by assumption)
  case finalization => exact parentFinalsFinalization (by assumption)
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨_, same⟩
    · exact parentFinalsFinalization actual
    · rw [same]; exact noFinalChanges rfl rfl
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedParentFinalsExtend (Audit.originalStep publish)
    · exact noFinalChanges rfl rfl
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault

private theorem parentFinalsAt (r : Runner Original) (n : Nat) :
    ParentFinalsExtend (fleet (r.state n)).engine (fleet (r.state (n + 1))).engine := by
  cases sender : r.senderEvent n with
  | none =>
    have valid := r.valid n
    rw [sender] at valid
    exact parentFinalsNativeStep (by simpa only [Runner.policy, ite_self] using valid.1)
  | some action =>
    rw [((r.senderMoveAt n action).mp sender).2.1]
    exact noFinalChanges rfl rfl

/-- Reopened eligibility does not clear a durable parent decision or
cancellation. Such a row excludes a later opening of the same duty. -/
theorem parentOpenExcludesEarlierFinals (r : Runner Original) {first last : Nat} {id : ParentDutyKey}
    (ordered : first ≤ last) (openLater : DutyOpen (r.state last) id.parent (.parent id)) :
    (fleet (r.state first)).engine.decisions id = none ∧ (fleet (r.state first)).engine.cancelledChoices id = none := by
  have keeps (delta : Nat) : ParentFinalsExtend (fleet (r.state first)).engine (fleet (r.state (first + delta))).engine := by
    induction delta with
    | zero => exact noFinalChanges rfl rfl
    | succ delta ih =>
      have next := parentFinalsAt r (first + delta)
      exact ⟨fun key row saved => next.1 key row (ih.1 key row saved),
        fun key row saved => next.2 key row (ih.2 key row saved)⟩
  obtain ⟨delta, atLast⟩ := Nat.exists_eq_add_of_le ordered
  have persistent : ParentFinalsExtend (fleet (r.state first)).engine (fleet (r.state last)).engine :=
    atLast.symm ▸ keeps delta
  refine ⟨?_, ?_⟩
  · cases prior : (fleet (r.state first)).engine.decisions id with
    | none => rfl
    | some value => cases (persistent.1 id value prior).symm.trans openLater.2.2.2.1
  · cases prior : (fleet (r.state first)).engine.cancelledChoices id with
    | none => rfl
    | some value => cases (persistent.2 id value prior).symm.trans openLater.2.2.2.2

#print axioms parentOpenExcludesEarlierFinals

private theorem noParentCancellationForCurrentRun {rules : Rules} (r : Runner rules) (k : Nat)
    {key : EscalationKey} {parent : ParentDutyKey} (unreplaced : ¬ IssueReplaced r k key)
    (noCancel : (fleet (r.state k)).engine.cancelledChoices parent = none) {saved : NativeDutyDrain.Debt}
    (belongs : saved.key = key)
    (invalid : (∃ row, (world (r.state k)).dispatch.issues saved.key.issue = some row ∧
        (saved.key ≠ row.key saved.key.issue ∨ row.closed = some saved.key ∨
          ∃ stop, row.stopped = some stop ∧ stop.stopped = saved.key)) ∨
      (fleet (r.state k)).engine.cancelledChoices parent ≠ none) : False := by
  rcases invalid with ⟨row, found, different | closed | stopped⟩ | cancelled
  · rw [belongs] at found different
    exact unreplaced ⟨row, found, Or.inr (Or.inr different)⟩
  · rw [belongs] at found closed
    exact unreplaced ⟨row, found, Or.inl closed⟩
  · rw [belongs] at found stopped
    exact unreplaced ⟨row, found, Or.inr (Or.inl stopped)⟩
  · exact cancelled noCancel

/-- A fenced parent duty may be temporarily ineligible before it reopens.
That does not permit early typed finalization: the exact recorded parent
decision or cancellation, unlike eligibility, could not later disappear. -/
theorem parentOpenLaterExcludesEarlyFinal (r : Runner Original) (boot : Boots r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    {fence last observation old : Nat} {parent : ParentDutyKey} {snapshot : NativeDutyDrain.Debt}
    {target : OpaqueModeDrain.Mode}
    (fenced : IssueFenceAt r parent.parent.issue old fence .a2 target) (later : fence < last)
    (draining : ∀ k, fence < k → k ≤ last → IssueDrainPhase (r.state k) parent.parent.issue .a2 target)
    (same : ∀ k, fence < k → k ≤ last →
      (r.state k).native.dutyDrain.snapshots (parent.parent.issue, old, .parent parent) = some snapshot)
    (sameKey : snapshot.key = parent.parent)
    (noReplace : ∀ k, fence < k → k < last → ¬ IssueReplaced r k parent.parent)
    (beforeObservation : last ≤ observation)
    (openAtObservation : DutyOpen (r.state observation) parent.parent (.parent parent)) :
    (r.state last).native.dutyDrain.dispositions (parent.parent.issue, old, .parent parent) = none := by
  cases saved : (r.state last).native.dutyDrain.dispositions (parent.parent.issue, old, .parent parent) with
  | none => rfl
  | some record =>
    exfalso
    obtain ⟨k, after, before, _, noncarry, allowed, final⟩ :=
      exactA2DrainFinalHasFirstWriter r boot configured fenced later draining (.parent parent) record saved
    obtain ⟨undecided, uncancelled⟩ := parentOpenExcludesEarlierFinals r
      (Nat.le_trans (Nat.le_of_lt before) beforeObservation) openAtObservation
    have captured : (r.state k).native.dutyDrain.cut (timed (r.state k)) parent.parent.issue .a2 old
        (.parent parent) = some snapshot :=
      (NativeDutyDrain.State.frozenCut (R9BSilent.bootedTypedCutIsFrozen r boot k parent.parent.issue old)).trans
        (same k after (Nat.le_of_lt before))
    rcases allowed.2.2.2.2 with ⟨_, _, ⟨_, direct⟩ | ⟨prior, proposed, carry, _, resolved⟩⟩
    · cases direct with
      | carry => exact noncarry rfl
      | handled _ _ handled => exact handled undecided
      | cancelled capturedDebt stored invalid =>
        have exact := Option.some.inj (stored.symm.trans captured)
        subst capturedDebt
        exact noParentCancellationForCurrentRun r k (noReplace k after before) uncancelled sameKey invalid
    · have actual : DutyFenceAt r parent.parent.issue old fence := ⟨fenced.1, fenced.2.1, target, fenced.2.2⟩
      obtain ⟨m, sinceFence, beforeFinal, _, label, _, _, _⟩ := carryProposalBelongsToFence r boot configured actual proposed
      have step := r.nativeStepAt m _ label (by intro _ h; cases h)
      obtain ⟨initial, atM, _, keyEq, _⟩ := selectedProposalUsesFrozenSource step carry
        (R9BSilent.bootedTypedCutIsFrozen r boot m parent.parent.issue old)
      have sameSnapshot := Option.some.inj (atM.symm.trans (same m sinceFence (by omega)))
      subst initial
      have proposalKey := keyEq.symm.trans sameKey
      obtain ⟨debt, shape⟩ := prior
      change shape = .carry at carry
      subst shape
      simp only [NativeDutyDrain.State.resolve, final.1, Option.orElse, proposed, Option.bind] at resolved
      split at resolved
      · rename_i handled
        exact handled undecided
      · split at resolved
        · rename_i cancelled
          exact noParentCancellationForCurrentRun r k (noReplace k after before) uncancelled proposalKey cancelled
        · cases eligible : (NativeDutyDrain.eligible (timed (r.state k)) parent.parent.issue (.parent parent)) with
          | none => simp [eligible] at resolved
          | some newest =>
            simp only [eligible, Option.filter_some] at resolved
            split at resolved
            · have sameRecord := Option.some.inj resolved
              exact noncarry (congrArg NativeDutyDrain.Disposition.conclusion sameRecord).symm
            · cases resolved

theorem parentOpenAtConclusionExcludesEarlyFinal (r : Runner Original) (boot : Boots r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    {fence last old : Nat} {parent : ParentDutyKey} {snapshot : NativeDutyDrain.Debt} {target : OpaqueModeDrain.Mode}
    (fenced : IssueFenceAt r parent.parent.issue old fence .a2 target) (later : fence < last)
    (draining : ∀ k, fence < k → k ≤ last → IssueDrainPhase (r.state k) parent.parent.issue .a2 target)
    (same : ∀ k, fence < k → k ≤ last →
      (r.state k).native.dutyDrain.snapshots (parent.parent.issue, old, .parent parent) = some snapshot)
    (sameKey : snapshot.key = parent.parent)
    (noReplace : ∀ k, fence < k → k < last → ¬ IssueReplaced r k parent.parent)
    (openAtConclusion : DutyOpen (r.state last) parent.parent (.parent parent)) :
    (r.state last).native.dutyDrain.dispositions (parent.parent.issue, old, .parent parent) = none :=
  parentOpenLaterExcludesEarlyFinal r boot configured fenced later draining same sameKey noReplace
    (Nat.le_refl _) openAtConclusion

#print axioms parentOpenLaterExcludesEarlyFinal
#print axioms parentOpenAtConclusionExcludesEarlyFinal
end Engine.V7.Contracts.Proofs.R9ADelivery
