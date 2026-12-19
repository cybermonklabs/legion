import Cores.Workflow.Progress

/-!
# VerifyingStill: while a task verifies, every other task is finished

`VerifyingStill s`: where a task of `s` verifies, every other task is done or verifying, or stands as on main
(`inputDone`). The rejoin guard (`rejoinAttester`, `Step.lean`) leaves an attester unrejoined while a task verifies;
this invariant is what would make that guard leave no open task behind.

One core step does not keep it under `Inv` and `EventOK`. The merge's gate (`mergeAttested`) is read only by
`passAttested`, only on a plan that attests and only where the task leaves its last step place (`lastStep`). A task
that merges walks its retro after its last step and then its merge (`corerun/workflowcore/line.go`, the doc of `line`:
"then, where the task merges, the retro and the merge"); the retro is no step place (`isStepPlace`), so the move from
the retro into the merge reads no gate, and `enterReady` takes the merge (`takeMerge`) whatever the other tasks are.

- `retro_rejoined` (attests): `a`, an attester the settle rejoined, waits for its join while `m` completes its retro;
  `m` verifies and `a` stays open.
- `retro_passed` (attests): `a` passed, not on main (its head's read not answered), while `m` completes its retro;
  after the step no task runs, `m` verifies and `a` is open.
- `unattested` (no attestation): `m` completes its implementation into its merge while `x` runs.
- `gate_control`: `m` at its implementation step with `a` open: the gate holds `m`, so the gap is the retro's move.
- `not_kept`, `not_kept_attested`, `not_kept_unattested`: the statement over every state and event that keep `Inv`
  and `EventOK` is false, on a plan that attests and on one that does not.

`VerifyingStillReach.lean` reaches `retro_rejoined`'s situation from the gate's opening.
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

/-- `m`'s own pull request #32, merged to main at `m1`, as the loader gives it for `m`'s event. -/
def vsPull : PullRequest :=
  { (default : PullRequest) with state := PullRequestMerged, head := "m1", repo := "o/r", number := 32, task := "m" }

/-- `i` implements and is done at `i2`. -/
def vsI : Task :=
  { (default : Task) with
    id := "i", line := [vsImpl "LEG-7/impl-i"], «at» := 1, state := TaskDone, passedHead := "i2", joinedHead := "i2" }

/-- `m`, the one task that merges and no task needs, needs `a`; its line is its implementation step, its retro and its
merge; its own pull request merged to main. -/
def vsM (place : Int64) : Task :=
  { (default : Task) with
    id := "m", line := [vsImpl "LEG-7/impl-m", vsRetro, vsMerge], «at» := place, state := TaskRunning,
    needs := ["a"], passedHead := "m1", joinedHead := "m1", pullState := PullRequestMerged, pullHead := "m1",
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

/-- `m` runs its retro, its run open; `a` as given; `i` done. -/
def atRetro (a : Task) : State := vsIssue true [vsI, vsM 2, a] [vsRun 1 1, vsRun 2 2] [vsOpen 2 2]

def rejoined : State := atRetro vsARejoined

def passedOpen : State := atRetro vsAPassed

/-- `m` runs its implementation step, its run open, while `a` waits for its join. -/
def atGate : State := vsIssue true [vsI, vsM 1, vsARejoined] [vsRun 1 1] [vsOpen 1 1]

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

/-! ## A plan that does not attest -/

/-- `x` implements and runs. -/
def vsX : Task := { (default : Task) with id := "x", line := [vsImpl "LEG-7/impl-x"], «at» := 1, state := TaskRunning }

/-- `m` needs `x`; its line is its implementation step and its merge, the retro walked beside it. -/
def vsMOnly : Task :=
  { (default : Task) with
    id := "m", line := [vsImpl "LEG-7/impl-m", vsMerge], «at» := 1, state := TaskRunning, needs := ["x"],
    pullState := PullRequestMerged, pullHead := "m1", pullRepo := "o/r", pullNumber := 32 }

def unattestedState : State :=
  vsIssue false [vsX, vsMOnly]
    [vsRun 1 2, { (default : Run) with task := "x", place := 1, role := Implementer, claim := "LEG-7/impl-x", entry := 1, given := true }]
    [vsOpen 1 2, { (default : OpenRun) with generation := 3, task := "x", place := 1, role := Implementer, claim := "LEG-7/impl-x", entry := 1 }]

def implDoneOnly : Event := NewReport 200
  { (default : Report) with
    key := "impl-m", claim := "LEG-7/impl-m", role := Implementer, task := "m", generation := 3, serving := 3,
    entry := 2, commit := "m1", body := "{}", record := "rec-m", version := 1, session := "s-m" }

/-! ## The contracts -/

theorem rejoined_inv : Inv rejoined := by
  refine ⟨⟨?_, ?_, ?_, ⟨vsRank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

theorem passedOpen_inv : Inv passedOpen := by
  refine ⟨⟨?_, ?_, ?_, ⟨vsRank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

theorem atGate_inv : Inv atGate := by
  refine ⟨⟨?_, ?_, ?_, ⟨vsRank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

theorem unattested_inv : Inv unattestedState := by
  refine ⟨⟨?_, ?_, ?_, ⟨vsRank, ?_⟩, ?_⟩, ?_⟩ <;> vs_inv_decide

theorem rejoined_ok : EventOK rejoined retroDone := by decide +kernel

theorem passedOpen_ok : EventOK passedOpen retroDone := by decide +kernel

theorem atGate_ok : EventOK atGate implDone := by decide +kernel

theorem unattested_ok : EventOK unattestedState implDoneOnly := by decide +kernel

/-! ## The witnesses -/

/-- On a plan that attests: no task verifies before the step; `m`'s retro completes, its move into the merge reads no
gate and takes the merge, so `m` verifies while `a`, rejoined, still waits for its join and is open. -/
theorem retro_rejoined :
    rejoined.attests = true ∧ Inv rejoined ∧ EventOK rejoined retroDone ∧ VerifyingStill rejoined ∧
      ((step rejoined retroDone).1.tasks.getD 1 default).id = "m" ∧
      ((step rejoined retroDone).1.tasks.getD 1 default).state = TaskVerifying ∧
      (step rejoined retroDone).2.any (fun f => f.kind == EffectTakeMerge && f.step.task == "m") = true ∧
      ((step rejoined retroDone).1.tasks.getD 2 default).id = "a" ∧
      ((step rejoined retroDone).1.tasks.getD 2 default).state = TaskRunning ∧
      ((step rejoined retroDone).1.tasks.getD 2 default).wait = WaitJoin ∧
      OpenTask (step rejoined retroDone).1 ((step rejoined retroDone).1.tasks.getD 2 default) ∧
      ¬ VerifyingStill (step rejoined retroDone).1 :=
  ⟨rfl, rejoined_inv, rejoined_ok, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, ⟨by decide +kernel, by decide +kernel⟩,
    by decide +kernel⟩

/-- On a plan that attests: `a` passed and is not on main, so it is not finished; no other task runs before the step
and none runs after it, yet `m` verifies while `a` is open. -/
theorem retro_passed :
    passedOpen.attests = true ∧ Inv passedOpen ∧ EventOK passedOpen retroDone ∧ VerifyingStill passedOpen ∧
      passedOpen.tasks.all (fun t => t.id == "m" || t.state != TaskRunning) = true ∧
      ((step passedOpen retroDone).1.tasks.getD 1 default).id = "m" ∧
      ((step passedOpen retroDone).1.tasks.getD 1 default).state = TaskVerifying ∧
      (step passedOpen retroDone).2.any (fun f => f.kind == EffectTakeMerge && f.step.task == "m") = true ∧
      ((step passedOpen retroDone).1.tasks.getD 2 default).id = "a" ∧
      ((step passedOpen retroDone).1.tasks.getD 2 default).state = TaskPassed ∧
      onMain ((step passedOpen retroDone).1.tasks.getD 2 default) = false ∧
      (step passedOpen retroDone).1.tasks.all (fun t => t.state != TaskRunning) = true ∧
      OpenTask (step passedOpen retroDone).1 ((step passedOpen retroDone).1.tasks.getD 2 default) ∧
      ¬ VerifyingStill (step passedOpen retroDone).1 :=
  ⟨rfl, passedOpen_inv, passedOpen_ok, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    ⟨by decide +kernel, by decide +kernel⟩, by decide +kernel⟩

/-- On a plan that does not attest no move reads the gate: `m`'s implementation completes into its merge, which it
takes, while `x` runs. -/
theorem unattested :
    unattestedState.attests = false ∧ Inv unattestedState ∧ EventOK unattestedState implDoneOnly ∧
      VerifyingStill unattestedState ∧
      ((step unattestedState implDoneOnly).1.tasks.getD 1 default).id = "m" ∧
      ((step unattestedState implDoneOnly).1.tasks.getD 1 default).state = TaskVerifying ∧
      (step unattestedState implDoneOnly).2.any (fun f => f.kind == EffectTakeMerge && f.step.task == "m") = true ∧
      ((step unattestedState implDoneOnly).1.tasks.getD 0 default).id = "x" ∧
      ((step unattestedState implDoneOnly).1.tasks.getD 0 default).state = TaskRunning ∧
      OpenTask (step unattestedState implDoneOnly).1 ((step unattestedState implDoneOnly).1.tasks.getD 0 default) ∧
      ¬ VerifyingStill (step unattestedState implDoneOnly).1 :=
  ⟨rfl, unattested_inv, unattested_ok, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel, ⟨by decide +kernel, by decide +kernel⟩, by decide +kernel⟩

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

/-- One core step does not keep `VerifyingStill` under `Inv` and `EventOK`. -/
theorem not_kept :
    ¬ ∀ (s : State) (e : Event), Inv s → EventOK s e → VerifyingStill s → VerifyingStill (step s e).1 := by
  intro h
  obtain ⟨-, hI, hE, hV, -, -, -, -, -, -, -, hN⟩ := retro_rejoined
  exact hN (h _ _ hI hE hV)

/-- Nor on a plan that attests. -/
theorem not_kept_attested :
    ¬ ∀ (s : State) (e : Event), s.attests = true → Inv s → EventOK s e → VerifyingStill s →
      VerifyingStill (step s e).1 := by
  intro h
  obtain ⟨ha, hI, hE, hV, -, -, -, -, -, -, -, hN⟩ := retro_rejoined
  exact hN (h _ _ ha hI hE hV)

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
/-- info: 'Workflow.VerifyingStill.retro_passed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms retro_passed
/-- info: 'Workflow.VerifyingStill.gate_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gate_control

end Workflow.VerifyingStill
