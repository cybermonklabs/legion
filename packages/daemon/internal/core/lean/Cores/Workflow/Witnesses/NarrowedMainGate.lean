import Cores.Workflow.Witnesses.ReachFinishedVerifying
import Cores.Workflow.Faults.ProgressMergedGateWaits
import Cores.Workflow.Faults.MainGateStalls

/-!
# The on-main gate narrowed to Go's entry into verifying (INFRA-6532)

Option (2) for guard (a)'s remainder (`Witnesses/ReachFinishedVerifying.lean`): narrow the gate of a task on main (LEGION
2026-12-18 15:49Z, `mergeAttested`, `Attest.lean:979-980`) to the condition under which Go's merge enters verifying.
That condition is no other task running, waiting or held (`ownStateAfter` over `tasksPhaseBesides`,
`workflow/line.go:592-604, 409-443` at daemon-cutover dd268761): each other task is passed, verifying or done
(`stepsPassed`). `narrowGate` is that gate; off main it is `mergeAttested`. `stepNarrow` is the copy's step with the
gate replaced and nothing else (`Faults/ProgressMergedGateWaits.stepGate`, which is the copy's step over the copy's gate,
`stepGate_copy`).

## (a) The stalls under the narrowed gate: still reached

`RerunUnmerged`'s route to an unmerged head is written here over any step (`Route`, `run`); over the copy's step it is
that route (`route_faithful`). Under `stepNarrow`:

* With the tester `b` sorting before the merge task `m` (the route as written), fact 1's pass rejoins `b` before it reads
  `m`'s gate, so the narrowed gate stays shut; at the end `m` is rejoined (its join is stale), and no such configuration
  holds (`narrow_b_first_moves`).
* With the tester `z` sorting after `m` (the loader lists tasks in id order), fact 1's pass reads `m`'s gate while `z`
  is still passed. Every other task is passed (`narrow_opens_at_fact1`), so the narrowed gate opens, and `m` takes its
  merge; the same pass then rejoins `z`, whose evidence is stale. The route goes on as before and ends holding the
  configuration with the verifying `m` as the attester (`narrow_verifying_attester_stall`), and, with a done tester `c`
  beside it, with `c` as the attester, which guard (a) alone keeps from the rerun (`narrow_guarded_tester_stall`).

The narrowing reads the other tasks at the gate. It does not read what the same pass does after the gate: the rejoin of
a passed attester whose evidence is stale (`Step.lean:505-508`) runs at that attester's turn. That rejoin is not under
guard (b), which orders only the rerun of a done attester before the gate (`rerunDone`, `Step.lean:568-574`).

## (b) `MainGateWaits` under the narrowed gate: no stall

`Close.MainGateWaits` (`ProgressClose.lean:255-261` at aede0fc8) was a task on main at its gate, its attestation not
covering its inputs, while another task was not done. The other task was passed and waited for that task's coverage, so
each waited for the other. Under the narrowed gate:

* A task on main whose own evidence is stale is rejoined by the waiting rejoin before any gate read
  (`Step.lean:525-527`, LEGION 2026-12-19 02:28:59Z). At `MainGateStalls.stuck`, the aede configuration, the narrowed
  settle rejoins `m` (M5, `narrow_stuck_rejoins`).
* A task on main whose evidence is current waits at the narrowed gate only for a task that is not passed, verifying or
  done, and such a task is not finished, so it waits for it through M6's gate edge (`gate_wait_moves`,
  `WaitsFor.gate`, `Progress.lean:146-148`). Under `Inv`'s `NoHolds` such a task runs. Nothing it waits for is the task
  at the gate: the gate task holds no agent (`waitAttestation` forgets its occupant, `Attest.lean:992-998`), no task
  needs it (`OneMerge`), and the only other task that waits for attestation is an attester a failure left waiting for
  its returned inputs, which run (`returnAttested`, `Step.lean:366-383`). At `MainGateStalls.stuckJoined` with the
  running task's run open, the narrowed settle leaves `m` waiting at its gate, and the state progresses
  (`narrow_wait_progresses`). The copy's own gate takes the merge there (`MainGateStalls.controls`).
