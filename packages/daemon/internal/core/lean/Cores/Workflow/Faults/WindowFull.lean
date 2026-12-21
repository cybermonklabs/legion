import Cores.Workflow.Witnesses.WindowFull

/-!
# The rerun-later window, planted (INFRA-6532)

820d84dc's `Witnesses/RerunLaterWindow.lean` ran this route over `GateFixes.stepB`: the copy of that commit, with Go's
gate. Over today's copy that step is two plants (`Witnesses/WindowFullPlant.lean`), each a copy of `step` that differs
from it in one function (`stepP_copy`):

* Plant G (`oldGate`): the merge's gate holds for another task only where it is not finished (`!inputDone`), so a done
  attester whose own evidence is stale does not hold it (today: `gateInputBlocked`).
* Plant R (`oldRejoin`): the rejoin of an attester runs while a task verifies (today: no rejoin while one does).

`stepOld` carries both; the route is the facts of `Witnesses/WindowFull.lean`, as 820d84dc ran them.

* `window_opens`: Plant G lets `m` through its gate in the pass that finishes `c`, while `k` is done and stale; the next
  pass reruns `k`.
* `input_returns`: `k`'s rerun fails `b`, off main; `b` runs again; `m` stays at its merge.
* `merge_taken_while_input_runs`: GitHub merges #12 and the engine takes `m`'s merge (the writes and their guards are
  `w3_merge_written`, `w3_merge_taken`); `b` still runs.
* `rejoined_while_verifying`: `b` passes at `b2`; Plant R rejoins `k`, whose row failed, though `m` verifies.
* `window_stall`, the gate's red-first witness: `k`'s join is answered (`w6_join_admitted`, its premise the rejoin's
  wait), `k` passes `b` at `b2`; `m` verifies while its own attestation does not cover (its evidence of `b` at `b1`): the
  merge is taken over stale evidence, and the close leaves the state as it is. Today's gate holds `m` until the rerun,
  so on the same route no task verifies (`Witnesses.WindowFull.control_gate_holds`, `window_control_moves`).
  820d84dc found the open tasks `b` and `k` with no next move there. Under LEGION's (B') the uncovered verify is a
  wait, the owner's wait 1, not a stall (`window_edge_only`): `b` waits for `m` (`WaitsFor.verifyingAttester`), whose
  move is the end of its verifying (M10), and `k` waits for its need `b`; every move of an open task takes an edge into
  a finished task, which only that edge gives, so 820d84dc's stall is this route without it: the edge's planted fault.

Which plant the window needs:

* Plant G alone (`stepOldGate`) takes the same route up to `b`'s pass (`gate_alone_same_opening`). Today's rejoin then
  refuses `k` while `m` verifies and holds it for that verifying (`waitVerifying`), so no join of `k` is asked
  (`gate_alone_rejoin_refused`): the historical answer of `k`'s join is outside `EngineWrite.joinAnswer`, whose premise
  is a wait for the join. The read of `b`'s head is still answered (`g5_read_admitted`), and there too `m` verifies
  uncovered (`gate_alone_stall`); `b` waits on `m` through the edge to it and `k` for the end of `m`'s verifying
  (`gate_alone_edge_only`), so without the verifying's waits neither would move. Plant G alone suffices.
* Plant R alone (`stepOldRejoin`) never reaches a merge: today's gate holds `m` while `k` is done and stale
  (`Witnesses.WindowFull.control_gate_holds`), so no task verifies, the unguarded rejoin rejoins as the guarded one does,
  and the route is today's (`rejoin_alone_is_control`), which progresses (`Witnesses.WindowFull.control_progresses`).
-/

namespace Workflow.Faults.WindowFull

set_option maxRecDepth 100000
set_option maxHeartbeats 4000000

open Workflow Workflow.Progress Workflow.Progress.Close
open Workflow.Witnesses.WindowFullPlant Workflow.Witnesses.WindowFull

/-! ## Both plants -/

def w1 : State := r1 stepOld
def w2 : State := r2 stepOld
def w3e : State × List Effect := r3e stepOld
def w3 : State := r3 stepOld
def w4 : State := factMerge stepOld w3
def w4p : State := factPR stepOld w4
def w5 : State := factB stepOld w4p
def w6 : State := factJoin3 stepOld w5
def w7 : State := factPass stepOld w6

