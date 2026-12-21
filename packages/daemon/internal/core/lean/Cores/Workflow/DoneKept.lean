import Cores.Workflow.DoneOnlyStep
import Cores.Workflow.Step

/-!
# Guarantees 7a and 8a: a task is done only as R7 says, and every task of the plan stays

INFRA-3570's plan v90 lists the guarantees the Lean model proves; LEGION agreed these two statements at 2026-12-18
01:12Z. R7 (spec v107): "A task is done when four things hold at the head of the task. Its last step passed there …
Each step that attests it gave it a current pass … Where its work merges to main (R12), it is done when that merge is
on main." Spec line 590: "No removed-task filter may silently make either property true", so each statement reads
every task of the state, with no filter.

**7a.** Over every step (and every step of every run), a task the step makes done is made done only

1. on a plan that attests, where it does not merge: through the settle of the attestations, with a pass from every
   attester that reads it, at the task's passed head and read at a head of the attester's, as the gate reads it. This
   is `DoneOnlyThroughAttestation` (`DoneOnlyStep.lean`), proved there of the copy's `step`
   (`done_only_through_attestation`), and cited here; `Faults/DoneOnStalePass.lean` plants a settle that makes a task
   done on a pass at another head, which the statement without the head admits, and is refuted;
2. where it merges: once its work is on main (`MergingDoneOnMain`). Done here is `isDone`, verifying or done: the
   merge's take makes a task verifying (`takeMerge`), the merge's finish makes a task with nothing left to merge
   verifying (`finishMerge`), the move past a merging task's line makes it done (`moveOn`, through `doneState`). "Its
   work is on main" is one of three cases (LEGION's decision of 2026-12-20 18:50Z, `WorkOnMain`): (i) its own pull
   request merged, the copy's one predicate `onMain` (the task's own pull request merged to main, or its last passed
   head on main, LEGION's decision of 2026-12-18 00:51Z); (ii) no pull request of its own, and the issue's link set
   holds a link and each one merged onto the base (`AllLinksMerged`); (iii) no pull request of its own and no link at
   all (`NothingLinked`). (ii) and (iii) read the loader's summary of the set as the merge's finish reads it: no link
   holds the close (`closeHeld`), none ended without merging as the issue's (`linkedClosed`), and `linkedMerged`
   splits the two; each needs the task's branch read clear at the last head heard (`branchClear`), as the finish does.
   A link open, unread, closed unmerged or merged into another issue's branch meets none of the three. The merge's
   take decides from the moving task's own pull request (LEGION's decision of 2026-12-18 01:51Z); before it, the copy
   read the event's, and both traces of that defect are planted faults (`Faults/MergeTakenOffMain.lean`). A finish
   judged by the earlier case split, which read only the open links (`linked`), no hold and no branch read, is planted
   in `Faults/MergeFinishOldSplit.lean`, with `Faults/MergeFinishRead.lean`'s finish on a branch with no clear read.
   The statement reads the loader's contract on tasks that merge (`MergeContract`) and on the link set
   (`LinkContract`), and no conjunct on how many merge;
