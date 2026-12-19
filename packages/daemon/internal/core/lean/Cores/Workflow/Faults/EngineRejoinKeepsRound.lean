import Cores.Workflow.EngineRejoinRound

/-!
# EngineRejoinKeepsRound: the engine's rejoin without the clear of the round it enters (INFRA-6532, #10082)

The plant: the review handler's rejoin of an attester whose own work is on main (`engineRejoinAttester`, LEGION
2026-12-19 01:28:29Z) without the clear of the round of the step it enters (`keptRoundRejoin`), which LEGION's ruling of
2026-12-19 11:30:16Z and its ruling (A) of 12:50:38Z ask of every rejoin (`RejoinRound.RejoinClears`;
`EngineRejoinRound.engineRejoin_clears`). The state is the handler's case 9 just before its rejoin (`preRejoin`;
`preRejoin_rejoins`: the engine's rejoin of it is the handler's own write on `ReviewHandler.mergedReviewing`): `m`'s
reviewer requested changes at `m1`, which failed `a` and returned it, and `m`'s own work is on main. Then `a` passes
again at `a2`, `m`'s join ends at `a2`, and its reviewer, on the new join (entry 2), completes at `m1` with no new
decision (`newReport`):

- `fires_row`: the plant leaves the request for changes on `m`'s reviewer's row; the engine's rejoin clears it.
- `fires`: on the plant's rejoin that request for changes still fails `m`'s step, whose work is on main, so the core
  refuses the new join's report (`FAILED_INPUTS_ON_MAIN`) and records nothing; on the engine's rejoin the report is
  taken and `a` stays passed.
- `refutes`: `RejoinClears` refuses the plant.
-/

namespace Workflow.Faults.EngineRejoinKeepsRound

open Workflow SettleAttest RejoinRound ReviewHandler

/-- The engine's rejoin without the clear of the round it enters. -/
def keptRoundRejoin (st : Stepping) (ti : Nat) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  let place := firstAttesting t
  let (step, ok) := stepAt t place
  if implements t || !ok then
    return engineWait st ti
  let «from» := engineStanding t
  let st := { st with s.tasks := putTask st.s.tasks ti (SettleAttest.Rejoined t) }
  let st := engineTell st { (default : Effect) with
    kind := EffectJoin
    join := { task := t.id, attempt := t.joinAttempt + 1, role := step.role, place, phase := step.phase, «from»,
              reason := rejoinReason } }
  return arrived st

/-- The review handler's case 9 just before its rejoin: its write on the route (`ReviewHandler.routeWrite`, where `m`'s
own pull request is open and `m` waits for its attestation) with `m` as on `mergedReviewing`, its own work on main,
waiting for nothing: the handler waits a task only where it does not rejoin it, and nothing else of its write reads
`m`'s own pull request. -/
def preRejoin : Stepping :=
  { s := { routeWrite.1 with
           tasks := [routeWrite.1.tasks.getD 0 default, { reviewer with pullState := PullRequestMerged }] },
    effects := [], «at» := 200 }

/-- `preRejoin` is the state case 9's rejoin reads: the engine's rejoin of `m` there is the handler's own write. -/
theorem preRejoin_rejoins :
    (engineRejoinAttester preRejoin 1).s = (Workflow.reviewHandler mergedReviewing 200 changesRequested).1 := by
  decide +kernel

/-- `a`'s next pass, at `a2`, as its implementer's completion and the read of its own head write it. -/
def passAgain (s : State) : State :=
  let a : Task :=
    { s.tasks.getD 0 default with
      «at» := 1, state := TaskPassed, wait := "", passedHead := "a2", joinedHead := "a2",
      joinedInputs := [{ key := "head:a", head := "a2" }], pullHead := "a2" }
  { s with tasks := s.tasks.set 0 a }

/-- `m`'s join ends at `a2` on its own head `m1`, and its reviewer starts on the new join, entry 2. -/
def joinEnds (s : State) : State :=
  { s with
    tasks := s.tasks.set 1 { s.tasks.getD 1 default with
      wait := "", joinedHead := "m1", joinedInputs := [{ key := "a", head := "a2" }] },
    runs := s.runs ++ [{ (default : Run) with task := "m", place := 1, role := Reviewer, claim := "LEG-9/reviewer",
                                               entry := 2, movedBack := true, given := true }] }