/-- **Plant G opens the window.** At `w0` the rerun does not take `k`: it is done and its evidence of `a` is stale, but
its join waits on `c`. Fact 1's first pass moves `c` on, which Plant G's gate finishes, and lets `m` through to its
merge, its merger's start owed; its next pass reruns `k`, which waits for its join. -/
theorem window_opens :
    rerunsDone w0 (w0.tasks.getD 3 default) = false ∧ (w0.tasks.getD 3 default).state = TaskDone ∧
      ownEvidenceStale w0 (w0.tasks.getD 3 default) = true ∧
      (w1.tasks.getD 4 default).«at» = 2 ∧ (w1.tasks.getD 4 default).state = TaskRunning ∧
      (w1.tasks.getD 4 default).wait = "" ∧ w1.owed.any (fun o => o.task == "m" && o.role == Merger) = true ∧
      (w1.tasks.getD 3 default).state = TaskRunning ∧ (w1.tasks.getD 3 default).wait = WaitJoin := by
  decide +kernel

/-- **`k`'s rerun fails `b` while the merge is pending**: no refusal, `b` runs at its implementation with its start
owed, `k` waits for its attestation, and `m` stays at its merge. -/
theorem input_returns :
    w3e.2.any (fun e => e.kind == EffectRefuse) = false ∧
      (w3.tasks.getD 1 default).state = TaskRunning ∧ w3.owed.any (fun o => o.task == "b") = true ∧
      (w3.tasks.getD 3 default).wait = WaitAttestation ∧
      (w3.tasks.getD 4 default).«at» = 2 ∧ (w3.tasks.getD 4 default).state = TaskRunning := by
  decide +kernel

/-- **The merge is taken while `b` runs**: `m` verifies, `b` still at its implementation. -/
theorem merge_taken_while_input_runs :
    (w4.tasks.getD 4 default).state = TaskVerifying ∧ (w4.tasks.getD 1 default).state = TaskRunning := by
  decide +kernel

/-- **Plant R rejoins `k` while `m` verifies**: `b` passed at `b2`; `k`'s row failed, so the settle rejoins it, and the
unguarded rejoin runs though `m` verifies. -/
theorem rejoined_while_verifying :
    (w5.tasks.getD 1 default).state = TaskPassed ∧ (w5.tasks.getD 1 default).passedHead = "b2" ∧
      (w5.tasks.getD 4 default).state = TaskVerifying ∧ (w5.tasks.getD 3 default).state = TaskRunning ∧
      (w5.tasks.getD 3 default).wait = WaitJoin := by
  decide +kernel

/-- **Plant G takes the merge over stale evidence** (820d84dc's `window_stall`, the gate's red-first witness): at the
window's end `m` verifies while its own attestation does not cover (`attesterCovered`: its evidence of `b` is at `b1`,
`b` passed at `b2`), and the close leaves `w7` as it is. Today's gate holds `m` until the rerun, so on the same route
no task ever verifies (`Witnesses.WindowFull.control_gate_holds`, `window_control_moves`). Under LEGION's (B') the
uncovered verify is a wait, the owner's wait 1 (`window_edge_only`), not a stall; the defect the gate removes is the
merge taken over stale evidence, which 820d84dc showed as a stall before that edge. -/
theorem window_stall :
    w7.outOfWorkflow = false ∧ (w7.tasks.getD 4 default).state = TaskVerifying ∧
      attesterCovered w7 (w7.tasks.getD 4 default) = false ∧
      (w7.tasks.getD 1 default).id ∈ attesterInputs w7 (w7.tasks.getD 4 default) ∧
      (w7.tasks.getD 1 default).state = TaskPassed ∧ (w7.tasks.getD 1 default).passedHead = "b2" ∧
      closeFact stepOld w7 600 [] [] = w7 := by
  decide +kernel

