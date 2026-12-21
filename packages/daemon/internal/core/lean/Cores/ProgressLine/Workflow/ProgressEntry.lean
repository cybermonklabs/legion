import Cores.ProgressLine.Workflow.Progress
import Cores.ProgressLine.Workflow.ProofsSettle
import Cores.ProgressLine.Workflow.C5Queue
import Cores.ProgressLine.Workflow.C5Frames
import Cores.ProgressLine.Workflow.Proofs

namespace ProgressLine
open _root_.Workflow

/-!
# Progress entry: what each Stepping function that moves a task keeps of the invariant within a fact

INFRA-6532. The event parts of the progress proof (`EventKeeps`, `Progress.lean`) run a core event as a chain of the
`Stepping` functions of `Stepping.lean`, `Step.lean`, `Attest.lean` and `Review.lean`. This module states, for each of
them, what it keeps of `InvAt` (`Progress.lean`): `f_keeps : Keeps P st → … → Keeps Q (f st …)`, with `Grows st (f st …)`.

`Keeps P st` is `InvAt P st.s`, or an effect of the stepping has an id not above 0 (`Bad`). Each `emit` adds 1 to the
counter, which wraps as Go's `int64` does; where it wraps, the effect it mints has an id not above 0, which
`IdsPositive` refutes at the event's end (`Keeps.invAt`). So the event parts chain `Keeps` through the functions of an
event and call `Keeps.invAt` once, with the event's `IdsPositive`.

The exemption list `P` is the tool for a move: a function that moves a task leaves it running at a new place, which
breaks its ledger (`Carried`) until its start is owed, held or taken. Each move lemma concludes `Keeps Q` for every `Q`
that keeps the exemptions of the other tasks (`∀ x ∈ P, x.1 ≠ t.id → x ∈ Q`).
-/

namespace Workflow.ProgressEntry

open Workflow Progress

set_option linter.unusedSimpArgs false

/-! ## The counter -/

/-- An effect of the stepping has an id not above 0: the counter wrapped, which `IdsPositive` refutes. -/
def Bad (st : Stepping) : Prop := ∃ f ∈ st.effects, f.id ≤ 0

/-- `b` only adds effects to `a`'s, keeping their ids, and its counter is `a`'s or the id of an effect it added. -/
def Grows (a b : Stepping) : Prop :=
  ∃ l, b.effects.map (·.id) = a.effects.map (·.id) ++ l ∧ (b.s.lastEffect = a.s.lastEffect ∨ b.s.lastEffect ∈ l)

theorem Grows.refl (a : Stepping) : Grows a a := by sorry

theorem Grows.trans {a b c : Stepping} (h1 : Grows a b) (h2 : Grows b c) : Grows a c := by sorry

theorem grows_of_eq {a b : Stepping} (he : b.effects = a.effects) (hl : b.s.lastEffect = a.s.lastEffect) :
    Grows a b := by sorry

theorem grows_emit (a : Stepping) (e : Effect) : Grows a (emit a e).2 := by sorry

theorem Bad.grows {a b : Stepping} (h : Bad a) (g : Grows a b) : Bad b := by sorry

theorem int64_le_zero {x : Int64} (h : ¬ 0 ≤ x) : x ≤ 0 := by sorry

theorem Grows.counter {a b : Stepping} (g : Grows a b) (h : 0 ≤ a.s.lastEffect) : 0 ≤ b.s.lastEffect ∨ Bad b := by sorry

/-! ## The invariant over a stepping -/

/-- `Contract` but its counter. -/
def Contract0 (s : State) : Prop := Contract { s with lastEffect := 0 }

/-- `InvAt` but its counter. -/
structure Core (P : List (String × Int64)) (s : State) : Prop where
  contract : Contract0 s
  noHolds : NoHolds s
  ledger : Ledger P s
  occupants : Occupants s

theorem contract_iff {s : State} : Contract s ↔ Contract0 s ∧ 0 ≤ s.lastEffect := by sorry

theorem invAt_iff {P : List (String × Int64)} {s : State} : InvAt P s ↔ Core P s ∧ 0 ≤ s.lastEffect := by sorry

/-- The invariant within a fact over a stepping: `InvAt P st.s`, or the counter wrapped (`Bad`). -/
def Keeps (P : List (String × Int64)) (st : Stepping) : Prop := Bad st ∨ InvAt P st.s

theorem Keeps.start {P : List (String × Int64)} {st : Stepping} (h : InvAt P st.s) : Keeps P st := by sorry