/-- `m`'s reviewer's report on the new join, at `m1`, bringing no decision of its own. -/
def newReport : Report :=
  { (default : Report) with key := "m-review-2", claim := "LEG-9/reviewer", role := Reviewer, task := "m",
                            generation := 2, serving := 2, entry := 2, commit := "m1", summary := "review",
                            body := "{\"review\":2}", record := "m-review-2", version := 2, session := "s-rev" }

/-- The report's step after the engine's rejoin. -/
def afterClear : State × List Effect :=
  step (joinEnds (passAgain (engineRejoinAttester preRejoin 1).s)) (NewReport 300 newReport)

/-- The report's step after the plant's rejoin. -/
def afterKept : State × List Effect :=
  step (joinEnds (passAgain (keptRoundRejoin preRejoin 1).s)) (NewReport 300 newReport)

/-- The plant leaves the handler's request for changes on `m`'s reviewer's row; the engine's rejoin clears it, its
review history kept. -/
theorem fires_row :
    (rowAt (keptRoundRejoin preRejoin 1).s.rows "m" 1 Reviewer).decision.state = DecisionChangesRequested ∧
    (rowAt (engineRejoinAttester preRejoin 1).s.rows "m" 1 Reviewer).decision = default ∧
    (rowAt (engineRejoinAttester preRejoin 1).s.rows "m" 1 Reviewer).reviews =
      [{ claim := "LEG-9/reviewer", head := "m1", entry := 1 }] := by
  decide +kernel

/-- `m`'s reviewer completes on the new join with no new decision. On the plant's rejoin the request for changes from
before it fails `m`'s step, whose work is on main: the core refuses the report and records nothing on `m`'s row. On the
engine's rejoin the report is taken at `m1` and `a` stays passed. -/
theorem fires :
    afterKept.2.map (·.refuse.code) = ["FAILED_INPUTS_ON_MAIN"] ∧
    (rowAt afterKept.1.rows "m" 1 Reviewer).completed = 0 ∧
    (rowAt afterClear.1.rows "m" 1 Reviewer).completed = 300 ∧
    (rowAt afterClear.1.rows "m" 1 Reviewer).commit = "m1" ∧
    (afterClear.1.tasks.getD 0 default).state = TaskPassed := by
  decide +kernel

/-- CLOSED: `RejoinClears` refuses the plant: its rejoin of `m` keeps the request for changes on its reviewer's row. -/
theorem refutes : ¬ RejoinClears keptRoundRejoin := by
  intro h
  have h1 := h preRejoin 1 (by decide +kernel) (by decide +kernel)
  dsimp only at h1
  exact absurd h1.2.2.1 (by decide +kernel)

/-- Control: where the step the rejoin enters holds no row and no linked pull request holds a decision, the plant's
rejoin and the engine's write the same state: they differ in the round's clear alone. -/
theorem control :
    (keptRoundRejoin { preRejoin with s.rows := [] } 1).s =
      (engineRejoinAttester { preRejoin with s.rows := [] } 1).s := by
  decide +kernel

end Workflow.Faults.EngineRejoinKeepsRound

/-- info: 'Workflow.Faults.EngineRejoinKeepsRound.preRejoin_rejoins' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Faults.EngineRejoinKeepsRound.preRejoin_rejoins
/-- info: 'Workflow.Faults.EngineRejoinKeepsRound.fires_row' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Faults.EngineRejoinKeepsRound.fires_row
/-- info: 'Workflow.Faults.EngineRejoinKeepsRound.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Faults.EngineRejoinKeepsRound.fires
/-- info: 'Workflow.Faults.EngineRejoinKeepsRound.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Faults.EngineRejoinKeepsRound.refutes
/-- info: 'Workflow.Faults.EngineRejoinKeepsRound.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Faults.EngineRejoinKeepsRound.control