3. on a plan that does not attest: past its last step (`UnattestedDonePastLast`, `PastLast`: the move past the line,
   `moveOn`'s first branch, `Step.lean:290`).

A task is matched across the step by its id, as `DoneOnlyThroughAttestation` matches it; 8a's half below keeps every
id and its place in the list.

**8a.** No step removes a task, or changes a task's id or line: the ids and lines of the task list after the step are
those before, in order (`StepKeepsTasks`; over a run, `RunKeepsTasks`). And each task that is not done has a next
move: guarantee 1, which ProgressProof proves on `infra-6532/progress`. `PlanCarriedOut G1` is 8a whole, the
kept-tasks half with guarantee 1's statement `G1`, which the coordinator names once guarantee 1 is pushed.

The proofs of 7a(3) are `DoneKeptWalk.lean` and `DoneKeptStep.lean`, and of 7a(2) `MergeDoneWalk.lean` and
`MergeDoneStep.lean`.
-/

namespace Workflow.DoneKept

open Workflow

/-- `t` stands past its last step: the move past its line reads it so (`moveOn`, `Step.lean:290`). -/
def PastLast (t : Task) : Prop := t.«at» + 1 > Int64.ofNat t.line.length

instance (t : Task) : Decidable (PastLast t) := by unfold PastLast; infer_instance

/-! ## 7a -/

/-- One link of the issue's set, as the loader's reads of the set find it (`setHolds`, `workflow/links.go`;
`LinkedClosed` and `LinkedMerged`, `workflow/core_doors.go`): its pull request open as the issue's (`opened`); no read
of it (`unread`: no row of its pull request yet, or the link refused as unserved or unreadable,
`LinkRefusal.HoldsClose`); closed without merging (`closed`); merged into another issue's branch (`mergedOffBase`); or
merged onto the base as the issue's (`mergedOnBase`, `record.IssueMerged`). The set holds the links the loader counts:
no link refused out of the set (a fork's, or one of another issue, `LinkRefusal.OutOfSet`), none whose read found its
pull request outside the issue's run (`ClearedRead`), none whose pull request's row is another issue's, and not the
pull request of the task the event names (the loader's `own`, which `LinkedClosed` and `LinkedMerged` leave out). -/
inductive LinkRead where
  | opened
  | unread
  | closed
  | mergedOffBase
  | mergedOnBase
  deriving DecidableEq, Repr

/-- The loader's contract on the issue's link set `set`, which 7a(2) reads (doc.go: `CloseHeld`, `LinkedClosed`,
`LinkedMerged`): a set with no link sets neither `linkedClosed` nor `linkedMerged` (`empty`); a link open or unread
holds the issue's close (`held`, the engine's `setHolds`); one closed without merging or merged into another issue's
branch sets `linkedClosed` (`closed`); one merged onto the base sets `linkedMerged` (`merged`). `closeHeld` can hold
with no link: this process's boot has not yet taken the links of the running issues (`awaitsBoot`, read by
`Engine.CloseHeld`). The loader keeps it: `TestPremiseTheLoaderReadsEachLinkByTheLinkContract`
(`corerun/workflowcore/premise_link_contract_test.go`), the set with no link among its cases. -/
structure LinkContract (s : State) (set : List LinkRead) : Prop where
  empty : set = [] → s.linkedClosed = false ∧ s.linkedMerged = false
  held : ∀ l ∈ set, l = .opened ∨ l = .unread → s.closeHeld = true
  closed : ∀ l ∈ set, l = .closed ∨ l = .mergedOffBase → s.linkedClosed = true
  merged : ∀ l ∈ set, l = .mergedOnBase → s.linkedMerged = true

instance (s : State) (set : List LinkRead) : Decidable (LinkContract s set) :=
  decidable_of_iff ((set = [] → s.linkedClosed = false ∧ s.linkedMerged = false) ∧
      (∀ l ∈ set, l = .opened ∨ l = .unread → s.closeHeld = true) ∧
      (∀ l ∈ set, l = .closed ∨ l = .mergedOffBase → s.linkedClosed = true) ∧
      (∀ l ∈ set, l = .mergedOnBase → s.linkedMerged = true))
    ⟨fun ⟨a, b, c, d⟩ => ⟨a, b, c, d⟩, fun h => ⟨h.1, h.2, h.3, h.4⟩⟩

/-- Where no link holds the close and none ended without merging as the issue's, each link of the set merged onto the
base. -/
theorem LinkContract.onBase {s : State} {set : List LinkRead} (h : LinkContract s set) (hc : s.closeHeld = false)
    (hl : s.linkedClosed = false) : ∀ l ∈ set, l = .mergedOnBase := by
  intro l hm
  cases l with
  | opened => rw [h.held _ hm (Or.inl rfl)] at hc; exact absurd hc (by decide)
  | unread => rw [h.held _ hm (Or.inr rfl)] at hc; exact absurd hc (by decide)
  | closed => rw [h.closed _ hm (Or.inl rfl)] at hl; exact absurd hl (by decide)
  | mergedOffBase => rw [h.closed _ hm (Or.inr rfl)] at hl; exact absurd hl (by decide)
  | mergedOnBase => rfl

/-- Where no link holds the close, none ended without merging as the issue's and none merged onto the base, the set
holds no link. -/
theorem LinkContract.noLink {s : State} {set : List LinkRead} (h : LinkContract s set) (hc : s.closeHeld = false)
    (hl : s.linkedClosed = false) (hm : s.linkedMerged = false) : set = [] := by
  cases set with
  | nil => rfl
  | cons l ls =>
    rw [h.merged l List.mem_cons_self (h.onBase hc hl l List.mem_cons_self)] at hm
    exact absurd hm (by decide)

/-- Where a link merged onto the base, the set holds a link. -/
theorem LinkContract.someLink {s : State} {set : List LinkRead} (h : LinkContract s set)
    (hm : s.linkedMerged = true) : set ≠ [] := by
  intro he
  rw [(h.empty he).2] at hm
  exact absurd hm (by decide)

/-- `T` has nothing of its own left to merge, as the step's input `s` holds it: no pull request of its own (`pullState`
empty), and the last read of its branch found nothing its base lacks at the last head the daemon heard
(`branchClear`). The merge's finish needs both (`mergesWithNoPull`, `settleMergeFinish`). -/
def NoOwnWorkLeft (s : State) (T : Task) : Prop :=
  ∀ U ∈ s.tasks, U.id = T.id → U.pullState = "" ∧ U.branchClear = true

