import Cores.Daemon.TreeWorkflow
import Cores.Daemon.TreeSpec
import Cores.Daemon.WorkflowOnce

/-!
# Effect ids, `deadline_met` and the outage row's frame over the routed step, per tree (Phase A)

The routed step's statements over the table split per issue tree, each beside the one it replaces:
`TreeEffectIds` (the table's) and `TreeWorkflowEffectIds` (the routed step's), effect-id
uniqueness; `TreeWorkflowDeadlineMet`, R9's `deadline_met`; and `TreeWorkflowOutageFrame`, the
outage row's frame. A tree's run and a project's run are `TreeSpec.lean`'s, here over the routed
step: a tree's run gives each event any outage row, and a project's run routes each event to the
tree of its issue (`WorkflowEvent.issueOf`) by `treeOf`, fixed over the run.
-/

namespace Daemon

open Core

abbrev TreeRouteFn := Limits → TreeWorkflowState → WorkflowEvent → TreeWorkflowState × List WorkflowEffect

/-! ## Runs -/

/-- `s` with its view's outage row `o`. -/
def TreeWorkflowState.withOutage (s : TreeWorkflowState) (o : OutageRow) : TreeWorkflowState :=
  { s with view := { s.view with outage := o } }

/-- One tree's routed state after each event of `evs` in turn, each applied beside its outage row.
Old: `wfRunOf`. -/
def twRunOf (R : TreeRouteFn) (l : Limits) :
    TreeWorkflowState → List (OutageRow × WorkflowEvent) → TreeWorkflowState
  | s, [] => s
  | s, (o, e) :: es => twRunOf R l (R l (s.withOutage o) e).1 es

/-- The tree's routed state before event `k` of `evs`, from `s0`. Old: `wfStateAt`. -/
def twStateAt (R : TreeRouteFn) (l : Limits) (s0 : TreeWorkflowState)
    (evs : List (OutageRow × WorkflowEvent)) (k : Nat) : TreeWorkflowState :=
  twRunOf R l s0 (evs.take k)

/-- The effects of event `i` of the tree's run. Old: `wfEffectsAt`. -/
def twEffectsAt (R : TreeRouteFn) (l : Limits) (s0 : TreeWorkflowState)
    (evs : List (OutageRow × WorkflowEvent)) (i : Nat) : List WorkflowEffect :=
  match evs[i]? with
  | some (o, e) => (R l ((twStateAt R l s0 evs i).withOutage o) e).2
  | none => []

/-- The project's routed state: every tree's table and the outage row, and the issues' states. -/
structure ProjectWorkflowState where
  tables : ProjectTables
  issues : List Workflow.State
deriving DecidableEq, Repr, Inhabited

/-- One event of the project under `R`, applied to the table of the tree of its issue, beside the
outage row. -/
def projectRouteOf (R : TreeRouteFn) (l : Limits) (treeOf : String → TreeKey) (p : ProjectWorkflowState)
    (e : WorkflowEvent) : ProjectWorkflowState × List WorkflowEffect :=
  let k := treeOf e.issueOf
  let r := R l { view := { tree := p.tables.get k, outage := p.tables.outage }, issues := p.issues } e
  ({ tables := { trees := setTree k r.1.view.tree p.tables.trees, outage := r.1.view.outage },
     issues := r.1.issues }, r.2)

def pwRunOf (R : TreeRouteFn) (l : Limits) (treeOf : String → TreeKey) :
    ProjectWorkflowState → List WorkflowEvent → ProjectWorkflowState
  | p, [] => p
  | p, e :: es => pwRunOf R l treeOf (projectRouteOf R l treeOf p e).1 es

def pwStateAt (R : TreeRouteFn) (l : Limits) (treeOf : String → TreeKey) (s0 : ProjectWorkflowState)
    (evs : List WorkflowEvent) (k : Nat) : ProjectWorkflowState :=
  pwRunOf R l treeOf s0 (evs.take k)

def pwEffectsAt (R : TreeRouteFn) (l : Limits) (treeOf : String → TreeKey) (s0 : ProjectWorkflowState)
    (evs : List WorkflowEvent) (i : Nat) : List WorkflowEffect :=
  match evs[i]? with
  | some e => (projectRouteOf R l treeOf (pwStateAt R l treeOf s0 evs i) e).2
  | none => []

/-! ## Effect ids -/

/-- Whether a table effect is the outage item's: `outage_join` or `outage_end`, whose id the
outage row's counter mints. -/
def isOutageEffect (a : TableEffect) : Bool := a.kind == "outage_join" || a.kind == "outage_end"

/-- The ids of a step's tree effects: its table-part effects but the outage item's, in order. Old:
`tableIds`, every table-part effect. -/
def treeIds (fs : List WorkflowEffect) : List EffectID :=
  ((fs.filter (·.part == partTable)).filter (fun f => !isOutageEffect f.table)).map (·.table.id)

/-- The ids of a step's outage effects, in order. -/
def outageIds (fs : List WorkflowEffect) : List EffectID :=
  ((fs.filter (·.part == partTable)).filter (fun f => isOutageEffect f.table)).map (·.table.id)

