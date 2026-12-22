import Cores.ProgressLine.Workflow.ProgressJoinedHeadEvents
import Cores.ProgressLine.Workflow.ProgressSelfCoveredStep11
import Cores.ProgressLine.Workflow.ProgressWrites
import Cores.ProgressLine.Workflow.MergedNeverBackStep
import Cores.ProgressLine.Workflow.EntryZeroRuns
import Cores.ProgressLine.Workflow.RetroStart

namespace ProgressLine
open _root_.Workflow

/-!
# Every engine write, act list, close and fact keeps `JoinedHeadKept` (INFRA-6532)

Each write of `EngineWrite` (`Fact.lean`) from a state that keeps `JoinedHeadKept` reaches one out of the workflow or
one that keeps it, under the write's own premises (its Go guards and contracts, `Fact.lean`): a write that keeps the
tasks, the plan's attests, the runs and the issue's place keeps it as it is (`kept_same`); a write of tasks that
`TaskOut` reads (`kept_set`, `kept_pointwise`) keeps it on the input's plan (`JHOut.kept`); the end
of every task leaves the ended state (`kept_endTasks`); the run's start, a version, a next change, a new generation and
the review handler's writes each by their own premises. From an issue out of the workflow a write leaves it out or
opens a new generation (`write_out_jh`). The acts, the close and the fact keep it with the rows' contract, `HeadsInv`
and distinct ids (`JHA`, `acts_jha`, `factOf_joinedHeadKept`), each event by the walk (`step_joinedHeadKept`).
-/

namespace Workflow

set_option linter.unusedSimpArgs false

open DoneOnly
open Progress
open Progress.JoinedHead (Reads JoinedHeadKept InputsJ JGt ReadsCommit attestsAtSteps_of_phases)

namespace JHWalk

/-! ## Generic lemmas -/

/-- Each task of a state that keeps `JoinedHeadKept` is as `TaskOut` reads it. -/
theorem taskOut_same {s : State} (hK : JoinedHeadKept s) (i : Nat) : TaskOut s i (s.tasks.getD i default) := by sorry

