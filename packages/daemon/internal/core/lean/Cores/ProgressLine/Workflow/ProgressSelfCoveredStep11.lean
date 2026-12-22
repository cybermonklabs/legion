import Cores.ProgressLine.Workflow.ProgressSelfCoveredStep8
import Cores.ProgressLine.Workflow.Progress

namespace ProgressLine
open _root_.Workflow

/-!
# The inductive form of `SelfCovered`: every engine write, act list, fact and run (INFRA-6532)

`write_selfFrame`: every engine write (`EngineWrite`, `Fact.lean`) keeps `SelfFrame`, where the state after it meets
the loader's contracts (`Contract`, `LoaderFrame`). `ActsOKN` is `ActsOK` with the report's contracts on each report
event and `LoaderFrame` after each write, and implies it (`ActsOKN.toActsOK`, `FactActsN.toFactActs`,
`FactsOKN.toFactsOK`). Then `factOf_selfFrame` and `runFacts_selfFrame`: every fact and every run of facts keeps
`SelfCoveredInd`.
-/

namespace Workflow

namespace Progress

open SelfCovStep

/-- **Loader contracts the walk reads after each write**, kept by the Go at every load: each attesting step implements
nothing and is a tester's testing step, a reviewer's reviewing step or a step of a role that is not Legion's
(`AttestingShape`, `ProgressSelfCovered.lean`, the same text); the evidence in key order (`EvidenceSorted`, the same
text: `record.Attestations` reads `order by task, attester, position`, `record/attestations.go:300-303`); the joined
inputs in key order (`JoinedSorted`: the loader reads them from the task's map of joined heads,
`corerun/workflowcore/load.go:239`, `inputsOf` `corerun/workflowcore/report.go:35-43`); the step places of each line
first (`StepsFirst`: the retro and the merge end a line, `corerun/workflowcore/line.go:10-16, 30-46`,
`record.Line` `record/plan.go:731-741` at 1f57adef, `plan.Line` `plan/plan.go:657-675, 687-688`). -/
def LoaderFrame (s : State) : Prop :=
  (∀ t ∈ s.tasks, ∀ step ∈ t.line, step.attests = true → step.implements = false ∧
    (step.phase = Testing ∧ step.role = Tester ∨ step.phase = Reviewing ∧ step.role = Reviewer ∨
      step.phase = StepPhase ∧ isLegionRole step.role = false)) ∧
  EvSorted s.evidence ∧ JoinedSorted s ∧ ∀ t ∈ s.tasks, StepsFirst t

