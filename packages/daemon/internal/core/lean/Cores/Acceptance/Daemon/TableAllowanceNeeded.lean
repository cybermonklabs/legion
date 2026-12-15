import Cores.Daemon.TableProofs
import Cores.Daemon.TableWitnesses

/-!
# Acceptance control: `deadline_met`'s one assumption is needed

`DeadlineMetNoAllowance` is the registered `DeadlineMet` with its hypothesis
`ev.at_ ≤ a.at_ + l.runner` (the runner allowance) removed and nothing else changed. The copy does
not satisfy it: on `Witness.pastAllowance`, whose outage point event comes r + 1 after its point, the
event is after the deadline. So the allowance is the hypothesis that carries `deadline_met`, and R9's
"a sequence past the runner allowance breaks deadline_met" holds against the statement itself.
The registered witness `pastAllowance_breaks_deadline` states only the entry's deadline and outage
field and an inequality, not this.
-/

namespace AcceptDaemon.AllowanceNeeded

open Daemon Core Daemon.Witness

def DeadlineMetNoAllowance (step : StepFn) : Prop :=
  ∀ l evs i j a ev, a ∈ effectsAt step l evs i → a.kind = "ask_point" → a.point = pointOutage →
    i < j → evs[j]? = some ev → ev.kind = "point" → ev.ref = a.ref → ev.point = pointOutage →
    a.at_ ≤ ev.at_ →
    ∃ x, find? a.ref (stateAt step l evs (i + 1)).entries = some x ∧ ev.at_ ≤ x.deadline ∧
      ∀ k, j < k → find? a.ref (stateAt step l evs k).entries = none ∨
        ∃ x', find? a.ref (stateAt step l evs k).entries = some x' ∧ x'.fixed = x.fixed ∧
          x'.outage ≠ 0

def askedOutage : TableEffect :=
  { id := 3, kind := "ask_point", ref := task, point := pointOutage, at_ := 3881000 }

theorem past_allowance_asked :
    askedOutage ∈ effectsAt stepTable defaultLimits pastAllowance 0 ∧
    (find? askedOutage.ref (stateAt stepTable defaultLimits pastAllowance (0 + 1)).entries).map
      (·.deadline) = some 3891000 := by
  decide

theorem allowance_needed : ¬ DeadlineMetNoAllowance stepTable := by
  intro h
  obtain ⟨x, hx, hby, -⟩ := h defaultLimits pastAllowance 0 2 askedOutage
    (pointEvent 3901001 task pointOutage) past_allowance_asked.1 rfl rfl (by decide) rfl rfl rfl rfl
    (by decide)
  have hd := past_allowance_asked.2
  rw [hx] at hd
  simp only [Option.map_some, Option.some.injEq] at hd
  rw [hd] at hby
  revert hby
  decide

#print axioms past_allowance_asked
#print axioms allowance_needed

end AcceptDaemon.AllowanceNeeded
