import Cores.ProgressLine.Workflow.ProgressEntryMoves
import Cores.ProgressLine.Workflow.SettleKeeps
import Cores.ProgressLine.Workflow.ProofsReturn
import Cores.ProgressLine.Workflow.Rows.LastImpl

namespace ProgressLine
open _root_.Workflow

/-!
# A `SettleStart` and a `Settle` keep the invariant within a fact

INFRA-6532. `endOverRuns` (`Step.lean:841-860`) ends the open runs that are over and withdraws the owes of each run it
ends, by task, role and entry; `SettleRules.runsEnded_endOverRuns` gives its whole output. It keeps the invariant: an
open run of an idle task at its place in the generation is not over (the task stands there and the tree does not
linger, `NoHolds`), unless a `SettleStart` names that place, whose start the fact then owes (`pendAfter`); and an owe
it withdraws is the owe of a run of its task, role and entry, so of a run at the owe's place in the generation
(`OwesApart`), which that run's own end covers. So `EventSettleStart` keeps the invariant (`eventKeeps_settleStart`).

A `Settle` (`settle`, `Step.lean:960-963`) runs the settle of the attestations (`ProgressReport`), the run end, the
release of a retro held for children (`releaseHeldRetro`, which moves no task where none is held, `NoHolds`), the join
of the carried joins (`joinCarried`, which writes only a task's `joinUnqueued` and emits,
`SettleKeeps.joinedAgain_joinCarried`) and the last pass (`returnLacking`, a return or a rejoin of each task it reads);
`eventKeeps_settle_of` reduces it to what those moves keep.
-/

namespace Workflow.ProgressSettle

open Workflow Progress ProgressEntry SettleRules

set_option linter.unusedSimpArgs false

/-! ## Facts of the state the invariant reads -/

/-- With distinct ids, the task of a task's id is that task. -/
theorem taskWithId_self {s : State} (hN : (s.tasks.map (·.id)).Nodup) {t : Task} (ht : t ∈ s.tasks) :
    taskWithId s t.id = some t := by sorry

/-- A held start reads the waits, the generation, the owner's architect and the tasks' views. -/
theorem heldStart_of {a b : State} (hw : b.agentWaiters = a.agentWaiters) (hg : b.generation = a.generation)
    (ho : b.ownArchitect = a.ownArchitect) (ht : b.tasks.map view = a.tasks.map view) (t : Task) :
    (∃ i, HeldStart b t i) ↔ (∃ i, HeldStart a t i) := by sorry

/-- A task carries in `b` what it carried in `a`, where `b` agrees with `a` on what `Carried` reads but the owed starts
and the open runs, and the task, if idle, keeps what it carries between facts. -/
theorem carried_of {a b : State} {t : Task} (h : Carried a t)
    (hheld : (∃ i, HeldStart a t i) → ∃ i, HeldStart b t i)
    (hatt : b.attests = a.attests) (hpr : b.pullRequest.state = a.pullRequest.state)
    (hpb : b.pullRequest.mergedIntoIssueBase = a.pullRequest.mergedIntoIssueBase) (hch : b.closeHeld = a.closeHeld)
    (hidle : Idle t → IdleCarried a t → IdleCarried b t) : Carried b t := by sorry

/-- The invariant but its counter, where `b` agrees with `a` on every field the invariant reads but the owed starts and
the open runs, which shrink, and each idle task outside the exemptions `Q` keeps what it carries between facts. -/
theorem core_shrink {P Q : List (String × Int64)} {a b : State} (h : InvAt P a) (hPQ : ∀ x ∈ P, x ∈ Q)
    (ht : b.tasks = a.tasks) (hk : b.runningAgentsKnown = a.runningAgentsKnown) (hw : b.agentWaiters = a.agentWaiters)
    (hg : b.generation = a.generation) (hu : b.runs = a.runs) (he : b.entries = a.entries)
    (hra : b.runningAgents = a.runningAgents) (hl : b.lingers = a.lingers) (hb : b.beneath = a.beneath)
    (hres : b.resting = a.resting) (hc : b.openChildren = a.openChildren) (harch : b.ownArchitect = a.ownArchitect)
    (hatt : b.attests = a.attests) (hpr : b.pullRequest.state = a.pullRequest.state)
    (hpb : b.pullRequest.mergedIntoIssueBase = a.pullRequest.mergedIntoIssueBase) (hch : b.closeHeld = a.closeHeld)
    (ho : ∀ o ∈ b.owed, o ∈ a.owed) (hr : ∀ r ∈ b.openRuns, r ∈ a.openRuns)
    (hidle : ∀ t ∈ a.tasks, (t.«at» = t.«at» → (t.id, t.«at») ∉ Q) → Idle t → IdleCarried a t → IdleCarried b t) :
    Core Q b := by sorry

/-! ## The run end -/

