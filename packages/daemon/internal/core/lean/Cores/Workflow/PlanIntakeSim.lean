import Cores.Workflow.PlanIntake

/-!
# A random simulation of 8a's kept-tasks property over runs of facts (INFRA-6532)

The property (`KeptTasks`): no run removes a task of the accepted plan that has implementation work: a run, a commit, or
an open pull request (`PlanIntake.Work`).

A run is a first plan and a list of facts (`Fact.lean`, `runFacts`). Each fact is its acts, then its close: the core's
`Settle`, the engine's start of each task whose needs are done (`CloseAct.readyMove`, `CloseAct.startRun`), then
`AgentAvailable`. An act is one of:

- `startRun`: the engine's start of the step a task stands at (`EngineWrite.startRun`, `record.StartRun`);
- `runEnd`: the end of a run that is over (`EngineWrite.runEnd`, `RunOver`);
- `pull`: GitHub's state of the task's own pull request, opened or pushed to a new head (`EngineWrite.gitHub`);
- `report`: the core's event of a report of the step the task stands at, passing (`Workflow.step`, `report`);
- `stop`: the owner's `stop_task` (`PlanIntake.stopTask`);
- `version`: `register_plan` of a later version (today's `PlanIntake.planVersion`, or the decided intake
  `planVersionDecided`).

The step is a parameter (`stepFn`), the copy's `Workflow.step` in every run here but the planted fault's
(`Faults/PlanIntakeSettleDrops.lean`). Each act and each part of the close is checked against the state before it: a
task of the plan that had implementation work and that the act's result lacks is a counterexample (`Finding`). A run
replays through `Progress.runFacts` to the state the simulation left (`replays`), and its core events are counted where
they add, drop or reorder a task (`movesIn`).

The generator (`genRun`) is seeded (`rngOf`, xorshift64): a first plan of 2 to 4 tasks (`a` to `d`), each of one or two
steps and needing an earlier task with odds 35 in 100, the plan attesting with odds 1 in 2; then 10 facts of 1 to 3
acts each, each act drawn for the state it acts on. A version adds tasks of fresh ids only, so a step_starts row, kept
by id after its task's removal, never stands for a later task of the same id. A counterexample's run is shrunk
(`shrink`) by dropping facts, acts and first-plan tasks while it still fails.

`kept_of_step` proves `KeptTasks decided stepFn` for every step that adds, drops and reorders no task
(`StepKeepsIds`). The searches and today's counterexample are `PlanIntakeRuns.lean`.
-/

namespace Workflow
namespace PlanIntake

open Progress

/-! ## Lines -/

/-- An implementation step of task `id`, its claim the task's own (`record.StepRunClaim` names the task). -/
def implStep (id : String) : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "impl-" ++ id, implements := true }

/-- A review step of task `id`. -/
def reviewStep (id : String) : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "review-" ++ id }

/-- The line of shape 0 (implementation alone) or 1 (implementation, then review). -/
def lineOf (shape : Nat) (id : String) : List LineStep :=
  if shape == 0 then [implStep id] else [implStep id, reviewStep id]

/-- A block of a version: task `id` of line shape `shape` needing `needs`. -/
def blk (id : String) (shape : Nat) (needs : List String) : Block := { id, line := lineOf shape id, needs }

/-- The shape of a line. -/
def shapeOf (line : List LineStep) : Nat := if line.length ≤ 1 then 0 else 1

/-! ## The acts a run chooses -/

/-- One act of a fact, named by task id so a run replays after the shrink drops some of it. -/
inductive Choice
  | startRun (id : String)
  | runEnd (k : Nat)
  | pull (id : String)
  | report (id : String)
  | stop (id : String)
  | version (next : List Block)
  deriving DecidableEq, Inhabited

/-- An intake of a later version. -/
structure Intake where
  name : String
  version : World → List Block → Answer

/-- Today's intake (`planVersion`). -/
def today : Intake := ⟨"today", planVersion⟩

/-- The decided intake (`planVersionDecided`: spec lines 590-592, LEGION 2026-12-18 05:03Z). -/
def decided : Intake := ⟨"decided intake", planVersionDecided⟩

/-- `RunOver` (`Fact.lean:97-98`) as a test. -/
def runOverB (s : State) (r : OpenRun) : Bool :=
  r.generation != s.generation ||
    s.tasks.all fun t => !(t.id == r.task && decide (Idle t) && t.«at» == r.place) || decide (StartOwed s t)

/-- What a choice did: the state it left, the act it made (none where it was refused or found nothing to act on), and
what it did, in words. -/
structure Did where
  w : World
  act : Option Act
  says : String

/-- The time of act `k` of fact `f`. -/
def actTime (f k : Nat) : Core.Time := Int64.ofNat (100 * f + 10 + k)

/-- The time of the close of fact `f`. -/
def closeTime (f : Nat) : Core.Time := Int64.ofNat (100 * f + 90)

