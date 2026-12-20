import Cores.Workflow.ReviewHandler

/-!
# ReviewOnMainWaits: a rejection of an attester whose own work is on main returns nothing

The spec's work on main (v131, Design, 'A review round', 'Work on main'): a fail given after the task's own pull
request merged to main returns nothing, and the step's agent is told once that the work is on main. The engine's
rejection reads it first (`engineRejectedAttestation`, `engineTellOwnOnMain`; #11144, `infra-6532/g1-rha-main`
bc921432, Go `workflow/attestation.go:480-492`, `:587-614` there): no input returns, no fail and no wait is written, the
attester neither waits nor moves, and its reviewer is told once.

Two earlier forms of the engine's rejection on the same route each wrote the fail and returned the input, and each is
refuted here:

- dec3528a (`origin/infra-6532/review-handler`, before LEGION's decision of 2026-12-19 01:28:29Z): the plain wait for
  every attester (`oldReturnAttested`). It left the attester, which implements nothing and whose own work is on main,
  waiting for an attestation at the passed head "", a wait no report ends (ProgressProof's heads invariant).
- c2acaa0c (`infra-6532/progress`, LEGION's decision of 2026-12-19 01:28:29Z, withdrawn by him on 2026-12-20 at
  10:40Z): the attester moved by the rejoin form of 2026-12-18 20:16Z after the input's return (`rejoinReturnAttested`,
  `rejoinAttester`).

Both forms ran after the same rejection (`rejectedBefore`, the engine's `rejectedAttestation` at c2acaa0c, which read no
on-main fact of the attester). `NothingReturned` is the rule read on a rejection path from a stepping: the tasks and the
evidence stay as they were. The copy keeps it (`rule`), with the reviewer told once; both earlier paths break it
(`refutes`). `controls`: where the attester's own pull request is open, the copy's path and both earlier paths fail and
return the input alike, and the attester waits for its attestation; and with the told record already written, the copy
tells nothing.
-/

namespace Workflow.Faults.ReviewOnMainWaits

open Workflow

/-- The engine's `rejectedAttestation` at c2acaa0c, before the spec's work on main: no check of the attester's own
work on main; a task that implements is refused only where its own review's failure is main's. -/
def rejectedBefore (st : Stepping) (t : Task) (row : Row) (other : Nat) : Bool × Stepping := Id.run do
  if implements t then
    if other > 0 then
      return (true, st)
    return engineRejectionReturnsWork st t row [t.id] 0
  let inputs := attestedInputs st.s t t.«at»
  if inputs.length == 0 then
    return (true, st)
  let (entry, _) := entryRun st.s.runs t.id (rolePlace t Reviewer) Reviewer
  let decided := decisionHeld row.decision
  let failed := failedInputs st.s t t.«at» entry.entry
  if failed.length > 0 && decided then
    for id in failed do
      let (a, _) := evidenceOf st.s.evidence id t.id t.«at»
      let (input, _) := taskOf st.s.tasks id
      if a.readHead != row.decision.head || a.sourceHead != input.passedHead then
        return (false, st)
    return engineRejectionReturnsWork st t row failed other
  if inputs.length != 1 || !decided then
    return (false, st)
  let (input, _) := taskOf st.s.tasks (inputs.headD "")
  let head := row.decision.head
  if input.passedHead == "" ||
      !(head == input.passedHead || t.joinedHead == head && headOf t.joinedInputs input.id == input.passedHead) then
    return (false, st)
  let (returns, st) := engineRejectionReturnsWork st t row [input.id] other
  if !returns then
    return (false, st)
  let failedAt : Attestation := { task := input.id, attester := t.id, position := t.«at», entry := entry.entry,
                                  attempt := t.joinAttempt, sourceHead := input.passedHead, readHead := head,
                                  verdict := VerdictFail, report := row.record }
  return (true, { st with s.evidence := putAttestation st.s.evidence failedAt })

/-- The engine's `returnAttested` at dec3528a, before the rule: every attester waits. -/
def oldReturnAttested (st : Stepping) (ti : Nat) (row : Row) : Option Stepping := do
  let t := st.s.tasks.getD ti default
  let (entry, _) := entryRun st.s.runs t.id t.«at» row.role
  let failed := failedInputs st.s t t.«at» entry.entry
  if failed.isEmpty then
    failure
  let mut st := engineWait st ti
  for id in failed do
    let (a, _) := evidenceOf st.s.evidence id t.id t.«at»
    st := keepCore st (tellInputHead st id a.sourceHead "failed" a.readHead)
  for id in failed do
    let (ii, _) := taskIndex st.s.tasks id
    let input := st.s.tasks.getD ii default
    if input.state != TaskPassed then
      continue
    let place := lastImplementation input
    if place == 0 then
      failure
    let returned := { input with «at» := place, state := TaskRunning, wait := "", pass := input.pass + 1 }
    st := { st with s.tasks := putTask st.s.tasks ii returned }
    st := engineEnter (arrived st) ii
  return st

/-- The engine's rejoin at c2acaa0c (LEGION 2026-12-19 01:28:29Z, withdrawn 2026-12-20 10:40Z): an attester that
implements nothing goes back to its first attesting place, running, waiting for its join, its join asked. -/
def rejoinAttester (st : Stepping) (ti : Nat) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  let place := firstAttesting t
  let (step, ok) := stepAt t place
  if implements t || !ok then
    return engineWait st ti
  let «from» := engineStanding t
  let mut st := { st with s.tasks := putTask st.s.tasks ti (SettleAttest.Rejoined t) }
  st := engineTell st { (default : Effect) with
    kind := EffectJoin
    join := { task := t.id, attempt := t.joinAttempt + 1, role := step.role, place, phase := step.phase, «from»,
              reason := rejoinReason } }
  return arrived st

/-- The engine's `returnAttested` at c2acaa0c: an attester on main is rejoined in place of the wait, after the inputs
it fails are told and returned. -/
def rejoinReturnAttested (st : Stepping) (ti : Nat) (row : Row) : Option Stepping := do
  let t := st.s.tasks.getD ti default
  let (entry, _) := entryRun st.s.runs t.id t.«at» row.role
  let failed := failedInputs st.s t t.«at» entry.entry
  if failed.isEmpty then
    failure
  let rejoins := onMain t && !implements t
  let mut st := if rejoins then st else engineWait st ti
  for id in failed do
    let (a, _) := evidenceOf st.s.evidence id t.id t.«at»
    st := keepCore st (tellInputHead st id a.sourceHead "failed" a.readHead)
  for id in failed do
    let (ii, _) := taskIndex st.s.tasks id
    let input := st.s.tasks.getD ii default
    if input.state != TaskPassed then
      continue
    let place := lastImplementation input
    if place == 0 then
      failure
    let returned := { input with «at» := place, state := TaskRunning, wait := "", pass := input.pass + 1 }
    st := { st with s.tasks := putTask st.s.tasks ii returned }
    st := engineEnter (arrived st) ii
  if rejoins then
    return rejoinAttester st ti
  return st

/-- A rejection path on the attester at `ti`, as `engineSettleReview`'s rejected branch runs it on a plan that attests:
the rejection of the round of its own pull request, and where it is applied, the return. -/
def path (rejected : Stepping → Task → Row → Nat → Bool × Stepping)
    (ret : Stepping → Nat → Row → Option Stepping) (st : Stepping) (ti : Nat) (row : Row) : Option Stepping :=
  if (rejected st (st.s.tasks.getD ti default) row 0).1 then ret (rejected st (st.s.tasks.getD ti default) row 0).2 ti row
  else some (rejected st (st.s.tasks.getD ti default) row 0).2

/-- Today's path (#11144, bc921432). -/
def todayPath : Stepping → Nat → Row → Option Stepping := path engineRejectedAttestation engineReturnWork

/-- dec3528a's path: the plain wait. -/
def waitPath : Stepping → Nat → Row → Option Stepping := path rejectedBefore oldReturnAttested

/-- c2acaa0c's path: the rejoin. -/
def rejoinPath : Stepping → Nat → Row → Option Stepping := path rejectedBefore rejoinReturnAttested

/-- The rule read on a rejection path from a stepping and a task index: the tasks and the evidence stay as they were. -/
def NothingReturned (ret : Stepping → Nat → Row → Option Stepping) (st : Stepping) (ti : Nat) (row : Row) : Prop :=
  ((ret st ti row).map fun next => (next.s.tasks, next.s.evidence)) = some (st.s.tasks, st.s.evidence)

instance (ret : Stepping → Nat → Row → Option Stepping) (st : Stepping) (ti : Nat) (row : Row) :
    Decidable (NothingReturned ret st ti row) := by unfold NothingReturned; infer_instance

/-! ## The route -/

/-- `m`'s reviewer row as the handler writes it before the settle: the reviewer's own request for changes at `m1`. -/
def rejectedRow : Row :=
  { (default : Row) with
    task := "m", place := 1, role := Reviewer, reviewedHead := "m1",
    reviews := [{ claim := "LEG-9/reviewer", head := "m1", entry := 1 }],
    decision := { (default : ReviewDecision) with
                  state := DecisionChangesRequested, head := "m1", body := "a is wrong" } }

/-- The route's stepping: `ReviewHandler.mergedReviewing` (`m`'s own pull request merged as the issue's work, `a` open
and passed at `a1`) with the decision written, as the settle reads it. -/
def rejected : Stepping :=
  { s := { ReviewHandler.mergedReviewing with rows := [rejectedRow] }, effects := [], «at» := 200 }