/-- **The planted fault of `WaitsFor.verifyingAttester` on the window's route.** In `w7`, `b` waits for `m`
(`WaitsFor.verifyingAttester`), whose move is the end of its verifying (M10), and `k` waits for its need `b`: every open
task has a next move. No task of `w7` waits for nothing, its agent, a join or a verifying, and no read is due, so every
move of an open task waits, at some link, on a finished task (`moves_through_finished`), which only that edge reaches
(`waitsFor_finished`): without it `b` and `k` have no next move, 820d84dc's stall. -/
theorem window_edge_only :
    (∀ reaches, Progressing reaches w7) ∧
      ∀ (reaches : Notice → Prop) x, NextMove reaches w7 x → x ∈ w7.tasks → Finished x = false →
        ∃ y ∈ w7.tasks, ∃ z, WaitsFor w7 y z ∧ Finished z = true ∧
          (z.wait = WaitVerifying ∨ z.state = TaskVerifying) := by
  have key : (w7.tasks.getD 4 default).state = TaskVerifying ∧
      attesterCovered w7 (w7.tasks.getD 4 default) = false ∧
      (w7.tasks.getD 1 default).id ∈ attesterInputs w7 (w7.tasks.getD 4 default) ∧
      Attesting (w7.tasks.getD 1 default) ∧ w7.tasks.getD 4 default ∈ w7.tasks ∧
      (w7.tasks.getD 4 default).id ≠ (w7.tasks.getD 1 default).id ∧
      (w7.tasks.getD 4 default).line.any (fun step => step.attests) = true ∧
      Finished (w7.tasks.getD 4 default) = true ∧
      Attesting (w7.tasks.getD 3 default) ∧ w7.tasks.getD 1 default ∈ w7.tasks ∧
      (w7.tasks.getD 1 default).id ∈ (w7.tasks.getD 3 default).needs ∧ Finished (w7.tasks.getD 1 default) = false ∧
      (∀ x ∈ w7.tasks, Finished x = false → x = w7.tasks.getD 1 default ∨ x = w7.tasks.getD 3 default) ∧
      (∀ x ∈ w7.tasks, ¬ Idle x ∧ ¬ (x.state = TaskRunning ∧ x.wait = WaitAgent) ∧
        ¬ (x.state = TaskRunning ∧ x.wait = WaitJoin) ∧ ¬ (Attesting x ∧ ReadDue w7 x) ∧ x.wait ≠ WaitVerifying) := by
    decide +kernel
  obtain ⟨hv, hc, hx, hab, hm, hne, hatt, hfm, hak, hb, hn, hbF, hopen, hno⟩ := key
  have mb : ∀ reaches, NextMove reaches w7 (w7.tasks.getD 1 default) := fun _ =>
    NextMove.waitsOn hab (WaitsFor.verifyingAttester hm hne hatt AttestReach.self hx hc hfm (Or.inr hv))
      (NextMove.heldByVerifying (Or.inr hv) ⟨_, hm, hv⟩)
  refine ⟨fun reaches _ x ⟨hxm, hF⟩ => ?_, fun reaches x h hxm hF => ?_⟩
  · rcases hopen x hxm hF with rfl | rfl
    · exact mb reaches
    · exact NextMove.waitsOn hak (WaitsFor.need hb hn hbF) (mb reaches)
  · rcases moves_through_finished hno x h hxm with hvx | ⟨y, hy, z, hw, hFz⟩
    · exact absurd (hF.symm.trans (finished_of_verifying hvx)) (by decide)
    · exact ⟨y, hy, z, hw, hFz, waitsFor_finished hw hFz⟩

/-! ## The writes of the route, each under its guard -/

theorem w2_join_admitted : ∃ P Q, EngineWrite w1 (kJoin w1 "jk2" ins2) P Q := join_admitted _ _ _ (by decide +kernel)

set_option maxRecDepth 100000 in
/-- GitHub's write of #12 merged leaves `m`'s take owed to the fact: `m` stands at its merge, waiting for nothing. -/
theorem w3_merge_written :
    EngineWrite w3 (pullMerged w3) (mergeTakes w3 (mergedTasks w3)) [] ∧ mergeTakes w3 (mergedTasks w3) = [("m", 2)] :=
  ⟨merge_written w3 (by unfold GitHubWrite; decide +kernel), by decide +kernel⟩

