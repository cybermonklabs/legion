import Cores.Workflow.UnreadRules

/-!
# A task at its merge's gate that implements nothing and that the settle cannot read rejoins (INFRA-6532, #10082)

LEGION's decision of 2026-12-18 08:34Z (INFRA-3570, #10082), on ProgressProof's exclusion `GateUnreadable` (the sheet
`progress-open-exclusions-2026-12-18`, item 3): `rejoinsUnread` also takes the task that merges and waits for
attestation at its merge's gate. Such a task that implements nothing, its needs done, no read of its own head standing
and no run of it at its place in the current generation (a carried re-admission into a new generation copies its
place, state and wait but no run), waited at its gate forever: the gate's read names the entry of the task's run at its
place, so with no run no read is asked (`queueAttestationRead`) and the gate stays shut; `returnsLacking` returns only a
task that implements; and `rejoinsUnread` rejoined only a passed task. The rejoin (`rejoinAttester`) asks a new join
and runs the task's step again, whose run lets the gate's read be asked. The decision completes LEGION's decisions of
2026-12-17 06:33Z and 08:05Z (`UnreadRules.lean`): a task at its gate that implements is returned, and a passed task
that implements nothing is rejoined.

- `gate_attester_unread_rejoins`: over every stepping whose tasks keep the rows' contract, a task in
  `UnreadGateAttesterCase` (`Unread`, running and waiting for attestation, merging, implementing nothing, its first
  attesting place on its line, and the snapshot its last join carried not the one its gate reads now,
  `gateSnapshotSame`) is rejoined by the settle's last pass: back at its first attesting place, running, waiting for
  the join of its next attempt, its Pass and JoinAttempt raised (`RejoinsIn`).
  `gate_attester_unread_joins`: so it runs and waits for its join, the next move M5 of the progress guarantee. Where
  that snapshot is the one its gate reads now, and the pass has not moved, the pass tells its stall instead of rejoining it
  (`UnreadRules.gate_attester_unread_stalls`).
- `gate_lacking_rejoins` and `gate_lacking_joins`: so is a task in `LackGateAttesterCase`, whose standing read lacks
  an attestation head its gate needs (`LackGate`, `gateReadLacksHead`), where its last join's snapshot is not the one
  its gate reads now. `gate_lacking_stalls`: where it is that one and the pass has not moved, the pass tells its stall.
- Each case holds no task verifying (`Unread`, `LackGate`): while a task verifies, the pass holds the task for that
  verifying (`LackingRules.returnLacking_spec`, `SettleAttest.returnLacking_verifying`).
- `rejoinsUnread_iff` and `rejoin_cases_disjoint`: where the pass has not moved, the rejoin case is a passed case
  (`passedRejoins`) or a gate case (`gateRejoins`), and no task is in both.
- `returnLacking_gate_frame`: where no task verifies and no task is in a gate case, has a moved pass or awaits a
  forward read, the pass is `passedRejoinPass`.
- `merged_stays`: a task whose own pull request merged to main, a task waiting at its merge's gate among them, is
  neither returned nor rejoined by the pass: at its gate it stands as merged (`MergedGate.lean`).
-/

namespace Workflow

namespace GateUnreadRules

open Rows LackingRules UnreadRules

set_option linter.unusedSimpArgs false

/-! ## The case and its statement -/

/-- LEGION's case of 2026-12-18 08:34Z: `t` is `Unread`, runs and waits for attestation at its merge's gate, merges,
implements nothing, and its first attesting place is on its line (the place `rejoinAttester` sends it back to); and the
snapshot its last join carried is not the one its gate reads now (`gateSnapshotSame`), the case the pass still leaves
to the rejoin. -/
def UnreadGateAttesterCase (s : State) (t : Task) : Prop :=
  Unread s t ∧ t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ merges t = true ∧ implements t = false ∧
    (stepAt t (firstAttesting t)).2 = true ∧ gateSnapshotSame s t = false

instance (s : State) (t : Task) : Decidable (UnreadGateAttesterCase s t) := by
  unfold UnreadGateAttesterCase; infer_instance

/-- The copy's pass rejoins each task of the decided case. -/
theorem rejoinsUnread_of_unreadGateAttesterCase {s : State} {t : Task} (h : UnreadGateAttesterCase s t) :
    rejoinsUnread s t = true := by
  obtain ⟨hU, hr, hw, hmg, hi, -⟩ := h
  have hu := unreadable_of_unread hU
  obtain ⟨ha, hl, -, -, -, -, hm, hv⟩ := hU
  unfold rejoinsUnread
  simp [ha, hl, hr, hw, hmg, hi, hu, hm, hv]

