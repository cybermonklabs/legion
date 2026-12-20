import Cores.Workflow.Witnesses.ReportRefusals

/-!
# An agent's occupant that waits on the input waiting for that agent (INFRA-6532)

One agent runs `u`'s implementation and `w`'s test of `u`: a plan may name one key for both steps when their roles run
on one model (`plan/validate.go:580-614`, `agentReasons` refuses a key's steps only on two models). `w` and `x` test
`u`, which passed at `h0`. `x`'s tester fails `u`, so `u` goes back to its implementation (`returnAttested`,
`core/workflow/attest.go:858-891`). Its entry finds its agent busy, since `w`'s step runs as that agent with no wait
(`agentBusyUnder`, `core/workflow/step.go:453-479`), so `u` waits for the agent (`waitAgent`, `step.go:386-392`). `w`
stays idle at its test with its run open: the fail returns only `u` and the failing attester, and the settle rejoins an
idle attester only once its join is ready (`core/workflow/attest.go:1021-1026`). Every completion of `w`'s run is
refused `ATTESTATION_INPUT_RUNNING` (`u` runs). So `w`'s only move is to wait on `u` (`waitsOnInput`), and `u`'s only
move is the held start whose occupant is `w` (M2): neither has a next move, and the whole fact keeps `Inv`.

- `configuration`: the fact keeps `Inv`; in its result `u` waits for its agent, held by `w`'s step alone, and `w` is an
  idle attester with an unready join, no start owed and no report the core takes.
- `cycle_no_move`: neither `u` nor `w` has a next move; `not_progressing`.
- `control`: the same fact where `u`'s step runs as another agent: `u`'s start is owed (M1), and `w` moves by
  `waitsOnInput`.
-/

namespace Workflow.Witnesses.AgentInputCycle

open Workflow Workflow.Progress Workflow.Progress.SameRun Workflow.Witnesses.ReportRefusals

/-- `u`'s implementation step, run as the agent `k`. -/
def implStep : LineStep :=
  { (default : LineStep) with
    phase := Implementing, role := Implementer, claim := "cu", agent := "k", implements := true,
    type := TypeImplementation }

/-- `w`'s test of `u`, run as the same agent `k`. -/
def testW : LineStep :=
  { (default : LineStep) with
    phase := Testing, role := Tester, claim := "cw", agent := "k", attests := true, type := TypeTesting }

/-- `x`'s test of `u`, run as another agent `y`. -/
def testX : LineStep :=
  { (default : LineStep) with
    phase := Testing, role := Tester, claim := "cx", agent := "y", attests := true, type := TypeTesting }

/-- `u` implements; it passed at `h0`. -/
def uTask : Task :=
  { (default : Task) with
    id := "u", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "h0", joinedHead := "h0",
    joinedInputs := [{ key := "head:u", head := "h0" }] }

/-- `w` tests `u`, joined at `w0`, at its test. -/
def wTask : Task :=
  { (default : Task) with
    id := "w", line := [testW], «at» := 1, state := TaskRunning, needs := ["u"], joinedHead := "w0",
    joinedInputs := [{ key := "u", head := "h0" }], joinAttempt := 1 }

/-- `x` tests `u`, joined at `x0`, at its test. -/
def xTask : Task :=
  { (default : Task) with
    id := "x", line := [testX], «at» := 1, state := TaskRunning, needs := ["u"], joinedHead := "x0",
    joinedInputs := [{ key := "u", head := "h0" }], joinAttempt := 1 }

def wRun : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "w", place := 1, role := Tester, claim := "cw", entry := 3 }

def xRun : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "x", place := 1, role := Tester, claim := "cx", entry := 2 }

/-- `w`'s running step, as the agent `k`. -/
def occW : AgentOccupant := { task := "w", place := 1, agent := "k", claimAgent := "cw", childrenHeld := false }

/-- `x`'s running step, as the agent `y`. -/
def occX : AgentOccupant := { task := "x", place := 1, agent := "y", claimAgent := "cx", childrenHeld := false }

