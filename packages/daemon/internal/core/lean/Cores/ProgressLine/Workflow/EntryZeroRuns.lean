import Cores.ProgressLine.Workflow.CaseRules

namespace ProgressLine
open _root_.Workflow

/-!
# The loader's entry-0 runs (LEGION 2026-12-17 11:08Z and 12:11Z, R20)

A run whose start raised no entry stores entry 0: a reviewer's step that no start recorded (the migration
`20261210084214_legacy_reviewer_runs`), the owner's acceptance, a promotion's start of a step whose worker it does not
start, a retro after a close. R20: each run keeps its entry, so no migration gives such a run another. LEGION's loader
contract of 2026-12-17 11:08Z instead: the loader reads an entry-0 run as its place's current run where it is the only
run of that task, place and role in the generation, and where a later run of the same task, place and role stands, the
later run is current. LEGION ruled at 12:11Z on how: (1) the loader reads an entry-0 run only at the place its task
stands; (2) of an entry-0 run and a run of a positive entry of one task, place and role, the loader gives the later
alone, by the runs' start, so `State.runs` never holds both. Today's loader keeps no entry-0 run of `EntryRuns`
(`corerun/workflowcore/load.go:489`, and `record.Postgres.EntryRuns` reads `entry > 0`), so a passed task whose only
run in the generation has entry 0 reads as having none, and the settle returns it (`unreadable`, 06:33Z).

The copy reads a place's current run as the run of the highest entry there, the first in `State.runs`' order among runs
of one entry (`entryRun`, `latestRunAt`, `lastRunOfRole`). That names the loader's current run where the contract holds:

- `EntryZeroCurrent s e`: each entry-0 run of `s.runs` is the only run of its task, place and role, and stands at the
  place its task stands, or is the report's own run (the claim's run as the engine's completion reads it,
  `record.Store.RunOfClaim`, which the loader reads for a report of that claim). The report's own run is how rule 9
  reads which phase a report is of: without it, a late report of a run at a place its task left, holding no entry,
  would read as of the phase the task stands at. The order of (2), by start, is the loader's: `State` carries no
  start, and gives the later run alone.
- `entryRun_entry_zero`: under the contract, an entry-0 run is the current run `entryRun` reads at its task, place and
  role, and `entryRun_later`: a run of a positive entry there makes the current run one of a positive entry, whatever
  the contract.
