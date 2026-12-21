import Cores.PlanWaits.Model
import Cores.Workflow.GateRules
import Cores.Workflow.Witnesses.ReachFinishedOnMainInput

namespace Workflow.Witnesses.GatePassedOnMain

open Workflow.Progress ReachFinishedOnMain
set_option maxRecDepth 100000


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


/-- The person merges A's own pull at the current passed head. This is a GitHub fact,
not an assignment of the task's state or of its passed head. -/
def mergeA (s : State) : List Task := s.tasks.set 0 { s.tasks.getD 0 default with
  pullState := PullRequestMerged, pullHead := "h1", pullRepo := "o/r", pullNumber := 13 }

def aOnMain : State := { s5 with tasks := mergeA s5 }

theorem person_merge_write : EngineWrite s5 aOnMain (mergeTakes s5 (mergeA s5)) [] := by
  have h : GitHubWrite s5 s5.pullRequest s5.rows (mergeA s5) := by unfold GitHubWrite; decide +kernel
  exact .gitHub s5 _ s5.linked s5.rows _ h

def cRead : List Input := [{ key := "a", head := "h1" }, { key := "b", head := "hb" }, { key := "head:c", head := "hc1" }]
def readC : State := withTask aOnMain 2 (answeredTask aOnMain (aOnMain.tasks.getD 2 default) cRead "c-read" "c-compare")
def cSettled : State := (step readC (NewSettle 620)).1

theorem c_answers_its_read : EngineWrite aOnMain readC [] [] := by
  exact EngineWrite.readAnswer aOnMain 2 cRead "c-read" "c-compare"
    (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)

/-- C's finish lets M start, without requiring that A become `TaskDone`. -/
theorem c_finish_keeps_passed_a :
    (cSettled.tasks.getD 2 default).state = TaskDone ∧
    (cSettled.tasks.getD 0 default).state = TaskPassed ∧
    onMain (cSettled.tasks.getD 0 default) = true := by
  decide +kernel

def mWaiting : State := withTask cSettled 3 (joinWaiting (cSettled.tasks.getD 3 default))
def mInputs : List Input := [{ key := "a", head := "h1" }, { key := "attestation:a:c:1", head := "hc1" },
  { key := "c", head := "hc1" }]
def mJoined : State := withTask mWaiting 3 { mWaiting.tasks.getD 3 default with
  wait := "", joinedHead := "hm", joinedInputs := mInputs }

theorem start_asks_join : EngineWrite cSettled mWaiting [] [] := by
  apply EngineWrite.readyJoin <;> decide +kernel

theorem join_answer_is_current :
    let m := mWaiting.tasks.getD 3 default
    EngineWrite mWaiting mJoined [(m.id, m.«at»)] [] := by
  exact EngineWrite.joinAnswer mWaiting 3 "hm" mInputs (by decide +kernel)

def mStart : Owe := { (default : Owe) with task := "m", place := 1, role := Planner, phase := Planning, claim := "pm" }
def mStarted : State := (step mJoined (NewAwaitAgent 630 mStart)).1

def mRun : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "m", place := 1, role := Planner, claim := "pm", entry := 1 }
def mOpen : State := { mStarted with openRuns := mStarted.openRuns ++ [mRun] }
def mDelivered : State :=
  let start := (mOpen.owed.find? (·.task == "m")).getD default
  (step mOpen (NewDelivered 631 start.effect)).1

theorem m_run_recorded : EngineWrite mStarted mOpen [] [(mRun.task, mRun.place)] := by
  exact .startRun mStarted mRun (by decide +kernel) (by decide +kernel)

def mPassed : State := (step mDelivered (NewReport 640 { (default : Report) with
  key := "m-plan", claim := "pm", role := Planner, task := "m", generation := 3, serving := 3, entry := 1,
  commit := "hm", record := "m-record", version := 1, session := "s-m", body := "{\"plan\":1}" })).1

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
    b.state = TaskDone ∧ reads x.s.tasks m.id a.id = true ∧ m.state = TaskRunning ∧
    m.wait = WaitAttestation ∧ SettleAttest.GateRead m ∧
    passedHeadCurrent x.s m = true ∧ gateInputCovered x.s m b 1 a.id = false ∧
    (mergeAttested x 3).1 = false ∧
      staleAttesterMoves x.s = [.oweOnMain 1 1 "hb" [{ key := "a", head := "h1" }]] := by
  decide +kernel

/-- The same stale check requests A's current head. The planted input check accepts only
done tasks, so it omits that request even though A's last step has already passed. -/
theorem done_only_omits_the_repair :
    let a := mReadAnswered.tasks.getD 0 default
    let b := mReadAnswered.tasks.getD 1 default
    staleGateInput mReadAnswered b 1 a.id = some { key := "a", head := "h1" } ∧
      staleGateInputWith (fun t => t.state == TaskDone) mReadAnswered b 1 a.id = none := by
  decide +kernel

/-- M does not repair stale evidence of a task that has its own merge gate. -/
theorem input_with_own_merge_is_outside_repair :
    let a := mReadAnswered.tasks.getD 0 default
    let b := mReadAnswered.tasks.getD 1 default
    let mergingA := { a with line := a.line ++ [{ (default : LineStep) with phase := Merging, role := Merger }] }
    let s := { mReadAnswered with tasks := mReadAnswered.tasks.set 0 mergingA }
    staleGateInput mReadAnswered b 1 a.id = some { key := "a", head := "h1" } ∧
      staleGateInput s b 1 a.id = none := by
  decide +kernel

/-- Without the auxiliary carrier, repeated ordinary settles still cannot move M or B. -/
theorem settle_repeats_the_wait :
    let out := step mReadAnswered (NewSettle 650)
    (out.1.tasks.getD 3 default).wait = WaitAttestation ∧
      (out.1.tasks.getD 3 default).«at» = 1 ∧
      !out.2.any (fun f => (f.kind == EffectJoin && f.join.task == "b") ||
        (f.kind == EffectOweTask && (f.owe.task == "m" || f.owe.task == "b"))) = true ∧
      step out.1 (NewSettle 651) = (out.1, []) := by
  decide +kernel

/-- A person merging M's own pull is a different external fact. It can open the
already-on-main branch of this gate without repairing the older evidence. -/
def mergeM : List Task := mReadAnswered.tasks.set 3 { mReadAnswered.tasks.getD 3 default with
  pullState := PullRequestMerged, pullHead := "hm", pullRepo := "o/r", pullNumber := 14 }

def mOnMain : State := { mReadAnswered with tasks := mergeM }

theorem person_merges_m :
    EngineWrite mReadAnswered mOnMain (mergeTakes mReadAnswered mergeM) [] := by
  exact .gitHub mReadAnswered _ _ _ _ (by unfold GitHubWrite; decide +kernel)

theorem external_merge_opens_the_gate :
    let x : Stepping := { s := mOnMain, effects := [], «at» := 660 }
    let out := step mOnMain (NewSettle 660)
    (mergeAttested x 3).1 = true ∧
      (out.1.tasks.getD 3 default).state = TaskVerifying ∧
      out.2.any (fun f => f.kind == EffectTakeMerge && f.step.task == "m" && f.merge.number == 14) = true := by
  decide +kernel

#print axioms m_reaches_its_own_gate

end Workflow.Witnesses.GatePassedOnMain
