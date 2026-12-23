import Engine.Proofs.Outbox.GrantActiveReply
import Engine.Proofs.Outbox.LiveQuiet
import Engine.Proofs.R9.OutboxQuiet

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

def GrantAnswerOffered (r : Runner Original) (n id : Nat) : Prop :=
  ∃ e t, timedEvent e = some (.base (.admission (.reply id))) ∧
    RuleRunner.Step (r.policy n) (r.state n) .dispatch e t ∧ RuleRunner.NativeUrgency.permits (r.policy n) (r.state n) e

/-- Once every later quiet cut can commit, the entire intervening interval
keeps the original todo row and exact unanswered reservation, not merely
the chosen quiet samples. -/
theorem successfulQuietTailKeepsTodoSlot (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : ∀ n, (r.state n).native.limits = some limits) (n id tail : Nat) (res : Admission.Reservation)
    (sent : (fleet (r.state n)).grants id = some res) (route : res.route = .needsGrant)
    (unanswered : ∀ j ≥ tail, (fleet (r.state j)).grantReplies id = none)
    (commits : ∀ j ≥ tail, (r.state j).native.pendingInput = none →
      ∃ grant, ((fleet (r.state j)).admission.answer res).1 = .committed grant) :
    ∀ j ≥ n, NativeDrain.HeldPendingGrant (timed (r.state j)) res.key.issue id ∧
      ∃ row, (world (r.state j)).dispatch.issues res.key.issue = some row ∧ row.row.status = .todo := by
  intro j later
  obtain ⟨m, after, quiet⟩ := R9.nextQuietSample r limits (max j tail) configured
  have jToM : j ≤ m := Nat.le_trans (Nat.le_max_left _ _) after
  have tailToM : tail ≤ m := Nat.le_trans (Nat.le_max_right _ _) after
  obtain ⟨grant, success⟩ := commits m tailToM quiet
  have saved := (R9.canonicalRequestsPersist r n).1 id res sent m (Nat.le_trans later jToM)
  obtain ⟨source, _, _, _, fresh, _, _, held, todo⟩ := successfulPendingGrantHistory r boot m id res grant
    saved route (unanswered m tailToM) success
  have sourceBefore : source < n := by
    apply Classical.byContradiction
    intro late
    have still := (R9.canonicalRequestsPersist r n).1 id res sent source (by omega)
    rw [fresh] at still
    cases still
  exact ⟨held j (by omega) jToM, todo j (by omega) jToM⟩

private theorem cutoverNeedsQuiet (r : Runner Original) (n issue : Nat)
    (configured : (r.state n).native.limits = some limits)
    (exit : DrainExitLabel (r.state n) (r.event n) issue) : (r.state n).native.pendingInput = none := by
  cases waiting : (r.state n).native.pendingInput with
  | none => rfl
  | some buf =>
    have urgent := r.originalHandlesBuffered n configured waiting
    rcases exit with ⟨_, _, selected⟩ | ⟨_, selected⟩ | ⟨_, ⟨_, _, selected⟩ | ⟨_, selected⟩⟩ <;>
      (rw [selected] at urgent; cases buf <;> simp [RuleRunner.NativeUrgency.handles] at urgent)

/-- If the exact grant has no legal answer after this cut, then a later quiet
live sample must be draining. A real finish or abort would install a live
active window without buffering a new input, making that answer legal. -/
theorem unavailableGrantStaysDraining (r : Runner Original) (boot : Boots r) (service : DispatchService r)
    (limits : Limits) (configured : ∀ n, (r.state n).native.limits = some limits)
    (n id k : Nat) (later : n ≤ k) (res : Admission.Reservation)
    (sent : (fleet (r.state n)).grants id = some res) (route : res.route = .needsGrant)
    (unanswered : ∀ m ≥ k, (fleet (r.state m)).grantReplies id = none)
    (absent : ∀ m ≥ k, ¬ GrantAnswerOffered r m id) :
    ∃ begin ≥ k, ∃ old target epoch,
      (∀ m ≥ begin, ¬ DrainExitLabel (r.state m) (r.event m) res.key.issue) ∧
      (∀ m ≥ begin, NativeDrain.HeldPendingGrant (timed (r.state m)) res.key.issue id ∧
        ∃ x, (world (r.state m)).dispatch.issues res.key.issue = some x ∧ x.row.status = .todo) ∧
      (∀ m ≥ begin, ((r.state m).native.drain.ledger (timed (r.state m)) res.key.issue).phase = .draining old target ∧
        ((r.state m).native.drain.ledger (timed (r.state m)) res.key.issue).epoch = epoch) := by
  have saved := (R9.canonicalRequestsPersist r n).1 id res sent
  have anchored := R9.bootedOutboxMode r boot (.grant id res) n sent
  have keeps : ∀ m ≥ n, (r.state m).keepsMode (r.state m).fleet := R9.modeFramePersists r n anchored
  obtain ⟨tail, start, commits⟩ := R9.quietGrantMustBeCommitIfUnanswered r boot service k id res (saved k later) route unanswered
  have activeIsImpossible (m : Nat) (after : tail ≤ m) (quiet : (r.state m).native.pendingInput = none)
      (active : ∃ mode, ((r.state m).native.drain.ledger (timed (r.state m)) res.key.issue).phase = .active mode)
      (live : ((r.state m).native.drain.ledger (timed (r.state m)) res.key.issue).process ≠ .crashed) : False := by
    obtain ⟨grant, success⟩ := commits m after quiet
    have past := Nat.le_trans start after
    exact absent m past (successfulGrantEnabledAtActiveCut r boot limits (configured 0) m id res grant
      (saved m (Nat.le_trans later past)) route (unanswered m past) success quiet active live)
  have noExit (m : Nat) (after : tail ≤ m) : ¬ DrainExitLabel (r.state m) (r.event m) res.key.issue := by
    intro selected
    obtain ⟨generation, tag⟩ := exitHasInstalledEpoch selected
    obtain ⟨mode, actual⟩ := Ownership.certifiedConclusionAt r m res.key.issue generation (configured m) tag
    exact activeIsImpossible (m+1) (Nat.le_trans after (Nat.le_succ m))
      (actual.installed.2.2.2.trans (cutoverNeedsQuiet r m res.key.issue (configured m) selected))
      ⟨mode, actual.installed.1⟩ actual.installed.2.2.1
  obtain ⟨begin, starts, quiet, live⟩ := quietLiveIssueRecurs r boot service limits configured tail res.key.issue
    (fun m past => keeps m (Nat.le_trans later (Nat.le_trans start past)))
  cases phase : ((r.state begin).native.drain.ledger (timed (r.state begin)) res.key.issue).phase with
  | active mode => exact (activeIsImpossible begin starts quiet ⟨mode, phase⟩ live).elim
  | draining old target =>
    refine ⟨begin, Nat.le_trans start starts, old, target,
      ((r.state begin).native.drain.ledger (timed (r.state begin)) res.key.issue).epoch,
      (fun m past => noExit m (Nat.le_trans starts past)), ?_, ?_⟩
    · intro m past
      exact successfulQuietTailKeepsTodoSlot r boot limits configured n id tail res sent route
        (fun j after => unanswered j (Nat.le_trans start after)) commits m
        (Nat.le_trans later (Nat.le_trans start (Nat.le_trans starts past)))
    · exact keepsDrainingUntilConclusion r limits (configured 0) begin res.key.issue _ old target phase rfl
        (fun m past => noExit m (Nat.le_trans starts past))

#print axioms successfulQuietTailKeepsTodoSlot
#print axioms unavailableGrantStaysDraining

end Engine.V7.Contracts.Proofs.Outbox
