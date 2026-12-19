import Cores.Workflow.NoPhaseFinished

/-!
# PhaseFinishedTold: the move of 383d1656, which told the owner that the step it left finished

The definitions below are 383d1656's, the copy before INFRA-8378 R1: `endingOf` names the step a move leaves as the
phase-finished notice to the owner, and `tellEnded` tells it wherever it has a kind: after the entry's owed task
(`enterReady`), after a held start (`enter`'s busy branch, `holdRetro`), at the merge taken at the move (`takeMerge`),
in place of the owner-step notice at the acceptance (`enter`), and at the move past the last place (`moveOn`). Every
function a move calls and 383d1656 wrote otherwise is planted as it was; the rest is the copy's.

On issue L-7 (`NoPhaseFinished.Witness`), the planner's move of task `a` from place 1 and the implementer's move into
the acceptance from place 2:

- `fires`: today's move tells the phase-finished notice in both moves, where the copy tells nothing on the first and
  the owner-step notice on the second.
- `refutes`: `MoveTellsNoPhaseFinished` refuses today's `moveOn`; `refutes_accepting`: `AcceptingMoveTellsOwnerStep`
  refuses it.
- `control` and `control_accepting`: the copy's `moveOn` meets both. `control_here` reads the same moves: the copy and
  today's move both owe the implementer its task carrying the step's handoff, and both end the planner's run and the
  implementer's with the step's record.
-/

namespace Workflow.Faults.PhaseFinishedTold

open Workflow Workflow.NoPhaseFinished Workflow.NoPhaseFinished.Witness

/-- 383d1656's kind of the phase-finished notice (`Types.lean`). -/
def NoticePhaseFinished : String := "phase-finished"

/-- 383d1656's `tellEnded`: the notice of the step the move left, wherever it has a kind. -/
def tellEnded (st : Stepping) (ended : Notice) : Stepping :=
  if ended.kind != "" then (emit st { (default : Effect) with kind := EffectNotice, notice := ended }).2
  else st

/-- 383d1656's `endingOf`: the step a move leaves, as the phase-finished notice to the owner, and the end of its run. -/
def endingOf (s : State) (t : Task) (stands : Phase) (row : Row) (entry : Run) : Notice × StepRecord := Id.run do
  let (ending, _) := stepAt t t.«at»
  let ended : Notice := { (default : Notice) with
    to := s.owner, kind := NoticePhaseFinished, task := t.id, place := t.«at», role := ending.role, phase := stands,
    summary := row.summary, verdict := row.verdict }
  let mut endCommit := row.commit
  if stands == Reviewing && row.decision.state != "" then
    endCommit := row.decision.head
  return (ended, { (default : StepRecord) with
    task := t.id, place := t.«at», role := ending.role, claim := row.claim, entry := entry.entry, record := row.record,
    commit := endCommit })

/-- 383d1656's `takeMerge`, which told the step the move left. -/
def takeMerge (st : Stepping) (t : Task) (step : LineStep) (claim : String) (ended : Notice) : Stepping := Id.run do
  let (entry, ran) := entryRun st.s.runs t.id t.«at» step.role
  let (ti, _) := taskIndex st.s.tasks t.id
  let mut st := { st with s.mergerOwed := ran && entry.given,
                          s.tasks := putTask st.s.tasks ti { t with state := TaskVerifying } }
  st := tellEnded st ended
  return (emit st { (default : Effect) with
    kind := EffectTakeMerge
    step := { (default : StepRecord) with task := t.id, place := t.«at», role := step.role, claim }
    merge := { repo := st.s.pullRequest.repo, number := st.s.pullRequest.number } }).2

/-- 383d1656's `enterReady`, which told the step the move left after the owed task. -/
def enterReady (st : Stepping) (t : Task) (step : LineStep) (claim : String) (movedBack : Bool)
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
  if step.phase == Merging && takesMergeAtMove st.s then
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

/-- 383d1656's `holdRetro`, which told the step the move left before the retro's hold. -/
def holdRetro (st : Stepping) (ti : Nat) (t : Task) (hold : RetroHold) (ended : Notice) : Stepping := Id.run do
  let mut st := st
  let mut t := { t with state := TaskHeldForChildren }
  let tells := !t.retroHeldTold.contains hold.code
  if tells then
    t := { t with retroHeldTold := sortStrings (t.retroHeldTold ++ [hold.code]) }
  st := { st with s.tasks := putTask st.s.tasks ti t }
  st := tellEnded st ended
  if tells then
    st := (emit st { (default : Effect) with
      kind := EffectNotice
      notice := { (default : Notice) with
        to := st.s.owner, kind := NoticeRetroHeld, task := t.id, place := t.«at», role := Implementer, phase := Retro,
        why := retroHeldWords st.s.issue hold } }).2
  return st

/-- 383d1656's `holdsStart`, calling its `holdRetro`. -/
def holdsStart (st : Stepping) (t : Task) (movedBack : Bool) (carried : Handoff) (ended : Notice) :
    Bool × Stepping := Id.run do
  let (ti, _) := taskIndex st.s.tasks t.id
  let (hold, ok) := retroHoldOf st.s t
  if ok then
    return (true, holdRetro st ti t hold ended)
  if childrenHold st t ended.phase then
    return (true, awaitChildren st ti t movedBack carried ended)
  let mut st := st
  if (heldBefore t).2 && t.retroHeldTold != [] then
    st := { st with s.tasks := putTask st.s.tasks ti { t with retroHeldTold := [] } }
  return (false, st)

/-- 383d1656's `enter`: the step the move left told at the acceptance (no owner-step notice) and after a held start. -/
def enter (st : Stepping) (t : Task) (movedBack : Bool) (carried : Handoff) (reason : String) (ended : Notice) :
    Stepping := Id.run do
  let st := forgetRunningAgent st t.id
  let (holds, st) := holdsStart st t movedBack carried ended
  if holds then return rememberHeldRetroAgent st t.id
  let mut st := st
  let t := st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default
  let step := (stepAt t t.«at»).1
  let claim := claimOf st.s t t.«at»
  if step.phase == Accepting then
    st := { st with s.runs := putRun st.s.runs { (default : Run) with task := t.id, place := t.«at», role := step.role, claim } }
    return tellEnded st ended
  if agentBusy st.s t step claim then
    let (row, stands) := enteredRow st.s t step
    if stands then st := { st with s.rows := putRow st.s.rows row }
    st := mootOwed st (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded
    st := waitAgent st t step { (default : Owe) with claim, movedBack, report := carried, reason } st.«at»
    return tellEnded st ended
  return enterReady st t step claim movedBack carried reason ended false default

/-- 383d1656's `moveOn`: its `enter`, and the step the move left told at the move past the last place. -/
def moveOn (st : Stepping) (ti : Nat) (carried : Handoff) (ended : Notice) (worked : StepRecord) : Stepping := Id.run do
  let worked := if worked.result == "" then { worked with result := ResultPassed } else worked
  let waited := (st.s.tasks.getD ti default).wait == WaitAttestation
  let (held, st) := passAttested st ti
  if held then
    if !waited then
      return (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
    return st
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  if t.«at» + 1 > Int64.ofNat t.line.length then
    t := { t with state := doneState st.s t }
    st := forgetRunningAgent st t.id
    st := { st with s.tasks := putTask st.s.tasks ti t }
    st := tellEnded st ended
  else
    t := { t with «at» := t.«at» + 1 }
    st := { st with s.tasks := putTask st.s.tasks ti t }
    st := enter st t false carried "" ended
  st := (emit st { (default : Effect) with kind := EffectEndStep, step := worked }).2
  return st

/-- The step the planner's move leaves, as 383d1656's `endingOf` names it. -/
def todayPlanned : Notice × StepRecord :=
  endingOf (placed 1).s ((placed 1).s.tasks.getD 0 default) Planning (row 1 Planner "p") (entry 1 Planner "p")

/-- The step the implementer's move leaves, as 383d1656's `endingOf` names it. -/
def todayImplemented : Notice × StepRecord :=
  endingOf (placed 2).s ((placed 2).s.tasks.getD 0 default) Implementing (row 2 Implementer "i")
    (entry 2 Implementer "i")

/-- The fault fires on both moves: today's move tells the owner that the step finished, where the copy tells nothing on
the planner's move and the owner-step notice on the implementer's move into the acceptance. -/
theorem fires :
    (Workflow.moveOn (placed 1) 0 handoff planned.1 planned.2).effects.map (·.notice.kind) = ["", "", ""] ∧
    (moveOn (placed 1) 0 handoff todayPlanned.1 todayPlanned.2).effects.map (·.notice.kind) =
      ["", "", "phase-finished", ""] ∧
    (Workflow.moveOn (placed 2) 0 handoff implemented.1 implemented.2).effects.map (·.notice.kind) =
      [NoticeOwnerStep, ""] ∧
    (moveOn (placed 2) 0 handoff todayImplemented.1 todayImplemented.2).effects.map (·.notice.kind) =
      ["phase-finished", ""] := by
  decide +kernel

/-- CLOSED: `MoveTellsNoPhaseFinished` (INFRA-8378 R1 over a move) refuses today's move. -/
theorem refutes : ¬ MoveTellsNoPhaseFinished moveOn := by
  intro h
  have hs := h (placed 1) 0 handoff todayPlanned.1 todayPlanned.2 Silent.nil
  have hany : ((moveOn (placed 1) 0 handoff todayPlanned.1 todayPlanned.2).effects.any
      (fun f => f.notice.kind == "phase-finished")) = true := by
    decide +kernel
  obtain ⟨f, hf, hk⟩ := List.any_eq_true.mp hany
  exact hs f hf (beq_iff_eq.mp hk)

/-- The implementer's move of `a` from place 2 into its acceptance holds no start. -/
theorem accepting_move : AcceptingMove (placed 2) 0 todayImplemented.1 :=
  ⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩

/-- CLOSED: `AcceptingMoveTellsOwnerStep` (INFRA-8378 R1 at the acceptance) refuses today's move. -/
theorem refutes_accepting : ¬ AcceptingMoveTellsOwnerStep moveOn := by
  intro h
  have he := h (placed 2) 0 handoff todayImplemented.1 todayImplemented.2 accepting_move
  have hm := congrArg (List.map (·.notice.kind)) he
  revert hm
  decide +kernel

/-- The control: the copy's move meets `MoveTellsNoPhaseFinished`. -/
theorem control : MoveTellsNoPhaseFinished Workflow.moveOn := move_tells_no_phase_finished

/-- The control: the copy's move meets `AcceptingMoveTellsOwnerStep`. -/
theorem control_accepting : AcceptingMoveTellsOwnerStep Workflow.moveOn := accepting_tells_one_owner_step.2

/-- The control on the same moves: the copy and today's move both owe the implementer its task carrying the step's
handoff, and both end the planner's run and the implementer's with the step's record. -/
theorem control_here :
    ((Workflow.moveOn (placed 1) 0 handoff planned.1 planned.2).effects.filter (·.kind == EffectOweTask)).map
      (fun f => (f.owe.role, f.owe.report)) = [(Implementer, handoff)] ∧
    ((moveOn (placed 1) 0 handoff todayPlanned.1 todayPlanned.2).effects.filter (·.kind == EffectOweTask)).map
      (fun f => (f.owe.role, f.owe.report)) = [(Implementer, handoff)] ∧
    ((Workflow.moveOn (placed 1) 0 handoff planned.1 planned.2).effects.filter (·.kind == EffectEndStep)).map
      (fun f => (f.step.role, f.step.record)) = [(Planner, "rec")] ∧
    ((moveOn (placed 1) 0 handoff todayPlanned.1 todayPlanned.2).effects.filter (·.kind == EffectEndStep)).map
      (fun f => (f.step.role, f.step.record)) = [(Planner, "rec")] ∧
    ((Workflow.moveOn (placed 2) 0 handoff implemented.1 implemented.2).effects.filter (·.kind == EffectEndStep)).map
      (fun f => (f.step.role, f.step.record)) = [(Implementer, "rec")] ∧
    ((moveOn (placed 2) 0 handoff todayImplemented.1 todayImplemented.2).effects.filter
      (·.kind == EffectEndStep)).map (fun f => (f.step.role, f.step.record)) = [(Implementer, "rec")] := by
  decide +kernel

/-- info: 'Workflow.Faults.PhaseFinishedTold.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.PhaseFinishedTold.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/--
info: 'Workflow.Faults.PhaseFinishedTold.refutes_accepting' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_accepting
/-- info: 'Workflow.Faults.PhaseFinishedTold.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/--
info: 'Workflow.Faults.PhaseFinishedTold.control_accepting' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control_accepting
/-- info: 'Workflow.Faults.PhaseFinishedTold.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.PhaseFinishedTold
