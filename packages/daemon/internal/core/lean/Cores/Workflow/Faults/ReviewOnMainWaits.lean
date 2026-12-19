import Cores.Workflow.ReviewHandler

/-!
# ReviewOnMainWaits: a rejection leaves an attester whose work is on main waiting at the head ""

LEGION's decision of 2026-12-19 01:28:29Z, on ProgressProof's heads invariant (its probe of the review handler, branch
`origin/infra-6532/progress-b` ba44140f): the engine's rejection (`engineRejectedAttestation`, Go's
`workflow/attestation.go:498-558` at daemon-cutover 0d2156a2) fails an input whose own pull request has not merged, so
that input returns; the attester, which implements nothing and whose own work is on main by its own merged pull request,
is then left waiting for an attestation at the passed head "" — a wait no report ends, since a waiting task runs no
step and the attester's own work needs none.

The rule: the rejection keeps failing the input (a failed review keeps its failure; it is not refused as a whole), and
in the same step the attester moves by LEGION's rejoin form of 2026-12-18 20:16Z (`reach-rules-for-go.md` §1): back to
its first attesting place, running, waiting for its join, its Pass and JoinAttempt raised, its join asked, with its id,
its own pull request's state and merge, `passedHeadOnMain` and its passed head kept (`engineRejoinAttester`).

`oldReturnAttested` is the engine's return at `origin/infra-6532/review-handler` dec3528a, before the rule: the plain
wait for every attester. `RejoinsOnMain` is the rule read on a stepping and a task index: the attester moves by the
rejoin form. The copy keeps it (`rule`), the old return does not (`refutes`), on `ReviewHandler.mergedReviewing` as the
rejection leaves it. `controls`: on the same state the copy's return fails and returns the input exactly as the old one
does, and on `ReviewHandler.reviewing`, whose attester is not on main, both leave it waiting for its attestation, as
today.
-/

namespace Workflow.Faults.ReviewOnMainWaits

open Workflow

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

/-- The rule as a property of a return function on the stepping `st` and the attester at `ti`: the attester moves by
the rejoin form (`SettleAttest.Rejoined`, which keeps its id, pull request, on-main facts and passed head). -/
def RejoinsOnMain (ret : Stepping → Nat → Row → Option Stepping) (st : Stepping) (ti : Nat) (row : Row) : Prop :=
  ((ret st ti row).map fun next => next.s.tasks.getD ti default) =
    some (SettleAttest.Rejoined (st.s.tasks.getD ti default))

instance (ret : Stepping → Nat → Row → Option Stepping) (st : Stepping) (ti : Nat) (row : Row) :
    Decidable (RejoinsOnMain ret st ti row) := by unfold RejoinsOnMain; infer_instance

/-! ## The route -/

/-- `m`'s reviewer row as the handler writes it before the settle: the reviewer's own request for changes at `m1`. -/
def rejectedRow : Row :=
  { (default : Row) with
    task := "m", place := 1, role := Reviewer, reviewedHead := "m1",
    reviews := [{ claim := "LEG-9/reviewer", head := "m1", entry := 1 }],
    decision := { (default : ReviewDecision) with
                  state := DecisionChangesRequested, head := "m1", body := "a is wrong" } }

/-- The route's stepping: `ReviewHandler.mergedReviewing` (`m`'s own pull request merged as the issue's work, `a` open
and passed at `a1`) with the decision written and `a` failed by `m`, as `engineRejectedAttestation` leaves it. -/
def rejected : Stepping :=
  { s := { ReviewHandler.mergedReviewing with
           rows := [rejectedRow],
           evidence := [{ task := "a", attester := "m", position := 1, entry := 1, attempt := 1, sourceHead := "a1",
                          readHead := "m1", verdict := VerdictFail, report := "" }] },
    effects := [], «at» := 200 }

/-- The same with `m`'s own pull request open: its work is not on main. -/
def rejectedOffMain : Stepping :=
  { rejected with s.tasks := [ReviewHandler.inputA, ReviewHandler.reviewer] }

/-- The copy keeps the rule on the route. -/
theorem rule : RejoinsOnMain engineReturnAttested rejected 1 rejectedRow := by
  decide +kernel

/-- The return at dec3528a leaves the attester waiting at the passed head "". -/
theorem refutes : ¬ RejoinsOnMain oldReturnAttested rejected 1 rejectedRow := by
  decide +kernel

/-- The controls: on the route the copy's return fails and sends `a` back exactly as the old one does, and the attester
it leaves is no longer waiting at the head ""; on a state whose attester is not on main both leave it waiting for its
attestation, running at its review, with `a` sent back. -/
theorem controls :
    ((engineReturnAttested rejected 1 rejectedRow).map fun next => next.s.tasks.getD 0 default) =
      ((oldReturnAttested rejected 1 rejectedRow).map fun next => next.s.tasks.getD 0 default) ∧
    ((engineReturnAttested rejected 1 rejectedRow).map fun next => (next.s.tasks.getD 1 default).wait) =
      some WaitJoin ∧
    ((oldReturnAttested rejected 1 rejectedRow).map fun next => (next.s.tasks.getD 1 default).wait) =
      some WaitAttestation ∧
    ((oldReturnAttested rejected 1 rejectedRow).map fun next => (next.s.tasks.getD 1 default).passedHead) =
      some "" ∧
    ((engineReturnAttested rejectedOffMain 1 rejectedRow).map fun next => next.s.tasks.getD 1 default) =
      ((oldReturnAttested rejectedOffMain 1 rejectedRow).map fun next => next.s.tasks.getD 1 default) ∧
    ((engineReturnAttested rejectedOffMain 1 rejectedRow).map fun next => (next.s.tasks.getD 1 default).wait) =
      some WaitAttestation ∧
    ((engineReturnAttested rejectedOffMain 1 rejectedRow).map fun next => (next.s.tasks.getD 0 default).state) =
      some TaskRunning := by
  decide +kernel

/-- info: 'Workflow.Faults.ReviewOnMainWaits.rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rule
/-- info: 'Workflow.Faults.ReviewOnMainWaits.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.ReviewOnMainWaits.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls

end Workflow.Faults.ReviewOnMainWaits
