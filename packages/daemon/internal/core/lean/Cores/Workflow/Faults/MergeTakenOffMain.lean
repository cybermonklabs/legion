import Cores.Workflow.MergeDoneStep

/-!
# MergeTakenOffMain: a merge taken from another task's pull request, refuted by 7a(2)

Before LEGION's decision of 2026-12-18 01:51Z the copy's move into a merge read the state's pull request
(`takesMergeAtMove s`), which the loader fills with the pull request of the task the event names
(`corerun/workflowcore/load.go:141-143`, `subjectOf`), and named it in `take_merge`. Kernel-checked on the copy at
f3e2446f, two traces made a task that merges verifying while its own pull request was open. Each plant is
`Workflow.step` except at one input, where it answers as the copy then did: the copy's answer with the moving task made
verifying and the take of the event's pull request added.

- `takesOneMerge` (one task that merges, which no task needs: `plan/validate.go:832`, `:837` hold): `m` needs `x`,
  waits at its merge's gate, its own pull request #32 open; a person merged `x`'s own #31 to main; `x`'s implementer
  completes, the loader gives the state #31, and the settle moves `m` into its merge, made verifying on #31.
- `takesTwoMerges` (the several-merges case): `u` and `a` merge, `a` needs `u`; `u` is verifying, its #21 merged; `u`'s
  merger completes, the loader gives #21, and the settle makes `a` verifying on #21 while `a`'s own #22 is open.

Each input meets the contracts 7a(2) reads (`Rows.Contract`, `DoneKept.MergeContract`, and `DoneKept.LinkContract` of
the issue's link set, empty here: the event's pull request is its own task's). Each `fires` theorem is the control
that the plant makes the task that merges verifying while its work is not on main (`WorkOnMain`: its own pull request
is open, so neither it nor "no pull request of its own" holds); each `copy_` theorem is the control that the copy's own
answer on the same input moves the task into its merge and owes its merger; `control` is the copy meeting 7a(2) over
every event (`merging_done_on_main`). `takes_own_merge` is the case the rule decides the other way: `m`'s own #32
merged, the state holding `x`'s open #31, and the copy takes #32, named in `take_merge`.
-/

namespace Workflow.Faults.MergeTakenOffMain

open Workflow DoneKept

/-- The control: the copy meets 7a(2) over every event. -/
theorem control : MergingDoneOnMain step := merging_done_on_main

/-- The plan holds one task that merges, and no task needs it (what `plan.Supported` takes on the #10082 line:
`plan/validate.go:832`, `manySinks`, and `:837`, `manyMerges`). -/
def OneMergeIn (s : State) : Prop :=
  ∀ u ∈ s.tasks, merges u = true → (∀ v ∈ s.tasks, merges v = true → v.id = u.id) ∧ ∀ v ∈ s.tasks, u.id ∉ v.needs

instance (s : State) : Decidable (OneMergeIn s) := by unfold OneMergeIn; infer_instance

def implStep (claim : String) : LineStep :=
  { (default : LineStep) with
    phase := Implementing, role := Implementer, claim, implements := true, type := TypeImplementation }

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "LEG-7/merger" }

/-! ## One task that merges -/

