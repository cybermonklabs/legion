import Engine.Proofs.R9BSilent.TypedWindow
import Engine.Proofs.Outbox.LiveQuiet

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)
open NativeDutyDrain (Debt Disposition)

private def SettledTyped (s : NativeDutyDrain.State) (address : NativeDutyDrain.Address) (debt : Debt) : Prop :=
  s.dispositions address ≠ none ∨ s.proposals address = some ⟨debt, .carry⟩

private theorem afterDutyDrainKeepsFinal (s : RuleRunner.State) (i generation : Nat)
    (phase : OpaqueModeDrain.Phase) (action : Option (Option Mode)) (address : NativeDutyDrain.Address)
    (value : Disposition) (prior : s.native.dutyDrain.dispositions address = some value) :
    (Original.afterDutyDrain s i phase generation action).dispositions address = some value := by
  unfold RuleRunner.Rules.afterDutyDrain
  split
  · exact prior
  · cases phase with
    | active old => cases old <;> cases action <;> first | exact prior | (rename_i a; cases a <;> exact prior)
    | draining old target =>
      cases old <;> cases action <;> try exact prior
      all_goals
        rename_i a
        cases a <;> obtain ⟨issue, epoch, duty⟩ := address <;>
          simp [NativeDutyDrain.State.installWorkerNudges, NativeDutyDrain.State.conclude, prior]

private theorem finalDispositionFrame {s t : RuleRunner.State} {p e} (move : RuleRunner.Step Original s p e t)
    (address : NativeDutyDrain.Address) (value : Disposition)
    (prior : s.native.dutyDrain.dispositions address = some value) :
    t.native.dutyDrain.dispositions address = some value := by
  cases move <;> try exact prior
  case mode =>
    expose_names
    cases ‹OpaqueModeDrain.Event› <;> first | exact prior | exact afterDutyDrainKeepsFinal _ _ _ _ _ _ _ prior
  case drain =>
    expose_names
    cases e <;> try exact prior
    case fence | finishSwitch | abortSwitch => exact afterDutyDrainKeepsFinal _ _ _ _ _ _ _ prior
    case transfer =>
      cases move
      cases identified
      simp [RuleRunner.Rules.afterNativeDutyDrain, NativeDutyDrain.State.inherit] <;> split <;> exact prior
    case cancelWorkerReservation owner attempt source successor =>
      cases move
      cases identified
      cases successor <;> cases stamp : source.nudge <;>
        simp [RuleRunner.Rules.afterNativeDutyDrain, NativeDutyDrain.State.inherit,
          NativeDutyDrain.State.seedWorkerNudge, stamp] <;> first | exact prior | (split <;> exact prior)
  case dutyDrain =>
    expose_names
    have noPrior := allowed.2.2.2.1
    by_cases touches : address = (i, epoch, duty)
    · rw [← touches, prior] at noPrior
      cases noPrior
    · cases kind : disposition.conclusion <;>
        simpa only [NativeDutyDrain.State.record, kind, put, ite_eq_right touches] using prior
  case gap =>
    unfold RuleRunner.NativeState.captureGap
    split
    · exact prior
    · cases ‹GapControls.Event› <;> exact prior
  case ingress => cases ‹RuleRunner.Ingress› <;> exact prior
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact prior

