import Engine.Proofs.R9BSilent.DrainSlot
import Engine.Proofs.R9BSilent.ConclusionSlot
import Engine.Proofs.R9BSilent.OrdinaryCoverage
import Engine.Proofs.R9BSilent.TypedCoverage
import Engine.Proofs.Outbox.DrainProgress

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

theorem firstWitness (predicate : Nat → Prop) (start bound : Nat)
    (one : ∃ k, start ≤ k ∧ k ≤ bound ∧ predicate k) :
    ∃ k, start ≤ k ∧ k ≤ bound ∧ predicate k ∧ ∀ j, start ≤ j → j < k → ¬ predicate j := by
  classical
  induction bound with
  | zero =>
    obtain ⟨k, a, b, p⟩ := one
    exact ⟨k, a, b, p, by intro j lower earlier; omega⟩
  | succ bound ih =>
    by_cases earlier : ∃ k, start ≤ k ∧ k ≤ bound ∧ predicate k
    · obtain ⟨k, lower, upper, selected, first⟩ := ih earlier
      exact ⟨k, lower, Nat.le_trans upper (Nat.le_succ _), selected, first⟩
    · obtain ⟨k, lower, upper, selected⟩ := one
      refine ⟨k, lower, upper, selected, ?_⟩
      intro j afterStart before picked
      exact earlier ⟨j, afterStart, by omega, picked⟩

private theorem nativeFinishFromDispatch {d d' : NativeDrain.State} {f f' : TimedFleet.State}
    {p issue epoch target} (move : NativeDrain.Step d f p (.finishSwitch issue epoch target) d' f') : p = .dispatch := by
  cases move
  rfl

private theorem nativeAbortFromDispatch {d d' : NativeDrain.State} {f f' : TimedFleet.State}
    {p issue epoch} (move : NativeDrain.Step d f p (.abortSwitch issue epoch) d' f') : p = .dispatch := by
  cases move
  rfl

private theorem attachedFinishFromDispatch {s t : RuleRunner.State} {p epoch target}
    (move : RuleRunner.Step Original s p (.mode (.finishSwitch epoch target)) t) : p = .dispatch := by
  cases move
  cases ‹OpaqueModeDrain.Step _ _ _ _ _›
  rfl

private theorem attachedAbortFromDispatch {s t : RuleRunner.State} {p epoch}
    (move : RuleRunner.Step Original s p (.mode (.abortSwitch epoch)) t) : p = .dispatch := by
  cases move
  cases ‹OpaqueModeDrain.Step _ _ _ _ _›
  rfl

theorem drainExitFromDispatch (r : Runner Original) (m issue : Nat)
    (exit : Outbox.DrainExitLabel (r.state m) (r.event m) issue) : r.owner m = .dispatch := by
  have pinned : r.policy m = Original := by simp [Runner.policy]
  rcases exit with ⟨ep, target, finish⟩ | ⟨ep, abort⟩ | ⟨_, ⟨ep, target, finish⟩ | ⟨ep, abort⟩⟩
  · have edge := r.nativeStepAt m _ finish (by intro _ impossible; cases impossible)
    exact nativeFinishFromDispatch edge.drainEffect
  · have edge := r.nativeStepAt m _ abort (by intro _ impossible; cases impossible)
    exact nativeAbortFromDispatch edge.drainEffect
  · have edge := r.nativeStepAt m _ finish (by intro _ impossible; cases impossible)
    rw [pinned] at edge
    exact attachedFinishFromDispatch edge
  · have edge := r.nativeStepAt m _ abort (by intro _ impossible; cases impossible)
    rw [pinned] at edge
    exact attachedAbortFromDispatch edge

#print axioms firstWitness
#print axioms drainExitFromDispatch

