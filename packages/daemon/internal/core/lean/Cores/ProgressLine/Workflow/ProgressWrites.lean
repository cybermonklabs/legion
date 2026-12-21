import Cores.ProgressLine.Workflow.ProgressReportRound
import Cores.ProgressLine.Workflow.ProgressKept

namespace ProgressLine
open _root_.Workflow

/-!
# Each engine write keeps the invariant within a fact (`WriteKeeps`)

INFRA-6532. `writeKeeps` is the intended invariant for engine writes between core events. It is not proved on the
current model: `writeKeeps_cx` and `Writes.ledger_gitHub_cx` expose a ranked pull request newly merged to main while
the event pull request stays empty. `mergeTakes` then exempts no task. The separate branch-replacement route is refused
by the explicit `KeepsBranchMerge` assumption, which is not true of main's replacement-open route
(`Writes.ReviewRoutes.gitHub_route_breaks`, `gitHub_route_refused`).

The frame proofs below are being refitted to the task's ranked pull request. `ledger_startRun_cx`,
`carried_idle_cx`, `ledger_moves_cx`, `ledger_engineMove_cx`, and `keeps_closeHeld_cx` identify other existing
statements whose scalar or shape-only premises do not establish the task-owned clauses. Those statements remain
unproved, without an added exclusion or premise. The following is the intended proof decomposition, not a claim that
the listed statements have been checked:

- a read's answer, a step's pass head, a join asked again and a join's row finished write fields `Carried` does not
  read (`Keeps`, `keeps_withSame`);
- a join's answer and an engine move to a step exempt the task they leave to start (`Q`), and every other task of the
  state stands as it stood (`ledger_withTask`); the move's handoff cleared writes rows and linked pull requests alone
  (`clearHandoff_frame`, `moveWrite_frame`);
- the start of a run opens the run its task, running idle at that step, carries (`OpenRunAt`, `ledger_startRun`);
  beside it the runs, entries and rows it writes are read by no clause of `Carried` (`ledger_frame`);
- the end of a run that is over leaves its idle task owed a new start there, or the task stands at no step, at place 0
  (`RunOver`, `ledger_runEnd`);
- an engine move to finished leaves its task verifying or done, waiting for nothing, and to passed leaves it at its
  line's end on a plan that attests (`ledger_engineMove`);
- a fall of the close hold leaves each task idle at its merge exempt where the merge is to main (`closeTakes`,
  `keeps_closeHeld`); the wait of a merging task for its attestation and a ready task's join start leave the task
  settled (`Settled`, `ledger_waitAttest`, `ledger_readyJoin`); a retro opened changes no open run's task, place or
  generation (`ledger_retroOpens`);
- the leave and the end change leave every task done, but the merging task of an ended change verifying, and every
  task waiting for nothing; the leave also takes the issue out of the workflow, which `Ledger` does not read: a done or
  verifying task carries what it must in any state, and none is passed (`ledger_endTasks`);
- a new generation with no plan rows leaves its one task unstarted or done (`ledger_newRun`); the default plan at the
  close leaves one unstarted task (`ledger_defaultPlan`); a re-admission that carries its run leaves each carried task
  as it stood, a wait for an agent ended, and owes the start of each running task at a step (`ledger_readmitCarried`);
- a tree member's clear leaves the issue's pull request unmerged and owes the start of each idle task at a step with
  no owed start and no open run (`memberStarts`, `ledger_treeClear`); the run's start recorded leaves each task at the
  step it stood at, every task at place 0 or at a first step that is no retro and no merge (`ledger_runStarted`); a
  version of the plan extends a started task's line by retros and merges, a passed task's line kept
  (`ledger_replan`);
- the engine's ancestry read writes `passedHeadOnMain` alone (`keeps_ancestry`);
- no clause of `Carried` reads the running steps, the issue's place in the workflow, its move time, its told marks, its
  rows, its owner or tree, whether its tree waits, or its children wait (`Keeps`);
