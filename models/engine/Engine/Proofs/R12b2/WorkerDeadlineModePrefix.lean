import Engine.Proofs.R12b2.WorkerLaunch
import Engine.Proofs.R12b2.WorkerDeadlineRetire

namespace Engine.V7.Proofs.R12b2.WorkerDeadlineModePrefix

open Engine.V6 Contracts TimedFleet FairContinuation
open Contracts.Proofs.R12b2
open OpaqueModeDrain (Effect)

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def worker : Attempt := ⟨key, .worker, .running⟩

private def spent (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := (WorkerLaunch.runningPrefix merge).state 16
  let t := { s.fleet with now := s.fleet.now + 1 }
  { s with fleet := t, native := s.native.captureFleet s.fleet .tick t }

private theorem spend (merge : OpaqueMerge.State) :
    RuleRunner.Step Original ((WorkerLaunch.runningPrefix merge).state 16) .daemon (.fleet .tick) (spent merge) := by
  let s := (WorkerLaunch.runningPrefix merge).state 16
  let t := (spent merge).fleet
  have drain : Original.permitsDrainFleet s .tick t := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  exact .fleet s (.native (.tick _)) (by intro _ h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private def spentPrefix (merge : OpaqueMerge.State) : Prefix Original 17 :=
  appendNative (WorkerLaunch.runningPrefix merge) .daemon (.fleet .tick) (spent merge)
    (spend merge) (Or.inr (Or.inl trivial))

private noncomputable def afterDrain (s : RuleRunner.State) (e : NativeDrain.Event)
    (next : NativeDrain.State) (f : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := f
    native := { s.native with drain := next, dutyDrain := Original.afterNativeDutyDrain s 0 f e }
    gap := s.gap.map fun cursor => { cursor with published := cursor.published + 1 } }

private noncomputable def fenced (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := spent merge
  let d := (s.native.drain.freezeWorkers s.fleet 0 1).setControl 0 { phase := .draining .a2 .a1, epoch := 1 }
  afterDrain s (.fence 0 .a1) d (NativeDrain.reflect s.fleet 0 row .a2 1)

private theorem fence (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (spent merge) .dispatch (.drain (.fence 0 .a1)) (fenced merge) :=
  .drain _ rfl (.fence _ _ 0 row .a2 .a1 rfl (by decide : OpaqueModeDrain.Process.running ≠ .crashed)
    rfl rfl rfl (by decide : OpaqueModeDrain.Mode.a1 ≠ .a2)) (by intro _ h; cases h)
    (Or.inr (Or.inr (by decide : (none : Option IssueId) ≠ some 0))) trivial

private noncomputable def completed (s : RuleRunner.State) (addr : NativeDrain.Addr) : RuleRunner.State :=
  let d := s.native.drain.setRows 0 ((s.native.drain.rows 0).dispose addr .completed)
  afterDrain s (.complete 0 addr) d s.fleet

private theorem complete (s : RuleRunner.State) (a : NativeDrain.Addr) (effect : Effect)
    (inDrain : NativeDrain.InDrain s.native.drain s.fleet 0)
    (openRow : NativeDrain.Open s.native.drain 0 a effect)
    (stamp : (s.native.drain.rows 0).receipts a = some 0)
    (older : 0 < (s.native.drain.ledger s.fleet 0).epoch)
    (settled : s.native.drain.mayCompleteStart s.fleet 0 effect 0)
    (unattached : s.modeIssue = none) :
    RuleRunner.Step Original s .dispatch (.drain (.complete 0 a)) (completed s a) :=
  .drain _ rfl (.complete _ _ 0 a effect 0 inDrain openRow stamp older settled)
    (by intro _ h; rw [unattached] at h; cases h) (Or.inr (Or.inl rfl)) trivial

private noncomputable def addressed (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  match n with
  | 0 => fenced merge
  | 1 => completed (addressed merge 0) (.admissionGrant 0, 3)
  | 2 => completed (addressed merge 1) (.start, 3)
  | 3 => completed (addressed merge 2) (.executionGrant, 3)
  | 4 => completed (addressed merge 3) (.workDecision, 9)
  | 5 => completed (addressed merge 4) (.start, 7)
  | _ => completed (addressed merge 5) (.executionGrant, 7)

private theorem architectStartSettled (merge : OpaqueMerge.State) :
    let s := addressed merge 1
    s.native.drain.mayCompleteStart s.fleet 0 ⟨3, .start, .a2, 0⟩ 0 := by
  intro _
  exact ⟨rfl, ⟨key, .architect, 1⟩, .running 0, .running, rfl, rfl, rfl, rfl, (by decide), rfl⟩

private theorem workerStartSettled (merge : OpaqueMerge.State) :
    let s := addressed merge 4
    s.native.drain.mayCompleteStart s.fleet 0 ⟨7, .start, .a2, 0⟩ 0 := by
  intro _
  exact ⟨rfl, ⟨key, .worker, 1⟩, .running 0, .running, rfl, rfl, rfl, rfl, (by decide), rfl⟩

private noncomputable def drainedPrefix (merge : OpaqueMerge.State) : Prefix Original 24 :=
  let p18 := appendNative (spentPrefix merge) .dispatch (.drain (.fence 0 .a1)) (addressed merge 0)
    (fence merge) (Or.inr (Or.inl trivial))
  let p19 := appendNative p18 .dispatch (.drain (.complete 0 (.admissionGrant 0, 3))) (addressed merge 1)
    (complete _ _ ⟨3, .admissionGrant 0, .a2, 0⟩
      ⟨(by decide : OpaqueModeDrain.Process.running ≠ .crashed), .a2, .a1, rfl⟩
      ⟨rfl, rfl, rfl, by decide⟩ rfl (Nat.lt_succ_self 0)
      (by intro h; cases h) rfl) (Or.inr (Or.inl trivial))
  let p20 := appendNative p19 .dispatch (.drain (.complete 0 (.start, 3))) (addressed merge 2)
    (complete _ _ ⟨3, .start, .a2, 0⟩
      ⟨(by decide : OpaqueModeDrain.Process.running ≠ .crashed), .a2, .a1, rfl⟩
      ⟨rfl, rfl, rfl, by decide⟩ rfl (Nat.lt_succ_self 0)
      (architectStartSettled merge) rfl) (Or.inr (Or.inl trivial))
  let p21 := appendNative p20 .dispatch (.drain (.complete 0 (.executionGrant, 3))) (addressed merge 3)
    (complete _ _ ⟨3, .executionGrant, .a2, 0⟩
      ⟨(by decide : OpaqueModeDrain.Process.running ≠ .crashed), .a2, .a1, rfl⟩
      ⟨rfl, rfl, rfl, by decide⟩ rfl (Nat.lt_succ_self 0)
      (by intro h; cases h) rfl) (Or.inr (Or.inl trivial))
  let p22 := appendNative p21 .dispatch (.drain (.complete 0 (.workDecision, 9))) (addressed merge 4)
    (complete _ _ ⟨9, .workDecision, .a2, 0⟩
      ⟨(by decide : OpaqueModeDrain.Process.running ≠ .crashed), .a2, .a1, rfl⟩
      ⟨rfl, rfl, rfl, by decide⟩ rfl (Nat.lt_succ_self 0)
      (by intro h; cases h) rfl) (Or.inr (Or.inl trivial))
  let p23 := appendNative p22 .dispatch (.drain (.complete 0 (.start, 7))) (addressed merge 5)
    (complete _ _ ⟨7, .start, .a2, 0⟩
      ⟨(by decide : OpaqueModeDrain.Process.running ≠ .crashed), .a2, .a1, rfl⟩
      ⟨rfl, rfl, rfl, by decide⟩ rfl (Nat.lt_succ_self 0)
      (workerStartSettled merge) rfl) (Or.inr (Or.inl trivial))
  appendNative p23 .dispatch (.drain (.complete 0 (.executionGrant, 7))) (addressed merge 6)
    (complete _ _ ⟨7, .executionGrant, .a2, 0⟩
      ⟨(by decide : OpaqueModeDrain.Process.running ≠ .crashed), .a2, .a1, rfl⟩
      ⟨rfl, rfl, rfl, by decide⟩ rfl (Nat.lt_succ_self 0)
      (by intro h; cases h) rfl) (Or.inr (Or.inl trivial))

/-- The exact worker has filled its budget before the fence. All six
old-epoch effect receipts have a concrete disposition. -/
theorem spentAtFence (merge : OpaqueMerge.State) :
    let p := drainedPrefix merge
    (world (p.state 17)).daemon.attempts 7 = some worker ∧
    (p.state 17).native.spent 7 = 1 ∧
    (p.state 17).native.limits = some {} ∧
    ((p.state 24).native.drain.rows 0).dispositions (.start, 7) = some .completed :=
  ⟨rfl, rfl, rfl, rfl⟩

#print axioms spentAtFence

end Engine.V7.Proofs.R12b2.WorkerDeadlineModePrefix