/-- `x` implements and runs at its implementation step; its own pull request #31 is `pull`. Its head's read stands: it
compared the inputs `x` needs, none (main's `read:x`, cybermonklabs/legion#9982 at 22fa0ba1). -/
def xTask (pull : String) : Task :=
  { (default : Task) with
    id := "x", line := [implStep "LEG-7/impl-x"], «at» := 1, state := TaskRunning,
    passedHead := "x1", joinedHead := "x1", joinedInputs := [{ key := "head:x", head := "x1" }],
    readComparedKnown := true, pullState := pull, pullHead := "x1", pullRepo := "o/r", pullNumber := 31 }

/-- `m`, the one task that merges, needs `x`; its implementation passed at `m1` and it waits at its merge's gate; its
own pull request #32 is `pull`. Its head's read stands: it compared `x` at `x1` (main's `read:m`). -/
def mTask (pull : String) : Task :=
  { (default : Task) with
    id := "m", line := [implStep "LEG-7/impl-m", mergeStep], «at» := 1, state := TaskRunning,
    wait := WaitAttestation, needs := ["x"], passedHead := "m1", joinedHead := "m1",
    joinedInputs := [{ key := "head:m", head := "m1" }, { key := "x", head := "x1" }], joinAttempt := 1,
    readCompared := [{ key := "x", head := "x1" }], readComparedKnown := true,
    pullState := pull, pullHead := "m1", pullRepo := "o/r", pullNumber := 32 }

/-- `x`'s own pull request #31, as the loader reads it for an event of `x`. -/
def xPull (pull : String) : PullRequest :=
  { (default : PullRequest) with state := pull, head := "x1", repo := "o/r", number := 31, task := "x" }

/-- The issue at `x`'s report, its plan attesting, `x`'s own pull request `xp` and `m`'s `mp`. -/
def oneMerge (xp mp : String) : State :=
  { (default : State) with
    issue := "LEG-7", tree := "LEG-1", generation := 3, owner := "LEG-1/architect", attests := true,
    pullRequest := xPull xp, movedAt := 100,
    tasks := [xTask xp, mTask mp],
    runs := [{ (default : Run) with task := "x", place := 1, role := Implementer, claim := "LEG-7/impl-x", entry := 1, given := true },
             { (default : Run) with task := "m", place := 1, role := Implementer, claim := "LEG-7/impl-m", entry := 1, given := true }],
    rows := [{ (default : Row) with
               task := "m", place := 1, role := Implementer, commit := "m1", completed := 90, claim := "LEG-7/impl-m",
               record := "rec-m", version := 1 }] }

/-- `x`'s implementer completes at `x1`. -/
def xDone : Event := NewReport 200
  { (default : Report) with
    key := "impl-x", claim := "LEG-7/impl-x", role := Implementer, task := "x", generation := 3, serving := 3,
    entry := 1, commit := "x1", body := "{}", record := "rec-x", version := 1, session := "s-x" }

/-- The take the copy before the rule emitted: `m`'s merge, named by the event's pull request #31. -/
def takeOf (task : String) (number : Int64) : Effect :=
  { (default : Effect) with
    kind := EffectTakeMerge, step := { (default : StepRecord) with task, place := 2, role := Merger, claim := "LEG-7/merger" },
    merge := { repo := "o/r", number } }

def oneIn : State := oneMerge PullRequestMerged PullRequestOpen

/-- The copy before the rule: `m` verifying, the take of #31 added. -/
def oneOut : State × List Effect :=
  let o := step oneIn xDone
  ({ o.1 with tasks := o.1.tasks.set 1 { o.1.tasks.getD 1 default with state := TaskVerifying } }, o.2 ++ [takeOf "m" 31])

def takesOneMerge (s : State) (e : Event) : State × List Effect :=
  if s = oneIn ∧ e = xDone then oneOut else step s e

theorem one_at : takesOneMerge oneIn xDone = oneOut := by
  simp only [takesOneMerge, and_self, ↓reduceIte]

/-- The plant fires: `m` merges, runs in the input and is verifying in the output, its own pull request #32 open. -/
theorem one_fires :
    Rows.Contract oneIn ∧ MergeContract oneIn ∧ LinkContract oneIn [] ∧ OneMergeIn oneIn ∧
    (oneOut.1.tasks.getD 1 default) ∈ oneOut.1.tasks ∧ (oneOut.1.tasks.getD 1 default).id = "m" ∧
    merges (oneOut.1.tasks.getD 1 default) = true ∧ isDone (oneOut.1.tasks.getD 1 default) = true ∧
    (∀ U ∈ oneIn.tasks, U.id = (oneOut.1.tasks.getD 1 default).id → isDone U = false) ∧
    ¬ WorkOnMain oneIn [] (oneOut.1.tasks.getD 1 default) := by
  refine ⟨by unfold Rows.Contract Rows.ImplementsAtSteps; decide +kernel, ?_⟩
  decide +kernel

/-- The copy's own answer: `m` moves into its merge, its merger owed, no merge taken. -/
theorem copy_owes_one :
    ((step oneIn xDone).1.tasks.getD 1 default).«at» = 2 ∧
    ((step oneIn xDone).1.tasks.getD 1 default).state = TaskRunning ∧
    (step oneIn xDone).2.any (fun f => f.kind == EffectOweTask && f.owe.task == "m" && f.owe.role == Merger) = true ∧
    (step oneIn xDone).2.any (fun f => f.kind == EffectTakeMerge) = false := by
  decide +kernel

theorem one_refuted : ¬ MergingDoneOnMain takesOneMerge := by
  intro h
  obtain ⟨hc, hm, hL, -, hmem, -, hg, hd, hU, hoff⟩ := one_fires
  exact hoff (h oneIn xDone [] hc hm hL _ (by rw [one_at]; exact hmem) hg hd hU)

/-- The case the rule decides the other way: `m`'s own #32 merged, the state holding `x`'s open #31. The copy takes
`m`'s merge, named by #32. -/
theorem takes_own_merge :
    ((step (oneMerge PullRequestOpen PullRequestMerged) xDone).1.tasks.getD 1 default).state = TaskVerifying ∧
    onMainByOwnPullRequest ((step (oneMerge PullRequestOpen PullRequestMerged) xDone).1.tasks.getD 1 default) = true ∧
    (step (oneMerge PullRequestOpen PullRequestMerged) xDone).2.any
      (fun f => f.kind == EffectTakeMerge && f.step.task == "m" && f.merge.number == 32) = true ∧
    (oneMerge PullRequestOpen PullRequestMerged).pullRequest.number = 31 := by
  decide +kernel

/-! ## Two tasks that merge -/

def uTask : Task :=
  { (default : Task) with
    id := "u", line := [implStep "LEG-7/impl-u", mergeStep], «at» := 2, state := TaskVerifying,
    passedHead := "u1", joinedHead := "u1", joinedInputs := [{ key := "head:u", head := "u1" }],
    readComparedKnown := true, pullState := PullRequestMerged, pullHead := "u1", pullRepo := "o/r", pullNumber := 21 }

/-- `a` needs `u`; its head's read stands: it compared `u` at `u1` (main's `read:a`). -/
def aTask : Task :=
  { (default : Task) with
    id := "a", line := [implStep "LEG-7/impl-a", mergeStep], «at» := 1, state := TaskRunning,
    wait := WaitAttestation, needs := ["u"], passedHead := "a1", joinedHead := "a1",
    joinedInputs := [{ key := "head:a", head := "a1" }, { key := "u", head := "u1" }], joinAttempt := 1,
    readCompared := [{ key := "u", head := "u1" }], readComparedKnown := true,
    pullState := PullRequestOpen, pullHead := "a1", pullRepo := "o/r", pullNumber := 22 }

