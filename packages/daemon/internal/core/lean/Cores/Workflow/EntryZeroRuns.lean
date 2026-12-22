import Cores.Workflow.CaseRules

/-!
# The loader's entry-0 runs (LEGION 2026-12-17 11:08Z and 12:11Z, R20)

A run whose start raised no entry stores entry 0: a reviewer's step that no start recorded (the migration
`20261210084214_legacy_reviewer_runs`), the owner's acceptance, a promotion's start of a step whose worker it does not
start, a retro after a close. R20: each run keeps its entry, so no migration gives such a run another. LEGION's loader
contract of 2026-12-17 11:08Z instead: the loader reads an entry-0 run as its place's current run where it is the only
run of that task, place and role in the generation, and where a later run of the same task, place and role stands, the
later run is current. LEGION ruled at 12:11Z on how: (1) the loader reads an entry-0 run only at the place its task
stands; (2) of an entry-0 run and a run of a positive entry of one task, place and role, the loader gives the later
alone, by the runs' start, so `State.runs` never holds both. The loader keeps the contract
(`corerun/workflowcore/load.go`, `Core.runs`): beside the runs of `record.Postgres.EntryRuns`, which reads `entry > 0`,
it reads each entry-0 run that is the latest run of the place its task stands at, in place of an earlier run of the
same task, place and role. A loader that dropped such a run would read a passed task whose only run in the generation
has entry 0 as having none, and the settle would return it (`unreadable`, 06:33Z).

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
  above 0, as the Go core's rule 8 does, and as Go's `record.EntriesDiffer` does for the owed answer
  (`record.PhaseOwed`), the daemon's wakes and the completion route's merger exception. So where an entry-0 run is the
  later, current run, a report of the earlier run's positive entry is not fenced, and a report that names no entry
  (entry 0) is not fenced against a run of a positive entry.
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
  | [], o => by simp only [List.any_nil, Bool.or_false]; rfl
  | x :: l, o => by
    rw [List.forIn_cons]
    by_cases h : (q x && o.all (gt x)) = true
    · simp only [h, ↓reduceIte, pure_bind]
      rw [forIn_some_isSome q gt l (some x)]
      simp only [Bool.and_eq_true] at h
      simp [h.1]
    · simp only [h, Bool.false_eq_true, ↓reduceIte, pure_bind]
      rw [forIn_some_isSome q gt l o]
      cases o with
      | none => simp only [Option.all_none, Bool.and_true, Bool.not_eq_true] at h; simp [h]
      | some f => simp

/-- `topOf` finds an element exactly where one matches. -/
theorem topOf_isSome {α : Type} {q : α → Bool} {gt : α → α → Bool} (w : Weak gt) (l : List α) :
    (topOf q gt l).isSome = l.any q := by
  have ht := forIn_top (q := q) w l none rfl
  simp only [Option.toList_none, List.nil_append] at ht
  rw [← ht, forIn_some_isSome]
  simp

