import Cores.Workflow.Progress

/-!
# VerifyingStill: while a task verifies, every other task is finished

`VerifyingStill s`: where a task of `s` verifies, every other task is done or verifying, or stands as on main
(`inputDone`). The rejoin guard (`rejoinAttester`, `Step.lean`) leaves an attester unrejoined while a task verifies;
this invariant is what would make that guard leave no open task behind. It is not kept.

The line Go loads (`corerun/workflowcore/line.go:13-16, 38-41`, `linesOf`, at the Go WIP 84bd9d216b56): a task that
merges walks its steps, then its retro and its merge, or its merge alone where its run walks the retro beside the
merge (`StoredPlan.RetroBesideMerge`). A run its first phase starts walks the retro beside the merge, under the task
attestations (`workflow/engine_phase_start.go:220-228` `markRunStarted`; `record/run_retro.go:73-93, 134-152`
`MarkRunStarted` with `besideMerge`); a run of the release before, whose retro step starts with no row of the run, keeps
the retro on its line and no attestations. So the copy's line of a task that merges on a plan that attests is its steps
and its merge, and a line with a retro place is a plan's that does not attest.

On a plan that attests, the task that merges reads the merge's gate (`mergeAttested`) as it leaves its last step and
enters its merge; where its own pull request has not merged it stands at its merge. A person's merge of that pull
request is the engine's: it writes the pull request merged (`EngineWrite.gitHub`, `workflow/pullrequest.go:986-1131`
`putPullRequest`), which leaves the take owed (`mergeTakes`), and takes the merge into verifying
(`EngineWrite.engineMove`, `Fact.lean:492-502`; `workflow/pullrequest.go:1498-1535` `closeMerged`/`takeMerge`). The take
reads no gate.

- `merge_beside_rejoined`: `a`, an attester the settle rejoined, waits for its join while `m`'s merge is taken.
- `merge_beside_passed`: `a` passed, not on main (no read of its head stands), while `m`'s merge is taken; no task runs.
- `not_kept_attested`: not every engine write keeps it on a plan that attests (the take of `merge_beside_passed`).
- `fact_not_kept_attested`: one fact whose acts are that merge, with its close, from a state that keeps `Inv` and
  `VerifyingStill`, ends with `m` verifying and `a` open.
- `gate_control`: `m` at its implementation step with `a` open: the gate holds `m`.

On a plan that attests, a core step enters verifying only where a move into the merge takes it (`enterReady`,
`takesMergeAtMove`), and the one move into the merge of such a line leaves the last step through the gate, which reads
every other task as finished. `VerifyingStillStep.verifyingStill_step` proves that every core step keeps
`VerifyingStill` there, on lines of the attesting shape (`VerifyingDoneInputs.AttestingLinesNoRetro`).

On a plan that does not attest the line keeps the retro place, and the move from the retro into the merge reads no gate:

- `unattested`: `m`'s retro completes into its merge, which it takes, while `x` runs.
- `not_kept`, `not_kept_unattested`: one core step does not keep it under `Inv` and `EventOK`, on such a plan.

`VerifyingStillReach.lean` reaches `merge_beside_rejoined`'s situation from the gate's opening.
-/

namespace Workflow.VerifyingStill

open Workflow Workflow.Progress

set_option maxRecDepth 8192
set_option maxHeartbeats 4000000

/-- While a task verifies, every other task is finished (`inputDone`). -/
def VerifyingStill (s : State) : Prop :=
  ∀ v ∈ s.tasks, v.state = TaskVerifying → ∀ u ∈ s.tasks, u.id ≠ v.id → inputDone u = true

instance decVerifyingStill (s : State) : Decidable (VerifyingStill s) := by
  unfold VerifyingStill; infer_instance

instance (s : State) (o : Owe) : Decidable (StartMatches s o) := by
  unfold StartMatches
  infer_instance