/-- The same with `m`'s own pull request open: its work is not on main. -/
def rejectedOffMain : Stepping :=
  { rejected with s.tasks := [ReviewHandler.inputA, ReviewHandler.reviewer] }

/-- The copy keeps the rule on the route, and tells `m`'s reviewer once, under the core's told record. -/
theorem rule :
    NothingReturned todayPath rejected 1 rejectedRow ∧
      ((todayPath rejected 1 rejectedRow).map fun next => next.s.told) = some [ReviewHandler.ownOnMainTold] ∧
      ((todayPath rejected 1 rejectedRow).map fun next => next.effects.map (·.kind)) = some [EffectRoleMessage] := by
  decide +kernel

/-- dec3528a's path leaves `m` waiting at the passed head "", and c2acaa0c's rejoins it: each writes the fail and
returns `a`. -/
theorem refutes : ¬ NothingReturned waitPath rejected 1 rejectedRow ∧ ¬ NothingReturned rejoinPath rejected 1 rejectedRow := by
  decide +kernel

/-- The controls: on the route the two earlier paths return `a` alike, dec3528a's leaving `m` waiting at the passed
head "" and c2acaa0c's rejoining it; where `m`'s own pull request is open, the copy's path and both earlier ones fail and
return `a` alike and leave `m` waiting for its attestation; with the told record already written, the copy tells
nothing on the route. -/
theorem controls :
    ((waitPath rejected 1 rejectedRow).map fun next => next.s.tasks.getD 0 default) =
      ((rejoinPath rejected 1 rejectedRow).map fun next => next.s.tasks.getD 0 default) ∧
    ((waitPath rejected 1 rejectedRow).map fun next => (next.s.tasks.getD 1 default).wait) = some WaitAttestation ∧
    ((waitPath rejected 1 rejectedRow).map fun next => (next.s.tasks.getD 1 default).passedHead) = some "" ∧
    ((rejoinPath rejected 1 rejectedRow).map fun next => (next.s.tasks.getD 1 default).wait) = some WaitJoin ∧
    ((todayPath rejectedOffMain 1 rejectedRow).map fun next => (next.s.tasks, next.s.evidence)) =
      ((waitPath rejectedOffMain 1 rejectedRow).map fun next => (next.s.tasks, next.s.evidence)) ∧
    ((todayPath rejectedOffMain 1 rejectedRow).map fun next => (next.s.tasks, next.s.evidence)) =
      ((rejoinPath rejectedOffMain 1 rejectedRow).map fun next => (next.s.tasks, next.s.evidence)) ∧
    ((todayPath rejectedOffMain 1 rejectedRow).map fun next => (next.s.tasks.getD 1 default).wait) =
      some WaitAttestation ∧
    ((todayPath rejectedOffMain 1 rejectedRow).map fun next => (next.s.tasks.getD 0 default).state) =
      some TaskRunning ∧
    ((todayPath { rejected with s.told := [ReviewHandler.ownOnMainTold] } 1 rejectedRow).map
      fun next => next.effects) = some [] := by
  decide +kernel

/-- info: 'Workflow.Faults.ReviewOnMainWaits.rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rule
/-- info: 'Workflow.Faults.ReviewOnMainWaits.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.ReviewOnMainWaits.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls

end Workflow.Faults.ReviewOnMainWaits
