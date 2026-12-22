import Cores.Workflow.Types

namespace Workflow.ChildStart

inductive ChildTodo where
  | firstStart | keep | observe | reenter
  deriving DecidableEq

/-- Copy of `workflow.ChildTodoOf`, for a todo on a recorded child of a live tree. -/
def childTodoOf (phase : Phase) (byArchitect inWorkflow : Bool) : ChildTodo :=
  if phase = Admitted then .firstStart
  else if byArchitect = false ∨ phase = "" ∨ phase = Done ∨ phase = Held then .reenter
  else if inWorkflow then .keep
  else .observe

theorem first_start_iff_admitted (phase : Phase) (byArchitect inWorkflow : Bool) :
    childTodoOf phase byArchitect inWorkflow = .firstStart ↔ phase = Admitted := by
  by_cases admitted : phase = Admitted
  · simp [childTodoOf, admitted]
  · by_cases reenter : byArchitect = false ∨ phase = "" ∨ phase = Done ∨ phase = Held
    <;> cases inWorkflow <;> simp [childTodoOf, admitted, reenter]

/-- A committed first start consumes `Admitted` in the same transaction as its start. The first
phase it leaves depends on the plan, and the ordinary scheduling checks still gate the start. -/
inductive FirstStartStep (byArchitect inWorkflow dependenciesMet approved slotFree : Bool) : Phase → Phase → Prop where
  | commit {before after : Phase} :
      childTodoOf before byArchitect inWorkflow = .firstStart →
      dependenciesMet = true → approved = true → slotFree = true →
      after ≠ Admitted → FirstStartStep byArchitect inWorkflow dependenciesMet approved slotFree before after

/-- A replay cannot first-start from the phase left by the committed step. -/
theorem replay_after_start {byArchitect inWorkflow dependenciesMet approved slotFree : Bool}
    {before after : Phase} (step : FirstStartStep byArchitect inWorkflow dependenciesMet approved slotFree before after)
    (replayArchitect replayInWorkflow : Bool) : childTodoOf after replayArchitect replayInWorkflow ≠ .firstStart := by
  cases step with
  | commit _ _ _ _ consumed =>
    exact fun pending => consumed ((first_start_iff_admitted after replayArchitect replayInWorkflow).mp pending)

/-- An architect's todo on a child carrying a run cannot reenter it, whether the record still
holds the child in the workflow (`keep`) or already holds it outside (`observe`). -/
theorem architect_keeps_or_observes (phase : Phase) (inWorkflow : Bool)
    (hasPhase : phase ≠ "") (started : phase ≠ Admitted) (notDone : phase ≠ Done) (notHeld : phase ≠ Held) :
    childTodoOf phase true inWorkflow = (if inWorkflow then .keep else .observe) ∧
      childTodoOf phase true inWorkflow ≠ .reenter := by
  cases inWorkflow <;> simp [childTodoOf, hasPhase, started, notDone, notHeld]

/-- The first-start decision does not establish any of the ordinary scheduling checks. -/
theorem scheduling_checks_separate (byArchitect inWorkflow dependenciesMet approved slotFree : Bool) :
    childTodoOf Admitted byArchitect inWorkflow = .firstStart ∧
    ((∃ next, FirstStartStep byArchitect inWorkflow dependenciesMet approved slotFree Admitted next) ↔
      dependenciesMet = true ∧ approved = true ∧ slotFree = true) := by
  refine ⟨(first_start_iff_admitted Admitted byArchitect inWorkflow).mpr rfl, ?_⟩
  constructor
  · rintro ⟨_, step⟩
    cases step with
    | commit _ hDeps hApproval hSlot _ => exact ⟨hDeps, hApproval, hSlot⟩
  · rintro ⟨hDeps, hApproval, hSlot⟩
    exact ⟨Planning, .commit ((first_start_iff_admitted Admitted byArchitect inWorkflow).mpr rfl)
      hDeps hApproval hSlot (by decide)⟩

#print axioms first_start_iff_admitted
#print axioms replay_after_start
#print axioms architect_keeps_or_observes
#print axioms scheduling_checks_separate

end Workflow.ChildStart
