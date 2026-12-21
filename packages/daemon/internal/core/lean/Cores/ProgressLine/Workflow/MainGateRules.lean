import Cores.ProgressLine.Workflow.MergedGate
import Cores.ProgressLine.Workflow.StaleEvidenceRules
import Cores.ProgressLine.Workflow.Witnesses.Main9982

namespace ProgressLine
open _root_.Workflow

/-!
# The merge's gate of a task whose work is on main: Go's gate (INFRA-6532, LEGION's ruling (B))

LEGION's ruling (B) of 2026-12-19 21:37:45Z keeps Go's gate as it is (`core/workflow/attest.go` `mergeAttested` at
cybermonklabs/legion#10082's head 73d2c816): the gate asks no read of a task whose work is on main (rule 7b of main's
#9982), then every other task must be done or stand as on main (`inputDone`), and then the task's work on main
(`onMain`) or its own coverage lets it through. Ruling (B) superseded LEGION's decision of 2026-12-18 15:49Z on
ProgressProof's `mainGate`, under which a task on main passed its gate whatever the other tasks (2fb471c5). The copy's
gate (`mergeAttested`, `GateOpen`) is Go's again.

- `inputDone_iff`: the gate counts another task as finished where it is done, verifying, or passed on main.
- `mergeAttested_on_main`: on main, the gate opens exactly where every other task is finished after the finish pass.
  Restated to ruling (B): its statement under the exception, `StandsOnMainAtGate mergeAttested` (no hypothesis on the
  other tasks), is false (`old_on_main_false`, at `shutStep`: `m` on main at its gate while `o` runs).
  `standsMerged_of_onMain`: that statement over a gate implies `MergedGate.StandsMergedAtGate`.
- `b_on_main_attester_cannot_fail`: a current failure that would return a task on main is refused as a failure on
  main (`FAILED_INPUTS_ON_MAIN`).
- `on_main_never_waits` and `on_main_gate_takes_merge`: a task on main that waits at its gate, each other task done or
  standing as on main, is let through and takes the merge already made. Restated to ruling (B) with that hypothesis on
  the other tasks; without it both are false (`old_never_waits_false`, `old_takes_merge_false`, at `shutStep`).
- `pass_moves_on_main` and `settle_moves_on_main`: **its next move**: one `settlePass` moves every task on main that
  waits for attestation where its work stands and its join is ready (`WaitsSettled`), that the waiting rejoin spares
  (`RejoinSpares`: since LEGION 2026-12-19 02:28:59Z the waiting rejoin takes a task on main too), and each other task
  of which is done or stands as on main where the settle's loop reaches it (`settleAt`, the stepping its gate is read
  on): its step ends and it moves on (`MovedOn`); the whole settle ends the step of every such task whose join the rerun
  of the done attesters, the first step of each pass, leaves ready. Restated to ruling (B) with the hypothesis on the
  other tasks; without it both are false (`old_pass_moves_false`, `old_settle_moves_false`, at `shutStep`). Without the
  spare `pass_moves_on_main` is false too, every other task done (`Witnesses/MainGateRoute.lean`, `no_spare_false`).
-/

namespace Workflow

namespace MainGate

open SettleAttest SettleFrame MergedGate Rows Rows.EnterExact LackingRules

/-! ## The gate -/

/-- The gate counts a task as finished if it is done, verifying, or passed on main. -/
theorem inputDone_iff (u : Task) :
    inputDone u = true ↔ u.state = TaskDone ∨ u.state = TaskVerifying ∨ (u.state = TaskPassed ∧ onMain u = true) := by sorry

/-- A task made done or kept by the finish is on main exactly where it was. -/
theorem onMain_doneOrSame {x y : Task} (h : DoneOrSame x y) : onMain y = onMain x := by sorry

theorem finishAttested_onMain (st : Stepping) (j : Nat) :
    onMain ((finishAttested st).s.tasks.getD j default) = onMain (st.s.tasks.getD j default) := by sorry