def twoIn : State :=
  { (default : State) with
    issue := "LEG-7", tree := "LEG-1", generation := 3, owner := "LEG-1/architect", attests := true,
    mergerOwed := true, movedAt := 100,
    pullRequest := { (default : PullRequest) with
      state := PullRequestMerged, head := "u1", repo := "o/r", number := 21, task := "u" },
    tasks := [uTask, aTask],
    runs := [{ (default : Run) with task := "u", place := 1, role := Implementer, claim := "LEG-7/impl-u", entry := 1, given := true },
             { (default : Run) with task := "u", place := 2, role := Merger, claim := "LEG-7/merger", entry := 1, given := true },
             { (default : Run) with task := "a", place := 1, role := Implementer, claim := "LEG-7/impl-a", entry := 1, given := true }],
    rows := [{ (default : Row) with
               task := "a", place := 1, role := Implementer, commit := "a1", completed := 90, claim := "LEG-7/impl-a",
               record := "rec-a", version := 1 }] }

def mergerDone : Event := NewReport 200
  { (default : Report) with
    key := "merger-u", claim := "LEG-7/merger", role := Merger, task := "u", generation := 3, serving := 3, entry := 1,
    commit := "u1", record := "rec-m", version := 1, session := "s-m" }

/-- The copy before the rule: `a` verifying, the take of #21 added. -/
def twoOut : State × List Effect :=
  let o := step twoIn mergerDone
  ({ o.1 with tasks := o.1.tasks.set 1 { o.1.tasks.getD 1 default with state := TaskVerifying } }, o.2 ++ [takeOf "a" 21])

