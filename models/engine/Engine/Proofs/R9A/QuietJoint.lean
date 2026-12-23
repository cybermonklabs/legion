import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private theorem sameProcess {s t : NativeDrain.State} {f g : TimedFleet.State} {issue : IssueId}
    (same : s.control issue = t.control issue) :
    (s.ledger f issue).process = (t.ledger g issue).process := by
  unfold NativeDrain.State.ledger
  simp only [same]
  cases t.control issue with
  | some _ => rfl
  | none =>
    cases (NativeDrain.world f).dispatch.issues issue <;>
      cases (NativeDrain.world g).dispatch.issues issue <;> rfl

private theorem afterCaptureControl (s : RuleRunner.NativeState) (f g : TimedFleet.State)
    (e : TimedFleet.Event) : (s.captureFleet f e g).drain.control = s.drain.control := by
  unfold RuleRunner.NativeState.captureFleet
  split <;> rfl

private theorem urgentKeepsJoint {s t : RuleRunner.State} {p e buffer}
    (step : RuleRunner.Step Original s p e t) (handles : RuleRunner.NativeUrgency.handles buffer e)
    (online : ∀ c, s.gap = some c → c.connected = true) (issue : IssueId) :
    t.native.pendingInput = none ∧ (∀ c, t.gap = some c → c.connected = true) ∧
      (t.native.drain.ledger t.fleet issue).process = (s.native.drain.ledger s.fleet issue).process ∧
      (fleet t).release = (fleet s).release := by
  cases buffer with
  | ready id =>
    rcases handles with rfl | rfl | rfl <;> cases step <;> refine ⟨rfl, online, sameProcess ?_, ?_⟩
    all_goals first
    | rfl
    | exact congrFun (afterCaptureControl _ _ _ _) issue
    | unfold NativeTiming.acceptReady; split <;> rfl
  | stopFeed receipt =>
    change e = .applyStop receipt at handles
    subst e
    have kept : Original.stopGap s = s.gap := by
      unfold RuleRunner.Rules.stopGap
      cases tracked : s.gap with
      | none => rfl
      | some cursor => simp [online cursor tracked]
    cases step
    exact ⟨rfl, by simpa only [kept] using online, sameProcess rfl, rfl⟩

/-- Handling an already-buffered input takes one edge but does not lose
reconnect or drain availability. The engine still has to recheck the
specific launch guards at the resulting quiet sample. -/
theorem quietJointWithRelease (r : Runner Original) {limits : Limits} (n : Nat) (issue : IssueId)
    (configured : (r.state n).native.limits = some limits)
    (online : ∀ c, (r.state n).gap = some c → c.connected = true)
    (live : ((r.state n).native.drain.ledger (timed (r.state n)) issue).process ≠ .crashed) :
    ∃ m, n ≤ m ∧ m ≤ n + 1 ∧ (r.state m).native.pendingInput = none ∧
      (∀ c, (r.state m).gap = some c → c.connected = true) ∧
      ((r.state m).native.drain.ledger (timed (r.state m)) issue).process ≠ .crashed ∧
      (fleet (r.state m)).release = (fleet (r.state n)).release := by
  cases waiting : (r.state n).native.pendingInput with
  | none => exact ⟨n, Nat.le_refl _, Nat.le_succ _, waiting, online, live, rfl⟩
  | some buffer =>
    have handling := r.originalHandlesBuffered n configured waiting
    have step := r.nativeStepAt n (r.event n) rfl (by
      intro action bad
      rw [bad] at handling
      cases buffer with
      | ready id => rcases handling with impossible | impossible | impossible <;> cases impossible
      | stopFeed receipt => cases handling)
    have original : r.policy n = Original := by simp [Runner.policy]
    rw [original] at step
    obtain ⟨quiet, connected, same, release⟩ := urgentKeepsJoint step handling online issue
    exact ⟨n + 1, Nat.le_succ _, Nat.le_refl _, quiet, connected, (fun down => live (same.symm.trans down)), release⟩

theorem quietJointSample (r : Runner Original) {limits : Limits} (n : Nat) (issue : IssueId)
    (configured : (r.state n).native.limits = some limits)
    (online : ∀ c, (r.state n).gap = some c → c.connected = true)
    (live : ((r.state n).native.drain.ledger (timed (r.state n)) issue).process ≠ .crashed) :
    ∃ m, n ≤ m ∧ m ≤ n + 1 ∧ (r.state m).native.pendingInput = none ∧
      (∀ c, (r.state m).gap = some c → c.connected = true) ∧
      ((r.state m).native.drain.ledger (timed (r.state m)) issue).process ≠ .crashed := by
  obtain ⟨m, later, soon, quiet, connected, process, _⟩ := quietJointWithRelease r n issue configured online live
  exact ⟨m, later, soon, quiet, connected, process⟩

#print axioms quietJointWithRelease
#print axioms quietJointSample

end Engine.V7.Contracts.Proofs.R9A