/-- **The rule.** The copy's settle rejoins each task that merges, implements nothing, waits for attestation at its
merge's gate, and that it cannot read (2026-12-18 08:34Z), where its last join's snapshot is not the one its gate reads
now. -/
theorem gate_attester_unread_rejoins : RejoinsIn UnreadGateAttesterCase returnLacking := fun st hc j hj hu =>
  (((returnLacking_spec st hc).2.1 j hj).2.1 (rejoinsUnread_of_unreadGateAttesterCase hu) hu.1.calm
    (by rw [stallsAtGate_running hu.2.1, hu.2.2.2.2.2.2, Bool.and_false])).1 hu.2.2.2.2.2.1

/-- Each such task, after the settle's last pass, runs and waits for its join (the progress guarantee's M5). -/
theorem gate_attester_unread_joins (st : Stepping) (hc : Contract st.s) (j : Nat) (hj : j < st.s.tasks.length)
    (hu : UnreadGateAttesterCase st.s (st.s.tasks.getD j default)) :
    ((returnLacking st).s.tasks.getD j default).state = TaskRunning ∧
      ((returnLacking st).s.tasks.getD j default).wait = WaitJoin := by
  rw [gate_attester_unread_rejoins st hc j hj hu]
  exact ⟨rfl, rfl⟩

/-- The gate case of a read that lacks a head, of task `t` in state `s`: the plan attests and the tree does not linger,
`t`'s work is not on main, it runs and waits for attestation at its merge's gate, merges and implements nothing, its
needs are done, and its standing read lacks an attestation head its gate needs (`gateReadLacksHead`); and no task of
`s` verifies (`aTaskVerifies`: while one does, the pass holds `t` instead of rejoining it or telling its stall, LEGION's
rule). -/
def LackGate (s : State) (t : Task) : Prop :=
  s.attests = true ∧ s.lingers = false ∧ onMain t = false ∧ t.state = TaskRunning ∧ t.wait = WaitAttestation ∧
    merges t = true ∧ implements t = false ∧ inputsDone s.tasks t = true ∧ readStands s t = true ∧
    containsAttestationHeads s t = false ∧ aTaskVerifies s.tasks = false

/-- No task verifies where a task is in `LackGate`. -/
theorem LackGate.calm {s : State} {t : Task} (h : LackGate s t) : aTaskVerifies s.tasks = false :=
  h.2.2.2.2.2.2.2.2.2.2

/-- `LackGate` where the rejoin has an attesting step to go back to and the snapshot its last join carried is not the
one its gate reads now: the pass rejoins the task. -/
def LackGateAttesterCase (s : State) (t : Task) : Prop :=
  LackGate s t ∧ (stepAt t (firstAttesting t)).2 = true ∧ gateSnapshotSame s t = false

/-- `LackGate` with an unchanged snapshot and no moved pass: the pass tells its stall. -/
def LackGateStallCase (s : State) (t : Task) : Prop :=
  LackGate s t ∧ gateSnapshotSame s t = true ∧ passMoved s t = false

theorem rejoinsUnread_of_lackGate {s : State} {t : Task} (h : LackGate s t) : rejoinsUnread s t = true := by
  obtain ⟨ha, hl, hm, hr, hw, hmg, hi, hd, hs, hx, -⟩ := h
  unfold rejoinsUnread gateReadLacksHead
  simp [ha, hl, hm, hr, hw, hmg, hi, hd, hs, hx]

theorem gate_lacking_rejoins : RejoinsIn LackGateAttesterCase returnLacking := fun st hc j hj hu =>
  (((returnLacking_spec st hc).2.1 j hj).2.1 (rejoinsUnread_of_lackGate hu.1) hu.1.calm
    (by rw [stallsAtGate_running hu.1.2.2.2.1, hu.2.2, Bool.and_false])).1 hu.2.1

theorem gate_lacking_joins (st : Stepping) (hc : Contract st.s) (j : Nat) (hj : j < st.s.tasks.length)
    (hu : LackGateAttesterCase st.s (st.s.tasks.getD j default)) :
    ((returnLacking st).s.tasks.getD j default).state = TaskRunning ∧
      ((returnLacking st).s.tasks.getD j default).wait = WaitJoin := by
  rw [gate_lacking_rejoins st hc j hj hu]
  exact ⟨rfl, rfl⟩