/-- A name of act `k` of fact `f`, for a fresh commit or report key. -/
def nameAt (pre : String) (f k : Nat) : String := pre ++ toString f ++ "." ++ toString k

/-- Words for a list of ids. -/
def idsWords (l : List String) : String := "[" ++ ", ".intercalate l ++ "]"

/-- A version in words that read back as Lean (`blk`). -/
def versionWords (next : List Block) : String :=
  "[" ++ ", ".intercalate (next.map fun b =>
    "blk \"" ++ b.id ++ "\" " ++ toString (shapeOf b.line) ++ " [" ++
      ", ".intercalate (b.needs.map fun n => "\"" ++ n ++ "\"") ++ "]") ++ "]"

/-- A choice in words that read back as Lean. -/
def Choice.words : Choice → String
  | .startRun id => "Choice.startRun \"" ++ id ++ "\""
  | .runEnd k => "Choice.runEnd " ++ toString k
  | .pull id => "Choice.pull \"" ++ id ++ "\""
  | .report id => "Choice.report \"" ++ id ++ "\""
  | .stop id => "Choice.stop \"" ++ id ++ "\""
  | .version next => "Choice.version " ++ versionWords next

/-- The answer's words. -/
def answerWords (what : String) : Answer → String
  | .taken _ => what ++ ": taken"
  | .refused code tasks => what ++ ": refused " ++ code ++ " " ++ idsWords tasks

/-- The first refusal code among a step's effects, "" for none. -/
def refusalOf (effects : List Effect) : String :=
  ((effects.find? (·.kind == "refuse")).map (·.refuse.code)).getD ""

/-- Act `k` of fact `f`. -/
def applyChoice (I : Intake) (stepFn : State → Event → State × List Effect) (f k : Nat) (w : World) :
    Choice → Did
  | .startRun id =>
    match taskOf w id with
    | some t =>
      if t.state == TaskRunning && t.wait == "" && (stepAt t t.«at»).2 &&
          !w.s.openRuns.any (fun r => r.task == id && r.place == t.«at») then
        let w' := startStep w id
        ⟨w', some (.write w'.s), "start the run of " ++ id ++ " at " ++ toString t.«at»⟩
      else ⟨w, none, "start the run of " ++ id ++ ": no step stands"⟩
    | none => ⟨w, none, "start the run of " ++ id ++ ": no such task"⟩
  | .runEnd k =>
    match w.s.openRuns.filter (runOverB w.s) with
    | [] => ⟨w, none, "end a run: none is over"⟩
    | over =>
      let r := over.getD (k % over.length) default
      let w' := { w with s := { w.s with openRuns := w.s.openRuns.erase r } }
      ⟨w', some (.write w'.s), "end the run of " ++ r.task ++ " at " ++ toString r.place⟩
  | .pull id =>
    match taskIndex w.s.tasks id with
    | (i, true) =>
      let t := w.s.tasks.getD i default
      if t.«at» != 0 && t.pullState != PullRequestMerged then
        let head := nameAt "h" f k
        let w' := { w with s := withTask w.s i { t with pullState := PullRequestOpen, pullHead := head } }
        ⟨w', some (.write w'.s), "GitHub: the pull request of " ++ id ++ " open at " ++ head⟩
      else ⟨w, none, "GitHub: " ++ id ++ " has no branch"⟩
    | (_, false) => ⟨w, none, "GitHub: no such task " ++ id⟩
  | .report id =>
    match taskOf w id with
    | some t =>
      if t.state == TaskRunning && t.wait == "" && (stepAt t t.«at»).2 then
        let step := (stepAt t t.«at»).1
        let e := NewReport (actTime f k) { (default : Report) with
          key := nameAt "k" f k, claim := claimOf w.s t t.«at», role := step.role, task := id,
          generation := w.s.generation, serving := w.s.generation, commit := nameAt "h" f k, verdict := VerdictPass,
          summary := "done", body := "report" }
        let out := stepFn w.s e
        let code := refusalOf out.2
        ⟨{ w with s := out.1 }, some (.event e),
          "report of " ++ id ++ " at " ++ toString t.«at» ++ (if code == "" then ": taken" else ": refused " ++ code)⟩
      else ⟨w, none, "report of " ++ id ++ ": no step stands"⟩
    | none => ⟨w, none, "report of " ++ id ++ ": no such task"⟩
  | .stop id =>
    let a := stopTask w id
    ⟨match a with | .taken w' => w' | .refused _ _ => w, a.act, answerWords ("stop_task " ++ id) a⟩
  | .version next =>
    let a := I.version w next
    ⟨match a with | .taken w' => w' | .refused _ _ => w, a.act, answerWords ("version " ++ versionWords next) a⟩

/-! ## The check -/

