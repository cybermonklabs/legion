import Cores.Workflow.Witnesses.RerunUnmerged
import Cores.Workflow.ProgressCloseCx
import Cores.Workflow.ProgressHeads

/-!
# Guard (a)'s remainder of `FinishedAttesterUncovered`, classified (INFRA-6532)

`Close.FinishedAttesterUncovered` (`ProgressClose.lean`) names an open attesting task whose attestation reaches a
finished attester (done, verifying, or standing as on main) that does not cover its inputs, whose every input but itself
passed its steps, and that neither the rerun of the done attesters (`rerunsDone`) nor the rejoin of a passed attester
takes. With the stale-evidence rerun on this copy (`Step.lean`'s `rerunsDone`: LEGION 2026-12-18 08:34Z, 15:08Z and
20:55Z), a stale done attester whose join is ready is left out only by guard (a): the issue out of the workflow, or a
task of it verifying. A verifying attester is never rerun: `rerunsDone` takes only a done task. This module classifies
the two cases.

## (i) The issue out of the workflow: the guarantee does not ask

`Progressing` reads only an issue that wants agents: `s.outOfWorkflow = false → ∀ t, OpenTask s t → NextMove reaches s
t` (`Progress.lean`, R36: "An issue in backlog wants no agents"). `not_asked` is that text: out of the workflow every
state progresses, so the case needs no exclusion. The loader reads the issue out where its Dispatch status is triage,
icebox, backlog or done, or its phase is done (`corerun/workflowcore/load.go:87`, `record/project.go:58, 146-148`,
`pods/pods.go:781-783` at daemon-cutover dd268761), and no core event takes it back
(`OutOfWorkflowFrame.step_outOfWorkflow`).

## (ii) A task of the issue verifying

In the workflow the heads invariant (`KeptAll.heads`) is `Heads.HeadsKept` or the ended state `Heads.EndedState`.

* The ended state: every task done or verifying, or waiting at no act. The end of a next change with no pull request
  leaves it (done-readers' sequence B2: `endTasks(…, phase.Verifying, record.DoneStatus)`,
  `workflow/next_change.go:603`), and so does a version the judge keeps. No task is open and attesting there, so the
  configuration does not hold (`ended_not_uncovered`). Every core event keeps the ended state (`Heads.step_endedK`),
  and every engine write keeps it or opens a generation that keeps `HeadsKept` (`Heads.write_ended`). The next change a
  version or the judge opens carries the verifying task as done (`VersionRules.openChange`), so no task verifies there
  and guard (a) no longer stops the rerun (`next_change_verifies_nothing`).
* A merge the core took into verifying while another task was open. `takeMerge` (`Step.lean:221-225`) writes
  `TaskVerifying` whatever the other tasks, and the gate of a task on main opens whatever the other tasks (LEGION
  15:49Z, `mergeAttested`, `Attest.lean:979-980`). `Witnesses/RerunUnmerged.lean`'s route to an unmerged head
  (`unmerged_after_second_pull_route`) is such a merge: fact 1's close rejoins `b` and, in the same pass, takes `m`'s
  merge; `b`'s rerun fails `a`; a new own pull request #13 of `a` opens at `a2`, and `a` passes there. The route's end
  `q6` holds the configuration with the verifying merge task `m` as the attester (`verifying_attester_stall`). The
  same route with a second tester `c` of `a`, done and current before the route (`p0`), ends holding it with `c` as the
  attester, which only guard (a) keeps from the rerun (`guarded_tester_stall`, `guard_is_the_block`). The close leaves
  each end as it is, and no next move of the statement names it: this is a stall of the copy. Before `a` passed again
  the route holds no such configuration (`no_stall_before_new_head`), and without `a`'s new own pull request the route
  ends at the refusal of `a`'s completion with none (`no_stall_without_second_pull`, `RerunUnmerged.fact4_refused`).

## Go's side (daemon-cutover dd268761)

Neither end is a state Go's loader gives. Go's core gate still needs every other task done or standing on main, also
for a task on main (`core/workflow/attest.go:802-806`). And Go's loader reads a task as verifying only where the issue's
own state is verifying (`corerun/workflowcore/line.go:213-216`), which the merge's move writes only where no other task
runs, waits or is held (`ownStateAfter`, `workflow/line.go:592-604`, over `tasksPhaseBesides`, `:409-443`; tested by
`TestTheMergeEntersVerifyingOnlyWhereNoOtherTaskRuns`). At fact 1 `b` runs, so Go would leave the issue's own state
empty and read `m` as done: the rerun of a done attester on main (20:55Z) would take it.
-/

