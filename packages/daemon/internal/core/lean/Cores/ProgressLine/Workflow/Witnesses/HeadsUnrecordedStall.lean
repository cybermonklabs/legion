import Cores.ProgressLine.Workflow.ProgressKeptAll

namespace ProgressLine
open _root_.Workflow

/-!
# A headless pass leaves a dependent attester waiting

A planner can complete a task that implements nothing and has no pull request of its own without naming a commit. The
copy passes that task at the empty head. A dependent attester cannot join it, while `Progressing` counts the passed
task's own read as a move even though a read of the empty head can never stand. `Close.StatedExcluded.headsUnrecorded`
excludes this result.

The fixture has a done implementation `u`, a planner task `p` that needs `u`, and a passed attester `w` that needs `p`.
The control reports a nonempty commit and shows that `w` waits for its join.
-/

namespace Workflow.Witnesses.HeadsUnrecordedStall

open Workflow Workflow.Progress Workflow.Progress.Heads
open Workflow.Progress.Close (HeadsRecorded OpenAttesting)

instance (s : State) (t : Task) : Decidable (OpenTask s t) := by unfold OpenTask; infer_instance
instance (s : State) (t : Task) : Decidable (OpenAttesting s t) := by unfold OpenAttesting; infer_instance
instance (s : State) (t : Task) : Decidable (Close.WorkUnstood s t) := by unfold Close.WorkUnstood; infer_instance
instance (s : State) : Decidable (Close.WorkNotStanding s) := by unfold Close.WorkNotStanding; infer_instance

/-- An uncovered finished attester is absent if every uncovered attester distinct from an open one is unfinished. -/
theorem not_finishedAttesterUncovered {s : State}
    (h : ∀ t ∈ s.tasks, ∀ u ∈ s.tasks, Close.OpenAttesting s t → u.id ≠ t.id →
      u.line.any (fun step => step.attests) = true → attesterCovered s u = false → Finished u = false) :
    ¬ Close.FinishedAttesterUncovered s := by
  rintro ⟨t, u, x, ht, hu, hne, ha, -, -, hc, hf, -⟩
  have := h t ht.1 u hu ht hne ha hc
  rw [hf] at this
  exact absurd this (by decide)

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "LEG-8/impl", implements := true }
def planStep : LineStep :=
  { (default : LineStep) with phase := Planning, role := Planner, claim := "LEG-8/planner" }
def testStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "LEG-8/tester", attests := true }

/-- `u` implements and is done at `u1`. -/
def taskU : Task :=
  { (default : Task) with
    id := "u", line := [implStep], «at» := 1, state := TaskDone, passedHead := "u1", joinedHead := "u1",
    joinedInputs := [{ key := "head:u", head := "u1" }] }

/-- `p` implements nothing, needs `u`, joined at `u1`, has no pull request of its own, and runs its planner step. -/
def taskP : Task :=
  { (default : Task) with
    id := "p", line := [planStep], «at» := 1, state := TaskRunning, needs := ["u"], joinedHead := "u1",
    joinedInputs := [{ key := "u", head := "u1" }], joinAttempt := 1 }

/-- `w` tests, needs `p`, and passed at `w1`. -/
def taskW : Task :=
  { (default : Task) with
    id := "w", line := [testStep], «at» := 1, state := TaskPassed, needs := ["p"], passedHead := "w1",
    joinedHead := "w1" }

def runP : Run :=
  { (default : Run) with task := "p", place := 1, role := Planner, claim := "LEG-8/planner", entry := 1, given := true }

/-- The plan attests; the planner's run of `p`'s step is open. -/
def before : State :=
  { (default : State) with
    issue := "LEG-8", tree := "LEG-8", generation := 2, owner := "LEG-8/architect", attests := true,
    tasks := [taskU, taskP, taskW], runningAgentsKnown := true, runs := [runP],
    openRuns := [{ (default : OpenRun) with
                   generation := 2, task := "p", place := 1, role := Planner, claim := "LEG-8/planner", entry := 1 }] }

/-- The planner completes `p`'s step, naming `commit`. -/
def planReport (commit : String) : Report :=
  { (default : Report) with
    key := "p-plan:" ++ commit, claim := "LEG-8/planner", role := Planner, task := "p", generation := 2, serving := 2,
    entry := 1, commit, summary := "planned", body := "{\"plan\":\"done\"}",
    record := "rec-p", version := 1, session := "s-planner" }

/-- The fact: the planner's completion, then the close at time 6 with no engine acts. -/
def fact (commit : String) : List Act := [.event (NewReport 5 (planReport commit))]

def result (commit : String) : State := factOf step before (fact commit) 6 [] []

