import Cores.Workflow.LackingRules

/-!
# The attestation-head fence applies only to a task that implements or merges (INFRA-6532, #10082)

LEGION's ruling of 2026-12-18 08:34Z (INFRA-3570, #10082) on ProgressProof's exclusion `MissingAttestationHead` (the
sheet `progress-open-exclusions-2026-12-18`, item 5), in its words: "the attestation-head check applies only to a task
that implements or merges". A task that does neither is not where the fence decides: the first task that implements or
merges on each path from it to the merge is held to every head its fence would ask, as an attester that does not read
the task reads none of the tasks that build on it. Before the ruling, two attesters of one input that do not read each
other (two sibling testers, `Witnesses/SiblingTesters.lean`) each had to hold, in its own head, the head at which the
other attested the input; neither branch holds the other's commit, so neither was ever done, and the merge task that
needs both waited forever. The merge task, the plan's one sink, holds each tester's head through its joins, so its
fence keeps the check.

The copy reads the rule in `containsAttestationHeads` (`Attest.lean`): a task that neither implements nor merges
passes; any other task reads the fence as before (`heldAttestationHeads`, #10082's loop). The inputs a read of a task's
head compares (`readInputs`, through `neededAttestationHeads`) are not scoped: they stay as main's record gives them,
which the loader reads back (`readCompared`), so the scope decides the finish and the gate alone.

- `fence_scope` and `fence_kept`: the fence is the rule's words; every other task's fence is as it was.
- `complete_iff_of_scope`: a task that neither implements nor merges is complete (`AttestationComplete`, what the finish
  and the gate read) exactly where every other part holds (`CompleteButFence`).
- `tester_finishes` (`TesterFinishes`): over every stepping, the copy's finish makes done each passed task that neither
  implements nor merges and whose attestation is complete but for the fence.
- `readFound_scope`: the restated `ReadFound` (`OwnHeadRead.lean`) is #9982's rule as it was (`ReadFoundAll`) for every
  task that implements or merges; for any other task it drops only the fence, as the ruling does.
- `finishAttested_reads_own_head_all` and `gate_opens_on_own_head_read_all`: #9982's two guarantees with
  `ReadFoundAll`, the old `ReadFound` word for word, for every task that implements or merges. The restated
  guarantees (`finishAttested_reads_own_head`, `gate_opens_on_own_head_read`) say less of a task that does neither;
  these say all they said of every other task.
-/

namespace Workflow

namespace AttestHeadScope

open SettleAttest OwnHeadRead

/-- **The rule.** A task that neither implements nor merges passes the attestation-head fence. -/
theorem fence_scope {s : State} {t : Task} (hi : implements t = false) (hm : merges t = false) :
    containsAttestationHeads s t = true := by
  unfold containsAttestationHeads
  simp [hi, hm]

/-- A task that implements or merges reads the fence as it was. -/
theorem fence_kept {s : State} {t : Task} (h : (implements t || merges t) = true) :
    containsAttestationHeads s t = heldAttestationHeads s t := by
  unfold containsAttestationHeads
  simp [h]

/-- Every part of a task's completion but the attestation-head fence. -/
def CompleteButFence (s : State) (t : Task) : Prop :=
  inputsDone s.tasks t = true ∧ joinedCurrent s.tasks t = true ∧ taskAttested s t.id = true ∧
    attesterCovered s t = true ∧ passedHeadCurrent s t = true

instance (s : State) (t : Task) : Decidable (CompleteButFence s t) := by unfold CompleteButFence; infer_instance

/-- A task that neither implements nor merges is complete exactly where every other part of its completion holds. -/
theorem complete_iff_of_scope {s : State} {t : Task} (hi : implements t = false) (hm : merges t = false) :
    AttestationComplete s t ↔ CompleteButFence s t := by
  unfold AttestationComplete CompleteButFence
  rw [fence_scope hi hm]
  simp

/-- The statement over a finish `finish` (the copy's `finishAttested`, or a planted one): from every stepping, each
passed task that neither implements nor merges, and whose attestation is complete but for the fence, is made done. -/
def TesterFinishes (finish : Stepping → Stepping) : Prop :=
  ∀ (st : Stepping) (j : Nat), j < st.s.tasks.length → (st.s.tasks.getD j default).state = TaskPassed →
    implements (st.s.tasks.getD j default) = false → merges (st.s.tasks.getD j default) = false →
    CompleteButFence st.s (st.s.tasks.getD j default) →
    ((finish st).s.tasks.getD j default).state = TaskDone

/-- **The copy's finish makes such a task done**, whatever the heads its siblings attested at. -/
theorem tester_finishes : TesterFinishes finishAttested := fun st j hj hp hi hm hc => by
  rw [finishAttested_done st hj hp ((complete_iff_of_scope hi hm).2 hc)]

/-- #9982's rule as #10082's copy read it before the scope, the fence read for every task. -/
def ReadFoundAll (s : State) (T : Task) : Prop :=
  T.joinedHead ≠ "" ∧ headOf T.joinedInputs (ownKey T) = T.joinedHead ∧
    (joinInputs s.tasks T).2 = true ∧
    (∀ i ∈ (joinInputs s.tasks T).1, T.joinedHead = i.head ∨ headOf T.joinedInputs i.key = i.head) ∧
    ∀ a ∈ s.evidence, a.task ∈ implementationInputs s.tasks T → a.verdict = VerdictPass →
      reads s.tasks a.attester T.id = false → (taskOf s.tasks a.task).2 = true →
      (taskOf s.tasks a.task).1.passedHead = a.sourceHead →
      T.joinedHead = a.readHead ∨ headOf T.joinedInputs (attestationKey a) = a.readHead

/-- The restated `ReadFound` is the rule as it was for every task that implements or merges; for every other task it
is the rule without the fence, which the ruling drops. -/
theorem readFound_scope (s : State) (T : Task) :
    ((implements T || merges T) = true → (ReadFound s T ↔ ReadFoundAll s T)) ∧
      ((implements T || merges T) = false → (ReadFound s T ↔
        T.joinedHead ≠ "" ∧ headOf T.joinedInputs (ownKey T) = T.joinedHead ∧ (joinInputs s.tasks T).2 = true ∧
          ∀ i ∈ (joinInputs s.tasks T).1, T.joinedHead = i.head ∨ headOf T.joinedInputs i.key = i.head)) := by
  unfold ReadFound ReadFoundAll
  refine ⟨fun h => ?_, fun h => ?_⟩
  · simp only [h, forall_const]
  · simp only [h, Bool.false_eq_true, false_implies, and_true]

/-- #9982's guarantee of the finish as it was stated, `ReadFoundAll` the old `ReadFound` word for word, for each task
the finish makes done that implements or merges. -/
def FinishesOnOwnHeadReadAll (finish : Stepping → Stepping) : Prop :=
  ∀ (st : Stepping) (j : Nat), ((finish st).s.tasks.getD j default).state = TaskDone →
    (st.s.tasks.getD j default).state ≠ TaskDone →
    (implements ((finish st).s.tasks.getD j default) || merges ((finish st).s.tasks.getD j default)) = true →
    ReadFoundAll (finish st).s ((finish st).s.tasks.getD j default)

/-- **The finish keeps #9982's rule word for word for every task but one that neither implements nor merges.** -/
theorem finishAttested_reads_own_head_all : FinishesOnOwnHeadReadAll finishAttested :=
  fun st j hd hn hf =>
    ((readFound_scope (finishAttested st).s ((finishAttested st).s.tasks.getD j default)).1 hf).1
      (finishAttested_reads_own_head st j hd hn)

/-- **The merge's gate keeps #9982's rule word for word** for a task that implements or merges: where the gate lets
the task at `ti` through, its own pull request merged to main, or `ReadFoundAll` holds of it. -/
theorem gate_opens_on_own_head_read_all (st : Stepping) (ti : Nat) (h : (mergeAttested st ti).1 = true)
    (hf : (implements ((finishAttested st).s.tasks.getD ti default) ||
      merges ((finishAttested st).s.tasks.getD ti default)) = true) :
    onMain ((finishAttested st).s.tasks.getD ti default) = true ∨
      ReadFoundAll (finishAttested st).s ((finishAttested st).s.tasks.getD ti default) :=
  (gate_opens_on_own_head_read st ti h).imp id
    ((readFound_scope (finishAttested st).s ((finishAttested st).s.tasks.getD ti default)).1 hf).1

/-- info: 'Workflow.AttestHeadScope.fence_scope' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fence_scope
/-- info: 'Workflow.AttestHeadScope.fence_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fence_kept
/--
info: 'Workflow.AttestHeadScope.complete_iff_of_scope' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms complete_iff_of_scope
/-- info: 'Workflow.AttestHeadScope.tester_finishes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms tester_finishes
/-- info: 'Workflow.AttestHeadScope.readFound_scope' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms readFound_scope
/--
info: 'Workflow.AttestHeadScope.finishAttested_reads_own_head_all' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms finishAttested_reads_own_head_all
/--
info: 'Workflow.AttestHeadScope.gate_opens_on_own_head_read_all' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms gate_opens_on_own_head_read_all

end AttestHeadScope

end Workflow