/-- `ActsOK` (`Progress.lean`) with the report's contracts on each report event and the loader's frame after each
write. -/
def ActsOKN (stepFn : State → Event → State × List Effect) (guard : State → Act → Prop) (final : State → Prop) :
    State → List (String × Int64) → List Act → Prop
  | s, P, [] => P = [] ∧ final s
  | s, P, .event e :: acts => guard s (.event e) ∧ EventOK s e ∧ (e.kind = EventReport → ReportOK s e.report) ∧
      IdsPositive (stepFn s e).2 ∧ ActsOKN stepFn guard final (stepFn s e).1 (pendAfter P e) acts
  | s, P, .write s' :: acts => guard s (.write s') ∧
    (∃ Q R, EngineWrite s s' Q R ∧ Contract s' ∧ NoHolds s' ∧ Occupants s' ∧ LoaderFrame s' ∧
      ActsOKN stepFn guard final s' ((P ++ Q).filter fun p => p ∉ R) acts)

/-- `CloseOK` (`Progress.lean`) over `ActsOKN`: the acts before the `AgentAvailable` and the acts after it
(`AvailAct`). -/
def CloseOKN (stepFn : State → Event → State × List Effect) («at» : Core.Time) (mid post : List Act) (s : State) :
    Prop :=
  IdsPositive (stepFn s (NewSettle «at»)).2 ∧
    ActsOKN stepFn CloseAct
      (fun x => IdsPositive (stepFn x (NewAgentAvailable «at» (stepFn s (NewSettle «at»)).1.generation)).2 ∧
        ActsOKN stepFn AvailAct (fun _ => True)
          (stepFn x (NewAgentAvailable «at» (stepFn s (NewSettle «at»)).1.generation)).1 [] post)
      (stepFn s (NewSettle «at»)).1 [] mid

/-- `FactActs` (`Progress.lean`) over `ActsOKN`. -/
def FactActsN (stepFn : State → Event → State × List Effect) («at» : Core.Time) (mid post : List Act) :
    State → List (String × Int64) → List Act → Prop :=
  ActsOKN stepFn (fun _ _ => True) (CloseOKN stepFn «at» mid post)

/-- `FactsOK` (`Progress.lean`) over `FactActsN`. -/
def FactsOKN (stepFn : State → Event → State × List Effect) :
    State → List (List Act × Core.Time × List Act × List Act) → Prop
  | _, [] => True
  | s, (acts, «at», mid, post) :: facts =>
    FactActsN stepFn «at» mid post s [] acts ∧ FactsOKN stepFn (factOf stepFn s acts «at» mid post) facts

theorem ActsOKN.toActsOK {stepFn : State → Event → State × List Effect} {guard : State → Act → Prop}
    {final final' : State → Prop} (hf : ∀ x, final x → final' x) :
    ∀ (acts : List Act) (s : State) (P : List (String × Int64)), ActsOKN stepFn guard final s P acts →
      ActsOK stepFn guard final' s P acts
  := by sorry

theorem CloseOKN.toCloseOK {stepFn : State → Event → State × List Effect} {«at» : Core.Time} {mid post : List Act}
    {s : State} (h : CloseOKN stepFn «at» mid post s) : CloseOK stepFn «at» mid post s := by sorry

theorem FactActsN.toFactActs {stepFn : State → Event → State × List Effect} {«at» : Core.Time}
    {mid post : List Act} {s : State} {P : List (String × Int64)} {acts : List Act}
    (h : FactActsN stepFn «at» mid post s P acts) : FactActs stepFn «at» mid post s P acts := by sorry

theorem FactsOKN.toFactsOK {stepFn : State → Event → State × List Effect} :
    ∀ (facts : List (List Act × Core.Time × List Act × List Act)) (s : State), FactsOKN stepFn s facts →
      FactsOK stepFn s facts
  := by sorry

end Progress

namespace SelfCovStep

open Progress DoneOnly

set_option linter.unusedSimpArgs false


theorem clause_of_getD {s : State} (hI : SelfCoveredInd s) (i : Nat) :
    SelfClause s.evidence s.attests (s.tasks.getD i default) := by sorry

theorem ind_set {s : State} {i : Nat} {T : Task} (hI : SelfCoveredInd s) (hT : SelfClause s.evidence s.attests T) :
    SelfCoveredInd { s with tasks := s.tasks.set i T } := by sorry

theorem ind_pointwise {ev : List Attestation} {att : Bool} {old tasks : List Task}
    (hI : ∀ u ∈ old, SelfClause ev att u)
    (h : ∀ k, k < tasks.length → SelfClause ev att (old.getD k default) →
      SelfClause ev att (tasks.getD k default)) :
    ∀ u ∈ tasks, SelfClause ev att u := by sorry

/-- A task running at place 0 waiting for nothing holds the clause: no place of its line is behind it. -/
theorem clause_unstarted {ev : List Attestation} {att : Bool} {T : Task} (hN : T.line.length < 2 ^ 62)
    (hu : Unstarted T) : SelfClause ev att T := by sorry

/-- **The engine's own move keeps the clause** under its narrowing: it writes the place, the state (no pass) and the
wait (none), and goes back, stays, or moves past a step that attests nothing. -/
theorem clause_move {ev : List Attestation} {att : Bool} {old t : Task} (hc : SelfClause ev att old)
    (hN : old.line.length < 2 ^ 62)
    (hf : t = { old with «at» := t.«at», state := t.state, wait := "", joinUnqueued := false })
    (hst : t.state ≠ TaskPassed)
    (ha : t.«at» ≤ old.«at» ∨ t.«at» = old.«at» + 1 ∧ (stepAt old old.«at»).1.attests = false) :
    SelfClause ev att t := by sorry

/-- The frame of a state after a write, from the invariant and the loader's contracts it meets. -/
theorem frame_of_loader {s' : State} (hC : Contract s') (hL : LoaderFrame s') (hI : SelfCoveredInd s') :
    SelfFrame s' := by sorry

theorem getD_mem_gen {α : Type} [Inhabited α] {l : List α} {i : Nat} (h : i < l.length) : l.getD i default ∈ l := by sorry

theorem le_of_le {a b : Nat} (hb : b < 2 ^ 62) (h : a ≤ b) : Int64.ofNat a ≤ Int64.ofNat b := by sorry

theorem lt_of_le_lt {a b c : Int64} (h1 : a ≤ b) (h2 : b < c) : a < c := by sorry

theorem lt_of_lt_le {a b c : Int64} (h1 : a < b) (h2 : b ≤ c) : a < c := by sorry

theorem lt_or_eq_of_place {a b : Int64} (h : a ≤ b) : a < b ∨ a = b := by sorry

/-- The invariant reads a state's tasks, its evidence and its plan, and nothing else. -/
theorem ind_congr {s s' : State} (h : SelfCoveredInd s) (ht : s'.tasks = s.tasks) (he : s'.evidence = s.evidence)
    (ha : s'.attests = s.attests) : SelfCoveredInd s' := by sorry

theorem taskAt_eq (s : State) (i : Nat) : taskAt s i = s.tasks.getD i default := by sorry

/-- The handoff's clear writes the rows and the linked pull requests, and no task, evidence or plan. -/
theorem clearHandoff_fields (s : State) (i : Nat) :
    (clearHandoff s i).tasks = s.tasks ∧ (clearHandoff s i).evidence = s.evidence ∧
      (clearHandoff s i).attests = s.attests := by sorry

/-- The engine's move writes the task at `i`, the merger it owes and the rows its handoff clears: no evidence and no
plan. -/
theorem moveWrite_fields (s : State) (i : Nat) (t : Task) (merger : Bool) :
    (moveWrite s i t merger).tasks = s.tasks.set i t ∧ (moveWrite s i t merger).evidence = s.evidence ∧
      (moveWrite s i t merger).attests = s.attests := by sorry

/-! ### The lines a write leaves -/

/-- `lastAux` over the first `n` steps reversed answers no place below an implementing one. -/
theorem lastAux_max (line : List LineStep) (hN : line.length < 2 ^ 62) :
    ∀ n, n ≤ line.length → ∀ j, j < n → (line.getD j default).implements = true →
      Int64.ofNat (j + 1) ≤ Rows.lastAux (line.take n).reverse (Int64.ofNat n)
  := by sorry

/-- **No implementing place stands above a task's last implementation.** -/
theorem impl_le_last {t : Task} (hN : t.line.length < 2 ^ 62) {j : Nat} (hj : j < t.line.length)
    (himp : (t.line.getD j default).implements = true) : Int64.ofNat (j + 1) ≤ lastImplementation t := by sorry

/-- The step a task's line holds at a place of a prefix of another's is that other's step there. -/
theorem stepAt_pre {t T : Task} (hpre : t.line <+: T.line) (hNT : T.line.length < 2 ^ 62) {j : Nat}
    (hj : j < t.line.length) : stepAt T (Int64.ofNat (j + 1)) = stepAt t (Int64.ofNat (j + 1)) := by sorry

/-- **An attesting place stands past a task's own place where it stands at its last implementation**: the step there
implements, and an attesting step implements nothing. -/
theorem att_after_last {att : Bool} {t : Task} (hN : t.line.length < 2 ^ 62)
    (hA : ∀ step ∈ t.line, step.attests = true → step.implements = false ∧
      (step.phase = Testing ∧ step.role = Tester ∨ step.phase = Reviewing ∧ step.role = Reviewer ∨
        step.phase = StepPhase ∧ isLegionRole step.role = false))
    (hlast : t.«at» = lastImplementation t) (himp : implements t = true) {p : Int64} (ha : AttAt att t p) :
    t.«at» < p := by sorry

/-- A task written with its passed head at its last implementation, running and waiting for no attestation, keeps the
clause: no place its attestation reads is behind it. -/
theorem clause_headWrite {ev : List Attestation} {att : Bool} {t T : Task} (hN : t.line.length < 2 ^ 62)
    (hA : ∀ step ∈ t.line, step.attests = true → step.implements = false ∧
      (step.phase = Testing ∧ step.role = Tester ∨ step.phase = Reviewing ∧ step.role = Reviewer ∨
        step.phase = StepPhase ∧ isLegionRole step.role = false))
    (hT : T = { t with joinedHead := T.joinedHead, passedHead := T.passedHead })
    (hst : t.state = TaskRunning) (hw : t.wait ≠ WaitAttestation)
    (hlast : t.«at» = lastImplementation t ∨ implements t = false) : SelfClause ev att T := by sorry

/-- A task that waits for its attestation at a step whose place it holds its own current pass at, past which no place
its attestation reads stands, keeps the clause. -/
theorem clause_waitAtt {ev : List Attestation} {att : Bool} {t : Task} (hc : SelfClause ev att t)
    (hst : t.state = TaskRunning)
    (hown : implements t = true → AttAt att t t.«at» → OwnAt ev t t.«at»)
    (hafter : implements t = true → ∀ p, t.«at» < p → ¬ AttAt att t p) :
    SelfClause ev att { t with wait := WaitAttestation } := by sorry

/-- A task at place 1 keeps the clause: no place of its line is before it, and it has not passed. -/
theorem clause_atOne {ev : List Attestation} {att : Bool} {T : Task} (hN : T.line.length < 2 ^ 62)
    (hat : T.«at» = 1) (hst : T.state = TaskRunning) (hw : T.wait ≠ WaitAttestation) : SelfClause ev att T := by sorry

/-- A task the engine ends where it stands (`endTasks`: done, or verifying where it merges on an ended change, its
wait ended) keeps the clause: it is not passed, so no place is behind it that was not behind it before, and its
passed clause is vacuous. -/
theorem clause_endTask {ev : List Attestation} {att : Bool} {t : Task} (leave : Bool) (hc : SelfClause ev att t) :
    SelfClause ev att
      { t with state := (if leave = false ∧ merges t = true then TaskVerifying else TaskDone), wait := "" } := by sorry

/-- **The engine's own move keeps the clause** under its narrowing: it writes the place, the state, the wait and the
heads, goes back, stays, or moves past a step that attests nothing, writes a head only at the last implementation, and
passes only where it holds its own current pass at the place it passes at. -/
theorem clause_moveB {ev : List Attestation} {att : Bool} {old t : Task} (hc : SelfClause ev att old)
    (hN : old.line.length < 2 ^ 62)
    (hA : ∀ step ∈ old.line, step.attests = true → step.implements = false ∧
      (step.phase = Testing ∧ step.role = Tester ∨ step.phase = Reviewing ∧ step.role = Reviewer ∨
        step.phase = StepPhase ∧ isLegionRole step.role = false))
    (hf : t = { old with
      «at» := t.«at», state := t.state, wait := t.wait, pass := t.pass,
      passedHead := t.passedHead, joinedHead := t.joinedHead, joinUnqueued := false })
    (hhead : t.passedHead = old.passedHead ∨ t.passedHead ≠ "" ∧
      (old.«at» = lastImplementation old ∨ implements old = false))
    (hahead : t.«at» ≤ old.«at» ∨ t.«at» = old.«at» + 1 ∧ (stepAt old old.«at»).1.attests = false)
    (hown : t.state = TaskPassed → AttAt att t t.«at» → implements t = true → OwnAt ev t t.«at»)
    (hcase : t.state ≠ TaskPassed ∧ t.wait = "" ∨
      t.state = TaskPassed ∧ t.wait = "" ∧ 0 < t.line.length ∧ t.«at» = Int64.ofNat t.line.length) :
    SelfClause ev att t := by sorry

/-- A task whose line is the other's, cut or kept, on a plan that attests nothing keeps the clause: no place its
attestation reads stands, and a passed task still stands at its line's end. -/
theorem clause_lineCut {ev : List Attestation} {att : Bool} {t T : Task} (hc : SelfClause ev att t)
    (hatt : att = false) (hT : T = { t with line := T.line }) (hlen : T.line.length ≤ t.line.length)
    (hsub : implements T = true → implements t = true) (hN : t.line.length < 2 ^ 62) : SelfClause ev att T := by sorry

/-- **A task whose line grew by steps that attest nothing keeps the clause**: every place its attestation reads is a
place of the prefix, where the step and the last implementation are the other's. -/
theorem clause_prefix {ev : List Attestation} {att : Bool} {t T : Task} (hc : SelfClause ev att t)
    (hNT : T.line.length < 2 ^ 62) (hT : T = { t with line := T.line }) (hpre : t.line <+: T.line)
    (htail : ∀ step ∈ T.line.drop t.line.length, step.phase = Retro ∨ step.phase = Merging)
    (hchg : T.line ≠ t.line → t.state ≠ TaskPassed)
    (hA : ∀ step ∈ T.line, step.attests = true → step.implements = false ∧
      (step.phase = Testing ∧ step.role = Tester ∨ step.phase = Reviewing ∧ step.role = Reviewer ∨
        step.phase = StepPhase ∧ isLegionRole step.role = false)) : SelfClause ev att T := by sorry

/-- The round's freshness, as `Fact.lean` states it, gives the walk's (`RoundFreshAt` of the task's index). -/
theorem roundFresh_of {s : State} {task : String} (h : Progress.RoundFresh s task) :
    RoundFresh s task := by sorry

/-- A write that leaves the tasks, the evidence and the plan keeps the frame. -/
theorem frame_same {s s' : State} (hF : SelfFrame s) (ht : s'.tasks = s.tasks) (he : s'.evidence = s.evidence)
    (ha : s'.attests = s.attests) : SelfFrame s' := by sorry

/-- **Every engine write keeps the frame** (`EngineWrite`, `Fact.lean`), where the state after it meets the loader's
contracts. Most writes write no field the clause reads, or write each task from `s`'s with its line, place, state,
wait and passed head (`ind_pointwise`): the read's answer and the join's, the join asked again and unqueued, the run's
start and end, GitHub's state, the running steps, the ancestry read, the move time, the close hold, a told mark, the
rows and sign-offs, the retro's opening, a new generation (whose plan does not attest), an orphan's re-admission (which
carries each task where it stood), a member's clear, the owner, the tree, the tree's wait, the children's wait and
the default plan at the close. The plan's version keeps a started task's line as a prefix (`clause_prefix`), and the
run's start finds every task unstarted or at its first place (`clause_unstarted`, `clause_atOne`), as does the ready
task's join. The end of the tasks where they stand (`endTasks`: done, or verifying at an ended change's merge) passes
none and only shrinks what is behind each (`clause_endTask`).
The rest move a task: the engine's own move (`engineMove`, under its narrowing and its own pass at the place it passes
at), the wait for an attestation (`waitAttest`, at the merge's gate with its own pass there), the pass's head
(`passHead`, written only at the last implementation or for a task that implements nothing) and the review writes
(`reviewHandler`, `roundSettle`, under `RoundFresh`). -/
theorem write_selfFrame {s s' : State} {Q R : List (String × Int64)} (hw : EngineWrite s s' Q R)
    (hF : SelfFrame s) (hC : Contract s') (hL : LoaderFrame s') : SelfFrame s' := by sorry

/-! ## Every act list, fact and run -/

/-- Every act list `ActsOKN` admits keeps the frame, and ends where `final` holds. -/
theorem actsN_selfFrame {guard : State → Act → Prop} {final : State → Prop} :
    ∀ (acts : List Act) (s : State) (P : List (String × Int64)), SelfFrame s →
      ActsOKN step guard final s P acts → SelfFrame (runActs step s acts) ∧ final (runActs step s acts)
  := by sorry

theorem newSettle_kind (at' : Core.Time) : (NewSettle at').kind = EventReport → False := by sorry

theorem newAgentAvailable_kind (at' : Core.Time) (g : Int64) :
    (NewAgentAvailable at' g).kind = EventReport → False := by sorry

/-- The close of a fact keeps the frame: its `Settle`, the engine's acts inside it, its `AgentAvailable`, and the acts
after it. -/
theorem close_selfFrame (s : State) («at» : Core.Time) (mid post : List Act) (h : SelfFrame s)
    (hC : CloseOKN step «at» mid post s) : SelfFrame (closeFact step s «at» mid post) := by sorry

/-- **Every fact keeps `SelfFrame`, so `SelfCoveredInd`.** -/
theorem factOf_selfFrame {s : State} {acts : List Act} {«at» : Core.Time} {mid post : List Act} (h : SelfFrame s)
    (hF : FactActsN step «at» mid post s [] acts) : SelfFrame (factOf step s acts «at» mid post) := by sorry

theorem factOf_selfCoveredInd {s : State} {acts : List Act} {«at» : Core.Time} {mid post : List Act}
    (h : SelfFrame s) (hF : FactActsN step «at» mid post s [] acts) :
    SelfCoveredInd (factOf step s acts «at» mid post) := by sorry

/-- **Every run of facts keeps `SelfFrame`, so `SelfCoveredInd`.** -/
theorem runFacts_selfFrame :
    ∀ (facts : List (List Act × Core.Time × List Act × List Act)) (s : State), SelfFrame s →
      FactsOKN step s facts → SelfFrame (runFacts step s facts)
  := by sorry

theorem runFacts_selfCoveredInd (facts : List (List Act × Core.Time × List Act × List Act)) (s : State)
    (h : SelfFrame s)
    (hok : FactsOKN step s facts) : SelfCoveredInd (runFacts step s facts) := by sorry

end SelfCovStep

end Workflow


end ProgressLine
