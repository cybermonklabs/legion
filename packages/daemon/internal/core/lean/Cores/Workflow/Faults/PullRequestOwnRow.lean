import Cores.Workflow.C5Frames
import Cores.Workflow.ProofsBase
import Cores.Workflow.ProgressStalls
import Cores.Workflow.PullRequestRules

/-!
# PullRequestOwnRow: a pull request event that moves a task on a row that is not its own step's

A serial pull request event reads the row of the task's own current step, `stepRow`, as the settle of the attestations
does, and moves the task only on that row (`MovesOnOwnRow`). Main at e3ffe20c read the implementer's row at
rolePlace(T, implementer) in each of the event's three moves, the move at the row's commit, the hold's end as work on
main and the hold's end as a refusal. `todayRow` plants those reads in the current copy's serial event. The grouped
event and the running-task gate are unchanged.

Task `z`'s line is its implementer, an implementing step of its `builder`, and its merge; `z` stands at the builder's
step, place 2, the builder's run open; the one row is the implementer's of place 1, completed at `h2`. Each state keeps
`Inv`, no task waits for its attestation, and the event meets the event's contract (`EventOK`):

- `atCommit`: `z`'s own pull request open at `h2`, the row's commit (the move);
- `closed`: closed, `z` on main by its passed head, another task `u` open, which shuts the merge's gate (`applyOnMain`);
- `mergedElsewhere`: merged at `h3` (`applyOnMain`).

On each, the plant moves `z` off the builder's step on the implementer's completion, to wait at its merge's gate at a
step whose own row no report completed: `Close.WorkNotStanding`, which no event moves. The copy reads the builder's row,
which holds no completion, records the pull request and moves nothing, and its result is outside `WorkNotStanding`
(`routes`). `pull_request_moves_on_own_row` refutes the plant on each (`refutes_atCommit`, `refutes_closed`,
`refutes_mergedElsewhere`). A fourth route ends the hold as a refusal on the implementer's completion: `closedOff`,
closed at `h2` with `z`'s work not on main, where the plant enters `z` again at its place, its pass raised, and the copy
moves nothing (`refusalRoute`, refuted by `refutes_closedOff`).

Main's intake admits no such line: `plan.RunsAs` runs only the implementer as implementing and every other role as
step, and the loader's contract states it (`Progress.ImplementerSteps`, `LoadedPlan.lean`). Where it holds, the plant
and the copy agree at every event (`agrees_where_implementer_steps`), so the rule changes no answer on a state the
loader gives. The controls (`controls`): on the plain implementer's line (`implLine`), the plant and the copy make the
same move; where the builder's own row is completed at `h2` too (`ownRow`), both move `z`, the copy on the builder's
own row and its run, the plant on the implementer's.
-/

namespace Workflow.Faults.PullRequestOwnRow

open Workflow Workflow.Progress PullRequestRules

/-! ## The plant -/

/-- `releaseImplementation` with the serial row and run reads from e3ffe20c. -/
private def todayRowRelease (st : Stepping) (ti : Nat) (tells : Bool) : Stepping := Id.run do
  let s := st.s
  let t := s.tasks.getD ti default
  let row := rowAt s.rows t.id (rolePlace t Implementer) Implementer
  if row.commit == "" && row.record == "" then
    return st
  let pr := s.pullRequest
  let mut st := st
  if pr.state == PullRequestClosed || pr.state == PullRequestMerged && row.commit != pr.head then
    if !s.lingers && !stepsPassed t then
      if onMain t || mergedToMain pr then
        let (word, _) := handoffOf Implementing
        let (ended, worked) := endingOf s t Implementing row (entryRun s.runs t.id row.place Implementer).1
        let carried : Handoff :=
          { word, version := row.version, role := row.role, session := row.session, head := row.commit,
            verdict := row.verdict, summary := row.summary, body := row.report }
        st := applyOnMain st st.«at» ti carried ended worked (mainHead t pr)
      else
        st := endHold st ti (settledPullRequestWords t.id row.commit pr)
          (endingOf s t Implementing row (entryRun s.runs t.id row.place Implementer).1).2
  else if row.commit == pr.head then
    if !s.lingers && appliesImplementation pr then
      let (word, _) := handoffOf Implementing
      st := { st with s.movedAt := st.«at» }
      let (entry, _) := entryRun s.runs t.id row.place Implementer
      let (ended, worked) := endingOf s t Implementing row entry
      let carried : Handoff :=
        { word, version := row.version, role := row.role, session := row.session, head := row.commit,
          verdict := row.verdict, summary := row.summary, body := row.report }
      st := moveOn st ti carried ended worked
  else if tells && pr.state == PullRequestOpen then
    st := tellPullRequestAtAnotherHead st t row.commit pr
  return st