/-- Both testers work, their runs' starts delivered, their steps running; `u` is the given task. -/
def mkBefore (u : Task) : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true, movedAt := 100,
    runningAgentsKnown := true, lastEffect := 9, tasks := [u, wTask, xTask],
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "hp", repo := "o/r", number := 12 },
    runs := [{ (default : Run) with task := "u", place := 1, role := Implementer, claim := "cu", entry := 1, given := true },
             { (default : Run) with task := "w", place := 1, role := Tester, claim := "cw", entry := 3, given := true },
             { (default : Run) with task := "x", place := 1, role := Tester, claim := "cx", entry := 2, given := true }],
    entries := [{ role := Implementer, entry := 1 }, { role := Tester, entry := 3 }],
    openRuns := [wRun, xRun], runningAgents := [occW, occX] }

def before : State := mkBefore uTask

/-- `x`'s tester fails `u` at `x0`. -/
def xFail : Report :=
  { (default : Report) with
    key := "test-x2", claim := "cx", role := Tester, task := "x", generation := 3, serving := 3, entry := 2,
    commit := "x0", verdict := VerdictFail, summary := "u fails", body := "{\"test\":2}", write := WriteWritten,
    record := "rec-x", version := 1, session := "s-x" }

def acts : List Act := [.event (NewReport 200 xFail)]

/-- The fact's result. -/
def after : State := factOf step before acts 300 [] []

/-- The plan's needs: `w` and `x` need `u`. -/
def rank (id : String) : Nat := if id = "u" then 0 else 1

theorem before_inv : Inv before := by rr_inv rank

/-- info: 'Workflow.Witnesses.AgentInputCycle.before_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms before_inv

/-- The fact meets its contract: `x`'s tester's report, then its close. -/
theorem acts_ok : FactActs step 300 [] [] before [] acts := by
  refine ⟨trivial, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- info: 'Workflow.Witnesses.AgentInputCycle.acts_ok' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts_ok

/-- `u` as the fact leaves it. -/
def uA : Task := after.tasks.getD 0 default

theorem tasks_u : ∀ t ∈ after.tasks, t.id = "u" → t = uA := by decide +kernel

theorem tasks_w : ∀ t ∈ after.tasks, t.id = "w" → t = wTask := by decide +kernel

/-- The one task that waits for its agent is `u`. -/
theorem waiting_u : ∀ t ∈ after.tasks, t.wait = WaitAgent → t = uA := by decide +kernel

/-- `w`'s one unpassed join input is `u`. -/
theorem w_input : ∀ v ∈ after.tasks, v.id ∈ joinIds after.tasks wTask →
    (stepsPassed v = false ∨ v.passedHead = "") → v.id = "u" := by decide +kernel

theorem not_attesting {t : Task} (hs : t.state = TaskRunning) (hw : t.wait ≠ WaitAttestation) : ¬ Attesting t := by
  rintro (h | ⟨-, h⟩)
  · rw [hs] at h; exact absurd h (by decide)
  · exact hw h

/-- Every completion `w`'s run can send is refused by rule 14c: `ATTESTATION_INPUT_RUNNING`, since `u` runs. -/
theorem w_refused : ∀ r, RunSends wRun r → ¬ Taken (loadFor after wTask) r := by
  intro r hr hT
  have hne : r.task ≠ "" := by rw [hr.1]; decide
  obtain ⟨ht, -, -, -, hc⟩ := case_same (loadFor after wTask) (sameRun_of_sends hr) hne
  have hcur : Case.current (loadFor after wTask) (sendOf wRun) = true := by decide +kernel
  have hw : (Case.task (loadFor after wTask) (sendOf wRun)).wait = "" := by decide +kernel
  have hl : Case.late (loadFor after wTask) r = false := late_idle (by rw [ht]; exact hw)
  apply hT.2
  refine Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ?_))))
  show AttestRules.attestCode (loadFor after wTask) (Case.task (loadFor after wTask) r)
    (Case.row (loadFor after wTask) r) (Case.entry (loadFor after wTask) r) r
    (Case.current (loadFor after wTask) r) (Case.late (loadFor after wTask) r) ≠ ""
  rw [hl, hc, hcur, ht]
  exact attestCode_running (by decide +kernel) (by decide +kernel) (by decide +kernel) rfl (by decide +kernel)

/-- info: 'Workflow.Witnesses.AgentInputCycle.w_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms w_refused

theorem w_no_report : ¬ ReportOpen after wTask := by
  have hruns : after.openRuns = [wRun] := by decide +kernel
  refine not_reportOpen ?_
  intro o ho _ _ _
  rw [hruns] at ho
  rw [List.mem_singleton.mp ho]
  exact w_refused

