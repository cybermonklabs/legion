import Cores.ProgressLine.Workflow.ProgressCloseSettle
import Cores.ProgressLine.Workflow.ProgressCloseAvail
import Cores.ProgressLine.Workflow.ProgressWhole
import Cores.ProgressLine.Workflow.AwaitAgentRepeat
import Cores.ProgressLine.Workflow.ProgressHeldBlocked
import Cores.ProgressLine.Workflow.StartRunFrame
import Cores.ProgressLine.Workflow.ProgressEventsWhole
import Cores.ProgressLine.Workflow.ProgressWrites

namespace ProgressLine
open _root_.Workflow

/-!
# The close of a fact leaves a next move for each open task, outside the named findings (INFRA-6532)

`close_progress` is `CloseProgress step` (`ProgressWhole.lean`) under `Kept` (`ProgressKept.lean`) and the exclusions
`Excluded` of the close's result, each a configuration the copy leaves with no next move (`ProgressClose.lean`; the
counterexamples are `ProgressCloseCx.lean`, `ProgressCloseCx2.lean` and `ProgressCloseCx3.lean`, and
`ProgressCloseCx.closeProgress_false` refutes `CloseProgress step` itself). `closeProgressExcluded_step` states it as
`CloseProgressExcluded step`.

The proof: the close is the settle of the attestations (its pass, the rerun of the done attesters then `settlePass`,
repeated to a fixpoint of both, `settleFix`), the run end, the release of tasks held for their children, the carried
joins, the settle's last pass (`returnLacking`), then the engine's acts inside the close (`CloseAct`: the end of the
settle's apply and the hand-offs it queued, in the order of LEGION's fix of the held start), the release of the agents,
then the acts of that release's apply's own end (`AvailAct`: the start of each held start it released; `closeFact_eq`).
From an input that keeps the invariant the run end and the release keep every task
(`release_none`), and the carried joins write only a task's `joinUnqueued` (`settleInput_fix`). The last pass returns,
rejoins or keeps each task, and writes the rows of the tasks it returns alone (`returnLacking_tasks`); each act inside
the close keeps each task or moves a running one to a state that is neither passed nor waiting for its attestation, of
the same view, and writes the rows of no attesting task (`closeAct_keeps`: a run's end, a `SettleStart`, the snapshot
and the issue's move mark write no task; a run's start, at the place where its task runs waiting for nothing, writes
the rows of that task's id alone (`StartRows`); the start of a ready task puts it at place 1, waiting for nothing or for
its join, and clears its own row's handoff; a hand-off ends its task's wait, enters it from that wait, or holds it in a
wait for its agent); the release keeps each task or releases it from its wait for its agent, and writes that task's
rows alone (`agentAvailable_frame`). All three keep the fields the attestation's readers read, whether the issue is
out of the workflow, and every run (`returnLacking_keeps`, `MidKeeps`, `agentAvailable_fields`). Where the plan does
not attest, no task of the input attests, and the run's start recorded inside the close (`runStarted`) changes each
task's line alone, so no task of the result attests (`MidOK`, `NoAttesting`).
The acts after the release are `CloseAct`s too (`AvailAct.closeAct`): a run's end or start, or a `SettleStart`, each of
which keeps every task (`availAct_keeps`, `post_keeps`), the held starts, the running steps and the generation
(`post_heldBlocked`). So the state the release leaves stands to the last pass's input as `CloseRel` says (`availRel`),
and so does the close's result (`closeRel`, `closeRel_post`), and to the settle's fixpoint as `FixRel` says (`fixRel`),
or no task of it attests; its attesting tasks are settled (`attestSettled_of_rel`), and every open task has a next move
(`progressing_of_settled`).

