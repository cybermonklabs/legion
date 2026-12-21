import Cores.PlanWaits.Model
import Cores.Workflow.Witnesses.ReachFinishedOnMain

namespace Workflow.Witnesses.GatePassedOnMain

open Workflow.Progress Workflow.Progress.Close ReachFinishedOnMain

/-- M is the plan's sink. Its branch takes C's work and C's implementation input A.
M is present before A is returned; the trace never inserts a task at its gate. -/
def moving : Task :=
  { (default : Task) with
    id := "m", state := TaskRunning, needs := ["c"], line := [
      { (default : LineStep) with phase := Planning, role := Planner, claim := "pm" },
      { (default : LineStep) with phase := Merging, role := Merger, claim := "mm" }] }

def s0 : State := { r0 with tasks := r0.tasks ++ [moving] }
def s1 : State := factOf step s0 acts1 210 [] []
def s2 : State := factOf step s1 (acts2 s1) 300 [] []
def s3 : State := factOf step s2 (acts3 s2) 420 [] []
def s4 : State := factOf step s3 (acts4 s3) 500 [] []
def s5 : State := factOf step s4 (acts5 s4) 610 [] []

def needsRank (id : String) : Nat := if id == "m" then 3 else rank id

/-- The selected plan has one sink, M. B and C attest A; M's plan step does not.
The plan's actual waits are acyclic, not just its ordinary needs. -/
theorem prefix_plan_is_ranked :
    ((PlanWaits.rank [
      ⟨"a", false, "", [], [[⟨1, []⟩]]⟩,
      ⟨"b", false, "", ["a"], [[⟨1, ["a"]⟩]]⟩,
      ⟨"c", false, "", ["a", "b"], [[⟨1, ["a"]⟩]]⟩,
      ⟨"m", true, "", ["c"], [[⟨1, []⟩]]⟩]).map Prod.fst) = some true := by
  decide +kernel

theorem prefix_first_fact : FactActs step 210 [] [] s0 [] acts1 := by
  refine ⟨trivial, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

set_option maxRecDepth 100000 in
theorem prefix_second_fact : FactActs step 300 [] [] s1 [] (acts2 s1) := by
  refine ⟨trivial, _, [], gitHub_merge s1 (by unfold GitHubWrite; decide +kernel), by contract_dec needsRank,
    by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨by decide +kernel, by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩

theorem prefix_third_fact : FactActs step 420 [] [] s2 [] (acts3 s2) := by
  refine ⟨trivial, [], [(aRun.task, aRun.place)], .startRun s2 aRun (by decide +kernel) (by decide +kernel),
    by contract_dec needsRank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨trivial, ?_, ?_, trivial, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

theorem prefix_fourth_fact : FactActs step 500 [] [] s3 [] (acts4 s3) := by
  refine ⟨trivial, [], [], .readAnswer s3 0 answer "d-a" "c-a" (by decide +kernel) (by decide +kernel)
    (by decide +kernel), by contract_dec needsRank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨by decide +kernel, by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩

theorem prefix_fifth_fact : FactActs step 610 [] [] s4 [] (acts5 s4) := by
  refine ⟨trivial, _, [], .joinAnswer s4 2 "hc1" [{ key := "a", head := "h1" }, { key := "b", head := "hb" }]
    (by decide +kernel), by contract_dec needsRank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨trivial, [], [(cRun.task, cRun.place)], .startRun _ cRun (by decide +kernel) (by decide +kernel),
    by contract_dec needsRank, by decide +kernel, by decide +kernel, ?_⟩
  refine ⟨trivial, ?_, ?_, trivial, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel


/-- Before the external merge, A is still passed and its report at the old head is stale.
C's new report passed, and M has yet to start. -/
theorem prefix_reaches_passed :
    Inv s0 ∧ Kept s0 ∧ (s5.tasks.getD 0 default).state = TaskPassed ∧
      (s5.tasks.getD 0 default).passedHead = "h1" ∧
      (s5.tasks.getD 1 default).state = TaskDone ∧
      (evidenceOf s5.evidence "a" "b" 1).1.sourceHead = "h0" ∧
      (evidenceOf s5.evidence "a" "c" 1).1.sourceHead = "h1" ∧ Unstarted (s5.tasks.getD 3 default) := by
  exact ⟨by inv_dec needsRank, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel⟩

