import Engine.Proofs.R9.TypedAnswerWriter
import Engine.Proofs.R9BSilent.TypedWindow
import Engine.Proofs.R9.WakePendingMode

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- The exact old answer snapshot and its durable source still denote the
same debt throughout the drain, including the absence of a nudge. -/
theorem exactFrozenAnswerRemainsEligible (r : Runner Original) (boot : Boots r) {limits : Limits}
    (config : (r.state 0).native.limits = some limits) (fence m epoch owed : Nat)
    (key : EscalationKey) (row : Issue) (record : OwedRecord) (debt : NativeDutyDrain.Debt)
    (found : (world (r.state fence)).dispatch.issues key.issue = some row) (rowEpoch : row.modeEpoch = epoch)
    (fenced : DutyFenceAt r key.issue epoch fence)
    (saved : (r.state (fence + 1)).native.dutyDrain.snapshots (key.issue, epoch, .work owed) = some debt)
    (stored : (world (r.state fence)).dispatch.obligations owed = some record) (belongs : record.key = key)
    (later : fence < m) (drain : ∀ j, fence < j → j < m → IssueDrainPhase (r.state j) key.issue .a2 .a1)
    (current : (timed (r.state m)).current key) (openNow : DutyOpen (r.state m) key (.work owed)) :
    NativeDutyDrain.eligible (timed (r.state m)) key.issue (.work owed) = some debt := by
  obtain ⟨active, stamped, target, marker⟩ := fenced
  -- The same native A2 fence event also fixes the direction to A1.
  have event : IssueFenceEvent r key.issue fence .a1 := by
    have different := actualFenceDifferent r ((r.configurationIsImmutable fence).trans config)
      (show IssueFenceAt r key.issue epoch fence .a2 target from ⟨active, stamped, marker⟩)
    cases target
    · exact marker
    · exact (different rfl).elim
  have atFence := R9BSilent.typedSnapshotAtWorkFence r boot limits (fun j => (r.configurationIsImmutable j).trans config)
    fence key.issue epoch row found rowEpoch active stamped event (.work owed)
  have source := (NativeDutyDrain.eligibleSource (atFence.symm.trans saved)).1
  have exact : ⟨record.key, record.since, record.deadline, (world (r.state fence)).daemon.nudged owed⟩ = debt := by
    apply Option.some.inj
    change ((world (r.state fence)).dispatch.obligations owed).map _ = _ at source
    simpa only [stored, Option.map_some] using source
  have storedNow := (recordedWakeRowsPersist r fence m (Nat.le_of_lt later)).2.2 owed record stored
  have unchanged := wakeAnswerNudgeStaysThroughDrain r config fence m owed key record belongs event stored later drain
  have sourceNow : NativeDutyDrain.source (timed (r.state m)) (.work owed) = some debt := by
    change ((world (r.state m)).dispatch.obligations owed).map _ = _
    simp only [storedNow, Option.map_some, unchanged, exact]
  have sameKey : debt.key = key := (congrArg NativeDutyDrain.Debt.key exact).symm.trans belongs
  exact NativeDutyDrain.eligibleOfSource sourceNow (congrArg EscalationKey.issue sameKey)
    (by rw [sameKey]; exact current) (by rw [sameKey]; exact openNow)

