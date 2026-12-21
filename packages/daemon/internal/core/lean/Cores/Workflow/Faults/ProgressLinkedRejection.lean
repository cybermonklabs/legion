import Cores.Workflow.Faults.LinkedRejectionReport
import Cores.Workflow.Faults.ProgressMergedGateWaits

/-!
# ProgressLinkedRejection: R7's move on past a fail of merged work, planted away, refuted by the stall

INFRA-6532 R12, row 8 of the model-coverage report, its linked-rejection half (row8-check.md, case (b1)), read at the
code INFRA-3570's spec v129 R7 changed. `Faults/LinkedRejectionReport` plants s2's linked rule (324e7d84): on the
reviewer's report of `b1` it writes a fail of `a`, whose own pull request merged to main, into `c`'s evidence and
leaves `c` waiting for attestation (`planted1`). On #10082 the read's answer then left `c` at its merge's gate on that
fail with no next move: the gate's own cover (`attesterCovered`) took a pass only. R7 lets a fail of an input whose work
is on main cover it (`attesterCovered`'s `covers`: such a fail holds no task but the one it fails), so the copy's gate
opens and `c` moves on to its merge.

`stepPre` is the copy's step with the merge's gate (`mergeAttested`) reading its own cover as before R7
(`attesterCoveredPre`, #10082's `attesterCovered` at dd2687611432): `Faults/ProgressMergedGateWaits.stepGate` over
`gatePre`, where `stepGate mergeAttested` is the copy's step (`ProgressMergedGateWaits.stepGate_copy`) and `gatePre` is
`mergeAttested` but for that one cover. Every other read is the copy's: on this trace the finish's reads of the cover
(`finishAttested`, `taskAttested`) answer as before R7, since `a`'s fail is read for `a` itself.

- `stuck`, `refutes : ¬ FactKeepsProgress stepPre`: from `planted1` (which keeps `Inv` and `Kept`,
  `LinkedRejectionReport.planted1_waits`), the read's answer (`acts2`, main's rule E1, `EngineWrite.readAnswer`) leaves
  `c` waiting at its gate with no next move. `run_refutes : ¬ RunKeepsProgress stepPre`: the same over the run of that
  fact.
- `planted2_staleOwnEvidence`: the stall is the configuration of the SHARED stall `StaleOwnEvidence`
  (`ProgressClose.lean`): `c`'s own evidence for `a` is the fail, at `a`'s current passed head.
- `control`: with R7's move on, the copy's step meets the same fact's contract and lets `c` through its gate: `c` moves
  on to its merge, idle and running.
-/

namespace Workflow.Faults.ProgressLinkedRejection

open Workflow Workflow.Progress Workflow.Faults.LinkedRejectionReport

/-! ## The plant: the merge's gate without R7's cover -/

/-- #10082's `attesterCovered` (`Attest.lean` at dd2687611432), before R7: every input every attesting step of `t`
reads is passed at its input's passed head, read at a head of `t`'s; a fail covers nothing. -/
def attesterCoveredPre (s : State) (t : Task) : Bool := Id.run do
  let mut p : Int64 := 1
  for _ in t.line do
    if isStepPlace t p then
      for id in attestedInputs s t p do
        let (input, _) := taskOf s.tasks id
        let (a, ok) := evidenceOf s.evidence id t.id p
        if !ok || input.passedHead == "" || id != t.id && !stepsPassed input ||
            a.sourceHead != input.passedHead || a.verdict != VerdictPass || a.readHead == "" then
          return false
    p := p + 1
  return true

/-- The copy's merge's gate (`mergeAttested`, `Attest.lean`) with its own cover read as before R7
(`attesterCoveredPre` in place of `attesterCovered st.s t t.id`): a fail of an input whose work is on main holds it. -/
def gatePre (st : Stepping) (ti : Nat) : Bool × Stepping := Id.run do
  let mut st := finishAttested st
  let t := st.s.tasks.getD ti default
  st := if onMain t then st else queueAttestationRead st st.s t
  for u in st.s.tasks do
    if u.id != t.id && !inputDone u then
      return (false, st)
  return ((onMain t || (passedHeadCurrent st.s t && inputsDone st.s.tasks t && joinedCurrent st.s.tasks t &&
    taskAttested st.s t.id && attesterCoveredPre st.s t && containsAttestationHeads st.s t)), st)

/-- The planted step: the copy's step with its merge's gate without R7's cover of a fail of merged work. -/
def stepPre : State → Event → State × List Effect := ProgressMergedGateWaits.stepGate gatePre

/-! ## The fact: the read's answer from `planted1` -/

/-- What the read of `c`'s head that the reviewer's report asks answers: `a` at `a1` and `c`'s own head `c1`. -/
def answer : List Input := [{ key := "a", head := "a1" }, { key := "head:c", head := "c1" }]

/-- The digest of the inputs the read of `c1` compared, which the engine writes beside its answer (`readKey`). -/
def digest : String := "digest-c"

/-- The engine's write of the read's answer into `c` (E1, `answeredTask`). -/
def readOf (s : State) : State := withTask s 1 (answeredTask s (s.tasks.getD 1 default) answer digest "c-c")

/-- The fact: the read's answer; then its close. -/
def acts2 (s : State) : List Act := [.write (readOf s)]

/-- The state the fact leaves with the plant. -/
def planted2 : State := factOf stepPre planted1 (acts2 planted1) 300 [] []

/-- The state the fact leaves with the copy's step. -/
def copied2 : State := factOf step planted1 (acts2 planted1) 300 [] []

/-- The read's answer is a write of the engine of a read due that its guard takes (`ReadAnswerOK`: of `c`'s joined
head, the join ready, the answer `a` at the head the read expects and `c`'s own head, the pull request at the joined
head), which leaves the loader's contract, no hold and the running steps as they were. -/
theorem acts2_plant : FactActs stepPre 300 [] [] planted1 [] (acts2 planted1) := by
  refine ⟨trivial, [], [], .readAnswer planted1 1 answer digest "c-c" (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by decide +kernel), by contract_dec rank, by decide +kernel, by decide +kernel, ?_⟩
  exact ⟨by decide +kernel, by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩

