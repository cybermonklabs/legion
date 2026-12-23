import Engine.Proofs.R9BSilent.DrainSlot
import Engine.Proofs.R9BSilent.ConclusionSlot
import Engine.Proofs.R9BSilent.OrdinaryCoverage
import Engine.Proofs.R9BSilent.TypedCoverage
import Engine.Proofs.Outbox.DrainProgress

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private theorem firstWitness (predicate : Nat → Prop) (start bound : Nat)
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

private theorem drainExitFromDispatch (r : Runner Original) (m issue : Nat)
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
        rw [rowEpoch]) window (fun m later => (sameRun m later).2.2.2) noExit mode (workers noExit)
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
  intro j afterStart until
  obtain ⟨same, draining, exactly, _⟩ := exactWindow j afterStart until
  exact ⟨same, draining, exactly⟩

#print axioms admittedDrainEventuallyConcludes

end Engine.V7.Contracts.Proofs.R9BSilent
