import Cores.Workflow.MergedRejectionRules

/-!
# MergedRejection: today's rejection of merged work, and today's silence

`rejectedOld` is the copy's `rejectedAttestation` at `origin/infra-6532/s2-on-cutover` 324e7d84, which read no pull
request: a task that implements returned at once, and a task that implements nothing wrote a fail of its one input
from the reviewer's own row, whatever pull request rejected the round. `tellsNothing` is that copy's tell: there was
none.

- Row 8 of the model-coverage report of 2026-12-17 (#9982 R7-B1): integration task `c` attests `a`, whose own pull
  request merged; `c`'s reviewer approved `c1`, and a linked pull request requests changes. `rejectedOld` writes a
  fail of merged `a` and answers that work returns; no rule then returns `a`, and `c` waits for good.
  `RejectionRule` refuses it.
- Site 4 of LEGION's rule of 2026-12-17 22:52Z: implementing task `m`, its own pull request merged, a linked pull
  request requests changes. `rejectedOld` returns `m`. `RejectionRule` refuses it.
- Row 8 again, and the linked rejection while `c`'s own row holds no decision (#9982 round 8's smaller finding,
  LEGION 22:48Z (iv)): `tellsNothing` tells no one. `TellRule` refuses it.

`controls` shows the copy answers that no work returns at each, writes the told record, and still returns `a` where its
pull request is open.
-/

namespace Workflow.Faults.MergedRejection

open Workflow Workflow.MergedRejectionRules

/-- The copy's `rejectedAttestation` at 324e7d84. -/
def rejectedOld (st : Stepping) (t : Task) (row : Row) : Bool × Stepping := Id.run do
  if implements t then
    return (true, st)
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
    return (true, st)
  if inputs.length != 1 || !decided then
    return (false, st)
  let (input, _) := taskOf st.s.tasks (inputs.headD "")
  let head := row.decision.head
  if input.passedHead == "" ||
      !(head == input.passedHead || t.joinedHead == head && headOf t.joinedInputs input.id == input.passedHead) then
    return (false, st)
  let failedAt : Attestation := { task := input.id, attester := t.id, position := t.«at», entry := entry.entry,
                                  stepID := entry.stepID,
                                  attempt := t.joinAttempt, sourceHead := input.passedHead, readHead := head,
                                  verdict := VerdictFail, report := row.record }
  return (true, { st with s.evidence := putAttestation st.s.evidence failedAt })

/-- The copy at 324e7d84 told no one of a rejection that returned nothing, at any fact. -/
def tellsNothing (st : Stepping) (_ : Task) (_ : Row) (_ : Nat) (_ : String) : Stepping := st

/-! ## The steppings -/

def implStep (claim : String) : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim, implements := true,
                              type := TypeImplementation }
def reviewStep : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "v", attests := true, type := TypeReview }
def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "merger" }

def decision (state head : String) : ReviewDecision := { (default : ReviewDecision) with state, head, body := "review" }

/-- `a` implements, passed at `a1`, its own pull request in `pull`. -/
def aTask (pull : String) : Task :=
  { (default : Task) with
    id := "a", line := [implStep "i"], «at» := 1, state := TaskPassed, passedHead := "a1", joinedHead := "a1",
    joinedInputs := [{ key := "head:a", head := "a1" }], pullState := pull, pullHead := "a1" }

/-- `c` implements nothing, needs `a`, its reviewer attests `a`; its join took `a1` into `c1`. -/
def cTask : Task :=
  { (default : Task) with
    id := "c", line := [reviewStep, mergeStep], «at» := 1, state := TaskRunning, needs := ["a"],
    joinedHead := "c1", joinedInputs := [{ key := "a", head := "a1" }], joinAttempt := 1,
    pullState := PullRequestOpen, pullHead := "c1" }

def linkedRejected : PullRequest :=
  { (default : PullRequest) with
    state := PullRequestOpen, head := "l1", repo := "o/r", number := 13, mergeState := "clean",
    decision := decision DecisionChangesRequested "l1" }

def reviewerRow (task : String) (d : ReviewDecision) : Row :=
  { (default : Row) with task, place := 1, role := Reviewer, decision := d }

/-- The issue `L-7` with `a` (its pull request in `aPull`) and `c`, `c`'s reviewer row holding `d`, L linked. -/
def integration (aPull : String) (d : ReviewDecision) : Stepping :=
  { s := { (default : State) with
      issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true,
      tasks := [aTask aPull, cTask],
      runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 1, given := true },
               { (default : Run) with task := "c", place := 1, role := Reviewer, claim := "v", entry := 1, given := true }],
      rows := [reviewerRow "c" d], linked := [linkedRejected] },
    effects := [], «at» := 200 }

/-- `m` implements, then its reviewer attests it; its own pull request in `pull`, L linked. -/
def mTask (pull : String) : Task :=
  { (default : Task) with
    id := "m", line := [implStep "i", reviewStep, mergeStep], «at» := 2, state := TaskRunning, passedHead := "m1",
    joinedHead := "m1", joinedInputs := [{ key := "head:m", head := "m1" }], pullState := pull, pullHead := "m1" }

def implementing (pull : String) : Stepping :=
  { s := { (default : State) with
      issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true,
      tasks := [mTask pull],
      runs := [{ (default : Run) with task := "m", place := 2, role := Reviewer, claim := "v", entry := 1, given := true }],
      rows := [{ reviewerRow "m" (decision DecisionApproved "m1") with place := 2 }], linked := [linkedRejected] },
    effects := [], «at» := 200 }

