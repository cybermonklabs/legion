import Engine.Proofs.R9.PendingDrainHistory
import Engine.Proofs.R9.WorkingLegacy
import Engine.Proofs.R9.WorkingMode
import Engine.Proofs.R9.WakeSelected
import Engine.Proofs.R9ADelivery.InitialDrain

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private theorem nativeFenceDifferent {s t : NativeDrain.State} {f g : TimedFleet.State} {p issue old target}
    (step : NativeDrain.Step s f p (.fence issue target) t g)
    (before : (s.ledger f issue).phase = .active old) : target ≠ old := by
  cases step
  expose_names
  have same := OpaqueModeDrain.Phase.active.inj (active.symm.trans before)
  subst old
  exact different

private theorem opaqueFenceDifferent {s t : OpaqueModeDrain.State} {p old target}
    (step : OpaqueModeDrain.Step .original s p (.fence target) t)
    (before : s.phase = .active old) : target ≠ old := by
  cases step
  expose_names
  have same := OpaqueModeDrain.Phase.active.inj (active.symm.trans before)
  subst old
  exact different

private theorem attachedFenceDifferent {s t : RuleRunner.State} {p issue old target limits}
    (step : RuleRunner.Step Original s p (.mode (.fence target)) t)
    (configured : s.native.limits = some limits) (bound : s.modeIssue = some issue)
    (before : (s.native.drain.ledger s.fleet issue).phase = .active old) : target ≠ old := by
  have agrees := step.attachedControlAgreesAtPhaseEdge configured bound rfl
  have activeMode := agrees.1.symm.trans before
  cases step
  exact opaqueFenceDifferent (by assumption) activeMode

theorem actualFenceDifferent (r : Runner Original) {limits : Limits}
    {n issue epoch : Nat} {old target : Mode}
    (configured : (r.state n).native.limits = some limits) (fenced : IssueFenceAt r issue epoch n old target) :
    target ≠ old := by
  rcases fenced.2.2 with plain | ⟨bound, attached⟩
  · exact nativeFenceDifferent (r.nativeStepAt n _ plain (by intro _ h; cases h)).drainEffect fenced.1
  · have step := r.nativeStepAt n _ attached (by intro _ h; cases h)
    have pinned : r.policy n = Original := by simp [Runner.policy]
    rw [pinned] at step
    exact attachedFenceDifferent step configured bound fenced.1

#print axioms actualFenceDifferent

