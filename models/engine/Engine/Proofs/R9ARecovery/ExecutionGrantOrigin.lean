import Engine.Proofs.R9A.SentPendingProgress
import Engine.Proofs.R9AReady.Pending
import Engine.Proofs.R9ARecovery.GrantSettlement

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private abbrev execution (id : Nat) : NativeDrain.Addr := (.executionGrant, id)

private theorem captureCannotQueueUnsentGrant (d : NativeDrain.State) (f g : TimedFleet.State)
    (event : TimedFleet.Event) (issue id : Nat) (unsent : g.sent id = none) :
    NativeDrain.captureQueue d f g event issue (execution id) = none := by
  cases event <;> try rfl
  case send attempt =>
    by_cases same : id = attempt
    · subst attempt
      cases a : (NativeDrain.world f).daemon.attempts id <;>
        cases t : (d.rows issue).effects (.start, id) <;> simp [NativeDrain.captureQueue, a, t, unsent]
    · simp [NativeDrain.captureQueue, same]
  case base action =>
    cases action <;> try rfl
    case engine action =>
      cases action <;> try rfl
      case engine e => cases e <;> rfl
    case terminal action => cases action <;> rfl
    case admission action => cases action <;> rfl

private theorem handoverKeepsExecution (s : NativeDrain.State) (f : TimedFleet.State) (owner issue id : Nat)
    (target : OpaqueModeDrain.Mode) (epoch : Nat) :
    ((s.handoverGrants f owner target epoch).rows issue).effects (execution id) = (s.rows issue).effects (execution id) := by
  by_cases same : issue = owner
  · subst issue
    simp [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, execution]
  · simp [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, same]

private theorem attachedKeepsExecution (s : RuleRunner.NativeState) (f : TimedFleet.State)
    (owner query id : Nat) (mode : OpaqueModeDrain.State) (event : OpaqueModeDrain.Event) :
    ((s.afterAttachedMode f owner mode event).drain.rows query).effects (execution id) =
      (s.drain.rows query).effects (execution id) := by
  have handover : ((s.drain.switchAttachedGrants f owner mode event).rows query).effects (execution id) =
      (s.drain.rows query).effects (execution id) := by
    cases event <;> try rfl
    case finishSwitch => exact handoverKeepsExecution _ _ _ _ _ _ _
    case abortSwitch =>
      unfold NativeDrain.State.switchAttachedGrants
      cases mode.phase <;> first | rfl | exact handoverKeepsExecution _ _ _ _ _ _ _
  unfold RuleRunner.NativeState.afterAttachedMode
  split
  · unfold NativeDrain.State.followAttached
    split <;> exact handover
  · rfl

