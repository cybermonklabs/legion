import Cores.Workflow.MergeOnMainRules

/-!
# MergeOnMainOwesMerger: the move into merging owes the merger of a task with no pull request whose work is on main

Today's move into merging (`takesMergeAtMove` before LEGION's ruling of 2026-12-18 23:46Z) takes a merge only where
the state's pull request merged as the issue's own; a task with no pull request whose work is on main is owed its
merger, whose report no pull request can answer (ClassifyB's traced path, origin/infra-6532/classify-no-pr-merge
d666b826: on main 6ad3bb3e the issue stays in merging, `b` at its merge, a merger start queued).

- `takesToday`, `enterReadyToday`: the plant, `enterReady` with today's take.
- `TakesOnMain enterFn`: rule 1 (a) over an entry function: the ready entry of a merge of a task with no pull request
  whose work is on main makes it verifying at its merge, adds no run and owes nothing it did not owe.
- `takes_on_main`: the copy's `enterReady` meets it (`MergeOnMainRules.merge_on_main_takes`).
- `plant_owes`: at ClassifyB's gate, read as the entry of `b`'s merge, the plant owes the merger: `b` stays running at
  its merge, a run of the merger is added and its start owed. `refutes`: `takes_on_main`'s statement refuses the plant.
- `control`: the same entry for a task with no pull request whose work is not on main: the copy and the plant alike owe
  the merger (rule 16a then guards its report).
-/

namespace Workflow.Faults.MergeOnMainOwesMerger

open Workflow Workflow.MergeOnMainRules

/-! ## The plant: today's take -/

/-- Today's take at the move into merging: the state's pull request merged as the issue's own, no link holding the
close. -/
def takesToday (s : State) : Bool :=
  s.pullRequest.state == PullRequestMerged && !s.pullRequest.mergedIntoIssueBase && !s.closeHeld

