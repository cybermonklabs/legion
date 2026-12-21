import Cores.ProgressLine.Workflow.C5Reach

namespace ProgressLine
open _root_.Workflow

/-!
# The run a report reads

`report` reads the run of the reporting role at its task's place (`entryRun`), or, where the role has no place in the
task's line, the role's run of the highest entry on the issue (`roleEntryRun`): `Case.entry`. Where it found one, that
run is a run of the record, of the reporting role, and its entry is at most the role's highest (`highestEntry`); where
it found none, it is the zero run, of entry 0. A report behind its role's entry owes that run's entry again
(`Step.lean:613-620`), so these are what the owe keeps of `Contract` (`OwesApart`, `EntriesBelow`, `RunsApart`).
-/

namespace Workflow.ProgressReport

open Workflow

theorem entryRun_spec (runs : List Run) (task : String) (place : Int64) (role : String) :
    ((entryRun runs task place role).2 = false → (entryRun runs task place role).1 = default) ∧
    ((entryRun runs task place role).2 = true → (entryRun runs task place role).1 ∈ runs ∧
      (entryRun runs task place role).1.task = task ∧ (entryRun runs task place role).1.place = place ∧
      (entryRun runs task place role).1.role = role) := by sorry

theorem roleEntryRun_spec (runs : List Run) (role : String) :
    ((roleEntryRun runs role).2 = false → (roleEntryRun runs role).1 = default) ∧
    ((roleEntryRun runs role).2 = true → (roleEntryRun runs role).1 ∈ runs ∧
      (roleEntryRun runs role).1.role = role) := by sorry

/-- The role's highest entry is at least the entry of each of its runs. -/
theorem le_highestEntry {runs : List Run} {u : Run} (hu : u ∈ runs) (role : String) (hr : u.role = role) :
    u.entry ≤ highestEntry runs role := by sorry

/-- The run a report reads, where it has an entry, is a run of the record of the reporting role. -/
theorem entry_spec (s : State) (r : Report) (h : (Case.entry s r).entry ≠ 0) :
    Case.entry s r ∈ s.runs ∧ (Case.entry s r).role = r.role := by sorry

/-! ## The return a report names -/

private theorem returnTo_is_ne : toString "returnTo is " ≠ "" := by sorry

theorem returnNoPlanWords_ne (n : Int64) (issue : String) : returnNoPlanWords n issue ≠ "" := by sorry

theorem returnNoStepWords_ne (n : Int64) (task issue : String) (reported : Phase) (roles : String) :
    returnNoStepWords n task issue reported roles ≠ "" := by sorry

theorem returnPastWords_ne (n : Int64) (task issue : String) (steps : Int64) (sent : String) :
    returnPastWords n task issue steps sent ≠ "" := by sorry

theorem returnNotBeforeWords_ne (n : Int64) (role task issue sent : String) :
    returnNotBeforeWords n role task issue sent ≠ "" := by sorry

private theorem pure_ne {x : String} (hx : x ≠ "") : (pure x : Id String) ≠ "" := by sorry

/-- A return the copy does not refuse names a place before the site that failed. -/
theorem returnRefusal_lt (t : Task) (site : Int64) (issue : String) (rep : Phase) (n : Int64)
    (h : returnRefusal issue t site rep n = "") : n < site := by sorry

/-- A place after 0 and before a task's place at a step is a step of its line. -/
theorem stepAt_before {t : Task} {p : Int64} (hok : (stepAt t t.«at»).2 = true) (hp : 0 < p)
    (hlt : p < t.«at») : (stepAt t p).2 = true := by sorry

/-- A taken report of its task's current run returns, where it names a place, to one before its task's place. -/
theorem returnTo_lt {s : State} {r : Report} (h : Taken s r) (hC : Current s r) (hp : 0 < r.returnTo) :
    r.returnTo < (Case.task s r).«at» := by sorry

end Workflow.ProgressReport

end ProgressLine