private theorem settledTypedFrame (r : Runner Original) (k issue epoch : Nat) (duty : NativeDuties.Duty)
    (limits : Limits) (configured : (r.state k).native.limits = some limits) (debt : Debt)
    (prior : SettledTyped (r.state k).native.dutyDrain (issue, epoch, duty) debt) :
    SettledTyped (r.state (k+1)).native.dutyDrain (issue, epoch, duty) debt := by
  cases sender : r.senderEvent k with
  | some a => rwa [((r.senderMoveAt k a).mp sender).2.1]
  | none =>
    have valid := r.valid k
    rw [sender] at valid
    have edge : RuleRunner.Step Original (r.state k) (r.owner k) (r.event k) (r.state (k+1)) :=
      by simpa only [Runner.policy, ite_self] using valid.1
    rcases prior with final | proposal
    · cases known : (r.state k).native.dutyDrain.dispositions (issue, epoch, duty) with
      | none => exact (final known).elim
      | some d =>
        have keeps := finalDispositionFrame edge (issue, epoch, duty) d known
        exact Or.inl (fun absent => by rw [absent] at keeps; cases keeps)
    · cases Outbox.typedChange edge configured with
      | stable _ queued => exact Or.inr ((congrFun queued _).trans proposal)
      | fence owner old into row after label seen next stamp written =>
        rw [written]
        cases old <;> exact Or.inr proposal
      | record owner generation picked record allowed wrote =>
        rw [wrote]
        cases conclusion : record.conclusion with
        | handled | cancelled => exact Or.inr (by simpa [NativeDutyDrain.State.record, conclusion] using proposal)
        | carry =>
          have other : (issue, epoch, duty) ≠ (owner, generation, picked) := by
            intro same
            obtain ⟨a, rest⟩ := Prod.mk.inj same
            obtain ⟨b, c⟩ := Prod.mk.inj rest
            subst owner generation picked
            obtain ⟨_, _, _, _, _, _, ⟨before, _⟩ | ⟨_, _, _, wrong, _⟩⟩ := allowed
            · rw [proposal] at before
              cases before
            · exact wrong conclusion
          exact Or.inr (by simpa [NativeDutyDrain.State.record, conclusion, put, other] using proposal)

private theorem resolveFromExactRecord {s : NativeDutyDrain.State} {f : TimedFleet.State} {issue epoch : Nat}
    {duty : NativeDuties.Duty} {debt : Debt}
    (covered : SettledTyped s (issue, epoch, duty) debt)
    (can : ∃ record, NativeDutyDrain.CanRecord s f issue .a2 epoch duty record ∧ record.debt = debt) :
    (s.resolve f issue epoch duty).isSome := by
  cases final : s.dispositions (issue, epoch, duty) with
  | some result => simp [NativeDutyDrain.State.resolve, final]
  | none =>
    have proposal := covered.resolve_left (fun found => found final)
    obtain ⟨record, allowed, exactDebt⟩ := can
    cases allowed with
    | handled _ found done => simp [NativeDutyDrain.State.resolve, final, proposal, done]
    | cancelled prior found cancelled =>
      change prior = debt at exactDebt
      subst prior
      simp [NativeDutyDrain.State.resolve, final, proposal, cancelled]
      all_goals split <;> rfl
    | carry _ current found eligible clock =>
      change current = debt at exactDebt
      subst current
      unfold NativeDutyDrain.State.resolve
      simp only [final, Option.orElse_none, proposal, Option.bind_some]
      split
      · rfl
      · split
        · rfl
        · have carry := NativeDutyDrain.State.resolveCarry final proposal (by assumption) (by assumption) eligible
          simpa [NativeDutyDrain.State.resolve, final, proposal, *] using congrArg Option.isSome carry

private theorem writtenDutyRecord {s t : RuleRunner.State} {p i epoch duty record}
    (step : RuleRunner.Step Original s p (.dutyDrain i epoch duty record) t) :
    s.dutyDrainMayRecord i epoch duty record ∧ t.native.dutyDrain = s.native.dutyDrain.record i epoch duty record := by
  cases step
  exact ⟨by assumption, rfl⟩

private theorem exactCarryEntry {s : RuleRunner.State} {i epoch duty record}
    (allowed : s.dutyDrainMayRecord i epoch duty record) (carry : record.conclusion = .carry)
    (exactDebt : ∀ p, NativeDutyDrain.CanRecord s.native.dutyDrain s.fleet i .a2 epoch duty p → p.debt = debt) :
    record = ⟨debt, .carry⟩ := by
  obtain ⟨_, _, _, _, _, _, ⟨_, can⟩ | ⟨_, _, _, wrong, _⟩⟩ := allowed
  · have eq := exactDebt record can
    cases record
    simp_all
  · exact (wrong carry).elim

