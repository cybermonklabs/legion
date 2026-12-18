import Cores.Workflow.PullRequestRules

/-!
# PullRequestOwnRow: a pull request event that moves a task on a row that is not its own step's

LEGION's rule of 2026-12-18 03:02Z (#10082): a pull request event reads the row of the task's own current step,
`stepRow`, as the settle of the attestations does, and moves the task only on that row. The copy at c777f042 read the
implementer role's row at rolePlace(T, implementer) (`Step.lean:513` at c777f042, `held.go:20` at
`origin/infra-3570/daemon-cutover` 3b148a7a). Two shapes moved a task on that row:

- `noStepCase` (HoldsRemoval's `Counter2`, the hold of guarantee 5): task `a` stands at the implementing step of the
  role `coder`, its last step before the merge. rolePlace(a, implementer) is 0, so the row read is the implementer's
  row of no step, (a, 0, implementer), completed at `h1`. The event at `h1` moved `a` on it to the shut gate, where it
  waits for an attestation while its own row (a, 1, coder) does not exist, so no settle moves it.
- `elsewhereCase`: task `a` stands at the coder's step 2, and the implementer's step 1 is elsewhere on its line.
  rolePlace(a, implementer) is 1, so the coder's step moved on the implementer's row (a, 1, implementer).

`todayRow` plants the copy at c777f042. `elsewhereRow` plants the second shape alone: the implementer's row is read
only where the task stands at another role's step and its line holds an implementer's step, and the step's own row
otherwise, so a change that mends only the row of no step still fails. `pull_request_moves_on_own_row`
(`MovesOnOwnRow`) refutes each on its own case (`refutes_today`, `refutes_elsewhere`). `controls` shows each plant
moves its case where the copy moves nothing, that `elsewhereRow` agrees with the copy on `noStepCase`, and that both
plants agree with the copy at an implementer's step. `table` holds the copy's cases, checked by the kernel.
-/

namespace Workflow.Faults.PullRequestOwnRow

open Workflow PullRequestRules

/-! ## The plants -/

/-- The copy's `pullRequestEvent` at c777f042: the implementer role's row at rolePlace(t, implementer), and the
implementer's run at that row's place. -/
def todayRowEvent (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect := Id.run do
  if !p.own then
    return (s, [])
  let mut st : Stepping := { s, effects := [], «at» }
  st := { st with s.pullRequest := p.pullRequest }
  let (ti, found) := taskIndex s.tasks p.task
  if !found || standing (s.tasks.getD ti default) != Implementing then
    return (st.s, [])
  let t := s.tasks.getD ti default
  if onMain t && stepsPassed t then
    return (st.s, [])
  let row := rowAt s.rows t.id (rolePlace t Implementer) Implementer
  if row.commit == "" && row.record == "" then
    return (st.s, [])
  let pr := p.pullRequest
  if row.commit == pr.head then
    if !s.lingers && letsImplementationMove pr then
      let (word, _) := handoffOf Implementing
      st := { st with s.movedAt := «at» }
      let (entry, _) := entryRun s.runs t.id row.place Implementer
      let (ended, worked) := endingOf s t Implementing row entry
      st := moveOn st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                           verdict := row.verdict, summary := row.summary, body := row.report } ended worked
  else if p.tells && pr.state == PullRequestOpen then
    st := tellPullRequestAtAnotherHead st t row.commit pr
  return (st.s, st.effects)

/-- The second shape alone: the copy's `pullRequestEvent`, reading the implementer's row and run where `t` stands at
a step of another role and its line holds an implementer's step (rolePlace(t, implementer) is not 0), and the step's
own row and run otherwise. -/
def elsewhereRowEvent (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect := Id.run do
  if !p.own then
    return (s, [])
  let mut st : Stepping := { s, effects := [], «at» }
  st := { st with s.pullRequest := p.pullRequest }
  let (ti, found) := taskIndex s.tasks p.task
  if !found || standing (s.tasks.getD ti default) != Implementing then
    return (st.s, [])
  let t := s.tasks.getD ti default
  if onMain t && stepsPassed t then
    return (st.s, [])
  let elsewhere := (stepAt t t.«at»).1.role != Implementer && rolePlace t Implementer != 0
  let row := if elsewhere then rowAt s.rows t.id (rolePlace t Implementer) Implementer else stepRow s t
  if row.commit == "" && row.record == "" then
    return (st.s, [])
  let pr := p.pullRequest
  if row.commit == pr.head then
    if !s.lingers && letsImplementationMove pr then
      let (word, _) := handoffOf Implementing
      st := { st with s.movedAt := «at» }
      let (entry, _) := if elsewhere then entryRun s.runs t.id row.place Implementer
        else entryRun s.runs t.id t.«at» (stepAt t t.«at»).1.role
      let (ended, worked) := endingOf s t Implementing row entry
      st := moveOn st ti { word, version := row.version, role := row.role, session := row.session, head := row.commit,
                           verdict := row.verdict, summary := row.summary, body := row.report } ended worked
  else if p.tells && pr.state == PullRequestOpen then
    st := tellPullRequestAtAnotherHead st t row.commit pr
  return (st.s, st.effects)

/-- The copy's `step` with `todayRowEvent` at every pull request event. -/
def todayRow (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventPullRequest then todayRowEvent s e.«at» e.pullRequest else step s e

/-- The copy's `step` with `elsewhereRowEvent` at every pull request event. -/
def elsewhereRow (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventPullRequest then elsewhereRowEvent s e.«at» e.pullRequest else step s e

/-! ## The cases -/

def stepCode : LineStep :=
  { (default : LineStep) with phase := Implementing, role := "coder", claim := "cc", implements := true }
def stepImpl : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "ci", implements := true }
def stepM : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "cm" }

/-- Task `a`, running at `place` of `line`, waiting for nothing. -/
def task (line : List LineStep) (place : Int64) : Task :=
  { (default : Task) with id := "a", line, «at» := place, state := TaskRunning }

/-- An attesting plan of task `a` at `place` of `line`, with the rows `rows` and the runs `runs`. -/
def at_ (line : List LineStep) (place : Int64) (rows : List Row) (runs : List Run := []) : State :=
  { (default : State) with issue := "LEG-1", generation := 1, attests := true, tasks := [task line place], rows, runs }

/-- `role`'s row of task `a` at `place`, completed at `h1`, its summary `role`. -/
def doneRow (place : Int64) (role : String) : Row :=
  { (default : Row) with task := "a", place, role, commit := "h1", completed := 3, summary := role }

/-- `role`'s run of task `a` at `place`, entry 2. -/
def ran (place : Int64) (role claim : String) : Run :=
  { (default : Run) with task := "a", place, role, claim, entry := 2, given := true }

/-- HoldsRemoval's `Counter2.sD`: `a` at the coder's step 1 of [coder, merger], the implementer's row of no step
(a, 0, implementer) completed at `h1`, no row of `a`'s own step. -/
def noStepCase : State :=
  at_ [stepCode, stepM] 1
    [{ (default : Row) with task := "a", place := 0, role := Implementer, commit := "h1", completed := 3 }]

/-- `a` at the coder's step 2 of [implementer, coder, merger]; the implementer's row (a, 1, implementer) completed at
`h1`, no row of `a`'s own step. -/
def elsewhereCase : State := at_ [stepImpl, stepCode, stepM] 2 [doneRow 1 Implementer] [ran 1 Implementer "ci"]

/-- `a` at the coder's step 1 of [coder, merger], its own row (a, 1, coder) completed at `h1`, the coder's run at 1. -/
def ownCase : State := at_ [stepCode, stepM] 1 [doneRow 1 "coder"] [ran 1 "coder" "cc"]

/-- `ownCase` with the implementer's row of no step beside `a`'s own row. -/
def bothCase : State := at_ [stepCode, stepM] 1 [doneRow 0 Implementer, doneRow 1 "coder"] [ran 1 "coder" "cc"]

/-- `a` at the implementer's step 1 of [implementer, merger], its own row completed at `h1`, the implementer's run. -/
def implCase : State := at_ [stepImpl, stepM] 1 [doneRow 1 Implementer] [ran 1 Implementer "ci"]

/-- `a` at the implementer's step 1, only the implementer's row of no step (a, 0, implementer) completed at `h1`. -/
def implNoStepCase : State := at_ [stepImpl, stepM] 1 [doneRow 0 Implementer]

/-- `a` at the coder's step 1, only the coder's row of no step (a, 0, coder) completed at `h1`. -/
def coderNoStepCase : State := at_ [stepCode, stepM] 1 [doneRow 0 "coder"]

/-- `a`'s own pull request, open at `h1`, as `Counter2.eD`. -/
def prEvent : Event :=
  NewPullRequest 5 { task := "a", own := true, tells := false,
                     pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h1" } }

/-- The output where the event records the pull request and moves nothing. -/
def still (s : State) : State × List Effect := (PullRequestRules.recorded s prEvent.pullRequest, [])

/-! ## The copy's table -/

/-- The copy's cases, by the kernel:

- the coder's step: on the implementer's row of no step (today's read, `noStepCase`) and on the implementer's row of
  another place (`elsewhereCase`), no move; on its own completed row, a move (`ownCase`, and `bothCase` where the
  implementer's row of no step is kept too): `a` waits at the gate, the report carried is the coder's row's, and the
  run that ends is the coder's, at entry 2;
- the implementer's step: unchanged, the copy's output equals today's, and `a` moves;
- a row of no step alone, the implementer's at its step or the coder's at its step: no move. -/
theorem table :
    step noStepCase prEvent = still noStepCase ∧
    step elsewhereCase prEvent = still elsewhereCase ∧
    step ownCase prEvent = moved ownCase 5 prEvent.pullRequest 0 (ownCase.tasks.getD 0 default)
      (doneRow 1 "coder") ∧
    (step ownCase prEvent).1.tasks.map (·.wait) = [WaitAttestation] ∧
    (step ownCase prEvent).2.any (fun f => f.kind == EffectEndStep && f.step.role == "coder" && f.step.entry == 2) ∧
    step bothCase prEvent = moved bothCase 5 prEvent.pullRequest 0 (bothCase.tasks.getD 0 default)
      (doneRow 1 "coder") ∧
    step implCase prEvent = todayRow implCase prEvent ∧
    (step implCase prEvent).1.tasks ≠ implCase.tasks ∧
    step implNoStepCase prEvent = still implNoStepCase ∧
    step coderNoStepCase prEvent = still coderNoStepCase := by
  decide +kernel

/-! ## The controls and the refutations -/

/-- Each plant moves its own case where the copy moves nothing: today's read moves `a` of `noStepCase` into the
attestation wait (and `a` of `elsewhereCase`), `elsewhereRow` moves `a` of `elsewhereCase`. `elsewhereRow` agrees with
the copy on `noStepCase`, and both plants agree with the copy at an implementer's step, where `a` moves. -/
theorem controls :
    (todayRow noStepCase prEvent).1.tasks ≠ noStepCase.tasks ∧
    (todayRow noStepCase prEvent).1.tasks.map (·.wait) = [WaitAttestation] ∧
    (todayRow elsewhereCase prEvent).1.tasks ≠ elsewhereCase.tasks ∧
    (elsewhereRow elsewhereCase prEvent).1.tasks ≠ elsewhereCase.tasks ∧
    (step noStepCase prEvent).1.tasks = noStepCase.tasks ∧
    (step elsewhereCase prEvent).1.tasks = elsewhereCase.tasks ∧
    elsewhereRow noStepCase prEvent = step noStepCase prEvent ∧
    todayRow implCase prEvent = step implCase prEvent ∧
    elsewhereRow implCase prEvent = step implCase prEvent ∧
    (step implCase prEvent).1.tasks ≠ implCase.tasks := by
  decide +kernel

/-- Today's read moves `a` of `noStepCase` on the implementer's row of no step, which is not the row of `a`'s step. -/
theorem refutes_today : ¬ MovesOnOwnRow todayRow := by
  intro h
  obtain ⟨ti, hn, hJ, -⟩ := h noStepCase prEvent rfl controls.1
  rw [show namedTask noStepCase prEvent.pullRequest = some 0 by decide +kernel] at hn
  obtain rfl := Option.some.inj hn
  exact absurd hJ (by decide +kernel)

/-- The second shape alone moves `a` of `elsewhereCase` on the implementer's row of place 1, which is not the row of
`a`'s step at place 2. -/
theorem refutes_elsewhere : ¬ MovesOnOwnRow elsewhereRow := by
  intro h
  obtain ⟨ti, hn, hJ, -⟩ := h elsewhereCase prEvent rfl controls.2.2.2.1
  rw [show namedTask elsewhereCase prEvent.pullRequest = some 0 by decide +kernel] at hn
  obtain rfl := Option.some.inj hn
  exact absurd hJ (by decide +kernel)

/-- info: 'Workflow.Faults.PullRequestOwnRow.table' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms table
/-- info: 'Workflow.Faults.PullRequestOwnRow.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.PullRequestOwnRow.refutes_today' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_today
/-- info: 'Workflow.Faults.PullRequestOwnRow.refutes_elsewhere' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_elsewhere

end Workflow.Faults.PullRequestOwnRow
