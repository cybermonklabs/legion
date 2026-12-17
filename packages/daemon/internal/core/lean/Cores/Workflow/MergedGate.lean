import Cores.Workflow.LackingRules
import Cores.Workflow.Rows.EnterExact

/-!
# A task that merges and whose own pull request merged to main stands as merged at its gate

LEGION's decision of 2026-12-17 04:13Z (INFRA-3570), after cybermonklabs/legion#9982's review: the spec's R7 and R24
gain "A task that merges and whose own pull request merged to main stands as merged at its merge gate, so its merge
moves the issue to verifying also where the read of its own head lacks one of its inputs" (v104; "to main" and "A merge
into another issue's branch is no merge of the task's work" at v105, 04:15Z).

Before it, such a task waited at the merge's gate forever: the settle's last pass does not return it (`returnsLacking`:
its own pull request merged), its gate needed its own coverage (`passedHeadCurrent` through `containsAttestationHeads`),
which a read that lacks an input never gives, and nothing else moves a task that waits for attestation at the gate.
`Faults/MergedGateWaits.lean` plants that gate. The copy's gate (`mergeAttested`) now lets such a task through wherever
each other task is done or stands as on main, and the move on takes it to its merge, whose entry takes the merge already
made (`takeMerge`) where the issue's pull request merged to main.

- `mergeAttested_stands`: the statement over a gate (`StandsMergedAtGate`), which the copy's gate meets.
- `gate_frame`: every other case of the gate is as it was: for a task whose own pull request did not merge to main, the
  gate opens exactly where each other task is done or stands as on main and the task's attestation is complete, and
  wherever the gate is read its stepping is the rounds, then the task's ancestry read (`mergeAttested_reads`).
- `merged_never_waits`: from every stepping whose task ids are distinct, a task that waits for attestation at the
  merge's gate, whose own pull request merged to main and each other task of which is done or stands as on main, is not
  held there: its wait is left and the move on is the entry of its next place (`MovesFrom`, `Entry`).
- `revoke_skips_merged`: the second question of the review (its B5): a task that stands as on main, which holds no task
  that needs it (`inputDone`), is never returned by the revoke (`returnInputs`): `revocable` is false for it
  (`revocable_false_of_standsOnMain`), and the return of a failure's inputs leaves it as it was, over every stepping
  whose tasks keep the rows' contract and every list of the state's task ids. `merged_outside_stands` (LackingRules)
  is the same for the settle's last pass.
-/

namespace Workflow

namespace MergedGate

open Rows Rows.EnterExact SettleAttest LackingRules

set_option linter.unusedSimpArgs false

/-! ## The merge's gate -/

