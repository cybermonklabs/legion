import Cores.Workflow.ProgressKeptAll
import Cores.Workflow.Faults.ProgressReadmitOwes

/-!
# HeadsUnrecordedStall: the stall the stated exclusion `headsUnrecorded` names (INFRA-6532)

The owner withdrew rule 16b on 2026-12-20 (LEGION 18:28Z): no Go refuses a pass at no commit. Go's completion route
holds only the implementer, the merger and a deployment role to a commit (`api/handoff.go:351-353`), and a task that
implements nothing records its passed head from its row's commit, else its own pull request's head
(`core/workflow/attest.go:710-723`, `passAttested`). So the planner's completion of the last step of a task that
implements nothing and has no pull request of its own, naming no commit, passes the task at the head "", and a dependent
whose join reads it waits forever: `joinInputs` is never ready at an input with no head, so its join, its finish and its
gate never move. The guarantee states this configuration as an exclusion (`Close.StatedExcluded.headsUnrecorded`,
LEGION's yes, 18:36Z), pending the finish of a task with no work (t-g1-mnp): LEGION 2026-12-20 18:32Z, a task with no
work finishes and a dependent's join treats its input as finished, contributing no head; MergerNoPullMain builds it;
this field and `nothingToMerge` come out together when it lands.

The stall is one `Progressing` does not see: `p`, passed at "", has its own read due (M4), and the read of a head ""
never stands (`readStands_noHead`), so M4 counts a read that can never stand, and `w` counts a move by waiting on `p`
(M6). It is the same kind of hollow move M3's binding to a completion the core takes removed for refused reports
(LEGION 2026-12-20 11:08:59Z, `ReportOpen`).

The fixture: `u` implements and is done at `u1`; `p` implements nothing, needs `u`, joined at `u1`, has no pull request
of its own, and runs its one step, the planner's, its run open; `w` tests, needs `p`, and passed at `w1`. The state keeps
`Inv` and `KeptAll`. The fact: the planner's completion of `p`, then the close.

- `headsUnrecorded_stalls`: the fact meets its contract (`FactActs`) and its loads (`FactLoads`), so the guarantee's
  premises hold; with the completion naming no commit the result keeps `Inv` and passes `p` at "", and `w`, an open
  attester whose join reads `p`, breaks `HeadsRecorded`. `w` has no move of its own and waits only on `p`; `p`'s one
  move of its own is its M4 read, and it waits only on `w`; every move of either rests on that read
  (`moves_rest_on_read`). A further close changes no task and leaves the read due, and the read cannot stand while
  `p`'s joined head is "". Every other field of `Close.StatedExcluded` holds of the result.
- `headsUnrecorded_control`: the same fact with the completion naming `p1` passes `p` at `p1`, keeps `HeadsRecorded`,
  and the settle rejoins `w`, which waits for its join (M5).
-/

namespace Workflow.Witnesses.HeadsUnrecordedStall

open Workflow Workflow.Progress Workflow.Progress.Heads
open Workflow.Progress.Close (HeadsRecorded OpenAttesting)
open Workflow.Faults.ProgressReadmitOwes (not_finishedAttesterUncovered)

instance (s : State) (t : Task) : Decidable (OpenTask s t) := by unfold OpenTask; infer_instance
instance (s : State) (t : Task) : Decidable (OpenAttesting s t) := by unfold OpenAttesting; infer_instance
instance (s : State) (t : Task) : Decidable (Close.WorkUnstood s t) := by unfold Close.WorkUnstood; infer_instance
instance (s : State) : Decidable (Close.WorkNotStanding s) := by unfold Close.WorkNotStanding; infer_instance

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

/-- `p` implements nothing, needs `u`, joined at `u1`, has no pull request of its own, and runs its one step, the
planner's. -/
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
    entry := 1, commit, summary := "planned", body := "{\"plan\":\"done\"}", write := WriteWritten,
    record := "rec-p", version := 1, session := "s-planner" }

/-- The fact: the planner's completion, then the close at time 6 with no engine acts. -/
def fact (commit : String) : List Act := [.event (NewReport 5 (planReport commit))]

def result (commit : String) : State := factOf step before (fact commit) 6 [] []

/-- The plan's needs: `w` above `p` above `u`. -/
def rank (x : String) : Nat := if x = "w" then 2 else if x = "p" then 1 else 0

theorem before_inv : Inv before := by heads_inv_dec rank

theorem before_keptAll : KeptAll before := by decide +kernel

/-- The fact meets its contract, whatever the completion names. -/
theorem fact_ok (commit : String) (h : commit = "" ∨ commit = "p1") :
    FactActs step 6 [] [] before [] (fact commit) := by
  rcases h with rfl | rfl <;>
  exact ⟨trivial, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, rfl, by decide +kernel,
    rfl, trivial⟩

/-- The fact meets `FactActsN`: its report meets the report's contracts (`ReportOK`). -/
theorem fact_okN : FactActsN step 6 [] [] before [] (fact "") :=
  ⟨trivial, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, rfl,
    by decide +kernel, rfl, trivial⟩

/-- The fact's loads (`FactLoads`): its report is of `p`'s step and of its own run, no act inside its close, its
result's lines of the shape, and the report's read names no head. -/
theorem fact_loads : FactLoads step before (fact "") 6 [] [] :=
  ⟨fact_okN, ⟨by decide +kernel, by decide +kernel, trivial⟩, trivial, trivial, by decide +kernel,
    ⟨by decide +kernel, by decide +kernel, trivial⟩, trivial, trivial, by decide +kernel, by decide +kernel⟩

