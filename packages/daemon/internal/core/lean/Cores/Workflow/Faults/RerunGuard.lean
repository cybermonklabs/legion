import Cores.Workflow.Faults.FinishedAttesterUncovered

/-!
# RerunGuard: the rerun of a done attester without guard (a), and after the gate

LEGION's decision of 2026-12-18 15:08Z, from DoneReaders' list (dispatch://INFRA-6532/artifact/done-readers-2026-12-18-md):

- (a) A done attester is rerun only while its issue is in the workflow and no task of it is verifying. The loader reads
  a left task as done (`corerun/workflowcore/line.go:218`), and the engine writes done or left for unfinished tasks when
  an issue leaves the workflow (`linger.go:419-469`) or a next change ends (`next_change.go:603`): a rerun there would
  reopen work nothing can take (rows 1-3). Once a task verifies, R22 hands defects to the next change.
- (b) The rerun runs first in each pass, before any gate is read, so the gate never opens on a tester the same pass
  reruns (P1, rows 9-11: the gate opens on a done tester the same pass reruns, which closes an issue with its checks
  unjudged).

Planted, each refuted with a control:

- `unguardedRerun`: `rerunDone` without guard (a). `RerunsGuarded` (the rerun takes no task out of the workflow or with
  a task verifying) holds of the copy (`guard_rule`) and fails for the unguarded rerun at `outOfFlow` and at `verifying`
  (`refutes_outOfFlow`, `refutes_verifying`). Controls: the copy leaves both states as they were, and on
  `testerFinished` (in the workflow, nothing verifying) the unguarded rerun and the copy's agree.
- `gateFirstPass`: the pass that reads the gate before the rerun (`settlePass`, then `rerunDone`). `GateNotOnRerun r`
  (the gate a pass reads, on the stepping its loop holds at a merge off main after the pre-step `r`, never opens while
  another task is one the pass's rerun takes; a task on main passes its gate whatever the others, `mainGate`) holds of
  the copy, whose pre-step is the rerun (`order_rule`, from
  `StaleEvidence.gate_shut_on_rerun`), and fails where no rerun precedes the gate read (`refutes_order`) at `gateOnDone`,
  P1 as DoneReaders states it: the merge `m` (first in the list, its test not attesting) waits at its gate with its join
  current; `a` implements and stands passed on main at `h1`; `a`'s tester `b` is done with a pass of `a` at `h0`, so the
  rerun takes it. Read before the rerun, `m`'s gate opens (every other task done or on main) and the gate-first settle
  moves `m` on to its merge and only then reruns `b`; the copy reruns `b` first, and `m`'s gate stays shut
  (`facts_order`, `controls_order`).
-/

namespace Workflow.Faults.RerunGuard

open Workflow Workflow.SettleAttest Workflow.StaleEvidence Workflow.Faults.StaleEvidenceStalls
open Workflow.Faults.FinishedAttesterUncovered

/-! ## Guard (a) -/

/-- `rerunsDone` without guard (a). -/
def rerunsDoneUnguarded (s : State) (t : Task) : Bool :=
  t.state == TaskDone && !implements t && !onMain t && (joinInputs s.tasks t).2 &&
    (stepAt t (firstAttesting t)).2 && ownEvidenceStale s t

def unguardedRerun (st : Stepping) : Stepping :=
  if (!st.s.attests || st.s.lingers) = true then st
  else st.s.tasks.foldl (fun x t =>
    if rerunsDoneUnguarded st.s t then rejoinAttester x (taskIndex x.s.tasks t.id).1 else x) st

/-- Guard (a) over a rerun `r`: on an issue out of the workflow, or with a task verifying, the rerun changes no task. -/
def RerunsGuarded (r : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup →
    (st.s.outOfWorkflow = true ∨ ∃ u ∈ st.s.tasks, u.state = TaskVerifying) → (r st).s.tasks = st.s.tasks

/-- The copy keeps it. -/
theorem guard_rule : RerunsGuarded rerunDone := by
  intro st hN hg
  by_cases hi : st.s.attests = false ∨ st.s.lingers = true
  · rw [SettleRepeat.rerunDone_idle st hi]
  · rw [(RerunDone.rerunDone_tasks st hN hi).1]
    conv => rhs; rw [← List.map_id st.s.tasks]
    refine List.map_congr_left fun t _ => ?_
    unfold RerunDone.rerunOf
    cases hr : rerunsDone st.s t
    · rfl
    · obtain ⟨ho, hv⟩ := RerunDone.rerunsDone_guard hr
      rcases hg with hg | ⟨u, hu, huv⟩
      · rw [ho] at hg; exact absurd hg (by decide)
      · exact absurd huv (hv u hu)

/-- `testerFinished` with its issue out of the workflow (a left or closed issue: rows 1-2). -/
def outOfFlow : State := { testerFinished with outOfWorkflow := true }

def verifyingTask : Task :=
  { (default : Task) with id := "v", line := [implStep], «at» := 1, state := TaskVerifying, passedHead := "hv" }

/-- `testerFinished` with a task verifying (a next change: row 3). -/
def verifying : State := { testerFinished with tasks := testerFinished.tasks ++ [verifyingTask] }

theorem facts :
    (outOfFlow.tasks.map (·.id)).Nodup ∧ outOfFlow.outOfWorkflow = true ∧
      (unguardedRerun (at300 outOfFlow)).s.tasks.getD 1 default = Rejoined (outOfFlow.tasks.getD 1 default) ∧
      (unguardedRerun (at300 outOfFlow)).s.tasks ≠ outOfFlow.tasks ∧
    (verifying.tasks.map (·.id)).Nodup ∧ verifyingTask ∈ verifying.tasks ∧ verifyingTask.state = TaskVerifying ∧
      (unguardedRerun (at300 verifying)).s.tasks.getD 1 default = Rejoined (verifying.tasks.getD 1 default) ∧
      (unguardedRerun (at300 verifying)).s.tasks ≠ verifying.tasks := by
  decide +kernel

/-- The controls: on both states the copy's rerun leaves every task as it was, and on `testerFinished` (in the
workflow, nothing verifying) the unguarded rerun and the copy's rejoin `b` alike. -/
theorem controls :
    (rerunDone (at300 outOfFlow)).s.tasks = outOfFlow.tasks ∧
      (rerunDone (at300 verifying)).s.tasks = verifying.tasks ∧
      (unguardedRerun (at300 testerFinished)).s.tasks = (rerunDone (at300 testerFinished)).s.tasks ∧
      (rerunDone (at300 testerFinished)).s.tasks.getD 1 default = Rejoined (testerFinished.tasks.getD 1 default) := by
  decide +kernel

/-- The unguarded rerun reopens `b` on an issue out of the workflow: it breaks guard (a). -/
theorem refutes_outOfFlow : ¬ RerunsGuarded unguardedRerun := by
  intro h
  obtain ⟨hN, ho, -, hne, -⟩ := facts
  exact hne (h (at300 outOfFlow) hN (Or.inl ho))

/-- The unguarded rerun reopens `b` while a task verifies: it breaks guard (a). -/
theorem refutes_verifying : ¬ RerunsGuarded unguardedRerun := by
  intro h
  obtain ⟨-, -, -, -, hN, hv, hvs, -, hne⟩ := facts
  exact hne (h (at300 verifying) hN (Or.inr ⟨verifyingTask, hv, hvs⟩))

/-! ## The pass order (b) -/

/-- The pass that reads the gate first: `settlePass`, then the rerun of the done attesters. -/
def gateFirstPass (st : Stepping) : Stepping := rerunDone (settlePass st)

def gateFirstRounds : Nat → Stepping → Stepping
  | 0, st => st
  | fuel + 1, st =>
    let next := gateFirstPass st
    if next.effects.length == st.effects.length && doneTasks next.s.tasks == doneTasks st.s.tasks then next
    else gateFirstRounds fuel next

def gateFirstSettle (st : Stepping) : Stepping := gateFirstRounds (st.s.tasks.length + 1) st

/-- (b) over the pre-step `r` a pass runs before its loop: the gate the loop reads at a merge `j` whose work is not on
main (on the stepping it holds there, `settleAt`) never opens while another task `k` is one the rerun of the done
attesters takes on the pass's input. A task on main passes its gate whatever the other tasks (LEGION 2026-12-18 15:49Z,
`mainGate`). The copy's pre-step is `rerunDone`; a pass that reads the gate before the rerun has none (`id`). -/
def GateNotOnRerun (r : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup → st.s.attests = true → st.s.lingers = false →
    ∀ j k, j < st.s.tasks.length → k < st.s.tasks.length → j ≠ k →
      rerunsDone st.s (st.s.tasks.getD k default) = true → onMain (st.s.tasks.getD j default) = false →
      ¬ GateOpensAt (settleAt (r st) j) j

/-- The copy keeps it. -/
theorem order_rule : GateNotOnRerun rerunDone := gate_shut_on_rerun

/-- A test step that attests nothing. -/
def plainTest : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t" }

/-- P1's shape (DoneReaders, rows 9-11): `m`, first in the list, merges and waits at its gate, its test row a pass, its
join current (it holds `a` at `h1` and `b` at `hb`) and its own head read; `a` implements and stands passed on main at
`h1` (its own pull request merged); `a`'s tester `b`, off main, is done with a pass of `a` at `h0`. -/
def gateOnDone0 : State :=
  { (default : State) with
    attests := true, runningAgentsKnown := true, movedAt := 100,
    tasks := [
      { (default : Task) with
        id := "m", line := [plainTest, mergeStep], «at» := 1, state := TaskRunning, wait := WaitAttestation,
        needs := ["b"], joinedHead := "hm",
        joinedInputs := [{ key := "a", head := "h1" }, { key := "attestation:a:b:1", head := "r0" },
          { key := "b", head := "hb" }, { key := "head:m", head := "hm" }] },
      { inputAgain with pullState := PullRequestMerged, pullHead := "h1" }, doneTester],
    rows := [{ (default : Row) with
      task := "m", place := 1, role := Tester, claim := "t", commit := "hm", completed := 200, verdict := VerdictPass,
      record := "rec-m", version := 1 }],
    evidence := [oldPass] }

/-- `s` with the read of `m`'s own head standing: the engine wrote the digest of the inputs the read compared, the
inputs `m` needs now on `s` (main's `read:m`, #9982). -/
def withRead (s : State) : State :=
  { s with tasks := s.tasks.set 0 { s.tasks.getD 0 default with
      readCompared := (readInputs s (s.tasks.getD 0 default)).1, readComparedKnown := true } }

def gateOnDone : State := withRead gateOnDone0

/-- The control: `b`'s evidence a pass of `a` at `h1`, so the rerun takes nothing. -/
def gateOnCurrent : State := withRead { gateOnDone0 with evidence := [{ oldPass with sourceHead := "h1" }] }

theorem facts_order :
    (gateOnDone.tasks.map (·.id)).Nodup ∧ gateOnDone.attests = true ∧ gateOnDone.lingers = false ∧
      rerunsDone gateOnDone (gateOnDone.tasks.getD 2 default) = true ∧
      GateOpensAt (settleAt (at300 gateOnDone) 0) 0 ∧
      ((gateFirstSettle (at300 gateOnDone)).s.tasks.getD 0 default).«at» = 2 ∧
      ((gateFirstSettle (at300 gateOnDone)).s.tasks.getD 0 default).wait = "" ∧
      (gateFirstSettle (at300 gateOnDone)).s.tasks.getD 2 default = Rejoined (gateOnDone.tasks.getD 2 default) := by
  decide +kernel

/-- The controls: the copy's settle reruns `b` and leaves `m` waiting at its gate; with `b`'s evidence current the
rerun takes nothing, and the copy's settle and the gate-first settle both move `m` on to its merge. -/
theorem controls_order :
    (settleAttestations (at300 gateOnDone)).s.tasks.getD 2 default = Rejoined (gateOnDone.tasks.getD 2 default) ∧
      ((settleAttestations (at300 gateOnDone)).s.tasks.getD 0 default).wait = WaitAttestation ∧
      ((settleAttestations (at300 gateOnDone)).s.tasks.getD 0 default).«at» = 1 ∧
      rerunsDone gateOnCurrent (gateOnCurrent.tasks.getD 2 default) = false ∧
      (settleAttestations (at300 gateOnCurrent)).s.tasks = (gateFirstSettle (at300 gateOnCurrent)).s.tasks ∧
      ((settleAttestations (at300 gateOnCurrent)).s.tasks.getD 0 default).«at» = 2 := by
  decide +kernel

/-- Read before the rerun, `m`'s gate opens while the rerun takes `b`: a pass without the rerun first breaks (b). -/
theorem refutes_order : ¬ GateNotOnRerun id := by
  intro h
  obtain ⟨hN, ha, hl, hr, hopen, -⟩ := facts_order
  exact h (at300 gateOnDone) hN ha hl 0 2 (by decide) (by decide) (by decide) hr (by decide +kernel) hopen

/-- info: 'Workflow.Faults.RerunGuard.guard_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms guard_rule
/-- info: 'Workflow.Faults.RerunGuard.facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms facts
/-- info: 'Workflow.Faults.RerunGuard.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.RerunGuard.refutes_outOfFlow' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_outOfFlow
/-- info: 'Workflow.Faults.RerunGuard.refutes_verifying' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_verifying
/-- info: 'Workflow.Faults.RerunGuard.facts_order' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms facts_order
/-- info: 'Workflow.Faults.RerunGuard.controls_order' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls_order
/-- info: 'Workflow.Faults.RerunGuard.refutes_order' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_order
/-- info: 'Workflow.Faults.RerunGuard.order_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms order_rule

end Workflow.Faults.RerunGuard