namespace Workflow.Witnesses.ReachFinishedVerifying

open Workflow Workflow.Progress Workflow.Progress.Close
open Workflow.Witnesses.RerunUnmerged (aTask bTask bOld mPass q0 q1 q6 r6 mergedM fact2 fact3 fact4 fact5 fact6 prA)

/-! ## (i) Out of the workflow -/

/-- **(i): the guarantee does not ask.** An issue out of the workflow progresses, whatever its tasks: `Progressing`'s
own premise is `s.outOfWorkflow = false`. -/
theorem not_asked (reaches : Notice → Prop) {s : State} (h : s.outOfWorkflow = true) : Progressing reaches s :=
  fun hin => absurd (h.symm.trans hin) (by decide)

/-! ## (ii) The ended state -/

/-- **The ended state holds no such configuration**: each of its tasks is done or verifying, so finished, or waits at
no act, so neither passed nor waiting for its attestation; no task is open and attesting. -/
theorem ended_not_uncovered {s : State} (h : Heads.EndedState s) : ¬ FinishedAttesterUncovered s := by
  rintro ⟨t, -, -, ⟨ht, hF, hA⟩, -⟩
  rcases (h.2 t ht).1 with hd | hu
  · have hfin : Finished t = true := by simp [Finished, inputDone, hd]
    rw [hfin] at hF
    exact absurd hF (by decide)
  · rcases hA with hp | ⟨-, hw⟩
    · rw [hu.1] at hp
      exact absurd hp (by decide +kernel)
    · rw [hu.2.1] at hw
      exact absurd hw (by decide +kernel)

/-- **No task verifies in the next change** (`VersionRules.openChange`): the carry writes the verifying task done, so
guard (a)'s second conjunct no longer holds there. -/
theorem next_change_verifies_nothing (s : State) (w : List Task) :
    VersionRules.verifying (VersionRules.openChange s w) = false := by
  unfold VersionRules.verifying VersionRules.openChange
  rw [List.any_eq_false]
  intro t ht
  rw [List.mem_map] at ht
  obtain ⟨u, -, rfl⟩ := ht
  by_cases h : u.state = TaskVerifying
  · simp [h, TaskDone, TaskVerifying]
  · simp [h]

/-! ## (ii) A merge taken while another task is open: the route's end, `m` the attester -/

/-- **The end of `RerunUnmerged`'s route to an unmerged head holds the configuration, with the verifying merge task as
the attester.** At `q6` the issue is in the workflow and `m` verifies. `a` passed at `a2` and is open and attesting;
`m`, which attests `a`, is finished (verifying), its evidence a pass of `a` at `a1`, so it does not cover `a`; `a` is
its one input and passed; the rerun takes no verifying task and the rejoin no task that is not passed. No task of `q6`
has a next move (`ProgressCloseCx.no_move_all`), and the close leaves it as it is. -/
theorem verifying_attester_stall :
    q6.outOfWorkflow = false ∧ (q6.tasks.getD 2 default).state = TaskVerifying ∧
      FinishedAttesterUncovered q6 ∧ ¬ Progressing (fun _ => True) q6 ∧
      MainGateRoute.closeFact q6 600 = q6 := by
  have key : q6.outOfWorkflow = false ∧ (q6.tasks.getD 2 default).state = TaskVerifying ∧
      OpenAttesting q6 (q6.tasks.getD 0 default) ∧ q6.tasks.getD 2 default ∈ q6.tasks ∧
      (q6.tasks.getD 2 default).id ≠ (q6.tasks.getD 0 default).id ∧
      (q6.tasks.getD 2 default).line.any (fun step => step.attests) = true ∧
      (q6.tasks.getD 0 default).id ∈ attesterInputs q6 (q6.tasks.getD 2 default) ∧
      attesterCovered q6 (q6.tasks.getD 2 default) = false ∧ Finished (q6.tasks.getD 2 default) = true ∧
      (∀ w ∈ q6.tasks, w.id ∈ attesterInputs q6 (q6.tasks.getD 2 default) →
        w.id ≠ (q6.tasks.getD 2 default).id → stepsPassed w = true) ∧
      rerunsDone q6 (q6.tasks.getD 2 default) = false ∧ (q6.tasks.getD 2 default).state ≠ TaskPassed ∧
      q6.tasks.getD 0 default ∈ q6.tasks ∧ Finished (q6.tasks.getD 0 default) = false ∧
      (∀ x ∈ q6.tasks, ¬ Idle x ∧ ¬ (x.state = TaskRunning ∧ x.wait = WaitAgent) ∧
        ¬ (x.state = TaskRunning ∧ x.wait = WaitJoin) ∧ ¬ (Attesting x ∧ ReadDue q6 x)) ∧
      MainGateRoute.closeFact q6 600 = q6 := by
    decide +kernel
  obtain ⟨hout, hv, hOA, hu, hne, ha, hx, hc, hf, hall, hrd, hnp, ht, htF, hno, hclose⟩ := key
  refine ⟨hout, hv, ⟨q6.tasks.getD 0 default, q6.tasks.getD 2 default, (q6.tasks.getD 0 default).id, hOA, hu, hne, ha,
    AttestReach.self, hx, hc, hf, hall, hrd, fun h => hnp h.1⟩, ?_, hclose⟩
  exact Cx.not_progressing_of hout ht htF (Cx.no_move_all hno _ · ht)

