import Cores.Workflow.OnMainRerun
import Cores.Workflow.StaleInputOnMain
import Cores.Workflow.Faults.FinishedAttesterUncovered

/-!
# FinishedOnMainRerun: a done attester on main that no rerun takes, and a coverage that skips it

LEGION's decision of 2026-12-18 20:55Z, (a) (`OnMainRerun.lean`): a done attester whose own work is on main is rerun
for an input that moved. ProgressProof's state `testerOnMain` (`ProgressCloseCx.cx_finishedAttesterOnMain`, read by
`scratch/ReachCheck/FinishedOnMain.lean`'s `witness_stuck` on `infra-6532/progress-g2` b74c59b0), on this copy:

- `a` implements, passed again at `h1`, the read of its own head standing; it is not on main.
- `b`, its tester, is done, its last passed head on main (`passedHeadOnMain`); its join holds `a` at `h0`, and its
  evidence is a pass of `a` at `h0`.

Two shapes the decision rules out, each refuted:

- (b), the rerun that skips a done attester on main (`rerunSkip`: `rerunsDone` with the `!onMain t` it held before
  the decision, `Step.lean` at `infra-6532/stale-evidence` cac6ae42). With it the settle (`settleSkip`) leaves
  `testerOnMain` as it was, `a` not attested: `a`'s finish waits for `b`'s pass of `a` at `h1`, which only `b`'s step
  run again writes (`stall_b`, the stall `witness_stuck` reads). `rerun_on_main` refutes the rerun
  (`refutes_rerun_skip`), and `StaleEvidenceStalls.rejoin_rule`'s statement `RejoinsStale`, whose done case reads no
  on-main fact, refutes the settle (`refutes_settle_skip`).
- (b'), a coverage that skips an attester on main (`finishSkip`: `taskAttested` passing over an attester whose own work
  is on main). It makes `a` done at `h1`, unchecked by `b`: `a` would merge with a head its tester never passed.
  `StaleInputOnMain.finishAttested_doneCovered`'s statement (`FinishKeepsCovered`: a done task off main has a current
  pass from each attester that reads it) refutes it (`refutes_finish_skip`).

`controls`: the copy's settle at `testerOnMain` reruns `b` (rejoined, its join asked, its merged work kept) and leaves
`a` passed, and its finish does not make `a` done; with `b`'s rerun's pass of `a` at `h1` (`testerOnMainChecked`), the
copy reruns nothing and `a` is done.
-/

namespace Workflow.Faults.FinishedOnMainRerun

open Workflow Workflow.SettleAttest Workflow.StaleEvidence Workflow.OnMainRerun Workflow.StaleInputOnMain
open Workflow.Faults.StaleEvidenceStalls (at300 RejoinsStale)
open Workflow.Faults.FinishedAttesterUncovered (inputAgain doneTester oldPass testerFinished)

/-! ## (b): the rerun that skips a done attester on main -/

/-- The rerun's step before the decision: a done attester on main is not taken. -/
def rerunStepSkip (s0 : State) (st : Stepping) (t : Task) : Stepping :=
  if rerunsDone s0 t && !onMain t then rejoinAttester st (taskIndex st.s.tasks t.id).1 else st

def rerunSkip (st : Stepping) : Stepping :=
  if (!st.s.attests || st.s.lingers) = true then st
  else st.s.tasks.foldl (rerunStepSkip st.s) st

/-- The settle with that rerun: its passes repeated as `settleRounds` repeats the copy's. -/
def roundsSkip : Nat → Stepping → Stepping
  | 0, st => st
  | fuel + 1, st =>
    let next := settlePass (rerunSkip st)
    if next.effects.length == st.effects.length && doneTasks next.s.tasks == doneTasks st.s.tasks then next
    else roundsSkip fuel next

def settleSkip (st : Stepping) : Stepping := roundsSkip (st.s.tasks.length + 1) st

/-! ## (b'): a coverage that skips an attester on main -/

