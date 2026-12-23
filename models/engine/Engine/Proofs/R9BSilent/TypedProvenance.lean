import Engine.Proofs.R9BSilent.TypedWindow
import Engine.Proofs.R9BSilent.LegacyCutHistory

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private def TypedOrigin (s : NativeDutyDrain.State) : Prop :=
  ∀ i epoch duty, s.snapshots (i, epoch, duty) = none → s.legacyWorkerCuts (i, epoch, duty) = none →
    s.proposals (i, epoch, duty) = none ∧
    s.dispositions (i, epoch, duty) = none ∧ s.successors (i, epoch, duty) = none

private theorem fenceKeepsTypedOrigin (s : NativeDutyDrain.State) (f : TimedFleet.State)
    (owner epoch : Nat) (old : Mode) (before : TypedOrigin s) : TypedOrigin (s.fence f owner old epoch) := by
  cases old with
  | a1 =>
    intro i scope duty snapshot legacy
    apply before i scope duty snapshot
    by_cases same : i = owner ∧ scope = epoch
    · cases saved : s.legacyWorkerCuts (i, scope, duty) with
      | none => rfl
      | some row =>
        obtain ⟨a, b⟩ := same
        subst i scope
        simp [NativeDutyDrain.State.fence, saved] at legacy
    · simpa [NativeDutyDrain.State.fence, same] using legacy
  | a2 =>
    intro i scope duty missing legacy
    by_cases same : i = owner ∧ scope = epoch
    · obtain ⟨a,b⟩ := same
      subst i scope
      cases eligible : NativeDutyDrain.eligible f owner duty with
      | none => exact before owner epoch duty (by simpa [NativeDutyDrain.State.fence, eligible] using missing) legacy
      | some debt => simp [NativeDutyDrain.State.fence, eligible] at missing
    · exact before i scope duty (by simpa [NativeDutyDrain.State.fence, same] using missing) legacy

private theorem concludeKeepsTypedOrigin (s : NativeDutyDrain.State) (f : TimedFleet.State)
    (owner epoch installed : Nat) (old target : Mode) (before : TypedOrigin s) :
    TypedOrigin (s.conclude f owner old epoch target installed) := by
  intro i scope duty missing legacy
  obtain ⟨noProposal, noFinal, noSuccessor⟩ := before i scope duty missing legacy
  by_cases same : i = owner ∧ scope = epoch
  · obtain ⟨a,b⟩ := same
    subst i scope
    cases old with
    | a2 =>
      have unresolved := NativeDutyDrain.State.resolveWithoutProposal (f := f) noFinal noProposal
      simp [NativeDutyDrain.State.conclude, noProposal, noFinal, noSuccessor, unresolved]
    | a1 =>
      cases duty with
      | work id =>
        change s.legacyWorkerCuts (owner, epoch, .work id) = none at legacy
        simp [NativeDutyDrain.State.conclude, noProposal, noFinal, noSuccessor]
        constructor
        · change ((s.legacyWorkerCuts (owner, epoch, .work id)).bind _) = none
          rw [legacy]
          rfl
        · intro result actual
          change ((s.legacyWorkerCuts (owner, epoch, .work id)).bind _) = some result at actual
          rw [legacy] at actual
          cases actual
      | refusal _ | parent _ =>
        simp [NativeDutyDrain.State.conclude, noProposal, noFinal, noSuccessor]
        exact ⟨rfl, by intro _ impossible; cases impossible⟩
  · simp [NativeDutyDrain.State.conclude, same, noProposal, noFinal, noSuccessor]

private theorem installedKeepsTypedOrigin (s t : NativeDutyDrain.State) (f : TimedFleet.State)
    (issue fence installed : Nat) (origin : TypedOrigin t) :
    TypedOrigin (s.installWorkerNudges t f issue fence installed) := origin

private theorem phaseChangeKeepsTypedOrigin (s : RuleRunner.State) (i epoch : Nat)
    (phase : OpaqueModeDrain.Phase) (action : Option (Option Mode)) (before : TypedOrigin s.native.dutyDrain) :
    TypedOrigin (Original.afterDutyDrain s i phase epoch action) := by
  unfold RuleRunner.Rules.afterDutyDrain
  split
  · exact before
  · cases phase with
    | active old =>
      cases action with
      | none => exact before
      | some action => cases action <;> first | exact before | exact fenceKeepsTypedOrigin _ _ _ _ _ before
    | draining old target =>
      cases action with
      | none => exact before
      | some action => cases action <;>
          exact installedKeepsTypedOrigin _ _ _ _ _ _ (concludeKeepsTypedOrigin _ _ _ _ _ _ _ before)