-/

namespace Workflow.Witnesses.NarrowedMainGate

open Workflow Workflow.Progress Workflow.Progress.Close

/-! ## The narrowed gate and step -/

/-- The gate of a task on main narrowed to Go's entry into verifying: it opens only where every other task is passed,
verifying or done (no other task runs, waits or is held). Off main it is the copy's `mergeAttested`. -/
def narrowGate (st : Stepping) (ti : Nat) : Bool × Stepping := Id.run do
  let mut st := finishAttested st
  let t := st.s.tasks.getD ti default
  if onMain t then
    return (st.s.tasks.all (fun u => u.id == t.id || stepsPassed u), st)
  st := queueAttestationRead st st.s t
  for u in st.s.tasks do
    if u.id != t.id && !inputDone u then
      return (false, st)
  return ((passedHeadCurrent st.s t && inputsDone st.s.tasks t && joinedCurrent st.s.tasks t &&
    taskAttested st.s t.id && attesterCovered st.s t && containsAttestationHeads st.s t), st)

/-- The copy's step with the merge's gate narrowed, nothing else changed. -/
def stepNarrow : State → Event → State × List Effect := Faults.ProgressMergedGateWaits.stepGate narrowGate

/-! ## `RerunUnmerged`'s route to an unmerged head, over any step -/

/-- Where the route's tester and merge task stand in the task list, and the tester's id. -/
structure Route where
  z : String
  zi : Nat
  mi : Nat

section
variable (stepFn : State → Event → State × List Effect) (R : Route)

open Workflow.Witnesses.RerunUnmerged (owedOf aRun implReport readA prA)

/-- GitHub's write: a person merges `m`'s own pull request #12 to main. -/
def mergedM (s : State) : State :=
  { s with pullRequest := { s.pullRequest with state := PullRequestMerged },
           tasks := s.tasks.set R.mi { (s.tasks.getD R.mi default) with pullState := PullRequestMerged } }

def joinAnswer (s : State) (head : String) (inputs : List Input) : State :=
  let z := { (s.tasks.getD R.zi default) with wait := "", joinedHead := head, joinedInputs := inputs }
  { s with tasks := s.tasks.set R.zi z }

def zStart : Owe := { (default : Owe) with claim := "q", role := Tester, task := R.z, place := 1, phase := Testing }

def joinFact (s : State) (head : String) (inputs : List Input) («at» : Core.Time) : State :=
  closeFact stepFn (stepFn (joinAnswer R s head inputs) (NewAwaitAgent «at» (zStart R))).1 («at» + 10) []

def zRun (entry : Int64) : OpenRun :=
  { generation := 3, task := R.z, place := 1, role := Tester, claim := "q", entry, retroOpen := false }

def testerReport (key : String) (entry attempt : Int64) (commit verdict : String) (failed : List String)
    (aHead : String) : Report :=
  { (default : Report) with
    key, claim := "q", role := Tester, task := R.z, generation := 3, serving := 3, entry, commit, verdict,
    failedTasks := failed, summary := "tested", body := "{}", write := WriteWritten, record := "rec-" ++ key,
    version := 1, session := "s-b",
    read := { task := R.z, position := 1, entry, attempt, head := commit, inputs := [{ key := "a", head := aHead }] } }

