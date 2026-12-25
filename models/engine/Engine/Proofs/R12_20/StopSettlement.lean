import Engine.Proofs.R12_20.StopFork
import Engine.Proofs.R12b.BlockerFork

namespace Engine.V7.Proofs.R12_20

open Engine.V6 Contracts TimedFleet R12b

private abbrev root : EscalationKey := ⟨0, 0⟩
private abbrev slot : Admission.Reservation := ⟨3, root, ⟨1, 0⟩, .needsGrant⟩
def parentStopReceipt : StopReceipt := ⟨root, .architect 0, 1⟩
private abbrev releaseSlot : TimedFleet.Event := .base (.admission (.release 3))

def parentStopBuffered (s : RuleRunner.State) : RuleRunner.State :=
  { s with native := s.native.ingest s.fleet.now (.stopFeed parentStopReceipt) }

def parentStopRetired (s : RuleRunner.State) : RuleRunner.State :=
  let pending := parentStopBuffered s
  { pending with
    fleet := NativeTiming.applyStop pending.fleet parentStopReceipt
    native := { pending.native with pendingInput := none } }

def parentStopReleased (s : RuleRunner.State) : RuleRunner.State :=
  releasedState (parentStopRetired s) slot

/-- Both arms independently consume the same actual stop receipt and release
its original reservation, rather than ticking past runnable cleanup. -/
theorem settleParentStop {rules : Rules} (s : RuleRunner.State)
    (configured : s.native.limits = some {}) (pending : s.native.pendingInput = none)
    (attached : s.modeIssue = none) (ungapped : s.gap = none)
    (kept : rules.parent = .original) (admission : rules.admission ≠ .dropsStoppedSlotRelease)
    (held : slot ∈ (fleet s).occupied) (row : Issue)
    (found : (world s).dispatch.issues 0 = some row) (obsolete : row.key 0 ≠ root) :
    RuleRunner.Step rules s .daemon (.ingress (.stopFeed parentStopReceipt)) (parentStopBuffered s) ∧
    RuleRunner.Step rules (parentStopBuffered s) .daemon (.applyStop parentStopReceipt) (parentStopRetired s) ∧
    RuleRunner.Step rules (parentStopRetired s) .daemon (.fleet releaseSlot) (parentStopReleased s) := by
  refine ⟨.ingress _ _ pending, ?_, ?_⟩
  · have absent : (parentStopBuffered s).gap = none := ungapped
    have observed : rules.stopGap (parentStopBuffered s) = none := by simp [RuleRunner.Rules.stopGap, absent]
    have exactReceipt : rules.stopFromView (parentStopBuffered s) parentStopReceipt = parentStopReceipt := by
      simp [RuleRunner.Rules.stopFromView, observed]
    have edge := RuleRunner.Step.applyStop (rules := rules) (parentStopBuffered s) parentStopReceipt rfl
    simpa only [parentStopRetired, exactReceipt, observed, absent] using edge
  · let before := parentStopRetired s
    let after := parentStopReleased s
    have alive : slot ∈ (fleet before).occupied := held
    have recorded : (world before).dispatch.issues 0 = some row := found
    have raw : TimedFleet.Step before.fleet .daemon releaseSlot after.fleet :=
      .base _ _ _ _ (.admission _ _ _ _ (.release _ slot alive (Or.inr ⟨row, recorded, Or.inl obsolete⟩)) trivial trivial)
        trivial trivial
    have shape : before.native.limits = some {} := configured
    have quiet : before.native.pendingInput = none := rfl
    have noMode : before.modeIssue = none := attached
    have native : rules.permitsNativeFleet before releaseSlot after.fleet := by
      simp [RuleRunner.Rules.permitsNativeFleet, shape, RuleRunner.Rules.allowsNormal, quiet, admission]
    have drain : rules.permitsDrainFleet before releaseSlot after.fleet := by
      simp only [RuleRunner.Rules.permitsDrainFleet, shape]
      refine ⟨fun _ x shown => ⟨x, shown, rfl, rfl⟩, ?_, ?_⟩
      · rintro _ ⟨kind, id⟩ datum shown; cases kind <;> cases shown
      · rintro _ ⟨kind, id⟩ shown; cases kind <;> cases shown
    exact .fleet _ (.native raw) (by intro _ impossible; rw [noMode] at impossible; cases impossible)
      ungapped trivial (Or.inl kept) native drain

#print axioms settleParentStop

end Engine.V7.Proofs.R12_20