private theorem recordKeepsTypedOrigin {s : RuleRunner.State} {i epoch duty record}
    (frozen : s.native.dutyDrain.growingCuts (i, epoch) = none)
    (allowed : s.dutyDrainMayRecord i epoch duty record) (before : TypedOrigin s.native.dutyDrain) :
    TypedOrigin (s.native.dutyDrain.record i epoch duty record) := by
  intro issue stamp picked missing noLegacy
  by_cases same : (issue, stamp, picked) = (i, epoch, duty)
  · obtain ⟨a, rest⟩ := Prod.mk.inj same
    obtain ⟨b, c⟩ := Prod.mk.inj rest
    subst issue stamp picked
    have absent : s.native.dutyDrain.snapshots (i, epoch, duty) = none := by
      cases kind : record.conclusion <;> simpa [NativeDutyDrain.State.record, kind] using missing
    obtain ⟨_, _, _, _, _, _, ⟨_, first⟩ | ⟨prior, found, _⟩⟩ := allowed
    · have emptyCut := (NativeDutyDrain.State.frozenCut (f := s.fleet) (duty := duty) frozen).trans absent
      have someCut : ∃ debt, s.native.dutyDrain.cut s.fleet i .a2 epoch duty = some debt := by
        cases first <;> exact ⟨_, by assumption⟩
      obtain ⟨d, present⟩ := someCut
      rw [emptyCut] at present
      cases present
    · have legacy : s.native.dutyDrain.legacyWorkerCuts (i, epoch, duty) = none := by
        cases kind : record.conclusion <;> simpa [NativeDutyDrain.State.record, kind] using noLegacy
      rw [(before i epoch duty absent legacy).1] at found
      cases found
  · have absent : s.native.dutyDrain.snapshots (issue, stamp, picked) = none := by
      cases kind : record.conclusion <;> simpa [NativeDutyDrain.State.record, kind] using missing
    have legacy : s.native.dutyDrain.legacyWorkerCuts (issue, stamp, picked) = none := by
      cases kind : record.conclusion <;> simpa [NativeDutyDrain.State.record, kind] using noLegacy
    have old := before issue stamp picked absent legacy
    cases kind : record.conclusion <;> simpa [NativeDutyDrain.State.record, kind, put, same] using old


private theorem nativeFrame {s t : RuleRunner.State} {p event}
    (move : RuleRunner.Step Original s p event t)
    (frozen : ∀ i epoch, s.native.dutyDrain.growingCuts (i, epoch) = none)
    (before : TypedOrigin s.native.dutyDrain) : TypedOrigin t.native.dutyDrain := by
  cases move <;> try exact before
  case mode =>
    cases ‹OpaqueModeDrain.Event› <;> first | exact before | exact phaseChangeKeepsTypedOrigin _ _ _ _ _ before
  case drain =>
    expose_names
    cases e <;> try exact before
    case fence | finishSwitch | abortSwitch => exact phaseChangeKeepsTypedOrigin _ _ _ _ _ before
    case transfer =>
      cases move
      cases identified
      simp [RuleRunner.Rules.afterNativeDutyDrain, NativeDutyDrain.State.inherit] <;> split <;> exact before
    case cancelWorkerReservation owner attempt source successor =>
      cases move
      cases identified
      cases successor <;> cases stamp : source.nudge <;>
        simp [RuleRunner.Rules.afterNativeDutyDrain, NativeDutyDrain.State.inherit,
          NativeDutyDrain.State.seedWorkerNudge, stamp] <;> first | exact before | (split <;> exact before)
  case dutyDrain => exact recordKeepsTypedOrigin (frozen _ _) (by assumption) before
  case gap =>
    unfold RuleRunner.NativeState.captureGap
    split
    · exact before
    · cases ‹GapControls.Event› <;> exact before
  case ingress => cases ‹RuleRunner.Ingress› <;> exact before
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact before