theorem w3_merge_taken : ∃ P Q, EngineWrite (pullMerged w3) (mergeTaken w3) P Q :=
  merge_taken w3 (by decide +kernel) (by decide +kernel) (by decide +kernel)

theorem w5_read_admitted : ∃ P Q, EngineWrite w5 (readB w5) P Q :=
  read_admitted _ (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)

/-- The answer of `k`'s join after `b`'s pass meets `EngineWrite.joinAnswer`'s premise only because Plant R rejoined `k`
(`rejoined_while_verifying`). -/
theorem w6_join_admitted : ∃ P Q, EngineWrite (readB w5) (kJoin (readB w5) "jk3" ins3) P Q :=
  join_admitted _ _ _ (by decide +kernel)

theorem w_runs_admitted :
    (∃ P Q, EngineWrite w2 (started w2 (kRun 2)) P Q) ∧ (∃ P Q, EngineWrite w4p (started w4p (bRun 2)) P Q) ∧
      ∃ P Q, EngineWrite w6 (started w6 (kRun 3)) P Q :=
  ⟨started_admitted _ _ (by decide +kernel) (by decide +kernel),
    started_admitted _ _ (by decide +kernel) (by decide +kernel),
    started_admitted _ _ (by decide +kernel) (by decide +kernel)⟩

/-! ## Plant G alone -/

def g4 : State := factMerge stepOldGate (r3 stepOldGate)
def g4p : State := factPR stepOldGate g4
def g5 : State := factB stepOldGate g4p
def g6 : State := factOf stepOldGate g5 [.write (readB g5)] 500 [] []

/-- **Plant G alone takes the same route to the merge's verification**: no rejoin before `b`'s pass meets a task that
verifies, so today's rejoin acts as Plant R's. -/
theorem gate_alone_same_opening :
    r1 stepOldGate = w1 ∧ r2 stepOldGate = w2 ∧ r3 stepOldGate = w3 ∧ g4 = w4 ∧ g4p = w4p := by
  decide +kernel

/-- **Under Plant G alone the rejoin of `k` is refused while `m` verifies**: `b` passed at `b2`, `k`'s join is ready
and its row failed, but `k` runs on, held for `m`'s verifying (`waitVerifying`: it waited for its attestation, and now
waits for that verifying); so after the read of `b`'s head no wait for `k`'s join stands, and the historical answer of
that join is outside `EngineWrite.joinAnswer`. -/
theorem gate_alone_rejoin_refused :
    (g5.tasks.getD 4 default).state = TaskVerifying ∧ (g5.tasks.getD 1 default).state = TaskPassed ∧
      (g5.tasks.getD 3 default).state = TaskRunning ∧ (g5.tasks.getD 3 default).wait = WaitVerifying ∧
      (joinInputs g5.tasks (g5.tasks.getD 3 default)).2 = true ∧ (rowAt g5.rows "k" 1 Tester).verdict = VerdictFail ∧
      ((readB g5).tasks.getD 3 default).wait ≠ WaitJoin := by
  decide +kernel

theorem g5_read_admitted : ∃ P Q, EngineWrite g5 (readB g5) P Q :=
  read_admitted _ (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)

