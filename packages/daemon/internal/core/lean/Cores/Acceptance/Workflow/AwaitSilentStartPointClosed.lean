import Cores.Workflow.C5Points

/-!
# W-D6 (the acceptance worker's review, `infra-6532/accept-core` e1dda6a7): a held start's work point that does nothing

The worker's `Cores/AcceptCore/Workflow/AwaitSilentStartPoint.lean`, copied with its step. `silentPoint` is
`Workflow.step` except that every work point of kind `start` changes nothing and emits nothing. The worker proved it
satisfied `ValidReportAdvances` and every statement of `Transport.AllC5` as they stood: `WorkPointClosesNothing` only
limits what a start's work point may close, and `start_point` was a theorem of `Workflow.step` alone.

CLOSED: `StartPointRule` (`C5Points.lean`) states `start_point` over a step function and refuses `silentPoint`
(`refutes`): in `C5Witness.freed` task `a`'s held start (episode 1) is ready and named by its work point, so the
starting pass must close it, and `silentPoint` emits nothing. `case_facts` is the worker's control: the copy closes the
start, owes `a`'s implementer and opens its wait. `fires` is the mutation's control: at that work point `silentPoint`
answers otherwise than the copy.
-/

namespace AccWf.AwaitSilentStartPointClosed

open Workflow

def IsStartPoint (e : Event) : Prop := e.kind = EventWorkPoint ∧ e.point.kind = "start"

instance (e : Event) : Decidable (IsStartPoint e) := by unfold IsStartPoint; infer_instance

def silentPoint (s : State) (e : Event) : State × List Effect :=
  if IsStartPoint e then (s, []) else step s e

theorem at_point {s : State} {e : Event} (h : IsStartPoint e) : silentPoint s e = (s, []) := by
  simp only [silentPoint, h, ↓reduceIte]

/-- The worker's control: in `C5Witness.freed`, task `a`'s held start (episode 1) is ready, and the copy closes it
`started` and owes `a`'s implementer at its work point. -/
theorem case_facts :
    C5Witness.freed.agentWaiters.length = 1 ∧ StartReady C5Witness.freed 0 ∧
    (step C5Witness.freed C5Witness.startPoint).2.map (·.kind) = [EffectClose, EffectOweTask, EffectOpen] := by
  decide +kernel

/-- The mutation fires where `refutes` reads it: at `startPoint` in `freed`, `silentPoint` keeps the state and emits
nothing, while the copy emits the start's `close`, `owe_task` and `Open`. -/
theorem fires :
    silentPoint C5Witness.freed C5Witness.startPoint = (C5Witness.freed, []) ∧
    silentPoint C5Witness.freed C5Witness.startPoint ≠ step C5Witness.freed C5Witness.startPoint := by
  rw [at_point ⟨rfl, rfl⟩]
  exact ⟨rfl, fun h => absurd (congrArg (·.2.length) h) (by decide +kernel)⟩

/-- CLOSED: the starting pass must start the ready start the point names, and so emit its `close`; `silentPoint`
emits nothing. -/
theorem refutes : ¬ StartPointRule silentPoint := by
  intro h
  have hsp : IsStartPoint C5Witness.startPoint := ⟨rfl, rfl⟩
  have h2 := (h C5Witness.freed C5Witness.startPoint rfl rfl).2 (by decide +kernel)
  have hl : C5Witness.freed.agentWaiters.length = 1 := by decide +kernel
  rw [hl, at_point hsp] at h2
  unfold StartPass at h2
  have hready : StartReady C5Witness.freed 0 := by decide +kernel
  have hnames : Names (some C5Witness.startPoint.point) C5Witness.freed 0 := by
    intro p hp
    cases hp
    exact ⟨by decide +kernel, by decide +kernel⟩
  obtain ⟨s', effs, hF, hP⟩ := h2.1 ⟨hready, hnames⟩
  unfold StartPass at hP
  have he := congrArg Stepping.effects hP
  dsimp only at he
  unfold StartFrom at hF
  dsimp only at hF
  have hOwn := hF.1 (by decide +kernel)
  unfold StartFromOwn at hOwn
  dsimp only at hOwn
  have hout := (hOwn.2.2.2 (by decide +kernel) (by decide +kernel) (by decide +kernel)).2
  rw [← he] at hout
  simp at hout

/-! ## The axioms check -/

/-- info: 'AccWf.AwaitSilentStartPointClosed.case_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_facts
/-- info: 'AccWf.AwaitSilentStartPointClosed.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'AccWf.AwaitSilentStartPointClosed.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end AccWf.AwaitSilentStartPointClosed