/-- The current pull request event, changing only the two reads in serial release. -/
def todayRowEvent (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect := Id.run do
  if groupEvent s p then
    return pullRequestEvent s «at» p
  if !p.own then
    return (s, [])
  let st : Stepping := { s := { s with pullRequest := p.pullRequest }, effects := [], «at» }
  let (ti, found) := taskIndex s.tasks p.task
  if !found || standing (s.tasks.getD ti default) != Implementing then
    return (st.s, [])
  let t := s.tasks.getD ti default
  if t.state ≠ TaskRunning then
    return (st.s, [])
  return (todayRowRelease st ti p.tells).out

/-- The copy's `step` with `todayRowEvent` at every pull request event. -/
def todayRow (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventPullRequest then todayRowEvent s e.«at» e.pullRequest else step s e

/-! ## The routes and the controls -/

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

def builderStep : LineStep := { (default : LineStep) with phase := Implementing, role := "builder", claim := "b" }

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }

def testStep : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t" }

/-- `z` at place `place` of `line`, the read of its own head standing at `h1`, its own pull request open at `h2`;
`onMainFlag` is whether its passed head is on main. -/
def zAt (line : List LineStep) (place : Int64) (onMainFlag : Bool) : Task :=
  { (default : Task) with
    id := "z", line, «at» := place, state := TaskRunning,
    passedHead := "h1", joinedHead := "h1", joinedInputs := [{ key := "head:z", head := "h1" }],
    pullState := PullRequestOpen, pullHead := "h2", readComparedKnown := true, passedHeadOnMain := onMainFlag }

/-- Another open task, not started, which keeps the merge's gate shut. -/
def u0 : Task := { (default : Task) with id := "u", line := [testStep], state := TaskRunning }

def implRun : Run :=
  { (default : Run) with task := "z", place := 1, role := Implementer, claim := "i", entry := 1, given := true,
                         phase := Implementing }

def builderRun : Run :=
  { (default : Run) with task := "z", place := 2, role := "builder", claim := "b", entry := 1, given := true,
                         phase := Implementing }

/-- The implementer's row of place 1, completed at `h2`. -/
def implRow : Row :=
  { (default : Row) with task := "z", place := 1, role := Implementer, claim := "i", commit := "h2", completed := 100 }

/-- The builder's own row of place 2, completed at `h2`. -/
def builderRow : Row :=
  { (default : Row) with task := "z", place := 2, role := "builder", claim := "b", commit := "h2", completed := 120 }

def pullOf (state head : String) : PullRequest := { (default : PullRequest) with state, head, task := "z" }

/-- The state of `tasks` with the pull request `pr`, the rows `rows`, the runs `runs` and the one open run `run`. -/
def stateOf (tasks : List Task) (pr : PullRequest) (rows : List Row) (runs : List Run) (run : OpenRun) : State :=
  { (default : State) with
    attests := true, runningAgentsKnown := true, generation := 3, tasks, pullRequest := pr, runs,
    openRuns := [run], rows }

def builderLine : List LineStep := [implStep, builderStep, mergeStep]

def builderOpen : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "z", place := 2, role := "builder", claim := "b", entry := 1 }

def implOpen : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "z", place := 1, role := Implementer, claim := "i", entry := 1 }

/-- `z`'s own pull request's event, in the state `pr`. -/
def eventOf (pr : PullRequest) : Event :=
  { kind := EventPullRequest, «at» := 250, report := default, effect := 0, point := default,
    pullRequest := { (default : PullRequestEvent) with own := true, task := "z", pullRequest := pr } }

def atCommit : State :=
  stateOf [zAt builderLine 2 false] (pullOf PullRequestOpen "h2") [implRow] [implRun, builderRun] builderOpen

def closed : State :=
  stateOf [zAt builderLine 2 true, u0] (pullOf PullRequestClosed "h2") [implRow] [implRun, builderRun] builderOpen

def mergedElsewhere : State :=
  stateOf [zAt builderLine 2 false] (pullOf PullRequestMerged "h3") [implRow] [implRun, builderRun] builderOpen

/-- The refusal route: `z`'s own pull request closed at `h2`, its work not on main, so the plant ends the hold as a
refusal (`endHold`). -/
def closedOff : State :=
  stateOf [zAt builderLine 2 false] (pullOf PullRequestClosed "h2") [implRow] [implRun, builderRun] builderOpen