/-- The plan's needs: `w` above `p` above `u`. -/
def rank (x : String) : Nat := if x = "w" then 2 else if x = "p" then 1 else 0

theorem before_inv : Inv before := by heads_inv_dec rank

theorem before_keptAll : KeptAll before := by decide +kernel

/-- The fact meets its contract for the empty and nonempty reports. -/
theorem fact_ok (commit : String) (h : commit = "" ∨ commit = "p1") :
    FactActs step 6 [] [] before [] (fact commit) := by
  rcases h with rfl | rfl <;>
  exact ⟨trivial, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, rfl, by decide +kernel,
    rfl, trivial⟩

/-- The headless report meets the extended report contracts. -/
theorem fact_okN : FactActsN step 6 [] [] before [] (fact "") :=
  ⟨trivial, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, rfl,
    by decide +kernel, rfl, trivial⟩

/-- The headless fact meets the loader and event contracts. -/
theorem fact_loads : FactLoads step before (fact "") 6 [] [] :=
  ⟨fact_okN, ⟨by decide +kernel, by decide +kernel, trivial⟩, trivial, trivial, by decide +kernel,
    ⟨by decide +kernel, by decide +kernel, trivial⟩, trivial, trivial, by decide +kernel, by decide +kernel⟩

/-- `p` and `w` in the result of the headless completion. -/
def resP : Task := (result "").tasks.getD 1 default
def resW : Task := (result "").tasks.getD 2 default

theorem tasks_p : ∀ t ∈ (result "").tasks, t.id = "p" → t = resP := by decide +kernel
theorem tasks_w : ∀ t ∈ (result "").tasks, t.id = "w" → t = resW := by decide +kernel

/-- `p` is passed, its read is due, and it waits only on `w`. -/
theorem p_facts : resP.state = TaskPassed ∧ ¬ Unstarted resP ∧ ReadDue (result "") resP ∧
    ∀ u ∈ (result "").tasks, WaitsForCases (result "") resP u → u.id = "w" :=
  ⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩

/-- `w` is passed, its read is not due, and it waits only on `p`. -/
theorem w_facts : resW.state = TaskPassed ∧ ¬ Unstarted resW ∧ ¬ ReadDue (result "") resW ∧
    ∀ u ∈ (result "").tasks, WaitsForCases (result "") resW u → u.id = "p" :=
  ⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩

/-- `p` and `w` are passed, not unstarted, and each waits only on the other. -/
theorem pw_facts : ∀ t ∈ (result "").tasks, t.id = "p" ∨ t.id = "w" →
    t.state = TaskPassed ∧ ¬ Unstarted t ∧
      ∀ u ∈ (result "").tasks, WaitsForCases (result "") t u → u.id = "p" ∨ u.id = "w" := by
  intro t ht hid
  rcases hid with hid | hid
  · obtain rfl := tasks_p t ht hid
    exact ⟨p_facts.1, p_facts.2.1, fun u hu hc => Or.inr (p_facts.2.2.2 u hu hc)⟩
  · obtain rfl := tasks_w t ht hid
    exact ⟨w_facts.1, w_facts.2.1, fun u hu hc => Or.inl (w_facts.2.2.2 u hu hc)⟩

theorem passed_not_idle {t : Task} (h : t.state = TaskPassed) : ¬ Idle t :=
  fun hi => absurd (h.symm.trans hi.1) (by decide)

/-- Every move of `p` or `w` rests on `p`'s read. -/
theorem moves_rest_on_read (reaches : Notice → Prop) :
    ∀ t, NextMove reaches (result "") t → t ∈ (result "").tasks → t.id = "p" ∨ t.id = "w" →
      ReadDue (result "") resP := by
  intro t h
  induction h with
  | owed hi =>
    intro hm hid
    exact absurd hi (passed_not_idle (pw_facts _ hm hid).1)
  | held _ hs =>
    intro hm hid
    exact absurd ((pw_facts _ hm hid).1.symm.trans hs) (by decide)
  | report hi =>
    intro hm hid
    exact absurd hi (passed_not_idle (pw_facts _ hm hid).1)
  | read _ hr =>
    intro hm hid
    rcases hid with hid | hid
    · obtain rfl := tasks_p _ hm hid
      exact hr
    · obtain rfl := tasks_w _ hm hid
      exact absurd hr w_facts.2.2.1
  | join hs =>
    intro hm hid
    exact absurd ((pw_facts _ hm hid).1.symm.trans hs) (by decide)
  | waitsOn _ hw _ ih =>
    intro hm hid
    obtain ⟨hu, hc⟩ := waitsFor_cases hw
    exact ih hu ((pw_facts _ hm hid).2.2 _ hu hc)
  | needsWait hu =>
    intro hm hid
    exact absurd hu (pw_facts _ hm hid).2.1
  | notice _ hn =>
    intro hm hid
    cases hn <;> exact absurd ‹Idle _› (passed_not_idle (pw_facts _ hm hid).1)
  | mergeQueued hq =>
    intro hm hid
    exact absurd hq.1 (passed_not_idle (pw_facts _ hm hid).1)
  | startReady hu =>
    intro hm hid
    exact absurd hu (pw_facts _ hm hid).2.1