theorem gate_lacking_stalls : StallsIn LackGateStallCase returnLacking := fun st hc j hj hu =>
  ((returnLacking_spec st hc).2.1 j hj).2.2.1 (rejoinsUnread_of_lackGate hu.1) hu.1.calm
    (by rw [stallsAtGate_running hu.1.2.2.2.1, hu.2.1, hu.2.2, Bool.and_true, Bool.not_false])

/-! ## Every other case is as it was -/

/-- A passed task that implements nothing and cannot be read, its own work not on main. -/
def passedRejoins (s : State) (t : Task) : Bool :=
  s.attests && !s.lingers && !onMain t && t.state == TaskPassed && !implements t && unreadable s t

def gateRejoins (s : State) (t : Task) : Bool :=
  s.attests && !s.lingers && !onMain t && (t.state == TaskRunning && t.wait == WaitAttestation && merges t) &&
    !implements t && (unreadable s t || gateReadLacksHead s t)

/-- The pass's rejoin case is the case of 08:05Z or the decided case, where the task's pass did not go stale
(`passMoved`). -/
theorem rejoinsUnread_iff (s : State) (t : Task) (hm : passMoved s t = false) :
    rejoinsUnread s t = (passedRejoins s t || gateRejoins s t) := by
  unfold rejoinsUnread passedRejoins gateRejoins
  rw [hm, Bool.or_false]
  cases hp : (t.state == TaskPassed)
  · generalize (unreadable s t || gateReadLacksHead s t) = uk
    generalize (t.state == TaskRunning && t.wait == WaitAttestation && merges t) = g
    generalize s.attests = a
    generalize s.lingers = l
    generalize onMain t = m
    generalize implements t = i
    generalize unreadable s t = u
    revert a l m g i u uk
    decide
  · have hr : (t.state == TaskRunning) = false := by
      rw [show t.state = TaskPassed from beq_iff_eq.mp hp]
      decide
    have hk : gateReadLacksHead s t = false := by
      unfold gateReadLacksHead
      rw [hr]
      rfl
    rw [hr, hk]
    generalize (t.wait == WaitAttestation) = w
    generalize merges t = mg
    generalize s.attests = a
    generalize s.lingers = l
    generalize onMain t = m
    generalize implements t = i
    generalize unreadable s t = u
    revert a l m w mg i u
    decide

/-- No task is in both rejoin cases: the first is passed, the second runs. -/
theorem rejoin_cases_disjoint (s : State) (t : Task) : (passedRejoins s t && gateRejoins s t) = false := by
  unfold passedRejoins gateRejoins
  cases h : (t.state == TaskPassed)
  · simp
  · have hp : t.state = TaskPassed := by simpa using h
    have hr : (t.state == TaskRunning) = false := by rw [hp]; decide
    simp [hr]

/-- One pass of the loop of the settle's last pass before the decision (`passedRejoinPass`). -/
def passedRejoinStep (s0 : State) (t : Task) (p : Stepping) : Stepping :=
  if (returnsLacking s0 t && lastImplementation (lackingTask p t) != 0) = true then
    returnMoved p t.id (lackingWhy s0 t (lackingTask p t))
  else if passedRejoins s0 t = true then rejoinAttester p (taskIndex p.s.tasks t.id).1
  else p