def row8 : Stepping := integration PullRequestMerged (decision DecisionApproved "c1")
def row8Open : Stepping := integration PullRequestOpen (decision DecisionApproved "c1")
def undecided : Stepping := integration PullRequestMerged default
def site4 : Stepping := implementing PullRequestMerged

/-! ## The facts, the controls and the refutations -/

theorem facts :
    (rejectedOld row8 cTask (reviewerRow "c" (decision DecisionApproved "c1"))).1 = true ∧
    AttestRules.AllOnMain row8.s (attestedInputs row8.s cTask cTask.«at») ∧ implements cTask = false ∧
    (rejectedOld site4 (mTask PullRequestMerged) { reviewerRow "m" (decision DecisionApproved "m1") with place := 2 }).1 =
      true ∧
    onMain (mTask PullRequestMerged) = true ∧
    rejectionTell row8.s cTask (reviewerRow "c" (decision DecisionApproved "c1")) 1 =
      some (ToldFailureOnMain, ["a"]) ∧
    rejectionTell undecided.s cTask (reviewerRow "c" default) 1 = some (ToldLinkedUndecided, []) ∧
    row8.s.told = [] ∧ undecided.s.told = [] := by
  decide +kernel

/-- The controls: the copy returns nothing at the merged steppings and writes no evidence; it tells the reviewer at each
(a told record of the case's kind), at the reviewer's completion by a role message; and with `a`'s pull request open it
writes the fail and returns. -/
theorem controls :
    (rejectedAttestation row8 cTask (reviewerRow "c" (decision DecisionApproved "c1"))).1 = false ∧
    (rejectedAttestation row8 cTask (reviewerRow "c" (decision DecisionApproved "c1"))).2.s.evidence = [] ∧
    (rejectedAttestation site4 (mTask PullRequestMerged)
      { reviewerRow "m" (decision DecisionApproved "m1") with place := 2 }).1 = false ∧
    ((tellRejection row8 cTask (reviewerRow "c" (decision DecisionApproved "c1")) 1 byCompletion).s.told.map
      (·.kind)) = [ToldFailureOnMain] ∧
    ((tellRejection undecided cTask (reviewerRow "c" default) 1 byCompletion).s.told.map (·.kind)) =
      [ToldLinkedUndecided] ∧
    ((tellRejection row8 cTask (reviewerRow "c" (decision DecisionApproved "c1")) 1 byCompletion).effects.map
      (·.kind)) = [EffectRoleMessage] ∧
    (rejectedAttestation row8Open cTask (reviewerRow "c" (decision DecisionApproved "c1"))).1 = true ∧
    ((rejectedAttestation row8Open cTask (reviewerRow "c" (decision DecisionApproved "c1"))).2.s.evidence.map
      (·.verdict)) = [VerdictFail] ∧
    ((rejectedOld row8 cTask (reviewerRow "c" (decision DecisionApproved "c1"))).2.s.evidence.map (·.verdict)) =
      [VerdictFail] := by
  decide +kernel

/-- Row 8 and site 4: today's rejection returns merged work. -/
theorem refutes_rejection : ¬ RejectionRule rejectedOld := by
  intro h
  obtain ⟨h1, hall, hi, -⟩ := facts
  obtain ⟨-, h2⟩ := h _ _ _ h1
  rcases h2 with h2 | h2
  · rw [hi] at h2; exact Bool.noConfusion h2
  · exact h2 hall

theorem refutes_site4 : ¬ RejectionRule rejectedOld := by
  intro h
  obtain ⟨-, -, -, h4, hm, -⟩ := facts
  have := (h _ _ _ h4).1
  rw [hm] at this
  exact Bool.noConfusion this

/-- Row 8 and the undecided linked rejection: today told no one. -/
theorem refutes_tell : ¬ TellRule tellsNothing := by
  intro h
  obtain ⟨-, -, -, -, -, ht, -, hn, -⟩ := facts
  obtain ⟨m, hm, -⟩ := h _ _ _ _ byCompletion _ ht (fun h => absurd h (by decide))
  unfold tellsNothing at hm
  rw [hn] at hm
  exact absurd hm (List.not_mem_nil)

theorem refutes_tell_undecided : ¬ TellRule tellsNothing := by
  intro h
  obtain ⟨-, -, -, -, -, -, ht, -, hn⟩ := facts
  obtain ⟨m, hm, -⟩ := h _ _ _ _ byCompletion _ ht (fun h => absurd h (by decide))
  unfold tellsNothing at hm
  rw [hn] at hm
  exact absurd hm (List.not_mem_nil)

/-- The copy keeps both rules (`MergedRejectionRules`). -/
theorem copy_keeps : RejectionRule rejectedAttestation ∧ TellRule tellRejection :=
  ⟨rejectedAttestation_rule, tellRejection_rule⟩

/-- info: 'Workflow.Faults.MergedRejection.refutes_rejection' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_rejection
/-- info: 'Workflow.Faults.MergedRejection.refutes_site4' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_site4
/-- info: 'Workflow.Faults.MergedRejection.refutes_tell' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_tell
/-- info: 'Workflow.Faults.MergedRejection.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls

end Workflow.Faults.MergedRejection