/-- The control of a route: `atCommit` with the builder's own row completed at `h2` too. -/
def ownRow : State :=
  stateOf [zAt builderLine 2 false] (pullOf PullRequestOpen "h2") [implRow, builderRow] [implRun, builderRun]
    builderOpen

/-- The control of the rule: `z` at the implementer's step of the plain line [implementer, merge]. -/
def implLine : State :=
  stateOf [zAt [implStep, mergeStep] 1 false] (pullOf PullRequestOpen "h2") [implRow] [implRun] implOpen

private def passedAtOwnHead : State :=
  { implLine with tasks := [{ implLine.tasks.getD 0 default with state := TaskPassed }] }

/-- The output where the event records the pull request and moves nothing. -/
def still (s : State) (pr : PullRequest) : State × List Effect := (recorded s (eventOf pr).pullRequest, [])

/-- The route at `s` and `pr`: `s` keeps `Inv`, no task waits for its attestation and the event meets its contract; the
plant moves `z` off the builder's step on the implementer's completion, so `z` stays at place 2 waiting for its
attestation, in `WorkNotStanding`; the copy records the pull request, moves nothing, and leaves no `WorkNotStanding`. -/
abbrev Route (s : State) (pr : PullRequest) : Prop :=
  Inv s ∧ (∀ t ∈ s.tasks, t.wait ≠ WaitAttestation) ∧ EventOK s (eventOf pr) ∧
    ((todayRow s (eventOf pr)).1.tasks.getD 0 default).wait = WaitAttestation ∧
    Close.WorkNotStanding (todayRow s (eventOf pr)).1 ∧
    step s (eventOf pr) = still s pr ∧
    ¬ Close.WorkNotStanding (step s (eventOf pr)).1

/-- **The routes**, each a `Route`: the open pull request at the implementer's commit, the close with `z`'s work on main,
and the merge at another head. -/
theorem routes :
    Route atCommit (pullOf PullRequestOpen "h2") ∧ Route closed (pullOf PullRequestClosed "h2") ∧
      Route mergedElsewhere (pullOf PullRequestMerged "h3") :=
  ⟨⟨by inv_dec (fun _ => 0), by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
     by decide +kernel, by decide +kernel⟩,
   ⟨by inv_dec (fun _ => 0), by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
     by decide +kernel, by decide +kernel⟩,
   ⟨by inv_dec (fun _ => 0), by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
     by decide +kernel, by decide +kernel⟩⟩

/-- **The refusal route.** From a state that keeps `Inv`, where the event meets its contract, the plant ends `z`'s hold
on the implementer's completion: `z` enters its place again, its pass raised. The copy records the pull request and moves
nothing. -/
theorem refusalRoute :
    Inv closedOff ∧ EventOK closedOff (eventOf (pullOf PullRequestClosed "h2")) ∧
      ((todayRow closedOff (eventOf (pullOf PullRequestClosed "h2"))).1.tasks.getD 0 default).pass = 1 ∧
      (todayRow closedOff (eventOf (pullOf PullRequestClosed "h2"))).1.tasks ≠ closedOff.tasks ∧
      step closedOff (eventOf (pullOf PullRequestClosed "h2")) = still closedOff (pullOf PullRequestClosed "h2") :=
  ⟨by inv_dec (fun _ => 0), by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩

/-- **The controls.** On the plain implementer's line the plant and the copy agree and move `z`: it waits at its merge's
gate, its implementer's run ended at `h2`. Where the builder's own row is completed at `h2` too, both move `z` to wait at
its gate, outside `WorkNotStanding`: the copy ends the builder's run on the builder's row (claim `b`), the plant on the
implementer's row (claim `i`). No route state keeps the loader's contract on lines, and the control of the rule does. -/
theorem controls :
    todayRow implLine (eventOf (pullOf PullRequestOpen "h2")) = step implLine (eventOf (pullOf PullRequestOpen "h2")) ∧
    ((step implLine (eventOf (pullOf PullRequestOpen "h2"))).1.tasks.getD 0 default).wait = WaitAttestation ∧
    (step implLine (eventOf (pullOf PullRequestOpen "h2"))).2.any (fun f => f.kind == EffectEndStep &&
      f.step.role == Implementer && f.step.claim == "i" && f.step.commit == "h2") = true ∧
    ((step ownRow (eventOf (pullOf PullRequestOpen "h2"))).1.tasks.getD 0 default).wait = WaitAttestation ∧
    ¬ Close.WorkNotStanding (step ownRow (eventOf (pullOf PullRequestOpen "h2"))).1 ∧
    (step ownRow (eventOf (pullOf PullRequestOpen "h2"))).2.any (fun f => f.kind == EffectEndStep &&
      f.step.role == "builder" && f.step.claim == "b") = true ∧
    ((todayRow ownRow (eventOf (pullOf PullRequestOpen "h2"))).1.tasks.getD 0 default).wait = WaitAttestation ∧
    (todayRow ownRow (eventOf (pullOf PullRequestOpen "h2"))).2.any (fun f => f.kind == EffectEndStep &&
      f.step.role == "builder" && f.step.claim == "i") = true ∧
    ImplementerSteps implLine ∧ ¬ ImplementerSteps atCommit ∧ ¬ ImplementerSteps closed ∧
    ¬ ImplementerSteps mergedElsewhere := by
  decide +kernel

