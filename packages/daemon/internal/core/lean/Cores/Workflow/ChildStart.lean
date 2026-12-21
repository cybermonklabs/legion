import Cores.Workflow.Types

namespace Workflow.ChildStart

/-- The copy of `workflow.ChildFirstStartPending`, over the phase read from the record. -/
def childFirstStartPending (phase : Phase) (dispatchStatus : String) : Bool :=
  (phase == Admitted) && (dispatchStatus == "todo")

theorem truth_table (phase : Phase) (status : String) :
    childFirstStartPending phase status = true ↔ phase = Admitted ∧ status = "todo" := by
  simp only [childFirstStartPending, Bool.and_eq_true, beq_iff_eq]

/-- The projection of a committed first start onto the persisted phase. The scheduler checks
are separate inputs. The chosen first step can vary with the plan; a committed start consumes
`Admitted` in the same transaction, so the next read sees the new phase. -/
inductive FirstStartStep (status : String) (dependenciesMet approved slotFree : Bool) : Phase → Phase → Prop where
  | commit {before after : Phase} :
      childFirstStartPending before status = true →
      dependenciesMet = true → approved = true → slotFree = true →
      after ≠ Admitted → FirstStartStep status dependenciesMet approved slotFree before after

/-- No replay can first-start from the phase left by the committed step, even if it reads `todo`. -/
theorem replay_after_start {status : String} {dependenciesMet approved slotFree : Bool}
    {before after : Phase} (step : FirstStartStep status dependenciesMet approved slotFree before after)
    (replayStatus : String) : childFirstStartPending after replayStatus = false := by
  cases step with
  | commit _ _ _ _ consumed =>
    cases h : childFirstStartPending after replayStatus with
    | false => rfl
    | true => exact False.elim (consumed ((truth_table after replayStatus).mp h).1)

/-- The pending row is the same for every combination of scheduling inputs. It does not imply
any of them, and a first-start step still requires all three. -/
theorem scheduling_checks_separate (dependenciesMet approved slotFree : Bool) :
    childFirstStartPending Admitted "todo" = true ∧
    ((∃ next, FirstStartStep "todo" dependenciesMet approved slotFree Admitted next) ↔
      dependenciesMet = true ∧ approved = true ∧ slotFree = true) := by
  refine ⟨rfl, ?_⟩
  constructor
  · rintro ⟨_, step⟩
    cases step with
    | commit _ hDeps hApproval hSlot _ => exact ⟨hDeps, hApproval, hSlot⟩
  · rintro ⟨hDeps, hApproval, hSlot⟩
    exact ⟨Planning, .commit rfl hDeps hApproval hSlot (by decide)⟩

#print axioms truth_table
#print axioms replay_after_start
#print axioms scheduling_checks_separate

end Workflow.ChildStart