`ProgressCloseActs.lean` is the control that the acts before the `AgentAvailable` change the release: the same state
and time give a held start released with no acts (`no_acts_release`); with Go's acts in the order of LEGION's fix of
the held start (HeldReleaseFix, main's order) the engine's start of a ready task of the same agent is handed off before
the release, queued behind the held start, and the release starts the held start (`acts_hold`, `acts_release`,
`acts_held_move`); in the order before the fix the release runs while the ready task holds the agent, and neither
starts in the fact (`regression_hold`).
-/

namespace Workflow
namespace Progress
namespace Close

theorem SameView.trans {x y z : Task} (h1 : SameView x y) (h2 : SameView y z) : SameView x z := by sorry

/-- What the settle's last pass leaves of a task it read: as it was, or, where it ran or passed, of the same view
running and not waiting for its attestation. -/
def LastPassMoved (x y : Task) : Prop :=
  y = x ∨ (SameView x y ∧ (x.state = TaskRunning ∨ x.state = TaskPassed) ∧ y.state = TaskRunning ∧
    y.wait ≠ WaitAttestation)

theorem waitAgent_ne_attestation : WaitAgent ≠ WaitAttestation := by sorry

theorem waitJoin_ne_attestation : WaitJoin ≠ WaitAttestation := by sorry

theorem empty_ne_attestation : ("" : String) ≠ WaitAttestation := by sorry

/-- A task the last pass returns or rejoins runs or passed: it passed, or waits at the merge's gate. -/
theorem state_of_lastPass {t : Task} (h : (t.state == TaskPassed ||
    t.state == TaskRunning && t.wait == WaitAttestation && merges t) = true) :
    t.state = TaskRunning ∨ t.state = TaskPassed := by sorry

theorem state_of_returnsLacking {s : State} {t : Task} (h : returnsLacking s t = true) :
    t.state = TaskRunning ∨ t.state = TaskPassed := by sorry

theorem state_of_rejoinsUnread {s : State} {t : Task} (h : rejoinsUnread s t = true) :
    t.state = TaskRunning ∨ t.state = TaskPassed := by sorry

theorem lastPassMoved_of_returned {x y : Task} (h : ReturnedBy x y) : SameView x y ∧ y.state = TaskRunning ∧
    y.wait ≠ WaitAttestation := by sorry

theorem lastPassMoved_of_rejoined (x : Task) : SameView x (SettleAttest.Rejoined x) ∧
    (SettleAttest.Rejoined x).state = TaskRunning ∧ (SettleAttest.Rejoined x).wait ≠ WaitAttestation := by sorry

theorem not_attesting_of_running {y : Task} (hs : y.state = TaskRunning) (hw : y.wait ≠ WaitAttestation) :
    ¬ Attesting y := by sorry

theorem released_view {x y : Task} (h : Released x y) : SameView x y ∧
    ((y.state = TaskRunning ∧ y.wait ≠ WaitAttestation) ∨ (y.state = TaskVerifying ∧ merges y = true)) := by sorry

theorem released_not_attesting {x y : Task} (h : Released x y) : ¬ Attesting y := by sorry

theorem closeMoved_of_lastPass {x y : Task} (h : LastPassMoved x y) : CloseMoved x y := by sorry

theorem closeMoved_of_released {x y : Task} (h : Released x y) : CloseMoved x y := by sorry

/-- `CloseMoved` composes. -/
theorem CloseMoved.trans {x y z : Task} (h1 : CloseMoved x y) (h2 : CloseMoved y z) : CloseMoved x z := by sorry

/-! ## The engine's acts inside the close -/

/-- What the engine's acts inside the close keep: the number of tasks, each task as it was or moved (`CloseMoved`), the
fields the attestation's readers read, whether the issue is out of the workflow, every run, and the rows of an id that
only attesting tasks bear. -/
structure MidKeeps (x y : State) : Prop where
  length : y.tasks.length = x.tasks.length
  moved : ∀ j, CloseMoved (x.tasks.getD j default) (y.tasks.getD j default)
  evidence : y.evidence = x.evidence
  attests : y.attests = x.attests
  lingers : y.lingers = x.lingers
  outOfWorkflow : y.outOfWorkflow = x.outOfWorkflow
  runs : RunsHeld x.runs y.runs
  rows : ∀ id, (∀ u ∈ y.tasks, u.id = id → Attesting u) → ∀ p r, rowOf y.rows id p r = rowOf x.rows id p r

theorem MidKeeps.refl (x : State) : MidKeeps x x := by sorry

theorem MidKeeps.trans {x y z : State} (h1 : MidKeeps x y) (h2 : MidKeeps y z) : MidKeeps x z := by sorry

theorem MidKeeps.ids {x y : State} (h : MidKeeps x y) : y.tasks.map (·.id) = x.tasks.map (·.id) := by sorry

/-- The tasks of a write of one index with a task moved from the one there. -/
theorem moved_set {l : List Task} {k : Nat} {T : Task} (h : CloseMoved (l.getD k default) T) :
    (l.set k T).length = l.length ∧ ∀ j, CloseMoved (l.getD j default) ((l.set k T).getD j default) := by sorry

/-- The fields of a stepping from `x` that `Fields` keeps, as `MidKeeps` reads them. -/
theorem midKeeps_of_fields {x : State} {at_ : Core.Time} {y : Stepping} (hF : Fields { s := x, effects := [], «at» := at_ } y)
    (hl : y.s.tasks.length = x.tasks.length)
    (ht : ∀ j, CloseMoved (x.tasks.getD j default) (y.s.tasks.getD j default))
    (hr : ∀ id, (∀ u ∈ y.s.tasks, u.id = id → Attesting u) → ∀ p r, rowOf y.s.rows id p r = rowOf x.rows id p r) :
    MidKeeps x y.s := by sorry

/-- A hand-off's task takes its index: the task `taskIndex` finds for the start is at index `ti`. -/
theorem takes_index {x : State} {start : Owe} {ti : Nat} {stp : LineStep}
    (hT : AwaitAgentRepeat.Takes x start ti stp) :
    taskIndex x.tasks (x.tasks.getD ti default).id = (ti, true) := by sorry

/-- `waitAgent` writes no row. -/
theorem rows_waitAgent (st : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    (waitAgent st t step start since).s.rows = st.s.rows := by sorry

/-- The free branch's end of the wait of the task at `ti`, which runs (`AwaitAgentRepeat.endWait`), keeps what the acts
inside the close keep: the task runs and waits for nothing, of the same view, and no row changes. -/
theorem endWait_keeps {x : State} {ti : Nat} (hrun : (x.tasks.getD ti default).state = TaskRunning) :
    MidKeeps x (AwaitAgentRepeat.endWait x ti) := by sorry

/-- An entry from a held start (`fromAgent`) of the task at index `ti`, which runs and does not attest, keeps what the
acts inside the close keep: it writes the task only at a merge the step takes (verifying), and the rows of its own id
alone. -/
theorem enterAgent_keeps {y : State} {at_ : Core.Time} {ti : Nat} {T : Task} {stp : LineStep} {claim reason : String}
    {mb : Bool} {c : Handoff} {failed : FailedInput} (hti : ti < y.tasks.length) (hyT : y.tasks.getD ti default = T)
    (hidx : taskIndex y.tasks T.id = (ti, true)) (hrun : T.state = TaskRunning) (hnat : ¬ Attesting T)
    (hmerge : stp.phase = Merging → merges T = true) :
    MidKeeps y (enterReady { s := y, effects := [], «at» := at_ } T stp claim mb c reason default true failed).s := by sorry

/-- The rows of an id a filter keeps, where the filter keeps every row of that id. -/
theorem rowOf_filter_keep {rows : List Row} {P : Row → Bool} {id : String} (h : ∀ w : Row, w.task = id → P w = true)
    (p : Int64) (r : String) : rowOf (rows.filter P) id p r = rowOf rows id p r := by sorry

/-- A fresh row of another task leaves the rows of `id`. -/
theorem rowOf_putFresh_ne {rows : List Row} {row : Row} {id : String} (h : row.task ≠ id) (p : Int64) (r : String) :
    rowOf (putFresh rows row) id p r = rowOf rows id p r := by sorry

/-- The handoff cleared at a move (`clearHandoff`) keeps the tasks and every field `MidKeeps` reads, and the rows of
every id but its task's. -/
theorem clearHandoff_keeps (s : State) (i : Nat) :
    (clearHandoff s i).tasks = s.tasks ∧ (clearHandoff s i).evidence = s.evidence ∧
      (clearHandoff s i).attests = s.attests ∧ (clearHandoff s i).lingers = s.lingers ∧
      (clearHandoff s i).outOfWorkflow = s.outOfWorkflow ∧ (clearHandoff s i).runs = s.runs ∧
      ∀ id, (taskAt s i).id ≠ id → ∀ p r, rowOf (clearHandoff s i).rows id p r = rowOf s.rows id p r := by sorry

/-- The start of a ready task at index `i` (`readyWrite`, `joinStart`) keeps what the acts inside the close keep: the
task, which has not started, moves to its first step, running and not waiting for its attestation, of the same view;
the handoff cleared writes the rows of its own id alone. -/
theorem start_keeps {x : State} {i : Nat} (hi : i < x.tasks.length) (hU : Unstarted (taskAt x i)) {T : Task}
    (hT : CloseMoved (taskAt x i) T) (hTid : T.id = (taskAt x i).id) (hTr : T.state = TaskRunning)
    (hTw : T.wait ≠ WaitAttestation) : MidKeeps x (clearHandoff (withTask x i T) i) := by sorry

/-- `putEntryRun` keeps a run of every task and place: the runs it drops are of the new run's task and place. -/
theorem runsHeld_putEntryRun (runs : List Run) (run : Run) : RunsHeld runs (putEntryRun runs run) := by sorry

/-- No task of `s` attests: none passed, none waits for its attestation. -/
def NoAttesting (s : State) : Prop := ∀ u ∈ s.tasks, ¬ Attesting u

theorem noAttesting_of_keeps {y z : State} (h : MidKeeps y z) (hy : NoAttesting y) : NoAttesting z := by sorry

/-- What an act inside the close keeps: `MidKeeps`, or, where the plan did not attest, the run's start recorded
(`runStarted`), after which no task attests and the ids stand. -/
def MidOK (x y : State) : Prop :=
  MidKeeps x y ∨ (x.attests = false ∧ y.tasks.map (·.id) = x.tasks.map (·.id) ∧ NoAttesting y)

theorem MidOK.trans {x y z : State} (h1 : MidOK x y) (h2 : MidOK y z) : MidOK x z := by sorry

theorem MidOK.ids {x y : State} (h : MidOK x y) : y.tasks.map (·.id) = x.tasks.map (·.id) := by sorry

/-- Where the plan does not attest no task attests, and `MidOK` keeps that. -/
theorem MidOK.none {x y : State} (h : MidOK x y) (hN : x.attests = false → NoAttesting x) :
    y.attests = false → NoAttesting y := by sorry

/-- A run's start, at the place where its task runs waiting for nothing, keeps every task and writes the rows of that
task's id alone (`StartRows`). -/
theorem startRun_midKeeps {x : State} {r : OpenRun} {run : Run} {rows : List Row}
    (hex : ∃ t ∈ x.tasks, t.id = r.task ∧ t.«at» = r.place ∧ t.state = TaskRunning ∧ t.wait = "")
    (hsr : StartRows x r rows) : MidKeeps x (startWrite x r run rows) := by sorry

/-- A run's start that writes no row (the retro's starts, `CloseAct.retroStart`, `retroRestart`) keeps every task: the
runs are kept or the run put among them (`startWrite`), the rows unchanged. -/
theorem startWrite_rows_midKeeps (x : State) (r : OpenRun) (run : Run) : MidKeeps x (startWrite x r run x.rows) := by sorry

/-- A `SettleStart` writes the open runs, the owes and the effect counter alone (`endOverRuns_eq`), so it keeps every
task. -/
theorem settleStart_midKeeps (x : State) (at_ : Core.Time) (p : StartPlace) :
    MidKeeps x (step x (NewSettleStartAgain at_ p.task p.place p.entry p.role)).1 := by sorry

/-- **What an act inside the close keeps**: a run's end, a `SettleStart` (which writes the open runs, the owes and the
effect counter alone, `endOverRuns_eq`) and the snapshot write no task, and a run's start, at the place where its task
runs waiting for nothing, writes the rows of that task's id alone (`StartRows`); the start of a ready task moves it to
its first step, running and waiting for nothing or for its join, and clears the handoff of its own row; the issue's move
mark writes no task; a hand-off changes nothing, ends its task's wait (where the core owes the start already), ends it
and enters the task (verifying where the step takes the merge), or holds it in a wait for its agent (LEGION's rule of
2026-12-18 08:34Z: the free branch ends the wait). A hand-off's task runs (`AwaitAgentRepeat.Takes`) and, where it is
entered, waits for nothing, so it does not attest, and the rows it writes are its own. The run's start recorded
(`runStarted`) where the plan did not attest changes each task's line alone, so no task attests after it, as none did
before. -/
theorem closeAct_keeps {x : State} {a : Act} (h : CloseAct x a) (hN : x.attests = false → NoAttesting x) :
    MidOK x (applyAct step x a) := by sorry