/-- What `topOf` finds is an element that matches, and no matching element is above it. -/
theorem topOf_spec {α : Type} {q : α → Bool} {gt : α → α → Bool} {l : List α} {v : α} (h : topOf q gt l = some v) :
    v ∈ l ∧ q v = true ∧ ∀ u ∈ l, q u = true → gt u v = false := by
  unfold topOf at h
  have hp := List.find?_some h
  simp only [Bool.and_eq_true, List.all_eq_true, Bool.not_eq_true'] at hp
  refine ⟨List.mem_of_find?_eq_some h, hp.1, fun u hu hq => ?_⟩
  have := hp.2 u hu
  simp only [hq, Bool.true_and] at this
  exact this

/-- The predicate of a run at a task, place and role, as `entryRun` reads it. -/
abbrev atStep (task : String) (place : Int64) (role : String) (v : Run) : Bool :=
  v.auxiliaryRead.isNone && v.task == task && v.place == place && v.role == role

/-- The predicate of a run at a task's place, as `latestRunAt` reads it. -/
abbrev atPlace (task : String) (place : Int64) (v : Run) : Bool :=
  v.auxiliaryRead.isNone && v.task == task && v.place == place

theorem entryRun_top (runs : List Run) (task : String) (place : Int64) (role : String) :
    entryRun runs task place role =
      ((topOf (atStep task place role) (fun a b => decide (a.entry > b.entry)) runs).getD default,
       (topOf (atStep task place role) (fun a b => decide (a.entry > b.entry)) runs).isSome) := by
  have ht := forIn_top (q := atStep task place role) weak_entry runs none rfl
  simp only [Option.toList_none, List.nil_append] at ht
  rw [← ht]
  unfold entryRun
  exact forIn_pair (q := atStep task place role) (gt := fun a b : Run => decide (a.entry > b.entry)) runs none

theorem latestRunAt_top (runs : List Run) (task : String) (place : Int64) :
    latestRunAt runs task place =
      ((topOf (atPlace task place) (fun a b => decide (a.entry > b.entry)) runs).getD default,
       (topOf (atPlace task place) (fun a b => decide (a.entry > b.entry)) runs).isSome) := by
  have ht := forIn_top (q := atPlace task place) weak_entry runs none rfl
  simp only [Option.toList_none, List.nil_append] at ht
  rw [← ht]
  unfold latestRunAt
  exact forIn_pair (q := atPlace task place) (gt := fun a b : Run => decide (a.entry > b.entry)) runs none

/-! ## The statements -/

/-- `latestRunAt` finds a run at a task's place exactly where `runs` holds an ordinary run there. -/
theorem latestRunAt_ran (runs : List Run) (task : String) (place : Int64) :
    (latestRunAt runs task place).2 = runs.any (atPlace task place) := by
  rw [latestRunAt_top]
  exact topOf_isSome weak_entry runs

/-- An ordinary run of the current generation at the task's place can carry its head read. -/
theorem unreadable_of_run {s : State} {t : Task} {r : Run} (hr : r ∈ s.runs) (ht : r.task = t.id)
    (hp : r.place = t.«at») (ha : r.auxiliaryRead.isNone = true) : unreadable s t = false := by
  have hran : (latestRunAt s.runs t.id t.«at»).2 = true := by
    rw [latestRunAt_ran, List.any_eq_true]
    exact ⟨r, hr, by simp [ht, hp, ha]⟩
  unfold unreadable
  simp [hran]

/-- Under the loader's contract, an entry-0 run is the current run the copy reads at its task, place and role
(`entryRun`): LEGION's 11:08Z and 12:11Z, the only run there. -/
theorem entryRun_entry_zero {s : State} {e : Event} (hc : EntryZeroCurrent s e) {r : Run} (hr : r ∈ s.runs)
    (h0 : r.entry = 0) (ha : r.auxiliaryRead.isNone = true) : entryRun s.runs r.task r.place r.role = (r, true) := by
  rw [entryRun_top]
  have hq : atStep r.task r.place r.role r = true := by simp [ha]
  have hsome := topOf_isSome (q := atStep r.task r.place r.role) weak_entry s.runs
  have hany : s.runs.any (atStep r.task r.place r.role) = true := List.any_eq_true.2 ⟨r, hr, hq⟩
  rw [hany] at hsome
  obtain ⟨v, hv⟩ := Option.isSome_iff_exists.1 hsome
  obtain ⟨hvm, hvq, -⟩ := topOf_spec hv
  have hvs : SameStep v r := by
    simp only [atStep, Bool.and_eq_true, beq_iff_eq] at hvq
    exact ⟨hvq.1.1.2, hvq.1.2, hvq.2⟩
  have hvr := (hc r hr h0).1 v hvm hvs
  rw [hv, hvr]
  rfl

/-- A run of a positive entry at a task, place and role makes the current run the copy reads there (`entryRun`) one
of a positive entry: an entry-0 run beside it is never current (LEGION's 11:08Z, the later run). -/
theorem entryRun_later {runs : List Run} {task : String} {place : Int64} {role : String} {q : Run} (hq : q ∈ runs)
    (ht : q.task = task) (hp : q.place = place) (hr : q.role = role) (hpos : 0 < q.entry)
    (ha : q.auxiliaryRead.isNone = true) :
    (entryRun runs task place role).2 = true ∧ 0 < (entryRun runs task place role).1.entry := by
  rw [entryRun_top]
  have hqa : atStep task place role q = true := by simp [ht, hp, hr, ha]
  have hsome := topOf_isSome (q := atStep task place role) weak_entry runs
  rw [List.any_eq_true.2 ⟨q, hq, hqa⟩] at hsome
  obtain ⟨v, hv⟩ := Option.isSome_iff_exists.1 hsome
  obtain ⟨-, -, hvtop⟩ := topOf_spec hv
  have hle : ¬ q.entry > v.entry := by
    have := hvtop q hq hqa
    simpa using this
  rw [hv]
  refine ⟨rfl, ?_⟩
  show 0 < v.entry
  rw [Int64.not_lt] at hle
  exact Int64.lt_of_lt_of_le hpos hle

/-- info: 'Workflow.EntryZeroRuns.latestRunAt_ran' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms latestRunAt_ran
/-- info: 'Workflow.EntryZeroRuns.unreadable_of_run' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unreadable_of_run
/-- info: 'Workflow.EntryZeroRuns.entryRun_entry_zero' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms entryRun_entry_zero
/-- info: 'Workflow.EntryZeroRuns.entryRun_later' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms entryRun_later

end EntryZeroRuns

end Workflow