/-- **Plant G alone takes the merge over stale evidence**, before the historical end: after the read of `b`'s head,
`m` verifies while its own attestation does not cover (its evidence of `b` at `b1`, `b` passed at `b2`), and the close
leaves the state as it is. Under (B') that verify is a wait (`gate_alone_edge_only`), not a stall. -/
theorem gate_alone_stall :
    g6.outOfWorkflow = false ∧ (g6.tasks.getD 4 default).state = TaskVerifying ∧
      attesterCovered g6 (g6.tasks.getD 4 default) = false ∧
      (g6.tasks.getD 1 default).id ∈ attesterInputs g6 (g6.tasks.getD 4 default) ∧
      (g6.tasks.getD 1 default).state = TaskPassed ∧ (g6.tasks.getD 1 default).passedHead = "b2" ∧
      closeFact stepOldGate g6 600 [] [] = g6 := by
  decide +kernel

/-- `moves_through_finished` where a task may wait for a verifying (the hold, `waitVerifying`): where no task of `s`
waits for nothing, for its agent or for a join, and none has its read due, every next move is the hold of its task
(M10), or waits, at some link, on a task a verifying holds or that is finished. -/
theorem moves_through_held {reaches : Notice → Prop} {s : State}
    (h : ∀ x ∈ s.tasks, ¬ Idle x ∧ ¬ (x.state = TaskRunning ∧ x.wait = WaitAgent) ∧
      ¬ (x.state = TaskRunning ∧ x.wait = WaitJoin) ∧ ¬ (Attesting x ∧ ReadDue s x)) :
    ∀ x, NextMove reaches s x → x ∈ s.tasks →
      (x.wait = WaitVerifying ∨ x.state = TaskVerifying) ∨
        ∃ y ∈ s.tasks, ∃ z, WaitsFor s y z ∧ (z.wait = WaitVerifying ∨ Finished z = true) := by
  intro x hx
  induction hx with
  | owed hi _ => exact fun hm => absurd hi (h _ hm).1
  | held _ hs hw => exact fun hm => absurd ⟨hs, hw⟩ (h _ hm).2.1
  | report hi _ => exact fun hm => absurd hi (h _ hm).1
  | read ha hr => exact fun hm => absurd ⟨ha, hr⟩ (h _ hm).2.2.2
  | join hs hw => exact fun hm => absurd ⟨hs, hw⟩ (h _ hm).2.2.1
  | waitsOn _ hw _ ih =>
    exact fun hm => Or.inr ((ih hw.mem).elim
      (fun hu => ⟨_, hm, _, hw, hu.elim Or.inl fun hv => Or.inr (finished_of_verifying hv)⟩) id)
  | notice _ hn _ => exact fun hm => by cases hn <;> exact absurd ‹Idle _› (h _ hm).1
  | mergeQueued hq => exact fun hm => absurd hq.1 (h _ hm).1
  | needsWait hu => exact fun hm => absurd hu.idle (h _ hm).1
  | startReady _ hu => exact fun hm => absurd hu.idle (h _ hm).1
  | heldByVerifying hw => exact fun _ => Or.inl hw

/-- **The planted fault of the verifying's waits under Plant G alone.** In `g6`, `b` waits on `m`'s verifying
(`WaitsFor.verifyingAttester`), whose move is the end of that verifying (M10), and `k`, whose rejoin the verifying
refused, waits for it (`WaitVerifying`, M10): every open task has a next move. No task of `g6` waits for nothing, its
agent or a join, and no read is due, so every move of an open task is the hold of a task the verifying holds, or waits,
at some link, on a task the verifying holds or on a finished task (`moves_through_held`), which only the edge into the
verifying `m` reaches (`waitsFor_finished`). Without that edge and the hold, `b` and `k` have no next move:
820d84dc's stall. -/
theorem gate_alone_edge_only :
    (∀ reaches, Progressing reaches g6) ∧
      ∀ (reaches : Notice → Prop) x, NextMove reaches g6 x → x ∈ g6.tasks → Finished x = false →
        ∃ y ∈ g6.tasks, ∃ z, WaitsFor g6 y z ∧ Finished z = true ∧
          (z.wait = WaitVerifying ∨ z.state = TaskVerifying) := by
  have key : (g6.tasks.getD 4 default).state = TaskVerifying ∧
      attesterCovered g6 (g6.tasks.getD 4 default) = false ∧
      (g6.tasks.getD 1 default).id ∈ attesterInputs g6 (g6.tasks.getD 4 default) ∧
      Attesting (g6.tasks.getD 1 default) ∧ g6.tasks.getD 4 default ∈ g6.tasks ∧
      g6.tasks.getD 1 default ∈ g6.tasks ∧
      (g6.tasks.getD 4 default).id ≠ (g6.tasks.getD 1 default).id ∧
      (g6.tasks.getD 4 default).line.any (fun step => step.attests) = true ∧
      Finished (g6.tasks.getD 4 default) = true ∧ (g6.tasks.getD 3 default).wait = WaitVerifying ∧
      (∀ x ∈ g6.tasks, Finished x = false → x = g6.tasks.getD 1 default ∨ x = g6.tasks.getD 3 default) ∧
      (∀ x ∈ g6.tasks, ¬ Idle x ∧ ¬ (x.state = TaskRunning ∧ x.wait = WaitAgent) ∧
        ¬ (x.state = TaskRunning ∧ x.wait = WaitJoin) ∧ ¬ (Attesting x ∧ ReadDue g6 x)) := by
    decide +kernel
  obtain ⟨hv, hc, hx, hab, hm, hb, hne, hatt, hfm, hkw, hopen, hno⟩ := key
  have edge : WaitsFor g6 (g6.tasks.getD 1 default) (g6.tasks.getD 4 default) :=
    WaitsFor.verifyingAttester hm hne hatt AttestReach.self hx hc hfm (Or.inr hv)
  refine ⟨fun reaches _ x ⟨hxm, hF⟩ => ?_, fun reaches x h hxm hF => ?_⟩
  · rcases hopen x hxm hF with rfl | rfl
    · exact NextMove.waitsOn hab edge (NextMove.heldByVerifying (Or.inr hv) ⟨_, hm, hv⟩)
    · exact NextMove.heldByVerifying (Or.inl hkw) ⟨_, hm, hv⟩
  · rcases moves_through_held hno x h hxm with (_ | hvx) | ⟨y, hy, z, hw, _ | hFz⟩
    · exact ⟨_, hb, _, edge, hfm, Or.inr hv⟩
    · exact absurd (hF.symm.trans (finished_of_verifying hvx)) (by decide)
    · exact ⟨_, hb, _, edge, hfm, Or.inr hv⟩
    · exact ⟨y, hy, z, hw, hFz, waitsFor_finished hw hFz⟩

/-! ## Plant R alone -/

/-- **Plant R alone is today's route**: today's gate holds `m` at its test, so GitHub's merge of #12 would owe no take
(`m` does not stand at its merge), no task verifies, and the unguarded rejoin acts as the guarded one on every fact. -/
theorem rejoin_alone_is_control :
    mergeTakes (r3 stepOldRejoin) (mergedTasks (r3 stepOldRejoin)) = [] ∧
      controlRoute stepOldRejoin = controlRoute step := by
  decide +kernel

/-- info: 'Workflow.Faults.WindowFull.window_opens' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms window_opens
/-- info: 'Workflow.Faults.WindowFull.input_returns' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms input_returns
/--
info: 'Workflow.Faults.WindowFull.merge_taken_while_input_runs' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms merge_taken_while_input_runs
/--
info: 'Workflow.Faults.WindowFull.rejoined_while_verifying' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms rejoined_while_verifying
/-- info: 'Workflow.Faults.WindowFull.window_stall' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms window_stall
/-- info: 'Workflow.Faults.WindowFull.window_edge_only' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms window_edge_only
/-- info: 'Workflow.Faults.WindowFull.w2_join_admitted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms w2_join_admitted
/-- info: 'Workflow.Faults.WindowFull.w3_merge_written' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms w3_merge_written
/-- info: 'Workflow.Faults.WindowFull.w3_merge_taken' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms w3_merge_taken
/-- info: 'Workflow.Faults.WindowFull.w5_read_admitted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms w5_read_admitted
/-- info: 'Workflow.Faults.WindowFull.w6_join_admitted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms w6_join_admitted
/-- info: 'Workflow.Faults.WindowFull.w_runs_admitted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms w_runs_admitted
/--
info: 'Workflow.Faults.WindowFull.gate_alone_same_opening' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms gate_alone_same_opening
/--
info: 'Workflow.Faults.WindowFull.gate_alone_rejoin_refused' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms gate_alone_rejoin_refused
/-- info: 'Workflow.Faults.WindowFull.g5_read_admitted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms g5_read_admitted
/-- info: 'Workflow.Faults.WindowFull.gate_alone_stall' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gate_alone_stall
/-- info: 'Workflow.Faults.WindowFull.moves_through_held' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms moves_through_held
/--
info: 'Workflow.Faults.WindowFull.gate_alone_edge_only' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms gate_alone_edge_only
/--
info: 'Workflow.Faults.WindowFull.rejoin_alone_is_control' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms rejoin_alone_is_control

end Workflow.Faults.WindowFull
