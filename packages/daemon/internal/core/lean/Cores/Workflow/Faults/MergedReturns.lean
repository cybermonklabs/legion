import Cores.Workflow.Proofs
import Cores.Workflow.MergedFailureFrames
import Cores.Workflow.Faults.MergedFailureRefusedPlant

/-!
# MergedReturns: today's answers to failures of merged work and to a completion on a closed pull request

Each plant is `Workflow.step` except at one state and report, where it answers as the copy at
`origin/infra-6532/s2-on-cutover` 324e7d84 did (rows 7 and 8 of the model-coverage report of 2026-12-17, the sites
of LEGION's rule of 22:52Z, and the progress site (i) of 23:07Z as LEGION ruled it at 2026-12-18 09:36Z, INFRA-3570):

- `ownTester`, `ownReviewer`: a task that implements, whose own pull request merged to main, failed by its own tester
  or its own reviewer's request for changes, on an attesting plan (row 7). Today it went back to its implementer.
- `plainTester`: the same tester failure on a plan that does not attest (site 3).
- `attesterMerged`: an integration task's tester, whose own pull request merged, fails naming its inputs, which have
  passed again since (site 2a). Today it went back to its implementation step.
- `inputsMerged`: the same failure where both inputs it names merged and its own pull request is open (site 2b).
  Today `onMainFailure` asked for a failed input of the evidence kept, found none, and the task went back.
- `closedPull`: an implementer's completion while the issue's pull request is closed without merging (progress site
  (i)). Today the core took it, moved nothing and emitted nothing (ProgressProof's `Silent.lean`). A completion with
  no pull request known yet is held, not refused (LEGION 2026-12-18 09:36Z); `Faults/NoPullRefused.lean` plants its
  refusal.

Today's answer to each failure is the copy's answer at the same state with the merged pull requests not merged, the
tasks then marked merged again: the copy reads a task's own pull request only where it asks whether the task is on
main. Today's answer to the completion is the report taken (its key spent, `movedAt` the time) and no effect.

INFRA-3570's spec v129 R7 takes each failure: it stands, a defect of each task it names on main is recorded, and the
merged work goes on. R7's guarantee refutes four of the plants (`StepMergedNeverBack`): `ownTester`, `ownReviewer` and
`plainTester` send `a`, whose work is on main, back to its implementation step (`NoneSentBack`), and `inputsMerged`
records no defect of `a` or `c` (`MergedFailureStands`). `attesterMerged` reruns `t`, which implements nothing, as a
rejoin would, so the no-return half allows it; clause 41 of `valid_report_advances` refutes it (`OwnMainFailed`: a
failure of a task whose own work is on main returns its inputs or records the task's own defect and goes on, never
reruns it). Clause 12 (rule 14c) still refuses the completion on a closed pull request (HANDOFF_NO_PULL_REQUEST), which
`closedPull` takes silently.

#10082's copy refused each failure (FAILED_INPUTS_ON_MAIN), recording nothing. That refusal is planted too
(`Faults/MergedFailureRefusedPlant.refusing`, `refusal_fires`): R7's guarantee refutes it where every task the failure
names is on main (`refutes_refusal_main`), and clause 2 of `valid_report_advances` (a taken report applies its key)
where it names inputs not on main of a task on main (`refutes_refusal`). `controls` shows the copy takes each failure
(no refusal, its defects, nothing sent back), refuses the completion on the closed pull request, and sends the failed
task back or moves the implementation on where the pull requests are open.
-/

namespace Workflow.Faults.MergedReturns

open Workflow Workflow.Witness Workflow.MergedNeverBack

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
    commit := "t1", verdict := VerdictFail, summary := "tests fail", body := "{\"test\":1}",
    record := "rec-test", version := 1, session := "s-test", failedTasks := ["a", "c"],
    read := { task := "t", position := 1, entry := 1, attempt := 1, head := "t1",
              inputs := [{ key := "a", head := "a1" }, { key := "c", head := "c1" }] } }

def againOpen : State := passedAgain PullRequestOpen ""
def attesterMergedCase : State := merged ["t"] againOpen
def inputsMergedCase : State := merged ["a", "c"] againOpen

def attesterMerged := plantAt attesterMergedCase tFails (todayOut ["t"] againOpen tFails)
def inputsMerged := plantAt inputsMergedCase tFails (todayOut ["a", "c"] againOpen tFails)

/-! ## Progress site (i) -/

def closedPullCase : State := { at_ 2 with pullRequest := { (at_ 2).pullRequest with state := PullRequestClosed } }

def closedPull := plantAt closedPullCase implementer (takenSilently closedPullCase implementer)

/-! ## The facts, the controls and the refutations -/

theorem contracts :
    Rows.Contract testerMerged ∧ Rows.Contract reviewerMerged ∧ Rows.Contract plainMerged ∧
    Rows.Contract inputsMergedCase := by
  refine ⟨?_, ?_, ?_, ?_⟩ <;> unfold Rows.Contract Rows.ImplementsAtSteps <;> decide +kernel

/-- Clause 12 still refuses the completion on a closed pull request; R7's premises hold at `testerMerged` and
`inputsMergedCase`, where every task the failure names is on main; at `attesterMergedCase` the report is valid, its
failure is one of a task whose own work is on main (`OwnMainFailed`), and its completed row names a record. -/
theorem facts :
    AttestRefused closedPullCase implementer ∧
    Workflow.Taken testerMerged (tester VerdictFail) ∧ Workflow.Current testerMerged (tester VerdictFail) ∧
    Case.late testerMerged (tester VerdictFail) = false ∧ SortedUniqueRows testerMerged ∧
    SortedUniqueEvidence testerMerged ∧ reportedFailureNames testerMerged (tester VerdictFail) = ["a"] ∧
    (∀ id ∈ reportedFailureNames testerMerged (tester VerdictFail), onMain (taskOf testerMerged.tasks id).1 = true) ∧
    Workflow.Taken inputsMergedCase tFails ∧ Workflow.Current inputsMergedCase tFails ∧
    Case.late inputsMergedCase tFails = false ∧ SortedUniqueRows inputsMergedCase ∧
    SortedUniqueEvidence inputsMergedCase ∧ reportedFailureNames inputsMergedCase tFails = ["a", "c"] ∧
    (∀ id ∈ reportedFailureNames inputsMergedCase tFails, onMain (taskOf inputsMergedCase.tasks id).1 = true) ∧
    Valid attesterMergedCase tFails ∧ OwnMainFailed attesterMergedCase 200 tFails ∧
    ((completedRow attesterMergedCase 200 tFails).record != "") = true ∧
    (appliedOf attesterMergedCase.applied tFails.key).2 = false := by
  decide +kernel

theorem lengths :
    (todayOut ["a"] testerOpen (tester VerdictFail)).2.length ≠ 1 ∧ (todayOut ["a"] reviewerOpen reviewer).2.length ≠ 1 ∧
    (todayOut ["a"] plainOpen (tester VerdictFail)).2.length ≠ 1 ∧ (todayOut ["t"] againOpen tFails).2.length ≠ 1 ∧
    (todayOut ["a", "c"] againOpen tFails).2.length ≠ 1 ∧ (takenSilently closedPullCase implementer).2.length ≠ 1 := by
  decide +kernel

/-- Today's answers fire: they send `a` back (`ownTester`, `ownReviewer`, `plainTester`), record no defect of `a`
(`inputsMerged`), or rerun `t` with no report of its step and none of the copy's (`attesterMerged`). -/
theorem today_fires :
    ¬ NoneSentBack testerMerged (todayOut ["a"] testerOpen (tester VerdictFail)) ∧
    ¬ NoneSentBack reviewerMerged (todayOut ["a"] reviewerOpen reviewer) ∧
    ¬ NoneSentBack plainMerged (todayOut ["a"] plainOpen (tester VerdictFail)) ∧
    ((todayOut ["a", "c"] againOpen tFails).2.filter
      (fun f => f.kind == EffectRecordDefect && f.defect.task == "a")).length ≠ 1 ∧
    (todayOut ["t"] againOpen tFails).2.all (fun f => f.kind != EffectReportStep) = true ∧
    owesAt (todayOut ["t"] againOpen tFails).2 "t" 1 = true ∧
    todayOut ["t"] againOpen tFails ≠
      ((settleAttestations (readStep attesterMergedCase 200 tFails (rateStep attesterMergedCase 200 tFails
        (returnWork (failureSt attesterMergedCase 200 tFails).2 (Case.index attesterMergedCase tFails)
          (failRt attesterMergedCase tFails) (carried attesterMergedCase 200 tFails) ""
          (ended attesterMergedCase 200 tFails) (worked attesterMergedCase 200 tFails))))).s,
       (settleAttestations (readStep attesterMergedCase 200 tFails (rateStep attesterMergedCase 200 tFails
        (returnWork (failureSt attesterMergedCase 200 tFails).2 (Case.index attesterMergedCase tFails)
          (failRt attesterMergedCase tFails) (carried attesterMergedCase 200 tFails) ""
          (ended attesterMergedCase 200 tFails) (worked attesterMergedCase 200 tFails))))).effects) := by
  decide +kernel

/-- #10082's refusal fires at each merged state: one refusal FAILED_INPUTS_ON_MAIN, the key not spent. -/
theorem refusal_fires :
    (Faults.MergedFailureRefusedPlant.refusing testerMerged (NewReport 200 (tester VerdictFail))).2.map
      (fun f => (f.kind, f.refuse.code)) = [(EffectRefuse, "FAILED_INPUTS_ON_MAIN")] ∧
    (Faults.MergedFailureRefusedPlant.refusing reviewerMerged (NewReport 200 reviewer)).2.map
      (fun f => (f.kind, f.refuse.code)) = [(EffectRefuse, "FAILED_INPUTS_ON_MAIN")] ∧
    (Faults.MergedFailureRefusedPlant.refusing plainMerged (NewReport 200 (tester VerdictFail))).2.map
      (fun f => (f.kind, f.refuse.code)) = [(EffectRefuse, "FAILED_INPUTS_ON_MAIN")] ∧
    (Faults.MergedFailureRefusedPlant.refusing attesterMergedCase (NewReport 200 tFails)).2.map
      (fun f => (f.kind, f.refuse.code)) = [(EffectRefuse, "FAILED_INPUTS_ON_MAIN")] ∧
    (Faults.MergedFailureRefusedPlant.refusing inputsMergedCase (NewReport 200 tFails)).2.map
      (fun f => (f.kind, f.refuse.code)) = [(EffectRefuse, "FAILED_INPUTS_ON_MAIN")] ∧
    (appliedOf (Faults.MergedFailureRefusedPlant.refusing attesterMergedCase (NewReport 200 tFails)).1.applied
      tFails.key).2 = false := by
  decide +kernel

/-- The controls: the copy takes each failure of merged work (no refusal, the defects of the named tasks on main, or of
the step's own task on main where its inputs are not, nothing sent back), refuses the completion on a closed pull
request, and, with the pull requests open, sends the failed task back (an owed start at its implementation place) or
moves the implementation on. The own reviewer's request for changes on GitHub, its report naming no fail, records no
defect of `a`, whose work is on main: since INFRA-3570 spec v135 ("A review round") no review on GitHub decides a round
of work on main, and the reviewer is told once that the request decides nothing (`tellRequestOnMain`). -/
theorem controls :
    (step testerMerged (NewReport 200 (tester VerdictFail))).2.all (fun f => f.kind != EffectRefuse) = true ∧
    ((step testerMerged (NewReport 200 (tester VerdictFail))).2.filter (fun f => f.kind == EffectRecordDefect)).map
      (fun f => f.defect.task) = ["a"] ∧
    NoneSentBack testerMerged (step testerMerged (NewReport 200 (tester VerdictFail))) ∧
    (step reviewerMerged (NewReport 200 reviewer)).2.all (fun f => f.kind != EffectRefuse) = true ∧
    ((step reviewerMerged (NewReport 200 reviewer)).2.filter (fun f => f.kind == EffectRecordDefect)).map
      (fun f => f.defect.task) = [] ∧
    NoneSentBack reviewerMerged (step reviewerMerged (NewReport 200 reviewer)) ∧
    (step plainMerged (NewReport 200 (tester VerdictFail))).2.all (fun f => f.kind != EffectRefuse) = true ∧
    ((step plainMerged (NewReport 200 (tester VerdictFail))).2.filter (fun f => f.kind == EffectRecordDefect)).map
      (fun f => f.defect.task) = ["a"] ∧
    NoneSentBack plainMerged (step plainMerged (NewReport 200 (tester VerdictFail))) ∧
    (step attesterMergedCase (NewReport 200 tFails)).2.all (fun f => f.kind != EffectRefuse) = true ∧
    ((step attesterMergedCase (NewReport 200 tFails)).2.filter (fun f => f.kind == EffectRecordDefect)).map
      (fun f => f.defect.task) = ["t"] ∧
    NoneSentBack attesterMergedCase (step attesterMergedCase (NewReport 200 tFails)) ∧
    (step inputsMergedCase (NewReport 200 tFails)).2.all (fun f => f.kind != EffectRefuse) = true ∧
    ((step inputsMergedCase (NewReport 200 tFails)).2.filter (fun f => f.kind == EffectRecordDefect)).map
      (fun f => f.defect.task) = ["a", "c"] ∧
    NoneSentBack inputsMergedCase (step inputsMergedCase (NewReport 200 tFails)) ∧
    ((step closedPullCase (NewReport 200 implementer)).2.map (·.refuse.code)) = ["HANDOFF_NO_PULL_REQUEST"] ∧
    owesAt (step testerOpen (NewReport 200 (tester VerdictFail))).2 "a" 2 = true ∧
    owesAt (step reviewerOpen (NewReport 200 reviewer)).2 "a" 2 = true ∧
    owesAt (step plainOpen (NewReport 200 (tester VerdictFail))).2 "a" 2 = true ∧
    owesAt (step againOpen (NewReport 200 tFails)).2 "t" 1 = true ∧
    owesAt (step (at_ 2) (NewReport 200 implementer)).2 "a" 3 = true := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- A late review's outcome holds the report's step effect where its completed row names a record: the settle keeps
the stepping's effects. -/
theorem late_reports {s : State} {t : Core.Time} {r : Report} {out : State × List Effect}
    (hrec : ((completedRow s t r).record != "") = true) (h : LateReviewOutcome s t r out) :
    ∃ f ∈ out.2, f.kind = EffectReportStep := by
  obtain ⟨st, hS, -, -, -, -, -, l, recorded, heff, -, hsame⟩ := h
  obtain ⟨m, hm, -⟩ := MergedFailureFrames.kindsKept_settleAttestations st
  have hr : reportStep s t r = [reportStepEffect s t r] := by unfold reportStep; rw [if_pos hrec]
  rw [hr] at hsame
  have hmem : unId (reportStepEffect s t r) ∈ recorded.map unId := by
    unfold Same at hsame; rw [hsame]; simp
  obtain ⟨g, hg, hge⟩ := List.mem_map.1 hmem
  subst hS
  refine ⟨g, ?_, congrArg Effect.kind hge⟩
  show g ∈ (settleAttestations st).effects
  rw [hm, heff]
  exact List.mem_append_left _ (List.mem_append_right _ hg)

/-- Clause 41 refuses a plant that reruns, at `attesterMergedCase`, the task whose own work is on main. -/
theorem refutes_own_of {out : State × List Effect}
    (hrep : out.2.all (fun f => f.kind != EffectReportStep) = true)
    (hne : out ≠ ((settleAttestations (readStep attesterMergedCase 200 tFails (rateStep attesterMergedCase 200 tFails
        (returnWork (failureSt attesterMergedCase 200 tFails).2 (Case.index attesterMergedCase tFails)
          (failRt attesterMergedCase tFails) (carried attesterMergedCase 200 tFails) ""
          (ended attesterMergedCase 200 tFails) (worked attesterMergedCase 200 tFails))))).s,
       (settleAttestations (readStep attesterMergedCase 200 tFails (rateStep attesterMergedCase 200 tFails
        (returnWork (failureSt attesterMergedCase 200 tFails).2 (Case.index attesterMergedCase tFails)
          (failRt attesterMergedCase tFails) (carried attesterMergedCase 200 tFails) ""
          (ended attesterMergedCase 200 tFails) (worked attesterMergedCase 200 tFails))))).effects)) :
    ¬ ValidReportAdvances (plantAt attesterMergedCase tFails out) := by
  intro h
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -,
    -, -, h41⟩ := h.at attesterMergedCase 200 tFails
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, -, hv, hown, hrec, -⟩ := facts
  rw [plant_at] at h41
  rcases h41 hv hown with hL | ⟨-, pre, hS, rfl⟩
  · obtain ⟨f, hf, hk⟩ := late_reports hrec hL
    have := List.all_eq_true.1 hrep f hf
    simp [hk] at this
  · exact hne hS

theorem refutes_ownTester : ¬ StepMergedNeverBack ownTester := by
  intro h
  have hn := (h testerMerged (NewReport 200 (tester VerdictFail)) contracts.1).1
  rw [show ownTester testerMerged (NewReport 200 (tester VerdictFail)) = _ from plant_at _ _ _] at hn
  exact today_fires.1 hn

theorem refutes_ownReviewer : ¬ StepMergedNeverBack ownReviewer := by
  intro h
  have hn := (h reviewerMerged (NewReport 200 reviewer) contracts.2.1).1
  rw [show ownReviewer reviewerMerged (NewReport 200 reviewer) = _ from plant_at _ _ _] at hn
  exact today_fires.2.1 hn

theorem refutes_plainTester : ¬ StepMergedNeverBack plainTester := by
  intro h
  have hn := (h plainMerged (NewReport 200 (tester VerdictFail)) contracts.2.2.1).1
  rw [show plainTester plainMerged (NewReport 200 (tester VerdictFail)) = _ from plant_at _ _ _] at hn
  exact today_fires.2.2.1 hn

theorem refutes_attesterMerged : ¬ ValidReportAdvances attesterMerged :=
  refutes_own_of today_fires.2.2.2.2.1 today_fires.2.2.2.2.2.2

theorem refutes_inputsMerged : ¬ StepMergedNeverBack inputsMerged := by
  intro h
  obtain ⟨-, -, -, -, -, -, -, -, hT, hC, hl, hsr, hse, hn, hall, -⟩ := facts
  have hS := (h inputsMergedCase (NewReport 200 tFails) contracts.2.2.2).2 rfl hT hC hl hsr hse
    (by show reportedFailureNames inputsMergedCase tFails ≠ []; rw [hn]; decide) hall
  have hb := (hS.2.1 "a" (by show "a" ∈ reportedFailureNames inputsMergedCase tFails; rw [hn]; simp)).1
  rw [show inputsMerged inputsMergedCase (NewReport 200 tFails) = _ from plant_at _ _ _] at hb
  exact today_fires.2.2.2.1 hb

theorem refutes_closedPull : ¬ ValidReportAdvances closedPull := refutes_of facts.1 lengths.2.2.2.2.2

/-- R7's guarantee refutes #10082's refusal where every task the failure names is on main (`testerMerged`). -/
theorem refutes_refusal_main : ¬ StepMergedNeverBack Faults.MergedFailureRefusedPlant.refusing := by
  obtain ⟨-, hT, hC, hl, hsr, hse, hn, hall, -⟩ := facts
  exact Faults.MergedFailureRefusedPlant.refuted_at (e := NewReport 200 (tester VerdictFail)) contracts.1 rfl hT hC hl
    hsr hse (by show reportedFailureNames testerMerged (tester VerdictFail) ≠ []; rw [hn]; decide) hall
    (by decide +kernel)

/-- Clause 2 refutes #10082's refusal of the failure of a task whose own work is on main (`attesterMergedCase`): the
copy takes that report, so its key must be applied. -/
theorem refutes_refusal : ¬ ValidReportAdvances Faults.MergedFailureRefusedPlant.refusing := by
  intro h
  obtain ⟨-, h2, -⟩ := h.at attesterMergedCase 200 tFails
  obtain ⟨-, -, -, -, -, -, -, -, -, -, -, -, -, -, -, hv, -, -, hA⟩ := facts
  have happ := (h2 hv.1 hA).1
  rw [refusal_fires.2.2.2.2.2] at happ
  exact Bool.noConfusion happ

/-- The statement with its cases read from doc.go refuses the plants that `valid_report_advances` refuses. -/
theorem refutes_rule :
    ¬ ValidReportAdvancesRule attesterMerged ∧ ¬ ValidReportAdvancesRule closedPull ∧
    ¬ ValidReportAdvancesRule Faults.MergedFailureRefusedPlant.refusing :=
  ⟨fun h => refutes_attesterMerged ((validReportAdvancesRule_iff _).1 h),
   refutes_rule_of facts.1 lengths.2.2.2.2.2,
   fun h => refutes_refusal ((validReportAdvancesRule_iff _).1 h)⟩

/-- info: 'Workflow.Faults.MergedReturns.contracts' depends on axioms: [propext] -/
#guard_msgs in #print axioms contracts
/-- info: 'Workflow.Faults.MergedReturns.facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms facts
/-- info: 'Workflow.Faults.MergedReturns.today_fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms today_fires
/-- info: 'Workflow.Faults.MergedReturns.refusal_fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refusal_fires
/-- info: 'Workflow.Faults.MergedReturns.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.MergedReturns.refutes_ownTester' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_ownTester
/--
info: 'Workflow.Faults.MergedReturns.refutes_attesterMerged' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_attesterMerged
/--
info: 'Workflow.Faults.MergedReturns.refutes_inputsMerged' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_inputsMerged
/--
info: 'Workflow.Faults.MergedReturns.refutes_refusal_main' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_refusal_main
/-- info: 'Workflow.Faults.MergedReturns.refutes_refusal' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_refusal
/-- info: 'Workflow.Faults.MergedReturns.refutes_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_rule

end Workflow.Faults.MergedReturns
