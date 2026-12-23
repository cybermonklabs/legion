import Engine.CloseBasis
import Engine.RulesV3

namespace Engine

structure EscalationKey where
  issue : IssueId
  epoch : Nat
  deriving DecidableEq, Repr

structure AdmissionReceipt where
  key : EscalationKey
  revision : Nat
  deriving DecidableEq, Repr

/-- The receipt must come from the Dispatch admission write at the current
    issue revision. Projection from a real fleet commit supplies this proof. -/
def AdmissionReceipt.committed (receipt : AdmissionReceipt) : Prop :=
  ∃ before after grant,
    V3.grantAdmission before before.basis true = some (after, grant) ∧
      receipt.key.epoch = grant.epoch ∧ receipt.revision = grant.committedRevision

inductive OwedAct where
  | issueProgress | workDecision (obligation : Nat) | capacity
  deriving DecidableEq, Repr

structure PersonAsk where
  key : EscalationKey
  recipient : Nat
  act : OwedAct
  deriving DecidableEq, Repr

inductive StopActor where
  | person (id : Nat) | controller | managingArchitect (id : Nat)
  | architect (id : Nat)
  deriving DecidableEq, Repr

structure IssueCustody where
  person : Nat := 0
  architect : Nat := 0
  managingArchitect : Option Nat := none
  deriving Repr

def IssueCustody.authorizesStop (c : IssueCustody) : StopActor → Prop
  | .person id => id = c.person
  | .controller => True
  | .managingArchitect id => c.managingArchitect = some id
  | .architect id => id = c.architect

structure StopReceipt where
  stopped : EscalationKey
  actor : StopActor
  newEpoch : Nat
  deriving DecidableEq, Repr

end Engine