- `latestRunAt_ran` and `unreadable_of_run`: any run at a task's place, of entry 0 or above, is a run the read of its
  head can name (`latestRunAt`), so the task is never `unreadable` and the settle's last pass does not return it for
  want of a run (LEGION's decision of 06:33Z reads "no run in the current generation"). The read names entry 0, which
  the engine's read accepts: `daemon/outbox_task_attestations.go` fences it to the place's latest run
  (`record.PlanTask.ReadsRun`, `run.Entry.Entry == entry`).

Where else the copy reads an entry as above 0, and what an entry-0 current run does there:

- No statement of the copy needs the contract but `entryRun_entry_zero`. The run end withdraws an owed task only for a
  run of a positive entry (`endOverRuns`; `C5.RunEnded`, `C5.RunEndSoFar` and `C5Settle.SettleRunEndOwes` read only
  such runs' `end_step`s; `C5Frames.RunEntryNamesRun` names open runs of a positive entry alone, since entry 0 repeats),
  and no owe has entry 0 (`enter` mints one above the role's highest, `highestEntry` reads no entry-0 run), so an
  entry-0 run's end withdraws nothing and leaves nothing owed for it. `OpenRunsApart` reads open runs, whatever their
  entry, and the store keeps one open run per place.
- The relaunch's rule (`restartsEntry`, `C5.RerunAt`, `SettleRerun.RerunOwed`: an entry above 0) reads a relaunch of an
  entry-0 run as a new start, which withdraws nothing either, so the owe stays as the rule means
  (`settle_start_entry_zero_withdraws_nothing`).
- The report reads the current run's claim as the step's worker (`HANDOFF_NOT_THE_STEPS_WORKER`), and the reviewer's
  claim (`reviewerClaim`), from an entry-0 current run as from any other; `reviewHistory` proves a review only of a run
  given its task (`given`), which a run no start raised is not.
- Rule 9's run of a report (`reportedRun`, doc.go:458-460) is the claim's run at the report's entry where that entry
  is above 0, else the claim's run of the highest entry, the first in `State.runs`' order among runs of one entry. Read
  at every place, a claim's entry-0 runs at two places of a task (its implementing run, ended, and its retro run, open)
  stood together, and a retro report of entry 0 was judged at implementing and refused. (1) reads no entry-0 run at a
  place its task left but the report's own, so they no longer stand together.
- Rule 8 (`EntryDiffers`, `HANDOFF_STALE_ENTRY`) compares the report's entry with the current run's only where both are
  above 0, as Go's `record.EntriesDiffer` does for the completion route's entry fence (`intake.EntryFence`), the owed
  answer and the workflow. So where an entry-0 run is the later, current run, a report of the earlier run's positive
  entry is not fenced, and a report that names no entry (entry 0) is not fenced against a run of a positive entry.
  Rule 8 stands as it is (LEGION 13:10Z): a report naming a positive entry older than an entry-0 current run, reachable
  only after a retro after a close, is taken, a known limit (`Witnesses/EntryZeroRuns.lean`,
  `stale_entry_beside_entry_zero_taken`), which becomes its own change across the shared `EntriesDiffer` only if
  someone sees it happen.
-/

namespace Workflow

namespace EntryZeroRuns

open CaseRules

/-- Two runs of one task, place and role. -/
def SameStep (q r : Run) : Prop := q.task = r.task ∧ q.place = r.place ∧ q.role = r.role

instance (q r : Run) : Decidable (SameStep q r) := by unfold SameStep; infer_instance

/-- LEGION's loader contract on `State.runs` for event `e`, of 2026-12-17 11:08Z as ruled at 12:11Z (R20: each run keeps
its entry, so no migration): an entry-0 run is the only run of its task, place and role (of it and a run of a positive
entry the loader gives the later alone, by their start), and stands at the place its task stands, or is the report's
own run. -/
def EntryZeroCurrent (s : State) (e : Event) : Prop :=
  ∀ r ∈ s.runs, r.entry = 0 →
    (∀ q ∈ s.runs, SameStep q r → q = r) ∧
    ((∃ t ∈ s.tasks, t.id = r.task ∧ t.«at» = r.place) ∨ (e.kind = EventReport ∧ r.claim = e.report.claim))

instance (s : State) (e : Event) : Decidable (EntryZeroCurrent s e) := by unfold EntryZeroCurrent; infer_instance

/-! ## The copy's run readers as the first run no run above -/

/-- The candidate loop of the copy's readers finds a candidate exactly where one was given or some element matches. -/
theorem forIn_some_isSome {α : Type} (q : α → Bool) (gt : α → α → Bool) : ∀ (l : List α) (o : Option α),
    ((forIn (m := Id) l o fun x o =>
        if (q x && o.all (gt x)) = true then pure (ForInStep.yield (some x)) else pure (ForInStep.yield o)) :
        Option α).isSome = (o.isSome || l.any q)
  := by sorry

/-- `topOf` finds an element exactly where one matches. -/
theorem topOf_isSome {α : Type} {q : α → Bool} {gt : α → α → Bool} (w : Weak gt) (l : List α) :
    (topOf q gt l).isSome = l.any q := by sorry

/-- What `topOf` finds is an element that matches, and no matching element is above it. -/
theorem topOf_spec {α : Type} {q : α → Bool} {gt : α → α → Bool} {l : List α} {v : α} (h : topOf q gt l = some v) :
    v ∈ l ∧ q v = true ∧ ∀ u ∈ l, q u = true → gt u v = false := by sorry

/-- The predicate of a run at a task, place and role, as `entryRun` reads it. -/
abbrev atStep (task : String) (place : Int64) (role : String) (v : Run) : Bool :=
  v.task == task && v.place == place && v.role == role

/-- The predicate of a run at a task's place, as `latestRunAt` reads it. -/
abbrev atPlace (task : String) (place : Int64) (v : Run) : Bool :=
  v.task == task && v.place == place

theorem entryRun_top (runs : List Run) (task : String) (place : Int64) (role : String) :
    entryRun runs task place role =
      ((topOf (atStep task place role) (fun a b => decide (a.entry > b.entry)) runs).getD default,
       (topOf (atStep task place role) (fun a b => decide (a.entry > b.entry)) runs).isSome) := by sorry

theorem latestRunAt_top (runs : List Run) (task : String) (place : Int64) :
    latestRunAt runs task place =
      ((topOf (atPlace task place) (fun a b => decide (a.entry > b.entry)) runs).getD default,
       (topOf (atPlace task place) (fun a b => decide (a.entry > b.entry)) runs).isSome) := by sorry

/-! ## The statements -/

/-- `latestRunAt` finds a run at a task's place exactly where `runs` holds one, whatever its entry. -/
theorem latestRunAt_ran (runs : List Run) (task : String) (place : Int64) :
    (latestRunAt runs task place).2 = runs.any (atPlace task place) := by sorry

/-- A task whose place holds a run of the generation, of entry 0 or above, is not `unreadable`: the read of its head
names that run (`queueAttestationRead`), and the settle's last pass does not return the task for want of a run. -/
theorem unreadable_of_run {s : State} {t : Task} {r : Run} (hr : r ∈ s.runs) (ht : r.task = t.id)
    (hp : r.place = t.«at») : unreadable s t = false := by sorry

/-- Under the loader's contract, an entry-0 run is the current run the copy reads at its task, place and role
(`entryRun`): LEGION's 11:08Z and 12:11Z, the only run there. -/
theorem entryRun_entry_zero {s : State} {e : Event} (hc : EntryZeroCurrent s e) {r : Run} (hr : r ∈ s.runs)
    (h0 : r.entry = 0) : entryRun s.runs r.task r.place r.role = (r, true) := by sorry

/-- A run of a positive entry at a task, place and role makes the current run the copy reads there (`entryRun`) one
of a positive entry: an entry-0 run beside it is never current (LEGION's 11:08Z, the later run). -/
theorem entryRun_later {runs : List Run} {task : String} {place : Int64} {role : String} {q : Run} (hq : q ∈ runs)
    (ht : q.task = task) (hp : q.place = place) (hr : q.role = role) (hpos : 0 < q.entry) :
    (entryRun runs task place role).2 = true ∧ 0 < (entryRun runs task place role).1.entry := by sorry

end EntryZeroRuns

end Workflow

end ProgressLine