/-- **What the engine's acts inside the close keep**, act by act (`closeAct_keeps`), over acts that meet the contract
on the close's acts (`ActsOK` with the guard `CloseAct`), from a state where no task attests if the plan does not. -/
theorem mid_keeps (final : State → Prop) : ∀ (mid : List Act) (x : State) (P : List (String × Int64)),
    ActsOK step CloseAct final x P mid → (x.attests = false → NoAttesting x) → MidOK x (runActs step x mid)
  := by sorry

/-- **An act after the close's `AgentAvailable` keeps every task** (`AvailAct`: a run's end, a run's start at the place
where its task runs waiting for nothing, or a `SettleStart`; `startRun_midKeeps`, `settleStart_midKeeps`). -/
theorem availAct_keeps {x : State} {a : Act} (h : AvailAct x a) : MidKeeps x (applyAct step x a) := by sorry

/-- **The acts after the close's `AgentAvailable` keep every task**, act by act (`availAct_keeps`). -/
theorem post_keeps (final : State → Prop) : ∀ (post : List Act) (x : State) (P : List (String × Int64)),
    ActsOK step AvailAct final x P post → MidKeeps x (runActs step x post)
  := by sorry

/-- **`CloseRel` and the attesting tasks' rows carry over acts that keep every task** (`MidKeeps`): a task that attests
after them is the one before them at its index, and only it bears its id, so its rows stand. -/
theorem closeRel_post {I A S : State} (hN : (A.tasks.map (·.id)).Nodup)
    (h : (CloseRel I A ∧ ∀ j, Attesting (A.tasks.getD j default) → ∀ p r,
        rowOf A.rows (A.tasks.getD j default).id p r = rowOf I.rows (A.tasks.getD j default).id p r) ∨
      NoAttesting A)
    (hM : MidKeeps A S) :
    (CloseRel I S ∧ ∀ j, Attesting (S.tasks.getD j default) → ∀ p r,
        rowOf S.rows (S.tasks.getD j default).id p r = rowOf I.rows (S.tasks.getD j default).id p r) ∨
      NoAttesting S := by sorry

