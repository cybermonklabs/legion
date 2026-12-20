import Cores.Workflow.Progress
import Cores.Workflow.Witnesses.ReportRefusals

/-!
# ReportRefusedM3: the bound M3 asks more than the M3 before it (INFRA-6532)

LEGION agreed on 2026-12-20 at 11:08:59Z to strengthen M3 (`NextMove.report`): an owed report counts as a next move
only where the core's report step takes some completion its run can send (`ReportOpen`: `RunSends` and `Taken`). Before
it, M3 read `Idle t → ¬ Unstarted t → ReportOwed s t → NextMove reaches s t` (`infra-6532/progress` c2acaa0c), so a
merger whose every completion gets 409 MERGE_NO_PULL_REQUEST counted as having a move, and guarantee 1 held vacuously
there.

- `NextMoveBefore`: c2acaa0c's `NextMove`, word for word but for its name, kept to state the comparison.
- `nextMove_before`, `progressing_before`: every next move is one of the M3 before it, so the guarantee now states
  more (`Progressing` implies `ProgressingBefore`).
- `strict`, `strict_control`: kernel facts over `Witnesses/ReportRefusals.lean`'s `NothingToMerge.mergeOwed` (the
  `ProgressCloseCx.mergeOwed` fixture), where the old M3 counts the merger's refused report and the new one does not,
  and `NothingToMerge.mergeOwedOpen`, where both count it.
-/

namespace Workflow.Faults.ReportRefusedM3

open Workflow Workflow.Progress

/-- c2acaa0c's `NextMove` (M1-M9), its M3 on `ReportOwed`. -/
inductive NextMoveBefore (reaches : Notice → Prop) (s : State) : Task → Prop
  | owed {t : Task} : Idle t → StartOwed s t → NextMoveBefore reaches s t
  | held {t : Task} (i : Nat) : t.state = TaskRunning → t.wait = WaitAgent → HeldStart s t i → Blocked s i →
      (∀ a, OccupantHolds s i a → ∃ u ∈ s.tasks, u.id = a.task) →
      (∀ a, OccupantHolds s i a → ∀ u ∈ s.tasks, u.id = a.task → NextMoveBefore reaches s u) →
      (∀ j, EarlierHolds s i j → ∀ u ∈ s.tasks, u.id = (s.agentWaiters.getD j default).task →
        NextMoveBefore reaches s u) →
      NextMoveBefore reaches s t
  | report {t : Task} : Idle t → ¬ Unstarted t → ReportOwed s t → NextMoveBefore reaches s t
  | read {t : Task} : Attesting t → ReadDue s t → NextMoveBefore reaches s t
  | join {t : Task} : t.state = TaskRunning → t.wait = WaitJoin → NextMoveBefore reaches s t
  | waitsOn {t u : Task} : Attesting t → Progress.WaitsFor s t u → NextMoveBefore reaches s u →
      NextMoveBefore reaches s t
  | needsWait {t u : Task} : Unstarted t → u ∈ s.tasks → u.id ∈ t.needs → ¬ NeedDone s u →
      NextMoveBefore reaches s u → NextMoveBefore reaches s t
  | notice {t : Task} (n : Notice) : NoticeOwed s t n → reaches n → NextMoveBefore reaches s t
  | mergeQueued {t : Task} : MergeQueued s t → NextMoveBefore reaches s t
  | startReady {t : Task} : Unstarted t → (∀ n ∈ t.needs, ∃ u ∈ s.tasks, u.id = n ∧ NeedDone s u) →
      NextMoveBefore reaches s t

/-- c2acaa0c's guarantee. -/
def ProgressingBefore (reaches : Notice → Prop) (s : State) : Prop :=
  s.outOfWorkflow = false → ∀ t, OpenTask s t → NextMoveBefore reaches s t

/-- **Every next move is one of the M3 before it**: the new M3's premise `ReportOpen` gives the old one's `ReportOwed`
(`reportOpen_owed`), and every other case is the same. -/
theorem nextMove_before {reaches : Notice → Prop} {s : State} {t : Task} (h : NextMove reaches s t) :
    NextMoveBefore reaches s t := by
  induction h with
  | owed hi ho => exact .owed hi ho
  | held i h1 h2 h3 h4 h5 _ _ ih6 ih7 => exact .held i h1 h2 h3 h4 h5 ih6 ih7
  | report hi hu ho => exact .report hi hu (reportOpen_owed ho)
  | read ha hr => exact .read ha hr
  | join h1 h2 => exact .join h1 h2
  | waitsOn ha hw _ ih => exact .waitsOn ha hw ih
  | needsWait hu hm hn hd _ ih => exact .needsWait hu hm hn hd ih
  | notice n hn hr => exact .notice n hn hr
  | mergeQueued h => exact .mergeQueued h
  | startReady hu hn => exact .startReady hu hn

/-- **The guarantee states more than before**: `Progressing` implies c2acaa0c's. -/
theorem progressing_before {reaches : Notice → Prop} {s : State} (h : Progressing reaches s) :
    ProgressingBefore reaches s :=
  fun hw t ht => nextMove_before (h hw t ht)

/-- info: 'Workflow.Faults.ReportRefusedM3.nextMove_before' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms nextMove_before
/-- info: 'Workflow.Faults.ReportRefusedM3.progressing_before' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms progressing_before

open Workflow.Witnesses.ReportRefusals in
/-- **The bound M3 asks strictly more**: on `NothingToMerge.mergeOwed` (the merger idle at its merge, its report owed,
no pull request) the old M3 counts the merger's report as a move, and the new one counts nothing: every completion of
the run is refused 409 MERGE_NO_PULL_REQUEST, and the merger has no next move (`NothingToMerge.stuck`). -/
theorem strict : NextMoveBefore (fun _ => True) NothingToMerge.mergeOwed NothingToMerge.mergeTask ∧
    ¬ NextMove (fun _ => True) NothingToMerge.mergeOwed NothingToMerge.mergeTask :=
  ⟨.report (by decide +kernel) (by decide +kernel) (by decide +kernel), NothingToMerge.stuck _⟩

open Workflow.Witnesses.ReportRefusals in
/-- **The control**: with the issue's pull request open (`NothingToMerge.mergeOwedOpen`) the core takes the merger's
report, and both forms of M3 count it. -/
theorem strict_control : NextMoveBefore (fun _ => True) NothingToMerge.mergeOwedOpen NothingToMerge.mergeTask ∧
    NextMove (fun _ => True) NothingToMerge.mergeOwedOpen NothingToMerge.mergeTask :=
  ⟨nextMove_before (NothingToMerge.control _).2.2.2, (NothingToMerge.control _).2.2.2⟩

/-- info: 'Workflow.Faults.ReportRefusedM3.strict' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms strict
/-- info: 'Workflow.Faults.ReportRefusedM3.strict_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms strict_control

end Workflow.Faults.ReportRefusedM3