/-- The configured wake's own pending start is an uncovered typed effect
until it settles. Its first mode departure, if any, is an exact A2 drain;
no compare-and-set can install another decider before this ticket ends. -/
theorem pendingWakeEndsInNativeModeOrExactDrain (r : Runner Original) (boot : Boots r) {limits : Limits}
    (config : (r.state 0).native.limits = some limits) (initial wake k id ask : Nat)
    (key : EscalationKey) (ticket : StartClock) (actual : ExactNativeWake r initial wake key ask)
    (later : wake + 1 ≤ k) (notReplaced : ¬ IssueReplaced r (k + 1) key)
    (atWake : (timed (r.state (wake + 1))).pending id ticket) (before : (timed (r.state k)).pending id ticket)
    (belongs : ticket.key = key) :
    RuleRunner.nativeDeciderOwns (r.state (k + 1)).native.drain (timed (r.state (k + 1))) key ∨
      IssueDrainPhase (r.state (k + 1)) key.issue .a2 .a1 := by
  obtain ⟨birth, earlier, written⟩ := R9A.startTicketOrigin r boot (wake + 1) id ticket atWake.1
  have pendingAt := pendingSinceWrite r boot birth k id ticket written before
  have noConclusion (j : Nat) (after : wake + 1 ≤ j) (through : j ≤ k) (generation : Nat) :
      ¬ Ownership.Concludes (r.state j) (r.event j) key.issue generation := by
    intro chosen
    obtain ⟨epoch, old, target, abort, exact, _⟩ := actualConclusion r boot config j key.issue generation chosen
    apply pendingTicketPreventsCutover r boot config j id epoch ticket (pendingAt j (by omega) through) old target abort
    simpa only [belongs] using exact
  obtain ⟨seen, registered, _⟩ := actual
  have configured (j : Nat) := (r.configurationIsImmutable j).trans config
  have owns := selectedWakeKeepsOwnership r wake key ask seen limits (configured wake) registered
  obtain ⟨_, _, _, _, _, row, found, rowKey, active⟩ := registered
  have dispatch := (selectedWakeKeepsDebtAndReader r wake key.issue seen).2.1
  have wakeRow : (world (r.state (wake + 1))).dispatch.issues key.issue = some row := by rwa [dispatch]
  have wakeCurrent : (timed (r.state (wake + 1))).current key := ⟨row, wakeRow, rowKey, active⟩
  have current := currentAcrossUnreplacedRun r (wake + 1) (k + 1) key (by omega) wakeCurrent notReplaced
  have activeOwns (m : Nat) (after : wake + 1 ≤ m) (through : m ≤ k + 1) (owner : Mode)
      (phase : ((r.state m).native.drain.ledger (timed (r.state m)) key.issue).phase = .active owner) :
      RuleRunner.nativeDeciderOwns (r.state m).native.drain (timed (r.state m)) key := by
    have modeAt (j : Nat) (lower : wake + 1 ≤ j) (upper : j ≤ m) (x : Issue)
        (known : (world (r.state j)).dispatch.issues key.issue = some x) : x.modeEpoch = row.modeEpoch := by
      apply Classical.byContradiction
      intro drifted
      obtain ⟨fence, later, earlierFence, _, marker | conclusion⟩ :=
        firstOwnedModeExit r config (wake + 1) j key row x lower owns wakeCurrent (current j lower (by omega))
          wakeRow known drifted
      · obtain ⟨native, epoch, target, event⟩ := marker
        have step := R9ADelivery.fenceStartsAndAdvances (r := r) (fence := fence) (issue := key.issue)
          (configured fence) (owner := .a2) (target := target) (epoch := row.modeEpoch) ⟨native, epoch, event⟩
        have kept := Outbox.keepsDrainingThrough r limits config (fence + 1) key.issue (row.modeEpoch + 1)
          .a2 target step.1 step.2 m (by omega) (by
            intro t lo hi exit
            obtain ⟨generation, chosen⟩ := exitConcludes exit
            exact noConclusion t (by omega) (by omega) generation chosen)
        cases phase.symm.trans kept.1
      · obtain ⟨generation, chosen⟩ := conclusion
        exact noConclusion fence later (by omega) generation chosen
    exact R9A.boundedModeEpochKeepsNativeOwnership r config (wake + 1) m key row.modeEpoch owns
      (fun j lower upper => current j lower (by omega)) modeAt m after (Nat.le_refl _)
  cases state : ((r.state (k + 1)).native.drain.ledger (timed (r.state (k + 1))) key.issue).phase with
  | active owner => exact Or.inl (activeOwns (k + 1) (by omega) (Nat.le_refl _) owner state)
  | draining owner target =>
    obtain ⟨fence, epoch, inside, marker, through⟩ :=
      R9ADelivery.initialDrainingCutHasExactFence r boot config (k + 1) key.issue owner target state
    have afterWake : wake + 1 ≤ fence := by
      apply Classical.byContradiction
      intro prior
      obtain ⟨_, _, _, _, activeAtWake, _⟩ := owns
      cases activeAtWake.symm.trans (through (wake + 1) (by omega) (by omega)).1
    have nativeBefore := activeOwns fence afterWake (by omega) owner marker.1
    obtain ⟨_, _, _, _, wasNative, _⟩ := nativeBefore
    have ownerEq := OpaqueModeDrain.Phase.active.inj (marker.1.symm.trans wasNative)
    subst owner
    have different := actualFenceDifferent r (configured fence) marker
    cases target with
    | a1 => exact Or.inr state
    | a2 => exact (different rfl).elim

#print axioms pendingWakeEndsInNativeModeOrExactDrain

end Engine.V7.Contracts.Proofs.R9
