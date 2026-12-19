import Cores.Workflow.GateUnreadRules

/-!
# A merge task whose read lacks an attestation head its gate needs rejoins (INFRA-6532, #10082)

LEGION's decision of 2026-12-18 19:40Z, on ProgressProof's reachable stall `MergeMissingAttestationHead`
(`scratch/ReachCheck/MergeMissing.lean` on `infra-6532/progress-g2` b74c59b0, routed from a state that keeps the
progress invariant by two facts the engine can apply). The merge task `t` implements nothing and waits for its
attestation at its merge's gate. The read of its own head stands for the inputs it needs now (`readStands`), and its
answer lacks the head at which an input of `t` was attested by an attester that does not read `t`
(`containsAttestationHeads`): the outbox puts a needed `attestation:` head in the answer only where GitHub answers
`ahead` or `identical`, and the engine keeps an answer that lacks one. The head cannot change, so no read of it says
otherwise; the gate fails on that head alone; `returnsLacking`
returns only a task that implements, and `rejoinsUnread` took only an unreadable task or one whose pull request moved.
So `t` had no next move.

The rule: such a read makes the merge task rejoin, as the lacking-input return (`readLacksInput`) returns a task that
implements and the gate-unreadable rejoin (`GateUnreadRules.lean`) rejoins one that cannot be read. The rejoin
(`rejoinAttester`) asks a new join, which brings in the head, and runs the task's step again. The copy reads the case as
one predicate, `gateReadLacksHead` (`Attest.lean`), in `rejoinsUnread` (`Step.lean`).

- `gate_lacking_rejoins`: over every stepping whose tasks keep the rows' contract, a task in `LackGateAttesterCase` is
  rejoined by the settle's last pass: back at its first attesting place, running, waiting for the join of its next
  attempt, its Pass and JoinAttempt raised (`RejoinsIn`). `gate_lacking_joins`: so it runs and waits for its join, the
  next move M5 of the progress guarantee.
- `gateReadLacksHead_iff`: the predicate is the rule's words; `lackRejoins_iff`: the pass's new rejoin case is the
  decided case where the first attesting place is on the line.
- `returnLacking_lack_frame`: from every stepping no task of which is in the new case, the pass is the pass before the
  decision (`lackBeforePass`, the copy at `infra-6532/pull-moved-after-pass` 9bee5662), state and effects.
-/

namespace Workflow

namespace GateLackRules

open Rows LackingRules UnreadRules GateUnreadRules

set_option linter.unusedSimpArgs false

/-! ## The case and its statement -/

/-- LEGION's case of 2026-12-18 19:40Z: the plan attests, the tree does not linger, `t`'s own work is not on main, `t`
runs and waits for its attestation at its merge's gate, implements nothing, its needs are done, the read of its own head
stands for the inputs it needs now (`readStands`, main's `ReadStands` at cybermonklabs/legion#9982's 22fa0ba1: no task
is returned on an answer for other inputs), that read lacks an attestation head its gate needs, and its first attesting
place is on its line (the place `rejoinAttester` sends it back to). -/
def LackGateAttesterCase (s : State) (t : Task) : Prop :=
  s.attests = true ∧ s.lingers = false ∧ onMain t = false ∧ t.state = TaskRunning ∧ t.wait = WaitAttestation ∧
    merges t = true ∧ implements t = false ∧ inputsDone s.tasks t = true ∧ readStands s t = true ∧
    containsAttestationHeads s t = false ∧ (stepAt t (firstAttesting t)).2 = true

instance (s : State) (t : Task) : Decidable (LackGateAttesterCase s t) := by
  unfold LackGateAttesterCase; infer_instance

