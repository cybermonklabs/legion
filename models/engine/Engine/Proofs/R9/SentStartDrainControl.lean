import Engine.Contracts
import Engine.NativeDrainControls

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet OpaqueModeDrain

noncomputable section

private def key : EscalationKey := ⟨0, 0⟩
private def ticket : StartClock := ⟨key, .architect, 1⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private abbrev startAddr : NativeDrain.Addr := (.start, 3)
private abbrev readyAddr : NativeDrain.Addr := (.executionGrant, 3)
private abbrev grantAddr : NativeDrain.Addr := (.admissionGrant 0, 3)
private def sent (merge : OpaqueMerge.State) := RuleRunner.grantLaunchState merge 6

private noncomputable def fenced (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := sent merge
  let f := NativeDrain.reflect s.fleet 0 row .a2 1
  { s with fleet := f, native := { s.native with
      drain := (s.native.drain.freezeWorkers s.fleet 0 1).setControl 0 { phase := .draining .a2 .a1, epoch := 1 }
      dutyDrain := Original.afterNativeDutyDrain s 0 f (.fence 0 .a1) } }

private theorem fenceAfterSend (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (sent merge) .dispatch (.drain (.fence 0 .a1)) (fenced merge) :=
  .drain _ rfl (.fence _ _ 0 row .a2 .a1 rfl (by intro h; cases h) rfl rfl rfl (by decide))
    (by intro i h; cases h) (Or.inr (Or.inr (by intro h; cases h))) trivial

private def dispose (s : RuleRunner.State) (a : NativeDrain.Addr) (d : Disposition) : RuleRunner.State :=
  { s with native := { s.native with drain := s.native.drain.setRows 0 ((s.native.drain.rows 0).dispose a d) } }

private theorem completeLaunch (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (fenced merge) .dispatch (.drain (.complete 0 startAddr))
      (dispose (fenced merge) startAddr .completed) :=
  .drain _ rfl (.complete _ _ 0 startAddr ⟨3, .start, .a2, 0⟩ 0
    ⟨by decide, .a2, .a1, rfl⟩ ⟨rfl, rfl, rfl, by decide⟩ rfl (by decide))
    (by intro i h; cases h) (Or.inr (Or.inl rfl)) trivial

private def startCompleted (merge : OpaqueMerge.State) := dispose (fenced merge) startAddr .completed

private theorem cancelUnconsumedGrant (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (startCompleted merge) .dispatch (.drain (.cancel 0 readyAddr))
      (dispose (startCompleted merge) readyAddr .cancelled) :=
  .drain _ rfl (.cancel _ _ 0 readyAddr ⟨3, .executionGrant, .a2, 0⟩
    ⟨by decide, .a2, .a1, rfl⟩ ⟨⟨rfl, rfl, rfl, by decide⟩, rfl⟩
    (by intro h; cases h) (by intro generation h; cases h))
    (by intro i h; cases h) (Or.inr (Or.inl rfl)) trivial

private def readyCancelled (merge : OpaqueMerge.State) := dispose (startCompleted merge) readyAddr .cancelled

private theorem completeAdmissionGrant (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (readyCancelled merge) .dispatch (.drain (.complete 0 grantAddr))
      (dispose (readyCancelled merge) grantAddr .completed) :=
  .drain _ rfl (.complete _ _ 0 grantAddr ⟨3, .admissionGrant 0, .a2, 0⟩ 0
    ⟨by decide, .a2, .a1, rfl⟩ ⟨rfl, rfl, rfl, by decide⟩ rfl (by decide))
    (by intro i h; cases h) (Or.inr (Or.inl rfl)) trivial

/-- An original path from empty boot records the start's disposition as
completed even though the exact sent architect ticket still awaits a result.
The separate unconsumed execution grant is cancelled by its own handler. -/
theorem sentStartCompletesWithNoTicketResult (merge : OpaqueMerge.State) :
    ∃ s t, RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) s ∧
      RuleRunner.Step Original s .dispatch (.drain (.complete 0 startAddr)) t ∧
      (s.native.drain.rows 0).receipts startAddr = some 0 ∧
      (t.native.drain.rows 0).dispositions startAddr = some .completed ∧
      (timed s).pending 3 ticket ∧ (timed t).pending 3 ticket ∧ (timed t).sent 3 = some () ∧
      ∃ u v, RuleRunner.Step Original t .dispatch (.drain (.cancel 0 readyAddr)) u ∧
        RuleRunner.Step Original u .dispatch (.drain (.complete 0 grantAddr)) v ∧
        (timed v).pending 3 ticket := by
  have prefix (n : Nat) (bound : n ≤ 6) :
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (RuleRunner.grantLaunchState merge n) := by
    induction n with
    | zero => exact .initial
    | succ n previous => exact .next (previous (by omega)) (RuleRunner.grantLaunchStep merge n (by omega))
  exact ⟨_, _, (prefix 6 (by decide)).next (fenceAfterSend merge), completeLaunch merge, rfl, rfl,
    ⟨rfl, rfl, rfl⟩, ⟨rfl, rfl, rfl⟩, rfl, _, _, cancelUnconsumedGrant merge, completeAdmissionGrant merge,
    ⟨rfl, rfl, rfl⟩⟩

#print axioms sentStartCompletesWithNoTicketResult

end Engine.V7.Contracts.Proofs.R9
