import Engine.Proofs.R9ARecovery.DecisionEffect
import Engine.Proofs.R9.R9C

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private def TerminalRows (s : Fleet.State) (id : Nat) : Prop :=
  s.finalRequests id = none → s.finalReplies id = none

private def TerminalRowsNext (s t : Fleet.State) (id : Nat) : Prop :=
  TerminalRows t id ∧ (s.finalRequests id = none → t.finalReplies id = none)

private theorem terminalPutKeeps {s t : TerminalState} {p e}
    (move : TerminalStep s p e t) (id : Nat)
    (good : s.outbox id = none → s.replies id = none) :
    (t.outbox id = none → t.replies id = none) ∧ (s.outbox id = none → t.replies id = none) := by
  cases move <;> try exact ⟨good, good⟩
  case submit =>
    rename_i wrote req fresh authorized
    refine ⟨?_, good⟩
    intro missing
    by_cases same : id = wrote
    · subst id
      simp [put] at missing
    · exact good (by simpa [put, same] using missing)
  case accept =>
    rename_i wrote req after sent pending committed
    have noReply (missing : s.outbox id = none) : put s.replies wrote (some .committed) id = none := by
      by_cases same : id = wrote
      · subst id
        rw [missing] at sent
        cases sent
      · simpa [put, same] using good missing
    exact ⟨noReply, noReply⟩
  case refuse =>
    rename_i wrote req sent pending notReady
    have noReply (missing : s.outbox id = none) : put s.replies wrote (some .refused) id = none := by
      by_cases same : id = wrote
      · subst id
        rw [missing] at sent
        cases sent
      · simpa [put, same] using good missing
    exact ⟨noReply, noReply⟩

private theorem fleetKeepsTerminalRows {s t : Fleet.State} {p e} (move : Fleet.Step s p e t)
    (id : Nat) (good : TerminalRows s id) : TerminalRowsNext s t id := by
  cases move <;> try exact ⟨good, good⟩
  exact terminalPutKeeps (s := s.terminal) (‹TerminalStep _ _ _ _›) id good

private theorem timedKeepsTerminalRows {s t : TimedFleet.State} {p e} (move : TimedFleet.Step s p e t)
    (id : Nat) (good : TerminalRows s.fleet id) : TerminalRowsNext s.fleet t.fleet id :=
  fleetKeepsTerminalRows (TimedFleet.projectsFleet move) id good

private theorem observedKeepsTerminalRows {s t : TimedFleet.State} {e}
    (move : AdmissionControls.DispatchObservation s e t) (id : Nat) (good : TerminalRows s.fleet id) :
    TerminalRowsNext s.fleet t.fleet id := by
  cases move <;> exact ⟨good, good⟩

private theorem finalizationKeepsTerminalRows {flag s t f g p event}
    (move : NativeFinalization.StepWith flag s f p event t g) (id : Nat) (good : TerminalRows f.fleet id) :
    TerminalRowsNext f.fleet g.fleet id := by
  cases move <;> try exact ⟨good, good⟩
  · unfold NativeFinalization.observeOpenFleet
    split <;> exact ⟨good, good⟩
  · unfold NativeFinalization.recordFleet
    split <;> exact ⟨good, good⟩

private theorem dutyKeepsTerminalRows {s t f g z z' p e} (move : NativeDuties.Step s f z p e t g z')
    (id : Nat) (good : TerminalRows f.fleet id) : TerminalRowsNext f.fleet g.fleet id := by
  cases move <;> try exact ⟨good, good⟩
  case delivery => cases ‹NativeDuties.Duty› <;> exact ⟨good, good⟩
  case finalized =>
    have frame := finalizationKeepsTerminalRows (‹NativeFinalization.Step _ _ _ _ _ _›) id good
    exact frame

private theorem nativeKeepsTerminalRows {s t : RuleRunner.State} {p event}
    (move : RuleRunner.Step Original s p event t) (id : Nat) (good : TerminalRows (fleet s) id) :
    TerminalRowsNext (fleet s) (fleet t) id := by
  cases move <;> try exact ⟨good, good⟩
  case fleet => exact timedKeepsTerminalRows (Audit.originalStep (by assumption)) id good
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedKeepsTerminalRows (by assumption) id good
    | exact observedKeepsTerminalRows (by assumption) id good
    | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with native | ⟨_, observed⟩
    · exact timedKeepsTerminalRows native id good
    · exact observedKeepsTerminalRows observed id good
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
    | exact timedKeepsTerminalRows (by assumption) id good
    | exact ⟨good, good⟩
    | contradiction
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first
    | exact timedKeepsTerminalRows (by assumption) id good
    | exact ⟨good, good⟩
    | (cases ‹Option Nat› <;> exact ⟨good, good⟩)
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> simp only [RuleRunner.Rules.afterWorkerClock] <;> exact ⟨good, good⟩
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact ⟨good, good⟩
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> first
    | exact dutyKeepsTerminalRows (by assumption) id good
    | exact ⟨good, good⟩
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨_, same⟩
    · exact finalizationKeepsTerminalRows actual id good
    · rw [same]
      exact ⟨good, good⟩
  case duties => exact dutyKeepsTerminalRows (by assumption) id good
  case finalization => exact finalizationKeepsTerminalRows (by assumption) id good
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedKeepsTerminalRows (Audit.originalStep (by assumption)) id good
    · exact ⟨good, good⟩
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *

