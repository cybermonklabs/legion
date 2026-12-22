import Cores.Daemon.Workflow
import Cores.Daemon.TableProofs
import Cores.Daemon.TableRules
import Cores.Workflow.C5

/-!
# R7, R8 and R14 over the workflow core's place in the composed step

The routed step (`stepWorkflow`) gives the table the Open, Close and Moot the workflow core emits,
at the runner time of the core's step; the runner's point events; and an owner check after the
core's step at each work point. Each statement below states, from R7, R8 and R14, what the routed
step must emit and keep, and is proved for `stepWorkflow`:

- `workflow_obligation_created` (R7 "Creation", "Deadline", "Escalation points"; R8's point
  requests): no `refuse_open`; every Open of the core raises its Highest; every entry a step makes
  was created at the runner time of the core's step, owed by its issue's owner, with R7's work
  point of its kind, its deadline the work point plus P = s/2 + n + 4r, its alert point the
  deadline minus 2r and its outage point the deadline minus r, and the step asks the
  runner for each of those points; a fresh Open makes its entry unless the same answer ends it; and
  each `ask_point` the step answers is one of those requests.
- `workflow_obligation_kept` (R7 "Discharge", "Time"): an entry the core's answer ends at an R7
  outcome of its kind (`R7Outcome`) or by a withdrawal the workflow core lists
  (`WorkflowWithdrawal`) is gone and never made again; every other entry keeps its fixed fields and,
  once in an outage item, that item.
