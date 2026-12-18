import Cores.Workflow.Proofs

/-!
# MergedReturns: today's answers to failures of merged work and to a completion no pull request lets move

Each plant is `Workflow.step` except at one state and report, where it answers as the copy at
`origin/infra-6532/s2-on-cutover` 324e7d84 did (rows 7 and 8 of the model-coverage report of 2026-12-17, the sites
of LEGION's rule of 22:52Z, and the progress site (i) of 23:07Z, INFRA-3570):

- `ownTester`, `ownReviewer`: a task that implements, whose own pull request merged to main, failed by its own tester
  or its own reviewer's request for changes, on an attesting plan (row 7). Today it went back to its implementer.
- `plainTester`: the same tester failure on a plan that does not attest (site 3).
- `attesterMerged`: an integration task's tester, whose own pull request merged, fails naming its inputs, which have
  passed again since (site 2a). Today it went back to its implementation step.
- `inputsMerged`: the same failure where both inputs it names merged and its own pull request is open (site 2b).
  Today `onMainFailure` asked for a failed input of the evidence kept, found none, and the task went back.
- `noPull`, `closedPull`: an implementer's completion while the issue's pull request is missing or closed (progress
  site (i)). Today the core took it, moved nothing and emitted nothing (ProgressProof's `Silent.lean`).

Today's answer to each failure is the copy's answer at the same state with the merged pull requests not merged, the
tasks then marked merged again: the copy reads a task's own pull request only where it asks whether the task is on
main. Today's answer to the completion is the report taken (its key spent, `movedAt` the time) and no effect.

Clause 11 of `valid_report_advances` (rule 14c, `AttestRules.attestCode`) refuses each: the copy's code is
FAILED_INPUTS_ON_MAIN or HANDOFF_NO_PULL_REQUEST there, so the answer must be one refusal, and none of the plants
answers with exactly one effect. `controls` shows the copy refuses at each state and answers otherwise where the pull
request is open.
-/

namespace Workflow.Faults.MergedReturns

open Workflow Workflow.Witness

/-- `s` with the tasks `ids` merged to main by their own pull requests. -/
def merged (ids : List String) (s : State) : State :=
  { s with tasks := s.tasks.map fun u => if ids.contains u.id then { u with pullState := PullRequestMerged } else u }

/-- The copy's answer at `open_` to `r`, the tasks `ids` then marked merged: today's answer at `merged ids open_`. -/
def todayOut (ids : List String) (open_ : State) (r : Report) : State × List Effect :=
  let o := step open_ (NewReport 200 r)
  (merged ids o.1, o.2)

/-- The report taken and nothing emitted: today's answer to a completion no pull request lets move. -/
def takenSilently (s : State) (r : Report) : State × List Effect :=
  ({ s with applied := putApplied s.applied { key := r.key, report := r.body }, movedAt := 200 }, [])

/-- `effects` owe a start of `task` at `place`. -/
def owesAt (effects : List Effect) (task : String) (place : Int64) : Bool :=
  effects.any fun f => f.kind == EffectOweTask && f.owe.task == task && f.owe.place == place

/-- `step` except at `s0` and `r0`, where it answers `out`. -/
def plantAt (s0 : State) (r0 : Report) (out : State × List Effect) (s : State) (e : Event) : State × List Effect :=
  if s = s0 ∧ e = NewReport 200 r0 then out else step s e

theorem plant_at (s0 : State) (r0 : Report) (out : State × List Effect) :
    plantAt s0 r0 out s0 (NewReport 200 r0) = out := by
  simp only [plantAt, and_self, ↓reduceIte]

/-- Clause 11 refuses a plant that answers a report rule 14c refuses with other than one effect. -/
theorem refutes_of {s0 : State} {r0 : Report} {out : State × List Effect} (hR : AttestRefused s0 r0)
    (hlen : out.2.length ≠ 1) : ¬ ValidReportAdvances (plantAt s0 r0 out) := by
  intro h
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, h11, -⟩ := h.at s0 200 r0
  obtain ⟨-, f, hf, -⟩ := h11 hR
  rw [plant_at] at hf
  exact hlen (by rw [hf]; rfl)

theorem refutes_rule_of {s0 : State} {r0 : Report} {out : State × List Effect} (hR : AttestRefused s0 r0)
    (hlen : out.2.length ≠ 1) : ¬ ValidReportAdvancesRule (plantAt s0 r0 out) := fun h =>
  refutes_of hR hlen ((validReportAdvancesRule_iff _).1 h)

/-! ## Row 7 and site 3 -/

def testerOpen : State := { at_ 3 with attests := true }
def testerMerged : State := merged ["a"] testerOpen
def reviewerOpen : State := { reviewing changes with attests := true }
def reviewerMerged : State := merged ["a"] reviewerOpen
def plainOpen : State := at_ 3
def plainMerged : State := merged ["a"] plainOpen

def ownTester := plantAt testerMerged (tester VerdictFail) (todayOut ["a"] testerOpen (tester VerdictFail))
def ownReviewer := plantAt reviewerMerged reviewer (todayOut ["a"] reviewerOpen reviewer)
def plainTester := plantAt plainMerged (tester VerdictFail) (todayOut ["a"] plainOpen (tester VerdictFail))

/-! ## Sites 2a and 2b: a failure whose inputs passed again -/

def implStep (claim : String) : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim, implements := true,
                              type := TypeImplementation }
def testStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "t", attests := true, type := TypeTesting }