/-- `attestedPass` passing over an attester whose own work is on main. -/
def attestedPassSkip (s : State) (required : List String) : Option (List String × Bool) := Id.run do
  let mut required := required
  let mut grew := false
  for attester in s.tasks do
    if !attester.line.any (fun step => step.attests) || onMain attester then
      continue
    let mut inputs := [attester.id]
    if !implements attester then
      inputs := implementationInputs s.tasks attester
    if !inputs.any (fun id => required.contains id) then
      continue
    if !attesterCovered s attester then
      return none
    for id in inputs do
      if !required.contains id then
        required := required ++ [id]
        grew := true
  return some (required, grew)

def growSkip (s : State) : Nat → List String → Bool
  | 0, _ => true
  | fuel + 1, required =>
    match attestedPassSkip s required with
    | none => false
    | some (required, grew) => if grew then growSkip s fuel required else true

def taskAttestedSkip (s : State) (task : String) : Bool := growSkip s (s.tasks.length + 1) [task]

/-- `finishPass` with that coverage. -/
def finishPassSkip (st : Stepping) : Stepping := Id.run do
  let round := st.s
  let mut st := st
  for t in round.tasks do
    if !implements t || !stepsPassed t then
      continue
    for a in round.evidence do
      if a.task == t.id && a.sourceHead == t.passedHead && a.verdict == VerdictPass then
        st := tellInputHead st t.id t.passedHead "passed" a.readHead
  let mut i := 0
  for t in round.tasks do
    if t.state != TaskPassed then
      i := i + 1
      continue
    st := queueAttestationRead st round t
    if !inputsDone round.tasks t || !joinedCurrent round.tasks t || !taskAttestedSkip round t.id ||
        !attesterCovered round t || !containsAttestationHeads round t || !passedHeadCurrent round t then
      i := i + 1
      continue
    let done := st.s.tasks.getD i default
    st := { st with s.tasks := putTask st.s.tasks i { done with state := TaskDone, wait := "" } }
    i := i + 1
  return st

def finishRoundsSkip : Nat → Stepping → Stepping
  | 0, st => st
  | fuel + 1, st =>
    let round := st.s
    let st := finishPassSkip st
    if doneTasks st.s.tasks == doneTasks round.tasks then st else finishRoundsSkip fuel st

def finishSkip (st : Stepping) : Stepping := finishRoundsSkip (st.s.tasks.length + 1) st

/-- The statement over a finish `f` (`StaleInputOnMain.finishAttested_doneCovered`): from every state where each done
task off main has a current pass from each attester that reads it, so does `f`'s output. -/
def FinishKeepsCovered (f : Stepping → Stepping) : Prop := ∀ st, DoneCovered st.s → DoneCovered (f st).s

/-- The copy keeps it. -/
theorem finish_rule : FinishKeepsCovered finishAttested := fun st h => finishAttested_doneCovered st h

/-- `StaleRow` as a Boolean. -/
def staleRowB (s : State) (t : Task) (p : Int64) (id : String) : Bool :=
  !(evidenceOf s.evidence id t.id p).2 ||
    (evidenceOf s.evidence id t.id p).1.sourceHead != (taskOf s.tasks id).1.passedHead ||
    (evidenceOf s.evidence id t.id p).1.verdict != VerdictPass

