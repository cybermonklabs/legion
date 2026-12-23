import Engine.Proofs.R9.OutboxFrames
import Engine.Proofs.R9.R9C

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- The held pending-grant arm is tied to the exact eventual Dispatch
reply, not a later reservation for the same issue. -/
theorem pendingGrantClassifies (r : Runner Original) (b : Boundary) (progress : OutboxProgress r)
    (n : Nat) (key : EscalationKey) (res : Admission.Reservation)
    (held : res ∈ (fleet (r.state n)).occupied) (belongs : res.key = key)
    (needsGrant : res.route = .needsGrant) (canonical : (fleet (r.state n)).grants res.id = some res)
    (unanswered : (fleet (r.state n)).grantReplies res.id = none) : ExecutableDuty r b n key := by
  obtain ⟨m, after, pending, recorded⟩ := progress.2.2 n res.id res canonical needsGrant unanswered
  have sent := (canonicalRequestsPersist r n).1 res.id res canonical m after
  have written : (fleet (r.state (m + 1))).grantReplies res.id ≠ none := by
    rw [recorded]
    intro impossible
    cases impossible
  have actual := (grantReplyHasExactHandler r m res.id res sent pending written).1
  exact Or.inl ⟨res, held, belongs, needsGrant, canonical, unanswered, m, after, actual, sent, pending, recorded⟩

/-- A work reservation for this run has the actual same-ID submission
handled, including its correlated replay or invalidation. -/
theorem pendingWorkClassifies (r : Runner Original) (b : Boundary) (progress : OutboxProgress r)
    (n : Nat) (key : EscalationKey) (id : Nat) (req : DispatchDuty)
    (sent : (fleet (r.state n)).workRequests id = some req)
    (unanswered : (fleet (r.state n)).workReplies id = none)
    (belongs : match req with
      | .deliver report => ∃ a, (world (r.state n)).agents.reports report = some a ∧ a.key = key
      | .commit issue req => issue = key.issue ∧ req.runEpoch = key.epoch) : ExecutableDuty r b n key := by
  obtain ⟨m, after, reply, sentAt, pending, recorded, valid⟩ := progress.1 n id req sent unanswered
  have written : (fleet (r.state (m + 1))).workReplies id ≠ none := by
    rw [recorded]
    intro impossible
    cases impossible
  have actual := (workReplyHasExactHandler r m id req sentAt pending written).1
  exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl
    ⟨id, req, sent, unanswered, (by cases req <;> exact belongs), m, after, reply, actual,
      sentAt, pending, recorded, valid⟩)))))

/-- A terminal envelope belongs to the exact current run and is classified
using the independently proved terminal progress result. -/
theorem pendingTerminalClassifies (r : Runner Original) (b : Boundary) (terminal : r9C r)
    (n : Nat) (key : EscalationKey) (id : Nat) (req : TerminalRequest)
    (sent : (fleet (r.state n)).finalRequests id = some req) (belongs : req.key = key)
    (pending : (fleet (r.state n)).finalReplies id = none) : ExecutableDuty r b n key := by
  obtain ⟨m, after, actual, request, unanswered, outcome⟩ := terminal.2 n id req sent pending
  have written : (fleet (r.state (m + 1))).finalReplies id ≠ none := by
    by_cases ready : req.ready (world (r.state m))
    · rw [(outcome.1 ready).1]
      intro impossible
      cases impossible
    · rw [(outcome.2 ready).1]
      intro impossible
      cases impossible
  exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl
    ⟨id, req, sent, belongs, pending, m, after, actual, request, unanswered, written⟩))))

#print axioms pendingGrantClassifies
#print axioms pendingWorkClassifies
#print axioms pendingTerminalClassifies

end Engine.V7.Contracts.Proofs.R9