def doneInput (id claim head pull : String) : Task :=
  { (default : Task) with
    id, line := [implStep claim], «at» := 1, state := TaskDone, passedHead := head, joinedHead := head,
    joinedInputs := [{ key := "head:" ++ id, head := head }], pullState := pull }

def laterPass (input : String) (head : String) : Attestation :=
  { (default : Attestation) with task := input, attester := "t", position := 1, entry := 1, attempt := 2,
                                 verdict := VerdictPass, sourceHead := head, readHead := "t1" }

/-- Integration task `t` tests done inputs `a` and `c`, each passed again by `t` at `t1` since its join of `a0` and `c0`;
its own pull request in `tPull`, the inputs' in `inPull`. -/
def passedAgain (tPull inPull : String) : State :=
  { at_ 1 with
    attests := true,
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "t1", task := "t", repo := "o/r",
                                                  number := 12, mergeState := "clean" },
    tasks := [doneInput "a" "ia" "a1" inPull, doneInput "c" "ic" "c1" inPull,
      { (default : Task) with
        id := "t", line := [testStep], «at» := 1, state := TaskRunning, needs := ["a", "c"], joinedHead := "t0",
        joinedInputs := [{ key := "a", head := "a0" }, { key := "c", head := "c0" }], joinAttempt := 1,
        pullState := tPull, pullHead := "t1" }],
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "ia", entry := 1, given := true },
             { (default : Run) with task := "c", place := 1, role := Implementer, claim := "ic", entry := 1, given := true },
             { (default : Run) with task := "t", place := 1, role := Tester, claim := "t", entry := 1, given := true }],
    evidence := [laterPass "a" "a1", laterPass "c" "c1"] }

/-- `t`'s tester fails at `t1` naming `a` and `c`, its read holding them at `a1` and `c1`. -/
def tFails : Report :=
  { (default : Report) with
    key := "test-1", claim := "t", role := Tester, task := "t", generation := 3, serving := 3, entry := 1,
    commit := "t1", verdict := VerdictFail, summary := "tests fail", body := "{\"test\":1}", write := WriteWritten,
    record := "rec-test", version := 1, session := "s-test", failedTasks := ["a", "c"],
    read := { task := "t", position := 1, entry := 1, attempt := 1, head := "t1",
              inputs := [{ key := "a", head := "a1" }, { key := "c", head := "c1" }] } }

def againOpen : State := passedAgain PullRequestOpen ""
def attesterMergedCase : State := merged ["t"] againOpen
def inputsMergedCase : State := merged ["a", "c"] againOpen

def attesterMerged := plantAt attesterMergedCase tFails (todayOut ["t"] againOpen tFails)
def inputsMerged := plantAt inputsMergedCase tFails (todayOut ["a", "c"] againOpen tFails)

/-! ## Progress site (i) -/

def noPullCase : State := { at_ 2 with pullRequest := default }
def closedPullCase : State := { at_ 2 with pullRequest := { (at_ 2).pullRequest with state := PullRequestClosed } }

def noPull := plantAt noPullCase implementer (takenSilently noPullCase implementer)
def closedPull := plantAt closedPullCase implementer (takenSilently closedPullCase implementer)

/-! ## The facts, the controls and the refutations -/

theorem facts :
    AttestRefused testerMerged (tester VerdictFail) ∧ AttestRefused reviewerMerged reviewer ∧
    AttestRefused plainMerged (tester VerdictFail) ∧ AttestRefused attesterMergedCase tFails ∧
    AttestRefused inputsMergedCase tFails ∧ AttestRefused noPullCase implementer ∧
    AttestRefused closedPullCase implementer := by
  decide +kernel