/-- At the same matching head as the running control, a passed task only records its pull request. -/
theorem passed_does_not_move :
    let p := pullOf PullRequestOpen "h2"
    todayRow passedAtOwnHead (eventOf p) = still passedAtOwnHead p ∧
    step passedAtOwnHead (eventOf p) = still passedAtOwnHead p := by
  decide +kernel

/-! ## The refutations -/

/-- The plant's move on a route is a change of the tasks. -/
theorem moves {s : State} {pr : PullRequest}
    (h : ((todayRow s (eventOf pr)).1.tasks.getD 0 default).wait = WaitAttestation)
    (h0 : (s.tasks.getD 0 default).wait ≠ WaitAttestation) : (todayRow s (eventOf pr)).1.tasks ≠ s.tasks :=
  fun he => h0 (he ▸ h)

/-- The plant moves, or ends the hold of, `z` of `s` on a row that is not its own step's: `z`'s own row holds no
completion. -/
theorem refutes_on {s : State} {pr : PullRequest} (hn : namedTask s (eventOf pr).pullRequest = some 0)
    (hG : NamesNoGroup s (eventOf pr).pullRequest)
    (hJ : ¬ PullRequestRules.Judged (s.tasks.getD 0 default) (stepRow s (s.tasks.getD 0 default)))
    (hmv : (todayRow s (eventOf pr)).1.tasks ≠ s.tasks) : ¬ MovesOnOwnRow todayRow := by
  intro hm
  obtain ⟨ti, hti, hJ', -⟩ := hm s (eventOf pr) rfl hG hmv
  rw [hn] at hti
  obtain rfl := Option.some.inj hti
  exact hJ hJ'

/-- The plant moves `z` at the implementer's commit on the implementer's row. -/
theorem refutes_atCommit : ¬ MovesOnOwnRow todayRow :=
  refutes_on (s := atCommit) (pr := pullOf PullRequestOpen "h2") (by decide +kernel)
    (namesNoGroup_of_no_joins (by decide +kernel)) (by decide +kernel)
    (moves routes.1.2.2.2.1 (by decide +kernel))

/-- The plant ends `z`'s hold of a closed pull request as work on main on the implementer's row. -/
theorem refutes_closed : ¬ MovesOnOwnRow todayRow :=
  refutes_on (s := closed) (pr := pullOf PullRequestClosed "h2") (by decide +kernel)
    (namesNoGroup_of_no_joins (by decide +kernel)) (by decide +kernel)
    (moves routes.2.1.2.2.2.1 (by decide +kernel))

/-- The plant ends `z`'s hold of a pull request merged at another head as work on main on the implementer's row. -/
theorem refutes_mergedElsewhere : ¬ MovesOnOwnRow todayRow :=
  refutes_on (s := mergedElsewhere) (pr := pullOf PullRequestMerged "h3") (by decide +kernel)
    (namesNoGroup_of_no_joins (by decide +kernel)) (by decide +kernel)
    (moves routes.2.2.2.2.2.1 (by decide +kernel))

/-- The plant ends `z`'s hold of a pull request closed, its work not on main, as a refusal on the implementer's row. -/
theorem refutes_closedOff : ¬ MovesOnOwnRow todayRow :=
  refutes_on (s := closedOff) (pr := pullOf PullRequestClosed "h2") (by decide +kernel)
    (namesNoGroup_of_no_joins (by decide +kernel)) (by decide +kernel)
    refusalRoute.2.2.2.1

/-! ## Where the loader's contract on lines holds, the rule changes no answer -/

