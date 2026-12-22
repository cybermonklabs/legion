import Cores.Daemon.TableRules

/-!
The statements of the obligation table's theorems of R9: the table's part of `obligation_created`,
`obligation_kept`, `outage_item_holds`, `deadline_met` under the runner allowance, and
`owner_told_at_check`; `effects_emitted`; R7's alert point, `alert_once`; and, for the table split
per issue (INFRA-3570 plan v155, p-tree-core), the outage row's frame `OutageFrame`, the project's
outage item `ProjectOutageHolds`, the point keys `ProjectPointKeys` and the effect ids `EffectIds`.
Each is stated over a step function of the table's shape, so the copy's proof
(`Cores.Daemon.TableProofs`) and a planted fault's refutation (`Cores.Daemon.Faults`) state the same
thing; each quantifies over every `Limits`.

The table one step is given is one issue's, beside the project's outage row. Two kinds of run:

- An issue's run (`runOf`): the events of one issue, each applied to the issue's table beside an
  outage row the run gives with it (`OutageRow × TableEvent`), any row. The project's other issues
  write the outage row between this issue's events, so a statement over an issue's run holds however
  the project's issues interleave; the run where each row is the one the step before wrote is one
  case of it.
- A project's run (`projectRunOf`): every event of the project, each routed by `route` to the table
  of the issue of its obligation (`TableEvent.obligation`), beside the one outage row. Go's `route`
  is `obligationIssue`, the text of the subject before its first `/`, which never changes.
-/

namespace Daemon

open Core

abbrev StepFn := Limits → Table → TableEvent → Table × List TableEffect

/-- The issue's table after each event of `evs` in turn, under `step`, each applied beside its
outage row. -/
def runOf (step : StepFn) (l : Limits) : Table → List (OutageRow × TableEvent) → Table
  | t, [] => t
  | t, (o, e) :: es => runOf step l (step l { t with outage := o } e).1 es

/-- The issue's table before event `k` of `evs`, from the empty table. -/
def stateAt (step : StepFn) (l : Limits) (evs : List (OutageRow × TableEvent)) (k : Nat) : Table :=
  runOf step l Table.empty (evs.take k)

/-- The effects of event `i` of `evs`. -/
def effectsAt (step : StepFn) (l : Limits) (evs : List (OutageRow × TableEvent)) (i : Nat) :
    List TableEffect :=
  match evs[i]? with
  | some (o, e) => (step l { stateAt step l evs i with outage := o } e).2
  | none => []

/-- One issue's table as its row holds it (Go: `core_issue_tables.state`): its entries, its
Highest rows and its counter. -/
structure IssueTable where
  entries : List Entry
  highest : List Highest
  lastEffect : EffectID

def IssueTable.empty : IssueTable := { entries := [], highest := [], lastEffect := 0 }

/-- The issue's part of a table, which its row holds. -/
def Table.issuePart (t : Table) : IssueTable :=
  { entries := t.entries, highest := t.highest, lastEffect := t.lastEffect }

/-- A project's obligation tables: each issue's row, and the one outage row (Go:
`core_obligation_tables.state`). -/
structure Project where
  issues : String → IssueTable
  outage : OutageRow

def Project.empty : Project := { issues := fun _ => IssueTable.empty, outage := OutageRow.empty }

/-- What the apply of issue `k` steps: `k`'s table beside the outage row. -/
def Project.table (p : Project) (k : String) : Table :=
  { entries := (p.issues k).entries, highest := (p.issues k).highest,
    lastEffect := (p.issues k).lastEffect, outage := p.outage }

/-- The obligation a table event names: an Open's, a Close's or a Moot's identity, or a point
event's or an owner check's `ref`. -/
def TableEvent.obligation (e : TableEvent) : ID :=
  if e.kind = "open" then openID e.open_
  else if e.kind = "close" then closeID e.close
  else if e.kind = "moot" then mootID e.moot
  else e.ref

