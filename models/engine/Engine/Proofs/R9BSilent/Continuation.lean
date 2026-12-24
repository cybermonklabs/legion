import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

/-- After departure, the original debt must reach an actual exit or a fresh
submitted architect ticket when the launch availability condition holds. -/
def DepartureContinuation (r : Runner Original) (input : InputTrace) (m id : Nat)
    (owed : OwedRecord) (reader : SessionId) : Prop :=
    ∃ k > m, IssueReplaced r k owed.key ∨ (world (r.state k)).dispatch.decided id ≠ none ∨
      PermittedSilentWait r (project r input) k owed.key id owed ∨ LiveRelease r k owed.key ∨
      SilentDutyCutover r k owed.key id owed ∨
      (JointLaunchAvailability r (project r input) (.architect owed.key) →
        ∃ next ticket, next ≠ reader ∧ ticket.role = .architect ∧ ticket.key = owed.key ∧
          SubmittedStart r (project r input) k next ticket)

/-- Once an actual native fence is selected, classify the same unsettled
admitted duty. A new reader need not have been launched at the fence. -/
def SilentFenceContinuation (r : Runner Original) : Prop :=
  ∀ m id (owed : OwedRecord) epoch target,
    IssueFenceAt r owed.key.issue epoch m .a2 target →
    (timed (r.state m)).current owed.key → (fleet (r.state m)).hasAdmittedSlot owed.key →
    (world (r.state m)).dispatch.obligations id = some owed →
    (∀ k ≥ m, ¬ IssueReplaced r k owed.key ∧ (world (r.state k)).dispatch.decided id = none ∧
      ¬ (world (r.state k)).openPersonWait owed.key) → SilentDutyCutover r m owed.key id owed

end Engine.V7.Contracts.Proofs.R9BSilent
