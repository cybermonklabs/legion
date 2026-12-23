import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R12a2.CloseCleanup

open Engine.V6 TimedFleet RuleRunner

def root : EscalationKey := ⟨0, 0⟩
def architect : Attempt := ⟨root, .architect, .running⟩
def reservation : Admission.Reservation := ⟨3, root, ⟨1, 0⟩, .needsGrant⟩
def releaseEvent : TimedFleet.Event := .base (.admission (.release 3))

def retired (s : RuleRunner.State) : RuleRunner.State :=
  { s with fleet := NativeTiming.retireOlder s.fleet 3 architect }

private def releasedFleet (s : RuleRunner.State) : TimedFleet.State :=
  let f := s.fleet.fleet
  let w := world s
  let cleared := { w with daemon := { w.daemon with slots := [] } }
  { s.fleet with fleet := { f with engine := { f.engine with world := cleared }, occupied := [] } }

def released (s : RuleRunner.State) : RuleRunner.State :=
  let t := releasedFleet s
  { s with fleet := t, native := s.native.captureFleet s.fleet releaseEvent t }

theorem releaseEdge {rules : Rules} {s : RuleRunner.State} {row : Issue}
    (parent : rules.parent = .original)
    (cfg : s.native.limits = some {}) (unattached : s.modeIssue = none) (ungapped : s.gap = none)
    (unbuffered : s.native.pendingInput = none) (found : (world s).dispatch.issues 0 = some row)
    (stale : row.key 0 ≠ root) (held : (fleet s).occupied = [reservation])
    (onlySlot : (world s).daemon.slots = [0]) :
    RuleRunner.Step rules s .daemon (.fleet releaseEvent) (released s) := by
  have edge : Admission.Step (fleet s).admission .daemon (.release 3)
      { (fleet s).admission with world := world (released s), occupied := [] } := by
    have move := Admission.Step.release (fleet s).admission reservation
      (by change reservation ∈ (fleet s).occupied; rw [held]; exact List.mem_cons_self ..)
      (.inr ⟨row, found, .inl stale⟩)
    simpa [released, releasedFleet, Fleet.State.admission, held, onlySlot, reservation, root] using move
  have move : TimedFleet.Step s.fleet .daemon releaseEvent (releasedFleet s) :=
    .base _ _ _ _ (.admission _ _ _ _ edge trivial trivial) trivial trivial
  refine .fleet _ (.native move) (by intro i attached; rw [unattached] at attached; cases attached)
    ungapped trivial (.inl parent) ?_ ?_
  · rw [Rules.permitsNativeFleet, cfg]
    exact ⟨by simp [Rules.allowsNormal, unbuffered], trivial⟩
  · rw [Rules.permitsDrainFleet, cfg]
    refine ⟨fun _ x known => ⟨x, known, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible

/-- Both terminal arms retire the same earlier architect through actual
reconciliation, then hand back the old reservation. No stop-feed label or
invented idle snapshot stands in for those two native edges. -/
theorem retireAndRelease {rules : Rules} {s : RuleRunner.State} {row : Issue}
    (parent : rules.parent = .original)
    (cfg : s.native.limits = some {}) (unattached : s.modeIssue = none) (ungapped : s.gap = none)
    (unbuffered : s.native.pendingInput = none) (found : (world s).dispatch.issues 0 = some row)
    (newer : 0 < row.row.basis.epoch) (running : (world s).daemon.attempts 3 = some architect)
    (held : (fleet s).occupied = [reservation]) (onlySlot : (world s).daemon.slots = [0]) :
    RuleRunner.Step rules s .daemon (.retireOlder 3) (retired s) ∧
    RuleRunner.Step rules (retired s) .daemon (.fleet releaseEvent) (released (retired s)) := by
  refine ⟨.retireOlder _ 3 architect row running found newer (by intro impossible; cases impossible), ?_⟩
  have stale : row.key 0 ≠ root := by
    intro same
    have epoch : row.row.basis.epoch = 0 := congrArg EscalationKey.epoch same
    omega
  exact releaseEdge parent cfg unattached ungapped unbuffered found stale held onlySlot

#print axioms root
#print axioms architect
#print axioms reservation
#print axioms releaseEvent
#print axioms retired
#print axioms released
#print axioms retireAndRelease
#print axioms releaseEdge

end Engine.V7.Contracts.Proofs.R12a2.CloseCleanup
