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
   work is on main" is one of three cases (LEGION's decision of 2026-12-20 18:50Z, `WorkOnMain`): its own pull request
   merged, the copy's one predicate `onMain` (the task's own pull request merged to main, or its last passed head on
   main, LEGION's decision of 2026-12-18 00:51Z); no pull request of its own and each pull request the issue links
   merged; or no pull request of its own and none linked. A linked pull request closed unmerged meets none. The merge's
   take decides from the moving task's own pull request (LEGION's decision of 2026-12-18 01:51Z); before it, the copy
   read the event's, and both traces of that defect are planted faults (`Faults/MergeTakenOffMain.lean`). The statement
   reads the loader's contract on tasks that merge (`MergeContract`) and on the links (`LinkContract`), and no conjunct
   on how many merge;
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

/-- R12's "its work is on main" for a task `T` that merges, read at the step's input `s`, the state the step reads:
its own pull request merged (`onMain`); or it has no pull request of its own, no pull request the issue links ended
without merging as the issue's (`linkedClosed` false), and each pull request the issue links merged to main
(`mergedToMain`: a merge into another issue's branch is no merge of the issue, LEGION 2026-12-20 19:24Z); or it has no
pull request of its own, none linked ended so, and the issue links none. The loader leaves a link merged into another
issue's branch out of `linked` and sets `linkedClosed`, so `linkedClosed` false is what keeps (iii) from an issue whose
one link merged elsewhere. A linked pull request closed unmerged, or merged into another issue's branch, meets none of
the three. -/
def WorkOnMain (s : State) (T : Task) : Prop :=
  onMain T = true ∨
    (∀ U ∈ s.tasks, U.id = T.id → U.pullState = "") ∧ s.linkedClosed = false ∧ s.linked ≠ [] ∧
      (∀ p ∈ s.linked, mergedToMain p = true) ∨
    (∀ U ∈ s.tasks, U.id = T.id → U.pullState = "") ∧ s.linkedClosed = false ∧ s.linked = []

instance (s : State) (T : Task) : Decidable (WorkOnMain s T) := by unfold WorkOnMain; infer_instance

/-- 7a(2) at one step: each task of the output that merges and is verifying or done, and that the input `s` does
not hold verifying or done, has its work on main. -/
def MergingDoneOnMainAt (s : State) (out : State × List Effect) : Prop :=
  ∀ T ∈ out.1.tasks, merges T = true → isDone T = true → (∀ U ∈ s.tasks, U.id = T.id → isDone U = false) →
    WorkOnMain s T

/-- The loader's contract on the pull requests the issue links, which 7a(2) reads (doc.go: `Linked`, `CloseHeld`,
`LinkedClosed`): each is read open, merged or closed (`read`); one open holds the issue's close (`openHolds`, the
engine's setHolds); and `LinkedClosed` is set where one ended without merging as the issue's: closed without merging,
or merged into another issue's branch (`closed`; the loader leaves such a merge out of `linked` and sets
`LinkedClosed`). The loader keeps it: `TestPremiseTheLoaderReadsEachLinkByTheLinkContract`
(`corerun/workflowcore/premise_link_contract_test.go`). -/
structure LinkContract (s : State) : Prop where
  read : ∀ p ∈ s.linked, p.state = PullRequestOpen ∨ p.state = PullRequestMerged ∨ p.state = PullRequestClosed
  openHolds : ∀ p ∈ s.linked, p.state = PullRequestOpen → s.closeHeld = true
  closed : ∀ p ∈ s.linked, p.state = PullRequestClosed ∨ p.state = PullRequestMerged ∧ p.mergedIntoIssueBase = true →
    s.linkedClosed = true

instance (s : State) : Decidable (LinkContract s) :=
  decidable_of_iff ((∀ p ∈ s.linked, p.state = PullRequestOpen ∨ p.state = PullRequestMerged ∨
      p.state = PullRequestClosed) ∧ (∀ p ∈ s.linked, p.state = PullRequestOpen → s.closeHeld = true) ∧
      (∀ p ∈ s.linked, p.state = PullRequestClosed ∨ p.state = PullRequestMerged ∧ p.mergedIntoIssueBase = true →
        s.linkedClosed = true))
    ⟨fun ⟨a, b, c⟩ => ⟨a, b, c⟩, fun h => ⟨h.1, h.2, h.3⟩⟩