- `workflow_owner_told_at_check` (R7's work point, R14): at the runner's point event of an entry's
  work point, whose owner was not told, the owner is told exactly when the core's answer there does
  not end the entry, and no other event tells an owner. That a run tells an owner once is
  `workflow_acts_once` (`WorkflowOnce.lean`).
- `workflow_alerted` (R7's alert point, version of 2026-12-19): at the runner's point event of an
  entry's alert point its issue is alerted, to no recipient, where it was not, and at no other
  event; and no step tells the controller (`controller_notice`).
- `workflow_outage_item_holds` (R14), over one issue's table beside the project's outage row: at
  its outage point an entry is in the open item and one of its members, and joins it with an
  `outage_join` naming that item where it was in none; each `outage_join` is of that case;
  membership survives every event; an `outage_end` ends the open item, with no member, once no
  entry is left in it, and the last entry leaving always answers one; an entry that joins while no
  item is open opens a new item, not the last one opened; and the step adds no member and removes
  none that is no entry of the issue's table.
- `workflow_outage_frame` (the split per issue): a step that needs no outage row
  (`workflowNeedsOutage`) writes, from any row, the same issue table, issue states and effects,
  and leaves the row as it was.
- `workflow_forwards` (R8): the step passes on the core's effects that are not an Open, Close or
  Moot, in order and with the issue, and no other workflow-part effect.
- `workflow_opens_no_notice` (C5's `Workflow.expects`; no stopped task since 2026-12-15): the
  workflow core opens only step and held-start obligations, every entry a step makes is one of
  those, and a table with no entry of another kind keeps none.

`Cores.Daemon.WorkflowRun` states R9's `deadline_met` over an issue's runs of the routed step, and
`Cores.Daemon.WorkflowOnce` that a run answers each act on an entry once and gives each of the
issue's effects the next identity of the issue's counter, and each outage effect the next of the
outage row's.

Publish results and listener confirmations are not events of this composition, and no event
carries a notice (`table.go:27-30`).

Each statement is a `def` over a routed step function, so a planted fault refutes it (`Faults/`).
The statements that follow an entry through a step assume the table's invariant `Inv` (each
identity at most once, each episode at or below its Highest), which holds from the empty table
(`workflow_keeps_inv`).

The core's answer of a step (`answer`) is its answer to an event of the core, or to the work point
that a runner's point event reaches: the route gives the core that work point before the owner
check. LEGION's core answers the work point of a held start (it starts the task where the agent is
free: the start's `Close`, its `owe_task` and the step's `Open`), and a work point of any other kind
with nothing (`Workflow.work_point_closes_nothing`). An entry the core ends at its work point tells
no one.
-/

namespace Daemon

open Core

/-! ## The statements -/

abbrev RouteFn := Limits → WorkflowState → WorkflowEvent → WorkflowState × List WorkflowEffect

/-- The workflow core's answer to `e` in `s`: `Workflow.step` of the issue `e` names, where `e` is an
event of the workflow core and `s` holds that issue; nothing otherwise. -/
def coreAnswer (s : WorkflowState) (e : WorkflowEvent) : List Workflow.Effect :=
  if e.part = partWorkflow ∧ (issueIndex s.issues e.issue).2 = true then
    (Workflow.step (s.issues.getD (issueIndex s.issues e.issue).1 default) e.workflow).2
  else []

/-- Whether the runner's table event `e` reaches the work point of the entry it names in `t`: the
table then makes that entry due and answers `work_point`. -/
def reachesWork (t : Table) (e : TableEvent) : Bool :=
  e.kind == "point" && e.point == pointWork &&
    match find? e.ref t.entries with
    | some x => decide (x.workPoint ≤ e.at_) && !x.workDue
    | none => false

/-- The key of the issue whose core the route gives the work point of `ref`: the text before the
first `/` of its subject, for a step or a held start, the kinds whose entries the route makes. -/
def pointIssue (ref : ID) : Option String :=
  if (ref.kind = Workflow.ObligationStep ∨ ref.kind = "start") ∧ (cut ref.subject).2 = true then
    some (cut ref.subject).1
  else none

/-- The core's answer at the work point of `ref` at `at_`: `Workflow.step` of the issue `pointIssue`
names, where `s` holds it; nothing otherwise. -/
def pointAnswer (s : WorkflowState) (at_ : Time) (ref : ID) : List Workflow.Effect :=
  match pointIssue ref with
  | some issue =>
    if (issueIndex s.issues issue).2 = true then
      (Workflow.step (s.issues.getD (issueIndex s.issues issue).1 default)
        (Workflow.NewWorkPoint at_ ref.kind ref.subject ref.episode)).2
    else []
  | none => []

/-- Whether the route of `e` steps the workflow core: an event of the core, or a runner's point
event that reaches an entry's work point. -/
def answers (s : WorkflowState) (e : WorkflowEvent) : Bool :=
  e.part == partWorkflow || (e.part == partTable && reachesWork s.table e.table)

/-- The workflow core's answer in the route of `e`: its answer to an event of the core, or to the
work point a runner's point event reaches. -/
def answer (s : WorkflowState) (e : WorkflowEvent) : List Workflow.Effect :=
  if e.part = partWorkflow then coreAnswer s e
  else if e.part = partTable ∧ reachesWork s.table e.table = true then
    pointAnswer s e.table.at_ e.table.ref
  else []

/-- The issue whose core answers in the route of `e`. -/
def answeredIssue (e : WorkflowEvent) : String :=
  if e.part = partWorkflow then e.issue else (pointIssue e.table.ref).getD ""

/-- The core's event in the route of `e`. -/
def answeredEvent (e : WorkflowEvent) : Workflow.Event :=
  if e.part = partWorkflow then e.workflow
  else Workflow.NewWorkPoint e.table.at_ e.table.ref.kind e.table.ref.subject e.table.ref.episode

/-- The runner time of the core's step in the route of `e`. -/
def answerAt (e : WorkflowEvent) : Time := (answeredEvent e).«at»

/-- The owner of the issue whose core answers in the route of `e`. -/
def answerOwner (s : WorkflowState) (e : WorkflowEvent) : String :=
  (s.issues.getD (issueIndex s.issues (answeredIssue e)).1 default).owner

/-- A Close or a Moot of the core's answer in the route of `e` names `id`. -/
def CoreEnds (s : WorkflowState) (e : WorkflowEvent) (id : ID) : Prop :=
  ∃ f ∈ answer s e, (f.kind = Workflow.EffectClose ∧ closeID f.close = id) ∨
    (f.kind = Workflow.EffectMoot ∧ mootID f.moot = id)

/-- An Open of `k` and `s`: the effects that set the table's Highest of that kind and subject. -/
def opensOf (k s : String) (g : Workflow.Effect) : Bool :=
  g.kind == Workflow.EffectOpen && g.open.kind == k && g.open.subject == s

/-- R7's "Deadline" and "Escalation points" of an entry, written from the limits: the deadline is
the work point plus P = s/2 + n + 4r, the alert point the deadline minus 2r, the outage point the
deadline minus r. -/
def R7Points (l : Limits) (x : Entry) : Prop :=
  x.deadline = x.workPoint + (l.start / 2 + l.turn + 4 * l.runner) ∧
  x.alertPoint = x.deadline - 2 * l.runner ∧
  x.outagePoint = x.deadline - l.runner

/-- R7's work point `w` of an obligation of kind `k` created at runner time `at_`: the creation time
plus the work limit the workflow core names for the kind (workflow `doc.go:304-309`): the deliver
limit for a step, the start limit for a held start, the only kinds it opens (`OpenedKind`). -/
def WorkPointOf (l : Limits) (k : String) (at_ w : Time) : Prop :=
  k = Workflow.ObligationStep ∧ w = at_ + l.workDeliver ∨
  k = "start" ∧ w = at_ + l.workStart

/-- R7's time `a` of the point `p` of an obligation whose work point is `w`. -/
def PointAt (l : Limits) (w : Time) (p : String) (a : Time) : Prop :=
  p = pointWork ∧ a = w ∨
  p = pointAlert ∧ a = w + (l.start / 2 + l.turn + 4 * l.runner) - 2 * l.runner ∨
  p = pointOutage ∧ a = w + (l.start / 2 + l.turn + 4 * l.runner) - l.runner

/-- R8: "Each timer of the code is a point in the state and an effect that asks for a point event".
The step asks the runner for a point event at each of `x`'s three points, naming `x`. -/
def AsksPoints (effs : List WorkflowEffect) (x : Entry) : Prop :=
  ∀ p ∈ [(pointWork, x.workPoint), (pointAlert, x.alertPoint),
      (pointOutage, x.outagePoint)],
    ∃ f ∈ effs, f.part = partTable ∧ f.table.kind = "ask_point" ∧ f.table.ref = x.id ∧
      f.table.point = p.1 ∧ f.table.at_ = p.2

/-- An entry as the routed step makes it for the core's step in the route of `e` (R7 "Creation",
"Deadline", "Escalation points"): created at that step's runner time, owed by its issue's owner,
with R7's work point of its kind (`WorkPointOf`) and R7's deadline and points (`R7Points`). -/
def MadeBy (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (id : ID) (x : Entry) : Prop :=
  answers s e = true ∧ x.created = answerAt e ∧ x.owner = answerOwner s e ∧
    WorkPointOf l id.kind (answerAt e) x.workPoint ∧ R7Points l x

/-- The core's answer in the route of `e` ends `id` as R7 "Discharge" permits: a Close of it at one
of R7's work outcomes of its kind (`R7Outcome`), or a Moot of it by one of the withdrawals the
workflow core lists (`WorkflowWithdrawal`, workflow `doc.go:313-314`). -/
def EndedByCore (s : WorkflowState) (e : WorkflowEvent) (id : ID) : Prop :=
  ∃ f ∈ answer s e,
    (f.kind = Workflow.EffectClose ∧ closeID f.close = id ∧ R7Outcome id.kind f.close.outcome) ∨
    (f.kind = Workflow.EffectMoot ∧ mootID f.moot = id ∧ WorkflowWithdrawal f.moot.by_)

instance (s : WorkflowState) (e : WorkflowEvent) (id : ID) : Decidable (EndedByCore s e id) := by
  unfold EndedByCore; infer_instance

/-- R7 "Creation", "Deadline" and "Escalation points", and R8's point requests, for the
obligations the routed step opens for the workflow core: its steps and held starts, the only kinds
it opens (`WorkflowNoNotice`). The routed step never answers `refuse_open`; every Open the core
answers raises the Highest of its kind and subject to its episode; every entry a step makes is
`MadeBy` that step, and the step asks the runner for its three points (`AsksPoints`); an Open above
the Highest of its kind and subject, and the only Open of them in the answer, makes its entry unless
the same answer ends it (`EndedByCore`); and every `ask_point` the step answers names an Open of the
core's answer at one of R7's points of it.

Hypothesis `Inv s.table` (each identity at most once, each episode at or below its Highest): it
holds of the empty table (`TableProofs.lean` `inv_empty`) and the routed step keeps it
(`workflow_keeps_inv`, test `TestLean_workflow_keeps_inv`); Go keeps one entry per identity by the
same Highest check (`table.go:289-294`, `above`, and `table.go:312`; test `TestStepTable`). -/
def WorkflowCreated (R : RouteFn) : Prop :=
  ∀ l s e,
    (∀ f ∈ (R l s e).2, f.part = partTable → f.table.kind ≠ "refuse_open") ∧
    (∀ f ∈ answer s e, f.kind = Workflow.EffectOpen →
      ∃ h, highestOf f.open.kind f.open.subject (R l s e).1.table.highest = some h ∧
        f.open.episode ≤ h) ∧
    (Inv s.table → ∀ id x, find? id (R l s e).1.table.entries = some x →
      find? id s.table.entries = none → MadeBy l s e id x ∧ AsksPoints (R l s e).2 x) ∧
    (Inv s.table → ∀ f ∈ answer s e, f.kind = Workflow.EffectOpen →
      above s.table.highest (openID f.open) = true →
      (answer s e).countP (opensOf f.open.kind f.open.subject) = 1 →
      (∃ x, find? (openID f.open) (R l s e).1.table.entries = some x ∧ MadeBy l s e (openID f.open) x) ∨
        EndedByCore s e (openID f.open)) ∧
    (∀ f ∈ (R l s e).2, f.part = partTable → f.table.kind = "ask_point" →
      ∃ g ∈ answer s e, g.kind = Workflow.EffectOpen ∧ openID g.open = f.table.ref ∧
        ∃ w, WorkPointOf l g.open.kind (answerAt e) w ∧ PointAt l w f.table.point f.table.at_)

/-- R7 "Discharge" and "Time" for the obligations of the workflow core. An entry the core's answer
ends as R7 permits (`EndedByCore`) is gone after the step and never made again; every other entry
stays with its fixed fields (identity, owner, creation time, points, deadline) and, once in an
outage item, in that same item ("The outage item does not close it"; "No other event removes an
obligation, a restart included"). R7's carried notice is no event of this slice (`table.go:27-30`),
so it ends no entry here.

Hypothesis `Inv s.table`: as in `WorkflowCreated` (`inv_empty`, `workflow_keeps_inv`, test
`TestLean_workflow_keeps_inv`). -/
def WorkflowKept (R : RouteFn) : Prop :=
  ∀ l s e, Inv s.table → ∀ id x, find? id s.table.entries = some x →
    (EndedByCore s e id → Gone (R l s e).1.table id) ∧
    ((∃ x', find? id (R l s e).1.table.entries = some x' ∧ x'.fixed = x.fixed ∧
        (x.outage ≠ 0 → x'.outage = x.outage)) ∨
      EndedByCore s e id)

/-- R7's work point and R14: "At the work point the composed step first gives the core that opened
the obligation a work-point event naming it, and applies that core's step, its `Close` or `Moot`
included; only then, if the obligation is still open, it tells its owner". At the runner's point
event of an entry's work point, at or after it, whose owner was not told, the owner is told in that
step exactly when the core's answer there does not end the entry (`EndedByCore`). Every owner
notice is of that case: no other event tells an owner. Both clauses read the entry's flags before
the step, which the step itself writes; that a run tells an owner once is `WorkflowActsOnce`
(`WorkflowOnce.lean`).

Hypothesis `Inv s.table`: as in `WorkflowCreated` (`inv_empty`, `workflow_keeps_inv`, test
`TestLean_workflow_keeps_inv`); it keeps an entry the core ends from coming back before the owner
check. -/
def WorkflowOwnerTold (R : RouteFn) : Prop :=
  ∀ l s e, Inv s.table →
    (∀ x, e.part = partTable → e.table.kind = "point" → e.table.point = pointWork →
      find? e.table.ref s.table.entries = some x → x.workPoint ≤ e.table.at_ → x.workDue = false →
      x.ownerTold = false →
      ((∃ f ∈ (R l s e).2, f.part = partTable ∧ f.table.kind = "owner_notice" ∧
          f.table.ref = e.table.ref ∧ f.table.to = x.owner) ↔ ¬ EndedByCore s e e.table.ref)) ∧
    (∀ f ∈ (R l s e).2, f.part = partTable → f.table.kind = "owner_notice" →
      e.part = partTable ∧ e.table.kind = "point" ∧ e.table.point = pointWork ∧
      e.table.ref = f.table.ref ∧ ¬ EndedByCore s e f.table.ref ∧
      ∃ x, find? f.table.ref s.table.entries = some x ∧ x.workPoint ≤ e.table.at_ ∧
        x.workDue = false ∧ x.ownerTold = false ∧ f.table.to = x.owner)

/-- R7's alert point (INFRA-6532 R7, version of 2026-12-19): "The alert point is the deadline minus
2r. If the obligation is still open, the step writes it on its issue as a Dispatch message and posts
once in #fleet-alerts ... also when a turn of the owner read the notice ... No agent carries it, and
the controller is not told". At the runner's point event of an entry's alert point, at or after it,
of an entry not yet alerted, the step answers `issue_alert` for it, to no recipient; every
`issue_alert` is of that case, to no recipient; and no step answers `controller_notice`. That a run
alerts an entry at most once is `WorkflowActsOnce` (`WorkflowOnce.lean`); that a table run alerts
each entry open at its alert point exactly once is `AlertOnce` (`TableSpec.lean`). -/
def WorkflowAlerted (R : RouteFn) : Prop :=
  ∀ l s e,
    (∀ x, e.part = partTable → e.table.kind = "point" → e.table.point = pointAlert →
      find? e.table.ref s.table.entries = some x → x.alertPoint ≤ e.table.at_ →
      x.alerted = false →
      ∃ f ∈ (R l s e).2, f.part = partTable ∧ f.table.kind = "issue_alert" ∧
        f.table.ref = e.table.ref ∧ f.table.to = "") ∧
    (∀ f ∈ (R l s e).2, f.part = partTable → f.table.kind = "issue_alert" →
      f.table.to = "" ∧ e.part = partTable ∧ e.table.kind = "point" ∧ e.table.point = pointAlert ∧
      e.table.ref = f.table.ref ∧
      ∃ x, find? f.table.ref s.table.entries = some x ∧ x.alertPoint ≤ e.table.at_ ∧
        x.alerted = false) ∧
    (∀ f ∈ (R l s e).2, f.part = partTable → f.table.kind ≠ "controller_notice")

/-- R14's outage item over the routed step, of one issue's table beside the project's outage row.
At the runner's point event of an entry's outage point, at or after it, the entry is after the step
in the open item with its fixed fields, and one of its members; where it was in no item the step
answers `outage_join` for it with that item; every `outage_join` is of that case, with the item
open after the step, never 0. An entry in an item stays in that item or leaves the table at every
event ("The outage item does not close it"). An `outage_end` ends the item that was open, which is
no longer open, has no member and no entry of the issue left in it; and when the last entry of the
open item leaves, the step answers `outage_end` for it ("The outage ends when no obligation of it is
open"). An entry that joins an item while none is open opens an item that is not the last item
opened (`OutageRow.lastItem`), and that item is then the last opened ("The next outage point after
that opens a new item"; the table's clause (g), `OutageHolds`, `TableSpec.lean`). The step adds no
member and removes none that is no entry of its issue's table.

Hypotheses: `Inv s.table`, as in `WorkflowCreated` (`inv_empty`, `workflow_keeps_inv`, test
`TestLean_workflow_keeps_inv`); `OutageInv s.table`, the outage row agreeing with the issue's
table, which every issue's table of a state a project's run reaches satisfies
(`ProjectOutageHolds`, clause (a), `TableSpec.lean`). Before the split per issue this statement
also said the step keeps `OutageInv`; over one issue's table that is no longer the step's to keep,
and the project's runs keep it (`ProjectOutageHolds`). -/
def WorkflowOutageHolds (R : RouteFn) : Prop :=
  ∀ l s e, Inv s.table → OutageInv s.table →
    (∀ x, e.part = partTable → e.table.kind = "point" → e.table.point = pointOutage →
      find? e.table.ref s.table.entries = some x → x.outagePoint ≤ e.table.at_ →
      (∃ x', find? e.table.ref (R l s e).1.table.entries = some x' ∧ x'.fixed = x.fixed ∧
        x'.outage ≠ 0 ∧ x'.outage = (R l s e).1.table.outage.item ∧
        e.table.ref ∈ (R l s e).1.table.outage.members) ∧
      (x.outage = 0 → ∃ f ∈ (R l s e).2, f.part = partTable ∧ f.table.kind = "outage_join" ∧
        f.table.ref = e.table.ref ∧ f.table.item = (R l s e).1.table.outage.item)) ∧
    (∀ f ∈ (R l s e).2, f.part = partTable → f.table.kind = "outage_join" →
      e.part = partTable ∧ e.table.kind = "point" ∧ e.table.point = pointOutage ∧
      e.table.ref = f.table.ref ∧ f.table.item ≠ 0 ∧ f.table.item = (R l s e).1.table.outage.item ∧
      ∃ x, find? f.table.ref s.table.entries = some x ∧ x.outagePoint ≤ e.table.at_ ∧ x.outage = 0) ∧
    (∀ id x, find? id s.table.entries = some x → x.outage ≠ 0 →
      find? id (R l s e).1.table.entries = none ∨
        ∃ x', find? id (R l s e).1.table.entries = some x' ∧ x'.outage = x.outage) ∧
    (∀ f ∈ (R l s e).2, f.part = partTable → f.table.kind = "outage_end" →
      f.table.item ≠ 0 ∧ f.table.item = s.table.outage.item ∧
      (R l s e).1.table.outage.item ≠ f.table.item ∧ (R l s e).1.table.outage.members = [] ∧
      ∀ y ∈ (R l s e).1.table.entries, y.outage ≠ f.table.item) ∧
    (s.table.outage.item ≠ 0 → s.table.outage.members ⊆ s.table.entries.map Entry.id →
      (∃ y ∈ s.table.entries, y.outage = s.table.outage.item) →
      (∀ y ∈ (R l s e).1.table.entries, y.outage ≠ s.table.outage.item) →
      ∃ f ∈ (R l s e).2, f.part = partTable ∧ f.table.kind = "outage_end" ∧
        f.table.item = s.table.outage.item) ∧
    (∀ id x x', s.table.outage.item = 0 → find? id s.table.entries = some x → x.outage = 0 →
      find? id (R l s e).1.table.entries = some x' → x'.outage ≠ 0 →
      x'.outage ≠ s.table.outage.lastItem ∧ (R l s e).1.table.outage.lastItem = x'.outage) ∧
    (∀ id, (∀ x ∈ s.table.entries, x.id ≠ id) → (∀ x ∈ (R l s e).1.table.entries, x.id ≠ id) →
      (id ∈ (R l s e).1.table.outage.members ↔ id ∈ s.table.outage.members))

/-- The outage row's frame over the routed step (`OutageFrame`, `TableSpec.lean`): a step where
`workflowNeedsOutage` does not hold writes, from any outage row, the same issue table, the same issue
states and the same effects, and leaves the row as it was. Go reads `NeedsOutage` of the issue's
table and the event before the step and locks the outage row only where it holds, so applies of
different issues that need no outage row do not wait on one another. -/
def WorkflowOutageFrame (R : RouteFn) : Prop :=
  ∀ l s o e, workflowNeedsOutage s e = false →
    (R l { s with table := { s.table with outage := o } } e).1 =
        { (R l s e).1 with table := { (R l s e).1.table with outage := o } } ∧
      (R l { s with table := { s.table with outage := o } } e).2 = (R l s e).2

/-- Whether a core effect is one of the three through which a core tells the composed step about
its obligations (`core.Open`, `core.Close`, `core.Moot`, R11). -/
def isC5 (g : Workflow.Effect) : Bool :=
  g.kind == Workflow.EffectOpen || g.kind == Workflow.EffectClose || g.kind == Workflow.EffectMoot

/-- The core effect `g` of issue `issue` passed on as an effect of the composed step. -/
def forwarded (issue : String) (g : Workflow.Effect) : WorkflowEffect :=
  { part := partWorkflow, issue, workflow := g, table := default }

/-- R8: "The composed step gives each event to the core that owns it, and applies each request of
one core to another in the same commit ... A request to a core that does not exist yet is an effect
to today's Go". The workflow-part effects of the step are exactly the effects of the core's answer
that are not an Open, Close or Moot, in their order, each with the issue whose core answered. -/
def WorkflowForwards (R : RouteFn) : Prop :=
  ∀ l s e, (R l s e).2.filter (·.part == partWorkflow) =
    ((answer s e).filter (fun g => !isC5 g)).map (forwarded (answeredIssue e))

/-- The workflow core opens only the kinds R7's rows give it, a step and a held start (`OpenedKind`;
workflow `doc.go:304-309`: "Kind "step" for an owed task ... or Kind "start" for a busy agent's held
start"; C5's `Workflow.expects`, which `Workflow.open_once` proves each Open answers), and the routed
step opens no entry of any other kind. Since 2026-12-15 no task stops
(dispatch://INFRA-9097/comment/38bcdbc5-962c-4c40-90ae-91e1eb7ac639), so the core opens no stop's
notice, and the route gives the table every Open the core answers (`workflow.go:103-114`,
`coreEffect`). Every entry a step makes is a step's or a held start's, and from a table that holds no
entry of a kind outside those two the step leaves none of that kind. -/
def WorkflowNoNotice (R : RouteFn) : Prop :=
  ∀ l s e,
    (∀ f ∈ answer s e, f.kind = Workflow.EffectOpen → OpenedKind f.open.kind) ∧
    (∀ id x, find? id (R l s e).1.table.entries = some x → find? id s.table.entries = none →
      OpenedKind x.id.kind) ∧
    (∀ k, ¬ OpenedKind k → (∀ x ∈ s.table.entries, x.id.kind ≠ k) →
      ∀ x ∈ (R l s e).1.table.entries, x.id.kind ≠ k)

/-! ## The workflow core's effects -/

theorem expects_shape {si : Workflow.State} {f : Workflow.Effect} {o : Core.Open}
    (h : Workflow.expects si f = some o) :
    o.until = 0 ∧ o.owner = si.owner ∧
      (o.kind = Workflow.ObligationStep ∧ o.workLimit = DeliverBound ∨
       o.kind = "start" ∧ o.workLimit = StartBound) := by
  unfold Workflow.expects at h
  split at h
  · cases h; exact ⟨rfl, rfl, Or.inl ⟨rfl, rfl⟩⟩
  · split at h
    · cases h; exact ⟨rfl, rfl, Or.inr ⟨rfl, rfl⟩⟩
    · cases h

/-- Each Open the workflow core emits names its bound: deliver for a step, start for a held start. -/
theorem core_open {si : Workflow.State} {ev : Workflow.Event} {f : Workflow.Effect}
    (hf : f ∈ (Workflow.step si ev).2) (hk : f.kind = Workflow.EffectOpen) :
    f.open.until = 0 ∧ f.open.owner = si.owner ∧
      (f.open.kind = Workflow.ObligationStep ∧ f.open.workLimit = DeliverBound ∨
       f.open.kind = "start" ∧ f.open.workLimit = StartBound) := by
  obtain ⟨i, hi, rfl⟩ := List.mem_iff_getElem.mp hf
  obtain ⟨j, hj, o, -, hexp, ho⟩ := (Workflow.open_once si ev).2.1 i hi hk
  rw [ho]
  exact expects_shape hexp

theorem core_close_valid {si : Workflow.State} {ev : Workflow.Event} {f : Workflow.Effect}
    (hf : f ∈ (Workflow.step si ev).2) (hk : f.kind = Workflow.EffectClose) :
    validOutcome f.close.kind f.close.outcome = true := by
  rcases Workflow.close_only_at_outcome si ev f hf hk with ⟨o, _, hc, hout⟩ | ⟨hkind, hout, -⟩
  · have hkind : f.close.kind = Workflow.ObligationStep := by rw [hc]
    rcases hout with ⟨ho, _⟩ | ⟨ho, _⟩ <;>
      simp [hkind, ho, validOutcome, Workflow.ObligationStep, Delivered, Advanced]
  · simp [hkind, hout, validOutcome, Started]

/-- Each Moot the workflow core emits names a withdrawing event: a step's by entry superseded, run end or no longer
wanted (its task left the place), a held start's by a start withdrawal word. -/
theorem core_moot {si : Workflow.State} {ev : Workflow.Event} {f : Workflow.Effect}
    (hf : f ∈ (Workflow.step si ev).2) (hk : f.kind = Workflow.EffectMoot) :
    withdrawing f.moot.by_ = true := by
  obtain ⟨hstep, hstart⟩ := Workflow.workflow_moot_reason si ev f hf hk
  rcases Workflow.workflow_moot_kind si ev f hf hk with hkind | hkind
  · rcases hstep hkind with hb | hb | ⟨hb, -⟩ <;> rw [hb] <;> decide
  · rcases hstart hkind with hb | hb | hb | hb <;> rw [hb] <;> decide

theorem work_deliver (l : Limits) : l.work DeliverBound = (l.workDeliver, true) := by
  simp [Limits.work, DeliverBound, StartBound]

theorem work_start (l : Limits) : l.work StartBound = (l.workStart, true) := by
  simp [Limits.work]

theorem core_open_valid (l : Limits) {si : Workflow.State} {ev : Workflow.Event} {f : Workflow.Effect}
    (hf : f ∈ (Workflow.step si ev).2) (hk : f.kind = Workflow.EffectOpen) : OpenValid l f.open := by
  obtain ⟨-, -, hb⟩ := core_open hf hk
  rintro ⟨-, hn⟩
  rcases hb with ⟨-, hb⟩ | ⟨-, hb⟩
  · rw [hb, work_deliver] at hn; cases hn
  · rw [hb, work_start] at hn; cases hn

/-! ## Runs of the table within one routed step -/

/-- The table after the table events `evs` of one routed step, each applied to the table the one
before it wrote, the outage row included: within one step of an issue no other issue writes the
row. -/
def routeRun (l : Limits) : Table → List TableEvent → Table
  | t, [] => t
  | t, e :: es => routeRun l (stepTable l t e).1 es

theorem routeRun_append (l : Limits) : ∀ (a b : List TableEvent) (t : Table),
    routeRun l t (a ++ b) = routeRun l (routeRun l t a) b
  | [], _, _ => rfl
  | _ :: es, b, _ => routeRun_append l es b _

theorem routeRun_append_single (l : Limits) (e : TableEvent) :
    ∀ (xs : List TableEvent) (t : Table), routeRun l t (xs ++ [e]) = (stepTable l (routeRun l t xs) e).1
  | [], _ => rfl
  | _ :: xs, _ => routeRun_append_single l e xs _

theorem run_inv (l : Limits) : ∀ (evs : List TableEvent) (t : Table), Inv t → Inv (routeRun l t evs)
  | [], _, h => h
  | e :: es, t, h => run_inv l es _ (inv_step l t e h)

theorem run_gone (l : Limits) (id : ID) : ∀ (evs : List TableEvent) (t : Table), Gone t id →
    Gone (routeRun l t evs) id
  | [], _, h => h
  | e :: es, t, h => run_gone l id es _ (gone_step l t e id h)

theorem run_highestKept (l : Limits) : ∀ (evs : List TableEvent) (t : Table),
    HighestKept t (routeRun l t evs)
  | [], t => highestKept_refl t
  | e :: es, t => highestKept_trans (step_highestKept l t e) (run_highestKept l es _)

/-- An entry of a run stays with its fixed fields, or is gone after a permitted end of it. -/
theorem run_persist (l : Limits) (id : ID) : ∀ (evs : List TableEvent) (t : Table) (x : Entry), Inv t →
    find? id t.entries = some x →
    (∃ x', find? id (routeRun l t evs).entries = some x' ∧ x'.fixed = x.fixed) ∨
    (Gone (routeRun l t evs) id ∧ ∃ ev ∈ evs, ∃ y, y.id = id ∧ PermittedEnd y ev)
  | [], _, x, _, hx => Or.inl ⟨x, hx, rfl⟩
  | e :: es, t, x, hinv, hx => by
    rcases kept_step l t e id x hx with ⟨x1, hx1, hfix, -, -⟩ | ⟨hn, hperm⟩
    · rcases run_persist l id es _ x1 (inv_step l t e hinv) hx1 with ⟨x', hx', hfix'⟩ | ⟨hg, ev, hev, y, hy⟩
      · exact Or.inl ⟨x', hx', hfix'.trans hfix⟩
      · exact Or.inr ⟨hg, ev, List.mem_cons_of_mem _ hev, y, hy⟩
    · rcases persist_step l t e id x hinv hx with ⟨x', hx', -⟩ | hg
      · rw [hn] at hx'; cases hx'
      · exact Or.inr ⟨run_gone l id es _ hg, e, List.mem_cons_self, x, find?_id hx, hperm⟩

/-- An entry a run makes was made by a valid Open of it in the run, with its creation time, work
point and owner. -/
theorem run_made (l : Limits) (id : ID) : ∀ (evs : List TableEvent) (t : Table) (x : Entry), Inv t →
    find? id (routeRun l t evs).entries = some x → find? id t.entries = none →
    ∃ ev ∈ evs, ev.kind = "open" ∧ openID ev.open_ = id ∧ OpenValid l ev.open_ ∧
      x.created = ev.at_ ∧ x.workPoint = workOf l ev.at_ ev.open_ ∧ x.owner = ev.open_.owner
  | [], _, x, _, hx, hn => by simp only [routeRun] at hx; rw [hn] at hx; cases hx
  | e :: es, t, x, hinv, hx, hn => by
    change find? id (routeRun l (stepTable l t e).1 es).entries = some x at hx
    have hinv1 := inv_step l t e hinv
    cases h1 : find? id (stepTable l t e).1.entries with
    | none =>
      obtain ⟨ev, hev, h⟩ := run_made l id es _ x hinv1 hx h1
      exact ⟨ev, List.mem_cons_of_mem _ hev, h⟩
    | some y =>
      obtain ⟨hk, hid, habove, -⟩ := created_step l t e id hn (by rw [h1]; simp)
      rcases step_shape l t e with h | ⟨-, -, hvalid, hent, -⟩ | ⟨id0, x0, x0', hx0, hid0, h, -⟩ |
          ⟨id0, x0, hx0, -, h⟩
      · rw [h, hn] at h1; cases h1
      · rw [hent] at h1
        rcases find?_append_cases _ h1 with h2 | rfl
        · rw [hn] at h2; cases h2
        · rcases run_persist l id es _ _ hinv1 (by rw [hent]; exact h1) with ⟨x', hx', hfix⟩ |
              ⟨hg, -⟩
          · rw [hx] at hx'
            obtain rfl := Option.some.inj hx'
            have hc : x.created = e.at_ := congrArg (fun f => f.2.2.1) hfix
            have hw : x.workPoint = workOf l e.at_ e.open_ := congrArg (fun f => f.2.2.2.1) hfix
            have ho : x.owner = e.open_.owner := congrArg (fun f => f.2.1) hfix
            exact ⟨e, List.mem_cons_self, hk, hid, hvalid, hc, hw, ho⟩
          · rw [hg.1] at hx; cases hx
      · rw [h] at h1
        by_cases hi : id0 = id
        · subst hi; rw [hn] at hx0; cases hx0
        · rw [find?_put_other hid0 hi, hn] at h1; cases h1
      · rw [h] at h1
        by_cases hi : id0 = id
        · subst hi; rw [find?_removeAll_same] at h1; cases h1
        · rw [find?_removeAll_other hi, hn] at h1; cases h1

/-- Only an invalid Open is answered `refuse_open`. -/
theorem refuse_open_from (l : Limits) (t : Table) (ev : TableEvent) (a : TableEffect)
    (ha : a ∈ (stepTable l t ev).2) (hk : a.kind = "refuse_open") :
    ev.kind = "open" ∧ ¬ OpenValid l ev.open_ := by
  rcases step_cases l t ev with h | ⟨hko, h⟩ | ⟨id, x, _, _, h⟩ | ⟨id, _, _, h⟩ | ⟨_, h⟩ | ⟨_, h⟩ |
      ⟨_, _, h⟩ | ⟨_, _, h⟩ <;>
    rw [h] at ha
  · simp at ha
  · rcases stepOpen_cases l t ev.at_ ev.open_ with ⟨_, h'⟩ | ⟨_, hinv, _⟩ | ⟨_, _, _, _, _, heff⟩
    · rw [h'] at ha; simp at ha
    · exact ⟨hko, hinv⟩
    · rw [heff] at ha
      simp only [List.mem_cons, List.not_mem_nil, or_false] at ha
      rcases ha with ha | ha | ha <;> (rw [ha] at hk; simp at hk)
  · rw [prune_effects t id x a ha] at hk; simp at hk
  · rcases stepUnheld_cases t id with ⟨_, h'⟩ | ⟨_, h'⟩ <;> rw [h'] at ha
    · simp at ha
    · simp only [emit, List.nil_append, List.mem_singleton] at ha
      rw [ha] at hk; simp at hk
  · unfold stepPoint at ha
    split at ha
    · split at ha
      · simp only [emit, List.nil_append, List.mem_singleton] at ha; rw [ha] at hk; simp at hk
      · split at ha
        · simp only [emit, List.nil_append, List.mem_singleton] at ha; rw [ha] at hk; simp at hk
        · split at ha
          · simp only [emitOutage, List.nil_append, List.mem_singleton] at ha; rw [ha] at hk; simp at hk
          · simp at ha
    · simp at ha
  · rcases stepOwnerCheck_shape t ev.ref with h' | ⟨x, _, _, h'⟩ <;> rw [h'] at ha
    · simp at ha
    · simp only [emit, List.nil_append, List.mem_singleton] at ha
      rw [ha] at hk; simp at hk
  · simp only [emit, List.nil_append, List.mem_singleton] at ha
    rw [ha] at hk; simp at hk
  · simp only [emit, List.nil_append, List.mem_singleton] at ha
    rw [ha] at hk; simp at hk

/-- A `work_point` effect answers only a point event of an entry's work point, at or after it, whose
work point had not come: the entry is then due. -/
theorem work_point_from (l : Limits) (t : Table) (ev : TableEvent) (a : TableEffect)
    (ha : a ∈ (stepTable l t ev).2) (hk : a.kind = "work_point") :
    ev.kind = "point" ∧ ev.point = pointWork ∧ a.ref = ev.ref ∧
      ∃ x, find? ev.ref t.entries = some x ∧ x.workPoint ≤ ev.at_ ∧ x.workDue = false ∧
        stepTable l t ev = emit { t with entries := put ev.ref { x with workDue := true } t.entries } []
          { kind := "work_point", ref := ev.ref } := by
  rcases step_cases l t ev with h | ⟨_, h⟩ | ⟨id, x, _, _, h⟩ | ⟨id, _, _, h⟩ | ⟨hkp, h⟩ | ⟨_, h⟩ |
      ⟨_, _, h⟩ | ⟨_, _, h⟩ <;>
    rw [h] at ha
  · simp at ha
  · rcases stepOpen_cases l t ev.at_ ev.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ | ⟨_, _, _, _, _, heff⟩
    · rw [h'] at ha; simp at ha
    · rw [h'] at ha
      simp only [emit, List.nil_append, List.mem_singleton] at ha
      rw [ha] at hk; simp at hk
    · rw [heff] at ha
      simp only [List.mem_cons, List.not_mem_nil, or_false] at ha
      rcases ha with ha | ha | ha <;> (rw [ha] at hk; simp at hk)
  · rw [prune_effects t id x a ha] at hk; simp at hk
  · rcases stepUnheld_cases t id with ⟨_, h'⟩ | ⟨_, h'⟩ <;> rw [h'] at ha
    · simp at ha
    · simp only [emit, List.nil_append, List.mem_singleton] at ha
      rw [ha] at hk; simp at hk
  · cases hfx : find? ev.ref t.entries with
    | none => unfold stepPoint at ha; rw [hfx] at ha; simp at ha
    | some x =>
      by_cases hc : ev.point = pointWork ∧ ev.at_ ≥ x.workPoint ∧ x.workDue = false
      · have heq : stepPoint t ev.at_ ev.ref ev.point =
            emit { t with entries := put ev.ref { x with workDue := true } t.entries } []
              { kind := "work_point", ref := ev.ref } := by
          unfold stepPoint; rw [hfx]; exact ite_eq_left hc
        rw [heq] at ha
        simp only [emit, List.nil_append, List.mem_singleton] at ha
        exact ⟨hkp, hc.1, by rw [ha], x, rfl, hc.2.1, hc.2.2, by rw [h, heq]⟩
      · unfold stepPoint at ha
        rw [hfx] at ha
        simp only [ite_eq_right hc] at ha
        split at ha
        · simp only [emit, List.nil_append, List.mem_singleton] at ha; rw [ha] at hk; simp at hk
        · split at ha
          · simp only [emitOutage, List.nil_append, List.mem_singleton] at ha; rw [ha] at hk; simp at hk
          · simp at ha
  · rcases stepOwnerCheck_shape t ev.ref with h' | ⟨x, _, _, h'⟩ <;> rw [h'] at ha
    · simp at ha
    · simp only [emit, List.nil_append, List.mem_singleton] at ha
      rw [ha] at hk; simp at hk
  · simp only [emit, List.nil_append, List.mem_singleton] at ha
    rw [ha] at hk; simp at hk
  · simp only [emit, List.nil_append, List.mem_singleton] at ha
    rw [ha] at hk; simp at hk

/-! ## The route as a run of the table -/

/-- The table event the route gives for an effect of the workflow core: its Open, its Close or its
Moot, at the event's runner time. -/
def c5Event (at_ : Time) (f : Workflow.Effect) : Option TableEvent :=
  if f.kind = Workflow.EffectOpen then some (openEvent at_ f.open)
  else if f.kind = Workflow.EffectClose then some (closeEvent at_ f.close)
  else if f.kind = Workflow.EffectMoot then some (mootEvent at_ f.moot)
  else none

/-- `st'` is `st` after the table events `evs`: its table is `st`'s run through them, and each effect
it added is the core's, or the table's answer to one of them. -/
def Follows (l : Limits) (st st' : WorkflowRouting) (evs : List TableEvent) : Prop :=
  st'.s.table = routeRun l st.s.table evs ∧
  ∀ f ∈ st'.effects, f ∈ st.effects ∨ f.part = partWorkflow ∨
    f.part = partTable ∧ ∃ t, ∃ ev ∈ evs, f.table ∈ (stepTable l t ev).2

theorem follows_trans {l : Limits} {a b c : WorkflowRouting} {e1 e2 : List TableEvent} (h1 : Follows l a b e1)
    (h2 : Follows l b c e2) : Follows l a c (e1 ++ e2) := by
  refine ⟨by rw [h2.1, h1.1, routeRun_append], fun f hf => ?_⟩
  rcases h2.2 f hf with hb | hw | ⟨hp, t, ev, hev, ha⟩
  · rcases h1.2 f hb with ha' | hw | ⟨hp, t, ev, hev, ha⟩
    · exact Or.inl ha'
    · exact Or.inr (Or.inl hw)
    · exact Or.inr (Or.inr ⟨hp, t, ev, List.mem_append_left _ hev, ha⟩)
  · exact Or.inr (Or.inl hw)
  · exact Or.inr (Or.inr ⟨hp, t, ev, List.mem_append_right _ hev, ha⟩)

theorem give_follows (l : Limits) (st : WorkflowRouting) (e : TableEvent) : Follows l st (give l st e) [e] := by
  refine ⟨rfl, fun f hf => ?_⟩
  simp only [give, List.mem_append, List.mem_map] at hf
  rcases hf with hf | ⟨a, ha, rfl⟩
  · exact Or.inl hf
  · exact Or.inr (Or.inr ⟨rfl, st.s.table, e, List.mem_singleton_self _, ha⟩)

theorem coreEffect_follows (l : Limits) (issue : String) (at_ : Time) (st : WorkflowRouting)
    (f : Workflow.Effect) : Follows l st (coreEffect l issue at_ st f) (c5Event at_ f).toList := by
  unfold coreEffect c5Event
  split
  · exact give_follows l st _
  · split
    · exact give_follows l st _
    · split
      · exact give_follows l st _
      · refine ⟨rfl, fun g hg => ?_⟩
        simp only [List.mem_append, List.mem_singleton] at hg
        rcases hg with hg | rfl
        · exact Or.inl hg
        · exact Or.inr (Or.inl rfl)

theorem fold_follows (l : Limits) (issue : String) (at_ : Time) : ∀ (effs : List Workflow.Effect)
    (st : WorkflowRouting), Follows l st (effs.foldl (coreEffect l issue at_) st) (effs.filterMap (c5Event at_))
  | [], st => ⟨rfl, fun f hf => Or.inl hf⟩
  | f :: fs, st => by
    have h := follows_trans (coreEffect_follows l issue at_ st f) (fold_follows l issue at_ fs _)
    rw [List.foldl_cons, List.filterMap_cons]
    cases hc : c5Event at_ f with
    | none => simpa [hc] using h
    | some ev => simpa [hc] using h

theorem core_follows (l : Limits) (st : WorkflowRouting) (issue : String) (ev : Workflow.Event) :
    Follows l st (core l st issue ev)
      (if (issueIndex st.s.issues issue).2 = true then
        (Workflow.step (st.s.issues.getD (issueIndex st.s.issues issue).1 default) ev).2.filterMap
          (c5Event ev.«at»)
       else []) := by
  unfold core
  rcases hi : issueIndex st.s.issues issue with ⟨i, found⟩
  cases found
  · simp only [Bool.not_false, Bool.false_eq_true, ↓reduceIte]
    exact ⟨rfl, fun f hf => Or.inl hf⟩
  · simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    exact fold_follows l issue ev.«at» _ _

/-- The route's state at the work point of `ref` before the owner check: the core's step there,
where `pointIssue` names its issue. -/
def pointRoute (l : Limits) (st : WorkflowRouting) (at_ : Time) (ref : ID) : WorkflowRouting :=
  match pointIssue ref with
  | some issue => core l st issue (Workflow.NewWorkPoint at_ ref.kind ref.subject ref.episode)
  | none => st

theorem workPoint_route (l : Limits) (st : WorkflowRouting) (at_ : Time) (ref : ID) :
    workPoint l st at_ ref = give l (pointRoute l st at_ ref) (ownerCheckEvent at_ ref) := by
  unfold workPoint pointRoute pointIssue
  by_cases hk : ref.kind = Workflow.ObligationStep ∨ ref.kind = "start"
  · rcases hc : cut ref.subject with ⟨issue, c⟩
    cases c <;> simp [hk]
  · simp [hk]

theorem pointRoute_follows (l : Limits) (st : WorkflowRouting) (at_ : Time) (ref : ID) :
    Follows l st (pointRoute l st at_ ref) ((pointAnswer st.s at_ ref).filterMap (c5Event at_)) := by
  unfold pointRoute pointAnswer
  cases pointIssue ref with
  | none => exact ⟨rfl, fun f hf => Or.inl hf⟩
  | some issue =>
    have h := core_follows l st issue (Workflow.NewWorkPoint at_ ref.kind ref.subject ref.episode)
    by_cases hf : (issueIndex st.s.issues issue).2 = true
    · simp only [hf, ↓reduceIte] at h ⊢
      exact h
    · simp only [hf, Bool.false_eq_true, ↓reduceIte, List.filterMap_nil] at h ⊢
      exact h

theorem tableEffect_plain (l : Limits) (at_ : Time) (st : WorkflowRouting) (f : TableEffect)
    (hk : f.kind ≠ "work_point") : tableEffect l at_ st f = { st with effects := st.effects ++ [ofTable f] } := by
  simp [tableEffect, hk]

theorem fold_plain (l : Limits) (at_ : Time) : ∀ (fs : List TableEffect) (st : WorkflowRouting),
    (∀ f ∈ fs, f.kind ≠ "work_point") →
    fs.foldl (tableEffect l at_) st = { st with effects := st.effects ++ fs.map ofTable }
  | [], st, _ => by simp
  | f :: fs, st, h => by
    rw [List.foldl_cons, tableEffect_plain l at_ st f (h f List.mem_cons_self),
      fold_plain l at_ fs _ fun g hg => h g (List.mem_cons_of_mem _ hg)]
    simp

/-- The runner's table events the route takes: its point events (`workflow.go`, `table`: "the
runner gives the table only point events"). -/
abbrev RunnerSends (e : TableEvent) : Prop := e.kind = "point"

/-- The route of a runner's table event: the table's step, then, where it reached a work point, the
core's step there and the owner check. -/
theorem table_cases (l : Limits) (st : WorkflowRouting) (e : TableEvent) :
    (¬ RunnerSends e ∧ table l st e = st) ∨
    (RunnerSends e ∧ (∀ a ∈ (stepTable l st.s.table e).2, a.kind ≠ "work_point") ∧
      table l st e = { s := { st.s with table := (stepTable l st.s.table e).1 },
                       effects := st.effects ++ (stepTable l st.s.table e).2.map ofTable }) ∨
    (∃ x, e.kind = "point" ∧ e.point = pointWork ∧ find? e.ref st.s.table.entries = some x ∧
      x.workPoint ≤ e.at_ ∧ x.workDue = false ∧
      stepTable l st.s.table e =
        emit { st.s.table with entries := put e.ref { x with workDue := true } st.s.table.entries } []
          { kind := "work_point", ref := e.ref } ∧
      table l st e = give l (pointRoute l { st with s := { st.s with table := (stepTable l st.s.table e).1 } }
        e.at_ e.ref) (ownerCheckEvent e.at_ e.ref)) := by
  unfold table
  by_cases hs : RunnerSends e
  · rw [ite_eq_left hs]
    by_cases hw : ∃ a ∈ (stepTable l st.s.table e).2, a.kind = "work_point"
    · obtain ⟨a, ha, hk⟩ := hw
      obtain ⟨hkp, hp, -, x, hx, hat, hdue, heq⟩ := work_point_from l st.s.table e a ha hk
      refine Or.inr (Or.inr ⟨x, hkp, hp, hx, hat, hdue, heq, ?_⟩)
      dsimp only
      rw [heq]
      simp only [emit, List.nil_append, List.foldl_cons, List.foldl_nil]
      rw [tableEffect, ite_eq_left rfl]
      exact workPoint_route l _ e.at_ e.ref
    · have hw' : ∀ a ∈ (stepTable l st.s.table e).2, a.kind ≠ "work_point" := fun a ha hk => hw ⟨a, ha, hk⟩
      refine Or.inr (Or.inl ⟨hs, hw', ?_⟩)
      dsimp only
      rw [fold_plain l e.at_ _ _ hw']
  · exact Or.inl ⟨hs, by rw [ite_eq_right hs]⟩

theorem reachesWork_iff (t : Table) (e : TableEvent) :
    reachesWork t e = true ↔ e.kind = "point" ∧ e.point = pointWork ∧
      ∃ x, find? e.ref t.entries = some x ∧ x.workPoint ≤ e.at_ ∧ x.workDue = false := by
  unfold reachesWork
  cases hx : find? e.ref t.entries with
  | none => simp
  | some x => simp [and_assoc]

/-- A point event that reaches an entry's work point is answered `work_point`. -/
theorem reaches_work_point (l : Limits) (t : Table) (e : TableEvent) (h : reachesWork t e = true) :
    ∃ a ∈ (stepTable l t e).2, a.kind = "work_point" := by
  obtain ⟨hk, hpw, x, hx, hat, hdue⟩ := (reachesWork_iff t e).1 h
  have heq : stepPoint t e.at_ e.ref e.point =
      emit { t with entries := put e.ref { x with workDue := true } t.entries } []
        { kind := "work_point", ref := e.ref } := by
    unfold stepPoint; rw [hx]; exact ite_eq_left ⟨hpw, hat, hdue⟩
  exact ⟨{ id := t.lastEffect + 1, kind := "work_point", ref := e.ref },
    by rw [stepTable_point l _ _ hk, heq]; simp [emit], rfl⟩

/-! ## The routed step's table events -/

theorem c5Event_some {at_ : Time} {f : Workflow.Effect} {ev : TableEvent} (h : c5Event at_ f = some ev) :
    (f.kind = Workflow.EffectOpen ∧ ev = openEvent at_ f.open) ∨
    (f.kind = Workflow.EffectClose ∧ ev = closeEvent at_ f.close) ∨
    (f.kind = Workflow.EffectMoot ∧ ev = mootEvent at_ f.moot) := by
  unfold c5Event at h
  split at h
  · exact Or.inl ⟨by assumption, (Option.some.inj h).symm⟩
  · split at h
    · exact Or.inr (Or.inl ⟨by assumption, (Option.some.inj h).symm⟩)
    · split at h
      · exact Or.inr (Or.inr ⟨by assumption, (Option.some.inj h).symm⟩)
      · cases h

theorem mem_coreAnswer {s : WorkflowState} {e : WorkflowEvent} {f : Workflow.Effect}
    (hf : f ∈ coreAnswer s e) :
    e.part = partWorkflow ∧
      f ∈ (Workflow.step (s.issues.getD (issueIndex s.issues e.issue).1 default) e.workflow).2 := by
  unfold coreAnswer at hf
  split at hf
  · rename_i h
    exact ⟨h.1, hf⟩
  · simp at hf

theorem partTable_ne : partTable ≠ partWorkflow := by decide

/-- A step of the workflow core: the table runs the C5 events of the core's answer. -/
theorem route_workflow (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (hp : e.part = partWorkflow) :
    Follows l ⟨s, []⟩ ⟨(stepWorkflow l s e).1, (stepWorkflow l s e).2⟩
      ((coreAnswer s e).filterMap (c5Event e.workflow.«at»)) := by
  have h := core_follows l ⟨s, []⟩ e.issue e.workflow
  simp only [stepWorkflow, hp, ↓reduceIte]
  unfold coreAnswer
  simp only [hp, true_and]
  cases hf : (issueIndex s.issues e.issue).2
  · simp only [hf, Bool.false_eq_true, ↓reduceIte] at h ⊢
    exact h
  · simp only [hf, ↓reduceIte] at h ⊢
    exact h

/-- A runner's table event. -/
theorem route_table (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (hp : e.part = partTable) :
    (stepWorkflow l s e) = ((table l ⟨s, []⟩ e.table).s, (table l ⟨s, []⟩ e.table).effects) := by
  simp only [stepWorkflow, hp, partTable_ne, ↓reduceIte]

theorem route_other (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (h1 : e.part ≠ partWorkflow)
    (h2 : e.part ≠ partTable) : stepWorkflow l s e = (s, []) := by
  simp only [stepWorkflow, h1, h2, ↓reduceIte]

theorem answer_workflow {s : WorkflowState} {e : WorkflowEvent} (hp : e.part = partWorkflow) :
    answer s e = coreAnswer s e ∧ answerAt e = e.workflow.«at» := by
  simp [answer, answerAt, answeredEvent, hp]

theorem answer_point {s : WorkflowState} {e : WorkflowEvent} (hp : e.part = partTable)
    (hr : reachesWork s.table e.table = true) :
    answer s e = pointAnswer s e.table.at_ e.table.ref ∧ answerAt e = e.table.at_ := by
  refine ⟨by simp [answer, hp, hr, partTable_ne], ?_⟩
  simp [answerAt, answeredEvent, hp, partTable_ne, Workflow.NewWorkPoint]

theorem answer_none {s : WorkflowState} {e : WorkflowEvent} (hp : e.part ≠ partWorkflow)
    (hr : ¬ (e.part = partTable ∧ reachesWork s.table e.table = true)) : answer s e = [] := by
  simp only [answer, hp, ↓reduceIte, hr]

/-- A nonempty answer of the core is `Workflow.step` of the issue it answers, which `s` holds, for
the event the route gives it. -/
theorem answer_eq {s : WorkflowState} {e : WorkflowEvent} {g : Workflow.Effect} (hg : g ∈ answer s e) :
    answers s e = true ∧ (issueIndex s.issues (answeredIssue e)).2 = true ∧
      answer s e = (Workflow.step (s.issues.getD (issueIndex s.issues (answeredIssue e)).1 default)
        (answeredEvent e)).2 := by
  by_cases hp : e.part = partWorkflow
  · have ha := (answer_workflow (s := s) hp).1
    rw [ha] at hg ⊢
    unfold coreAnswer at hg ⊢
    split at hg
    · rename_i h
      refine ⟨by simp [answers, hp], by simpa [answeredIssue, hp] using h.2, ?_⟩
      rw [ite_eq_left h]
      simp [answeredIssue, answeredEvent, hp]
    · simp at hg
  · by_cases hr : e.part = partTable ∧ reachesWork s.table e.table = true
    · have ha := (answer_point (s := s) hr.1 hr.2).1
      rw [ha] at hg ⊢
      unfold pointAnswer at hg ⊢
      cases hpi : pointIssue e.table.ref with
      | none => rw [hpi] at hg; simp at hg
      | some issue =>
        rw [hpi] at hg
        by_cases hfound : (issueIndex s.issues issue).2 = true
        · refine ⟨by simp [answers, hr.1, hr.2], by simpa [answeredIssue, hp, hpi] using hfound, ?_⟩
          simp [hfound, answeredIssue, answeredEvent, hp, hpi]
        · simp [hfound] at hg
    · rw [answer_none hp hr] at hg; simp at hg

/-- An effect of the core's answer is an effect of `Workflow.step` of the issue it answers, for the
event the route gives it. -/
theorem mem_answer {s : WorkflowState} {e : WorkflowEvent} {f : Workflow.Effect} (hf : f ∈ answer s e) :
    answers s e = true ∧
      f ∈ (Workflow.step (s.issues.getD (issueIndex s.issues (answeredIssue e)).1 default)
        (answeredEvent e)).2 := by
  obtain ⟨h1, -, h3⟩ := answer_eq hf
  exact ⟨h1, h3 ▸ hf⟩

theorem answer_found {s : WorkflowState} {e : WorkflowEvent} {f : Workflow.Effect} (hf : f ∈ answer s e) :
    (issueIndex s.issues (answeredIssue e)).2 = true :=
  (answer_eq hf).2.1

/-- Each routed step is a run of the table: the runner's own event first, where it is one; then the
C5 events of the core's answer, at the runner time of the core's step; then, where the runner's
point event reached a work point, the owner check. -/
theorem route_split (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    ∃ pre post, Follows l ⟨s, []⟩ ⟨(stepWorkflow l s e).1, (stepWorkflow l s e).2⟩
        (pre ++ (answer s e).filterMap (c5Event (answerAt e)) ++ post) ∧
      (∀ ev ∈ pre, e.part = partTable ∧ ev = e.table ∧ RunnerSends ev) ∧
      (∀ ev ∈ post, e.part = partTable ∧ ev.kind = "owner_check") := by
  by_cases hw : e.part = partWorkflow
  · obtain ⟨ha, hat⟩ := answer_workflow (s := s) hw
    refine ⟨[], [], ?_, fun ev hev => by simp at hev, fun ev hev => by simp at hev⟩
    rw [ha, hat]
    simpa using route_workflow l s e hw
  by_cases ht : e.part = partTable
  · rw [route_table l s e ht]
    rcases table_cases l ⟨s, []⟩ e.table with ⟨hn, h⟩ | ⟨hs, hnw, h⟩ |
        ⟨x, hkp, hpw, hx, hat, hdue, heq, h⟩
    · have hr : ¬ (e.part = partTable ∧ reachesWork s.table e.table = true) := fun hr =>
        hn ((reachesWork_iff _ _).1 hr.2).1
      rw [answer_none hw hr, h]
      exact ⟨[], [], ⟨rfl, fun f hf => Or.inl hf⟩, fun ev hev => by simp at hev,
        fun ev hev => by simp at hev⟩
    · have hr : ¬ (e.part = partTable ∧ reachesWork s.table e.table = true) := fun hr => by
        obtain ⟨a, ha, hk⟩ := reaches_work_point l s.table e.table hr.2
        exact hnw a ha hk
      rw [answer_none hw hr, h]
      refine ⟨[e.table], [], ⟨by simp [routeRun], fun f hf => ?_⟩,
        fun ev hev => ⟨ht, by simpa using hev, by rw [List.mem_singleton.mp hev]; exact hs⟩,
        fun ev hev => by simp at hev⟩
      simp only [List.nil_append, List.mem_map] at hf
      obtain ⟨a, ha, rfl⟩ := hf
      exact Or.inr (Or.inr ⟨rfl, s.table, e.table, by simp, ha⟩)
    · have hr : reachesWork s.table e.table = true :=
        (reachesWork_iff _ _).2 ⟨hkp, hpw, x, hx, hat, hdue⟩
      obtain ⟨ha, hat'⟩ := answer_point ht hr
      rw [ha, hat', h]
      have h1 : Follows l ⟨s, []⟩ ⟨{ s with table := (stepTable l s.table e.table).1 }, []⟩ [e.table] :=
        ⟨rfl, fun f hf => by simp at hf⟩
      have h2 := pointRoute_follows l ⟨{ s with table := (stepTable l s.table e.table).1 }, []⟩ e.table.at_
        e.table.ref
      have h3 := follows_trans (follows_trans h1 h2) (give_follows l _ (ownerCheckEvent e.table.at_ e.table.ref))
      refine ⟨[e.table], [ownerCheckEvent e.table.at_ e.table.ref], ?_,
        fun ev hev => ⟨ht, by simpa using hev, by rw [List.mem_singleton.mp hev]; exact hkp⟩,
        fun ev hev => ⟨ht, by rw [List.mem_singleton.mp hev]; rfl⟩⟩
      simpa [pointAnswer] using h3
  · have hr : ¬ (e.part = partTable ∧ reachesWork s.table e.table = true) := fun hr => ht hr.1
    rw [answer_none hw hr, route_other l s e hw ht]
    exact ⟨[], [], ⟨rfl, fun f hf => Or.inl hf⟩, fun ev hev => by simp at hev, fun ev hev => by simp at hev⟩

/-- Each routed step is a run of the table through the events C5 allows: a C5 event of the core's
answer, the runner's point event, or an owner check. -/
theorem route_follows (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    ∃ evs, Follows l ⟨s, []⟩ ⟨(stepWorkflow l s e).1, (stepWorkflow l s e).2⟩ evs ∧
      ∀ ev ∈ evs, (answers s e = true ∧ ∃ f ∈ answer s e, c5Event (answerAt e) f = some ev) ∨
        (e.part = partTable ∧ ev = e.table ∧ RunnerSends ev) ∨
        (e.part = partTable ∧ ev.kind = "owner_check") := by
  obtain ⟨pre, post, hF, hpre, hpost⟩ := route_split l s e
  refine ⟨_, hF, fun ev hev => ?_⟩
  simp only [List.mem_append] at hev
  rcases hev with (hev | hev) | hev
  · exact Or.inr (Or.inl (hpre ev hev))
  · obtain ⟨f, hf, hc⟩ := List.mem_filterMap.mp hev
    exact Or.inl ⟨(mem_answer hf).1, f, hf, hc⟩
  · exact Or.inr (Or.inr (hpost ev hev))

theorem workflow_keeps_inv (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (h : Inv s.table) :
    Inv (stepWorkflow l s e).1.table := by
  obtain ⟨evs, hF, -⟩ := route_follows l s e
  have := hF.1
  simp only at this
  rw [this]
  exact run_inv l evs _ h

/-! ## The route, event by event -/

/-- `st'` is `st` after the table events `evs`, event by event: its table is `st`'s run through
them; it keeps `st`'s effects; each effect it adds is the core's, or the table's answer to event `k`
at the table before event `k`; and it holds each table answer of each event but `work_point`, which
the route gives the core. -/
def Traced (l : Limits) (st st' : WorkflowRouting) (evs : List TableEvent) : Prop :=
  st'.s.table = routeRun l st.s.table evs ∧
  (∀ f ∈ st.effects, f ∈ st'.effects) ∧
  (∀ f ∈ st'.effects, f ∈ st.effects ∨ f.part = partWorkflow ∨
    f.part = partTable ∧ ∃ k ev, evs[k]? = some ev ∧
      f.table ∈ (stepTable l (routeRun l st.s.table (evs.take k)) ev).2) ∧
  (∀ k ev, evs[k]? = some ev → ∀ a ∈ (stepTable l (routeRun l st.s.table (evs.take k)) ev).2,
    a.kind ≠ "work_point" → ofTable a ∈ st'.effects)

theorem idx_left {e1 e2 : List TableEvent} {k : Nat} {ev : TableEvent} (hk : e1[k]? = some ev) :
    (e1 ++ e2)[k]? = some ev ∧ (e1 ++ e2).take k = e1.take k := by
  have hlt : k < e1.length := (List.getElem?_eq_some_iff.mp hk).1
  exact ⟨by rw [List.getElem?_append_left hlt]; exact hk,
    List.take_append_of_le_length (Nat.le_of_lt hlt)⟩

theorem idx_right {e1 e2 : List TableEvent} {k : Nat} {ev : TableEvent} (hk : e2[k]? = some ev) :
    (e1 ++ e2)[e1.length + k]? = some ev ∧ (e1 ++ e2).take (e1.length + k) = e1 ++ e2.take k := by
  refine ⟨?_, List.take_length_add_append k⟩
  rw [List.getElem?_append_right (Nat.le_add_right _ _), Nat.add_sub_cancel_left]
  exact hk

theorem idx_split {e1 e2 : List TableEvent} {k : Nat} {ev : TableEvent}
    (hk : (e1 ++ e2)[k]? = some ev) :
    (e1[k]? = some ev ∧ (e1 ++ e2).take k = e1.take k) ∨
    ∃ k2, k = e1.length + k2 ∧ e2[k2]? = some ev ∧ (e1 ++ e2).take k = e1 ++ e2.take k2 := by
  by_cases hlt : k < e1.length
  · rw [List.getElem?_append_left hlt] at hk
    exact Or.inl ⟨hk, List.take_append_of_le_length (Nat.le_of_lt hlt)⟩
  · obtain ⟨k2, rfl⟩ : ∃ k2, k = e1.length + k2 := ⟨k - e1.length, by omega⟩
    rw [List.getElem?_append_right (Nat.le_add_right _ _), Nat.add_sub_cancel_left] at hk
    exact Or.inr ⟨k2, rfl, hk, List.take_length_add_append k2⟩

theorem traced_trans {l : Limits} {a b c : WorkflowRouting} {e1 e2 : List TableEvent}
    (h1 : Traced l a b e1) (h2 : Traced l b c e2) : Traced l a c (e1 ++ e2) := by
  obtain ⟨t1, m1, o1, i1⟩ := h1
  obtain ⟨t2, m2, o2, i2⟩ := h2
  refine ⟨by rw [t2, t1, routeRun_append], fun f hf => m2 f (m1 f hf), fun f hf => ?_,
    fun k ev hk a ha hw => ?_⟩
  · rcases o2 f hf with hb | hw | ⟨hp, k, ev, hk, ha⟩
    · rcases o1 f hb with ha' | hw | ⟨hp, k, ev, hk, ha⟩
      · exact Or.inl ha'
      · exact Or.inr (Or.inl hw)
      · obtain ⟨hk', ht⟩ := idx_left (e2 := e2) hk
        exact Or.inr (Or.inr ⟨hp, k, ev, hk', by rw [ht]; exact ha⟩)
    · exact Or.inr (Or.inl hw)
    · obtain ⟨hk', ht⟩ := idx_right (e1 := e1) hk
      refine Or.inr (Or.inr ⟨hp, e1.length + k, ev, hk', ?_⟩)
      rw [ht, routeRun_append, ← t1]
      exact ha
  · rcases idx_split hk with ⟨hk1, ht⟩ | ⟨k2, rfl, hk2, ht⟩
    · rw [ht] at ha
      exact m2 _ (i1 k ev hk1 a ha hw)
    · rw [ht, routeRun_append, ← t1] at ha
      exact i2 k2 ev hk2 a ha hw

theorem traced_refl (l : Limits) (st : WorkflowRouting) : Traced l st st [] :=
  ⟨rfl, fun _ h => h, fun f hf => Or.inl hf, fun k ev hk => by simp at hk⟩

theorem give_traced (l : Limits) (st : WorkflowRouting) (e : TableEvent) :
    Traced l st (give l st e) [e] := by
  refine ⟨rfl, fun f hf => List.mem_append_left _ hf, fun f hf => ?_, fun k ev hk a ha _ => ?_⟩
  · simp only [give, List.mem_append, List.mem_map] at hf
    rcases hf with hf | ⟨a, ha, rfl⟩
    · exact Or.inl hf
    · exact Or.inr (Or.inr ⟨rfl, 0, e, rfl, ha⟩)
  · cases k with
    | zero =>
      simp only [List.getElem?_cons_zero, Option.some.injEq] at hk
      subst hk
      exact List.mem_append_right _ (List.mem_map_of_mem ha)
    | succ k => simp at hk

theorem coreEffect_traced (l : Limits) (issue : String) (at_ : Time) (st : WorkflowRouting)
    (f : Workflow.Effect) : Traced l st (coreEffect l issue at_ st f) (c5Event at_ f).toList := by
  unfold coreEffect c5Event
  split
  · exact give_traced l st _
  · split
    · exact give_traced l st _
    · split
      · exact give_traced l st _
      · refine ⟨rfl, fun g hg => List.mem_append_left _ hg, fun g hg => ?_,
          fun k ev hk => by simp at hk⟩
        simp only [List.mem_append, List.mem_singleton] at hg
        rcases hg with hg | rfl
        · exact Or.inl hg
        · exact Or.inr (Or.inl rfl)

theorem fold_traced (l : Limits) (issue : String) (at_ : Time) : ∀ (effs : List Workflow.Effect)
    (st : WorkflowRouting), Traced l st (effs.foldl (coreEffect l issue at_) st)
      (effs.filterMap (c5Event at_))
  | [], st => traced_refl l st
  | f :: fs, st => by
    have h := traced_trans (coreEffect_traced l issue at_ st f) (fold_traced l issue at_ fs _)
    rw [List.foldl_cons, List.filterMap_cons]
    cases hc : c5Event at_ f with
    | none => simpa [hc] using h
    | some ev => simpa [hc] using h

theorem core_traced (l : Limits) (st : WorkflowRouting) (issue : String) (ev : Workflow.Event) :
    Traced l st (core l st issue ev)
      (if (issueIndex st.s.issues issue).2 = true then
        (Workflow.step (st.s.issues.getD (issueIndex st.s.issues issue).1 default) ev).2.filterMap
          (c5Event ev.«at»)
       else []) := by
  unfold core
  rcases hi : issueIndex st.s.issues issue with ⟨i, found⟩
  cases found
  · simp only [Bool.not_false, Bool.false_eq_true, ↓reduceIte]
    exact traced_refl l st
  · simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    exact fold_traced l issue ev.«at» _ _

theorem pointRoute_traced (l : Limits) (st : WorkflowRouting) (at_ : Time) (ref : ID) :
    Traced l st (pointRoute l st at_ ref) ((pointAnswer st.s at_ ref).filterMap (c5Event at_)) := by
  unfold pointRoute pointAnswer
  cases pointIssue ref with
  | none => exact traced_refl l st
  | some issue =>
    have h := core_traced l st issue (Workflow.NewWorkPoint at_ ref.kind ref.subject ref.episode)
    by_cases hf : (issueIndex st.s.issues issue).2 = true
    · simp only [hf, ↓reduceIte] at h ⊢
      exact h
    · simp only [hf, Bool.false_eq_true, ↓reduceIte, List.filterMap_nil] at h ⊢
      exact h

/-- Each routed step, event by event: the runner's own event first, where it is one; then the C5
events of the core's answer at the runner time of the core's step; then, where the runner's point
event reached a work point, the owner check. The runner's event is a work point's, or the core
answered nothing and no owner check follows. -/
theorem route_traced (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    ∃ pre post, Traced l ⟨s, []⟩ ⟨(stepWorkflow l s e).1, (stepWorkflow l s e).2⟩
        (pre ++ (answer s e).filterMap (c5Event (answerAt e)) ++ post) ∧
      (∀ ev ∈ pre, e.part = partTable ∧ ev = e.table ∧ RunnerSends ev) ∧
      (∀ ev ∈ post, e.part = partTable ∧ ev.kind = "owner_check") ∧
      ((∀ ev ∈ pre, ev.point = pointWork) ∨ (answer s e = [] ∧ post = [])) := by
  by_cases hw : e.part = partWorkflow
  · obtain ⟨ha, hat⟩ := answer_workflow (s := s) hw
    refine ⟨[], [], ?_, fun ev hev => by simp at hev, fun ev hev => by simp at hev,
      Or.inl fun ev hev => by simp at hev⟩
    have h := core_traced l ⟨s, []⟩ e.issue e.workflow
    simp only [stepWorkflow, hw, ↓reduceIte]
    rw [ha, hat]
    unfold coreAnswer
    simp only [hw, true_and, List.nil_append, List.append_nil]
    cases hf : (issueIndex s.issues e.issue).2
    · simp only [hf, Bool.false_eq_true, ↓reduceIte] at h ⊢
      exact h
    · simp only [hf, ↓reduceIte] at h ⊢
      exact h
  by_cases ht : e.part = partTable
  · rw [route_table l s e ht]
    rcases table_cases l ⟨s, []⟩ e.table with ⟨hn, h⟩ | ⟨hs, hnw, h⟩ |
        ⟨x, hkp, hpw, hx, hat, hdue, heq, h⟩
    · have hr : ¬ (e.part = partTable ∧ reachesWork s.table e.table = true) := fun hr =>
        hn ((reachesWork_iff _ _).1 hr.2).1
      rw [answer_none hw hr, h]
      exact ⟨[], [], traced_refl l _, fun ev hev => by simp at hev, fun ev hev => by simp at hev,
        Or.inl fun ev hev => by simp at hev⟩
    · have hr : ¬ (e.part = partTable ∧ reachesWork s.table e.table = true) := fun hr => by
        obtain ⟨a, ha, hk⟩ := reaches_work_point l s.table e.table hr.2
        exact hnw a ha hk
      rw [answer_none hw hr, h]
      refine ⟨[e.table], [], ⟨by simp [routeRun], fun f hf => by simp at hf, fun f hf => ?_,
          fun k ev hk a ha _ => ?_⟩,
        fun ev hev => ⟨ht, by simpa using hev, by rw [List.mem_singleton.mp hev]; exact hs⟩,
        fun ev hev => by simp at hev, Or.inr ⟨rfl, rfl⟩⟩
      · simp only [List.nil_append, List.mem_map] at hf
        obtain ⟨a, ha, rfl⟩ := hf
        exact Or.inr (Or.inr ⟨rfl, 0, e.table, by simp, ha⟩)
      · simp only [List.filterMap_nil, List.append_nil] at hk
        cases k with
        | zero =>
          simp only [List.getElem?_cons_zero, Option.some.injEq] at hk
          subst hk
          simp only [List.nil_append]
          exact List.mem_map_of_mem (by simpa [routeRun] using ha)
        | succ k => simp at hk
    · have hr : reachesWork s.table e.table = true :=
        (reachesWork_iff _ _).2 ⟨hkp, hpw, x, hx, hat, hdue⟩
      obtain ⟨ha, hat'⟩ := answer_point ht hr
      rw [ha, hat', h]
      have h1 : Traced l ⟨s, []⟩ ⟨{ s with table := (stepTable l s.table e.table).1 }, []⟩
          [e.table] := by
        refine ⟨by simp [routeRun], fun f hf => by simp at hf, fun f hf => by simp at hf,
          fun k ev hk a ha hw => ?_⟩
        cases k with
        | zero =>
          simp only [List.getElem?_cons_zero, Option.some.injEq] at hk
          subst hk
          simp only [List.take_zero, routeRun] at ha
          simp only at heq
          rw [heq] at ha
          simp only [emit, List.nil_append, List.mem_singleton] at ha
          exact absurd (by rw [ha]) hw
        | succ k => simp at hk
      have h2 := pointRoute_traced l ⟨{ s with table := (stepTable l s.table e.table).1 }, []⟩
        e.table.at_ e.table.ref
      have h3 := traced_trans (traced_trans h1 h2)
        (give_traced l _ (ownerCheckEvent e.table.at_ e.table.ref))
      refine ⟨[e.table], [ownerCheckEvent e.table.at_ e.table.ref], ?_,
        fun ev hev => ⟨ht, by simpa using hev, by rw [List.mem_singleton.mp hev]; exact hkp⟩,
        fun ev hev => ⟨ht, by rw [List.mem_singleton.mp hev]; rfl⟩,
        Or.inl fun ev hev => by rw [List.mem_singleton.mp hev]; exact hpw⟩
      simpa [pointAnswer] using h3
  · have hr : ¬ (e.part = partTable ∧ reachesWork s.table e.table = true) := fun hr => ht hr.1
    rw [answer_none hw hr, route_other l s e hw ht]
    exact ⟨[], [], traced_refl l _, fun ev hev => by simp at hev, fun ev hev => by simp at hev,
      Or.inl fun ev hev => by simp at hev⟩

/-- Each event of a routed step, by its source: the runner's own event, a C5 event of the core's
answer, or an owner check. -/
theorem route_event {s : WorkflowState} {e : WorkflowEvent} {pre post : List TableEvent}
    (hpre : ∀ ev ∈ pre, e.part = partTable ∧ ev = e.table ∧ RunnerSends ev)
    (hpost : ∀ ev ∈ post, e.part = partTable ∧ ev.kind = "owner_check") {ev : TableEvent}
    (hev : ev ∈ pre ++ (answer s e).filterMap (c5Event (answerAt e)) ++ post) :
    (e.part = partTable ∧ ev = e.table ∧ RunnerSends ev) ∨
      (∃ g ∈ answer s e, c5Event (answerAt e) g = some ev) ∨
      (e.part = partTable ∧ ev.kind = "owner_check") := by
  simp only [List.mem_append] at hev
  rcases hev with (hev | hev) | hev
  · exact Or.inl (hpre ev hev)
  · exact Or.inr (Or.inl (List.mem_filterMap.mp hev))
  · exact Or.inr (Or.inr (hpost ev hev))

theorem routeRun_split (l : Limits) (t : Table) (evs : List TableEvent) (k : Nat) (ev : TableEvent)
    (hk : evs[k]? = some ev) :
    routeRun l t evs = routeRun l (stepTable l (routeRun l t (evs.take k)) ev).1 (evs.drop (k + 1)) := by
  conv => lhs; rw [← List.take_append_drop (k + 1) evs]
  rw [routeRun_append, List.take_add_one, hk, Option.toList_some, routeRun_append_single]

/-! ## What each table event answers -/

theorem stepPoint_kinds (t : Table) (at_ : Time) (id : ID) (p : String) (a : TableEffect)
    (ha : a ∈ (stepPoint t at_ id p).2) :
    a.kind = "work_point" ∨ a.kind = "issue_alert" ∨ a.kind = "outage_join" := by
  unfold stepPoint at ha
  split at ha
  · split at ha
    · simp only [emit, List.nil_append, List.mem_singleton] at ha; rw [ha]; exact Or.inl rfl
    · split at ha
      · simp only [emit, List.nil_append, List.mem_singleton] at ha; rw [ha]
        exact Or.inr (Or.inl rfl)
      · split at ha
        · simp only [emitOutage, List.nil_append, List.mem_singleton] at ha; rw [ha]
          exact Or.inr (Or.inr rfl)
        · simp at ha
  · simp at ha

/-- What an Open, a Close or a Moot answers: a point request, an `outage_end`, or a refusal. -/
def C5Answer (k : String) : Prop :=
  k = "ask_point" ∨ k = "refuse_open" ∨ k = "outage_end" ∨ k = "refuse_end" ∨ k = "refuse_moot" ∨
    k = "refuse_close"

instance (k : String) : Decidable (C5Answer k) := by unfold C5Answer; infer_instance

theorem c5_answer_kind (l : Limits) (t : Table) (ev : TableEvent) (a : TableEffect)
    (hk : ev.kind = "open" ∨ ev.kind = "close" ∨ ev.kind = "moot")
    (ha : a ∈ (stepTable l t ev).2) : C5Answer a.kind := by
  rcases step_cases l t ev with h | ⟨_, h⟩ | ⟨id, x, _, _, h⟩ | ⟨id, _, _, h⟩ | ⟨hkp, _⟩ |
      ⟨hko, _⟩ | ⟨_, _, h⟩ | ⟨_, _, h⟩
  · rw [h] at ha; simp at ha
  · rw [h] at ha
    rcases stepOpen_cases l t ev.at_ ev.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ | ⟨_, _, _, _, _, heff⟩
    · rw [h'] at ha; simp at ha
    · rw [h'] at ha
      simp only [emit, List.nil_append, List.mem_singleton] at ha
      rw [ha]; exact Or.inr (Or.inl rfl)
    · rw [heff] at ha
      simp only [List.mem_cons, List.not_mem_nil, or_false] at ha
      rcases ha with ha | ha | ha <;> (rw [ha]; exact Or.inl rfl)
  · rw [h] at ha; rw [prune_effects t id x a ha]; exact Or.inr (Or.inr (Or.inl rfl))
  · rw [h] at ha
    rcases stepUnheld_cases t id with ⟨_, h'⟩ | ⟨_, h'⟩ <;> rw [h'] at ha
    · simp at ha
    · simp only [emit, List.nil_append, List.mem_singleton] at ha
      rw [ha]; exact Or.inr (Or.inr (Or.inr (Or.inl rfl)))
  · rcases hk with h1 | h1 | h1 <;> rw [h1] at hkp <;> exact absurd hkp (by decide)
  · rcases hk with h1 | h1 | h1 <;> rw [h1] at hko <;> exact absurd hko (by decide)
  · rw [h] at ha
    simp only [emit, List.nil_append, List.mem_singleton] at ha
    rw [ha]; exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl rfl))))
  · rw [h] at ha
    simp only [emit, List.nil_append, List.mem_singleton] at ha
    rw [ha]; exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr rfl))))

theorem c5Event_kind {at_ : Time} {g : Workflow.Effect} {ev : TableEvent} (h : c5Event at_ g = some ev) :
    ev.kind = "open" ∨ ev.kind = "close" ∨ ev.kind = "moot" := by
  rcases c5Event_some h with ⟨-, rfl⟩ | ⟨-, rfl⟩ | ⟨-, rfl⟩
  · exact Or.inl rfl
  · exact Or.inr (Or.inl rfl)
  · exact Or.inr (Or.inr rfl)

/-- An owner check answers only `owner_notice`. -/
theorem ownerCheck_kind (l : Limits) (t : Table) (ev : TableEvent) (a : TableEffect)
    (hk : ev.kind = "owner_check") (ha : a ∈ (stepTable l t ev).2) : a.kind = "owner_notice" := by
  have hs : stepTable l t ev = stepOwnerCheck t ev.ref := by simp [stepTable, hk]
  rw [hs] at ha
  rcases stepOwnerCheck_shape t ev.ref with h' | ⟨x, _, _, h'⟩ <;> rw [h'] at ha
  · simp at ha
  · simp only [emit, List.nil_append, List.mem_singleton] at ha
    rw [ha]

/-- Only a valid Open above its Highest asks for a point: at one of the three points of the entry
it makes. -/
theorem ask_point_from (l : Limits) (t : Table) (ev : TableEvent) (a : TableEffect)
    (ha : a ∈ (stepTable l t ev).2) (hk : a.kind = "ask_point") :
    ev.kind = "open" ∧ a.ref = openID ev.open_ ∧
      ((a.point = pointWork ∧ a.at_ = (newEntry l ev.at_ (workOf l ev.at_ ev.open_) ev.open_).workPoint) ∨
       (a.point = pointAlert ∧
         a.at_ = (newEntry l ev.at_ (workOf l ev.at_ ev.open_) ev.open_).alertPoint) ∨
       (a.point = pointOutage ∧
         a.at_ = (newEntry l ev.at_ (workOf l ev.at_ ev.open_) ev.open_).outagePoint)) := by
  rcases step_cases l t ev with h | ⟨hko, h⟩ | ⟨id, x, _, _, h⟩ | ⟨id, _, _, h⟩ | ⟨_, h⟩ | ⟨_, h⟩ |
      ⟨_, _, h⟩ | ⟨_, _, h⟩ <;>
    rw [h] at ha
  · simp at ha
  · rcases stepOpen_cases l t ev.at_ ev.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ | ⟨_, _, _, _, _, heff⟩
    · rw [h'] at ha; simp at ha
    · rw [h'] at ha
      simp only [emit, List.nil_append, List.mem_singleton] at ha
      rw [ha] at hk; simp at hk
    · rw [heff] at ha
      simp only [List.mem_cons, List.not_mem_nil, or_false] at ha
      rcases ha with rfl | rfl | rfl
      · exact ⟨hko, rfl, Or.inl ⟨rfl, rfl⟩⟩
      · exact ⟨hko, rfl, Or.inr (Or.inl ⟨rfl, rfl⟩)⟩
      · exact ⟨hko, rfl, Or.inr (Or.inr ⟨rfl, rfl⟩)⟩
  · rw [prune_effects t id x a ha] at hk; simp at hk
  · rcases stepUnheld_cases t id with ⟨_, h'⟩ | ⟨_, h'⟩ <;> rw [h'] at ha
    · simp at ha
    · simp only [emit, List.nil_append, List.mem_singleton] at ha
      rw [ha] at hk; simp at hk
  · exact absurd hk (stepPoint_effects t ev.at_ ev.ref ev.point a ha).1
  · rcases stepOwnerCheck_shape t ev.ref with h' | ⟨x, _, _, h'⟩ <;> rw [h'] at ha
    · simp at ha
    · simp only [emit, List.nil_append, List.mem_singleton] at ha
      rw [ha] at hk; simp at hk
  · simp only [emit, List.nil_append, List.mem_singleton] at ha
    rw [ha] at hk; simp at hk
  · simp only [emit, List.nil_append, List.mem_singleton] at ha
    rw [ha] at hk; simp at hk

/-- A valid Open above its Highest asks for each of the three points of the entry it makes. -/
theorem stepOpen_asks (l : Limits) (t : Table) (ev : TableEvent) (hk : ev.kind = "open")
    (habove : above t.highest (openID ev.open_) = true) (hvalid : OpenValid l ev.open_) :
    ∀ p ∈ [(pointWork, (newEntry l ev.at_ (workOf l ev.at_ ev.open_) ev.open_).workPoint),
        (pointAlert, (newEntry l ev.at_ (workOf l ev.at_ ev.open_) ev.open_).alertPoint),
        (pointOutage, (newEntry l ev.at_ (workOf l ev.at_ ev.open_) ev.open_).outagePoint)],
      ∃ a ∈ (stepTable l t ev).2, a.kind = "ask_point" ∧ a.ref = openID ev.open_ ∧
        a.point = p.1 ∧ a.at_ = p.2 := by
  rw [stepTable_open l t ev hk]
  rcases stepOpen_cases l t ev.at_ ev.open_ with ⟨h, -⟩ | ⟨-, h, -⟩ | ⟨-, -, -, -, -, heff⟩
  · rw [habove] at h; cases h
  · exact absurd hvalid h
  · rw [heff]
    intro p hp
    simp only [List.mem_cons, List.not_mem_nil, or_false] at hp
    rcases hp with rfl | rfl | rfl
    · exact ⟨_, List.mem_cons_self, rfl, rfl, rfl, rfl⟩
    · exact ⟨_, List.mem_cons_of_mem _ List.mem_cons_self, rfl, rfl, rfl, rfl⟩
    · exact ⟨_, List.mem_cons_of_mem _ (List.mem_cons_of_mem _ List.mem_cons_self), rfl, rfl, rfl, rfl⟩

/-- Each table answer by the kind of event: an Open, Close or Moot answers a point
request, an `outage_end` or a refusal; a point event answers its point's act; an owner check
answers `owner_notice`. -/
theorem effect_cases (l : Limits) (t : Table) (ev : TableEvent) (a : TableEffect)
    (ha : a ∈ (stepTable l t ev).2) :
    (ev.kind ≠ "point" ∧ ev.kind ≠ "owner_check" ∧ C5Answer a.kind) ∨
    (ev.kind = "point" ∧ a ∈ (stepPoint t ev.at_ ev.ref ev.point).2) ∨
    (ev.kind = "owner_check" ∧ a.kind = "owner_notice") := by
  rcases step_cases l t ev with h | ⟨hko, h⟩ | ⟨id, x, _, hp, h⟩ | ⟨id, _, he, h⟩ | ⟨hkp, h⟩ |
      ⟨hkc, h⟩ | ⟨hkm, _, h⟩ | ⟨hkc, _, h⟩
  · rw [h] at ha; simp at ha
  · have hc := c5_answer_kind l t ev a (Or.inl hko) ha
    rw [hko]; exact Or.inl ⟨by decide, by decide, hc⟩
  · have hk3 : ev.kind ≠ "point" ∧ ev.kind ≠ "owner_check" := by
      rcases hp with ⟨h1, -⟩ | ⟨h1, -⟩ <;> rw [h1] <;> exact ⟨by decide, by decide⟩
    rw [h] at ha
    exact Or.inl ⟨hk3.1, hk3.2, by rw [prune_effects t id x a ha]; exact Or.inr (Or.inr (Or.inl rfl))⟩
  · have hk2 : ev.kind = "close" ∨ ev.kind = "moot" := by
      rcases he with ⟨h1, -⟩ | ⟨h1, -⟩
      · exact Or.inl h1
      · exact Or.inr h1
    have hc := c5_answer_kind l t ev a (Or.inr hk2) ha
    rcases hk2 with h1 | h1 <;> rw [h1] <;> exact Or.inl ⟨by decide, by decide, hc⟩
  · rw [h] at ha; exact Or.inr (Or.inl ⟨hkp, ha⟩)
  · exact Or.inr (Or.inr ⟨hkc, ownerCheck_kind l t ev a hkc ha⟩)
  · have hc := c5_answer_kind l t ev a (Or.inr (Or.inr hkm)) ha
    rw [hkm]; exact Or.inl ⟨by decide, by decide, hc⟩
  · have hc := c5_answer_kind l t ev a (Or.inr (Or.inl hkc)) ha
    rw [hkc]; exact Or.inl ⟨by decide, by decide, hc⟩

/-- Only a point event of an entry's alert point, at or after it, of an entry not yet alerted,
answers `issue_alert`, and it names no recipient. -/
theorem issue_alert_from (l : Limits) (t : Table) (ev : TableEvent) (a : TableEffect)
    (ha : a ∈ (stepTable l t ev).2) (hk : a.kind = "issue_alert") :
    ev.kind = "point" ∧ ev.point = pointAlert ∧ a.ref = ev.ref ∧ a.to = "" ∧
      ∃ x, find? ev.ref t.entries = some x ∧ x.alertPoint ≤ ev.at_ ∧ x.alerted = false := by
  rcases effect_cases l t ev a ha with ⟨-, -, hc⟩ | ⟨hkp, ha⟩ | ⟨-, ho⟩
  · rw [hk] at hc; exact absurd hc (by decide)
  · refine ⟨hkp, ?_⟩
    unfold stepPoint at ha
    split at ha
    · rename_i x hx
      split at ha
      · simp only [emit, List.nil_append, List.mem_singleton] at ha; rw [ha] at hk; simp at hk
      · split at ha
        · rename_i hc
          simp only [emit, List.nil_append, List.mem_singleton] at ha
          rw [ha]
          exact ⟨hc.1, rfl, rfl, x, hx, hc.2.1, hc.2.2⟩
        · split at ha
          · simp only [emitOutage, List.nil_append, List.mem_singleton] at ha; rw [ha] at hk; simp at hk
          · simp at ha
    · simp at ha
  · rw [hk] at ho; exact absurd ho (by decide)

/-- Only a point event of an entry's outage point, at or after it, while the entry is in no item,
answers `outage_join`: with the item the step leaves open, never 0. -/
theorem outage_join_from (l : Limits) (t : Table) (ev : TableEvent) (a : TableEffect)
    (ha : a ∈ (stepTable l t ev).2) (hk : a.kind = "outage_join") :
    ev.kind = "point" ∧ ev.point = pointOutage ∧ a.ref = ev.ref ∧ a.item ≠ 0 ∧
      a.item = (stepTable l t ev).1.outage.item ∧
      ∃ x, find? ev.ref t.entries = some x ∧ x.outagePoint ≤ ev.at_ ∧ x.outage = 0 := by
  rcases effect_cases l t ev a ha with ⟨-, -, hc⟩ | ⟨hkp, ha'⟩ | ⟨-, ho⟩
  · rw [hk] at hc; exact absurd hc (by decide)
  · have key : ∃ x, find? ev.ref t.entries = some x ∧ ev.point = pointOutage ∧
        x.outagePoint ≤ ev.at_ ∧ x.outage = 0 := by
      unfold stepPoint at ha'
      split at ha'
      · rename_i x hx
        split at ha'
        · simp only [emit, List.nil_append, List.mem_singleton] at ha'; rw [ha'] at hk; simp at hk
        · split at ha'
          · simp only [emit, List.nil_append, List.mem_singleton] at ha'; rw [ha'] at hk; simp at hk
          · split at ha'
            · rename_i hc
              exact ⟨x, hx, hc.1, hc.2.1, hc.2.2⟩
            · simp at ha'
      · simp at ha'
    obtain ⟨x, hx, hp, hat, h0⟩ := key
    obtain ⟨k, hk0, hitem, heff⟩ := effects_emitted.2.2.2.1 l t ev x hkp hp hx h0 hat
    rw [heff, List.mem_singleton] at ha
    subst ha
    exact ⟨hkp, hp, rfl, hk0, hitem.symm, x, hx, hat, h0⟩
  · rw [hk] at ho; exact absurd ho (by decide)

/-- Each entry of `t` in an item is in the open item and one of its members: `OutageInv`'s first
clause, which every step that joins no entry keeps. -/
def InItem (t : Table) : Prop :=
  ∀ x ∈ t.entries, x.outage ≠ 0 → x.outage = t.outage.item ∧ x.id ∈ t.outage.members

/-- Each member of the outage row is the identity of an entry of `t` in an item: the members are
the issue's own. -/
def MembersIn (t : Table) : Prop :=
  ∀ m ∈ t.outage.members, ∃ z ∈ t.entries, z.id = m ∧ z.outage ≠ 0

theorem removeAll_id {id : ID} {y : Entry} : ∀ {es : List Entry}, y ∈ removeAll id es → y.id ≠ id
  | [], h => by simp [removeAll] at h
  | e :: es, h => by
    unfold removeAll at h
    split at h
    · exact removeAll_id h
    · rename_i hne
      rcases List.mem_cons.mp h with rfl | h
      · exact hne
      · exact removeAll_id h

/-- What a prune of `id`'s entries, `x` the first, writes: the entries without `id`'s; the row as it
was where `x` joined no item; else the members without `id`, and the open item kept, or, where that
leaves it no member, closed by an `outage_end` of it. -/
theorem prune_cases (t : Table) (id : ID) (x : Entry) :
    (prune t id x).1.entries = removeAll id t.entries ∧ (prune t id x).1.highest = t.highest ∧
    (prune t id x).1.lastEffect = t.lastEffect ∧
    (prune t id x).1.outage.lastItem = t.outage.lastItem ∧
    ((x.outage = 0 ∧ (prune t id x).1.outage = t.outage ∧ (prune t id x).2 = []) ∨
     (x.outage ≠ 0 ∧ (prune t id x).1.outage.members = t.outage.members.filter (· != id) ∧
       (((t.outage.item = 0 ∨ t.outage.members.filter (· != id) ≠ []) ∧
           (prune t id x).1.outage.item = t.outage.item ∧ (prune t id x).2 = []) ∨
         (t.outage.item ≠ 0 ∧ t.outage.members.filter (· != id) = [] ∧
           (prune t id x).1.outage.item = 0 ∧
           (prune t id x).2 =
             [{ id := t.outage.lastEffect + 1, kind := "outage_end", item := t.outage.item }])))) := by
  unfold prune
  dsimp only
  by_cases h0 : x.outage = 0
  · rw [ite_eq_left h0]; exact ⟨rfl, rfl, rfl, rfl, Or.inl ⟨h0, rfl, rfl⟩⟩
  · rw [ite_eq_right h0]
    by_cases hk : t.outage.item = 0 ∨ t.outage.members.filter (· != id) ≠ []
    · rw [ite_eq_left hk]; exact ⟨rfl, rfl, rfl, rfl, Or.inr ⟨h0, rfl, Or.inl ⟨hk, rfl, rfl⟩⟩⟩
    · rw [ite_eq_right hk]
      simp only [not_or, ne_eq, Decidable.not_not] at hk
      exact ⟨rfl, rfl, rfl, rfl, Or.inr ⟨h0, rfl, Or.inr ⟨hk.1, hk.2, rfl, rfl⟩⟩⟩

/-- What an `outage_end` answers: only the end of an entry by a permitted end, where it had joined
an item and its leaving leaves the open item no member; it names that item, which the step closes
with no member, and where each entry in an item is a member, no entry is left in it. -/
theorem outage_end_from (l : Limits) (t : Table) (ev : TableEvent) (a : TableEffect)
    (ha : a ∈ (stepTable l t ev).2) (hk : a.kind = "outage_end") :
    ev.kind ≠ "point" ∧ a.item = t.outage.item ∧ t.outage.item ≠ 0 ∧
      (stepTable l t ev).1.outage.item = 0 ∧ (stepTable l t ev).1.outage.members = [] ∧
      (InItem t → ∀ y ∈ (stepTable l t ev).1.entries, y.outage ≠ t.outage.item) := by
  rcases step_cases l t ev with h | ⟨_, h⟩ | ⟨id, x, _, hp, h⟩ | ⟨id, _, _, h⟩ | ⟨_, h⟩ | ⟨_, h⟩ |
      ⟨_, _, h⟩ | ⟨_, _, h⟩ <;>
    rw [h] at ha ⊢
  · simp at ha
  · rcases stepOpen_cases l t ev.at_ ev.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ | ⟨_, _, _, _, _, heff⟩
    · rw [h'] at ha; simp at ha
    · rw [h'] at ha
      simp only [emit, List.nil_append, List.mem_singleton] at ha
      rw [ha] at hk; simp at hk
    · rw [heff] at ha
      simp only [List.mem_cons, List.not_mem_nil, or_false] at ha
      rcases ha with ha | ha | ha <;> (rw [ha] at hk; simp at hk)
  · have hk3 : ev.kind ≠ "point" := by
      rcases hp with ⟨h1, -⟩ | ⟨h1, -⟩ <;> rw [h1] <;> decide
    obtain ⟨hent, -, -, -, hc⟩ := prune_cases t id x
    rcases hc with ⟨-, -, h2⟩ | ⟨-, hmems, ⟨-, -, h2⟩ | ⟨h0, hnil, hitem, h2⟩⟩
    · rw [h2] at ha; simp at ha
    · rw [h2] at ha; simp at ha
    · rw [h2, List.mem_singleton] at ha
      subst ha
      refine ⟨hk3, rfl, h0, hitem, by rw [hmems, hnil], fun hi y hy hyo => ?_⟩
      rw [hent] at hy
      have hy0 : y.outage ≠ 0 := by rw [hyo]; exact h0
      have hm : y.id ∈ t.outage.members.filter (· != id) :=
        List.mem_filter.mpr ⟨(hi y (mem_removeAll hy) hy0).2, by simpa using removeAll_id hy⟩
      rw [hnil] at hm
      simp at hm
  · rcases stepUnheld_cases t id with ⟨_, h'⟩ | ⟨_, h'⟩ <;> rw [h'] at ha
    · simp at ha
    · simp only [emit, List.nil_append, List.mem_singleton] at ha
      rw [ha] at hk; simp at hk
  · rcases stepPoint_kinds t ev.at_ ev.ref ev.point a ha with h1 | h1 | h1 <;>
      (rw [hk] at h1; exact absurd h1 (by decide))
  · rcases stepOwnerCheck_shape t ev.ref with h' | ⟨x, _, _, h'⟩ <;> rw [h'] at ha
    · simp at ha
    · simp only [emit, List.nil_append, List.mem_singleton] at ha
      rw [ha] at hk; simp at hk
  · simp only [emit, List.nil_append, List.mem_singleton] at ha
    rw [ha] at hk; simp at hk
  · simp only [emit, List.nil_append, List.mem_singleton] at ha
    rw [ha] at hk; simp at hk

/-! ## The outage item through a run -/

/-- A table event that joins no entry to an outage item: anything but a point event of an outage
point. -/
def NoJoin (ev : TableEvent) : Prop := ev.kind ≠ "point" ∨ ev.point ≠ pointOutage

/-- A point event of a point that is not the outage point leaves the outage row, and puts an entry
of the same identity and item in place of the one it marks. -/
theorem stepPoint_noJoin (t : Table) (at_ : Time) (id : ID) (p : String) (hp : p ≠ pointOutage) :
    (stepPoint t at_ id p).1.outage = t.outage ∧
    ∀ y ∈ (stepPoint t at_ id p).1.entries, ∃ z ∈ t.entries, z.id = y.id ∧ z.outage = y.outage := by
  unfold stepPoint
  split
  · rename_i x hx
    split
    · refine ⟨rfl, fun y hy => ?_⟩
      simp only [emit_entries] at hy
      rcases mem_put hy with rfl | hy
      · exact ⟨x, find?_mem hx, rfl, rfl⟩
      · exact ⟨y, hy, rfl, rfl⟩
    · split
      · refine ⟨rfl, fun y hy => ?_⟩
        simp only [emit_entries] at hy
        rcases mem_put hy with rfl | hy
        · exact ⟨x, find?_mem hx, rfl, rfl⟩
        · exact ⟨y, hy, rfl, rfl⟩
      · split
        · rename_i h; exact absurd h.1 hp
        · exact ⟨rfl, fun y hy => ⟨y, hy, rfl, rfl⟩⟩
  · exact ⟨rfl, fun y hy => ⟨y, hy, rfl, rfl⟩⟩

/-- What a step that joins no entry does: each entry after it is in no item, or in the item of an
entry of its identity before it; and the outage row stays, or a prune of an entry in an item takes
its identity out of the members and keeps the open item or closes it with no member. -/
theorem noJoin_step (l : Limits) (t : Table) (ev : TableEvent) (hj : NoJoin ev) :
    (∀ y ∈ (stepTable l t ev).1.entries,
      y.outage = 0 ∨ ∃ z ∈ t.entries, z.id = y.id ∧ z.outage = y.outage) ∧
    ((stepTable l t ev).1.outage = t.outage ∨
      ∃ id x, find? id t.entries = some x ∧ x.outage ≠ 0 ∧
        (∀ y ∈ (stepTable l t ev).1.entries, y.id ≠ id) ∧
        (stepTable l t ev).1.outage.members = t.outage.members.filter (· != id) ∧
        ((stepTable l t ev).1.outage.item = t.outage.item ∨
          ((stepTable l t ev).1.outage.item = 0 ∧ (stepTable l t ev).1.outage.members = []))) := by
  rcases step_cases l t ev with h | ⟨_, h⟩ | ⟨id, x, hx, _, h⟩ | ⟨id, _, _, h⟩ | ⟨hkp, h⟩ | ⟨_, h⟩ |
      ⟨_, _, h⟩ | ⟨_, _, h⟩ <;> rw [h]
  · exact ⟨fun y hy => Or.inr ⟨y, hy, rfl, rfl⟩, Or.inl rfl⟩
  · rcases stepOpen_cases l t ev.at_ ev.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ | ⟨_, _, hent, _, hout, _⟩
    · rw [h']; exact ⟨fun y hy => Or.inr ⟨y, hy, rfl, rfl⟩, Or.inl rfl⟩
    · rw [h']; exact ⟨fun y hy => Or.inr ⟨y, hy, rfl, rfl⟩, Or.inl rfl⟩
    · refine ⟨fun y hy => ?_, Or.inl hout⟩
      rw [hent] at hy
      rcases List.mem_append.mp hy with hy | hy
      · exact Or.inr ⟨y, hy, rfl, rfl⟩
      · rw [List.mem_singleton.mp hy]; exact Or.inl rfl
  · obtain ⟨hent, -, -, -, hc⟩ := prune_cases t id x
    refine ⟨fun y hy => ?_, ?_⟩
    · rw [hent] at hy; exact Or.inr ⟨y, mem_removeAll hy, rfl, rfl⟩
    · have hids : ∀ y ∈ (prune t id x).1.entries, y.id ≠ id := fun y hy => by
        rw [hent] at hy; exact removeAll_id hy
      rcases hc with ⟨-, hrow, -⟩ | ⟨h0, hmems, ⟨-, hitem, -⟩ | ⟨-, hnil, hitem, -⟩⟩
      · exact Or.inl hrow
      · exact Or.inr ⟨id, x, hx, h0, hids, hmems, Or.inl hitem⟩
      · exact Or.inr ⟨id, x, hx, h0, hids, hmems, Or.inr ⟨hitem, by rw [hmems, hnil]⟩⟩
  · obtain ⟨he, -, ho⟩ := stepUnheld_fst t id
    exact ⟨fun y hy => by rw [he] at hy; exact Or.inr ⟨y, hy, rfl, rfl⟩, Or.inl ho⟩
  · have hp : ev.point ≠ pointOutage := hj.resolve_left (fun h => h hkp)
    obtain ⟨ho, hy⟩ := stepPoint_noJoin t ev.at_ ev.ref ev.point hp
    exact ⟨fun y hm => Or.inr (hy y hm), Or.inl ho⟩
  · rcases stepOwnerCheck_shape t ev.ref with h' | ⟨x, hx, _, h'⟩ <;> rw [h']
    · exact ⟨fun y hy => Or.inr ⟨y, hy, rfl, rfl⟩, Or.inl rfl⟩
    · refine ⟨fun y hy => ?_, Or.inl rfl⟩
      simp only [emit_entries] at hy
      rcases mem_put hy with rfl | hy
      · exact Or.inr ⟨x, find?_mem hx, rfl, rfl⟩
      · exact Or.inr ⟨y, hy, rfl, rfl⟩
  · exact ⟨fun y hy => Or.inr ⟨y, hy, rfl, rfl⟩, Or.inl rfl⟩
  · exact ⟨fun y hy => Or.inr ⟨y, hy, rfl, rfl⟩, Or.inl rfl⟩

/-- Through events that join no entry, an item that is closed, with no member and no entry, stays
so. -/
theorem noJoin_run (l : Limits) (k : Int64) (hk : k ≠ 0) : ∀ (evs : List TableEvent) (t : Table),
    (∀ ev ∈ evs, NoJoin ev) → t.outage.item = 0 → t.outage.members = [] →
    (∀ y ∈ t.entries, y.outage ≠ k) →
    (routeRun l t evs).outage.item = 0 ∧ (routeRun l t evs).outage.members = [] ∧
      ∀ y ∈ (routeRun l t evs).entries, y.outage ≠ k
  | [], _, _, h0, hm, hy => ⟨h0, hm, hy⟩
  | ev :: es, t, hj, h0, hm, hy => by
    obtain ⟨hent, hrow⟩ := noJoin_step l t ev (hj ev List.mem_cons_self)
    have hrow' : (stepTable l t ev).1.outage.item = 0 ∧ (stepTable l t ev).1.outage.members = [] := by
      rcases hrow with ho | ⟨id, x, -, -, -, hmems, hitem⟩
      · rw [ho]; exact ⟨h0, hm⟩
      · rw [hm, List.filter_nil] at hmems
        rcases hitem with hi | ⟨hi, -⟩
        · rw [hi]; exact ⟨h0, hmems⟩
        · exact ⟨hi, hmems⟩
    refine noJoin_run l k hk es _ (fun e he => hj e (List.mem_cons_of_mem _ he)) hrow'.1 hrow'.2 ?_
    intro y hy' hyk
    rcases hent y hy' with h | ⟨z, hz, -, hzy⟩
    · rw [h] at hyk; exact hk hyk.symm
    · exact hy z hz (hzy.trans hyk)

/-- Through events that join no entry, the open item stays open or closes. -/
theorem noJoin_run_outage (l : Limits) : ∀ (evs : List TableEvent) (t : Table),
    (∀ ev ∈ evs, NoJoin ev) →
    (routeRun l t evs).outage.item = t.outage.item ∨ (routeRun l t evs).outage.item = 0
  | [], _, _ => Or.inl rfl
  | ev :: es, t, hj => by
    have ih := noJoin_run_outage l es (stepTable l t ev).1
      (fun e he => hj e (List.mem_cons_of_mem _ he))
    have hstep : (stepTable l t ev).1.outage.item = t.outage.item ∨
        (stepTable l t ev).1.outage.item = 0 := by
      rcases (noJoin_step l t ev (hj ev List.mem_cons_self)).2 with ho | ⟨-, -, -, -, -, -, hi | ⟨hi, -⟩⟩
      · exact Or.inl (by rw [ho])
      · exact Or.inl hi
      · exact Or.inr hi
    rcases hstep with ho | ho
    · rw [ho] at ih; exact ih
    · rw [ho] at ih; exact Or.inr (ih.elim id id)

/-- A step that joins no entry keeps each entry in an item in the open item and a member. -/
theorem inItem_noJoin (l : Limits) (t : Table) (ev : TableEvent) (hj : NoJoin ev) (h : InItem t) :
    InItem (stepTable l t ev).1 := by
  obtain ⟨hent, hrow⟩ := noJoin_step l t ev hj
  intro y hy hy0
  rcases hent y hy with h0 | ⟨z, hz, hzid, hzo⟩
  · exact absurd h0 hy0
  · obtain ⟨hitem, hmem⟩ := h z hz (by rw [hzo]; exact hy0)
    rw [hzo] at hitem
    rw [hzid] at hmem
    rcases hrow with ho | ⟨id, x, -, -, hids, hmems, hi⟩
    · rw [ho]; exact ⟨hitem, hmem⟩
    · have hf : y.id ∈ t.outage.members.filter (· != id) :=
        List.mem_filter.mpr ⟨hmem, by simpa using hids y hy⟩
      rw [← hmems] at hf
      rcases hi with hi | ⟨-, hnil⟩
      · rw [hi]; exact ⟨hitem, hf⟩
      · rw [hnil] at hf; simp at hf

theorem inItem_run (l : Limits) : ∀ (evs : List TableEvent) (t : Table), (∀ ev ∈ evs, NoJoin ev) →
    InItem t → InItem (routeRun l t evs)
  | [], _, _, h => h
  | ev :: es, t, hj, h => inItem_run l es _ (fun e he => hj e (List.mem_cons_of_mem _ he))
      (inItem_noJoin l t ev (hj ev List.mem_cons_self) h)

theorem find?_of_mem {y : Entry} : ∀ {es : List Entry}, (es.map Entry.id).Nodup → y ∈ es →
    find? y.id es = some y
  | [], _, h => by simp at h
  | e :: es, hn, h => by
    unfold find?
    rcases List.mem_cons.mp h with rfl | h
    · simp
    · have hne : ¬ e.id = y.id := by
        intro heq
        simp only [List.map_cons, List.nodup_cons, List.mem_map] at hn
        exact hn.1 ⟨y, h, heq.symm⟩
      simp only [hne, ↓reduceIte]
      exact find?_of_mem (List.nodup_cons.mp hn).2 h

/-- A put of an entry's mark, with its identity and item, keeps an entry of each identity and item
the entries held. -/
theorem put_keeps {r : ID} {x x' : Entry} {es : List Entry} (hx : find? r es = some x)
    (hid : x'.id = x.id) (hout : x'.outage = x.outage) :
    ∀ z ∈ es, ∃ z' ∈ put r x' es, z'.id = z.id ∧ z'.outage = z.outage := by
  intro z hz
  rcases mem_put_cases (x' := x') hz with h | h
  · exact ⟨z, h, rfl, rfl⟩
  · obtain rfl := Option.some.inj (hx.symm.trans h)
    exact ⟨x', mem_put_self hx, hid, hout⟩

/-- A step that joins no entry keeps each member the identity of an entry in an item. -/
theorem membersIn_noJoin (l : Limits) (t : Table) (ev : TableEvent) (hj : NoJoin ev) (hinv : Inv t)
    (h : MembersIn t) : MembersIn (stepTable l t ev).1 := by
  rcases step_cases l t ev with h' | ⟨_, h'⟩ | ⟨id, x, hx, _, h'⟩ | ⟨id, _, _, h'⟩ | ⟨hkp, h'⟩ |
      ⟨_, h'⟩ | ⟨_, _, h'⟩ | ⟨_, _, h'⟩ <;> rw [h']
  · exact h
  · rcases stepOpen_cases l t ev.at_ ev.open_ with ⟨_, h2⟩ | ⟨_, _, h2⟩ | ⟨_, _, hent, _, hout, _⟩
    · rw [h2]; exact h
    · rw [h2]; exact h
    · intro m hm
      rw [hout] at hm
      obtain ⟨z, hz, hzm, hz0⟩ := h m hm
      exact ⟨z, by rw [hent]; exact List.mem_append_left _ hz, hzm, hz0⟩
  · obtain ⟨hent, -, -, -, hc⟩ := prune_cases t id x
    intro m hm
    rw [hent]
    rcases hc with ⟨hx0, hrow, -⟩ | ⟨-, hmems, -⟩
    · rw [hrow] at hm
      obtain ⟨z, hz, hzm, hz0⟩ := h m hm
      refine ⟨z, mem_removeAll_of hz fun hzid => hz0 ?_, hzm, hz0⟩
      have hfz := find?_of_mem hinv.1 hz
      rw [hzid, hx] at hfz
      rw [← Option.some.inj hfz]
      exact hx0
    · rw [hmems] at hm
      obtain ⟨hm1, hm2⟩ := List.mem_filter.mp hm
      obtain ⟨z, hz, hzm, hz0⟩ := h m hm1
      exact ⟨z, mem_removeAll_of hz (by rw [hzm]; simpa using hm2), hzm, hz0⟩
  · rcases stepUnheld_cases t id with ⟨_, h2⟩ | ⟨_, h2⟩ <;> rw [h2] <;> exact h
  · have hp : ev.point ≠ pointOutage := hj.resolve_left (fun h => h hkp)
    unfold stepPoint
    split
    · rename_i x hx
      split
      · intro m hm
        obtain ⟨z, hz, hzm, hz0⟩ := h m hm
        obtain ⟨z', hz', hid, ho⟩ := put_keeps hx (x' := { x with workDue := true }) rfl rfl z hz
        exact ⟨z', hz', hid.trans hzm, by rw [ho]; exact hz0⟩
      · split
        · intro m hm
          obtain ⟨z, hz, hzm, hz0⟩ := h m hm
          obtain ⟨z', hz', hid, ho⟩ := put_keeps hx (x' := { x with alerted := true }) rfl rfl z hz
          exact ⟨z', hz', hid.trans hzm, by rw [ho]; exact hz0⟩
        · split
          · rename_i hc; exact absurd hc.1 hp
          · exact h
    · exact h
  · rcases stepOwnerCheck_shape t ev.ref with h2 | ⟨x, hx, _, h2⟩ <;> rw [h2]
    · exact h
    · intro m hm
      obtain ⟨z, hz, hzm, hz0⟩ := h m hm
      obtain ⟨z', hz', hid, ho⟩ := put_keeps hx (x' := { x with ownerTold := true }) rfl rfl z hz
      exact ⟨z', hz', hid.trans hzm, by rw [ho]; exact hz0⟩
  · exact h
  · exact h

/-- A step that takes the last entry of the open item out of it answers `outage_end` for it, where
every member is an entry of the table in an item. -/
theorem last_leaves (l : Limits) (t : Table) (ev : TableEvent) (hinv : Inv t) (hi : InItem t)
    (hm : MembersIn t) (h0 : t.outage.item ≠ 0) (hin : ∃ y ∈ t.entries, y.outage = t.outage.item)
    (hout : ∀ y ∈ (stepTable l t ev).1.entries, y.outage ≠ t.outage.item) :
    ∃ a ∈ (stepTable l t ev).2, a.kind = "outage_end" ∧ a.item = t.outage.item := by
  obtain ⟨y, hy, hyo⟩ := hin
  have hfy := find?_of_mem hinv.1 hy
  have hy0 : y.outage ≠ 0 := by rw [hyo]; exact h0
  rcases kept_step l t ev y.id y hfy with ⟨y', hy', -, hkeep, -⟩ | ⟨-, hperm⟩
  · exact absurd ((hkeep hy0).trans hyo) (hout y' (find?_mem hy'))
  · rw [permitted_step l t ev y.id y hfy hperm] at hout ⊢
    obtain ⟨hent, -, -, -, hc⟩ := prune_cases t y.id y
    rcases hc with ⟨hx0, -, -⟩ | ⟨-, -, ⟨hkeep, -, -⟩ | ⟨-, -, -, h2⟩⟩
    · exact absurd hx0 hy0
    · exfalso
      rcases hkeep with hk0 | hne
      · exact h0 hk0
      · obtain ⟨m, hm'⟩ := List.exists_mem_of_ne_nil _ hne
        obtain ⟨hm1, hm2⟩ := List.mem_filter.mp hm'
        obtain ⟨z, hz, hzm, hz0⟩ := hm m hm1
        have hzr : z ∈ removeAll y.id t.entries := mem_removeAll_of hz (by rw [hzm]; simpa using hm2)
        rw [hent] at hout
        exact hout z hzr (hi z hz hz0).1
    · exact ⟨_, by rw [h2]; exact List.mem_singleton_self _, rfl, rfl⟩

/-- Where the open item has an entry before a run of events that join no entry and none after it,
some event of the run answers `outage_end` for it. -/
theorem end_reached (l : Limits) : ∀ (evs : List TableEvent) (t : Table), (∀ ev ∈ evs, NoJoin ev) →
    Inv t → InItem t → MembersIn t → t.outage.item ≠ 0 →
    (∃ y ∈ t.entries, y.outage = t.outage.item) →
    (∀ y ∈ (routeRun l t evs).entries, y.outage ≠ t.outage.item) →
    ∃ k ev, evs[k]? = some ev ∧ ∃ a ∈ (stepTable l (routeRun l t (evs.take k)) ev).2,
      a.kind = "outage_end" ∧ a.item = t.outage.item
  | [], _, _, _, _, _, _, hin, hout => by
    obtain ⟨y, hy, hyo⟩ := hin
    exact absurd hyo (hout y hy)
  | ev :: es, t, hj, hinv, hi, hm, h0, hin, hout => by
    have hj1 := hj ev List.mem_cons_self
    by_cases hin' : ∃ y ∈ (stepTable l t ev).1.entries, y.outage = t.outage.item
    · have hsame : (stepTable l t ev).1.outage.item = t.outage.item := by
        obtain ⟨y, hy, hyo⟩ := hin'
        exact (inItem_noJoin l t ev hj1 hi y hy (by rw [hyo]; exact h0)).1.symm.trans hyo
      obtain ⟨k, ev', hk, a, ha, hak, hai⟩ := end_reached l es (stepTable l t ev).1
        (fun e he => hj e (List.mem_cons_of_mem _ he)) (inv_step l t ev hinv)
        (inItem_noJoin l t ev hj1 hi) (membersIn_noJoin l t ev hj1 hinv hm)
        (by rw [hsame]; exact h0) (by rw [hsame]; exact hin') (by rw [hsame]; exact hout)
      exact ⟨k + 1, ev', by simpa using hk, a, by rw [List.take_succ_cons]; exact ha, hak,
        by rw [hai, hsame]⟩
    · have hnone : ∀ y ∈ (stepTable l t ev).1.entries, y.outage ≠ t.outage.item :=
        fun y hy hyo => hin' ⟨y, hy, hyo⟩
      obtain ⟨a, ha, hak, hai⟩ := last_leaves l t ev hinv hi hm h0 hin hnone
      exact ⟨0, ev, rfl, a, ha, hak, hai⟩

/-- Through events that join no entry, whether `m` is a member stays, where no entry of `m` is in
an item, which no such event changes. -/
theorem noJoin_run_member (l : Limits) (m : ID) : ∀ (evs : List TableEvent) (t : Table),
    (∀ ev ∈ evs, NoJoin ev) → (∀ y ∈ t.entries, y.id = m → y.outage = 0) →
    (m ∈ (routeRun l t evs).outage.members ↔ m ∈ t.outage.members)
  | [], _, _, _ => Iff.rfl
  | ev :: es, t, hj, hm => by
    obtain ⟨hent, hrow⟩ := noJoin_step l t ev (hj ev List.mem_cons_self)
    have hm' : ∀ y ∈ (stepTable l t ev).1.entries, y.id = m → y.outage = 0 := by
      intro y hy hym
      rcases hent y hy with h | ⟨z, hz, hzid, hzo⟩
      · exact h
      · rw [← hzo]; exact hm z hz (hzid.trans hym)
    have hstep : m ∈ (stepTable l t ev).1.outage.members ↔ m ∈ t.outage.members := by
      rcases hrow with ho | ⟨id, x, hx, hx0, -, hmems, -⟩
      · rw [ho]
      · rw [hmems, List.mem_filter]
        have hne : m ≠ id := by
          rintro rfl
          exact hx0 (hm x (find?_mem hx) (find?_id hx))
        simp [hne]
    exact (noJoin_run_member l m es _ (fun e he => hj e (List.mem_cons_of_mem _ he)) hm').trans hstep

/-! ## An entry through a run -/

/-- An entry a run makes was made at one event of it, an Open above its Highest, as the table's
`newEntry` of that Open, whose fixed fields it keeps. -/
theorem run_made_at (l : Limits) (id : ID) : ∀ (evs : List TableEvent) (t : Table) (x : Entry), Inv t →
    find? id (routeRun l t evs).entries = some x → find? id t.entries = none →
    ∃ k ev, evs[k]? = some ev ∧ ev.kind = "open" ∧ openID ev.open_ = id ∧
      above (routeRun l t (evs.take k)).highest (openID ev.open_) = true ∧
      OpenValid l ev.open_ ∧ x.fixed = (newEntry l ev.at_ (workOf l ev.at_ ev.open_) ev.open_).fixed
  | [], _, x, _, hx, hn => by simp only [routeRun] at hx; rw [hn] at hx; cases hx
  | e :: es, t, x, hinv, hx, hn => by
    change find? id (routeRun l (stepTable l t e).1 es).entries = some x at hx
    have hinv1 := inv_step l t e hinv
    cases h1 : find? id (stepTable l t e).1.entries with
    | none =>
      obtain ⟨k, ev, hk, h⟩ := run_made_at l id es _ x hinv1 hx h1
      refine ⟨k + 1, ev, by simpa using hk, ?_⟩
      rw [List.take_succ_cons]
      exact h
    | some y =>
      obtain ⟨hk, hid, -, -⟩ := created_step l t e id hn (by rw [h1]; simp)
      rcases step_shape l t e with h | ⟨-, habove, hvalid, hent, -⟩ | ⟨id0, x0, x0', hx0, hid0, h, -⟩ |
          ⟨id0, x0, hx0, -, h⟩
      · rw [h, hn] at h1; cases h1
      · rw [hent] at h1
        rcases find?_append_cases _ h1 with h2 | rfl
        · rw [hn] at h2; cases h2
        · rcases run_persist l id es _ _ hinv1 (by rw [hent]; exact h1) with ⟨x', hx', hfix⟩ |
              ⟨hg, -⟩
          · rw [hx] at hx'
            obtain rfl := Option.some.inj hx'
            exact ⟨0, e, rfl, hk, hid, habove, hvalid, hfix⟩
          · rw [hg.1] at hx; cases hx
      · rw [h] at h1
        by_cases hi : id0 = id
        · subst hi; rw [hn] at hx0; cases hx0
        · rw [find?_put_other hid0 hi, hn] at h1; cases h1
      · rw [h] at h1
        by_cases hi : id0 = id
        · subst hi; rw [find?_removeAll_same] at h1; cases h1
        · rw [find?_removeAll_other hi, hn] at h1; cases h1

/-- An entry of a run stays with its fixed fields and its outage item, or is gone after a permitted
end of it at one event, where it had those fixed fields. -/
theorem run_keep (l : Limits) (id : ID) : ∀ (evs : List TableEvent) (t : Table) (x : Entry), Inv t →
    find? id t.entries = some x →
    (∃ x', find? id (routeRun l t evs).entries = some x' ∧ x'.fixed = x.fixed ∧
      (x.outage ≠ 0 → x'.outage = x.outage)) ∨
    (Gone (routeRun l t evs) id ∧ ∃ k ev, evs[k]? = some ev ∧
      ∃ y, find? id (routeRun l t (evs.take k)).entries = some y ∧ y.fixed = x.fixed ∧
        PermittedEnd y ev)
  | [], _, x, _, hx => Or.inl ⟨x, hx, rfl, fun _ => rfl⟩
  | e :: es, t, x, hinv, hx => by
    rcases kept_step l t e id x hx with ⟨x1, hx1, hfix, hout, -⟩ | ⟨hn, hperm⟩
    · rcases run_keep l id es _ x1 (inv_step l t e hinv) hx1 with ⟨x', hx', hfix', hout'⟩ |
          ⟨hg, k, ev, hk, y, hy, hyf, hp⟩
      · exact Or.inl ⟨x', hx', hfix'.trans hfix,
          fun h0 => (hout' (by rw [hout h0]; exact h0)).trans (hout h0)⟩
      · refine Or.inr ⟨hg, k + 1, ev, by simpa using hk, y, ?_, hyf.trans hfix, hp⟩
        rw [List.take_succ_cons]
        exact hy
    · rcases persist_step l t e id x hinv hx with ⟨x', hx', -⟩ | hg
      · rw [hn] at hx'; cases hx'
      · exact Or.inr ⟨run_gone l id es _ hg, 0, e, rfl, x, hx, rfl, hperm⟩

/-! ## The theorems -/

/-- Closes the goal from `h`, an equation of two different kind words once the event constructor on
its left is unfolded. -/
macro "kind_contra " h:ident : tactic =>
  `(tactic| first
    | exact absurd $h (by decide)
    | simp [openEvent, closeEvent, mootEvent, ownerCheckEvent] at $h:ident)

theorem open_raises (l : Limits) (t : Table) (at_ : Time) (o : Core.Open) (hv : OpenValid l o) :
    ∃ h, highestOf o.kind o.subject (stepTable l t (openEvent at_ o)).1.highest = some h ∧ o.episode ≤ h := by
  rw [stepTable_open l t _ rfl]
  change ∃ h, highestOf o.kind o.subject (stepOpen l t at_ o).1.highest = some h ∧ o.episode ≤ h
  rcases stepOpen_cases l t at_ o with ⟨hna, h⟩ | ⟨_, hinv, _⟩ | ⟨_, _, _, hh, _⟩
  · rw [h]
    unfold above at hna
    cases hh : highestOf (openID o).kind (openID o).subject t.highest with
    | none => rw [hh] at hna; cases hna
    | some h =>
      rw [hh] at hna
      exact ⟨h, hh, Int64.not_lt.mp (of_decide_eq_false hna)⟩
  · exact absurd hv hinv
  · exact ⟨o.episode, by rw [hh]; exact highestOf_set_same _ _ _ _, Int64.le_rfl⟩

/-- Only an Open of a kind and subject changes their Highest. -/
theorem highest_step_other (l : Limits) (t : Table) (ev : TableEvent) (k s' : String)
    (h : ev.kind = "open" → ¬ (ev.open_.kind = k ∧ ev.open_.subject = s')) :
    highestOf k s' (stepTable l t ev).1.highest = highestOf k s' t.highest := by
  rcases step_cases l t ev with h1 | ⟨hko, h1⟩ | ⟨id, _, _, _, h1⟩ | ⟨id, _, _, h1⟩ | ⟨_, h1⟩ | ⟨_, h1⟩ |
      ⟨_, _, h1⟩ | ⟨_, _, h1⟩
  · rw [h1]
  · rw [h1]
    rcases stepOpen_cases l t ev.at_ ev.open_ with ⟨_, h2⟩ | ⟨_, _, h2⟩ | ⟨_, _, _, h2, _⟩
    · rw [h2]
    · rw [h2]; rfl
    · rw [h2]; exact highestOf_set_other (h hko) _
  · rw [h1, prune_highest]
  · rw [h1]; unfold stepUnheld; split <;> rfl
  · rw [h1, stepPoint_highest]
  · rw [h1, (stepOwnerCheck_fst t ev.ref).1]
  · rw [h1]; rfl
  · rw [h1]; rfl

theorem highest_run_other (l : Limits) (k s' : String) : ∀ (evs : List TableEvent) (t : Table),
    (∀ ev ∈ evs, ev.kind = "open" → ¬ (ev.open_.kind = k ∧ ev.open_.subject = s')) →
    highestOf k s' (routeRun l t evs).highest = highestOf k s' t.highest
  | [], _, _ => rfl
  | ev :: es, t, h => by
    change highestOf k s' (routeRun l (stepTable l t ev).1 es).highest = _
    rw [highest_run_other l k s' es _ fun ev' hev' => h ev' (List.mem_cons_of_mem _ hev'),
      highest_step_other l t ev k s' (h ev List.mem_cons_self)]

/-- A table with `Inv` holds no entry of an identity above its Highest. -/
theorem not_held_of_above (t : Table) (hinv : Inv t) (id : ID) (ha : above t.highest id = true) :
    find? id t.entries = none := by
  cases hx : find? id t.entries with
  | none => rfl
  | some y =>
    obtain ⟨h, hh, hle⟩ := hinv.2 y (find?_mem hx)
    rw [find?_id hx] at hh hle
    unfold above at ha
    rw [hh] at ha
    exact absurd (of_decide_eq_true ha) (Int64.not_lt.mpr hle)

/-- The work point R7 gives an Open of the workflow core, a step's or a held start's, at runner time
`at_`. -/
theorem core_workPointOf (l : Limits) {si : Workflow.State} {ev : Workflow.Event} {f : Workflow.Effect}
    (hf : f ∈ (Workflow.step si ev).2) (hk : f.kind = Workflow.EffectOpen) (at_ : Time) :
    WorkPointOf l f.open.kind at_ (workOf l at_ f.open) := by
  obtain ⟨hu, -, hb⟩ := core_open hf hk
  unfold workOf
  simp only [hu, ↓reduceIte]
  rcases hb with ⟨hkind, hbound⟩ | ⟨hkind, hbound⟩
  · exact Or.inl ⟨hkind, by rw [hbound, work_deliver]⟩
  · exact Or.inr ⟨hkind, by rw [hbound, work_start]⟩

/-- An entry with the fixed fields of the table's `newEntry` has R7's deadline and points. -/
theorem r7Points_of_fixed {l : Limits} {at_ w : Time} {o : Core.Open} {x : Entry}
    (h : x.fixed = (newEntry l at_ w o).fixed) : R7Points l x := by
  simp only [Entry.fixed, Prod.mk.injEq] at h
  obtain ⟨-, -, -, hw, hc, ho, hd⟩ := h
  refine ⟨?_, ?_, ?_⟩
  · rw [hd, hw]; rfl
  · rw [hc, hd]; rfl
  · rw [ho, hd]; rfl

theorem made_by_new (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (hinv : Inv s.table) (id : ID)
    (x : Entry) (hx : find? id (stepWorkflow l s e).1.table.entries = some x)
    (hn : find? id s.table.entries = none) :
    MadeBy l s e id x ∧ AsksPoints (stepWorkflow l s e).2 x := by
  obtain ⟨pre, post, hT, hpre, hpost, -⟩ := route_traced l s e
  have ht := hT.1
  simp only at ht
  rw [ht] at hx
  have hxid := find?_id hx
  obtain ⟨k, ev, hk, hko, hid, habove, hvalid, hfix⟩ := run_made_at l id _ _ x hinv hx hn
  rcases route_event hpre hpost (List.mem_of_getElem? hk) with ⟨-, rfl, hs⟩ | ⟨g, hg, hcg⟩ |
      ⟨-, hoc⟩
  · exact absurd (hko.symm.trans hs) (by decide)
  · rcases c5Event_some hcg with ⟨hgk, hevq⟩ | ⟨-, hevq⟩ | ⟨-, hevq⟩
    · have hstep := (mem_answer hg).2
      obtain ⟨-, hown, -⟩ := core_open hstep hgk
      have hat : ev.at_ = answerAt e := by rw [hevq]; rfl
      have hop : ev.open_ = g.open := by rw [hevq]; rfl
      have hf' := hfix
      simp only [Entry.fixed, Prod.mk.injEq] at hf'
      obtain ⟨-, hxo, hxc, hxw, hxcp, hxop, -⟩ := hf'
      refine ⟨⟨(mem_answer hg).1, by rw [hxc]; exact hat, by rw [hxo]; exact (congrArg _ hop).trans hown,
        ?_, r7Points_of_fixed hfix⟩, ?_⟩
      · rw [hxw]
        change WorkPointOf l id.kind (answerAt e) (workOf l ev.at_ ev.open_)
        rw [← hid, hop, hat]
        exact core_workPointOf l hstep hgk (answerAt e)
      · intro p hp
        have hp' : p ∈ [(pointWork, (newEntry l ev.at_ (workOf l ev.at_ ev.open_) ev.open_).workPoint),
            (pointAlert, (newEntry l ev.at_ (workOf l ev.at_ ev.open_) ev.open_).alertPoint),
            (pointOutage, (newEntry l ev.at_ (workOf l ev.at_ ev.open_) ev.open_).outagePoint)] := by
          rw [← hxw, ← hxcp, ← hxop]; exact hp
        obtain ⟨a, ha, hak, har, hap, hapt⟩ := stepOpen_asks l _ ev hko habove hvalid p hp'
        refine ⟨ofTable a, hT.2.2.2 k ev hk a ha (by rw [hak]; decide), rfl, hak, ?_, hap, hapt⟩
        show a.ref = x.id
        rw [har, hid, hxid]
    · rw [hevq] at hko; simp [closeEvent] at hko
    · rw [hevq] at hko; simp [mootEvent] at hko
  · rw [hko] at hoc; exact absurd hoc (by decide)

/-- A Close or Moot of the copy's core answer ends what it names as R7 permits. -/
theorem coreEnds_ended {s : WorkflowState} {e : WorkflowEvent} {id : ID} (h : CoreEnds s e id) :
    EndedByCore s e id := by
  obtain ⟨f, hf, hend⟩ := h
  have hstep := (mem_answer hf).2
  refine ⟨f, hf, ?_⟩
  rcases hend with ⟨hk, hid⟩ | ⟨hk, hid⟩
  · refine Or.inl ⟨hk, hid, ?_⟩
    have hknd : f.close.kind = id.kind := congrArg ID.kind hid
    rw [← hknd]
    exact (validOutcome_iff_r7 _ _).1 (core_close_valid hstep hk)
  · refine Or.inr ⟨hk, hid, ?_⟩
    obtain ⟨hstp, hstart⟩ := Workflow.workflow_moot_reason _ _ f hstep hk
    rcases Workflow.workflow_moot_kind _ _ f hstep hk with hkind | hkind
    · rcases hstp hkind with hb | hb | ⟨hb, -⟩ <;> rw [hb] <;> decide
    · rcases hstart hkind with hb | hb | hb | hb <;> rw [hb] <;> decide

theorem ended_coreEnds {s : WorkflowState} {e : WorkflowEvent} {id : ID} (h : EndedByCore s e id) :
    CoreEnds s e id := by
  obtain ⟨f, hf, ⟨hk, hid, -⟩ | ⟨hk, hid, -⟩⟩ := h
  · exact ⟨f, hf, Or.inl ⟨hk, hid⟩⟩
  · exact ⟨f, hf, Or.inr ⟨hk, hid⟩⟩

/-- What R7 permits the core's answer to end, the table ends: the C5 event of that Close or Moot
is a valid Close or a withdrawing Moot of it. -/
theorem ended_event {s : WorkflowState} {e : WorkflowEvent} {id : ID} (h : EndedByCore s e id) :
    ∃ g ∈ answer s e, ∃ ev, c5Event (answerAt e) g = some ev ∧
      ((ev.kind = "close" ∧ closeID ev.close = id ∧ validOutcome id.kind ev.close.outcome = true) ∨
        (ev.kind = "moot" ∧ mootID ev.moot = id ∧ withdrawing ev.moot.by_ = true)) := by
  obtain ⟨f, hf, ⟨hk, hid, hout⟩ | ⟨hk, hid, hw⟩⟩ := h
  · refine ⟨f, hf, closeEvent (answerAt e) f.close,
      by simp [c5Event, hk, show Workflow.EffectClose ≠ Workflow.EffectOpen by decide],
      Or.inl ⟨rfl, hid, ?_⟩⟩
    exact (validOutcome_iff_r7 _ _).2 hout
  · exact ⟨f, hf, mootEvent (answerAt e) f.moot,
      by simp [c5Event, hk, show Workflow.EffectMoot ≠ Workflow.EffectOpen by decide,
        show Workflow.EffectMoot ≠ Workflow.EffectClose by decide],
      Or.inr ⟨rfl, hid, (withdrawing_iff_leaf _).2 (workflowWithdrawal_leaf _ hw)⟩⟩

/-- An entry a run holds, or that is gone, is gone after a valid Close or a withdrawing Moot of it
in the run. -/
theorem run_end_gone (l : Limits) (t : Table) (id : ID) (x : Entry) (hinv : Inv t)
    (hx : find? id t.entries = some x) (pre post : List TableEvent) (ev : TableEvent)
    (hev : (ev.kind = "close" ∧ closeID ev.close = id ∧ validOutcome id.kind ev.close.outcome = true) ∨
      (ev.kind = "moot" ∧ mootID ev.moot = id ∧ withdrawing ev.moot.by_ = true)) :
    Gone (routeRun l t (pre ++ ev :: post)) id := by
  rw [routeRun_append]
  show Gone (routeRun l (stepTable l (routeRun l t pre) ev).1 post) id
  apply run_gone
  have hinv1 := run_inv l pre _ hinv
  rcases run_persist l id pre _ x hinv hx with ⟨y, hy, -⟩ | ⟨hg, -⟩
  · exact close_or_moot_gone l _ ev id y hinv1 hev hy
  · exact gone_step l _ ev id hg

/-- An Open the core answers above its Highest, and the only Open of its kind and subject in the
answer, makes its entry, which stays unless a Close or Moot of the same answer ends it. -/
theorem open_makes_entry (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (hinv : Inv s.table)
    (f : Workflow.Effect) (hf : f ∈ answer s e) (hk : f.kind = Workflow.EffectOpen)
    (habove : above s.table.highest (openID f.open) = true)
    (hone : (answer s e).countP (opensOf f.open.kind f.open.subject) = 1) :
    (∃ x, find? (openID f.open) (stepWorkflow l s e).1.table.entries = some x ∧
      MadeBy l s e (openID f.open) x) ∨ CoreEnds s e (openID f.open) := by
  have hstep := (mem_answer hf).2
  obtain ⟨pre0, post0, hF, hpre0, hpost0⟩ := route_split l s e
  obtain ⟨pre, post, hsplit⟩ := List.append_of_mem hf
  have hself : opensOf f.open.kind f.open.subject f = true := by simp [opensOf, hk]
  have hcount := hone
  rw [hsplit, List.countP_append, List.countP_cons_of_pos hself] at hcount
  have hpre : pre.countP (opensOf f.open.kind f.open.subject) = 0 := by omega
  rw [List.countP_eq_zero] at hpre
  have hc : c5Event (answerAt e) f = some (openEvent (answerAt e) f.open) := by
    simp [c5Event, hk]
  have ht := hF.1
  simp only at ht
  rw [hsplit, List.filterMap_append, List.filterMap_cons_some hc] at ht
  have hsplit' : pre0 ++ (pre.filterMap (c5Event (answerAt e)) ++ openEvent (answerAt e) f.open ::
      post.filterMap (c5Event (answerAt e))) ++ post0 =
      (pre0 ++ pre.filterMap (c5Event (answerAt e))) ++
        (openEvent (answerAt e) f.open :: (post.filterMap (c5Event (answerAt e)) ++ post0)) := by simp
  rw [hsplit', routeRun_append] at ht
  have hinv1 := run_inv l (pre0 ++ pre.filterMap (c5Event (answerAt e))) _ hinv
  have hhigh : highestOf f.open.kind f.open.subject
      (routeRun l s.table (pre0 ++ pre.filterMap (c5Event (answerAt e)))).highest =
      highestOf f.open.kind f.open.subject s.table.highest := by
    refine highest_run_other l _ _ _ _ fun ev hev hko hks => ?_
    rcases List.mem_append.mp hev with hev | hev
    · obtain ⟨-, rfl, hs⟩ := hpre0 ev hev
      exact absurd (hko.symm.trans hs) (by decide)
    · obtain ⟨g, hg, hcg⟩ := List.mem_filterMap.mp hev
      rcases c5Event_some hcg with ⟨hgk, rfl⟩ | ⟨-, rfl⟩ | ⟨-, rfl⟩
      · apply hpre g hg
        simp only [openEvent] at hks
        simp [opensOf, hgk, hks.1, hks.2]
      · simp [closeEvent] at hko
      · simp [mootEvent] at hko
  have habove1 : above (routeRun l s.table (pre0 ++ pre.filterMap (c5Event (answerAt e)))).highest
      (openID f.open) = true := by
    unfold above at habove ⊢
    simp only [openID] at habove ⊢
    rw [hhigh]
    exact habove
  obtain ⟨x, hent, hxid, -⟩ := obligation_created.1 l _ (openEvent (answerAt e) f.open) rfl habove1
    (core_open_valid l hstep hk)
  have hx2 := find?_append_none x hxid (not_held_of_above _ hinv1 _ habove1)
  rw [← hent] at hx2
  have hinv2 := inv_step l _ (openEvent (answerAt e) f.open) hinv1
  have hnone := not_held_of_above _ hinv _ habove
  rcases run_persist l (openID f.open) (post.filterMap (c5Event (answerAt e)) ++ post0) _ x hinv2 hx2 with
    ⟨x', hx', -⟩ | ⟨-, ev, hev, y, hyid, hperm⟩
  · have hx'' : find? (openID f.open) (stepWorkflow l s e).1.table.entries = some x' := by
      rw [ht]; exact hx'
    exact Or.inl ⟨x', hx'', (made_by_new l s e hinv _ x' hx'' hnone).1⟩
  · rcases List.mem_append.mp hev with hev | hev
    · obtain ⟨g, hg, hcg⟩ := List.mem_filterMap.mp hev
      have hgans : g ∈ answer s e := by rw [hsplit]; simp [hg]
      rcases c5Event_some hcg with ⟨-, rfl⟩ | ⟨hgk, rfl⟩ | ⟨hgk, rfl⟩
      · rcases hperm with ⟨hko, -⟩ | ⟨hko, -⟩ <;> simp [openEvent] at hko
      · rcases hperm with ⟨-, hid, -⟩ | ⟨hko, -⟩
        · exact Or.inr ⟨g, hgans, Or.inl ⟨hgk, by simpa [closeEvent, hyid] using hid⟩⟩
        · simp [closeEvent] at hko
      · rcases hperm with ⟨hko, -⟩ | ⟨-, hid, -⟩
        · simp [mootEvent] at hko
        · exact Or.inr ⟨g, hgans, Or.inr ⟨hgk, by simpa [mootEvent, hyid] using hid⟩⟩
    · obtain ⟨-, hoc⟩ := hpost0 ev hev
      rcases hperm with ⟨hko, -⟩ | ⟨hko, -⟩ <;> rw [hko] at hoc <;> exact absurd hoc (by decide)

/-- Every entry of a run is of an identity the table held before it, or of an Open in the run. -/
theorem run_entry_ids (l : Limits) : ∀ (evs : List TableEvent) (t : Table),
    ∀ y ∈ (routeRun l t evs).entries, (∃ z ∈ t.entries, z.id = y.id) ∨
      ∃ ev ∈ evs, ev.kind = "open" ∧ openID ev.open_ = y.id
  | [], _ => fun y hy => Or.inl ⟨y, hy, rfl⟩
  | e :: es, t => fun y hy => by
    rcases run_entry_ids l es (stepTable l t e).1 y hy with ⟨z, hz, hzy⟩ | ⟨ev, hev, hk, hid⟩
    · rcases step_shape l t e with h | ⟨hk, -, -, h, -⟩ | ⟨id0, x0, x0', hx0, hid0, h, -⟩ |
          ⟨id0, x0, hx0, -, h⟩
      · rw [h] at hz; exact Or.inl ⟨z, hz, hzy⟩
      · rw [h] at hz
        rcases List.mem_append.mp hz with hz | hz
        · exact Or.inl ⟨z, hz, hzy⟩
        · rw [List.mem_singleton.mp hz] at hzy
          exact Or.inr ⟨e, List.mem_cons_self, hk, hzy⟩
      · rw [h] at hz
        rcases mem_put hz with rfl | hz
        · exact Or.inl ⟨x0, find?_mem hx0, (find?_id hx0).trans (hid0.symm.trans hzy)⟩
        · exact Or.inl ⟨z, hz, hzy⟩
      · rw [h] at hz; exact Or.inl ⟨z, mem_removeAll hz, hzy⟩
    · exact Or.inr ⟨ev, List.mem_cons_of_mem _ hev, hk, hid⟩

/-- The route gives the table only Opens of a step or a held start. -/
theorem route_open_kinds (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    ∃ evs, (stepWorkflow l s e).1.table = routeRun l s.table evs ∧
      ∀ ev ∈ evs, ev.kind = "open" → ev.open_.kind = Workflow.ObligationStep ∨ ev.open_.kind = "start" := by
  obtain ⟨evs, hF, hev⟩ := route_follows l s e
  have ht := hF.1
  simp only at ht
  refine ⟨evs, ht, fun ev hmem hko => ?_⟩
  rcases hev ev hmem with ⟨-, g, hg, hc⟩ | ⟨-, rfl, hs⟩ | ⟨-, hoc⟩
  · rcases c5Event_some hc with ⟨hgk, rfl⟩ | ⟨-, rfl⟩ | ⟨-, rfl⟩
    · obtain ⟨-, -, hb⟩ := core_open (mem_answer hg).2 hgk
      rcases hb with ⟨hkind, -⟩ | ⟨hkind, -⟩
      · exact Or.inl hkind
      · exact Or.inr hkind
    · simp [closeEvent] at hko
    · simp [mootEvent] at hko
  · exact absurd (hko.symm.trans hs) (by decide)
  · rw [hko] at hoc; exact absurd hoc (by decide)

theorem workflow_obligation_created : WorkflowCreated stepWorkflow := by
  intro l s e
  obtain ⟨evs, hF, hev⟩ := route_follows l s e
  refine ⟨?_, ?_, made_by_new l s e, fun hinv f hf hk habove hone =>
    (open_makes_entry l s e hinv f hf hk habove hone).imp_right coreEnds_ended, ?_⟩
  · intro f hf hpt hk
    rcases hF.2 f hf with h | h | ⟨-, t, ev, hmem, ha⟩
    · simp at h
    · rw [h] at hpt; exact partTable_ne hpt.symm
    · obtain ⟨hko, hinvalid⟩ := refuse_open_from l t ev f.table ha hk
      rcases hev ev hmem with ⟨-, g, hg, hc⟩ | ⟨-, rfl, hs⟩ | ⟨-, hoc⟩
      · rcases c5Event_some hc with ⟨hgk, rfl⟩ | ⟨-, rfl⟩ | ⟨-, rfl⟩
        · exact hinvalid (core_open_valid l (mem_answer hg).2 hgk)
        · simp [closeEvent] at hko
        · simp [mootEvent] at hko
      · exact absurd (hko.symm.trans hs) (by decide)
      · rw [hko] at hoc; exact absurd hoc (by decide)
  · intro f hf hk
    have hstep := (mem_answer hf).2
    obtain ⟨pre0, post0, hF', -, -⟩ := route_split l s e
    have hmem : openEvent (answerAt e) f.open ∈ (answer s e).filterMap (c5Event (answerAt e)) :=
      List.mem_filterMap.mpr ⟨f, hf, by simp [c5Event, hk]⟩
    obtain ⟨pre, post, hsplit⟩ := List.append_of_mem hmem
    have ht := hF'.1
    simp only at ht
    rw [ht, hsplit]
    have hsplit' : pre0 ++ (pre ++ openEvent (answerAt e) f.open :: post) ++ post0 =
        (pre0 ++ pre) ++ (openEvent (answerAt e) f.open :: (post ++ post0)) := by simp
    rw [hsplit', routeRun_append]
    obtain ⟨h, hh, hle⟩ := open_raises l (routeRun l s.table (pre0 ++ pre)) (answerAt e) f.open
      (core_open_valid l hstep hk)
    obtain ⟨h', hh', hle'⟩ := run_highestKept l (post ++ post0) _ _ _ h hh
    exact ⟨h', hh', Int64.le_trans hle hle'⟩
  · intro f hf hpt hk
    rcases hF.2 f hf with h | h | ⟨-, t, ev, hmem, ha⟩
    · simp at h
    · rw [h] at hpt; exact absurd hpt.symm partTable_ne
    · obtain ⟨hko, hid, hpts⟩ := ask_point_from l t ev f.table ha hk
      rcases hev ev hmem with ⟨-, g, hg, hc⟩ | ⟨-, rfl, hs⟩ | ⟨-, hoc⟩
      · rcases c5Event_some hc with ⟨hgk, rfl⟩ | ⟨-, rfl⟩ | ⟨-, rfl⟩
        · exact ⟨g, hg, hgk, hid.symm, workOf l (answerAt e) g.open,
            core_workPointOf l (mem_answer hg).2 hgk (answerAt e), hpts⟩
        · simp [closeEvent] at hko
        · simp [mootEvent] at hko
      · exact absurd (hko.symm.trans hs) (by decide)
      · rw [hko] at hoc; exact absurd hoc (by decide)

/-- The workflow core's Close and Moot name only the kinds it opens (`OpenedKind`), a step or a held
start (C5 (b) `Workflow.close_only_at_outcome`, (c) `Workflow.workflow_moot_kind`): its answer ends
no entry of any other kind, a notice's among them. -/
theorem workflow_no_notice_end (s : WorkflowState) (e : WorkflowEvent) (id : ID)
    (hn : ¬ OpenedKind id.kind) : ¬ CoreEnds s e id := by
  rintro ⟨f, hf, hend⟩
  have hstep := (mem_answer hf).2
  rcases hend with ⟨hk, hid⟩ | ⟨hk, hid⟩
  · have heq : f.close.kind = id.kind := congrArg ID.kind hid
    rcases Workflow.close_only_at_outcome _ _ f hstep hk with ⟨o, _, hc, _⟩ | ⟨hkind, -⟩
    · have hkind : f.close.kind = Workflow.ObligationStep := by rw [hc]
      exact hn (Or.inl (heq.symm.trans hkind))
    · exact hn (Or.inr (heq.symm.trans hkind))
  · have heq : f.moot.kind = id.kind := congrArg ID.kind hid
    rcases Workflow.workflow_moot_kind _ _ f hstep hk with hkind | hkind
    · exact hn (Or.inl (heq.symm.trans hkind))
    · exact hn (Or.inr (heq.symm.trans hkind))

/-- What the core's answer ends as R7 permits is gone after the step, and never made again. -/
theorem ended_gone (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (hinv : Inv s.table) (id : ID)
    (x : Entry) (hx : find? id s.table.entries = some x) (h : EndedByCore s e id) :
    Gone (stepWorkflow l s e).1.table id := by
  obtain ⟨g, hg, ev, hc, hev⟩ := ended_event h
  obtain ⟨pre0, post0, hF, -, -⟩ := route_split l s e
  have hmem : ev ∈ (answer s e).filterMap (c5Event (answerAt e)) := List.mem_filterMap.mpr ⟨g, hg, hc⟩
  obtain ⟨pre, post, hsplit⟩ := List.append_of_mem hmem
  have ht := hF.1
  simp only at ht
  rw [ht, hsplit]
  have hsplit' : pre0 ++ (pre ++ ev :: post) ++ post0 = (pre0 ++ pre) ++ (ev :: (post ++ post0)) := by
    simp
  rw [hsplit']
  exact run_end_gone l s.table id x hinv hx _ _ ev hev

/-- A runner's event that reaches no work point is the table's step alone. -/
theorem plain_route (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (hp : e.part = partTable)
    (hs : RunnerSends e.table) (hw : e.table.kind ≠ "point" ∨ e.table.point ≠ pointWork) :
    (stepWorkflow l s e).1 = { s with table := (stepTable l s.table e.table).1 } ∧
    (stepWorkflow l s e).2 = (stepTable l s.table e.table).2.map ofTable := by
  rw [route_table l s e hp]
  rcases table_cases l ⟨s, []⟩ e.table with ⟨hn, _⟩ | ⟨-, -, h⟩ | ⟨x, hkp, hpw, -⟩
  · exact absurd hs hn
  · rw [h]; exact ⟨rfl, by simp⟩
  · rcases hw with h | h
    · exact absurd hkp h
    · exact absurd hpw h

theorem workflow_obligation_kept : WorkflowKept stepWorkflow := by
  intro l s e hinv id x hx
  refine ⟨ended_gone l s e hinv id x hx, ?_⟩
  obtain ⟨pre, post, hT, hpre, hpost, -⟩ := route_traced l s e
  have ht := hT.1
  simp only at ht
  rw [ht]
  rcases run_keep l id _ _ x hinv hx with h | ⟨-, k, ev, hk, y, hy, -, hperm⟩
  · exact Or.inl h
  · have hyid := find?_id hy
    rcases route_event hpre hpost (List.mem_of_getElem? hk) with ⟨-, rfl, hs⟩ | ⟨g, hg, hcg⟩ |
        ⟨-, hoc⟩
    · rcases hperm with ⟨hk', -⟩ | ⟨hk', -⟩ <;> exact absurd (hk'.symm.trans hs) (by decide)
    · rcases c5Event_some hcg with ⟨-, rfl⟩ | ⟨hgk, rfl⟩ | ⟨hgk, rfl⟩
      · rcases hperm with ⟨hk', -⟩ | ⟨hk', -⟩ <;> kind_contra hk'
      · rcases hperm with ⟨-, hid, -⟩ | ⟨hk', -⟩
        · exact Or.inr (coreEnds_ended ⟨g, hg, Or.inl ⟨hgk, hid.trans hyid⟩⟩)
        · kind_contra hk'
      · rcases hperm with ⟨hk', -⟩ | ⟨-, hid, -⟩
        · kind_contra hk'
        · exact Or.inr (coreEnds_ended ⟨g, hg, Or.inr ⟨hgk, hid.trans hyid⟩⟩)
    · rcases hperm with ⟨hk', -⟩ | ⟨hk', -⟩ <;> rw [hk'] at hoc <;>
        exact absurd hoc (by decide)

theorem workflow_opens_no_notice : WorkflowNoNotice stepWorkflow := by
  intro l s e
  obtain ⟨evs, ht, hopens⟩ := route_open_kinds l s e
  refine ⟨fun f hf hk => ?_, fun id x hx hn => ?_, fun k hk hs y hy => ?_⟩
  · obtain ⟨-, -, hb⟩ := core_open (mem_answer hf).2 hk
    rcases hb with ⟨hkind, -⟩ | ⟨hkind, -⟩
    · exact Or.inl hkind
    · exact Or.inr hkind
  · rw [ht] at hx
    rcases run_entry_ids l evs s.table x (find?_mem hx) with ⟨z, hz, hzx⟩ | ⟨ev, hmem, hko, hid⟩
    · exact absurd hn (fun h => (find?_none_iff.mp h)
        (List.mem_map.mpr ⟨z, hz, hzx.trans (find?_id hx)⟩))
    · rw [← hid]
      exact hopens ev hmem hko
  · rw [ht] at hy
    rcases run_entry_ids l evs s.table y hy with ⟨z, hz, hzy⟩ | ⟨ev, hmem, hko, hid⟩
    · rw [← hzy]
      exact hs z hz
    · rw [← hid]
      intro hkk
      apply hk
      rw [← hkk]
      exact hopens ev hmem hko

theorem stepTable_ownerCheck (l : Limits) (t : Table) (at_ : Time) (ref : ID) :
    stepTable l t (ownerCheckEvent at_ ref) = stepOwnerCheck t ref := by
  simp [stepTable, ownerCheckEvent]

theorem ownerCheck_notice (t : Table) (ref : ID) (y : Entry) (hy : find? ref t.entries = some y)
    (hdue : y.workDue = true) (htold : y.ownerTold = false) :
    (stepOwnerCheck t ref).2 = [{ id := t.lastEffect + 1, kind := "owner_notice", ref, to := y.owner }] := by
  unfold stepOwnerCheck
  simp [hy, hdue, htold, emit]

theorem ownerCheck_none (t : Table) (ref : ID) (y : Entry) (hy : find? ref t.entries = some y)
    (htold : y.ownerTold = true) : (stepOwnerCheck t ref).2 = [] := by
  unfold stepOwnerCheck
  simp [hy, htold]

/-- After the step of a work point, its entry is due. -/
theorem due_after (l : Limits) (t : Table) (e : TableEvent) (x : Entry) (hx : find? e.ref t.entries = some x)
    (heq : stepTable l t e =
      emit { t with entries := put e.ref { x with workDue := true } t.entries } [] { kind := "work_point", ref := e.ref }) :
    find? e.ref (stepTable l t e).1.entries = some { x with workDue := true } := by
  rw [heq]
  exact find?_put_same (x' := { x with workDue := true }) (find?_id (x := x) hx) hx

/-- An Open, Close or Moot leaves the entry of `ref` as it was, removes it as a Close or Moot of it,
or makes one that is not due where none was. -/
theorem c5_step_entry (l : Limits) (t : Table) (ev : TableEvent) (ref : ID)
    (hk : ev.kind = "open" ∨ ev.kind = "close" ∨ ev.kind = "moot") :
    find? ref (stepTable l t ev).1.entries = find? ref t.entries ∨
    (find? ref (stepTable l t ev).1.entries = none ∧
      ((ev.kind = "close" ∧ closeID ev.close = ref) ∨ (ev.kind = "moot" ∧ mootID ev.moot = ref))) ∨
    (find? ref t.entries = none ∧
      ∃ z, find? ref (stepTable l t ev).1.entries = some z ∧ z.workDue = false) := by
  rcases step_cases l t ev with h | ⟨_, h⟩ | ⟨id0, x0, hx0, hperm, h⟩ | ⟨id0, _, _, h⟩ | ⟨hkp, _⟩ |
      ⟨hko, _⟩ | ⟨_, _, h⟩ | ⟨_, _, h⟩
  · exact Or.inl (by rw [h])
  · rw [h]
    rcases stepOpen_cases l t ev.at_ ev.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ | ⟨_, _, hent, -⟩
    · exact Or.inl (by rw [h'])
    · exact Or.inl (by rw [h']; rfl)
    · rw [hent]
      cases hy : find? ref t.entries with
      | some y => exact Or.inl (find?_append_some _ hy)
      | none =>
        cases hz : find? ref (t.entries ++ [newEntry l ev.at_ (workOf l ev.at_ ev.open_) ev.open_]) with
        | none => exact Or.inl rfl
        | some w =>
          rcases find?_append_cases _ hz with hw | rfl
          · rw [hy] at hw; cases hw
          · exact Or.inr (Or.inr ⟨rfl, _, rfl, rfl⟩)
  · rw [h, prune_entries]
    by_cases hid : id0 = ref
    · subst hid
      refine Or.inr (Or.inl ⟨find?_removeAll_same _ _, ?_⟩)
      have hxid := find?_id hx0
      rcases hperm with ⟨hkc, hc, -⟩ | ⟨hkm, hm, -⟩
      · exact Or.inl ⟨hkc, hc.trans hxid⟩
      · exact Or.inr ⟨hkm, hm.trans hxid⟩
    · exact Or.inl (find?_removeAll_other hid _)
  · rw [h]
    rcases stepUnheld_cases t id0 with ⟨_, h'⟩ | ⟨_, h'⟩
    · exact Or.inl (by rw [h'])
    · exact Or.inl (by rw [h']; rfl)
  · rcases hk with h1 | h1 | h1 <;> rw [h1] at hkp <;> exact absurd hkp (by decide)
  · rcases hk with h1 | h1 | h1 <;> rw [h1] at hko <;> exact absurd hko (by decide)
  · exact Or.inl (by rw [h]; rfl)
  · exact Or.inl (by rw [h]; rfl)

/-- Through Opens, Closes and Moots an entry stays as it was unless one of them is a Close or Moot
of it. -/
theorem c5_run_keep (l : Limits) (ref : ID) (y : Entry) : ∀ (evs : List TableEvent) (t : Table),
    (∀ ev ∈ evs, ev.kind = "open" ∨ ev.kind = "close" ∨ ev.kind = "moot") →
    find? ref t.entries = some y →
    find? ref (routeRun l t evs).entries = some y ∨
      ∃ ev ∈ evs, (ev.kind = "close" ∧ closeID ev.close = ref) ∨ (ev.kind = "moot" ∧ mootID ev.moot = ref)
  | [], _, _, hy => Or.inl hy
  | ev :: es, t, hk, hy => by
    rcases c5_step_entry l t ev ref (hk ev List.mem_cons_self) with h | ⟨-, h⟩ | ⟨hn, -⟩
    · rcases c5_run_keep l ref y es _ (fun e he => hk e (List.mem_cons_of_mem _ he)) (h.trans hy) with
        h' | ⟨e, he, h'⟩
      · exact Or.inl h'
      · exact Or.inr ⟨e, List.mem_cons_of_mem _ he, h'⟩
    · exact Or.inr ⟨ev, List.mem_cons_self, h⟩
    · rw [hy] at hn; cases hn

/-- Opens, Closes and Moots make no entry due: a due entry after them was there before them. -/
theorem c5_run_due (l : Limits) (ref : ID) (z : Entry) : ∀ (evs : List TableEvent) (t : Table),
    (∀ ev ∈ evs, ev.kind = "open" ∨ ev.kind = "close" ∨ ev.kind = "moot") →
    find? ref (routeRun l t evs).entries = some z → z.workDue = true → find? ref t.entries = some z
  | [], _, _, hz, _ => hz
  | ev :: es, t, hk, hz, hd => by
    have h1 := c5_run_due l ref z es _ (fun e he => hk e (List.mem_cons_of_mem _ he)) hz hd
    rcases c5_step_entry l t ev ref (hk ev List.mem_cons_self) with h | ⟨hn, -⟩ | ⟨-, w, hw, hwd⟩
    · rw [h] at h1; exact h1
    · rw [hn] at h1; cases h1
    · rw [hw] at h1
      obtain rfl := Option.some.inj h1
      rw [hwd] at hd; cases hd

theorem c5Events_kind {at_ : Time} {effs : List Workflow.Effect} :
    ∀ ev ∈ effs.filterMap (c5Event at_), ev.kind = "open" ∨ ev.kind = "close" ∨ ev.kind = "moot" := by
  intro ev hev
  obtain ⟨g, -, hc⟩ := List.mem_filterMap.mp hev
  rcases c5Event_some hc with ⟨-, rfl⟩ | ⟨-, rfl⟩ | ⟨-, rfl⟩
  · exact Or.inl rfl
  · exact Or.inr (Or.inl rfl)
  · exact Or.inr (Or.inr rfl)

/-- Where the core's answer ends the entry of the runner's work point event, the step tells no
owner: only the owner check after the core's step could, and the entry is gone by then. -/
theorem ended_silent (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (hinv : Inv s.table)
    (hend : EndedByCore s e e.table.ref) :
    ∀ f ∈ (stepWorkflow l s e).2, f.part = partTable → f.table.kind ≠ "owner_notice" := by
  intro f hf hpt hk
  by_cases hw : e.part = partWorkflow
  · have hF := route_workflow l s e hw
    rcases hF.2 f hf with h | h | ⟨-, t, ev, hmem, ha⟩
    · simp at h
    · rw [h] at hpt; exact absurd hpt.symm partTable_ne
    · obtain ⟨hoc, -⟩ := owner_notice_from_check l t ev f.table ha hk
      obtain ⟨g, -, hc⟩ := List.mem_filterMap.mp hmem
      rcases c5Event_some hc with ⟨-, rfl⟩ | ⟨-, rfl⟩ | ⟨-, rfl⟩ <;> kind_contra hoc
  by_cases ht : e.part = partTable
  · rw [route_table l s e ht] at hf
    rcases table_cases l ⟨s, []⟩ e.table with ⟨_, h⟩ | ⟨hs, -, h⟩ | ⟨x, hkp, hp, hx, hat, hdue, heq, he⟩
    · rw [h] at hf; simp at hf
    · rw [h] at hf
      simp only [List.nil_append, List.mem_map] at hf
      obtain ⟨a, ha, rfl⟩ := hf
      obtain ⟨hoc, -⟩ := owner_notice_from_check l _ _ a ha hk
      exact absurd (hoc.symm.trans hs) (by decide)
    · simp only at hx heq he
      rw [he] at hf
      have hr : reachesWork s.table e.table = true :=
        (reachesWork_iff _ _).2 ⟨hkp, hp, x, hx, hat, hdue⟩
      have hPF := pointRoute_traced l ⟨{ s with table := (stepTable l s.table e.table).1 }, []⟩
        e.table.at_ e.table.ref
      have hgone : find? e.table.ref (pointRoute l ⟨{ s with table := (stepTable l s.table e.table).1 }, []⟩
          e.table.at_ e.table.ref).s.table.entries = none := by
        rw [hPF.1]
        obtain ⟨g, hg, ev, hc, hev⟩ := ended_event hend
        rw [(answer_point ht hr).1] at hg
        rw [(answer_point ht hr).2] at hc
        have hmem : ev ∈ (pointAnswer s e.table.at_ e.table.ref).filterMap (c5Event e.table.at_) :=
          List.mem_filterMap.mpr ⟨g, hg, hc⟩
        obtain ⟨pre, post, hsplit⟩ := List.append_of_mem hmem
        change find? e.table.ref (routeRun l (stepTable l s.table e.table).1
          ((pointAnswer s e.table.at_ e.table.ref).filterMap (c5Event e.table.at_))).entries = none
        rw [hsplit]
        exact (run_end_gone l _ e.table.ref _ (inv_step l s.table e.table hinv)
          (due_after l s.table e.table x hx heq) pre post ev hev).1
      simp only [give, List.mem_append, List.mem_map] at hf
      rcases hf with hf | ⟨a, ha, rfl⟩
      · rcases hPF.2.2.1 f hf with h | h | ⟨-, k, ev, hk', ha⟩
        · simp at h
        · rw [h] at hpt; exact absurd hpt.symm partTable_ne
        · obtain ⟨hoc, -⟩ := owner_notice_from_check l _ ev f.table ha hk
          obtain ⟨g, -, hc⟩ := List.mem_filterMap.mp (List.mem_of_getElem? hk')
          rcases c5Event_some hc with ⟨-, rfl⟩ | ⟨-, rfl⟩ | ⟨-, rfl⟩ <;> kind_contra hoc
      · obtain ⟨-, hrefa, y, hy, -⟩ := owner_notice_from_check l _ _ a ha hk
        have hy' : find? e.table.ref (pointRoute l ⟨{ s with table := (stepTable l s.table e.table).1 }, []⟩
            e.table.at_ e.table.ref).s.table.entries = some y := by
          rw [← hrefa] at hy; exact hy
        rw [hgone] at hy'
        cases hy'
  · rw [route_other l s e hw ht] at hf
    simp at hf

theorem workflow_owner_told_at_check : WorkflowOwnerTold stepWorkflow := by
  intro l s e hinv
  refine ⟨fun x hp hk hpw hx hat hdue htold =>
    ⟨fun ⟨f, hf, hfp, hfk, _⟩ hend => ended_silent l s e hinv hend f hf hfp hfk, fun hnot => ?_⟩, ?_⟩
  · rw [route_table l s e hp]
    rcases table_cases l ⟨s, []⟩ e.table with ⟨hn, _⟩ | ⟨-, hw, _⟩ | ⟨x', -, -, hx', -, -, heq, he⟩
    · exact absurd hk hn
    · exfalso
      have heq : stepPoint s.table e.table.at_ e.table.ref e.table.point =
          emit { s.table with entries := put e.table.ref { x with workDue := true } s.table.entries } []
            { kind := "work_point", ref := e.table.ref } := by
        unfold stepPoint; rw [hx]; exact ite_eq_left ⟨hpw, hat, hdue⟩
      exact hw { id := s.table.lastEffect + 1, kind := "work_point", ref := e.table.ref }
        (by simp only; rw [stepTable_point l _ _ hk, heq]; simp [emit]) rfl
    · simp only at hx' heq he
      rw [hx] at hx'
      obtain rfl := Option.some.inj hx'
      have hr : reachesWork s.table e.table = true := (reachesWork_iff _ _).2 ⟨hk, hpw, x, hx, hat, hdue⟩
      have hPF : Follows l ⟨{ s with table := (stepTable l s.table e.table).1 }, []⟩
          (pointRoute l ⟨{ s with table := (stepTable l s.table e.table).1 }, []⟩ e.table.at_ e.table.ref)
          ((pointAnswer s e.table.at_ e.table.ref).filterMap (c5Event e.table.at_)) :=
        pointRoute_follows l _ _ _
      rcases c5_run_keep l e.table.ref _ ((pointAnswer s e.table.at_ e.table.ref).filterMap
          (c5Event e.table.at_)) _ c5Events_kind (due_after l s.table e.table x hx heq) with
        hkeep | ⟨ev, hev, hends⟩
      · have hy : find? e.table.ref (pointRoute l ⟨{ s with table := (stepTable l s.table e.table).1 }, []⟩
            e.table.at_ e.table.ref).s.table.entries = some { x with workDue := true } := by
          rw [hPF.1]; exact hkeep
        have hnot' := ownerCheck_notice _ _ _ hy rfl htold
        rw [he]
        simp only [give]
        rw [stepTable_ownerCheck, hnot']
        simp [ofTable]
      · exfalso
        apply hnot
        obtain ⟨g, hg, hcg⟩ := List.mem_filterMap.mp hev
        refine coreEnds_ended ⟨g, by rw [(answer_point hp hr).1]; exact hg, ?_⟩
        rcases c5Event_some hcg with ⟨-, rfl⟩ | ⟨hgk, rfl⟩ | ⟨hgk, rfl⟩
        · rcases hends with ⟨hko, -⟩ | ⟨hko, -⟩ <;> simp [openEvent] at hko
        · rcases hends with ⟨-, hid⟩ | ⟨hko, -⟩
          · exact Or.inl ⟨hgk, by simpa [closeEvent] using hid⟩
          · simp [closeEvent] at hko
        · rcases hends with ⟨hko, -⟩ | ⟨-, hid⟩
          · simp [mootEvent] at hko
          · exact Or.inr ⟨hgk, by simpa [mootEvent] using hid⟩
  · intro f hf hpt hk
    have hf0 := hf
    by_cases hw : e.part = partWorkflow
    · have hF := route_workflow l s e hw
      rcases hF.2 f hf with h | h | ⟨-, t, ev, hmem, ha⟩
      · simp at h
      · rw [h] at hpt; exact absurd hpt.symm partTable_ne
      · obtain ⟨hoc, -⟩ := owner_notice_from_check l t ev f.table ha hk
        obtain ⟨g, -, hc⟩ := List.mem_filterMap.mp hmem
        rcases c5Event_some hc with ⟨-, rfl⟩ | ⟨-, rfl⟩ | ⟨-, rfl⟩ <;> kind_contra hoc
    by_cases ht : e.part = partTable
    · rw [route_table l s e ht] at hf
      rcases table_cases l ⟨s, []⟩ e.table with ⟨_, h⟩ | ⟨hs, -, h⟩ | ⟨x, hkp, hp, hx, hat, hdue, heq, he⟩
      · rw [h] at hf; simp at hf
      · rw [h] at hf
        simp only [List.nil_append, List.mem_map] at hf
        obtain ⟨a, ha, rfl⟩ := hf
        obtain ⟨hoc, -⟩ := owner_notice_from_check l _ _ a ha hk
        exact absurd (hoc.symm.trans hs) (by decide)
      · simp only at hx heq he
        rw [he] at hf
        have hPF : Follows l ⟨{ s with table := (stepTable l s.table e.table).1 }, []⟩
            (pointRoute l ⟨{ s with table := (stepTable l s.table e.table).1 }, []⟩ e.table.at_ e.table.ref)
            ((pointAnswer s e.table.at_ e.table.ref).filterMap (c5Event e.table.at_)) :=
          pointRoute_follows l _ _ _
        simp only [give, List.mem_append, List.mem_map] at hf
        rcases hf with hf | ⟨a, ha, rfl⟩
        · rcases hPF.2 f hf with h | h | ⟨-, t, ev, hmem, ha⟩
          · simp at h
          · rw [h] at hpt; exact absurd hpt.symm partTable_ne
          · obtain ⟨hoc, -⟩ := owner_notice_from_check l t ev f.table ha hk
            obtain ⟨g, -, hc⟩ := List.mem_filterMap.mp hmem
            rcases c5Event_some hc with ⟨-, rfl⟩ | ⟨-, rfl⟩ | ⟨-, rfl⟩ <;> kind_contra hoc
        · obtain ⟨-, hrefa, y, hy, hyd⟩ := owner_notice_from_check l _ _ a ha hk
          have hyP : find? e.table.ref (pointRoute l ⟨{ s with table := (stepTable l s.table e.table).1 }, []⟩
              e.table.at_ e.table.ref).s.table.entries = some y := by
            rw [← hrefa] at hy; exact hy
          have hyR := hyP
          rw [hPF.1] at hyR
          have hyT := c5_run_due l e.table.ref y _ _ c5Events_kind hyR hyd
          rw [due_after l s.table e.table x hx heq] at hyT
          obtain rfl := Option.some.inj hyT
          rw [stepTable_ownerCheck] at ha
          cases htold : x.ownerTold
          · rw [ownerCheck_notice _ _ _ hyP rfl htold] at ha
            rw [List.mem_singleton.mp ha] at hf0 hpt hk ⊢
            exact ⟨ht, hkp, hp, rfl, fun hend => ended_silent l s e hinv hend _ hf0 hpt hk,
              x, hx, hat, hdue, htold, rfl⟩
          · rw [ownerCheck_none _ _ _ hyP htold] at ha
            simp at ha
    · rw [route_other l s e hw ht] at hf
      simp at hf

/-- An alert or an outage join answers the runner's own event, at the table before the step. -/
theorem act_from_runner (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (f : WorkflowEffect)
    (hf : f ∈ (stepWorkflow l s e).2) (hp : f.part = partTable)
    (hk : f.table.kind = "issue_alert" ∨ f.table.kind = "outage_join") :
    e.part = partTable ∧ f.table ∈ (stepTable l s.table e.table).2 := by
  have hnc : ¬ C5Answer f.table.kind := by rcases hk with h | h <;> rw [h] <;> decide
  have hno : f.table.kind ≠ "owner_notice" := by rcases hk with h | h <;> rw [h] <;> decide
  by_cases hw : e.part = partWorkflow
  · exfalso
    have hF := route_workflow l s e hw
    rcases hF.2 f hf with h | h | ⟨-, t, ev, hmem, ha⟩
    · simp at h
    · rw [h] at hp; exact partTable_ne hp.symm
    · obtain ⟨g, -, hc⟩ := List.mem_filterMap.mp hmem
      exact hnc (c5_answer_kind l t ev f.table (c5Event_kind hc) ha)
  by_cases ht : e.part = partTable
  · refine ⟨ht, ?_⟩
    rw [route_table l s e ht] at hf
    rcases table_cases l ⟨s, []⟩ e.table with ⟨_, h⟩ | ⟨-, -, h⟩ | ⟨x, -, -, -, -, -, -, he⟩
    · rw [h] at hf; simp at hf
    · rw [h] at hf
      simp only [List.nil_append, List.mem_map] at hf
      obtain ⟨a, ha, rfl⟩ := hf
      exact ha
    · exfalso
      simp only at he
      rw [he] at hf
      have hPF := pointRoute_follows l ⟨{ s with table := (stepTable l s.table e.table).1 }, []⟩
        e.table.at_ e.table.ref
      simp only [give, List.mem_append, List.mem_map] at hf
      rcases hf with hf | ⟨a, ha, rfl⟩
      · rcases hPF.2 f hf with h | h | ⟨-, t, ev, hmem, ha⟩
        · simp at h
        · rw [h] at hp; exact partTable_ne hp.symm
        · obtain ⟨g, -, hc⟩ := List.mem_filterMap.mp hmem
          exact hnc (c5_answer_kind l t ev f.table (c5Event_kind hc) ha)
      · exact hno (ownerCheck_kind l _ _ a rfl ha)
  · rw [route_other l s e hw ht] at hf; simp at hf

/-- Every table-part effect of a routed step is an effect of one step of the table. -/
theorem table_effect_of_step (l : Limits) (s : WorkflowState) (e : WorkflowEvent)
    (f : WorkflowEffect) (hf : f ∈ (stepWorkflow l s e).2) (hp : f.part = partTable) :
    ∃ t ev, f.table ∈ (stepTable l t ev).2 := by
  by_cases hw : e.part = partWorkflow
  · have hF := route_workflow l s e hw
    rcases hF.2 f hf with h | h | ⟨-, t, ev, -, ha⟩
    · simp at h
    · rw [h] at hp; exact (partTable_ne hp.symm).elim
    · exact ⟨t, ev, ha⟩
  by_cases ht : e.part = partTable
  · rw [route_table l s e ht] at hf
    rcases table_cases l ⟨s, []⟩ e.table with ⟨_, h⟩ | ⟨-, -, h⟩ | ⟨x, -, -, -, -, -, -, he⟩
    · rw [h] at hf; simp at hf
    · rw [h] at hf
      simp only [List.nil_append, List.mem_map] at hf
      obtain ⟨a, ha, rfl⟩ := hf
      exact ⟨_, _, ha⟩
    · simp only at he
      rw [he] at hf
      have hPF := pointRoute_follows l ⟨{ s with table := (stepTable l s.table e.table).1 }, []⟩
        e.table.at_ e.table.ref
      simp only [give, List.mem_append, List.mem_map] at hf
      rcases hf with hf | ⟨a, ha, rfl⟩
      · rcases hPF.2 f hf with h | h | ⟨-, t, ev, -, ha⟩
        · simp at h
        · rw [h] at hp; exact (partTable_ne hp.symm).elim
        · exact ⟨t, ev, ha⟩
      · exact ⟨_, _, ha⟩
  · rw [route_other l s e hw ht] at hf; simp at hf

theorem workflow_alerted : WorkflowAlerted stepWorkflow := by
  intro l s e
  refine ⟨fun x hp hk hpc hx hat htold => ?_, fun f hf hfp hfk => ?_, fun f hf hfp => ?_⟩
  · have hplain := plain_route l s e hp hk (Or.inr (by rw [hpc]; decide))
    rw [hplain.2, effects_emitted.2.2.1 l s.table e.table x hk hpc hx htold hat]
    simp only [List.map_cons, List.map_nil]
    exact ⟨_, List.mem_singleton_self _, rfl, rfl, rfl, rfl⟩
  · obtain ⟨hpart, hmemT⟩ := act_from_runner l s e f hf hfp (Or.inl hfk)
    obtain ⟨hkp, hpc, hr, hto, x, hx, hat, htold⟩ :=
      issue_alert_from l s.table e.table f.table hmemT hfk
    exact ⟨hto, hpart, hkp, hpc, hr.symm, x, by rw [hr]; exact hx, hat, htold⟩
  · obtain ⟨t, ev, ha⟩ := table_effect_of_step l s e f hf hfp
    exact (alert_once.1 l t ev f.table ha).1

/-- An entry of a routed step stays with its fixed fields and its outage item, or is gone. -/
theorem route_persist (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (hinv : Inv s.table)
    (id : ID) (x : Entry) (hx : find? id s.table.entries = some x) :
    (∃ x', find? id (stepWorkflow l s e).1.table.entries = some x' ∧ x'.fixed = x.fixed ∧
      (x.outage ≠ 0 → x'.outage = x.outage)) ∨ Gone (stepWorkflow l s e).1.table id := by
  obtain ⟨evs, hF, -⟩ := route_follows l s e
  have ht := hF.1
  simp only at ht
  rw [ht]
  rcases run_keep l id evs _ x hinv hx with h | ⟨hg, -⟩
  · exact Or.inl h
  · exact Or.inr hg

/-- Every event of a routed step whose event is no runner's outage point event joins no entry to an
outage item. -/
theorem route_noJoin {s : WorkflowState} {e : WorkflowEvent} {pre post : List TableEvent}
    (hpre : ∀ ev ∈ pre, e.part = partTable ∧ ev = e.table ∧ RunnerSends ev)
    (hpost : ∀ ev ∈ post, e.part = partTable ∧ ev.kind = "owner_check")
    (hj : ¬ (e.part = partTable ∧ e.table.kind = "point" ∧ e.table.point = pointOutage)) :
    ∀ ev ∈ pre ++ (answer s e).filterMap (c5Event (answerAt e)) ++ post, NoJoin ev := by
  intro ev hev
  simp only [List.mem_append] at hev
  rcases hev with (hev | hev) | hev
  · obtain ⟨hp, rfl, hs⟩ := hpre ev hev
    exact Or.inr fun hpo => hj ⟨hp, hs, hpo⟩
  · obtain ⟨g, -, hc⟩ := List.mem_filterMap.mp hev
    exact Or.inl (by rcases c5Event_kind hc with h | h | h <;> rw [h] <;> decide)
  · exact Or.inl (by rw [(hpost ev hev).2]; decide)

/-- An entry that joins an item while none is open opens a new one: only the runner's outage point
event joins an entry, and there the table's step opens the next item (`outage_item_holds`, (g)). -/
theorem route_opens_new_item (l : Limits) (s : WorkflowState) (e : WorkflowEvent)
    (hoinv : OutageInv s.table) (id : ID) (x x' : Entry) (h0 : s.table.outage.item = 0)
    (hx : find? id s.table.entries = some x) (hx0 : x.outage = 0)
    (hx' : find? id (stepWorkflow l s e).1.table.entries = some x') (hne : x'.outage ≠ 0) :
    x'.outage ≠ s.table.outage.lastItem ∧ (stepWorkflow l s e).1.table.outage.lastItem = x'.outage := by
  by_cases hj : e.part = partTable ∧ e.table.kind = "point" ∧ e.table.point = pointOutage
  · obtain ⟨hp, hk, hpo⟩ := hj
    have hplain := plain_route l s e hp hk (Or.inr (by rw [hpo]; decide))
    rw [hplain.1] at hx' ⊢
    exact outage_item_holds.2.2.2.1 l s.table e.table id x x' h0 hx hx0 hx' hne
  · exfalso
    obtain ⟨pre, post, hT, hpre, hpost, -⟩ := route_traced l s e
    have hall := route_noJoin (s := s) hpre hpost hj
    have ht := hT.1
    simp only at ht
    have hnone : ∀ y ∈ s.table.entries, y.outage ≠ x'.outage := by
      intro y hy hyo
      by_cases hy0 : y.outage = 0
      · exact hne (hyo ▸ hy0)
      · exact hy0 ((hoinv.1 y hy hy0).1.trans h0)
    exact (noJoin_run l x'.outage hne _ s.table hall h0 (hoinv.2.2.2.mp h0) hnone).2.2 x'
      (by rw [← ht]; exact find?_mem hx') rfl

theorem workflow_outage_item_holds : WorkflowOutageHolds stepWorkflow := by
  intro l s e hinv hoinv
  refine ⟨fun x hp hk hpo hx hat => ?_, fun f hf hfp hfk => ?_, fun id x hx h0 => ?_,
    fun f hf hfp hfk => ?_, fun h0 hsub hin hout => ?_,
    fun id x x' h0 hx hx0 hx' hne => route_opens_new_item l s e hoinv id x x' h0 hx hx0 hx' hne,
    fun id hbefore hafter => ?_⟩
  · have hplain := plain_route l s e hp hk (Or.inr (by rw [hpo]; decide))
    rw [hplain.1, hplain.2]
    by_cases h0 : x.outage = 0
    · obtain ⟨x1, hx1, hne, hitem, -, hmem⟩ :=
        outage_item_holds.1 l s.table e.table x hk hpo hx hat h0
      obtain ⟨x2, hx2, hfix, -⟩ := outage_point_lands l s.table e.table x hk hpo hx hat
      rw [hx1] at hx2
      obtain rfl := Option.some.inj hx2
      refine ⟨⟨x1, hx1, hfix, hne, hitem, hmem⟩, fun _ => ?_⟩
      obtain ⟨k, -, hko, heff⟩ := effects_emitted.2.2.2.1 l s.table e.table x hk hpo hx h0 hat
      rw [heff]
      simp only [List.map_cons, List.map_nil]
      exact ⟨_, List.mem_singleton_self _, rfl, rfl, rfl, hko.symm⟩
    · have hst : stepTable l s.table e.table = (s.table, []) := by
        rw [stepTable_point l _ _ hk, hpo]
        exact stepPoint_joined s.table e.table.at_ e.table.ref x hx h0
      rw [hst]
      obtain ⟨hitem, hmem⟩ := hoinv.1 x (find?_mem hx) h0
      rw [find?_id hx] at hmem
      exact ⟨⟨x, hx, rfl, h0, hitem, hmem⟩, fun h => absurd h h0⟩
  · obtain ⟨hpart, hmemT⟩ := act_from_runner l s e f hf hfp (Or.inr hfk)
    obtain ⟨hkp, hpo, hr, h0, hitem, x, hx, hat, hx0⟩ :=
      outage_join_from l s.table e.table f.table hmemT hfk
    have hplain := plain_route l s e hpart hkp (Or.inr (by rw [hpo]; decide))
    rw [hplain.1]
    exact ⟨hpart, hkp, hpo, hr.symm, h0, hitem, x, by rw [hr]; exact hx, hat, hx0⟩
  · rcases route_persist l s e hinv id x hx with ⟨x', hx', -, hout⟩ | hg
    · exact Or.inr ⟨x', hx', hout h0⟩
    · exact Or.inl hg.1
  · by_cases hj : e.part = partTable ∧ e.table.kind = "point" ∧ e.table.point = pointOutage
    · exfalso
      obtain ⟨hp, hk, hpo⟩ := hj
      rw [(plain_route l s e hp hk (Or.inr (by rw [hpo]; decide))).2] at hf
      obtain ⟨a, ha, rfl⟩ := List.mem_map.mp hf
      exact (outage_end_from l s.table e.table a ha hfk).1 hk
    obtain ⟨pre, post, hT, hpre, hpost, -⟩ := route_traced l s e
    rcases hT.2.2.1 f hf with h | h | ⟨-, k, ev, hk, ha⟩
    · simp at h
    · rw [h] at hfp; exact absurd hfp.symm partTable_ne
    · have hall := route_noJoin (s := s) hpre hpost hj
      obtain ⟨-, hitem, h0, hz, hmz, hnone⟩ := outage_end_from l _ ev f.table ha hfk
      have hnone' := hnone (inItem_run l _ s.table
        (fun ev' h => hall ev' (List.mem_of_mem_take h)) hoinv.1)
      have ht := hT.1
      simp only at ht
      have hsplit := routeRun_split l s.table _ k ev hk
      have hitem' : f.table.item = s.table.outage.item := by
        rw [hitem]
        rcases noJoin_run_outage l _ s.table (fun ev' h => hall ev' (List.mem_of_mem_take h)) with
          h | h
        · exact h
        · exact absurd h h0
      have hne : f.table.item ≠ 0 := by rw [hitem]; exact h0
      obtain ⟨hz', hm', hnone''⟩ := noJoin_run l f.table.item hne _ _
        (fun ev' h => hall ev' (List.mem_of_mem_drop h)) hz hmz (by rw [hitem]; exact hnone')
      refine ⟨hne, hitem', ?_, ?_, ?_⟩
      · rw [ht, hsplit, hz']; exact fun h => hne h.symm
      · rw [ht, hsplit]; exact hm'
      · rw [ht, hsplit]; exact hnone''
  · by_cases hj : e.part = partTable ∧ e.table.kind = "point" ∧ e.table.point = pointOutage
    · exfalso
      obtain ⟨hp, hk, hpo⟩ := hj
      rw [(plain_route l s e hp hk (Or.inr (by rw [hpo]; decide))).1] at hout
      obtain ⟨y, hy, hyo⟩ := hin
      have hfy := find?_of_mem hinv.1 hy
      rcases kept_step l s.table e.table y.id y hfy with ⟨y', hy', -, hkeep, -⟩ | ⟨-, hperm⟩
      · exact hout y' (find?_mem hy') ((hkeep (by rw [hyo]; exact h0)).trans hyo)
      · rcases hperm with ⟨hk', -⟩ | ⟨hk', -⟩ <;> rw [hk] at hk' <;> exact absurd hk' (by decide)
    obtain ⟨pre, post, hT, hpre, hpost, -⟩ := route_traced l s e
    have ht := hT.1
    simp only at ht
    rw [ht] at hout
    have hm : MembersIn s.table := by
      intro m hm
      obtain ⟨z, hz, rfl⟩ := List.mem_map.mp (hsub hm)
      exact ⟨z, hz, rfl, hoinv.2.1 z hz hm⟩
    obtain ⟨k, ev, hk, a, ha, hak, hai⟩ := end_reached l _ s.table (route_noJoin hpre hpost hj)
      hinv hoinv.1 hm h0 hin hout
    exact ⟨ofTable a, hT.2.2.2 k ev hk a ha (by rw [hak]; decide), rfl, hak, hai⟩
  · by_cases hj : e.part = partTable ∧ e.table.kind = "point" ∧ e.table.point = pointOutage
    · obtain ⟨hp, hk, hpo⟩ := hj
      rw [(plain_route l s e hp hk (Or.inr (by rw [hpo]; decide))).1]
      exact outage_item_holds.2.2.2.2 l s.table e.table id hbefore
    · obtain ⟨pre, post, hT, hpre, hpost, -⟩ := route_traced l s e
      have ht := hT.1
      simp only at ht
      rw [ht]
      exact noJoin_run_member l id _ s.table (route_noJoin hpre hpost hj)
        (fun y hy hyid => absurd hyid (hbefore y hy))

/-! ## The outage row's frame -/

/-- No entry of `t` is in an outage item. -/
def NoItem (t : Table) : Prop := ∀ x ∈ t.entries, x.outage = 0

/-- `st` with its table's outage row `o`. -/
def rowed (o : OutageRow) (st : WorkflowRouting) : WorkflowRouting :=
  { st with s := { st.s with table := { st.s.table with outage := o } } }

/-- A step that joins no entry, of a table with no entry in an item, neither reads nor writes the
outage row (`outage_frame`), and leaves no entry in an item. -/
theorem step_row (l : Limits) (t : Table) (o : OutageRow) (ev : TableEvent) (h : NoItem t)
    (hj : NoJoin ev) :
    stepTable l { t with outage := o } ev =
        ({ (stepTable l t ev).1 with outage := o }, (stepTable l t ev).2) ∧
      NoItem (stepTable l t ev).1 := by
  have hn : needsOutage t ev = false := by
    unfold needsOutage
    rw [Bool.or_eq_false_iff]
    refine ⟨?_, ?_⟩
    · rcases hj with hj | hj <;> simp [hj]
    · rw [List.any_eq_false]
      intro x hx
      simp [h x hx]
  obtain ⟨h1, h2⟩ := outage_frame.1 l t o ev hn
  refine ⟨Prod.ext h1 h2, fun y hy => ?_⟩
  rcases (noJoin_step l t ev hj).1 y hy with h0 | ⟨z, hz, -, hzo⟩
  · exact h0
  · rw [← hzo]; exact h z hz

theorem give_row (l : Limits) (o : OutageRow) (st : WorkflowRouting) (ev : TableEvent)
    (h : NoItem st.s.table) (hj : NoJoin ev) :
    give l (rowed o st) ev = rowed o (give l st ev) ∧ NoItem (give l st ev).s.table := by
  obtain ⟨h1, h2⟩ := step_row l st.s.table o ev h hj
  refine ⟨?_, h2⟩
  simp only [give, rowed, h1]

theorem coreEffect_row (l : Limits) (o : OutageRow) (issue : String) (at_ : Time)
    (st : WorkflowRouting) (f : Workflow.Effect) (h : NoItem st.s.table) :
    coreEffect l issue at_ (rowed o st) f = rowed o (coreEffect l issue at_ st f) ∧
      NoItem (coreEffect l issue at_ st f).s.table := by
  by_cases h1 : f.kind = Workflow.EffectOpen
  · simp only [coreEffect, h1, ↓reduceIte]
    exact give_row l o st _ h (Or.inl (show ("open" : String) ≠ "point" by decide))
  by_cases h2 : f.kind = Workflow.EffectClose
  · simp only [coreEffect, h2, ↓reduceIte]
    exact give_row l o st _ h (Or.inl (show ("close" : String) ≠ "point" by decide))
  by_cases h3 : f.kind = Workflow.EffectMoot
  · simp only [coreEffect, h3, ↓reduceIte]
    exact give_row l o st _ h (Or.inl (show ("moot" : String) ≠ "point" by decide))
  · simp only [coreEffect, h1, h2, h3, ↓reduceIte]
    exact ⟨rfl, h⟩

theorem fold_row (l : Limits) (o : OutageRow) (issue : String) (at_ : Time) :
    ∀ (fs : List Workflow.Effect) (st : WorkflowRouting), NoItem st.s.table →
      fs.foldl (coreEffect l issue at_) (rowed o st) = rowed o (fs.foldl (coreEffect l issue at_) st) ∧
        NoItem (fs.foldl (coreEffect l issue at_) st).s.table
  | [], _, h => ⟨rfl, h⟩
  | f :: fs, st, h => by
    obtain ⟨h1, h2⟩ := coreEffect_row l o issue at_ st f h
    simp only [List.foldl_cons, h1]
    exact fold_row l o issue at_ fs _ h2

theorem core_row (l : Limits) (o : OutageRow) (st : WorkflowRouting) (issue : String)
    (ev : Workflow.Event) (h : NoItem st.s.table) :
    core l (rowed o st) issue ev = rowed o (core l st issue ev) ∧ NoItem (core l st issue ev).s.table := by
  have hs : (rowed o st).s.issues = st.s.issues := rfl
  unfold core
  rw [hs]
  rcases issueIndex st.s.issues issue with ⟨i, found⟩
  cases found
  · exact ⟨rfl, h⟩
  · simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    exact fold_row l o issue ev.«at» (Workflow.step (st.s.issues.getD i default) ev).2
      { s := { st.s with issues := st.s.issues.set i (Workflow.step (st.s.issues.getD i default) ev).1 },
        effects := st.effects } h

theorem pointRoute_row (l : Limits) (o : OutageRow) (st : WorkflowRouting) (at_ : Time) (ref : ID)
    (h : NoItem st.s.table) :
    pointRoute l (rowed o st) at_ ref = rowed o (pointRoute l st at_ ref) ∧
      NoItem (pointRoute l st at_ ref).s.table := by
  unfold pointRoute
  cases pointIssue ref with
  | none => exact ⟨rfl, h⟩
  | some issue => exact core_row l o st issue _ h

theorem workPoint_row (l : Limits) (o : OutageRow) (st : WorkflowRouting) (at_ : Time) (ref : ID)
    (h : NoItem st.s.table) :
    workPoint l (rowed o st) at_ ref = rowed o (workPoint l st at_ ref) ∧
      NoItem (workPoint l st at_ ref).s.table := by
  rw [workPoint_route, workPoint_route]
  obtain ⟨h1, h2⟩ := pointRoute_row l o st at_ ref h
  rw [h1]
  exact give_row l o _ _ h2 (Or.inl (show ("owner_check" : String) ≠ "point" by decide))

theorem tableEffect_row (l : Limits) (o : OutageRow) (at_ : Time) (st : WorkflowRouting)
    (f : TableEffect) (h : NoItem st.s.table) :
    tableEffect l at_ (rowed o st) f = rowed o (tableEffect l at_ st f) ∧
      NoItem (tableEffect l at_ st f).s.table := by
  by_cases hk : f.kind = "work_point"
  · simp only [tableEffect, hk, ↓reduceIte]
    exact workPoint_row l o st at_ f.ref h
  · simp only [tableEffect, hk, ↓reduceIte]
    exact ⟨rfl, h⟩

theorem fold_tableEffect_row (l : Limits) (o : OutageRow) (at_ : Time) :
    ∀ (fs : List TableEffect) (st : WorkflowRouting), NoItem st.s.table →
      fs.foldl (tableEffect l at_) (rowed o st) = rowed o (fs.foldl (tableEffect l at_) st) ∧
        NoItem (fs.foldl (tableEffect l at_) st).s.table
  | [], _, h => ⟨rfl, h⟩
  | f :: fs, st, h => by
    obtain ⟨h1, h2⟩ := tableEffect_row l o at_ st f h
    simp only [List.foldl_cons, h1]
    exact fold_tableEffect_row l o at_ fs _ h2

theorem table_row (l : Limits) (o : OutageRow) (st : WorkflowRouting) (e : TableEvent)
    (h : NoItem st.s.table) (hj : NoJoin e) :
    table l (rowed o st) e = rowed o (table l st e) ∧ NoItem (table l st e).s.table := by
  by_cases hk : e.kind = "point"
  · simp only [table, hk, ↓reduceIte]
    obtain ⟨h1, h2⟩ := step_row l st.s.table o e h hj
    have h1' : stepTable l (rowed o st).s.table e =
        ({ (stepTable l st.s.table e).1 with outage := o }, (stepTable l st.s.table e).2) := h1
    rw [h1']
    exact fold_tableEffect_row l o e.at_ (stepTable l st.s.table e).2
      { st with s := { st.s with table := (stepTable l st.s.table e).1 } } h2
  · have hn : ∀ st' : WorkflowRouting, table l st' e = st' := fun st' => by simp [table, hk]
    rw [hn, hn]
    exact ⟨rfl, h⟩

/-- Where `workflowNeedsOutage` does not hold, no entry of the issue is in an item and the event is
no runner's outage point event. -/
theorem needsOutage_false {s : WorkflowState} {e : WorkflowEvent}
    (hn : workflowNeedsOutage s e = false) :
    NoItem s.table ∧ ¬ (e.part = partTable ∧ e.table.kind = "point" ∧ e.table.point = pointOutage) := by
  unfold workflowNeedsOutage at hn
  rw [Bool.or_eq_false_iff] at hn
  obtain ⟨hpt, hany⟩ := hn
  refine ⟨fun x hx => ?_, fun ⟨hp, hk, hpo⟩ => by simp [hp, hk, hpo] at hpt⟩
  rw [List.any_eq_false] at hany
  simpa using hany x hx

/-- The routing `stepWorkflow` writes from `st` at `e`, before it answers the state and the
effects. -/
def routing (l : Limits) (st : WorkflowRouting) (e : WorkflowEvent) : WorkflowRouting :=
  if e.part = partWorkflow then core l st e.issue e.workflow
  else if e.part = partTable then table l st e.table
  else st

theorem stepWorkflow_routing (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    stepWorkflow l s e = ((routing l ⟨s, []⟩ e).s, (routing l ⟨s, []⟩ e).effects) := rfl

theorem workflow_outage_frame : WorkflowOutageFrame stepWorkflow := by
  intro l s o e hn
  obtain ⟨h0, hj⟩ := needsOutage_false hn
  have key : routing l (rowed o ⟨s, []⟩) e = rowed o (routing l ⟨s, []⟩ e) := by
    unfold routing
    by_cases hw : e.part = partWorkflow
    · simp only [hw, ↓reduceIte]
      exact (core_row l o ⟨s, []⟩ e.issue e.workflow h0).1
    · by_cases ht : e.part = partTable
      · simp only [ht, ↓reduceIte]
        have hj' : NoJoin e.table := by
          by_cases hk : e.table.kind = "point"
          · exact Or.inr fun hpo => hj ⟨ht, hk, hpo⟩
          · exact Or.inl hk
        exact (table_row l o ⟨s, []⟩ e.table h0 hj').1
      · simp only [hw, ht, ↓reduceIte]
  have hs : (⟨{ s with table := { s.table with outage := o } }, []⟩ : WorkflowRouting) =
      rowed o ⟨s, []⟩ := rfl
  rw [stepWorkflow_routing, stepWorkflow_routing, hs, key]
  exact ⟨rfl, rfl⟩

theorem filter_ofTable : ∀ fs : List TableEffect,
    (fs.map ofTable).filter (·.part == partWorkflow) = []
  | [] => rfl
  | a :: as => by
    rw [List.map_cons, List.filter_cons_of_neg (by simp [ofTable, partTable, partWorkflow]),
      filter_ofTable as]

theorem fold_forwards (l : Limits) (issue : String) (at_ : Time) : ∀ (gs : List Workflow.Effect)
    (st : WorkflowRouting),
    (gs.foldl (coreEffect l issue at_) st).effects.filter (·.part == partWorkflow) =
      st.effects.filter (·.part == partWorkflow) ++
        (gs.filter (fun g => !isC5 g)).map (forwarded issue)
  | [], st => by simp
  | g :: gs, st => by
    rw [List.foldl_cons, fold_forwards l issue at_ gs]
    by_cases hc : isC5 g = true
    · have hce : (coreEffect l issue at_ st g).effects.filter (·.part == partWorkflow) =
          st.effects.filter (·.part == partWorkflow) := by
        unfold coreEffect
        unfold isC5 at hc
        split
        · simp only [give, List.filter_append, filter_ofTable, List.append_nil]
        · split
          · simp only [give, List.filter_append, filter_ofTable, List.append_nil]
          · split
            · simp only [give, List.filter_append, filter_ofTable, List.append_nil]
            · rename_i h1 h2 h3
              simp [h1, h2, h3] at hc
      rw [hce, List.filter_cons_of_neg (by simp [hc])]
    · have hce : (coreEffect l issue at_ st g).effects.filter (·.part == partWorkflow) =
          st.effects.filter (·.part == partWorkflow) ++ [forwarded issue g] := by
        unfold coreEffect
        unfold isC5 at hc
        split
        · rename_i h1; simp [h1] at hc
        · split
          · rename_i h2; simp [h2] at hc
          · split
            · rename_i h3; simp [h3] at hc
            · simp [List.filter_append, forwarded, partWorkflow]
      rw [hce, List.filter_cons_of_pos (by simpa using hc), List.map_cons, List.append_assoc]
      rfl

theorem core_forwards (l : Limits) (st : WorkflowRouting) (issue : String) (ev : Workflow.Event) :
    (core l st issue ev).effects.filter (·.part == partWorkflow) =
      st.effects.filter (·.part == partWorkflow) ++
        ((if (issueIndex st.s.issues issue).2 = true then
          (Workflow.step (st.s.issues.getD (issueIndex st.s.issues issue).1 default) ev).2
          else []).filter (fun g => !isC5 g)).map (forwarded issue) := by
  unfold core
  rcases hi : issueIndex st.s.issues issue with ⟨i, found⟩
  cases found
  · simp
  · simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    exact fold_forwards l issue ev.«at» _ _

theorem workflow_forwards : WorkflowForwards stepWorkflow := by
  intro l s e
  by_cases hw : e.part = partWorkflow
  · have h := core_forwards l ⟨s, []⟩ e.issue e.workflow
    simp only [stepWorkflow, hw, ↓reduceIte]
    rw [h, (answer_workflow (s := s) hw).1]
    unfold coreAnswer answeredIssue
    by_cases hf : (issueIndex s.issues e.issue).2 = true
    · simp [hw, hf]
    · simp [hw, hf]
  by_cases ht : e.part = partTable
  · rw [route_table l s e ht]
    rcases table_cases l ⟨s, []⟩ e.table with ⟨hn, h⟩ | ⟨hs, hnw, h⟩ |
        ⟨x, hkp, hpw, hx, hat, hdue, heq, h⟩
    · have hr : ¬ (e.part = partTable ∧ reachesWork s.table e.table = true) := fun hr =>
        hn ((reachesWork_iff _ _).1 hr.2).1
      rw [answer_none hw hr, h]
      rfl
    · have hr : ¬ (e.part = partTable ∧ reachesWork s.table e.table = true) := fun hr => by
        obtain ⟨a, ha, hk⟩ := reaches_work_point l s.table e.table hr.2
        exact hnw a ha hk
      rw [answer_none hw hr, h]
      simp only [List.nil_append, filter_ofTable, List.filter_nil, List.map_nil]
    · have hr : reachesWork s.table e.table = true :=
        (reachesWork_iff _ _).2 ⟨hkp, hpw, x, hx, hat, hdue⟩
      rw [(answer_point ht hr).1, h]
      have hiss : answeredIssue e = (pointIssue e.table.ref).getD "" := by simp [answeredIssue, hw]
      rw [hiss]
      simp only [give, List.filter_append, filter_ofTable, List.append_nil]
      unfold pointRoute pointAnswer
      cases pointIssue e.table.ref with
      | none => simp
      | some issue =>
        rw [core_forwards]
        simp
  · have hr : ¬ (e.part = partTable ∧ reachesWork s.table e.table = true) := fun hr => ht hr.1
    rw [answer_none hw hr, route_other l s e hw ht]
    rfl

/-! ## Coverage: each statement's cases occur in a routed step -/

namespace WorkflowWitness

open Workflow

def stepOf (p : Phase) (role claim : String) (implements : Bool) : LineStep :=
  { (default : LineStep) with phase := p, role, claim, implements }

def run (place : Int64) (role claim : String) : Run :=
  { (default : Run) with task := "a", place, role, claim, entry := 1, given := true }

/-- Issue L-7 with task `a` (planning, implementing, testing) standing at `place`, each step to it
entered once. -/
def issueAt (place : Int64) : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect",
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h2" },
    tasks := [{ (default : Task) with
                id := "a", «at» := place, state := TaskRunning,
                line := [stepOf Planning Planner "p" false, stepOf Implementing Implementer "i" true,
                         stepOf Testing Tester "t" false] }],
    runs := [run 1 Planner "p", run 2 Implementer "i", run 3 Tester "t"].take place.toNatClampNeg }

/-- The report of `role`'s claim on entry 1, its handoff record written where it has a body. -/
def reportOf (role claim verdict body : String) : Report :=
  { (default : Report) with
    key := role ++ "-1", claim, role, task := "a", generation := 3, serving := 3, entry := 1,
    commit := "h2", verdict, body,
    record := "rec", version := 1, session := "s" }

/-- The implementer's task owed at place 2, entry 1, by effect 9. -/
def owedImplementer : Owed :=
  { effect := 9, claim := "i", task := "a", place := 2, role := Implementer, entry := 1 }

/-- Issue L-7 with task `b` at an auditor's step that no implementing step comes before. -/
def auditing : State :=
  { issueAt 1 with
    tasks := [{ (default : Task) with
                id := "b", «at» := 1, state := TaskRunning,
                line := [stepOf StepPhase "auditor" "x" false, stepOf Implementing Implementer "i" true] }],
    runs := [{ (default : Run) with
               task := "b", place := 1, role := "auditor", claim := "x", entry := 1, given := true }] }

def auditorFail : Report :=
  { (default : Report) with
    key := "x-fail", claim := "x", role := "auditor", task := "b", generation := 3, serving := 3,
    entry := 1, commit := "h2", verdict := VerdictFail }

/-- The obligation of the implementer's task owed at place 2 of task `a` of issue L-7, entry 1, by
effect 9. -/
def owedID : ID := ⟨ObligationStep, subjectOf "L-7" "a" 2 Implementer 1, 9⟩

/-- The table holding that obligation, opened at 100 under the default limits: its work point is at
120100. -/
def owedTable : Table :=
  (stepTable defaultLimits Table.empty
    (openEvent 100 ⟨owedID.kind, owedID.subject, owedID.episode, "L-1/architect", DeliverBound, 0⟩)).1

theorem owedTable_inv : Inv owedTable := inv_step _ _ _ inv_empty

/-- Issue L-7 at planning, which the planner's pass moves on. -/
def opening : WorkflowState := ⟨Table.empty, [issueAt 1]⟩

/-- Issue L-7 at an auditor's step with no implementing step before it, which its fail runs again:
no task stops since 2026-12-15 (dispatch://INFRA-9097/comment/38bcdbc5-962c-4c40-90ae-91e1eb7ac639). -/
def rerunning : WorkflowState := ⟨Table.empty, [auditing]⟩

/-- Issue L-7 at testing, the implementer's task still owed, which the tester's fail supersedes. -/
def superseding : WorkflowState := ⟨owedTable, [{ issueAt 3 with owed := [owedImplementer] }]⟩

/-- Issue L-7 at implementing, its task owed, which a delivery closes. -/
def delivering : WorkflowState := ⟨owedTable, [{ issueAt 2 with owed := [owedImplementer] }]⟩

def passed : WorkflowEvent := workflowCoreEvent "L-7" (NewReport 200 (reportOf Planner "p" "" "{}"))
def rerun : WorkflowEvent := workflowCoreEvent "L-7" (NewReport 200 auditorFail)
def failed : WorkflowEvent := workflowCoreEvent "L-7" (NewReport 200 (reportOf Tester "t" VerdictFail "{}"))
def delivered : WorkflowEvent := workflowCoreEvent "L-7" (NewDelivered 300 9)
def workDue : WorkflowEvent := workflowTableEvent (pointEvent 120100 owedID pointWork)
/-- The outage point event of the implementer's obligation, at its outage point. -/
def outageDue : WorkflowEvent := workflowTableEvent (pointEvent 2010100 owedID pointOutage)

/-- The alert point event of the implementer's obligation, at its alert point: the deadline 2020100
minus 2r. -/
def alertPointDue : WorkflowEvent := workflowTableEvent (pointEvent 2000100 owedID pointAlert)

/-- The implementer's obligation in outage item 1. -/
def outageJoined : WorkflowState := (stepWorkflow defaultLimits delivering outageDue).1
/-- An event of the restart's word, which the runner does not send (`workflow.go`, `table`). -/
def restartLater : WorkflowEvent := workflowTableEvent { kind := "restart", at_ := 2010200 }
/-- The delivery of the implementer's task, after its outage point. -/
def deliveredLate : WorkflowEvent := workflowCoreEvent "L-7" (NewDelivered 2019000 9)

/-- An event of a carried notice's word naming the implementer's obligation, which the runner does
not send (`table.go:27-30`: no event carries a notice in this slice). -/
def carryOwed : WorkflowEvent :=
  workflowTableEvent { kind := "notice_carried", at_ := 130000, ref := owedID }
/-- The implementer's obligation after its work point told its owner. -/
def ownerToldState : WorkflowState := (stepWorkflow defaultLimits delivering workDue).1

end WorkflowWitness

open WorkflowWitness in
/-- A planner's pass makes the implementer's step obligation, created at the report's time with the
work point of its bound, from the only Open of its kind and subject in its answer, above the empty
table's Highest, and raises the Highest of that kind and subject to the Open's episode. -/
theorem workflow_obligation_created_coverage :
    (stepWorkflow defaultLimits opening passed).1.table.entries.map
        (fun x => (x.id.kind, x.created, x.workPoint, x.owner)) = [("step", 200, 120200, "L-1/architect")] ∧
    ((coreAnswer opening passed).filter (·.kind == Workflow.EffectOpen)).map
        (fun f => (above opening.table.highest (openID f.open),
          (coreAnswer opening passed).countP (opensOf f.open.kind f.open.subject),
          highestOf f.open.kind f.open.subject (stepWorkflow defaultLimits opening passed).1.table.highest ==
            some f.open.episode)) = [(true, 1, true)] := by
  decide

open WorkflowWitness Workflow in
/-- A tester's fail withdraws the implementer's task it supersedes, and a delivery closes it; either
way the obligation leaves the table. -/
theorem workflow_obligation_kept_coverage :
    find? owedID owedTable.entries ≠ none ∧
    (coreAnswer superseding failed).any
      (fun f => f.kind == EffectMoot && f.moot.by_ == Core.EntrySuperseded && mootID f.moot == owedID) = true ∧
    find? owedID (stepWorkflow defaultLimits superseding failed).1.table.entries = none ∧
    (coreAnswer delivering delivered).any (fun f => f.kind == EffectClose && closeID f.close == owedID) = true ∧
    find? owedID (stepWorkflow defaultLimits delivering delivered).1.table.entries = none := by
  decide

open WorkflowWitness in
/-- The work point of the implementer's obligation tells its owner. -/
theorem workflow_owner_told_at_check_coverage :
    (stepWorkflow defaultLimits delivering workDue).2.map (fun f => (f.part, f.table.kind, f.table.ref, f.table.to)) =
      [(partTable, "owner_notice", owedID, "L-1/architect")] := by
  decide

open WorkflowWitness in
/-- The implementer's obligation, in no outage item, reaches its outage point; at the outage point
event it joins the open item and is its one member. -/
theorem workflow_outage_item_holds_coverage :
    (find? owedID delivering.table.entries).map (fun x => (x.outagePoint, x.outage)) = some (2010100, 0) ∧
    (find? owedID (stepWorkflow defaultLimits delivering outageDue).1.table.entries).map
      (fun x => decide (x.outage ≠ 0) &&
        x.outage == (stepWorkflow defaultLimits delivering outageDue).1.table.outage.item) =
      some true ∧
    (stepWorkflow defaultLimits delivering outageDue).1.table.outage.members = [owedID] := by
  decide

open WorkflowWitness in
/-- The planner's pass needs no outage row: from the row of an open item 1 with the implementer's
obligation in it, it leaves that row as it was. The implementer's delivery after its join needs the
row, and ends the item in it. -/
theorem workflow_outage_frame_coverage :
    workflowNeedsOutage opening passed = false ∧
    (stepWorkflow defaultLimits { opening with table := { opening.table with
        outage := outageJoined.table.outage } } passed).1.table.outage = outageJoined.table.outage ∧
    workflowNeedsOutage outageJoined deliveredLate = true ∧
    (stepWorkflow defaultLimits outageJoined deliveredLate).1.table.outage ≠
      outageJoined.table.outage := by
  decide

open WorkflowWitness in
/-- The auditor's fail with no step to return to runs its step again (workflow
`step_lean_test.go` `n3_failed_report_runs_its_step_again`; `TestStepWorkflow` "a fail with no step
to return to runs its step again, its new entry's obligation in the table in place of the old",
`workflow_test.go:207`): the core's answer opens one obligation, the auditor's step, and its notice
is an effect the step passes on, not an Open; from the empty table the routed step makes that one
step entry and no other. `one_run_each_kind` (`WorkflowWitnesses.lean`) opens a held start. -/
theorem workflow_opens_no_notice_coverage :
    ((coreAnswer rerunning rerun).filter (·.kind == Workflow.EffectOpen)).map (·.open.kind) =
      [Workflow.ObligationStep] ∧
    (stepWorkflow defaultLimits rerunning rerun).2.any
      (fun f => f.part == partWorkflow && f.workflow.kind == Workflow.EffectNotice) = true ∧
    (stepWorkflow defaultLimits rerunning rerun).1.table.entries.map (·.id.kind) =
      [Workflow.ObligationStep] := by
  decide

open WorkflowWitness in
/-- The planner's pass makes the implementer's obligation with R7's deadline and points under the
default limits (P = 1 h 2 min 50 s), and asks the runner for each of its three points. -/
theorem workflow_obligation_created_points_coverage :
    (stepWorkflow defaultLimits opening passed).1.table.entries.map
        (fun x => (x.workPoint, x.alertPoint, x.outagePoint, x.deadline)) =
      [(120200, 2000200, 2010200, 2020200)] ∧
    ((stepWorkflow defaultLimits opening passed).2.filter (·.part == partTable)).map
        (fun f => (f.table.kind, f.table.point, f.table.at_)) =
      [("ask_point", pointWork, 120200), ("ask_point", pointAlert, 2000200),
       ("ask_point", pointOutage, 2010200)] := by
  decide

open WorkflowWitness in
/-- At its alert point, the implementer's obligation, not yet alerted, answers `issue_alert`, to no
recipient. -/
theorem workflow_alerted_coverage :
    (find? owedID delivering.table.entries).map (fun x => (x.alertPoint, x.alerted)) =
      some (2000100, false) ∧
    (stepWorkflow defaultLimits delivering alertPointDue).2.map
        (fun f => (f.part, f.table.kind, f.table.ref, f.table.to)) =
      [(partTable, "issue_alert", owedID, "")] := by
  decide

open WorkflowWitness in
/-- At its outage point the implementer's obligation joins item 1 with an `outage_join`; an event of
the restart's word, which the runner does not send, leaves it in item 1; its delivery, the item's
last entry leaving, answers `outage_end` for item 1 and closes it. -/
theorem workflow_outage_item_holds_effects_coverage :
    (stepWorkflow defaultLimits delivering outageDue).2.map
        (fun f => (f.part, f.table.kind, f.table.ref, f.table.item)) =
      [(partTable, "outage_join", owedID, 1)] ∧
    (find? owedID (stepWorkflow defaultLimits outageJoined restartLater).1.table.entries).map
        (·.outage) = some 1 ∧
    ((stepWorkflow defaultLimits outageJoined deliveredLate).2.filter (·.part == partTable)).map
        (fun f => (f.table.kind, f.table.item)) = [("outage_end", 1)] ∧
    (stepWorkflow defaultLimits outageJoined deliveredLate).1.table.outage.item = 0 ∧
    (stepWorkflow defaultLimits outageJoined deliveredLate).1.table.outage.members = [] := by
  decide

open WorkflowWitness in
/-- The planner's pass answers effects of the core that are not Opens, Closes or Moots, and the
step passes them on in order with the issue; it also answers an Open, which goes to the table. -/
theorem workflow_forwards_coverage :
    ((coreAnswer opening passed).filter (fun g => !isC5 g)).length > 0 ∧
    (coreAnswer opening passed).any isC5 = true ∧
    (stepWorkflow defaultLimits opening passed).2.filter (·.part == partWorkflow) =
      ((coreAnswer opening passed).filter (fun g => !isC5 g)).map (forwarded "L-7") := by
  decide

open WorkflowWitness in
/-- After its work point told its owner, the implementer's obligation stays, the state unchanged
and nothing answered, at an event of a carried notice's word and at one of the restart's word, which
the runner does not send and the route does not give the table. -/
theorem workflow_obligation_kept_untaken_coverage :
    (find? owedID ownerToldState.table.entries).map (·.ownerTold) = some true ∧
    stepWorkflow defaultLimits ownerToldState carryOwed = (ownerToldState, []) ∧
    stepWorkflow defaultLimits ownerToldState restartLater = (ownerToldState, []) := by
  decide

/-- info: 'Daemon.workflow_opens_no_notice' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_opens_no_notice
/-- info: 'Daemon.workflow_no_notice_end' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_no_notice_end
/--
info: 'Daemon.workflow_opens_no_notice_coverage' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms workflow_opens_no_notice_coverage
/-- info: 'Daemon.expects_shape' depends on axioms: [propext] -/
#guard_msgs in #print axioms expects_shape
/-- info: 'Daemon.core_open' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms core_open
/-- info: 'Daemon.core_moot' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms core_moot
/-- info: 'Daemon.core_open_valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms core_open_valid
/-- info: 'Daemon.coreEffect_follows' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms coreEffect_follows
/-- info: 'Daemon.c5Event_some' does not depend on any axioms -/
#guard_msgs in #print axioms c5Event_some
/-- info: 'Daemon.open_makes_entry' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms open_makes_entry
/-- info: 'Daemon.made_by_new' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms made_by_new
/-- info: 'Daemon.run_entry_ids' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_entry_ids
/-- info: 'Daemon.route_open_kinds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_open_kinds

/-! ## The axioms check: `lake build` fails when a theorem rests on any other axiom -/

/-- info: 'Daemon.workflow_obligation_created' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_obligation_created
/-- info: 'Daemon.workflow_obligation_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_obligation_kept
/-- info: 'Daemon.workflow_owner_told_at_check' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_owner_told_at_check
/-- info: 'Daemon.workflow_keeps_inv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_keeps_inv
/-- info: 'Daemon.workflow_obligation_created_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_obligation_created_coverage
/-- info: 'Daemon.workflow_obligation_kept_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_obligation_kept_coverage
/--
info: 'Daemon.workflow_owner_told_at_check_coverage' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms workflow_owner_told_at_check_coverage
/-- info: 'Daemon.workflow_outage_item_holds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_outage_item_holds
/-- info: 'Daemon.workflow_outage_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_outage_frame
/-- info: 'Daemon.route_opens_new_item' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_opens_new_item
/--
info: 'Daemon.workflow_outage_frame_coverage' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms workflow_outage_frame_coverage
/--
info: 'Daemon.workflow_outage_item_holds_coverage' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms workflow_outage_item_holds_coverage
/-- info: 'Daemon.workflow_alerted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_alerted
/-- info: 'Daemon.workflow_forwards' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_forwards
/--
info: 'Daemon.workflow_obligation_created_points_coverage' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms workflow_obligation_created_points_coverage
/--
info: 'Daemon.workflow_alerted_coverage' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms workflow_alerted_coverage
/--
info: 'Daemon.workflow_outage_item_holds_effects_coverage' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms workflow_outage_item_holds_effects_coverage
/-- info: 'Daemon.workflow_forwards_coverage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_forwards_coverage
/--
info: 'Daemon.workflow_obligation_kept_untaken_coverage' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms workflow_obligation_kept_untaken_coverage

/-- info: 'Daemon.idx_left' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms idx_left
/-- info: 'Daemon.idx_right' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms idx_right
/-- info: 'Daemon.idx_split' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms idx_split
/-- info: 'Daemon.traced_trans' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms traced_trans
/-- info: 'Daemon.traced_refl' depends on axioms: [propext] -/
#guard_msgs in #print axioms traced_refl
/-- info: 'Daemon.give_traced' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms give_traced
/-- info: 'Daemon.coreEffect_traced' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms coreEffect_traced
/-- info: 'Daemon.fold_traced' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms fold_traced
/-- info: 'Daemon.core_traced' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms core_traced
/-- info: 'Daemon.pointRoute_traced' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pointRoute_traced
/-- info: 'Daemon.route_traced' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_traced
/-- info: 'Daemon.route_event' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_event
/-- info: 'Daemon.routeRun_split' depends on axioms: [propext] -/
#guard_msgs in #print axioms routeRun_split
/-- info: 'Daemon.stepPoint_kinds' depends on axioms: [propext] -/
#guard_msgs in #print axioms stepPoint_kinds
/-- info: 'Daemon.c5_answer_kind' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms c5_answer_kind
/-- info: 'Daemon.c5Event_kind' does not depend on any axioms -/
#guard_msgs in #print axioms c5Event_kind
/-- info: 'Daemon.ownerCheck_kind' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ownerCheck_kind
/-- info: 'Daemon.ask_point_from' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ask_point_from
/-- info: 'Daemon.stepOpen_asks' depends on axioms: [propext] -/
#guard_msgs in #print axioms stepOpen_asks
/-- info: 'Daemon.effect_cases' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms effect_cases
/-- info: 'Daemon.issue_alert_from' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms issue_alert_from
/-- info: 'Daemon.table_effect_of_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms table_effect_of_step
/-- info: 'Daemon.outage_join_from' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms outage_join_from
/-- info: 'Daemon.prune_cases' depends on axioms: [propext] -/
#guard_msgs in #print axioms prune_cases
/-- info: 'Daemon.outage_end_from' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms outage_end_from
/-- info: 'Daemon.stepPoint_noJoin' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms stepPoint_noJoin
/-- info: 'Daemon.noJoin_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms noJoin_step
/-- info: 'Daemon.noJoin_run' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms noJoin_run
/-- info: 'Daemon.noJoin_run_outage' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms noJoin_run_outage
/-- info: 'Daemon.find?_of_mem' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms find?_of_mem
/-- info: 'Daemon.inItem_noJoin' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms inItem_noJoin
/-- info: 'Daemon.membersIn_noJoin' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms membersIn_noJoin
/-- info: 'Daemon.noJoin_run_member' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms noJoin_run_member
/-- info: 'Daemon.step_row' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_row
/-- info: 'Daemon.table_row' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms table_row
/-- info: 'Daemon.last_leaves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms last_leaves
/-- info: 'Daemon.end_reached' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms end_reached
/-- info: 'Daemon.run_made_at' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_made_at
/-- info: 'Daemon.run_keep' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_keep
/-- info: 'Daemon.core_workPointOf' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms core_workPointOf
/-- info: 'Daemon.r7Points_of_fixed' depends on axioms: [propext] -/
#guard_msgs in #print axioms r7Points_of_fixed
/-- info: 'Daemon.coreEnds_ended' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms coreEnds_ended
/-- info: 'Daemon.ended_coreEnds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ended_coreEnds
/-- info: 'Daemon.ended_event' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ended_event
/-- info: 'Daemon.run_end_gone' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_end_gone
/-- info: 'Daemon.ended_gone' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ended_gone
/-- info: 'Daemon.plain_route' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms plain_route
/-- info: 'Daemon.ended_silent' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ended_silent
/-- info: 'Daemon.act_from_runner' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms act_from_runner
/-- info: 'Daemon.route_persist' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_persist
/-- info: 'Daemon.route_noJoin' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_noJoin
/-- info: 'Daemon.filter_ofTable' depends on axioms: [propext] -/
#guard_msgs in #print axioms filter_ofTable
/-- info: 'Daemon.fold_forwards' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fold_forwards
/-- info: 'Daemon.core_forwards' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms core_forwards
/-- info: 'Daemon.table_cases' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms table_cases
/-- info: 'Daemon.route_split' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_split
/-- info: 'Daemon.route_follows' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_follows

end Daemon