theorem lengths :
    (todayOut ["a"] testerOpen (tester VerdictFail)).2.length ≠ 1 ∧ (todayOut ["a"] reviewerOpen reviewer).2.length ≠ 1 ∧
    (todayOut ["a"] plainOpen (tester VerdictFail)).2.length ≠ 1 ∧ (todayOut ["t"] againOpen tFails).2.length ≠ 1 ∧
    (todayOut ["a", "c"] againOpen tFails).2.length ≠ 1 ∧ (takenSilently noPullCase implementer).2.length ≠ 1 ∧
    (takenSilently closedPullCase implementer).2.length ≠ 1 := by
  decide +kernel

/-- The controls: the copy refuses at each merged state and at each completion with no pull request that lets it move;
with the pull requests open it sends the failed task back (an owed start at its implementation place) or moves the
implementation on. -/
theorem controls :
    ((step testerMerged (NewReport 200 (tester VerdictFail))).2.map (·.refuse.code)) = ["FAILED_INPUTS_ON_MAIN"] ∧
    ((step reviewerMerged (NewReport 200 reviewer)).2.map (·.refuse.code)) = ["FAILED_INPUTS_ON_MAIN"] ∧
    ((step plainMerged (NewReport 200 (tester VerdictFail))).2.map (·.refuse.code)) = ["FAILED_INPUTS_ON_MAIN"] ∧
    ((step attesterMergedCase (NewReport 200 tFails)).2.map (·.refuse.code)) = ["FAILED_INPUTS_ON_MAIN"] ∧
    ((step inputsMergedCase (NewReport 200 tFails)).2.map (·.refuse.code)) = ["FAILED_INPUTS_ON_MAIN"] ∧
    ((step noPullCase (NewReport 200 implementer)).2.map (·.refuse.code)) = ["HANDOFF_NO_PULL_REQUEST"] ∧
    ((step closedPullCase (NewReport 200 implementer)).2.map (·.refuse.code)) = ["HANDOFF_NO_PULL_REQUEST"] ∧
    owesAt (step testerOpen (NewReport 200 (tester VerdictFail))).2 "a" 2 = true ∧
    owesAt (step reviewerOpen (NewReport 200 reviewer)).2 "a" 2 = true ∧
    owesAt (step plainOpen (NewReport 200 (tester VerdictFail))).2 "a" 2 = true ∧
    owesAt (step againOpen (NewReport 200 tFails)).2 "t" 1 = true ∧
    owesAt (step (at_ 2) (NewReport 200 implementer)).2 "a" 3 = true := by
  decide +kernel

theorem refutes_ownTester : ¬ ValidReportAdvances ownTester := refutes_of facts.1 lengths.1
theorem refutes_ownReviewer : ¬ ValidReportAdvances ownReviewer := refutes_of facts.2.1 lengths.2.1
theorem refutes_plainTester : ¬ ValidReportAdvances plainTester := refutes_of facts.2.2.1 lengths.2.2.1
theorem refutes_attesterMerged : ¬ ValidReportAdvances attesterMerged := refutes_of facts.2.2.2.1 lengths.2.2.2.1
theorem refutes_inputsMerged : ¬ ValidReportAdvances inputsMerged :=
  refutes_of facts.2.2.2.2.1 lengths.2.2.2.2.1
theorem refutes_noPull : ¬ ValidReportAdvances noPull := refutes_of facts.2.2.2.2.2.1 lengths.2.2.2.2.2.1
theorem refutes_closedPull : ¬ ValidReportAdvances closedPull := refutes_of facts.2.2.2.2.2.2 lengths.2.2.2.2.2.2

/-- The statement with its cases read from doc.go refuses each too. -/
theorem refutes_rule :
    ¬ ValidReportAdvancesRule ownTester ∧ ¬ ValidReportAdvancesRule ownReviewer ∧
    ¬ ValidReportAdvancesRule plainTester ∧ ¬ ValidReportAdvancesRule attesterMerged ∧
    ¬ ValidReportAdvancesRule inputsMerged ∧ ¬ ValidReportAdvancesRule noPull ∧
    ¬ ValidReportAdvancesRule closedPull :=
  ⟨refutes_rule_of facts.1 lengths.1, refutes_rule_of facts.2.1 lengths.2.1,
   refutes_rule_of facts.2.2.1 lengths.2.2.1, refutes_rule_of facts.2.2.2.1 lengths.2.2.2.1,
   refutes_rule_of facts.2.2.2.2.1 lengths.2.2.2.2.1, refutes_rule_of facts.2.2.2.2.2.1 lengths.2.2.2.2.2.1,
   refutes_rule_of facts.2.2.2.2.2.2 lengths.2.2.2.2.2.2⟩

/-- info: 'Workflow.Faults.MergedReturns.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.MergedReturns.refutes_ownTester' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_ownTester
/-- info: 'Workflow.Faults.MergedReturns.refutes_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_rule

end Workflow.Faults.MergedReturns