instance (s : State) (e : Event) : Decidable (EventOK s e) := by
  unfold EventOK
  infer_instance

instance (l : List Effect) : Decidable (IdsPositive l) := by unfold IdsPositive; infer_instance

instance decHeldStart (s : State) (t : Task) : Decidable (∃ i, HeldStart s t i) :=
  decidable_of_iff (∃ i, i < s.agentWaiters.length ∧ HeldStart s t i)
    ⟨fun ⟨i, _, h⟩ => ⟨i, h⟩, fun ⟨i, h⟩ => ⟨i, h.1, h⟩⟩

set_option synthInstance.maxSize 1024 in
instance decCarried (s : State) (t : Task) : Decidable (Carried s t) := by
  unfold Carried IdleCarried; infer_instance

/-- Decides a part of `Inv` of a concrete state: unfolds the parts that carry no `Decidable` instance. -/
macro "vs_inv_decide" : tactic => `(tactic| (
  try unfold Rows.Contract
  try unfold Rows.ImplementsAtSteps
  try unfold OneMerge
  try unfold OwesApart
  try unfold EntriesBelow
  try unfold RunsApart
  try unfold NoHolds
  try unfold Ledger
  try unfold Occupants
  repeat' apply And.intro
  all_goals decide +kernel))

/-! ## The acts of a fact -/

theorem actsOK_nil {stepFn : State → Event → State × List Effect} {guard : State → Act → Prop}
    {final : State → Prop} {s : State} {P : List (String × Int64)} (hP : P = []) (hf : final s) :
    ActsOK stepFn guard final s P [] :=
  (⟨hP, hf⟩ : P = [] ∧ final s)

theorem actsOK_event {stepFn : State → Event → State × List Effect} {guard : State → Act → Prop}
    {final : State → Prop} {s : State} {P : List (String × Int64)} {e : Event} {acts : List Act}
    (hg : guard s (.event e)) (he : EventOK s e) (hi : IdsPositive (stepFn s e).2)
    (h : ActsOK stepFn guard final (stepFn s e).1 (pendAfter P e) acts) :
    ActsOK stepFn guard final s P (.event e :: acts) :=
  (⟨hg, he, hi, h⟩ : guard s (.event e) ∧ EventOK s e ∧ IdsPositive (stepFn s e).2 ∧
    ActsOK stepFn guard final (stepFn s e).1 (pendAfter P e) acts)

theorem actsOK_write {stepFn : State → Event → State × List Effect} {guard : State → Act → Prop}
    {final : State → Prop} {s s' : State} {P Q R : List (String × Int64)} {acts : List Act}
    (hg : guard s (.write s')) (hw : EngineWrite s s' Q R) (hc : Contract s') (hn : NoHolds s') (ho : Occupants s')
    (h : ActsOK stepFn guard final s' ((P ++ Q).filter fun p => p ∉ R) acts) :
    ActsOK stepFn guard final s P (.write s' :: acts) :=
  (⟨hg, Q, R, hw, hc, hn, ho, h⟩ : guard s (.write s') ∧ ∃ Q R, EngineWrite s s' Q R ∧ Contract s' ∧ NoHolds s' ∧
    Occupants s' ∧ ActsOK stepFn guard final s' ((P ++ Q).filter fun p => p ∉ R) acts)

/-- The close of a fact with no engine act inside it. -/
theorem closeOK_nil {s : State} {at_ : Core.Time} (h1 : IdsPositive (step s (NewSettle at_)).2)
    (h2 : IdsPositive (step (step s (NewSettle at_)).1 (NewAgentAvailable at_ (step s (NewSettle at_)).1.generation)).2) :
    CloseOK step at_ [] [] s :=
  (⟨h1, actsOK_nil rfl (⟨h2, actsOK_nil rfl trivial⟩ : IdsPositive _ ∧ _)⟩ : IdsPositive _ ∧ _)

/-! ## The plan -/

def vsImpl (claim : String) : LineStep :=
  { (default : LineStep) with
    phase := Implementing, role := Implementer, claim, implements := true, type := TypeImplementation }

/-- The retro of the task that merges, on its implementer's row (`line.go`, `rowPlace`). -/
def vsRetro : LineStep := { (default : LineStep) with phase := Retro, role := Implementer, claim := "LEG-7/impl-m" }

def vsMerge : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "LEG-7/merger" }

def vsAttest : LineStep :=
  { (default : LineStep) with
    phase := Reviewing, role := Reviewer, claim := "LEG-7/reviewer", attests := true, type := TypeReview }

/-- `m`'s own pull request #32 at `m1`, in the state `state`. -/
def vsPullAt (state : String) : PullRequest :=
  { (default : PullRequest) with state, head := "m1", repo := "o/r", number := 32, task := "m" }

/-- `m`'s own pull request, merged to main at `m1`. -/
def vsPull : PullRequest := vsPullAt PullRequestMerged

/-- `i` implements and is done at `i2`. -/
def vsI : Task :=
  { (default : Task) with
    id := "i", line := [vsImpl "LEG-7/impl-i"], «at» := 1, state := TaskDone, passedHead := "i2", joinedHead := "i2" }

/-- `m`, the one task that merges and no task needs, needs `a`; on a plan that attests its line is its implementation
step and its merge, the retro beside the merge. Its own pull request is in the state `pull`. -/
def vsMA (place : Int64) (pull : String) : Task :=
  { (default : Task) with
    id := "m", line := [vsImpl "LEG-7/impl-m", vsMerge], «at» := place, state := TaskRunning,
    needs := ["a"], passedHead := "m1", joinedHead := "m1", pullState := pull, pullHead := "m1",
    pullRepo := "o/r", pullNumber := 32 }

/-- `m` on a plan that does not attest: its line keeps the retro place; it needs `x`; its own pull request merged. -/
def vsMR (place : Int64) : Task :=
  { (default : Task) with
    id := "m", line := [vsImpl "LEG-7/impl-m", vsRetro, vsMerge], «at» := place, state := TaskRunning,
    needs := ["x"], passedHead := "m1", joinedHead := "m1", pullState := PullRequestMerged, pullHead := "m1",
    pullRepo := "o/r", pullNumber := 32 }

/-- `a` attests `i`, which it joined at `i1`; rejoined, it waits for its next join. -/
def vsARejoined : Task :=
  { (default : Task) with
    id := "a", line := [vsAttest], «at» := 1, state := TaskRunning, wait := WaitJoin, pass := 1, needs := ["i"],
    passedHead := "a1", joinedHead := "a1", joinedInputs := [{ key := "i", head := "i1" }], joinAttempt := 2,
    passedHeadOnMain := true }

/-- `a` implements and passed at `a1`, not on main; no read of its head stands, so it is not done. -/
def vsAPassed : Task :=
  { (default : Task) with
    id := "a", line := [vsImpl "LEG-7/impl-a"], «at» := 1, state := TaskPassed, passedHead := "a1",
    joinedHead := "a1" }

def vsRun (place entry : Int64) : Run :=
  { (default : Run) with task := "m", place, role := Implementer, claim := "LEG-7/impl-m", entry, given := true }

def vsOpen (place entry : Int64) : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "m", place, role := Implementer, claim := "LEG-7/impl-m", entry }

def vsIssue (attests : Bool) (tasks : List Task) (runs : List Run) (openRuns : List OpenRun) : State :=
  { (default : State) with
    issue := "LEG-7", tree := "LEG-1", generation := 3, owner := "LEG-1/architect", attests,
    runningAgentsKnown := true, pullRequest := vsPull, movedAt := 100, tasks, runs, openRuns }

/-- The plan's needs: `i` below `a` below `m`, and `x` below `m`. -/
def vsRank (id : String) : Nat := if id == "m" then 2 else if id == "a" then 1 else 0

/-- `m`'s implementer completes at `m1`. -/
def implDone : Event := NewReport 200
  { (default : Report) with
    key := "impl-m", claim := "LEG-7/impl-m", role := Implementer, task := "m", generation := 3, serving := 3,
    entry := 1, commit := "m1", body := "{}", record := "rec-m", version := 1, session := "s-m" }

/-- `m`'s implementer completes its retro. -/
def retroDone : Event := NewReport 300
  { (default : Report) with
    key := "retro-m", claim := "LEG-7/impl-m", role := Implementer, task := "m", generation := 3, serving := 3,
    entry := 2, record := "rec-retro-m", version := 1, session := "s-m" }

/-! ## A person's merge -/

/-- The tasks of `s` with `m`'s own pull request merged to main. -/
def mergedTasks (s : State) : List Task :=
  s.tasks.map fun t => if t.id == "m" then { t with pullState := PullRequestMerged } else t

/-- A person merges `m`'s own pull request: the engine writes it merged (`EngineWrite.gitHub`). -/
def mergedPull (s : State) : State :=
  { s with pullRequest := vsPull, linked := s.linked, rows := s.rows, tasks := mergedTasks s }

/-- The task at index `i` as the engine's take of its merge leaves it: verifying, waiting for nothing. -/
def takeOf (s : State) (i : Nat) : Task := { s.tasks.getD i default with state := TaskVerifying, wait := "" }

/-- The engine takes the merge of the task at index `i` (`EngineWrite.engineMove`). -/
def taken (s : State) (i : Nat) : State := withTask s i (takeOf s i)

theorem mergedPull_write (s : State) (h : GitHubWrite s vsPull s.rows (mergedTasks s)) :
    EngineWrite s (mergedPull s) (mergeTakes s (mergedTasks s)) [] :=
  EngineWrite.gitHub s vsPull s.linked s.rows (mergedTasks s) h

/-- The take of the merge of the task at index `i`, a task that merges. -/
theorem taken_write (s : State) (i : Nat) (hi : i < s.tasks.length)
    (hm : merges (s.tasks.getD i default) = true := by decide +kernel) :
    EngineWrite s (taken s i) [] [((s.tasks.getD i default).id, (s.tasks.getD i default).«at»)] := by
  have hf : Finished (takeOf s i) = true := by simp [takeOf, Finished, inputDone, isDone]
  have h := EngineWrite.engineMove s i (takeOf s i) hi rfl rfl (Or.inl ⟨by simp [takeOf, isDone], rfl⟩)
    (fun _ => hm)
  simp only [hf, ↓reduceIte] at h
  exact h

/-- The acts of a person's merge of `m`'s own pull request, `m` at index `i`: the write of the pull request merged, then
the take of the merge. -/
def mergeActs (s : State) (i : Nat) : List Act := [.write (mergedPull s), .write (taken (mergedPull s) i)]

/-! ## A plan that attests -/

/-- `m` stands at its merge, its own pull request open; `a` as given; `i` done. -/
def atMerge (a : Task) : State :=
  { vsIssue true [vsI, vsMA 2 PullRequestOpen, a] [vsRun 1 1] [] with pullRequest := vsPullAt PullRequestOpen }

def rejoined : State := atMerge vsARejoined

def passedOpen : State := atMerge vsAPassed

/-- `m` runs its implementation step, its run open, while `a` waits for its join. -/
def atGate : State := vsIssue true [vsI, vsMA 1 PullRequestMerged, vsARejoined] [vsRun 1 1] [vsOpen 1 1]

theorem rejoined_inv : Inv rejoined := by
  refine ⟨⟨?_, ?_, ?_, ⟨vsRank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

theorem passedOpen_inv : Inv passedOpen := by
  refine ⟨⟨?_, ?_, ?_, ⟨vsRank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

theorem atGate_inv : Inv atGate := by
  refine ⟨⟨?_, ?_, ?_, ⟨vsRank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

theorem rejoined_merged_inv : InvAt [("m", 2)] (mergedPull rejoined) := by
  refine ⟨⟨?_, ?_, ?_, ⟨vsRank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

theorem passedOpen_merged_inv : InvAt [("m", 2)] (mergedPull passedOpen) := by
  refine ⟨⟨?_, ?_, ?_, ⟨vsRank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

theorem rejoined_merge :
    EngineWrite rejoined (mergedPull rejoined) [("m", 2)] [] := by
  have h := mergedPull_write rejoined (by unfold GitHubWrite; decide +kernel)
  rwa [show mergeTakes rejoined (mergedTasks rejoined) = [("m", 2)] by decide +kernel] at h

theorem passedOpen_merge :
    EngineWrite passedOpen (mergedPull passedOpen) [("m", 2)] [] := by
  have h := mergedPull_write passedOpen (by unfold GitHubWrite; decide +kernel)
  rwa [show mergeTakes passedOpen (mergedTasks passedOpen) = [("m", 2)] by decide +kernel] at h

/-- On a plan that attests: no task verifies before the merge; a person's merge of `m`'s own pull request takes it, so
`m` verifies while `a`, rejoined, still waits for its join and is open. -/
theorem merge_beside_rejoined :
    rejoined.attests = true ∧ Inv rejoined ∧ VerifyingStill rejoined ∧
      EngineWrite rejoined (mergedPull rejoined) [("m", 2)] [] ∧ InvAt [("m", 2)] (mergedPull rejoined) ∧
      EngineWrite (mergedPull rejoined) (taken (mergedPull rejoined) 1) [] [("m", 2)] ∧
      ((taken (mergedPull rejoined) 1).tasks.getD 1 default).state = TaskVerifying ∧
      ((taken (mergedPull rejoined) 1).tasks.getD 2 default).id = "a" ∧
      ((taken (mergedPull rejoined) 1).tasks.getD 2 default).state = TaskRunning ∧
      ((taken (mergedPull rejoined) 1).tasks.getD 2 default).wait = WaitJoin ∧
      OpenTask (taken (mergedPull rejoined) 1) ((taken (mergedPull rejoined) 1).tasks.getD 2 default) ∧
      ¬ VerifyingStill (taken (mergedPull rejoined) 1) :=
  ⟨rfl, rejoined_inv, by decide +kernel, rejoined_merge, rejoined_merged_inv,
    taken_write (mergedPull rejoined) 1 (by decide +kernel), by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, ⟨by decide +kernel, by decide +kernel⟩, by decide +kernel⟩

/-- On a plan that attests: `a` passed and is not on main, so it is not finished; no task runs before the merge or after
it, yet `m` verifies while `a` is open. -/
theorem merge_beside_passed :
    passedOpen.attests = true ∧ Inv passedOpen ∧ VerifyingStill passedOpen ∧
      passedOpen.tasks.all (fun t => t.state != TaskRunning || t.id == "m") = true ∧
      EngineWrite passedOpen (mergedPull passedOpen) [("m", 2)] [] ∧ InvAt [("m", 2)] (mergedPull passedOpen) ∧
      VerifyingStill (mergedPull passedOpen) ∧
      EngineWrite (mergedPull passedOpen) (taken (mergedPull passedOpen) 1) [] [("m", 2)] ∧
      ((taken (mergedPull passedOpen) 1).tasks.getD 1 default).state = TaskVerifying ∧
      ((taken (mergedPull passedOpen) 1).tasks.getD 2 default).state = TaskPassed ∧
      onMain ((taken (mergedPull passedOpen) 1).tasks.getD 2 default) = false ∧
      (taken (mergedPull passedOpen) 1).tasks.all (fun t => t.state != TaskRunning) = true ∧
      OpenTask (taken (mergedPull passedOpen) 1) ((taken (mergedPull passedOpen) 1).tasks.getD 2 default) ∧
      ¬ VerifyingStill (taken (mergedPull passedOpen) 1) :=
  ⟨rfl, passedOpen_inv, by decide +kernel, by decide +kernel, passedOpen_merge, passedOpen_merged_inv,
    by decide +kernel, taken_write (mergedPull passedOpen) 1 (by decide +kernel), by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, ⟨by decide +kernel, by decide +kernel⟩, by decide +kernel⟩

/-- Not every write of the engine keeps `VerifyingStill` on a plan that attests: the take of a merge a person made. -/
theorem not_kept_attested :
    ¬ ∀ (s s' : State) (P Q R : List (String × Int64)), s.attests = true → InvAt P s → EngineWrite s s' Q R →
      VerifyingStill s → VerifyingStill s' := by
  intro h
  obtain ⟨-, -, -, -, -, hI, hV, hW, -, -, -, -, -, hN⟩ := merge_beside_passed
  exact hN (h _ _ _ _ _ rfl hI hW hV)

theorem passedOpen_fact : FactActs step 400 [] [] passedOpen [] (mergeActs passedOpen 1) := by
  refine actsOK_write trivial passedOpen_merge ?_ ?_ ?_ ?_
  · refine ⟨?_, ?_, ?_, ⟨vsRank, ?_⟩, ?_⟩ <;> vs_inv_decide
  · vs_inv_decide
  · vs_inv_decide
  refine actsOK_write trivial (taken_write (mergedPull passedOpen) 1 (by decide +kernel)) ?_ ?_ ?_ ?_
  · refine ⟨?_, ?_, ?_, ⟨vsRank, ?_⟩, ?_⟩ <;> vs_inv_decide
  · vs_inv_decide
  · vs_inv_decide
  exact actsOK_nil (by decide +kernel) (closeOK_nil (by decide +kernel) (by decide +kernel))

/-- One fact whose acts are a person's merge of `m`'s own pull request, with its close: from a state that keeps `Inv`
and `VerifyingStill`, it ends with `m` verifying and `a` open. -/
theorem fact_not_kept_attested :
    passedOpen.attests = true ∧ Inv passedOpen ∧ VerifyingStill passedOpen ∧
      FactActs step 400 [] [] passedOpen [] (mergeActs passedOpen 1) ∧
      ((factOf step passedOpen (mergeActs passedOpen 1) 400 [] []).tasks.getD 1 default).state = TaskVerifying ∧
      OpenTask (factOf step passedOpen (mergeActs passedOpen 1) 400 [] [])
        ((factOf step passedOpen (mergeActs passedOpen 1) 400 [] []).tasks.getD 2 default) ∧
      ¬ VerifyingStill (factOf step passedOpen (mergeActs passedOpen 1) 400 [] []) :=
  ⟨rfl, passedOpen_inv, by decide +kernel, passedOpen_fact, by decide +kernel,
    ⟨by decide +kernel, by decide +kernel⟩, by decide +kernel⟩

theorem atGate_ok : EventOK atGate implDone := by decide +kernel

/-- The control: from its implementation step `m` reads the gate, which `a`, open, keeps shut: `m` waits for its
attestation at place 1, no merge is taken, and the invariant holds after the step. -/
theorem gate_control :
    Inv atGate ∧ EventOK atGate implDone ∧
      ((step atGate implDone).1.tasks.getD 1 default).«at» = 1 ∧
      ((step atGate implDone).1.tasks.getD 1 default).state = TaskRunning ∧
      ((step atGate implDone).1.tasks.getD 1 default).wait = WaitAttestation ∧
      (step atGate implDone).2.any (fun f => f.kind == EffectTakeMerge) = false ∧
      VerifyingStill (step atGate implDone).1 :=
  ⟨atGate_inv, atGate_ok, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel⟩

/-! ## A plan that does not attest

A run of the release before, whose retro step starts with no row of the run, keeps the retro on its line and the
release's rules, no task attestations (`record/run_retro.go:134-152`, `MarkRunStarted` with `besideMerge` false;
`workflow/engine_phase_start.go:258-270` `markRunStartedAtRetro`; `corerun/workflowcore/line.go:38-41`, at the Go WIP
84bd9d216b56). -/

/-- `x` implements and runs. -/
def vsX : Task := { (default : Task) with id := "x", line := [vsImpl "LEG-7/impl-x"], «at» := 1, state := TaskRunning }

def xRun : Run :=
  { (default : Run) with task := "x", place := 1, role := Implementer, claim := "LEG-7/impl-x", entry := 3, given := true }

def xOpen : OpenRun :=
  { (default : OpenRun) with
    generation := 3, task := "x", place := 1, role := Implementer, claim := "LEG-7/impl-x", entry := 3 }

/-- `m` runs its retro, its run open, while `x` runs, on a plan that does not attest. -/
def unattestedState : State := vsIssue false [vsX, vsMR 2] [vsRun 1 1, vsRun 2 2, xRun] [vsOpen 2 2, xOpen]

theorem unattested_inv : Inv unattestedState := by
  refine ⟨⟨?_, ?_, ?_, ⟨vsRank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

theorem unattested_ok : EventOK unattestedState retroDone := by decide +kernel

/-- On a plan that does not attest no move reads the gate: `m`'s retro completes into its merge, which it takes, while
`x` runs. -/
theorem unattested :
    unattestedState.attests = false ∧ Inv unattestedState ∧ EventOK unattestedState retroDone ∧
      VerifyingStill unattestedState ∧
      ((step unattestedState retroDone).1.tasks.getD 1 default).id = "m" ∧
      ((step unattestedState retroDone).1.tasks.getD 1 default).state = TaskVerifying ∧
      (step unattestedState retroDone).2.any (fun f => f.kind == EffectTakeMerge && f.step.task == "m") = true ∧
      ((step unattestedState retroDone).1.tasks.getD 0 default).id = "x" ∧
      ((step unattestedState retroDone).1.tasks.getD 0 default).state = TaskRunning ∧
      OpenTask (step unattestedState retroDone).1 ((step unattestedState retroDone).1.tasks.getD 0 default) ∧
      ¬ VerifyingStill (step unattestedState retroDone).1 :=
  ⟨rfl, unattested_inv, unattested_ok, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, ⟨by decide +kernel, by decide +kernel⟩, by decide +kernel⟩

/-- One core step does not keep `VerifyingStill` under `Inv` and `EventOK`. -/
theorem not_kept :
    ¬ ∀ (s : State) (e : Event), Inv s → EventOK s e → VerifyingStill s → VerifyingStill (step s e).1 := by
  intro h
  obtain ⟨-, hI, hE, hV, -, -, -, -, -, -, hN⟩ := unattested
  exact hN (h _ _ hI hE hV)

/-- Nor on a plan that does not attest. -/
theorem not_kept_unattested :
    ¬ ∀ (s : State) (e : Event), s.attests = false → Inv s → EventOK s e → VerifyingStill s →
      VerifyingStill (step s e).1 := by
  intro h
  obtain ⟨ha, hI, hE, hV, -, -, -, -, -, -, hN⟩ := unattested
  exact hN (h _ _ ha hI hE hV)

/-- info: 'Workflow.VerifyingStill.not_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms not_kept
/-- info: 'Workflow.VerifyingStill.not_kept_attested' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms not_kept_attested
/-- info: 'Workflow.VerifyingStill.not_kept_unattested' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms not_kept_unattested
/-- info: 'Workflow.VerifyingStill.fact_not_kept_attested' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fact_not_kept_attested
/-- info: 'Workflow.VerifyingStill.merge_beside_rejoined' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merge_beside_rejoined
/-- info: 'Workflow.VerifyingStill.gate_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gate_control

end Workflow.VerifyingStill