/-- A counterexample: the fact, the act or part of the close that removed the task, the task, its record state before,
and its work before. -/
structure Finding where
  fact : Nat
  act : String
  task : String
  state : RecordState
  work : Work
  deriving DecidableEq, Repr, Inhabited

/-- A run so far: the world, the facts as `runFacts` takes them, what each act did, and the first counterexample; and the
steps changed of tasks with work, which LEGION's decision of 2026-12-18 05:03Z allows for a stopped task: the record
state before of each such task, and the first. -/
structure Sim where
  w : World
  facts : List (List Act × Core.Time × List Act)
  log : List String
  found : Option Finding
  relinedStates : List RecordState
  lineFound : Option Finding

/-- The tasks of `before` with implementation work that `after` lacks. -/
def removals (before after : World) : List Task :=
  before.s.tasks.filter fun t => hasWork before t && !after.s.tasks.any (·.id == t.id)

/-- The tasks of `before` with implementation work that stand in `after` with another line. -/
def relined (before after : World) : List Task :=
  before.s.tasks.filter fun t => hasWork before t && after.s.tasks.any fun u => u.id == t.id && u.line != t.line

/-- What act `label` of fact `f` did to task `t` of `before`. -/
def findingOf (f : Nat) (label : String) (before : World) (t : Task) : Finding :=
  { fact := f, act := label, task := t.id, state := recordState before t, work := workOf before t }

/-- Records each task with work whose steps an act changed. -/
def observeLine (f : Nat) (label : String) (before after : World) (sim : Sim) : Sim :=
  match relined before after with
  | [] => sim
  | t :: ts => { sim with relinedStates := sim.relinedStates ++ (t :: ts).map (recordState before),
                          lineFound := sim.lineFound.orElse fun _ => some (findingOf f label before t) }

/-- Checks one act or part of the close, from `before` to `after`. -/
def observe (f : Nat) (label : String) (before after : World) (sim : Sim) : Sim :=
  let sim := observeLine f label before after sim
  match sim.found, removals before after with
  | none, t :: _ => { sim with found := some (findingOf f label before t) }
  | _, _ => sim

/-- One act: applied, checked and logged. -/
def actStep (I : Intake) (stepFn : State → Event → State × List Effect) (f : Nat) :
    Sim × List Act × Nat → Choice → Sim × List Act × Nat
  | (sim, acts, k), c =>
    let d := applyChoice I stepFn f k sim.w c
    let sim := observe f d.says sim.w d.w sim
    ({ sim with w := d.w, log := sim.log ++ ["fact " ++ toString f ++ ": " ++ d.says] }, acts ++ d.act.toList, k + 1)

/-- The engine's start of each task whose needs are done, at the end of the `Settle`'s apply (`runReady`,
`carry.go:708-724`): its move to its first step (`CloseAct.readyMove`) and its run's start (`CloseAct.startRun`). -/
def runReady (w : World) : World × List Act :=
  (List.range w.s.tasks.length).foldl (fun (w, acts) i =>
    let t := w.s.tasks.getD i default
    if decide (Unstarted t) && needsDone w.s t then
      let w1 : World := { w with s := withTask w.s i { t with «at» := 1 } }
      let w2 := startStep w1 t.id
      (w2, acts ++ [.write w1.s, .write w2.s])
    else (w, acts)) (w, [])

/-- The close of fact `f` after its acts (`closeFact`): the `Settle`, the engine's starts, `AgentAvailable`, each checked. -/
def closeStep (stepFn : State → Event → State × List Effect) (f : Nat) : Sim × List Act × Nat → Sim
  | (sim, acts, _) =>
    let w0 := sim.w
    let w1 : World := { w0 with s := (stepFn w0.s (NewSettle (closeTime f))).1 }
    let sim := observe f "settle" w0 w1 sim
    let (w2, mid) := runReady w1
    let sim := observe f "start of the ready tasks" w1 w2 sim
    let w3 : World := { w2 with s := (stepFn w2.s (NewAgentAvailable (closeTime f) w1.s.generation)).1 }
    let sim := observe f "agent available" w2 w3 sim
    { sim with w := w3, facts := sim.facts ++ [(acts, closeTime f, mid)] }

/-- Fact `f` of chosen acts. -/
def runFact (I : Intake) (stepFn : State → Event → State × List Effect) (sim : Sim) (f : Nat) (cs : List Choice) :
    Sim :=
  closeStep stepFn f (cs.foldl (actStep I stepFn f) (sim, [], 0))

/-- The issue's own pull request, open (an implementation step's report needs one, `HANDOFF_NO_PULL_REQUEST`). -/
def issuePull : PullRequest :=
  { (default : PullRequest) with state := PullRequestOpen, head := "h0", repo := "legion", number := 1 }

/-- The world of a first plan, before its first step: each task waits at no act. -/
def initial (plan : List Block) (attests : Bool) : World where
  s := { (default : State) with
    issue := "LEGION-208", generation := 1, attests, runningAgentsKnown := true, pullRequest := issuePull,
    tasks := plan.map addedTask }
  stopped := []
  starts := []

