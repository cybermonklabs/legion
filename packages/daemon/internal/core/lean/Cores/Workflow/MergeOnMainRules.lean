import Cores.Workflow.Proofs
import Cores.Workflow.Witnesses.OwnHeadRead

/-!
# MergeOnMainRules: a task with no pull request whose work is on main passes its merge as merged (rule 1 (a))

LEGION's ruling of 2026-12-18 23:46Z (INFRA-6532), on ClassifyB's traced path
(`TestATaskThatMergesWithNoPullRequestBecauseItsWorkIsOnMainDoesNotStandAtItsMerge`, origin/infra-6532/classify-no-pr-merge
d666b826): a sink task that implements nothing needs a task whose pull request a person merged to main; its branch then
holds nothing main lacks, so no pull request opens for it (`daemon/outbox_task_branch.go:149, :219` at #10082 0d2156a2),
it passes its test, and the move into its merge owed the merger, whose report no pull request can answer. At the move
into merging, a task whose work is already on main by the on-main fact (`onMain`: its own pull request merged to main,
or its passed head an ancestor of the base) and that has no pull request of its own owes no merger: the move takes its
merge as merged on main, on the merge's take that the copy already has (`takeMerge`, the first way 7a(2) names a merging
task's work reaching main), with no second path. Rule 16a (`MergerNoPullRules`) stays the guard for any other merging
task with no pull request.

`takesMergeAtMove` (`Step.lean`) gains the case: its task argument is the task the move enters, and the case reads that
task's own pull request (`pullState`), not the state's, which is the event's subject's.

- `OnMainNoPull t`: `t` has no pull request of its own, and its work is on main.
- `takes_of_onMain`: such a task's move into a merge takes it.
- `merge_on_main_takes`: the ready entry of such a task's merge makes it verifying at its merge, adds no run (no merger's
  run), and owes nothing it did not owe before (no merger's start).
- `route_on_main`: ClassifyB's path at the merge's gate, read on the copy's step at a `Settle` (the loader gives the
  `Settle` the pull request of the task at its gate, `MergedGate.GatePullLoaded`; here it has none): `b` moves into its
  merge verifying, `take_merge` is emitted, and nothing is owed.
-/

namespace Workflow.MergeOnMainRules

open Workflow

/-- Rule 1 (a)'s case: `t` has no pull request of its own, and its work is on main (`onMain`). -/
def OnMainNoPull (t : Task) : Prop := t.pullState = "" ∧ onMain t = true

instance (t : Task) : Decidable (OnMainNoPull t) := by unfold OnMainNoPull; infer_instance

/-- The move of such a task into a merge takes the merge. -/
theorem takes_of_onMain {s : State} {t : Task} {step : LineStep} (hm : step.phase = Merging) (h : OnMainNoPull t) :
    (step.phase == Merging && takesMergeAtMove s t) = true := by
  obtain ⟨hp, ho⟩ := h
  simp [takesMergeAtMove, hm, hp, ho]

/-- **Rule 1 (a).** The ready entry of a merge of a task with no pull request whose work is on main makes it verifying
at its merge (`takeMerge`), adds no run, so no merger runs, and owes nothing it did not owe before, so no merger's start
is owed: no such task stands at its merge with no pull request. -/
theorem merge_on_main_takes (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (n : Notice) (hm : step.phase = Merging) (h : OnMainNoPull t) :
    (enterReady st t step claim mb c reason n false default).s.tasks =
        putTask st.s.tasks (taskIndex st.s.tasks t.id).1 { t with state := TaskVerifying } ∧
      (enterReady st t step claim mb c reason n false default).s.runs = st.s.runs ∧
      ∀ o ∈ (enterReady st t step claim mb c reason n false default).s.owed, o ∈ st.s.owed := by
  rw [enterReady_take st t step claim mb c reason n (takes_of_onMain hm h), takeMerge_eq]
  simp only [emit_eq, tellEnded_spec]
  refine ⟨trivial, trivial, fun o ho => ?_⟩
  simp only [List.mem_filter] at ho
  exact ho.1

/-! ## ClassifyB's path at the merge's gate -/

def testStep : LineStep :=
  { (default : LineStep) with phase := Testing, role := Tester, claim := "test-b", attests := true }

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "merger" }

/-- `a`: implements, done at `head-a`, its own pull request merged to main by a person. -/
def aMerged : Task :=
  { Witnesses.OwnHeadRead.aTask with pullState := PullRequestMerged, pullHead := "head-a" }

/-- `b`: implements nothing, needs `a` and tests it; it passed at `head-a`, the head of `a` its branch holds, and waits
for attestation at its merge's gate; it has no pull request of its own; its passed head is on main where `onMainFact`. -/
def bAtGate (onMainFact : Bool) : Task :=
  { (default : Task) with
    id := "b", line := [testStep, mergeStep], «at» := 1, state := TaskRunning, wait := WaitAttestation, needs := ["a"],
    passedHead := "head-a", joinedHead := "head-a",
    joinedInputs := [{ key := "a", head := "head-a" }, { key := "head:b", head := "head-a" }],
    passedHeadOnMain := onMainFact }

/-- `b`'s tester's pass of `a` at `head-a`. -/
def bPassA : Attestation :=
  { (default : Attestation) with
    task := "a", attester := "b", position := 1, entry := 1, sourceHead := "head-a", readHead := "head-a",
    verdict := VerdictPass, report := "rec-b" }

/-- The issue at `b`'s gate; the `Settle` loads `b`'s pull request, which is none. -/
def gate (onMainFact : Bool) : State :=
  { (default : State) with
    attests := true, issue := "L-208", generation := 1, owner := "arch",
    tasks := [aMerged, bAtGate onMainFact], evidence := [bPassA],
    rows := [{ (default : Row) with
      task := "b", place := 1, role := Tester, completed := 1, commit := "head-a", verdict := VerdictPass }],
    runs := [{ (default : Run) with task := "b", place := 1, role := Tester, claim := "test-b", entry := 1, given := true }] }

def gateOut : State × List Effect := step (gate true) (NewSettle 100)

/-- **The path under the copy**: the `Settle` lets `b` through its gate into its merge, verifying, with `take_merge`; no
start is owed and no run of the merger is added. -/
theorem route_on_main :
    OnMainNoPull (bAtGate true) ∧ (gateOut.1.tasks.getD 1 default).«at» = 2 ∧
      (gateOut.1.tasks.getD 1 default).state = TaskVerifying ∧
      gateOut.2.any (fun f => f.kind == EffectTakeMerge) = true ∧
      gateOut.2.any (fun f => f.kind == EffectOweTask) = false ∧ gateOut.1.owed = [] ∧
      gateOut.1.runs.any (fun r => r.role == Merger) = false := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- info: 'Workflow.MergeOnMainRules.takes_of_onMain' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms takes_of_onMain
/-- info: 'Workflow.MergeOnMainRules.merge_on_main_takes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merge_on_main_takes
/-- info: 'Workflow.MergeOnMainRules.route_on_main' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_on_main

end Workflow.MergeOnMainRules