private theorem bootedTypedOrigin (r : Runner Original) (boot : Boots r) (n : Nat) :
    TypedOrigin (r.state n).native.dutyDrain := by
  induction n with
  | zero =>
    obtain ⟨_, _, _, _, _, blank⟩ := boot
    rw [blank]
    exact fun _ _ _ _ _ => ⟨rfl, rfl, rfl⟩
  | succ n prior =>
    cases sender : r.senderEvent n with
    | some a => rwa [((r.senderMoveAt n a).mp sender).2.1]
    | none =>
      have valid := r.valid n
      rw [sender] at valid
      have move : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n+1)) :=
        by simpa only [Runner.policy, ite_self] using valid.1
      exact nativeFrame move (bootedTypedCutIsFrozen r boot n) prior

/-- A final row must have either a native snapshot or an inherited legacy
cut. An address with neither cannot have an existing successor. -/
theorem typedRowsRequireSnapshot (r : Runner Original) (boot : Boots r) (n i epoch : Nat) (duty : NativeDuties.Duty)
    (absent : (r.state n).native.dutyDrain.snapshots (i, epoch, duty) = none)
    (notLegacy : (r.state n).native.dutyDrain.legacyWorkerCuts (i, epoch, duty) = none) :
    (r.state n).native.dutyDrain.proposals (i, epoch, duty) = none ∧
    (r.state n).native.dutyDrain.dispositions (i, epoch, duty) = none ∧
    (r.state n).native.dutyDrain.successors (i, epoch, duty) = none :=
  bootedTypedOrigin r boot n i epoch duty absent notLegacy

private theorem otherConclusionKeepsSuccessor (s : RuleRunner.State) (owner issue generation epoch : Nat)
    (phase : OpaqueModeDrain.Phase) (conclusion : Option (Option Mode)) (duty : NativeDuties.Duty)
    (other : issue ≠ owner) :
    (Original.afterDutyDrain s owner phase generation conclusion).successors (issue, epoch, duty) =
      s.native.dutyDrain.successors (issue, epoch, duty) := by
  unfold RuleRunner.Rules.afterDutyDrain
  split
  · rfl
  · cases phase with
    | active old => cases old <;> cases conclusion <;> first | rfl | (rename_i a; cases a <;> rfl)
    | draining old target =>
      cases old <;> cases conclusion <;> try rfl
      all_goals
        rename_i a
        cases a <;> simp [NativeDutyDrain.State.installWorkerNudges, NativeDutyDrain.State.conclude, other]

private theorem withoutConclusionKeepsSuccessor {s t : RuleRunner.State} {p event}
    (move : RuleRunner.Step Original s p event t) (query epoch : Nat) (duty : NativeDuties.Duty)
    (noExit : ¬ Outbox.DrainExitLabel s event query) :
    t.native.dutyDrain.successors (query, epoch, duty) = s.native.dutyDrain.successors (query, epoch, duty) := by
  cases move <;> try rfl
  case mode =>
    expose_names
    cases e <;> try rfl
    case fence =>
      cases move
      expose_names
      cases old <;> simp [RuleRunner.Rules.afterAttachedDutyDrain, RuleRunner.Rules.afterDutyDrain, active] <;>
        split <;> rfl
    case finishSwitch generation target =>
      have other : query ≠ issue := fun same =>
        noExit (Or.inr (Or.inr ⟨same.symm ▸ bound, Or.inl ⟨generation, target, rfl⟩⟩))
      exact otherConclusionKeepsSuccessor _ _ _ _ _ _ _ _ other
    case abortSwitch generation =>
      have other : query ≠ issue := fun same =>
        noExit (Or.inr (Or.inr ⟨same.symm ▸ bound, Or.inr ⟨generation, rfl⟩⟩))
      exact otherConclusionKeepsSuccessor _ _ _ _ _ _ _ _ other
  case drain =>
    expose_names
    cases e <;> try rfl
    case fence =>
      cases move
      expose_names
      cases identified
      cases old <;> simp [RuleRunner.Rules.afterNativeDutyDrain, RuleRunner.Rules.afterDutyDrain, active] <;>
        split <;> rfl
    case finishSwitch owner generation target =>
      cases identified
      have other : query ≠ issue := fun same =>
        noExit (Or.inl ⟨generation, target, congrArg (fun x => RuleRunner.Event.drain (.finishSwitch x generation target)) same.symm⟩)
      exact otherConclusionKeepsSuccessor _ _ _ _ _ _ _ _ other
    case abortSwitch owner generation =>
      cases identified
      have other : query ≠ issue := fun same =>
        noExit (Or.inr (Or.inl ⟨generation, congrArg (fun x => RuleRunner.Event.drain (.abortSwitch x generation)) same.symm⟩))
      exact otherConclusionKeepsSuccessor _ _ _ _ _ _ _ _ other
    case transfer =>
      cases move
      cases identified
      simp [RuleRunner.Rules.afterNativeDutyDrain, NativeDutyDrain.State.inherit] <;> split <;> rfl
    case cancelWorkerReservation owner attempt source successor =>
      cases move
      cases identified
      cases successor <;> cases stamp : source.nudge <;>
        simp [RuleRunner.Rules.afterNativeDutyDrain, NativeDutyDrain.State.inherit,
          NativeDutyDrain.State.seedWorkerNudge, stamp] <;> split <;> rfl
  case dutyDrain => expose_names; cases conclusion : disposition.conclusion <;> simp [NativeDutyDrain.State.record, conclusion]
  case gap =>
    unfold RuleRunner.NativeState.captureGap
    split
    · rfl
    · cases ‹GapControls.Event› <;> rfl
  case ingress => cases ‹RuleRunner.Ingress› <;> rfl
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> rfl