/-- The person merges A's own pull at the current passed head. This is a GitHub fact,
not an assignment of the task's state or of its passed head. -/
def mergeA (s : State) : List Task := s.tasks.set 0 { s.tasks.getD 0 default with
  pullState := PullRequestMerged, pullHead := "h1", pullRepo := "o/r", pullNumber := 13 }

def aOnMain : State := withTask s5 0 ((mergeA s5).getD 0 default)

theorem person_merge_write : EngineWrite s5 aOnMain (mergeTakes s5 (mergeA s5)) [] := by
  have h : GitHubWrite s5 s5.pullRequest s5.rows (mergeA s5) := by unfold GitHubWrite; decide +kernel
  exact .gitHub s5 _ s5.linked s5.rows _ h

def cRead : List Input := [{ key := "a", head := "h1" }, { key := "b", head := "hb" }, { key := "head:c", head := "hc1" }]
def readC : State := withTask aOnMain 2 (answeredTask aOnMain (aOnMain.tasks.getD 2 default) cRead "c-read" "c-compare")
def cSettled : State := (step readC (NewSettle 620)).1

theorem c_answers_its_read : EngineWrite aOnMain readC [] [] := by
  exact EngineWrite.readAnswer aOnMain 2 cRead "c-read" "c-compare"
    (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)

def mWaiting : State := withTask cSettled 3 (joinWaiting (cSettled.tasks.getD 3 default))
def mInputs : List Input := [{ key := "a", head := "h1" }, { key := "attestation:a:c:1", head := "hc1" },
  { key := "c", head := "hc1" }]
def mJoined : State := withTask mWaiting 3 { mWaiting.tasks.getD 3 default with
  wait := "", joinedHead := "hm", joinedInputs := mInputs }

theorem start_asks_join : EngineWrite cSettled mWaiting [] [] := by
  apply EngineWrite.readyJoin <;> decide +kernel

theorem join_answer_is_current : EngineWrite mWaiting mJoined [("m", 1)] [] := by
  exact EngineWrite.joinAnswer mWaiting 3 "hm" mInputs (by decide +kernel)

def mStart : Owe := { (default : Owe) with task := "m", place := 1, role := Planner, phase := Planning, claim := "pm" }
def mStarted : State := (step mJoined (NewAwaitAgent 630 mStart)).1

def mPassed : State := (step mStarted (NewReport 640 { (default : Report) with
  key := "m-plan", claim := "pm", role := Planner, task := "m", generation := 3, serving := 3, entry := 1,
  commit := "hm", record := "m-record", version := 1, session := "s-m" })).1

def mRead : List Input := putInput mInputs { key := "head:m", head := "hm" }
def mReadAnswered : State := withTask mPassed 3 (answeredTask mPassed (mPassed.tasks.getD 3 default) mRead "m-read" "m-compare")

theorem m_answers_its_read : EngineWrite mPassed mReadAnswered [] [] := by
  exact EngineWrite.readAnswer mPassed 3 mRead "m-read" "m-compare"
    (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)

theorem m_reaches_its_own_gate :
    let m := mReadAnswered.tasks.getD 3 default
    let a := mReadAnswered.tasks.getD 0 default
    let b := mReadAnswered.tasks.getD 1 default
    let x : Stepping := { s := mReadAnswered, effects := [], «at» := 650 }
    a.state = TaskPassed ∧ onMain a = true ∧ Finished a = true ∧
    b.state = TaskDone ∧ reads x.s.tasks m.id a.id = true ∧ AtMergeGate m ∧
    passedHeadCurrent x.s m = true ∧ gateInputCovered x.s m b 1 a.id = false ∧
    (mergeAttested x 3).1 = false ∧ staleAttesterMoves x.s = [] := by
  decide +kernel

end Workflow.Witnesses.GatePassedOnMain