/-- After an actual A2 fence of an admitted run, a still-current reservation
with recordable frozen typed sources reaches its first actual compare-and-set.
The first cut and its installed successor keep the same run and reservation. -/
theorem admittedDrainEventuallyConcludes (r : Runner Original) (boot : Boots r) (service : Temporal r)
    (limits : Limits) (config : ∀ m, (r.state m).native.limits = some limits)
    (fence epoch : Nat) (key : EscalationKey) (res : Admission.Reservation) (row : Issue)
    (seen : (world (r.state fence)).dispatch.issues key.issue = some row) (rowEpoch : row.modeEpoch = epoch)
    (activeBefore : ((r.state fence).native.drain.ledger (timed (r.state fence)) key.issue).phase = .active .a2)
    (stamped : ((r.state fence).native.drain.ledger (timed (r.state fence)) key.issue).epoch = epoch)
    (fenced : Outbox.FenceLabel (r.state fence) (r.event fence) key.issue .a1)
    (phase : ((r.state (fence+1)).native.drain.ledger (timed (r.state (fence+1))) key.issue).phase = .draining .a2 .a1)
    (generation : ((r.state (fence+1)).native.drain.ledger (timed (r.state (fence+1))) key.issue).epoch = epoch+1)
    (initial : (timed (r.state (fence+1))).current key)
    (occupied : res ∈ (fleet (r.state (fence+1))).occupied) (belongs : res.key = key)
    (admitted : res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state (fence+1))).grantReplies res.id = some (.committed grant))
    (mode : ∀ m ≥ fence+1, (r.state m).keepsMode (timed (r.state m)))
    (notReplaced : ∀ m ≥ fence+1, (∀ j, fence+1 ≤ j → j < m → ¬ Outbox.DrainExitLabel (r.state j) (r.event j) key.issue) →
      ¬ IssueReplaced r m key)
    (sentSettles : (∀ m ≥ fence+1, ¬ Outbox.DrainExitLabel (r.state m) (r.event m) key.issue) →
      ∀ id effect, ((r.state fence).native.drain.rows key.issue).effects (.start, id) = some effect →
        ∃ ready ≥ fence+1, ∀ m ≥ ready, ∀ stamp,
          ((r.state m).native.drain.rows key.issue).receipts (.start, id) = some stamp →
          (r.state m).native.drain.mayCompleteStart (timed (r.state m)) key.issue effect stamp)
    (executionSettles : (∀ m ≥ fence+1, ¬ Outbox.DrainExitLabel (r.state m) (r.event m) key.issue) →
      ∀ id effect, ((r.state fence).native.drain.rows key.issue).effects (.executionGrant, id) = some effect →
        ∃ ready ≥ fence+1, ∀ m ≥ ready, NativeDrain.NoLiveStart (timed (r.state m)) key.issue (.executionGrant, id))
    (workers : (∀ m ≥ fence+1, ¬ Outbox.DrainExitLabel (r.state m) (r.event m) key.issue) →
      ∃ k ≥ fence+1, ∀ m ≥ k, (r.state m).native.drain.workerCovered (timed (r.state m)) key.issue)
    (typed : (∀ m ≥ fence+1, ¬ Outbox.DrainExitLabel (r.state m) (r.event m) key.issue) →
      ∀ duty debt, (r.state (fence+1)).native.dutyDrain.snapshots (key.issue, epoch, duty) = some debt →
      (∀ m ≥ fence+1, ∀ record,
        NativeDutyDrain.CanRecord (r.state m).native.dutyDrain (timed (r.state m)) key.issue .a2 epoch duty record →
        record.debt = debt) ∧
      ∃ ready ≥ fence+1, ∀ m ≥ ready,
        ∃ record, NativeDutyDrain.CanRecord (r.state m).native.dutyDrain (timed (r.state m)) key.issue .a2 epoch duty record) :
    ∃ m > fence, (∀ j, fence < j → j ≤ m → CutoverRunAt (r.state j) key (epoch+1) res ∧
      ((r.state j).native.drain.ledger (timed (r.state j)) key.issue).phase = .draining .a2 .a1 ∧
      ((r.state j).native.drain.ledger (timed (r.state j)) key.issue).epoch = epoch+1) ∧
    ∃ abort, CutoverConclusion r m key.issue (epoch+1) .a2 .a1 abort ∧
      CutoverRunAt (r.state (m+1)) key (if abort then epoch+2 else epoch+1) res := by
  let start := fence + 1
  have exitExists : ∃ m ≥ start, Outbox.DrainExitLabel (r.state m) (r.event m) key.issue := by
    apply Classical.byContradiction
    intro missing
    have noExit : ∀ m ≥ start, ¬ Outbox.DrainExitLabel (r.state m) (r.event m) key.issue :=
      fun m later exit => missing ⟨m, later, exit⟩
    have window := Outbox.keepsDrainingUntilConclusion r limits (config 0) start key.issue (epoch+1) .a2 .a1 phase generation noExit
    have sameRun (m : Nat) (later : start ≤ m) := admittedSlotStaysThroughDrain r boot start m key (epoch+1) .a2 .a1 res limits
      (config 0) initial occupied belongs admitted phase generation
      (fun k lower _ => notReplaced k lower (fun j afterStart _ => noExit j afterStart))
      (fun k lower _ => noExit k lower) m later (Nat.le_refl _)
    obtain ⟨ordinaryAt, lower, ordinary⟩ := admittedDrainGetsOrdinaryCoverage r boot service.2.1 service.1 limits config
      fence (epoch+1) key .a2 .a1 fenced (fun after found => by
        have eq := Option.some.inj (found.symm.trans seen)
        subst after
        rw [rowEpoch]) window (fun m later => (sameRun m later).2.2.2) noExit mode
      (sentSettles noExit) (executionSettles noExit) (workers noExit)
    obtain ⟨typedAt, typedLower, typedCovered⟩ := typedDrainGetsFiniteCoverage r boot service.2.1 limits config
      fence key.issue epoch row seen rowEpoch activeBefore stamped fenced window mode
      (typed noExit)
    let later := max ordinaryAt typedAt
    have past : start ≤ later := Nat.le_trans lower (Nat.le_max_left ..)
    obtain ⟨m, after, _, exit⟩ := Outbox.coveredDrainGetsConclusion r boot service.2.1 limits config
      later key.issue (epoch+1) .a2 .a1
      (fun k since => window k (Nat.le_trans past since))
      (fun k since => by
        obtain ⟨⟨row, found, _, stamp⟩, _⟩ := (sameRun k (Nat.le_trans past since)).1
        exact ⟨row, found, stamp⟩)
      (fun k since => ordinary k (Nat.le_trans (Nat.le_max_left ..) since))
      (fun k since => by simpa only [Nat.add_sub_cancel] using typedCovered k (Nat.le_trans (Nat.le_max_right ..) since))
      (fun k since => mode k (Nat.le_trans past since))
    exact noExit m (Nat.le_trans past after) exit
  obtain ⟨bound, lower, selected⟩ := exitExists
  obtain ⟨m, after, _, exit, first⟩ := firstWitness (fun j => Outbox.DrainExitLabel (r.state j) (r.event j) key.issue)
    start bound ⟨bound, lower, Nat.le_refl _, selected⟩
  have exactWindow := admittedSlotStaysThroughDrain r boot start m key (epoch+1) .a2 .a1 res limits
    (config 0) initial occupied belongs admitted phase generation
    (fun k later before => notReplaced k later (fun j a b => first j a (Nat.lt_of_lt_of_le b before))) first
  obtain ⟨atExit, retiring, stampedAtExit, _⟩ := exactWindow m after (Nat.le_refl _)
  obtain ⟨abort, happened⟩ := actualDrainExitConcludes r boot m key.issue (epoch+1) .a2 .a1 limits (config m)
    (drainExitFromDispatch r m key.issue exit) exit retiring stampedAtExit
  refine ⟨m, after, ?_, abort, happened, cutoverKeepsRunAndReservation r m (epoch+1) key res .a2 .a1 abort atExit happened⟩
  intro j afterStart beforeExit
  obtain ⟨same, draining, exactly, _⟩ := exactWindow j afterStart beforeExit
  exact ⟨same, draining, exactly⟩

