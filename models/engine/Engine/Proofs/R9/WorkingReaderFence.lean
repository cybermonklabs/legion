import Engine.Proofs.R9ADelivery.LiveEntry
import Engine.Proofs.R9ADelivery.FenceLink
import Engine.Proofs.R9.WorkingLegacy
import Engine.Proofs.R9.WorkingMode

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- Service the exact open duty at any active Working cut. The only
unsettled reader outcome is an actual native fence that still owns this
same open duty. Older start stamps use the shared departure proof. -/
private theorem workingReaderOfTypedFenceService (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (daemon : DaemonService r)
    (typed : ∀ n key duty old fence, n ≤ fence → DutyOpen (r.state n) key duty →
      (timed (r.state n)).current key → (fleet (r.state n)).hasAdmittedSlot key →
      (timed (r.state fence)).current key → DutyOpen (r.state fence) key duty →
      DutyFenceAt r key.issue old fence →
        DeliveryOutcome r (project r input) n key duty ∨ DutyModeDispositionAt r n key duty old fence)
    (n : Nat) (key : EscalationKey) (attempt : Nat) (duty : DutyId)
    (current : (timed (r.state n)).current key) (held : (fleet (r.state n)).hasAdmittedSlot key)
    (owns : RuleRunner.nativeDeciderOwns (r.state n).native.drain (timed (r.state n)) key)
    (reader : (world (r.state n)).currentArchitect key attempt) (opened : DutyOpen (r.state n) key duty) :
    DeliveryOutcome r (project r input) n key duty ∨ DepartedDuty r (project r input) n key duty attempt ∨
      DutyModeDisposition r n key duty := by
  by_cases delivered : DeliveryOutcome r (project r input) n key duty
  · exact Or.inl delivered
  rcases R9ADelivery.liveNativeOpenDutySettlesOrFences r input boot causal daemon n key duty attempt
    opened current held reader owns with outcome | departure | ⟨fence, later, target, edge⟩
  · exact Or.inl outcome
  · exact Or.inr (Or.inl departure)
  · have stillCurrent := R9A.noReplacementKeepsCurrent r n key current
      (fun k after replacement => delivered (Or.inr ⟨k, after, Or.inr (Or.inl replacement)⟩)) fence later
    have stillOpen : DutyOpen (r.state fence) key duty := Classical.byContradiction
      (fun closed => delivered (Or.inr ⟨fence, later, Or.inr (Or.inr closed)⟩))
    rcases typed n key duty _ fence later opened current held stillCurrent stillOpen
      ⟨edge.1, edge.2.1, target, edge.2.2⟩ with outcome | disposition
    · exact Or.inl outcome
    · exact Or.inr (Or.inr ⟨_, fence, disposition⟩)

/-- For a reader's still-open duty, the same admitted drain service
supplies the exact first compare-and-set. An earlier compare-and-set
would break the continuous recorded drain; a terminal exit instead
settles delivery on that run. -/
theorem workingDutyFirstConclusion (r : Runner Original) (input : InputTrace) (boot : Boots r)
    {limits : Limits} (config : (r.state 0).native.limits = some limits)
    (drains : ∀ j key, (timed (r.state j)).current key → (fleet (r.state j)).hasAdmittedSlot key →
      ∀ old target, IssueDrainPhase (r.state j) key.issue old target → CutoverOwed r j key)
    (n fence old : Nat) (key : EscalationKey) (duty : DutyId) (later : n ≤ fence)
    (current : (timed (r.state n)).current key) (admitted : (fleet (r.state n)).hasAdmittedSlot key)
    (fenced : DutyFenceAt r key.issue old fence) :
    DeliveryOutcome r (project r input) n key duty ∨
      ∃ target m abort, fence < m ∧ IssueFenceAt r key.issue old fence .a2 target ∧
        CutoverConclusion r m key.issue (old + 1) .a2 target abort ∧
        ∀ j, fence < j → j < m → ∀ generation, ¬ Ownership.Concludes (r.state j) (r.event j) key.issue generation := by
  by_cases delivered : DeliveryOutcome r (project r input) n key duty
  · exact Or.inl delivered
  have stays := R9A.noReplacementKeepsCurrent r n key current
    (fun m after done => delivered (Or.inr ⟨m, after, Or.inr (Or.inl done)⟩))
  have nextCurrent := stays (fence + 1) (by omega)
  obtain ⟨res, held, belongs, paid⟩ := admitted
  have preservation := sameCurrentKeepsExactReservation r boot n (fence + 1) key res held belongs paid current nextCurrent
  obtain ⟨_, _, sameSlot, keyOfSlot⟩ := preservation (fence + 1) (by omega) (Nat.le_refl _)
  have nextPaid : res.route = .alreadyWorking ∨
      ∃ reply, (fleet (r.state (fence + 1))).grantReplies res.id = some (.committed reply) :=
    paid.imp (fun direct => direct) (fun ⟨reply, stored⟩ =>
      ⟨reply, Outbox.grantReplyPersists r n res.id (.committed reply) stored (fence + 1) (by omega)⟩)
  obtain ⟨active, era, target, event⟩ := fenced
  have exact : IssueFenceAt r key.issue old fence .a2 target := ⟨active, era, event⟩
  obtain ⟨started, generation⟩ := R9ADelivery.fenceStartsAndAdvances r ((r.configurationIsImmutable fence).trans config) exact
  obtain ⟨row, owner, recipient, _, _, _, _, _, drainPhase, drainEpoch, m, after, window, exits⟩ :=
    drains (fence + 1) key nextCurrent ⟨res, sameSlot, keyOfSlot, nextPaid⟩ .a2 target started
  obtain ⟨sameOwner, sameTarget⟩ := OpaqueModeDrain.Phase.draining.inj (drainPhase.symm.trans started)
  subst owner recipient
  have sameGeneration : row.modeEpoch = old + 1 := drainEpoch.symm.trans generation
  rcases exits with ⟨abort, selected, _⟩ | terminal
  · refine Or.inr ⟨target, m, abort, by omega, exact, by simpa only [sameGeneration] using selected, ?_⟩
    intro j lo hi gen premature
    obtain ⟨_, _, _, _, edge, _⟩ := actualConclusion r boot config j key.issue gen premature
    have still := (window (j + 1) (by omega) (by omega)).2.1
    unfold IssueDrainPhase at still
    cases edge.2.2.2.2.2.1.symm.trans still
  · have replacement : IssueReplaced r (m + 1) key := by
      obtain ⟨ended, found, _, stop | close⟩ := terminal.2.1
      · obtain ⟨_, receipt, same, _, stored, _⟩ := stop
        exact ⟨ended, found, Or.inr (Or.inl ⟨receipt, stored, same⟩)⟩
      · exact ⟨ended, found, Or.inl close.2.1⟩
    exact (delivered (Or.inr ⟨m + 1, by omega, Or.inr (Or.inl replacement)⟩)).elim

#print axioms workingDutyFirstConclusion

/-- Once admitted drain service is available, the arbitrary-cut reader
has no additional liveness premise: its exact later switch uses that
same service and the shared typed duty closure. -/
theorem workingReaderOfAdmittedDrainService (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (daemon : DaemonService r)
    {limits : Limits} (config : (r.state 0).native.limits = some limits)
    (drains : ∀ j key, (timed (r.state j)).current key → (fleet (r.state j)).hasAdmittedSlot key →
      ∀ old target, IssueDrainPhase (r.state j) key.issue old target → CutoverOwed r j key)
    (n : Nat) (key : EscalationKey) (attempt : Nat) (duty : DutyId)
    (current : (timed (r.state n)).current key) (held : (fleet (r.state n)).hasAdmittedSlot key)
    (owns : RuleRunner.nativeDeciderOwns (r.state n).native.drain (timed (r.state n)) key)
    (reader : (world (r.state n)).currentArchitect key attempt) (opened : DutyOpen (r.state n) key duty) :
    DeliveryOutcome r (project r input) n key duty ∨ DepartedDuty r (project r input) n key duty attempt ∨
      DutyModeDisposition r n key duty := by
  apply workingReaderOfTypedFenceService r input boot causal daemon _ n key attempt duty current held owns reader opened
  intro start issue work epoch fence after original sameRun sameSlot _ _ fenced
  rcases workingDutyFirstConclusion r input boot config drains start fence epoch issue work after sameRun sameSlot fenced with
    answered | ⟨_, _, _, ordered, selected, concluded, first⟩
  · exact Or.inl answered
  · exact R9ADelivery.exactDutySettlesAtFirstConclusion r input boot config after ordered original
      sameRun sameSlot selected concluded first

#print axioms workingReaderOfAdmittedDrainService

end Engine.V7.Contracts.Proofs.R9