instance (s : State) (T : Task) : Decidable (NoOwnWorkLeft s T) := by unfold NoOwnWorkLeft; infer_instance

/-- Case (ii) of "its work is on main": `T` has nothing of its own left to merge; no link holds the close, none ended
without merging as the issue's, and one merged onto the base (the loader's summary, as the merge's finish reads it);
and the set holds a link, each merged onto the base. -/
def AllLinksMerged (s : State) (set : List LinkRead) (T : Task) : Prop :=
  NoOwnWorkLeft s T ∧ s.closeHeld = false ∧ s.linkedClosed = false ∧ s.linkedMerged = true ∧ set ≠ [] ∧
    ∀ l ∈ set, l = .mergedOnBase

instance (s : State) (set : List LinkRead) (T : Task) : Decidable (AllLinksMerged s set T) := by
  unfold AllLinksMerged; infer_instance

/-- Case (iii): `T` has nothing of its own left to merge; no link holds the close, none ended without merging as the
issue's, and none merged onto the base (the loader's summary); and the set holds no link at all. -/
def NothingLinked (s : State) (set : List LinkRead) (T : Task) : Prop :=
  NoOwnWorkLeft s T ∧ s.closeHeld = false ∧ s.linkedClosed = false ∧ s.linkedMerged = false ∧ set = []

instance (s : State) (set : List LinkRead) (T : Task) : Decidable (NothingLinked s set T) := by
  unfold NothingLinked; infer_instance

/-- R12's "its work is on main" for a task `T` that merges, read at the step's input `s`, the state the step reads, and
the issue's link set `set` the loader read for it: (i) its own pull request merged (`onMain`); (ii) every link merged
onto the base (`AllLinksMerged`); or (iii) no link at all (`NothingLinked`). A link open, unread, closed without
merging or merged into another issue's branch meets none of the three. -/
def WorkOnMain (s : State) (set : List LinkRead) (T : Task) : Prop :=
  onMain T = true ∨ AllLinksMerged s set T ∨ NothingLinked s set T

instance (s : State) (set : List LinkRead) (T : Task) : Decidable (WorkOnMain s set T) := by
  unfold WorkOnMain; infer_instance

/-- 7a(2) at one step: each task of the output that merges and is verifying or done, and that the input `s` does
not hold verifying or done, has its work on main, the issue's link set being `set`. -/
def MergingDoneOnMainAt (s : State) (set : List LinkRead) (out : State × List Effect) : Prop :=
  ∀ T ∈ out.1.tasks, merges T = true → isDone T = true → (∀ U ∈ s.tasks, U.id = T.id → isDone U = false) →
    WorkOnMain s set T

/-- The loader's contract on the tasks that merge, which 7a(2) reads, each part the plan's or the record's:

- `last`: a merge is the last step of its line (`plan.Line`, `plan/plan.go:657-666`: the retro and the merge end the
  line of the task that merges, or the merge alone beside the retro, `corerun/workflowcore/line.go:38-42`);
- `unattesting`: no merge attests (the merge is no step of the plan; `line.lineSteps` takes `attests` from the plan's
  steps alone);
