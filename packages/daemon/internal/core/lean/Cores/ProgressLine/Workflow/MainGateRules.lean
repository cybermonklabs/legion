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
    inputDone u = true ↔ u.state = TaskDone ∨ u.state = TaskVerifying ∨ (u.state = TaskPassed ∧ onMain u = true) := by
  unfold inputDone isDone standsOnMain stepsPassed
  by_cases hp : u.state = TaskPassed
  · simp [hp, TaskPassed, TaskDone, TaskVerifying]
  · by_cases hv : u.state = TaskVerifying
    · simp [hv]
    · by_cases hd : u.state = TaskDone
      · simp [hd]
      · simp [hp, hv, hd]

/-- A task made done or kept by the finish is on main exactly where it was. -/
theorem onMain_doneOrSame {x y : Task} (h : DoneOrSame x y) : onMain y = onMain x := by
  rcases h with rfl | ⟨-, rfl⟩ <;> rfl

theorem finishAttested_onMain (st : Stepping) (j : Nat) :
    onMain ((finishAttested st).s.tasks.getD j default) = onMain (st.s.tasks.getD j default) :=
  onMain_doneOrSame ((whole_finishAttested st).2 j)

/-- **On main, the gate opens exactly when every other task is finished after the finish pass** (Go's gate, LEGION's
ruling (B) of 2026-12-19 21:37:45Z). -/
theorem mergeAttested_on_main (st : Stepping) (ti : Nat)
    (hm : onMain ((finishAttested st).s.tasks.getD ti default) = true) :
    (mergeAttested st ti).1 = true ↔
      ∀ u ∈ (finishAttested st).s.tasks, u.id ≠ ((finishAttested st).s.tasks.getD ti default).id →
        inputDone u = true := by
  rw [gate_iff]
  unfold GateOpensAt GateOpen
  exact ⟨fun h => h.1, fun h => ⟨h, Or.inl hm⟩⟩

/-- The statement of `mergeAttested_on_main` under the exception of 2026-12-18 15:49Z, over a gate: from every
stepping, the task at `ti` whose work is on main (`onMain`), as the gate reads it after the finish, passes the gate,
whatever the other tasks. -/
def StandsOnMainAtGate (gate : Stepping → Nat → Bool × Stepping) : Prop :=
  ∀ (st : Stepping) (ti : Nat), onMain ((finishAttested st).s.tasks.getD ti default) = true → (gate st ti).1 = true

/-- That statement over a gate implies the one before it: it reads no other task, and either way of reaching main. -/
theorem standsMerged_of_onMain {gate : Stepping → Nat → Bool × Stepping} (h : StandsOnMainAtGate gate) :
    StandsMergedAtGate gate := fun st ti hm _ => h st ti (onMain_of_own hm)

/-- A current failure that would return an on-main tester is refused as a failure on main. -/
theorem b_on_main_attester_cannot_fail (s : State) (t : Task) (row : Row) (entry : Run) (r : Report)
    (late : Bool) (hm : onMain t = true) (hf : returnsTask t row r = true) :
    attestationOf s t row entry r true late = ([], "FAILED_INPUTS_ON_MAIN", ownOnMainWords t.id) := by
  simp [attestationOf, ownOnMainFailure, hm, hf]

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
      MovesFrom x.s (passAttested x j).2 j c n w (moveOn x j c n w).s (moveOn x j c n w).effects := by
  obtain ⟨h1, h2⟩ := passAttested_waiting x j hj ha hw hs
  have hg : GateOpensAt x j := by
    unfold GateOpensAt GateOpen
    refine ⟨?_, Or.inl ((finishAttested_onMain x j).trans hm)⟩
    rw [(finishAttested_pull x j).1]
    exact finishAttested_others x _ ho
  have hf : (passAttested x j).1 = false := by
    cases h : (passAttested x j).1
    · rfl
    · exact absurd hg (h1.mp h).2
  exact ⟨hf, h2 hf, moveOn_moves x j c n w (passAttested_attests x j) hj hN hf⟩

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
    (ho : ∀ u ∈ x.s.tasks, u.id ≠ (x.s.tasks.getD j default).id → inputDone u = true) : TakesMerge x j c n w := by
  obtain ⟨hj, hN, ha, hr, hw, hs, hm, hc, hmerge, hhold⟩ := h
  exact merged_gate_takes_merge x j c n w ⟨hj, hN, ha, hr, hw, hs, hm, ho, hc, hmerge, hhold⟩ hL