/-- The settle's last pass before the decision: the copy's `returnLacking` at e35f4e35, which rejoins only a passed
task (`passedRejoins`). -/
def passedRejoinPass (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let s0 := st.s
  let mut st := st
  for t in s0.tasks do
    let u := st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default
    if returnsLacking s0 t && lastImplementation u != 0 then
      st := returnInput st t.id (lastImplementation u) (lackingWhy s0 t u) default
    else if passedRejoins s0 t then
      st := rejoinAttester st (taskIndex st.s.tasks t.id).1
  return st

theorem passedRejoinPass_eq (st : Stepping) :
    passedRejoinPass st = if (!st.s.attests || st.s.lingers) = true then st
      else Id.run (forIn st.s.tasks st fun t p => pure (ForInStep.yield (passedRejoinStep st.s t p))) := by
  unfold passedRejoinPass
  simp only [Id.run_bind, Id.run_pure]
  split
  · rfl
  · refine congrArg Id.run (forIn_congr_body _ _ fun t p => ?_)
    unfold passedRejoinStep
    split
    · rw [← returnInput_moved]
    · split <;> rfl

/-- With no verifier, gate case, moved pass or due forward read, the settle's last pass is the earlier
pass: the same state and effects. A passed task never tells the same-snapshot gate stall. -/
theorem returnLacking_gate_frame (st : Stepping) (hv : aTaskVerifies st.s.tasks = false)
    (h : ∀ t ∈ st.s.tasks, gateRejoins st.s t = false ∧ passMoved st.s t = false ∧ (forwardWaits st.s t).2 = false) :
    returnLacking st = passedRejoinPass st := by
  rw [returnLacking_eq, passedRejoinPass_eq]
  by_cases hg : (!st.s.attests || st.s.lingers) = true
  · simp only [hg, ↓reduceIte]
  · simp only [hg, ↓reduceIte]
    refine congrArg Id.run (forIn_congr_mem _ _ fun t ht p => ?_)
    unfold lackingStep passedRejoinStep
    simp only [rejoinsUnread_iff _ _ (h t ht).2.1, (h t ht).1, Bool.or_false, (h t ht).2.2, hv,
      Bool.false_eq_true, ↓reduceIte]
    cases hpr : passedRejoins st.s t
    · simp only [hpr, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
    · have hp : t.state = TaskPassed := by
        simp only [passedRejoins, Bool.and_eq_true, beq_iff_eq] at hpr
        exact hpr.1.1.2
      have hr : (t.state == TaskRunning) = false := by rw [hp]; decide
      simp only [hpr, hr, Bool.false_and, Bool.and_false, Bool.false_eq_true, ↓reduceIte]
      by_cases hempty : (lackingTask p t).line = []
      · have hno : rejoinAttester p (taskIndex p.s.tasks t.id).1 = p :=
          SettleAttest.rejoin_noop p _ (stepAt_nil hempty)
        simp [hempty, hno]
      · have hnonempty : (lackingTask p t).line.isEmpty = false := by
          cases hline : (lackingTask p t).line with
          | nil => exact absurd hline hempty
          | cons a l => simp [hline]
        simp only [hnonempty, Bool.not_false, Bool.and_true, ↓reduceIte]

/-! ## A task whose own pull request merged to main -/

/-- A task whose own pull request merged to main, a task waiting for attestation at its merge's gate among them: the
settle's last pass neither returns nor rejoins it. At its gate it stands as merged (`MergedGate.lean`); passed, it
stands as on main (`UnreadRules.merged_unread_stands`). -/
theorem merged_stays (st : Stepping) (hc : Contract st.s) (j : Nat) (hj : j < st.s.tasks.length)
    (hm : onMain (st.s.tasks.getD j default) = true) :
    (returnLacking st).s.tasks.getD j default = st.s.tasks.getD j default := by
  have hr : returnsLacking st.s (st.s.tasks.getD j default) = false := by
    unfold returnsLacking
    rw [hm]
    simp
  have hu : rejoinsUnread st.s (st.s.tasks.getD j default) = false := by
    unfold rejoinsUnread
    rw [hm]
    simp
  exact ((returnLacking_spec st hc).2.1 j hj).2.2.2 hr hu

/--
info: 'Workflow.GateUnreadRules.gate_attester_unread_rejoins' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms gate_attester_unread_rejoins
/--
info: 'Workflow.GateUnreadRules.gate_attester_unread_joins' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms gate_attester_unread_joins
/-- info: 'Workflow.GateUnreadRules.gate_lacking_rejoins' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gate_lacking_rejoins
/-- info: 'Workflow.GateUnreadRules.gate_lacking_joins' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gate_lacking_joins
/-- info: 'Workflow.GateUnreadRules.gate_lacking_stalls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gate_lacking_stalls
/-- info: 'Workflow.GateUnreadRules.rejoinsUnread_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rejoinsUnread_iff
/-- info: 'Workflow.GateUnreadRules.rejoin_cases_disjoint' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rejoin_cases_disjoint
/--
info: 'Workflow.GateUnreadRules.returnLacking_gate_frame' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms returnLacking_gate_frame
/-- info: 'Workflow.GateUnreadRules.merged_stays' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merged_stays

end GateUnreadRules

end Workflow
