import Cores.Workflow.ProofsBase

/-!
# A step passes only by its own worker's report

LEGION's rule of 2026-12-18 18:52Z (INFRA-6532, for #10082's Go): a completion the copy takes as current (doc.go rule 9)
at a running task moves that task, so it passes the step the task stands at (`moving`). Only that step's own worker may
report it:

- a moving completion whose role is not the role of the step its task stands at, or whose task stands at no step, is
  refused 409 `HANDOFF_NOT_THE_STEPS_WORKER`, unspent, with no other state change (`foreignStep`, the first clause of
  rule 7 in `report`);
- past that refusal the worker of a moving completion is read from its task's own step only (`stepWorker`): its role
  works the task's place, so `rolePlace` is that place, and no run of another task names the worker.

The copy before read the worker of a role with no place on the task's line from any task's run of that role
(`roleEntryRun`), and the reported phase from the reported run's own task. So a completion of task `u`'s step of role
`y`, naming a task `t` that stands at a step of role `x` of the same phase, was current, passed rule 7 on `u`'s worker,
wrote `u`'s row, and passed `t`'s step, `t`'s pass reading `t`'s own `x` row, which holds no commit: `t`'s `passedHead`
was "" (ProgressProof's route `cx_foreignRoleReport`). `Faults/ForeignRolePasses.lean` plants that copy, and
`Witnesses/StepOwnWorker.lean` holds the table cases.

- `OwnWorkerOnly`: the rule over a report step.
- `step_own_worker`: the copy's `report` meets it.
- `taken_moving_own_worker`: a moving completion rule 17 takes is of the role of its task's step and of that step's
  worker.
-/

namespace Workflow

namespace StepOwnWorker

/-- The worker of the step `t` stands at, read from `t`'s own step only: the claim of the run of that step's role at
`t`'s place with the highest entry, or where none ran there, the step's claim (`claimOf`: the owner's architect at the
retro of a task whose owner does it). -/
def stepWorker (s : State) (t : Task) : String :=
  if (entryRun s.runs t.id t.«at» (stepAt t t.«at»).1.role).2 then
    (entryRun s.runs t.id t.«at» (stepAt t t.«at»).1.role).1.claim
  else claimOf s t t.«at»

/-- `r` is no report of the step `t` stands at by that step's own worker: its role does not work that step (or `t`
stands at no step), or, on a task of a plan, its claim is not the step's worker, both named. -/
def NotTheStepsOwn (s : State) (t : Task) (r : Report) : Prop :=
  worksStep t r.role = false ∨ (t.id ≠ "" ∧ stepWorker s t ≠ "" ∧ r.claim ≠ "" ∧ r.claim ≠ stepWorker s t)

/-- The rule over a report step `rep`: past rules 1 to 6 (`OfTask`: fresh, of the generation, not the architect's, of a
task of the state that has not passed), a moving completion that is not its task's step's own worker's is refused 409
`HANDOFF_NOT_THE_STEPS_WORKER`, unspent, with no other state change. -/
def OwnWorkerOnly (rep : State → Core.Time → Report → State × List Effect) : Prop :=
  ∀ s t r, OfTask s r → moving s (Case.task s r) r (Case.stands s r) = true → NotTheStepsOwn s (Case.task s r) r →
    ∃ w, rep s t r = refuse { s, effects := [], «at» := t } 409 "HANDOFF_NOT_THE_STEPS_WORKER" w

theorem rolePlace_of_works {t : Task} {role : String} (h : worksStep t role = true) : rolePlace t role = t.«at» := by
  simp only [worksStep, Bool.and_eq_true, beq_iff_eq] at h
  obtain ⟨h1, h2⟩ := h
  unfold rolePlace
  rcases hs : stepAt t t.«at» with ⟨step, ok⟩
  rw [hs] at h1 h2
  simp only at h1 h2
  subst h1 h2
  simp [Id.run]
  rfl

theorem at_ne_zero_of_works {t : Task} {role : String} (h : worksStep t role = true) : t.«at» ≠ 0 := by
  simp only [worksStep, Bool.and_eq_true] at h
  intro h0
  have h1 := h.1
  unfold stepAt at h1
  rw [h0] at h1
  simp at h1

/-- Where `r.role` works the step its task stands at, rule 7's worker is that step's: read from the task's own place. -/
theorem worker_of_works {s : State} {r : Report} (h : worksStep (Case.task s r) r.role = true) :
    Case.worker s r = stepWorker s (Case.task s r) := by
  have hp : rolePlace (Case.task s r) r.role = (Case.task s r).«at» := rolePlace_of_works h
  have h0 : ((Case.task s r).«at» == 0) = false := beq_eq_false_iff_ne.mpr (at_ne_zero_of_works h)
  have hw := h
  simp only [worksStep, Bool.and_eq_true, beq_iff_eq] at hw
  obtain ⟨hok, hrole⟩ := hw
  simp only [Case.worker, Case.entryOf, Case.entry, Case.entryAt, Case.place, hp, h0, hok, hrole, stepWorker,
    Bool.false_eq_true, ↓reduceIte, Bool.true_and]
  cases (entryRun s.runs (Case.task s r).id (Case.task s r).«at» r.role).2 <;> simp

/-- The copy's `report` refuses every moving completion that is not its task's step's own worker's. -/
theorem step_own_worker : OwnWorkerOnly report := by
  intro s t r hT hm hn
  apply report_author
  refine ⟨hT, ?_⟩
  by_cases hw : worksStep (Case.task s r) r.role = true
  · rcases hn with hn | ⟨hi, h1, h2, h3⟩
    · rw [hw] at hn
      exact absurd hn (by decide)
    · right
      rw [worker_of_works hw]
      exact ⟨hi, h1, h2, h3⟩
  · left
    simp only [foreignStep, hm, Bool.eq_false_iff.mpr hw, Bool.not_false, Bool.and_self]

/-- A moving completion rule 17 takes (`Taken`, which `report_taken` writes) is of the role of the step its task stands
at, and of that step's own worker, read from the task's own place, wherever the task is a plan's and both are named. -/
theorem taken_moving_own_worker {s : State} {r : Report} (h : Taken s r)
    (hm : moving s (Case.task s r) r (Case.stands s r) = true) :
    worksStep (Case.task s r) r.role = true ∧
      ((Case.task s r).id = "" ∨ stepWorker s (Case.task s r) = "" ∨ r.claim = "" ∨
        r.claim = stepWorker s (Case.task s r)) := by
  obtain ⟨⟨⟨-, hf, hw⟩, -, -⟩, -⟩ := h
  have hws : worksStep (Case.task s r) r.role = true := by
    simp only [foreignStep, hm, Bool.true_and, Bool.not_eq_false'] at hf
    exact hf
  refine ⟨hws, ?_⟩
  rw [← worker_of_works hws]
  exact hw

/-- info: 'Workflow.StepOwnWorker.step_own_worker' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms step_own_worker
/-- info: 'Workflow.StepOwnWorker.taken_moving_own_worker' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms taken_moving_own_worker

end StepOwnWorker

end Workflow