/-- A task the carried joins wrote is moved from the fixpoint's (`CloseMoved`): of the same view, running, waiting for
its join. -/
theorem closeMoved_joined (x : Task) : CloseMoved x (SettleKeeps.joinedTask x) := by sorry

/-- **The state the close's `AgentAvailable` leaves stands to the state its settle's last pass read** as `CloseRel`
says, and keeps the rows of each of its attesting tasks: the last pass writes the rows of the tasks it returns, a
hand-off those of its task, which runs and waits for nothing or its agent, and the release those of the tasks it
releases from that wait. Or no task of it attests: the plan did not attest, and the run's start recorded inside the
close (`runStarted`) attests none. -/
theorem availRel (s : State) («at» : Core.Time) (mid post : List Act) (hs : Inv s)
    (hS : Inv (availOf step s «at» mid)) (hM : CloseOK step «at» mid post s) :
    (CloseRel (settleInput s «at»).s (availOf step s «at» mid) ∧
      ∀ j, Attesting ((availOf step s «at» mid).tasks.getD j default) → ∀ p r,
        rowOf (availOf step s «at» mid).rows ((availOf step s «at» mid).tasks.getD j default).id p r =
          rowOf (settleInput s «at»).s.rows ((availOf step s «at» mid).tasks.getD j default).id p r) ∨
      NoAttesting (availOf step s «at» mid) := by sorry

