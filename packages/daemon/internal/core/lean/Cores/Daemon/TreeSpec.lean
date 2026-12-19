import Cores.Daemon.TreeTable
import Cores.Daemon.TableSpec

/-!
# The table's statements, per tree and for the project's outage row (p-tree-core, Phase A)

The statements of R9 and R7 over the table split per issue tree (`TreeTable.lean`), each beside
the statement it replaces, with how the two compare. No proof is written yet: each is a `Prop` over
a step function of the tree's shape (`TreeStepFn`), so Phase B's proof of `stepTree` and a planted
fault's refutation state the same thing, as `TableSpec.lean` does for the per-project table.

Two kinds of run:

- A tree's run (`treeRunOf`): the events of one tree, each applied to the tree's table beside an
  outage row that the run is given (`OutageRow × TableEvent`), any row. The project's other trees
  write the outage row between this tree's events, so a statement over a tree's run holds however
  the trees interleave. The old run (`runOf`) is the case where each event's row is the one the step
  before it wrote.
- A project's run (`projectRunOf`): every event of the project, each routed by `route` to the tree
  of its obligation (`TableEvent.obligation`), beside the one outage row. `route` is fixed over the
  run, as the tree of an issue is between moves; a move is `MoveKept`'s.

A statement is **equal** to the old one where it says the same of every state the old one speaks
of; **stronger** where it says more, or of more states; **weaker** where it says less, or of fewer.
-/

namespace Daemon

open Core

/-! ## Runs -/

/-- One tree's table after each event of `evs` in turn, each applied beside its outage row. -/
def treeRunOf (step : TreeStepFn) (l : Limits) : TreeTable → List (OutageRow × TableEvent) → TreeTable
  | t, [] => t
  | t, (o, e) :: es => treeRunOf step l (step l { tree := t, outage := o } e).1.tree es

/-- The tree's table before event `k` of `evs`, from the empty table. Old: `stateAt`. -/
def treeStateAt (step : TreeStepFn) (l : Limits) (evs : List (OutageRow × TableEvent)) (k : Nat) :
    TreeTable :=
  treeRunOf step l TreeTable.empty (evs.take k)

/-- The effects of event `i` of the tree's run. Old: `effectsAt`. -/
def treeEffectsAt (step : TreeStepFn) (l : Limits) (evs : List (OutageRow × TableEvent)) (i : Nat) :
    List TableEffect :=
  match evs[i]? with
  | some (o, e) => (step l { tree := treeStateAt step l evs i, outage := o } e).2
  | none => []

/-- The project's tables after each event of `evs` in turn. -/
def projectRunOf (step : TreeStepFn) (l : Limits) (route : ID → TreeKey) :
    ProjectTables → List TableEvent → ProjectTables
  | p, [] => p
  | p, e :: es => projectRunOf step l route (projectStepOf step l route p e).1 es

/-- The project's tables before event `k` of `evs`, from the empty project. -/
def projectStateAt (step : TreeStepFn) (l : Limits) (route : ID → TreeKey) (evs : List TableEvent)
    (k : Nat) : ProjectTables :=
  projectRunOf step l route ProjectTables.empty (evs.take k)

/-- The effects of event `i` of the project's run. -/
def projectEffectsAt (step : TreeStepFn) (l : Limits) (route : ID → TreeKey) (evs : List TableEvent)
    (i : Nat) : List TableEffect :=
  match evs[i]? with
  | some e => (projectStepOf step l route (projectStateAt step l route evs i) e).2
  | none => []

/-! ## `obligation_kept` -/