/-- The route's six facts and the event of `a`'s new own pull request #13, from `s0`: the states after each. -/
def run (s0 : State) : List State :=
  let s1 := factOf stepFn s0 [.write (mergedM R s0)] 300 []
  let s2 := joinFact stepFn R s1 "jb2" [{ key := "a", head := "a1" }] 310
  let s3 := closeFact stepFn (stepFn (runActs stepFn s2
      [.write { s2 with openRuns := s2.openRuns ++ [zRun R 2] }, .event (NewDelivered 320 (owedOf s2 R.z))])
    (NewReport 330 (testerReport R "b-2" 2 2 "hb2" VerdictFail ["a"] "a1"))).1 340 []
  let s3p := (stepFn s3 (NewPullRequest 350 { task := "a", pullRequest := prA, own := true, tells := true })).1
  let s4 := closeFact stepFn (stepFn (runActs stepFn s3p
      [.write { s3p with openRuns := s3p.openRuns ++ [aRun 2] }, .event (NewDelivered 400 (owedOf s3p "a"))])
    (NewReport 410 implReport)).1 420 []
  let s5 := joinFact stepFn R (readA s4) "jb3" [{ key := "a", head := "a2" }] 500
  let s6 := closeFact stepFn (stepFn (runActs stepFn s5
      [.write { s5 with openRuns := s5.openRuns ++ [zRun R 3] }, .event (NewDelivered 520 (owedOf s5 R.z))])
    (NewReport 530 (testerReport R "b-3" 3 3 "hb3" VerdictPass [] "a2"))).1 540 []
  [s1, s2, s3, s3p, s4, s5, s6]

end

open Workflow.Witnesses.RerunUnmerged (aTask bTask mTask bOld mPass q0 q6 r0)

/-- The route as `RerunUnmerged` writes it: `b` at index 1, `m` at index 2. -/
def bFirst : Route := { z := "b", zi := 1, mi := 2 }

/-- **The route over the copy's step is `RerunUnmerged`'s**: its end is `q6`. -/
theorem route_faithful : (run step bFirst q0).getD 6 default = q6 := by
  decide +kernel

/-! ## (a) The tester before the merge task: the narrowed gate holds -/

def bEnd : State := (run stepNarrow bFirst q0).getD 6 default

/-- **With `b` before `m`, the narrowed gate stays shut and the route ends with no stall**: after fact 1 `m` still waits
at its gate (fact 1's pass rejoined `b` before it read `m`'s gate), it never verifies, and at the end it is rejoined, its
join stale, and no such configuration holds. -/
theorem narrow_b_first_moves :
    (((run stepNarrow bFirst q0).getD 0 default).tasks.getD 2 default).wait = WaitAttestation ∧
      (run stepNarrow bFirst q0).all (fun s => (s.tasks.getD 2 default).state != TaskVerifying) = true ∧
      (bEnd.tasks.getD 2 default).wait = WaitJoin ∧ ¬ FinishedAttesterUncovered bEnd :=
  ⟨by decide +kernel, by decide +kernel, by decide +kernel,
    Cx.not_finishedAttesterUncovered (by decide +kernel)⟩

/-! ## (a) The tester after the merge task: the narrowed gate opens, and the stall is reached -/

/-- The tester `z`, passed, its evidence stale (`b` renamed, so it sorts after `m`). -/
def zTask : Task := { bTask with id := "z", state := TaskPassed }

/-- `m`, needing `a` and `z`; its join took `z` at `hb`. -/
def mNeedsZ : Task :=
  { mTask with
    needs := ["a", "z"]
    joinedInputs := [{ key := "a", head := "a1" }, { key := "head:m", head := "hm" }, { key := "z", head := "hb" }] }

/-- `RerunUnmerged.q0` with the tester `z` after `m`, its run, row and evidence renamed, each list in key order. -/
def z0 : State :=
  { r0 with
    tasks := [aTask, mNeedsZ, zTask],
    runs := [r0.runs.getD 0 default, r0.runs.getD 2 default, { r0.runs.getD 1 default with task := "z" }],
    rows := [r0.rows.getD 1 default, { r0.rows.getD 0 default with task := "z" }],
    evidence := [mPass, { bOld with attester := "z" }] }