/-- The carried joins' task at each index, as `joinedTask` writes it. -/
theorem getD_map_joined (l : List Task) (j : Nat) :
    (l.map SettleKeeps.joinedTask).getD j default = SettleKeeps.joinedTask (l.getD j default) := by sorry

/-- `clearHandoff` keeps the issue's generation. -/
theorem clearHandoff_generation (s : State) (i : Nat) : (clearHandoff s i).generation = s.generation := by sorry

/-- Each write inside the close keeps the issue's generation. -/
theorem closeWrite_generation {x s' : State} (h : CloseAct x (.write s')) : s'.generation = x.generation := by sorry

/-- The engine's acts inside the close keep the issue's generation: a core event keeps it (`step_runs_sublist`), and so
does each write (`closeWrite_generation`). -/
theorem mid_generation {final : State → Prop} : ∀ (mid : List Act) (x : State) (P : List (String × Int64)),
    ActsOK step CloseAct final x P mid → (runActs step x mid).generation = x.generation
  := by sorry

/-- The engine's acts inside the close keep the invariant, ending with no start owed: a `SettleStart`
(`eventKeeps_settleStart`), a hand-off (`eventKeeps_awaitAgent`), or an engine write (`writeKeeps`). -/
theorem midActs_keep {final : State → Prop} : ∀ (mid : List Act) (x : State) (P : List (String × Int64)),
    InvAt P x → ActsOK step CloseAct final x P mid → Inv (runActs step x mid)
  := by sorry