/-- Only an actual compare-and-set for the addressed issue can add a typed
successor. Other issues' conclusions, boots and dispositions leave it alone. -/
theorem typedSuccessorStaysBeforeConclusion (r : Runner Original) (n m issue epoch : Nat)
    (duty : NativeDuties.Duty) (later : n ≤ m)
    (noExit : ∀ k, n ≤ k → k < m → ¬ Outbox.DrainExitLabel (r.state k) (r.event k) issue) :
    (r.state m).native.dutyDrain.successors (issue, epoch, duty) =
      (r.state n).native.dutyDrain.successors (issue, epoch, duty) := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  revert noExit
  induction k with
  | zero => intro _; rfl
  | succ k prior =>
    intro excludes
    have before := prior (fun j lower upper => excludes j lower (by omega))
    change (r.state (n+k+1)).native.dutyDrain.successors (issue, epoch, duty) = _
    cases transport : r.senderEvent (n+k) with
    | some a => rwa [((r.senderMoveAt (n+k) a).mp transport).2.1]
    | none =>
      have valid := r.valid (n+k)
      rw [transport] at valid
      have move : RuleRunner.Step Original (r.state (n+k)) (r.owner (n+k))
          (r.event (n+k)) (r.state (n+k+1)) := by simpa only [Runner.policy, ite_self] using valid.1
      exact (withoutConclusionKeepsSuccessor move issue epoch duty (excludes _ (by omega) (by omega))).trans before

#print axioms typedSuccessorStaysBeforeConclusion

/-- A new fence epoch has no inherited final row, and cannot have an
installed typed successor before the exact issue's compare-and-set. -/
theorem freshFenceHasNoSuccessorBeforeConclusion (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : ∀ n, (r.state n).native.limits = some limits)
    (fence m issue epoch : Nat) (duty : NativeDuties.Duty) (row : Issue)
    (seen : (world (r.state fence)).dispatch.issues issue = some row)
    (stamp : row.modeEpoch = epoch) (later : fence ≤ m)
    (noExit : ∀ k, fence ≤ k → k < m → ¬ Outbox.DrainExitLabel (r.state k) (r.event k) issue) :
    (r.state m).native.dutyDrain.successors (issue, epoch, duty) = none := by
  have empty := Outbox.typedRowsBeforeOldEpoch r boot limits configured fence issue epoch (by
    intro other found
    have same := Option.some.inj (found.symm.trans seen)
    subst other
    rw [stamp]
    exact Nat.le_refl _)
  have notLegacy : (r.state fence).native.dutyDrain.legacyWorkerCuts (issue, epoch, duty) = none := by
    cases legacy : (r.state fence).native.dutyDrain.legacyWorkerCuts (issue, epoch, duty) with
    | none => rfl
    | some record =>
      obtain ⟨old, found, older⟩ :=
        legacyCutHasOlderModeEpoch r boot limits (configured 0) fence issue epoch duty record legacy
      have same := Option.some.inj (found.symm.trans seen)
      subst old
      rw [stamp] at older
      exact (Nat.lt_irrefl _ older).elim
  have noPrior := (typedRowsRequireSnapshot r boot fence issue epoch duty (empty duty).1 notLegacy).2.2
  exact (typedSuccessorStaysBeforeConclusion r fence m issue epoch duty later noExit).trans noPrior

#print axioms freshFenceHasNoSuccessorBeforeConclusion
#print axioms typedRowsRequireSnapshot

end Engine.V7.Contracts.Proofs.R9BSilent
