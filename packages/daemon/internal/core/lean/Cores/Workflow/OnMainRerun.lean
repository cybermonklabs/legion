import Cores.Workflow.StaleEvidenceRules

/-!
# The rerun of a done attester whose own work is on main keeps its merged work (INFRA-6532, #10082)

LEGION's decision of 2026-12-18 20:55Z, (a), which withdrew (b) of 20:40Z, on ProgressProof's on-main case of
`FinishedAttesterUncovered` (`scratch/ReachCheck/FinishedOnMain.lean` on `infra-6532/progress-g2` b74c59b0): a done
attester whose own work is on main is rerun for an input that moved. Before the decision the rerun of the done
attesters skipped it (`rerunsDone`'s `!onMain t`), so the input's new head was never checked by it: the input waited
for that check with no next move ((b), `Faults/FinishedOnMainRerun.lean`), and a coverage that skipped the attester
instead would merge the new head unchecked by it ((b')).

The rerun is the settle's rejoin (`rejoinAttester`): it runs the attesting step again and sends none of the attester's
merged work back. It implements nothing, and the rejoin keeps its id, its own pull request's state and merge into the
issue's base (`pullState`, `pullMergedIntoIssueBase`), the loader's fact `passedHeadOnMain` and its passed head.

- `rerun_on_main` (`RerunsOnMain`): over every stepping with distinct task ids, on a plan that attests and a tree that
  does not linger, the rerun of the done attesters (`rerunDone`) rejoins each done task on main that `rerunsDone` takes:
  it implements nothing, and it is back at its first attesting place, running, waiting for its join, its count raised by
  one, its merged work kept (`KeepsMergedWork`); every other task on main is left as it was. So no task on main that
  implements anything is changed by the rerun, and none that implements nothing loses its merged work (R7, "merged work
  is never sent back", over the new rerun).
- `rerunsDone_not_at_gate`: the rerun takes only a done task, never a task waiting at its merge's gate, on main or not:
  a task on main moves on there once every other task is done or stands as on main (Go's gate, which LEGION's ruling
  (B) of 2026-12-19 21:37:45Z keeps).
- `StaleEvidence.settle_rejoins_stale` and `settle_leaves_no_stale_done` read the done case with no on-main premise.
-/

namespace Workflow

namespace OnMainRerun

open SettleAttest

/-- `T'`, the rerun's output of the input's task `T`: `T` rejoined (back at its first attesting place, running, waiting
for its join, its count raised by one), its merged work kept: its id, its own pull request's state and merge, the
loader's fact `passedHeadOnMain` and its passed head. -/
def KeepsMergedWork (T T' : Task) : Prop :=
  T'.id = T.id ∧ T'.pullState = T.pullState ∧ T'.pullMergedIntoIssueBase = T.pullMergedIntoIssueBase ∧
    T'.passedHeadOnMain = T.passedHeadOnMain ∧ T'.passedHead = T.passedHead ∧
    T'.«at» = firstAttesting T ∧ T'.state = TaskRunning ∧ T'.wait = WaitJoin ∧ T'.pass = T.pass + 1

instance (T T' : Task) : Decidable (KeepsMergedWork T T') := by unfold KeepsMergedWork; infer_instance

/-- The rule over a rerun of the done attesters `r` (LEGION 2026-12-18 20:55Z, (a)): from every stepping with distinct
task ids, on a plan that attests and a tree that does not linger, each task on main that `rerunsDone` takes implements
nothing and is rejoined, its merged work kept; each other task on main is left as it was. -/
def RerunsOnMain (r : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup → st.s.attests = true → st.s.lingers = false →
    ∀ j < st.s.tasks.length, onMain (st.s.tasks.getD j default) = true →
      (rerunsDone st.s (st.s.tasks.getD j default) = true →
        implements (st.s.tasks.getD j default) = false ∧
          KeepsMergedWork (st.s.tasks.getD j default) ((r st).s.tasks.getD j default)) ∧
      (rerunsDone st.s (st.s.tasks.getD j default) = false →
        (r st).s.tasks.getD j default = st.s.tasks.getD j default)

/-- **The rule.** The copy's rerun of the done attesters rejoins each done task on main it takes, and keeps its merged
work; it leaves every other task on main as it was. -/
theorem rerun_on_main : RerunsOnMain rerunDone := by
  intro st hN ha hl j hj _
  obtain ⟨_, -, hD⟩ := StaleEvidence.rerun_rejoins_done st hN ha hl
  refine ⟨fun hr => ?_, fun hr => ?_⟩
  · rw [(hD j hj hr).1]
    exact ⟨((RerunDone.rerunsDone_iff _ _).mp hr).2.1, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
  · rcases RerunDone.rerunDone_task st hN j with h | ⟨hr', -, -⟩
    · exact h
    · rw [hr] at hr'; exact Bool.noConfusion hr'

/-- The rerun takes only a done task: never one waiting for its attestation, as a task on main waits at its merge's
gate before it moves on there (Go's gate, LEGION's ruling (B) of 2026-12-19 21:37:45Z). -/
theorem rerunsDone_not_at_gate {s : State} {t : Task} (h : rerunsDone s t = true) :
    ¬ (t.state = TaskRunning ∧ t.wait = WaitAttestation) := by
  rintro ⟨hr, -⟩
  have hd := ((RerunDone.rerunsDone_iff s t).mp h).1
  rw [hr] at hd
  exact absurd hd (by decide)

/-- info: 'Workflow.OnMainRerun.rerun_on_main' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rerun_on_main
/--
info: 'Workflow.OnMainRerun.rerunsDone_not_at_gate' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms rerunsDone_not_at_gate

end OnMainRerun

end Workflow
