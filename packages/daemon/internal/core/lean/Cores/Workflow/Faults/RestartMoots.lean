import Cores.Workflow.C5

/-!
# RestartMoots: a restart withdraws an owed task

The acceptance of `step-workflow` (B4, `Cores/Acceptance/RestartMoot.lean` on
`infra-6532/accept-workflow`) built this step and showed it satisfied every theorem the entry
registered then: `MootOK` asked only that some other effect of the same answer look like a
withdrawal (a `stop`, an `owe_task` or a `join`), never that the event withdrew anything, so a
restart passed.

`step` here is the copy's `step` with one change: on a restart of the state that owes the
implementer's task, it drops the owed task and answers a `moot` by `entry superseded` beside a
`join` no entry asked for. `refutes` shows that `RestartChangesNothing` does not hold of it; R7
says "a restart included". `refutes_moot` shows that the strengthened `MootOnlyAtWithdrawal`, which
now ties the moot to its event, does not hold of it either.
-/

namespace Workflow.Faults.RestartMoots

open C5Witness

def initial : State := owing (at_ 2) (owedAt 2 Implementer "i")

def moot : Effect :=
  { (default : Effect) with
    kind := EffectMoot
    moot := { kind := ObligationStep, subject := subjectOf "L-7" "a" 2 Implementer 1, episode := 9,
              by_ := Core.EntrySuperseded } }

def join : Effect := { (default : Effect) with kind := EffectJoin, join.task := "a" }

def step (s : State) (e : Event) : State × List Effect :=
  if s = initial ∧ e.kind = EventRestart then ({ s with owed := [] }, [moot, join])
  else Workflow.step s e

/-- The restart drops the owed task and answers a withdrawal; the copy's restart changes nothing. -/
theorem refutes : ¬ RestartChangesNothing step := by
  intro h
  have hr : step initial (NewRestart 300) = (initial, []) := h initial (NewRestart 300) rfl
  rw [show step initial (NewRestart 300) = ({ initial with owed := [] }, [moot, join]) from rfl] at hr
  exact absurd (congrArg Prod.snd hr) (by decide)

/-- The same step answers a `Moot` at an event that withdraws nothing. -/
theorem refutes_moot : ¬ MootOnlyAtWithdrawal step := by
  intro h
  have hf : moot ∈ (step initial (NewRestart 300)).2 := by
    rw [show step initial (NewRestart 300) = ({ initial with owed := [] }, [moot, join]) from rfl]
    exact List.mem_cons_self
  obtain ⟨hk, -⟩ := h initial (NewRestart 300) moot hf rfl
  rcases hk with hk | hk <;> exact absurd hk (by decide)

/-- info: 'Workflow.Faults.RestartMoots.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/--
info: 'Workflow.Faults.RestartMoots.refutes_moot' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_moot

end Workflow.Faults.RestartMoots