private theorem noReplyWithoutRequest (r : Runner Original) (boot : Boots r) (n id : Nat) :
    TerminalRows (fleet (r.state n)) id := by
  induction n with
  | zero =>
    obtain ⟨_, _, _, initial⟩ := boot.1
    have same := congrArg TimedFleet.State.fleet initial
    change TerminalRows (r.state 0).fleet.fleet id
    rw [same]
    exact fun _ => rfl
  | succ n ih =>
    have valid := r.valid n
    cases tag : r.senderEvent n with
    | none =>
      rw [tag] at valid
      have move : RuleRunner.Step (r.policy n) (r.state n) (r.owner n) (r.event n) (r.state (n+1)) := valid.1
      have original : r.policy n = Original := by simp [Runner.policy]
      rw [original] at move
      exact (nativeKeepsTerminalRows move id ih).1
    | some action =>
      rw [((r.senderMoveAt n action).mp tag).2.1]
      exact ih

/-- An original terminal action's first request write has the exact payload
and cannot borrow an already recorded reply. -/
theorem freshTerminalIntentIsPending (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (n issue id : Nat) (intent : (project r input).actionIntent n issue (.terminal id)) :
    ∃ req, (fleet (r.state (n+1))).finalRequests id = some req ∧ req.key.issue = issue ∧
      (fleet (r.state (n+1))).finalReplies id = none := by
  change (fleet (r.state n)).finalRequests id = none ∧
    ∃ req, (fleet (r.state (n+1))).finalRequests id = some req ∧ req.key.issue = issue at intent
  obtain ⟨empty, req, stored, scope⟩ := intent
  -- A reply can be written only for a request already present at the edge.
  have initial := noReplyWithoutRequest r boot n id empty
  exact ⟨req, stored, scope, by
    have valid := r.valid n
    cases tag : r.senderEvent n with
    | none =>
      rw [tag] at valid
      have move : RuleRunner.Step (r.policy n) (r.state n) (r.owner n) (r.event n) (r.state (n+1)) := valid.1
      have original : r.policy n = Original := by simp [Runner.policy]
      rw [original] at move
      exact (nativeKeepsTerminalRows move id (noReplyWithoutRequest r boot n id)).2 empty
    | some action =>
      rw [((r.senderMoveAt n action).mp tag).2.1]
      exact initial⟩

#print axioms freshTerminalIntentIsPending

theorem terminalIntentReceivesDisposition (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (terminal : r9C r) (n issue id : Nat) (intent : (project r input).actionIntent n issue (.terminal id)) :
    ∃ m ≥ n, ∃ result, DispositionAt r (project r input) (n+1) m issue (.terminal id) result := by
  obtain ⟨req, stored, scope, waiting⟩ := freshTerminalIntentIsPending r input boot n issue id intent
  obtain ⟨m, later, result⟩ :=
    pendingTerminalIntentHasDisposition r input terminal (n+1) id issue req stored waiting scope
  exact ⟨m, by omega, result⟩

#print axioms terminalIntentReceivesDisposition

/-- The terminal part of RecoveryRecords uses the certified exact reply
contract, not an additional assumption about an available reply. -/
theorem certifiedTerminalIntentReceivesDisposition (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (fair : Temporal r)
    (n issue id : Nat) (intent : (project r input).actionIntent n issue (.terminal id)) :
    ∃ m ≥ n, ∃ result, DispositionAt r (project r input) (n+1) m issue (.terminal id) result := by
  have terminal := R9.certifiedR9C r input boot causal ⟨fair.2.1, fair.2.2.1⟩
  exact terminalIntentReceivesDisposition r input boot terminal n issue id intent

#print axioms certifiedTerminalIntentReceivesDisposition

end Engine.V7.Contracts.Proofs.R9ARecovery