/-- With the plant, after the read's answer `c` is open and has no next move, whatever notices reach: it waits for
attestation at its merge's gate, so it is neither idle nor waiting for its agent or a join; the read of its head stands,
so none is due; `a`, its one input and the other task, stands as on main, and no other task attests. Its gate needs a
pass of `a` by `c`, and `c`'s evidence holds a fail of `a`, which the gate without R7's cover never takes. -/
theorem stuck (reaches : Notice → Prop) :
    planted2.outOfWorkflow = false ∧ planted2.tasks.getD 1 default ∈ planted2.tasks ∧
      Finished (planted2.tasks.getD 1 default) = false ∧
      (planted2.tasks.getD 1 default).id = "c" ∧ (planted2.tasks.getD 1 default).wait = WaitAttestation ∧
      ¬ NextMove reaches planted2 (planted2.tasks.getD 1 default) := by
  refine ⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, ?_⟩
  exact not_nextMove (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)

/-- R7's move on refutes guarantee 1 (`FactKeepsProgress`, `ProgressStated.lean`) without it: the read's answer, one
fact from `planted1`, which keeps the invariant and `Kept`, leaves `c` with no next move. -/
theorem refutes : ¬ FactKeepsProgress stepPre := by
  obtain ⟨hout, hm, hf, -, -, hn⟩ := stuck (fun _ => True)
  obtain ⟨-, -, -, -, hI, hK, -⟩ := planted1_waits (fun _ => True)
  exact ProgressMergedGateWaits.refute_of hI hK acts2_plant hout hm hf hn

/-- The same over the run of that fact from `planted1` (`RunKeepsProgress`, `ProgressStated.lean`). -/
theorem run_refutes : ¬ RunKeepsProgress stepPre := by
  intro h
  obtain ⟨hout, hm, hf, -, -, hn⟩ := stuck (fun _ => True)
  obtain ⟨-, -, -, -, hI, hK, -⟩ := planted1_waits (fun _ => True)
  exact hn (h (fun _ => True) planted1 [(acts2 planted1, 300, [], [])] (invL_of hI) hK
    ⟨factActsL_of acts2_plant, trivial⟩ 1 (by decide) (by decide) (fun _ _ _ => trivial) hout _ ⟨hm, hf⟩)

/-- The planted stall is the configuration of the SHARED stall `StaleOwnEvidence` (`ProgressClose.lean`): `c`, open,
waiting at its gate, implements nothing and is not on main, `a` passed at a recorded head, and `c`'s own evidence for
`a` is a fail at `a`'s current passed head (`FailAtHead`). -/
theorem planted2_staleOwnEvidence : Close.StaleOwnEvidence planted2 := by decide +kernel

/-- The control: with R7's move on, the copy's step meets the same fact's contract and lets `c` through its merge's
gate past the fail of `a`, whose work is on main: `c` moves on to its merge, idle and running. -/
theorem control :
    FactActs step 300 [] [] planted1 [] (acts2 planted1) ∧ (copied2.tasks.getD 1 default).id = "c" ∧
      (copied2.tasks.getD 1 default).«at» = 2 ∧ (copied2.tasks.getD 1 default).wait = "" ∧
      (copied2.tasks.getD 1 default).state = TaskRunning := by
  refine ⟨?_, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩
  refine ⟨trivial, [], [], .readAnswer planted1 1 answer digest "c-c" (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by decide +kernel), by contract_dec rank, by decide +kernel, by decide +kernel, ?_⟩
  exact ⟨by decide +kernel, by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩

/-- info: 'Workflow.Faults.ProgressLinkedRejection.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.ProgressLinkedRejection.run_refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_refutes
/--
info: 'Workflow.Faults.ProgressLinkedRejection.planted2_staleOwnEvidence' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms planted2_staleOwnEvidence
/-- info: 'Workflow.Faults.ProgressLinkedRejection.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.ProgressLinkedRejection
