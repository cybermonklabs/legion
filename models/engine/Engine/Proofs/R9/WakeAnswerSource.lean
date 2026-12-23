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

private def AnswerWrites (s t : NativeDuties.State) (label : Nat → Nat → Prop) : Prop :=
  ∀ ask owed key, t.sources owed = some (.answer ask, key) →
    s.sources owed = some (.answer ask, key) ∨ label ask owed

private theorem sameAnswerSources {s t : NativeDuties.State} {label : Nat → Nat → Prop}
    (same : t.sources = s.sources) : AnswerWrites s t label :=
  fun _ _ _ found => Or.inl ((congrFun same _).symm.trans found)

private theorem addedSource {s : NativeDuties.State} {tag : NativeDuties.Source} {key : EscalationKey} {id : Nat}
    {label : Nat → Nat → Prop} (writes : ∀ ask, tag = .answer ask → label ask id) :
    AnswerWrites s (s.markSource tag key id) label := by
  intro ask owed who known
  change put s.sources id (some (tag, key)) owed = _ at known
  by_cases same : owed = id
  · subst owed
    rw [put, ite_eq_left rfl] at known
    exact Or.inr (writes ask (congrArg Prod.fst (Option.some.inj known)))
  · rw [put, ite_eq_right same] at known
    exact Or.inl known

private theorem typedAnswerWrites {s t : NativeDuties.State} {f g z z' p e}
    (move : NativeDuties.Step s f z p e t g z') :
    AnswerWrites s t (fun ask owed => p = .dispatch ∧ e = .answer ask owed ∧
      (NativeDuties.world f).dispatch.personAnswers ask = none) := by
  cases move <;> try exact sameAnswerSources rfl
  case answer =>
    expose_names
    apply addedSource
    intro other same
    cases same
    exact ⟨rfl, rfl, by assumption⟩
  all_goals exact addedSource (by intro _ impossible; cases impossible)

private theorem answerWriterStep {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p e t) :
    AnswerWrites s.native.duties t.native.duties
      (fun ask owed => p = .dispatch ∧ e = .duties (.answer ask owed) ∧
        (world s).dispatch.personAnswers ask = none) := by
  cases step <;> try exact sameAnswerSources rfl
  all_goals first
    | exact sameAnswerSources (capturedFleetKeepsSources ..)
    | exact sameAnswerSources (capturedGapKeepsSources ..)
    | skip
  case ingress => cases ‹RuleRunner.Ingress› <;> exact sameAnswerSources rfl
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact sameAnswerSources rfl
  case expireQueue => exact sameAnswerSources (failedWorkerKeepsSources ..)
  case duties =>
    intro ask owed key found
    rcases typedAnswerWrites (by assumption) ask owed key found with old | ⟨part, eq, absent⟩
    · exact Or.inl old
    · exact Or.inr ⟨part, congrArg RuleRunner.Event.duties eq, absent⟩
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault
  case dutyInput =>
    expose_names
    cases move <;> try exact sameAnswerSources rfl
    intro ask owed key found
    rcases typedAnswerWrites (by assumption) ask owed key found with old | ⟨_, impossible, _⟩
    · exact Or.inl old
    · cases impossible

/-- The exact still-recorded answer source came from a real Dispatch write
of that ask and obligation. Cutover cannot seed or rename an answer source. -/
theorem wakeAnswerSourceHasWriter (r : Runner Original) (boot : Boots r) (n owed ask : Nat)
    (key : EscalationKey) (record : OwedRecord)
    (source : (r.state n).native.duties.sources owed = some (.answer ask, key))
    (stored : (world (r.state n)).dispatch.obligations owed = some record) :
    ∃ m < n, r.owner m = .dispatch ∧ r.event m = .duties (.answer ask owed) ∧
      (world (r.state m)).dispatch.personAnswers ask = none ∧
      (r.state (m + 1)).native.duties.sources owed = some (.answer ask, key) ∧
      (world (r.state (m + 1))).dispatch.obligations owed = some record := by
  have origin (k : Nat) (seen : (r.state k).native.duties.sources owed = some (.answer ask, key)) :
      ∃ m < k, r.owner m = .dispatch ∧ r.event m = .duties (.answer ask owed) ∧
        (world (r.state m)).dispatch.personAnswers ask = none ∧
        (r.state (m + 1)).native.duties.sources owed = some (.answer ask, key) := by
    induction k with
    | zero =>
      have empty := boot.2.2.2.2.2
      rw [empty] at seen
      cases seen
    | succ j earlier =>
      have prior : (r.state j).native.duties.sources owed = some (.answer ask, key) ∨
          (r.owner j = .dispatch ∧ r.event j = .duties (.answer ask owed) ∧
            (world (r.state j)).dispatch.personAnswers ask = none) := by
        cases sender : r.senderEvent j with
        | none =>
          have valid := r.valid j
          rw [sender] at valid
          have edge : RuleRunner.Step Original (r.state j) (r.owner j) (r.event j) (r.state (j + 1)) := by
            simpa only [Runner.policy, ite_self] using valid.1
          exact answerWriterStep edge ask owed key seen
        | some a =>
          rw [((r.senderMoveAt j a).mp sender).2.1] at seen
          exact Or.inl seen
      rcases prior with kept | ⟨owner, label, unanswered⟩
      · obtain ⟨m, earlierThan, facts⟩ := earlier kept
        exact ⟨m, by omega, facts⟩
      · exact ⟨j, Nat.lt_succ_self _, owner, label, unanswered, seen⟩
  obtain ⟨m, earlier, owner, label, unanswered, wrote⟩ := origin n source
  have actual := r.nativeStepAt m _ label (by intro action impossible; cases impossible)
  have original : r.policy m = Original := by simp [Runner.policy]
  rw [original] at actual
  obtain ⟨_, initial, _, _, recorded, _⟩ := answerStepSource actual
  have keeps := (recordedWakeRowsPersist r (m + 1) n earlier).2.2 owed initial recorded
  have same := Option.some.inj (keeps.symm.trans stored)
  subst initial
  exact ⟨m, earlier, owner, label, unanswered, wrote, recorded⟩

#print axioms wakeAnswerSourceHasWriter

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