private theorem nativeKeepsExecution {d d' : NativeDrain.State} {f g : TimedFleet.State} {p event}
    (move : NativeDrain.Step d f p event d' g) (native : event.cutoverIssue.isSome = true) (issue id : Nat) :
    (d'.rows issue).effects (execution id) = (d.rows issue).effects (execution id) := by
  cases move <;> try rfl
  case fleet => cases native
  case finishSwitch | abortSwitch => exact handoverKeepsExecution _ _ _ _ _ _ _
  all_goals
    simp only [NativeDrain.State.setRows]
    split <;> rename_i same
    all_goals first | rfl | (rw [same] <;> rfl)

private theorem uncapturedKeepsExecution {s t : RuleRunner.State} {p event}
    (move : RuleRunner.Step Original s p event t) (uncaptured : event.capturedFleet = none) (issue id : Nat) :
    (t.native.drain.rows issue).effects (execution id) = (s.native.drain.rows issue).effects (execution id) := by
  cases move <;> try rfl
  case mode => exact attachedKeepsExecution _ _ _ _ _ _ _
  case drain =>
    expose_names
    exact nativeKeepsExecution move (by rw [identified]; rfl) issue id
  case gap =>
    cases ‹GapControls.Event› <;> try cases uncaptured <;> unfold RuleRunner.NativeState.captureGap <;> split <;> rfl
  case ingress => cases ‹RuleRunner.Ingress› <;> rfl
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> rfl
  all_goals cases uncaptured

/-- Only an actual send of the same session can create an execution grant.
Compare-and-set handover writes admission grants at a different address. -/
theorem executionGrantHasDurableSend (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (n issue id : Nat)
    (granted : ((r.state n).native.drain.rows issue).effects (execution id) ≠ none) :
    (timed (r.state n)).sent id = some () := by
  cases bit : (timed (r.state n)).sent id with
  | some token => cases token; rfl
  | none =>
    exfalso
    apply granted
    clear granted
    induction n with
    | zero =>
      obtain ⟨_, _, _, _, _, fresh⟩ := boot
      exact congrArg (fun s : RuleRunner.NativeState => (s.drain.rows issue).effects (execution id)) fresh
    | succ n prior =>
      have old : (timed (r.state n)).sent id = none := by
        cases saved : (timed (r.state n)).sent id with
        | none => rfl
        | some token =>
          cases token
          have kept := R9A.sentBitPersists r n id saved (n+1) (by omega)
          rw [bit] at kept
          cases kept
      have missing := prior old
      cases sender : r.senderEvent n with
      | some action => rw [((r.senderMoveAt n action).mp sender).2.1]; exact missing
      | none =>
        have actual := r.valid n
        rw [sender] at actual
        have move : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n+1)) := by
          simpa [Runner.policy] using actual.1
        cases seen : (r.event n).capturedFleet with
        | none => rw [uncapturedKeepsExecution move seen issue id]; exact missing
        | some event =>
          have cfg : (r.state n).native.limits.isSome = true := by rw [r.configurationIsImmutable, configured]; rfl
          rw [(move.captureEdge cfg seen).2.1]
          have cannotQueue := captureCannotQueueUnsentGrant (r.state n).native.drain (timed (r.state n))
            (timed (r.state (n+1))) event issue id bit
          change (NativeDrain.captureQueue _ _ _ _ issue (execution id)).orElse
            (fun _ => ((r.state n).native.drain.rows issue).effects (execution id)) = none
          rw [cannotQueue]
          exact missing

/-- A dispatch grant address is unblocked once the sent ticket has its
actual durable result, even if the drain has not yet marked either row. -/
theorem executionGrantEventuallyClearsPending (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (service : Temporal r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (n issue id : Nat)
    (granted : ((r.state n).native.drain.rows issue).effects (execution id) ≠ none) :
    ∃ settled ≥ n+1, ∀ m ≥ settled, NativeDrain.NoLiveStart (timed (r.state m)) issue (execution id) := by
  have sent := executionGrantHasDurableSend r boot limits configured n issue id granted
  by_cases done : (timed (r.state n)).results id ≠ none
  · exact ⟨n+1, Nat.le_refl _, fun m later => recordedResultClearsStartAndGrant r n id done m (by omega) issue .executionGrant⟩
  have unanswered : (timed (r.state n)).results id = none := Classical.byContradiction done
  cases held : (timed (r.state n)).starts id with
  | none => cases (R9A.unusedTicketNeverSent r boot n id held).symm.trans sent
  | some ticket =>
    obtain ⟨send, earlier, stored, sentAt⟩ := R9A.startSendOrigin r boot n id ticket sent held
    have pending := R9AReady.sentUnansweredIsPending r input boot causal configured send id ticket stored sentAt n
      (Nat.le_of_lt earlier) unanswered
    obtain ⟨k, later, wait, settled⟩ := R9A.sentPendingSettlesAtExactCut r input boot causal service configured n id ticket pending sent
    have durable := R9AReady.settlementWritesResult r input configured k id ticket wait (R9A.sentBitPersists r n id sent k later) settled
    exact ⟨k+1, by omega, fun m after => recordedResultClearsStartAndGrant r (k+1) id durable m after issue .executionGrant⟩

#print axioms executionGrantHasDurableSend
#print axioms executionGrantEventuallyClearsPending

end Engine.V7.Contracts.Proofs.R9ARecovery
