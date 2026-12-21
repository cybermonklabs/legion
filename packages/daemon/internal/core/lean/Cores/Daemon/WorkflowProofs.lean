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
- `workflow_outage_item_holds` (R14): the outage invariant holds; at its outage point an entry is in
  the open item, and joins it with an `outage_join` naming that item where it was in none; each
  `outage_join` is of that case; membership survives every event; an `outage_end` ends the open
  item once no entry is left in it, and the last entry leaving always answers one; and an entry that
  joins while no item is open opens a new item, not the last one opened.
- `workflow_forwards` (R8): the step passes on the core's effects that are not an Open, Close or
  Moot, in order and with the issue, and no other workflow-part effect.
- `workflow_opens_no_notice` (C5's `Workflow.expects`; no stopped task since 2026-12-15): the
  workflow core opens only step and held-start obligations, every entry a step makes is one of those,
  and a table with no entry of another kind keeps none.

`Cores.Daemon.WorkflowRun` states R9's `deadline_met` over runs of the routed step, and
`Cores.Daemon.WorkflowOnce` that a run answers each act on an entry once and gives each table effect
the next identity of the table's counter.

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
    | some x => decide (x.deliveryPoint ≤ e.at_) && !x.workDue
    | none => false

/-- The key of the issue whose core the route gives the work point of `ref`: the text before the
first `/` of its subject for a step, held start or technical read. -/
def pointIssue (ref : ID) : Option String :=
  if (ref.kind = Workflow.ObligationStep ∨ ref.kind = "start" ∨ ref.kind = Workflow.ObligationTechnicalRead) ∧
      (cut ref.subject).2 = true then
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

/-- The round closes the route takes at the report `e` of `issue`'s core, from its state `si` before the step to `next`
after it (`answerRound`): the `answered` Close of each task of `si` whose episode the step cleared (`cleared`); none at
any other event. -/
def roundCloses (issue : String) (si next : Workflow.State) (e : Workflow.Event) : List Core.Close :=
  if e.kind = Workflow.EventReport then (si.tasks.filter (cleared next)).map (roundClose issue) else []

/-- The core effect `f` of issue `issue`, whose owner is `owner`, as the route gives it the table (`coreEffect`): a round
effect as the Open of its round obligation (`roundOpen`), any other effect as it is. -/
def takeEffect (issue owner : String) (f : Workflow.Effect) : Workflow.Effect :=
  if f.kind = Workflow.EffectRound then
    { (default : Workflow.Effect) with kind := Workflow.EffectOpen, «open» := roundOpen issue owner f }
  else f

/-- A Close as a core effect of kind close. -/
def closeEffect (c : Core.Close) : Workflow.Effect :=
  { (default : Workflow.Effect) with kind := Workflow.EffectClose, close := c }

/-- The effects the route takes from the step of `issue`'s core among `issues` at `ev`, where `issues` holds it
(`core`): the core's answer, each round effect as its round obligation's Open (`takeEffect`), then the round closes of
a report (`roundCloses`). -/
def stepTaken (issues : List Workflow.State) (issue : String) (ev : Workflow.Event) : List Workflow.Effect :=
  if (issueIndex issues issue).2 = true then
    (Workflow.step (issues.getD (issueIndex issues issue).1 default) ev).2.map
        (takeEffect issue (issues.getD (issueIndex issues issue).1 default).owner) ++
      (roundCloses issue (issues.getD (issueIndex issues issue).1 default)
        (Workflow.step (issues.getD (issueIndex issues issue).1 default) ev).1 ev).map closeEffect
  else []

/-- The effects the route takes from the core's step in the route of `e`, as `answer` reads the core's answer. -/
def taken (s : WorkflowState) (e : WorkflowEvent) : List Workflow.Effect :=
  if e.part = partWorkflow then stepTaken s.issues e.issue e.workflow
  else if e.part = partTable ∧ reachesWork s.table e.table = true then
    match pointIssue e.table.ref with
    | some issue => stepTaken s.issues issue
        (Workflow.NewWorkPoint e.table.at_ e.table.ref.kind e.table.ref.subject e.table.ref.episode)
    | none => []
  else []

/-- The round closes the route takes in the route of `e`: at a report of an issue `s` holds, those of the tasks whose
episode the core's step cleared (`roundCloses`); a work point is no report. -/
def answeredCloses (s : WorkflowState) (e : WorkflowEvent) : List Core.Close :=
  if e.part = partWorkflow ∧ (issueIndex s.issues e.issue).2 = true then
    roundCloses e.issue (s.issues.getD (issueIndex s.issues e.issue).1 default)
      (Workflow.step (s.issues.getD (issueIndex s.issues e.issue).1 default) e.workflow).1 e.workflow
  else []

/-- A Close or a Moot the route takes from the core's step in the route of `e` names `id`: the core's own, a round
obligation's Moot among them, or the round close of a report (`taken`). -/
def CoreEnds (s : WorkflowState) (e : WorkflowEvent) (id : ID) : Prop :=
  ∃ f ∈ taken s e, (f.kind = Workflow.EffectClose ∧ closeID f.close = id) ∨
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
plus the work limit of the kind (workflow `doc.go:304-309`; the round's, LEGION 2026-12-19 07:21:25Z): the deliver
limit for a step, the start limit for a held start and for a round, the only kinds the route opens (`OpenedKind`). -/
def WorkPointOf (l : Limits) (k : String) (at_ w : Time) : Prop :=
  k = Workflow.ObligationStep ∧ w = at_ + l.workDeliver ∨
  k = "start" ∧ w = at_ + l.workStart ∨
  k = "round" ∧ w = at_ + l.workStart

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

/-- The route ends `id` in the route of `e` as R7 "Discharge" permits: a Close of it the route takes at one of R7's work
outcomes of its kind (`R7Outcome`; a round's `answered`, at the report whose step cleared it), or a Moot of it by one of
the withdrawals the workflow core lists (`WorkflowWithdrawal`, workflow `doc.go:313-314`), a round obligation's among
them. -/
def EndedByCore (s : WorkflowState) (e : WorkflowEvent) (id : ID) : Prop :=
  ∃ f ∈ taken s e,
    (f.kind = Workflow.EffectClose ∧ closeID f.close = id ∧ R7Outcome id.kind f.close.outcome) ∨
    (f.kind = Workflow.EffectMoot ∧ mootID f.moot = id ∧ WorkflowWithdrawal f.moot.by_)

instance (s : WorkflowState) (e : WorkflowEvent) (id : ID) : Decidable (EndedByCore s e id) := by
  unfold EndedByCore; infer_instance

/-- The step refuses no Open and raises the Highest of every Open it takes.
For normal entries (`step`, `start` and `round`), it makes the entry with the prior escalation
points, unless it ends the entry in the same answer, and asks for all three points. Every request
of a normal kind is justified by one of those Opens. `technical_read` is work-only: it has separate
opening and follow-up rules and can ask for a work point again without opening another entry.

Hypothesis `Inv s.table` (each identity at most once, each episode at or below its Highest): it
holds of the empty table (`TableProofs.lean` `inv_empty`) and the routed step keeps it
(`workflow_keeps_inv`, test `TestLean_workflow_keeps_inv`); Go keeps one entry per identity by the
same Highest check (`table.go:289-294`, `above`, and `table.go:312`; test `TestStepTable`). -/
def WorkflowCreated (R : RouteFn) : Prop :=
  ∀ l s e,
    (∀ f ∈ (R l s e).2, f.part = partTable → f.table.kind ≠ "refuse_open") ∧
    (∀ f ∈ taken s e, f.kind = Workflow.EffectOpen →
      ∃ h, highestOf f.open.kind f.open.subject (R l s e).1.table.highest = some h ∧
        f.open.episode ≤ h) ∧
    (Inv s.table → ∀ id x, ¬ WorkOnlyKind id.kind → find? id (R l s e).1.table.entries = some x →
      find? id s.table.entries = none → MadeBy l s e id x ∧ AsksPoints (R l s e).2 x) ∧
    (Inv s.table → ∀ f ∈ taken s e, f.kind = Workflow.EffectOpen → ¬ WorkOnlyKind f.open.kind →
      above s.table.highest (openID f.open) = true →
      (taken s e).countP (opensOf f.open.kind f.open.subject) = 1 →
      (∃ x, find? (openID f.open) (R l s e).1.table.entries = some x ∧ MadeBy l s e (openID f.open) x) ∨
        EndedByCore s e (openID f.open)) ∧
    (∀ f ∈ (R l s e).2, f.part = partTable → f.table.kind = "ask_point" → ¬ WorkOnlyKind f.table.ref.kind →
      ∃ g ∈ taken s e, g.kind = Workflow.EffectOpen ∧ openID g.open = f.table.ref ∧
        ∃ w, WorkPointOf l g.open.kind (answerAt e) w ∧ PointAt l w f.table.point f.table.at_)

/-- R7 "Discharge" and "Time" for the obligations of the workflow core. An entry the route ends
as R7 permits (`EndedByCore`: the core's Close or Moot, or the round close of a report) is gone after the step and
never made again; every other entry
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
      find? e.table.ref s.table.entries = some x → ¬ WorkOnlyKind e.table.ref.kind →
      x.deliveryPoint ≤ e.table.at_ → x.workDue = false →
      x.ownerTold = false →
      ((∃ f ∈ (R l s e).2, f.part = partTable ∧ f.table.kind = "owner_notice" ∧
          f.table.ref = e.table.ref ∧ f.table.to = x.owner) ↔ ¬ EndedByCore s e e.table.ref)) ∧
    (∀ f ∈ (R l s e).2, f.part = partTable → f.table.kind = "owner_notice" →
      e.part = partTable ∧ e.table.kind = "point" ∧ e.table.point = pointWork ∧
      e.table.ref = f.table.ref ∧ ¬ EndedByCore s e f.table.ref ∧
      ∃ x, find? f.table.ref s.table.entries = some x ∧ x.deliveryPoint ≤ e.table.at_ ∧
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
      find? e.table.ref s.table.entries = some x → ¬ WorkOnlyKind e.table.ref.kind → x.alertPoint ≤ e.table.at_ →
      x.alerted = false →
      ∃ f ∈ (R l s e).2, f.part = partTable ∧ f.table.kind = "issue_alert" ∧
        f.table.ref = e.table.ref ∧ f.table.to = "") ∧
    (∀ f ∈ (R l s e).2, f.part = partTable → f.table.kind = "issue_alert" →
      f.table.to = "" ∧ e.part = partTable ∧ e.table.kind = "point" ∧ e.table.point = pointAlert ∧
      e.table.ref = f.table.ref ∧
      ∃ x, find? f.table.ref s.table.entries = some x ∧ x.alertPoint ≤ e.table.at_ ∧
        x.alerted = false) ∧
    (∀ f ∈ (R l s e).2, f.part = partTable → f.table.kind ≠ "controller_notice")

/-- R14's outage item over the routed step. From a table whose entries in an outage item are in the
item open now, the step keeps it so. At the runner's point event of an entry's outage point, at or
after it, the entry is after the step in the open item with its fixed fields, and where it was in
no item the step answers `outage_join` for it with that item; every `outage_join` is of that case,
with the item open after the step, never 0. An entry in an item stays in that item or leaves the
table at every event ("The outage item does not close it"). An `outage_end` ends the item
that was open, which no entry is left in and which is no longer open; and when the last entry of
the open item leaves, the step answers `outage_end` for it ("The outage ends when no obligation of
it is open"). An entry that joins an item while none is open opens an item that is not the last
item opened (`Table.lastOutage`), and that item is then the last opened ("The next outage point
after that opens a new item"; the table's clause (g), `OutageHolds`, `TableSpec.lean`; tests
`TestStepTable` "the outage item count skips zero when it wraps", `table_test.go:250`, and "each
entry open at its outage point joins the open outage item, which ends when none of it is open",
`table_test.go:284`).

Hypotheses: `Inv s.table`, as in `WorkflowCreated` (`inv_empty`, `workflow_keeps_inv`, test
`TestLean_workflow_keeps_inv`); `OutageInv s.table`, which holds of the empty table
(`TableProofs.lean` `outage_item_holds`, test `TestLean_outage_item_holds`) and which this
statement's first clause keeps. -/
def WorkflowOutageHolds (R : RouteFn) : Prop :=
  ∀ l s e, Inv s.table → OutageInv s.table →
    OutageInv (R l s e).1.table ∧
    (∀ x, e.part = partTable → e.table.kind = "point" → e.table.point = pointOutage →
      find? e.table.ref s.table.entries = some x → ¬ WorkOnlyKind e.table.ref.kind → x.outagePoint ≤ e.table.at_ →
      (∃ x', find? e.table.ref (R l s e).1.table.entries = some x' ∧ x'.fixed = x.fixed ∧
        x'.outage ≠ 0 ∧ x'.outage = (R l s e).1.table.outage) ∧
      (x.outage = 0 → ∃ f ∈ (R l s e).2, f.part = partTable ∧ f.table.kind = "outage_join" ∧
        f.table.ref = e.table.ref ∧ f.table.item = (R l s e).1.table.outage)) ∧
    (∀ f ∈ (R l s e).2, f.part = partTable → f.table.kind = "outage_join" →
      e.part = partTable ∧ e.table.kind = "point" ∧ e.table.point = pointOutage ∧
      e.table.ref = f.table.ref ∧ f.table.item ≠ 0 ∧ f.table.item = (R l s e).1.table.outage ∧
      ∃ x, find? f.table.ref s.table.entries = some x ∧ x.outagePoint ≤ e.table.at_ ∧ x.outage = 0) ∧
    (∀ id x, find? id s.table.entries = some x → x.outage ≠ 0 →
      find? id (R l s e).1.table.entries = none ∨
        ∃ x', find? id (R l s e).1.table.entries = some x' ∧ x'.outage = x.outage) ∧
    (∀ f ∈ (R l s e).2, f.part = partTable → f.table.kind = "outage_end" →
      f.table.item ≠ 0 ∧ f.table.item = s.table.outage ∧ (R l s e).1.table.outage ≠ f.table.item ∧
      ∀ y ∈ (R l s e).1.table.entries, y.outage ≠ f.table.item) ∧
    (s.table.outage ≠ 0 → (∃ y ∈ s.table.entries, y.outage = s.table.outage) →
      (∀ y ∈ (R l s e).1.table.entries, y.outage ≠ s.table.outage) →
      ∃ f ∈ (R l s e).2, f.part = partTable ∧ f.table.kind = "outage_end" ∧
        f.table.item = s.table.outage) ∧
    (∀ id x x', s.table.outage = 0 → find? id s.table.entries = some x → x.outage = 0 →
      find? id (R l s e).1.table.entries = some x' → x'.outage ≠ 0 →
      x'.outage ≠ s.table.lastOutage ∧ (R l s e).1.table.lastOutage = x'.outage)

/-- Whether a core effect is one the route gives the table (`coreEffect`): one of the three through which a core tells
the composed step about its obligations (`core.Open`, `core.Close`, `core.Moot`, R11), a round obligation's Moot among
them, or a round effect, which the route gives the table as its round obligation's Open (LEGION 2026-12-19
07:21:25Z). -/
def isC5 (g : Workflow.Effect) : Bool :=
  g.kind == Workflow.EffectOpen || g.kind == Workflow.EffectClose || g.kind == Workflow.EffectMoot ||
    g.kind == Workflow.EffectRound

/-- The core effect `g` of issue `issue` passed on as an effect of the composed step. -/
def forwarded (issue : String) (g : Workflow.Effect) : WorkflowEffect :=
  { part := partWorkflow, issue, workflow := g, table := default }

/-- R8: "The composed step gives each event to the core that owns it, and applies each request of
one core to another in the same commit ... A request to a core that does not exist yet is an effect
to today's Go". The workflow-part effects of the step are exactly the effects of the core's answer
that the route does not give the table (`isC5`: an Open, a Close, a Moot, a round effect), in their order,
each with the issue whose core answered. -/
def WorkflowForwards (R : RouteFn) : Prop :=
  ∀ l s e, (R l s e).2.filter (·.part == partWorkflow) =
    ((answer s e).filter (fun g => !isC5 g)).map (forwarded (answeredIssue e))

/-- The route opens only the kinds R7's rows give the workflow core, a step, a held start and a round (`OpenedKind`;
workflow `doc.go:304-309`: "Kind "step" for an owed task ... or Kind "start" for a busy agent's held
start"; C5's `Workflow.expects`, which `Workflow.open_once` proves each Open answers; the round obligation of a round
effect, `roundOpen`), and the routed step opens no entry of any other kind. Since 2026-12-15 no task stops
(dispatch://INFRA-9097/comment/38bcdbc5-962c-4c40-90ae-91e1eb7ac639), so the core opens no stop's
notice, and the route gives the table every Open the core answers and every round effect's (`workflow.go`,
`coreEffect`). Every entry a step makes is a step's, a held start's or a round's, and from a table that holds no
entry of a kind outside those three the step leaves none of that kind. -/
def WorkflowNoNotice (R : RouteFn) : Prop :=
  ∀ l s e,
    (∀ f ∈ taken s e, f.kind = Workflow.EffectOpen → OpenedKind f.open.kind) ∧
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
wanted (its task left the place), a held start's by a start withdrawal word, a round obligation's as no longer
wanted. -/
theorem core_moot {si : Workflow.State} {ev : Workflow.Event} {f : Workflow.Effect}
    (hf : f ∈ (Workflow.step si ev).2) (hk : f.kind = Workflow.EffectMoot) :
    withdrawing f.moot.by_ = true := by
  obtain ⟨hstep, hstart, hround⟩ := Workflow.workflow_moot_reason si ev f hf hk
  rcases Workflow.workflow_moot_kind si ev f hf hk with hkind | hkind | hkind
  · rcases hstep hkind with hb | hb | ⟨hb, -⟩ <;> rw [hb] <;> decide
  · rcases hstart hkind with hb | hb | hb | hb <;> rw [hb] <;> decide
  · rw [hround hkind]; decide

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

/-! ## Runs of the table -/

theorem runOf_append (l : Limits) : ∀ (a b : List TableEvent) (t : Table),
    runOf stepTable l t (a ++ b) = runOf stepTable l (runOf stepTable l t a) b
  | [], _, _ => rfl
  | _ :: es, b, _ => runOf_append l es b _

theorem run_inv (l : Limits) : ∀ (evs : List TableEvent) (t : Table), Inv t → Inv (runOf stepTable l t evs)
  | [], _, h => h
  | e :: es, t, h => run_inv l es _ (inv_step l t e h)

theorem run_gone (l : Limits) (id : ID) : ∀ (evs : List TableEvent) (t : Table), Gone t id →
    Gone (runOf stepTable l t evs) id
  | [], _, h => h
  | e :: es, t, h => run_gone l id es _ (gone_step l t e id h)

theorem run_highestKept (l : Limits) : ∀ (evs : List TableEvent) (t : Table),
    HighestKept t (runOf stepTable l t evs)
  | [], t => highestKept_refl t
  | e :: es, t => highestKept_trans (step_highestKept l t e) (run_highestKept l es _)

/-- An entry of a run stays with its fixed fields, or is gone after a permitted end of it. -/
theorem run_persist (l : Limits) (id : ID) : ∀ (evs : List TableEvent) (t : Table) (x : Entry), Inv t →
    find? id t.entries = some x →
    (∃ x', find? id (runOf stepTable l t evs).entries = some x' ∧ x'.fixed = x.fixed) ∨
    (Gone (runOf stepTable l t evs) id ∧ ∃ ev ∈ evs, ∃ y, y.id = id ∧ PermittedEnd y ev)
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
    find? id (runOf stepTable l t evs).entries = some x → find? id t.entries = none →
    ∃ ev ∈ evs, ev.kind = "open" ∧ openID ev.open_ = id ∧ OpenValid l ev.open_ ∧
      x.created = ev.at_ ∧ x.workPoint = workOf l ev.at_ ev.open_ ∧ x.owner = ev.open_.owner
  | [], _, x, _, hx, hn => by simp only [runOf] at hx; rw [hn] at hx; cases hx
  | e :: es, t, x, hinv, hx, hn => by
    change find? id (runOf stepTable l (stepTable l t e).1 es).entries = some x at hx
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
  have outcome := effect_justified l t ev a ha
  unfold EffectJustified at outcome
  rcases outcome with ⟨kind, -⟩ | ⟨kind, -⟩ | ⟨kind, -⟩ | ⟨kind, -⟩ | ⟨kind, -⟩ | ⟨kind, -⟩ |
    ⟨-, he, -, invalid, -⟩ | ⟨kind, -⟩ | ⟨kind, -⟩ | ⟨kind, -⟩ | ⟨kind, -⟩
  all_goals try (rw [hk] at kind; simp at kind; done)
  exact ⟨he, invalid⟩

/-- A `work_point` effect answers only a point event of an entry's work point, at or after it, whose
work point had not come: the entry is then due. -/
theorem work_point_from (l : Limits) (t : Table) (ev : TableEvent) (a : TableEffect)
    (ha : a ∈ (stepTable l t ev).2) (hk : a.kind = "work_point") :
    ev.kind = "point" ∧ ev.point = pointWork ∧ a.ref = ev.ref ∧
      ∃ x, find? ev.ref t.entries = some x ∧ x.deliveryPoint ≤ ev.at_ ∧ x.workDue = false ∧
        stepTable l t ev = emit { t with entries := put ev.ref { x with workDue := true } t.entries } []
          { kind := "work_point", ref := ev.ref } := by
  have justified := effect_justified l t ev a ha
  unfold EffectJustified at justified
  rcases justified with ⟨kind, -⟩ | ⟨-, he, hp, href, x, hx, hdue, hat⟩ | ⟨kind, -⟩ | ⟨kind, -⟩ |
    ⟨kind, -⟩ | ⟨kind, -⟩ | ⟨kind, -⟩ | ⟨kind, -⟩ | ⟨kind, -⟩ | ⟨kind, -⟩ | ⟨kind, -⟩
  all_goals try (rw [hk] at kind; simp at kind; done)
  exact ⟨he, hp, href, x, hx, hat, hdue, by simp [stepTable, he, stepPoint, hx, hp, hat, hdue]⟩

/-! ## The route as a run of the table -/

/-- The table event the route gives for an effect it takes (`taken`): its Open, its Close or its Moot, a round
obligation's among them, at the event's runner time. -/
def c5Event (at_ : Time) (f : Workflow.Effect) : Option TableEvent :=
  if f.kind = Workflow.EffectOpen then some (openEvent at_ f.open)
  else if f.kind = Workflow.EffectClose then some (closeEvent at_ f.close)
  else if f.kind = Workflow.EffectMoot then some (mootEvent at_ f.moot)
  else none

theorem c5Event_closeEffect (at_ : Time) (c : Core.Close) : c5Event at_ (closeEffect c) = some (closeEvent at_ c) := by
  simp [c5Event, closeEffect, show Workflow.EffectClose ≠ Workflow.EffectOpen by decide]

theorem filterMap_closeEffect (at_ : Time) (cs : List Core.Close) :
    (cs.map closeEffect).filterMap (c5Event at_) = cs.map (closeEvent at_) := by
  induction cs with
  | nil => rfl
  | cons c cs ih => simp [c5Event_closeEffect, ih]

/-- `coreEffect` gives the table the event of the effect the route takes of `f` (`takeEffect`), or passes `f` on. -/
theorem coreEffect_eq (l : Limits) (issue owner : String) (at_ : Time) (st : WorkflowRouting) (f : Workflow.Effect) :
    coreEffect l issue owner at_ st f =
      match c5Event at_ (takeEffect issue owner f) with
      | some ev => give l st ev
      | none => { st with effects := st.effects ++ [forwarded issue f] } := by
  by_cases hr : f.kind = Workflow.EffectRound
  · have h1 : ¬ f.kind = Workflow.EffectOpen := by rw [hr]; decide
    have h2 : ¬ f.kind = Workflow.EffectClose := by rw [hr]; decide
    have h3 : ¬ f.kind = Workflow.EffectMoot := by rw [hr]; decide
    unfold coreEffect takeEffect
    rw [ite_eq_right h1, ite_eq_right h2, ite_eq_right h3, ite_eq_left hr, ite_eq_left hr]
    simp [c5Event]
  · have ht : takeEffect issue owner f = f := by simp [takeEffect, hr]
    rw [ht]
    unfold coreEffect c5Event
    by_cases h1 : f.kind = Workflow.EffectOpen
    · rw [ite_eq_left h1, ite_eq_left h1]
    · rw [ite_eq_right h1, ite_eq_right h1]
      by_cases h2 : f.kind = Workflow.EffectClose
      · rw [ite_eq_left h2, ite_eq_left h2]
      · rw [ite_eq_right h2, ite_eq_right h2]
        by_cases h3 : f.kind = Workflow.EffectMoot
        · rw [ite_eq_left h3, ite_eq_left h3]
        · rw [ite_eq_right h3, ite_eq_right h3, ite_eq_right hr]
          rfl

/-- `st'` is `st` after the table events `evs`: its table is `st`'s run through them, and each effect
it added is the core's, or the table's answer to one of them. -/
def Follows (l : Limits) (st st' : WorkflowRouting) (evs : List TableEvent) : Prop :=
  st'.s.table = runOf stepTable l st.s.table evs ∧
  ∀ f ∈ st'.effects, f ∈ st.effects ∨ f.part = partWorkflow ∨
    f.part = partTable ∧ ∃ t, ∃ ev ∈ evs, f.table ∈ (stepTable l t ev).2

theorem follows_trans {l : Limits} {a b c : WorkflowRouting} {e1 e2 : List TableEvent} (h1 : Follows l a b e1)
    (h2 : Follows l b c e2) : Follows l a c (e1 ++ e2) := by
  refine ⟨by rw [h2.1, h1.1, runOf_append], fun f hf => ?_⟩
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

theorem coreEffect_follows (l : Limits) (issue owner : String) (at_ : Time) (st : WorkflowRouting)
    (f : Workflow.Effect) :
    Follows l st (coreEffect l issue owner at_ st f) (c5Event at_ (takeEffect issue owner f)).toList := by
  rw [coreEffect_eq]
  cases c5Event at_ (takeEffect issue owner f) with
  | some ev => exact give_follows l st ev
  | none =>
    refine ⟨rfl, fun g hg => ?_⟩
    simp only [List.mem_append, List.mem_singleton] at hg
    rcases hg with hg | rfl
    · exact Or.inl hg
    · exact Or.inr (Or.inl rfl)

theorem fold_follows (l : Limits) (issue owner : String) (at_ : Time) : ∀ (effs : List Workflow.Effect)
    (st : WorkflowRouting), Follows l st (effs.foldl (coreEffect l issue owner at_) st)
      ((effs.map (takeEffect issue owner)).filterMap (c5Event at_))
  | [], st => ⟨rfl, fun f hf => Or.inl hf⟩
  | f :: fs, st => by
    have h := follows_trans (coreEffect_follows l issue owner at_ st f) (fold_follows l issue owner at_ fs _)
    rw [List.foldl_cons, List.map_cons, List.filterMap_cons]
    cases hc : c5Event at_ (takeEffect issue owner f) with
    | none => simpa [hc] using h
    | some ev => simpa [hc] using h

/-- `answerRound` over tasks `ts` gives the table, in order, the `answered` Close of each task whose episode the step
that left `next` cleared. -/
theorem fold_answerRound (l : Limits) (issue : String) (at_ : Time) (next : Workflow.State) :
    ∀ (ts : List Workflow.Task) (st : WorkflowRouting),
      ts.foldl (answerRound l issue at_ next) st =
        (((ts.filter (cleared next)).map (roundClose issue)).map (closeEvent at_)).foldl (give l) st
  | [], _ => rfl
  | t :: ts, st => by
    rw [List.foldl_cons, fold_answerRound l issue at_ next ts]
    unfold answerRound
    by_cases hc : cleared next t = true
    · rw [ite_eq_left hc, List.filter_cons_of_pos hc]
      rfl
    · rw [ite_eq_right hc, List.filter_cons_of_neg hc]

theorem fold_give_follows (l : Limits) : ∀ (evs : List TableEvent) (st : WorkflowRouting),
    Follows l st (evs.foldl (give l) st) evs
  | [], st => ⟨rfl, fun f hf => Or.inl hf⟩
  | ev :: evs, st => by
    have h := follows_trans (give_follows l st ev) (fold_give_follows l evs _)
    simpa using h

/-- The route of an event of `issue`'s core: the table runs the events of the effects it takes (`stepTaken`). -/
theorem core_follows (l : Limits) (st : WorkflowRouting) (issue : String) (ev : Workflow.Event) :
    Follows l st (core l st issue ev) ((stepTaken st.s.issues issue ev).filterMap (c5Event ev.«at»)) := by
  unfold core stepTaken
  rcases hi : issueIndex st.s.issues issue with ⟨i, found⟩
  cases found
  · simp only [Bool.not_false, Bool.false_eq_true, ↓reduceIte, List.filterMap_nil]
    exact ⟨rfl, fun f hf => Or.inl hf⟩
  · simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    have h1 := fold_follows l issue (st.s.issues.getD i default).owner ev.«at»
      (Workflow.step (st.s.issues.getD i default) ev).2
      { st with s := { st.s with issues := st.s.issues.set i (Workflow.step (st.s.issues.getD i default) ev).1 } }
    rw [List.filterMap_append, filterMap_closeEffect]
    unfold roundCloses
    by_cases hr : ev.kind = Workflow.EventReport
    · simp only [ite_eq_left hr]
      rw [fold_answerRound]
      exact follows_trans h1 (fold_give_follows l _ _)
    · simp only [ite_eq_right hr, List.map_nil, List.append_nil]
      exact h1

/-- The route's state at the work point of `ref` before the owner check: the core's step there,
where `pointIssue` names its issue. -/
def pointRoute (l : Limits) (st : WorkflowRouting) (at_ : Time) (ref : ID) : WorkflowRouting :=
  match pointIssue ref with
  | some issue => core l st issue (Workflow.NewWorkPoint at_ ref.kind ref.subject ref.episode)
  | none => st

/-- The effects the route takes from the core's step at the work point of `ref` at `at_` (`taken`). -/
def pointTaken (s : WorkflowState) (at_ : Time) (ref : ID) : List Workflow.Effect :=
  match pointIssue ref with
  | some issue => stepTaken s.issues issue (Workflow.NewWorkPoint at_ ref.kind ref.subject ref.episode)
  | none => []

/-- After the issue's step, either retry the work-only episode or check the normal entry's owner. -/
def pointFollowUp (at_ : Time) (ref : ID) : TableEvent :=
  if ref.kind = Workflow.ObligationTechnicalRead then retryWorkEvent at_ ref else ownerCheckEvent at_ ref

theorem pointFollowUp_kind (at_ : Time) (ref : ID) :
    (pointFollowUp at_ ref).kind = "owner_check" ∨ (pointFollowUp at_ ref).kind = "retry_work" := by
  unfold pointFollowUp
  split
  · exact Or.inr rfl
  · exact Or.inl rfl

theorem pointFollowUp_ref (at_ : Time) (ref : ID) : (pointFollowUp at_ ref).ref = ref := by
  unfold pointFollowUp
  split <;> rfl

theorem pointFollowUp_normal (at_ : Time) (ref : ID) (hn : ¬ WorkOnlyKind ref.kind) :
    pointFollowUp at_ ref = ownerCheckEvent at_ ref :=
  if_neg (show ref.kind ≠ Workflow.ObligationTechnicalRead from hn)

theorem workPoint_route (l : Limits) (st : WorkflowRouting) (at_ : Time) (ref : ID) :
    workPoint l st at_ ref = give l (pointRoute l st at_ ref) (pointFollowUp at_ ref) := by
  by_cases hk : ref.kind = Workflow.ObligationStep ∨ ref.kind = "start" ∨ ref.kind = Workflow.ObligationTechnicalRead
  · rcases hc : cut ref.subject with ⟨issue, c⟩
    cases c <;> simp [workPoint, pointRoute, pointIssue, pointFollowUp, hk, hc]
  · simp [workPoint, pointRoute, pointIssue, pointFollowUp, hk]

theorem pointRoute_follows (l : Limits) (st : WorkflowRouting) (at_ : Time) (ref : ID) :
    Follows l st (pointRoute l st at_ ref) ((pointTaken st.s at_ ref).filterMap (c5Event at_)) := by
  unfold pointRoute pointTaken
  cases pointIssue ref with
  | none => exact ⟨rfl, fun f hf => Or.inl hf⟩
  | some issue => exact core_follows l st issue (Workflow.NewWorkPoint at_ ref.kind ref.subject ref.episode)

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
core's step there and the entry's follow-up event. -/
theorem table_cases (l : Limits) (st : WorkflowRouting) (e : TableEvent) :
    (¬ RunnerSends e ∧ table l st e = st) ∨
    (RunnerSends e ∧ (∀ a ∈ (stepTable l st.s.table e).2, a.kind ≠ "work_point") ∧
      table l st e = { s := { st.s with table := (stepTable l st.s.table e).1 },
                       effects := st.effects ++ (stepTable l st.s.table e).2.map ofTable }) ∨
    (∃ x, e.kind = "point" ∧ e.point = pointWork ∧ find? e.ref st.s.table.entries = some x ∧
      x.deliveryPoint ≤ e.at_ ∧ x.workDue = false ∧
      stepTable l st.s.table e =
        emit { st.s.table with entries := put e.ref { x with workDue := true } st.s.table.entries } []
          { kind := "work_point", ref := e.ref } ∧
      table l st e = give l (pointRoute l { st with s := { st.s with table := (stepTable l st.s.table e).1 } }
        e.at_ e.ref) (pointFollowUp e.at_ e.ref)) := by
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
      ∃ x, find? e.ref t.entries = some x ∧ x.deliveryPoint ≤ e.at_ ∧ x.workDue = false := by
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
    simp [stepPoint, hx, hpw, hat, hdue]
  exact ⟨{ id := t.lastEffect + 1, kind := "work_point", ref := e.ref },
    by rw [stepTable_point l _ _ hk, heq]; simp [emit], rfl⟩

/-! ## The routed step's table events -/

/-- A due technical point applies its workflow answer before retrying the same identity.
The retry event is harmless if that answer closed or withdrew the entry. -/
theorem technical_point_routed_then_retried (l : Limits) (st : WorkflowRouting) (e : TableEvent)
    (hk : WorkOnlyKind e.ref.kind) (due : reachesWork st.s.table e = true) :
    table l st e =
      give l (pointRoute l { st with s := { st.s with table := (stepTable l st.s.table e).1 } }
        e.at_ e.ref) (retryWorkEvent e.at_ e.ref) := by
  rcases table_cases l st e with ⟨untaken, -⟩ | ⟨_, quiet, -⟩ | ⟨x, he, hp, hx, hat, hd, -, eq⟩
  · exact (untaken ((reachesWork_iff _ _).mp due).1).elim
  · obtain ⟨a, ha, hw⟩ := reaches_work_point l st.s.table e due
    exact (quiet a ha hw).elim
  · have ht : e.ref.kind = Workflow.ObligationTechnicalRead := hk
    simpa [pointFollowUp, ht] using eq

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

theorem taken_workflow {s : WorkflowState} {e : WorkflowEvent} (hp : e.part = partWorkflow) :
    taken s e = stepTaken s.issues e.issue e.workflow := by
  simp [taken, hp]

theorem taken_point {s : WorkflowState} {e : WorkflowEvent} (hp : e.part = partTable)
    (hr : reachesWork s.table e.table = true) : taken s e = pointTaken s e.table.at_ e.table.ref := by
  simp only [taken, hp, partTable_ne, ↓reduceIte, hr, and_self, pointTaken]

theorem taken_none {s : WorkflowState} {e : WorkflowEvent} (hp : e.part ≠ partWorkflow)
    (hr : ¬ (e.part = partTable ∧ reachesWork s.table e.table = true)) : taken s e = [] := by
  simp only [taken, hp, ↓reduceIte, hr]

/-- A step of the workflow core: the table runs the events of the effects the route takes. -/
theorem route_workflow (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (hp : e.part = partWorkflow) :
    Follows l ⟨s, []⟩ ⟨(stepWorkflow l s e).1, (stepWorkflow l s e).2⟩
      ((taken s e).filterMap (c5Event e.workflow.«at»)) := by
  rw [taken_workflow hp]
  simp only [stepWorkflow, hp, ↓reduceIte]
  exact core_follows l ⟨s, []⟩ e.issue e.workflow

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
      rw [if_pos h]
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

theorem roundCloses_report {issue : String} {si next : Workflow.State} {ev : Workflow.Event}
    (h : ev.kind ≠ Workflow.EventReport) : roundCloses issue si next ev = [] := by
  simp [roundCloses, h]

theorem workPoint_not_report (at_ : Time) (k sub : String) (ep : Int64) :
    (Workflow.NewWorkPoint at_ k sub ep).kind ≠ Workflow.EventReport := by
  rw [show (Workflow.NewWorkPoint at_ k sub ep).kind = Workflow.EventWorkPoint from rfl]
  decide

/-- An effect the route takes is the core's own (a round effect as its round obligation's Open), or the round close
of a report. -/
theorem mem_taken {s : WorkflowState} {e : WorkflowEvent} {g : Workflow.Effect} (hg : g ∈ taken s e) :
    (∃ f ∈ answer s e, g = takeEffect (answeredIssue e) (answerOwner s e) f) ∨
      (∃ c ∈ answeredCloses s e, g = closeEffect c) := by
  by_cases hp : e.part = partWorkflow
  · rw [taken_workflow hp] at hg
    unfold stepTaken at hg
    split at hg
    · rename_i hf
      rcases List.mem_append.mp hg with hg | hg
      · obtain ⟨f, hf', rfl⟩ := List.mem_map.mp hg
        refine Or.inl ⟨f, ?_, ?_⟩
        · rw [(answer_workflow (s := s) hp).1]
          unfold coreAnswer
          rw [ite_eq_left ⟨hp, hf⟩]
          exact hf'
        · simp [answeredIssue, answerOwner, hp]
      · obtain ⟨c, hc, rfl⟩ := List.mem_map.mp hg
        refine Or.inr ⟨c, ?_, rfl⟩
        unfold answeredCloses
        rw [ite_eq_left ⟨hp, hf⟩]
        exact hc
    · simp at hg
  · by_cases hr : e.part = partTable ∧ reachesWork s.table e.table = true
    · rw [taken_point hr.1 hr.2] at hg
      unfold pointTaken at hg
      cases hpi : pointIssue e.table.ref with
      | none => rw [hpi] at hg; simp at hg
      | some issue =>
        rw [hpi] at hg
        dsimp only at hg
        unfold stepTaken at hg
        split at hg
        · rename_i hf
          rcases List.mem_append.mp hg with hg | hg
          · obtain ⟨f, hf', rfl⟩ := List.mem_map.mp hg
            refine Or.inl ⟨f, ?_, ?_⟩
            · rw [(answer_point (s := s) hr.1 hr.2).1]
              unfold pointAnswer
              rw [hpi]
              dsimp only
              rw [ite_eq_left hf]
              exact hf'
            · simp [answeredIssue, answerOwner, hp, hpi]
          · rw [roundCloses_report (workPoint_not_report _ _ _ _)] at hg
            simp at hg
        · simp at hg
    · rw [taken_none hp hr] at hg; simp at hg

/-- The effects the route takes are the core's answer, each round effect as its round obligation's Open, then the
round closes of a report. -/
theorem taken_eq (s : WorkflowState) (e : WorkflowEvent) :
    taken s e = (answer s e).map (takeEffect (answeredIssue e) (answerOwner s e)) ++
      (answeredCloses s e).map closeEffect := by
  by_cases hp : e.part = partWorkflow
  · rw [taken_workflow hp, (answer_workflow (s := s) hp).1]
    unfold stepTaken coreAnswer answeredCloses
    by_cases hf : (issueIndex s.issues e.issue).2 = true
    · simp [hp, hf, answeredIssue, answerOwner]
    · simp [hp, hf]
  · have hc : answeredCloses s e = [] := by simp [answeredCloses, hp]
    rw [hc, List.map_nil, List.append_nil]
    by_cases hr : e.part = partTable ∧ reachesWork s.table e.table = true
    · rw [taken_point hr.1 hr.2, (answer_point (s := s) hr.1 hr.2).1]
      unfold pointTaken pointAnswer
      cases hpi : pointIssue e.table.ref with
      | none => rfl
      | some issue =>
        dsimp only
        unfold stepTaken
        by_cases hf : (issueIndex s.issues issue).2 = true
        · rw [ite_eq_left hf, ite_eq_left hf, roundCloses_report (workPoint_not_report _ _ _ _)]
          simp [answeredIssue, answerOwner, hp, hpi]
        · rw [ite_eq_right hf, ite_eq_right hf]
          rfl
    · rw [taken_none hp hr, answer_none hp hr]
      rfl

theorem take_mem_taken {s : WorkflowState} {e : WorkflowEvent} {f : Workflow.Effect} (hf : f ∈ answer s e) :
    takeEffect (answeredIssue e) (answerOwner s e) f ∈ taken s e := by
  rw [taken_eq]
  exact List.mem_append_left _ (List.mem_map_of_mem hf)

theorem close_mem_taken {s : WorkflowState} {e : WorkflowEvent} {c : Core.Close} (hc : c ∈ answeredCloses s e) :
    closeEffect c ∈ taken s e := by
  rw [taken_eq]
  exact List.mem_append_right _ (List.mem_map_of_mem hc)

theorem answeredCloses_shape {s : WorkflowState} {e : WorkflowEvent} {c : Core.Close} (hc : c ∈ answeredCloses s e) :
    e.part = partWorkflow ∧ c.kind = "round" ∧ c.outcome = Answered := by
  unfold answeredCloses at hc
  split at hc
  · rename_i h
    unfold roundCloses at hc
    split at hc
    · obtain ⟨t, -, rfl⟩ := List.mem_map.mp hc
      exact ⟨h.1, rfl, rfl⟩
    · simp at hc
  · simp at hc

theorem answers_of_taken {s : WorkflowState} {e : WorkflowEvent} {g : Workflow.Effect} (hg : g ∈ taken s e) :
    answers s e = true := by
  rcases mem_taken hg with ⟨f, hf, -⟩ | ⟨c, hc, -⟩
  · exact (mem_answer hf).1
  · simp [answers, (answeredCloses_shape hc).1]

theorem takeEffect_of_ne {issue owner : String} {f : Workflow.Effect} (h : f.kind ≠ Workflow.EffectRound) :
    takeEffect issue owner f = f := by
  simp [takeEffect, h]

theorem takeEffect_round {issue owner : String} {f : Workflow.Effect} (h : f.kind = Workflow.EffectRound) :
    takeEffect issue owner f =
      { (default : Workflow.Effect) with kind := Workflow.EffectOpen, «open» := roundOpen issue owner f } := by
  simp [takeEffect, h]

theorem takeEffect_kind_round {issue owner : String} {f : Workflow.Effect} (h : f.kind = Workflow.EffectRound) :
    (takeEffect issue owner f).kind = Workflow.EffectOpen := by
  rw [takeEffect_round h]

theorem closeEffect_kind (c : Core.Close) : (closeEffect c).kind = Workflow.EffectClose := rfl

/-- Each Open the route takes is a step's or a held start's the core answers, or a round effect's round obligation:
no `until`, owed by the issue's owner, with its kind's bound. -/
theorem taken_open {s : WorkflowState} {e : WorkflowEvent} {g : Workflow.Effect} (hg : g ∈ taken s e)
    (hk : g.kind = Workflow.EffectOpen) :
    g.open.until = 0 ∧ g.open.owner = answerOwner s e ∧
      (g.open.kind = Workflow.ObligationStep ∧ g.open.workLimit = DeliverBound ∨
       g.open.kind = "start" ∧ g.open.workLimit = StartBound ∨
       g.open.kind = "round" ∧ g.open.workLimit = StartBound) := by
  rcases mem_taken hg with ⟨f, hf, rfl⟩ | ⟨c, -, rfl⟩
  · by_cases hr : f.kind = Workflow.EffectRound
    · rw [takeEffect_round hr]
      exact ⟨rfl, rfl, Or.inr (Or.inr ⟨rfl, rfl⟩)⟩
    · rw [takeEffect_of_ne hr] at hk ⊢
      obtain ⟨hu, ho, hb⟩ := core_open (mem_answer hf).2 hk
      exact ⟨hu, ho, hb.elim Or.inl (fun h => Or.inr (Or.inl h))⟩
  · exact absurd ((closeEffect_kind c).symm.trans hk) (by decide)

theorem taken_open_valid (l : Limits) {s : WorkflowState} {e : WorkflowEvent} {g : Workflow.Effect}
    (hg : g ∈ taken s e) (hk : g.kind = Workflow.EffectOpen) : OpenValid l g.open := by
  obtain ⟨-, -, hb⟩ := taken_open hg hk
  rintro ⟨-, hn⟩
  rcases hb with ⟨-, hb⟩ | ⟨-, hb⟩ | ⟨-, hb⟩
  · rw [hb, work_deliver] at hn; cases hn
  · rw [hb, work_start] at hn; cases hn
  · rw [hb, work_start] at hn; cases hn

/-- Each Close the route takes is one the core answers or the round close of a report: valid either way. -/
theorem taken_close_valid {s : WorkflowState} {e : WorkflowEvent} {g : Workflow.Effect} (hg : g ∈ taken s e)
    (hk : g.kind = Workflow.EffectClose) : validOutcome g.close.kind g.close.outcome = true := by
  rcases mem_taken hg with ⟨f, hf, rfl⟩ | ⟨c, hc, rfl⟩
  · by_cases hr : f.kind = Workflow.EffectRound
    · exact absurd ((takeEffect_kind_round hr).symm.trans hk) (by decide)
    · rw [takeEffect_of_ne hr] at hk ⊢
      exact core_close_valid (mem_answer hf).2 hk
  · obtain ⟨-, hkind, hout⟩ := answeredCloses_shape hc
    simp [closeEffect, hkind, hout, validOutcome, Answered]

/-- Each Moot the route takes is one the core answers. -/
theorem taken_moot {s : WorkflowState} {e : WorkflowEvent} {g : Workflow.Effect} (hg : g ∈ taken s e)
    (hk : g.kind = Workflow.EffectMoot) : g ∈ answer s e := by
  rcases mem_taken hg with ⟨f, hf, rfl⟩ | ⟨c, -, rfl⟩
  · by_cases hr : f.kind = Workflow.EffectRound
    · exact absurd ((takeEffect_kind_round hr).symm.trans hk) (by decide)
    · rw [takeEffect_of_ne hr]; exact hf
  · exact absurd ((closeEffect_kind c).symm.trans hk) (by decide)

/-- Each Close the route takes names a kind it opens: a step's or a held start's of the core, or a round's. -/
theorem taken_close_kind {s : WorkflowState} {e : WorkflowEvent} {g : Workflow.Effect} (hg : g ∈ taken s e)
    (hk : g.kind = Workflow.EffectClose) : OpenedKind g.close.kind := by
  rcases mem_taken hg with ⟨f, hf, rfl⟩ | ⟨c, hc, rfl⟩
  · by_cases hr : f.kind = Workflow.EffectRound
    · exact absurd ((takeEffect_kind_round hr).symm.trans hk) (by decide)
    · rw [takeEffect_of_ne hr] at hk ⊢
      rcases Workflow.close_only_at_outcome _ _ f (mem_answer hf).2 hk with ⟨o, _, hc, _⟩ | ⟨hkind, -⟩
      · have hkind : f.close.kind = Workflow.ObligationStep := by rw [hc]
        exact Or.inl hkind
      · exact Or.inr (Or.inl hkind)
  · exact Or.inr (Or.inr (answeredCloses_shape hc).2.1)

/-- Each routed step is a run of the table: the runner's own event first, where it is one; then the
events of the effects the route takes from the core's step (`taken`), at its runner time; then, where the runner's
point event reached a work point, the owner check. -/
theorem route_split (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    ∃ pre post, Follows l ⟨s, []⟩ ⟨(stepWorkflow l s e).1, (stepWorkflow l s e).2⟩
        (pre ++ (taken s e).filterMap (c5Event (answerAt e)) ++ post) ∧
      (∀ ev ∈ pre, e.part = partTable ∧ ev = e.table ∧ RunnerSends ev) ∧
      (∀ ev ∈ post, e.part = partTable ∧ ev = pointFollowUp e.table.at_ e.table.ref) := by
  by_cases hw : e.part = partWorkflow
  · have hat := (answer_workflow (s := s) hw).2
    refine ⟨[], [], ?_, fun ev hev => by simp at hev, fun ev hev => by simp at hev⟩
    rw [hat]
    simpa using route_workflow l s e hw
  by_cases ht : e.part = partTable
  · rw [route_table l s e ht]
    rcases table_cases l ⟨s, []⟩ e.table with ⟨hn, h⟩ | ⟨hs, hnw, h⟩ |
        ⟨x, hkp, hpw, hx, hat, hdue, heq, h⟩
    · have hr : ¬ (e.part = partTable ∧ reachesWork s.table e.table = true) := fun hr =>
        hn ((reachesWork_iff _ _).1 hr.2).1
      rw [taken_none hw hr, h]
      exact ⟨[], [], ⟨rfl, fun f hf => Or.inl hf⟩, fun ev hev => by simp at hev,
        fun ev hev => by simp at hev⟩
    · have hr : ¬ (e.part = partTable ∧ reachesWork s.table e.table = true) := fun hr => by
        obtain ⟨a, ha, hk⟩ := reaches_work_point l s.table e.table hr.2
        exact hnw a ha hk
      rw [taken_none hw hr, h]
      refine ⟨[e.table], [], ⟨by simp [runOf], fun f hf => ?_⟩,
        fun ev hev => ⟨ht, by simpa using hev, by rw [List.mem_singleton.mp hev]; exact hs⟩,
        fun ev hev => by simp at hev⟩
      simp only [List.nil_append, List.mem_map] at hf
      obtain ⟨a, ha, rfl⟩ := hf
      exact Or.inr (Or.inr ⟨rfl, s.table, e.table, by simp, ha⟩)
    · have hr : reachesWork s.table e.table = true :=
        (reachesWork_iff _ _).2 ⟨hkp, hpw, x, hx, hat, hdue⟩
      have hat' := (answer_point (s := s) ht hr).2
      rw [taken_point ht hr, hat', h]
      have h1 : Follows l ⟨s, []⟩ ⟨{ s with table := (stepTable l s.table e.table).1 }, []⟩ [e.table] :=
        ⟨rfl, fun f hf => by simp at hf⟩
      have h2 := pointRoute_follows l ⟨{ s with table := (stepTable l s.table e.table).1 }, []⟩ e.table.at_
        e.table.ref
      have h3 := follows_trans (follows_trans h1 h2) (give_follows l _ (pointFollowUp e.table.at_ e.table.ref))
      refine ⟨[e.table], [pointFollowUp e.table.at_ e.table.ref], ?_,
        fun ev hev => ⟨ht, by simpa using hev, by rw [List.mem_singleton.mp hev]; exact hkp⟩,
        fun ev hev => ⟨ht, List.mem_singleton.mp hev⟩⟩
      simpa [pointTaken] using h3
  · have hr : ¬ (e.part = partTable ∧ reachesWork s.table e.table = true) := fun hr => ht hr.1
    rw [taken_none hw hr, route_other l s e hw ht]
    exact ⟨[], [], ⟨rfl, fun f hf => Or.inl hf⟩, fun ev hev => by simp at hev, fun ev hev => by simp at hev⟩

/-- Each routed step is a run of the table through the events C5 allows: the event of an effect the route takes,
the runner's point event, or an owner check. -/
theorem route_follows (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    ∃ evs, Follows l ⟨s, []⟩ ⟨(stepWorkflow l s e).1, (stepWorkflow l s e).2⟩ evs ∧
      ∀ ev ∈ evs, (answers s e = true ∧ ∃ f ∈ taken s e, c5Event (answerAt e) f = some ev) ∨
        (e.part = partTable ∧ ev = e.table ∧ RunnerSends ev) ∨
        (e.part = partTable ∧ ev = pointFollowUp e.table.at_ e.table.ref) := by
  obtain ⟨pre, post, hF, hpre, hpost⟩ := route_split l s e
  refine ⟨_, hF, fun ev hev => ?_⟩
  simp only [List.mem_append] at hev
  rcases hev with (hev | hev) | hev
  · exact Or.inr (Or.inl (hpre ev hev))
  · obtain ⟨f, hf, hc⟩ := List.mem_filterMap.mp hev
    exact Or.inl ⟨answers_of_taken hf, f, hf, hc⟩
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
  st'.s.table = runOf stepTable l st.s.table evs ∧
  (∀ f ∈ st.effects, f ∈ st'.effects) ∧
  (∀ f ∈ st'.effects, f ∈ st.effects ∨ f.part = partWorkflow ∨
    f.part = partTable ∧ ∃ k ev, evs[k]? = some ev ∧
      f.table ∈ (stepTable l (runOf stepTable l st.s.table (evs.take k)) ev).2) ∧
  (∀ k ev, evs[k]? = some ev → ∀ a ∈ (stepTable l (runOf stepTable l st.s.table (evs.take k)) ev).2,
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
  refine ⟨by rw [t2, t1, runOf_append], fun f hf => m2 f (m1 f hf), fun f hf => ?_,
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
      rw [ht, runOf_append, ← t1]
      exact ha
  · rcases idx_split hk with ⟨hk1, ht⟩ | ⟨k2, rfl, hk2, ht⟩
    · rw [ht] at ha
      exact m2 _ (i1 k ev hk1 a ha hw)
    · rw [ht, runOf_append, ← t1] at ha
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

theorem coreEffect_traced (l : Limits) (issue owner : String) (at_ : Time) (st : WorkflowRouting)
    (f : Workflow.Effect) :
    Traced l st (coreEffect l issue owner at_ st f) (c5Event at_ (takeEffect issue owner f)).toList := by
  rw [coreEffect_eq]
  cases c5Event at_ (takeEffect issue owner f) with
  | some ev => exact give_traced l st ev
  | none =>
    refine ⟨rfl, fun g hg => List.mem_append_left _ hg, fun g hg => ?_, fun k ev hk => by simp at hk⟩
    simp only [List.mem_append, List.mem_singleton] at hg
    rcases hg with hg | rfl
    · exact Or.inl hg
    · exact Or.inr (Or.inl rfl)

theorem fold_traced (l : Limits) (issue owner : String) (at_ : Time) : ∀ (effs : List Workflow.Effect)
    (st : WorkflowRouting), Traced l st (effs.foldl (coreEffect l issue owner at_) st)
      ((effs.map (takeEffect issue owner)).filterMap (c5Event at_))
  | [], st => traced_refl l st
  | f :: fs, st => by
    have h := traced_trans (coreEffect_traced l issue owner at_ st f) (fold_traced l issue owner at_ fs _)
    rw [List.foldl_cons, List.map_cons, List.filterMap_cons]
    cases hc : c5Event at_ (takeEffect issue owner f) with
    | none => simpa [hc] using h
    | some ev => simpa [hc] using h

theorem fold_give_traced (l : Limits) : ∀ (evs : List TableEvent) (st : WorkflowRouting),
    Traced l st (evs.foldl (give l) st) evs
  | [], st => traced_refl l st
  | ev :: evs, st => by
    have h := traced_trans (give_traced l st ev) (fold_give_traced l evs _)
    simpa using h

theorem core_traced (l : Limits) (st : WorkflowRouting) (issue : String) (ev : Workflow.Event) :
    Traced l st (core l st issue ev) ((stepTaken st.s.issues issue ev).filterMap (c5Event ev.«at»)) := by
  unfold core stepTaken
  rcases hi : issueIndex st.s.issues issue with ⟨i, found⟩
  cases found
  · simp only [Bool.not_false, Bool.false_eq_true, ↓reduceIte, List.filterMap_nil]
    exact traced_refl l st
  · simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    have h1 := fold_traced l issue (st.s.issues.getD i default).owner ev.«at»
      (Workflow.step (st.s.issues.getD i default) ev).2
      { st with s := { st.s with issues := st.s.issues.set i (Workflow.step (st.s.issues.getD i default) ev).1 } }
    rw [List.filterMap_append, filterMap_closeEffect]
    unfold roundCloses
    by_cases hr : ev.kind = Workflow.EventReport
    · simp only [ite_eq_left hr]
      rw [fold_answerRound]
      exact traced_trans h1 (fold_give_traced l _ _)
    · simp only [ite_eq_right hr, List.map_nil, List.append_nil]
      exact h1

theorem pointRoute_traced (l : Limits) (st : WorkflowRouting) (at_ : Time) (ref : ID) :
    Traced l st (pointRoute l st at_ ref) ((pointTaken st.s at_ ref).filterMap (c5Event at_)) := by
  unfold pointRoute pointTaken
  cases pointIssue ref with
  | none => exact traced_refl l st
  | some issue => exact core_traced l st issue (Workflow.NewWorkPoint at_ ref.kind ref.subject ref.episode)

/-- Each routed step, event by event: the runner's own event first, where it is one; then the
events of the effects the route takes from the core's step at its runner time; then, where the runner's point
event reached a work point, the owner check. The runner's event is a work point's, or the route took
nothing and no owner check follows. -/
theorem route_traced (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    ∃ pre post, Traced l ⟨s, []⟩ ⟨(stepWorkflow l s e).1, (stepWorkflow l s e).2⟩
        (pre ++ (taken s e).filterMap (c5Event (answerAt e)) ++ post) ∧
      (∀ ev ∈ pre, e.part = partTable ∧ ev = e.table ∧ RunnerSends ev) ∧
      (∀ ev ∈ post, e.part = partTable ∧ ev = pointFollowUp e.table.at_ e.table.ref) ∧
      ((∀ ev ∈ pre, ev.point = pointWork) ∨ (taken s e = [] ∧ post = [])) := by
  by_cases hw : e.part = partWorkflow
  · have hat := (answer_workflow (s := s) hw).2
    refine ⟨[], [], ?_, fun ev hev => by simp at hev, fun ev hev => by simp at hev,
      Or.inl fun ev hev => by simp at hev⟩
    have h := core_traced l ⟨s, []⟩ e.issue e.workflow
    simp only [stepWorkflow, hw, ↓reduceIte]
    rw [taken_workflow hw, hat]
    simpa using h
  by_cases ht : e.part = partTable
  · rw [route_table l s e ht]
    rcases table_cases l ⟨s, []⟩ e.table with ⟨hn, h⟩ | ⟨hs, hnw, h⟩ |
        ⟨x, hkp, hpw, hx, hat, hdue, heq, h⟩
    · have hr : ¬ (e.part = partTable ∧ reachesWork s.table e.table = true) := fun hr =>
        hn ((reachesWork_iff _ _).1 hr.2).1
      rw [taken_none hw hr, h]
      exact ⟨[], [], traced_refl l _, fun ev hev => by simp at hev, fun ev hev => by simp at hev,
        Or.inl fun ev hev => by simp at hev⟩
    · have hr : ¬ (e.part = partTable ∧ reachesWork s.table e.table = true) := fun hr => by
        obtain ⟨a, ha, hk⟩ := reaches_work_point l s.table e.table hr.2
        exact hnw a ha hk
      rw [taken_none hw hr, h]
      refine ⟨[e.table], [], ⟨by simp [runOf], fun f hf => by simp at hf, fun f hf => ?_,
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
          exact List.mem_map_of_mem (by simpa [runOf] using ha)
        | succ k => simp at hk
    · have hr : reachesWork s.table e.table = true :=
        (reachesWork_iff _ _).2 ⟨hkp, hpw, x, hx, hat, hdue⟩
      have hat' := (answer_point (s := s) ht hr).2
      rw [taken_point ht hr, hat', h]
      have h1 : Traced l ⟨s, []⟩ ⟨{ s with table := (stepTable l s.table e.table).1 }, []⟩
          [e.table] := by
        refine ⟨by simp [runOf], fun f hf => by simp at hf, fun f hf => by simp at hf,
          fun k ev hk a ha hw => ?_⟩
        cases k with
        | zero =>
          simp only [List.getElem?_cons_zero, Option.some.injEq] at hk
          subst hk
          simp only [List.take_zero, runOf] at ha
          simp only at heq
          rw [heq] at ha
          simp only [emit, List.nil_append, List.mem_singleton] at ha
          exact absurd (by rw [ha]) hw
        | succ k => simp at hk
      have h2 := pointRoute_traced l ⟨{ s with table := (stepTable l s.table e.table).1 }, []⟩
        e.table.at_ e.table.ref
      have h3 := traced_trans (traced_trans h1 h2)
        (give_traced l _ (pointFollowUp e.table.at_ e.table.ref))
      refine ⟨[e.table], [pointFollowUp e.table.at_ e.table.ref], ?_,
        fun ev hev => ⟨ht, by simpa using hev, by rw [List.mem_singleton.mp hev]; exact hkp⟩,
        fun ev hev => ⟨ht, List.mem_singleton.mp hev⟩,
        Or.inl fun ev hev => by rw [List.mem_singleton.mp hev]; exact hpw⟩
      simpa [pointTaken] using h3
  · have hr : ¬ (e.part = partTable ∧ reachesWork s.table e.table = true) := fun hr => ht hr.1
    rw [taken_none hw hr, route_other l s e hw ht]
    exact ⟨[], [], traced_refl l _, fun ev hev => by simp at hev, fun ev hev => by simp at hev,
      Or.inl fun ev hev => by simp at hev⟩

/-- Each event of a routed step, by its source: the runner's own event, the event of an effect the route takes, or
an owner check. -/
theorem route_event {s : WorkflowState} {e : WorkflowEvent} {pre post : List TableEvent}
    (hpre : ∀ ev ∈ pre, e.part = partTable ∧ ev = e.table ∧ RunnerSends ev)
    (hpost : ∀ ev ∈ post, e.part = partTable ∧ ev = pointFollowUp e.table.at_ e.table.ref) {ev : TableEvent}
    (hev : ev ∈ pre ++ (taken s e).filterMap (c5Event (answerAt e)) ++ post) :
    (e.part = partTable ∧ ev = e.table ∧ RunnerSends ev) ∨
      (∃ g ∈ taken s e, c5Event (answerAt e) g = some ev) ∨
      (e.part = partTable ∧ ev = pointFollowUp e.table.at_ e.table.ref) := by
  simp only [List.mem_append] at hev
  rcases hev with (hev | hev) | hev
  · exact Or.inl (hpre ev hev)
  · exact Or.inr (Or.inl (List.mem_filterMap.mp hev))
  · exact Or.inr (Or.inr (hpost ev hev))

theorem runOf_split (l : Limits) (t : Table) (evs : List TableEvent) (k : Nat) (ev : TableEvent)
    (hk : evs[k]? = some ev) :
    runOf stepTable l t evs =
      runOf stepTable l (stepTable l (runOf stepTable l t (evs.take k)) ev).1 (evs.drop (k + 1)) := by
  conv => lhs; rw [← List.take_append_drop (k + 1) evs]
  rw [runOf_append, List.take_add_one, hk, Option.toList_some, runOf_append_single]

/-! ## What each table event answers -/

theorem stepPoint_kinds (t : Table) (at_ : Time) (id : ID) (p : String) (a : TableEffect)
    (ha : a ∈ (stepPoint t at_ id p).2) :
    a.kind = "work_point" ∨ a.kind = "issue_alert" ∨ a.kind = "outage_join" := by
  unfold stepPoint at ha
  split at ha
  · split at ha
    · simp at ha
    · split at ha
      · simp only [emit, List.nil_append, List.mem_singleton] at ha; rw [ha]; exact Or.inl rfl
      · split at ha
        · simp only [emit, List.nil_append, List.mem_singleton] at ha; rw [ha]
          exact Or.inr (Or.inl rfl)
        · split at ha
          · simp only [emit, List.nil_append, List.mem_singleton] at ha; rw [ha]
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
  rcases step_cases l t ev with h | ⟨_, h⟩ | ⟨id, _, _, _, h⟩ | ⟨id, _, _, h⟩ | ⟨hkp, _⟩ |
      ⟨hko, _⟩ | ⟨_, _, h⟩ | ⟨_, _, h⟩ | ⟨hretry, _⟩
  · rw [h] at ha; simp at ha
  · rw [h] at ha
    rcases stepOpen_cases l t ev.at_ ev.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ | ⟨_, _, _, _, _, heff⟩
    · rw [h'] at ha; simp at ha
    · rw [h'] at ha
      simp only [emit, List.nil_append, List.mem_singleton] at ha
      rw [ha]; exact Or.inr (Or.inl rfl)
    · rw [heff] at ha
      by_cases hn : WorkOnlyKind ev.open_.kind
      · simp [hn] at ha
        exact Or.inl (by rw [ha])
      · simp [hn] at ha
        rcases ha with ha | ha | ha <;> (rw [ha]; exact Or.inl rfl)
  · rw [h] at ha; rw [prune_effects t id a ha]; exact Or.inr (Or.inr (Or.inl rfl))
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
  · rcases hk with h1 | h1 | h1 <;> rw [h1] at hretry <;> exact absurd hretry (by decide)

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
    (ha : a ∈ (stepTable l t ev).2) (hk : a.kind = "ask_point") (normal : ¬ WorkOnlyKind a.ref.kind) :
    ev.kind = "open" ∧ a.ref = openID ev.open_ ∧
      ((a.point = pointWork ∧ a.at_ = (newEntry l ev.at_ (workOf l ev.at_ ev.open_) ev.open_).workPoint) ∨
       (a.point = pointAlert ∧
         a.at_ = (newEntry l ev.at_ (workOf l ev.at_ ev.open_) ev.open_).alertPoint) ∨
       (a.point = pointOutage ∧
         a.at_ = (newEntry l ev.at_ (workOf l ev.at_ ev.open_) ev.open_).outagePoint)) := by
  rcases step_cases l t ev with h | ⟨hko, h⟩ | ⟨id, _, _, _, h⟩ | ⟨id, _, _, h⟩ | ⟨_, h⟩ | ⟨_, h⟩ |
      ⟨_, _, h⟩ | ⟨_, _, h⟩ | ⟨_, h⟩ <;>
    rw [h] at ha
  · simp at ha
  · rcases stepOpen_cases l t ev.at_ ev.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ | ⟨_, _, _, _, _, heff⟩
    · rw [h'] at ha; simp at ha
    · rw [h'] at ha
      simp only [emit, List.nil_append, List.mem_singleton] at ha
      rw [ha] at hk; simp at hk
    · rw [heff] at ha
      by_cases hn : WorkOnlyKind ev.open_.kind
      · simp [hn] at ha
        subst a
        exact ⟨hko, rfl, Or.inl ⟨rfl, rfl⟩⟩
      · simp [hn] at ha
        rcases ha with rfl | rfl | rfl
        · exact ⟨hko, rfl, Or.inl ⟨rfl, rfl⟩⟩
        · exact ⟨hko, rfl, Or.inr (Or.inl ⟨rfl, rfl⟩)⟩
        · exact ⟨hko, rfl, Or.inr (Or.inr ⟨rfl, rfl⟩)⟩
  · rw [prune_effects t id a ha] at hk; simp at hk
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
  · rcases stepRetryWork_cases t ev.at_ ev.ref with h' | ⟨_, _, _, kind, h'⟩ <;> rw [h'] at ha
    · simp at ha
    · simp [emit] at ha
      subst a
      exact (normal kind).elim

/-- A valid Open above its Highest asks for each of the three points of the entry it makes. -/
theorem stepOpen_asks (l : Limits) (t : Table) (ev : TableEvent) (hk : ev.kind = "open")
    (habove : above t.highest (openID ev.open_) = true) (hvalid : OpenValid l ev.open_)
    (normal : ¬ WorkOnlyKind ev.open_.kind) :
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
    simp only [normal, ↓reduceIte, List.singleton_append]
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
      ⟨hkc, h⟩ | ⟨hkm, _, h⟩ | ⟨hkc, _, h⟩ | ⟨hretry, h⟩
  · rw [h] at ha; simp at ha
  · have hc := c5_answer_kind l t ev a (Or.inl hko) ha
    rw [hko]; exact Or.inl ⟨by decide, by decide, hc⟩
  · have hk3 : ev.kind ≠ "point" ∧ ev.kind ≠ "owner_check" := by
      rcases hp with ⟨h1, -⟩ | ⟨h1, -⟩ <;> rw [h1] <;> exact ⟨by decide, by decide⟩
    rw [h] at ha
    exact Or.inl ⟨hk3.1, hk3.2, by rw [prune_effects t id a ha]; exact Or.inr (Or.inr (Or.inl rfl))⟩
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
  · rw [h] at ha
    rcases stepRetryWork_cases t ev.at_ ev.ref with h' | ⟨_, _, _, _, h'⟩ <;> rw [h'] at ha
    · simp at ha
    · simp [emit] at ha
      subst a
      rw [hretry]
      exact Or.inl ⟨by decide, by decide, Or.inl rfl⟩

/-- Only a point event of an entry's alert point, at or after it, of an entry not yet alerted,
answers `issue_alert`, and it names no recipient. -/
theorem issue_alert_from (l : Limits) (t : Table) (ev : TableEvent) (a : TableEffect)
    (ha : a ∈ (stepTable l t ev).2) (hk : a.kind = "issue_alert") :
    ev.kind = "point" ∧ ev.point = pointAlert ∧ a.ref = ev.ref ∧ a.to = "" ∧
      ∃ x, find? ev.ref t.entries = some x ∧ x.alertPoint ≤ ev.at_ ∧ x.alerted = false := by
  have outcome := effect_justified l t ev a ha
  unfold EffectJustified at outcome
  rcases outcome with ⟨kind, -⟩ | ⟨kind, -⟩ | ⟨kind, -⟩ | ⟨-, he, hp, href, to, x, hx, hd, hat⟩ |
    ⟨kind, -⟩ | ⟨kind, -⟩ | ⟨kind, -⟩ | ⟨kind, -⟩ | ⟨kind, -⟩ | ⟨kind, -⟩ | ⟨kind, -⟩
  all_goals try (rw [hk] at kind; simp at kind; done)
  exact ⟨he, hp, href, to, x, hx, hat, hd⟩

/-- Only a point event of an entry's outage point, at or after it, while the entry is in no item,
answers `outage_join`: with the item the step leaves open, never 0. -/
theorem outage_join_from (l : Limits) (t : Table) (ev : TableEvent) (a : TableEffect)
    (ha : a ∈ (stepTable l t ev).2) (hk : a.kind = "outage_join") :
    ev.kind = "point" ∧ ev.point = pointOutage ∧ a.ref = ev.ref ∧ a.item ≠ 0 ∧
      a.item = (stepTable l t ev).1.outage ∧
      ∃ x, find? ev.ref t.entries = some x ∧ x.outagePoint ≤ ev.at_ ∧ x.outage = 0 := by
  have outcome := effect_justified l t ev a ha
  unfold EffectJustified at outcome
  rcases outcome with ⟨kind, -⟩ | ⟨kind, -⟩ | ⟨kind, -⟩ | ⟨kind, -⟩ |
    ⟨-, he, hp, href, hne, hitem, x, hx, hd, hat⟩ | ⟨kind, -⟩ |
    ⟨kind, -⟩ | ⟨kind, -⟩ | ⟨kind, -⟩ | ⟨kind, -⟩ | ⟨kind, -⟩
  all_goals try (rw [hk] at kind; simp at kind; done)
  exact ⟨he, hp, href, hne, hitem, x, hx, hat, hd⟩

theorem route_prune_end (t : Table) (id : ID) (a : TableEffect) (ha : a ∈ (prune t id).2) :
    a.item = t.outage ∧ t.outage ≠ 0 ∧ (prune t id).1.outage = 0 ∧
      ∀ y ∈ (prune t id).1.entries, y.outage ≠ t.outage := by
  by_cases h0 : t.outage = 0
  · simp [prune, h0] at ha
  · cases hany : anyIn t.outage (removeAll id t.entries)
    · simp only [prune, h0, hany, Bool.false_eq_true, or_self, ↓reduceIte, emit, List.nil_append,
        List.mem_singleton] at ha
      subst ha
      refine ⟨rfl, h0, by simp [prune, h0, hany, emit], ?_⟩
      rw [prune_entries]
      exact anyIn_false hany
    · simp [prune, hany] at ha

/-- Only the end of an entry by a permitted end, where it was the last of the open outage item,
answers `outage_end`: of that item, which the step closes with no entry left in it. -/
theorem outage_end_from (l : Limits) (t : Table) (ev : TableEvent) (a : TableEffect)
    (ha : a ∈ (stepTable l t ev).2) (hk : a.kind = "outage_end") :
    ev.kind ≠ "point" ∧ a.item = t.outage ∧ t.outage ≠ 0 ∧ (stepTable l t ev).1.outage = 0 ∧
      ∀ y ∈ (stepTable l t ev).1.entries, y.outage ≠ t.outage := by
  rcases step_cases l t ev with h | ⟨_, h⟩ | ⟨id, _, _, hp, h⟩ | ⟨id, _, _, h⟩ | ⟨_, h⟩ | ⟨_, h⟩ |
      ⟨_, _, h⟩ | ⟨_, _, h⟩ | ⟨_, h⟩ <;>
    rw [h] at ha ⊢
  · simp at ha
  · rcases stepOpen_cases l t ev.at_ ev.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ | ⟨_, _, _, _, _, heff⟩
    · rw [h'] at ha; simp at ha
    · rw [h'] at ha
      simp only [emit, List.nil_append, List.mem_singleton] at ha
      rw [ha] at hk; simp at hk
    · rw [heff] at ha
      by_cases hn : WorkOnlyKind ev.open_.kind
      · simp [hn] at ha
        simp [ha] at hk
      · simp [hn] at ha
        rcases ha with ha | ha | ha <;> simp [ha] at hk
  · have hk3 : ev.kind ≠ "point" := by
      rcases hp with ⟨h1, -⟩ | ⟨h1, -⟩ <;> rw [h1] <;> decide
    exact ⟨hk3, route_prune_end t id a ha⟩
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
  · rcases stepRetryWork_cases t ev.at_ ev.ref with h' | ⟨_, _, _, _, h'⟩ <;> rw [h'] at ha
    · simp at ha
    · simp [emit] at ha
      simp [ha] at hk

/-! ## The outage item through a run -/

/-- A table event that joins no entry to an outage item: anything but a point event of an outage
point. -/
def NoJoin (ev : TableEvent) : Prop := ev.kind ≠ "point" ∨ ev.point ≠ pointOutage

theorem stepPoint_noJoin (t : Table) (at_ : Time) (id : ID) (p : String) (hp : p ≠ pointOutage) :
    (stepPoint t at_ id p).1.outage = t.outage ∧
    ∀ y ∈ (stepPoint t at_ id p).1.entries, ∃ z ∈ t.entries, y.outage = z.outage := by
  unfold stepPoint
  split
  · rename_i x hx
    split
    · exact ⟨rfl, fun y hy => ⟨y, hy, rfl⟩⟩
    · split
      · refine ⟨rfl, fun y hy => ?_⟩
        rcases mem_put hy with rfl | hy
        · exact ⟨x, find?_mem hx, rfl⟩
        · exact ⟨y, hy, rfl⟩
      · split
        · refine ⟨rfl, fun y hy => ?_⟩
          rcases mem_put hy with rfl | hy
          · exact ⟨x, find?_mem hx, rfl⟩
          · exact ⟨y, hy, rfl⟩
        · split
          · rename_i h; exact absurd h.1 hp
          · exact ⟨rfl, fun y hy => ⟨y, hy, rfl⟩⟩
  · exact ⟨rfl, fun y hy => ⟨y, hy, rfl⟩⟩

/-- An event that joins no entry keeps the open item or closes it, and each entry after it is in
no item or in the item of an entry before it. -/
theorem noJoin_step (l : Limits) (t : Table) (ev : TableEvent) (hj : NoJoin ev) :
    ((stepTable l t ev).1.outage = t.outage ∨ (stepTable l t ev).1.outage = 0) ∧
    ∀ y ∈ (stepTable l t ev).1.entries, y.outage = 0 ∨ ∃ z ∈ t.entries, y.outage = z.outage := by
  rcases step_cases l t ev with h | ⟨_, h⟩ | ⟨id, _, _, _, h⟩ | ⟨id, _, _, h⟩ | ⟨hkp, h⟩ | ⟨_, h⟩ |
      ⟨_, _, h⟩ | ⟨_, _, h⟩ | ⟨_, h⟩ <;> rw [h]
  · exact ⟨Or.inl rfl, fun y hy => Or.inr ⟨y, hy, rfl⟩⟩
  · rcases stepOpen_cases l t ev.at_ ev.open_ with ⟨_, h'⟩ | ⟨_, _, h'⟩ | ⟨_, _, hent, _, hout, _⟩
    · rw [h']; exact ⟨Or.inl rfl, fun y hy => Or.inr ⟨y, hy, rfl⟩⟩
    · rw [h']; exact ⟨Or.inl rfl, fun y hy => Or.inr ⟨y, hy, rfl⟩⟩
    · refine ⟨Or.inl hout, fun y hy => ?_⟩
      rw [hent] at hy
      rcases List.mem_append.mp hy with hy | hy
      · exact Or.inr ⟨y, hy, rfl⟩
      · rw [List.mem_singleton.mp hy]; exact Or.inl rfl
  · rcases prune_outage t id with ho | ⟨ho, -⟩
    · refine ⟨Or.inl ho, fun y hy => ?_⟩
      rw [prune_entries] at hy; exact Or.inr ⟨y, mem_removeAll hy, rfl⟩
    · refine ⟨Or.inr ho, fun y hy => ?_⟩
      rw [prune_entries] at hy; exact Or.inr ⟨y, mem_removeAll hy, rfl⟩
  · obtain ⟨he, -, ho⟩ := stepUnheld_fst t id
    refine ⟨Or.inl ho, fun y hy => ?_⟩
    rw [he] at hy; exact Or.inr ⟨y, hy, rfl⟩
  · have hp : ev.point ≠ pointOutage := hj.resolve_left (fun h => h hkp)
    obtain ⟨ho, hy⟩ := stepPoint_noJoin t ev.at_ ev.ref ev.point hp
    exact ⟨Or.inl ho, fun y hm => Or.inr (hy y hm)⟩
  · rcases stepOwnerCheck_shape t ev.ref with h' | ⟨x, hx, _, h'⟩ <;> rw [h']
    · exact ⟨Or.inl rfl, fun y hy => Or.inr ⟨y, hy, rfl⟩⟩
    · refine ⟨Or.inl rfl, fun y hy => ?_⟩
      simp only [emit_entries] at hy
      rcases mem_put hy with rfl | hy
      · exact Or.inr ⟨x, find?_mem hx, rfl⟩
      · exact Or.inr ⟨y, hy, rfl⟩
  · exact ⟨Or.inl rfl, fun y hy => Or.inr ⟨y, hy, rfl⟩⟩
  · exact ⟨Or.inl rfl, fun y hy => Or.inr ⟨y, hy, rfl⟩⟩
  · rcases stepRetryWork_cases t ev.at_ ev.ref with h' | ⟨x, hx, _, _, h'⟩ <;> rw [h']
    · exact ⟨Or.inl rfl, fun y hy => Or.inr ⟨y, hy, rfl⟩⟩
    · refine ⟨Or.inl rfl, fun y hy => ?_⟩
      rcases mem_put hy with rfl | hy
      · exact Or.inr ⟨x, find?_mem hx, rfl⟩
      · exact Or.inr ⟨y, hy, rfl⟩

/-- Through events that join no entry, an item that is closed and has no entry stays so. -/
theorem noJoin_run (l : Limits) (k : Int64) (hk : k ≠ 0) : ∀ (evs : List TableEvent) (t : Table),
    (∀ ev ∈ evs, NoJoin ev) → t.outage = 0 → (∀ y ∈ t.entries, y.outage ≠ k) →
    (runOf stepTable l t evs).outage = 0 ∧ ∀ y ∈ (runOf stepTable l t evs).entries, y.outage ≠ k
  | [], _, _, h0, hy => ⟨h0, hy⟩
  | ev :: es, t, hj, h0, hy => by
    obtain ⟨ho, hent⟩ := noJoin_step l t ev (hj ev List.mem_cons_self)
    refine noJoin_run l k hk es _ (fun e he => hj e (List.mem_cons_of_mem _ he)) ?_ ?_
    · rcases ho with ho | ho
      · rw [ho]; exact h0
      · exact ho
    · intro y hm hyk
      rcases hent y hm with h | ⟨z, hz, hzy⟩
      · rw [h] at hyk; exact hk hyk.symm
      · exact hy z hz (hzy ▸ hyk)

/-- Through events that join no entry, the open item stays open or closes. -/
theorem noJoin_run_outage (l : Limits) : ∀ (evs : List TableEvent) (t : Table),
    (∀ ev ∈ evs, NoJoin ev) →
    (runOf stepTable l t evs).outage = t.outage ∨ (runOf stepTable l t evs).outage = 0
  | [], _, _ => Or.inl rfl
  | ev :: es, t, hj => by
    have ih := noJoin_run_outage l es (stepTable l t ev).1
      (fun e he => hj e (List.mem_cons_of_mem _ he))
    rcases (noJoin_step l t ev (hj ev List.mem_cons_self)).1 with ho | ho
    · rw [ho] at ih; exact ih
    · rw [ho] at ih; exact Or.inr (ih.elim id id)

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

theorem anyIn_of_none {k : Int64} : ∀ {es : List Entry}, (∀ y ∈ es, y.outage ≠ k) → anyIn k es = false
  | [], _ => rfl
  | e :: es, h => by
    simp only [anyIn, Bool.or_eq_false_iff, decide_eq_false_iff_not]
    exact ⟨h e List.mem_cons_self, anyIn_of_none fun y hy => h y (List.mem_cons_of_mem _ hy)⟩

/-- A permitted end of an entry is the table's prune of it. -/
theorem permitted_step (l : Limits) (t : Table) (e : TableEvent) (id : ID) (x : Entry)
    (hx : find? id t.entries = some x) (hp : PermittedEnd x e) : stepTable l t e = prune t id := by
  have hid := find?_id hx
  rcases hp with ⟨hk, hc, hn⟩ | ⟨hk, hm, hw⟩
  · rw [hid] at hc hn; subst hc
    have hn' : validOutcome e.close.kind e.close.outcome = true := by simpa [closeID] using hn
    simp [stepTable, hk, stepClose, hx, hn']
  · rw [hid] at hm; subst hm
    simp [stepTable, hk, stepMoot, hx, hw]

theorem prune_ends (t : Table) (id : ID) (h0 : t.outage ≠ 0)
    (hout : ∀ y ∈ (prune t id).1.entries, y.outage ≠ t.outage) :
    ∃ a ∈ (prune t id).2, a.kind = "outage_end" ∧ a.item = t.outage := by
  rw [prune_entries] at hout
  have hany : anyIn t.outage (removeAll id t.entries) = false := anyIn_of_none hout
  refine ⟨{ id := t.lastEffect + 1, kind := "outage_end", item := t.outage }, ?_, rfl, rfl⟩
  simp [prune, h0, hany, emit]

/-- A step that takes the last entry of the open item out of it answers `outage_end` for it. -/
theorem last_leaves (l : Limits) (t : Table) (ev : TableEvent) (hinv : Inv t) (h0 : t.outage ≠ 0)
    (hin : ∃ y ∈ t.entries, y.outage = t.outage)
    (hout : ∀ y ∈ (stepTable l t ev).1.entries, y.outage ≠ t.outage) :
    ∃ a ∈ (stepTable l t ev).2, a.kind = "outage_end" ∧ a.item = t.outage := by
  obtain ⟨y, hy, hyo⟩ := hin
  have hfy := find?_of_mem hinv.1 hy
  rcases kept_step l t ev y.id y hfy with ⟨y', hy', -, hkeep, -⟩ | ⟨-, hperm⟩
  · exact absurd ((hkeep (by rw [hyo]; exact h0)).trans hyo) (hout y' (find?_mem hy'))
  · rw [permitted_step l t ev y.id y hfy hperm] at hout ⊢
    exact prune_ends t y.id h0 hout

/-- Where the open item has an entry before a run and none after it, some event of the run answers
`outage_end` for it. -/
theorem end_reached (l : Limits) : ∀ (evs : List TableEvent) (t : Table), Inv t → t.outage ≠ 0 →
    (∃ y ∈ t.entries, y.outage = t.outage) →
    (∀ y ∈ (runOf stepTable l t evs).entries, y.outage ≠ t.outage) →
    ∃ k ev, evs[k]? = some ev ∧ ∃ a ∈ (stepTable l (runOf stepTable l t (evs.take k)) ev).2,
      a.kind = "outage_end" ∧ a.item = t.outage
  | [], _, _, _, hin, hout => by
    obtain ⟨y, hy, hyo⟩ := hin
    exact absurd hyo (hout y hy)
  | ev :: es, t, hinv, h0, hin, hout => by
    by_cases hin' : ∃ y ∈ (stepTable l t ev).1.entries, y.outage = t.outage
    · have hsame : (stepTable l t ev).1.outage = t.outage := by
        by_cases hne : (stepTable l t ev).1.outage = t.outage
        · exact hne
        · obtain ⟨y, hy, hyo⟩ := hin'
          exact absurd hyo (item_ends_when_none_left l t ev h0 hne y hy)
      obtain ⟨k, ev', hk, a, ha, hak, hai⟩ := end_reached l es (stepTable l t ev).1
        (inv_step l t ev hinv) (by rw [hsame]; exact h0) (by rw [hsame]; exact hin')
        (by rw [hsame]; exact hout)
      exact ⟨k + 1, ev', by simpa using hk, a, by rw [List.take_succ_cons]; exact ha, hak,
        by rw [hai, hsame]⟩
    · have hnone : ∀ y ∈ (stepTable l t ev).1.entries, y.outage ≠ t.outage :=
        fun y hy hyo => hin' ⟨y, hy, hyo⟩
      obtain ⟨a, ha, hak, hai⟩ := last_leaves l t ev hinv h0 hin hnone
      exact ⟨0, ev, rfl, a, ha, hak, hai⟩

/-! ## An entry through a run -/

/-- An entry a run makes was made at one event of it, an Open above its Highest, as the table's
`newEntry` of that Open, whose fixed fields it keeps. -/
theorem run_made_at (l : Limits) (id : ID) : ∀ (evs : List TableEvent) (t : Table) (x : Entry), Inv t →
    find? id (runOf stepTable l t evs).entries = some x → find? id t.entries = none →
    ∃ k ev, evs[k]? = some ev ∧ ev.kind = "open" ∧ openID ev.open_ = id ∧
      above (runOf stepTable l t (evs.take k)).highest (openID ev.open_) = true ∧
      OpenValid l ev.open_ ∧ x.fixed = (newEntry l ev.at_ (workOf l ev.at_ ev.open_) ev.open_).fixed
  | [], _, x, _, hx, hn => by simp only [runOf] at hx; rw [hn] at hx; cases hx
  | e :: es, t, x, hinv, hx, hn => by
    change find? id (runOf stepTable l (stepTable l t e).1 es).entries = some x at hx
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
    (∃ x', find? id (runOf stepTable l t evs).entries = some x' ∧ x'.fixed = x.fixed ∧
      (x.outage ≠ 0 → x'.outage = x.outage)) ∨
    (Gone (runOf stepTable l t evs) id ∧ ∃ k ev, evs[k]? = some ev ∧
      ∃ y, find? id (runOf stepTable l t (evs.take k)).entries = some y ∧ y.fixed = x.fixed ∧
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
      ⟨_, _, h1⟩ | ⟨_, _, h1⟩ | ⟨_, h1⟩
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
  · rw [h1, stepRetryWork_highest]

theorem highest_run_other (l : Limits) (k s' : String) : ∀ (evs : List TableEvent) (t : Table),
    (∀ ev ∈ evs, ev.kind = "open" → ¬ (ev.open_.kind = k ∧ ev.open_.subject = s')) →
    highestOf k s' (runOf stepTable l t evs).highest = highestOf k s' t.highest
  | [], _, _ => rfl
  | ev :: es, t, h => by
    change highestOf k s' (runOf stepTable l (stepTable l t ev).1 es).highest = _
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
  · exact Or.inr (Or.inl ⟨hkind, by rw [hbound, work_start]⟩)

/-- The work point R7 gives an Open the route takes, a step's, a held start's or a round's, at runner time `at_`. -/
theorem taken_workPointOf (l : Limits) {s : WorkflowState} {e : WorkflowEvent} {g : Workflow.Effect}
    (hg : g ∈ taken s e) (hk : g.kind = Workflow.EffectOpen) (at_ : Time) :
    WorkPointOf l g.open.kind at_ (workOf l at_ g.open) := by
  obtain ⟨hu, -, hb⟩ := taken_open hg hk
  unfold workOf
  simp only [hu, ↓reduceIte]
  rcases hb with ⟨hkind, hbound⟩ | ⟨hkind, hbound⟩ | ⟨hkind, hbound⟩
  · exact Or.inl ⟨hkind, by rw [hbound, work_deliver]⟩
  · exact Or.inr (Or.inl ⟨hkind, by rw [hbound, work_start]⟩)
  · exact Or.inr (Or.inr ⟨hkind, by rw [hbound, work_start]⟩)

/-- An entry with the fixed fields of the table's `newEntry` has R7's deadline and points. -/
theorem r7Points_of_fixed {l : Limits} {at_ w : Time} {o : Core.Open} {x : Entry}
    (hn : ¬ WorkOnlyKind o.kind) (h : x.fixed = (newEntry l at_ w o).fixed) : R7Points l x := by
  simp only [Entry.fixed, Prod.mk.injEq] at h
  obtain ⟨-, -, -, hw, hc, ho, hd⟩ := h
  refine ⟨?_, ?_, ?_⟩
  · rw [hd, hw]
    simp [newEntry, Limits.budget, show o.kind ≠ TechnicalReadBound from hn]
  · rw [hc, hd]
    simp [newEntry, show o.kind ≠ TechnicalReadBound from hn]
  · rw [ho, hd]
    simp [newEntry, show o.kind ≠ TechnicalReadBound from hn]

theorem made_by_new (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (hinv : Inv s.table) (id : ID)
    (x : Entry) (normal : ¬ WorkOnlyKind id.kind) (hx : find? id (stepWorkflow l s e).1.table.entries = some x)
    (hn : find? id s.table.entries = none) :
    MadeBy l s e id x ∧ AsksPoints (stepWorkflow l s e).2 x := by
  obtain ⟨pre, post, hT, hpre, hpost, -⟩ := route_traced l s e
  have ht := hT.1
  simp only at ht
  rw [ht] at hx
  have hxid := find?_id hx
  obtain ⟨k, ev, hk, hko, hid, habove, hvalid, hfix⟩ := run_made_at l id _ _ x hinv hx hn
  have normalOpen : ¬ WorkOnlyKind ev.open_.kind := by rwa [show ev.open_.kind = id.kind from congrArg ID.kind hid]
  rcases route_event hpre hpost (List.mem_of_getElem? hk) with ⟨-, rfl, hs⟩ | ⟨g, hg, hcg⟩ |
      ⟨-, hoc⟩
  · exact absurd (hko.symm.trans hs) (by decide)
  · rcases c5Event_some hcg with ⟨hgk, hevq⟩ | ⟨-, hevq⟩ | ⟨-, hevq⟩
    · obtain ⟨-, hown, -⟩ := taken_open hg hgk
      have hat : ev.at_ = answerAt e := by rw [hevq]; rfl
      have hop : ev.open_ = g.open := by rw [hevq]; rfl
      have hf' := hfix
      simp only [Entry.fixed, Prod.mk.injEq] at hf'
      obtain ⟨-, hxo, hxc, hxw, hxcp, hxop, -⟩ := hf'
      refine ⟨⟨answers_of_taken hg, by rw [hxc]; exact hat, by rw [hxo]; exact (congrArg _ hop).trans hown,
        ?_, r7Points_of_fixed normalOpen hfix⟩, ?_⟩
      · rw [hxw]
        change WorkPointOf l id.kind (answerAt e) (workOf l ev.at_ ev.open_)
        rw [← hid, hop, hat]
        exact taken_workPointOf l hg hgk (answerAt e)
      · intro p hp
        have hp' : p ∈ [(pointWork, (newEntry l ev.at_ (workOf l ev.at_ ev.open_) ev.open_).workPoint),
            (pointAlert, (newEntry l ev.at_ (workOf l ev.at_ ev.open_) ev.open_).alertPoint),
            (pointOutage, (newEntry l ev.at_ (workOf l ev.at_ ev.open_) ev.open_).outagePoint)] := by
          rw [← hxw, ← hxcp, ← hxop]; exact hp
        obtain ⟨a, ha, hak, har, hap, hapt⟩ := stepOpen_asks l _ ev hko habove hvalid normalOpen p hp'
        refine ⟨ofTable a, hT.2.2.2 k ev hk a ha (by rw [hak]; decide), rfl, hak, ?_, hap, hapt⟩
        show a.ref = x.id
        rw [har, hid, hxid]
    · rw [hevq] at hko; simp [closeEvent] at hko
    · rw [hevq] at hko; simp [mootEvent] at hko
  · rw [hoc] at hko
    rcases pointFollowUp_kind e.table.at_ e.table.ref with he | he <;> rw [he] at hko <;> contradiction

/-- A Close or Moot the route takes ends what it names as R7 permits. -/
theorem coreEnds_ended {s : WorkflowState} {e : WorkflowEvent} {id : ID} (h : CoreEnds s e id) :
    EndedByCore s e id := by
  obtain ⟨f, hf, hend⟩ := h
  refine ⟨f, hf, ?_⟩
  rcases hend with ⟨hk, hid⟩ | ⟨hk, hid⟩
  · refine Or.inl ⟨hk, hid, ?_⟩
    have hknd : f.close.kind = id.kind := congrArg ID.kind hid
    rw [← hknd]
    exact (validOutcome_iff_r7 _ _).1 (taken_close_valid hf hk)
  · refine Or.inr ⟨hk, hid, ?_⟩
    have hstep := (mem_answer (taken_moot hf hk)).2
    obtain ⟨hstp, hstart, hround⟩ := Workflow.workflow_moot_reason _ _ f hstep hk
    rcases Workflow.workflow_moot_kind _ _ f hstep hk with hkind | hkind | hkind
    · rcases hstp hkind with hb | hb | ⟨hb, -⟩ <;> rw [hb] <;> decide
    · rcases hstart hkind with hb | hb | hb | hb <;> rw [hb] <;> decide
    · rw [hround hkind]; decide

theorem ended_coreEnds {s : WorkflowState} {e : WorkflowEvent} {id : ID} (h : EndedByCore s e id) :
    CoreEnds s e id := by
  obtain ⟨f, hf, ⟨hk, hid, -⟩ | ⟨hk, hid, -⟩⟩ := h
  · exact ⟨f, hf, Or.inl ⟨hk, hid⟩⟩
  · exact ⟨f, hf, Or.inr ⟨hk, hid⟩⟩

/-- What R7 permits the route to end, the table ends: the event of that Close or Moot is a valid Close or a
withdrawing Moot of it. -/
theorem ended_event {s : WorkflowState} {e : WorkflowEvent} {id : ID} (h : EndedByCore s e id) :
    ∃ g ∈ taken s e, ∃ ev, c5Event (answerAt e) g = some ev ∧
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
    Gone (runOf stepTable l t (pre ++ ev :: post)) id := by
  rw [runOf_append]
  show Gone (runOf stepTable l (stepTable l (runOf stepTable l t pre) ev).1 post) id
  apply run_gone
  have hinv1 := run_inv l pre _ hinv
  rcases run_persist l id pre _ x hinv hx with ⟨y, hy, -⟩ | ⟨hg, -⟩
  · exact close_or_moot_gone l _ ev id y hinv1 hev hy
  · exact gone_step l _ ev id hg

/-- An Open the route takes above its Highest, and the only Open of its kind and subject it takes, makes its entry,
which stays unless a Close or Moot the same step takes ends it. -/
theorem open_makes_entry (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (hinv : Inv s.table)
    (f : Workflow.Effect) (hf : f ∈ taken s e) (hk : f.kind = Workflow.EffectOpen)
    (normal : ¬ WorkOnlyKind f.open.kind)
    (habove : above s.table.highest (openID f.open) = true)
    (hone : (taken s e).countP (opensOf f.open.kind f.open.subject) = 1) :
    (∃ x, find? (openID f.open) (stepWorkflow l s e).1.table.entries = some x ∧
      MadeBy l s e (openID f.open) x) ∨ CoreEnds s e (openID f.open) := by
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
  rw [hsplit', runOf_append] at ht
  have hinv1 := inv_run l (pre0 ++ pre.filterMap (c5Event (answerAt e))) _ hinv
  have hhigh : highestOf f.open.kind f.open.subject
      (runOf stepTable l s.table (pre0 ++ pre.filterMap (c5Event (answerAt e)))).highest =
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
  have habove1 : above (runOf stepTable l s.table (pre0 ++ pre.filterMap (c5Event (answerAt e)))).highest
      (openID f.open) = true := by
    unfold above at habove ⊢
    simp only [openID] at habove ⊢
    rw [hhigh]
    exact habove
  obtain ⟨x, hent, hxid, -⟩ := obligation_created.1 l _ (openEvent (answerAt e) f.open) rfl habove1
    (taken_open_valid l hf hk) normal
  have hx2 := find?_append_none x hxid (not_held_of_above _ hinv1 _ habove1)
  rw [← hent] at hx2
  have hinv2 := inv_step l _ (openEvent (answerAt e) f.open) hinv1
  have hnone := not_held_of_above _ hinv _ habove
  rcases run_persist l (openID f.open) (post.filterMap (c5Event (answerAt e)) ++ post0) _ x hinv2 hx2 with
    ⟨x', hx', -⟩ | ⟨-, ev, hev, y, hyid, hperm⟩
  · have hx'' : find? (openID f.open) (stepWorkflow l s e).1.table.entries = some x' := by
      rw [ht]; exact hx'
    exact Or.inl ⟨x', hx'', (made_by_new l s e hinv _ x' normal hx'' hnone).1⟩
  · rcases List.mem_append.mp hev with hev | hev
    · obtain ⟨g, hg, hcg⟩ := List.mem_filterMap.mp hev
      have hgans : g ∈ taken s e := by rw [hsplit]; simp [hg]
      rcases c5Event_some hcg with ⟨-, rfl⟩ | ⟨hgk, rfl⟩ | ⟨hgk, rfl⟩
      · rcases hperm with ⟨hko, -⟩ | ⟨hko, -⟩ <;> simp [openEvent] at hko
      · rcases hperm with ⟨-, hid, -⟩ | ⟨hko, -⟩
        · exact Or.inr ⟨g, hgans, Or.inl ⟨hgk, by simpa [closeEvent, hyid] using hid⟩⟩
        · simp [closeEvent] at hko
      · rcases hperm with ⟨hko, -⟩ | ⟨-, hid, -⟩
        · simp [mootEvent] at hko
        · exact Or.inr ⟨g, hgans, Or.inr ⟨hgk, by simpa [mootEvent, hyid] using hid⟩⟩
    · obtain ⟨-, hoc⟩ := hpost0 ev hev
      rw [hoc] at hperm
      rcases pointFollowUp_kind e.table.at_ e.table.ref with he | he <;>
        rcases hperm with ⟨hko, -⟩ | ⟨hko, -⟩ <;> rw [he] at hko <;> contradiction

/-- Every entry of a run is of an identity the table held before it, or of an Open in the run. -/
theorem run_entry_ids (l : Limits) : ∀ (evs : List TableEvent) (t : Table),
    ∀ y ∈ (runOf stepTable l t evs).entries, (∃ z ∈ t.entries, z.id = y.id) ∨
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

/-- The route gives the table only Opens of a step, a held start or a round. -/
theorem route_open_kinds (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    ∃ evs, (stepWorkflow l s e).1.table = runOf stepTable l s.table evs ∧
      ∀ ev ∈ evs, ev.kind = "open" → OpenedKind ev.open_.kind := by
  obtain ⟨evs, hF, hev⟩ := route_follows l s e
  have ht := hF.1
  simp only at ht
  refine ⟨evs, ht, fun ev hmem hko => ?_⟩
  rcases hev ev hmem with ⟨-, g, hg, hc⟩ | ⟨-, rfl, hs⟩ | ⟨-, hoc⟩
  · rcases c5Event_some hc with ⟨hgk, rfl⟩ | ⟨-, rfl⟩ | ⟨-, rfl⟩
    · obtain ⟨-, -, hb⟩ := taken_open hg hgk
      rcases hb with ⟨hkind, -⟩ | ⟨hkind, -⟩ | ⟨hkind, -⟩
      · exact Or.inl hkind
      · exact Or.inr (Or.inl hkind)
      · exact Or.inr (Or.inr hkind)
    · simp [closeEvent] at hko
    · simp [mootEvent] at hko
  · exact absurd (hko.symm.trans hs) (by decide)
  · rw [hko] at hoc; exact absurd hoc (by decide)

theorem workflow_obligation_created : WorkflowCreated stepWorkflow := by
  intro l s e
  obtain ⟨evs, hF, hev⟩ := route_follows l s e
  refine ⟨?_, ?_, made_by_new l s e, fun hinv f hf hk normal habove hone =>
    (open_makes_entry l s e hinv f hf hk normal habove hone).imp_right coreEnds_ended, ?_⟩
  · intro f hf hpt hk
    rcases hF.2 f hf with h | h | ⟨-, t, ev, hmem, ha⟩
    · simp at h
    · rw [h] at hpt; exact partTable_ne hpt.symm
    · obtain ⟨hko, hinvalid⟩ := refuse_open_from l t ev f.table ha hk
      rcases hev ev hmem with ⟨-, g, hg, hc⟩ | ⟨-, rfl, hs⟩ | ⟨-, hoc⟩
      · rcases c5Event_some hc with ⟨hgk, rfl⟩ | ⟨-, rfl⟩ | ⟨-, rfl⟩
        · exact hinvalid (taken_open_valid l hg hgk)
        · simp [closeEvent] at hko
        · simp [mootEvent] at hko
      · exact absurd (hko.symm.trans hs) (by decide)
      · rw [hoc] at hko
        rcases pointFollowUp_kind e.table.at_ e.table.ref with he | he <;> rw [he] at hko <;> contradiction
  · intro f hf hk
    obtain ⟨pre0, post0, hF', -, -⟩ := route_split l s e
    have hmem : openEvent (answerAt e) f.open ∈ (taken s e).filterMap (c5Event (answerAt e)) :=
      List.mem_filterMap.mpr ⟨f, hf, by simp [c5Event, hk]⟩
    obtain ⟨pre, post, hsplit⟩ := List.append_of_mem hmem
    have ht := hF'.1
    simp only at ht
    rw [ht, hsplit]
    have hsplit' : pre0 ++ (pre ++ openEvent (answerAt e) f.open :: post) ++ post0 =
        (pre0 ++ pre) ++ (openEvent (answerAt e) f.open :: (post ++ post0)) := by simp
    rw [hsplit', runOf_append]
    obtain ⟨h, hh, hle⟩ := open_raises l (runOf stepTable l s.table (pre0 ++ pre)) (answerAt e) f.open
      (taken_open_valid l hf hk)
    obtain ⟨h', hh', hle'⟩ := run_highestKept l (post ++ post0) _ _ _ h hh
    exact ⟨h', hh', Int64.le_trans hle hle'⟩
  · intro f hf hpt hk normal
    rcases hF.2 f hf with h | h | ⟨-, t, ev, hmem, ha⟩
    · simp at h
    · rw [h] at hpt; exact absurd hpt.symm partTable_ne
    · obtain ⟨hko, hid, hpts⟩ := ask_point_from l t ev f.table ha hk normal
      rcases hev ev hmem with ⟨-, g, hg, hc⟩ | ⟨-, rfl, hs⟩ | ⟨-, hoc⟩
      · rcases c5Event_some hc with ⟨hgk, rfl⟩ | ⟨-, rfl⟩ | ⟨-, rfl⟩
        · exact ⟨g, hg, hgk, hid.symm, workOf l (answerAt e) g.open,
            taken_workPointOf l hg hgk (answerAt e), hpts⟩
        · simp [closeEvent] at hko
        · simp [mootEvent] at hko
      · exact absurd (hko.symm.trans hs) (by decide)
      · rw [hoc] at hko
        rcases pointFollowUp_kind e.table.at_ e.table.ref with he | he <;> rw [he] at hko <;> contradiction

/-- The generic route carries a work-only Open without manufacturing an alert, outage, or
owner check. Its single request is for the exact new episode at its work point. -/
theorem workflow_technical_open (l : Limits) (st : WorkflowRouting) (issue owner : String)
    (at_ : Time) (f : Workflow.Effect) (he : f.kind = Workflow.EffectOpen)
    (kind : f.open.kind = "technical_read") (bound : f.open.workLimit = "technical_read")
    (noUntil : f.open.until = 0) (fresh : above st.s.table.highest (openID f.open) = true) :
    let r := coreEffect l issue owner at_ st f
    r.effects = st.effects ++ [ofTable { id := st.s.table.lastEffect + 1, kind := "ask_point",
      ref := openID f.open, point := pointWork, at_ := at_ + 1800000 }] := by
  have opened := technical_read_opens l st.s.table at_ f.open kind bound noUntil fresh
  simpa [coreEffect, he, give] using congrArg (fun fs => st.effects ++ fs.map ofTable) opened.2.2

/-- The Close and Moot the route takes name only the kinds it opens (`OpenedKind`), a step, a held start or a round
(C5 (b) `Workflow.close_only_at_outcome`, (c) `Workflow.workflow_moot_kind`; the round close of a report): the route
ends no entry of any other kind, a notice's among them. -/
theorem workflow_no_notice_end (s : WorkflowState) (e : WorkflowEvent) (id : ID)
    (hn : ¬ OpenedKind id.kind) : ¬ CoreEnds s e id := by
  rintro ⟨f, hf, hend⟩
  rcases hend with ⟨hk, hid⟩ | ⟨hk, hid⟩
  · have heq : f.close.kind = id.kind := congrArg ID.kind hid
    exact hn (heq ▸ taken_close_kind hf hk)
  · have heq : f.moot.kind = id.kind := congrArg ID.kind hid
    have hstep := (mem_answer (taken_moot hf hk)).2
    rcases Workflow.workflow_moot_kind _ _ f hstep hk with hkind | hkind | hkind
    · exact hn (Or.inl (heq.symm.trans hkind))
    · exact hn (Or.inr (Or.inl (heq.symm.trans hkind)))
    · exact hn (Or.inr (Or.inr (heq.symm.trans hkind)))

/-- What the core's answer ends as R7 permits is gone after the step, and never made again. -/
theorem ended_gone (l : Limits) (s : WorkflowState) (e : WorkflowEvent) (hinv : Inv s.table) (id : ID)
    (x : Entry) (hx : find? id s.table.entries = some x) (h : EndedByCore s e id) :
    Gone (stepWorkflow l s e).1.table id := by
  obtain ⟨g, hg, ev, hc, hev⟩ := ended_event h
  obtain ⟨pre0, post0, hF, -, -⟩ := route_split l s e
  have hmem : ev ∈ (taken s e).filterMap (c5Event (answerAt e)) := List.mem_filterMap.mpr ⟨g, hg, hc⟩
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
    · rw [hoc] at hperm
      rcases pointFollowUp_kind e.table.at_ e.table.ref with he | he <;>
        rcases hperm with ⟨hk', -⟩ | ⟨hk', -⟩ <;> rw [he] at hk' <;> contradiction

theorem workflow_opens_no_notice : WorkflowNoNotice stepWorkflow := by
  intro l s e
  obtain ⟨evs, ht, hopens⟩ := route_open_kinds l s e
  refine ⟨fun f hf hk => ?_, fun id x hx hn => ?_, fun k hk hs y hy => ?_⟩
  · obtain ⟨-, -, hb⟩ := taken_open hf hk
    rcases hb with ⟨hkind, -⟩ | ⟨hkind, -⟩ | ⟨hkind, -⟩
    · exact Or.inl hkind
    · exact Or.inr (Or.inl hkind)
    · exact Or.inr (Or.inr hkind)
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
    (normal : ¬ WorkOnlyKind ref.kind) (hdue : y.workDue = true) (htold : y.ownerTold = false) :
    (stepOwnerCheck t ref).2 = [{ id := t.lastEffect + 1, kind := "owner_notice", ref, to := y.owner }] := by
  unfold stepOwnerCheck
  have hn : ref.kind ≠ TechnicalReadBound := normal
  simp [hy, hn, hdue, htold, emit]

theorem ownerCheck_none (t : Table) (ref : ID) (y : Entry) (hy : find? ref t.entries = some y)
    (htold : y.ownerTold = true) : (stepOwnerCheck t ref).2 = [] := by
  unfold stepOwnerCheck
  by_cases h : ref.kind = TechnicalReadBound <;> simp [hy, htold, h]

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
      ⟨hko, _⟩ | ⟨_, _, h⟩ | ⟨_, _, h⟩ | ⟨hr, _⟩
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
  · rcases hk with h1 | h1 | h1 <;> rw [h1] at hr <;> contradiction

/-- Through Opens, Closes and Moots an entry stays as it was unless one of them is a Close or Moot
of it. -/
theorem c5_run_keep (l : Limits) (ref : ID) (y : Entry) : ∀ (evs : List TableEvent) (t : Table),
    (∀ ev ∈ evs, ev.kind = "open" ∨ ev.kind = "close" ∨ ev.kind = "moot") →
    find? ref t.entries = some y →
    find? ref (runOf stepTable l t evs).entries = some y ∨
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
    find? ref (runOf stepTable l t evs).entries = some z → z.workDue = true → find? ref t.entries = some z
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

/-- Where the route ends the entry of the runner's work point event, the step tells no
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
        rw [taken_point ht hr] at hg
        rw [(answer_point ht hr).2] at hc
        have hmem : ev ∈ (pointTaken s e.table.at_ e.table.ref).filterMap (c5Event e.table.at_) :=
          List.mem_filterMap.mpr ⟨g, hg, hc⟩
        obtain ⟨pre, post, hsplit⟩ := List.append_of_mem hmem
        change find? e.table.ref (runOf stepTable l (stepTable l s.table e.table).1
          ((pointTaken s e.table.at_ e.table.ref).filterMap (c5Event e.table.at_))).entries = none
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
      · obtain ⟨-, hrefa, _, y, hy, -⟩ := owner_notice_from_check l _ _ a ha hk
        rw [pointFollowUp_ref] at hrefa
        have hy' : find? e.table.ref (pointRoute l ⟨{ s with table := (stepTable l s.table e.table).1 }, []⟩
            e.table.at_ e.table.ref).s.table.entries = some y := by
          rw [← hrefa] at hy; exact hy
        rw [hgone] at hy'
        cases hy'
  · rw [route_other l s e hw ht] at hf
    simp at hf

theorem workflow_owner_told_at_check : WorkflowOwnerTold stepWorkflow := by
  intro l s e hinv
  refine ⟨fun x hp hk hpw hx normal hat hdue htold =>
    ⟨fun ⟨f, hf, hfp, hfk, _⟩ hend => ended_silent l s e hinv hend f hf hfp hfk, fun hnot => ?_⟩, ?_⟩
  · rw [route_table l s e hp]
    rcases table_cases l ⟨s, []⟩ e.table with ⟨hn, _⟩ | ⟨-, hw, _⟩ | ⟨x', -, -, hx', -, -, heq, he⟩
    · exact absurd hk hn
    · exfalso
      have heq : stepPoint s.table e.table.at_ e.table.ref e.table.point =
          emit { s.table with entries := put e.table.ref { x with workDue := true } s.table.entries } []
            { kind := "work_point", ref := e.table.ref } := by
        simp [stepPoint, hx, hpw, hat, hdue]
      exact hw { id := s.table.lastEffect + 1, kind := "work_point", ref := e.table.ref }
        (by simp only; rw [stepTable_point l _ _ hk, heq]; simp [emit]) rfl
    · simp only at hx' heq he
      rw [hx] at hx'
      obtain rfl := Option.some.inj hx'
      have hr : reachesWork s.table e.table = true := (reachesWork_iff _ _).2 ⟨hk, hpw, x, hx, hat, hdue⟩
      have hPF : Follows l ⟨{ s with table := (stepTable l s.table e.table).1 }, []⟩
          (pointRoute l ⟨{ s with table := (stepTable l s.table e.table).1 }, []⟩ e.table.at_ e.table.ref)
          ((pointTaken s e.table.at_ e.table.ref).filterMap (c5Event e.table.at_)) :=
        pointRoute_follows l _ _ _
      rcases c5_run_keep l e.table.ref _ ((pointTaken s e.table.at_ e.table.ref).filterMap
          (c5Event e.table.at_)) _ c5Events_kind (due_after l s.table e.table x hx heq) with
        hkeep | ⟨ev, hev, hends⟩
      · have hy : find? e.table.ref (pointRoute l ⟨{ s with table := (stepTable l s.table e.table).1 }, []⟩
            e.table.at_ e.table.ref).s.table.entries = some { x with workDue := true } := by
          rw [hPF.1]; exact hkeep
        have hnot' := ownerCheck_notice _ _ _ hy normal rfl htold
        rw [he]
        simp only [give]
        rw [pointFollowUp_normal _ _ normal, stepTable_ownerCheck, hnot']
        simp [ofTable]
      · exfalso
        apply hnot
        obtain ⟨g, hg, hcg⟩ := List.mem_filterMap.mp hev
        refine coreEnds_ended ⟨g, by rw [taken_point hp hr]; exact hg, ?_⟩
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
            ((pointTaken s e.table.at_ e.table.ref).filterMap (c5Event e.table.at_)) :=
          pointRoute_follows l _ _ _
        simp only [give, List.mem_append, List.mem_map] at hf
        rcases hf with hf | ⟨a, ha, rfl⟩
        · rcases hPF.2 f hf with h | h | ⟨-, t, ev, hmem, ha⟩
          · simp at h
          · rw [h] at hpt; exact absurd hpt.symm partTable_ne
          · obtain ⟨hoc, -⟩ := owner_notice_from_check l t ev f.table ha hk
            obtain ⟨g, -, hc⟩ := List.mem_filterMap.mp hmem
            rcases c5Event_some hc with ⟨-, rfl⟩ | ⟨-, rfl⟩ | ⟨-, rfl⟩ <;> kind_contra hoc
        · obtain ⟨-, hrefa, normal, y, hy, hyd⟩ := owner_notice_from_check l _ _ a ha hk
          rw [pointFollowUp_ref] at hrefa
          have normal' : ¬ WorkOnlyKind e.table.ref.kind := hrefa ▸ normal
          have hyP : find? e.table.ref (pointRoute l ⟨{ s with table := (stepTable l s.table e.table).1 }, []⟩
              e.table.at_ e.table.ref).s.table.entries = some y := by
            rw [← hrefa] at hy; exact hy
          have hyR := hyP
          rw [hPF.1] at hyR
          have hyT := c5_run_due l e.table.ref y _ _ c5Events_kind hyR hyd
          rw [due_after l s.table e.table x hx heq] at hyT
          obtain rfl := Option.some.inj hyT
          rw [pointFollowUp_normal _ _ normal', stepTable_ownerCheck] at ha
          cases htold : x.ownerTold
          · rw [ownerCheck_notice _ _ _ hyP normal' rfl htold] at ha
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
      · rcases effect_cases l _ _ a ha with ⟨-, -, answer⟩ | ⟨he, -⟩ | ⟨-, answer⟩
        · exact hnc answer
        · rcases pointFollowUp_kind e.table.at_ e.table.ref with h | h <;> rw [h] at he <;> contradiction
        · exact hno answer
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
  refine ⟨fun x hp hk hpc hx hn hat htold => ?_, fun f hf hfp hfk => ?_, fun f hf hfp => ?_⟩
  · have hplain := plain_route l s e hp hk (Or.inr (by rw [hpc]; decide))
    rw [hplain.2, effects_emitted.2.2.1 l s.table e.table x hk hpc hx hn htold hat]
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

/-- Every event of a routed step joins no entry to an outage item, where the runner's own event
joins none or is a work point's. -/
theorem route_noJoin {s : WorkflowState} {e : WorkflowEvent} {pre post : List TableEvent}
    (hpre : ∀ ev ∈ pre, e.part = partTable ∧ ev = e.table ∧ RunnerSends ev)
    (hpost : ∀ ev ∈ post, e.part = partTable ∧ ev = pointFollowUp e.table.at_ e.table.ref)
    (hj : NoJoin e.table ∨ ∀ ev ∈ pre, ev.point = pointWork) :
    ∀ ev ∈ pre ++ (taken s e).filterMap (c5Event (answerAt e)) ++ post, NoJoin ev := by
  intro ev hev
  simp only [List.mem_append] at hev
  rcases hev with (hev | hev) | hev
  · rcases hj with hj | hw
    · obtain ⟨-, rfl, -⟩ := hpre ev hev
      exact hj
    · exact Or.inr (by rw [hw ev hev]; decide)
  · obtain ⟨g, -, hc⟩ := List.mem_filterMap.mp hev
    exact Or.inl (by rcases c5Event_kind hc with h | h | h <;> rw [h] <;> decide)
  · rw [(hpost ev hev).2]
    rcases pointFollowUp_kind e.table.at_ e.table.ref with h | h <;> exact Or.inl (by rw [h]; decide)

/-- An entry that joins an item while none is open opens a new one: only the runner's outage point
event joins an entry, and there the table's step opens the next item (`outage_item_holds`, (g)). -/
theorem route_opens_new_item (l : Limits) (s : WorkflowState) (e : WorkflowEvent)
    (hoinv : OutageInv s.table) (id : ID) (x x' : Entry) (h0 : s.table.outage = 0)
    (hx : find? id s.table.entries = some x) (hx0 : x.outage = 0)
    (hx' : find? id (stepWorkflow l s e).1.table.entries = some x') (hne : x'.outage ≠ 0) :
    x'.outage ≠ s.table.lastOutage ∧ (stepWorkflow l s e).1.table.lastOutage = x'.outage := by
  by_cases hj : e.part = partTable ∧ e.table.kind = "point" ∧ e.table.point = pointOutage
  · obtain ⟨hp, hk, hpo⟩ := hj
    have hplain := plain_route l s e hp hk (Or.inr (by rw [hpo]; decide))
    rw [hplain.1] at hx' ⊢
    exact outage_item_holds.2.2.2.2.2.2.2 l s.table e.table id x x' h0 hx hx0 hx' hne
  · exfalso
    obtain ⟨pre, post, hT, hpre, hpost, -⟩ := route_traced l s e
    have hnj : NoJoin e.table ∨ ∀ ev ∈ pre, ev.point = pointWork := by
      by_cases hp : e.part = partTable
      · left
        by_cases hk : e.table.kind = "point"
        · exact Or.inr fun hpo => hj ⟨hp, hk, hpo⟩
        · exact Or.inl hk
      · right
        intro ev hev
        exact absurd (hpre ev hev).1 hp
    have hall := route_noJoin (s := s) hpre hpost hnj
    have ht := hT.1
    simp only at ht
    have hnone : ∀ y ∈ s.table.entries, y.outage ≠ x'.outage := by
      intro y hy hyo
      by_cases hy0 : y.outage = 0
      · exact hne (hyo ▸ hy0)
      · exact hy0 ((hoinv y hy hy0).trans h0)
    exact (noJoin_run l x'.outage hne _ s.table hall h0 hnone).2 x'
      (by rw [← ht]; exact find?_mem hx') rfl

theorem workflow_outage_item_holds : WorkflowOutageHolds stepWorkflow := by
  intro l s e hinv hoinv
  refine ⟨?_, fun x hp hk hpo hx hn hat => ?_, fun f hf hfp hfk => ?_, fun id x hx h0 => ?_,
    fun f hf hfp hfk => ?_, fun h0 hin hout => ?_,
    fun id x x' h0 hx hx0 hx' hne => route_opens_new_item l s e hoinv id x x' h0 hx hx0 hx' hne⟩
  · obtain ⟨evs, hF, -⟩ := route_follows l s e
    have ht := hF.1
    simp only at ht
    rw [ht]
    exact outage_inv_run l evs _ hoinv
  · have hplain := plain_route l s e hp hk (Or.inr (by rw [hpo]; decide))
    rw [hplain.1, hplain.2]
    obtain ⟨x1, hx1, hne, heq⟩ := joins_at_outage_point l s.table e.table x hoinv hk hpo hx hn hat
    obtain ⟨x2, hx2, hfix, -⟩ := outage_point_lands l s.table e.table x hk hpo hx hn hat
    rw [hx1] at hx2
    obtain rfl := Option.some.inj hx2
    refine ⟨⟨x1, hx1, hfix, hne, heq⟩, fun hx0 => ?_⟩
    obtain ⟨k, -, hko, heff⟩ := effects_emitted.2.2.2.1 l s.table e.table x hk hpo hx hn hx0 hat
    rw [heff]
    simp only [List.map_cons, List.map_nil]
    exact ⟨_, List.mem_singleton_self _, rfl, rfl, rfl, hko.symm⟩
  · obtain ⟨hpart, hmemT⟩ := act_from_runner l s e f hf hfp (Or.inr hfk)
    obtain ⟨hkp, hpo, hr, h0, hitem, x, hx, hat, hx0⟩ :=
      outage_join_from l s.table e.table f.table hmemT hfk
    have hplain := plain_route l s e hpart hkp (Or.inr (by rw [hpo]; decide))
    rw [hplain.1]
    exact ⟨hpart, hkp, hpo, hr.symm, h0, hitem, x, by rw [hr]; exact hx, hat, hx0⟩
  · rcases route_persist l s e hinv id x hx with ⟨x', hx', -, hout⟩ | hg
    · exact Or.inr ⟨x', hx', hout h0⟩
    · exact Or.inl hg.1
  · obtain ⟨pre, post, hT, hpre, hpost, hshape⟩ := route_traced l s e
    rcases hT.2.2.1 f hf with h | h | ⟨-, k, ev, hk, ha⟩
    · simp at h
    · rw [h] at hfp; exact absurd hfp.symm partTable_ne
    · obtain ⟨hkp, hitem, h0, hout0, hnone⟩ := outage_end_from l _ ev f.table ha hfk
      have hj : NoJoin e.table ∨ ∀ ev ∈ pre, ev.point = pointWork := by
        rcases hshape with hw | ⟨hans, hpost0⟩
        · exact Or.inr hw
        · have hev : ev ∈ pre := by
            have := List.mem_of_getElem? hk
            rw [hans, hpost0] at this
            simpa using this
          obtain ⟨-, rfl, -⟩ := hpre ev hev
          exact Or.inl (Or.inl hkp)
      have hall := route_noJoin (s := s) hpre hpost hj
      have ht := hT.1
      simp only at ht
      have hsplit := runOf_split l s.table _ k ev hk
      have hitem' : f.table.item = s.table.outage := by
        rw [hitem]
        rcases noJoin_run_outage l _ s.table (fun ev' h => hall ev' (List.mem_of_mem_take h)) with
          h | h
        · exact h
        · exact absurd h h0
      have hne : f.table.item ≠ 0 := by rw [hitem]; exact h0
      obtain ⟨hz, hnone'⟩ := noJoin_run l f.table.item hne _ _
        (fun ev' h => hall ev' (List.mem_of_mem_drop h)) hout0 (by rw [hitem]; exact hnone)
      refine ⟨hne, hitem', ?_, ?_⟩
      · rw [ht, hsplit, hz]; exact fun h => hne h.symm
      · rw [ht, hsplit]; exact hnone'
  · obtain ⟨pre, post, hT, -, -, -⟩ := route_traced l s e
    have ht := hT.1
    simp only at ht
    rw [ht] at hout
    obtain ⟨k, ev, hk, a, ha, hak, hai⟩ := end_reached l _ s.table hinv h0 hin hout
    exact ⟨ofTable a, hT.2.2.2 k ev hk a ha (by rw [hak]; decide), rfl, hak, hai⟩

theorem filter_ofTable : ∀ fs : List TableEffect,
    (fs.map ofTable).filter (·.part == partWorkflow) = []
  | [] => rfl
  | a :: as => by
    rw [List.map_cons, List.filter_cons_of_neg (by simp [ofTable, partTable, partWorkflow]),
      filter_ofTable as]

/-- `coreEffect` passes `g` on exactly where the route gives the table nothing of it (`isC5`). -/
theorem coreEffect_forwards (l : Limits) (issue owner : String) (at_ : Time) (st : WorkflowRouting)
    (g : Workflow.Effect) :
    (coreEffect l issue owner at_ st g).effects.filter (·.part == partWorkflow) =
      st.effects.filter (·.part == partWorkflow) ++ (if isC5 g then [] else [forwarded issue g]) := by
  unfold coreEffect
  by_cases h1 : g.kind = Workflow.EffectOpen
  · rw [ite_eq_left h1]; simp [give, List.filter_append, filter_ofTable, isC5, h1]
  · rw [ite_eq_right h1]
    by_cases h2 : g.kind = Workflow.EffectClose
    · rw [ite_eq_left h2]; simp [give, List.filter_append, filter_ofTable, isC5, h2]
    · rw [ite_eq_right h2]
      by_cases h3 : g.kind = Workflow.EffectMoot
      · rw [ite_eq_left h3]; simp [give, List.filter_append, filter_ofTable, isC5, h3]
      · rw [ite_eq_right h3]
        by_cases h4 : g.kind = Workflow.EffectRound
        · rw [ite_eq_left h4]; simp [give, List.filter_append, filter_ofTable, isC5, h4]
        · rw [ite_eq_right h4]; simp [List.filter_append, forwarded, partWorkflow, isC5, h1, h2, h3, h4]

theorem fold_forwards (l : Limits) (issue owner : String) (at_ : Time) : ∀ (gs : List Workflow.Effect)
    (st : WorkflowRouting),
    (gs.foldl (coreEffect l issue owner at_) st).effects.filter (·.part == partWorkflow) =
      st.effects.filter (·.part == partWorkflow) ++
        (gs.filter (fun g => !isC5 g)).map (forwarded issue)
  | [], st => by simp
  | g :: gs, st => by
    rw [List.foldl_cons, fold_forwards l issue owner at_ gs, coreEffect_forwards]
    by_cases hc : isC5 g = true
    · rw [ite_eq_left hc, List.filter_cons_of_neg (by simp [hc])]
      simp
    · rw [ite_eq_right hc, List.filter_cons_of_pos (by simpa using hc), List.map_cons]
      simp

theorem fold_give_forwards (l : Limits) : ∀ (evs : List TableEvent) (st : WorkflowRouting),
    (evs.foldl (give l) st).effects.filter (·.part == partWorkflow) = st.effects.filter (·.part == partWorkflow)
  | [], _ => rfl
  | ev :: evs, st => by
    rw [List.foldl_cons, fold_give_forwards l evs]
    simp [give, List.filter_append, filter_ofTable]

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
    by_cases hr : ev.kind = Workflow.EventReport
    · rw [ite_eq_left hr, fold_answerRound, fold_give_forwards]
      exact fold_forwards l issue _ ev.«at» _ _
    · rw [ite_eq_right hr]
      exact fold_forwards l issue _ ev.«at» _ _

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
event it joins the open item. -/
theorem workflow_outage_item_holds_coverage :
    (find? owedID delivering.table.entries).map (fun x => (x.outagePoint, x.outage)) = some (2010100, 0) ∧
    (find? owedID (stepWorkflow defaultLimits delivering outageDue).1.table.entries).map
      (fun x => decide (x.outage ≠ 0) && x.outage == (stepWorkflow defaultLimits delivering outageDue).1.table.outage) =
      some true := by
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
    (stepWorkflow defaultLimits outageJoined deliveredLate).1.table.outage = 0 := by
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
/-- info: 'Daemon.route_opens_new_item' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_opens_new_item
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
/-- info: 'Daemon.runOf_split' depends on axioms: [propext] -/
#guard_msgs in #print axioms runOf_split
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
/-- info: 'Daemon.route_prune_end' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms route_prune_end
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
/-- info: 'Daemon.anyIn_of_none' depends on axioms: [propext] -/
#guard_msgs in #print axioms anyIn_of_none
/-- info: 'Daemon.permitted_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms permitted_step
/-- info: 'Daemon.prune_ends' depends on axioms: [propext] -/
#guard_msgs in #print axioms prune_ends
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