/-- The empty run. -/
def Sim.start (w : World) : Sim := { w, facts := [], log := [], found := none, relinedStates := [], lineFound := none }

/-- A run of chosen facts from `w`. -/
def simulate (I : Intake) (stepFn : State → Event → State × List Effect) (w : World) (run : List (List Choice)) :
    Sim :=
  (run.foldl (fun (sim, f) cs => (runFact I stepFn sim f cs, f + 1)) (Sim.start w, 0)).1

/-- The run replays through the shared fact (`Progress.runFacts`) to the state the simulation left. -/
def replays (stepFn : State → Event → State × List Effect) (w : World) (sim : Sim) : Bool :=
  decide (runFacts stepFn w.s sim.facts = sim.w.s)

/-- 1 where the core's event `e` adds, drops or reorders a task of `s`, else 0. -/
def moved (stepFn : State → Event → State × List Effect) (s : State) (e : Event) : Nat :=
  if (stepFn s e).1.tasks.map (·.id) == s.tasks.map (·.id) then 0 else 1

/-- How many core events of a run of facts from `s` add, drop or reorder a task: the evidence over the run for the one
property of the core that `kept_of_step` assumes (`StepKeepsIds`). -/
def movesIn (stepFn : State → Event → State × List Effect) : State → List (List Act × Core.Time × List Act) → Nat
  | _, [] => 0
  | s, (acts, «at», mid) :: facts =>
    let (s1, n1) := acts.foldl (fun (x : State × Nat) a => match a with
      | .event e => ((stepFn x.1 e).1, x.2 + moved stepFn x.1 e)
      | .write s' => (s', x.2)) (s, 0)
    let s2 := (stepFn s1 (NewSettle «at»)).1
    n1 + moved stepFn s1 (NewSettle «at») + moved stepFn (runActs stepFn s2 mid) (NewAgentAvailable «at» s2.generation) +
      movesIn stepFn (factOf stepFn s acts «at» mid) facts

