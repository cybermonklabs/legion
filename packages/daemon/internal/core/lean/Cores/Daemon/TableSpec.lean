import Cores.Daemon.Table

/-!
The statements of the obligation table's theorems of R9: the table's part of `obligation_created`,
`obligation_kept`, `outage_item_holds`, `deadline_met` under the runner allowance, and
`owner_told_at_check`. Each is stated over a step function of the table's shape, so the copy's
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
  (x.id, x.owner, x.created, x.workPoint, x.controllerPoint, x.outagePoint, x.deadline)

/-- A Close with a valid kind-specific outcome, a withdrawing Moot, or a carry of a notice (or of
an escalated non-notice) can end an entry. -/
def PermittedEnd (x : Entry) (e : TableEvent) : Prop :=
  (e.kind = "close" ∧ closeID e.close = x.id ∧ validOutcome x.id.kind e.close.outcome = true) ∨
    (e.kind = "moot" ∧ mootID e.moot = x.id ∧ withdrawing e.moot.by_ = true) ∨
    (e.kind = "notice_carried" ∧ e.ref = x.id ∧
      (x.id.kind = noticeKind ∨ x.ownerTold = true ∨ x.controllerTold = true))
/-- A held notice can leave only through its carry or a valid withdrawal. -/
def NoticeDischarge (step : StepFn) : Prop :=
  ∀ l t e id x, id.kind = noticeKind → find? id t.entries = some x →
    find? id (step l t e).1.entries = none →
    (e.kind = "notice_carried" ∧ e.ref = id) ∨
      (e.kind = "moot" ∧ mootID e.moot = id ∧ withdrawing e.moot.by_ = true)


/-- An Open names a work limit: a nonzero `until`, or a Bound a core names. -/
def OpenValid (l : Limits) (o : Core.Open) : Prop :=
  ¬ (o.until = 0 ∧ (l.work o.workLimit).2 = false)