/-- If any lawful disposition on this frozen source uses exactly its old
clock, a fair handler must record a lasting final row or a carry proposal. -/
theorem frozenTypedDutyEventuallySettles (r : Runner Original) (boot : Boots r) (dispatch : DispatchService r)
    (n issue epoch : Nat) (duty : NativeDuties.Duty) (debt : Debt) (limits : Limits)
    (configured : ∀ m, (r.state m).native.limits = some limits)
    (mode : ∀ m ≥ n, (r.state m).keepsMode (timed (r.state m)))
    (phase : ∀ m ≥ n, ∃ target, ((r.state m).native.drain.ledger (timed (r.state m)) issue).phase = .draining .a2 target)
    (stamp : ∀ m ≥ n, ((r.state m).native.drain.ledger (timed (r.state m)) issue).epoch = epoch + 1)
    (initial : (r.state n).native.dutyDrain.proposals (issue, epoch, duty) = none)
    (exactDebt : ∀ m ≥ n, ∀ record,
      NativeDutyDrain.CanRecord (r.state m).native.dutyDrain (timed (r.state m)) issue .a2 epoch duty record →
      record.debt = debt)
    (available : ∃ ready ≥ n, ∀ m ≥ ready,
      ∃ record, NativeDutyDrain.CanRecord (r.state m).native.dutyDrain (timed (r.state m)) issue .a2 epoch duty record) :
    ∃ k ≥ n, ∀ m ≥ k, ((r.state m).native.dutyDrain.resolve (timed (r.state m)) issue epoch duty).isSome := by
  classical
  obtain ⟨ready, readyLater, recordable⟩ := available
  have correct : ∀ m ≥ n, (r.state m).native.dutyDrain.proposals (issue, epoch, duty) = none ∨
      (r.state m).native.dutyDrain.proposals (issue, epoch, duty) = some ⟨debt, .carry⟩ := by
    intro m after
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le after
    clear after
    induction k with
    | zero => exact Or.inl initial
    | succ k prior =>
      change ((r.state (n+k+1)).native.dutyDrain.proposals (issue, epoch, duty) = none) ∨
        ((r.state (n+k+1)).native.dutyDrain.proposals (issue, epoch, duty) = some ⟨debt, .carry⟩)
      cases sender : r.senderEvent (n+k) with
      | some a =>
        rwa [((r.senderMoveAt (n+k) a).mp sender).2.1]
      | none =>
        have valid := r.valid (n+k)
        rw [sender] at valid
        have edge : RuleRunner.Step Original (r.state (n+k)) (r.owner (n+k)) (r.event (n+k)) (r.state (n+k+1)) :=
          by simpa only [Runner.policy, ite_self] using valid.1
        rcases Outbox.typedChange edge (configured (n+k)) with
          ⟨_, unchanged⟩ | ⟨_, old, _, _, _, _, _, _, _, wrote⟩ | ⟨owner, gen, selected, record, valid, wrote⟩
        · rwa [unchanged]
        · rw [wrote]
          cases old <;> exact prior
        · rw [wrote]
          cases carry : record.conclusion with
          | handled | cancelled => simpa [NativeDutyDrain.State.record, carry] using prior
          | carry =>
            by_cases touches : (issue, epoch, duty) = (owner, gen, selected)
            · obtain ⟨a, tail⟩ := Prod.mk.inj touches
              obtain ⟨b,c⟩ := Prod.mk.inj tail
              subst owner gen selected
              have sameRecord := exactCarryEntry valid carry (exactDebt (n+k) (Nat.le_add_right ..))
              exact Or.inr (by simpa [NativeDutyDrain.State.record, carry, put] using congrArg some sameRecord)
            · simpa [NativeDutyDrain.State.record, carry, put, touches] using prior
  have fullDispatch := dispatch
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, dispositions, _⟩ := dispatch
  have once : ∃ k ≥ n, SettledTyped (r.state k).native.dutyDrain (issue, epoch, duty) debt := by
    apply Classical.byContradiction
    intro never
    have empty (m : Nat) (past : n ≤ m) : (r.state m).native.dutyDrain.dispositions (issue, epoch, duty) = none ∧
      (r.state m).native.dutyDrain.proposals (issue, epoch, duty) = none := by
      constructor
      · cases found : (r.state m).native.dutyDrain.dispositions (issue, epoch, duty) with
        | none => rfl
        | some d => exact (never ⟨m, past, Or.inl (fun no => by rw [no] at found; cases found)⟩).elim
      · rcases correct m past with missing | known
        · exact missing
        · exact (never ⟨m, past, Or.inr known⟩).elim
    obtain ⟨k, after, owner, chosen, label, legal⟩ := dispositions.2.2.1 issue epoch duty ready (by
      intro j lower
      obtain ⟨m, later, quiet, live⟩ := Outbox.quietLiveIssueRecurs r boot fullDispatch limits configured j issue
        (fun m h => mode m (Nat.le_trans readyLater (Nat.le_trans lower h)))
      have fromReady := Nat.le_trans lower later
      have past := Nat.le_trans readyLater fromReady
      obtain ⟨target, active⟩ := phase m past
      obtain ⟨record, can⟩ := recordable m fromReady
      obtain ⟨noFinal, noProposal⟩ := empty m past
      have allowed : (r.state m).dutyDrainMayRecord issue epoch duty record := by
        refine ⟨by rw [configured m]; rfl, live, stamp m past, noFinal, target, active, Or.inl ⟨noProposal, can⟩⟩
      let next : RuleRunner.State := { r.state m with native := { (r.state m).native with
        dutyDrain := (r.state m).native.dutyDrain.record issue epoch duty record } }
      have pinned : r.policy m = Original := by simp [Runner.policy]
      refine ⟨m, later, .dutyDrain issue epoch duty record, next, ⟨record, rfl, allowed⟩, ?_, ?_⟩
      · rw [pinned]
        exact .dutyDrain _ _ _ _ _ allowed
      · rw [pinned]
        exact Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet])))
    have edge := r.nativeStepAt k _ label (by intro _ impossible; cases impossible)
    have pinned : r.policy k = Original := by simp [Runner.policy]
    rw [pinned, owner] at edge
    obtain ⟨allowed, wrote⟩ := writtenDutyRecord edge
    apply never
    refine ⟨k+1, Nat.le_trans (Nat.le_trans readyLater after) (Nat.le_succ k), ?_⟩
    rw [wrote]
    cases kind : chosen.conclusion with
    | carry =>
      have sameRecord := exactCarryEntry allowed kind (exactDebt k (Nat.le_trans readyLater after))
      exact Or.inr (by simp [NativeDutyDrain.State.record, sameRecord, put])
    | handled | cancelled => exact Or.inl (by simp [NativeDutyDrain.State.record, kind, put])
  obtain ⟨k, after, done⟩ := once
  have stays : ∀ m ≥ k, SettledTyped (r.state m).native.dutyDrain (issue, epoch, duty) debt := by
    intro m later
    obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le later
    clear later
    induction offset with
    | zero => exact done
    | succ j prior => exact settledTypedFrame r (k+j) issue epoch duty limits (configured (k+j)) debt prior
  refine ⟨max k ready, Nat.le_trans after (Nat.le_max_left ..), fun m later => ?_⟩
  have past := Nat.le_trans (Nat.le_max_left k ready) later
  have enabled := Nat.le_trans (Nat.le_max_right k ready) later
  obtain ⟨record, allowed⟩ := recordable m enabled
  exact resolveFromExactRecord (stays m past) ⟨record, allowed, exactDebt m (Nat.le_trans readyLater enabled) record allowed⟩

#print axioms frozenTypedDutyEventuallySettles

end Engine.V7.Contracts.Proofs.R9BSilent