- `notPassed`: a task that merges is not passed (the copy makes a task that merges done past its line, `doneState`, and
  never passed; the loader gives the record's states, which only the core writes);
- `noWaitAtMerge`: no task waits for attestation, or for a verifying, at its merge (the core sets the attestation wait
  only at a step place: `passAttested`'s gate at the last step place, `returnAttested` at an attesting step; and it
  holds for a verifying only a passed task, which does not merge, or one that waits for its attestation, `waitVerifying`,
  whose release gives that wait back, `releaseVerifying`).

The loader keeps all four: `TestTheLoaderKeepsTheMergeContract` (`corerun/workflowcore/merge_contract_test.go`) loads
each from the store, on rows as main's engine writes them; and it refuses a stored task that breaks `notPassed` or
`noWaitAtMerge`, naming the task (`mergeContract`, `corerun/workflowcore/load.go`;
`TestTheLoaderRefusesAStateThatBreaksTheMergeContract`). -/
structure MergeContract (s : State) : Prop where
  last : ∀ t ∈ s.tasks, ∀ k < t.line.length, (t.line.getD k default).phase = Merging → k + 1 = t.line.length
  unattesting : ∀ t ∈ s.tasks, ∀ step ∈ t.line, step.attests = true → step.phase ≠ Merging
  notPassed : ∀ t ∈ s.tasks, merges t = true → t.state ≠ TaskPassed
  noWaitAtMerge : ∀ t ∈ s.tasks, (stepAt t t.«at»).1.phase = Merging →
    t.wait ≠ WaitAttestation ∧ t.wait ≠ WaitVerifying

instance (s : State) : Decidable (MergeContract s) :=
  decidable_of_iff ((∀ t ∈ s.tasks, ∀ k < t.line.length, (t.line.getD k default).phase = Merging →
      k + 1 = t.line.length) ∧ (∀ t ∈ s.tasks, ∀ step ∈ t.line, step.attests = true → step.phase ≠ Merging) ∧
      (∀ t ∈ s.tasks, merges t = true → t.state ≠ TaskPassed) ∧
      (∀ t ∈ s.tasks, (stepAt t t.«at»).1.phase = Merging →
        t.wait ≠ WaitAttestation ∧ t.wait ≠ WaitVerifying))
    ⟨fun ⟨a, b, c, d⟩ => ⟨a, b, c, d⟩, fun h => ⟨h.1, h.2, h.3, h.4⟩⟩

/-- 7a(2): over every event, from every state whose tasks meet the rows' contract and the loader's contract on tasks
that merge, and every link set the state meets the loader's contract on, a task that merges is made verifying or done
only once its work is on main. -/
def MergingDoneOnMain (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event) (set : List LinkRead), Rows.Contract s → MergeContract s → LinkContract s set →
    MergingDoneOnMainAt s set (stepFn s e)

/-- 7a(3) at one step: on a plan that does not attest, each task the output holds done that the input `s` does not
holds done stands past its last step. -/
def PastLastAt (s : State) (out : State × List Effect) : Prop :=
  s.attests = false → ∀ T ∈ out.1.tasks, T.state = TaskDone → (∀ U ∈ s.tasks, U.id = T.id → U.state ≠ TaskDone) →
    PastLast T

/-- 7a(3): over every event, from every state with distinct task ids, on a plan that does not attest, a task is made
done only past its last step. -/
def UnattestedDonePastLast (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), (s.tasks.map (·.id)).Nodup → PastLastAt s (stepFn s e)

/-- 7a(1) at one step: `DoneOnlyThroughAttestation`'s statement at the input `s` and the output `out`, every attester's
pass at the task's passed head in `out` (`DoneOnly.AttestedByAll`). -/
def AttestedAt (s : State) (out : State × List Effect) : Prop :=
  s.attests = true → ∀ T ∈ out.1.tasks, T.state = TaskDone → merges T = false →
    (∀ U ∈ s.tasks, U.id = T.id → U.state ≠ TaskDone) → DoneOnly.AttestedByAll out.1 T.id

/-- 7a, all three parts, over every event. -/
def DoneOnlyAsR7 (stepFn : State → Event → State × List Effect) : Prop :=
  DoneOnlyThroughAttestation stepFn ∧ MergingDoneOnMain stepFn ∧ UnattestedDonePastLast stepFn

/-- The state a run of events leaves under `stepFn`. -/
def runOf (stepFn : State → Event → State × List Effect) : State → List Event → State
  | s, [] => s
  | s, e :: es => runOf stepFn (stepFn s e).1 es

/-- 7a(1) and 7a(3) over every run from a state with distinct task ids: each step of the run, from the state the run
reached before it. -/
def RunDoneAsR7 (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (es : List Event), (s.tasks.map (·.id)).Nodup → ∀ k < es.length,
    AttestedAt (runOf stepFn s (es.take k)) (stepFn (runOf stepFn s (es.take k)) (es.getD k default)) ∧
      PastLastAt (runOf stepFn s (es.take k)) (stepFn (runOf stepFn s (es.take k)) (es.getD k default))

/-- 7a(2) over every run from a state whose tasks meet the rows' contract and the loader's contract on tasks that
merge, at each step, for every link set its input meets the loader's contract on: the loader reads the issue's link
set and its summary (`CloseHeld`, `LinkedClosed`, `LinkedMerged`) afresh at every event (doc.go), and no step writes
the summary. -/
def RunMergingDoneOnMain (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (es : List Event), Rows.Contract s → MergeContract s → ∀ k < es.length, ∀ set : List LinkRead,
    LinkContract (runOf stepFn s (es.take k)) set →
    MergingDoneOnMainAt (runOf stepFn s (es.take k)) set
      (stepFn (runOf stepFn s (es.take k)) (es.getD k default))

/-! ## 8a -/

/-- The id and the line of each task of `s`, in the order of its task list. -/
def idsLines (s : State) : List (String × List LineStep) := s.tasks.map fun t => (t.id, t.line)

/-- 8a's kept-tasks half: over every event, from every state with distinct task ids, the step removes no task and
changes no task's id or line. -/
def StepKeepsTasks (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), (s.tasks.map (·.id)).Nodup → idsLines (stepFn s e).1 = idsLines s

/-- 8a's kept-tasks half over every run of events. -/
def RunKeepsTasks (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (es : List Event), (s.tasks.map (·.id)).Nodup → idsLines (runOf stepFn s es) = idsLines s

/-- 8a whole: every task of an accepted plan stays (`StepKeepsTasks`, `RunKeepsTasks`), and each task that is not
done keeps a next move: guarantee 1's statement `G1`, which ProgressProof proves on `infra-6532/progress`. The
coordinator names `G1` and its theorem once guarantee 1 is pushed (`plan_carried_out_of`). -/
def PlanCarriedOut (G1 : (State → Event → State × List Effect) → Prop)
    (stepFn : State → Event → State × List Effect) : Prop :=
  StepKeepsTasks stepFn ∧ RunKeepsTasks stepFn ∧ G1 stepFn

/-! ## 8a's kept-tasks half, over the copy

`step_doneOut` (`DoneOnlyStep.lean`) is the frame: every event's output is a stepping that keeps the shape (id, needs
and line) of every task, in order, from every state with distinct task ids. -/

theorem idsLines_of_shapes {a b : List Task} (h : a.map DoneOnly.shape = b.map DoneOnly.shape) :
    a.map (fun t => (t.id, t.line)) = b.map (fun t => (t.id, t.line)) := by
  have := congrArg (List.map fun p : String × List String × List LineStep => (p.1, p.2.2)) h
  simpa [List.map_map, Function.comp_def, DoneOnly.shape] using this

/-- No event of the copy's `step` removes a task or changes a task's id or line. -/
theorem step_keeps_tasks : StepKeepsTasks step := by
  intro s e hN
  obtain ⟨x, hx, hD⟩ := step_doneOut s e hN
  unfold idsLines
  rw [hx]
  exact idsLines_of_shapes hD.2.1

theorem nodup_of_idsLines {s s' : State} (h : idsLines s' = idsLines s) (hN : (s.tasks.map (·.id)).Nodup) :
    (s'.tasks.map (·.id)).Nodup := by
  have e : s'.tasks.map (·.id) = s.tasks.map (·.id) := by
    have := congrArg (List.map Prod.fst) h
    simpa [idsLines, List.map_map, Function.comp_def] using this
  rw [e]; exact hN

/-- A step keeps distinct task ids. -/
theorem step_nodup {s : State} (e : Event) (hN : (s.tasks.map (·.id)).Nodup) : ((step s e).1.tasks.map (·.id)).Nodup :=
  nodup_of_idsLines (step_keeps_tasks s e hN) hN

/-- No run of events of the copy's `step` removes a task or changes a task's id or line. -/
theorem run_keeps_tasks : RunKeepsTasks step := by
  intro s es hN
  induction es generalizing s with
  | nil => rfl
  | cons e es ih =>
    show idsLines (runOf step (step s e).1 es) = idsLines s
    rw [ih (step s e).1 (step_nodup e hN)]
    exact step_keeps_tasks s e hN

/-- Every state a run of the copy's `step` reaches from a state with distinct task ids has distinct task ids. -/
theorem run_nodup {s : State} (es : List Event) (hN : (s.tasks.map (·.id)).Nodup) :
    ((runOf step s es).tasks.map (·.id)).Nodup :=
  nodup_of_idsLines (run_keeps_tasks s es hN) hN

/-- 8a, once guarantee 1's statement `G1` holds of the copy's `step`. -/
theorem plan_carried_out_of {G1 : (State → Event → State × List Effect) → Prop} (h : G1 step) :
    PlanCarriedOut G1 step :=
  ⟨step_keeps_tasks, run_keeps_tasks, h⟩

/-! ## 7a(1), cited -/

theorem attestedAt_of {s : State} {e : Event} (hN : (s.tasks.map (·.id)).Nodup) : AttestedAt s (step s e) :=
  fun ha => done_only_through_attestation s e hN ha

/-- info: 'Workflow.DoneKept.step_keeps_tasks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_keeps_tasks
/-- info: 'Workflow.DoneKept.run_keeps_tasks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_keeps_tasks

end Workflow.DoneKept
