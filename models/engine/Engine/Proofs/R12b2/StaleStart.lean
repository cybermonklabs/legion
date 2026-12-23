import Engine.Proofs.R12b2.ModeControl
import Engine.NativeDrainControls

namespace Engine.V7.Proofs.R12b2

open Engine.V6 Contracts

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def fencedRow : Issue := { row with modeEpoch := 1 }
private def attempt : Attempt := ⟨key, .architect, .pending⟩
private def ticket : TimedFleet.StartClock := ⟨key, .architect, 1⟩
private def intent : OpaqueModeDrain.Effect := ⟨3, .start, .a2, 0⟩

private def before (merge : OpaqueMerge.State) : RuleRunner.State := RuleRunner.grantLaunchState merge 5

private def fenced (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := before merge
  { s with fleet := NativeDrain.reflect s.fleet 0 row .a2 1,
    native := { s.native with drain := s.native.drain.setControl 0 { phase := .draining .a2 .a1, epoch := 1 } },
    gap := s.gap.map fun cursor => { cursor with published := cursor.published + 1 } }

private def sent (merge : OpaqueMerge.State) : TimedFleet.State :=
  let s := fenced merge
  let w := world s
  { s.fleet with fleet := { s.fleet.fleet with engine := { s.fleet.fleet.engine with world := {
    w with daemon := { w.daemon with runtimeOutbox := put w.daemon.runtimeOutbox 3 (some key) } } } },
    sent := put s.fleet.sent 3 (some ()) }

private theorem fence (rules : Rules) (merge : OpaqueMerge.State) :
    RuleRunner.Step rules (before merge) .dispatch (.drain (.fence 0 .a1)) (fenced merge) := by
  let s := before merge
  have underlying : NativeDrain.Step s.native.drain s.fleet .dispatch (.fence 0 .a1)
      (fenced merge).native.drain (fenced merge).fleet :=
    .fence _ _ 0 row .a2 .a1 rfl (by decide) rfl rfl rfl (by decide)
  exact .drain s rfl underlying (by intro i h; cases h) (Or.inr (Or.inr (by decide)))

private theorem actualSend (merge : OpaqueMerge.State) :
    TimedFleet.Step (fenced merge).fleet .daemon (.send 3) (sent merge) :=
  .send _ _ ticket _ ⟨rfl, rfl, rfl⟩ (.engine _ _ _ _ (.engine _ _ _ _
    (.sendStart _ 3 attempt fencedRow rfl rfl rfl rfl) rfl) trivial ⟨0, rfl⟩)

private theorem launchPrefix (merge : OpaqueMerge.State) (n : Nat) (within : n ≤ 5) :
    RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (RuleRunner.grantLaunchState merge n) := by
  induction n with
  | zero => exact .initial
  | succ n ih => exact .next (ih (by omega)) (RuleRunner.grantLaunchStep merge n (by omega))

/-- Boot makes a real .a2 start intent. A native fence keeps the durable old
stamp and the daemon intent, but the composed original must reject the send. -/
theorem bootedStaleStartGrantQueue (merge : OpaqueMerge.State) :
    ∃ cut : RuleRunner.State, ∃ after : TimedFleet.State,
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) cut ∧
      cut.native.limits = some {} ∧
      (cut.native.drain.rows 0).effects (.start, 3) = some intent ∧
      (world cut).dispatch.issues 0 = some fencedRow ∧ intent.epoch < fencedRow.modeEpoch ∧
      TimedFleet.Step cut.fleet .daemon (.send 3) after ∧
      NativeDrain.captureCommit cut.fleet after (.send 3) 0 (.start, 3) = true ∧
      NativeDrain.captureQueue cut.native.drain cut.fleet after (.send 3) 0 (.executionGrant, 3) =
        some { intent with kind := .executionGrant } ∧
      ¬ cut.native.drain.permitsFleet cut.fleet (.send 3) after .original := by
  refine ⟨fenced merge, sent merge, .next (launchPrefix merge 5 (by decide)) (fence Original merge),
    rfl, rfl, rfl, by decide, actualSend merge, rfl, rfl, ?_⟩
  intro gate
  exact staleStartBlockedByGrantQueue (effect := intent) (row := fencedRow) rfl rfl rfl (by decide) rfl
    (fun address entry capture => (gate.2.1 0 address entry capture).2.2)

#print axioms bootedStaleStartGrantQueue

end Engine.V7.Proofs.R12b2