/-- A read of a task's own head cannot stand while its joined head is empty. -/
theorem readStands_noHead {s : State} {t : Task} (h : t.joinedHead = "") : readStands s t = false := by
  unfold readStands ownHeadCovered
  simp [h]

/-- The headless completion meets the fact's premises, but leaves an attester waiting on a read that cannot stand. The
other fields of `Close.StatedExcluded` hold of the result. -/
theorem headsUnrecorded_stalls (reaches : Notice → Prop) :
    Inv before ∧ KeptAll before ∧ FactActs step 6 [] [] before [] (fact "") ∧
      FactLoads step before (fact "") 6 [] [] ∧ (planReport "").commit = "" ∧ ImplementsNothing taskP ∧
      taskP.pullState = "" ∧ Inv (result "") ∧
      resP.state = TaskPassed ∧ resP.passedHead = "" ∧ resP.joinedHead = "" ∧
      OpenAttesting (result "") resW ∧ ¬ HeadsRecorded (result "") ∧
      ¬ Idle resW ∧ ¬ ReadDue (result "") resW ∧
      (∀ u ∈ (result "").tasks, WaitsForCases (result "") resW u → u.id = "p") ∧
      ¬ Idle resP ∧ ReadDue (result "") resP ∧
      (∀ u ∈ (result "").tasks, WaitsForCases (result "") resP u → u.id = "w") ∧
      NextMove reaches (result "") resW ∧
      (∀ t, NextMove reaches (result "") t → t ∈ (result "").tasks → t.id = "p" ∨ t.id = "w" →
        ReadDue (result "") resP) ∧
      (closeFact step (result "") 7 [] []).tasks = (result "").tasks ∧
      ReadDue (closeFact step (result "") 7 [] []) resP ∧ (∀ s, readStands s resP = false) ∧
      ¬ Close.FinishedAttesterUncovered (result "") ∧ ¬ Close.WorkNotStanding (result "") := by
  have hpj : resP.joinedHead = "" := by decide +kernel
  refine ⟨before_inv, before_keptAll, fact_ok "" (Or.inl rfl), fact_loads, rfl, by decide +kernel, rfl,
    by heads_inv_dec rank, p_facts.1, by decide +kernel, hpj, by decide +kernel, by decide +kernel,
    passed_not_idle w_facts.1, w_facts.2.2.1, w_facts.2.2.2, passed_not_idle p_facts.1, p_facts.2.2.1,
    p_facts.2.2.2, ?_, moves_rest_on_read reaches, by decide +kernel, by decide +kernel,
    fun _ => readStands_noHead hpj, not_finishedAttesterUncovered (by decide +kernel), by decide +kernel⟩
  exact .waitsOn (u := resP) (by decide +kernel) (.need (by decide +kernel) (by decide +kernel) (by decide +kernel))
    (.read (by decide +kernel) p_facts.2.2.1)

/-- With a nonempty commit, `p` passes at that head and `w` waits for its join. -/
theorem headsUnrecorded_control (reaches : Notice → Prop) :
    FactActs step 6 [] [] before [] (fact "p1") ∧ Inv (result "p1") ∧
      ((result "p1").tasks.getD 1 default).state = TaskPassed ∧
      ((result "p1").tasks.getD 1 default).passedHead = "p1" ∧ HeadsRecorded (result "p1") ∧
      NextMove reaches (result "p1") ((result "p1").tasks.getD 2 default) :=
  ⟨fact_ok "p1" (Or.inr rfl), by heads_inv_dec rank, by decide +kernel, by decide +kernel, by decide +kernel,
    .join (by decide +kernel) (by decide +kernel)⟩

/--
info: 'ProgressLine.Workflow.Witnesses.HeadsUnrecordedStall.headsUnrecorded_stalls' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms headsUnrecorded_stalls
/--
info: 'ProgressLine.Workflow.Witnesses.HeadsUnrecordedStall.headsUnrecorded_control' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms headsUnrecorded_control

end Workflow.Witnesses.HeadsUnrecordedStall

end ProgressLine
