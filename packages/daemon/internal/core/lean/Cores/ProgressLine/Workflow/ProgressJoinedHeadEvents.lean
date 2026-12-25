import Cores.ProgressLine.Workflow.ProgressJoinedHeadWalk

namespace ProgressLine
open _root_.Workflow

/-!
# The core events keep `JoinedHeadKept` (INFRA-6532)

The statement-level reading of `ProgressJoinedHeadWalk.lean`'s walk: each core event's output, read against its input
(`TaskOut`, `JHOut`), keeps `Progress.JoinedHead.JoinedHeadKept` (`step_joinedHeadKept`), and so does each engine write of
the review handler (`jhOut_reviewHandler`, `jhOut_roundSettle`).
-/

namespace Workflow

set_option linter.unusedSimpArgs false

open DoneOnly
open JHWalk
open Progress.JoinedHead (Reads)

/-! ### The events -/

namespace JHWalk

/-- `T`, at index `i` of a state an event reaches from `s`: `s`'s task there in shape; where the field reads it, out
of `Unjoined` (read in `s`) only with a joined head, and with no joined head only where `s`'s task had none, with `s`'s
task's joined inputs. It reads no run since the C8 drop (ProgressProof 2026-12-20). -/
def TaskOut (s : State) (i : Nat) (T : Task) : Prop :=
  shape T = shape (s.tasks.getD i default) ∧
    (Reads s.attests (s.tasks.getD i default) →
      (¬ Unjoined s T → T.joinedHead ≠ "") ∧
        (T.joinedHead = "" → (s.tasks.getD i default).joinedHead = "" ∧
          T.joinedInputs = (s.tasks.getD i default).joinedInputs))

/-- What the statement reads of a step's output from its input `s`: the task count, each task as `TaskOut` says, and
each run a run of `s` in its task and place, or of a task with a joined head where the field reads it. -/
def JHOut (s : State) (out : State × List Effect) : Prop :=
  out.1.tasks.length = s.tasks.length ∧ (∀ i, TaskOut s i (out.1.tasks.getD i default)) ∧
    ∀ r ∈ out.1.runs, (∃ r0 ∈ s.runs, r0.task = r.task ∧ r0.place = r.place) ∨
      ∀ u ∈ out.1.tasks, u.id = r.task → Reads s.attests u → u.joinedHead ≠ ""

/-- A stepping the walk anchors at, reached from `s`: `s`'s plan, runs and task count, each task as `TaskOut` says. -/
def AnchorOut (s : State) (b : Stepping) : Prop :=
  b.s.attests = s.attests ∧ b.s.runs = s.runs ∧ b.s.tasks.length = s.tasks.length ∧
    ∀ i, TaskOut s i (b.s.tasks.getD i default)