/-- The copy's predicate is the rule's words. -/
theorem gateReadLacksHead_iff (s : State) (t : Task) :
    gateReadLacksHead s t = true ↔ t.state = TaskRunning ∧ t.wait = WaitAttestation ∧ merges t = true ∧
      inputsDone s.tasks t = true ∧ readStands s t = true ∧ containsAttestationHeads s t = false := by
  unfold gateReadLacksHead
  simp only [Bool.and_eq_true, Bool.not_eq_true', beq_iff_eq, and_assoc]

/-- The copy's pass rejoins each task of the decided case. -/
theorem rejoinsUnread_of_lackCase {s : State} {t : Task} (h : LackGateAttesterCase s t) :
    rejoinsUnread s t = true := by
  obtain ⟨ha, hl, hm, hr, hw, hmg, hi, hd, hs, hx, -⟩ := h
  have hg : gateReadLacksHead s t = true := (gateReadLacksHead_iff s t).mpr ⟨hr, hw, hmg, hd, hs, hx⟩
  unfold rejoinsUnread
  simp [ha, hl, hm, hr, hw, hmg, hi, hg]

/-- **The rule.** The copy's settle rejoins each task that merges, implements nothing, waits for its attestation at
its merge's gate, and whose standing read lacks an attestation head its gate needs (2026-12-18 19:40Z). -/
theorem gate_lacking_rejoins : RejoinsIn LackGateAttesterCase returnLacking := fun st hc j hj hu =>
  (((returnLacking_spec st hc).2.1 j hj).2.1 (rejoinsUnread_of_lackCase hu)).1 hu.2.2.2.2.2.2.2.2.2.2

/-- **The stalled state has a next move.** Each such task, after the settle's last pass, runs and waits for its join
(the progress guarantee's M5). -/
theorem gate_lacking_joins (st : Stepping) (hc : Contract st.s) (j : Nat) (hj : j < st.s.tasks.length)
    (hu : LackGateAttesterCase st.s (st.s.tasks.getD j default)) :
    ((returnLacking st).s.tasks.getD j default).state = TaskRunning ∧
      ((returnLacking st).s.tasks.getD j default).wait = WaitJoin := by
  rw [gate_lacking_rejoins st hc j hj hu]
  exact ⟨rfl, rfl⟩

/-- The pass's new rejoin case, as the copy reads it, is the decided case where the first attesting place is on the
line; elsewhere the rejoin leaves the task (`LackingRules.RejoinedBy`). -/
theorem lackRejoins_iff (s : State) (t : Task) (hok : (stepAt t (firstAttesting t)).2 = true) :
    lackRejoins s t = true ↔ LackGateAttesterCase s t := by
  constructor
  · intro h
    unfold lackRejoins at h
    simp only [Bool.and_eq_true, Bool.not_eq_true', Bool.or_eq_true, beq_iff_eq] at h
    obtain ⟨⟨⟨⟨⟨ha, hl⟩, hm⟩, -⟩, hi⟩, hg⟩ := h
    obtain ⟨hr, hw, hmg, hd, hs, hx⟩ := (gateReadLacksHead_iff s t).mp hg
    exact ⟨ha, hl, hm, hr, hw, hmg, hi, hd, hs, hx, hok⟩
  · rintro ⟨ha, hl, hm, hr, hw, hmg, hi, hd, hs, hx, -⟩
    have hg : gateReadLacksHead s t = true := (gateReadLacksHead_iff s t).mpr ⟨hr, hw, hmg, hd, hs, hx⟩
    unfold lackRejoins
    simp [ha, hl, hm, hr, hw, hmg, hi, hg]

/-! ## Every other case is as it was -/

/-- The rejoin of the settle's last pass before the decision: the copy's `rejoinsUnread` at 9bee5662, which rejoins a
task that cannot be read or whose own pull request moved after its pass. -/
def rejoinsBefore (s : State) (t : Task) : Bool :=
  s.attests && !s.lingers && !onMain t &&
    (t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation && merges t) &&
    !implements t && (unreadable s t || pullMovedAfterPass t)

/-- The pass's rejoin case is the case before the decision or the decided one. -/
theorem rejoinsUnread_split (s : State) (t : Task) :
    rejoinsUnread s t = (rejoinsBefore s t || lackRejoins s t) := by
  unfold rejoinsUnread rejoinsBefore lackRejoins
  generalize (t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation && merges t) = g
  generalize s.attests = a
  generalize s.lingers = l
  generalize onMain t = m
  generalize implements t = i
  generalize unreadable s t = u
  generalize pullMovedAfterPass t = v
  generalize gateReadLacksHead s t = k
  revert a l m g i u v k
  decide

/-- One pass of the loop of the settle's last pass before the decision (`lackBeforePass`). -/
def lackBeforeStep (s0 : State) (t : Task) (p : Stepping) : Stepping :=
  if (returnsLacking s0 t && lastImplementation (lackingTask p t) != 0) = true then
    returnMoved p t.id (lackingWhy s0 t (lackingTask p t))
  else if rejoinsBefore s0 t = true then rejoinAttester p (taskIndex p.s.tasks t.id).1
  else p

/-- The settle's last pass before the decision: the copy's `returnLacking` at 9bee5662, whose rejoin does not read
`gateReadLacksHead` (`rejoinsBefore`). -/
def lackBeforePass (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let s0 := st.s
  let mut st := st
  for t in s0.tasks do
    let u := st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default
    if returnsLacking s0 t && lastImplementation u != 0 then
      st := returnInput st t.id (lastImplementation u) (lackingWhy s0 t u) default
    else if rejoinsBefore s0 t then
      st := rejoinAttester st (taskIndex st.s.tasks t.id).1
  return st

theorem lackBeforePass_eq (st : Stepping) :
    lackBeforePass st = if (!st.s.attests || st.s.lingers) = true then st
      else Id.run (forIn st.s.tasks st fun t p => pure (ForInStep.yield (lackBeforeStep st.s t p))) := by
  unfold lackBeforePass
  simp only [Id.run_bind, Id.run_pure]
  split
  · rfl
  · refine congrArg Id.run (forIn_congr_body _ _ fun t p => ?_)
    unfold lackBeforeStep
    split
    · rw [← returnInput_moved]
    · split <;> rfl

/-- From every stepping no task of which is in the decided case, the settle's last pass is the pass before the
decision: the same state and the same effects. -/
theorem returnLacking_lack_frame (st : Stepping) (h : ∀ t ∈ st.s.tasks, lackRejoins st.s t = false) :
    returnLacking st = lackBeforePass st := by
  rw [returnLacking_eq, lackBeforePass_eq]
  by_cases hg : (!st.s.attests || st.s.lingers) = true
  · simp only [hg, ↓reduceIte]
  · simp only [hg, ↓reduceIte]
    refine congrArg Id.run (forIn_congr_mem _ _ fun t ht p => ?_)
    unfold lackingStep lackBeforeStep
    rw [rejoinsUnread_split, h t ht, Bool.or_false]

/--
info: 'Workflow.GateLackRules.gate_lacking_rejoins' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms gate_lacking_rejoins
/-- info: 'Workflow.GateLackRules.gate_lacking_joins' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gate_lacking_joins
/--
info: 'Workflow.GateLackRules.gateReadLacksHead_iff' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms gateReadLacksHead_iff
/-- info: 'Workflow.GateLackRules.lackRejoins_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms lackRejoins_iff
/-- info: 'Workflow.GateLackRules.rejoinsUnread_split' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rejoinsUnread_split
/--
info: 'Workflow.GateLackRules.returnLacking_lack_frame' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms returnLacking_lack_frame

end GateLackRules

end Workflow