/-- **On main, the gate opens exactly when every other task is finished after the finish pass** (Go's gate, LEGION's
ruling (B) of 2026-12-19 21:37:45Z). -/
theorem mergeAttested_on_main (st : Stepping) (ti : Nat)
    (hm : onMain ((finishAttested st).s.tasks.getD ti default) = true) :
    (mergeAttested st ti).1 = true ↔
      ∀ u ∈ (finishAttested st).s.tasks, u.id ≠ ((finishAttested st).s.tasks.getD ti default).id →
        inputDone u = true := by sorry

/-- The statement of `mergeAttested_on_main` under the exception of 2026-12-18 15:49Z, over a gate: from every
stepping, the task at `ti` whose work is on main (`onMain`), as the gate reads it after the finish, passes the gate,
whatever the other tasks. -/
def StandsOnMainAtGate (gate : Stepping → Nat → Bool × Stepping) : Prop :=
  ∀ (st : Stepping) (ti : Nat), onMain ((finishAttested st).s.tasks.getD ti default) = true → (gate st ti).1 = true

/-- That statement over a gate implies the one before it: it reads no other task, and either way of reaching main. -/
theorem standsMerged_of_onMain {gate : Stepping → Nat → Bool × Stepping} (h : StandsOnMainAtGate gate) :
    StandsMergedAtGate gate := by sorry

/-- A current failure that would return an on-main tester is refused as a failure on main. -/
theorem b_on_main_attester_cannot_fail (s : State) (t : Task) (row : Row) (entry : Run) (r : Report)
    (late : Bool) (hm : onMain t = true) (hf : returnsTask t row r = true) :
    attestationOf s t row entry r true late = ([], "FAILED_INPUTS_ON_MAIN", ownOnMainWords t.id) := by sorry

/-! ## The task at the gate leaves it -/

/-- **A task on main is not held where the other tasks hold it no more**: from every stepping whose task ids are
distinct, on a plan that attests, a task that waits for attestation (as at its merge's gate) whose work is on main, each
other task done or standing as on main, has its pass let through, its wait left, and its move on is the entry of its
next place, its merge (`MovesFrom`). `MergedGate.merged_never_waits` is its case of a task whose own pull request
merged. Restated to LEGION's ruling (B) of 2026-12-19 21:37:45Z (Go's gate) with `ho`; without it the statement is false
(`old_never_waits_false`). -/
theorem on_main_never_waits (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hj : j < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup) (ha : x.s.attests = true)
    (hw : (x.s.tasks.getD j default).wait = WaitAttestation)
    (hs : (x.s.tasks.getD j default).state ≠ TaskPassed)
    (hm : onMain (x.s.tasks.getD j default) = true)
    (ho : ∀ u ∈ x.s.tasks, u.id ≠ (x.s.tasks.getD j default).id → inputDone u = true) :
    (passAttested x j).1 = false ∧
      (passAttested x j).2.s.tasks.getD j default = { x.s.tasks.getD j default with wait := "" } ∧
      MovesFrom x.s (passAttested x j).2 j c n w (moveOn x j c n w).s (moveOn x j c n w).effects := by sorry

/-- `on_main_never_waits` under the exception of 2026-12-18 15:49Z: whatever the other tasks. -/
def OldNeverWaits : Prop :=
  ∀ (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord),
    j < x.s.tasks.length → (x.s.tasks.map (·.id)).Nodup → x.s.attests = true →
    (x.s.tasks.getD j default).wait = WaitAttestation → (x.s.tasks.getD j default).state ≠ TaskPassed →
    onMain (x.s.tasks.getD j default) = true →
    (passAttested x j).1 = false ∧
      (passAttested x j).2.s.tasks.getD j default = { x.s.tasks.getD j default with wait := "" } ∧
      MovesFrom x.s (passAttested x j).2 j c n w (moveOn x j c n w).s (moveOn x j c n w).effects