/-- No Highest of `t` is lowered or dropped in `t'`. -/
def HighestKept (t t' : Table) : Prop :=
  ∀ k s h, highestOf k s t.highest = some h → ∃ h', highestOf k s t'.highest = some h' ∧ h ≤ h'

/-- Each entry's episode is at or below the Highest of its kind and subject. -/
def EpisodesBelow (t : Table) : Prop :=
  ∀ x ∈ t.entries, ∃ h, highestOf x.id.kind x.id.subject t.highest = some h ∧ x.id.episode ≤ h

/-- An invalid Close is refused without changing the entries or their episode records. -/
def InvalidCloseRefused (step : StepFn) : Prop :=
  ∀ l t e, e.kind = "close" → validOutcome e.close.kind e.close.outcome = false →
    (step l t e).1.entries = t.entries ∧ (step l t e).1.highest = t.highest ∧
    (step l t e).2 = [{ id := t.lastEffect + 1, kind := "refuse_close", ref := closeID e.close }]

/-- `obligation_kept`. An entry stays with its fixed fields unless a permitted end names it,
and a permitted end removes it. Highest never decreases. An invalid Close is refused; a valid Close
or withdrawing Moot with no entry is late or refused according to its Highest. A restart removes no entry. -/
def Kept (step : StepFn) : Prop :=
  (∀ l t e id x, find? id t.entries = some x →
    ((∃ x', find? id (step l t e).1.entries = some x' ∧ x'.fixed = x.fixed) ∨
      (find? id (step l t e).1.entries = none ∧ PermittedEnd x e)) ∧
    (PermittedEnd x e → find? id (step l t e).1.entries = none)) ∧
  (∀ l t e, HighestKept t (step l t e).1) ∧
  (∀ l t e, e.kind = "moot" → withdrawing e.moot.by_ = false →
    (step l t e).1.entries = t.entries ∧ (step l t e).1.highest = t.highest ∧
    (step l t e).2 = [{ id := t.lastEffect + 1, kind := "refuse_moot", ref := mootID e.moot }]) ∧
  InvalidCloseRefused step ∧
  (∀ l t e id, ((e.kind = "close" ∧ closeID e.close = id ∧ validOutcome id.kind e.close.outcome = true) ∨
      (e.kind = "moot" ∧ mootID e.moot = id ∧ withdrawing e.moot.by_ = true)) →
    find? id t.entries = none →
    (above t.highest id = false → step l t e = (t, [])) ∧
    (above t.highest id = true → (step l t e).1.entries = t.entries ∧
      (step l t e).1.highest = t.highest ∧
      (step l t e).2 = [{ id := t.lastEffect + 1, kind := "refuse_end", ref := id }])) ∧
  (∀ l evs, EpisodesBelow (runOf step l Table.empty evs))

/-- An entry of `id` is made at event `i`: before it the table holds none, after it one. -/
def MadeAt (step : StepFn) (l : Limits) (evs : List TableEvent) (i : Nat) (id : ID) : Prop :=
  find? id (stateAt step l evs i).entries = none ∧ find? id (stateAt step l evs (i + 1)).entries ≠ none

/-- The table's part of `obligation_created`. A valid Open of an episode above its Highest makes one
entry, created at the event's runner time, with R7's work point, deadline, controller point and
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
      x.deadline = x.workPoint + (l.start + 2 * l.turn + 5 * l.runner) ∧
      x.controllerPoint = x.deadline - (l.start / 2 + l.turn + 3 * l.runner) ∧
      x.outagePoint = x.deadline - l.runner ∧
      x.workDue = false ∧ x.ownerTold = false ∧ x.controllerTold = false ∧ x.outage = 0 ∧
      highestOf e.open_.kind e.open_.subject (step l t e).1.highest = some e.open_.episode ∧
      (step l t e).2 =
        [{ id := t.lastEffect + 1, kind := "ask_point", ref := x.id, point := pointWork,
           at_ := x.workPoint },
         { id := t.lastEffect + 1 + 1, kind := "ask_point", ref := x.id, point := pointController,
           at_ := x.controllerPoint },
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

/-- `outage_item_holds`. From the empty table, every entry in an outage item is in the item open now;
an entry at its outage point is then in the open item; and an item ends only when no entry of it is
left. -/
def OutageHolds (step : StepFn) : Prop :=
  (∀ l evs, OutageInv (runOf step l Table.empty evs)) ∧
  (∀ l evs e x, e.kind = "point" → e.point = pointOutage →
    find? e.ref (runOf step l Table.empty evs).entries = some x → x.outagePoint ≤ e.at_ →
    ∃ x', find? e.ref (step l (runOf step l Table.empty evs) e).1.entries = some x' ∧
      x'.outage ≠ 0 ∧ x'.outage = (step l (runOf step l Table.empty evs) e).1.outage) ∧
  (∀ l t e, t.outage ≠ 0 → (step l t e).1.outage ≠ t.outage →
    ∀ y ∈ (step l t e).1.entries, y.outage ≠ t.outage)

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

/-- `owner_told_at_check`: the owner notice of an entry goes only at an owner check of it, while the
entry is in the table, after a point event of its work point at or after that point, and when no
Close of it and no withdrawing Moot of it was applied before: each one that came before the owner
check came before the entry existed. That the opening core's step comes between the work point and
the owner check is the composed step's, which gives the table both. -/
def OwnerToldAtCheck (step : StepFn) : Prop :=
  ∀ l evs k a, a ∈ effectsAt step l evs k → a.kind = "owner_notice" →
    ∃ ev, evs[k]? = some ev ∧ ev.kind = "owner_check" ∧ ev.ref = a.ref ∧
      (∃ x, find? a.ref (stateAt step l evs k).entries = some x ∧
        ∃ i ep, i < k ∧ evs[i]? = some ep ∧ ep.kind = "point" ∧ ep.ref = a.ref ∧
          ep.point = pointWork ∧ x.workPoint ≤ ep.at_) ∧
      ∀ i ei, i < k → evs[i]? = some ei →
        ((ei.kind = "close" ∧ closeID ei.close = a.ref ∧ validOutcome a.ref.kind ei.close.outcome = true) ∨
          (ei.kind = "moot" ∧ mootID ei.moot = a.ref ∧ withdrawing ei.moot.by_ = true)) →
        find? a.ref (stateAt step l evs i).entries = none

/-- `effects_emitted`: the step that acts on an entry emits the effect of its act. At or after its
work point, an entry whose work point had not come answers `work_point`, for the core that opened it;
an owner check of an entry whose work point came and whose owner was not told answers
`owner_notice` to its owner; at or after its controller point, an entry whose controller was not told
answers `controller_notice`; at or after its outage point, an entry in no outage item answers
`outage_join` with the item it joins, which is never 0 and is the item open after the step. An entry
whose notice a turn carried has left the table (`obligation_kept`), so each act is of an open entry.
The requests for the three points, when an entry is made, are `obligation_created`'s. -/
def EffectsEmitted (step : StepFn) : Prop :=
  (∀ l t e x, e.kind = "point" → e.point = pointWork → find? e.ref t.entries = some x →
    x.workDue = false → x.workPoint ≤ e.at_ →
    (step l t e).2 = [{ id := t.lastEffect + 1, kind := "work_point", ref := e.ref }]) ∧
  (∀ l t e x, e.kind = "owner_check" → find? e.ref t.entries = some x →
    x.workDue = true → x.ownerTold = false →
    (step l t e).2 =
      [{ id := t.lastEffect + 1, kind := "owner_notice", ref := e.ref, to := x.owner }]) ∧
  (∀ l t e x, e.kind = "point" → e.point = pointController → find? e.ref t.entries = some x →
    x.controllerTold = false → x.controllerPoint ≤ e.at_ →
    (step l t e).2 = [{ id := t.lastEffect + 1, kind := "controller_notice", ref := e.ref }]) ∧
  (∀ l t e x, e.kind = "point" → e.point = pointOutage → find? e.ref t.entries = some x →
    x.outage = 0 → x.outagePoint ≤ e.at_ →
    ∃ k, k ≠ 0 ∧ (step l t e).1.outage = k ∧
      (step l t e).2 = [{ id := t.lastEffect + 1, kind := "outage_join", ref := e.ref, item := k }])

end Daemon
