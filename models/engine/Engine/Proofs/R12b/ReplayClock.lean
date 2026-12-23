import Engine.Proofs.R12b.ReplayMailbox

noncomputable section

namespace Engine.V7.Proofs.R12b.ReplayTrace

open Engine.V6 Contracts TimedFleet

def settledAt (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  let s := commonSettlement merge
  { s with fleet := { s.fleet with now := n } }

private theorem noWorkerMetering (merge : OpaqueMerge.State) (n : Nat) :
    NativeTiming.meters (settledAt merge n).fleet (settledAt merge n).native.spent (n + 1) =
      (settledAt merge n).native.spent := by
  funext id
  unfold NativeTiming.meters
  have found : (NativeDrain.world (settledAt merge n).fleet).daemon.attempts id =
      if id = 3 then some ⟨key, .architect, .ended⟩ else none := settledAttemptTable merge id
  change (settledAt merge n).native.spent id +
      (match (NativeDrain.world (settledAt merge n).fleet).daemon.attempts id with
       | some ⟨_, .worker, .running⟩ => n + 1 - n
       | _ => 0) = _
  rw [found]
  by_cases same : id = 3 <;> simp [same]

private theorem tickDrainFrame (s : RuleRunner.State) (next : TimedFleet.State) :
    s.native.drain.afterFleet s.fleet .tick next = s.native.drain := by
  have queue (i : IssueId) (a : NativeDrain.Addr) :
      NativeDrain.captureQueue s.native.drain s.fleet next .tick i a = none := by
    rcases a with ⟨kind, id⟩
    cases kind <;> rfl
  have commit (i : IssueId) (a : NativeDrain.Addr) :
      NativeDrain.captureCommit s.fleet next .tick i a = false := by
    rcases a with ⟨kind, id⟩
    cases kind <;> rfl
  exact NativeDrain.afterFleetUnchanged (fun i addr => ⟨queue i addr, commit i addr⟩)

set_option maxHeartbeats 1000000 in
/-- Closing the old attempt leaves a tracked daemon that can continue its
actual configured clock without injecting a new sender or authority input. -/
theorem settledClockEdge (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) :
    ComposedStep (gapRules (selectedGap faulty)) (settledAt merge n) mailboxSettled .daemon
      (.gap (.fleet .tick)) none (settledAt merge (n + 1)) mailboxSettled := by
  let s := settledAt merge n
  let f := (settledAt merge (n + 1)).fleet
  let cursor := (commonSettlement merge).gap.getD (GapControls.initial s.fleet).cursor
  let src := cursor.withFleet s.fleet
  let dst := src.afterFleet .daemon f
  have clock : TimedFleet.Step s.fleet .daemon .tick f := .tick _
  have tracked : s.gap = some cursor := rfl
  have online : cursor.connected = true := rfl
  have move : GapControls.Step (selectedGap faulty) src .daemon (.fleet .tick) dst :=
    .native src clock (Or.inr online) (Or.inl trivial)
  have drain : (gapRules (selectedGap faulty)).permitsDrainGap s (.fleet .tick) f := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, id⟩ effect captured
      cases kind <;> cases captured
    · rintro _ ⟨kind, id⟩ consumed
      cases kind <;> cases consumed
  have frame : s.native.captureGap s.fleet (.fleet .tick) f = s.native := by
    have configured : s.native.limits = some {} := rfl
    have passed : f.now = n + 1 := rfl
    have noQueue : s.native.pendingRelease = none := rfl
    have drains := tickDrainFrame s f
    have meter := noWorkerMetering merge n
    change NativeTiming.meters s.fleet s.native.spent (n + 1) = s.native.spent at meter
    simp only [RuleRunner.NativeState.captureGap, configured, RuleRunner.NativeState.captureFleet,
      RuleRunner.NativeState.afterFleet, NativeDuties.State.captureFleet,
      RuleRunner.NativeState.captureReleasePendingTick, RuleRunner.NativeState.captureReleaseDebtTick,
      NativeChoice.observesFleet, RuleRunner.NativeState.captureWorkerEndTick, Bool.and_false,
      Bool.false_eq_true, ite_false, drains, passed, meter, noQueue]
    all_goals
      change { s.native with pendingRelease := none } = s.native
      generalize s.native = checkpoint at noQueue ⊢
      cases checkpoint
      cases noQueue
      rfl
  have mode : s.keepsModeAt (.gap (.fleet .tick)) f := by
    intro _ impossible
    cases impossible
  have native : (gapRules (selectedGap faulty)).permitsNativeGap s (.fleet .tick) f := by
    have limits : s.native.limits = some {} := rfl
    have buffered : s.native.pendingInput = none := rfl
    simp [RuleRunner.Rules.permitsNativeGap, RuleRunner.Rules.permitsNativeFleet, limits,
      RuleRunner.Rules.allowsNormal, buffered]
  have actual := RuleRunner.Step.gap (rules := gapRules (selectedGap faulty)) (p := .daemon)
    (e := .fleet .tick) (t := dst) (cursor := cursor) s tracked move mode (Or.inl rfl) native drain
  have edge : RuleRunner.Step (gapRules (selectedGap faulty)) s .daemon (.gap (.fleet .tick)) {
      s with
      fleet := f
      gap := some cursor
      native := s.native.captureGap s.fleet (.fleet .tick) f } := actual
  have equal : {
      s with
      fleet := f
      gap := some cursor
      native := s.native.captureGap s.fleet (.fleet .tick) f } = settledAt merge (n + 1) := by
    rw [frame] <;> rfl
  exact ⟨equal ▸ edge, rfl, Or.inr (Or.inl trivial)⟩

#print axioms settledClockEdge

end Engine.V7.Proofs.R12b.ReplayTrace
