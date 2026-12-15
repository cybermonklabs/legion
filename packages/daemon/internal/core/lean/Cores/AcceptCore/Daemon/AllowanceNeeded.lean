import Cores.Daemon.WorkflowRun
import Cores.Daemon.TableWitnesses

/-!
# Control: `deadline_met`'s one assumption is needed, for the table and for the composed step

R9: "`deadline_met` ... assumes only that the runner keeps the runner allowance r ... A sequence
past the runner allowance breaks `deadline_met`." The registered witnesses
(`Witness.pastAllowance_breaks_deadline`, `WorkflowWitness.past_allowance_breaks_deadline`) are
concrete facts about one run: they state the entry's deadline, its outage field and an inequality,
not the statement.

`DeadlineMetNoAllowance` and `WorkflowDeadlineMetNoAllowance` are the registered `DeadlineMet` and
`WorkflowDeadlineMet` with the hypothesis `ev.at_ ≤ a.at_ + l.runner` removed and nothing else
changed. The copy satisfies neither (`allowance_needed`, `workflow_allowance_needed`): the
allowance is the hypothesis that carries each statement, and the witness run past it breaks the
statement itself. (Port of 425b8a27 `TableAllowanceNeeded.lean`, the table's run re-indexed to the
head's two-event `pastAllowance`; the composed form is new.)
-/

namespace AccCore.AllowanceNeeded

open Daemon Core

def DeadlineMetNoAllowance (step : StepFn) : Prop :=
  ∀ l evs i j a ev, a ∈ effectsAt step l evs i → a.kind = "ask_point" → a.point = pointOutage →
    i < j → evs[j]? = some ev → ev.kind = "point" → ev.ref = a.ref → ev.point = pointOutage →
    a.at_ ≤ ev.at_ →
    ∃ x, find? a.ref (stateAt step l evs (i + 1)).entries = some x ∧ ev.at_ ≤ x.deadline ∧
      ∀ k, j < k → find? a.ref (stateAt step l evs k).entries = none ∨
        ∃ x', find? a.ref (stateAt step l evs k).entries = some x' ∧ x'.fixed = x.fixed ∧
          x'.outage ≠ 0

open Daemon.Witness in
def askedOutage : TableEffect :=
  { id := 3, kind := "ask_point", ref := task, point := pointOutage, at_ := 3881000 }

open Daemon.Witness in
theorem past_allowance_asked :
    askedOutage ∈ effectsAt stepTable defaultLimits pastAllowance 0 ∧
    (find? askedOutage.ref (stateAt stepTable defaultLimits pastAllowance (0 + 1)).entries).map
      (·.deadline) = some 3891000 := by
  decide

open Daemon.Witness in
theorem allowance_needed : ¬ DeadlineMetNoAllowance stepTable := by
  intro h
  obtain ⟨x, hx, hby, -⟩ := h defaultLimits pastAllowance 0 1 askedOutage
    (pointEvent 3901001 task pointOutage) past_allowance_asked.1 rfl rfl (by decide) rfl rfl rfl rfl
    (by decide)
  have hd := past_allowance_asked.2
  rw [hx] at hd
  simp only [Option.map_some, Option.some.injEq] at hd
  rw [hd] at hby
  revert hby
  decide

def WorkflowDeadlineMetNoAllowance (R : RouteFn) : Prop :=
  ∀ l s0 evs i j a ev, s0.table = Table.empty →
    a ∈ wfEffectsAt R l s0 evs i → a.part = partTable → a.table.kind = "ask_point" →
    a.table.point = pointOutage → i < j → evs[j]? = some ev → ev.part = partTable →
    ev.table.kind = "point" → ev.table.ref = a.table.ref → ev.table.point = pointOutage →
    a.table.at_ ≤ ev.table.at_ →
    (∀ k, i < k → find? a.table.ref (wfStateAt R l s0 evs k).table.entries = none) ∨
    ∃ x, find? a.table.ref (wfStateAt R l s0 evs (i + 1)).table.entries = some x ∧
      ev.table.at_ ≤ x.deadline ∧
      ∀ k, j < k → find? a.table.ref (wfStateAt R l s0 evs k).table.entries = none ∨
        ∃ x', find? a.table.ref (wfStateAt R l s0 evs k).table.entries = some x' ∧
          x'.fixed = x.fixed ∧ x'.outage ≠ 0

open WorkflowWitness in
/-- On the head's run past the allowance (`WorkflowWitness.pastAllowance`: the planner's pass, then
the outage point event 3890201, r + 1 after the point 3880200 asked), the copy breaks the
statement without its allowance. -/
theorem workflow_allowance_needed : ¬ WorkflowDeadlineMetNoAllowance stepWorkflow := by
  intro h
  have ha : ∃ a ∈ wfEffectsAt stepWorkflow defaultLimits opening pastAllowance 0,
      a.part = partTable ∧ a.table.kind = "ask_point" ∧ a.table.point = pointOutage ∧
      a.table.ref = passedRef ∧ a.table.at_ = 3880200 := by decide
  obtain ⟨a, ha, hp, hk, hpt, hr, hat⟩ := ha
  rcases h defaultLimits opening pastAllowance 0 1 a
      (workflowTableEvent (pointEvent 3890201 passedRef pointOutage)) rfl ha hp hk hpt (by decide)
      rfl rfl rfl (by rw [hr]; rfl) rfl (by rw [hat]; decide) with hgone | ⟨x, hx, hle, -⟩
  · have hn := hgone 1 (by decide)
    rw [hr] at hn
    exact absurd hn (by decide)
  · rw [hr] at hx
    have hd : (find? passedRef (wfStateAt stepWorkflow defaultLimits opening pastAllowance 1).table.entries).map
        (·.deadline) = some 3890200 := by decide
    rw [hx] at hd
    have hdl : x.deadline = 3890200 := Option.some.inj hd
    rw [hdl] at hle
    exact absurd hle (by decide)

/-- info: 'AccCore.AllowanceNeeded.allowance_needed' depends on axioms: [propext] -/
#guard_msgs in #print axioms allowance_needed
/-- info: 'AccCore.AllowanceNeeded.workflow_allowance_needed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workflow_allowance_needed

end AccCore.AllowanceNeeded