/-- A write whose output `JHOut` reads, on the input's plan, keeps `JoinedHeadKept`. -/
theorem kept_of_out {s s' : State} (hK : JoinedHeadKept s) (ha : s'.attests = s.attests)
    (hO : JHOut s (s', [])) : JoinedHeadKept s' := by sorry

/-- A write that keeps the tasks, the plan's attests and the runs keeps `JoinedHeadKept`. -/
theorem kept_same {s s' : State} (hK : JoinedHeadKept s) (ht : s'.tasks = s.tasks) (ha : s'.attests = s.attests)
    (hr : s'.runs = s.runs) : JoinedHeadKept s' := by sorry

/-- A write of each task as `TaskOut` reads it, with each run one of `s`'s in task and place, on `s`'s plan. -/
theorem kept_pointwise {s s' : State} (hK : JoinedHeadKept s) (ha : s'.attests = s.attests)
    (hR : ∀ r ∈ s'.runs, ∃ r0 ∈ s.runs, r0.task = r.task ∧ r0.place = r.place)
    (hl : s'.tasks.length = s.tasks.length) (hk : ∀ k < s.tasks.length, TaskOut s k (taskAt s' k)) :
    JoinedHeadKept s' := by sorry

/-- A write of the task at `i` as `TaskOut` reads it, the other tasks, the plan and the runs kept. -/
theorem kept_set {s s' : State} {i : Nat} {T : Task} (hK : JoinedHeadKept s) (ht : s'.tasks = s.tasks.set i T)
    (ha : s'.attests = s.attests) (hr : s'.runs = s.runs) (hT : TaskOut s i T) : JoinedHeadKept s' := by sorry

/-- A task written with a joined head, its shape kept. -/
theorem taskOut_head {s : State} {i : Nat} {T : Task} (hsh : shape T = shape (taskAt s i)) (hj : T.joinedHead ≠ "") :
    TaskOut s i T := by sorry

/-- A task written with its shape and joined head kept, where the field reads it with a joined head. -/
theorem taskOut_headed {s : State} {i : Nat} {T : Task} (hsh : shape T = shape (taskAt s i))
    (hjh : T.joinedHead = (taskAt s i).joinedHead)
    (hH : Reads s.attests (taskAt s i) → (taskAt s i).joinedHead ≠ "") : TaskOut s i T := by sorry

/-- A task the field reads that stands out of `Unjoined` has a joined head (`JGt`). -/
theorem head_of_stood {s : State} {u : Task} (hK : JoinedHeadKept s) (hu : u ∈ s.tasks) (hr : Reads s.attests u)
    (hnu : ¬ Unjoined s u) : u.joinedHead ≠ "" := by sorry

/-- `Unjoined` reads the wait, the state, the place and the shape alone. -/
theorem unjoined_congr {s : State} {T t : Task} (hsh : shape T = shape t) (hw : T.wait = t.wait)
    (hst : T.state = t.state) (hat : T.«at» = t.«at») : Unjoined s T ↔ Unjoined s t := by sorry

/-- A task written with its shape, joined head and inputs kept, in `Unjoined` where `s`'s task was. -/
theorem taskOut_keep {s : State} {i : Nat} {T : Task} (hK : JoinedHeadKept s) (hi : i < s.tasks.length)
    (hsh : shape T = shape (taskAt s i)) (hjh : T.joinedHead = (taskAt s i).joinedHead)
    (hji : T.joinedInputs = (taskAt s i).joinedInputs) (_hat : T.«at» = (taskAt s i).«at»)
    (_hst : T.state = (taskAt s i).state) (hU : Unjoined s (taskAt s i) → Unjoined s T) : TaskOut s i T := by sorry

/-- A task written with its shape, joined head and inputs, wait, state and place kept. -/
theorem taskOut_congr {s : State} {i : Nat} {T : Task} (hK : JoinedHeadKept s) (hi : i < s.tasks.length)
    (hsh : shape T = shape (taskAt s i)) (hjh : T.joinedHead = (taskAt s i).joinedHead)
    (hji : T.joinedInputs = (taskAt s i).joinedInputs) (hw : T.wait = (taskAt s i).wait)
    (hst : T.state = (taskAt s i).state) (hat : T.«at» = (taskAt s i).«at») : TaskOut s i T := by sorry

theorem clearHandoff_runs (s : State) (i : Nat) : (clearHandoff s i).runs = s.runs := by sorry

theorem clearHandoff_out (s : State) (i : Nat) : (clearHandoff s i).outOfWorkflow = s.outOfWorkflow := by sorry

theorem moveWrite_runs (s : State) (i : Nat) (t : Task) (merger : Bool) : (moveWrite s i t merger).runs = s.runs := by sorry

/-! ## The writes of one task -/

/-- W1: the read's answer is of a task whose joined head is not empty (`PullHeadRules.ReadAnswerOK`). -/
theorem kept_readAnswer {s : State} {i : Nat} {inputs : List Input} (hK : JoinedHeadKept s)
    (hOK : PullHeadRules.ReadAnswerOK s i inputs) :
    JoinedHeadKept (withTask s i { taskAt s i with
      joinedInputs := PullHeadRules.answered (taskAt s i) inputs,
      readCompared := (readInputs s (taskAt s i)).1, readComparedKnown := true }) := by sorry

/-- W2: the join's answer names a head where the plan attests; no task of an ended state waits for its join. -/
theorem kept_joinAnswer {s : State} {i : Nat} {head : String} {inputs : List Input} {blocked : Bool}
    (hK : JoinedHeadKept s) (_hw0 : (taskAt s i).wait = WaitJoin) (hh : s.attests = true → head ≠ "") :
    JoinedHeadKept (withTask s i
      { taskAt s i with wait := "", joinedHead := head, joinedInputs := inputs, joinBlocked := blocked }) := by sorry

/-- G6: the merge gate's wait, of a task that runs at a step and waits for neither its join (its contract) nor its
attestation: the task stands out of `Unjoined`, so it has a joined head where the field reads it. -/
theorem kept_waitAttest {s : State} {i : Nat} {ra : List AgentOccupant} (hK : JoinedHeadKept s)
    (hi : i < s.tasks.length) (hrun : (taskAt s i).state = TaskRunning) (hwa : (taskAt s i).wait ≠ WaitAttestation)
    (hok : (stepAt (taskAt s i) (taskAt s i).«at»).2 = true) (hwj : (taskAt s i).wait ≠ WaitJoin) :
    JoinedHeadKept { withTask s i { taskAt s i with wait := WaitAttestation } with runningAgents := ra } := by sorry

/-- G7: the head a pass records, never empty for a task that implements nothing. -/
theorem kept_passHead {s : State} {i : Nat} {head : String} {passed : Bool} (hK : JoinedHeadKept s)
    (hne : passed = true → head ≠ "") (hp : implements (taskAt s i) = false → passed = true) :
    JoinedHeadKept (withTask s i { taskAt s i with
      joinedHead := head, passedHead := if passed then head else (taskAt s i).passedHead }) := by sorry

/-- G8: a join asked again: nothing `TaskOut` reads changes. -/
theorem kept_joinAgain {s : State} {i : Nat} (hK : JoinedHeadKept s) (hi : i < s.tasks.length) :
    JoinedHeadKept (withTask s i { taskAt s i with
      joinAttempt := (taskAt s i).joinAttempt + 1, joinUnqueued := false }) := by sorry

/-- G30: a join's row finished: nothing `TaskOut` reads changes. -/
theorem kept_joinUnqueue {s : State} {i : Nat} (hK : JoinedHeadKept s) (hi : i < s.tasks.length) :
    JoinedHeadKept (withTask s i { taskAt s i with joinUnqueued := true }) := by sorry

/-- G9: the start of a ready task that waits for its join: running at place 1, waiting for its join, which the field's
join-wait case takes with no run clause since the C8 drop (ProgressProof 2026-12-20); an ended state starts nothing. -/
theorem kept_readyJoin {s : State} {i : Nat} (hK : JoinedHeadKept s) (hR : ReadyAt s i)
    (_hV : VersionRules.verifying s = false) : JoinedHeadKept (joinStart s i) := by sorry

/-- W3: the engine's move of a task. A task the field reads that the move leaves with no joined head waited at no act
and stays there: it was not passed nor ended, waited neither for its join (the guard) nor, with no joined head, for its
attestation (the engine-path contract), and one the field reads has a need, so the move starts it only through its
join. Otherwise it had a joined head (`JGt`), or the move writes one. -/
theorem kept_engineMove {s : State} {i : Nat} {t : Task} {merger : Bool} {ra : List AgentOccupant}
    (hK : JoinedHeadKept s) (hi : i < s.tasks.length)
    (ht : t = { taskAt s i with «at» := t.«at», state := t.state, wait := t.wait, pass := t.pass,
                                passedHead := t.passedHead, joinedHead := t.joinedHead, joinUnqueued := false })
    (hU : Unstarted (taskAt s i) → ¬ Unstarted t → (taskAt s i).needs = [] ∧ VersionRules.verifying s = false)
    (hnd : ¬ ((taskAt s i).state = TaskPassed ∨ isDone (taskAt s i) = true))
    (hjh : implements (taskAt s i) = false → t.joinedHead = (taskAt s i).joinedHead ∨ t.joinedHead ≠ "")
    (hwj : (taskAt s i).wait ≠ WaitJoin)
    (hwa : (taskAt s i).wait = WaitAttestation → implements (taskAt s i) = false → (taskAt s i).joinedHead ≠ "") :
    JoinedHeadKept { moveWrite s i t merger with runningAgents := ra } := by sorry

/-! ## The writes of every task -/

/-- G16: the run's start, of a task that stands at its place running at a step waiting for nothing, which has a joined
head where the field reads it. -/
theorem kept_startRun {s : State} {r : OpenRun} {run : Run} {rows : List Row} (hK : JoinedHeadKept s)
    (hN : (s.tasks.map (·.id)).Nodup)
    (h2 : ∀ t ∈ s.tasks, t.id = r.task → t.«at» = r.place → (stepAt t t.«at»).2 = true)
    (hrt : run.task = r.task)
    (hex : ∃ t ∈ s.tasks, t.id = r.task ∧ t.«at» = r.place ∧ t.state = TaskRunning ∧ t.wait = "") :
    JoinedHeadKept (startWrite s r run rows) := by sorry

/-- G3: a write of the issue's pull requests and rows (`GitHubWrite`): each task keeps all but its own pull request. -/
theorem kept_gitHub {s s' : State} (hK : JoinedHeadKept s) (hG : GitHubWrite s s') : JoinedHeadKept s' := by sorry

/-- The engine's ancestry read: each task keeps all but `passedHeadOnMain`. -/
theorem kept_ancestry {s : State} {tasks : List Task} (hK : JoinedHeadKept s) (hA : AncestryWrite s tasks) :
    JoinedHeadKept { s with tasks } := by sorry

/-- G25: a member's clear keeps each task but its own pull request, and each run but its given mark. -/
theorem kept_treeClear {s s' : State} (hK : JoinedHeadKept s) (hrl : s'.runs.length = s.runs.length)
    (hrk : ∀ k, k < s.runs.length → s'.runs.getD k default = { s.runs.getD k default with given := false })
    (htl : s'.tasks.length = s.tasks.length)
    (htk : ∀ k, k < s.tasks.length → TaskPullCleared (taskAt s k) (taskAt s' k))
    (hs' : s' = { s with
      rows := s'.rows, runs := s'.runs, pullRequest := s'.pullRequest, linked := s'.linked,
      tasks := s'.tasks, closeHeld := s'.closeHeld }) : JoinedHeadKept s' := by sorry

/-- G24: an orphan's re-admission carries each task, its wait for an agent ended, and no run. -/
theorem kept_readmitCarried {s s' : State} (hK : JoinedHeadKept s) (htl : s'.tasks.length = s.tasks.length)
    (htk : ∀ k, k < s.tasks.length → taskAt s' k = { taskAt s k with
      wait := (if (taskAt s k).wait = WaitAgent then "" else (taskAt s k).wait),
      retroHeldTold := (taskAt s' k).retroHeldTold, joinUnqueued := (taskAt s' k).joinUnqueued,
      agentHeldByChildren := false, pullHead := (taskAt s' k).pullHead,
      pullMergeForward := (taskAt s' k).pullMergeForward })
    (ha : s'.attests = s.attests) (hr : s'.runs = []) : JoinedHeadKept s' := by sorry

/-- The end of every task: each written done or verifying, waiting for nothing, with its joined head and inputs, so in
`Unjoined`; it leaves the issue out of the workflow (the leave) or the ended state. -/
theorem kept_endTasks {s : State} {ts : List Task} {leave : Bool} (hK : JoinedHeadKept s)
    (hl : ts.length = s.tasks.length)
    (hk : ∀ k < s.tasks.length, ts.getD k default =
      { taskAt s k with state := (if leave = false ∧ merges (taskAt s k) = true then TaskVerifying else TaskDone),
                        wait := "" })
    (_hm : leave = false → ∃ t ∈ s.tasks, merges t = true) :
    ({ s with tasks := ts, outOfWorkflow := leave || s.outOfWorkflow } : State).outOfWorkflow = true ∨
      JoinedHeadKept { s with tasks := ts, outOfWorkflow := leave || s.outOfWorkflow } := by sorry

/-- G23: a new generation with no plan rows: its one task implements, on a plan that attests nothing, with no run. -/
theorem kept_newRun {s' : State} {st : TaskState} {at_ : Int64} {line : List LineStep}
    (ht : s'.tasks = [noPlanTask st at_ line]) (ha : s'.attests = false) (_hr : s'.runs = [])
    (himp : implements (noPlanTask st at_ line) = true) (hI : ImplementingImplements (noPlanTask st at_ line))
    (hAS : AttestsAtSteps (noPlanTask st at_ line)) (hIA : ∀ u ∈ s'.tasks, Rows.ImplementsAtSteps u) :
    JoinedHeadKept s' := by sorry

/-! ## The review handler's writes -/

/-- The engine's review handler, its task loaded and attesting an input where the field could read it. -/
theorem kept_reviewHandler {s : State} {at_ : Core.Time} {v : ReviewFact} (hK : JoinedHeadKept s)
    (hC : Rows.Contract s) (_hl : LoadedState (s.tasks.getD (taskIndex s.tasks v.task).1 default))
    (hA : AttestsAnInput s v.task) : JoinedHeadKept (_root_.ProgressLine.Workflow.reviewHandler s at_ v).1 := by sorry

/-- The engine's settle of a task's review round, its task loaded and attesting an input where the field reads it. -/
theorem kept_roundSettle {s : State} {at_ : Core.Time} {task : String} {before : Round} {said : String}
    {answered : Bool} (hK : JoinedHeadKept s) (hC : Rows.Contract s)
    (_hl : LoadedState (s.tasks.getD (taskIndex s.tasks task).1 default)) (hA : AttestsAnInput s task) :
    JoinedHeadKept (Progress.roundSettle s at_ task before said answered).1 := by sorry

/-! ## The run's start: a line walked beside its merge -/

/-- A line walked beside its merge drops only retros. -/
theorem mem_besideMerge {l : List LineStep} {st : LineStep} (h : st ∈ besideMerge l) : st ∈ l := by sorry

/-- A line walked beside its merge implements where the line does: no retro implements (`Rows.ImplementsAtSteps`). -/
theorem implements_besideMerge {t : Task} (hI : Rows.ImplementsAtSteps t) :
    implements { t with line := besideMerge t.line } = implements t := by sorry

/-- G10: the run's start turns the plan attesting. Each task is unstarted, or at its first step running and waiting for
its join (one with no needs implements, by the plan contract, and its line walked beside its merge implements too: no
retro implements); a run's task at or before its place is neither; no task holds joined inputs where it holds no joined
head; and no task has ended. -/
theorem kept_runStarted {s : State} {tasks : List Task} (hK : JoinedHeadKept s)
    (htl : tasks.length = s.tasks.length)
    (htk : ∀ k, k < s.tasks.length → tasks.getD k default = { taskAt s k with line := (tasks.getD k default).line } ∧
      ((tasks.getD k default).line = (taskAt s k).line ∨ (tasks.getD k default).line = besideMerge (taskAt s k).line))
    (hat : ∀ t ∈ s.tasks, Unstarted t ∨
      (t.«at» = 1 ∧ t.state = TaskRunning ∧ t.wait ≠ WaitAttestation ∧ phaseAt t ≠ Retro ∧ phaseAt t ≠ Merging))
    (hwn : ∀ t ∈ s.tasks, ¬ Unstarted t → t.wait = WaitJoin ∨ t.needs = [])
    (hin : ∀ t ∈ s.tasks, t.joinedHead = "" → t.joinedInputs = []) :
    JoinedHeadKept { s with attests := true, tasks } := by sorry

/-! ## A version of the plan -/

/-- Index `k` below a prefix's length reads the prefix's step. -/
theorem getD_prefix {l m : List LineStep} (h : l <+: m) {k : Nat} (hk : k < l.length) :
    m.getD k default = l.getD k default := by sorry

/-- An index at or past a prefix's length reads a step of what follows it. -/
theorem getD_mem_drop {l m : List LineStep} (_h : l <+: m) {k : Nat} (hk1 : l.length ≤ k) (hk2 : k < m.length) :
    m.getD k default ∈ m.drop l.length := by sorry

/-- The step places of a line extended by steps at no step place are the line's, each at its step. -/
theorem stepPlace_prefix {t u : Task} (h : t.line <+: u.line) (hu : u.line.length < 2 ^ 62)
    (hx : ∀ st ∈ u.line.drop t.line.length, Heads.stepPlaced st = false) (p : Int64) :
    (isStepPlace u p = true ↔ isStepPlace t p = true) ∧ (isStepPlace t p = true → stepAt u p = stepAt t p) := by sorry

/-- `LastAccept` of a line extended by steps at no step place is the line's. -/
theorem lastAccept_prefix {t u : Task} (h : t.line <+: u.line) (hu : u.line.length < 2 ^ 62)
    (hx : ∀ st ∈ u.line.drop t.line.length, Heads.stepPlaced st = false)
    (hL : Progress.JoinedHead.LastAccept u) : Progress.JoinedHead.LastAccept t := by sorry

/-- A task the field reads whose line extends another's by steps at no step place reads as that other does. -/
theorem reads_prefix {a : Bool} {t u : Task} (h : t.line <+: u.line) (hu : u.line.length < 2 ^ 62)
    (hx : ∀ st ∈ u.line.drop t.line.length, Heads.stepPlaced st = false) (hr : Reads a u) : Reads a t := by sorry

/-- **A version keeps a started attester's attested inputs** (`plan/blocks.go:474-498`): the attester keeps its place,
id, needs and step, it implements as it did (`Heads.implements_addsEnd_at`), and its walk finds what it found
(`Heads.implInputs_replan`). -/
theorem attested_replan {s : State} {tasks : List Task} {rows : List Row} {planRoles : List String}
    (hN : (s.tasks.map (·.id)).Nodup) (hSt : Heads.StartsKept s)
    (hkeep : ∀ t ∈ s.tasks, ¬ Unstarted t → ∃ t' ∈ tasks, t' = { t with line := t'.line } ∧ t.line <+: t'.line ∧
      (∀ st ∈ t'.line.drop t.line.length, st.phase = Retro ∨ st.phase = Merging) ∧
      (t'.line ≠ t.line → t.state ≠ TaskPassed))
    (hnd : (tasks.map (·.id)).Nodup) (hI : ∀ u ∈ tasks, Rows.ImplementsAtSteps u)
    {t u : Task} (ht : t ∈ s.tasks) (hts : ¬ Unstarted t) (hae : Heads.AddsEnd t u) (he : u = { t with line := u.line })
    (hBu : u.line.length < 2 ^ 62) (hu : u ∈ tasks) (himp : implements t = false) {id : String}
    (hid : id ∈ attestedInputs s t t.«at») : id ∈ attestedInputs { s with tasks, rows, planRoles } u u.«at» := by sorry

set_option maxHeartbeats 1000000 in
/-- G22: a version of the plan. A task of an id where a started task stood is that task, its line extended by its retro
and merge (so read as it, `reads_prefix`; its attested inputs kept, `attested_replan`); any other task is unstarted and
holds no joined inputs; the version meets the plan contract, each of its attesting steps at a step place
(`AttestsAtSteps`). It reads no run since the C8 drop (ProgressProof 2026-12-20). -/
theorem kept_replan {s : State} {tasks : List Task} {rows : List Row} {planRoles : List String}
    (hK : JoinedHeadKept s) (hN : (s.tasks.map (·.id)).Nodup) (hSt : Heads.StartsKept s)
    (hB : ∀ u ∈ tasks, u.line.length < 2 ^ 62) (hIA : ∀ u ∈ tasks, Rows.ImplementsAtSteps u)
    (hkeep : ∀ t ∈ s.tasks, ¬ Unstarted t → ∃ t' ∈ tasks, t' = { t with line := t'.line } ∧ t.line <+: t'.line ∧
      (∀ st ∈ t'.line.drop t.line.length, st.phase = Retro ∨ st.phase = Merging) ∧
      (t'.line ≠ t.line → t.state ≠ TaskPassed))
    (hnew : ∀ t' ∈ tasks, (∀ t ∈ s.tasks, t.id = t'.id → Unstarted t) → Unstarted t')
    (hnd : (tasks.map (·.id)).Nodup) (hP : ∀ t' ∈ tasks, implements t' = false → t'.needs ≠ [])
    (hI : ∀ t' ∈ tasks, ImplementingImplements t') (hAS : ∀ t' ∈ tasks, AttestsAtSteps t')
    (hJI : ∀ t' ∈ tasks, (∀ t ∈ s.tasks, t.id = t'.id → Unstarted t) → t'.joinedHead = "" → t'.joinedInputs = []) :
    JoinedHeadKept { s with tasks, rows, planRoles } := by sorry

/-! ## The version writes of a running change (`VersionRules`, LEGION 2026-12-19 05:54:34Z and 09:17:15Z) -/

/-- A task the version writes is of a task of the version: a task of the plan in force kept as it stands, or one of
the version's text (an unstarted task of the plan in force given the version's line and needs, or a task new to the
plan), not started, where every task of the plan in force of its id waits at no act. -/
theorem mem_written {s : State} {v : VersionRules.Version} (hN : (s.tasks.map (·.id)).Nodup) {u' : Task}
    (h : u' ∈ VersionRules.written s v) :
    ∃ t ∈ v.tasks, u'.id = t.id ∧ (u' ∈ s.tasks ∨
      ((∀ u ∈ s.tasks, u.id = t.id → Unstarted u) ∧ u'.line = t.line ∧ u'.needs = t.needs ∧ Unstarted u')) := by sorry

/-- G (versionKept): a version whose request is the judge's to place is written and starts nothing; every task of the
plan in force finished or waiting at no act, so none waits for its attestation; no task it adds or keeps waiting at no
act has a run at or before its place. -/
theorem kept_versionKept {s : State} {v : VersionRules.Version} (hK : JoinedHeadKept s)
    (hN : (s.tasks.map (·.id)).Nodup)
    (hfin : ∀ t ∈ s.tasks, (t.state = TaskPassed ∨ isDone t = true ∨ Unstarted t) ∧ t.wait = "")
    (_hkeep : ∀ t ∈ s.tasks, ∃ t' ∈ v.tasks, t'.id = t.id)
    (hP : ∀ t' ∈ v.tasks, implements t' = false → t'.needs ≠ []) (hI : ∀ t' ∈ v.tasks, ImplementingImplements t')
    (hAS : ∀ t' ∈ v.tasks, AttestsAtSteps t')
    (hJI : ∀ t' ∈ VersionRules.written s v, (∀ t ∈ s.tasks, t.id = t'.id → Unstarted t) → t'.joinedHead = "" →
      t'.joinedInputs = [])
    (hIA : ∀ u ∈ VersionRules.written s v, Rows.ImplementsAtSteps u) :
    JoinedHeadKept { s with tasks := VersionRules.written s v } := by sorry

/-- The change a version or the judge opens (`VersionRules.openChange`): the runs cleared, each task kept but for its
mark of ended work and the verifying merge made done. Each task the field reads has a joined head, waits at no act, or
ended, so it keeps `JGt` with no attested input to read. -/
theorem kept_openChange {s : State} {w : List Task} (hP : ∀ u ∈ w, implements u = false → u.needs ≠ [])
    (hG : ∀ u ∈ w, Reads s.attests u → u.joinedHead ≠ "" ∨ Unstarted u ∨ isDone u = true)
    (hJ : ∀ u ∈ w, Reads s.attests u → u.joinedHead = "" → u.joinedInputs = [])
    (hI : ∀ u ∈ w, ImplementingImplements u) (hAS : ∀ u ∈ w, Heads.AttestsAtSteps u)
    (hIA : ∀ u ∈ (VersionRules.openChange s w).tasks, Rows.ImplementsAtSteps u) :
    JoinedHeadKept (VersionRules.openChange s w) := by sorry

/-- **A version over an issue in verifying that adds a task opens the next change** (`EngineWrite.versionChange`): every
task of the plan in force finished, waiting for nothing; the version's plan contracts. -/
theorem kept_versionChange {s : State} {v : VersionRules.Version} (hK : JoinedHeadKept s)
    (hN : (s.tasks.map (·.id)).Nodup)
    (hfin : ∀ t ∈ s.tasks, (t.state = TaskPassed ∨ isDone t = true) ∧ t.wait = "")
    (hP : ∀ t' ∈ v.tasks, implements t' = false → t'.needs ≠ []) (hI : ∀ t' ∈ v.tasks, ImplementingImplements t')
    (hAS : ∀ t' ∈ v.tasks, AttestsAtSteps t')
    (hJI : ∀ t' ∈ VersionRules.written s v, (∀ t ∈ s.tasks, t.id = t'.id → Unstarted t) → t'.joinedHead = "" →
      t'.joinedInputs = [])
    (hIA : ∀ u ∈ (VersionRules.openChange s (VersionRules.written s v)).tasks, Rows.ImplementsAtSteps u) :
    JoinedHeadKept (VersionRules.openChange s (VersionRules.written s v)) := by sorry

/-- **The judge of the close opens the change a kept request waited for** (`EngineWrite.keptChange`): every task of the
plan in force finished or waiting at no act, waiting for nothing. -/
theorem kept_keptChange {s : State} (hK : JoinedHeadKept s)
    (hfin : ∀ t ∈ s.tasks, (t.state = TaskPassed ∨ isDone t = true ∨ Unstarted t) ∧ t.wait = "")
    (hIA : ∀ u ∈ (VersionRules.openChange s s.tasks).tasks, Rows.ImplementsAtSteps u) :
    JoinedHeadKept (VersionRules.openChange s s.tasks) := by sorry

/-! ## Every write -/

/-- **A write from an issue out of the workflow leaves it out, or opens a new generation** that keeps
`JoinedHeadKept` (its one task implements, on a plan that attests nothing). -/
theorem write_out_jh {s s' : State} {Q R : List (String × Int64)} (hw : EngineWrite s s' Q R)
    (ho : s.outOfWorkflow = true) (hC' : Rows.Contract s') : s'.outOfWorkflow = true ∨ JoinedHeadKept s' := by sorry

set_option maxHeartbeats 1000000 in
/-- **Every engine write keeps `JoinedHeadKept`** or takes the issue out of the workflow, from a state that meets the
rows' contract, to one that meets it (the contract on acts, `ActsOKN`, gives the latter): each write by its premises
(`Fact.lean`); a version of the plan reads `Heads.StartsKept` (the heads' invariant gives it in the workflow). -/
theorem write_joinedHeadKept {s s' : State} {Q R : List (String × Int64)} (hw : EngineWrite s s' Q R)
    (hK : JoinedHeadKept s) (hC : Rows.Contract s) (hC' : Rows.Contract s')
    (hSt : s.outOfWorkflow = true ∨ Heads.StartsKept s) : s'.outOfWorkflow = true ∨ JoinedHeadKept s' := by sorry

/-! ## Acts, closes, facts -/

/-- What the acts' walk reads of a state: the issue out of the workflow, or `JoinedHeadKept` with the rows' contract;
`HeadsInv` (a version reads `StartsKept`), and the tasks' distinct ids. -/
def JHA (s : State) : Prop :=
  (s.outOfWorkflow = true ∨ (JoinedHeadKept s ∧ Rows.Contract s)) ∧ Heads.HeadsInv s ∧ (s.tasks.map (·.id)).Nodup

/-- Every core event keeps `JHA`, under the event's contracts (`step_joinedHeadKept`, `Heads.step_headsInv`). -/
theorem step_jha {s : State} {e : Event} (h : JHA s)
    (hM : e.kind = EventAwaitAgent → Progress.StartMatches s e.agentStart)
    (hR : e.kind = EventReport → SelfCovStep.ReportOK s e.report)
    (hC : e.kind = EventReport → e.report.read.head = "" ∨ e.report.read.head = e.report.commit)
    (hRh : e.kind = EventReport → Heads.ReportOfStep s e.report)
    (hcm : e.kind = EventReport → Progress.ReportCommits e.report)
    (hP : e.kind = EventPullRequest → Heads.PullOfStep e.pullRequest) : JHA (step s e).1 := by sorry

/-- Every engine write keeps `JHA`, to a state that meets the contract with its rows sorted. -/
theorem write_jha {s s' : State} {Q R : List (String × Int64)} (hw : EngineWrite s s' Q R) (h : JHA s)
    (hC : Progress.Contract s') (hr : Heads.RowsSorted s'.rows) : JHA s' := by sorry

/-- **Every act list the contract on acts admits keeps `JHA`**, read as `Heads.ActsHeads` reads it, each report's read
naming its commit, and ends where `final` holds. -/
theorem acts_jha {guard : State → Act → Prop} {final : State → Prop} :
    ∀ (acts : List Act) (s : State) (P : List (String × Int64)), JHA s →
      ActsOKN step guard final s P acts → Heads.ActsHeads s acts → ReadsCommit acts →
      JHA (runActs step s acts) ∧ final (runActs step s acts)
  := by sorry

/-- The acts after the close's `AgentAvailable` carry no report (`AvailAct`: a run's end or start, or a `SettleStart`),
so each report's read names its commit. -/
theorem readsCommit_of_avail {final : State → Prop} : ∀ (post : List Act) (x : State) (P : List (String × Int64)),
    ActsOKN step AvailAct final x P post → ReadsCommit post
  := by sorry

/-- **The close of a fact keeps `JHA`**: its `Settle`, the engine's acts inside it, its `AgentAvailable`, and the acts
after it. -/
theorem close_jha (s : State) (at_ : Core.Time) (mid post : List Act) (h : JHA s) (hCl : CloseOKN step at_ mid post s)
    (hM : Heads.ActsHeads (step s (NewSettle at_)).1 mid) (hP : Heads.ActsHeads (availOf step s at_ mid) post)
    (hRC : ReadsCommit mid) :
    JHA (closeFact step s at_ mid post) := by sorry

/-- **Every fact keeps `JoinedHeadKept`** with the rows' contract, or leaves the issue out of the workflow: its acts and
its close's acts as `FactActsN` admits them and as `Heads.ActsHeads` reads them, each report's read naming its commit,
from a state that keeps `HeadsInv` with distinct ids. -/
theorem factOf_joinedHeadKept {s : State} {acts : List Act} {at_ : Core.Time} {mid post : List Act}
    (hJ : s.outOfWorkflow = true ∨ (JoinedHeadKept s ∧ Rows.Contract s)) (hH : Heads.HeadsInv s)
    (hN : (s.tasks.map (·.id)).Nodup) (hF : FactActsN step at_ mid post s [] acts) (hA : Heads.ActsHeads s acts)
    (hM : Heads.ActsHeads (step (runActs step s acts) (NewSettle at_)).1 mid)
    (hP : Heads.ActsHeads (availOf step (runActs step s acts) at_ mid) post)
    (hRC : ReadsCommit acts ∧ ReadsCommit mid) :
    (factOf step s acts at_ mid post).outOfWorkflow = true ∨
      (JoinedHeadKept (factOf step s acts at_ mid post) ∧ Rows.Contract (factOf step s acts at_ mid post)) := by sorry

end JHWalk
end Workflow



end ProgressLine