/-- info: 'Workflow.Witnesses.AgentInputCycle.w_no_report' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms w_no_report

/-- (a) The fact keeps `Inv`. In its result `u` runs at its implementation and waits for its agent; its held start is
blocked by `w`'s running step alone; `w` is an idle attester whose join is not ready, with its run open, no start
owed, and no completion the core takes; every held start is blocked. -/
theorem configuration :
    Inv after ∧ uA.state = TaskRunning ∧ uA.wait = WaitAgent ∧ phaseAt uA = Implementing ∧ HeldStart after uA 0 ∧
      OccupantHolds after 0 occW ∧ (∀ a, OccupantHolds after 0 a → a = occW) ∧ (∀ j, ¬ EarlierHolds after 0 j) ∧
      wTask ∈ after.tasks ∧ Idle wTask ∧ after.openRuns = [wRun] ∧
      (completionInputs after wTask wTask.«at»).2 = false ∧ ¬ StartOwed after wTask ∧ ReportOwed after wTask ∧
      ¬ ReportOpen after wTask ∧ HeldBlocked after ∧ RunsContract after := by
  have hr : after.runningAgents = [occW] := by decide +kernel
  refine ⟨by rr_inv rank, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, ?_, fun j h => absurd h.1 (Nat.not_lt_zero j), by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, w_no_report, ?_,
    ⟨by decide +kernel, by decide +kernel, by decide +kernel, openRunCurrent_of (by decide +kernel)⟩⟩
  · intro a ha
    have hm := ha.1
    rw [hr] at hm
    exact List.mem_singleton.mp hm
  · intro t ht _ hw i hh
    have htu := waiting_u t ht hw
    subst htu
    have hl : after.agentWaiters.length = 1 := by decide +kernel
    have hi : i = 0 := by have := hh.1; omega
    subst hi
    exact Or.inl ⟨occW, by decide +kernel⟩

/-- info: 'Workflow.Witnesses.AgentInputCycle.configuration' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms configuration