/-- `MergedGate.MergedAtGate` without its hypothesis on the other tasks: the task at `j` of `x` waits for attestation at
its merge's gate and its own pull request merged to main; distinct task ids on a plan that attests; its merge next, no
link holding the close, no hold of the owner's retro at the merge. -/
def OnMainAtGate (x : Stepping) (j : Nat) : Prop :=
  let T := x.s.tasks.getD j default
  j < x.s.tasks.length ∧ (x.s.tasks.map (·.id)).Nodup ∧ x.s.attests = true ∧ GateRead T ∧
    T.wait = WaitAttestation ∧ T.state ≠ TaskPassed ∧ onMainByOwnPullRequest T = true ∧ x.s.closeHeld = false ∧
    (stepAt T (T.«at» + 1)).1.phase = Merging ∧
    (retroHoldOf x.s { { T with wait := "" } with «at» := T.«at» + 1 }).2 = false

instance (x : Stepping) (j : Nat) : Decidable (OnMainAtGate x j) := by unfold OnMainAtGate; infer_instance

/-- **It takes its merge**: under the loader's contract, the move of a task whose own pull request merged to main,
waiting at its merge's gate, each other task done or standing as on main, leaves it verifying, emits `take_merge`, and
owes no start (`MergedGate.merged_gate_takes_merge`). Restated to LEGION's ruling (B) of 2026-12-19 21:37:45Z (Go's
gate) with `ho`; without it the statement is false (`old_takes_merge_false`). -/
theorem on_main_gate_takes_merge (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (h : OnMainAtGate x j) (hL : GatePullLoaded x.s)
    (ho : ∀ u ∈ x.s.tasks, u.id ≠ (x.s.tasks.getD j default).id → inputDone u = true) : TakesMerge x j c n w := by sorry

/-- `on_main_gate_takes_merge` under the exception of 2026-12-18 15:49Z: whatever the other tasks. -/
def OldTakesMerge : Prop :=
  ∀ (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord),
    OnMainAtGate x j → GatePullLoaded x.s → TakesMerge x j c n w

/-! ## The settle moves it on -/

/-- A review entered again keeps every task but its own as it was. -/
theorem reenter_frame' (x : Stepping) (ti : Nat) (hj : ti < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup) :
    Frame ti x (reenterReview x ti) := by sorry

/-- One task's settle keeps every other task as it was or makes it done, and keeps the tasks' ids. -/
theorem settleStep_frame (settled : State) (t : Task) (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hj : (taskIndex x.s.tasks t.id).1 < x.s.tasks.length) :
    Frame (taskIndex x.s.tasks t.id).1 x (settleStep settled t x) := by sorry

/-- The settle's loop reaches the task at index `n` with the ids kept and every task from `n` on as the finish left it,
or made done. -/
theorem settleAt_from (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    ∀ n, n ≤ (finishAttested st).s.tasks.length →
      (settleAt st n).s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
      ∀ k, n ≤ k → DoneOrSame ((finishAttested st).s.tasks.getD k default) ((settleAt st n).s.tasks.getD k default)
  := by sorry

/-- The settle writes no task's own pull request or on-main fact: when its loop reaches the task at index `j`, that
task is on main exactly where the input's was. -/
theorem settleAt_onMain (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (j : Nat)
    (hj : j < st.s.tasks.length) :
    onMain ((settleAt st j).s.tasks.getD j default) = onMain (st.s.tasks.getD j default) := by sorry

/-- The waiting rejoin spares `T`: `T` implements, or its work is not rejected, its join is current and its own
evidence is not stale. Since LEGION's decision of 2026-12-19 02:28:59Z the waiting rejoin takes a task on main too
(the 20:16Z form; main's `workflow/attestation.go:718` reads no own pull request), so a task on main moves on only
where the rejoin spares it: `MovesOn`'s second conjunct. -/
def RejoinSpares (s : State) (T : Task) : Prop :=
  ¬ (implements T = false ∧ (WorkRejected s T ∨ joinedCurrent s.tasks T = false ∨ ownEvidenceStale s T = true))

instance (s : State) (T : Task) : Decidable (RejoinSpares s T) := by unfold RejoinSpares; infer_instance

/-- A task on main that waits for attestation where its work stands, and that the waiting rejoin spares, moves on by
the rule. Without the spare it is false: `Witnesses/MainGateRoute.lean`'s `no_spare_false`. -/
theorem movesOn_of_onMain {s : State} {T : Task} (hm : onMain T = true) (hw : WaitsSettled s T)
    (hk : RejoinSpares s T) : SettleAttest.MovesOn s T := by sorry

/-- **Its next move, in one pass of the settle**: from every stepping with distinct task ids on a plan that attests and
a tree that does not linger, every task on main that waits for attestation where its work stands and its join is ready
(`WaitsSettled`), that the waiting rejoin spares (`RejoinSpares`), and each other task of which is done or stands as on
main where the pass's loop reaches it (`settleAt`, the stepping its gate is read on), is moved on: its step ends with
its row's claim and record (`EndsStep`), and it leaves its place as the move on does (`MovedOn`). Restated to LEGION's
ruling (B) of 2026-12-19 21:37:45Z (Go's gate) with the hypothesis on the other tasks; without it the statement is
false (`old_pass_moves_false`). -/
theorem pass_moves_on_main (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) :
    ∃ m, (settlePass st).effects = st.effects ++ m ∧ ∀ j, j < st.s.tasks.length →
      onMain (st.s.tasks.getD j default) = true → WaitsSettled st.s (st.s.tasks.getD j default) →
      RejoinSpares st.s (st.s.tasks.getD j default) →
      (∀ u ∈ (settleAt st j).s.tasks, u.id ≠ (st.s.tasks.getD j default).id → inputDone u = true) →
      EndsStep st.s (st.s.tasks.getD j default) m ∧
        MovedOn st j ((settlePass st).s.tasks.getD j default) (st.effects ++ m) := by sorry

/-- **Its next move, in the whole settle**: the settle of the attestations ends the step of every such task of its
input whose join the rerun of the done attesters leaves ready, and each other task of which is done or stands as on
main where the first pass's loop reaches it. Each pass of the settle is the rerun, then `settlePass`
(`settlePassDone`, LEGION 2026-12-18 15:08Z), and the rerun can take a need of the task (a done tester holding stale
evidence), whose join is then not ready: the pass skips it. `StaleEvidence.settle_waits_on_rerun_need` states that case:
the settle leaves the need running and waiting for its join, and the task waiting on it. A task the waiting rejoin
takes is rejoined instead (LEGION 2026-12-19 02:28:59Z, `RejoinSpares`). Restated to LEGION's ruling (B) of 2026-12-19
21:37:45Z (Go's gate) with the hypothesis on the other tasks; without it the statement is false
(`old_settle_moves_false`). -/
theorem settle_moves_on_main (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hlin : st.s.lingers = false) :
    ∃ m, (settleAttestations st).effects = st.effects ++ m ∧ ∀ j, j < st.s.tasks.length →
      onMain (st.s.tasks.getD j default) = true → WaitsSettled st.s (st.s.tasks.getD j default) →
      RejoinSpares st.s (st.s.tasks.getD j default) → JoinReady (rerunDone st).s (st.s.tasks.getD j default) →
      (∀ u ∈ (settleAt (rerunDone st) j).s.tasks, u.id ≠ (st.s.tasks.getD j default).id → inputDone u = true) →
      EndsStep st.s (st.s.tasks.getD j default) m := by sorry

/-! ## The statements under the exception are false -/

/-- `Witnesses.Main9982.shutGate`'s merged case at a `Settle` at 100: `a` done; `m`, which implements, waits for
attestation at its merge's gate, its work standing, its own pull request #7 merged to main and loaded as the issue's;
`o` implements and runs. -/
def shutStep : Stepping := { s := Witnesses.Main9982.shutGate PullRequestMerged, effects := [], «at» := 100 }

/-- `shutStep` meets the hypotheses the statements under the exception read at `m`, but none on the other tasks: `o`
runs, so it is not done and does not stand as on main. -/
theorem shutStep_facts :
    1 < shutStep.s.tasks.length ∧ (shutStep.s.tasks.map (·.id)).Nodup ∧ shutStep.s.attests = true ∧
      shutStep.s.lingers = false ∧
      (shutStep.s.tasks.getD 1 default).wait = WaitAttestation ∧
      (shutStep.s.tasks.getD 1 default).state ≠ TaskPassed ∧
      onMain (shutStep.s.tasks.getD 1 default) = true ∧
      onMain ((finishAttested shutStep).s.tasks.getD 1 default) = true ∧
      OnMainAtGate shutStep 1 ∧ GatePullLoaded shutStep.s ∧
      WaitsSettled shutStep.s (shutStep.s.tasks.getD 1 default) ∧
      RejoinSpares shutStep.s (shutStep.s.tasks.getD 1 default) ∧
      JoinReady (rerunDone shutStep).s (shutStep.s.tasks.getD 1 default) ∧
      inputDone (shutStep.s.tasks.getD 2 default) = false := by sorry

/-- **`StandsOnMainAtGate mergeAttested`, `mergeAttested_on_main` under the exception of 2026-12-18 15:49Z, is false**
(kind: restated to LEGION ruling (B) 2026-12-19 21:37:45Z): at `shutStep` `m` is on main and `o`, running, keeps its
gate shut. -/
theorem old_on_main_false : ¬ StandsOnMainAtGate mergeAttested := by sorry

/-- **`OldNeverWaits` is false** (kind: restated to LEGION ruling (B) 2026-12-19 21:37:45Z): at `shutStep` the gate
holds `m`, on main, while `o` runs. -/
theorem old_never_waits_false : ¬ OldNeverWaits := by sorry

/-- **`OldTakesMerge` is false** (kind: restated to LEGION ruling (B) 2026-12-19 21:37:45Z): at `shutStep` `m`'s move
leaves it waiting at its gate, not verifying. -/
theorem old_takes_merge_false : ¬ OldTakesMerge := by sorry

/-- `pass_moves_on_main` under the exception of 2026-12-18 15:49Z: whatever the other tasks. -/
def OldPassMoves : Prop :=
  ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup → st.s.attests = true → st.s.lingers = false →
    ∃ m, (settlePass st).effects = st.effects ++ m ∧ ∀ j, j < st.s.tasks.length →
      onMain (st.s.tasks.getD j default) = true → WaitsSettled st.s (st.s.tasks.getD j default) →
      RejoinSpares st.s (st.s.tasks.getD j default) →
      EndsStep st.s (st.s.tasks.getD j default) m ∧
        MovedOn st j ((settlePass st).s.tasks.getD j default) (st.effects ++ m)

/-- `settle_moves_on_main` under the exception of 2026-12-18 15:49Z: whatever the other tasks. -/
def OldSettleMoves : Prop :=
  ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup → st.s.attests = true → st.s.lingers = false →
    ∃ m, (settleAttestations st).effects = st.effects ++ m ∧ ∀ j, j < st.s.tasks.length →
      onMain (st.s.tasks.getD j default) = true → WaitsSettled st.s (st.s.tasks.getD j default) →
      RejoinSpares st.s (st.s.tasks.getD j default) → JoinReady (rerunDone st).s (st.s.tasks.getD j default) →
      EndsStep st.s (st.s.tasks.getD j default) m

/-- **Both are false** (kind: restated to LEGION ruling (B) 2026-12-19 21:37:45Z): at `shutStep` `m` is on main, waits
where its work stands, is spared by the waiting rejoin and its join is ready, but `o` runs, so its gate stays shut:
neither one pass nor the whole settle ends a step of `m`. -/
theorem old_pass_moves_false : ¬ OldPassMoves := by sorry

theorem old_settle_moves_false : ¬ OldSettleMoves := by sorry

/-! ## The axioms check -/


end MainGate

end Workflow

end ProgressLine