- the engine's review handler and its settle of a review round (`EngineWrite.reviewHandler`, `EngineWrite.roundSettle`,
  `ReviewHandler.lean`) write the review consumed, refusals and decisions on rows and linked pull requests, evidence,
  told marks, and the moves of Go's `transition`, which hand each moved task's start off to the fact and write no owed
  start, run, held start or occupant. Each task such a write leaves is the task it was field by field, a task that
  carries what it must in any state (finished, passed at its line's end, or waiting for its attestation: `Settled`), or
  a task idle at a step (`Moves`); one idle at a step where the state before held no idle task of its id is a start the
  write handed off (`handedOff`), and one that was idle there carries the history it carried (`ledger_moves`). A round
  that rejects or approves is open, which for a loaded task (`LoadedState`) means running at a step (`running_of_open`).
  A passed task's round is not judged (`passed_round_unjudged`); the premise that the task is loaded matters
  (`odd_round_breaks`); without the handed-off starts the review writes break the ledger (`handoff_route_breaks`).
-/

namespace Workflow
namespace Progress
namespace Writes

/-! ## Lists -/

theorem getD_lt {α : Type} {l : List α} {k : Nat} (h : k < l.length) (d : α) : l.getD k d = l[k] := by sorry

theorem getD_ge {α : Type} {l : List α} {k : Nat} (h : l.length ≤ k) (d : α) : l.getD k d = d := by sorry

theorem getD_set_ne {α : Type} {l : List α} {i k : Nat} {x d : α} (h : i ≠ k) :
    (l.set i x).getD k d = l.getD k d := by sorry

theorem mem_getD {l : List Task} {u : Task} (h : u ∈ l) : ∃ k, k < l.length ∧ l.getD k default = u := by sorry

theorem getD_mem {l : List Task} {k : Nat} (h : k < l.length) : l.getD k default ∈ l := by sorry

/-! ## The fields of a task `Carried` reads -/

/-- Two tasks agree on the fields `Carried` and `invalidAgentWait` read, including the pull fields at a merge. -/
def Same (t' t : Task) : Prop :=
  t'.id = t.id ∧ t'.line = t.line ∧ t'.«at» = t.«at» ∧ t'.state = t.state ∧ t'.wait = t.wait ∧
    t'.ownersRetro = t.ownersRetro ∧
    (StandsAtMerge t → t'.pullState = t.pullState ∧ t'.pullMergedIntoIssueBase = t.pullMergedIntoIssueBase)

theorem Same.refl (t : Task) : Same t t := by sorry

theorem stepAt_line {t' t : Task} (h : t'.line = t.line) (p : Int64) : stepAt t' p = stepAt t p := by sorry

theorem stepAt_zero (t : Task) : stepAt t 0 = (default, false) := by sorry

theorem Same.phase {t' t : Task} (h : Same t' t) : phaseAt t' = phaseAt t := by sorry

theorem Same.idle {t' t : Task} (h : Same t' t) : Idle t' ↔ Idle t := by sorry

/-- A task written at index `i` that agrees with the task there field by field. -/
theorem same_set {l : List Task} {i : Nat} {x : Task} (hx : Same x (l.getD i default)) (k : Nat) :
    Same ((l.set i x).getD k default) (l.getD k default) := by sorry

/-- Lists that agree field by field have the same ids. -/
theorem ids_of_same {l' l : List Task} (hlen : l'.length = l.length)
    (h : ∀ k, Same (l'.getD k default) (l.getD k default)) : l'.map (·.id) = l.map (·.id) := by sorry

/-- The held start `w` is as valid in `s'` as in `s` where the generation, the owner's architect and the task the
start's id finds agree on what `invalidAgentWait` reads. -/
theorem invalidAgentWait_eq {s s' : State} {w : AgentWaiter} (hg : s'.generation = s.generation)
    (ho : s'.ownArchitect = s.ownArchitect) (hidx : taskIndex s'.tasks w.task = taskIndex s.tasks w.task)
    (hT : Same (s'.tasks.getD (taskIndex s.tasks w.task).1 default)
      (s.tasks.getD (taskIndex s.tasks w.task).1 default)) :
    invalidAgentWait s' w = invalidAgentWait s w := by sorry

/-! ## What a task carries, read again after a write -/

theorem startOwed_of {s s' : State} {t' t : Task} (ho : s'.owed = s.owed) (hid : t'.id = t.id)
    (hat : t'.«at» = t.«at») (h : StartOwed s t) : StartOwed s' t' := by sorry

theorem openRunAt_of {s s' : State} {t' t : Task} (hr : ∀ r ∈ s.openRuns, r ∈ s'.openRuns)
    (hg : s'.generation = s.generation) (hid : t'.id = t.id) (hat : t'.«at» = t.«at») (h : OpenRunAt s t) :
    OpenRunAt s' t' := by sorry

theorem heldStart_of {s s' : State} {t' t : Task} {i : Nat} (hw : s'.agentWaiters = s.agentWaiters)
    (hg : s'.generation = s.generation) (hid : t'.id = t.id) (hat : t'.«at» = t.«at»)
    (hinv : ∀ w : AgentWaiter, w.task = t.id → invalidAgentWait s' w = invalidAgentWait s w)
    (h : HeldStart s t i) : HeldStart s' t' i := by sorry

/-- The ranked pull request of an idle task at its merge, as `Carried` currently reads it: merged only into the issue's
base or with the close held. This is not the run-bound pull request selection needed for a standing merge. -/
def MergeHeld (s : State) (t : Task) : Prop :=
  t.pullState = PullRequestMerged → t.pullMergedIntoIssueBase = true ∨ s.closeHeld = true

/-- The clauses of `Carried` that read only the task's line, place, state and wait, and whether the plan attests. -/
def Local (attests : Bool) (t : Task) : Prop :=
  (t.state = TaskRunning ∨ t.state = TaskPassed ∨ t.state = TaskVerifying ∨ t.state = TaskDone) ∧
    (t.wait = "" ∨ t.state = TaskRunning ∧ (t.wait = WaitAgent ∨ t.wait = WaitJoin ∨ t.wait = WaitAttestation)) ∧
    (t.state = TaskRunning → (stepAt t t.«at»).2 = true ∨ t.«at» = 0 ∧ t.wait = "") ∧
    (t.state = TaskPassed ∨ t.wait = WaitAttestation → attests = true) ∧
    (t.state = TaskPassed → Int64.ofNat t.line.length < t.«at» + 1 ∧ 0 < t.line.length) ∧
    (t.wait = WaitAttestation → implements t = true → merges t = true)

/-- `Carried`, its clauses grouped by what they read: the task and the plan (`Local`), the merge an idle task at its
merge reads (`MergeHeld`), the history of an idle task, and the held start of a task waiting for its agent. Proved by
normalizing the order of the conjunctions, so a reordering of `Carried`'s clauses leaves it. -/
theorem carried_iff (s : State) (t : Task) : Carried s t ↔
    Local s.attests t ∧ (Idle t → phaseAt t = Merging → MergeHeld s t) ∧ (Idle t → IdleCarried s t) ∧
      (t.state = TaskRunning → t.wait = WaitAgent → ∃ i, HeldStart s t i) := by sorry

/-- A running task stands at a step of its line, or has not started: at place 0, waiting for nothing. -/
theorem Local.running {a : Bool} {t : Task} (h : Local a t) (hr : t.state = TaskRunning) :
    (stepAt t t.«at»).2 = true ∨ t.«at» = 0 ∧ t.wait = "" := by sorry

theorem implements_line {t' t : Task} (h : t'.line = t.line) : implements t' = implements t := by sorry

theorem merges_line {t' t : Task} (h : t'.line = t.line) : merges t' = merges t := by sorry

/-- `Local` reads only fields `Same` keeps. -/
theorem Local.frame {a : Bool} {t' t : Task} (hT : Same t' t) (h : Local a t) : Local a t' := by sorry

/-- `Carried` read in `s'` from `s`: the task's fields agree, the plan attests as it did, and the merge an idle task at
its merge reads, the history of an idle task and of a task waiting for its agent carry over. -/
theorem carried_frame {s s' : State} {t' t : Task} (hT : Same t' t) (hat : s'.attests = s.attests)
    (hmq : Idle t → phaseAt t = Merging → MergeHeld s t → MergeHeld s' t')
    (hidle : Idle t → IdleCarried s t → IdleCarried s' t')
    (hheld : t.state = TaskRunning → t.wait = WaitAgent → ∀ i, HeldStart s t i → HeldStart s' t' i)
    (h : Carried s t) : Carried s' t' := by sorry

/-- `Carried` read in `s'` from `s` where `s'` keeps every field `Carried` reads outside the tasks (the open runs as
`hrun` gives them, the merge as `hmq` does), and the task `invalidAgentWait` finds for the task's id agrees field by
field. -/
theorem carried_keeps {s s' : State} {t' t : Task} (hg : s'.generation = s.generation)
    (ha : s'.ownArchitect = s.ownArchitect) (hat : s'.attests = s.attests) (ho : s'.owed = s.owed)
    (hrun : Idle t → OpenRunAt s t → IdleCarried s' t') (hw : s'.agentWaiters = s.agentWaiters)
    (hmq : Idle t → phaseAt t = Merging → MergeHeld s t → MergeHeld s' t')
    (hidx : taskIndex s'.tasks t.id = taskIndex s.tasks t.id)
    (hfound : Same (s'.tasks.getD (taskIndex s.tasks t.id).1 default) (s.tasks.getD (taskIndex s.tasks t.id).1 default))
    (hT : Same t' t) (h : Carried s t) : Carried s' t' := by sorry

/-- The open runs only grow: the open run a task carried stays. -/
theorem run_kept {s s' : State} {t' t : Task} (hr : ∀ r ∈ s.openRuns, r ∈ s'.openRuns)
    (hg : s'.generation = s.generation) (hT : Same t' t) (_ : Idle t) (h : OpenRunAt s t) : IdleCarried s' t' := by sorry

/-- A passed task stands at its line's end, which `Ledger` reads of every task, exempt or not. -/
def PassedEnd (t : Task) : Prop :=
  t.state = TaskPassed → Int64.ofNat t.line.length < t.«at» + 1 ∧ 0 < t.line.length

/-- `Ledger`, its two parts named: every task's place at its line's end where it passed, and every task's history but
an exempt one's. -/
theorem ledger_iff (P : List (String × Int64)) (s : State) :
    Ledger P s ↔ ∀ t ∈ s.tasks, PassedEnd t ∧ ((t.id, t.«at») ∉ P → Carried s t) := by sorry

theorem Ledger.passed {P : List (String × Int64)} {s : State} {t : Task} (h : Ledger P s) (ht : t ∈ s.tasks) :
    PassedEnd t := by sorry

theorem Ledger.carried {P : List (String × Int64)} {s : State} {t : Task} (h : Ledger P s) (ht : t ∈ s.tasks)
    (hn : (t.id, t.«at») ∉ P) : Carried s t := by sorry

theorem ledger_intro {P : List (String × Int64)} {s : State} (hp : ∀ t ∈ s.tasks, PassedEnd t)
    (hc : ∀ t ∈ s.tasks, (t.id, t.«at») ∉ P → Carried s t) : Ledger P s := by sorry

theorem PassedEnd.frame {t' t : Task} (hT : Same t' t) (h : PassedEnd t) : PassedEnd t' := by sorry

theorem passedEnd_of_ne {t : Task} (h : t.state ≠ TaskPassed) : PassedEnd t := by sorry

theorem ledger_mono {P E : List (String × Int64)} {s : State} (hE : ∀ x, x ∉ E → x ∉ P) (h : Ledger P s) :
    Ledger E s := by sorry

theorem not_mem_append_filter {P Q : List (String × Int64)} {x : String × Int64}
    (h : x ∉ (P ++ Q).filter fun p => p ∉ ([] : List (String × Int64))) : x ∉ P ∧ x ∉ Q := by sorry

theorem mem_handOffs {s : State} {u : Task} (hu : u ∈ s.tasks) (hr : u.state = TaskRunning)
    (hs : (stepAt u u.«at»).2 = true) (hw : u.wait = "" ∨ u.wait = WaitAgent) : (u.id, u.«at») ∈ handOffs s := by sorry

/-! ## Writes that keep every field `Carried` reads -/

/-- `s'` keeps every field outside the tasks that `Carried` reads, the merge an idle task at its merge reads unless the
task is exempt by `X`, and its tasks agree with `s`'s field by field. -/
structure Keeps (X : List (String × Int64)) (s s' : State) : Prop where
  gen : s'.generation = s.generation
  arch : s'.ownArchitect = s.ownArchitect
  attests : s'.attests = s.attests
  owed : s'.owed = s.owed
  runs : s'.openRuns = s.openRuns
  waiters : s'.agentWaiters = s.agentWaiters
  mergeHeld : ∀ k, k < s.tasks.length → Idle (taskAt s k) → phaseAt (taskAt s k) = Merging →
    ((taskAt s k).id, (taskAt s k).«at») ∉ X → MergeHeld s (taskAt s k) → MergeHeld s' (taskAt s' k)
  len : s'.tasks.length = s.tasks.length
  tasks : ∀ k, Same (s'.tasks.getD k default) (s.tasks.getD k default)

/-- A write of no field `Carried` reads. -/
theorem Keeps.same {s s' : State} (hg : s'.generation = s.generation) (ha : s'.ownArchitect = s.ownArchitect)
    (hat : s'.attests = s.attests) (ho : s'.owed = s.owed) (hr : s'.openRuns = s.openRuns)
    (hw : s'.agentWaiters = s.agentWaiters) (hc : s'.closeHeld = s.closeHeld)
    (ht : s'.tasks = s.tasks) : Keeps [] s s' := by sorry

theorem ledger_keeps {P E X : List (String × Int64)} {s s' : State} (hK : Keeps X s s')
    (hE : ∀ x, x ∉ E → x ∉ P ∧ x ∉ X) (hL : Ledger P s) : Ledger E s' := by sorry

/-! Synthetic controls: the event pull request is empty, independently of the task's ranked pull request. -/
def cxMergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "mer" }
def cxMainTask : Task :=
  { (default : Task) with
    id := "m", line := [cxMergeStep], «at» := 1, state := TaskRunning,
    pullState := PullRequestMerged }
def cxBranchTask : Task := { cxMainTask with pullMergedIntoIssueBase := true }
def cxOpenTask : Task := { cxMainTask with pullState := PullRequestOpen }
def cxMainState : State := { (default : State) with tasks := [cxMainTask] }
def cxBranchState : State := { (default : State) with tasks := [cxBranchTask] }
def cxOpenState : State := { (default : State) with tasks := [cxOpenTask] }
def cxRun : OpenRun := { (default : OpenRun) with task := "m", place := 1 }

/-- The revised frame refuses a write that replaces a ranked branch merge. -/
theorem keeps_withSame_cx :
    ¬ Same cxOpenTask (cxBranchState.tasks.getD 0 default) ∧
    ¬ Keeps [] cxBranchState (withTask cxBranchState 0 cxOpenTask) := by sorry

/-- A write of one task that keeps its shape and ranked merge fields keeps every task's history. -/
theorem keeps_withSame (s : State) (i : Nat) (x : Task) (hx : Same x (s.tasks.getD i default)) :
    Keeps [] s (withTask s i x) := by sorry

/-- The running steps are read by no clause of `Carried`. -/
theorem keeps_snapshot (s : State) (ra : List AgentOccupant) : Keeps [] s { s with runningAgents := ra } := by sorry

/-- Whether the issue wants agents is read by no clause of `Carried`. -/
theorem keeps_wanted (s : State) (out : Bool) : Keeps [] s { s with outOfWorkflow := out } := by sorry

/-! ## The end of a run -/

/-- The end of a run that is over keeps every task's history: an idle task at a step whose open run it ends is owed a
new start at that place (`RunOver`); an idle task at no step stands at place 0, which it carries. -/
theorem ledger_runEnd {P : List (String × Int64)} {s : State} {r : OpenRun} (hover : RunOver s r)
    (hL : Ledger P s) : Ledger P { s with openRuns := s.openRuns.erase r } := by sorry

/-! ## The start of a run -/


section StartRunCounterexample

local instance (s : State) (t : Task) : Decidable (∃ i, HeldStart s t i) :=
  decidable_of_iff (∃ i, i < s.agentWaiters.length ∧ HeldStart s t i)
    ⟨fun ⟨i, _, h⟩ => ⟨i, h⟩, fun ⟨i, h⟩ => ⟨i, h.1, h⟩⟩

set_option synthInstance.maxSize 1024 in
local instance (s : State) (t : Task) : Decidable (Carried s t) := by unfold Carried IdleCarried; infer_instance

/-- The former scalar start guard admits a ranked main-merged task that the task-owned guard rejects. -/
theorem ledger_startRun_scalar_guard_cx :
    cxRun.generation = cxMainState.generation ∧
      (∀ t ∈ cxMainState.tasks, t.id = cxRun.task → t.«at» = cxRun.place →
        t.state = TaskRunning ∧ t.wait = "" ∧ (stepAt t t.«at»).2 = true ∧
          (phaseAt t = Merging → cxMainState.pullRequest.state = PullRequestMerged →
            cxMainState.pullRequest.mergedIntoIssueBase = true ∨ cxMainState.closeHeld = true)) ∧
      ¬ (phaseAt cxMainTask = Merging → cxMainTask.pullState = PullRequestMerged →
        cxMainTask.pullMergedIntoIssueBase = true ∨ cxMainState.closeHeld = true) ∧
      Ledger [("m", 1)] cxMainState ∧
      ¬ Ledger (([("m", (1 : Int64))] ++ []).filter fun p => p ∉ [(cxRun.task, cxRun.place)])
        { cxMainState with openRuns := cxMainState.openRuns ++ [cxRun] } := by sorry

end StartRunCounterexample

/-- Starting a run keeps the ledger where the started task's merge guard holds. -/
theorem ledger_startRun {P : List (String × Int64)} {s : State} {r : OpenRun} (hg : r.generation = s.generation)
    (hrun : ∀ t ∈ s.tasks, t.id = r.task → t.«at» = r.place →
      t.state = TaskRunning ∧ t.wait = "" ∧ (stepAt t t.«at»).2 = true ∧
        (phaseAt t = Merging → t.pullState = PullRequestMerged →
          t.pullMergedIntoIssueBase = true ∨ s.closeHeld = true))
    (hL : Ledger P s) :
    Ledger ((P ++ []).filter fun p => p ∉ [(r.task, r.place)]) { s with openRuns := s.openRuns ++ [r] } := by sorry

/-- An open run a write adds that gives no start (the retro's starts, `EngineWrite.retroStart`, `retroRestart`): every
task carries what it carried, the open runs only growing. -/
theorem ledger_openRun {P : List (String × Int64)} {s : State} {r : OpenRun} (hL : Ledger P s) :
    Ledger ((P ++ []).filter fun p => p ∉ ([] : List (String × Int64))) { s with openRuns := s.openRuns ++ [r] } := by sorry

/-! ## Writes of one task -/

/-- A write of the task at index `i`, a task of the state, keeps the history of every other task: with distinct ids,
the task each held start of another task finds stands where it stood. The written task stands at its line's end where
it passed (`hxp`), and carries what `hx` gives or is exempt. -/
theorem ledger_withTask {P E : List (String × Int64)} {s : State} {i : Nat} {x : Task}
    (hN : (s.tasks.map (·.id)).Nodup) (hid : (s.tasks.getD i default).id = x.id) (hi : i < s.tasks.length)
    (hE : ∀ y : String × Int64, y ∉ E → y.1 ≠ x.id → y ∉ P) (hxp : PassedEnd x)
    (hx : (x.id, x.«at») ∉ E → Carried (withTask s i x) x) (hL : Ledger P s) : Ledger E (withTask s i x) := by sorry

/-- The answer of a join ends the task's wait for it and leaves its start owed: the task is exempt. -/
theorem ledger_joinAnswer {P : List (String × Int64)} {s : State} {i : Nat} {head : String} {inputs : List Input}
    {blocked : Bool} (hN : (s.tasks.map (·.id)).Nodup) (hj : (s.tasks.getD i default).wait = WaitJoin)
    (hL : Ledger P s) :
    Ledger ((P ++ [((s.tasks.getD i default).id, (s.tasks.getD i default).«at»)]).filter fun p =>
        p ∉ ([] : List (String × Int64)))
      (withTask s i { (s.tasks.getD i default) with
        wait := "", joinedHead := head, joinedInputs := inputs, joinBlocked := blocked }) := by sorry

/-- A task that is verifying or done and waits for nothing carries what it must. -/
theorem carried_done {s : State} {t : Task} (hd : isDone t = true) (hw : t.wait = "") : Carried s t := by sorry

/-! ## A re-admission that carries its run -/

/-- An orphan's re-admission that carries its run (`EngineWrite.readmitCarried`) writes each task where it stood, a
wait for an agent ended: a carried task carries what it carried, but where it runs at a step waiting for nothing, and
then the re-admission leaves its start owed (`handOffs`). A task waiting for its agent ran at a step, so it is one of
those. A task that has not started (place 0) carries that. The plan attests as it did. -/
theorem ledger_readmitCarried {P : List (String × Int64)} {s s' : State} (hlen : s'.tasks.length = s.tasks.length)
    (ht : ∀ k, k < s.tasks.length →
      taskAt s' k = { taskAt s k with
        wait := (if (taskAt s k).wait = WaitAgent then "" else (taskAt s k).wait),
        retroHeldTold := (taskAt s' k).retroHeldTold, joinUnqueued := (taskAt s' k).joinUnqueued,
        agentHeldByChildren := false, pullHead := (taskAt s' k).pullHead,
        pullMergeForward := (taskAt s' k).pullMergeForward })
    (hatt : s'.attests = s.attests) (hL : Ledger P s) :
    Ledger ((P ++ handOffs s').filter fun p => p ∉ ([] : List (String × Int64))) s' := by sorry

/-! ## A new generation, the default plan, the ancestry read and the tasks a write leaves unstarted -/

/-- A task that has not started (running at place 0, waiting for nothing) carries what it must in any state: it stands
at no step, so it is at no merge, waits for no agent, and carries that it has not started (`IdleCarried`). -/
theorem carried_unstarted {s : State} {t : Task} (h : Unstarted t) : Carried s t := by sorry

/-- A new generation with no plan rows (`EngineWrite.newRun`) leaves one task, the run's, unstarted (running at place
0, waiting for nothing) or done: each carries what it must in any state. -/
theorem ledger_newRun {E : List (String × Int64)} {s' : State} {st : TaskState} {a : Int64} {line : List LineStep}
    (ht : s'.tasks = [noPlanTask st a line]) (hcase : st = TaskRunning ∧ a = 0 ∨ st = TaskDone) : Ledger E s' := by sorry

/-- The default plan at the close (`EngineWrite.defaultPlanAtClose`) leaves one task, unstarted. -/
theorem ledger_defaultPlan {E : List (String × Int64)} {s : State} {line : List LineStep} :
    Ledger E { s with tasks := [{ (default : Task) with id := "default", line, state := TaskRunning, «at» := 0 }] } := by sorry

/-- **The leave and the end change** (`EngineWrite.endTasks`): every task ends done, but the merging task of an ended
change stands verifying (`leave = false`), and every task waits for nothing; the leave also takes the issue out of the
workflow, which `Ledger` does not read. A done or verifying task that waits for nothing carries what it must in any
state (`carried_done`), and none is passed, so the ledger holds of any list. -/
theorem ledger_endTasks {P : List (String × Int64)} {s : State} {ts : List Task} {leave : Bool}
    (hlen : ts.length = s.tasks.length)
    (ht : ∀ k, k < s.tasks.length → ts.getD k default =
      { taskAt s k with state := (if leave = false ∧ merges (taskAt s k) = true then TaskVerifying else TaskDone),
                        wait := "" }) :
    Ledger ((P ++ []).filter fun p => p ∉ ([] : List (String × Int64)))
      { s with tasks := ts, outOfWorkflow := leave || s.outOfWorkflow } := by sorry

/-- **The next change the engine opens over a plan** (`EngineWrite.versionChange`, `EngineWrite.keptChange`, LEGION
2026-12-19 05:54:34Z and 09:17:15Z, `VersionRules.opens_one_change`): each task it carries is a task of the plan in
force, passed at its line's end, done, or waiting at no act; each task it adds waits at no act. Each carries what it
must, and the change owes no start. -/
theorem ledger_openChange {P : List (String × Int64)} {s : State} {w : List Task}
    (hw : ∀ t ∈ w, t ∈ s.tasks ∨ Unstarted t)
    (hfin : ∀ t ∈ s.tasks, (t.state = TaskPassed ∨ isDone t = true ∨ Unstarted t) ∧ t.wait = "")
    (hL : Ledger P s) :
    Ledger ((P ++ []).filter fun p => p ∉ ([] : List (String × Int64))) (VersionRules.openChange s w) := by sorry

/-- **The version a kept request writes** (`EngineWrite.versionKept`): each task it writes is a task of the plan in
force, which carries what it must there and waits for nothing (so it holds no start), or waits at no act. -/
theorem ledger_versionKept {P : List (String × Int64)} {s : State} {v : VersionRules.Version}
    (hfin : ∀ t ∈ s.tasks, (t.state = TaskPassed ∨ isDone t = true ∨ Unstarted t) ∧ t.wait = "")
    (hL : Ledger P s) :
    Ledger ((P ++ []).filter fun p => p ∉ ([] : List (String × Int64)))
      { s with tasks := VersionRules.written s v } := by sorry

/-- The engine's ancestry read writes each task's `passedHeadOnMain` alone. -/
theorem keeps_ancestry {s : State} {tasks : List Task} (h : AncestryWrite s tasks) : Keeps [] s { s with tasks } := by sorry

/-! ## The review handler and the settle of a review round

The engine's review moves follow Go's `transition` (`ReviewHandler.lean`): they write no owed start, no run, no held
start and no occupant of the core's, and hand each moved task's start off to the fact (`handedOff`). Each task such a
write leaves is the task it was, field by field; a task that carries what it must in any state (`Settled`); or a task
idle at a step (`MovedTask`, `Moves`). -/

/-- A task that carries what it must in any state of a plan that attests as `a` says: `Local`, and neither idle nor
waiting for its agent, so it reads no history and no held start. -/
def Settled (a : Bool) (t : Task) : Prop := Local a t ∧ ¬ Idle t ∧ t.wait ≠ WaitAgent

/-- A review move keeps the task's ranked merge fields: `MoveTask` updates the plan place, state and waits but not a
pull request (`record/plan.go:1703-1744`). The task keeps its shape, is settled, or is idle at a step. -/
def MovedTask (a : Bool) (t' t : Task) : Prop :=
  t'.id = t.id ∧ t'.line = t.line ∧ (Same t' t ∨ Settled a t' ∨ Idle t' ∧ (stepAt t' t'.«at»).2 = true) ∧
    t'.pullState = t.pullState ∧ t'.pullMergedIntoIssueBase = t.pullMergedIntoIssueBase

theorem Same.trans {a b c : Task} (h1 : Same a b) (h2 : Same b c) : Same a c := by sorry

theorem Settled.frame {a : Bool} {t' t : Task} (hT : Same t' t) (h : Settled a t) : Settled a t' := by sorry

theorem MovedTask.refl (a : Bool) (t : Task) : MovedTask a t t := by sorry

theorem MovedTask.trans {a : Bool} {z y x : Task} (h1 : MovedTask a z y) (h2 : MovedTask a y x) :
    MovedTask a z x := by sorry

/-- A task verifying or done that waits for nothing is settled. -/
theorem settled_finished {a : Bool} {t : Task} (hd : t.state = TaskDone ∨ t.state = TaskVerifying)
    (hw : t.wait = "") : Settled a t := by sorry

/-- A task passed at its line's end, waiting for nothing, on a plan that attests, is settled. -/
theorem settled_passed {a : Bool} {t : Task} (hp : t.state = TaskPassed) (hw : t.wait = "") (ha : a = true)
    (hend : Int64.ofNat t.line.length < t.«at» + 1) (hlen : 0 < t.line.length) : Settled a t := by sorry

/-- A task running at a step and waiting for its attestation, on a plan that attests, is settled where it merges if
it implements. -/
theorem settled_waiting {a : Bool} {t : Task} (hr : t.state = TaskRunning) (hw : t.wait = WaitAttestation)
    (hs : (stepAt t t.«at»).2 = true) (ha : a = true) (hm : implements t = true → merges t = true) :
    Settled a t := by sorry

/-- A task running at a step and waiting for its join is settled. -/
theorem settled_join {a : Bool} {t : Task} (hr : t.state = TaskRunning) (hw : t.wait = WaitJoin)
    (hs : (stepAt t t.«at»).2 = true) : Settled a t := by sorry

/-- The fields outside the tasks that `Carried` reads, the same in `x` as in `s`. -/
def Frame (s x : State) : Prop :=
  x.generation = s.generation ∧ x.ownArchitect = s.ownArchitect ∧ x.attests = s.attests ∧ x.owed = s.owed ∧
    x.openRuns = s.openRuns ∧ x.agentWaiters = s.agentWaiters ∧ x.closeHeld = s.closeHeld

theorem Frame.refl (s : State) : Frame s s := by sorry

theorem Frame.trans {s x y : State} (h1 : Frame s x) (h2 : Frame x y) : Frame s y := by sorry

/-- Proves `Frame x y` where `y` writes no field of it. -/
macro "frame_rfl" : tactic => `(tactic| exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩)

/-- What a review write keeps of the state it starts from, `s`: every field outside the tasks `Carried` reads, the
number of tasks, and each task as `MovedTask` says. -/
structure Moves (s x : State) : Prop where
  frame : Frame s x
  len : x.tasks.length = s.tasks.length
  tasks : ∀ k, MovedTask s.attests (x.tasks.getD k default) (s.tasks.getD k default)

theorem Moves.refl (s : State) : Moves s s := by sorry

theorem Moves.trans {s x y : State} (h1 : Moves s x) (h2 : Moves x y) : Moves s y := by sorry

/-- A write of no task and no field of `Frame`. -/
theorem Moves.congr {s x y : State} (h : Moves s x) (hf : Frame x y) (ht : y.tasks = x.tasks) : Moves s y := by sorry

/-- A write of one task, `v` at index `i`, and of no field of `Frame`. -/
theorem Moves.put {s x y : State} {i : Nat} {v : Task} (h : Moves s x) (hf : Frame x y)
    (ht : y.tasks = putTask x.tasks i v) (hv : MovedTask x.attests v (x.tasks.getD i default)) : Moves s y := by sorry

/-- A frame of the invariant (`ProgressEntry.Fr`) keeps each task as the invariant reads it. -/
theorem Moves.of_fr {s : State} {a b : Stepping} (h : Moves s a.s) (f : ProgressEntry.Fr a b) : Moves s b.s := by sorry

/-- A write of the evidence alone. -/
theorem Moves.evidence {s : State} {a b : Stepping} (h : Moves s a.s) (he : EvidenceOnly a b) : Moves s b.s := by sorry

theorem Moves.arrived {s : State} {y : Stepping} (h : Moves s y.s) : Moves s (arrived y).s := by sorry

theorem Moves.mem {s x : State} (h : Moves s x) {t' : Task} (ht : t' ∈ x.tasks) :
    ∃ t ∈ s.tasks, MovedTask s.attests t' t := by sorry

theorem Moves.ids {s x : State} (h : Moves s x) : x.tasks.map (·.id) = s.tasks.map (·.id) := by sorry

/-- Every line of the written state is as short as the contract bounds the lines of `s` (`Rows.Contract`). -/
theorem Moves.bound {s x : State} (h : Moves s x) (hB : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62) (k : Nat) :
    (x.tasks.getD k default).line.length < 2 ^ 62 := by sorry

section IdleFrameCounterexamples

local instance (s : State) (t : Task) : Decidable (∃ i, HeldStart s t i) :=
  decidable_of_iff (∃ i, i < s.agentWaiters.length ∧ HeldStart s t i)
    ⟨fun ⟨i, _, h⟩ => ⟨i, h⟩, fun ⟨i, h⟩ => ⟨i, h.1, h⟩⟩

set_option synthInstance.maxSize 1024 in
local instance (s : State) (t : Task) : Decidable (Carried s t) := by unfold Carried IdleCarried; infer_instance

/-- Shape and state equality alone do not transport a task's ranked branch-merge history. -/
theorem carried_idle_cx :
    Frame cxBranchState cxBranchState ∧ Idle cxOpenTask ∧ (stepAt cxOpenTask cxOpenTask.«at»).2 = true ∧
      cxOpenTask.id = cxBranchTask.id ∧ cxOpenTask.line = cxBranchTask.line ∧ cxOpenTask.«at» = cxBranchTask.«at» ∧
      Idle cxBranchTask ∧ Carried cxBranchState cxBranchTask ∧ ¬ Carried cxBranchState cxOpenTask := by sorry

end IdleFrameCounterexamples

/-- An idle task keeps its history when its task-owned merge fields agree at a standing merge. -/
theorem carried_idle {s s' : State} {t' u : Task} (hF : Frame s s') (hi' : Idle t')
    (hs' : (stepAt t' t'.«at»).2 = true) (hid : t'.id = u.id) (hl : t'.line = u.line) (hat : t'.«at» = u.«at»)
    (hpull : StandsAtMerge u → t'.pullState = u.pullState ∧ t'.pullMergedIntoIssueBase = u.pullMergedIntoIssueBase)
    (hu : Idle u) (hC : Carried s u) : Carried s' t' := by sorry

section MovesCounterexample

local instance (s : State) (t : Task) : Decidable (∃ i, HeldStart s t i) :=
  decidable_of_iff (∃ i, i < s.agentWaiters.length ∧ HeldStart s t i)
    ⟨fun ⟨i, _, h⟩ => ⟨i, h⟩, fun ⟨i, h⟩ => ⟨i, h.1, h⟩⟩

set_option synthInstance.maxSize 1024 in
local instance (s : State) (t : Task) : Decidable (Carried s t) := by unfold Carried IdleCarried; infer_instance

/-- The old shape-only write is no longer a `Moves` frame and would otherwise lose the ledger. -/
theorem ledger_moves_cx :
    (cxBranchState.tasks.map (·.id)).Nodup ∧ ¬ Moves cxBranchState cxOpenState ∧
      handedOff cxBranchState cxOpenState = [] ∧ Ledger [] cxBranchState ∧ ¬ Ledger [] cxOpenState := by sorry

end MovesCounterexample

/-- A review write preserves each task's ranked merge fields or hands its start off. -/
theorem ledger_moves {P E : List (String × Int64)} {s s' : State} (hN : (s.tasks.map (·.id)).Nodup)
    (hM : Moves s s') (hE : ∀ x, x ∉ E → x ∉ P ∧ x ∉ handedOff s s') (hL : Ledger P s) : Ledger E s' := by sorry

/-! ### Computations that may err (`Option`) -/

/-- Every result of an `Option` computation meets `I`. -/
def Opt {α : Type} (I : α → Prop) (o : Option α) : Prop := ∀ x, o = some x → I x

theorem opt_pure {α : Type} {I : α → Prop} {a : α} (h : I a) : Opt I (pure a) := by sorry

theorem opt_failure {α : Type} {I : α → Prop} : Opt I (failure : Option α) := by sorry

theorem opt_some {α : Type} {I : α → Prop} {a : α} (h : I a) : Opt I (some a) := by sorry

theorem opt_bind {α β : Type} {I : β → Prop} {J : α → Prop} {m : Option α} {k : α → Option β}
    (hm : Opt J m) (hk : ∀ a, J a → Opt I (k a)) : Opt I (m >>= k) := by sorry

theorem opt_failure_bind {α β : Type} {I : β → Prop} {k : α → Option β} : Opt I ((failure : Option α) >>= k) := by sorry

theorem opt_ite {α : Type} {I : α → Prop} {c : Prop} [Decidable c] {a b : Option α} (ha : Opt I a)
    (hb : Opt I b) : Opt I (if c then a else b) := by sorry

theorem opt_mono {α : Type} {I J : α → Prop} {o : Option α} (h : Opt I o) (hIJ : ∀ x, I x → J x) : Opt J o := by sorry

/-- A loop in `Option` keeps an invariant each pass keeps, whether the pass goes on or stops. -/
theorem opt_forIn {α β : Type} (l : List α) (init : β) (f : α → β → Option (ForInStep β)) (I : β → Prop)
    (h0 : I init) (hf : ∀ a ∈ l, ∀ b, I b → Opt (fun r => I r.value) (f a b)) : Opt I (forIn l init f) := by sorry

/-- A branch, each side under its condition. -/
theorem opt_dite {α : Type} {I : α → Prop} {c : Prop} [Decidable c] {a b : Option α} (ha : c → Opt I a)
    (hb : ¬ c → Opt I b) : Opt I (if c then a else b) := by sorry

/-- A loop in `Option` whose state counts its passes: the pass over the element at index `j` starts at count `n + j`
and goes on at `n + j + 1`. -/
theorem opt_forIn_count {α β : Type} [Inhabited α] (l : List α) (b : β) (n : Nat)
    (f : α → β × Nat → Option (ForInStep (β × Nat))) (I : β → Prop) (h0 : I b)
    (hf : ∀ j, j < l.length → ∀ b', I b' →
      Opt (fun r => ∃ b'', r = ForInStep.yield (b'', n + j + 1) ∧ I b'') (f (l.getD j default) (b', n + j))) :
    Opt (fun r : β × Nat => I r.1) (forIn l (b, n) f) := by sorry

/-! ### The engine's finish of passed tasks -/

/-- What the engine's finish of passed tasks makes of a task: the task itself, or, where it was passed, done and waiting
for nothing (`engineFinishPass`). -/
def FinishTask (t' t : Task) : Prop :=
  t' = t ∨ t.state = TaskPassed ∧ t'.state = TaskDone ∧ t'.wait = "" ∧ t'.id = t.id ∧ t'.line = t.line ∧
    t'.pullState = t.pullState ∧ t'.pullMergedIntoIssueBase = t.pullMergedIntoIssueBase

structure Finish (s x : State) : Prop where
  frame : Frame s x
  len : x.tasks.length = s.tasks.length
  tasks : ∀ k, FinishTask (x.tasks.getD k default) (s.tasks.getD k default)

theorem Finish.refl (s : State) : Finish s s := by sorry

theorem FinishTask.trans {z y x : Task} (h1 : FinishTask z y) (h2 : FinishTask y x) : FinishTask z x := by sorry

theorem Finish.trans {s x y : State} (h1 : Finish s x) (h2 : Finish x y) : Finish s y := by sorry

theorem Finish.congr {s x y : State} (h : Finish s x) (hf : Frame x y) (ht : y.tasks = x.tasks) : Finish s y := by sorry

/-- The task at index `i`, passed in `s`, made done and waiting for nothing. -/
theorem Finish.done {s x : State} {i : Nat} (h : Finish s x) (hp : (s.tasks.getD i default).state = TaskPassed) :
    Finish s { x with tasks := putTask x.tasks i { x.tasks.getD i default with state := TaskDone, wait := "" } } := by sorry

theorem Finish.moves {s x : State} (h : Finish s x) : Moves s x := by sorry

/-- A tell of an input's head, under the engine's `keepCore`, writes the told marks alone. -/
theorem keepTell_eq (x : Stepping) (input source verdict head : String) :
    ∃ told, (keepCore x (tellInputHead x input source verdict head)).s = { x.s with told } := by sorry

/-- A tell of an input's head writes the told marks alone, so every task stands as it stood. -/
theorem keepTell_tasks (x : Stepping) (input source verdict head : String) :
    (keepCore x (tellInputHead x input source verdict head)).s.tasks = x.s.tasks := by sorry

theorem Finish.keepTell {s : State} {x : Stepping} {input source verdict head : String} (h : Finish s x.s) :
    Finish s (keepCore x (tellInputHead x input source verdict head)).s := by sorry

theorem Moves.keepTell {s : State} {x : Stepping} {input source verdict head : String} (h : Moves s x.s) :
    Moves s (keepCore x (tellInputHead x input source verdict head)).s := by sorry

/-- A loop in `Id` keeps an invariant each pass keeps, whether the pass goes on or stops. -/
theorem id_forIn {α β : Type} (l : List α) (init : β) (f : α → β → Id (ForInStep β)) (I : β → Prop)
    (h0 : I init) (hf : ∀ a ∈ l, ∀ b, I b → I (f a b).value) : I (forIn l init f : Id β) := by sorry

/-- A loop in `Id` whose state counts its passes: the pass over the element at index `j` starts at count `n + j` and
goes on at `n + j + 1`. -/
theorem id_forIn_count {α β : Type} [Inhabited α] (l : List α) (b : β) (n : Nat)
    (f : α → β × Nat → Id (ForInStep (β × Nat))) (I : β → Prop) (h0 : I b)
    (hf : ∀ j, j < l.length → ∀ b', I b' →
      ∃ b'', (f (l.getD j default) (b', n + j) : Id (ForInStep (β × Nat))) =
        ForInStep.yield (b'', n + j + 1) ∧ I b'') :
    I (forIn l (b, n) f : Id (β × Nat)).1 := by sorry

theorem finish_finishPass {x : Stepping} : Finish x.s (engineFinishPass x).s := by sorry

theorem finish_finishRounds : ∀ (n : Nat) (x : Stepping), Finish x.s (engineFinishRounds n x).s
  := by sorry

theorem finish_finishAttested {x : Stepping} : Finish x.s (engineFinishAttested x).s := by sorry

theorem finish_mergeAttested {x : Stepping} {ti : Nat} : Finish x.s (engineMergeAttested x ti).2.s := by sorry

/-! ### The engine's moves -/

theorem lt_of_running {l : List Task} {i : Nat} (h : (l.getD i default).state = TaskRunning) : i < l.length := by sorry

/-- A task at a step has a line of one step at least. -/
theorem line_pos {t : Task} (hs : (stepAt t t.«at»).2 = true) : 0 < t.line.length := by sorry

/-- The engine's entry of the task at `ti` into its step: a row, the linked decisions, and the take of a merge into
verifying, the task waiting for nothing. -/
theorem moves_engineEnter {s : State} {y : Stepping} {ti : Nat} (h : Moves s y.s)
    (hw : (y.s.tasks.getD ti default).wait = "") : Moves s (engineEnter y ti).s := by sorry

/-- The engine's entry writes the task at `ti` alone, so every other task stands as it stood. -/
theorem engineEnter_task_ne {y : Stepping} {ti k : Nat} (h : k ≠ ti) :
    (engineEnter y ti).s.tasks.getD k default = y.s.tasks.getD k default := by sorry

/-- A task returned to its last implementation step is written at its own index alone. -/
theorem return_task_ne {b : Stepping} {ii k : Nat} (h : k ≠ ii) :
    (engineEnter (arrived { b with s.tasks := (putTask b.s.tasks ii
      { b.s.tasks.getD ii default with
        «at» := lastImplementation (b.s.tasks.getD ii default)
        state := TaskRunning
        wait := ""
        pass := (b.s.tasks.getD ii default).pass + 1 }) }) ii).s.tasks.getD k default =
      b.s.tasks.getD k default := by sorry

/-- The engine's wait writes the task's wait alone, so the plan attests as it did and the task keeps its state, its
line and its place (`engineWait`). -/
theorem engineWait_task (y : Stepping) (ti : Nat) :
    (engineWait y ti).s.attests = y.s.attests ∧
      ((engineWait y ti).s.tasks.getD ti default).state = (y.s.tasks.getD ti default).state ∧
      ((engineWait y ti).s.tasks.getD ti default).line = (y.s.tasks.getD ti default).line ∧
      ((engineWait y ti).s.tasks.getD ti default).«at» = (y.s.tasks.getD ti default).«at» := by sorry

/-- The engine's wait of the task at `ti` for its attestation, the task running at a step on a plan that attests. -/
theorem moves_engineWait {s : State} {y : Stepping} {ti : Nat} (h : Moves s y.s)
    (hr : (y.s.tasks.getD ti default).state = TaskRunning)
    (hs : (stepAt (y.s.tasks.getD ti default) (y.s.tasks.getD ti default).«at»).2 = true)
    (ha : y.s.attests = true)
    (hm : implements (y.s.tasks.getD ti default) = true → merges (y.s.tasks.getD ti default) = true) :
    Moves s (engineWait y ti).s := by sorry

/-- What the tail of `engineMoveOn` reads of the stepping `z` it runs on, `x` the stepping the move started from: the
write so far, and the task at `ti` running at a step of `x`'s task's line, on a plan that attests as `x`'s does. -/
def Tail (s : State) (x : Stepping) (ti : Nat) (z : Stepping) : Prop :=
  Moves s z.s ∧ (z.s.tasks.getD ti default).state = TaskRunning ∧
    (stepAt (z.s.tasks.getD ti default) (z.s.tasks.getD ti default).«at»).2 = true ∧
    (z.s.tasks.getD ti default).line = (x.s.tasks.getD ti default).line ∧ z.s.attests = x.s.attests

/-- The pass's heads written on the task at `ti`, which they leave as `Same` reads it. -/
theorem tail_head {s : State} {x : Stepping} {ti : Nat} (hT : Tail s x ti x) (a b : String) :
    Tail s x ti { x with s.tasks := (putTask x.s.tasks ti
      { x.s.tasks.getD ti default with passedHead := a, joinedHead := b }) } := by sorry

/-- The engine's gate (`engineMergeAttested`) finishes passed tasks alone: the task at `ti`, running, stays. -/
theorem tail_gate {s : State} {x y : Stepping} {ti : Nat} (hT : Tail s x ti y) :
    Tail s x ti (engineMergeAttested y ti).2 := by sorry

/-- The gate in the `Option` walk of `engineMoveOn`, which reads its pure result (`some`). -/
theorem optTail_gate {s : State} {x y : Stepping} {ti : Nat} (hT : Tail s x ti y) :
    Opt (fun p : Bool × Stepping => Tail s x ti p.2) (some (engineMergeAttested y ti)) := by sorry

/-- The gate shut: the task waits for its attestation. Its guard (`engineMoveOn`) holds that the plan attests and the
task (its line `x`'s task's) merges. -/
theorem tail_wait {s : State} {x z : Stepping} {ti : Nat} {c : Task} {b1 b2 : Bool} (hT : Tail s x ti z)
    (hg : (x.s.attests && merges c && b1 && b2) = true) (hc : c.line = (x.s.tasks.getD ti default).line) :
    Moves s (engineWait z ti).s := by sorry

/-- The task at `ti` passes its line's end: passed on a plan that attests, else done. -/
theorem tail_done {s : State} {x z : Stepping} {ti : Nat} (hT : Tail s x ti z)
    (hc : (z.s.tasks.getD ti default).«at» + 1 > Int64.ofNat (z.s.tasks.getD ti default).line.length) :
    Moves s (arrived { z with s.tasks := putTask z.s.tasks ti { z.s.tasks.getD ti default with
      state := doneState z.s (z.s.tasks.getD ti default), wait := "" } }).s := by sorry

/-- The task at `ti` arrives at its next place, a step of its line, idle; the engine enters it. -/
theorem tail_next {s : State} {x z : Stepping} {ti : Nat} (hT : Tail s x ti z)
    (hB : (x.s.tasks.getD ti default).line.length < 2 ^ 62)
    (hc : ¬ (z.s.tasks.getD ti default).«at» + 1 > Int64.ofNat (z.s.tasks.getD ti default).line.length) :
    Moves s (engineEnter (arrived { z with s.tasks := putTask z.s.tasks ti { z.s.tasks.getD ti default with
      «at» := (z.s.tasks.getD ti default).«at» + 1, wait := "" } }) ti).s := by sorry

/-- `engineMoveOn`'s tail on the stepping `st` (`ReviewHandler.lean`, written as there): the task at `ti` passes its
line's end, or arrives at its next place and is entered. Reducible, so the walk of `engineMoveOn` meets it whole. -/
@[reducible] def moveTail (st : Stepping) (ti : Nat) : Option Stepping := do
  let mut st := st
  let t := st.s.tasks.getD ti default
  if t.«at» + 1 > Int64.ofNat t.line.length then
    st := { st with s.tasks := putTask st.s.tasks ti { t with state := doneState st.s t, wait := "" } }
    return arrived st
  st := { st with s.tasks := putTask st.s.tasks ti { t with «at» := t.«at» + 1, wait := "" } }
  return engineEnter (arrived st) ti

theorem moves_moveTail {s : State} {x z : Stepping} {ti : Nat} (hT : Tail s x ti z)
    (hB : (x.s.tasks.getD ti default).line.length < 2 ^ 62) :
    Opt (fun y => Moves s y.s) (moveTail z ti) := by sorry

/-- **`transition(TriggerReviewApproved)` moves as `Moves` says**, its task running at a step: the pass's heads, the
gate (`tail_gate`), shut leaving the task waiting for its attestation (`tail_wait`), and the arrival past the line's end
or at the next step, idle (`moves_moveTail`). -/
theorem moves_engineMoveOn {s : State} {x : Stepping} {ti : Nat} {row : Row} (h : Moves s x.s)
    (hr : (x.s.tasks.getD ti default).state = TaskRunning)
    (hs : (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).2 = true)
    (hB : (x.s.tasks.getD ti default).line.length < 2 ^ 62) :
    Opt (fun y => Moves s y.s) (engineMoveOn x ti row) := by sorry

/-- A loaded task whose round is open runs at a step: the round is open where the engine's standing
(`engineStanding`, `record.PhaseAt`) is reviewing or the reviewer's step runs there, and that standing is done for a
passed or done task and verifying for a verifying one, and a running step is a step of a task running or held. -/
theorem running_of_open {t : Task} (ho : reviewRoundOpen t = true) (hl : LoadedState t) :
    t.state = TaskRunning ∧ (stepAt t t.«at»).2 = true := by sorry

/-- A round that rejects or approves is open: a round not open is the default one (`engineReviewRound`). -/
theorem open_of_outcome {s : State} {t : Task} {row : Row} {at' : Core.Time}
    (h : (engineReviewRound s t row at').outcome = .roundRejected ∨
      (engineReviewRound s t row at').outcome = .roundApproved) : reviewRoundOpen t = true := by sorry

/-- The engine's refusal of a rejection whose failure is main's writes a told mark and the reviewer's message
(`engineRejectionReturnsWork`): no field `Carried` reads, and no task. -/
theorem returnsWork_frame (st : Stepping) (t : Task) (row : Row) (failed : List String) (other : Nat) :
    Frame st.s (engineRejectionReturnsWork st t row failed other).2.s ∧
      (engineRejectionReturnsWork st t row failed other).2.s.tasks = st.s.tasks := by sorry

/-- The engine's rejection writes evidence, told marks and the engine's tells (`engineRejectedAttestation`): no field
`Carried` reads, and no task. -/
theorem rejected_frame (st : Stepping) (t : Task) (row : Row) (other : Nat) :
    Frame st.s (engineRejectedAttestation st t row other).2.s ∧
      (engineRejectedAttestation st t row other).2.s.tasks = st.s.tasks := by sorry

theorem moves_engineRejected {s : State} {y : Stepping} {t : Task} {row : Row} {other : Nat} (h : Moves s y.s) :
    Moves s (engineRejectedAttestation y t row other).2.s := by sorry

/-- A review consumed writes `movedAt` alone (`seeReview`). -/
theorem fr_seeReview (st : Stepping) (v : ReviewFact) : ProgressEntry.Fr st (seeReview st v) := by sorry

/-- The tell of a round stuck on the merge state writes a decision's told marks and the engine's tells alone
(`engineTellStuckMergeState`). -/
theorem moves_engineTellStuckMergeState {s : State} {y : Stepping} {t : Task} {row : Row} {r : Round}
    {said : String} (h : Moves s y.s) : Moves s (engineTellStuckMergeState y t row r said).s := by sorry

/-- A round stuck otherwise clears a deferral on the row and tells the architect alone (`engineStuckRound`). -/
theorem moves_engineStuckRound {s : State} {y : Stepping} {t : Task} {row : Row} {before r : Round}
    {answered : Bool} {said : String} (h : Moves s y.s) :
    Moves s (engineStuckRound y t row before r answered said).s := by sorry

/-- A failed input returned to its last implementation step, idle (`engineReturnAttested`); the engine enters it. -/
theorem moves_return {s : State} {b : Stepping} {ii : Nat} (h : Moves s b.s)
    (hB : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62)
    (h0 : ¬ (lastImplementation (b.s.tasks.getD ii default) == 0) = true) :
    Moves s (engineEnter (arrived { b with s.tasks := (putTask b.s.tasks ii
      { b.s.tasks.getD ii default with
        «at» := lastImplementation (b.s.tasks.getD ii default)
        state := TaskRunning
        wait := ""
        pass := (b.s.tasks.getD ii default).pass + 1 }) }) ii).s := by sorry

/-- The rejoin of an attester whose own work is on main (`engineRejoinAttester`, LEGION 2026-12-19 01:28Z): where its
first attesting place is a step of its line, the task runs there again, waiting for its join, which carries what it
must in any state (`settled_join`); else it waits for its attestation. The join asked is an effect, and the mark of the
move writes `movedAt`. -/
theorem moves_engineRejoinAttester {s : State} {y : Stepping} {ti : Nat} (h : Moves s y.s)
    (hwait : Moves s (engineWait y ti).s) : Moves s (engineRejoinAttester y ti).s := by sorry

/-- The engine's `returnAttested`, on the attester at `ti`, running at a step of a plan that attests, implementing
nothing: it waits for its attestation (or, where its own work is on main, is rejoined after the returns), tells the
failed inputs' heads, and returns each failed input that passed to its last implementation step, idle
(`moves_return`). The rejoin after the returns reads the attester again: it stands where the wait left it, since each
return writes the task of a failed input, which the walk took passed, at an index the attester's, running, is not
(`return_task_ne`). -/
theorem moves_engineReturnAttested {s : State} {y : Stepping} {ti : Nat} {row : Row} (h : Moves s y.s)
    (hB : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62) (hr : (y.s.tasks.getD ti default).state = TaskRunning)
    (hs : (stepAt (y.s.tasks.getD ti default) (y.s.tasks.getD ti default).«at»).2 = true)
    (ha : y.s.attests = true) (hi : implements (y.s.tasks.getD ti default) = false) :
    Opt (fun z => Moves s z.s) (engineReturnAttested y ti row) := by sorry

/-- The place a return of a task's own step sends it to is a step of its line. -/
theorem returnPlace_step {c : Task} (hs : (stepAt c c.«at»).2 = true) : (stepAt c (returnPlace c 0)).2 = true := by sorry

/-- **`transition(TriggerReviewRejected)` moves as `Moves` says**, its task running at a step: an attester on a plan
that attests returns its failed inputs (`moves_engineReturnAttested`); any other task returns to its return place, a
step of its line, idle. -/
theorem moves_engineReturnWork {s : State} {y : Stepping} {ti : Nat} {row : Row} (h : Moves s y.s)
    (hB : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62) (hr : (y.s.tasks.getD ti default).state = TaskRunning)
    (hs : (stepAt (y.s.tasks.getD ti default) (y.s.tasks.getD ti default).«at»).2 = true) :
    Opt (fun z => Moves s z.s) (engineReturnWork y ti row) := by sorry

/-- **The engine's settle of a review round moves as `Moves` says**, its task loaded: a round that rejects or approves
is open, so its task runs at a step (`running_of_open`); a rejection writes the evidence alone and returns the work
(`moves_engineReturnWork`), an approval writes the evidence alone and moves the task on (`moves_engineMoveOn`); a stuck
round writes rows, linked decisions and the engine's tells alone. -/
theorem moves_engineSettleReview {s : State} {y : Stepping} {ti : Nat} {row : Row} {before : Round}
    {said : String} {answered : Bool} (h : Moves s y.s) (hB : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62)
    (hl : LoadedState (y.s.tasks.getD ti default)) :
    Opt (fun z => Moves s z.s) (engineSettleReview y ti row before said answered) := by sorry

/-- The index `taskIndex` finds, where it finds the task, is an index of the list. -/
theorem index_lt {l : List Task} {id : String} {ti : Nat} (hx : taskIndex l id = (ti, true)) : ti < l.length := by sorry

theorem moves_fst_ite {s : State} {c : Prop} [Decidable c] {a b : State × List Effect} (ha : Moves s a.1)
    (hb : Moves s b.1) : Moves s (if c then a else b).1 := by sorry

/-- The handler's exit after its settle: the settle's state, or, where it errs, the state the handler read. -/
theorem moves_settleMatch {s : State} {o : Option Stepping} (h : ∀ st, o = some st → Moves s st.s) :
    Moves s (match o with
      | some settled => (settled.s, settled.effects)
      | none => ((s, []) : State × List Effect)).1 := by sorry

/-- **The review handler moves as `Moves` says**, its task loaded: each exit is the state it read, a stepping it reached
by frames (the review consumed, a refusal or decision on the reviewer's row and the linked pull requests), the settle of
the round from one (`moves_engineSettleReview`), or, where that settle errs, the state it read. -/
theorem moves_reviewHandler {s : State} {«at» : Core.Time} {v : ReviewFact}
    (hB : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62)
    (hl : LoadedState (s.tasks.getD (taskIndex s.tasks v.task).1 default)) :
    Moves s (_root_.ProgressLine.Workflow.reviewHandler s «at» v).1 := by sorry

/-- **The settle of a review round moves as `Moves` says**, its task loaded (`moves_engineSettleReview`); where the
settle errs it writes nothing. -/
theorem moves_roundSettle {s : State} {«at» : Core.Time} {task : String} {before : Round} {said : String}
    {answered : Bool} (hB : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62)
    (hl : LoadedState (s.tasks.getD (taskIndex s.tasks task).1 default)) :
    Moves s (roundSettle s «at» task before said answered).1 := by sorry

/-! ## The writes at daemon-cutover 1f57adef -/

/-- A write of fields `Carried` does not read: the fields `Frame` names and the tasks kept. -/
theorem ledger_frame {E : List (String × Int64)} {s s' : State} (hF : Frame s s') (ht : s'.tasks = s.tasks)
    (hL : Ledger E s) : Ledger E s' := by sorry

/-- The handoff cleared at a move writes rows and linked pull requests alone (`clearHandoff`, `Fact.lean`). -/
theorem clearHandoff_frame (s : State) (i : Nat) : Frame s (clearHandoff s i) ∧ (clearHandoff s i).tasks = s.tasks := by sorry

theorem ledger_clearHandoff {E : List (String × Int64)} {s : State} {i : Nat} (hL : Ledger E s) :
    Ledger E (clearHandoff s i) := by sorry

/-- The engine's move writes the task, the merger owed and the handoff it clears (`moveWrite`). -/
theorem moveWrite_frame (s : State) (i : Nat) (t : Task) (merger : Bool) :
    Frame (withTask s i t) (moveWrite s i t merger) ∧ (moveWrite s i t merger).tasks = (withTask s i t).tasks := by sorry

/-- The start of a run writes, beside the open run, the runs, the entries and the rows, which `Carried` does not read
(`startWrite`). -/
theorem ledger_startWrite {E : List (String × Int64)} {s : State} {r : OpenRun} {run : Run} {rows : List Row}
    (hL : Ledger E { s with openRuns := s.openRuns ++ [r] }) : Ledger E (startWrite s r run rows) := by sorry

/-- A task that carries what it must in any state carries it. -/
theorem carried_of_settled {s : State} {t : Task} (h : Settled s.attests t) : Carried s t := by sorry

theorem ofNat_lt_succ {n : Nat} (h : n < 2 ^ 62) : Int64.ofNat n < Int64.ofNat n + 1 := by sorry

section EngineMoveCounterexample

local instance (s : State) (t : Task) : Decidable (∃ i, HeldStart s t i) :=
  decidable_of_iff (∃ i, i < s.agentWaiters.length ∧ HeldStart s t i)
    ⟨fun ⟨i, _, h⟩ => ⟨i, h⟩, fun ⟨i, h⟩ => ⟨i, h.1, h⟩⟩

set_option synthInstance.maxSize 1024 in
local instance (s : State) (t : Task) : Decidable (Carried s t) := by unfold Carried IdleCarried; infer_instance

def cxMoveBefore : State :=
  { cxOpenState with
    tasks := [{ cxOpenTask with «at» := 0 }],
    pullRequest := { (default : PullRequest) with state := PullRequestMerged, mergedIntoIssueBase := true } }

/-- A scalar branch merge suppresses the move's handoff even when the moved task's ranked pull request is open. -/
theorem ledger_engineMove_cx :
    (cxMoveBefore.tasks.map (·.id)).Nodup ∧
      (∀ u ∈ cxMoveBefore.tasks, u.line.length < 2 ^ 62) ∧ 0 < cxMoveBefore.tasks.length ∧
      cxOpenTask = { taskAt cxMoveBefore 0 with
        «at» := cxOpenTask.«at», state := cxOpenTask.state, wait := cxOpenTask.wait, pass := cxOpenTask.pass,
        passedHead := cxOpenTask.passedHead,
        joinedHead := cxOpenTask.joinedHead, joinUnqueued := false } ∧
      (isDone cxOpenTask = true ∧ cxOpenTask.wait = "" ∨
        cxOpenTask.state = TaskRunning ∧ cxOpenTask.wait = "" ∧ (stepAt cxOpenTask cxOpenTask.«at»).2 = true ∨
        cxOpenTask.state = TaskPassed ∧ cxOpenTask.wait = "" ∧ cxMoveBefore.attests = true ∧
          merges cxOpenTask = false ∧ 0 < cxOpenTask.line.length ∧
          cxOpenTask.«at» = Int64.ofNat cxOpenTask.line.length) ∧
      Ledger [] cxMoveBefore ∧
      ¬ Ledger (([] ++ if cxOpenTask.state = TaskRunning ∧
          ¬ (phaseAt cxOpenTask = Merging ∧ cxMoveBefore.pullRequest.state = PullRequestMerged ∧
            cxMoveBefore.pullRequest.mergedIntoIssueBase = true)
          then [(cxOpenTask.id, cxOpenTask.«at»)] else []).filter fun p =>
            p ∉ if isDone cxOpenTask = true then [((taskAt cxMoveBefore 0).id, (taskAt cxMoveBefore 0).«at»)] else [])
        { moveWrite cxMoveBefore 0 cxOpenTask false with runningAgents := [] } := by sorry

end EngineMoveCounterexample

/-- The old engine-move ledger statement is false when its scalar and task-ranked pull requests differ; see
`ledger_engineMove_cx`. -/
theorem ledger_engineMove {P : List (String × Int64)} {s : State} {i : Nat} {t : Task} {merger : Bool}
    {ra : List AgentOccupant} (hN : (s.tasks.map (·.id)).Nodup) (hB : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62)
    (hi : i < s.tasks.length)
    (ht : t = { taskAt s i with «at» := t.«at», state := t.state, wait := t.wait, pass := t.pass,
                                passedHead := t.passedHead, joinedHead := t.joinedHead, joinUnqueued := false })
    (hcase : isDone t = true ∧ t.wait = "" ∨ t.state = TaskRunning ∧ t.wait = "" ∧ (stepAt t t.«at»).2 = true ∨
      t.state = TaskPassed ∧ t.wait = "" ∧ s.attests = true ∧ merges t = false ∧ 0 < t.line.length ∧
        t.«at» = Int64.ofNat t.line.length)
    (hL : Ledger P s) :
    Ledger ((P ++ if t.state = TaskRunning ∧ ¬ (phaseAt t = Merging ∧ s.pullRequest.state = PullRequestMerged ∧
        s.pullRequest.mergedIntoIssueBase = true) then [(t.id, t.«at»)] else []).filter fun p =>
      p ∉ if isDone t = true then [((taskAt s i).id, (taskAt s i).«at»)] else [])
      { moveWrite s i t merger with runningAgents := ra } := by sorry

/-- **A wait for attestation** (`EngineWrite.waitAttest`): the task, running at a step of a plan that attests, waits
for its attestation where it implements nothing or merges, settled; the running steps are read by no clause of
`Carried`. -/
theorem ledger_waitAttest {P : List (String × Int64)} {s : State} {i : Nat} {ra : List AgentOccupant}
    (hN : (s.tasks.map (·.id)).Nodup) (hi : i < s.tasks.length) (ha : s.attests = true)
    (hr : (taskAt s i).state = TaskRunning) (hs : (stepAt (taskAt s i) (taskAt s i).«at»).2 = true)
    (hm : merges (taskAt s i) = true)
    (hL : Ledger P s) :
    Ledger ((P ++ []).filter fun p => p ∉ ([] : List (String × Int64)))
      { withTask s i { taskAt s i with wait := WaitAttestation } with runningAgents := ra } := by sorry

/-- **A ready task's join start** (`EngineWrite.readyJoin`, `joinStart`): the task, not started, moves to its first step
(place 1, a step of its line), running and waiting for its join, settled; the handoff cleared writes rows and linked
pull requests alone. -/
theorem ledger_readyJoin {P : List (String × Int64)} {s : State} {i : Nat} (hN : (s.tasks.map (·.id)).Nodup)
    (hready : ReadyAt s i) (hL : Ledger P s) :
    Ledger ((P ++ []).filter fun p => p ∉ ([] : List (String × Int64))) (joinStart s i) := by sorry

def cxHeldState : State := { cxMainState with closeHeld := true }

/-- The scalar `closeTakes` is empty when a task's ranked pull request is merged to main and the event pull request is
empty; dropping the hold therefore violates the task-indexed merge frame. -/
theorem keeps_closeHeld_cx :
    ¬ Keeps (if cxHeldState.closeHeld = true ∧ false = false then closeTakes cxHeldState else [])
      cxHeldState { cxHeldState with closeHeld := false } := by sorry

/-- The old close-hold frame remains unproved: `keeps_closeHeld_cx` shows the scalar take list can miss the task. -/
theorem keeps_closeHeld (s : State) (held : Bool) :
    Keeps (if s.closeHeld = true ∧ held = false then closeTakes s else []) s { s with closeHeld := held } := by sorry

/-- Open runs that differ in whether a retro is open alone: each open run of `rs` has one in `rs'` of its task,
place and generation. -/
theorem openRuns_retro {rs rs' : List OpenRun} (hlen : rs'.length = rs.length)
    (h : ∀ k, k < rs'.length →
      rs'.getD k default = { rs.getD k default with retroOpen := (rs'.getD k default).retroOpen }) :
    ∀ r ∈ rs, ∃ r' ∈ rs', r'.task = r.task ∧ r'.place = r.place ∧ r'.generation = r.generation := by sorry

/-- **A retro opened or ended on a run's record** (`EngineWrite.retroOpens`): each open run keeps its task, place and
generation, so every open run a task carried stands. -/
theorem ledger_retroOpens {P : List (String × Int64)} {s : State} {rs : List OpenRun}
    (hlen : rs.length = s.openRuns.length)
    (h : ∀ k, k < rs.length →
      rs.getD k default = { s.openRuns.getD k default with retroOpen := (rs.getD k default).retroOpen })
    (hL : Ledger P s) : Ledger P { s with openRuns := rs } := by sorry

/-! ## The run's start recorded and a version of the plan: lines that change -/

/-- A held start is as valid in `s'` as in `s` where the generation, the owner's architect and whether the start's id is
found agree, and the tasks found agree on the place, state, wait, owner's retro and the step at the place. -/
theorem invalidAgentWait_congr {s s' : State} {w : AgentWaiter} {t' t : Task} (hg : s'.generation = s.generation)
    (ho : s'.ownArchitect = s.ownArchitect)
    (hfound : (taskIndex s'.tasks w.task).2 = (taskIndex s.tasks w.task).2)
    (ht' : s'.tasks.getD (taskIndex s'.tasks w.task).1 default = t')
    (ht : s.tasks.getD (taskIndex s.tasks w.task).1 default = t)
    (hat : t'.«at» = t.«at») (hst : t'.state = t.state) (hw : t'.wait = t.wait) (hr : t'.ownersRetro = t.ownersRetro)
    (hs : stepAt t' t.«at» = stepAt t t.«at») : invalidAgentWait s' w = invalidAgentWait s w := by sorry

/-- A place of a step of a line of fewer than `2 ^ 62` steps is `k + 1` for an index `k` of the line. -/
theorem stepAt_inv' {t : Task} {p : Int64} (hN : t.line.length < 2 ^ 62) (h : (stepAt t p).2 = true) :
    ∃ k < t.line.length, p = Int64.ofNat (k + 1) := by sorry

/-- A line that a longer line extends answers the same step at each of its steps. -/
theorem stepAt_prefix {t' t : Task} {p : Int64} (hpre : t.line <+: t'.line) (hN' : t'.line.length < 2 ^ 62)
    (h : (stepAt t p).2 = true) : stepAt t' p = stepAt t p := by sorry

theorem ofNat_lt_mono {a b : Nat} {x : Int64} (hab : a ≤ b) (hb : b < 2 ^ 62) (h : Int64.ofNat b < x) :
    Int64.ofNat a < x := by sorry

theorem besideMerge_length_le (l : List LineStep) : (besideMerge l).length ≤ l.length := by sorry

/-- A line walking the retro beside its merge keeps a step: its merge, or every step. -/
theorem besideMerge_pos {l : List LineStep} (h : 0 < l.length) : 0 < (besideMerge l).length := by sorry

/-- A line whose first step is no retro keeps that step first when it walks the retro beside its merge. -/
theorem besideMerge_cons {a : LineStep} {rest : List LineStep} (ha : a.phase ≠ Retro) :
    ∃ r, besideMerge (a :: rest) = a :: r ∧ r.length ≤ rest.length := by sorry

/-- The first place of a line whose first step is no retro answers the same step once the line walks the retro beside
its merge. -/
theorem stepAt_one_beside {t t' : Task} (hl : t'.line = besideMerge t.line) (hN : t.line.length < 2 ^ 62)
    (hph : (stepAt t 1).1.phase ≠ Retro) : stepAt t' 1 = stepAt t 1 := by sorry

/-- What the run's start recorded keeps of a task: everything but its line, and the step at its place. -/
structure Walk (t' t : Task) : Prop where
  id : t'.id = t.id
  place : t'.«at» = t.«at»
  state : t'.state = t.state
  wait : t'.wait = t.wait
  retro : t'.ownersRetro = t.ownersRetro
  step : stepAt t' t.«at» = stepAt t t.«at»
  len : t'.line.length ≤ t.line.length
  pos : 0 < t.line.length → 0 < t'.line.length

theorem walk_at {s : State} {tasks : List Task} (hB : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62)
    (hlen : tasks.length = s.tasks.length)
    (ht : ∀ k, k < s.tasks.length → tasks.getD k default = { taskAt s k with line := (tasks.getD k default).line } ∧
      ((tasks.getD k default).line = (taskAt s k).line ∨ (tasks.getD k default).line = besideMerge (taskAt s k).line))
    (hat : ∀ t ∈ s.tasks, Unstarted t ∨
      (t.«at» = 1 ∧ t.state = TaskRunning ∧ t.wait ≠ WaitAttestation ∧ phaseAt t ≠ Retro ∧ phaseAt t ≠ Merging))
    (k : Nat) :
    Walk (tasks.getD k default) (s.tasks.getD k default) := by sorry

/-- **The run's start recorded** (`EngineWrite.runStarted`): the plan attests from now on, and each line walks the retro
beside its merge, every task at place 0 or at a first step that is no retro and no merge (the constructor's premise).
So each task stands at the step it stood at; a task that carries what it must was neither passed nor waiting for its
attestation (the plan did not attest), and a passed task's line, which shortens, still ends where it stands. -/
theorem ledger_runStarted {P : List (String × Int64)} {s : State} {tasks : List Task}
    (hB : ∀ u ∈ s.tasks, u.line.length < 2 ^ 62) (hfa : s.attests = false) (hlen : tasks.length = s.tasks.length)
    (ht : ∀ k, k < s.tasks.length → tasks.getD k default = { taskAt s k with line := (tasks.getD k default).line } ∧
      ((tasks.getD k default).line = (taskAt s k).line ∨ (tasks.getD k default).line = besideMerge (taskAt s k).line))
    (hat : ∀ t ∈ s.tasks, Unstarted t ∨
      (t.«at» = 1 ∧ t.state = TaskRunning ∧ t.wait ≠ WaitAttestation ∧ phaseAt t ≠ Retro ∧ phaseAt t ≠ Merging))
    (hL : Ledger P s) :
    Ledger ((P ++ []).filter fun p => p ∉ ([] : List (String × Int64))) { s with attests := true, tasks } := by sorry

/-- **A version of the plan** (`EngineWrite.replan`): every task of the version has not started, or is the started task
of its id with its line extended by retros and merges alone, a passed task's line kept (the constructor's premise).
An extended task stands at the step it stood at where it runs (at a step, or at place 0), a step it adds implements
nothing (`Rows.ImplementsAtSteps` of the version), and it merges where it merged. -/
theorem ledger_replan {P : List (String × Int64)} {s : State} {tasks : List Task} {rows : List Row}
    {planRoles : List String} (hN : (s.tasks.map (·.id)).Nodup)
    (hstart : ∀ t ∈ s.tasks, ¬ Unstarted t → ∃ t' ∈ tasks, t' = { t with line := t'.line } ∧ t.line <+: t'.line ∧
      (∀ st ∈ t'.line.drop t.line.length, st.phase = Retro ∨ st.phase = Merging) ∧
      (t'.line ≠ t.line → t.state ≠ TaskPassed))
    (hnew : ∀ t' ∈ tasks, (∀ t ∈ s.tasks, t.id = t'.id → Unstarted t) → Unstarted t')
    (hnd : (tasks.map (·.id)).Nodup) (hC' : Rows.Contract { s with tasks, rows, planRoles })
    (hL : Ledger P s) :
    Ledger ((P ++ []).filter fun p => p ∉ ([] : List (String × Int64))) { s with tasks, rows, planRoles } := by sorry

/-- **A tree member's clear:** a cleared task pull request cannot be merged to main, and a kept one retains its ranked
merge fields. A close hold remains held. An idle task at a step without an owe or open run is exempt by `memberStarts`. -/
theorem ledger_treeClear {P : List (String × Int64)} {s s' : State}
    (hpulls : ClearedPulls s s') (hlen : s'.tasks.length = s.tasks.length)
    (hpull : ∀ k, k < s.tasks.length → TaskPullCleared (taskAt s k) (taskAt s' k))
    (heq : s' = { s with rows := s'.rows, runs := s'.runs, pullRequest := s'.pullRequest, linked := s'.linked,
                         tasks := s'.tasks, closeHeld := s'.closeHeld })
    (hL : Ledger P s) : Ledger ((P ++ memberStarts s').filter fun p => p ∉ ([] : List (String × Int64))) s' := by sorry

section RankedMainCounterexample

local instance (s : State) (t : Task) : Decidable (∃ i, HeldStart s t i) :=
  decidable_of_iff (∃ i, i < s.agentWaiters.length ∧ HeldStart s t i)
    ⟨fun ⟨i, _, h⟩ => ⟨i, h⟩, fun ⟨i, h⟩ => ⟨i, h.1, h⟩⟩

set_option synthInstance.maxSize 1024 in
local instance (s : State) (t : Task) : Decidable (Carried s t) := by unfold Carried IdleCarried; infer_instance

/-- Synthetic ranked-task refresh: an idle merger with an open run and an empty event pull request. -/
def rankedMainTask : Task :=
  { (default : Task) with
    id := "m",
    line := [{ (default : LineStep) with phase := Merging, role := Merger, claim := "mer" }],
    «at» := 1, state := TaskRunning, pullState := PullRequestOpen }

def rankedMainBefore : State :=
  { (default : State) with
    runningAgentsKnown := true, tasks := [rankedMainTask],
    openRuns := [{ (default : OpenRun) with task := "m", place := 1 }] }

def rankedMainAfter : State :=
  { rankedMainBefore with tasks := [{ rankedMainTask with pullState := PullRequestMerged }] }

/-- `ledger_gitHub` is false: a ranked pull request can newly be merged to main while the event pull request stays empty.
The task's open run makes the old ledger true, but the new `Carried` merge clause fails and scalar `mergeTakes` is empty.
This is a model counterexample, not a claim that Go took a merge. -/
theorem ledger_gitHub_cx :
    Ledger [] rankedMainBefore ∧ KeepsBranchMerge rankedMainBefore rankedMainAfter ∧
      GitHubWrite rankedMainBefore rankedMainAfter ∧ GitHubKeepsOwn rankedMainBefore rankedMainAfter ∧
      mergeTakes rankedMainBefore rankedMainAfter.pullRequest = [] ∧ ¬ Ledger [] rankedMainAfter := by sorry

end RankedMainCounterexample

/-- **GitHub's state** (`EngineWrite.gitHub`). The statement below remains unproved: `ledger_gitHub_cx` shows that the
scalar `mergeTakes` does not exempt every task whose ranked pull request becomes merged to main. -/
theorem ledger_gitHub {P : List (String × Int64)} {s s' : State} (hk : KeepsBranchMerge s s')
    (h : GitHubWrite s s') (hL : Ledger P s) :
    Ledger ((P ++ mergeTakes s s'.pullRequest).filter fun p => p ∉ ([] : List (String × Int64))) s' := by sorry

end Writes

section WriteKeepsCounterexample

local instance writeCxHeldStartDecidable (s : State) (t : Task) : Decidable (∃ i, HeldStart s t i) :=
  decidable_of_iff (∃ i, i < s.agentWaiters.length ∧ HeldStart s t i)
    ⟨fun ⟨i, _, h⟩ => ⟨i, h⟩, fun ⟨i, h⟩ => ⟨i, h.1, h⟩⟩

set_option synthInstance.maxSize 1024 in
local instance writeCxCarriedDecidable (s : State) (t : Task) : Decidable (Carried s t) := by
  unfold Carried IdleCarried
  infer_instance

local macro "write_cx_decide" : tactic => `(tactic| (
  try unfold Contract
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

/-- The ranked-main refresh also refutes the headline for the current abstract write constructor and contract. -/
theorem writeKeeps_cx : ¬ WriteKeeps := by sorry

end WriteKeepsCounterexample

/-- The old headline remains unproved: `writeKeeps_cx` refutes it for the current abstract write constructor. -/
theorem writeKeeps : WriteKeeps := by sorry

/-! ## The routes: the review writes (a passed task's round, the premise that the round's task is loaded, the starts
they hand off), and the four writes `writeKeeps` carries as hypotheses -/

namespace Writes.ReviewRoutes

local instance (s : State) (t : Task) : Decidable (∃ i, HeldStart s t i) :=
  decidable_of_iff (∃ i, i < s.agentWaiters.length ∧ HeldStart s t i)
    ⟨fun ⟨i, _, h⟩ => ⟨i, h⟩, fun ⟨i, h⟩ => ⟨i, h.1, h⟩⟩

set_option synthInstance.maxSize 1024 in
local instance (s : State) (t : Task) : Decidable (Carried s t) := by unfold Carried IdleCarried; infer_instance

/-- Decides a part of `Inv` of a concrete state: unfolds the parts that carry no `Decidable` instance. -/
local macro "inv_decide" : tactic => `(tactic| (
  try unfold Contract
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

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "impl", implements := true }

def reviewStep : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "rev", attests := true }

/-- `a` implements; done at `a1`. -/
def inputA : Task :=
  { (default : Task) with id := "a", line := [implStep], «at» := 1, state := TaskDone, passedHead := "a1" }

/-- `m` implements nothing; its line is one review that attests `a`, which it needs, joined at `a1`; it passed there. -/
def passedM : Task :=
  { (default : Task) with
    id := "m", line := [reviewStep], «at» := 1, state := TaskPassed, needs := ["a"], passedHead := "m1",
    joinedHead := "m1", joinedInputs := [{ key := "a", head := "a1" }], joinAttempt := 1 }

/-- An attesting plan of the two tasks, `m`'s pull request open at `m1`. -/
def before : State :=
  { (default : State) with
    attests := true, runningAgentsKnown := true, tasks := [inputA, passedM],
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "m1", task := "m" } }

/-- The reviewer's own request for changes of `m`'s pull request at `a1`, fresh, deciding, not refused. -/
def changes : ReviewFact :=
  { task := "m", pull := 0, state := DecisionChangesRequested, decides := true, head := "a1", body := "a is wrong",
    byApp := true, byReviewer := true, answered := true, earlierByTime := false, hasId := true, fresh := true,
    refusal := "", refusalLasts := false, inRound := true, entryStands := true }

/-- The plan's needs: `a` below `m`. -/
def rank (id : String) : Nat := if id == "m" then 1 else 0

/-- **The control: a passed task's round is not judged.** The route that broke `Ledger []` on the model that read the
core's standing (a passed `m` at its review, the reviewer's request for changes failing `a` and leaving `m` passed and
waiting for its attestation) no longer moves anything: the engine reads a passed task as standing in done
(`enginePhaseAt`, `record.PhaseAt`), so the handler consumes the review (`seeReview`, the issue marked moved) and writes
nothing else, and the state it leaves keeps the invariant. -/
theorem passed_round_unjudged :
    Inv before ∧ LoadedState (before.tasks.getD (taskIndex before.tasks changes.task).1 default) ∧
      _root_.ProgressLine.Workflow.reviewHandler before 100 changes = ({ before with movedAt := 100 }, []) ∧
      Inv { before with movedAt := 100 } := by sorry

def reviewPlain : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "rev" }

def acceptStep : LineStep :=
  { (default : LineStep) with phase := Accepting, role := "owner", claim := "own" }

/-- `o` in no state the core's loader gives (the default task's, `""`), at its review, before an acceptance. -/
def odd : Task :=
  { (default : Task) with id := "o", line := [reviewPlain, acceptStep], «at» := 1, state := "" }

def approvedDecision : ReviewDecision :=
  { (default : ReviewDecision) with state := DecisionApproved, head := "h1" }

/-- `o`'s reviewer row, approving `h1`. -/
def approvedRow : Row :=
  { (default : Row) with task := "o", place := 1, role := Reviewer, decision := approvedDecision }

/-- A plan that does not attest, its own pull request merged at `h1`. -/
def oddBefore : State :=
  { (default : State) with
    runningAgentsKnown := true, tasks := [odd], rows := [approvedRow],
    pullRequest := { (default : PullRequest) with state := PullRequestMerged, head := "h1", task := "o" } }

/-- The fact still owes `o`'s start at its review: `o` is exempt from `Ledger`'s history. -/
def oddOwed : List (String × Int64) := [("o", 1)]

def oddAfter : State := (roundSettle oddBefore 100 "o" default "" true).1

/-- The list `WriteKeeps` asks of a review write from `s` to `s'` in a fact that owes `P`. -/
def reviewOwed (P : List (String × Int64)) (s s' : State) : List (String × Int64) :=
  (P ++ handedOff s s').filter fun p => p ∉ ([] : List (String × Int64))

/-- **The premise that the round's task is loaded matters.** `InvAt` reads no state of an exempt task, and the engine
reads every state it does not name (passed, done) as standing at its step (`enginePhaseAt`): so a task in no state the
loader gives (`LoadedState` fails), exempt, has its round open. The settle of its approved round moves it on to its
acceptance, out of the exemption, still in no state the core writes, so no start of it is handed off: the written state
meets the contract, holds no hold and its running steps, and fails the ledger `WriteKeeps` asks. -/
theorem odd_round_breaks :
    ¬ LoadedState (oddBefore.tasks.getD (taskIndex oddBefore.tasks "o").1 default) ∧ InvAt oddOwed oddBefore ∧
      Contract oddAfter ∧ NoHolds oddAfter ∧ Occupants oddAfter ∧
      ¬ Ledger (reviewOwed oddOwed oddBefore oddAfter) oddAfter ∧
      (oddAfter.tasks.getD 0 default).«at» = 2 ∧ (oddAfter.tasks.getD 0 default).state = "" := by sorry

/-- `WriteKeeps`' round case without the premise that the round's task is loaded is false. -/
theorem odd_round_refutes :
    ¬ ∀ (P : List (String × Int64)) (s : State) («at» : Core.Time) (task : String) (before : Round) (said : String)
      (answered : Bool), InvAt P s →
      Contract (roundSettle s «at» task before said answered).1 →
      NoHolds (roundSettle s «at» task before said answered).1 →
      Occupants (roundSettle s «at» task before said answered).1 →
      Ledger (reviewOwed P s (roundSettle s «at» task before said answered).1)
        (roundSettle s «at» task before said answered).1 := by sorry

def testStep : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "tst" }

/-- `m` runs idle at its review, before its test; the run of its review is open, and its agent occupies it. -/
def handM : Task :=
  { (default : Task) with id := "m", line := [reviewPlain, testStep], «at» := 1, state := TaskRunning }

/-- `m`'s reviewer row, approving `h1`. -/
def mApproved : Row :=
  { (default : Row) with
    task := "m", place := 1, role := Reviewer, decision := approvedDecision }

/-- A plan that does not attest, `m`'s own pull request merged at `h1` into the issue's base. -/
def handBefore : State :=
  { (default : State) with
    runningAgentsKnown := true, tasks := [handM], rows := [mApproved],
    pullRequest := { (default : PullRequest) with
      state := PullRequestMerged, head := "h1", task := "m", mergedIntoIssueBase := true },
    openRuns := [{ (default : OpenRun) with task := "m", place := 1, role := Reviewer, claim := "rev" }],
    runningAgents := [{ (default : AgentOccupant) with task := "m" }] }

def handAfter : State := (roundSettle handBefore 100 "m" default "" true).1

/-- **The review writes hand starts off.** From `handBefore`, which keeps the invariant, the settle of `m`'s approved
round (`m` loaded, running) moves `m` on to its test, idle, with no owed start and no run there (Go's `transition`
hands the start off): the written state meets the contract, holds no hold and its running steps, and fails `Ledger []`;
the start it handed off, `("m", 2)`, is the one `handedOff` names, and with it exempt the ledger holds. -/
theorem handoff_route_breaks :
    Inv handBefore ∧ LoadedState (handBefore.tasks.getD (taskIndex handBefore.tasks "m").1 default) ∧
      Contract handAfter ∧ NoHolds handAfter ∧ Occupants handAfter ∧ ¬ Ledger [] handAfter ∧
      (handAfter.tasks.getD 0 default).«at» = 2 ∧ (handAfter.tasks.getD 0 default).state = TaskRunning ∧
      handedOff handBefore handAfter = [("m", 2)] ∧ Ledger (reviewOwed [] handBefore handAfter) handAfter := by sorry

/-- `WriteKeeps`' round case with no start handed off (`Q = []`) is false. -/
theorem handoff_route_refutes :
    ¬ ∀ (s : State) («at» : Core.Time) (task : String) (before : Round) (said : String) (answered : Bool),
      Inv s → LoadedState (s.tasks.getD (taskIndex s.tasks task).1 default) →
      Contract (roundSettle s «at» task before said answered).1 →
      NoHolds (roundSettle s «at» task before said answered).1 →
      Occupants (roundSettle s «at» task before said answered).1 →
      Ledger [] (roundSettle s «at» task before said answered).1 := by sorry

/-! ### The four writes whose constructors break the ledger -/

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "mer" }

def retroStep : LineStep := { (default : LineStep) with phase := Retro, role := Implementer, claim := "ret" }

/-- `m` runs idle at its merge. -/
def mergingM : Task := { (default : Task) with id := "m", line := [mergeStep], «at» := 1, state := TaskRunning }

/-- Synthetic branch-merged task: the event pull request is empty; the task's ranked pull request carries the history. -/
def ghTask : Task :=
  { mergingM with
    pullState := PullRequestMerged, pullMergedIntoIssueBase := true,
    pullRepo := "acme/widgets", pullNumber := 12 }

def ghBefore : State :=
  { (default : State) with runningAgentsKnown := true, tasks := [ghTask] }

/-- The ranked branch merge gives way to a replacement open pull request; the event pull request stays empty. -/
def ghAfter : State :=
  { ghBefore with
    tasks := [{ ghTask with pullState := PullRequestOpen, pullMergedIntoIssueBase := false, pullNumber := 13 }] }

/-- **GitHub's state breaks the ledger.** From `ghBefore`, which keeps the invariant and `Kept`, GitHub's state reopens
`m`'s pull request, merged into another issue's branch: a `GitHubWrite` that leaves no merge to take (`mergeTakes`), the
written state meets the contract, holds no hold and its running steps, and `m`, idle at its merge, carries nothing. -/
theorem gitHub_route_breaks :
    Inv ghBefore ∧ Kept ghBefore ∧ GitHubWrite ghBefore ghAfter ∧ mergeTakes ghBefore ghAfter.pullRequest = [] ∧
      Contract ghAfter ∧ NoHolds ghAfter ∧ Occupants ghAfter ∧ ¬ Ledger [] ghAfter := by sorry

/-- The control: `EngineWrite.gitHub`'s named gap refuses the route, `m` standing idle at its merge. -/
theorem gitHub_route_refused : ¬ KeepsBranchMerge ghBefore ghAfter := by sorry

/-- `r` runs idle at a retro before its merge, the retro's run open (M3). -/
def retroR : Task :=
  { (default : Task) with
    id := "r", line := [retroStep, mergeStep], «at» := 1, state := TaskRunning,
    pullState := PullRequestMerged }

/-- A plan that does not attest, `r`'s pull request merged to main, the close not held. -/
def rsBefore : State :=
  { (default : State) with
    runningAgentsKnown := true, tasks := [retroR],
    pullRequest := { (default : PullRequest) with state := PullRequestMerged, head := "h1", task := "r" },
    openRuns := [{ (default : OpenRun) with task := "r", place := 1, role := Implementer, claim := "ret" }] }

/-- The run's start recorded: `r`'s line walks the retro beside its merge (`besideMerge`). -/
def rsTasks : List Task := [{ retroR with line := besideMerge retroR.line }]

def rsAfter : State := { rsBefore with attests := true, tasks := rsTasks }

/-- **The run's start recorded broke the ledger before its premise on the places.** From `rsBefore`, which keeps the
invariant and `Kept`, the record of the run's start drops the retro beside `r`'s merge: `r` stands idle at its merge,
its pull request merged to main and the close not held, which `Carried`'s merge clause refuses; the written state meets
the contract, holds no hold and its running steps. The route meets the premise the constructor had (every task at a
place up to 1); the constructor now refuses it (`runStarted_route_refused`). -/
theorem runStarted_route_breaks :
    Inv rsBefore ∧ Kept rsBefore ∧ rsBefore.attests = false ∧ rsTasks.length = rsBefore.tasks.length ∧
      (∀ k, k < rsBefore.tasks.length →
        rsTasks.getD k default = { taskAt rsBefore k with line := (rsTasks.getD k default).line } ∧
          ((rsTasks.getD k default).line = (taskAt rsBefore k).line ∨
            (rsTasks.getD k default).line = besideMerge (taskAt rsBefore k).line)) ∧
      (∀ t ∈ rsBefore.tasks, t.«at» ≤ 1) ∧
      Contract rsAfter ∧ NoHolds rsAfter ∧ Occupants rsAfter ∧ ¬ Ledger [] rsAfter := by sorry

/-- The control: `EngineWrite.runStarted` refuses the route, `r` standing at its first step, a retro. -/
theorem runStarted_route_refused :
    ¬ ∀ t ∈ rsBefore.tasks, t.«at» = 0 ∨ t.«at» = 1 ∧ phaseAt t ≠ Retro ∧ phaseAt t ≠ Merging := by sorry

/-- `p` implements; passed at its line's end, on a plan that attests. -/
def passedP : Task := { (default : Task) with id := "p", line := [implStep], «at» := 1, state := TaskPassed }

def rpBefore : State := { (default : State) with attests := true, runningAgentsKnown := true, tasks := [passedP] }

/-- A version of the plan: `p`'s line gains a merge, as `replan` admits for a started task. -/
def rpTasks : List Task := [{ passedP with line := [implStep, mergeStep] }]

def rpAfter : State := { rpBefore with tasks := rpTasks, rows := [], planRoles := [] }

/-- **A version of the plan broke the ledger before its premise on passed tasks.** From `rpBefore`, which keeps the
invariant and `Kept`, the version gives passed `p` a merge after its last step: `p` no longer stands at its line's end,
which `Ledger` reads of every task; the written state meets the contract, holds no hold and its running steps. The
route meets the premises the constructor had; the constructor now refuses it (`replan_route_refused`). -/
theorem replan_route_breaks :
    Inv rpBefore ∧ Kept rpBefore ∧ rpBefore.lingers = false ∧
      (∀ t ∈ rpBefore.tasks, ¬ Unstarted t → ∃ t' ∈ rpTasks, t' = { t with line := t'.line } ∧ t.line <+: t'.line ∧
        ∀ st ∈ t'.line.drop t.line.length, st.phase = Retro ∨ st.phase = Merging) ∧
      (∀ t' ∈ rpTasks, (∀ t ∈ rpBefore.tasks, t.id = t'.id → Unstarted t) → Unstarted t') ∧
      (rpTasks.map (·.id)).Nodup ∧ RowsOnLines rpBefore rpTasks [] ∧
      Contract rpAfter ∧ NoHolds rpAfter ∧ Occupants rpAfter ∧ ¬ Ledger [] rpAfter := by sorry

/-- The control: `EngineWrite.replan` refuses the route, a passed task's line changing. -/
theorem replan_route_refused :
    ¬ ∀ t ∈ rpBefore.tasks, ¬ Unstarted t → ∃ t' ∈ rpTasks, t' = { t with line := t'.line } ∧ t.line <+: t'.line ∧
      (∀ st ∈ t'.line.drop t.line.length, st.phase = Retro ∨ st.phase = Merging) ∧
      (t'.line ≠ t.line → t.state ≠ TaskPassed) := by sorry

/-- Synthetic clear control with both the event subject and the ranked task initially branch-merged. -/
def tcBefore : State :=
  { ghBefore with pullRequest := { (default : PullRequest) with
      state := PullRequestMerged, head := "h1", task := "m", mergedIntoIssueBase := true } }

def tcAfter : State :=
  { tcBefore with
    pullRequest := default,
    tasks := [{ ghTask with pullState := "", pullHead := "", pullMergeForward := default,
                            pullMergedIntoIssueBase := false }] }

/-- This synthetic clear would lose the ledger; the scalar and task clear guards both reject it. -/
theorem treeClear_route_breaks :
    Inv tcBefore ∧ Kept tcBefore ∧ ClearedRows tcAfter.rows ∧ PullCleared tcBefore.pullRequest tcAfter.pullRequest ∧
      ¬ ClearedPulls tcBefore tcAfter ∧
      (∀ r ∈ tcAfter.runs, r.given = false) ∧ tcAfter.runs.length = tcBefore.runs.length ∧
      (∀ k, k < tcBefore.runs.length →
        tcAfter.runs.getD k default = { tcBefore.runs.getD k default with given := false }) ∧
      tcAfter.tasks.length = tcBefore.tasks.length ∧
      ¬ TaskPullCleared (taskAt tcBefore 0) (taskAt tcAfter 0) ∧
      tcAfter = { tcBefore with rows := tcAfter.rows, runs := tcAfter.runs, pullRequest := tcAfter.pullRequest,
                                linked := tcAfter.linked, tasks := tcAfter.tasks, closeHeld := tcAfter.closeHeld } ∧
      Contract tcAfter ∧ NoHolds tcAfter ∧ Occupants tcAfter ∧ ¬ Ledger [] tcAfter := by sorry

/-- **The control:** leaving the synthetic state unchanged satisfies `ClearedPulls`, and `memberStarts` exempts its
idle merging task. This scalar predicate alone does not prove that a task's ranked pull request was preserved. -/
theorem treeClear_route_owed :
    ClearedPulls ghBefore ghBefore ∧ memberStarts ghBefore = [("m", 1)] ∧ Ledger (memberStarts ghBefore) ghBefore := by sorry

/-- `w` implements; its one step. -/
def implI : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

/-- The start of `w`'s step, as the engine hands it and as its held start keeps it. -/
def raStart : Owe :=
  { (default : Owe) with claim := "i", role := Implementer, task := "w", place := 1, phase := Implementing }

/-- The core's held start of `raStart` (episode 1) in generation 3. -/
def raHeld : AgentWaiter :=
  { generation := 3, task := "w", place := 1, role := Implementer, claim := "i", agent := "", claimAgent := "i",
    since := 100, episode := 1, childrenHeld := false, start := raStart }

/-- `w` waits for its agent on `raHeld` (M2), an agent no running step holds; no owe, no open run. -/
def raBefore : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect",
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h1" },
    tasks := [{ (default : Task) with
      id := "w", line := [implI], «at» := 1, state := TaskRunning, wait := WaitAgent }],
    agentWaiters := [raHeld], lastEffect := 2, runningAgentsKnown := true }

/-- The orphan's re-admission into generation 4 that carries its run: `w` where it stood, its wait for its agent and
the start it kept ended (`agentWaiters := []`, `record/plan.go:1579-1583`); the issue roots its own tree; no open run
or owe to carry. -/
def raAfter : State :=
  { raBefore with
    generation := 4, runs := [], told := [], tree := raBefore.issue, agentWaiters := [],
    tasks := raBefore.tasks.map fun t => { t with wait := if t.wait = WaitAgent then "" else t.wait } }

/-- **The carrying re-admission broke the ledger when it left no start to its fact.** From `raBefore`, which keeps the
invariant and `Kept`, the re-admission ends `w`'s wait for its agent: `w` stands idle at its step with no owe, no open
run, no acceptance or merge, and has started, so the written state fails `Ledger []`. `EngineWrite.readmitCarried`
now leaves each carried running task's start owed to its fact (`handOffs`, PR-9's core event), which exempts `w`, and
the ledger holds. -/
theorem readmitCarried_route_owed :
    Inv raBefore ∧ Kept raBefore ∧ Contract raAfter ∧ NoHolds raAfter ∧ Occupants raAfter ∧ ¬ Ledger [] raAfter ∧
      handOffs raAfter = [("w", 1)] ∧ Ledger (handOffs raAfter) raAfter := by sorry

end Writes.ReviewRoutes


end Progress
end Workflow

end ProgressLine