/-- (c) **Neither `u` nor `w` has a next move**, by induction on `NextMove`: `u`'s only move is its held start (M2),
whose one blocker is `w`'s step, and `w`'s only move is to wait on its one unpassed input, `u` (`waitsOnInput`); every
other case needs `u` idle or at another phase, or `w` with a start owed, a report the core takes, or a wait. -/
theorem cycle_no_move (reaches : Notice → Prop) :
    ∀ t, NextMove reaches after t → t ∈ after.tasks → t.id = "u" ∨ t.id = "w" → False := by
  have huS : uA.state = TaskRunning := by decide +kernel
  have huW : uA.wait = WaitAgent := by decide +kernel
  have hnIu : ¬ Idle uA := fun h => absurd (h.2.symm.trans huW) (by decide)
  have hnAu : ¬ Attesting uA := not_attesting huS (by rw [huW]; decide)
  have hnAw : ¬ Attesting wTask := not_attesting rfl (by decide)
  have hnUu : ¬ Unstarted uA := by decide +kernel
  have hnUw : ¬ Unstarted wTask := by decide
  intro t h
  induction h with
  | owed hi hs =>
    intro hm hid
    rcases hid with hid | hid
    · obtain rfl := tasks_u _ hm hid; exact hnIu hi
    · obtain rfl := tasks_w _ hm hid; exact (by decide +kernel : ¬ StartOwed after wTask) hs
  | held i _ hw hh _ _ _ _ ihocc _ =>
    intro hm hid
    rcases hid with hid | hid
    · obtain rfl := tasks_u _ hm hid
      have hl : after.agentWaiters.length = 1 := by decide +kernel
      have hi : i = 0 := by have := hh.1; omega
      subst hi
      exact ihocc occW (by decide +kernel) wTask (by decide +kernel) rfl (by decide +kernel) (Or.inr rfl)
    · obtain rfl := tasks_w _ hm hid; exact absurd hw (by decide)
  | report hi _ hO =>
    intro hm hid
    rcases hid with hid | hid
    · obtain rfl := tasks_u _ hm hid; exact hnIu hi
    · obtain rfl := tasks_w _ hm hid; exact w_no_report hO
  | read ha _ =>
    intro hm hid
    rcases hid with hid | hid
    · obtain rfl := tasks_u _ hm hid; exact hnAu ha
    · obtain rfl := tasks_w _ hm hid; exact hnAw ha
  | join _ hw =>
    intro hm hid
    rcases hid with hid | hid
    · obtain rfl := tasks_u _ hm hid; rw [huW] at hw; exact absurd hw (by decide)
    · obtain rfl := tasks_w _ hm hid; exact absurd hw (by decide)
  | waitsOn ha _ _ _ =>
    intro hm hid
    rcases hid with hid | hid
    · obtain rfl := tasks_u _ hm hid; exact hnAu ha
    · obtain rfl := tasks_w _ hm hid; exact hnAw ha
  | waitsOnInput hi _ _ _ _ _ hv hvid _ hbad _ _ ih =>
    intro hm hid
    rcases hid with hid | hid
    · obtain rfl := tasks_u _ hm hid; exact hnIu hi
    · obtain rfl := tasks_w _ hm hid; exact ih hv (Or.inl (w_input _ hv hvid hbad))
  | needsWait hu _ _ _ _ _ =>
    intro hm hid
    rcases hid with hid | hid
    · obtain rfl := tasks_u _ hm hid; exact hnUu hu
    · obtain rfl := tasks_w _ hm hid; exact hnUw hu
  | notice _ hn _ =>
    intro hm hid
    rcases hid with hid | hid
    · obtain rfl := tasks_u _ hm hid; cases hn <;> exact hnIu ‹Idle _›
    · obtain rfl := tasks_w _ hm hid
      cases hn with
      | acceptance _ hp => exact absurd hp (by decide)
      | pullRequestElsewhere _ _ ht => exact (by decide +kernel : ¬ ReportTaken after wTask) ht
      | mergedIntoIssueBase _ hp _ _ => exact absurd hp (by decide)
      | closeHeld _ hp _ _ _ => exact absurd hp (by decide)
      | pullRequestClosed _ _ hc => exact absurd hc (by decide +kernel)
      | reviewRound _ _ ht => exact (by decide +kernel : ¬ ReportTaken after wTask) ht
  | mergeQueued hq =>
    intro hm hid
    rcases hid with hid | hid
    · obtain rfl := tasks_u _ hm hid; exact hnIu hq.1
    · obtain rfl := tasks_w _ hm hid; exact absurd hq.2.1 (by decide)
  | startReady hu _ =>
    intro hm hid
    rcases hid with hid | hid
    · obtain rfl := tasks_u _ hm hid; exact hnUu hu
    · obtain rfl := tasks_w _ hm hid; exact hnUw hu

/-- info: 'Workflow.Witnesses.AgentInputCycle.cycle_no_move' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cycle_no_move

theorem not_progressing (reaches : Notice → Prop) : ¬ Progressing reaches after := fun hp =>
  cycle_no_move reaches wTask (hp (by decide +kernel) wTask ⟨by decide +kernel, by decide⟩) (by decide +kernel)
    (Or.inr rfl)

/-- info: 'Workflow.Witnesses.AgentInputCycle.not_progressing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms not_progressing

/-- `u`'s step run as another agent, `z`. -/
def implFree : LineStep := { implStep with agent := "z" }

def beforeFree : State := mkBefore { uTask with line := [implFree] }

def afterFree : State := factOf step beforeFree acts 300 [] []

/-- (e) The control: the same fact where `u`'s step runs as another agent keeps `Inv`; `u`'s start is owed (M1), and
`w` moves by waiting on it (`waitsOnInput`). -/
theorem control (reaches : Notice → Prop) :
    Inv beforeFree ∧ FactActs step 300 [] [] beforeFree [] acts ∧ Inv afterFree ∧
      StartOwed afterFree (afterFree.tasks.getD 0 default) ∧ NextMove reaches afterFree wTask := by
  refine ⟨by rr_inv rank, by refine ⟨trivial, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel, by rr_inv rank,
    by decide +kernel, ?_⟩
  exact .waitsOnInput (u := afterFree.tasks.getD 0 default) (by decide) (by decide) (by decide +kernel)
    (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (Or.inl (by decide +kernel)) (by decide +kernel) (.owed (by decide +kernel) (by decide +kernel))

/-- info: 'Workflow.Witnesses.AgentInputCycle.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Witnesses.AgentInputCycle