/-- `on_main_gate_takes_merge` under the exception of 2026-12-18 15:49Z: whatever the other tasks. -/
def OldTakesMerge : Prop :=
  ∀ (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord),
    OnMainAtGate x j → GatePullLoaded x.s → TakesMerge x j c n w

/-! ## The settle moves it on -/

/-- A review entered again keeps every task but its own as it was. -/
theorem reenter_frame' (x : Stepping) (ti : Nat) (hj : ti < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup) :
    Frame ti x (reenterReview x ti) := by
  by_cases hp : (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).1.phase = Reviewing
  · exact (reenter_frame x ti hj hN hp).1
  · rw [reenterReview_of_not x ti (fun h => hp h.2)]
    exact Frame.refl _ _

/-- One task's settle keeps every other task as it was or makes it done, and keeps the tasks' ids. -/
theorem settleStep_frame (settled : State) (t : Task) (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hj : (taskIndex x.s.tasks t.id).1 < x.s.tasks.length) :
    Frame (taskIndex x.s.tasks t.id).1 x (settleStep settled t x) := by
  have hy := settleBody_yield settled t x
  generalize settleStep settled t x = y at hy
  unfold settleBody at hy
  dsimp only [Id.run, pure, bind] at hy
  generalize taskIndex x.s.tasks t.id = p at hy hj ⊢
  obtain ⟨ti, b⟩ := p
  dsimp only at hy hj ⊢
  repeat' split at hy
  all_goals (injection hy with hy; subst hy)
  all_goals first
    | exact Frame.refl _ _
    | exact (rejoin_frame x ti).1
    | exact (moveOn_frame x ti _ _ _ hj hN).1
    | exact reenter_frame' x ti hj hN