/-- One event of the project under `step`: applied to the table of the issue `route` gives its
obligation, beside the outage row. No other issue's row changes. -/
def projectStep (step : StepFn) (l : Limits) (route : ID → String) (p : Project) (e : TableEvent) :
    Project × List TableEffect :=
  let k := route e.obligation
  let r := step l (p.table k) e
  ({ issues := fun k' => if k' = k then r.1.issuePart else p.issues k', outage := r.1.outage }, r.2)

/-- The project after each event of `evs` in turn. -/
def projectRunOf (step : StepFn) (l : Limits) (route : ID → String) : Project → List TableEvent → Project
  | p, [] => p
  | p, e :: es => projectRunOf step l route (projectStep step l route p e).1 es

/-- The project before event `k` of `evs`, from the empty project. -/
def projectStateAt (step : StepFn) (l : Limits) (route : ID → String) (evs : List TableEvent)
    (k : Nat) : Project :=
  projectRunOf step l route Project.empty (evs.take k)

/-- The effects of event `i` of the project's run. -/
def projectEffectsAt (step : StepFn) (l : Limits) (route : ID → String) (evs : List TableEvent)
    (i : Nat) : List TableEffect :=
  match evs[i]? with
  | some e => (projectStep step l route (projectStateAt step l route evs i) e).2
  | none => []

/-- What no event changes once an entry exists: its identity, owner, creation time, points and
deadline. -/
def Entry.fixed (x : Entry) : ID × String × Time × Time × Time × Time × Time :=
  (x.id, x.owner, x.created, x.workPoint, x.alertPoint, x.outagePoint, x.deadline)

/-- The copy's own reading of a permitted end: a Close with the copy's `validOutcome`, or a Moot
with the copy's `withdrawing`. A proof device for the routed proofs (`WorkflowProofs.run_persist`);
`Kept` states the rule as `RuleEnd`. -/
def PermittedEnd (x : Entry) (e : TableEvent) : Prop :=
  (e.kind = "close" ∧ closeID e.close = x.id ∧ validOutcome x.id.kind e.close.outcome = true) ∨
    (e.kind = "moot" ∧ mootID e.moot = x.id ∧ withdrawing e.moot.by_ = true)

/-- `notice_discharge`: a held notice obligation leaves the table only at a Moot naming it by one of
the shared leaf's withdrawals (`LeafWithdrawal`, `core.go:90-109`). R7's notice row closes it when
"the work that the notice asks for happens", and "A turn that reads the notice closes nothing"; R7
"Discharge" adds the withdrawals ("closed as moot when the event that created it is undone by a
named withdrawing event of its producer"). No event of this slice does a notice's work or carries
a notice: `table.go:31-33`, "Notice obligations have no valid Close: they end only by withdrawal in
this slice, since no event carries a notice until the session feed returns with the stop route".
No core opens a notice at this head (`OpenedKind`) and the leaf names no notice bound (`core.go`,
`Bound`), but the table takes an Open of any kind under a bound it names or an `until`
(`table.go`, `Limits.Work`), so a notice entry can still exist, and this is its rule for it. Tests:
`TestStepTable` "a notice's close is refused and no other event ends it, so it ends only by
withdrawal" (`table_test.go:152`) and "notice can end by withdrawal" (`table_test.go:166`). -/
def NoticeDischarge (step : StepFn) : Prop :=
  ∀ l t e id x, id.kind = "notice" → find? id t.entries = some x →
    find? id (step l t e).1.entries = none →
    e.kind = "moot" ∧ mootID e.moot = id ∧ LeafWithdrawal e.moot.by_

/-- R7's permitted ends of entry `x` at event `e`, from the rules, not from the copy (INFRA-6532
R7, "Discharge": "The obligation closes only at one of its work outcomes, when the work that it asks
for happens. A turn that reads its notice does not close it ... An obligation is also closed as
moot when the event that created it is undone by a named withdrawing event of its producer"):

- a Close naming it with one of its kind's work outcomes, `R7Outcome` (`TableRules.lean`), which
  names none for a notice (no event of this slice does its work) and none for a kind no core opens;
- a Moot naming it by one of the shared leaf's withdrawals, `LeafWithdrawal` (`core.go:90-109`: "The
  composed step ends a Moot's entry by it, so each core maps its own reasons onto these words and on
  no other").

R7's carried notice is no event of this slice (`table.go:32-33`: "no event carries a notice until
the session feed returns with the stop route"), so it ends no entry here. -/
def RuleEnd (x : Entry) (e : TableEvent) : Prop :=
  (e.kind = "close" ∧ closeID e.close = x.id ∧ R7Outcome x.id.kind e.close.outcome) ∨
  (e.kind = "moot" ∧ mootID e.moot = x.id ∧ LeafWithdrawal e.moot.by_)

instance (x : Entry) (e : TableEvent) : Decidable (RuleEnd x e) := by
  unfold RuleEnd; infer_instance

/-- An Open names a work limit: a nonzero `until`, or a Bound a core names. -/
def OpenValid (l : Limits) (o : Core.Open) : Prop :=
  ¬ (o.until = 0 ∧ (l.work o.workLimit).2 = false)

/-- No Highest of `t` is lowered or dropped in `t'`. -/
def HighestKept (t t' : Table) : Prop :=
  ∀ k s h, highestOf k s t.highest = some h → ∃ h', highestOf k s t'.highest = some h' ∧ h ≤ h'

/-- Each entry's episode is at or below the Highest of its kind and subject. -/
def EpisodesBelow (t : Table) : Prop :=
  ∀ x ∈ t.entries, ∃ h, highestOf x.id.kind x.id.subject t.highest = some h ∧ x.id.episode ≤ h

/-- The kinds of event the table takes (`table.go:182-190`, `TableEventKind`): a core's Open, Close
and Moot, the runner's point event and the composed step's owner check. The runner's restart is none
of them (`table.go:38-39`: "The table takes no restart: no field lives only in memory, so the
runner's restart gives it nothing"; R8: "A restart is an event that drops what lives only in
memory"). -/
def TableTakes (k : String) : Prop :=
  k = "open" ∨ k = "close" ∨ k = "moot" ∨ k = "point" ∨ k = "owner_check"

instance (k : String) : Decidable (TableTakes k) := by unfold TableTakes; infer_instance

/-- `obligation_kept` (R9: "each obligation keeps its identity, deadline and points until a
permitted outcome that names it"), with R7's permitted ends stated by `RuleEnd`. It takes no
hypothesis (R9: "These theorems need no assumption"); each clause's premises are the cases of its
rule. A Close of a kind no core opens has no work outcome (`R7Outcome`), so it ends no entry.

1. An entry stays with its fixed fields (identity, owner, creation time, points, deadline; R7
   "Time": "No event moves a deadline or a point"), or leaves at an event that is a `RuleEnd` of it
   (R7: "No other event removes an obligation"); and a `RuleEnd` of it removes it.
2. No event lowers or drops a Highest (`table.go:41-42`: "no event lowers a Highest, so an episode
   that ended is never opened again").
3. A Moot whose By is none of the leaf's withdrawals changes no entry and no Highest, and is answered
   `refuse_moot` (R7: "no other event closes an obligation as moot"; `table.go:36-37`; test
   `TestStepTable` "a moot ends its entry only when a withdrawing event made it",
   `table_test.go:174`).
4. A Close whose outcome is none of its kind's work outcomes changes no entry and no Highest, and is
   answered `refuse_close` (`table.go:31`; tests `TestCloseRequiresKindSpecificOutcome`,
   `table_test.go:419`, and `TestValidOutcomeByKind`, `outcome_test.go`).
5. A Close with a work outcome, or a Moot by a withdrawal, of an identity with no entry is late and
   changes nothing at or below its Highest, and is answered `refuse_end` above it (`table.go:35-36`;
   test `TestStepTable` "a close or moot of an episode never opened is refused, and one at or below
   its Highest with no entry is late", `table_test.go:140`).
6. From the empty table, each entry's episode is at or below its Highest.
7. An event of a kind the table does not take (`TableTakes`), the runner's restart among them,
   changes no entry (R7: "No other event removes an obligation, a restart included"; R8: "A restart
   is an event that drops what lives only in memory", and the table keeps nothing only in memory,
   `table.go:38-39`; tests `TestStepTable` "an event the table does not take changes nothing, also
   after the owner was told", `table_test.go:244`, and "a restart reaches no table: an event of that
   word keeps every entry", `table_test.go:258`). -/
def Kept (step : StepFn) : Prop :=
  (∀ l t e id x, find? id t.entries = some x →
    ((∃ x', find? id (step l t e).1.entries = some x' ∧ x'.fixed = x.fixed) ∨
      (find? id (step l t e).1.entries = none ∧ RuleEnd x e)) ∧
    (RuleEnd x e → find? id (step l t e).1.entries = none)) ∧
  (∀ l t e, HighestKept t (step l t e).1) ∧
  (∀ l t e, e.kind = "moot" → ¬ LeafWithdrawal e.moot.by_ →
    (step l t e).1.entries = t.entries ∧ (step l t e).1.highest = t.highest ∧
    (step l t e).2 = [{ id := t.lastEffect + 1, kind := "refuse_moot", ref := mootID e.moot }]) ∧
  (∀ l t e, e.kind = "close" → ¬ R7Outcome e.close.kind e.close.outcome →
    (step l t e).1.entries = t.entries ∧ (step l t e).1.highest = t.highest ∧
    (step l t e).2 = [{ id := t.lastEffect + 1, kind := "refuse_close", ref := closeID e.close }]) ∧
  (∀ l t e id, ((e.kind = "close" ∧ closeID e.close = id ∧ R7Outcome id.kind e.close.outcome) ∨
      (e.kind = "moot" ∧ mootID e.moot = id ∧ LeafWithdrawal e.moot.by_)) →
    find? id t.entries = none →
    (above t.highest id = false → step l t e = (t, [])) ∧
    (above t.highest id = true → (step l t e).1.entries = t.entries ∧
      (step l t e).1.highest = t.highest ∧
      (step l t e).2 = [{ id := t.lastEffect + 1, kind := "refuse_end", ref := id }])) ∧
  (∀ l evs, EpisodesBelow (runOf step l Table.empty evs)) ∧
  (∀ l t e, ¬ TableTakes e.kind → (step l t e).1.entries = t.entries)

/-- An entry of `id` is made at event `i`: before it the table holds none, after it one. -/
def MadeAt (step : StepFn) (l : Limits) (evs : List (OutageRow × TableEvent)) (i : Nat) (id : ID) :
    Prop :=
  find? id (stateAt step l evs i).entries = none ∧ find? id (stateAt step l evs (i + 1)).entries ≠ none

/-- The table's part of `obligation_created`. A valid Open of an episode above its Highest makes one
entry, created at the event's runner time, with R7's work point, deadline, alert point and
outage point, raises its Highest to that episode, and asks the runner for a point event at each of
the three points. An Open at or below its Highest changes nothing (a replay). An Open above it that
names no work limit makes none and is answered `refuse_open`. No other event makes an entry. From
the empty table, a run holds each identity at most once, and makes an entry of each identity at most
once, also after the entry left. -/
def Created (step : StepFn) : Prop :=
  (∀ l t e, e.kind = "open" → above t.highest (openID e.open_) = true → OpenValid l e.open_ →
    ∃ x, (step l t e).1.entries = t.entries ++ [x] ∧ x.id = openID e.open_ ∧
      x.owner = e.open_.owner ∧ x.created = e.at_ ∧
      x.workPoint =
        (if e.open_.until = 0 then e.at_ + (l.work e.open_.workLimit).1 else e.open_.until) ∧
      x.deadline = x.workPoint + (l.start / 2 + l.turn + 4 * l.runner) ∧
      x.alertPoint = x.deadline - 2 * l.runner ∧
      x.outagePoint = x.deadline - l.runner ∧
      x.workDue = false ∧ x.ownerTold = false ∧ x.alerted = false ∧ x.outage = 0 ∧
      highestOf e.open_.kind e.open_.subject (step l t e).1.highest = some e.open_.episode ∧
      (step l t e).2 =
        [{ id := t.lastEffect + 1, kind := "ask_point", ref := x.id, point := pointWork,
           at_ := x.workPoint },
         { id := t.lastEffect + 1 + 1, kind := "ask_point", ref := x.id, point := pointAlert,
           at_ := x.alertPoint },
         { id := t.lastEffect + 1 + 1 + 1, kind := "ask_point", ref := x.id, point := pointOutage,
           at_ := x.outagePoint }]) ∧
  (∀ l t e, e.kind = "open" → above t.highest (openID e.open_) = false → step l t e = (t, [])) ∧
  (∀ l t e, e.kind = "open" → above t.highest (openID e.open_) = true → ¬ OpenValid l e.open_ →
    (step l t e).1.entries = t.entries ∧ (step l t e).1.highest = t.highest ∧
    (step l t e).2 = [{ id := t.lastEffect + 1, kind := "refuse_open", ref := openID e.open_ }]) ∧
  (∀ l t e, e.kind ≠ "open" → ∀ id, find? id (step l t e).1.entries ≠ none →
    find? id t.entries ≠ none) ∧
  (∀ l evs, ((runOf step l Table.empty evs).entries.map Entry.id).Nodup) ∧
  (∀ l evs i j id, i < j → MadeAt step l evs i id → ¬ MadeAt step l evs j id)

/-- The outage row agrees with one issue's table: each of its entries in an item is in the open
item and one of the item's members; each of its entries that is a member is in an item; the
members are each once; and an item is open exactly while it has a member. The table of every issue
of a state a project's run reaches agrees so (`ProjectOutageInv`); it is the hypothesis of the
routed step's outage statement (`WorkflowOutageHolds`). -/
def OutageInv (t : Table) : Prop :=
  (∀ x ∈ t.entries, x.outage ≠ 0 → x.outage = t.outage.item ∧ x.id ∈ t.outage.members) ∧
  (∀ x ∈ t.entries, x.id ∈ t.outage.members → x.outage ≠ 0) ∧
  t.outage.members.Nodup ∧
  (t.outage.item = 0 ↔ t.outage.members = [])

/-- `outage_item_holds`, the part one issue's step keeps (R9: "each obligation that is open at its
outage point is in its project's outage item, and an outage ends only when no obligation of it is
open"; R14: "At the outage point, an obligation that is still open joins the project's outage item
... The outage ends when no obligation of it is open. The next outage point after that opens a new
item"). It takes no hypothesis. The project's open item is `OutageRow.item`, 0 none, the last item
opened `OutageRow.lastItem`, and its members `OutageRow.members`; an entry's item is
`Entry.outage`, 0 none. The item's executor writes the Dispatch item from `outage_join` and
`outage_end` (README, "What this copy does not cover"). Clauses (a), (e) and (f) of the table before
the split per issue, and the half of (c) that names the item open now, read every issue's entries:
they are `ProjectOutageHolds`'.

- (b) At its outage point event, at or after the point, an entry in no item joins the open item, or
  opens one where none is open, and its identity is then one of the item's members
  (`table.go:22-26`; test `TestStepTable` "each entry open at its outage point joins the open outage
  item, which ends when none of it is open"). Its premise that the entry is in no item yet is the
  rule's case: an entry already in an item keeps it by (c) and (d).
- (c) Over an issue's run, once an entry's outage point event was applied at or after its point, at
  every later state where the entry is still open it is in an item, whatever events came between,
  events the table does not take among them, and whatever outage rows the other issues left (R7:
  "The outage item does not close it"; `table.go:38-39`).
- (d) At every event, an entry in an item that stays keeps that item.
- (g) An entry that joins an item when none is open opens an item that is not 0 (0 names none) and
  not the last item opened, and that item is then the last item opened (R14: "opens a new item";
  test `TestStepTable` "the outage item count skips zero when it wraps").
- (m) A step adds no member and removes none whose identity is no entry of its issue's table, so it
  leaves the members of the project's other issues as they were. -/
def OutageHolds (step : StepFn) : Prop :=
  (∀ l t e x, e.kind = "point" → e.point = pointOutage → find? e.ref t.entries = some x →
    x.outagePoint ≤ e.at_ → x.outage = 0 →
    ∃ x', find? e.ref (step l t e).1.entries = some x' ∧ x'.outage ≠ 0 ∧
      x'.outage = (step l t e).1.outage.item ∧ (t.outage.item ≠ 0 → x'.outage = t.outage.item) ∧
      e.ref ∈ (step l t e).1.outage.members) ∧
  (∀ l evs i o ev x, evs[i]? = some (o, ev) → ev.kind = "point" → ev.point = pointOutage →
    find? ev.ref (stateAt step l evs i).entries = some x → x.outagePoint ≤ ev.at_ →
    ∀ k y, i < k → find? ev.ref (stateAt step l evs k).entries = some y → y.outage ≠ 0) ∧
  (∀ l t e id x x', find? id t.entries = some x → x.outage ≠ 0 →
    find? id (step l t e).1.entries = some x' → x'.outage = x.outage) ∧
  (∀ l t e id x x', t.outage.item = 0 → find? id t.entries = some x → x.outage = 0 →
    find? id (step l t e).1.entries = some x' → x'.outage ≠ 0 →
    x'.outage ≠ t.outage.lastItem ∧ (step l t e).1.outage.lastItem = x'.outage) ∧
  (∀ l t e id, (∀ x ∈ t.entries, x.id ≠ id) →
    (id ∈ (step l t e).1.outage.members ↔ id ∈ t.outage.members))

/-- `deadline_met`, under the runner allowance. Event `i` made an entry and asked the runner for its
outage point event at `a.at_`, and the runner kept its allowance r for it: event `j`, after `i`, is
that point event, with runner time from `a.at_` to `a.at_` plus r. Then that time is by the deadline
the entry was made with, and from event `j` on the entry has left the table (a permitted end) or is
in an outage item, with its fixed fields. -/
def DeadlineMet (step : StepFn) : Prop :=
  ∀ l evs i j a o ev, a ∈ effectsAt step l evs i → a.kind = "ask_point" → a.point = pointOutage →
    i < j → evs[j]? = some (o, ev) → ev.kind = "point" → ev.ref = a.ref → ev.point = pointOutage →
    a.at_ ≤ ev.at_ → ev.at_ ≤ a.at_ + l.runner →
    ∃ x, find? a.ref (stateAt step l evs (i + 1)).entries = some x ∧ ev.at_ ≤ x.deadline ∧
      ∀ k, j < k → find? a.ref (stateAt step l evs k).entries = none ∨
        ∃ x', find? a.ref (stateAt step l evs k).entries = some x' ∧ x'.fixed = x.fixed ∧
          x'.outage ≠ 0

/-- `deadline_met`'s cover, the bound it names. `DeadlineMet` reads the runner allowance in `Int64`,
as the table's times are (`core.Time`, an `int64`; `Table.lean:3-7`: "the same `Int64`
arithmetic"), as `a.at_ ≤ ev.at_ ≤ a.at_ + r`. For an ask whose outage point plus r passes the
largest `Int64` that window wraps and holds no time, and `DeadlineMet` says nothing of that entry
(witness `wrapped_ask_outside_bound`; the comparison draws limits near the largest `int64`,
`generate_test.go:43-57`). This is `DeadlineMet` with the allowance read over the integers
(`Int64.toInt`) for every ask whose outage point plus r does not pass the largest `Int64`: each
outage point event of that entry from the asked point to that point plus r. Its hypotheses are
`DeadlineMet`'s, the runner allowance (R9: "It assumes only that the runner keeps the runner
allowance r for each event and its effects"; witness `pastAllowance_breaks_deadline`), and that
bound, `a.at_.toInt + l.runner.toInt ≤ Int64.maxValue.toInt`. -/
def DeadlineMetInt64 (step : StepFn) : Prop :=
  ∀ l evs i j a o ev, a ∈ effectsAt step l evs i → a.kind = "ask_point" → a.point = pointOutage →
    i < j → evs[j]? = some (o, ev) → ev.kind = "point" → ev.ref = a.ref → ev.point = pointOutage →
    a.at_.toInt + l.runner.toInt ≤ Int64.maxValue.toInt →
    a.at_.toInt ≤ ev.at_.toInt → ev.at_.toInt ≤ a.at_.toInt + l.runner.toInt →
    ∃ x, find? a.ref (stateAt step l evs (i + 1)).entries = some x ∧ ev.at_ ≤ x.deadline ∧
      ∀ k, j < k → find? a.ref (stateAt step l evs k).entries = none ∨
        ∃ x', find? a.ref (stateAt step l evs k).entries = some x' ∧ x'.fixed = x.fixed ∧
          x'.outage ≠ 0

/-- `owner_told_at_check`: the owner notice of an entry goes only at an owner check of it, while the
entry is in the table, after a point event of its work point at or after that point, and when no
Close of it by one of its kind's work outcomes (`R7Outcome`) and no Moot of it by one of the leaf's
withdrawals (`LeafWithdrawal`) was applied before: each one that came before the owner check came
before the entry existed. R7, "Escalation points": "At the work point the composed step first gives
the core that opened the obligation a work-point event naming it, and applies that core's step, its
`Close` or `Moot` included; only then, if the obligation is still open, it tells its owner";
`table.go:27-30`. Tests: `TestStepTable` "the work point goes to the core first, and its owner check
tells the owner once" (`table_test.go:185`) and "an entry its core closes at the work point leaves
its owner untold" (`table_test.go:200`). Per the ruling on kinds, the work outcomes are stated only
for the kinds a core opens. That the opening core's step comes between the work point and the owner
check is the composed step's, which gives the table both. -/
def OwnerToldAtCheck (step : StepFn) : Prop :=
  ∀ l evs k a, a ∈ effectsAt step l evs k → a.kind = "owner_notice" →
    ∃ o ev, evs[k]? = some (o, ev) ∧ ev.kind = "owner_check" ∧ ev.ref = a.ref ∧
      (∃ x, find? a.ref (stateAt step l evs k).entries = some x ∧
        ∃ i o' ep, i < k ∧ evs[i]? = some (o', ep) ∧ ep.kind = "point" ∧ ep.ref = a.ref ∧
          ep.point = pointWork ∧ x.workPoint ≤ ep.at_) ∧
      ∀ i o' ei, i < k → evs[i]? = some (o', ei) →
        ((ei.kind = "close" ∧ closeID ei.close = a.ref ∧ R7Outcome a.ref.kind ei.close.outcome) ∨
          (ei.kind = "moot" ∧ mootID ei.moot = a.ref ∧ LeafWithdrawal ei.moot.by_)) →
        find? a.ref (stateAt step l evs i).entries = none

/-- The table's four acts on an entry, each at one of its points (R7, "Escalation points"): the
work point given to the core, the owner told, the issue alerted, the join to the outage item. -/
def ActKind (k : String) : Prop :=
  k = "work_point" ∨ k = "owner_notice" ∨ k = "issue_alert" ∨ k = "outage_join"

instance (k : String) : Decidable (ActKind k) := by unfold ActKind; infer_instance

/-- The cases in which a step from `t` to `t'` at event `e` may answer effect `a`, each the rule of
its effect:

- `ask_point` only at an Open that makes an entry: above its Highest and naming a work limit, for
  that Open's identity (R7, "Escalation points": the points are fixed at creation; `table.go:19-20`).
- `work_point` only at a point event of an open entry's work point, at or after it, whose work
  point had not come (`table.go:22`: "A point event at or after its point, of an entry, acts
  once").
- `owner_notice` only at an owner check of an open entry whose work point came and whose owner was
  not told, to its owner (R7: "only then, if the obligation is still open, it tells its owner";
  `table.go:27-29`: "tells its owner, once").
- `issue_alert` only at a point event of an open entry's alert point, at or after it, of an entry
  not yet alerted, naming no recipient (R7, version of 2026-12-19: "The alert point is the deadline
  minus 2r. If the obligation is still open, the step writes it on its issue as a Dispatch message
  and posts once in #fleet-alerts ... No agent carries it, and the controller is not told").
- `outage_join` only at a point event of an open entry's outage point, at or after it, of an entry
  in no item, naming the item it joins, which is not 0 and is open after the step (R7: "If the
  obligation is open, it joins the project's outage item"; R14).
- `outage_end` only at the end of an entry of the issue that had joined an item, which leaves the
  open item, not 0, with no member: the item is closed after (R14: "The outage ends when no
  obligation of it is open"). That no entry of any issue is in the item after it is
  `ProjectOutageHolds` (e), on the states a project's run reaches, where the members are exactly
  the entries in the item.
- `refuse_open` only at an Open above its Highest that names no work limit (`table.go:20-21`).
- `refuse_close` only at a Close whose outcome is none of its kind's work outcomes (`R7Outcome`;
  `table.go:31`).
- `refuse_moot` only at a Moot by none of the leaf's withdrawals (`LeafWithdrawal`; `table.go:36-37`).
- `refuse_end` only at a Close by one of its kind's work outcomes, or a Moot by a withdrawal, of an
  identity with no entry above its Highest (`table.go:35-36`).

Tests: `TestStepTable` (`table_test.go`), whose cases compare every effect, among them "the work
point goes to the core first, and its owner check tells the owner once", "the alert point alerts
the issue once, and tells no agent" and "a point of an entry that ended does nothing". -/
def EffectJustified (l : Limits) (t t' : Table) (e : TableEvent) (a : TableEffect) : Prop :=
  (a.kind = "ask_point" ∧ e.kind = "open" ∧ above t.highest (openID e.open_) = true ∧
    OpenValid l e.open_ ∧ a.ref = openID e.open_) ∨
  (a.kind = "work_point" ∧ e.kind = "point" ∧ e.point = pointWork ∧ a.ref = e.ref ∧
    ∃ x, find? e.ref t.entries = some x ∧ x.workDue = false ∧ x.workPoint ≤ e.at_) ∨
  (a.kind = "owner_notice" ∧ e.kind = "owner_check" ∧ a.ref = e.ref ∧
    ∃ x, find? e.ref t.entries = some x ∧ x.workDue = true ∧ x.ownerTold = false ∧ a.to = x.owner) ∨
  (a.kind = "issue_alert" ∧ e.kind = "point" ∧ e.point = pointAlert ∧ a.ref = e.ref ∧ a.to = "" ∧
    ∃ x, find? e.ref t.entries = some x ∧ x.alerted = false ∧ x.alertPoint ≤ e.at_) ∨
  (a.kind = "outage_join" ∧ e.kind = "point" ∧ e.point = pointOutage ∧ a.ref = e.ref ∧
    a.item ≠ 0 ∧ a.item = t'.outage.item ∧
    ∃ x, find? e.ref t.entries = some x ∧ x.outage = 0 ∧ x.outagePoint ≤ e.at_) ∨
  (a.kind = "outage_end" ∧ a.item = t.outage.item ∧ a.item ≠ 0 ∧ t'.outage.item = 0 ∧
    t'.outage.members = [] ∧
    ∃ x ∈ t.entries, x.outage ≠ 0 ∧ find? x.id t'.entries = none) ∨
  (a.kind = "refuse_open" ∧ e.kind = "open" ∧ above t.highest (openID e.open_) = true ∧
    ¬ OpenValid l e.open_ ∧ a.ref = openID e.open_) ∨
  (a.kind = "refuse_close" ∧ e.kind = "close" ∧ ¬ R7Outcome e.close.kind e.close.outcome ∧
    a.ref = closeID e.close) ∨
  (a.kind = "refuse_moot" ∧ e.kind = "moot" ∧ ¬ LeafWithdrawal e.moot.by_ ∧
    a.ref = mootID e.moot) ∨
  (a.kind = "refuse_end" ∧
    ((e.kind = "close" ∧ a.ref = closeID e.close ∧
        R7Outcome e.close.kind e.close.outcome) ∨
      (e.kind = "moot" ∧ a.ref = mootID e.moot ∧ LeafWithdrawal e.moot.by_)) ∧
    find? a.ref t.entries = none ∧ above t.highest a.ref = true)

/-- `effects_emitted`: the step that acts on an entry emits the effect of its act, and emits no
effect but those its rules give, each act once.

1-4. The if direction. At or after its work point, an entry whose work point had not come answers
   `work_point`, for the core that opened it; an owner check of an entry whose work point came and
   whose owner was not told answers `owner_notice` to its owner; at or after its alert point, an
   entry not yet alerted answers `issue_alert`, to no recipient; at or after its outage point,
   an entry in no outage item answers `outage_join` with the item it joins, which is never 0 and is
   the item open after the step, and its id is the outage row's next. The requests for the three
   points, when an entry is made, are `obligation_created`'s.
5. The only-if direction: every effect a step answers is one `EffectJustified` gives.
6. A step answers each act at most once (`table.go:22`: "A point event at or after its point, of
   an entry, acts once"; `table.go:29`: "tells its owner, once").
7. From the empty table, no two steps answer the same act of the same entry (the same lines; test
   `TestStepTable` "the alert point alerts the issue once, and tells no agent"). -/
def EffectsEmitted (step : StepFn) : Prop :=
  (∀ l t e x, e.kind = "point" → e.point = pointWork → find? e.ref t.entries = some x →
    x.workDue = false → x.workPoint ≤ e.at_ →
    (step l t e).2 = [{ id := t.lastEffect + 1, kind := "work_point", ref := e.ref }]) ∧
  (∀ l t e x, e.kind = "owner_check" → find? e.ref t.entries = some x →
    x.workDue = true → x.ownerTold = false →
    (step l t e).2 =
      [{ id := t.lastEffect + 1, kind := "owner_notice", ref := e.ref, to := x.owner }]) ∧
  (∀ l t e x, e.kind = "point" → e.point = pointAlert → find? e.ref t.entries = some x →
    x.alerted = false → x.alertPoint ≤ e.at_ →
    (step l t e).2 = [{ id := t.lastEffect + 1, kind := "issue_alert", ref := e.ref }]) ∧
  (∀ l t e x, e.kind = "point" → e.point = pointOutage → find? e.ref t.entries = some x →
    x.outage = 0 → x.outagePoint ≤ e.at_ →
    ∃ k, k ≠ 0 ∧ (step l t e).1.outage.item = k ∧
      (step l t e).2 =
        [{ id := t.outage.lastEffect + 1, kind := "outage_join", ref := e.ref, item := k }]) ∧
  (∀ l t e a, a ∈ (step l t e).2 → EffectJustified l t (step l t e).1 e a) ∧
  (∀ l t e k, ActKind k → (step l t e).2.countP (fun a => a.kind == k) ≤ 1) ∧
  (∀ l evs i j a b, i < j → a ∈ effectsAt step l evs i → b ∈ effectsAt step l evs j →
    ActKind a.kind → b.kind = a.kind → b.ref ≠ a.ref)

/-- The words of the table's effects (`table.go`, `TableEffectKind`). The controller's notice is
none of them. -/
def TableWord (k : String) : Prop :=
  k = "ask_point" ∨ k = "work_point" ∨ k = "owner_notice" ∨ k = "issue_alert" ∨
    k = "outage_join" ∨ k = "outage_end" ∨ k = "refuse_open" ∨ k = "refuse_close" ∨
    k = "refuse_moot" ∨ k = "refuse_end"

instance (k : String) : Decidable (TableWord k) := by unfold TableWord; infer_instance

/-- How many alerts of `id` the effects `effs` hold. -/
def alertsOf (id : ID) (effs : List TableEffect) : Nat :=
  effs.countP (fun a => a.kind == "issue_alert" && a.ref == id)

/-- `alert_once`, R7's alert point (INFRA-6532 R7, version of 2026-12-19): "The alert point is the
deadline minus 2r. If the obligation is still open, the step writes it on its issue as a Dispatch
message and posts once in #fleet-alerts, the route of a notice that reaches no agent (R14), also
when a turn of the owner read the notice ... No agent carries it, and the controller is not told:
it sees open obligations on its hourly list, and its only push is the project's outage alert". The
table answers both writes as one effect, `issue_alert`, which the runner carries out as the
issue's Dispatch message and one alert (`table.go`, `IssueAlert`).

1. The controller is never told by the table: no step answers `controller_notice`, and every effect
   a step answers is one of the table's own words (`TableWord`).
2. Every `issue_alert` names no recipient (no agent carries it) and answers the runner's point event
   of its entry's alert point, at or after that point, of an entry that is open and not yet
   alerted: none comes before the alert point.
3. Over an issue's run from the empty table, beside any outage rows, an entry open at the runner's
   event of its alert point, at or after that point, gets exactly one alert: exactly one step of the
   run, that event's or one before it, answers an `issue_alert` of it, and that step answers one. It
   reads the effects the run answers, not the flag a step writes, so a step cannot meet it by
   resetting its own flag; and it holds whatever the owner did before, a turn that read the notice
   included, since the premise asks only that the entry is open.
4. The same over a project's run, of every obligation of every issue: exactly one step of the whole
   project's run answers an alert of it (`projectRunOf`, below). -/
def AlertOnce (step : StepFn) : Prop :=
  (∀ l t e a, a ∈ (step l t e).2 → a.kind ≠ "controller_notice" ∧ TableWord a.kind) ∧
  (∀ l t e a, a ∈ (step l t e).2 → a.kind = "issue_alert" →
    a.to = "" ∧ e.kind = "point" ∧ e.point = pointAlert ∧ a.ref = e.ref ∧
    ∃ x, find? e.ref t.entries = some x ∧ x.alertPoint ≤ e.at_ ∧ x.alerted = false) ∧
  (∀ l evs i o ev x, evs[i]? = some (o, ev) → ev.kind = "point" → ev.point = pointAlert →
    find? ev.ref (stateAt step l evs i).entries = some x → x.alertPoint ≤ ev.at_ →
    ∃ k, k ≤ i ∧ alertsOf ev.ref (effectsAt step l evs k) = 1 ∧
      ∀ k', k' ≠ k → alertsOf ev.ref (effectsAt step l evs k') = 0) ∧
  (∀ l route evs i ev x, evs[i]? = some ev → ev.kind = "point" → ev.point = pointAlert →
    find? ev.ref ((projectStateAt step l route evs i).table (route ev.ref)).entries = some x →
    x.alertPoint ≤ ev.at_ →
    ∃ k, k ≤ i ∧ alertsOf ev.ref (projectEffectsAt step l route evs k) = 1 ∧
      ∀ k', k' ≠ k → alertsOf ev.ref (projectEffectsAt step l route evs k') = 0)

/-! ## The project's outage row -/

/-- The outage row agrees with every issue's entries: each entry of any issue in an item is in the
open item; the members are exactly the identities of those entries, each once; and an item is open
exactly while it has a member. The table before the split per issue had the first clause alone
(`OutageInv` then), since its entries were all the project's. -/
def ProjectOutageInv (p : Project) : Prop :=
  (∀ k, ∀ x ∈ (p.issues k).entries, x.outage ≠ 0 → x.outage = p.outage.item) ∧
  p.outage.members.Nodup ∧
  (∀ id, id ∈ p.outage.members ↔ ∃ k, ∃ x ∈ (p.issues k).entries, x.id = id ∧ x.outage ≠ 0) ∧
  (p.outage.item = 0 ↔ p.outage.members = [])

/-- `outage_item_holds`, the part over all the project's issues, over a project's runs from the
empty project, for every route:

- (a) `ProjectOutageInv`: every entry of every issue in an item is in the open item, the members
  are exactly those entries, and an item is open exactly while it has a member.
- (c) Once an entry's outage point event was applied at or after its point, at every later state
  where its issue's table holds it, it is in the item open then.
- (e) A step answers `outage_end` of item k only when k was the open item before it, k is not 0,
  k is no longer open after it, and no entry of any issue is in k after it (`table.go:34-35`: "when
  the open item has no member left, of any issue, the item ends").
- (f) The open item stops being open only when no entry of any issue is in it after the step,
  which then answers `outage_end` of it.
- (f') A step after which no entry of any issue is in the open item k, where one was before,
  answers `outage_end` of k and leaves no item open.

Before the split per issue these were clauses (a), (c), (e) and (f) of `OutageHolds`, of every
table; here they are of every state a project's run reaches, because one issue's step reads the
other issues' entries only through the members, which agree with them on those states. -/
def ProjectOutageHolds (step : StepFn) : Prop :=
  (∀ l route evs, ProjectOutageInv (projectRunOf step l route Project.empty evs)) ∧
  (∀ l route evs i ev x, evs[i]? = some ev → ev.kind = "point" → ev.point = pointOutage →
    find? ev.ref ((projectStateAt step l route evs i).table (route ev.ref)).entries = some x →
    x.outagePoint ≤ ev.at_ →
    ∀ k y, i < k →
      find? ev.ref ((projectStateAt step l route evs k).table (route ev.ref)).entries = some y →
      y.outage ≠ 0 ∧ y.outage = (projectStateAt step l route evs k).outage.item) ∧
  (∀ l route evs i a, a ∈ projectEffectsAt step l route evs i → a.kind = "outage_end" →
    a.item = (projectStateAt step l route evs i).outage.item ∧ a.item ≠ 0 ∧
    (projectStateAt step l route evs (i + 1)).outage.item ≠ a.item ∧
    ∀ k, ∀ y ∈ ((projectStateAt step l route evs (i + 1)).issues k).entries, y.outage ≠ a.item) ∧
  (∀ l route evs i, i < evs.length → (projectStateAt step l route evs i).outage.item ≠ 0 →
    (projectStateAt step l route evs (i + 1)).outage.item ≠
      (projectStateAt step l route evs i).outage.item →
    (∀ k, ∀ y ∈ ((projectStateAt step l route evs (i + 1)).issues k).entries,
      y.outage ≠ (projectStateAt step l route evs i).outage.item) ∧
    ∃ a ∈ projectEffectsAt step l route evs i, a.kind = "outage_end" ∧
      a.item = (projectStateAt step l route evs i).outage.item) ∧
  (∀ l route evs i, i < evs.length → (projectStateAt step l route evs i).outage.item ≠ 0 →
    (∃ k, ∃ y ∈ ((projectStateAt step l route evs i).issues k).entries,
      y.outage = (projectStateAt step l route evs i).outage.item) →
    (∀ k, ∀ y ∈ ((projectStateAt step l route evs (i + 1)).issues k).entries,
      y.outage ≠ (projectStateAt step l route evs i).outage.item) →
    (projectStateAt step l route evs (i + 1)).outage.item = 0 ∧
    ∃ a ∈ projectEffectsAt step l route evs i, a.kind = "outage_end" ∧
      a.item = (projectStateAt step l route evs i).outage.item)

/-- The outage row's frame (LEGION, 2026-12-19 02:20:38Z: one project row, "written only when an
obligation reaches its outage point").

1. A step where `needsOutage` does not hold neither reads nor writes the outage row: from any row
   it writes the same issue table and answers the same effects, and leaves the row as it was. The
   apply of such a step takes no lock on the row, so applies of different issues run at once.
2. A step changes the outage row only where it answers `outage_join` (an obligation reached its
   outage point), or where an entry of its issue that had joined an item ends. -/
def OutageFrame (step : StepFn) : Prop :=
  (∀ l t o e, needsOutage t e = false →
    (step l { t with outage := o } e).1 = { (step l t e).1 with outage := o } ∧
    (step l { t with outage := o } e).2 = (step l t e).2) ∧
  (∀ l t e, (step l t e).1.outage ≠ t.outage →
    (∃ a ∈ (step l t e).2, a.kind = "outage_join") ∨
      ∃ x ∈ t.entries, x.outage ≠ 0 ∧ find? x.id (step l t e).1.entries = none)

/-! ## Point keys and effect ids -/

/-- How many `ask_point` effects of `effs` ask point `p` of `id`. -/
def asksOf (id : ID) (p : String) (effs : List TableEffect) : Nat :=
  effs.countP (fun a => a.kind == "ask_point" && a.ref == id && a.point == p)

/-- Over a project's run, no two `ask_point` effects ask the same point of the same obligation, so
the runner's key of a point, `point:<project>:<kind>:<episode>:<point>:<subject>`, which names the
obligation and the point (`corerun.Runner.DeliverPoint`), is spent by one point. Before the split
per issue the key named the effect's id, which one counter kept distinct over the project; ids
now repeat across issues, and this statement takes that role. -/
def ProjectPointKeys (step : StepFn) : Prop :=
  ∀ l route evs i j id p, 0 < asksOf id p (projectEffectsAt step l route evs i) →
    0 < asksOf id p (projectEffectsAt step l route evs j) →
    i = j ∧ asksOf id p (projectEffectsAt step l route evs i) = 1

/-- The last identity of `ids` when each is the one before it plus 1 and the first is `from_ + 1`:
`from_` for none, and nothing when one breaks the chain. -/
def nextIds (from_ : EffectID) : List EffectID → Option EffectID
  | [] => some from_
  | id :: ids => if id = from_ + 1 then nextIds id ids else none

/-- Whether an effect is the outage item's, whose id the outage row's counter mints. -/
def isOutageEffect (a : TableEffect) : Bool := a.kind == "outage_join" || a.kind == "outage_end"

/-- The ids of an issue's run's effects but the outage item's, step by step. -/
def issueRunIds (step : StepFn) (l : Limits) (evs : List (OutageRow × TableEvent)) : List EffectID :=
  (List.range evs.length).flatMap fun i =>
    ((effectsAt step l evs i).filter (fun a => !isOutageEffect a)).map (·.id)

/-- The ids of a project's run's outage effects, step by step. -/
def projectOutageIds (step : StepFn) (l : Limits) (route : ID → String) (evs : List TableEvent) :
    List EffectID :=
  (List.range evs.length).flatMap fun i =>
    ((projectEffectsAt step l route evs i).filter isOutageEffect).map (·.id)

/-- Effect identity of the table's step (R8, "Effect result": "Each effect has an identity"; the
table mints them: "the next effect takes LastEffect+1", `table.go`).

1. A step's effects but the outage item's carry, in their order, the next ids of the issue's
   counter, and the counter after the step is the last.
2. A step's `outage_join` and `outage_end` carry, in their order, the next ids of the outage row's
   counter, and the row's counter after the step is the last.
3. Over an issue's run from the empty table, beside any outage rows, minting at most the largest
   `Int64` ids, each id but the outage item's is above every one before it and above 0.
4. Over a project's run from the empty project, every route, with at most the largest `Int64`
   outage effects, each outage id, of any issue, is above every one before it and above 0: two
   issues' joins of one item never share an id, as Dispatch's key (project, item, effect) needs.

The ids of clause 3 repeat across issues: no reader of them needs them distinct across issues (the
point key names the obligation, `ProjectPointKeys`; the runner's rows of an effect are keyed by the
issue, `core_effects (core, subject, id)`). -/
def EffectIds (step : StepFn) : Prop :=
  (∀ l t e, nextIds t.lastEffect (((step l t e).2.filter (fun a => !isOutageEffect a)).map (·.id)) =
      some (step l t e).1.lastEffect) ∧
  (∀ l t e, nextIds t.outage.lastEffect (((step l t e).2.filter isOutageEffect).map (·.id)) =
      some (step l t e).1.outage.lastEffect) ∧
  (∀ l evs, ((issueRunIds step l evs).length : Int) ≤ Int64.maxValue.toInt →
      (issueRunIds step l evs).Pairwise (· < ·) ∧ ∀ id ∈ issueRunIds step l evs, 0 < id) ∧
  (∀ l route evs, ((projectOutageIds step l route evs).length : Int) ≤ Int64.maxValue.toInt →
      (projectOutageIds step l route evs).Pairwise (· < ·) ∧
        ∀ id ∈ projectOutageIds step l route evs, 0 < id)

end Daemon
