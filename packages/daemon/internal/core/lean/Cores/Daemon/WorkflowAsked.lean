import Cores.Daemon.WorkflowWitnesses
import Cores.Workflow.Witnesses.Restated

/-!
# The reads, joins and rounds the workflow core asks, through the routed step

LEGION 2026-12-17 22:45Z, part (c): every open task has a next move after each full engine fact, and
"Every wait has a time limit. Each limit ends with the work starting or a named owner being told"
(dispatch://INFRA-9097/ask/340ee00a-87c0-448d-95bc-70a9244846ad). The route opens an obligation for
each read of a task's own head (`read_attestations`) and each join (`join`) the core asks, under the
deliver limit, and for each round (`round`, LEGION 2026-12-17 23:07Z) under the start limit, owed by
the issue's owner (`askedOpen`). R9's witnesses of them, each evaluated by `decide`:

- a read: `read_opened_routed` (the tester's held pass asks it and the step opens it),
  `read_answered_at_work_point` (its work point finds the read standing and closes it `answered`, and
  tells no one), `read_answered_after_step` (a later step of the issue finds it standing and closes
  it, before its work point), `read_unanswered_reaches_outage` (nobody answers: the owner, then the
  controller, is told, and it joins the outage item by its deadline);
- a join: `join_opened_routed` (a settle carries a join), `join_made_at_work_point`,
  `join_made_after_step`, `join_unmade_reaches_outage`, the same four for the join;
- a round: the workflow core of this copy does not emit `round` yet (Row8Check's change of the core,
  `infra-6532/row7-row8-fix`), so `round_opened_routed` gives the route's `coreEffect` a round
  effect, and a second one of the same round opens nothing (`holds`); `rounds_ended_after_step`
  holds two rounds of task `a` in a table the table's own step made, and the planner's report closes
  the planner's round `answered` and moots the reviewer's by `entry_superseded`, since it owes task
  `a` again; `round_unanswered_reaches_outage` is the round nobody reports, from the table its Open
  left.

States built for an event start from a table the routed step made, with the issue's state changed by
hand where the witness needs the work done (the read standing, the join made), as the routed step's
other witnesses build theirs (`WorkflowWitnesses.lean`).
-/

namespace Daemon.WorkflowWitness

open Core Workflow

/-! ## A read of a task's own head -/

/-- Issue L-7 with task `a` at its testing place and task `z` keeping the merge's gate shut
(`Witnesses.gatedState`), on the empty table. -/
def gating : WorkflowState := ⟨Table.empty, [Witnesses.gatedState]⟩

/-- The tester's pass of task `a` at 200, which the gate holds: the core asks the read of `a`'s head. -/
def gatedPass : WorkflowEvent := workflowCoreEvent "L-7" (NewReport 200 Witnesses.gatedReport)

/-- The read the pass asks: task `a`, join attempt 0, position 2, the entry 1 of its run there. -/
def readRef : ID := ⟨ObligationRead, "L-7/a/2/read/0/1", 1⟩

/-- The pass asks the read of `a`'s own head; the step passes the read on and opens its obligation,
owed by the issue's owner, its work point the deliver limit after the pass, with R7's deadline. -/
theorem read_opened_routed :
    (answer gating gatedPass).map (·.kind) = [EffectReadInputs, EffectEndStep] ∧
    routedKinds (stepWorkflow defaultLimits gating gatedPass).2 =
      [(partWorkflow, EffectReadInputs), (partTable, "ask_point"), (partTable, "ask_point"),
       (partTable, "ask_point"), (partWorkflow, EffectEndStep)] ∧
    (stepWorkflow defaultLimits gating gatedPass).1.table.entries.map
        (fun x => (x.id, x.owner, x.created, x.workPoint, x.deadline)) =
      [(readRef, "L-1/architect", 200, 200 + defaultLimits.workDeliver, 3890200)] := by
  decide +kernel

/-- The state after the pass. -/
def afterPass : WorkflowState := (stepWorkflow defaultLimits gating gatedPass).1

/-- Task `t` with a read of its own head that stands: its joined head `h2` read with itself. -/
def coveredTask (t : Task) : Task :=
  { t with joinedHead := "h2", joinedInputs := [{ key := "head:a", head := "h2" }] }

/-- Task `a` of the state with a read of its own head that stands. -/
def coveredRead (s : State) : State := { s with tasks := s.tasks.set 0 (coveredTask (s.tasks.getD 0 default)) }

/-- The read's obligation in the table the pass left, the read standing. -/
def readAnswered : WorkflowState := ⟨afterPass.table, afterPass.issues.map coveredRead⟩

def readPoint : WorkflowEvent := workflowTableEvent (pointEvent 120200 readRef pointWork)

/-- At the read's work point the route reads the issue's state, finds the read standing and closes
the obligation `answered` before the owner check, which then tells no one. -/
theorem read_answered_at_work_point :
    (answer readAnswered readPoint).map (fun g => (g.kind, closeID g.close, g.close.outcome)) =
      [(EffectClose, readRef, Core.Answered)] ∧
    (stepWorkflow defaultLimits readAnswered readPoint).2 = [] ∧
    (stepWorkflow defaultLimits readAnswered readPoint).1.table.entries = [] := by
  decide +kernel

def readSettle : WorkflowEvent := workflowCoreEvent "L-7" (NewSettle 1000)

/-- A settle of the issue before the read's work point finds the read standing: the route closes the
obligation `answered` after the core's step (`askedEnds`). -/
theorem read_answered_after_step :
    (answer readAnswered readSettle).any
      (fun g => g.kind == EffectClose && closeID g.close == readRef && g.close.outcome == Core.Answered) = true ∧
    find? readRef (stepWorkflow defaultLimits readAnswered readSettle).1.table.entries = none := by
  decide +kernel

/-- Nobody answers the read, and the runner sends each point event r after its point. -/
def readRun : List WorkflowEvent :=
  [gatedPass, workflowTableEvent (pointEvent 130200 readRef pointWork),
   workflowTableEvent (pointEvent 2010200 readRef pointController),
   workflowTableEvent (pointEvent 3890200 readRef pointOutage)]

/-- The read nobody answers: at its work point the owner is told, then the controller at its
controller point, and it joins the outage item at its deadline. -/
theorem read_unanswered_reaches_outage :
    (List.range 4).map (fun i => ((wfEffectsAt stepWorkflow defaultLimits gating readRun i).filter
        (·.part == partTable)).map (fun f => (f.table.kind, f.table.ref))) =
      [[("ask_point", readRef), ("ask_point", readRef), ("ask_point", readRef)],
       [("owner_notice", readRef)], [("controller_notice", readRef)], [("outage_join", readRef)]] ∧
    (find? readRef (wfStateAt stepWorkflow defaultLimits gating readRun 4).table.entries).map
        (fun x => (x.deadline, x.ownerTold, x.controllerTold, decide (x.outage ≠ 0))) =
      some (3890200, true, true, true) ∧
    (3890200 : Time) ≤ 3880200 + defaultLimits.runner := by
  decide +kernel

/-! ## A join -/

/-- The carried join of task `c` that `settle` asks: task `c`, place 1, join attempt 2. -/
def joinRef : ID := ⟨ObligationJoin, "L-7/c/1/join/2", 8⟩

/-- The settle asks the carried join; the step passes it on and opens its obligation, owed by the
issue's owner, its work point the deliver limit after the settle. -/
theorem join_opened_routed :
    (answer settling settle).any (fun g => g.kind == EffectJoin && g.join.carried) = true ∧
    (find? joinRef (stepWorkflow defaultLimits settling settle).1.table.entries).map
        (fun x => (x.owner, x.created, x.workPoint, x.deadline)) =
      some ("L-1/architect", 300, 300 + defaultLimits.workDeliver, 3890300) := by
  decide +kernel

/-- The state after the settle. -/
def afterSettle : WorkflowState := (stepWorkflow defaultLimits settling settle).1

/-- Task `c` no longer waiting for its join: the join was made. -/
def joinedTask (t : Task) : Task := { t with wait := "" }

def joinedC (s : State) : State := { s with tasks := s.tasks.set 1 (joinedTask (s.tasks.getD 1 default)) }

def joinMade : WorkflowState := ⟨afterSettle.table, afterSettle.issues.map joinedC⟩

def joinPoint : WorkflowEvent := workflowTableEvent (pointEvent 120300 joinRef pointWork)

/-- At the join's work point the route finds the join made and closes the obligation `joined`; the
owner check tells no one. -/
theorem join_made_at_work_point :
    (answer joinMade joinPoint).map (fun g => (g.kind, closeID g.close, g.close.outcome)) =
      [(EffectClose, joinRef, Core.Joined)] ∧
    (stepWorkflow defaultLimits joinMade joinPoint).2 = [] ∧
    find? joinRef (stepWorkflow defaultLimits joinMade joinPoint).1.table.entries = none := by
  decide +kernel

def joinSettle : WorkflowEvent := workflowCoreEvent "L-7" (NewSettle 1000)

/-- A settle before the join's work point finds the join made and closes the obligation `joined`. -/
theorem join_made_after_step :
    (answer joinMade joinSettle).any
      (fun g => g.kind == EffectClose && closeID g.close == joinRef && g.close.outcome == Core.Joined) = true ∧
    find? joinRef (stepWorkflow defaultLimits joinMade joinSettle).1.table.entries = none := by
  decide +kernel

/-- Nobody makes the join, and the runner sends each of its point events r after its point. -/
def joinRun : List WorkflowEvent :=
  [settle, workflowTableEvent (pointEvent 130300 joinRef pointWork),
   workflowTableEvent (pointEvent 2010300 joinRef pointController),
   workflowTableEvent (pointEvent 3890300 joinRef pointOutage)]

/-- The join nobody makes: the owner is told, then the controller, and it joins the outage item at
its deadline. -/
theorem join_unmade_reaches_outage :
    (List.range 4).map (fun i => ((wfEffectsAt stepWorkflow defaultLimits settling joinRun i).filter
        (fun f => f.part == partTable && f.table.ref == joinRef)).map (·.table.kind)) =
      [["ask_point", "ask_point", "ask_point"], ["owner_notice"], ["controller_notice"], ["outage_join"]] ∧
    (find? joinRef (wfStateAt stepWorkflow defaultLimits settling joinRun 4).table.entries).map
        (fun x => (x.deadline, x.ownerTold, x.controllerTold, decide (x.outage ≠ 0))) =
      some (3890300, true, true, true) ∧
    (3890300 : Time) ≤ 3880300 + defaultLimits.runner := by
  decide +kernel

/-! ## A round -/

/-- A round of task `a`'s reviewer at place 2, entry 1, as the core's effect `round` carries it. -/
def roundOwe : Owe :=
  { (default : Owe) with task := "a", role := Reviewer, place := 2, claim := "v", entry := 1 }

def roundEffect (n : Int64) : Effect :=
  { (default : Effect) with
    id := n
    kind := EffectRound
    owe := roundOwe }

def roundRef : ID := ⟨ObligationRound, "L-7/a/reviewer/round", 7⟩

/-- The route given the round effect 7 at 500 on the planner's issue. -/
def roundOpened : WorkflowRouting := coreEffect defaultLimits "L-7" "L-1/architect" 500 ⟨opening, []⟩ (roundEffect 7)

/-- The route passes the round on and opens its obligation under the start limit, owed by the
issue's owner; a second round of the same task and role, effect 9, passes on and opens nothing,
since the table holds that round. -/
theorem round_opened_routed :
    routedKinds roundOpened.effects =
      [(partWorkflow, EffectRound), (partTable, "ask_point"), (partTable, "ask_point"),
       (partTable, "ask_point")] ∧
    roundOpened.s.table.entries.map (fun x => (x.id, x.owner, x.created, x.workPoint)) =
      [(roundRef, "L-1/architect", 500, 500 + defaultLimits.workStart)] ∧
    routedKinds (coreEffect defaultLimits "L-7" "L-1/architect" 700 roundOpened (roundEffect 9)).effects =
      [(partWorkflow, EffectRound), (partTable, "ask_point"), (partTable, "ask_point"),
       (partTable, "ask_point"), (partWorkflow, EffectRound)] ∧
    (coreEffect defaultLimits "L-7" "L-1/architect" 700 roundOpened (roundEffect 9)).s.table.entries.map
      (·.id) = [roundRef] := by
  decide +kernel

/-- A reviewer's completion that answers round 7 and asks round 9 of the same task and role, in the
order `core` gives the table: the route's end first, then the core's effects (`Workflow.lean`, `core`).
The answered round leaves the table and round 9 opens. In the other order the round effect finds
round 7 still held, opens nothing, and the close then leaves no round: the task waits with no
obligation. No core emits `round` yet, so the witness folds the route's `coreEffect` over the two
lists the two orders give. -/
theorem round_reasked_after_answer :
    let ends := [askedClose roundRef Core.Answered]
    (((ends ++ [roundEffect 9]).foldl (coreEffect defaultLimits "L-7" "L-1/architect" 1000)
        roundOpened).s.table.entries.map (·.id) = [⟨ObligationRound, "L-7/a/reviewer/round", 9⟩]) ∧
    ((([roundEffect 9] ++ ends).foldl (coreEffect defaultLimits "L-7" "L-1/architect" 1000)
        roundOpened).s.table.entries = []) := by
  decide +kernel

/-- The planner's round and the reviewer's round of task `a`, in a table the table's own step made. -/
def roundTable : Table :=
  (stepTable defaultLimits (stepTable defaultLimits Table.empty
    (openEvent 100 ⟨ObligationRound, "L-7/a/planner/round", 5, "L-1/architect", StartBound, 0⟩)).1
    (openEvent 100 ⟨ObligationRound, "L-7/a/reviewer/round", 6, "L-1/architect", StartBound, 0⟩)).1

def roundsHeld : WorkflowState := ⟨roundTable, [issueAt 1]⟩

/-- The planner's report of task `a`, which the core takes, closes the planner's round `answered`;
the same step owes task `a`'s implementer, which moots the reviewer's round by `entry_superseded`. -/
theorem rounds_ended_after_step :
    (answer roundsHeld passed).any (fun g => g.kind == EffectClose && g.close.outcome == Core.Answered &&
      closeID g.close == ⟨ObligationRound, "L-7/a/planner/round", 5⟩) = true ∧
    (answer roundsHeld passed).any (fun g => g.kind == EffectMoot && g.moot.by_ == Core.EntrySuperseded &&
      mootID g.moot == ⟨ObligationRound, "L-7/a/reviewer/round", 6⟩) = true ∧
    (stepWorkflow defaultLimits roundsHeld passed).1.table.entries.all (·.id.kind != ObligationRound) = true := by
  decide +kernel

/-- Nobody reports the round, and the runner sends each of its point events r after its point. -/
def roundRun : List WorkflowEvent :=
  [workflowTableEvent (pointEvent 910500 roundRef pointWork),
   workflowTableEvent (pointEvent 2790500 roundRef pointController),
   workflowTableEvent (pointEvent 4670500 roundRef pointOutage)]

/-- The round nobody reports, from the table its Open left: the owner is told, then the controller,
and it joins the outage item at its deadline. -/
theorem round_unanswered_reaches_outage :
    (List.range 3).map (fun i => ((wfEffectsAt stepWorkflow defaultLimits roundOpened.s roundRun i).filter
        (·.part == partTable)).map (fun f => (f.table.kind, f.table.ref))) =
      [[("owner_notice", roundRef)], [("controller_notice", roundRef)], [("outage_join", roundRef)]] ∧
    (find? roundRef (wfStateAt stepWorkflow defaultLimits roundOpened.s roundRun 3).table.entries).map
        (fun x => (x.deadline, x.ownerTold, x.controllerTold, decide (x.outage ≠ 0))) =
      some (4670500, true, true, true) ∧
    (4670500 : Time) ≤ 4660500 + defaultLimits.runner := by
  decide +kernel

end Daemon.WorkflowWitness

/-- info: 'Daemon.WorkflowWitness.read_opened_routed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Daemon.WorkflowWitness.read_opened_routed
/--
info: 'Daemon.WorkflowWitness.read_answered_at_work_point' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Daemon.WorkflowWitness.read_answered_at_work_point
/--
info: 'Daemon.WorkflowWitness.read_answered_after_step' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Daemon.WorkflowWitness.read_answered_after_step
/--
info: 'Daemon.WorkflowWitness.read_unanswered_reaches_outage' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Daemon.WorkflowWitness.read_unanswered_reaches_outage
/-- info: 'Daemon.WorkflowWitness.join_opened_routed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Daemon.WorkflowWitness.join_opened_routed
/--
info: 'Daemon.WorkflowWitness.join_made_at_work_point' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Daemon.WorkflowWitness.join_made_at_work_point
/-- info: 'Daemon.WorkflowWitness.join_made_after_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Daemon.WorkflowWitness.join_made_after_step
/--
info: 'Daemon.WorkflowWitness.join_unmade_reaches_outage' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Daemon.WorkflowWitness.join_unmade_reaches_outage
/-- info: 'Daemon.WorkflowWitness.round_opened_routed' depends on axioms: [propext] -/
#guard_msgs in #print axioms Daemon.WorkflowWitness.round_opened_routed
/--
info: 'Daemon.WorkflowWitness.rounds_ended_after_step' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Daemon.WorkflowWitness.rounds_ended_after_step
/--
info: 'Daemon.WorkflowWitness.round_unanswered_reaches_outage' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Daemon.WorkflowWitness.round_unanswered_reaches_outage
/-- info: 'Daemon.WorkflowWitness.round_reasked_after_answer' depends on axioms: [propext] -/
#guard_msgs in #print axioms Daemon.WorkflowWitness.round_reasked_after_answer