/-- No Highest of `t` is lowered or dropped in `t'`. Old: `HighestKept`. -/
def TreeHighestKept (t t' : TreeTable) : Prop :=
  ∀ k s h, highestOf k s t.highest = some h → ∃ h', highestOf k s t'.highest = some h' ∧ h ≤ h'

/-- Each entry's episode is at or below the Highest of its kind and subject. Old: `EpisodesBelow`. -/
def TreeEpisodesBelow (t : TreeTable) : Prop :=
  ∀ x ∈ t.entries, ∃ h, highestOf x.id.kind x.id.subject t.highest = some h ∧ x.id.episode ≤ h

/-- `obligation_kept` of one tree's table. Old: `Kept` (`TableSpec.lean:132-152`).

Clauses 1-5 and 7 are `Kept`'s, word for word, over the tree's table, beside any outage row: an
entry keeps its fixed fields or leaves at a `RuleEnd` of it; no Highest is lowered; a Moot by no
withdrawal and a Close by no work outcome change no entry and no Highest and are refused; a Close or
Moot of an identity with no entry is late at or below its Highest and refused above it; an event the
table does not take changes no entry. Each refusal takes the tree's next id. Clause 6 holds over a
tree's run, beside any outage rows.

Strength: equal for clauses 1-5 and 7, each per step, of every tree's table and every outage row.
Stronger for clause 6, which holds over every interleaving of the project's trees. Across trees,
`TreeProjectFrame` keeps each other tree's table and `MoveKept` keeps an obligation across a move:
the old table had neither, since it had one table and no move. -/
def TreeKept (step : TreeStepFn) : Prop :=
  (∀ l v e id x, find? id v.tree.entries = some x →
    ((∃ x', find? id (step l v e).1.tree.entries = some x' ∧ x'.fixed = x.fixed) ∨
      (find? id (step l v e).1.tree.entries = none ∧ RuleEnd x e)) ∧
    (RuleEnd x e → find? id (step l v e).1.tree.entries = none)) ∧
  (∀ l v e, TreeHighestKept v.tree (step l v e).1.tree) ∧
  (∀ l v e, e.kind = "moot" → ¬ LeafWithdrawal e.moot.by_ →
    (step l v e).1.tree.entries = v.tree.entries ∧ (step l v e).1.tree.highest = v.tree.highest ∧
    (step l v e).2 = [{ id := v.tree.lastEffect + 1, kind := "refuse_moot", ref := mootID e.moot }]) ∧
  (∀ l v e, e.kind = "close" → ¬ R7Outcome e.close.kind e.close.outcome →
    (step l v e).1.tree.entries = v.tree.entries ∧ (step l v e).1.tree.highest = v.tree.highest ∧
    (step l v e).2 = [{ id := v.tree.lastEffect + 1, kind := "refuse_close", ref := closeID e.close }]) ∧
  (∀ l v e id, ((e.kind = "close" ∧ closeID e.close = id ∧ R7Outcome id.kind e.close.outcome) ∨
      (e.kind = "moot" ∧ mootID e.moot = id ∧ LeafWithdrawal e.moot.by_)) →
    find? id v.tree.entries = none →
    (above v.tree.highest id = false → step l v e = (v, [])) ∧
    (above v.tree.highest id = true → (step l v e).1.tree.entries = v.tree.entries ∧
      (step l v e).1.tree.highest = v.tree.highest ∧
      (step l v e).2 = [{ id := v.tree.lastEffect + 1, kind := "refuse_end", ref := id }])) ∧
  (∀ l evs, TreeEpisodesBelow (treeRunOf step l TreeTable.empty evs)) ∧
  (∀ l v e, ¬ TableTakes e.kind → (step l v e).1.tree.entries = v.tree.entries)

/-- A project step writes the table of the tree its event's obligation routes to, and no other
tree's (Go: the apply under one tree's key writes that tree's row alone). New: the old table was
one. -/
def TreeProjectFrame (step : TreeStepFn) : Prop :=
  ∀ l route p e k, k ≠ route e.obligation →
    (projectStepOf step l route p e).1.get k = p.get k

/-- A move between trees keeps every obligation (needed only while the table splits per tree; a
split per issue would have no move, since an obligation's issue never changes). Of
`mv moves src dst p`, with `src ≠ dst`:

1. An entry of `src` whose subject `moves` names, where `dst` holds no entry of its identity, is in
   `dst` after the move with every field, and `src` holds none of its identity.
2. An entry whose subject `moves` does not name stays where it was, in every tree; every tree but
   `src` and `dst` is unchanged.
3. The Highest of a kind and a subject `moves` names, held by `src` and by no row of `dst`, is
   `dst`'s after the move.
4. No counter and no outage row changes.

New: the old table had no move. -/
def MoveKept (mv : (String → Bool) → TreeKey → TreeKey → ProjectTables → ProjectTables) : Prop :=
  ∀ moves src dst p, src ≠ dst →
    (∀ id x, find? id (p.get src).entries = some x → moves id.subject = true →
      find? id (p.get dst).entries = none →
      find? id ((mv moves src dst p).get dst).entries = some x ∧
        find? id ((mv moves src dst p).get src).entries = none) ∧
    (∀ k id, moves id.subject = false →
      find? id ((mv moves src dst p).get k).entries = find? id (p.get k).entries) ∧
    (∀ k, k ≠ src → k ≠ dst → (mv moves src dst p).get k = p.get k) ∧
    (∀ kind s h, moves s = true → highestOf kind s (p.get src).highest = some h →
      highestOf kind s (p.get dst).highest = none →
      highestOf kind s ((mv moves src dst p).get dst).highest = some h) ∧
    (∀ k, ((mv moves src dst p).get k).lastEffect = (p.get k).lastEffect) ∧
    (mv moves src dst p).outage = p.outage

/-! ## `deadline_met` -/

/-- `deadline_met` over one tree's run, under the runner allowance. Old: `DeadlineMet`
(`TableSpec.lean:255-262`). Event `i` made an entry and asked for its outage point at `a.at_`, and
event `j`, after `i`, is that point's event within the allowance r. Then that time is by the
deadline the entry was made with, and from event `j` on the entry has left the tree's table (a
permitted end) or is in an outage item, with its fixed fields.

Strength: stronger. The conclusion is the old one, of the tree's table. The run gives each event any
outage row, so it holds however the project's other trees write the row between this tree's events;
the old run is the case where each row is the one the step before wrote. An entry's own item
(`Entry.outage`) is in its tree's table, which no other tree writes (`TreeProjectFrame`). -/
def TreeDeadlineMet (step : TreeStepFn) : Prop :=
  ∀ l evs i j a o ev, a ∈ treeEffectsAt step l evs i → a.kind = "ask_point" → a.point = pointOutage →
    i < j → evs[j]? = some (o, ev) → ev.kind = "point" → ev.ref = a.ref → ev.point = pointOutage →
    a.at_ ≤ ev.at_ → ev.at_ ≤ a.at_ + l.runner →
    ∃ x, find? a.ref (treeStateAt step l evs (i + 1)).entries = some x ∧ ev.at_ ≤ x.deadline ∧
      ∀ k, j < k → find? a.ref (treeStateAt step l evs k).entries = none ∨
        ∃ x', find? a.ref (treeStateAt step l evs k).entries = some x' ∧ x'.fixed = x.fixed ∧
          x'.outage ≠ 0

/-- `deadline_met`'s cover over one tree's run: `TreeDeadlineMet` with the allowance read over the
integers for every ask whose outage point plus r does not pass the largest `Int64`. Old:
`DeadlineMetInt64` (`TableSpec.lean:275-283`). Strength: stronger, as `TreeDeadlineMet`. -/
def TreeDeadlineMetInt64 (step : TreeStepFn) : Prop :=
  ∀ l evs i j a o ev, a ∈ treeEffectsAt step l evs i → a.kind = "ask_point" → a.point = pointOutage →
    i < j → evs[j]? = some (o, ev) → ev.kind = "point" → ev.ref = a.ref → ev.point = pointOutage →
    a.at_.toInt + l.runner.toInt ≤ Int64.maxValue.toInt →
    a.at_.toInt ≤ ev.at_.toInt → ev.at_.toInt ≤ a.at_.toInt + l.runner.toInt →
    ∃ x, find? a.ref (treeStateAt step l evs (i + 1)).entries = some x ∧ ev.at_ ≤ x.deadline ∧
      ∀ k, j < k → find? a.ref (treeStateAt step l evs k).entries = none ∨
        ∃ x', find? a.ref (treeStateAt step l evs k).entries = some x' ∧ x'.fixed = x.fixed ∧
          x'.outage ≠ 0

/-! ## `outage_item_holds` -/

/-- The outage row agrees with every tree's entries: each entry in an item, of any tree, is in the
open item; the members are exactly the identities of those entries, each once; and an item is open
exactly while it has a member. Old: `OutageInv` (`TableSpec.lean:193-194`), its first clause. -/
def ProjectOutageInv (p : ProjectTables) : Prop :=
  (∀ x ∈ p.allEntries, x.outage ≠ 0 → x.outage = p.outage.item) ∧
  p.outage.members.Nodup ∧
  (∀ id, id ∈ p.outage.members ↔ ∃ x ∈ p.allEntries, x.id = id ∧ x.outage ≠ 0) ∧
  (p.outage.item = 0 ↔ p.outage.members = [])

/-- `outage_item_holds`, the part one tree's step keeps. Old: `OutageHolds` (`TableSpec.lean:225-248`),
clauses (b), (c), (d) and (g); its clauses (a), (e) and (f) are `ProjectOutageHolds`', and so is the
second half of (c).

- (b) At its outage point event, at or after the point, an entry in no item joins the open item, or
  opens one, and its identity is then one of the item's members. Equal to the old (b), and stronger:
  the old table had no members to add it to.
- (c) Over a tree's run, once an entry's outage point event was applied at or after its point, at
  every later state where the entry is still open it is in an item. Weaker than the old (c), which
  says the item is the one open then: that half needs the other trees' entries and is
  `ProjectOutageHolds` (c).
- (d) At every event, an entry in an item that stays keeps that item. Equal.
- (g) An entry that joins an item when none is open opens an item that is not 0 and not the last
  item opened, and that item is then the last opened. Equal, of the outage row's `lastItem`.
- (m) A step adds no member and removes none whose identity is no entry of its tree's table: it
  leaves the members of the project's other trees as they were. New: with `TreeProjectFrame`, it
  is what carries `ProjectOutageInv` from one tree's step to the whole project. -/
def TreeOutageHolds (step : TreeStepFn) : Prop :=
  (∀ l v e x, e.kind = "point" → e.point = pointOutage → find? e.ref v.tree.entries = some x →
    x.outagePoint ≤ e.at_ → x.outage = 0 →
    ∃ x', find? e.ref (step l v e).1.tree.entries = some x' ∧ x'.outage ≠ 0 ∧
      x'.outage = (step l v e).1.outage.item ∧ (v.outage.item ≠ 0 → x'.outage = v.outage.item) ∧
      e.ref ∈ (step l v e).1.outage.members) ∧
  (∀ l evs i o ev x, evs[i]? = some (o, ev) → ev.kind = "point" → ev.point = pointOutage →
    find? ev.ref (treeStateAt step l evs i).entries = some x → x.outagePoint ≤ ev.at_ →
    ∀ k y, i < k → find? ev.ref (treeStateAt step l evs k).entries = some y → y.outage ≠ 0) ∧
  (∀ l v e id x x', find? id v.tree.entries = some x → x.outage ≠ 0 →
    find? id (step l v e).1.tree.entries = some x' → x'.outage = x.outage) ∧
  (∀ l v e id x x', v.outage.item = 0 → find? id v.tree.entries = some x → x.outage = 0 →
    find? id (step l v e).1.tree.entries = some x' → x'.outage ≠ 0 →
    x'.outage ≠ v.outage.lastItem ∧ (step l v e).1.outage.lastItem = x'.outage) ∧
  (∀ l v e id, (∀ x ∈ v.tree.entries, x.id ≠ id) →
    (id ∈ (step l v e).1.outage.members ↔ id ∈ v.outage.members))

/-- `outage_item_holds`, the part over all the project's trees. Old: `OutageHolds`, clauses (a),
(c), (e) and (f), and its seventh clause, here (f').

- (a) From the empty project, `ProjectOutageInv`: every entry of every tree in an item is in the
  open item, the members are exactly those entries, and an item is open exactly while it has a
  member. Stronger than the old (a): it holds over every route and interleaving of trees, and it
  adds the members.
- (c) Once an entry's outage point event was applied at or after its point, at every later state
  where its tree holds it, it is in the item open then. Equal to the old (c), over the project.
- (e) A step answers `outage_end` of item k only when k was the open item before it, k is not 0,
  k is no longer open after it, and no entry of any tree is in k after it.
- (f) The open item stops being open only when no entry of any tree is in it after the step, which
  then answers `outage_end` of it.
- (f') A step after which no entry of any tree is in the open item k, where one was before, answers
  `outage_end` of k and leaves no item open.

Strength of (e), (f) and (f'): equal on every state a project reaches, and weaker than the old
clauses, which hold of every table: they are stated over the project's runs from the empty project,
because one tree's step reads the other trees' entries only through the members, which agree with
those entries on the states a run reaches (`ProjectOutageInv`). -/
def ProjectOutageHolds (step : TreeStepFn) : Prop :=
  (∀ l route evs, ProjectOutageInv (projectRunOf step l route ProjectTables.empty evs)) ∧
  (∀ l route evs i ev x, evs[i]? = some ev → ev.kind = "point" → ev.point = pointOutage →
    find? ev.ref ((projectStateAt step l route evs i).get (route ev.ref)).entries = some x →
    x.outagePoint ≤ ev.at_ →
    ∀ k y, i < k → find? ev.ref ((projectStateAt step l route evs k).get (route ev.ref)).entries = some y →
      y.outage ≠ 0 ∧ y.outage = (projectStateAt step l route evs k).outage.item) ∧
  (∀ l route evs i a, a ∈ projectEffectsAt step l route evs i → a.kind = "outage_end" →
    a.item = (projectStateAt step l route evs i).outage.item ∧ a.item ≠ 0 ∧
    (projectStateAt step l route evs (i + 1)).outage.item ≠ a.item ∧
    ∀ y ∈ (projectStateAt step l route evs (i + 1)).allEntries, y.outage ≠ a.item) ∧
  (∀ l route evs i, i < evs.length → (projectStateAt step l route evs i).outage.item ≠ 0 →
    (projectStateAt step l route evs (i + 1)).outage.item ≠
      (projectStateAt step l route evs i).outage.item →
    (∀ y ∈ (projectStateAt step l route evs (i + 1)).allEntries,
      y.outage ≠ (projectStateAt step l route evs i).outage.item) ∧
    ∃ a ∈ projectEffectsAt step l route evs i, a.kind = "outage_end" ∧
      a.item = (projectStateAt step l route evs i).outage.item) ∧
  (∀ l route evs i, i < evs.length → (projectStateAt step l route evs i).outage.item ≠ 0 →
    (∃ y ∈ (projectStateAt step l route evs i).allEntries,
      y.outage = (projectStateAt step l route evs i).outage.item) →
    (∀ y ∈ (projectStateAt step l route evs (i + 1)).allEntries,
      y.outage ≠ (projectStateAt step l route evs i).outage.item) →
    (projectStateAt step l route evs (i + 1)).outage.item = 0 ∧
    ∃ a ∈ projectEffectsAt step l route evs i, a.kind = "outage_end" ∧
      a.item = (projectStateAt step l route evs i).outage.item)

/-- Whether a step of `e` on the tree table `t` may read or write the outage row: `e` is the point
event of an outage point, or `t` holds an entry in an item, whose end leaves the item's members.
Go reads this of the tree's row it loaded, before the step, and locks the outage row only where it
holds. -/
def NeedsOutage (t : TreeTable) (e : TableEvent) : Prop :=
  (e.kind = "point" ∧ e.point = pointOutage) ∨ ∃ x ∈ t.entries, x.outage ≠ 0

instance (t : TreeTable) (e : TableEvent) : Decidable (NeedsOutage t e) := by
  unfold NeedsOutage; infer_instance

/-- The outage row's frame (LEGION, 2026-12-19 02:20:38Z: one project row, "written only when an
obligation reaches its outage point"). New: the old table was one row.

1. A step where `NeedsOutage` does not hold neither reads nor writes the outage row: from any row
   it writes the same tree table and answers the same effects, and leaves the row as it was. So
   the apply of such a step takes no lock on the row, and applies of different trees run at once.
2. A step changes the outage row only where it answers `outage_join` (an obligation reached its
   outage point), or where an entry of its tree that had joined an item ends. -/
def OutageFrame (step : TreeStepFn) : Prop :=
  (∀ l v o e, ¬ NeedsOutage v.tree e →
    (step l { v with outage := o } e).1 = { (step l v e).1 with outage := o } ∧
    (step l { v with outage := o } e).2 = (step l v e).2) ∧
  (∀ l v e, (step l v e).1.outage ≠ v.outage →
    (∃ a ∈ (step l v e).2, a.kind = "outage_join") ∨
      ∃ x ∈ v.tree.entries, x.outage ≠ 0 ∧ find? x.id (step l v e).1.tree.entries = none)

/-! ## `alert_once` -/

/-- `alert_once` of one tree. Old: `AlertOnce` (`TableSpec.lean:438-446`).

1. No step answers `controller_notice`, and every effect is one of the table's words. Equal.
2. Every `issue_alert` names no recipient and answers the runner's point event of its entry's
   alert point, at or after that point, of an entry open in the tree and not yet alerted. Equal.
3. Over a tree's run, an entry open at its alert point event, at or after that point, gets exactly
   one alert. Stronger: it holds beside any outage rows, over every interleaving of trees.
4. Over a project's run, the same of every obligation of every tree: exactly one step of the whole
   project's run answers an alert of it. Equal to the old 3, over the project. -/
def TreeAlertOnce (step : TreeStepFn) : Prop :=
  (∀ l v e a, a ∈ (step l v e).2 → a.kind ≠ "controller_notice" ∧ TableWord a.kind) ∧
  (∀ l v e a, a ∈ (step l v e).2 → a.kind = "issue_alert" →
    a.to = "" ∧ e.kind = "point" ∧ e.point = pointAlert ∧ a.ref = e.ref ∧
    ∃ x, find? e.ref v.tree.entries = some x ∧ x.alertPoint ≤ e.at_ ∧ x.alerted = false) ∧
  (∀ l evs i o ev x, evs[i]? = some (o, ev) → ev.kind = "point" → ev.point = pointAlert →
    find? ev.ref (treeStateAt step l evs i).entries = some x → x.alertPoint ≤ ev.at_ →
    ∃ k, k ≤ i ∧ alertsOf ev.ref (treeEffectsAt step l evs k) = 1 ∧
      ∀ k', k' ≠ k → alertsOf ev.ref (treeEffectsAt step l evs k') = 0) ∧
  (∀ l route evs i ev x, evs[i]? = some ev → ev.kind = "point" → ev.point = pointAlert →
    find? ev.ref ((projectStateAt step l route evs i).get (route ev.ref)).entries = some x →
    x.alertPoint ≤ ev.at_ →
    ∃ k, k ≤ i ∧ alertsOf ev.ref (projectEffectsAt step l route evs k) = 1 ∧
      ∀ k', k' ≠ k → alertsOf ev.ref (projectEffectsAt step l route evs k') = 0)

/-! ## Point keys -/

/-- How many `ask_point` effects of `effs` ask point `p` of `id`. -/
def asksOf (id : ID) (p : String) (effs : List TableEffect) : Nat :=
  effs.countP (fun a => a.kind == "ask_point" && a.ref == id && a.point == p)

/-- Over a project's run, no two `ask_point` effects ask the same point of the same obligation: so
the point key `point:<project>:<kind>:<episode>:<point>:<subject>` (`TreeTable.lean`, "Point keys")
is spent by one point. New. Old: `WorkflowEffectIds` clause 2 made ids distinct over the one
table, which kept the key `point:<project>:<id>` to one point; per-tree counters do not make ids
distinct across trees, and this statement takes that role. -/
def ProjectPointKeys (step : TreeStepFn) : Prop :=
  ∀ l route evs i j id p, 0 < asksOf id p (projectEffectsAt step l route evs i) →
    0 < asksOf id p (projectEffectsAt step l route evs j) →
    i = j ∧ asksOf id p (projectEffectsAt step l route evs i) = 1

end Daemon