/-- What the run end's fold keeps: each owe it keeps is an owe of the state, an owe that no run it ends withdraws stays,
and its counter is the state's or an id it minted. -/
def FoldOK (s : State) (before : List Effect) (starting : Option StartPlace)
    (acc : List Effect × List Owed × Core.EffectID) : Prop :=
  (∀ o ∈ acc.2.1, o ∈ s.owed) ∧
  (∀ o ∈ s.owed, (∀ r ∈ s.openRuns, RunOver s starting r → ¬ MoveEnded s before r → ¬ RestartsEntry starting r →
      OwedFor r o = false) → o ∈ acc.2.1) ∧
  (acc.2.2 = s.lastEffect ∨ acc.2.2 ∈ acc.1.map (·.id))

theorem foldOK_step {s : State} {before : List Effect} {starting : Option StartPlace}
    {acc : List Effect × List Owed × Core.EffectID} {r : OpenRun} (hr : r ∈ s.openRuns)
    (h : FoldOK s before starting acc) : FoldOK s before starting (stepRun s before starting acc r) := by sorry

theorem foldOK_foldl {s : State} {before : List Effect} {starting : Option StartPlace} :
    ∀ (l : List OpenRun) (acc : List Effect × List Owed × Core.EffectID), (∀ r ∈ l, r ∈ s.openRuns) →
      FoldOK s before starting acc → FoldOK s before starting (l.foldl (stepRun s before starting) acc)
  := by sorry

theorem foldOK_runEnds (s : State) (before : List Effect) (starting : Option StartPlace) :
    FoldOK s before starting (runEnds s before starting) := by sorry

/-- The run end's whole output (`SettleRules.runsEnded_endOverRuns`). -/
theorem endOverRuns_eq (A : Stepping) (starting : Option StartPlace) :
    endOverRuns A starting =
      { s := { A.s with
          openRuns := A.s.openRuns.filter (fun r => !decide (RunOver A.s starting r)),
          owed := (runEnds A.s A.effects starting).2.1,
          lastEffect := (runEnds A.s A.effects starting).2.2 },
        effects := A.effects ++ (runEnds A.s A.effects starting).1,
        «at» := A.«at» } := by sorry

theorem endOverRuns_grows (A : Stepping) (starting : Option StartPlace) : ProgressEntry.Grows A (endOverRuns A starting) := by sorry

/-- An open run of an idle task at its place in the generation is over only where the `SettleStart` names that place. -/
theorem not_runOver {P : List (String × Int64)} {s : State} {starting : Option StartPlace} (h : InvAt P s)
    {t : Task} (ht : t ∈ s.tasks) (hst : (stepAt t t.«at»).2 = true) (hi : Idle t) {r : OpenRun} (hrt : r.task = t.id)
    (hrp : r.place = t.«at») (hrg : r.generation = s.generation)
    (hs : ∀ p, starting = some p → (p.task, p.place) ≠ (t.id, t.«at»)) : ¬ RunOver s starting r := by sorry

/-- **The run end keeps the invariant**, the place a `SettleStart` names exempt. -/
theorem endOverRuns_keeps {P Q : List (String × Int64)} {A : Stepping} {starting : Option StartPlace}
    (h : ProgressEntry.Keeps P A) (hPQ : ∀ x ∈ P, x ∈ Q) (hs : ∀ p, starting = some p → (p.task, p.place) ∈ Q) :
    ProgressEntry.Keeps Q (endOverRuns A starting) := by sorry

/-! ## `SettleStart` -/

theorem step_settleStart {s : State} {e : Event} (hk : e.kind = EventSettleStart) :
    step s e = settleStart s e.«at» e.starting := by sorry

theorem pendAfter_settleStart {P : List (String × Int64)} {e : Event} (hk : e.kind = EventSettleStart) :
    pendAfter P e = P ++ [(e.starting.task, e.starting.place)] := by sorry

/-- **`SettleStart` keeps the invariant within a fact**: the start it precedes is owed to the fact. -/
theorem eventKeeps_settleStart : EventKeeps step EventSettleStart := by sorry

/-! ## The join of the carried joins -/

theorem view_joinedTask (t : Task) : view (SettleKeeps.joinedTask t) = view t := by sorry

theorem lastOf_mem : ∀ (last : Core.EffectID) (es : List Effect),
    SettleKeeps.lastOf last es = last ∨ SettleKeeps.lastOf last es ∈ (SettleKeeps.numbered last es).map (·.id)
  := by sorry

theorem joinCarried_grows (C : Stepping) : ProgressEntry.Grows C (joinCarried C) := by sorry

theorem joinCarried_same (C : Stepping) : ProgressEntry.Same C.s (joinCarried C).s := by sorry

/-- **The join of the carried joins keeps the invariant.** -/
theorem joinCarried_keeps {P : List (String × Int64)} {C : Stepping} (h : ProgressEntry.Keeps P C) : ProgressEntry.Keeps P (joinCarried C) := by sorry