/-- Only an actual carry writer can install a proposal at the matching
frozen address. The caller supplies the exact unchanged eligible source
at each open cut, not just equality of the two numeric deadlines. -/
theorem frozenWakeProposalRemainsExact (r : Runner Original) {limits : Limits}
    (config : (r.state 0).native.limits = some limits) (start m epoch owed : Nat)
    (key : EscalationKey) (debt : NativeDutyDrain.Debt) (later : start ≤ m)
    (empty : (r.state start).native.dutyDrain.proposals (key.issue, epoch, .work owed) = none)
    (eligible : ∀ j, start ≤ j → j < m → ∀ d,
      NativeDutyDrain.eligible (timed (r.state j)) key.issue (.work owed) = some d → d = debt) :
    ∀ proposal, (r.state m).native.dutyDrain.proposals (key.issue, epoch, .work owed) = some proposal →
      proposal = ⟨debt, .carry⟩ := by
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction d with
  | zero =>
    intro next proposed
    rw [Nat.add_zero, empty] at proposed
    cases proposed
  | succ d prior =>
    intro proposal proposed
    let j := start + d
    have after : start ≤ j := Nat.le_add_right _ _
    have before : j < start + (d + 1) := by dsimp [j]; omega
    have kept := prior (fun k lo hi => eligible k lo (Nat.lt_trans hi before)) proposal
    cases sender : r.senderEvent j with
    | some action =>
      change (r.state (j + 1)).native.dutyDrain.proposals (key.issue, epoch, .work owed) = some proposal at proposed
      rw [((r.senderMoveAt j action).mp sender).2.1] at proposed
      exact kept proposed
    | none =>
      have actual := r.valid j
      rw [sender] at actual
      have move : RuleRunner.Step Original (r.state j) (r.owner j) (r.event j) (r.state (j + 1)) := by
        simpa only [Runner.policy, ite_self] using actual.1
      change (r.state (j + 1)).native.dutyDrain.proposals (key.issue, epoch, .work owed) = some proposal at proposed
      cases Outbox.typedChange move ((r.configurationIsImmutable j).trans config) with
      | stable _ same => exact kept ((congrFun same _).symm.trans proposed)
      | fence owner old target row next label found installed stamp written =>
        rw [written] at proposed
        cases old <;> exact kept proposed
      | record issue generation duty record allowed written =>
        rw [written] at proposed
        cases kind : record.conclusion with
        | handled | cancelled => exact kept (by simpa [NativeDutyDrain.State.record, kind] using proposed)
        | carry =>
          by_cases address : (key.issue, epoch, NativeDuties.Duty.work owed) = (issue, generation, duty)
          · obtain ⟨a, rest⟩ := Prod.mk.inj address
            obtain ⟨b, c⟩ := Prod.mk.inj rest
            subst issue generation duty
            have exactRow : record = proposal := Option.some.inj (by simpa [NativeDutyDrain.State.record, kind, put] using proposed)
            subst proposal
            obtain ⟨_, _, _, _, _, _, mayWrite | ⟨_, _, _, forbidden, _⟩⟩ := allowed
            · obtain ⟨_, can⟩ := mayWrite
              obtain ⟨_, _, actual, _⟩ := NativeDutyDrain.State.carriedClock can kind
              have same := eligible j after before record.debt actual
              cases record
              exact congrArg₂ NativeDutyDrain.Disposition.mk same kind
            · exact (forbidden kind).elim
          · exact kept (by simpa [NativeDutyDrain.State.record, kind, put, address] using proposed)

/-- No old-generation successor appears before this drain's conclusion.
Any final row that appears during the drain is the exact handled answer,
and the work decision that justified it remains recorded. -/
theorem frozenWakeFinalRowsAreExact (r : Runner Original) (boot : Boots r) {limits : Limits}
    (config : (r.state 0).native.limits = some limits) (start m epoch owed : Nat)
    (key : EscalationKey) (debt : NativeDutyDrain.Debt) (belongs : debt.key = key) (later : start ≤ m)
    (empty : (r.state start).native.dutyDrain.dispositions (key.issue, epoch, .work owed) = none ∧
      (r.state start).native.dutyDrain.successors (key.issue, epoch, .work owed) = none)
    (interval : ∀ j, start ≤ j → j ≤ m → IssueDrainPhase (r.state j) key.issue .a2 .a1 ∧
      (r.state j).native.dutyDrain.snapshots (key.issue, epoch, .work owed) = some debt ∧
      ¬ IssueReplaced r j key)
    (proposals : ∀ j, start ≤ j → j ≤ m → ∀ d,
      (r.state j).native.dutyDrain.proposals (key.issue, epoch, .work owed) = some d → d = ⟨debt, .carry⟩) :
    (r.state m).native.dutyDrain.successors (key.issue, epoch, .work owed) = none ∧
    ((r.state m).native.dutyDrain.dispositions (key.issue, epoch, .work owed) = none ∨
      ((r.state m).native.dutyDrain.dispositions (key.issue, epoch, .work owed) = some ⟨debt, .handled⟩ ∧
        (world (r.state m)).dispatch.decided owed ≠ none)) := by
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction d with
  | zero => exact ⟨empty.2, Or.inl empty.1⟩
  | succ d previous =>
    let j := start + d
    have after : start ≤ j := Nat.le_add_right _ _
    have self : j ≤ start + (d + 1) := by dsimp [j]; omega
    have last : j + 1 ≤ start + (d + 1) := by dsimp [j]; omega
    obtain ⟨beforePhase, snapshot, current⟩ := interval j after self
    have afterPhase := (interval (j + 1) (by omega) last).1
    obtain ⟨noSuccessor, final⟩ := previous (fun k lo hi => interval k lo (Nat.le_trans hi self))
      (fun k lo hi => proposals k lo (Nat.le_trans hi self))
    obtain ⟨stable, writes⟩ := drainingFinalRowHasExactWriter r j key.issue epoch
      ((r.configurationIsImmutable j).trans config) (.work owed) .a2 .a1 beforePhase afterPhase
    refine ⟨stable.trans noSuccessor, ?_⟩
    rcases writes with same | ⟨result, lawful, noncarry, written⟩
    · rcases final with none | ⟨handled, decided⟩
      · exact Or.inl (same.trans none)
      · refine Or.inr ⟨same.trans handled, ?_⟩
        cases record : (world (r.state j)).dispatch.decided owed with
        | none => exact (decided record).elim
        | some decision =>
          exact fun absent => Option.noConfusion (absent.symm.trans
            (recordedDecisionPersists r j (j + 1) owed (Nat.le_succ _) decision record))
    · obtain ⟨same, decided⟩ := finalWakeAnswerWriterRecordsHandling r j epoch owed key debt result belongs
        (R9BSilent.bootedTypedCutIsFrozen r boot j key.issue epoch) snapshot current
        (proposals j after self) lawful noncarry
      cases record : (world (r.state j)).dispatch.decided owed with
      | none => exact (decided record).elim
      | some decision =>
        exact Or.inr ⟨written.trans (congrArg some same), fun absent => Option.noConfusion
          (absent.symm.trans (recordedDecisionPersists r j (j + 1) owed (Nat.le_succ _) decision record))⟩