def takesTwoMerges (s : State) (e : Event) : State × List Effect :=
  if s = twoIn ∧ e = mergerDone then twoOut else step s e

theorem two_at : takesTwoMerges twoIn mergerDone = twoOut := by
  simp only [takesTwoMerges, and_self, ↓reduceIte]

theorem two_fires :
    Rows.Contract twoIn ∧ MergeContract twoIn ∧ LinkContract twoIn [] ∧ ¬ OneMergeIn twoIn ∧
    (twoOut.1.tasks.getD 1 default) ∈ twoOut.1.tasks ∧ (twoOut.1.tasks.getD 1 default).id = "a" ∧
    merges (twoOut.1.tasks.getD 1 default) = true ∧ isDone (twoOut.1.tasks.getD 1 default) = true ∧
    (∀ U ∈ twoIn.tasks, U.id = (twoOut.1.tasks.getD 1 default).id → isDone U = false) ∧
    ¬ WorkOnMain twoIn [] (twoOut.1.tasks.getD 1 default) := by
  refine ⟨by unfold Rows.Contract Rows.ImplementsAtSteps; decide +kernel, ?_⟩
  decide +kernel

/-- The copy's own answer: the merger's completion is taken, and `a` moves into its merge, its merger owed. -/
theorem copy_owes_two :
    ((step twoIn mergerDone).1.tasks.getD 1 default).«at» = 2 ∧
    ((step twoIn mergerDone).1.tasks.getD 1 default).state = TaskRunning ∧
    (step twoIn mergerDone).2.any (fun f => f.kind == EffectOweTask && f.owe.task == "a" && f.owe.role == Merger) = true ∧
    (step twoIn mergerDone).2.any (fun f => f.kind == EffectTakeMerge) = false := by
  decide +kernel

theorem two_refuted : ¬ MergingDoneOnMain takesTwoMerges := by
  intro h
  obtain ⟨hc, hm, hL, -, hmem, -, hg, hd, hU, hoff⟩ := two_fires
  exact hoff (h twoIn mergerDone [] hc hm hL _ (by rw [two_at]; exact hmem) hg hd hU)

/-- info: 'Workflow.Faults.MergeTakenOffMain.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.MergeTakenOffMain.one_fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms one_fires
/-- info: 'Workflow.Faults.MergeTakenOffMain.copy_owes_one' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_owes_one
/-- info: 'Workflow.Faults.MergeTakenOffMain.one_refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms one_refuted
/-- info: 'Workflow.Faults.MergeTakenOffMain.takes_own_merge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms takes_own_merge
/-- info: 'Workflow.Faults.MergeTakenOffMain.two_fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms two_fires
/-- info: 'Workflow.Faults.MergeTakenOffMain.copy_owes_two' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_owes_two
/-- info: 'Workflow.Faults.MergeTakenOffMain.two_refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms two_refuted

end Workflow.Faults.MergeTakenOffMain