def zAfter : Route := { z := "z", zi := 2, mi := 1 }

def zEnd : State := (run stepNarrow zAfter z0).getD 6 default

/-- **The narrowed gate opens at fact 1**: after the merge's write every task but `m` is passed, so the gate reads none
running, waiting or held, and `m` takes its merge in fact 1's close. -/
theorem narrow_opens_at_fact1 :
    (mergedM zAfter z0).tasks.all (fun u => u.id == "m" || stepsPassed u) = true ∧
      onMain ((mergedM zAfter z0).tasks.getD 1 default) = true ∧
      (((run stepNarrow zAfter z0).getD 0 default).tasks.getD 1 default).state = TaskVerifying ∧
      (((run stepNarrow zAfter z0).getD 0 default).tasks.getD 2 default).wait = WaitJoin := by
  decide +kernel

/-- **Under the narrowed gate the route still ends in the stall with the verifying merge task as the attester**: `a`
passed at `a2`, open and attesting; `m` verifying, its evidence a pass of `a` at `a1`; no task has a next move, and the
narrowed close leaves the state as it is. -/
theorem narrow_verifying_attester_stall :
    zEnd.outOfWorkflow = false ∧ (zEnd.tasks.getD 1 default).state = TaskVerifying ∧
      FinishedAttesterUncovered zEnd ∧ ¬ Progressing (fun _ => True) zEnd ∧ closeFact stepNarrow zEnd 600 [] = zEnd := by
  have key : zEnd.outOfWorkflow = false ∧ (zEnd.tasks.getD 1 default).state = TaskVerifying ∧
      OpenAttesting zEnd (zEnd.tasks.getD 0 default) ∧ zEnd.tasks.getD 1 default ∈ zEnd.tasks ∧
      (zEnd.tasks.getD 1 default).id ≠ (zEnd.tasks.getD 0 default).id ∧
      (zEnd.tasks.getD 1 default).line.any (fun step => step.attests) = true ∧
      (zEnd.tasks.getD 0 default).id ∈ attesterInputs zEnd (zEnd.tasks.getD 1 default) ∧
      attesterCovered zEnd (zEnd.tasks.getD 1 default) = false ∧ Finished (zEnd.tasks.getD 1 default) = true ∧
      (∀ w ∈ zEnd.tasks, w.id ∈ attesterInputs zEnd (zEnd.tasks.getD 1 default) →
        w.id ≠ (zEnd.tasks.getD 1 default).id → stepsPassed w = true) ∧
      rerunsDone zEnd (zEnd.tasks.getD 1 default) = false ∧ (zEnd.tasks.getD 1 default).state ≠ TaskPassed ∧
      zEnd.tasks.getD 0 default ∈ zEnd.tasks ∧ Finished (zEnd.tasks.getD 0 default) = false ∧
      (∀ x ∈ zEnd.tasks, ¬ Idle x ∧ ¬ (x.state = TaskRunning ∧ x.wait = WaitAgent) ∧
        ¬ (x.state = TaskRunning ∧ x.wait = WaitJoin) ∧ ¬ (Attesting x ∧ ReadDue zEnd x)) ∧
      closeFact stepNarrow zEnd 600 [] = zEnd := by
    decide +kernel
  obtain ⟨hout, hv, hOA, hu, hne, ha, hx, hc, hf, hall, hrd, hnp, ht, htF, hno, hclose⟩ := key
  refine ⟨hout, hv, ⟨zEnd.tasks.getD 0 default, zEnd.tasks.getD 1 default, (zEnd.tasks.getD 0 default).id, hOA, hu,
    hne, ha, AttestReach.self, hx, hc, hf, hall, hrd, fun h => hnp h.1⟩, ?_, hclose⟩
  exact Cx.not_progressing_of hout ht htF (Cx.no_move_all hno _ · ht)

/-! ## (a) With a done tester beside it: guard (a) the block, under the narrowed gate too -/

