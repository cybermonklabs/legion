import Engine.Proofs.R12b.RetrySettlement
import Engine.Proofs.R12b.PrefixSplice

namespace Engine.V7.Proofs.R12b.RefusedRetryTrace

open Engine.V6 Contracts TimedFleet FairContinuation

noncomputable section

private def rules (v : RequestTransport.Variant) : Rules := { request := v }
private def grant : RuleRunner.RequestRef := .grant 3
private def terminal : RuleRunner.RequestRef := .terminal 4
private def grantReply : RuleRunner.ReplyPayload := .grant (.committed ⟨0, 2⟩)
private def stopReply : RuleRunner.ReplyPayload := .terminal .committed
private def parked (merge : OpaqueMerge.State) := RootShutdown.released (RetryTrace.requested merge)

private theorem stopQueued (merge : OpaqueMerge.State) (v : RequestTransport.Variant) :
    RetryTrace.Shutdown (rules v) (RetryTrace.requested merge) := by
  constructor
  · constructor <;> first | rfl | exact (fun h => by cases h) | exact ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩
  · exact List.mem_cons_self ..
  · show RuleRunner.DurableReply (parked merge) grant = some grantReply; rfl
  · show RuleRunner.DurableReply (parked merge) terminal = some stopReply; rfl
  · intro h; cases h
  · intro h; cases h
  · intro n before notApply
    rcases n with _ | _ | _ | _ | _ | later <;> first | exact (show True from trivial) | omega
  · exact Or.inr (Or.inr ⟨_, rfl, rfl⟩)

private def throughEnqueue (merge : OpaqueMerge.State) (v : RequestTransport.Variant) : Prefix (rules v) 14 :=
  let p := RetryTrace.lostPrefix merge v
  ⟨p.state, p.sender, p.owner, p.event, p.senderEvent, fun n before => p.valid n (by omega)⟩

private def throughStop (merge : OpaqueMerge.State) (v : RequestTransport.Variant) : Prefix (rules v) 25 :=
  appendPrefix (throughEnqueue merge v) (RetryTrace.suffix (stopQueued merge v)) rfl rfl

private def answerLabel : TimedFleet.Event := .base (.work (.answer 5))
private def rejectedFleet (merge : OpaqueMerge.State) : TimedFleet.State :=
  let s := parked merge
  s.fleet.afterBase (.work (.answer 5)) ((fleet s).applyWork ((fleet s).work.refuse 5 RetryTrace.duty))

private def rejected (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := parked merge
  let next := rejectedFleet merge
  { s with fleet := next, native := s.native.captureFleet s.fleet answerLabel next }

private theorem notReady (merge : OpaqueMerge.State) : ¬ RetryTrace.duty.effect.ready (world (parked merge)) := by
  rintro ⟨_, row, _, _, _, found, _, allowed, _, _⟩
  have exactRow : (world (parked merge)).dispatch.issues 0 = some RootShutdown.parked :=
    RootShutdown.stoppedRow (RetryTrace.requested merge)
  have same := Option.some.inj (found.symm.trans exactRow)
  subst row
  have incongruent := allowed.1
  cases incongruent

private theorem refuses (merge : OpaqueMerge.State) (v : RequestTransport.Variant) :
    RuleRunner.Step (rules v) (parked merge) .dispatch (.fleet answerLabel) (rejected merge) := by
  let s := parked merge
  let next := rejectedFleet merge
  have absent : ¬ RetryTrace.duty.effect.completed (world s) := by
    intro stored
    rcases stored with ⟨decided, _⟩
    cases decided
  have actual : TimedFleet.Step s.fleet .dispatch answerLabel next :=
    .base _ _ _ _ (.work s.fleet.fleet .dispatch (.answer 5) _
      (.refuse s.fleet.fleet.work 5 RetryTrace.duty rfl rfl (notReady merge) absent) trivial) trivial trivial
  have drains : (rules v).permitsDrainFleet s answerLabel next := by
    refine ⟨fun _ x row => ⟨x, row, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ captured
      cases kind <;> cases captured
    · rintro _ ⟨kind, _⟩ captured
      cases kind <;> try cases captured
      simp [NativeDrain.captureCommit, answerLabel, RetryTrace.duty] at captured
  exact .fleet _ (.native actual) (by intro _ h; cases h) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial⟩ drains

private def wired (merge : OpaqueMerge.State) : RuleRunner.State :=
  { rejected merge with request := some { id := 5, wire := some .preconditionFailed } }

def refusalReceipt (merge : OpaqueMerge.State) : RuleRunner.State :=
  { rejected merge with request := some { id := 5, receipt := some .preconditionFailed } }

private def receiptSuffix (merge : OpaqueMerge.State) (v : RequestTransport.Variant) : Prefix (rules v) 3 where
  state
    | 0 => parked merge
    | 1 => rejected merge
    | 2 => wired merge
    | _ => refusalReceipt merge
  sender := fun _ => (throughStop merge v).sender 25
  owner
    | 0 | 1 => .dispatch
    | _ => .daemon
  event
    | 0 => .fleet answerLabel
    | 1 => .request (.publish 5)
    | _ => .request (.receive 5)
  senderEvent := fun _ => none
  valid n before := by
    rcases n with _ | _ | _ | more
    · exact ⟨refuses merge v, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨.request _ rfl (.publish _ RetryTrace.duty .preconditionFailed rfl rfl rfl rfl rfl),
        rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨.request _ rfl (.receive _ .preconditionFailed rfl rfl), rfl, Or.inr (Or.inl trivial)⟩
    · omega

def refusedReplyPrefix (merge : OpaqueMerge.State) (v : RequestTransport.Variant) : Prefix (rules v) 28 :=
  appendPrefix (throughStop merge v) (receiptSuffix merge v) rfl rfl

theorem refusedReplyPrefixEnds (merge : OpaqueMerge.State) (v : RequestTransport.Variant) :
    (refusedReplyPrefix merge v).state 28 = refusalReceipt merge :=
  (appendPrefixEnd (throughStop merge v) (receiptSuffix merge v) _ _).1

/-- The selected rule can keep retrying an already received real refusal.
The move is a state-preserving retry, not an unselected clock stutter. -/
theorem retriesRecordedRefusal (merge : OpaqueMerge.State) :
    RuleRunner.Step (rules .removesRetryContract) (refusalReceipt merge) .daemon
      (.request (.retry 5)) (refusalReceipt merge) :=
  .request _ rfl (.retry _ 5 RetryTrace.duty rfl (Or.inr ⟨rfl, Or.inl ⟨rfl, rfl⟩⟩))

#print axioms refusedReplyPrefix
#print axioms refusedReplyPrefixEnds
#print axioms retriesRecordedRefusal

end

end Engine.V7.Proofs.R12b.RefusedRetryTrace