#print axioms admittedDrainEventuallyConcludes

private def DrainBreak (r : Runner Original) (key : EscalationKey) (k : Nat) : Prop :=
  Outbox.DrainExitLabel (r.state k) (r.event k) key.issue ∨ ¬ (timed (r.state (k+1))).current key

/-- The first break of an admitted drain is the actual indexed compare-and-set
or an actual step ending the same issue run. Even on a terminal break, this
returns the exact reservation held before and immediately after that step. -/
theorem coveredAdmittedDrainReachesFirstBreak (r : Runner Original) (boot : Boots r)
    (service : DispatchService r) (limits : Limits) (config : ∀ j, (r.state j).native.limits = some limits)
    (n epoch : Nat) (key : EscalationKey) (res : Admission.Reservation) (old target : Mode)
    (current : (timed (r.state n)).current key) (held : res ∈ (fleet (r.state n)).occupied) (belongs : res.key = key)
    (admitted : res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state n)).grantReplies res.id = some (.committed grant))
    (phase : IssueDrainPhase (r.state n) key.issue old target)
    (stamped : ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch = epoch)
    (mode : ∀ j ≥ n, (r.state j).keepsMode (timed (r.state j)))
    (covers : (∀ j ≥ n, (timed (r.state j)).current key) →
      (∀ j ≥ n, ¬ Outbox.DrainExitLabel (r.state j) (r.event j) key.issue) →
      ∃ k ≥ n, ∀ j ≥ k,
        (r.state j).native.drain.coveredAtSwitch (timed (r.state j)) key.issue (epoch+1) ∧
        (r.state j).native.dutyDrain.covered (timed (r.state j)) key.issue old (epoch-1)) :
    ∃ m ≥ n,
      (∀ j, n ≤ j → j ≤ m → CutoverRunAt (r.state j) key epoch res ∧
        IssueDrainPhase (r.state j) key.issue old target ∧
        ((r.state j).native.drain.ledger (timed (r.state j)) key.issue).epoch = epoch) ∧
      ((∃ abort, CutoverConclusion r m key.issue epoch old target abort ∧
        CutoverRunAt (r.state (m+1)) key (if abort then epoch+1 else epoch) res) ∨
        (∃ row, (world (r.state (m+1))).dispatch.issues key.issue = some row ∧
          key.epoch < (row.key key.issue).epoch ∧ res ∈ (fleet (r.state (m+1))).occupied)) := by
  have existsBreak : ∃ k ≥ n, DrainBreak r key k := by
    apply Classical.byContradiction
    intro absent
    have noExit : ∀ k ≥ n, ¬ Outbox.DrainExitLabel (r.state k) (r.event k) key.issue :=
      fun k later left => absent ⟨k, later, Or.inl left⟩
    have still : ∀ k ≥ n, (timed (r.state k)).current key := by
      intro k later
      by_cases same : n = k
      · subst k; exact current
      · have successor : k - 1 + 1 = k := by omega
        rw [← successor]
        apply Classical.byContradiction
        intro lost
        exact absent ⟨k-1, by omega, Or.inr lost⟩
    have phaseAt := Outbox.keepsDrainingUntilConclusion r limits (config 0) n key.issue epoch old target phase stamped noExit
    obtain ⟨start, earlier, covered⟩ := covers still noExit
    obtain ⟨m, later, _, chose⟩ := Outbox.coveredDrainGetsConclusion r boot service limits config start key.issue epoch old target
      (fun k after => phaseAt k (Nat.le_trans earlier after))
      (fun k after => Outbox.drainingUsesDispatchEpoch r boot limits (config 0) k key.issue epoch (by
        obtain ⟨draining, era⟩ := phaseAt k (Nat.le_trans earlier after)
        exact ⟨⟨old, target, draining⟩, era⟩))
      (fun k after => (covered k after).1) (fun k after => (covered k after).2)
      (fun k after => mode k (Nat.le_trans earlier after))
    exact noExit m (Nat.le_trans earlier later) chose
  obtain ⟨bound, lower, broke⟩ := existsBreak
  obtain ⟨m, earlier, _, broke, first⟩ := firstWitness (DrainBreak r key) n bound ⟨bound, lower, Nat.le_refl _, broke⟩
  have noPriorExit : ∀ j, n ≤ j → j < m → ¬ Outbox.DrainExitLabel (r.state j) (r.event j) key.issue :=
    fun j later upper label => first j later upper (Or.inl label)
  have within : ∀ j, n ≤ j → j ≤ m → (timed (r.state j)).current key := by
    intro j lower upper
    by_cases same : n = j
    · subst j; exact current
    · have succ : j-1+1 = j := by omega
      rw [← succ]
      apply Classical.byContradiction
      intro lost
      exact first (j-1) (by omega) (by omega) (Or.inr lost)
  have reservation : ∀ j, n ≤ j → j ≤ m+1 → res ∈ (fleet (r.state j)).occupied ∧
      (res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state j)).grantReplies res.id = some (.committed grant)) := by
    intro j lower upper
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le lower
    clear lower
    induction k with
    | zero => exact ⟨held, admitted⟩
    | succ k prev =>
      obtain ⟨owned, committed⟩ := prev (by omega)
      exact R9.currentAdmittedReservationStays r boot (n+k) key res (within _ (by omega) (by omega)) belongs owned committed
  have window : ∀ j, n ≤ j → j ≤ m → CutoverRunAt (r.state j) key epoch res ∧ IssueDrainPhase (r.state j) key.issue old target ∧
      ((r.state j).native.drain.ledger (timed (r.state j)) key.issue).epoch = epoch := by
    intro j after upper
    obtain ⟨p, e⟩ := Outbox.keepsDrainingThrough r limits (config 0) n key.issue epoch old target phase stamped j after
      (fun k lower before => noPriorExit k lower (Nat.lt_of_lt_of_le before upper))
    obtain ⟨row, visible, stamp⟩ := Outbox.drainingUsesDispatchEpoch r boot limits (config 0) j key.issue epoch ⟨⟨old, target, p⟩, e⟩
    obtain ⟨other, saved, identifies, _⟩ := within j after upper
    have same := Option.some.inj (saved.symm.trans visible)
    subst other
    exact ⟨⟨⟨row, visible, identifies.symm, stamp⟩, (reservation j after (by omega)).1, belongs⟩, p, e⟩
  refine ⟨m, earlier, window, ?_⟩
  rcases broke with selected | lost
  · obtain ⟨saved, p, g⟩ := window m earlier (Nat.le_refl _)
    obtain ⟨abort, conclusion⟩ := actualDrainExitConcludes r boot m key.issue epoch old target limits (config m)
      (drainExitFromDispatch r m key.issue selected) selected p g
    exact Or.inl ⟨abort, conclusion, cutoverKeepsRunAndReservation r m epoch key res old target abort saved conclusion⟩
  · rcases R9.currentOrLaterRunEpoch r m key (within m earlier (Nat.le_refl _)) with active | ⟨row, found, later⟩
    · exact (lost active).elim
    · exact Or.inr ⟨row, found, later, (reservation (m+1) (by omega) (Nat.le_refl _)).1⟩

#print axioms coveredAdmittedDrainReachesFirstBreak

end Engine.V7.Contracts.Proofs.R9BSilent