/-- `reachesWork` of a tree's table. -/
def treeReachesWork (t : TreeTable) (e : TableEvent) : Bool :=
  e.kind == "point" && e.point == pointWork &&
    match find? e.ref t.entries with
    | some x => decide (x.workPoint ≤ e.at_) && !x.workDue
    | none => false

/-- Whether the route of `e` acts on a work point, whose `work_point` takes the tree's next id and
goes to the core. Old: `workPointActed`. -/
def treeWorkPointActed (s : TreeWorkflowState) (e : WorkflowEvent) : Bool :=
  e.part == partTable && treeReachesWork s.view.tree e.table

def twActedAt (R : TreeRouteFn) (l : Limits) (s0 : TreeWorkflowState)
    (evs : List (OutageRow × WorkflowEvent)) (i : Nat) : Bool :=
  match evs[i]? with
  | some (_, e) => treeWorkPointActed (twStateAt R l s0 evs i) e
  | none => false

/-- The ids of a tree's run's tree effects, step by step. Old: `wfTableIds`. -/
def twTreeIds (R : TreeRouteFn) (l : Limits) (s0 : TreeWorkflowState)
    (evs : List (OutageRow × WorkflowEvent)) : List EffectID :=
  (List.range evs.length).flatMap fun i => treeIds (twEffectsAt R l s0 evs i)

/-- How many ids a tree's counter mints in a run. Old: `wfMinted`. -/
def twMinted (R : TreeRouteFn) (l : Limits) (s0 : TreeWorkflowState)
    (evs : List (OutageRow × WorkflowEvent)) : Nat :=
  (twTreeIds R l s0 evs).length + (List.range evs.length).countP (twActedAt R l s0 evs)

/-- The ids of a project's run's outage effects, step by step. -/
def pwOutageIds (R : TreeRouteFn) (l : Limits) (treeOf : String → TreeKey) (s0 : ProjectWorkflowState)
    (evs : List WorkflowEvent) : List EffectID :=
  (List.range evs.length).flatMap fun i => outageIds (pwEffectsAt R l treeOf s0 evs i)

/-- Effect identity over the routed step, per tree. Old: `WorkflowEffectIds`
(`WorkflowOnce.lean:80-84`).

1. A step's tree effects carry, in their order, the next ids of its tree's counter, the first
   after the work point it acts on, and the counter after the step is the last. The old clause 1,
   of the tree's counter and of the table-part effects but the outage item's.
2. A step's outage effects carry, in their order, the next ids of the outage row's counter, and
   the row's counter after the step is the last. New.
3. Over a tree's run from the empty tree table, beside any outage rows, that mints at most the
   largest `Int64` ids, each tree id the run answers is above every one before it and above 0.
   The old clause 2, of one tree.
4. Over a project's run from the empty project, every route, with at most the largest `Int64`
   outage effects, each outage id the run answers, of any tree, is above every one before it and
   above 0. New.

Strength: weaker as a whole for the tree ids, which are distinct within each tree and may repeat
across trees: two trees that each open one obligation each mint 1, 2 and 3. Equal for
the outage ids, which stay distinct across the project, as Dispatch's key (project, item, effect)
needs. No other reader of a table effect's id needs it distinct across trees: point keys name the
obligation and the point (`TreeSpec.ProjectPointKeys`). Each clause speaks of runs from the empty
table, as the old one does; Phase B's migration starts every tree counter and the outage row's
counter above the project table's `LastEffect`, which no clause covers. -/
def TreeWorkflowEffectIds (R : TreeRouteFn) : Prop :=
  (∀ l s e, nextIds (s.view.tree.lastEffect + (if treeWorkPointActed s e = true then 1 else 0))
      (treeIds (R l s e).2) = some (R l s e).1.view.tree.lastEffect) ∧
  (∀ l s e, nextIds s.view.outage.lastEffect (outageIds (R l s e).2) =
      some (R l s e).1.view.outage.lastEffect) ∧
  (∀ l s0 evs, s0.view.tree = TreeTable.empty → (twMinted R l s0 evs : Int) ≤ Int64.maxValue.toInt →
      (twTreeIds R l s0 evs).Pairwise (· < ·) ∧ ∀ id ∈ twTreeIds R l s0 evs, 0 < id) ∧
  (∀ l treeOf s0 evs, s0.tables = ProjectTables.empty →
      ((pwOutageIds R l treeOf s0 evs).length : Int) ≤ Int64.maxValue.toInt →
      (pwOutageIds R l treeOf s0 evs).Pairwise (· < ·) ∧ ∀ id ∈ pwOutageIds R l treeOf s0 evs, 0 < id)

/-- The ids of a tree's run's tree effects, beside any outage rows. -/
def treeRunIds (step : TreeStepFn) (l : Limits) (evs : List (OutageRow × TableEvent)) : List EffectID :=
  (List.range evs.length).flatMap fun i =>
    ((treeEffectsAt step l evs i).filter (fun a => !isOutageEffect a)).map (·.id)

