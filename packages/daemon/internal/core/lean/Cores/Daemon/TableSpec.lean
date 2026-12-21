import Cores.Daemon.TableRules

/-!
The statements of the obligation table's theorems of R9: the table's part of `obligation_created`,
`obligation_kept`, `outage_item_holds`, `deadline_met` under the runner allowance, and
`owner_told_at_check`; `effects_emitted`; and R7's alert point, `alert_once`. Each is stated over a
step function of the table's shape, so the copy's
proof (`Cores.Daemon.TableProofs`) and a planted fault's refutation (`Cores.Daemon.Faults`) state the
same thing; each quantifies over every `Limits`.
-/

namespace Daemon

open Core

abbrev StepFn := Limits → Table → TableEvent → Table × List TableEffect

/-- The table after each event of `evs` in turn, under `step`. -/
def runOf (step : StepFn) (l : Limits) : Table → List TableEvent → Table
  | t, [] => t
  | t, e :: es => runOf step l (step l t e).1 es

/-- The table before event `k` of `evs`, from the empty table. -/
def stateAt (step : StepFn) (l : Limits) (evs : List TableEvent) (k : Nat) : Table :=
  runOf step l Table.empty (evs.take k)

/-- The effects of event `i` of `evs`. -/
def effectsAt (step : StepFn) (l : Limits) (evs : List TableEvent) (i : Nat) : List TableEffect :=
  match evs[i]? with
  | some e => (step l (stateAt step l evs i) e).2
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
the shared leaf's withdrawals (`LeafWithdrawal`, `core.go:81-100`). R7's notice row closes it when
"the work that the notice asks for happens", and "A turn that reads the notice closes nothing"; R7
"Discharge" adds the withdrawals ("closed as moot when the event that created it is undone by a
named withdrawing event of its producer"). No event of this slice does a notice's work or carries
a notice: `table.go:27-30`, "Notice obligations have no valid Close: they end only by withdrawal in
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
- a Moot naming it by one of the shared leaf's withdrawals, `LeafWithdrawal` (`core.go:81-100`: "The
  composed step ends a Moot's entry by it, so each core maps its own reasons onto these words and on
  no other").

R7's carried notice is no event of this slice (`table.go:27-30`: "no event carries a notice until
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

/-- The kinds of event the table takes (`table.go:154-163`, `TableEventKind`): a core's Open, Close
and Moot, the runner's point event and the composed step's owner check. The runner's restart is none
of them (`table.go:33-34`: "The table takes no restart: no field lives only in memory, so the
runner's restart gives it nothing"; R8: "A restart is an event that drops what lives only in
memory"). -/
def TableTakes (k : String) : Prop :=
  k = "open" ∨ k = "close" ∨ k = "moot" ∨ k = "point" ∨ k = "owner_check" ∨ k = "retry_work"

instance (k : String) : Decidable (TableTakes k) := by unfold TableTakes; infer_instance

/-- `obligation_kept` (R9: "each obligation keeps its identity, deadline and points until a
permitted outcome that names it"), with R7's permitted ends stated by `RuleEnd`. It takes no
hypothesis (R9: "These theorems need no assumption"); each clause's premises are the cases of its
rule. A Close of a kind no core opens has no work outcome (`R7Outcome`), so it ends no entry.

1. An entry stays with its fixed fields (identity, owner, creation time, points, deadline; R7
   "Time": "No event moves a deadline or a point"), or leaves at an event that is a `RuleEnd` of it
   (R7: "No other event removes an obligation"); and a `RuleEnd` of it removes it.
2. No event lowers or drops a Highest (`table.go:36-37`: "no event lowers a Highest, so an episode
   that ended is never opened again").
3. A Moot whose By is none of the leaf's withdrawals changes no entry and no Highest, and is answered
   `refuse_moot` (R7: "no other event closes an obligation as moot"; `table.go:32`; test
   `TestStepTable` "a moot ends its entry only when a withdrawing event made it",
   `table_test.go:174`).
4. A Close whose outcome is none of its kind's work outcomes changes no entry and no Highest, and is
   answered `refuse_close` (`table.go:27-28`; tests `TestCloseRequiresKindSpecificOutcome`,
   `table_test.go:329`, and `TestValidOutcomeByKind`, `outcome_test.go`).
5. A Close with a work outcome, or a Moot by a withdrawal, of an identity with no entry is late and
   changes nothing at or below its Highest, and is answered `refuse_end` above it (`table.go:30-32`;
   test `TestStepTable` "a close or moot of an episode never opened is refused, and one at or below
   its Highest with no entry is late", `table_test.go:140`).
6. From the empty table, each entry's episode is at or below its Highest.
7. An event of a kind the table does not take (`TableTakes`), the runner's restart among them,
   changes no entry (R7: "No other event removes an obligation, a restart included"; R8: "A restart
   is an event that drops what lives only in memory", and the table keeps nothing only in memory,
   `table.go:33-34`; tests `TestStepTable` "an event the table does not take changes nothing, also
   after the owner was told", `table_test.go:223`, and "a restart reaches no table: an event of that
   word keeps every entry", `table_test.go:237`). -/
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
def MadeAt (step : StepFn) (l : Limits) (evs : List TableEvent) (i : Nat) (id : ID) : Prop :=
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
    ¬ WorkOnlyKind e.open_.kind →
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

/-- Every entry that joined an outage item is in the item open now. -/
def OutageInv (t : Table) : Prop :=
  ∀ x ∈ t.entries, x.outage ≠ 0 → x.outage = t.outage

/-- `outage_item_holds` (R9: "each obligation that is open at its outage point is in its project's
outage item, and an outage ends only when no obligation of it is open"; R14: "At the outage point,
an obligation that is still open joins the project's outage item ... The outage ends when no
obligation of it is open. The next outage point after that opens a new item"). It takes no
hypothesis: R9 lists it among the theorems that need no assumption. The table's open item is
`Table.outage`, 0 none, and `Table.lastOutage` the last item opened; an entry's item is
`Entry.outage`, 0 none (`table.go:111-112`, `table.go:134-136`). The item's executor writes the
Dispatch item from `outage_join` and `outage_end` (README, "What this copy does not cover").

- (a) From the empty table, every entry in an item is in the item open now.
- (b) At its outage point event, at or after the point, an entry in no item joins the open item, or
  opens one where none is open (`table.go:20-22`; test `TestStepTable` "each entry open at its
  outage point joins the open outage item, which ends when none of it is open",
  `table_test.go:284`). Its premise that the entry is in no item yet is the rule's case: an entry
  already in an item keeps it by (c) and (d).
- (c) From the empty table, once an entry's outage point event was applied at or after its point, at
  every later state where the entry is still open it is in the item open then, whatever events came
  between, events the table does not take among them (R7: "The outage item does not close it";
  `table.go:33-34`).
- (d) At every event, an entry in an item that stays keeps that item.
- (e) A step answers `outage_end` of item k only when k was the open item before it, no entry is in
  k after it, and k is no longer open; and the open item stops being open only when no entry is in
  it after the step, which then answers `outage_end` of it (`table.go:30`: "When the last entry of
  an outage ends, the item ends").
- (f) A step after which no entry is in the open item k, where one was before, answers
  `outage_end` of k and leaves no item open.
- (g) An entry that joins an item when none is open opens an item that is not 0 (0 names none) and
  not the last item opened, and that item is then the last item opened (R14: "opens a new item";
  test `TestStepTable` "the outage item count skips zero when it wraps", `table_test.go:250`). -/
def OutageHolds (step : StepFn) : Prop :=
  (∀ l evs, OutageInv (runOf step l Table.empty evs)) ∧
  (∀ l t e x, e.kind = "point" → e.point = pointOutage → find? e.ref t.entries = some x →
    ¬ WorkOnlyKind e.ref.kind → x.outagePoint ≤ e.at_ → x.outage = 0 →
    ∃ x', find? e.ref (step l t e).1.entries = some x' ∧ x'.outage ≠ 0 ∧
      x'.outage = (step l t e).1.outage ∧ (t.outage ≠ 0 → x'.outage = t.outage)) ∧
  (∀ l evs i ev x, evs[i]? = some ev → ev.kind = "point" → ev.point = pointOutage →
    find? ev.ref (stateAt step l evs i).entries = some x →
    ¬ WorkOnlyKind ev.ref.kind → x.outagePoint ≤ ev.at_ →
    ∀ k y, i < k → find? ev.ref (stateAt step l evs k).entries = some y →
      y.outage ≠ 0 ∧ y.outage = (stateAt step l evs k).outage) ∧
  (∀ l t e id x x', find? id t.entries = some x → x.outage ≠ 0 →
    find? id (step l t e).1.entries = some x' → x'.outage = x.outage) ∧
  (∀ l t e a, a ∈ (step l t e).2 → a.kind = "outage_end" →
    a.item = t.outage ∧ a.item ≠ 0 ∧ (step l t e).1.outage ≠ a.item ∧
    ∀ y ∈ (step l t e).1.entries, y.outage ≠ a.item) ∧
  (∀ l t e, t.outage ≠ 0 → (step l t e).1.outage ≠ t.outage →
    (∀ y ∈ (step l t e).1.entries, y.outage ≠ t.outage) ∧
    ∃ a ∈ (step l t e).2, a.kind = "outage_end" ∧ a.item = t.outage) ∧
  (∀ l t e, t.outage ≠ 0 → (∃ y ∈ t.entries, y.outage = t.outage) →
    (∀ y ∈ (step l t e).1.entries, y.outage ≠ t.outage) →
    (step l t e).1.outage = 0 ∧ ∃ a ∈ (step l t e).2, a.kind = "outage_end" ∧ a.item = t.outage) ∧
  (∀ l t e id x x', t.outage = 0 → find? id t.entries = some x → x.outage = 0 →
    find? id (step l t e).1.entries = some x' → x'.outage ≠ 0 →
    x'.outage ≠ t.lastOutage ∧ (step l t e).1.lastOutage = x'.outage)

/-- `deadline_met`, under the runner allowance. Event `i` made an entry and asked the runner for its
outage point event at `a.at_`, and the runner kept its allowance r for it: event `j`, after `i`, is
that point event, with runner time from `a.at_` to `a.at_` plus r. Then that time is by the deadline
the entry was made with, and from event `j` on the entry has left the table (a permitted end) or is
in an outage item, with its fixed fields. -/
def DeadlineMet (step : StepFn) : Prop :=
  ∀ l evs i j a ev, a ∈ effectsAt step l evs i → a.kind = "ask_point" → a.point = pointOutage →
    i < j → evs[j]? = some ev → ev.kind = "point" → ev.ref = a.ref → ev.point = pointOutage →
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
  ∀ l evs i j a ev, a ∈ effectsAt step l evs i → a.kind = "ask_point" → a.point = pointOutage →
    i < j → evs[j]? = some ev → ev.kind = "point" → ev.ref = a.ref → ev.point = pointOutage →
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
`table.go:23-26`. Tests: `TestStepTable` "the work point goes to the core first, and its owner check
tells the owner once" (`table_test.go:185`) and "an entry its core closes at the work point leaves
its owner untold" (`table_test.go:200`). Per the ruling on kinds, the work outcomes are stated only
for the kinds a core opens. That the opening core's step comes between the work point and the owner
check is the composed step's, which gives the table both. -/
def OwnerToldAtCheck (step : StepFn) : Prop :=
  ∀ l evs k a, a ∈ effectsAt step l evs k → a.kind = "owner_notice" →
    ∃ ev, evs[k]? = some ev ∧ ev.kind = "owner_check" ∧ ev.ref = a.ref ∧
      (∃ x, find? a.ref (stateAt step l evs k).entries = some x ∧
        ∃ i ep, i < k ∧ evs[i]? = some ep ∧ ep.kind = "point" ∧ ep.ref = a.ref ∧
          ep.point = pointWork ∧ x.workPoint ≤ ep.at_) ∧
      ∀ i ei, i < k → evs[i]? = some ei →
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
  that Open's identity (R7, "Escalation points": the points are fixed at creation; `table.go:17-18`).
- `work_point` only at a point event of an open entry's work point, at or after it, whose work
  point had not come (`table.go:20-21`: "A point event at or after its point, of an entry, acts
  once").
- `owner_notice` only at an owner check of an open entry whose work point came and whose owner was
  not told, to its owner (R7: "only then, if the obligation is still open, it tells its owner";
  `table.go:23-25`: "tells its owner, once").
- `issue_alert` only at a point event of an open entry's alert point, at or after it, of an entry
  not yet alerted, naming no recipient (R7, version of 2026-12-19: "The alert point is the deadline
  minus 2r. If the obligation is still open, the step writes it on its issue as a Dispatch message
  and posts once in #fleet-alerts ... No agent carries it, and the controller is not told").
- `outage_join` only at a point event of an open entry's outage point, at or after it, of an entry
  in no item, naming the item it joins, which is not 0 and is open after the step (R7: "If the
  obligation is open, it joins the project's outage item"; R14).
- `outage_end` only as `outage_item_holds` (e) says: of the item open before, which is not 0, is
  closed after, and holds no entry after (R14: "The outage ends when no obligation of it is open").
- `refuse_open` only at an Open above its Highest that names no work limit (`table.go:18-19`).
- `refuse_close` only at a Close whose outcome is none of its kind's work outcomes (`R7Outcome`;
  `table.go:27`).
- `refuse_moot` only at a Moot by none of the leaf's withdrawals (`LeafWithdrawal`; `table.go:32`).
- `refuse_end` only at a Close by one of its kind's work outcomes, or a Moot by a withdrawal, of an
  identity with no entry above its Highest (`table.go:30-32`).

Tests: `TestStepTable` (`table_test.go`), whose cases compare every effect, among them "the work
point goes to the core first, and its owner check tells the owner once", "the alert point alerts
the issue once, and tells no agent" and "a point of an entry that ended does nothing". -/
def EffectJustified (l : Limits) (t t' : Table) (e : TableEvent) (a : TableEffect) : Prop :=
  (a.kind = "ask_point" ∧ e.kind = "open" ∧ above t.highest (openID e.open_) = true ∧
    OpenValid l e.open_ ∧ a.ref = openID e.open_) ∨
  (a.kind = "work_point" ∧ e.kind = "point" ∧ e.point = pointWork ∧ a.ref = e.ref ∧
    ∃ x, find? e.ref t.entries = some x ∧ x.workDue = false ∧ x.deliveryPoint ≤ e.at_) ∨
  (a.kind = "owner_notice" ∧ e.kind = "owner_check" ∧ a.ref = e.ref ∧
    ∃ x, find? e.ref t.entries = some x ∧ x.workDue = true ∧ x.ownerTold = false ∧ a.to = x.owner) ∨
  (a.kind = "issue_alert" ∧ e.kind = "point" ∧ e.point = pointAlert ∧ a.ref = e.ref ∧ a.to = "" ∧
    ∃ x, find? e.ref t.entries = some x ∧ x.alerted = false ∧ x.alertPoint ≤ e.at_) ∨
  (a.kind = "outage_join" ∧ e.kind = "point" ∧ e.point = pointOutage ∧ a.ref = e.ref ∧
    a.item ≠ 0 ∧ a.item = t'.outage ∧
    ∃ x, find? e.ref t.entries = some x ∧ x.outage = 0 ∧ x.outagePoint ≤ e.at_) ∨
  (a.kind = "outage_end" ∧ a.item = t.outage ∧ a.item ≠ 0 ∧ t'.outage ≠ a.item ∧
    ∀ y ∈ t'.entries, y.outage ≠ a.item) ∨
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
    find? a.ref t.entries = none ∧ above t.highest a.ref = true) ∨
  (a.kind = "ask_point" ∧ e.kind = "retry_work" ∧ a.ref = e.ref ∧ WorkOnlyKind e.ref.kind ∧
    a.point = pointWork ∧ a.at_ = e.at_ + 60000 ∧
    ∃ x, find? e.ref t.entries = some x ∧ x.workDue = true)

/-- `effects_emitted`: the step that acts on an entry emits the effect of its act, and emits no
effect but those its rules give, each act once.

1-4. The if direction. At or after its work point, an entry whose work point had not come answers
   `work_point`, for the core that opened it; an owner check of an entry whose work point came and
   whose owner was not told answers `owner_notice` to its owner; at or after its alert point, an
   entry not yet alerted answers `issue_alert`, to no recipient; at or after its outage point,
   an entry in no outage item answers `outage_join` with the item it joins, which is never 0 and is
   the item open after the step. The requests for the three points, when an entry is made, are
   `obligation_created`'s.
5. The only-if direction: every effect a step answers is one `EffectJustified` gives.
6. A step answers each act at most once (`table.go:20-21`: "A point event at or after its point, of
   an entry, acts once"; `table.go:25`: "tells its owner, once").
7. From the empty table, no two steps answer the same act of the same entry (the same lines; test
   `TestStepTable` "the alert point alerts the issue once, and tells no agent"). -/
def EffectsEmitted (step : StepFn) : Prop :=
  (∀ l t e x, e.kind = "point" → e.point = pointWork → find? e.ref t.entries = some x →
    ¬ WorkOnlyKind e.ref.kind → x.retryPoint = 0 → x.workDue = false → x.workPoint ≤ e.at_ →
    (step l t e).2 = [{ id := t.lastEffect + 1, kind := "work_point", ref := e.ref }]) ∧
  (∀ l t e x, e.kind = "owner_check" → find? e.ref t.entries = some x →
    ¬ WorkOnlyKind e.ref.kind → x.workDue = true → x.ownerTold = false →
    (step l t e).2 =
      [{ id := t.lastEffect + 1, kind := "owner_notice", ref := e.ref, to := x.owner }]) ∧
  (∀ l t e x, e.kind = "point" → e.point = pointAlert → find? e.ref t.entries = some x →
    ¬ WorkOnlyKind e.ref.kind → x.alerted = false → x.alertPoint ≤ e.at_ →
    (step l t e).2 = [{ id := t.lastEffect + 1, kind := "issue_alert", ref := e.ref }]) ∧
  (∀ l t e x, e.kind = "point" → e.point = pointOutage → find? e.ref t.entries = some x →
    ¬ WorkOnlyKind e.ref.kind → x.outage = 0 → x.outagePoint ≤ e.at_ →
    ∃ k, k ≠ 0 ∧ (step l t e).1.outage = k ∧
      (step l t e).2 = [{ id := t.lastEffect + 1, kind := "outage_join", ref := e.ref, item := k }]) ∧
  (∀ l t e a, a ∈ (step l t e).2 → EffectJustified l t (step l t e).1 e a) ∧
  (∀ l t e k, ActKind k → (step l t e).2.countP (fun a => a.kind == k) ≤ 1) ∧
  (∀ l evs i j a b, i < j → a ∈ effectsAt step l evs i → b ∈ effectsAt step l evs j →
    ActKind a.kind → (a.kind = "work_point" → ¬ WorkOnlyKind a.ref.kind) → b.kind = a.kind → b.ref ≠ a.ref)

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
3. Over a run from the empty table, an entry open at the runner's event of its alert point, at or
   after that point, gets exactly one alert: exactly one step of the run, that event's or one
   before it, answers an `issue_alert` of it, and that step answers one. It reads the effects the
   run answers, not the flag a step writes, so a step cannot meet it by resetting its own flag; and
   it holds whatever the owner did before, a turn that read the notice included, since the
   premise asks only that the entry is open. -/
def AlertOnce (step : StepFn) : Prop :=
  (∀ l t e a, a ∈ (step l t e).2 → a.kind ≠ "controller_notice" ∧ TableWord a.kind) ∧
  (∀ l t e a, a ∈ (step l t e).2 → a.kind = "issue_alert" →
    a.to = "" ∧ e.kind = "point" ∧ e.point = pointAlert ∧ a.ref = e.ref ∧
    ∃ x, find? e.ref t.entries = some x ∧ x.alertPoint ≤ e.at_ ∧ x.alerted = false) ∧
  (∀ l evs i ev x, evs[i]? = some ev → ev.kind = "point" → ev.point = pointAlert →
    find? ev.ref (stateAt step l evs i).entries = some x →
    ¬ WorkOnlyKind ev.ref.kind → x.alertPoint ≤ ev.at_ →
    ∃ k, k ≤ i ∧ alertsOf ev.ref (effectsAt step l evs k) = 1 ∧
      ∀ k', k' ≠ k → alertsOf ev.ref (effectsAt step l evs k') = 0)

end Daemon