/-- `enterReady` with today's take. -/
def enterReadyToday (st : Stepping) (t : Task) (step : LineStep) (claim : String) (movedBack : Bool)
    (carried : Handoff) (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput) :
    Stepping := Id.run do
  let mut st := st
  if !fromAgent then
    st := mootAgentTask st t.id Core.EntrySuperseded
    let (row, stands) := enteredRow st.s t step
    if stands then st := { st with s.rows := putRow st.s.rows row }
  else if step.role == Reviewer then
    let (row, stands) := rowOf st.s.rows t.id t.«at» step.role
    if stands && !row.decision.person && row.decision.state != "" then
      st := { st with s.rows := putRow st.s.rows { row with decision := default } }
  st := mootOwed st (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded
  if step.phase == Merging && takesToday st.s then
    return takeMerge st t step claim ended
  if step.phase == Merging && st.s.pullRequest.state == PullRequestMerged && st.s.pullRequest.mergedIntoIssueBase then
    return tellEnded st ended
  let entry := max (highestEntry st.s.runs step.role) (roleEntry st.s.entries step.role) + 1
  st := { st with s.runs := putRun st.s.runs { (default : Run) with task := t.id, place := t.«at», role := step.role,
                                                                    claim, entry, movedBack, given := true } }
  if step.role == Reviewer then
    st := { st with s.linked := withoutLinkedDecisions st.s.linked }
  st := owe st EffectOweTask { (default : Owe) with
    claim, role := step.role, task := t.id, place := t.«at», phase := step.phase, entry, movedBack, report := carried,
    reason, failed, fromAgentWait := fromAgent }
  st := rememberRunningAgent st t step claim
  st := tellEnded st ended
  if step.phase == Merging && st.s.pullRequest.state == PullRequestMerged && !st.s.pullRequest.mergedIntoIssueBase then
    st := (emit st { (default : Effect) with
      kind := EffectTellCloseHolds
      merge := { repo := st.s.pullRequest.repo, number := st.s.pullRequest.number } }).2
  return st

/-! ## The rule over an entry function -/

abbrev EnterFn :=
  Stepping → Task → LineStep → String → Bool → Handoff → String → Notice → Bool → FailedInput → Stepping

/-- Rule 1 (a) over an entry function. -/
def TakesOnMain (enterFn : EnterFn) : Prop :=
  ∀ (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff) (reason : String)
    (n : Notice), step.phase = Merging → OnMainNoPull t →
    (enterFn st t step claim mb c reason n false default).s.tasks =
        putTask st.s.tasks (taskIndex st.s.tasks t.id).1 { t with state := TaskVerifying } ∧
      (enterFn st t step claim mb c reason n false default).s.runs = st.s.runs ∧
      ∀ o ∈ (enterFn st t step claim mb c reason n false default).s.owed, o ∈ st.s.owed

/-- The copy's entry meets rule 1 (a). -/
theorem takes_on_main : TakesOnMain enterReady :=
  fun st t step claim mb c reason n hm h => merge_on_main_takes st t step claim mb c reason n hm h

/-! ## The plant, at ClassifyB's gate -/

/-- `b` at its merge place, as the move enters it. -/
def bAtMerge (onMainFact : Bool) : Task := { bAtGate onMainFact with «at» := 2, wait := "" }

/-- The stepping of the move: the gate's state with `b` at its merge place. -/
def atMove (onMainFact : Bool) : Stepping :=
  { s := { gate onMainFact with tasks := [aMerged, bAtMerge onMainFact] }, effects := [], «at» := 100 }

def planted : Stepping :=
  enterReadyToday (atMove true) (bAtMerge true) mergeStep "merger" false default "" default false default

/-- **The plant owes the merger**: `b`, with no pull request and its work on main, stays running at its merge, a run of
the merger is added, and its start is owed. -/
theorem plant_owes :
    OnMainNoPull (bAtMerge true) ∧ (planted.s.tasks.getD 1 default).state = TaskRunning ∧
      planted.s.runs.any (fun r => r.role == Merger) = true ∧ planted.s.owed.length = 1 ∧
      planted.effects.any (fun f => f.kind == EffectOweTask && f.owe.role == Merger) = true := by
  refine ⟨?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- `takes_on_main`'s statement refuses the plant: the plant owes a start the stepping did not owe. -/
theorem refutes : ¬ TakesOnMain enterReadyToday := by
  intro h
  obtain ⟨-, -, ho⟩ := h (atMove true) (bAtMerge true) mergeStep "merger" false default "" default rfl
    plant_owes.1
  have hne : planted.s.owed ≠ [] := by decide +kernel
  obtain ⟨o, hm⟩ := List.exists_mem_of_ne_nil _ hne
  have hn : o ∉ (atMove true).s.owed := by show o ∉ ([] : List Owed); exact List.not_mem_nil
  exact hn (ho o hm)

/-! ## The control: a task with no pull request whose work is not on main -/

def copyNotOnMain : Stepping :=
  enterReady (atMove false) (bAtMerge false) mergeStep "merger" false default "" default false default

def todayNotOnMain : Stepping :=
  enterReadyToday (atMove false) (bAtMerge false) mergeStep "merger" false default "" default false default

/-- **Control**: where `b`'s work is not on main, the copy and the plant alike owe the merger: `b` stays running at its
merge with its merger's run added and its start owed. -/
theorem control :
    ¬ OnMainNoPull (bAtMerge false) ∧ copyNotOnMain.s = todayNotOnMain.s ∧
      copyNotOnMain.effects = todayNotOnMain.effects ∧
      (copyNotOnMain.s.tasks.getD 1 default).state = TaskRunning ∧
      copyNotOnMain.effects.any (fun f => f.kind == EffectOweTask && f.owe.role == Merger) = true := by
  refine ⟨?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- info: 'Workflow.Faults.MergeOnMainOwesMerger.takes_on_main' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms takes_on_main
/-- info: 'Workflow.Faults.MergeOnMainOwesMerger.plant_owes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms plant_owes
/-- info: 'Workflow.Faults.MergeOnMainOwesMerger.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.MergeOnMainOwesMerger.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.MergeOnMainOwesMerger