/-! ## (ii) The same route with a done tester: guard (a) the block -/

/-- A test step of `c`'s own claim that attests. -/
def cStep : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "q2", attests := true }

/-- `c`: a second tester of `a`, done; its join holds `a` at `a1`. -/
def cTask : Task :=
  { (default : Task) with
    id := "c", line := [cStep], «at» := 1, state := TaskDone, needs := ["a"], passedHead := "hc", joinedHead := "hc",
    joinedInputs := [{ key := "a", head := "a1" }], joinAttempt := 1 }

/-- `c`'s evidence: a pass of `a` at `a1`, read at `hc`, current at the route's start. -/
def cPass : Attestation :=
  { task := "a", attester := "c", position := 1, entry := 1, attempt := 1, sourceHead := "a1", readHead := "hc",
    verdict := VerdictPass, report := "rec-c" }

/-- `m` as `RerunUnmerged.mTask`, the plan's one sink, needing `c` too; its join took `c` at `hc`. -/
def mNeedsC : Task :=
  { RerunUnmerged.mTask with
    needs := ["a", "b", "c"]
    joinedInputs := [{ key := "a", head := "a1" }, { key := "b", head := "hb" }, { key := "c", head := "hc" },
      { key := "head:m", head := "hm" }] }

/-- `RerunUnmerged.q0` with `c` beside `b`. -/
def p0 : State :=
  { q0 with tasks := [aTask, { bTask with state := TaskPassed }, mNeedsC, cTask], evidence := [bOld, mPass, cPass] }

/-- The facts of `RerunUnmerged`'s route to an unmerged head, from `p0`. -/
def p1 : State := MainGateRoute.factOf p0 [.write (mergedM p0)] 300
def p2 : State := fact2 p1
def p3 : State := MainGateRoute.closeFact (fact3 VerdictFail ["a"] p2).1 340
def p3p : State := (step p3 (NewPullRequest 350 { task := "a", pullRequest := prA, own := true, tells := true })).1
def p4 : State := MainGateRoute.closeFact (fact4 p3p).1 420
def p5 : State := fact5 p4
def p6 : State := MainGateRoute.closeFact (fact6 p5).1 540