/-- Index-wise shapes of two lists of a length make one list of shapes. -/
theorem shapes_of_index {L L' : List Task} (hlen : L'.length = L.length)
    (h : ∀ i, shape (L'.getD i default) = shape (L.getD i default)) : L'.map shape = L.map shape := by sorry

/-- `Unjoined` in states of one plan whose tasks have the same shapes: the attested inputs read the plan's attests and
the tasks' shapes alone (`DoneOnly.attestedInputs_shape`). -/
theorem unjoined_transfer {s s' : State} (ha : s'.attests = s.attests) (hsh : s'.tasks.map shape = s.tasks.map shape)
    {T : Task} (h : Unjoined s T) : Unjoined s' T := by sorry

/-- A task out of `Unjoined` has a joined head where the field reads it, in a reference that keeps the field. -/
theorem hasHead_of_starts {a : Stepping} (hS : StartsJH a) {i : Nat} (h : ¬ Unjoined a.s (a.s.tasks.getD i default)) :
    HasHead a.s i := by sorry

/-- The input anchors its own walk. -/
theorem anchor_refl {s : State} {E : List Effect} {t : Core.Time} (hS : StartsJH { s, effects := E, «at» := t }) :
    AnchorOut s { s, effects := E, «at» := t } := by sorry

/-- An anchor keeps the field, so the walk starts there: its tasks keep `JGt` (`TaskOut`); one the field reads with no
joined head has `s`'s joined inputs, none where `s` keeps the field; and its needs are `s`'s (its shape). -/
theorem AnchorOut.starts {s : State} {b : Stepping} (hb : AnchorOut s b) (hS : StartsJH { s, effects := [], «at» := 0 }) :
    StartsJH b := by sorry

/-- An anchor's task ids are `s`'s. -/
theorem AnchorOut.nodup {s : State} {b : Stepping} (hb : AnchorOut s b) (hN : (s.tasks.map (·.id)).Nodup) :
    (b.s.tasks.map (·.id)).Nodup := by sorry

/-- **The walk from an anchor gives `JHOut`**: each task the walk writes keeps the anchor's joined head and inputs
where the field reads it (`TaskJH`), so it keeps what the anchor's task kept of `s`'s (`TaskOut`); a run the walk adds
is of a task whose head the anchor holds. -/
theorem jhOut_ofR {s : State} {b : Stepping} {out : State × List Effect} (hL : ListJH b out.1.tasks)
    (hRn : RunsJH b out.1.runs) (hb : AnchorOut s b) : JHOut s out := by sorry

theorem jhOut_of {s : State} {b X : Stepping} (h : KeepsJH b X) (hb : AnchorOut s b) (E : List Effect) :
    JHOut s (X.s, E) := by sorry

theorem jhOut_refuse {s : State} {b X : Stepping} {status : Int64} {code w : String} (h : KeepsJH b X)
    (hb : AnchorOut s b) : JHOut s (refuse X status code w) := by sorry

theorem jhOut_refuseSpent {s : State} {b X : Stepping} {r : Report} {code w : String} (h : KeepsJH b X)
    (hb : AnchorOut s b) : JHOut s (refuseSpent X r code w) := by sorry

/-- An output that keeps the state's tasks and runs. -/
theorem jhOut_same {s : State} {out : State × List Effect} (hS : StartsJH { s, effects := [], «at» := 0 })
    (h : out.1 = s) : JHOut s out := by sorry

/-- An anchor that keeps the tasks, the plan and the runs. -/
theorem anchor_same {s : State} {b : Stepping} (hS : StartsJH { s, effects := [], «at» := 0 })
    (ha : b.s.attests = s.attests) (hr : b.s.runs = s.runs) (ht : b.s.tasks = s.tasks) : AnchorOut s b := by sorry

/-- One task written with a joined head and its shape kept, the others, the plan and the runs kept: an anchor. -/
theorem anchor_put {s : State} {b : Stepping} (hS : StartsJH { s, effects := [], «at» := 0 })
    (ha : b.s.attests = s.attests) (hr : b.s.runs = s.runs) {L : List Task} {i : Nat} {T : Task}
    (ht : b.s.tasks = putTask L i T) (hL : L = s.tasks) (hsh : shape T = shape (s.tasks.getD i default))
    (hj : T.joinedHead ≠ "") : AnchorOut s b := by sorry

/-- A report's evidence kept, and its task's joins read where the report read a head (`joinedOf`), the head the
report's commit (`hrc`: the read names the commit, `ReadsCommit`), so not empty: an anchor. -/
theorem anchor_keepAttestations {s : State} {x : Stepping} {ti : Nat} {r : Report} {kept : List Attestation}
    (hS : StartsJH { s, effects := [], «at» := 0 }) (ha : x.s.attests = s.attests) (hr : x.s.runs = s.runs)
    (ht : x.s.tasks = s.tasks) (hrc : r.read.head = "" ∨ r.read.head = r.commit) :
    AnchorOut s (keepAttestations x ti r kept) := by sorry

/-- **Rule 17's taking anchors the report's walk** (`takenSt`): the key spent, the row written, the owed task closed,
and where the report is current on a plan that attests, its evidence kept and its commit written as its task's
joined head. -/
theorem anchor_takenSt {s : State} {t : Core.Time} {r : Report} (hS : StartsJH { s, effects := [], «at» := 0 })
    (hrc : r.read.head = "" ∨ r.read.head = r.commit) : AnchorOut s (_root_.ProgressLine.Workflow.takenSt s t r) := by sorry

/-- An anchor keeps the joined head of a task whose head `s` holds where the field reads it. -/
theorem AnchorOut.hasHead {s : State} {b : Stepping} (hb : AnchorOut s b) {i : Nat} (hH : HasHead s i) :
    HasHead b.s i := by sorry

/-- Rule 17's taking keeps the issue's place in or out of the workflow: the report keeps it (`report_owKept`), it is the
settle of the taking's stepping (`report_afterTaken`), and the settle keeps it (`Ow.settleAttestations`). -/
theorem afterTaken_ow {s : State} {t : Core.Time} {r : Report} (h : Taken s r) :
    (_root_.ProgressLine.Workflow.afterTaken s t r).s.outOfWorkflow = s.outOfWorkflow := by sorry

/-- A report, from a state that keeps `JoinedHeadKept`, under the report's contracts (`ReportOK`) and its read naming
its commit (`ReadsCommit`): a refusal writes no task, and a taken report's stepping keeps the walk
(`keepsJH_afterTaken`) that the settle of the attestations keeps. -/
theorem jhOut_report (s : State) (t : Core.Time) (r : Report) (hN : (s.tasks.map (·.id)).Nodup)
    (hK : Progress.JoinedHead.JoinedHeadKept s) (hR : SelfCovStep.ReportOK s r)
    (hrc : r.read.head = "" ∨ r.read.head = r.commit) : JHOut s (report s t r) := by sorry

/-- A step at an implementing phase that `stepAt` answers is a step of the line: a place past the line answers the
default step, whose phase is none. -/
theorem implementing_mem {t : Task} {p : Int64} (h : (stepAt t p).1.phase = Implementing) : (stepAt t p).1 ∈ t.line := by sorry

/-- A task standing at an implementing step implements, under the plan contract (`ImplementingImplements`), so the
field reads it not: its joined head is held vacuously. -/
theorem hasHead_of_implementing {s : State} {ti : Nat} (hI : ∀ u ∈ s.tasks, Progress.ImplementingImplements u)
    (h : standing (s.tasks.getD ti default) = Implementing) : HasHead s ti := by sorry

/-- The core's pull-request event moves the implementation of a task that stands at an implementing step. -/
theorem hasHead_of_cond {s : State} {ti : Nat} {found : Bool} (hI : ∀ u ∈ s.tasks, Progress.ImplementingImplements u)
    (hc : ¬(!found || standing (s.tasks.getD ti default) != Implementing) = true) : HasHead s ti := by sorry

/-- A task found where a guard refuses its absence stands at an index of the list. -/
theorem lt_of_found_cond {l : List Task} {id : String} {X : Bool} (hc : ¬(!(taskIndex l id).2 || X) = true) :
    (taskIndex l id).1 < l.length := by sorry

/-- A task found where the guard of the merge branch holds stands at an index of the list. -/
theorem lt_of_found_and {l : List Task} {id : String} {X : Bool} (hc : ((taskIndex l id).2 && X) = true) :
    (taskIndex l id).1 < l.length := by sorry

/-- A task that stands at its merge, running and waiting for nothing, stands out of `Unjoined` (its merge step is past
place 0), so its index held a joined head. -/
theorem hasHead_of_merging {a : Stepping} (hS : StartsJH a) {i : Nat} {found : Bool}
    (hc : (found && standing (a.s.tasks.getD i default) == Merging) = true)
    (hst : (a.s.tasks.getD i default).state = TaskRunning) (hw : (a.s.tasks.getD i default).wait = "") :
    HasHead a.s i := by sorry

set_option maxHeartbeats 4000000 in
theorem jhOut_pullRequestEvent (s : State) (t : Core.Time) (p : PullRequestEvent)
    (hN : (s.tasks.map (·.id)).Nodup) (hS : StartsJH { s, effects := [], «at» := t })
    (hI : ∀ u ∈ s.tasks, Progress.ImplementingImplements u) :
    JHOut s (pullRequestEvent s t p) := by sorry

/-- A valid agent wait's task waits for its agent and has not ended (`invalidAgentWait`). -/
theorem invalidAgentWait_facts {s : State} {w : AgentWaiter} (hv : invalidAgentWait s w = "") :
    (s.tasks.getD (taskIndex s.tasks w.task).1 default).wait = WaitAgent ∧
      (s.tasks.getD (taskIndex s.tasks w.task).1 default).state ≠ TaskDone ∧
      (s.tasks.getD (taskIndex s.tasks w.task).1 default).state ≠ TaskVerifying := by sorry

/-- The task of a valid agent wait stands out of `Unjoined`, so its index held a joined head in the reference. -/
theorem hasHead_of_avail {a y : Stepping} (hy : KeepsJH a y) {w : AgentWaiter} {A B C D : Bool}
    (hc : ¬(A || B || (invalidAgentWait y.s w != "") || C || D) = true) :
    HasHead a.s (taskIndex y.s.tasks w.task).1 := by sorry

/-- The task the reference entered at a valid agent wait's index. -/
theorem enterHead_of_avail {a y : Stepping} (hy : KeepsJH a y) {w : AgentWaiter} {A B C D : Bool}
    (hc : ¬(A || B || (invalidAgentWait y.s w != "") || C || D) = true) :
    EnterHead a (y.s.tasks.getD (taskIndex y.s.tasks w.task).1 default) := by sorry

/-- The task at a valid agent wait's index, its wait ended: its index held a joined head in the reference. -/
theorem avail_taskJH {a y : Stepping} (hy : KeepsJH a y) {w : AgentWaiter} {A B C D : Bool}
    (hc : ¬(A || B || (invalidAgentWait y.s w != "") || C || D) = true) :
    TaskJH a.s (taskIndex y.s.tasks w.task).1
      { y.s.tasks.getD (taskIndex y.s.tasks w.task).1 default with wait := "" } := by sorry

/-- The task a later stepping of the walk reads at a valid agent wait's index (the entry after the wait ends, past the
start's hold, `holdsStart`): the wait's task stands at an index of the list, and the reference held its head. -/
theorem enterHead_avail_at {a y z : Stepping} (hy : KeepsJH a y) {w : AgentWaiter} {A B C D : Bool}
    (hc : ¬(A || B || (invalidAgentWait y.s w != "") || C || D) = true) (hz : KeepsJH a z) :
    EnterHead a (z.s.tasks.getD (taskIndex y.s.tasks w.task).1 default) := by sorry

set_option maxHeartbeats 4000000 in
theorem jhOut_agentAvailable (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint)
    (hN : (s.tasks.map (·.id)).Nodup) (hS : StartsJH { s, effects := [], «at» := at_ })
    (hS0 : StartsJH { s, effects := [], «at» := 0 }) : JHOut s (agentAvailable s at_ g point) := by sorry

/-- The task an `AwaitAgent` takes, which waits for nothing or for its agent at a step of its line, keeps the walk with
its wait ended, and has a joined head where the field reads it (it is out of `Unjoined`). -/
theorem awaitTaken {s : State} {E : List Effect} {t : Core.Time} {start : Owe} {ti : Nat} {step : LineStep}
    (hN : (s.tasks.map (·.id)).Nodup) (hS : StartsJH { s, effects := E, «at» := t })
    (hM : Progress.StartMatches s start) (hT : AwaitAgentRepeat.Takes s start ti step) :
    TaskJH s ti { s.tasks.getD ti default with wait := "" } ∧ HasHead s ti := by sorry

/-- An `AwaitAgent` changes nothing, ends the task's wait (and owes its start at once, `enterReady`), or holds it in
a wait (`waitAgent`): S2's answers (`AwaitAgentRepeat.awaitAgent_cases`), each of a task out of `Unjoined`. -/
theorem jhOut_awaitAgent (s : State) (t : Core.Time) (start : Owe) (hN : (s.tasks.map (·.id)).Nodup)
    (hS : StartsJH { s, effects := [], «at» := t }) (hS0 : StartsJH { s, effects := [], «at» := 0 })
    (hM : Progress.StartMatches s start) : JHOut s (awaitAgent s t start) := by sorry

/-- Every step of the copy, from a state with distinct task ids that keeps `JoinedHeadKept`, under the event's contract
(`EventOK`: the start an `AwaitAgent` hands is of a task waiting for nothing or for its agent), a report's (`ReportOK`)
and its read naming its commit (`ReadsCommit`), writes what `JHOut` reads. -/
theorem step_jhOut (s : State) (e : Event) (hN : (s.tasks.map (·.id)).Nodup)
    (hK : Progress.JoinedHead.JoinedHeadKept s)
    (hM : e.kind = EventAwaitAgent → Progress.StartMatches s e.agentStart)
    (hR : e.kind = EventReport → SelfCovStep.ReportOK s e.report)
    (hC : e.kind = EventReport → e.report.read.head = "" ∨ e.report.read.head = e.report.commit) :
    JHOut s (step s e) := by sorry

/-- An output `JHOut` reads keeps the input's shapes. -/
theorem JHOut.shapes {s : State} {out : State × List Effect} (h : JHOut s out) :
    out.1.tasks.map shape = s.tasks.map shape := by sorry

/-- A task's shape names whether it was carried unmerged. -/
theorem endedUnmerged_shape {u v : Task} (h : shape u = shape v) : u.endedUnmerged = v.endedUnmerged := by sorry

/-- `TaskOut`'s reading of a written task, as `kept_of_parts` takes it. -/
abbrev TaskOutW (s : State) (i : Nat) (T : Task) : Prop := TaskOut s i T

theorem TaskOut.w {s : State} {i : Nat} {T : Task} (h : TaskOut s i T) : TaskOutW s i T := by sorry

/-- **A state whose tasks `TaskOutW` reads from `s`'s, on `s`'s plan, keeps `JoinedHeadKept`**: each task keeps its
shape, so the plan contracts and what the field reads; a task out of `Unjoined` where the field reads it has a joined
head; and one with no joined head has the input's joined inputs, none (the input's `InputsJ`). It reads no run since
the C8 drop (ProgressProof 2026-12-20). -/
theorem kept_of_parts {s s' : State} (hK : Progress.JoinedHead.JoinedHeadKept s) (ha : s'.attests = s.attests)
    (hlen : s'.tasks.length = s.tasks.length) (hT : ∀ i, TaskOutW s i (s'.tasks.getD i default)) :
    Progress.JoinedHead.JoinedHeadKept s' := by sorry

/-- **An output `JHOut` reads, on the input's plan, keeps `JoinedHeadKept`.** -/
theorem JHOut.kept {s : State} {out : State × List Effect} (hO : JHOut s out) (ha : out.1.attests = s.attests)
    (hK : Progress.JoinedHead.JoinedHeadKept s) : Progress.JoinedHead.JoinedHeadKept out.1 := by sorry

/-- **Every core event keeps `JoinedHeadKept`** and distinct task ids, under the event's contracts: the step's output
is what `JHOut` reads, and no event changes the plan (`DoneOnly.step_doneOut`). -/
theorem step_joinedHeadKept (s : State) (e : Event) (hN : (s.tasks.map (·.id)).Nodup)
    (hK : Progress.JoinedHead.JoinedHeadKept s)
    (hM : e.kind = EventAwaitAgent → Progress.StartMatches s e.agentStart)
    (hR : e.kind = EventReport → SelfCovStep.ReportOK s e.report)
    (hC : e.kind = EventReport → e.report.read.head = "" ∨ e.report.read.head = e.report.commit) :
    Progress.JoinedHead.JoinedHeadKept (step s e).1 ∧ ((step s e).1.tasks.map (·.id)).Nodup := by sorry

/-- The review handler's gate on the reviewed task of `s`: its joined head held where the field reads it, or it
attests an input and waits (no approval moves it), or it ended (no round). -/
def RevGate (s : State) (task : String) : Prop :=
  HasHead s (taskIndex s.tasks task).1 ∨
    ((s.attests = true ∧ implements (s.tasks.getD (taskIndex s.tasks task).1 default) = false ∧
        attestedInputs s (s.tasks.getD (taskIndex s.tasks task).1 default)
          (s.tasks.getD (taskIndex s.tasks task).1 default).«at» ≠ []) ∧
      (s.tasks.getD (taskIndex s.tasks task).1 default).wait ≠ "") ∨
    (s.tasks.getD (taskIndex s.tasks task).1 default).state = TaskDone ∨
    (s.tasks.getD (taskIndex s.tasks task).1 default).state = TaskVerifying

/-- The gate of a write of the review handler, from a state that keeps `JoinedHeadKept` and the write's contract
`AttestsAnInput`: a task with no joined head that the field reads stands in `Unjoined`; a wait of its, for its join or
its attestation, leaves the gate's second case (it attests an input, by the contract); place 0 attests none; an ended
task is the third. -/
theorem revGate_of_kept {s : State} {task : String} (hK : Progress.JoinedHead.JoinedHeadKept s)
    (hA : Progress.AttestsAnInput s task) : RevGate s task := by sorry

/-- The attested inputs read the plan's attests and the tasks alone. -/
theorem attestedInputs_congr {x s : State} (ht : x.tasks = s.tasks) (ha : x.attests = s.attests) (t : Task)
    (p : Int64) : attestedInputs x t p = attestedInputs s t p := by sorry

/-- A stepping of `s`'s core: its tasks, plan and runs, and the issue's place in or out of the workflow. -/
def HCoreJ (x : Stepping) (s : State) : Prop :=
  x.s.tasks = s.tasks ∧ x.s.attests = s.attests ∧ x.s.runs = s.runs ∧ x.s.outOfWorkflow = s.outOfWorkflow

theorem HCoreJ.of {x y : Stepping} {s : State} (h : HCoreJ x s) (ht : y.s.tasks = x.s.tasks)
    (ha : y.s.attests = x.s.attests) (hr : y.s.runs = x.s.runs)
    (ho : y.s.outOfWorkflow = x.s.outOfWorkflow := by rfl) : HCoreJ y s := by sorry

/-- A stepping of `s`'s core writes what `JHOut` reads. -/
theorem HCoreJ.out {x : Stepping} {s : State} (hK : Progress.JoinedHead.JoinedHeadKept s) (h : HCoreJ x s) :
    JHOut s (x.s, []) := by sorry

/-- `JoinedHeadKept` on a stepping of `s`'s core. -/
theorem HCoreJ.kept {x : Stepping} {s : State} (hK : Progress.JoinedHead.JoinedHeadKept s) (h : HCoreJ x s) :
    Progress.JoinedHead.JoinedHeadKept x.s := by sorry

/-- `JHOut` from a stepping of `s`'s core is `JHOut` from `s`. -/
theorem HCoreJ.out_of {x : Stepping} {s : State} (h : HCoreJ x s) {out : State × List Effect} (hO : JHOut x.s out) :
    JHOut s out := by sorry

/-- Each index of a list of lines shorter than `2 ^ 62` reads such a line (past the list, the default task's empty one). -/
theorem lineB_getD {l : List Task} (hLn : ∀ u ∈ l, u.line.length < 2 ^ 62) (i : Nat) :
    (l.getD i default).line.length < 2 ^ 62 := by sorry

/-- The settle of a round from a stepping of `s`'s core, at the index of a task the write's contract `AttestsAnInput`
reads, writes what `JHOut` reads (`KeepsJH.engineSettleReview`, the gate by `revGate_of_kept`). -/
theorem settleOut {x st : Stepping} {s : State} {task : String} {ti : Nat} {row : Row} {before : Round}
    {said : String} {answered : Bool} (hK : Progress.JoinedHead.JoinedHeadKept s) (hN : (s.tasks.map (·.id)).Nodup)
    (hLn : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62)
    (hA : Progress.AttestsAnInput s task) (h : HCoreJ x s) (hti : (taskIndex s.tasks task).1 = ti)
    (hst : engineSettleReview x ti row before said answered = some st) : JHOut s (st.s, []) := by sorry

set_option maxHeartbeats 1000000 in
/-- The engine's review handler, from a state that keeps `JoinedHeadKept`, its write's contract `AttestsAnInput`:
each exit is the state it read, a stepping of its core (its writes of rows, linked pull requests and tells), or the
settle of the round from one (the proof follows `Heads.write_reviewHandler`). -/
theorem jhOut_reviewHandler (s : State) (at_ : Core.Time) (v : ReviewFact) (hN : (s.tasks.map (·.id)).Nodup)
    (hLn : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62)
    (hK : Progress.JoinedHead.JoinedHeadKept s) (hA : Progress.AttestsAnInput s v.task) :
    JHOut s (_root_.ProgressLine.Workflow.reviewHandler s at_ v) := by sorry

/-- The engine's settle of a task's review round, from a state that keeps `JoinedHeadKept`, its write's contract
`AttestsAnInput`. -/
theorem jhOut_roundSettle (s : State) (at_ : Core.Time) (task : String) (before : Round) (said : String)
    (answered : Bool) (hN : (s.tasks.map (·.id)).Nodup) (hLn : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62)
    (hK : Progress.JoinedHead.JoinedHeadKept s) (hA : Progress.AttestsAnInput s task) :
    JHOut s (Progress.roundSettle s at_ task before said answered) := by sorry

/-- The handoff cleared at a move keeps the tasks (`clearHandoff`). -/
theorem clearHandoff_tasks (s : State) (i : Nat) : (Progress.clearHandoff s i).tasks = s.tasks := by sorry

/-- The engine's move writes the task alone (`moveWrite`). -/
theorem moveWrite_tasks (s : State) (i : Nat) (t : Task) (merger : Bool) :
    (Progress.moveWrite s i t merger).tasks = s.tasks.set i t := by sorry

end JHWalk
end Workflow


end ProgressLine