private theorem nativeConclusionKeepsDecided {s t : NativeDrain.State} {f g : TimedFleet.State}
    {issue epoch : Nat} {target : OpaqueModeDrain.Mode} {p} (abort : Bool)
    (move : NativeDrain.Step s f p (if abort then .abortSwitch issue epoch else .finishSwitch issue epoch target) t g) :
    (NativeDrain.world g).dispatch.decided = (NativeDrain.world f).dispatch.decided := by
  cases abort <;> cases move <;> rfl

private theorem attachedConclusionKeepsDecided {s t : RuleRunner.State} {p} {epoch : Nat}
    {target : OpaqueModeDrain.Mode} (abort : Bool)
    (move : RuleRunner.Step Original s p (.mode (if abort then .abortSwitch epoch else .finishSwitch epoch target)) t) :
    (world t).dispatch.decided = (world s).dispatch.decided := by
  cases abort <;> cases move <;> rfl

private theorem conclusionKeepsWakeDecisionTable (r : Runner Original) (m issue epoch : Nat)
    (old target : OpaqueModeDrain.Mode) (abort : Bool)
    (edge : CutoverConclusion r m issue epoch old target abort) :
    (world (r.state (m + 1))).dispatch.decided = (world (r.state m)).dispatch.decided := by
  rcases edge.2.1 with native | ⟨_, attached⟩
  · exact nativeConclusionKeepsDecided abort (r.nativeStepAt m _ native (by intro _ bad; cases bad)).drainEffect
  · have move := r.nativeStepAt m _ attached (by intro _ bad; cases bad)
    have pinned : r.policy m = Original := by simp [Runner.policy]
    rw [pinned] at move
    exact attachedConclusionKeepsDecided abort move