/-- The statement over a gate `gate` (the copy's `mergeAttested`, or a planted one): from every stepping, the task at
`ti` whose own pull request merged to main passes the gate wherever each other task is done or stands as on main, as the
gate reads them after the finish. -/
def StandsMergedAtGate (gate : Stepping → Nat → Bool × Stepping) : Prop :=
  ∀ (st : Stepping) (ti : Nat),
    onMainByOwnPullRequest ((finishAttested st).s.tasks.getD ti default) = true →
    (∀ u ∈ (finishAttested st).s.tasks, u.id ≠ ((finishAttested st).s.tasks.getD ti default).id →
      inputDone u = true) →
    (gate st ti).1 = true

/-- The copy's gate lets a task whose own pull request merged to main through. -/
theorem mergeAttested_stands : StandsMergedAtGate mergeAttested := fun st ti hm ho =>
  (gate_iff st ti).2 (by unfold GateOpensAt GateOpen; exact ⟨ho, Or.inl hm⟩)

/-- Every other case of the gate is as it was: for a task whose own pull request did not merge to main (it is open,
closed, or merged into another issue's branch), the gate opens exactly where each other task is done or stands as on
main and the task's attestation is complete; and wherever the gate is read, its stepping is the rounds, then the task's
ancestry read, whatever the task's pull request. -/
theorem gate_frame (st : Stepping) (ti : Nat)
    (hm : onMainByOwnPullRequest ((finishAttested st).s.tasks.getD ti default) = false) :
    ((mergeAttested st ti).1 = true ↔
      (∀ u ∈ (finishAttested st).s.tasks, u.id ≠ ((finishAttested st).s.tasks.getD ti default).id →
        inputDone u = true) ∧
      AttestationComplete (finishAttested st).s ((finishAttested st).s.tasks.getD ti default)) ∧
    (mergeAttested st ti).2 =
      (let F := finishAttested st; queueAttestationRead F F.s (F.s.tasks.getD ti default)) := by
  refine ⟨?_, mergeAttested_reads st ti⟩
  rw [gate_iff]
  unfold GateOpensAt GateOpen
  rw [hm]
  simp only [Bool.false_eq_true, false_or]

/-! ## The task at the gate leaves it -/

/-- The finish keeps each task's id and pull request: it leaves a task as it was or makes it done. -/
theorem finishAttested_pull (st : Stepping) (j : Nat) :
    ((finishAttested st).s.tasks.getD j default).id = (st.s.tasks.getD j default).id ∧
    onMainByOwnPullRequest ((finishAttested st).s.tasks.getD j default) =
      onMainByOwnPullRequest (st.s.tasks.getD j default) := by
  rcases (finishAttested_tasks st).2.2 j with h | h <;> rw [h] <;> exact ⟨rfl, rfl⟩

/-- A task done or standing as on main before the finish is so after it: the finish makes tasks done and changes no
other task. -/
theorem finishAttested_others (st : Stepping) (id : String)
    (ho : ∀ u ∈ st.s.tasks, u.id ≠ id → inputDone u = true) :
    ∀ u ∈ (finishAttested st).s.tasks, u.id ≠ id → inputDone u = true := by
  intro u hu hne
  obtain ⟨i, hi, rfl⟩ := List.getElem_of_mem hu
  have hl := (finishAttested_tasks st).1
  have hi' : i < st.s.tasks.length := by omega
  have hget : (finishAttested st).s.tasks[i] = (finishAttested st).s.tasks.getD i default := by
    simp [List.getD_eq_getElem?_getD, hi]
  rw [hget] at hne ⊢
  rcases (finishAttested_tasks st).2.2 i with h | h
  · rw [h] at hne ⊢
    exact ho _ (getD_mem hi') hne
  · rw [h]
    simp [inputDone, isDone]

/-- From every stepping whose task ids are distinct, on a plan that attests: a task that waits for attestation, as at
the merge's gate (its line merges, its place is its last step, a place of its line after it; elsewhere the pass holds
nothing), whose own pull request merged to main, and each other task of which is done or stands as on main, is not held.
Its pass is let through, its wait is left, and the move on is the entry of its next place, its merge (`MovesFrom`:
`Entry` at its place plus one, which takes the merge already made, `takeMerge`, and moves the issue to verifying where
the issue's pull request merged to main and no link holds its close, doc.go "To enter a place"). The task does not wait
at the gate again. -/
theorem merged_never_waits (x : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hj : j < x.s.tasks.length) (hN : (x.s.tasks.map (·.id)).Nodup) (ha : x.s.attests = true)
    (hw : (x.s.tasks.getD j default).wait = WaitAttestation)
    (hs : (x.s.tasks.getD j default).state ≠ TaskPassed)
    (hm : onMainByOwnPullRequest (x.s.tasks.getD j default) = true)
    (ho : ∀ u ∈ x.s.tasks, u.id ≠ (x.s.tasks.getD j default).id → inputDone u = true) :
    (passAttested x j).1 = false ∧
      (passAttested x j).2.s.tasks.getD j default = { x.s.tasks.getD j default with wait := "" } ∧
      MovesFrom x.s (passAttested x j).2 j c n w (moveOn x j c n w).s (moveOn x j c n w).effects := by
  obtain ⟨h1, h2⟩ := passAttested_waiting x j hj ha hw hs
  obtain ⟨hid, hpull⟩ := finishAttested_pull x j
  have hg : GateOpensAt x j := by
    unfold GateOpensAt GateOpen
    refine ⟨?_, Or.inl (hpull.trans hm)⟩
    rw [hid]
    exact finishAttested_others x _ ho
  have hf : (passAttested x j).1 = false := by
    cases h : (passAttested x j).1
    · rfl
    · exact absurd hg (h1.mp h).2
  exact ⟨hf, h2 hf, moveOn_moves x j c n w (passAttested_attests x j) hj hN hf⟩

/-! ## The revoke never returns a task that stands as on main -/

/-- A task that stands as on main is not revocable. -/
theorem revocable_false_of_standsOnMain {X : Task} (h : standsOnMain X = true) : revocable X = false := by
  unfold standsOnMain at h
  unfold revocable
  simp only [Bool.and_eq_true] at h
  simp [h.2]

/-- One input's step of the revoke (`returnStep`, the body of `returnInputs`) keeps the rows' contract and the tasks'
ids, and leaves a task that is not revocable as it was. -/
theorem returnStep_keeps (base : FailedInput) (carried : Handoff) (b : Stepping) (a : String) (hc : Contract b.s)
    (ha : a ∈ b.s.tasks.map (·.id)) (j : Nat) (hs : revocable (b.s.tasks.getD j default) = false) :
    Contract (returnStep base carried b a).s ∧
      (returnStep base carried b a).s.tasks.map (·.id) = b.s.tasks.map (·.id) ∧
      (returnStep base carried b a).s.tasks.getD j default = b.s.tasks.getD j default := by
  obtain ⟨hk, hid⟩ := taskIndex_mem ha
  unfold returnStep
  split
  · exact ⟨hc, rfl, rfl⟩
  · rename_i hg
    generalize hX : b.s.tasks.getD (taskIndex b.s.tasks a).1 default = X at hg hid ⊢
    simp only [Bool.or_eq_true, Bool.not_eq_true', beq_iff_eq, not_or] at hg
    obtain ⟨hrev, h0⟩ := hg
    have hXmem : X ∈ b.s.tasks := hX ▸ getD_mem hk
    have hstep := (lastImplementation_spec X (hc.2.2 _ hXmem)).1 h0
    obtain ⟨ha', hrr, hm⟩ := hc.2.1 _ hXmem _ (mem_of_stepAt hstep.2) hstep.2
    obtain ⟨hlen, hothers, hkey, -, -, -⟩ := returnInput_spec b a (lastImplementation X)
      { base with input := a, head := X.passedHead } carried (taskIndex b.s.tasks a).1 rfl hk (hX ▸ hid)
      (hX ▸ ha') (hX ▸ hrr) (hX ▸ hm)
    have hjk : j ≠ (taskIndex b.s.tasks a).1 := by
      intro hjk
      rw [hjk, hX] at hs
      exact hrev hs
    have hc' := contract_congr hc hlen fun i hi => by
      by_cases hik : i = (taskIndex b.s.tasks a).1
      · rw [hik]
        have hk' := hkey
        rw [hX] at hk'
        simp only [key, Prod.mk.injEq] at hk'
        rw [hX]
        exact ⟨hk'.1, hk'.2.2.2⟩
      · rw [hothers i hik]
        exact ⟨rfl, rfl⟩
    exact ⟨hc'.1, hc'.2, hothers j hjk⟩

/-- The revoke never returns a task that stands as on main (the review's B5): from every stepping whose tasks keep the
rows' contract, for every list of the state's task ids (a failure's failed inputs, `failedInputs`, are task ids), the
return of the inputs (`returnInputs`, which `returnAttested` runs) leaves such a task as it was, though it already let
the tasks that need it go on (`inputDone`). It leaves every task that is not revocable so, the task that stands as on
main among them (`revocable_false_of_standsOnMain`). -/
theorem revoke_skips_merged (st : Stepping) (ids : List String) (base : FailedInput) (carried : Handoff)
    (hc : Contract st.s) (hin : ∀ id ∈ ids, id ∈ st.s.tasks.map (·.id)) (j : Nat)
    (hs : standsOnMain (st.s.tasks.getD j default) = true) :
    (returnInputs st ids base carried).s.tasks.getD j default = st.s.tasks.getD j default := by
  have hrev := revocable_false_of_standsOnMain hs
  rw [returnInputs_foldl]
  suffices h : ∀ (l : List String) (b : Stepping), (∀ id ∈ l, id ∈ st.s.tasks.map (·.id)) → Contract b.s →
      b.s.tasks.map (·.id) = st.s.tasks.map (·.id) → b.s.tasks.getD j default = st.s.tasks.getD j default →
      (l.foldl (returnStep base carried) b).s.tasks.getD j default = st.s.tasks.getD j default from
    h ids st hin hc rfl rfl
  intro l
  induction l with
  | nil => intro b _ _ _ hb; exact hb
  | cons a rest ih =>
    intro b hl hcb hids hb
    rw [List.foldl_cons]
    have ha : a ∈ b.s.tasks.map (·.id) := by rw [hids]; exact hl a List.mem_cons_self
    obtain ⟨h1, h2, h3⟩ := returnStep_keeps base carried b a hcb ha j (by rw [hb]; exact hrev)
    exact ih _ (fun id hid => hl id (List.mem_cons_of_mem _ hid)) h1 (h2.trans hids) (h3.trans hb)

/-- info: 'Workflow.MergedGate.mergeAttested_stands' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms mergeAttested_stands
/-- info: 'Workflow.MergedGate.gate_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gate_frame
/-- info: 'Workflow.MergedGate.merged_never_waits' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merged_never_waits
/-- info: 'Workflow.MergedGate.revocable_false_of_standsOnMain' depends on axioms: [propext] -/
#guard_msgs in #print axioms revocable_false_of_standsOnMain
/-- info: 'Workflow.MergedGate.revoke_skips_merged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms revoke_skips_merged

end MergedGate

end Workflow