/-- Where every implementing step is the implementer's, the plant's event is the copy's. -/
theorem todayRowEvent_eq {s : State} (hS : ImplementerSteps s) («at» : Core.Time) (p : PullRequestEvent) :
    todayRowEvent s «at» p = pullRequestEvent s «at» p := by
  unfold todayRowEvent
  by_cases hG : groupEvent s p = true
  · simp only [hG, ↓reduceIte, Id.run_pure]
  unfold pullRequestEvent
  simp only [hG]
  cases hown : p.own
  · rfl
  · simp only [Id.run, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    rcases hti : taskIndex s.tasks p.task with ⟨ti, found⟩
    by_cases hc : (!found || standing (s.tasks.getD ti default) != Implementing) = true
    · simp only [hc, ↓reduceIte]
    · have hf : found = true := by cases found <;> simp_all
      have hI : standing (s.tasks.getD ti default) = Implementing := by
        cases h : standing (s.tasks.getD ti default) == Implementing <;> simp_all
      by_cases hnr : (s.tasks.getD ti default).state ≠ TaskRunning
      · have hnr' : ((s.tasks.getD ti default).state != TaskRunning) = true := bne_iff_ne.mpr hnr
        simp only [hc, Bool.false_eq_true, if_pos hnr, hnr', ↓reduceIte]
      have hR : (s.tasks.getD ti default).state = TaskRunning := Decidable.not_not.mp hnr
      have hnr' : ((s.tasks.getD ti default).state != TaskRunning) = false := by
        simp only [hR, bne_self_eq_false]
      have hT := (C5Frames.taskIndex_found (l := s.tasks) (id := p.task) (by rw [hti]; exact hf)).2.1
      rw [hti] at hT
      have hstep : (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).2 = true ∧
          (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).1.phase = Implementing := by
        unfold standing at hI
        simp only [hR, beq_self_eq_true, Bool.true_or, ↓reduceIte] at hI
        rcases hs : stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at» with ⟨line, ok⟩
        cases ok <;> simp_all [Admitted, Implementing]
      obtain ⟨hs, hp⟩ := hstep
      have hr : (stepAt (s.tasks.getD ti default) (s.tasks.getD ti default).«at»).1.role = Implementer :=
        hS _ hT _ (mem_of_stepAt_implementing hp) hp
      have hrow := stepRow_implementer hS hT hs hp
      have hplace : (rowAt s.rows (s.tasks.getD ti default).id
          (rolePlace (s.tasks.getD ti default) Implementer) Implementer).place = (s.tasks.getD ti default).«at» := by
        rw [← hrow]
        exact (rowAt_key _ _ _ _).2.1
      have hRecorded : stepRow { s with pullRequest := p.pullRequest } (s.tasks.getD ti default) =
          rowAt s.rows (s.tasks.getD ti default).id (rolePlace (s.tasks.getD ti default) Implementer) Implementer := hrow
      let st : Stepping := { s := { s with pullRequest := p.pullRequest }, effects := [], «at» }
      have hRelease : todayRowRelease st ti p.tells = releaseImplementation st ti p.tells := by
        unfold todayRowRelease releaseImplementation
        dsimp only [st]
        simp only [hRecorded, hplace, hr]
      simp only [hc, Bool.false_eq_true, if_neg hnr, hnr', ↓reduceIte]
      exact congrArg Stepping.out hRelease

/-- **Where every implementing step is the implementer's, the plant and the copy agree at every event.** -/
theorem agrees_where_implementer_steps (s : State) (e : Event) (hS : ImplementerSteps s) : todayRow s e = step s e := by
  unfold todayRow
  by_cases hk : e.kind = EventPullRequest
  · have hstep : step s e = pullRequestEvent s e.«at» e.pullRequest := by
      simp [step, hk, EventReport, EventDelivered, EventPullRequest]
    rw [ite_eq_left hk, hstep, todayRowEvent_eq hS]
  · rw [ite_eq_right hk]

/-- info: 'Workflow.Faults.PullRequestOwnRow.routes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms routes
/-- info: 'Workflow.Faults.PullRequestOwnRow.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.PullRequestOwnRow.passed_does_not_move' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms passed_does_not_move
/-- info: 'Workflow.Faults.PullRequestOwnRow.refutes_atCommit' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_atCommit
/-- info: 'Workflow.Faults.PullRequestOwnRow.refutes_closed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_closed
/--
info: 'Workflow.Faults.PullRequestOwnRow.refutes_mergedElsewhere' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_mergedElsewhere
/--
info: 'Workflow.Faults.PullRequestOwnRow.agrees_where_implementer_steps' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms agrees_where_implementer_steps
/-- info: 'Workflow.Faults.PullRequestOwnRow.refusalRoute' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refusalRoute
/-- info: 'Workflow.Faults.PullRequestOwnRow.refutes_closedOff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_closedOff

end Workflow.Faults.PullRequestOwnRow