/-- Coverage of this exact frozen answer implies either resolved handling
or the carry of that very debt. The installed carry keeps the duty open. -/
theorem coveredWakeAnswerResolvesExactDebt (r : Runner Original) (boot : Boots r) {limits : Limits}
    (config : (r.state 0).native.limits = some limits) (m epoch owed : Nat) (key : EscalationKey)
    (debt : NativeDutyDrain.Debt) (record : OwedRecord) (abort : Bool) (belongs : debt.key = key)
    (stored : (world (r.state m)).dispatch.obligations owed = some record) (recordKey : record.key = key)
    (snapshot : (r.state m).native.dutyDrain.snapshots (key.issue, epoch, .work owed) = some debt)
    (selected : CutoverConclusion r m key.issue (epoch + 1) .a2 .a1 abort)
    (noReplacement : ¬ IssueReplaced r m key)
    (proposal : ∀ d, (r.state m).native.dutyDrain.proposals (key.issue, epoch, .work owed) = some d →
      d = ⟨debt, .carry⟩)
    (successor : (r.state m).native.dutyDrain.successors (key.issue, epoch, .work owed) = none)
    (final : (r.state m).native.dutyDrain.dispositions (key.issue, epoch, .work owed) = none ∨
      ((r.state m).native.dutyDrain.dispositions (key.issue, epoch, .work owed) = some ⟨debt, .handled⟩ ∧
        (world (r.state m)).dispatch.decided owed ≠ none))
    (exactOpen : (world (r.state m)).dispatch.decided owed = none →
      NativeDutyDrain.eligible (timed (r.state m)) key.issue (.work owed) = some debt) :
    ((r.state m).native.dutyDrain.resolve (timed (r.state m)) key.issue epoch (.work owed) = some ⟨debt, .handled⟩ ∧
        (world (r.state m)).dispatch.decided owed ≠ none) ∨
      ((r.state m).native.dutyDrain.resolve (timed (r.state m)) key.issue epoch (.work owed) = some ⟨debt, .carry⟩ ∧
        (r.state m).native.dutyDrain.successors (key.issue, epoch, .work owed) = none ∧
        DutyOpen (r.state (m + 1)) key (.work owed)) := by
  classical
  rcases Or.symm final with ⟨handled, decided⟩ | missing
  · exact Or.inl ⟨by simp [NativeDutyDrain.State.resolve, handled], decided⟩
  have atCut := (NativeDutyDrain.State.frozenCut (f := timed (r.state m)) (duty := .work owed)
    (R9BSilent.bootedTypedCutIsFrozen r boot m key.issue epoch)).trans snapshot
  have covered := (R9ADelivery.conclusionChecksTypedCoverage r ((r.configurationIsImmutable m).trans config)
    selected).1 _ _ atCut
  obtain ⟨prior, proposed⟩ : ∃ prior,
      (r.state m).native.dutyDrain.proposals (key.issue, epoch, .work owed) = some prior := by
    cases found : (r.state m).native.dutyDrain.proposals (key.issue, epoch, .work owed) with
    | none =>
      rw [NativeDutyDrain.State.resolveWithoutProposal missing found] at covered
      cases covered
    | some d => exact ⟨d, rfl⟩
  have same := proposal prior proposed
  subst prior
  by_cases undecided : (world (r.state m)).dispatch.decided owed = none
  · have notInvalidated : ¬ ∃ row, (world (r.state m)).dispatch.issues key.issue = some row ∧
        (key ≠ row.key key.issue ∨ row.closed = some key ∨
          ∃ stop, row.stopped = some stop ∧ stop.stopped = key) := by
      rintro ⟨row, found, moved | closed | stopped⟩
      · exact noReplacement ⟨row, found, Or.inr (Or.inr moved)⟩
      · exact noReplacement ⟨row, found, Or.inl closed⟩
      · exact noReplacement ⟨row, found, Or.inr (Or.inl stopped)⟩
    have carry := NativeDutyDrain.State.resolveCarry missing proposed (fun h => h undecided)
      (by
        rintro (invalid | impossible)
        · rw [belongs] at invalid
          exact notInvalidated invalid
        · exact impossible) (exactOpen undecided)
    have table := conclusionKeepsWakeDecisionTable r m key.issue (epoch + 1) .a2 .a1 abort selected
    exact Or.inr ⟨carry, successor, record, (recordedWakeRowsPersist r m (m + 1) (Nat.le_succ _)).2.2 owed record stored,
      recordKey, (congrFun table owed).trans undecided⟩
  · refine Or.inl ⟨?_, undecided⟩
    unfold NativeDutyDrain.State.resolve
    simp only [missing, Option.orElse_none, proposed, Option.bind_some]
    rw [if_pos (show (NativeDutyDrain.world (timed (r.state m))).dispatch.decided owed ≠ none from undecided)]

#print axioms coveredWakeAnswerResolvesExactDebt

#print axioms frozenWakeFinalRowsAreExact

#print axioms exactFrozenAnswerRemainsEligible
#print axioms frozenWakeProposalRemainsExact

end Engine.V7.Contracts.Proofs.R9