/-- Where no link holds the close and none ended without merging as the issue's, each pull request the issue links
merged to main. -/
theorem LinkContract.merged {s : State} (h : LinkContract s) (hc : s.closeHeld = false) (hl : s.linkedClosed = false) :
    ∀ p ∈ s.linked, mergedToMain p = true := by
  intro p hp
  rcases h.read p hp with ho | hm | hx
  · rw [h.openHolds p hp ho] at hc; exact absurd hc (by decide)
  · cases hb : p.mergedIntoIssueBase
    · simp [mergedToMain, hm, hb]
    · rw [h.closed p hp (Or.inr ⟨hm, hb⟩)] at hl; exact absurd hl (by decide)
  · rw [h.closed p hp (Or.inl hx)] at hl; exact absurd hl (by decide)

/-- The loader's contract on the tasks that merge, which 7a(2) reads, each part the plan's or the record's:

- `last`: a merge is the last step of its line (`plan.Line`, `plan/plan.go:657-666`: the retro and the merge end the
  line of the task that merges, or the merge alone beside the retro, `corerun/workflowcore/line.go:38-42`);
- `unattesting`: no merge attests (the merge is no step of the plan; `line.lineSteps` takes `attests` from the plan's
  steps alone);
- `notPassed`: a task that merges is not passed (the copy makes a task that merges done past its line, `doneState`, and
  never passed; the loader gives the record's states, which only the core writes);
- `noWaitAtMerge`: no task waits for attestation at its merge (the core sets that wait only at a step place:
  `passAttested`'s gate at the last step place, `returnAttested` at an attesting step).

The loader keeps all four: `TestTheLoaderKeepsTheMergeContract` (`corerun/workflowcore/merge_contract_test.go`) loads
each from the store, on rows as main's engine writes them; and it refuses a stored task that breaks `notPassed` or
`noWaitAtMerge`, naming the task (`mergeContract`, `corerun/workflowcore/load.go`;
`TestTheLoaderRefusesAStateThatBreaksTheMergeContract`). -/
structure MergeContract (s : State) : Prop where
  last : ∀ t ∈ s.tasks, ∀ k < t.line.length, (t.line.getD k default).phase = Merging → k + 1 = t.line.length
  unattesting : ∀ t ∈ s.tasks, ∀ step ∈ t.line, step.attests = true → step.phase ≠ Merging
  notPassed : ∀ t ∈ s.tasks, merges t = true → t.state ≠ TaskPassed
  noWaitAtMerge : ∀ t ∈ s.tasks, (stepAt t t.«at»).1.phase = Merging → t.wait ≠ WaitAttestation

instance (s : State) : Decidable (MergeContract s) :=
  decidable_of_iff ((∀ t ∈ s.tasks, ∀ k < t.line.length, (t.line.getD k default).phase = Merging →
      k + 1 = t.line.length) ∧ (∀ t ∈ s.tasks, ∀ step ∈ t.line, step.attests = true → step.phase ≠ Merging) ∧
      (∀ t ∈ s.tasks, merges t = true → t.state ≠ TaskPassed) ∧
      (∀ t ∈ s.tasks, (stepAt t t.«at»).1.phase = Merging → t.wait ≠ WaitAttestation))
    ⟨fun ⟨a, b, c, d⟩ => ⟨a, b, c, d⟩, fun h => ⟨h.1, h.2, h.3, h.4⟩⟩

/-- 7a(2): over every event, from every state whose tasks meet the rows' contract and the loader's contracts on tasks
that merge and on the links, a task that merges is made verifying or done only once its work is on main. -/
def MergingDoneOnMain (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), Rows.Contract s → MergeContract s → LinkContract s →
    MergingDoneOnMainAt s (stepFn s e)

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
merge, at each step whose input meets the loader's contract on the links: the loader reads `Linked`, `CloseHeld` and
`LinkedClosed` afresh at every event (doc.go), and no step writes them but a decision on a link. -/
def RunMergingDoneOnMain (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (es : List Event), Rows.Contract s → MergeContract s → ∀ k < es.length,
    LinkContract (runOf stepFn s (es.take k)) →
    MergingDoneOnMainAt (runOf stepFn s (es.take k)) (stepFn (runOf stepFn s (es.take k)) (es.getD k default))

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
