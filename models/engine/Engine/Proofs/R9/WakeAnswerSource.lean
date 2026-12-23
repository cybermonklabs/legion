import Engine.Proofs.R9.WakeLedgerFrame
import Engine.Proofs.R9.WaitAnswerFrame

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private def SourcesExtend (s t : NativeDuties.State) : Prop :=
  ∀ id source, s.sources id = some source → t.sources id = some source

private theorem sourcesSame {s t : NativeDuties.State} (same : t.sources = s.sources) : SourcesExtend s t := by
  intro id source known
  rw [same]
  exact known

private theorem sourceFresh {s : NativeDuties.State} {tag : NativeDuties.Source} {key : EscalationKey} {id : Nat}
    (fresh : s.sources id = none) : SourcesExtend s (s.markSource tag key id) := by
  intro other source known
  by_cases same : other = id
  · subst other
    rw [fresh] at known
    cases known
  · simpa only [NativeDuties.State.markSource, put, ite_eq_right same] using known

private theorem failedWorkerKeepsSources (s : NativeDuties.State) (before after : TimedFleet.State)
    (edge : NativeDuties.FailureEdge) (id : Nat) : (s.captureFailedWorker before after edge id).sources = s.sources := by
  unfold NativeDuties.State.captureFailedWorker
  cases NativeDuties.failedWorker before after edge id with
  | none => rfl
  | some key => unfold NativeDuties.State.recordWorkerFailure; split <;> rfl

private theorem capturedFleetKeepsSources (s : RuleRunner.NativeState) (before after : TimedFleet.State) (e : TimedFleet.Event) :
    (s.captureFleet before e after).duties.sources = s.duties.sources := by
  change (if s.limits.isSome then s.duties.captureFleet before after e else s.duties).sources = s.duties.sources
  split <;> try rfl
  cases e <;> first | rfl | exact failedWorkerKeepsSources ..

private theorem capturedGapKeepsSources (s : RuleRunner.NativeState) (before after : TimedFleet.State) (e : GapControls.Event) :
    (s.captureGap before e after).duties.sources = s.duties.sources := by
  unfold RuleRunner.NativeState.captureGap
  split <;> try rfl
  split <;> first | rfl | exact capturedFleetKeepsSources ..

private theorem dutyStepExtendsSources {s t : NativeDuties.State} {a b za zb p e}
    (step : NativeDuties.Step s a za p e t b zb) : SourcesExtend s t := by
  cases step <;> try exact sourcesSame rfl
  all_goals
    expose_names
    exact sourceFresh fresh.1

private theorem nativeExtendsSources {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p e t) : SourcesExtend s.native.duties t.native.duties := by
  cases step <;> try exact sourcesSame rfl
  all_goals first
    | exact sourcesSame (capturedFleetKeepsSources ..)
    | exact sourcesSame (capturedGapKeepsSources ..)
    | skip
  case ingress => cases ‹RuleRunner.Ingress› <;> exact sourcesSame rfl
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact sourcesSame rfl
  case expireQueue => exact sourcesSame (failedWorkerKeepsSources ..)
  case duties => exact dutyStepExtendsSources (by assumption)
  case creditWrongDelivery => exact dutyStepExtendsSources (by assumption)
  case dutyInput =>
    expose_names
    cases move <;> first | exact sourcesSame rfl | exact dutyStepExtendsSources (by assumption)

private theorem extendsSourcesAt (r : Runner Original) (n : Nat) :
    SourcesExtend (r.state n).native.duties (r.state (n + 1)).native.duties := by
  cases sender : r.senderEvent n with
  | none =>
    have actual := r.valid n
    rw [sender] at actual
    have step : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := by
      simpa only [Runner.policy, ite_self] using (actual.1 : RuleRunner.Step (r.policy n) _ _ _ _)
    exact nativeExtendsSources step
  | some a =>
    rw [((r.senderMoveAt n a).mp sender).2.1]
    exact sourcesSame rfl

theorem sourceRecordPersists (r : Runner Original) (n id : Nat) (source : NativeDuties.Source × EscalationKey)
    (stored : (r.state n).native.duties.sources id = some source) :
    ∀ m ≥ n, (r.state m).native.duties.sources id = some source := by
  intro m later
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => exact stored
  | succ k ih => exact extendsSourcesAt r (n + k) id source ih

private theorem answerStepSource {s t : RuleRunner.State} {ask owed : Nat} {owner : Part}
    (step : RuleRunner.Step Original s owner (.duties (.answer ask owed)) t) :
    ∃ payload record, (world s).dispatch.personAsks ask = some payload ∧
      (t.native.duties.sources owed = some (.answer ask, payload.key)) ∧
      (world t).dispatch.obligations owed = some record ∧ record.key = payload.key := by
  cases step with
  | duties _ move _ =>
    cases move
    expose_names
    exact ⟨a, ⟨a.key, s.fleet.now, s.fleet.now + s.fleet.startLimit⟩, by assumption,
      by
        change put s.native.duties.sources owed (some (.answer ask, a.key)) owed = _
        simp [put],
      by
        change put (world s).dispatch.obligations owed (some ⟨a.key, s.fleet.now, s.fleet.now + s.fleet.startLimit⟩) owed = _
        simp [put], rfl⟩

/-- An answered accepted ask gets its exact source and immutable work row
from Dispatch's typed answer event, not from a projected witness parameter. -/
theorem answeredAskHasSource (r : Runner Original) (input : InputTrace) (boot : Boots r) (causal : CausalInputs r input)
    (n ask : Nat) (answered : (world (r.state n)).dispatch.personAnswers ask = some ()) :
    ∃ owed payload record, (world (r.state n)).dispatch.personAsks ask = some payload ∧
      (r.state n).native.duties.sources owed = some (.answer ask, payload.key) ∧
      (world (r.state n)).dispatch.obligations owed = some record ∧ record.key = payload.key := by
  have initial : (r.state 0).native.limits = some input.limits := by
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
    exact configured
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
    change (NativeDuties.world (r.state 0).fleet).dispatch.personAnswers ask = some () at answered
    rw [empty] at answered
    cases answered
  | succ k ih =>
    have frame := recordedWakeRowsPersist r k (k + 1) (Nat.le_succ _)
    cases before : (world (r.state k)).dispatch.personAnswers ask with
    | none =>
      obtain ⟨owed, payload, label, found⟩ := configuredAnswerOrigin r k ask input.limits
        ((r.configurationIsImmutable k).trans initial) before answered
      have actual := r.nativeStepAt k _ label (by intro action bad; cases bad)
      have policy : r.policy k = Original := by simp [Runner.policy]
      rw [policy] at actual
      obtain ⟨exactAsk, record, exactFound, source, debt, belongs⟩ := answerStepSource actual
      exact ⟨owed, exactAsk, record, frame.1 _ _ exactFound, source, debt, belongs⟩
    | some response =>
      cases response
      obtain ⟨owed, payload, record, found, source, debt, belongs⟩ := ih before
      exact ⟨owed, payload, record, frame.1 _ _ found, extendsSourcesAt r k _ _ source,
        frame.2.2 _ _ debt, belongs⟩

#print axioms sourceRecordPersists
#print axioms answeredAskHasSource

end Engine.V7.Contracts.Proofs.R9