/-- Acts that meet the contract on acts end where `final` holds. -/
theorem acts_final {stepFn : State → Event → State × List Effect} {guard : State → Act → Prop}
    {final : State → Prop} : ∀ (acts : List Act) (x : State) (P : List (String × Int64)),
      ActsOK stepFn guard final x P acts → final (runActs stepFn x acts)
  := by sorry

/-- **The state the close's `AgentAvailable` leaves keeps the invariant**, and the acts after it meet their contract: its
`Settle` (`eventKeeps_settle`), the engine's acts before it (`midActs_keep`), and the `AgentAvailable`
(`eventKeeps_agentAvailable`). -/
theorem avail_inv_step (s : State) («at» : Core.Time) (mid post : List Act) (hs : Inv s)
    (hM : CloseOK step «at» mid post s) :
    Inv (availOf step s «at» mid) ∧ ActsOK step AvailAct (fun _ => True) (availOf step s «at» mid) [] post := by sorry

/-- **The close's result stands to the state its settle's last pass read** as `CloseRel` says, and keeps the rows of
each of its attesting tasks, or no task of it attests: the state the `AgentAvailable` leaves does (`availRel`), and the
acts after it keep every task (`post_keeps`, `closeRel_post`). -/
theorem closeRel (s : State) («at» : Core.Time) (mid post : List Act) (hs : Inv s)
    (hM : CloseOK step «at» mid post s) :
    (CloseRel (settleInput s «at»).s (closeFact step s «at» mid post) ∧
      ∀ j, Attesting ((closeFact step s «at» mid post).tasks.getD j default) → ∀ p r,
        rowOf (closeFact step s «at» mid post).rows ((closeFact step s «at» mid post).tasks.getD j default).id p r =
          rowOf (settleInput s «at»).s.rows ((closeFact step s «at» mid post).tasks.getD j default).id p r) ∨
      NoAttesting (closeFact step s «at» mid post) := by sorry

