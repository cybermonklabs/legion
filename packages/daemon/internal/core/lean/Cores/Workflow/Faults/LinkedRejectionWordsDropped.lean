import Cores.Workflow.Witnesses.Round

/-!
# LinkedRejectionWordsDropped: a returned input carries the attester's row's words, not the rejection's

The planted fault of `returnAttested` before c2101c3a (at 896d456b each failed input's start carried `ReviewBody:
row.Decision.Body`): a rejection that returns an attester's failed inputs before any report of its own (a linked pull
request's request for changes, carrying no handoff) gave each input the words of the attester's own decision row,
which holds none, so the implementer of the returned input was told no reason. Since c2101c3a a return that carries no
handoff gives each input the return's own reason (Go `core/workflow/attest.go:882-886` and `:894` at c2101c3a; the
runner words it, `corerun/workflowcore/carry.go`'s `owedStart`).

Issue `LEG-7` on a plan that attests: input `a`, done at `a1` after its one implementation step; attester `t`, which
implements nothing, needs `a` and attests it at its tester step (1), its run of entry 2 holding the read that failed
`a`. The tester's row holds no decision.

- `CarriesReason`: a return carrying no handoff, for the reason "the linked pull request requested changes", owes
  `a`'s start with that reason as its review words.
- `fires`: the old function gives it the row's empty words. `refutes`: it breaks `CarriesReason`.
- `control`: the copy meets it; `control_here`: a return carrying a handoff keeps the row's words.
-/

namespace Workflow.Faults.LinkedRejectionWordsDropped

open Workflow

/-- The copy's `returnAttested` before c2101c3a: the failed inputs carry the attester's row's words. -/
def returnAttestedOld (st : Stepping) (ti : Nat) (carried : Handoff) (_reason : String) : Bool × Stepping := Id.run do
  let mut st := st
  let t := st.s.tasks.getD ti default
  if !st.s.attests || implements t || (attestedInputs st.s t t.«at»).length == 0 then
    return (false, st)
  let role := (stepAt t t.«at»).1.role
  let row := rowAt st.s.rows t.id t.«at» role
  let (entry, _) := entryRun st.s.runs t.id t.«at» role
  let failed := failedInputs st.s t t.«at» entry.entry
  if failed.length == 0 then
    return (false, st)
  st := waitAttestation st ti
  for id in failed.filter (fun id => !onMain (taskOf st.s.tasks id).1) do
    let (a, _) := evidenceOf st.s.evidence id t.id t.«at»
    st := tellInputHead st id a.sourceHead "failed" a.readHead
  st := returnInputs st failed { (default : FailedInput) with
    task := t.id, place := t.«at», reviewHead := row.decision.head, reviewBody := row.decision.body } carried
  return (true, st)

/-- Input `a`: one implementation step, done at `a1`. -/
def inputA : Task :=
  { (default : Task) with
    id := "a", «at» := 1, state := TaskDone, passedHead := "a1",
    line := [{ (default : LineStep) with
      phase := Implementing, role := Implementer, claim := "LEG-7/impl-a", implements := true }] }

/-- Attester `t`: one tester step that attests, needing `a`, at its first join attempt. -/
def attesterT : Task :=
  { (default : Task) with
    id := "t", «at» := 1, state := TaskRunning, needs := ["a"], joinAttempt := 1,
    line := [{ (default : LineStep) with
      phase := Testing, role := Tester, claim := "LEG-7/tester", attests := true }] }

/-- The implementer's run of entry 1 at `a`'s place. -/
def implRun : Run :=
  { (default : Run) with
    task := "a", place := 1, role := Implementer, claim := "LEG-7/impl-a", entry := 1, given := true }

/-- The tester's run of entry 2 at `t`'s place. -/
def testerRun : Run :=
  { (default : Run) with
    task := "t", place := 1, role := Tester, claim := "LEG-7/tester", entry := 2, given := true }

/-- The tester's read that failed `a` at `a1`. -/
def failedRead : Attestation :=
  { (default : Attestation) with
    task := "a", attester := "t", position := 1, entry := 2, attempt := 1, sourceHead := "a1", readHead := "t1",
    verdict := VerdictFail }

/-- The plan, its tester's run of entry 2 holding the read that failed `a` at `a1`. -/
def failedA : Stepping :=
  { s := { (default : State) with
      issue := "LEG-7", tree := "LEG-1", generation := 3, owner := "LEG-1/architect", attests := true,
      tasks := [inputA, attesterT], runs := [implRun, testerRun], evidence := [failedRead] },
    effects := [], «at» := 300 }

/-- The reason of the return. -/
def reason : String := "the linked pull request requested changes"

/-- The review words the starts owed by `st`'s effects carry. -/
def owedWords (st : Stepping) : List String :=
  (st.effects.filter (·.kind == EffectOweTask)).map (·.owe.failed.reviewBody)

/-- c2101c3a: a return carrying no handoff gives each returned input the return's reason. -/
def CarriesReason (ra : Stepping → Nat → Handoff → String → Bool × Stepping) : Prop :=
  owedWords (ra failedA 1 default reason).2 = [reason]

/-- The fault fires: the old function gives the input the row's empty words. -/
theorem fires :
    owedWords (returnAttestedOld failedA 1 default reason).2 ≠ [reason] ∧
      owedWords (returnAttestedOld failedA 1 default reason).2 = [""] := by
  decide +kernel

/-- CLOSED: `CarriesReason` refuses the old function. -/
theorem refutes : ¬ CarriesReason returnAttestedOld := fun h => fires.1 h

/-- The control: the copy meets `CarriesReason`. -/
theorem control : CarriesReason returnAttested := by
  unfold CarriesReason
  decide +kernel

/-- The control: a return carrying the tester's handoff keeps the row's words, and returns `a`. -/
theorem control_here :
    owedWords (returnAttested failedA 1 { (default : Handoff) with role := Tester } reason).2 = [""] ∧
      (returnAttested failedA 1 default reason).1 = true := by
  decide +kernel

/--
info: 'Workflow.Faults.LinkedRejectionWordsDropped.fires' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms fires
/--
info: 'Workflow.Faults.LinkedRejectionWordsDropped.refutes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes
/--
info: 'Workflow.Faults.LinkedRejectionWordsDropped.control' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control
/--
info: 'Workflow.Faults.LinkedRejectionWordsDropped.control_here' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control_here

end Workflow.Faults.LinkedRejectionWordsDropped