/-- The ids of a project's run's outage effects. -/
def projectOutageIds (step : TreeStepFn) (l : Limits) (route : ID → TreeKey) (evs : List TableEvent) :
    List EffectID :=
  (List.range evs.length).flatMap fun i =>
    ((projectEffectsAt step l route evs i).filter isOutageEffect).map (·.id)

/-- Effect identity of the table's step, per tree. Old: no table statement names it; `Created`,
`Kept` and `EffectsEmitted` pin each effect's id to `t.lastEffect + 1` and the ones after, which
the routed `WorkflowEffectIds` chains. Clauses 1-4 are `TreeWorkflowEffectIds`' over the table's
step: tree ids chain from the tree's counter, outage ids from the outage row's; tree ids rise over a
tree's run; outage ids rise over a project's run. The pins of `Created`, `Kept` and
`EffectsEmitted` move with them: every effect but `outage_join` and `outage_end` takes
`v.tree.lastEffect + 1`, and `outage_join` takes `v.outage.lastEffect + 1`. -/
def TreeEffectIds (step : TreeStepFn) : Prop :=
  (∀ l v e, nextIds v.tree.lastEffect (((step l v e).2.filter (fun a => !isOutageEffect a)).map (·.id)) =
      some (step l v e).1.tree.lastEffect) ∧
  (∀ l v e, nextIds v.outage.lastEffect (((step l v e).2.filter isOutageEffect).map (·.id)) =
      some (step l v e).1.outage.lastEffect) ∧
  (∀ l evs, ((treeRunIds step l evs).length : Int) ≤ Int64.maxValue.toInt →
      (treeRunIds step l evs).Pairwise (· < ·) ∧ ∀ id ∈ treeRunIds step l evs, 0 < id) ∧
  (∀ l route evs, ((projectOutageIds step l route evs).length : Int) ≤ Int64.maxValue.toInt →
      (projectOutageIds step l route evs).Pairwise (· < ·) ∧
        ∀ id ∈ projectOutageIds step l route evs, 0 < id)

/-! ## `deadline_met` -/

/-- R9's `deadline_met` over one tree's routed run. Old: `WorkflowDeadlineMet`
(`WorkflowRun.lean:62-73`). Event `i` of the tree's run asked for the outage point of `ref` at
time `a`, and event `j`, after `i`, is that point's event within the runner allowance. Then the
obligation ended in the step that made it and is never in the tree's table again, or that time is by
the deadline the entry was made with, and from event `j` on the entry has left the tree's table or is
in an outage item, with its fixed fields.

Strength: stronger. The conclusion is the old one, of the tree's table, and it holds beside any
outage rows, so over every interleaving of the project's trees. -/
def TreeWorkflowDeadlineMet (R : TreeRouteFn) : Prop :=
  ∀ l s0 evs i j a o ev, s0.view.tree = TreeTable.empty →
    a ∈ twEffectsAt R l s0 evs i → a.part = partTable → a.table.kind = "ask_point" →
    a.table.point = pointOutage → i < j → evs[j]? = some (o, ev) → ev.part = partTable →
    ev.table.kind = "point" → ev.table.ref = a.table.ref → ev.table.point = pointOutage →
    a.table.at_ ≤ ev.table.at_ → ev.table.at_ ≤ a.table.at_ + l.runner →
    (∀ k, i < k → find? a.table.ref (twStateAt R l s0 evs k).view.tree.entries = none) ∨
    ∃ x, find? a.table.ref (twStateAt R l s0 evs (i + 1)).view.tree.entries = some x ∧
      ev.table.at_ ≤ x.deadline ∧
      ∀ k, j < k → find? a.table.ref (twStateAt R l s0 evs k).view.tree.entries = none ∨
        ∃ x', find? a.table.ref (twStateAt R l s0 evs k).view.tree.entries = some x' ∧
          x'.fixed = x.fixed ∧ x'.outage ≠ 0

/-! ## The outage row's frame -/

/-- Whether the routed step of `e` may read or write the outage row: `e` is the point event of an
outage point, or the tree holds an entry in an item, which the core's Close or Moot may end. -/
def WorkflowNeedsOutage (s : TreeWorkflowState) (e : WorkflowEvent) : Prop :=
  (e.part = partTable ∧ e.table.kind = "point" ∧ e.table.point = pointOutage) ∨
    ∃ x ∈ s.view.tree.entries, x.outage ≠ 0

instance (s : TreeWorkflowState) (e : WorkflowEvent) : Decidable (WorkflowNeedsOutage s e) := by
  unfold WorkflowNeedsOutage; infer_instance

/-- `TreeSpec.OutageFrame` over the routed step: a step where `WorkflowNeedsOutage` does not hold
writes, from any outage row, the same tree table, the same issue states and the same effects, and
leaves the row as it was. Go checks it of the tree's row and the event before the step, and takes
the outage row's lock only where it holds. New. -/
def TreeWorkflowOutageFrame (R : TreeRouteFn) : Prop :=
  ∀ l s o e, ¬ WorkflowNeedsOutage s e →
    (R l (s.withOutage o) e).1 = (R l s e).1.withOutage o ∧ (R l (s.withOutage o) e).2 = (R l s e).2

end Daemon