/-- **The close's result stands to the settle's fixpoint** (`settleFix`, a fixpoint of the rerun of the done attesters
and of the settle's pass) as `FixRel` says: the run end and the release keep every task and the carried joins write
only `joinUnqueued` (`settleInput_fix`), then the close reads as `closeRel` says. Or no task of it attests. -/
theorem fixRel (s : State) («at» : Core.Time) (mid post : List Act) (hs : Inv s)
    (hM : CloseOK step «at» mid post s) :
    FixRel (settleFix s «at») (closeFact step s «at» mid post) ∨ NoAttesting (closeFact step s «at» mid post) := by sorry

/-- `HeldBlocked` reads the tasks, the held starts, the running steps, the generation and the issue's architect alone
(ported from G1On10082's copy, `origin/infra-6532/g1-on-head` 124b950f). -/
theorem heldBlocked_congr {a b : State} (ht : b.tasks = a.tasks) (hw : b.agentWaiters = a.agentWaiters)
    (hr : b.runningAgents = a.runningAgents) (hk : b.runningAgentsKnown = a.runningAgentsKnown)
    (hg : b.generation = a.generation) (ho : b.ownArchitect = a.ownArchitect) (h : HeldBlocked a) :
    HeldBlocked b := by sorry

/-- **The acts after the close's `AgentAvailable` keep `HeldBlocked`** (`AvailAct`: a run's end or start, which write
the open runs, the runs, the entries and the rows alone, or a `SettleStart`, which writes the open runs, the owes and the
effect counter alone, `endOverRuns_eq`). Ported from G1On10082's copy (`origin/infra-6532/g1-on-head` 124b950f). -/
theorem post_heldBlocked {final : State → Prop} : ∀ (post : List Act) (x : State) (P : List (String × Int64)),
    ActsOK step AvailAct final x P post → HeldBlocked x → HeldBlocked (runActs step x post)
  := by sorry

/-- **No held start's agent is free at the close's end** (Main's decision of 2026-12-19): the close's `AgentAvailable`
reads a state that keeps the invariant (`midActs_keep`), at its generation (the acts before it keep the generation,
`mid_generation`), and leaves every held start blocked (`agentAvailable_blocked`); the acts after it keep that
(`post_heldBlocked`). -/
theorem close_heldBlocked (s : State) («at» : Core.Time) (mid post : List Act) (hs : Inv s)
    (hM : CloseOK step «at» mid post s) : HeldBlocked (closeFact step s «at» mid post) := by sorry

/-- **The close of a fact leaves a next move for each open task**, outside the excluded configurations of its result:
`CloseProgress step` (`ProgressWhole.lean`) with `Kept` and `Excluded` of the result as hypotheses. The settle's
fixpoint, with the rerun of the done attesters first in each pass, and its rejoins, returns and re-entries leave no
finish, no rejoin, no rerun, no review to enter again and no move owed (`fix_rule`, `rerun_back`, read through
`fixRel`); every pass of the result records a read head (`Kept.passReadHead`); no held start's agent is free
(`close_heldBlocked`). -/
theorem close_progress (reaches : Notice → Prop) (s : State) («at» : Core.Time) (mid post : List Act) (hs : Inv s)
    (hS : Inv (closeFact step s «at» mid post)) (hM : CloseOK step «at» mid post s)
    (hK : Kept (closeFact step s «at» mid post)) (hX : Excluded (closeFact step s «at» mid post))
    (hR : ∀ t ∈ (closeFact step s «at» mid post).tasks, ∀ n,
      NoticeOwed (closeFact step s «at» mid post) t n → reaches n) :
    Progressing reaches (closeFact step s «at» mid post) := by sorry

/-- `CloseProgress stepFn` (`ProgressWhole.lean`), with `Kept` and the exclusions of the close's result added. -/
def CloseProgressExcluded (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (reaches : Notice → Prop) (s : State) («at» : Core.Time) (mid post : List Act), Inv s →
    Inv (closeFact stepFn s «at» mid post) → CloseOK stepFn «at» mid post s →
    Kept (closeFact stepFn s «at» mid post) → Excluded (closeFact stepFn s «at» mid post) →
    (∀ t ∈ (closeFact stepFn s «at» mid post).tasks, ∀ n,
      NoticeOwed (closeFact stepFn s «at» mid post) t n → reaches n) →
    Progressing reaches (closeFact stepFn s «at» mid post)

theorem closeProgressExcluded_step : CloseProgressExcluded step := by sorry

/-- `CloseProgress step` holds wherever the close's result keeps `Kept` and holds none of the excluded configurations. -/
theorem closeProgress_of_excluded (h : ∀ (s : State) («at» : Core.Time) (mid post : List Act), Inv s →
    Inv (closeFact step s «at» mid post) → CloseOK step «at» mid post s →
      Kept (closeFact step s «at» mid post) ∧ Excluded (closeFact step s «at» mid post)) :
    CloseProgress step := by sorry

end Close
end Progress
end Workflow

end ProgressLine