/-- `p` and `w` in the result of the headless completion. -/
def resP : Task := (result "").tasks.getD 1 default
def resW : Task := (result "").tasks.getD 2 default

theorem tasks_p : ∀ t ∈ (result "").tasks, t.id = "p" → t = resP := by decide +kernel
theorem tasks_w : ∀ t ∈ (result "").tasks, t.id = "w" → t = resW := by decide +kernel

/-- `p` is passed at "", not unstarted, its own read due (M4), and it waits only on `w`, an attester of `u` that is not
covered. -/
theorem p_facts : resP.state = TaskPassed ∧ ¬ Unstarted resP ∧ ReadDue (result "") resP ∧
    ∀ u ∈ (result "").tasks, WaitsForCases (result "") resP u → u.id = "w" :=
  ⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩

/-- `w` is passed, not unstarted, its read not due, and it waits only on `p`, its need passed at "". -/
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

/-- **Every move of `p` or `w` rests on `p`'s M4 read**, by induction on `NextMove`: both are passed, so neither is
idle nor waits for its agent or a join; `w`'s read is not due; each waits only on the other. So the one base move of
either is `p`'s read. -/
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
  | waitsOnInput hi =>
    intro hm hid
    exact absurd hi (passed_not_idle (pw_facts _ hm hid).1)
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

/-- The read of a task's own head never stands while its joined head is "": `readStands` asks `ownHeadCovered`, which
asks a joined head (`Attest.lean`, Go's `ReadStands`). -/
theorem readStands_noHead {s : State} {t : Task} (h : t.joinedHead = "") : readStands s t = false := by
  unfold readStands ownHeadCovered
  simp [h]

/-- **The stall `headsUnrecorded` names, which `Progressing` does not see.** From a state that keeps `Inv` and
`KeptAll`, the fact of the planner's completion of `p` naming no commit meets its contract and its loads (the
guarantee's premises). `p` implements nothing and has no pull request of its own, so the copy, as Go, passes it at "".
The result keeps `Inv`, and `w`, an open attester whose join reads `p`, breaks `HeadsRecorded`. `w` has no move of its
own and waits only on `p`; `p`'s one move of its own is its M4 read, and it waits only on `w`; so `w` counts a move
(M6 on `p`'s read) and every move of either rests on that read (`moves_rest_on_read`). The read can never stand: a
further close changes no task and leaves it due, and `p`'s joined head is "" (`readStands_noHead`). M4 counts a read
that can never stand, the same kind of hollow move M3's binding removed for refused reports. Every other field of
`Close.StatedExcluded` holds of the result. -/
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
      ¬ Close.FinishedAttesterUncovered (result "") ∧ ¬ Close.WorkNotStanding (result "") ∧
      Close.NoNothingToMerge (result "") ∧ Close.NoReviewOnMainRefused (result "") ∧
      Close.NoReviewInputsOnMainStall (result "") ∧ OpenRunCurrent (result "") ∧ Close.PendingRulings (result "") := by
  have hpj : resP.joinedHead = "" := by decide +kernel
  refine ⟨before_inv, before_keptAll, fact_ok "" (Or.inl rfl), fact_loads, rfl, by decide +kernel, rfl,
    by heads_inv_dec rank, p_facts.1, by decide +kernel, hpj, by decide +kernel, by decide +kernel,
    passed_not_idle w_facts.1, w_facts.2.2.1, w_facts.2.2.2, passed_not_idle p_facts.1, p_facts.2.2.1,
    p_facts.2.2.2, ?_, moves_rest_on_read reaches, by decide +kernel, by decide +kernel,
    fun _ => readStands_noHead hpj, not_finishedAttesterUncovered (by decide +kernel), by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩
  exact .waitsOn (u := resP) (by decide +kernel) (.need (by decide +kernel) (by decide +kernel) (by decide +kernel))
    (.read (by decide +kernel) p_facts.2.2.1)

/-- **The control**: the same fact with the completion naming `p1` passes `p` at `p1`; the result keeps `Inv` and
`HeadsRecorded`, and the settle rejoins `w`, which waits for its join (M5). -/
theorem headsUnrecorded_control (reaches : Notice → Prop) :
    FactActs step 6 [] [] before [] (fact "p1") ∧ Inv (result "p1") ∧
      ((result "p1").tasks.getD 1 default).state = TaskPassed ∧
      ((result "p1").tasks.getD 1 default).passedHead = "p1" ∧ HeadsRecorded (result "p1") ∧
      NextMove reaches (result "p1") ((result "p1").tasks.getD 2 default) :=
  ⟨fact_ok "p1" (Or.inr rfl), by heads_inv_dec rank, by decide +kernel, by decide +kernel, by decide +kernel,
    .join (by decide +kernel) (by decide +kernel)⟩

/--
info: 'Workflow.Witnesses.HeadsUnrecordedStall.headsUnrecorded_stalls' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms headsUnrecorded_stalls
/--
info: 'Workflow.Witnesses.HeadsUnrecordedStall.headsUnrecorded_control' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms headsUnrecorded_control

end Workflow.Witnesses.HeadsUnrecordedStall
