import Engine.Proofs.Outbox.WorkRows
import Engine.Proofs.R9.GrantHandoverFrames

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet

private theorem missingReportDoesNotCapture {f t : TimedFleet.State} {event : TimedFleet.Event} {issue id : Nat}
    (missing : (NativeDrain.world t).dispatch.recordedReports id = none) :
    NativeDrain.captureCommit f t event issue (.reportAcceptance, id) = false := by
  cases event <;> try rfl
  case base action =>
    cases action <;> try rfl
    case engine action =>
      cases action <;> try rfl
      all_goals cases ‹Engine.V6.Event› <;> rfl
    case work action =>
      cases action <;> try rfl
      case answer => simp [NativeDrain.captureCommit, missing]
    case admission action => cases action <;> rfl
    case terminal action => cases action <;> rfl

private theorem missingDecisionDoesNotCapture {f t : TimedFleet.State} {event : TimedFleet.Event} {issue id : Nat}
    (missing : (NativeDrain.world t).dispatch.decided id = none) :
    NativeDrain.captureCommit f t event issue (.workDecision, id) = false := by
  cases event <;> try rfl
  case base action =>
    cases action <;> try rfl
    case engine action =>
      cases action <;> try rfl
      all_goals cases ‹Engine.V6.Event› <;> rfl
    case work action =>
      cases action <;> try rfl
      case answer transport =>
        unfold NativeDrain.captureCommit
        dsimp only
        split
        · simp [missing]
        · rfl
    case admission action => cases action <;> rfl
    case terminal action => cases action <;> rfl

private theorem afterAttachedReceipts (s : RuleRunner.NativeState) (f : TimedFleet.State) (owner issue : IssueId)
    (next : OpaqueModeDrain.State) (event : OpaqueModeDrain.Event) :
    ((s.afterAttachedMode f owner next event).drain.rows issue).receipts = (s.drain.rows issue).receipts := by
  unfold RuleRunner.NativeState.afterAttachedMode
  split
  · unfold NativeDrain.State.followAttached
    split <;> exact R9.switchAttachedKeepsReceipts _ _ _ _ _ _
  · rfl

private theorem drainKeepsReceipts {s t : NativeDrain.State} {f g p e owner}
    (move : NativeDrain.Step s f p e t g) (scopedOwner : e.cutoverIssue = some owner) (issue : IssueId) :
    (t.rows issue).receipts = (s.rows issue).receipts := by
  cases move <;> try rfl
  case fleet => cases scopedOwner
  all_goals first
    | exact NativeDrain.State.handoverGrantKeepsReceipts _ _ _ _ _ _
    | simp only [NativeDrain.State.setRows, NativeDrain.Rows.dispose]; split <;> first | rfl | (subst issue; rfl)

theorem uncapturedKeepsReceipts {s t : RuleRunner.State} {p e}
    (move : RuleRunner.Step Original s p e t) (uncaptured : e.capturedFleet = none) (issue : IssueId) :
    (t.native.drain.rows issue).receipts = (s.native.drain.rows issue).receipts := by
  cases move <;> try rfl
  case fleet | admission | parent | acceptReady | recoverReady | eligibility =>
    cases (show some _ = (none : Option TimedFleet.Event) from uncaptured)
  case mode => exact afterAttachedReceipts _ _ _ _ _ _
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _›
    case native => cases (show some _ = (none : Option TimedFleet.Event) from uncaptured)
    all_goals
      expose_names
      cases configured : s.native.limits with
      | none => simp [RuleRunner.NativeState.captureGap, configured]
      | some _ => simp [RuleRunner.NativeState.captureGap, RuleRunner.NativeState.afterFleet, configured]
  case ingress => cases ‹RuleRunner.Ingress› <;> rfl
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> rfl
  case drain => exact drainKeepsReceipts (by assumption) (by assumption) issue

private theorem workReceiptThrough (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (n issue id : Nat) (report : Bool) :
    (if report then (world (r.state n)).dispatch.recordedReports id = none
      else (world (r.state n)).dispatch.decided id = none) →
    ((r.state n).native.drain.rows issue).receipts
      ((if report then .reportAcceptance else .workDecision), id) = none := by
  let addr : NativeDrain.Addr := ((if report then .reportAcceptance else .workDecision), id)
  change _ → ((r.state n).native.drain.rows issue).receipts addr = none
  induction n with
  | zero =>
    intro _
    obtain ⟨_, _, _, _, _, blank⟩ := boot
    rw [blank]
  | succ k ih =>
    intro missing
    have frame := keepWorkRowsAt r k
    have before : if report then (world (r.state k)).dispatch.recordedReports id = none
        else (world (r.state k)).dispatch.decided id = none := by
      cases report
      · change (world (r.state (k+1))).dispatch.decided id = none at missing
        change (world (r.state k)).dispatch.decided id = none
        cases found : (world (r.state k)).dispatch.decided id with
        | none => rfl
        | some decision => cases missing.symm.trans (frame.decisions id decision found)
      · change (world (r.state (k+1))).dispatch.recordedReports id = none at missing
        change (world (r.state k)).dispatch.recordedReports id = none
        cases found : (world (r.state k)).dispatch.recordedReports id with
        | none => rfl
        | some record => cases missing.symm.trans (frame.reports id record found)
    have previous := ih before
    cases sender : r.senderEvent k with
    | some action => rwa [((r.senderMoveAt k action).mp sender).2.1]
    | none =>
      have valid := r.valid k
      rw [sender] at valid
      have step : RuleRunner.Step Original (r.state k) (r.owner k) (r.event k) (r.state (k+1)) :=
        by simpa only [Runner.policy, ite_self] using valid.1
      cases tag : (r.event k).capturedFleet with
      | none => rwa [uncapturedKeepsReceipts step tag issue]
      | some event =>
        have enabled : (r.state k).native.limits.isSome = true := by rw [r.configurationIsImmutable, configured]; rfl
        have captured := (step.captureEdge enabled tag).2.1
        have noCommit : NativeDrain.captureCommit (timed (r.state k)) (timed (r.state (k+1))) event issue addr = false := by
          cases report
          · exact missingDecisionDoesNotCapture missing
          · exact missingReportDoesNotCapture missing
        rw [captured]
        simpa [NativeDrain.State.afterFleet, noCommit] using previous

theorem reportReceiptAbsent (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (n issue id : Nat)
    (waiting : (world (r.state n)).dispatch.recordedReports id = none) :
    ((r.state n).native.drain.rows issue).receipts (.reportAcceptance, id) = none :=
  workReceiptThrough r boot limits configured n issue id true waiting

theorem decisionReceiptAbsent (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (n issue id : Nat)
    (waiting : (world (r.state n)).dispatch.decided id = none) :
    ((r.state n).native.drain.rows issue).receipts (.workDecision, id) = none :=
  workReceiptThrough r boot limits configured n issue id false waiting

#print axioms uncapturedKeepsReceipts
#print axioms reportReceiptAbsent
#print axioms decisionReceiptAbsent

end Engine.V7.Contracts.Proofs.Outbox
