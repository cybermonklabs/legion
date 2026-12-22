import Cores.Workflow.Attest
import Cores.Workflow.Tree

namespace Workflow

def EffectLateReview : EffectKind := "late_review"

def sharedReturnEligible (input : Task) (source : String) : Bool :=
  !onMain input && reworksHead input source

def sharedReturnEffect (s : State) (input : Task) (attester : String) (d : ReviewDecision) (carried : Handoff) : Effect :=
  let place := lastImplementation input
  let role := (stepAt input place).1.role
  let claim := match s.openRuns.find? (fun run =>
      run.generation == s.generation && run.task == input.id && run.place == place && run.role == role) with
    | some run => run.claim
    | none => claimOf s input place
  { (default : Effect) with
    kind := EffectLateReview
    late := { claim, role, task := input.id, reviewed := attester, report := carried,
              reviewHead := d.head, reviewBody := d.body, reworkHead := input.passedHead, reworkPlace := place } }

def shareFailedInput (st : Stepping) (t : Task) (row : Row) (carried : Handoff) (id : String) : Stepping :=
  let (ii, _) := taskIndex st.s.tasks id
  let input := st.s.tasks.getD ii default
  let source := (evidenceOf st.s.evidence id t.id t.«at»).1.sourceHead
  if sharedReturnEligible input source && carried.version != 0 then
    (emit st (sharedReturnEffect st.s input t.id row.decision carried)).2
  else st

/-- `shareFailedInput` for each input in turn. A verifying hold emits no effect and applies only to a revocable
input, which is not already reworking. So sharing before holding has the same result as sharing or holding each
input in turn. -/
def shareFailedInputs (st : Stepping) (t : Task) (row : Row) (carried : Handoff) : List String → Stepping
  | [] => st
  | id :: ids => shareFailedInputs (shareFailedInput st t row carried id) t row carried ids

def tellLateReview (st : Stepping) (ti : Nat) (entry : Int64) (carried : Handoff) (row : Row) : Stepping := Id.run do
  let mut st := st
  let t := st.s.tasks.getD ti default
  for id in failedInputs st.s t t.«at» entry do
    let (input, _) := taskOf st.s.tasks id
    let source := (evidenceOf st.s.evidence id t.id t.«at»).1.sourceHead
    if sharedReturnEligible input source then
      if carried.version != 0 then
        st := (emit st (sharedReturnEffect st.s input t.id row.decision carried)).2
      continue
    let place := lastImplementation input
    -- An input on main was never returned, so its worker hears nothing.
    if place == 0 || onMain input then
      continue
    let role := (stepAt input place).1.role
    let (run, ok) := lastRunOfRole st.s.runs id role
    if !ok then
      continue
    st := (emit st { (default : Effect) with
      kind := EffectLateReview
      late := { claim := run.claim, role, task := id, reviewed := t.id, report := carried,
                reviewHead := row.decision.head, reviewBody := row.decision.body } }).2
  return st

end Workflow