/-- The settle's loop reaches the task at index `n` with the ids kept and every task from `n` on as the finish left it,
or made done. -/
theorem settleAt_from (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    ∀ n, n ≤ (finishAttested st).s.tasks.length →
      (settleAt st n).s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
      ∀ k, n ≤ k → DoneOrSame ((finishAttested st).s.tasks.getD k default) ((settleAt st n).s.tasks.getD k default)
  | 0, _ => by
    have h0 : settleAt st 0 = finishAttested st := by unfold settleAt; simp
    rw [h0]
    exact ⟨(whole_finishAttested st).1.2.2.1, fun _ _ => DoneOrSame.refl _⟩
  | n + 1, h => by
    obtain ⟨hid, hd⟩ := settleAt_from st hN n (by omega)
    have hn : n < (finishAttested st).s.tasks.length := by omega
    rw [settleAt_succ st hn]
    have hids : (finishAttested st).s.tasks.map (·.id) = st.s.tasks.map (·.id) := (whole_finishAttested st).1.2.2.1
    have hxN : ((settleAt st n).s.tasks.map (·.id)).Nodup := by rw [hid]; exact hN
    have hxl : n < (settleAt st n).s.tasks.length := by
      rw [length_of_ids hid, ← length_of_ids hids]; exact hn
    have hti : taskIndex (settleAt st n).s.tasks ((finishAttested st).s.tasks.getD n default).id = (n, true) := by
      rw [← getD_id (hid.trans hids.symm) n]
      exact taskIndex_nodup hxN hxl
    have hF := settleStep_frame (finishAttested st).s ((finishAttested st).s.tasks.getD n default) (settleAt st n) hxN
      (by rw [hti]; exact hxl)
    rw [hti] at hF
    exact ⟨hF.1.2.2.1.trans hid, fun k hk => (hd k (by omega)).trans (hF.2 k (by omega))⟩

/-- The settle writes no task's own pull request or on-main fact: when its loop reaches the task at index `j`, that
task is on main exactly where the input's was. -/
theorem settleAt_onMain (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (j : Nat)
    (hj : j < st.s.tasks.length) :
    onMain ((settleAt st j).s.tasks.getD j default) = onMain (st.s.tasks.getD j default) := by
  have hlen : (finishAttested st).s.tasks.length = st.s.tasks.length :=
    length_of_ids (whole_finishAttested st).1.2.2.1
  obtain ⟨-, hd⟩ := settleAt_from st hN j (by omega)
  rw [onMain_doneOrSame (hd j (Nat.le_refl j)), finishAttested_onMain]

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
    (hk : RejoinSpares s T) : SettleAttest.MovesOn s T :=
  ⟨hw, hk, fun _ h => by rw [hm] at h; exact absurd h (by decide)⟩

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
        MovedOn st j ((settlePass st).s.tasks.getD j default) (st.effects ++ m) := by
  obtain ⟨m, hm, hR⟩ := settle_rule st hN ha hlin
  refine ⟨m, hm, fun j hj hmain hw hk ho => ?_⟩
  have hlen : (finishAttested st).s.tasks.length = st.s.tasks.length :=
    length_of_ids (whole_finishAttested st).1.2.2.1
  have hg : GateOpensAt (settleAt st j) j := by
    unfold GateOpensAt GateOpen
    refine ⟨?_, Or.inl ((finishAttested_onMain _ j).trans ((settleAt_onMain st hN j hj).trans hmain))⟩
    rw [(finishAttested_pull (settleAt st j) j).1,
      getD_id (settleAt_from st hN j (by omega)).1 j]
    exact finishAttested_others (settleAt st j) _ ho
  exact (hR j hj).2.2.1 (movesOn_of_onMain hmain hw hk) (Or.inr hg)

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
      EndsStep st.s (st.s.tasks.getD j default) m := by
  obtain ⟨-, hs0, m0, hm0, -⟩ := RerunDone.rerunDone_tasks st hN (by simp [ha, hlin])
  have hN' : ((rerunDone st).s.tasks.map (·.id)).Nodup := by rw [RerunDone.rerunDone_ids]; exact hN
  have hrows : (rerunDone st).s.rows = st.s.rows := by
    have h := congrArg State.rows hs0
    exact h
  have ha' : (rerunDone st).s.attests = true := (RerunDone.rerunDone_attests st).trans ha
  have hl' : (rerunDone st).s.lingers = false := (RerunDone.rerunDone_lingers st).trans hlin
  have hlen : (rerunDone st).s.tasks.length = st.s.tasks.length := length_of_ids (RerunDone.rerunDone_ids st)
  have hT : ∀ j, (st.s.tasks.getD j default).state = TaskRunning →
      (rerunDone st).s.tasks.getD j default = st.s.tasks.getD j default := fun j hs => by
    rcases RerunDone.rerunDone_task st hN j with h | ⟨hr, -, -⟩
    · exact h
    · have := ((RerunDone.rerunsDone_iff _ _).mp hr).1
      rw [hs] at this
      exact absurd this (by decide)
  obtain ⟨m1, hm1, hR⟩ := pass_moves_on_main (rerunDone st) hN' ha' hl'
  -- `EndsStep` reads the task's row, which the rerun keeps
  have hE : ∀ (T : Task) (l : List Effect), EndsStep (rerunDone st).s T l → EndsStep st.s T l := fun T l h => by
    unfold EndsStep SettleAttest.stepRow at h ⊢
    rw [hrows] at h
    exact h
  have hR' : ∀ j, j < st.s.tasks.length → onMain (st.s.tasks.getD j default) = true →
      WaitsSettled st.s (st.s.tasks.getD j default) → RejoinSpares st.s (st.s.tasks.getD j default) →
      JoinReady (rerunDone st).s (st.s.tasks.getD j default) →
      (∀ u ∈ (settleAt (rerunDone st) j).s.tasks, u.id ≠ (st.s.tasks.getD j default).id → inputDone u = true) →
      EndsStep st.s (st.s.tasks.getD j default) m1 := fun j hj hmain hw hk hr ho => by
    have hTj := hT j hw.1
    have hw' : WaitsSettled (rerunDone st).s ((rerunDone st).s.tasks.getD j default) := by
      rw [hTj]
      refine ⟨hw.1, hw.2.1, hr, hw.2.2.2.1, ?_⟩
      have := hw.2.2.2.2
      unfold WorkStandsDoc SettleAttest.stepRow at this ⊢
      rw [hrows]
      exact this
    -- the rejoin reads the task's row, its join and its own evidence, which the rerun keeps where the join is ready
    have hk' : RejoinSpares (rerunDone st).s ((rerunDone st).s.tasks.getD j default) := by
      rw [hTj]
      rintro ⟨hi, hr'⟩
      refine hk ⟨hi, ?_⟩
      rcases hr' with h1 | h1 | h1
      · left
        unfold WorkRejected SettleAttest.stepRow at h1 ⊢
        rw [hrows] at h1
        exact h1
      · right; left
        rw [← RejoinMono.joinedCurrent_rej (RerunDone.rerunDone_rej st hN).tasks _ hr]
        exact h1
      · right; right
        rw [← RejoinMono.ownEvidenceStale_rej (RerunDone.rerunDone_rej st hN)]
        exact h1
    have h := (hR j (by rw [hlen]; exact hj) (by rw [hTj]; exact hmain) hw' hk' (by rw [hTj]; exact ho)).1
    rw [hTj] at h
    exact hE _ _ h
  obtain ⟨k, -, hS, -, hfix⟩ := SettleFixpoint.settle_repeats st hN
  cases k with
  | zero =>
    have hfix' : settlePassDone st = st := hfix
    have he : (settlePass (rerunDone st)).effects = st.effects := congrArg Stepping.effects hfix'
    refine ⟨m0 ++ m1, ?_, fun j hj hmain hw hk hr ho => ?_⟩
    · rw [hS]
      show st.effects = _
      rw [← List.append_assoc, ← hm0, ← hm1, he]
    · obtain ⟨f, hf, hf'⟩ := hR' j hj hmain hw hk hr ho
      exact ⟨f, List.mem_append_right _ hf, hf'⟩
  | succ k =>
    obtain ⟨m2, hm2⟩ := StaleEvidence.passes_effects k (settlePassDone st) (RerunDone.passDone_ids st hN)
    refine ⟨m0 ++ (m1 ++ m2), ?_, fun j hj hmain hw hk hr ho => ?_⟩
    · rw [hS]
      show (SettleRepeat.passes k (settlePassDone st)).effects = _
      rw [hm2]
      show (settlePass (rerunDone st)).effects ++ m2 = _
      rw [hm1, hm0, List.append_assoc, List.append_assoc]
    · obtain ⟨f, hf, hf'⟩ := hR' j hj hmain hw hk hr ho
      exact ⟨f, List.mem_append_right _ (List.mem_append_left _ hf), hf'⟩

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
      inputDone (shutStep.s.tasks.getD 2 default) = false := by
  unfold JoinReady
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- **`StandsOnMainAtGate mergeAttested`, `mergeAttested_on_main` under the exception of 2026-12-18 15:49Z, is false**
(kind: restated to LEGION ruling (B) 2026-12-19 21:37:45Z): at `shutStep` `m` is on main and `o`, running, keeps its
gate shut. -/
theorem old_on_main_false : ¬ StandsOnMainAtGate mergeAttested := by
  intro h
  have hg := h shutStep 1 shutStep_facts.2.2.2.2.2.2.2.1
  have hs : (mergeAttested shutStep 1).1 = false := by decide +kernel
  rw [hs] at hg
  exact absurd hg (by decide)

/-- **`OldNeverWaits` is false** (kind: restated to LEGION ruling (B) 2026-12-19 21:37:45Z): at `shutStep` the gate
holds `m`, on main, while `o` runs. -/
theorem old_never_waits_false : ¬ OldNeverWaits := by
  intro h
  obtain ⟨hj, hN, ha, -, hw, hs, hm, -⟩ := shutStep_facts
  have hf := (h shutStep 1 default default default hj hN ha hw hs hm).1
  have hp : (passAttested shutStep 1).1 = true := by decide +kernel
  rw [hp] at hf
  exact absurd hf (by decide)

/-- **`OldTakesMerge` is false** (kind: restated to LEGION ruling (B) 2026-12-19 21:37:45Z): at `shutStep` `m`'s move
leaves it waiting at its gate, not verifying. -/
theorem old_takes_merge_false : ¬ OldTakesMerge := by
  intro h
  obtain ⟨-, -, -, -, -, -, -, -, hA, hL, -⟩ := shutStep_facts
  have hv := (h shutStep 1 default default default hA hL).1
  have hn : ((moveOn shutStep 1 default default default).s.tasks.getD 1 default).state ≠ TaskVerifying := by
    decide +kernel
  exact hn hv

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
theorem old_pass_moves_false : ¬ OldPassMoves := by
  intro h
  obtain ⟨hj, hN, ha, hl, -, -, hm, -, -, -, hws, hk, -, -⟩ := shutStep_facts
  obtain ⟨m, hm', hall⟩ := h shutStep hN ha hl
  obtain ⟨f, hf, hk', ht, -⟩ := (hall 1 hj hm hws hk).1
  have he : (settlePass shutStep).effects = m := by rw [hm']; rfl
  have hno : (settlePass shutStep).effects.any
      (fun e => e.kind == EffectEndStep && e.step.task == "m") = false := by decide +kernel
  rw [he, List.any_eq_false] at hno
  exact hno f hf (by rw [hk', ht]; decide +kernel)

theorem old_settle_moves_false : ¬ OldSettleMoves := by
  intro h
  obtain ⟨hj, hN, ha, hl, -, -, hm, -, -, -, hws, hk, hr, -⟩ := shutStep_facts
  obtain ⟨m, hm', hall⟩ := h shutStep hN ha hl
  obtain ⟨f, hf, hk', ht, -⟩ := hall 1 hj hm hws hk hr
  have he : (settleAttestations shutStep).effects = m := by rw [hm']; rfl
  have hno : (settleAttestations shutStep).effects.any
      (fun e => e.kind == EffectEndStep && e.step.task == "m") = false := by decide +kernel
  rw [he, List.any_eq_false] at hno
  exact hno f hf (by rw [hk', ht]; decide +kernel)

/-! ## The axioms check -/

/-- info: 'ProgressLine.Workflow.MainGate.inputDone_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms inputDone_iff
/-- info: 'ProgressLine.Workflow.MainGate.mergeAttested_on_main' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms mergeAttested_on_main
/-- info: 'ProgressLine.Workflow.MainGate.standsMerged_of_onMain' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms standsMerged_of_onMain
/-- info: 'ProgressLine.Workflow.MainGate.shutStep_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms shutStep_facts
/-- info: 'ProgressLine.Workflow.MainGate.old_on_main_false' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms old_on_main_false
/--
info: 'ProgressLine.Workflow.MainGate.b_on_main_attester_cannot_fail' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms b_on_main_attester_cannot_fail
/-- info: 'ProgressLine.Workflow.MainGate.on_main_never_waits' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms on_main_never_waits
/-- info: 'ProgressLine.Workflow.MainGate.old_never_waits_false' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms old_never_waits_false
/-- info: 'ProgressLine.Workflow.MainGate.on_main_gate_takes_merge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms on_main_gate_takes_merge
/-- info: 'ProgressLine.Workflow.MainGate.old_takes_merge_false' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms old_takes_merge_false
/-- info: 'ProgressLine.Workflow.MainGate.settleAt_onMain' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleAt_onMain
/-- info: 'ProgressLine.Workflow.MainGate.pass_moves_on_main' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pass_moves_on_main
/-- info: 'ProgressLine.Workflow.MainGate.settle_moves_on_main' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_moves_on_main
/-- info: 'ProgressLine.Workflow.MainGate.old_pass_moves_false' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms old_pass_moves_false
/-- info: 'ProgressLine.Workflow.MainGate.old_settle_moves_false' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms old_settle_moves_false

end MainGate

end Workflow

end ProgressLine