theorem staleRowB_iff (s : State) (t : Task) (p : Int64) (id : String) :
    staleRowB s t p id = true ↔ StaleRow s t p id := by
  unfold staleRowB StaleRow
  simp only [Bool.or_eq_true, Bool.not_eq_true', bne_iff_ne, ne_eq, or_assoc]

/-- `DoneCovered` as a Boolean, so the kernel can read it of a concrete state. -/
def doneCoveredB (s : State) : Bool :=
  s.tasks.all fun X => (List.range X.line.length).all fun k =>
    !isStepPlace X (Int64.ofNat (k + 1)) || (attestedInputs s X (Int64.ofNat (k + 1))).all fun id =>
      !isDone (taskOf s.tasks id).1 || onMain (taskOf s.tasks id).1 || !staleRowB s X (Int64.ofNat (k + 1)) id

theorem doneCoveredB_iff (s : State) : doneCoveredB s = true ↔ DoneCovered s := by
  unfold doneCoveredB DoneCovered
  simp only [List.all_eq_true, List.mem_range, Bool.or_eq_true, Bool.not_eq_true']
  constructor
  · intro h X hX k hk hp id hid hd hm hs
    rcases h X hX k hk with h1 | h1
    · rw [hp] at h1; exact absurd h1 (by decide)
    · rcases h1 id hid with (h2 | h2) | h2
      · rw [hd] at h2; exact absurd h2 (by decide)
      · rw [hm] at h2; exact absurd h2 (by decide)
      · rw [(staleRowB_iff _ _ _ _).mpr hs] at h2; exact absurd h2 (by decide)
  · intro h X hX k hk
    cases hp : isStepPlace X (Int64.ofNat (k + 1))
    · exact Or.inl rfl
    · refine Or.inr fun id hid => ?_
      cases hd : isDone (taskOf s.tasks id).1
      · exact Or.inl (Or.inl rfl)
      cases hm : onMain (taskOf s.tasks id).1
      · refine Or.inr ?_
        cases hs : staleRowB s X (Int64.ofNat (k + 1)) id
        · rfl
        · exact absurd ((staleRowB_iff _ _ _ _).mp hs) (h X hX k hk hp id hid hd hm)
      · exact Or.inl (Or.inr rfl)

/-! ## ProgressProof's state -/

/-- `b`, done, its last passed head on main. -/
def doneOnMain : Task := { doneTester with passedHeadOnMain := true }

def testerOnMain : State := { testerFinished with tasks := [inputAgain, doneOnMain] }

/-- After `b`'s rerun checks `a` at `h1`: its evidence a pass of `a` at `h1`. -/
def testerOnMainChecked : State := { testerOnMain with evidence := [{ oldPass with sourceHead := "h1" }] }

theorem facts :
    (testerOnMain.tasks.map (·.id)).Nodup ∧ testerOnMain.attests = true ∧ testerOnMain.lingers = false ∧
      onMain (testerOnMain.tasks.getD 1 default) = true ∧ implements (testerOnMain.tasks.getD 1 default) = false ∧
      (testerOnMain.tasks.getD 1 default).state = TaskDone ∧
      JoinReady testerOnMain (testerOnMain.tasks.getD 1 default) ∧
      ownEvidenceStale testerOnMain (testerOnMain.tasks.getD 1 default) = true ∧
      (stepAt (testerOnMain.tasks.getD 1 default) (firstAttesting (testerOnMain.tasks.getD 1 default))).2 = true ∧
      testerOnMain.outOfWorkflow = false ∧ (∀ u ∈ testerOnMain.tasks, u.state ≠ TaskVerifying) ∧
      rerunsDone testerOnMain (testerOnMain.tasks.getD 1 default) = true ∧
      onMain (testerOnMain.tasks.getD 0 default) = false ∧ DoneCovered testerOnMain := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, (doneCoveredB_iff _).mp ?_⟩ <;> decide +kernel

/-- **The (b) stall**: with the rerun that skips `b`, the settle leaves `testerOnMain` as it was, asks nothing, and `a`
is not attested: its finish waits for `b`'s pass of `a` at `h1`, which nothing asks. -/
theorem stall_b :
    (settleSkip (at300 testerOnMain)).s.tasks = testerOnMain.tasks ∧ (settleSkip (at300 testerOnMain)).effects = [] ∧
      (rerunSkip (at300 testerOnMain)).s.tasks = testerOnMain.tasks ∧ taskAttested testerOnMain "a" = false := by
  refine ⟨?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- **Controls.** The copy's settle at `testerOnMain` reruns `b` (rejoined, its join asked, its merged work kept) and
leaves `a` passed; its finish does not make `a` done. With `b`'s pass of `a` at `h1`, the copy reruns nothing and `a`
is done. The coverage that skips `b` makes `a` done at `testerOnMain`. -/
theorem controls :
    (settleAttestations (at300 testerOnMain)).s.tasks.getD 1 default = Rejoined doneOnMain ∧
      KeepsMergedWork doneOnMain ((settleAttestations (at300 testerOnMain)).s.tasks.getD 1 default) ∧
      (settleAttestations (at300 testerOnMain)).effects.map (·.kind) = [EffectJoin] ∧
      (settleAttestations (at300 testerOnMain)).s.tasks.getD 0 default = inputAgain ∧
      ((finishAttested (at300 testerOnMain)).s.tasks.getD 0 default).state = TaskPassed ∧
      ownEvidenceStale testerOnMainChecked (testerOnMainChecked.tasks.getD 1 default) = false ∧
      (settleAttestations (at300 testerOnMainChecked)).s.tasks.getD 1 default = doneOnMain ∧
      ((settleAttestations (at300 testerOnMainChecked)).s.tasks.getD 0 default).state = TaskDone ∧
      ((finishSkip (at300 testerOnMain)).s.tasks.getD 0 default).state = TaskDone := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- `rerun_on_main` refuses the rerun that skips `b`: `b` is on main and taken by `rerunsDone`, and the rerun leaves it
done. -/
theorem refutes_rerun_skip : ¬ RerunsOnMain rerunSkip := by
  intro h
  obtain ⟨hN, ha, hl, hm, -, -, -, -, -, -, -, hr, -, -⟩ := facts
  have hk := ((h (at300 testerOnMain) hN ha hl 1 (by decide) hm).1 hr).2.2.2.2.2.2.2.1
  rw [show (rerunSkip (at300 testerOnMain)).s.tasks.getD 1 default = doneOnMain by decide +kernel] at hk
  exact absurd hk (by decide)

/-- `RejoinsStale` (the copy's `rejoin_rule`) refuses the settle with that rerun: `b` is done, on main, holds stale
evidence, its join ready, and the settle asks nothing. -/
theorem refutes_settle_skip : ¬ RejoinsStale settleSkip := by
  intro h
  obtain ⟨hN, ha, hl, -, hi, hd, hj, hs, hok, ho, hv, -, -, -⟩ := facts
  obtain ⟨m, hm', f, hf, -⟩ := h (at300 testerOnMain) hN ha hl 1 (by decide) hi
    ((ownEvidenceStale_iff _ _).mp hs) hok (Or.inr ⟨hd, hj, ho, hv⟩)
  have hm0 : m = [] := by
    rw [stall_b.2.1] at hm'
    simpa [at300] using hm'.symm
  rw [hm0] at hf
  cases hf

/-- `FinishKeepsCovered` refuses the coverage that skips `b`: at `testerOnMain` every done task off main is covered, and
the skipping finish makes `a` done, off main, with `b`'s pass of `a` at `h0`, not at `a`'s passed head `h1`. -/
theorem refutes_finish_skip : ¬ FinishKeepsCovered finishSkip := by
  intro h
  have hc := h (at300 testerOnMain) facts.2.2.2.2.2.2.2.2.2.2.2.2.2
  exact absurd ((doneCoveredB_iff _).mpr hc) (by decide +kernel)

/-- info: 'Workflow.Faults.FinishedOnMainRerun.finish_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms finish_rule
/-- info: 'Workflow.Faults.FinishedOnMainRerun.facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms facts
/-- info: 'Workflow.Faults.FinishedOnMainRerun.stall_b' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stall_b
/-- info: 'Workflow.Faults.FinishedOnMainRerun.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/--
info: 'Workflow.Faults.FinishedOnMainRerun.refutes_rerun_skip' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_rerun_skip
/--
info: 'Workflow.Faults.FinishedOnMainRerun.refutes_settle_skip' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_settle_skip
/--
info: 'Workflow.Faults.FinishedOnMainRerun.refutes_finish_skip' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_finish_skip

end Workflow.Faults.FinishedOnMainRerun