/-- `m` needing `c` too; its join took `c` at `hc`. -/
def mNeedsCZ : Task :=
  { mNeedsZ with
    needs := ["a", "c", "z"]
    joinedInputs := [{ key := "a", head := "a1" }, { key := "c", head := "hc" }, { key := "head:m", head := "hm" },
      { key := "z", head := "hb" }] }

/-- `z0` with `ReachFinishedVerifying`'s done tester `c`, current at `a1`, in id order before `m`. -/
def c0 : State :=
  { z0 with
    tasks := [aTask, ReachFinishedVerifying.cTask, mNeedsCZ, zTask],
    evidence := [ReachFinishedVerifying.cPass, mPass, { bOld with attester := "z" }] }

def cAfter : Route := { z := "z", zi := 3, mi := 2 }

def cEnd : State := (run stepNarrow cAfter c0).getD 6 default

/-- **Under the narrowed gate the route with a done tester ends in the stall with that tester as the attester**: `c`
is done, stale, its join ready, and the rerun does not take it while `m` verifies; with `m` done instead, the rerun
takes it. The narrowed gate opened at fact 1 with every other task passed or done. -/
theorem narrow_guarded_tester_stall :
    (mergedM cAfter c0).tasks.all (fun u => u.id == "m" || stepsPassed u) = true ∧
      cEnd.outOfWorkflow = false ∧ (cEnd.tasks.getD 2 default).state = TaskVerifying ∧
      (cEnd.tasks.getD 1 default).state = TaskDone ∧ ownEvidenceStale cEnd (cEnd.tasks.getD 1 default) = true ∧
      rerunsDone cEnd (cEnd.tasks.getD 1 default) = false ∧
      rerunsDone { cEnd with tasks := cEnd.tasks.set 2 { (cEnd.tasks.getD 2 default) with state := TaskDone } }
        (cEnd.tasks.getD 1 default) = true ∧
      FinishedAttesterUncovered cEnd ∧ ¬ Progressing (fun _ => True) cEnd ∧ closeFact stepNarrow cEnd 600 [] = cEnd := by
  have key : (mergedM cAfter c0).tasks.all (fun u => u.id == "m" || stepsPassed u) = true ∧
      cEnd.outOfWorkflow = false ∧ (cEnd.tasks.getD 2 default).state = TaskVerifying ∧
      (cEnd.tasks.getD 1 default).state = TaskDone ∧ ownEvidenceStale cEnd (cEnd.tasks.getD 1 default) = true ∧
      rerunsDone cEnd (cEnd.tasks.getD 1 default) = false ∧
      rerunsDone { cEnd with tasks := cEnd.tasks.set 2 { (cEnd.tasks.getD 2 default) with state := TaskDone } }
        (cEnd.tasks.getD 1 default) = true ∧
      OpenAttesting cEnd (cEnd.tasks.getD 0 default) ∧ cEnd.tasks.getD 1 default ∈ cEnd.tasks ∧
      (cEnd.tasks.getD 1 default).id ≠ (cEnd.tasks.getD 0 default).id ∧
      (cEnd.tasks.getD 1 default).line.any (fun step => step.attests) = true ∧
      (cEnd.tasks.getD 0 default).id ∈ attesterInputs cEnd (cEnd.tasks.getD 1 default) ∧
      attesterCovered cEnd (cEnd.tasks.getD 1 default) = false ∧ Finished (cEnd.tasks.getD 1 default) = true ∧
      (∀ w ∈ cEnd.tasks, w.id ∈ attesterInputs cEnd (cEnd.tasks.getD 1 default) →
        w.id ≠ (cEnd.tasks.getD 1 default).id → stepsPassed w = true) ∧
      (cEnd.tasks.getD 1 default).state ≠ TaskPassed ∧
      cEnd.tasks.getD 0 default ∈ cEnd.tasks ∧ Finished (cEnd.tasks.getD 0 default) = false ∧
      (∀ x ∈ cEnd.tasks, ¬ Idle x ∧ ¬ (x.state = TaskRunning ∧ x.wait = WaitAgent) ∧
        ¬ (x.state = TaskRunning ∧ x.wait = WaitJoin) ∧ ¬ (Attesting x ∧ ReadDue cEnd x)) ∧
      closeFact stepNarrow cEnd 600 [] = cEnd := by
    decide +kernel
  obtain ⟨hopen, hout, hv, hd, hst, hrd, hrd', hOA, hu, hne, ha, hx, hc, hf, hall, hnp, ht, htF, hno, hclose⟩ := key
  refine ⟨hopen, hout, hv, hd, hst, hrd, hrd', ⟨cEnd.tasks.getD 0 default, cEnd.tasks.getD 1 default,
    (cEnd.tasks.getD 0 default).id, hOA, hu, hne, ha, AttestReach.self, hx, hc, hf, hall, hrd, fun h => hnp h.1⟩, ?_,
    hclose⟩
  exact Cx.not_progressing_of hout ht htF (Cx.no_move_all hno _ · ht)