/-- The event's end: its effects' ids are above 0 (`IdsPositive`), so the counter did not wrap. -/
theorem Keeps.invAt {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (hp : ∀ f ∈ st.effects, 0 < f.id) :
    InvAt P st.s := by sorry

/-- What every task carries, whether its start is exempt or not (`Ledger`'s first part). -/
def Always (t : Task) : Prop := t.state = TaskPassed → Int64.ofNat t.line.length < t.«at» + 1 ∧ 0 < t.line.length

theorem ledger_iff {P : List (String × Int64)} {s : State} :
    Ledger P s ↔ (∀ t ∈ s.tasks, Always t) ∧ ∀ t ∈ s.tasks, (t.id, t.«at») ∉ P → Carried s t := by sorry

theorem Ledger.always {P : List (String × Int64)} {s : State} (h : Ledger P s) : ∀ t ∈ s.tasks, Always t := by sorry

theorem Ledger.carried {P : List (String × Int64)} {s : State} (h : Ledger P s) :
    ∀ t ∈ s.tasks, (t.id, t.«at») ∉ P → Carried s t := by sorry

theorem ledger_mk {P : List (String × Int64)} {s : State} (ha : ∀ t ∈ s.tasks, Always t)
    (hc : ∀ t ∈ s.tasks, (t.id, t.«at») ∉ P → Carried s t) : Ledger P s := by sorry

theorem ledger_mono {P Q : List (String × Int64)} {s : State} (h : Ledger P s) (hPQ : ∀ x ∈ P, x ∈ Q) :
    Ledger Q s := by sorry

theorem Keeps.mono {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) (hPQ : ∀ x ∈ P, x ∈ Q) :
    Keeps Q st := by sorry

/-- The way every lemma here goes: `b` grows from `a`, and from `a`'s invariant, `b`'s but its counter, or `b` wrapped. -/
theorem Keeps.step {P Q : List (String × Int64)} {a b : Stepping} (h : Keeps P a) (g : Grows a b)
    (hc : InvAt P a.s → Bad b ∨ Core Q b.s) : Keeps Q b := by sorry

/-! ## What the invariant reads -/

/-- What the invariant reads of a task: its id, line and needs (the contract), its place, state and wait (the ledger),
whether its owner's retro holds it (`claimOf`), whether its children hold its agent (`NoHolds`), and where its own
pull request merged (`onMainByOwnPullRequest`, read by `Carried` of a passed task). -/
structure View where
  id : String
  line : List LineStep
  needs : List String
  «at» : Int64
  state : TaskState
  wait : String
  ownersRetro : Bool
  held : Bool
  pullState : String
  pullBase : Bool
  deriving DecidableEq

def view (t : Task) : View :=
  ⟨t.id, t.line, t.needs, t.«at», t.state, t.wait, t.ownersRetro, t.agentHeldByChildren, t.pullState,
    t.pullMergedIntoIssueBase⟩

theorem view_eq {t u : Task} (h : view t = view u) :
    t.id = u.id ∧ t.line = u.line ∧ t.needs = u.needs ∧ t.«at» = u.«at» ∧ t.state = u.state ∧ t.wait = u.wait ∧
      t.ownersRetro = u.ownersRetro ∧ t.agentHeldByChildren = u.agentHeldByChildren ∧ t.pullState = u.pullState ∧
      t.pullMergedIntoIssueBase = u.pullMergedIntoIssueBase := by sorry

theorem ids_of_view {a b : List Task} (h : b.map view = a.map view) : b.map (·.id) = a.map (·.id) := by sorry

theorem length_of_view {a b : List Task} (h : b.map view = a.map view) : b.length = a.length := by sorry

theorem view_getD {a b : List Task} (h : b.map view = a.map view) (i : Nat) :
    view (b.getD i default) = view (a.getD i default) := by sorry

theorem mem_of_view {a b : List Task} (h : b.map view = a.map view) {t : Task} (ht : t ∈ b) :
    ∃ u ∈ a, view u = view t := by sorry

/-- `b` agrees with `a` on every field the invariant reads, but the counter. -/
structure Same (a b : State) : Prop where
  tasks : b.tasks.map view = a.tasks.map view
  owed : b.owed = a.owed
  openRuns : b.openRuns = a.openRuns
  generation : b.generation = a.generation
  prState : b.pullRequest.state = a.pullRequest.state
  prBase : b.pullRequest.mergedIntoIssueBase = a.pullRequest.mergedIntoIssueBase
  closeHeld : b.closeHeld = a.closeHeld
  attests : b.attests = a.attests
  waiters : b.agentWaiters = a.agentWaiters
  architect : b.ownArchitect = a.ownArchitect
  running : b.runningAgents = a.runningAgents
  known : b.runningAgentsKnown = a.runningAgentsKnown
  lingers : b.lingers = a.lingers
  beneath : b.beneath = a.beneath
  resting : b.resting = a.resting
  children : b.openChildren = a.openChildren
  runs : b.runs = a.runs
  entries : b.entries = a.entries

theorem Same.refl (a : State) : Same a a := by sorry

theorem Same.trans {a b c : State} (h1 : Same a b) (h2 : Same b c) : Same a c := by sorry

/-- A held start's validity reads, of the state, its generation, the owner's architect and the view of the task of the
wait's id. -/
theorem invalidAgentWait_view {a b : State} (hg : b.generation = a.generation) (ho : b.ownArchitect = a.ownArchitect)
    (ht : b.tasks.map view = a.tasks.map view) (w : AgentWaiter) : invalidAgentWait b w = invalidAgentWait a w := by sorry

theorem getD_of_lt {α : Type} [Inhabited α] {l : List α} {i : Nat} (h : i < l.length) : l.getD i default = l[i] := by sorry

theorem getD_mem {α : Type} [Inhabited α] {l : List α} {i : Nat} (h : i < l.length) : l.getD i default ∈ l := by sorry

/-- A held start of `t`, as a member of the waits (`HeldStart` reads it by its index). -/
def HeldW (s : State) (t : Task) (w : AgentWaiter) : Prop :=
  w.task = t.id ∧ w.place = t.«at» ∧ w.generation = s.generation ∧ w.episode ≠ 0 ∧ invalidAgentWait s w = "" ∧
    w.childrenHeld = false

theorem heldStart_iff {s : State} {t : Task} : (∃ i, HeldStart s t i) ↔ ∃ w ∈ s.agentWaiters, HeldW s t w := by sorry

/-- `Carried` in `b` of a task of `t`'s view, from `t`'s in `a`: the clauses that read only the task, the plan's
attesting, the pull request and the close's hold carry over; the idle history and the held start are given. -/
theorem carried_of {a b : State} {t u : Task} (h : Carried a t) (hv : view u = view t)
    (hat : b.attests = a.attests) (hps : b.pullRequest.state = a.pullRequest.state)
    (hpb : b.pullRequest.mergedIntoIssueBase = a.pullRequest.mergedIntoIssueBase) (hch : b.closeHeld = a.closeHeld)
    (hic : Idle t → IdleCarried a t → IdleCarried b u)
    (hhs : t.state = TaskRunning → t.wait = WaitAgent → (∃ i, HeldStart a t i) → ∃ i, HeldStart b u i) :
    Carried b u := by sorry

theorem phaseAt_view {t u : Task} (hv : view u = view t) : phaseAt u = phaseAt t := by sorry

/-- The idle history in `b` of a task of `t`'s view: an owed start as given, the open run as given, and the
acceptance and the merge into another issue's branch where the pull request is `a`'s. -/
theorem idleCarried_of {a b : State} {t u : Task} (h : IdleCarried a t) (hv : view u = view t)
    (hps : b.pullRequest.state = a.pullRequest.state)
    (hpb : b.pullRequest.mergedIntoIssueBase = a.pullRequest.mergedIntoIssueBase)
    (hso : StartOwed a t → IdleCarried b u) (hor : OpenRunAt a t → IdleCarried b u) : IdleCarried b u := by sorry

theorem startOwed_of {a b : State} {t u : Task} (h : StartOwed a t) (hv : view u = view t)
    (ho : ∀ o ∈ a.owed, o.task = t.id → o.place = t.«at» → o ∈ b.owed) : StartOwed b u := by sorry

theorem openRunAt_of {a b : State} {t u : Task} (h : OpenRunAt a t) (hv : view u = view t)
    (hr : b.openRuns = a.openRuns) (hg : b.generation = a.generation) : OpenRunAt b u := by sorry

/-- A held start of `t` in `a` is one of `u` in `b`, where the wait stays and the state agrees on what its validity
reads. -/
theorem heldW_of {a b : State} {t u : Task} {w : AgentWaiter} (h : HeldW a t w) (hv : view u = view t)
    (hg : b.generation = a.generation) (ho : b.ownArchitect = a.ownArchitect)
    (ht : b.tasks.map view = a.tasks.map view) : HeldW b u w := by sorry

/-- `b` agrees with `a` on every field the ledger reads. -/
structure SameL (a b : State) : Prop where
  tasks : b.tasks.map view = a.tasks.map view
  owed : b.owed = a.owed
  openRuns : b.openRuns = a.openRuns
  generation : b.generation = a.generation
  prState : b.pullRequest.state = a.pullRequest.state
  prBase : b.pullRequest.mergedIntoIssueBase = a.pullRequest.mergedIntoIssueBase
  closeHeld : b.closeHeld = a.closeHeld
  attests : b.attests = a.attests
  waiters : b.agentWaiters = a.agentWaiters
  architect : b.ownArchitect = a.ownArchitect

theorem Same.l {a b : State} (h : Same a b) : SameL a b := by sorry

/-- A task carries in `b` what a task of the same view carries in `a`, where `b` agrees with `a`. -/
theorem carried_same {a b : State} (hS : SameL a b) {t u : Task} (hv : view u = view t) (h : Carried a t) :
    Carried b u := by sorry

theorem always_view {t u : Task} (hv : view u = view t) (h : Always t) : Always u := by sorry

/-- Every task of `b` stands as one of `a`'s of the same view, so carries what that task always carries. -/
theorem always_tasks {a b : State} (ht : b.tasks.map view = a.tasks.map view) (h : ∀ t ∈ a.tasks, Always t) :
    ∀ t ∈ b.tasks, Always t := by sorry

theorem ledger_same {P : List (String × Int64)} {a b : State} (hS : SameL a b) (h : Ledger P a) : Ledger P b := by sorry

/-- What the contract reads of a task: its id, line and needs. -/
def key3 (t : Task) : String × List LineStep × List String := (t.id, t.line, t.needs)

theorem key_of_view {a b : List Task} (h : b.map view = a.map view) : b.map key3 = a.map key3 := by sorry

theorem mem_of_key {a b : List Task} (h : b.map key3 = a.map key3) {t : Task} (ht : t ∈ b) :
    ∃ u ∈ a, u.id = t.id ∧ u.line = t.line ∧ u.needs = t.needs := by sorry

theorem ids_of_key {a b : List Task} (h : b.map key3 = a.map key3) : b.map (·.id) = a.map (·.id) := by sorry

/-- The parts of the contract that read only the tasks' ids, lines and needs. -/
def TasksContract (s : State) : Prop :=
  Rows.Contract s ∧ NeedsAcyclic s ∧ OneMerge s ∧ ∀ t ∈ s.tasks, ∀ n ∈ t.needs, ∃ u ∈ s.tasks, u.id = n

theorem tasksContract_key {a b : State} (ht : b.tasks.map key3 = a.tasks.map key3) (h : TasksContract a) :
    TasksContract b := by sorry

theorem noHolds_tasks {a b : State} (ht : b.tasks.map view = a.tasks.map view) (hw : b.agentWaiters = a.agentWaiters)
    (hl : b.lingers = a.lingers) (hb : b.beneath = a.beneath) (hr : b.resting = a.resting)
    (hc : b.openChildren = a.openChildren) (h : NoHolds a) : NoHolds b := by sorry

theorem occupants_tasks {a b : State} (ht : b.tasks.map view = a.tasks.map view)
    (hr : b.runningAgents = a.runningAgents) (h : Occupants a) : Occupants b := by sorry

/-- The parts of `Contract0`. -/
theorem Contract0.parts {s : State} (h : Contract0 s) :
    TasksContract s ∧ s.runningAgentsKnown = true ∧ (∀ w ∈ s.agentWaiters, w.episode ≠ 0) ∧ OwesApart s ∧
      EntriesBelow s ∧ RunsApart s := by sorry

theorem contract0_mk {s : State} (h1 : TasksContract s) (h2 : s.runningAgentsKnown = true)
    (h6 : ∀ w ∈ s.agentWaiters, w.episode ≠ 0) (h7 : OwesApart s) (h8 : EntriesBelow s) (h9 : RunsApart s) :
    Contract0 s := by sorry

theorem Contract0.nodup {s : State} (h : Contract0 s) : (s.tasks.map (·.id)).Nodup := by sorry

theorem Contract0.episodes {s : State} (h : Contract0 s) : ∀ w ∈ s.agentWaiters, w.episode ≠ 0 := by sorry

theorem Contract0.apart {s : State} (h : Contract0 s) : OwesApart s := by sorry

theorem Contract0.below {s : State} (h : Contract0 s) : EntriesBelow s := by sorry

theorem Contract0.runsApart {s : State} (h : Contract0 s) : RunsApart s := by sorry

/-- `Contract0` in `b` from `a`'s, where the tasks' ids, lines and needs and the running steps' flag stay: the
contract's other parts are given. -/
theorem contract0_key {a b : State} (h : Contract0 a) (ht : b.tasks.map key3 = a.tasks.map key3)
    (hk : b.runningAgentsKnown = a.runningAgentsKnown) (h6 : ∀ w ∈ b.agentWaiters, w.episode ≠ 0)
    (h7 : OwesApart b) (h8 : EntriesBelow b) (h9 : RunsApart b) : Contract0 b := by sorry

theorem contract0_tasks {a b : State} (h : Contract0 a) (ht : b.tasks.map view = a.tasks.map view)
    (hk : b.runningAgentsKnown = a.runningAgentsKnown) (h6 : ∀ w ∈ b.agentWaiters, w.episode ≠ 0)
    (h7 : OwesApart b) (h8 : EntriesBelow b) (h9 : RunsApart b) : Contract0 b := by sorry

/-- `Contract0` reads the tasks' views, the running steps' flag, the waits, the owed starts, the open runs, the
generation, the runs and the entries. -/
theorem contract0_of {a b : State} (h : Contract0 a) (ht : b.tasks.map view = a.tasks.map view)
    (hk : b.runningAgentsKnown = a.runningAgentsKnown) (hw : b.agentWaiters = a.agentWaiters) (ho : b.owed = a.owed)
    (hr : b.openRuns = a.openRuns) (hg : b.generation = a.generation) (hu : b.runs = a.runs)
    (he : b.entries = a.entries) : Contract0 b := by sorry

theorem core_same {P : List (String × Int64)} {a b : State} (hS : Same a b) (h : Core P a) : Core P b := by sorry

/-- A part that keeps every field the invariant reads and only adds effects keeps the invariant. -/
theorem Keeps.frame {P : List (String × Int64)} {a b : Stepping} (h : Keeps P a) (hS : Same a.s b.s) (g : Grows a b) :
    Keeps P b := by sorry

/-! ## Frames: the parts that keep every field the invariant reads -/

/-- `b` keeps every field of `a` the invariant reads, and only adds effects. -/
def Fr (a b : Stepping) : Prop := Same a.s b.s ∧ Grows a b

theorem Fr.refl (a : Stepping) : Fr a a := by sorry

theorem Fr.trans {a b c : Stepping} (h1 : Fr a b) (h2 : Fr b c) : Fr a c := by sorry

theorem Keeps.fr {P : List (String × Int64)} {a b : Stepping} (h : Keeps P a) (f : Fr a b) : Keeps P b := by sorry

/-- Every field of `Same` holds by `rfl`. -/
macro "same_rfl" : tactic =>
  `(tactic| exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩)

theorem fr_emit (a : Stepping) (e : Effect) : Fr a (emit a e).2 := by sorry

theorem emit_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (e : Effect) :
    Keeps P (emit st e).2 := by sorry

theorem fr_tellEnded (a : Stepping) (n : Notice) : Fr a (tellEnded a n) := by sorry

theorem tellEnded_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (n : Notice) :
    Keeps P (tellEnded st n) := by sorry

theorem fr_tellPullRequestAtAnotherHead (a : Stepping) (t : Task) (commit : String) (pr : PullRequest) :
    Fr a (tellPullRequestAtAnotherHead a t commit pr) := by sorry

theorem tellPullRequestAtAnotherHead_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (t : Task)
    (commit : String) (pr : PullRequest) : Keeps P (tellPullRequestAtAnotherHead st t commit pr) := by sorry

/-- A write of the rows keeps the invariant: no part of it reads a row. -/
theorem fr_rows (a : Stepping) (rows : List Row) : Fr a { a with s.rows := rows } := by sorry

theorem rows_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (rows : List Row) :
    Keeps P { st with s.rows := rows } := by sorry

theorem fr_linked (a : Stepping) (linked : List PullRequest) : Fr a { a with s.linked := linked } := by sorry

theorem fr_clearRejoinedRound (st : Stepping) (t : Task) (place : Int64) (step : LineStep) :
    Fr st (clearRejoinedRound st t place step) := by sorry

theorem fr_movedAt (a : Stepping) (m : Core.Time) : Fr a { a with s.movedAt := m } := by sorry

theorem fr_evidence (a : Stepping) (ev : List Attestation) : Fr a { a with s.evidence := ev } := by sorry

theorem fr_told (a : Stepping) (told : List Told) : Fr a { a with s.told := told } := by sorry

theorem fr_spend (a : Stepping) (r : Report) : Fr a (spend a r) := by sorry

theorem fr_mergerOwed (a : Stepping) (b : Bool) : Fr a { a with s.mergerOwed := b } := by sorry

/-- A write of task `i` that keeps its view keeps the tasks' views. -/
theorem map_view_set {l : List Task} {i : Nat} {x : Task} (h : view x = view (l.getD i default)) :
    (l.set i x).map view = l.map view := by sorry

theorem fr_task (a : Stepping) (i : Nat) (x : Task) (h : view x = view (a.s.tasks.getD i default)) :
    Fr a { a with s.tasks := putTask a.s.tasks i x } := by sorry

/-! ## The owed starts -/

/-- What the contract asks of one owed start: its entry not above its role's highest (`EntriesBelow`), and the open
runs of its task, role and entry at its place, in the generation (`OwesApart`). -/
def OweFits (s : State) (o : Owed) : Prop :=
  o.entry ≤ max (highestEntry s.runs o.role) (roleEntry s.entries o.role) ∧
    ∀ r ∈ s.openRuns, r.task = o.task → r.role = o.role → r.entry = o.entry → 0 < r.entry →
      r.place = o.place ∧ r.generation = s.generation

/-- A change of the owed starts alone: each start owed after is owed before or fits the contract, and each idle task
outside `P` that the start owed before carried keeps an owed start or has its run open. -/
theorem core_owed {P : List (String × Int64)} {a b : State} (h : Core P a) (hS : Same a { b with owed := a.owed })
    (hfit : ∀ o ∈ b.owed, o ∈ a.owed ∨ OweFits a o)
    (hstart : ∀ t ∈ a.tasks, Idle t → (t.id, t.«at») ∉ P → StartOwed a t → StartOwed b t ∨ OpenRunAt a t) :
    Core P b := by sorry

theorem lastAfter_mem (mk : Owed → Effect) :
    ∀ (L : Core.EffectID) (os : List Owed), lastAfter L os = L ∨ lastAfter L os ∈ (emitted mk L os).map (·.id)
  := by sorry

theorem grows_filterOwed (st : Stepping) (mk : Owed → Effect) (m : Owed → Bool) :
    Grows st { s := { st.s with owed := st.s.owed.filter (fun o => !m o),
                                lastEffect := lastAfter st.s.lastEffect (st.s.owed.filter m) },
               effects := st.effects ++ emitted mk st.s.lastEffect (st.s.owed.filter m), «at» := st.«at» } := by sorry

/-- The owed starts' filter `closeOwed` and `mootOwed` make. -/
theorem keeps_filterOwed {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (mk : Owed → Effect)
    (m : Owed → Bool)
    (hm : ∀ o ∈ st.s.owed, m o = true → ∀ t ∈ st.s.tasks, t.id = o.task → t.«at» = o.place → Idle t →
      (t.id, t.«at») ∈ P ∨ OpenRunAt st.s t) :
    Keeps P { s := { st.s with owed := st.s.owed.filter (fun o => !m o),
                                lastEffect := lastAfter st.s.lastEffect (st.s.owed.filter m) },
               effects := st.effects ++ emitted mk st.s.lastEffect (st.s.owed.filter m), «at» := st.«at» } := by sorry

/-- `closeOwed` keeps the invariant where each idle task outside `P` whose start it closes has its run open at its
place in the generation. -/
theorem closeOwed_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (m : Owed → Bool)
    (outcome : Core.Outcome)
    (hm : ∀ o ∈ st.s.owed, m o = true → ∀ t ∈ st.s.tasks, t.id = o.task → t.«at» = o.place → Idle t →
      (t.id, t.«at») ∈ P ∨ OpenRunAt st.s t) :
    Keeps P (closeOwed st m outcome) := by sorry

/-- `mootOwed` keeps the invariant on the same condition. -/
theorem mootOwed_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (m : Owed → Bool)
    (by_ : Core.Withdrawal)
    (hm : ∀ o ∈ st.s.owed, m o = true → ∀ t ∈ st.s.tasks, t.id = o.task → t.«at» = o.place → Idle t →
      (t.id, t.«at») ∈ P ∨ OpenRunAt st.s t) :
    Keeps P (mootOwed st m by_) := by sorry

theorem openRuns_cond {s : State} {m : Owed → Bool}
    (hm : ∀ o ∈ s.owed, m o = true → ∃ r ∈ s.openRuns, r.task = o.task ∧ r.place = o.place ∧ r.generation = s.generation)
    {P : List (String × Int64)} :
    ∀ o ∈ s.owed, m o = true → ∀ t ∈ s.tasks, t.id = o.task → t.«at» = o.place → Idle t →
      (t.id, t.«at») ∈ P ∨ OpenRunAt s t := by sorry

/-- `closeOwed` where each start it closes has its run open (a delivery's, `EventOK`). -/
theorem closeOwed_keeps_runs {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (m : Owed → Bool)
    (outcome : Core.Outcome)
    (hm : ∀ o ∈ st.s.owed, m o = true → ∃ r ∈ st.s.openRuns, r.task = o.task ∧ r.place = o.place ∧
      r.generation = st.s.generation) :
    Keeps P (closeOwed st m outcome) := by sorry

theorem mootOwed_keeps_runs {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (m : Owed → Bool)
    (by_ : Core.Withdrawal)
    (hm : ∀ o ∈ st.s.owed, m o = true → ∃ r ∈ st.s.openRuns, r.task = o.task ∧ r.place = o.place ∧
      r.generation = st.s.generation) :
    Keeps P (mootOwed st m by_) := by sorry

theorem grows_closeOwed (st : Stepping) (m : Owed → Bool) (outcome : Core.Outcome) :
    Grows st (closeOwed st m outcome) := by sorry

theorem grows_mootOwed (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    Grows st (mootOwed st m by_) := by sorry

/-- The owed start `owe` adds for `o`, of the effect `id`. -/
def owedOf (id : Core.EffectID) (o : Owe) : Owed :=
  { effect := id, claim := o.claim, task := o.task, place := o.place, role := o.role, entry := o.entry }

/-- `owe` keeps the invariant where its start fits the contract: its entry not above its role's highest, and each
open run of its task, role and entry at its place in the generation. -/
theorem owe_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (kind : EffectKind) (o : Owe)
    (hb : o.entry ≤ max (highestEntry st.s.runs o.role) (roleEntry st.s.entries o.role))
    (ha : ∀ r ∈ st.s.openRuns, r.task = o.task → r.role = o.role → r.entry = o.entry → 0 < r.entry →
      r.place = o.place ∧ r.generation = st.s.generation) :
    Keeps P (owe st kind o) := by sorry

theorem grows_owe (st : Stepping) (kind : EffectKind) (o : Owe) : Grows st (owe st kind o) := by sorry

/-! ## The sorted lists' insert -/

theorem mem_put_cases {α : Type} [Inhabited α] {l : List α} {v y : α} {cmp : α → α → Ordering}
    (h : y ∈ put l v cmp) : y ∈ l ∨ y = v := by sorry

/-! ## The running steps -/

/-- A change of the running steps alone, to steps that meet `Occupants`. -/
theorem core_running {P : List (String × Int64)} {a b : State} (h : Core P a)
    (hS : Same a { b with runningAgents := a.runningAgents }) (ho : Occupants b) : Core P b := by sorry

theorem forgetRunningAgent_sub (q : Stepping) (task : String) :
    (forgetRunningAgent q task).s.runningAgents.Sublist q.s.runningAgents := by sorry

/-- Where the running steps are in task order, `forgetRunningAgent` leaves no occupant of the task. -/
theorem forgetRunningAgent_gone (q : Stepping) (task : String) (hk : q.s.runningAgentsKnown = true)
    (hs : q.s.runningAgents.Pairwise (fun a b => a.task < b.task)) :
    ∀ o ∈ (forgetRunningAgent q task).s.runningAgents, o.task ≠ task := by sorry

theorem forgetRunningAgent_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (task : String) :
    Keeps P (forgetRunningAgent st task) := by sorry

theorem grows_forgetRunningAgent (st : Stepping) (task : String) : Grows st (forgetRunningAgent st task) := by sorry

theorem forgetRunningAgent_s (st : Stepping) (task : String) :
    forgetRunningAgent st task = { st with s.runningAgents := (forgetRunningAgent st task).s.runningAgents } := by sorry

theorem string_lt_trans {a b c : String} (h1 : a < b) (h2 : b < c) : a < c := by sorry

/-- `rememberRunningAgent`'s insert keeps the running steps in task order. -/
theorem put_occupants_sorted {l : List AgentOccupant} (hl : l.Pairwise (fun a b => a.task < b.task))
    (v : AgentOccupant) : (put l v fun a b => compare a.task b.task).Pairwise (fun a b => a.task < b.task) := by sorry

/-- `rememberRunningAgent` records nothing, or puts an occupant of the task's id, not held by children. -/
theorem rememberRunningAgent_cases (st : Stepping) (t : Task) (step : LineStep) (claim : String) :
    rememberRunningAgent st t step claim = st ∨
      ∃ v : AgentOccupant, v.task = t.id ∧ v.childrenHeld = false ∧ rememberRunningAgent st t step claim =
        { st with s.runningAgents := put st.s.runningAgents v fun a b => compare a.task b.task } := by sorry

/-- `rememberRunningAgent` keeps the invariant where the task it records runs at its step waiting for nothing (or a
join). -/
theorem rememberRunningAgent_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (t : Task)
    (step : LineStep) (claim : String)
    (ht : ∃ u ∈ st.s.tasks, u.id = t.id ∧
      (Idle u ∧ (stepAt u u.«at»).2 = true ∨ u.state = TaskRunning ∧ u.wait = WaitJoin)) :
    Keeps P (rememberRunningAgent st t step claim) := by sorry

theorem grows_rememberRunningAgent (st : Stepping) (t : Task) (step : LineStep) (claim : String) :
    Grows st (rememberRunningAgent st t step claim) := by sorry

/-! ## The held starts -/

/-- A change of the held starts alone: each held start after is the core's and not held by children, and each task
outside `P` that waits for its agent keeps a held start. -/
theorem core_waiters {P : List (String × Int64)} {a b : State} (h : Core P a)
    (hS : Same a { b with agentWaiters := a.agentWaiters })
    (hw : ∀ w ∈ b.agentWaiters, w.episode ≠ 0 ∧ w.childrenHeld = false)
    (hheld : ∀ t ∈ a.tasks, t.state = TaskRunning → t.wait = WaitAgent → (t.id, t.«at») ∉ P →
      (∃ w ∈ a.agentWaiters, HeldW a t w) → ∃ w ∈ b.agentWaiters, HeldW a t w) : Core P b := by sorry

theorem heldW_task {s : State} {t : Task} {w : AgentWaiter} (h : HeldW s t w) : w.task = t.id := by sorry

/-- `removeAgentWait` keeps the invariant where each task of the removed wait's id that waits for its agent is in `P`. -/
theorem removeAgentWait_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (i : Nat)
    (hr : ∀ t ∈ st.s.tasks, t.id = (st.s.agentWaiters.getD i default).task → t.state = TaskRunning →
      t.wait = WaitAgent → (t.id, t.«at») ∈ P) :
    Keeps P (removeAgentWait st i) := by sorry

theorem grows_removeAgentWait (st : Stepping) (i : Nat) : Grows st (removeAgentWait st i) := by sorry

/-- `mootAgentWait` keeps the invariant on `removeAgentWait`'s condition. -/
theorem mootAgentWait_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (i : Nat)
    (by_ : Core.Withdrawal)
    (hr : ∀ t ∈ st.s.tasks, t.id = (st.s.agentWaiters.getD i default).task → t.state = TaskRunning →
      t.wait = WaitAgent → (t.id, t.«at») ∈ P) :
    Keeps P (mootAgentWait st i by_) := by sorry

theorem grows_mootAgentWait (st : Stepping) (i : Nat) (by_ : Core.Withdrawal) : Grows st (mootAgentWait st i by_) := by sorry

theorem startWithdrawals_last (issue : String) (g : Int64) (task : String) (by_ : Core.Withdrawal) :
    ∀ (L : Core.EffectID) (ws : List AgentWaiter),
      startWithdrawals issue g task by_ L ws = [] ∨
        L + Int64.ofNat (startWithdrawals issue g task by_ L ws).length ∈
          (startWithdrawals issue g task by_ L ws).map (·.id)
  := by sorry

theorem grows_mootAgentTask (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    Grows st (mootAgentTask st task by_) := by sorry

/-- `mootAgentTask` keeps the invariant where each task of its id that waits for its agent is in `P`. -/
theorem mootAgentTask_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (task : String)
    (by_ : Core.Withdrawal)
    (hr : ∀ t ∈ st.s.tasks, t.id = task → t.state = TaskRunning → t.wait = WaitAgent → (t.id, t.«at») ∈ P) :
    Keeps P (mootAgentTask st task by_) := by sorry

/-! ## The runs -/

theorem highestEntry_loop (role : String) :
    ∀ (l : List Run) (h0 : Int64),
      let r := (forIn (m := Id) l h0 fun run high =>
        if (run.role == role && decide (run.entry > high)) = true then pure (ForInStep.yield run.entry)
        else pure (ForInStep.yield high))
      h0 ≤ r ∧ (∀ x ∈ l, x.role = role → x.entry ≤ r) ∧ (r = h0 ∨ ∃ x ∈ l, x.role = role ∧ r = x.entry)
  := by sorry

theorem highestEntry_spec (l : List Run) (role : String) :
    0 ≤ highestEntry l role ∧ (∀ x ∈ l, x.role = role → x.entry ≤ highestEntry l role) ∧
      (highestEntry l role = 0 ∨ ∃ x ∈ l, x.role = role ∧ highestEntry l role = x.entry) := by sorry

/-- A list of runs that holds a run of each role and entry of `a`'s holds `a`'s highest entries. -/
theorem highestEntry_mono {a b : List Run} (h : ∀ x ∈ a, ∃ y ∈ b, y.role = x.role ∧ y.entry = x.entry)
    (role : String) : highestEntry a role ≤ highestEntry b role := by sorry

theorem runOrder_eq {x y : Run}
    (h : ((compare x.task y.task).then <| (compare x.place y.place).then <|
      (compare x.role y.role).then (compare x.entry y.entry)) = .eq) :
    x.task = y.task ∧ x.place = y.place ∧ x.role = y.role ∧ x.entry = y.entry := by sorry

theorem putRun_keeps_entries (runs : List Run) (run : Run) :
    ∀ x ∈ runs, ∃ y ∈ putRun runs run, y.role = x.role ∧ y.entry = x.entry := by sorry

theorem i64_max_mono {a b c : Int64} (h : a ≤ c) : max a b ≤ max c b := by sorry

/-- A change of the runs alone: each role's highest entry does not fall, and the open runs stand apart from the runs. -/
theorem core_runs {P : List (String × Int64)} {a b : State} (h : Core P a) (hS : Same a { b with runs := a.runs })
    (hmono : ∀ role, highestEntry a.runs role ≤ highestEntry b.runs role) (ha : RunsApart b) : Core P b := by sorry

/-- `putRun` keeps the invariant where each open run of the new run's task, role and entry above 0 stands at its place
in the generation (`RunsApart`). -/
theorem putRun_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (run : Run)
    (ha : ∀ r ∈ st.s.openRuns, r.task = run.task → r.role = run.role → r.entry = run.entry → 0 < r.entry →
      r.place = run.place ∧ r.generation = st.s.generation) :
    Keeps P { st with s.runs := putRun st.s.runs run } := by sorry

theorem grows_putRun (st : Stepping) (run : Run) : Grows st { st with s.runs := putRun st.s.runs run } := by sorry

/-! ## One task written -/

/-- A held start's validity reads, of the state, its generation, the owner's architect, the tasks' ids and the view of
the task of the wait's id. -/
theorem invalidAgentWait_at {a b : State} (hg : b.generation = a.generation) (ho : b.ownArchitect = a.ownArchitect)
    (hids : b.tasks.map (·.id) = a.tasks.map (·.id)) (w : AgentWaiter)
    (hv : view (b.tasks.getD (taskIndex a.tasks w.task).1 default) = view (a.tasks.getD (taskIndex a.tasks w.task).1 default)) :
    invalidAgentWait b w = invalidAgentWait a w := by sorry

theorem map_key_set {l : List Task} {i : Nat} {x : Task} (h : key3 x = key3 (l.getD i default)) :
    (l.set i x).map key3 = l.map key3 := by sorry

theorem map_id_set' {l : List Task} {i : Nat} {x : Task} (h : x.id = (l.getD i default).id) :
    (l.set i x).map (·.id) = l.map (·.id) := by sorry

/-- A task of `l` of another id than the one written at `i` stays in `l.set i x`, at its own index. -/
theorem mem_set_other {l : List Task} {i : Nat} {x t : Task} (ht : t ∈ l)
    (hne : t.id ≠ (l.getD i default).id) : t ∈ l.set i x := by sorry

/-- A write of the task at index `i` alone: its id, line and needs kept, no hold, an occupant of its id only where it
runs waiting for nothing or a join, and it carries what it must or its start is exempt in `Q`; every other task keeps
its exemption from `P` in `Q`. -/
theorem core_task {P Q : List (String × Int64)} {a b : State} (h : Core P a) {i : Nat} {u : Task}
    (hi : i < a.tasks.length) (ht : b.tasks = a.tasks.set i u) (hS : Same a { b with tasks := a.tasks })
    (hid : u.id = (a.tasks.getD i default).id) (hl : u.line = (a.tasks.getD i default).line)
    (hn : u.needs = (a.tasks.getD i default).needs)
    (hh : u.state ≠ TaskHeld ∧ u.state ≠ TaskHeldForChildren ∧ u.state ≠ TaskAwaitingChildren ∧
      u.agentHeldByChildren = false) (hal : Always u)
    (ho : ∀ o ∈ a.runningAgents, o.task = u.id →
      Idle u ∧ (stepAt u u.«at»).2 = true ∨ u.state = TaskRunning ∧ u.wait = WaitJoin)
    (hPQ : ∀ x ∈ P, x.1 ≠ u.id → x ∈ Q) (hc : (u.id, u.«at») ∈ Q ∨ Carried b u) : Core Q b := by sorry

/-- A write of the task at index `i` (`putTask`) keeps the invariant, the new start of the task exempt in `Q` or
carried: its id, line and needs kept, no hold, an occupant of its id only where it runs waiting for nothing or a join.
The hypotheses that read the invariant take it. -/
theorem putTask_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {i : Nat}
    (hi : i < st.s.tasks.length) (u : Task) (hid : u.id = (st.s.tasks.getD i default).id)
    (hl : u.line = (st.s.tasks.getD i default).line) (hn : u.needs = (st.s.tasks.getD i default).needs)
    (hh : InvAt P st.s → u.state ≠ TaskHeld ∧ u.state ≠ TaskHeldForChildren ∧ u.state ≠ TaskAwaitingChildren ∧
      u.agentHeldByChildren = false) (hal : Always u)
    (ho : InvAt P st.s → ∀ o ∈ st.s.runningAgents, o.task = u.id →
      Idle u ∧ (stepAt u u.«at»).2 = true ∨ u.state = TaskRunning ∧ u.wait = WaitJoin)
    (hPQ : ∀ x ∈ P, x.1 ≠ u.id → x ∈ Q)
    (hc : (u.id, u.«at») ∈ Q ∨ (InvAt P st.s → Carried { st.s with tasks := putTask st.s.tasks i u } u)) :
    Keeps Q { st with s.tasks := putTask st.s.tasks i u } := by sorry

theorem grows_putTask (st : Stepping) (i : Nat) (u : Task) :
    Grows st { st with s.tasks := putTask st.s.tasks i u } := by sorry

/-- The state with the task at index `i` written. -/
theorem putTask_mem {l : List Task} {i : Nat} (hi : i < l.length) (u : Task) : u ∈ putTask l i u := by sorry

theorem getD_putTask_self {l : List Task} {i : Nat} (hi : i < l.length) (u : Task) :
    (putTask l i u).getD i default = u := by sorry

/-- Where the state's tasks have distinct ids, the task written at `i` is the one `taskIndex` finds by its id. -/
theorem taskIndex_putTask {l : List Task} {i : Nat} (hN : (l.map (·.id)).Nodup) (hi : i < l.length) {u : Task}
    (hid : u.id = (l.getD i default).id) : taskIndex (putTask l i u) u.id = (i, true) := by sorry

/-! ## `rejoinAttester` -/

theorem grows_rejoinAttester (st : Stepping) (ti : Nat) : Grows st (rejoinAttester st ti) := by sorry

/-- `rejoinAttester` keeps the invariant: the rejoined task waits for its join at its first attesting step, its owed
starts withdrawn. -/
theorem rejoinAttester_keeps {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) (ti : Nat) :
    Keeps P (rejoinAttester st ti) := by sorry

/-! ## Int64 facts the entries need -/

/-- A role's next entry `M + 1` is above every entry not above `M`, unless it wrapped below 0. -/
theorem succ_not_le {M x : Int64} (hx : 0 < x) (h1 : x ≤ M) (h2 : x = M + 1) : False := by sorry

theorem i64_le_max_left (a b : Int64) : a ≤ max a b := by sorry

theorem i64_not_le {x : Int64} (h : ¬ 0 < x) : x ≤ 0 := by sorry

/-- A run of a role holds an entry not above the role's highest, where it is above 0. -/
theorem entry_le_highest {runs : List Run} {x : Run} (hx : x ∈ runs) (role : String) (hr : x.role = role) :
    x.entry ≤ highestEntry runs role := by sorry

/-- The entry a run of `runs ++` gives is not above the role's highest of its list, with the entries. -/
theorem fresh_le {runs : List Run} {entries : List RoleEntry} {x : Run} (hx : x ∈ runs) :
    x.entry ≤ max (highestEntry runs x.role) (roleEntry entries x.role) := by sorry

/-! ## The ledger's exemption, discharged -/

/-- Where the task `t` carries what it must, its exemption leaves the list: `Q` keeps the other tasks' exemptions. -/
theorem core_discharge {P Q : List (String × Int64)} {s : State} (h : Core P s) {t : Task} (ht : t ∈ s.tasks)
    (hc : Carried s t) (hPQ : ∀ x ∈ P, x.1 ≠ t.id → x ∈ Q) : Core Q s := by sorry

theorem Keeps.discharge {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {t : Task}
    (ht : t ∈ st.s.tasks) (hc : InvAt P st.s → Carried st.s t) (hPQ : ∀ x ∈ P, x.1 ≠ t.id → x ∈ Q) : Keeps Q st := by sorry

/-! ## No hold under `NoHolds` -/

/-- Under `NoHolds`, `holdsStart` holds nothing: it at most clears the task's told retro holds. -/
theorem holdsStart_free (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) (hb : st.s.beneath = [])
    (hr : st.s.resting = []) (hc : st.s.openChildren = []) :
    holdsStart st t mb c n =
      (false, if ((heldBefore t).2 && t.retroHeldTold != []) = true then
        { st with s.tasks := putTask st.s.tasks (taskIndex st.s.tasks t.id).1 { t with retroHeldTold := [] } }
        else st) := by sorry

theorem fr_holdsStart (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) (hb : st.s.beneath = [])
    (hr : st.s.resting = []) (hc : st.s.openChildren = [])
    (hv : view t = view (st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default)) :
    (holdsStart st t mb c n).1 = false ∧ Fr st (holdsStart st t mb c n).2 := by sorry

/-! ## What a task carries, by the state it stands in -/

/-- A running task at a step that waits for nothing carries its idle history. -/
theorem carried_idle {s : State} {t : Task} (hrun : t.state = TaskRunning) (hw : t.wait = "")
    (hstep : (stepAt t t.«at»).2 = true)
    (hcl : phaseAt t = Merging → s.pullRequest.state = PullRequestMerged →
      s.pullRequest.mergedIntoIssueBase = true ∨ s.closeHeld = true)
    (hic : IdleCarried s t) : Carried s t := by sorry

/-- A verifying or done task that waits for nothing carries what it must. -/
theorem carried_finished {s : State} {t : Task} (hst : t.state = TaskVerifying ∨ t.state = TaskDone)
    (hw : t.wait = "") : Carried s t := by sorry

theorem always_of_ne {t : Task} (h : t.state ≠ TaskPassed) : Always t := by sorry

/-! ## Entries -/

/-- The next entry of a role is above the entry of every open run of the role, where that is above 0. -/
theorem fresh_open {s : State} (hEB : EntriesBelow s) (role : String) :
    ∀ r ∈ s.openRuns, r.role = role → r.entry = max (highestEntry s.runs role) (roleEntry s.entries role) + 1 →
      0 < r.entry → False := by sorry

/-- A run put with its entry leaves that entry not above its role's highest. -/
theorem fresh_below (runs : List Run) (entries : List RoleEntry) (run : Run) (role : String) (hr : run.role = role) :
    run.entry ≤ max (highestEntry (putRun runs run) role) (roleEntry entries role) := by sorry

/-! ## The state an entry leaves before its branch -/

/-- An entry withdraws the task's held starts (`ws`, where it does), writes rows, and withdraws the task's starts owed
at its place and role: the task is idle and exempt. -/
theorem core_entered {P : List (String × Int64)} {a : State} (h : Core P a) {t : Task} (ht : t ∈ a.tasks)
    (hw : t.wait = "") (hP : (t.id, t.«at») ∈ P) (step : LineStep) (ws : List AgentWaiter)
    (hws : ws = a.agentWaiters ∨ ws = a.agentWaiters.filter (·.task != t.id)) (rows : List Row) :
    Core P { a with agentWaiters := ws, rows := rows,
                    owed := a.owed.filter (fun o => !(o.task == t.id && o.place == t.«at» && o.role == step.role)) } := by sorry

/-- A role's next entry (`enterReady`). -/
def nextEntryOf (a : State) (role : String) : Int64 := max (highestEntry a.runs role) (roleEntry a.entries role) + 1

/-- The run an entry keeps for its start. -/
def readyRun (a : State) (t : Task) (step : LineStep) (claim : String) (mb : Bool) : Run :=
  { (default : Run) with
    task := t.id, place := t.«at», role := step.role, claim := claim, entry := nextEntryOf a step.role,
    movedBack := mb, given := true }

/-- The start an entry owes, of the effect `eff`. -/
def readyOwed (a : State) (t : Task) (step : LineStep) (claim : String) (eff : Int64) : Owed :=
  { effect := eff, claim := claim, task := t.id, place := t.«at», role := step.role, entry := nextEntryOf a step.role }

/-- The owe of an entry: its run put with the role's next entry, the linked decisions as given, the start owed, the
counter as given; the task, idle at its step with its start owed, leaves the exemption. -/
theorem core_readyOwe {P Q : List (String × Int64)} {a : State} (h : Core P a) {i : Nat} (hi : i < a.tasks.length)
    {t : Task} (ht : a.tasks.getD i default = t) (hrun : t.state = TaskRunning) (hw : t.wait = "")
    (hstep : (stepAt t t.«at»).2 = true) {step : LineStep} (hstp : step = (stepAt t t.«at»).1)
    (hcl : step.phase = Merging → a.pullRequest.state = PullRequestMerged →
      a.pullRequest.mergedIntoIssueBase = true ∨ a.closeHeld = true)
    (hPQ : ∀ x ∈ P, x.1 ≠ t.id → x ∈ Q) (claim : String) (mb : Bool) (linked : List PullRequest)
    (eff L : Int64) :
    Core Q { a with runs := putRun a.runs (readyRun a t step claim mb), linked := linked,
                    owed := a.owed ++ [readyOwed a t step claim eff], lastEffect := L } := by sorry

/-- The starts of the task at its place and role an entry withdraws. -/
abbrev entryMatch (t : Task) (step : LineStep) : Owed → Bool :=
  fun o => o.task == t.id && o.place == t.«at» && o.role == step.role

/-- The stepping an entry leaves before its branch (`enterReady_owe`, `enterReady_take`, ...): the held starts as `ws`,
the rows as `rows`, the effects `pre` and the counter `L0` first, then the withdrawal of the task's owed starts. -/
def entered (st : Stepping) (t : Task) (step : LineStep) (ws : List AgentWaiter) (rows : List Row)
    (pre : List Effect) (L0 : Int64) : Stepping :=
  { s := { st.s with agentWaiters := ws, rows := rows, owed := st.s.owed.filter (fun o => !entryMatch t step o),
                     lastEffect := lastAfter L0 (st.s.owed.filter (entryMatch t step)) },
    effects := pre ++ emitted (mootOf st.s.issue Core.EntrySuperseded) L0 (st.s.owed.filter (entryMatch t step)),
    «at» := st.«at» }

theorem grows_entered (st : Stepping) (t : Task) (step : LineStep) (ws : List AgentWaiter) (rows : List Row)
    (pre : List Effect) (L0 : Int64) (hL0 : Grows st { st with s.lastEffect := L0, effects := pre }) :
    Grows st (entered st t step ws rows pre L0) := by sorry

theorem keeps_entered {P : List (String × Int64)} {st : Stepping} (h : Keeps P st) {t : Task}
    (ht : InvAt P st.s → t ∈ st.s.tasks) (hw : t.wait = "") (hP : (t.id, t.«at») ∈ P) (step : LineStep)
    (ws : List AgentWaiter) (hws : ws = st.s.agentWaiters ∨ ws = st.s.agentWaiters.filter (·.task != t.id))
    (rows : List Row) (pre : List Effect) (L0 : Int64)
    (hL0 : Grows st { st with s.lastEffect := L0, effects := pre }) :
    Keeps P (entered st t step ws rows pre L0) := by sorry

/-- The withdrawals of `mootAgentTask`: its effects and counter. -/
theorem grows_withdrawals (st : Stepping) (task : String) :
    Grows st { st with
      s.lastEffect := st.s.lastEffect + Int64.ofNat
        (startWithdrawals st.s.issue st.s.generation task Core.EntrySuperseded st.s.lastEffect st.s.agentWaiters).length,
      effects := st.effects ++
        startWithdrawals st.s.issue st.s.generation task Core.EntrySuperseded st.s.lastEffect st.s.agentWaiters } := by sorry

/-- The owe of an entry, after its withdrawals: its two effects, the counter the second's id. -/
theorem grows_owed (E : Stepping) (s : State) (kind : EffectKind) (o : Owe) (st' : Stepping)
    (he : st'.effects = E.effects ++ owedEffects s kind (E.s.lastEffect + 1) o)
    (hl : st'.s.lastEffect = E.s.lastEffect + 1 + 1) : Grows E st' := by sorry

/-- Where the entry's merge cannot be taken, a merged pull request is in the issue's base or the close holds: the
issue's pull request's case of `takesMergeAtMove` is false (its own-work-on-main case may be either). -/
theorem untaken {s : State} {t : Task} {step : LineStep}
    (hT : (step.phase == Merging && takesMergeAtMove s t) = false) :
    step.phase = Merging → s.pullRequest.state = PullRequestMerged →
      s.pullRequest.mergedIntoIssueBase = true ∨ s.closeHeld = true := by sorry

/-- An entry's owe after its withdrawals (`enterReady_owe`'s and `enterReady_agent_owe`'s stepping before the
running agent is remembered): Keeps, the task's exemption gone. -/
theorem keeps_oweStep {P Q : List (String × Int64)} {E : Stepping} (h : Keeps P E) {i : Nat}
    (hi : i < E.s.tasks.length) {t : Task} (ht : E.s.tasks.getD i default = t) (hrun : t.state = TaskRunning)
    (hw : t.wait = "") (hstep : (stepAt t t.«at»).2 = true) {step : LineStep} (hstp : step = (stepAt t t.«at»).1)
    (hcl : step.phase = Merging → E.s.pullRequest.state = PullRequestMerged →
      E.s.pullRequest.mergedIntoIssueBase = true ∨ E.s.closeHeld = true)
    (hPQ : ∀ x ∈ P, x.1 ≠ t.id → x ∈ Q) (claim : String) (mb : Bool) (linked : List PullRequest) (s0 : State)
    (o : Owe) :
    Keeps Q { s := { E.s with
                runs := putRun E.s.runs (readyRun E.s t step claim mb), linked := linked,
                owed := E.s.owed ++ [readyOwed E.s t step claim (E.s.lastEffect + 1)],
                lastEffect := E.s.lastEffect + 1 + 1 },
              effects := E.effects ++ owedEffects s0 EffectOweTask (E.s.lastEffect + 1) o,
              «at» := E.«at» } := by sorry

/-- An entry's take of the merge (`takeMerge_eq`): the task, at index `i`, verifying; its exemption gone. -/
theorem keeps_takeStep {P Q : List (String × Int64)} {E : Stepping} (h : Keeps P E) {i : Nat}
    (hi : i < E.s.tasks.length) {t : Task} (ht : E.s.tasks.getD i default = t) (hw : t.wait = "")
    (hocc : InvAt P E.s → ∀ o ∈ E.s.runningAgents, o.task ≠ t.id)
    (hPQ : ∀ x ∈ P, x.1 ≠ t.id → x ∈ Q) (b : Bool) :
    Keeps Q { E with s.mergerOwed := b,
                     s.tasks := putTask E.s.tasks (taskIndex E.s.tasks t.id).1 { t with state := TaskVerifying } } := by sorry

theorem grows_tellEnded (st : Stepping) (n : Notice) : Grows st (tellEnded st n) := by sorry

theorem grows_mergerTasks (E : Stepping) (b : Bool) (ts : List Task) :
    Grows E { E with s.mergerOwed := b, s.tasks := ts } := by sorry

/-- An owe written into a record update (`enterReady_owe`'s form): its two effects, the counter the second's id. -/
theorem grows_oweStep (E : Stepping) (runs : List Run) (linked : List PullRequest) (owed : List Owed) (s0 : State)
    (kind : EffectKind) (o : Owe) :
    Grows E { s := { E.s with runs := runs, linked := linked, owed := owed, lastEffect := E.s.lastEffect + 1 + 1 },
              effects := E.effects ++ owedEffects s0 kind (E.s.lastEffect + 1) o, «at» := E.«at» } := by sorry

/-- `enterReady` from an entry (`fromAgent` false, as `enter` calls it) only adds effects. -/
theorem grows_enterReady (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (n : Notice) : Grows st (enterReady st t step claim mb c reason n false default) := by sorry

/-- `enterReady` from an entry (`fromAgent` false, as `enter` calls it) keeps the invariant: the entered task, idle at
its step and exempt, is owed its start, or takes the merge into verifying, or stands at a merge into another issue's
branch; its exemption leaves the list. Where the merge is taken, no occupant names the task. -/
theorem enterReady_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {i : Nat}
    (hi : i < st.s.tasks.length) {t : Task} (ht : st.s.tasks.getD i default = t) (hrun : t.state = TaskRunning)
    (hw : t.wait = "") (hstep : (stepAt t t.«at»).2 = true) {step : LineStep} (hstp : step = (stepAt t t.«at»).1)
    (hP : (t.id, t.«at») ∈ P)
    (hocc : step.phase = Merging → InvAt P st.s → ∀ o ∈ st.s.runningAgents, o.task ≠ t.id)
    (hPQ : ∀ x ∈ P, x.1 ≠ t.id → x ∈ Q) (claim : String) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
    Keeps Q (enterReady st t step claim mb c reason n false default) := by sorry

/-! ## `enterReady` from a held start -/

/-- `enterReady` from a held start (`fromAgent`, as `agentAvailable` and `awaitAgent` call it) only adds effects. -/
theorem grows_enterReady_agent (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (n : Notice) (failed : FailedInput) :
    Grows st (enterReady st t step claim mb c reason n true failed) := by sorry

/-- `enterReady` from a held start (`fromAgent`: `agentAvailable`, `awaitAgent`) keeps the invariant, as
`enterReady_keeps`: the task, idle at its step and exempt, is owed its start, or takes the merge into verifying, or
stands at a merge into another issue's branch; its exemption leaves the list. Where the merge is taken, no occupant
names the task. -/
theorem enterReady_agent_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {i : Nat}
    (hi : i < st.s.tasks.length) {t : Task} (ht : st.s.tasks.getD i default = t) (hrun : t.state = TaskRunning)
    (hw : t.wait = "") (hstep : (stepAt t t.«at»).2 = true) {step : LineStep} (hstp : step = (stepAt t t.«at»).1)
    (hP : (t.id, t.«at») ∈ P)
    (hocc : step.phase = Merging → InvAt P st.s → ∀ o ∈ st.s.runningAgents, o.task ≠ t.id)
    (hPQ : ∀ x ∈ P, x.1 ≠ t.id → x ∈ Q) (claim : String) (mb : Bool) (c : Handoff) (reason : String) (n : Notice)
    (failed : FailedInput) :
    Keeps Q (enterReady st t step claim mb c reason n true failed) := by sorry

/-! ## `waitAgent` -/

/-- The withdrawals `waitAgent` makes first (`mootAgentTask`). -/
abbrev waitMs (st : Stepping) (t : Task) : List Effect :=
  startWithdrawals st.s.issue st.s.generation t.id Core.EntrySuperseded st.s.lastEffect st.s.agentWaiters

/-- The held start `waitAgent` puts (`waitAgent_agentWaiters`). -/
def newWait (st : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) : AgentWaiter :=
  { generation := st.s.generation, task := t.id, place := t.«at», role := step.role, claim := start.claim,
    agent := (agentOfStep step start.claim).planned, claimAgent := (agentOfStep step start.claim).claim,
    since := since, episode := st.s.lastEffect + Int64.ofNat (waitMs st t).length + 1, childrenHeld := false,
    start := { (default : Owe) with
      claim := start.claim, role := step.role, task := t.id, place := t.«at», phase := step.phase,
      movedBack := start.movedBack, report := start.report, reason := start.reason, failed := start.failed } }

/-- The queue's order of held starts (`waitAgent`'s `put`). -/
abbrev waitCmp : AgentWaiter → AgentWaiter → Ordering :=
  fun a b => (compare a.since b.since).then <| (compare a.task b.task).then (compare a.episode b.episode)

theorem waitCmp_ne {y w : AgentWaiter} (h : y.task ≠ w.task) : waitCmp y w ≠ .eq := by sorry

theorem grows_two (E st' : Stepping) (x y : Effect) (he : st'.effects = E.effects ++ [x, y])
    (hl : st'.s.lastEffect = y.id) : Grows E st' := by sorry

theorem grows_waitAgent (st : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    Grows st (waitAgent st t step start since) := by sorry

/-- `waitAgent` keeps the invariant: the task, running at its step and exempt, waits for its agent on the held start it
puts, whose episode is the `await_agent` effect's id (above 0 or the counter wrapped); its other held starts go; no
occupant names it. Its exemption leaves the list. -/
theorem waitAgent_keeps {P Q : List (String × Int64)} {st : Stepping} (h : Keeps P st) {i : Nat}
    (hi : i < st.s.tasks.length) {t : Task} (ht : st.s.tasks.getD i default = t) (hrun : t.state = TaskRunning)
    (hstep : (stepAt t t.«at»).2 = true) {step : LineStep} (hstp : step = (stepAt t t.«at»).1) {start : Owe}
    (hclaim : start.claim = claimOf st.s t t.«at») (hP : (t.id, t.«at») ∈ P)
    (hocc : InvAt P st.s → ∀ o ∈ st.s.runningAgents, o.task ≠ t.id)
    (hPQ : ∀ x ∈ P, x.1 ≠ t.id → x ∈ Q) (since : Core.Time) :
    Keeps Q (waitAgent st t step start since) := by sorry

/-! ## The axioms check -/


end Workflow.ProgressEntry

end ProgressLine