/-- **The route with a done tester ends holding the configuration, with that tester as the attester, which guard (a)
alone keeps from the rerun.** At `p6` `m` verifies and the issue is in the workflow; `a` passed at `a2` and is open and
attesting; `c` is done, its evidence a pass of `a` at `a1`, so it is stale and does not cover `a`; its join is ready;
the rerun does not take it. No task of `p6` has a next move, and the close leaves it as it is. -/
theorem guarded_tester_stall :
    p6.outOfWorkflow = false ∧ (p6.tasks.getD 2 default).state = TaskVerifying ∧
      (p6.tasks.getD 3 default).state = TaskDone ∧ ownEvidenceStale p6 (p6.tasks.getD 3 default) = true ∧
      (joinInputs p6.tasks (p6.tasks.getD 3 default)).2 = true ∧ rerunsDone p6 (p6.tasks.getD 3 default) = false ∧
      FinishedAttesterUncovered p6 ∧ ¬ Progressing (fun _ => True) p6 ∧ MainGateRoute.closeFact p6 600 = p6 := by
  have key : p6.outOfWorkflow = false ∧ (p6.tasks.getD 2 default).state = TaskVerifying ∧
      (p6.tasks.getD 3 default).state = TaskDone ∧ ownEvidenceStale p6 (p6.tasks.getD 3 default) = true ∧
      (joinInputs p6.tasks (p6.tasks.getD 3 default)).2 = true ∧
      OpenAttesting p6 (p6.tasks.getD 0 default) ∧ p6.tasks.getD 3 default ∈ p6.tasks ∧
      (p6.tasks.getD 3 default).id ≠ (p6.tasks.getD 0 default).id ∧
      (p6.tasks.getD 3 default).line.any (fun step => step.attests) = true ∧
      (p6.tasks.getD 0 default).id ∈ attesterInputs p6 (p6.tasks.getD 3 default) ∧
      attesterCovered p6 (p6.tasks.getD 3 default) = false ∧ Finished (p6.tasks.getD 3 default) = true ∧
      (∀ w ∈ p6.tasks, w.id ∈ attesterInputs p6 (p6.tasks.getD 3 default) →
        w.id ≠ (p6.tasks.getD 3 default).id → stepsPassed w = true) ∧
      rerunsDone p6 (p6.tasks.getD 3 default) = false ∧ (p6.tasks.getD 3 default).state ≠ TaskPassed ∧
      p6.tasks.getD 0 default ∈ p6.tasks ∧ Finished (p6.tasks.getD 0 default) = false ∧
      (∀ x ∈ p6.tasks, ¬ Idle x ∧ ¬ (x.state = TaskRunning ∧ x.wait = WaitAgent) ∧
        ¬ (x.state = TaskRunning ∧ x.wait = WaitJoin) ∧ ¬ (Attesting x ∧ ReadDue p6 x)) ∧
      MainGateRoute.closeFact p6 600 = p6 := by
    decide +kernel
  obtain ⟨hout, hv, hd, hst, hj, hOA, hu, hne, ha, hx, hc, hf, hall, hrd, hnp, ht, htF, hno, hclose⟩ := key
  refine ⟨hout, hv, hd, hst, hj, hrd, ⟨p6.tasks.getD 0 default, p6.tasks.getD 3 default, (p6.tasks.getD 0 default).id,
    hOA, hu, hne, ha, AttestReach.self, hx, hc, hf, hall, hrd, fun h => hnp h.1⟩, ?_, hclose⟩
  exact Cx.not_progressing_of hout ht htF (Cx.no_move_all hno _ · ht)

/-- **Guard (a) is the block.** `c`'s evidence is current at the route's start, and at its end the same state with `m`
done instead of verifying has the rerun take `c`. -/
theorem guard_is_the_block :
    ownEvidenceStale p0 (p0.tasks.getD 3 default) = false ∧
      rerunsDone { p6 with tasks := p6.tasks.set 2 { (p6.tasks.getD 2 default) with state := TaskDone } }
        (p6.tasks.getD 3 default) = true := by
  decide +kernel

/-! ## Controls: the check fails where the route has not reached the new head -/

/-- **Before `a` passed again no such configuration holds**: after fact 1, on either route, `m` verifies and covers `a`
at `a1`, and `b`, which does not, runs. -/
theorem no_stall_before_new_head : ¬ FinishedAttesterUncovered q1 ∧ ¬ FinishedAttesterUncovered p1 :=
  ⟨Cx.not_finishedAttesterUncovered (by decide +kernel), Cx.not_finishedAttesterUncovered (by decide +kernel)⟩

/-- **Without `a`'s new own pull request none holds**: `RerunUnmerged`'s own route ends at the refusal of `a`'s
completion, `a` running, `b` running, `m` waiting at its gate on main (`RerunUnmerged.rerun_ends_unmerged`). -/
theorem no_stall_without_second_pull : ¬ FinishedAttesterUncovered r6 :=
  Cx.not_finishedAttesterUncovered (by decide +kernel)

/-- info: 'Workflow.Witnesses.ReachFinishedVerifying.not_asked' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms not_asked
/--
info: 'Workflow.Witnesses.ReachFinishedVerifying.ended_not_uncovered' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms ended_not_uncovered
/--
info: 'Workflow.Witnesses.ReachFinishedVerifying.next_change_verifies_nothing' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms next_change_verifies_nothing
/--
info: 'Workflow.Witnesses.ReachFinishedVerifying.verifying_attester_stall' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms verifying_attester_stall
/--
info: 'Workflow.Witnesses.ReachFinishedVerifying.guarded_tester_stall' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms guarded_tester_stall
/--
info: 'Workflow.Witnesses.ReachFinishedVerifying.guard_is_the_block' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms guard_is_the_block
/--
info: 'Workflow.Witnesses.ReachFinishedVerifying.no_stall_before_new_head' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms no_stall_before_new_head
/--
info: 'Workflow.Witnesses.ReachFinishedVerifying.no_stall_without_second_pull' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms no_stall_without_second_pull

end Workflow.Witnesses.ReachFinishedVerifying