/-! ## (b) `MainGateWaits` under the narrowed gate -/

/-- **A task at its merge's gate waits through M6 for a task that is not passed, verifying or done**: such a task is
not finished, so `WaitsFor.gate` reads it, and the gate task moves where it does. -/
theorem gate_wait_moves {reaches : Notice → Prop} {s : State} {t u : Task} (hA : Attesting t) (hm : merges t = true)
    (hw : t.wait = WaitAttestation) (hu : u ∈ s.tasks) (hne : u.id ≠ t.id) (hsp : stepsPassed u = false)
    (hmv : NextMove reaches s u) : NextMove reaches s t := by
  have hF : Finished u = false := by
    have hd : isDone u = false := by
      unfold isDone
      unfold stepsPassed at hsp
      cases h1 : (u.state == TaskVerifying) <;> cases h2 : (u.state == TaskDone) <;> simp_all
    unfold Finished inputDone standsOnMain
    rw [hd, hsp]
    rfl
  exact NextMove.waitsOn hA (WaitsFor.gate hm hw hu hne hF) hmv

open Workflow.Faults.MainGateStalls (stuck stuckJoined)

/-- **The aede configuration under the narrowed gate is rejoined**: at `MainGateStalls.stuck` (`m` on main at its gate,
its evidence of `t` stale, `t` passed and waiting for `m`'s coverage) the narrowed close rejoins `m`, which waits for its
join (M5). -/
theorem narrow_stuck_rejoins :
    (stuck.tasks.getD 1 default).wait = WaitAttestation ∧ onMain (stuck.tasks.getD 1 default) = true ∧
      ((closeFact stepNarrow stuck 600 []).tasks.getD 1 default).state = TaskRunning ∧
      ((closeFact stepNarrow stuck 600 []).tasks.getD 1 default).wait = WaitJoin := by
  decide +kernel

/-- A state of three tasks progresses where each, if open, has a next move (`ProgressCloseCx.progressing_two`'s form). -/
theorem progressing_three {reaches : Notice → Prop} {s : State}
    (hl : s.tasks = [s.tasks.getD 0 default, s.tasks.getD 1 default, s.tasks.getD 2 default])
    (h0 : Finished (s.tasks.getD 0 default) = false → NextMove reaches s (s.tasks.getD 0 default))
    (h1 : Finished (s.tasks.getD 1 default) = false → NextMove reaches s (s.tasks.getD 1 default))
    (h2 : Finished (s.tasks.getD 2 default) = false → NextMove reaches s (s.tasks.getD 2 default)) :
    Progressing reaches s := by
  intro _ x ⟨hx, hF⟩
  rw [hl, List.mem_cons, List.mem_cons, List.mem_singleton] at hx
  rcases hx with rfl | rfl | rfl
  · exact h0 hF
  · exact h1 hF
  · exact h2 hF

/-- `MainGateStalls.stuckJoined` with the running task `u`'s implementer run open, so its report is owed (M3). -/
def waitsU : State :=
  { stuckJoined with
    openRuns := stuckJoined.openRuns ++
      [{ generation := 4, task := "u", place := 1, role := Implementer, claim := "i", entry := 3, retroOpen := false }] }

def waitsUEnd : State := closeFact stepNarrow waitsU 600 []

/-- **Under the narrowed gate a task on main waits at its gate only with a next move**: at `waitsU` (`m` on main at its
gate, its join and evidence current; `u` running, its report owed) the narrowed close leaves `m` waiting there, `t`
done, `u` running, and every open task has a next move: `u` its report (M3), `m` through its gate edge to `u`
(`gate_wait_moves`). The copy's own gate takes the merge (`MainGateStalls.controls`). -/
theorem narrow_wait_progresses (reaches : Notice → Prop) :
    (waitsUEnd.tasks.getD 1 default).wait = WaitAttestation ∧ onMain (waitsUEnd.tasks.getD 1 default) = true ∧
      Progressing reaches waitsUEnd := by
  have key : (waitsUEnd.tasks.getD 1 default).wait = WaitAttestation ∧
      onMain (waitsUEnd.tasks.getD 1 default) = true ∧
      waitsUEnd.tasks = [waitsUEnd.tasks.getD 0 default, waitsUEnd.tasks.getD 1 default, waitsUEnd.tasks.getD 2 default] ∧
      Finished (waitsUEnd.tasks.getD 0 default) = true ∧
      Attesting (waitsUEnd.tasks.getD 1 default) ∧ merges (waitsUEnd.tasks.getD 1 default) = true ∧
      waitsUEnd.tasks.getD 2 default ∈ waitsUEnd.tasks ∧
      (waitsUEnd.tasks.getD 2 default).id ≠ (waitsUEnd.tasks.getD 1 default).id ∧
      stepsPassed (waitsUEnd.tasks.getD 2 default) = false ∧
      Idle (waitsUEnd.tasks.getD 2 default) ∧ ReportOwed waitsUEnd (waitsUEnd.tasks.getD 2 default) := by
    decide +kernel
  obtain ⟨hw, hon, hl, h0, hA, hm, hu, hne, hsp, hI, hR⟩ := key
  have hu2 : NextMove reaches waitsUEnd (waitsUEnd.tasks.getD 2 default) := NextMove.report hI hR
  exact ⟨hw, hon, progressing_three hl (fun hF => absurd (h0.symm.trans hF) (by decide))
    (fun _ => gate_wait_moves hA hm hw hu hne hsp hu2) (fun _ => hu2)⟩

/-- info: 'Workflow.Witnesses.NarrowedMainGate.route_faithful' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_faithful
/-- info: 'Workflow.Witnesses.NarrowedMainGate.narrow_b_first_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms narrow_b_first_moves
/-- info: 'Workflow.Witnesses.NarrowedMainGate.narrow_opens_at_fact1' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms narrow_opens_at_fact1
/--
info: 'Workflow.Witnesses.NarrowedMainGate.narrow_verifying_attester_stall' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms narrow_verifying_attester_stall
/--
info: 'Workflow.Witnesses.NarrowedMainGate.narrow_guarded_tester_stall' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms narrow_guarded_tester_stall
/-- info: 'Workflow.Witnesses.NarrowedMainGate.gate_wait_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gate_wait_moves
/-- info: 'Workflow.Witnesses.NarrowedMainGate.narrow_stuck_rejoins' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms narrow_stuck_rejoins
/-- info: 'Workflow.Witnesses.NarrowedMainGate.narrow_wait_progresses' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms narrow_wait_progresses

end Workflow.Witnesses.NarrowedMainGate