/-- 8a's kept-tasks property of an intake over the step `stepFn`: from any valid first plan, no run of facts removes a
task of the accepted plan that has implementation work. -/
def KeptTasks (I : Intake) (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ plan attests run, valid plan = true → (simulate I stepFn (initial plan attests) run).found = none

/-! ## The generator -/

/-- xorshift64. -/
structure Rng where
  x : UInt64

def Rng.next (g : Rng) : UInt64 × Rng :=
  let x := g.x
  let x := x ^^^ (x <<< 13)
  let x := x ^^^ (x >>> 7)
  let x := x ^^^ (x <<< 17)
  (x, ⟨x⟩)

/-- A number below `n` (0 for `n` = 0). -/
def Rng.below (g : Rng) (n : Nat) : Nat × Rng :=
  let (v, g) := g.next
  (if n == 0 then 0 else v.toNat % n, g)

/-- True with odds `num` in `den`. -/
def Rng.chance (g : Rng) (num den : Nat) : Bool × Rng :=
  let (v, g) := g.below den
  (decide (v < num), g)

/-- An element of `l`, none for the empty list. -/
def Rng.pick {α : Type} [Inhabited α] (g : Rng) (l : List α) : Option α × Rng :=
  if l.isEmpty then (none, g) else
    let (i, g) := g.below l.length
    (some (l.getD i default), g)

/-- The generator of seed `seed`, warmed up. -/
def rngOf (seed : Nat) : Rng :=
  let g : Rng := ⟨UInt64.ofNat (seed * 2654435761 + 88172645463325252)⟩
  (g.next.2.next.2.next.2.next).2

/-- A first plan: 2 to 4 tasks, each of shape 0 or 1, each but the first needing an earlier task with odds 35 in 100;
and whether the plan attests, with odds 1 in 2. -/
def genPlan (g : Rng) : List Block × Bool × Rng :=
  let (n, g) := g.below 3
  let ids := ["a", "b", "c", "d"].take (n + 2)
  let (plan, g) := ids.foldl (fun (plan, g) id =>
    let (shape, g) := g.below 2
    let (needs, g) := g.chance 35 100
    let (need, g) := g.pick (plan.map (·.id))
    (plan ++ [blk id shape (if needs then need.toList else [])], g)) (([] : List Block), g)
  let (attests, g) := g.chance 1 2
  (plan, attests, g)

/-- A later version of `w`'s plan: each task kept with odds 55 in 100, given its other line with odds 15 in 100, and
removed otherwise; a task added with odds 40 in 100, needing a kept one with odds 30 in 100; each need of a removed task
dropped. -/
def genVersion (g : Rng) (w : World) (f k : Nat) : List Block × Rng :=
  let (kept, g) := w.s.tasks.foldl (fun (kept, g) t =>
    let (r, g) := g.below 100
    if r < 55 then (kept ++ [blockOf t], g)
    else if r < 70 then (kept ++ [{ blockOf t with line := lineOf (1 - shapeOf t.line) t.id }], g)
    else (kept, g)) (([] : List Block), g)
  let (adds, g) := g.chance 40 100
  let (shape, g) := g.below 2
  let (needs, g) := g.chance 30 100
  let (need, g) := g.pick (kept.map (·.id))
  let added := if adds then [blk (nameAt "n" f k) shape (if needs then need.toList else [])] else []
  let next := kept ++ added
  (next.map fun b => { b with needs := b.needs.filter fun n => next.any (·.id == n) }, g)

/-- An act for act `k` of fact `f` of `w`: a run's start 20, a run's end 8, GitHub 15, a report 25, a stop 12 and a
version 20 in 100, each of a task it can act on where one is. -/
def genChoice (g : Rng) (w : World) (f k : Nat) : Choice × Rng :=
  let ids := w.s.tasks.map (·.id)
  let standing := (w.s.tasks.filter fun t =>
    t.state == TaskRunning && t.wait == "" && (stepAt t t.«at»).2).map (·.id)
  let started := (w.s.tasks.filter (·.«at» != 0)).map (·.id)
  let (r, g) := g.below 100
  let either (l : List String) (g : Rng) : String × Rng :=
    match g.pick l with
    | (some id, g) => (id, g)
    | (none, g) => ((g.pick ids).1.getD "a", (g.pick ids).2)
  if r < 20 then
    let (id, g) := either (standing.filter fun id =>
      !w.s.openRuns.any (fun o => o.task == id && some o.place == ((taskOf w id).map (·.«at»)))) g
    (.startRun id, g)
  else if r < 28 then
    let (n, g) := g.below 4
    (.runEnd n, g)
  else if r < 43 then
    let (id, g) := either started g
    (.pull id, g)
  else if r < 68 then
    let (id, g) := either standing g
    (.report id, g)
  else if r < 80 then
    let (id, g) := either ids g
    (.stop id, g)
  else
    let (next, g) := genVersion g w f k
    (.version next, g)

/-- The number of facts of a generated run. -/
def factsPerRun : Nat := 10

/-- A run of seed `seed`: its first plan, whether it attests, and its facts, each of 1 to 3 acts. -/
def genRun (I : Intake) (stepFn : State → Event → State × List Effect) (seed : Nat) :
    List Block × Bool × List (List Choice) :=
  let (plan, attests, g) := genPlan (rngOf seed)
  let (_, _, run) := (List.range factsPerRun).foldl (fun (sim, g, run) f =>
    let (n, g) := g.below 3
    let (acc, g, cs) := (List.range (n + 1)).foldl (fun (acc, g, cs) k =>
      let (c, g) := genChoice g acc.1.w f k
      (actStep I stepFn f acc c, g, cs ++ [c])) (((sim, [], 0) : Sim × List Act × Nat), g, ([] : List Choice))
    (closeStep stepFn f acc, g, run ++ [cs])) (Sim.start (initial plan attests), g, ([] : List (List Choice)))
  (plan, attests, run)

/-! ## The shrink -/

/-- The run fails: it removes a task with work. -/
def fails (I : Intake) (stepFn : State → Event → State × List Effect) (plan : List Block) (attests : Bool)
    (run : List (List Choice)) : Bool :=
  valid plan && (simulate I stepFn (initial plan attests) run).found.isSome

/-- `l` without its element at `i`. -/
def dropAt {α : Type} (l : List α) (i : Nat) : List α := l.take i ++ l.drop (i + 1)

/-- One pass: drop each fact, then each act, then each first-plan task (with the needs that name it), while the run
still fails. -/
def shrinkPass (I : Intake) (stepFn : State → Event → State × List Effect) :
    List Block × List (List Choice) → Bool → List Block × List (List Choice)
  | (plan, run), attests =>
    let run := (List.range run.length).reverse.foldl (fun run i =>
      let r := dropAt run i
      if fails I stepFn plan attests r then r else run) run
    let run := (List.range run.length).foldl (fun run i =>
      let cs := run.getD i []
      (List.range cs.length).reverse.foldl (fun run j =>
        let r := run.set i (dropAt (run.getD i []) j)
        if fails I stepFn plan attests r then r else run) run) run
    let plan := (List.range plan.length).reverse.foldl (fun plan i =>
      let id := (plan.getD i default).id
      let p := (dropAt plan i).map fun b => { b with needs := b.needs.filter (· != id) }
      if fails I stepFn p attests run then p else plan) plan
    (plan, run)

/-- Three passes of the shrink. -/
def shrink (I : Intake) (stepFn : State → Event → State × List Effect) (plan : List Block) (attests : Bool)
    (run : List (List Choice)) : List Block × List (List Choice) :=
  let p := shrinkPass I stepFn (plan, run) attests
  let p := shrinkPass I stepFn p attests
  shrinkPass I stepFn p attests

/-! ## The search -/

/-- The seeds of every search here. -/
def seeds : List Nat := List.range' 1 1000

/-- Words for a work. -/
def workWords (k : Work) : String :=
  ", ".intercalate <|
    (if k.started then ["a step_starts row"] else []) ++
    (k.runs.map fun (p, role) => "a run of " ++ role ++ " at " ++ toString p) ++
    (k.openRuns.map fun p => "an open run at " ++ toString p) ++
    (k.commits.map fun c => "commit " ++ c) ++
    (if k.openPull then ["an open pull request"] else [])

/-- The word `plan_tasks.state` stores for a record state (`record/plan.go:68-77`). -/
def RecordState.word : RecordState → String
  | .waiting => "waiting"
  | .running => "running"
  | .held => "held"
  | .passed => "passed"
  | .done => "done"
  | .stopped => "stopped"
  | .left => "left"

/-- Words for a finding. -/
def findingWords (x : Finding) : String :=
  "fact " ++ toString x.fact ++ ", " ++ x.act ++ ": removed task " ++ x.task ++ " (" ++ x.state.word ++ ") with " ++
    workWords x.work

/-- Words for a plan. -/
def planWords (plan : List Block) (attests : Bool) : String :=
  "plan " ++ versionWords plan ++ ", attests " ++ toString attests

/-- Words for a run. -/
def runWords (run : List (List Choice)) : String :=
  "[" ++ ", ".intercalate (run.map fun cs => "[" ++ ", ".intercalate (cs.map Choice.words) ++ "]") ++ "]"

/-- Words for the first act of a run that changed the steps of a task with work. -/
def relinedWords (x : Finding) : String :=
  "fact " ++ toString x.fact ++ ", " ++ x.act ++ ": changed the steps of task " ++ x.task ++ " (" ++ x.state.word ++
    ") with " ++ workWords x.work

/-- The search of `seeds` for a counterexample, each run generated with the intake `gen` and simulated with the intake
`I`, over the step `stepFn`: how many runs fail; whether every run replays through `runFacts`; how many core events add,
drop or reorder a task (`movesIn`); the first failing seed, how many runs it took and the finding, then its run shrunk,
with the finding and log of the shrunk run. Then the steps changed of tasks with work, by the record state of each
task before (LEGION's decision of 2026-12-18 05:03Z allows it for a stopped task), and the first. -/
def search (gen I : Intake) (stepFn : State → Event → State × List Effect) : List String :=
  let sims := seeds.map fun seed =>
    let (plan, attests, run) := genRun gen stepFn seed
    (seed, plan, attests, run, simulate I stepFn (initial plan attests) run)
  let failing := sims.filter fun (_, _, _, _, sim) => sim.found.isSome
  let replayed := sims.all fun (_, plan, attests, _, sim) => replays stepFn (initial plan attests) sim
  let moves := sims.foldl (fun n (_, plan, attests, _, sim) => n + movesIn stepFn (initial plan attests).s sim.facts) 0
  let acts := sims.foldl (fun n (_, _, _, run, _) => n + run.foldl (fun m cs => m + cs.length) 0) 0
  let head := [I.name ++ (if gen.name == I.name then "" else " on the runs of " ++ gen.name) ++ ": " ++
    toString seeds.length ++ " runs (seeds 1-" ++ toString seeds.length ++ ", " ++ toString factsPerRun ++
    " facts each), " ++ toString acts ++ " acts; " ++ toString failing.length ++
    " runs remove a task with implementation work; every run replays through runFacts: " ++ toString replayed ++
    "; core events that add, drop or reorder a task: " ++ toString moves]
  let body := match failing with
    | [] => ["no counterexample"]
    | (seed, plan, attests, run, sim) :: _ =>
      let index := (seeds.findIdx? (· == seed)).getD 0
      let (p, r) := shrink I stepFn plan attests run
      let small := simulate I stepFn (initial p attests) r
      ["first counterexample: seed " ++ toString seed ++ ", after " ++ toString (index + 1) ++ " runs",
       "  " ++ planWords plan attests,
       "  " ++ (sim.found.map findingWords).getD "",
       "shrunk: " ++ planWords p attests,
       "  run " ++ runWords r,
       "  " ++ (small.found.map findingWords).getD ""] ++
        small.log.map ("  " ++ ·)
  let relines := sims.filter fun (_, _, _, _, sim) => sim.lineFound.isSome
  let states := sims.foldl (fun l (_, _, _, _, sim) => l ++ sim.relinedStates) []
  let count (r : RecordState) : String := toString (states.filter (· == r)).length
  let tail := ["steps changed of a task with implementation work: " ++ toString states.length ++ " in " ++
    toString relines.length ++ " runs; stopped " ++ count .stopped ++ ", waiting " ++ count .waiting ++ ", other " ++
    toString (states.filter fun r => r != .stopped && r != .waiting).length] ++
    match relines with
    | [] => []
    | (seed, _, _, _, sim) :: _ => ["  first: seed " ++ toString seed ++ ", " ++ (sim.lineFound.map relinedWords).getD ""]
  head ++ body ++ tail

/-- Prints each line. -/
def printLines (lines : List String) : IO Unit := lines.forM IO.println

/-! ## The kept-tasks property of the decided intake, from one property of the core's step

`kept_of_step`: with the decided intake, `KeptTasks` holds for every core step that adds, drops and reorders no task
(`StepKeepsIds`). Every act here but a taken version keeps the ids (`applyChoice_kept`), a taken version keeps each task
with implementation work and gives distinct ids (`decided_keeps`, `decided_ids`), so no part of a run finds a
counterexample, by induction over the run (`simulate_holds`). What is left to make `KeptTasks decided step` a theorem is
`StepKeepsIds step`. -/

/-- The core's step keeps the ids of the tasks, in order, from a state whose ids are distinct: it adds, drops and
reorders no task. -/
def StepKeepsIds (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ s e, (s.tasks.map (·.id)).Nodup → (stepFn s e).1.tasks.map (·.id) = s.tasks.map (·.id)

/-- A part of a run from `before` to `after`, from distinct ids, keeps every task with implementation work and leaves
distinct ids. -/
def Kept (before after : World) : Prop :=
  (ids before).Nodup → (∀ t ∈ before.s.tasks, hasWork before t = true → t.id ∈ ids after) ∧ (ids after).Nodup

theorem kept_of_ids {before after : World} (h : (ids before).Nodup → ids after = ids before) : Kept before after := by
  intro hN
  rw [h hN]
  exact ⟨fun t ht _ => List.mem_map.mpr ⟨t, ht, rfl⟩, hN⟩

theorem removals_nil {before after : World} (h : ∀ t ∈ before.s.tasks, hasWork before t = true → t.id ∈ ids after) :
    removals before after = [] := by
  unfold removals
  apply List.filter_eq_nil_iff.mpr
  intro t ht hc
  simp only [Bool.and_eq_true, Bool.not_eq_true'] at hc
  obtain ⟨u, hu, hid⟩ := List.mem_map.mp (h t ht hc.1)
  have : after.s.tasks.any (·.id == t.id) = true := List.any_eq_true.mpr ⟨u, hu, by simp [hid]⟩
  rw [hc.2] at this
  exact absurd this (by decide)

theorem observeLine_found (f : Nat) (l : String) (before after : World) (sim : Sim) :
    (observeLine f l before after sim).found = sim.found := by
  unfold observeLine
  split <;> rfl

theorem observe_found {f : Nat} {l : String} {before after : World} {sim : Sim} (h : removals before after = []) :
    (observe f l before after sim).found = sim.found := by
  unfold observe
  rw [h]
  dsimp only
  split
  · next heq => cases heq
  · exact observeLine_found ..

/-- Each act of the decided intake's runs keeps every task with implementation work, and distinct ids. -/
theorem applyChoice_kept {stepFn : State → Event → State × List Effect} (hstep : StepKeepsIds stepFn) (f k : Nat)
    (w : World) (c : Choice) : Kept w (applyChoice decided stepFn f k w c).w := by
  cases c with
  | stop id =>
    simp only [applyChoice]
    split
    · next w' heq => exact kept_of_ids fun _ => stopTask_ids heq
    · exact kept_of_ids fun _ => rfl
  | version next =>
    simp only [applyChoice]
    split
    · next w' heq =>
      intro _
      exact ⟨decided_keeps (heq : planVersionDecided w next = .taken w'), (decided_ids heq).2⟩
    · exact kept_of_ids fun _ => rfl
  | _ =>
    simp only [applyChoice]
    repeat' split
    all_goals first
      | exact kept_of_ids fun _ => rfl
      | exact kept_of_ids fun _ => by unfold ids; rw [startStep_tasks]
      | exact kept_of_ids fun _ => withTask_ids _ _ _ rfl
      | exact kept_of_ids fun hN => hstep _ _ hN

/-- What a run keeps: no counterexample yet, and distinct ids. -/
def Holds (sim : Sim) : Prop := sim.found = none ∧ (ids sim.w).Nodup

theorem actStep_holds {stepFn : State → Event → State × List Effect} (hstep : StepKeepsIds stepFn) (f : Nat)
    (acc : Sim × List Act × Nat) (c : Choice) (h : Holds acc.1) : Holds (actStep decided stepFn f acc c).1 := by
  obtain ⟨sim, acts, k⟩ := acc
  have hk := applyChoice_kept hstep f k sim.w c h.2
  refine ⟨?_, hk.2⟩
  show (observe f _ sim.w _ sim).found = none
  rw [observe_found (removals_nil hk.1)]
  exact h.1

theorem actSteps_holds {stepFn : State → Event → State × List Effect} (hstep : StepKeepsIds stepFn) (f : Nat) :
    ∀ (cs : List Choice) (acc : Sim × List Act × Nat), Holds acc.1 → Holds (cs.foldl (actStep decided stepFn f) acc).1
  | [], _, h => h
  | c :: cs, acc, h => actSteps_holds hstep f cs _ (actStep_holds hstep f acc c h)

theorem runReady_ids (w : World) : ids (runReady w).1 = ids w := by
  unfold runReady
  generalize List.range w.s.tasks.length = l
  suffices ∀ acts, ids (l.foldl (fun (x : World × List Act) i =>
      let t := x.1.s.tasks.getD i default
      if decide (Unstarted t) && needsDone x.1.s t then
        ((startStep { x.1 with s := withTask x.1.s i { t with «at» := 1 } } t.id),
          x.2 ++ [.write (withTask x.1.s i { t with «at» := 1 }),
            .write (startStep { x.1 with s := withTask x.1.s i { t with «at» := 1 } } t.id).s])
      else x) (w, acts)).1 = ids w from this []
  induction l generalizing w with
  | nil => intro _; rfl
  | cons x xs ih =>
    intro acts
    rw [List.foldl_cons]
    dsimp only
    split
    · rw [ih]; unfold ids; rw [startStep_tasks]; exact withTask_ids _ _ _ rfl
    · exact ih w _

theorem closeStep_holds {stepFn : State → Event → State × List Effect} (hstep : StepKeepsIds stepFn) (f : Nat)
    (acc : Sim × List Act × Nat) (h : Holds acc.1) : Holds (closeStep stepFn f acc) := by
  obtain ⟨sim, acts, k⟩ := acc
  let w0 := sim.w
  let w1 : World := { w0 with s := (stepFn w0.s (NewSettle (closeTime f))).1 }
  let w2 := (runReady w1).1
  let w3 : World := { w2 with s := (stepFn w2.s (NewAgentAvailable (closeTime f) w1.s.generation)).1 }
  have h1 : ids w1 = ids w0 := hstep _ _ h.2
  have h2 : ids w2 = ids w1 := runReady_ids w1
  have hN1 : (ids w1).Nodup := by rw [h1]; exact h.2
  have hN2 : (ids w2).Nodup := by rw [h2]; exact hN1
  have h3 : ids w3 = ids w2 := hstep _ _ hN2
  have e1 := observe_found (f := f) (l := "settle") (sim := sim) (removals_nil (kept_of_ids (fun _ => h1) h.2).1)
  have e2 := observe_found (f := f) (l := "start of the ready tasks") (sim := observe f "settle" w0 w1 sim)
    (removals_nil (kept_of_ids (fun _ => h2) hN1).1)
  have e3 := observe_found (f := f) (l := "agent available")
    (sim := observe f "start of the ready tasks" w1 w2 (observe f "settle" w0 w1 sim))
    (removals_nil (kept_of_ids (fun _ => h3) hN2).1)
  refine ⟨e3.trans (e2.trans (e1.trans h.1)), ?_⟩
  show (ids w3).Nodup
  rw [h3]
  exact hN2

theorem simulate_holds {stepFn : State → Event → State × List Effect} (hstep : StepKeepsIds stepFn) :
    ∀ (run : List (List Choice)) (sim : Sim) (f : Nat), Holds sim →
      Holds (run.foldl (fun (x : Sim × Nat) cs => (runFact decided stepFn x.1 x.2 cs, x.2 + 1)) (sim, f)).1
  | [], _, _, h => h
  | cs :: run, _, f, h =>
    simulate_holds hstep run _ _ (closeStep_holds hstep f _ (actSteps_holds hstep f cs _ h))

theorem initial_nodup {plan : List Block} (attests : Bool) (hv : valid plan = true) :
    (ids (initial plan attests)).Nodup := by
  have : ids (initial plan attests) = plan.map (·.id) := by
    unfold ids initial
    rw [List.map_map]
    rfl
  rw [this]
  unfold valid at hv
  exact distinct_nodup (Bool.and_eq_true _ _ ▸ hv).1

/-- The decided intake keeps every task with implementation work over every run of the simulation's acts, for a core
step that adds, drops and reorders no task. -/
theorem kept_of_step {stepFn : State → Event → State × List Effect} (hstep : StepKeepsIds stepFn) :
    KeptTasks decided stepFn := by
  intro plan attests run hv
  exact (simulate_holds hstep run (Sim.start (initial plan attests)) 0 ⟨rfl, initial_nodup attests hv⟩).1

/-- info: 'Workflow.PlanIntake.kept_of_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms kept_of_step

end PlanIntake
end Workflow