/-! ## The release of a retro held for children -/

/-- Where no task is held for its children, the release moves nothing. -/
theorem releaseHeldRetro_unheld (st : Stepping) (h : ∀ t ∈ st.s.tasks, t.state ≠ TaskHeldForChildren) :
    releaseHeldRetro st = st := by sorry

/-- Under the invariant, the release moves nothing. -/
theorem releaseHeldRetro_inv {P : List (String × Int64)} {st : Stepping} (h : InvAt P st.s) :
    releaseHeldRetro st = st := by sorry

/-! ## The release's effects -/

/-- The release only adds effects, keeping their ids, given that an entry does. -/
theorem grows_releaseHeldRetro_of
    (hE : ∀ (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice),
      ProgressEntry.Grows st (enter st t mb c reason n)) (st : Stepping) : ProgressEntry.Grows st (releaseHeldRetro st) := by sorry

/-- The release keeps the invariant: under it, it moves nothing; on a wrapped counter it only adds effects. -/
theorem releaseHeldRetro_keeps_of
    (hE : ∀ (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice),
      ProgressEntry.Grows st (enter st t mb c reason n)) {P : List (String × Int64)} {st : Stepping} (h : ProgressEntry.Keeps P st) :
    ProgressEntry.Keeps P (releaseHeldRetro st) := by sorry

/-! ## The settle's last pass -/

/-- A predicate every pass of a loop keeps holds of what the loop hands back. -/
theorem forIn_holds {α β : Type} (P : β → Prop) {l : List α} {init : β} {f : α → β → Id (ForInStep β)}
    (h0 : P init) (hf : ∀ a ∈ l, ∀ b, P b → P (Id.run (f a b)).value) : P (Id.run (forIn l init f)) := by sorry

/-- A rejoin at an index past the tasks moves nothing. -/
theorem rejoinAttester_past (st : Stepping) (ti : Nat) (h : st.s.tasks.length ≤ ti) : rejoinAttester st ti = st := by sorry

/-- The place a return sends a task to is a step of its line. -/
theorem lastImplementation_step {P : List (String × Int64)} {st : Stepping} (h : InvAt P st.s) {k : Nat}
    (hk : k < st.s.tasks.length) (h0 : lastImplementation (st.s.tasks.getD k default) ≠ 0) :
    (stepAt (st.s.tasks.getD k default) (lastImplementation (st.s.tasks.getD k default))).2 = true := by sorry

/-- **The settle's last pass keeps the invariant**, given what a return (`returnMoved`, the copy's `returnInput`) and a
rejoin (`rejoinAttester`) keep. -/
theorem returnLacking_keeps_of
    (hRM : ∀ (Q : List (String × Int64)) (st : Stepping) (id : String) (why : FailedInput), ProgressEntry.Keeps Q st →
      (taskIndex st.s.tasks id).1 < st.s.tasks.length →
      lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) ≠ 0 →
      ProgressEntry.Keeps Q (returnMoved st id why))
    (hRJ : ∀ (Q : List (String × Int64)) (st : Stepping) (ti : Nat), ProgressEntry.Keeps Q st →
      ti < st.s.tasks.length → ProgressEntry.Keeps Q (rejoinAttester st ti))
    {P : List (String × Int64)} {st : Stepping} (h : ProgressEntry.Keeps P st) :
    ProgressEntry.Keeps P (returnLacking st) := by sorry

/-! ## `Settle` -/

theorem step_settle {s : State} {e : Event} (hk : e.kind = EventSettle) : step s e = settle s e.«at» := by sorry

/-- **`Settle` keeps the invariant within a fact**, given what the settle of the attestations, an entry's effects, a
return and a rejoin keep. -/
theorem eventKeeps_settle_of
    (hSA : ∀ (Q : List (String × Int64)) (st : Stepping), ProgressEntry.Keeps Q st →
      ProgressEntry.Keeps Q (settleAttestations st))
    (hE : ∀ (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice),
      ProgressEntry.Grows st (enter st t mb c reason n))
    (hRM : ∀ (Q : List (String × Int64)) (st : Stepping) (id : String) (why : FailedInput), ProgressEntry.Keeps Q st →
      (taskIndex st.s.tasks id).1 < st.s.tasks.length →
      lastImplementation (st.s.tasks.getD (taskIndex st.s.tasks id).1 default) ≠ 0 →
      ProgressEntry.Keeps Q (returnMoved st id why))
    (hRJ : ∀ (Q : List (String × Int64)) (st : Stepping) (ti : Nat), ProgressEntry.Keeps Q st →
      ti < st.s.tasks.length → ProgressEntry.Keeps Q (rejoinAttester st ti)) :
    EventKeeps step EventSettle := by sorry

end Workflow.ProgressSettle

end ProgressLine
