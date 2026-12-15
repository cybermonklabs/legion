import Cores.AcceptCore.Workflow.AwaitTransport

/-!
# A held start's work point that does nothing: C5 lets it, `start_point` refuses it

doc.go:377-380: "A WorkPoint of an agent-wait start rechecks only that start against the current agent and FIFO
snapshot: if it can start, Close (started) ends its wait and owe_task opens its step wait; otherwise it emits
nothing". C5's start arm of `WorkPointClosesNothing` (`C5.lean:3806-3811`) only limits what a start work point may
close (that start, `started`); no statement over a step function asks it to start anything. The rule is stated by
`start_point` (`Proofs.lean:8211-8214`), a theorem of `Workflow.step` itself, not a `def` over a step function.

`silentPoint` is `Workflow.step` except that every work point of kind `start` changes nothing and emits nothing. It
satisfies `ValidReportAdvances` and all fifteen statements of `Transport.AllC5` (`satisfies_all`), and fails
`start_point`'s statement put over it (`start_point_refutes`): in `C5Witness.freed` task `a`'s held start (episode 1)
can start, and the copy starts it at its work point (`C5.start_close_coverage`); `silentPoint` leaves it waiting.
-/

namespace AccCoreWf.AwaitSilentStartPoint

open Workflow AwaitAgentRepeat

def IsStartPoint (e : Event) : Prop := e.kind = EventWorkPoint ∧ e.point.kind = "start"

instance (e : Event) : Decidable (IsStartPoint e) := by unfold IsStartPoint; infer_instance

def silentPoint (s : State) (e : Event) : State × List Effect :=
  if IsStartPoint e then (s, []) else step s e

theorem other {s : State} {e : Event} (h : ¬ IsStartPoint e) : silentPoint s e = step s e := by
  simp only [silentPoint, h, ↓reduceIte]

theorem at_point {s : State} {e : Event} (h : IsStartPoint e) : silentPoint s e = (s, []) := by
  simp only [silentPoint, h, ↓reduceIte]

theorem satisfies_all : ValidReportAdvances silentPoint ∧ AccWf.Transport.AllC5 silentPoint := by
  have hk : ∀ s e, e.kind ≠ EventWorkPoint → silentPoint s e = step s e := fun s e h => other fun hs => h hs.1
  refine ⟨fun s t r => ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  · have heq : silentPoint s (NewReport t r) = step s (NewReport t r) :=
      hk s _ (show EventReport ≠ EventWorkPoint by decide)
    have hc := valid_report_advances s t r
    unfold ValidReportAdvancesAt at hc ⊢
    rw [heq]
    exact hc
  · intro s e
    by_cases h : IsStartPoint e
    · dsimp only
      rw [at_point h]
      refine ⟨fun i hi => absurd hi (Nat.not_lt_zero _), fun i hi => absurd hi (Nat.not_lt_zero _),
        fun _ _ => rfl, fun he _ => absurd (he.symm.trans h.1) (by decide)⟩
    · have hc := open_once s e
      dsimp only at hc ⊢
      rw [other h]
      exact hc
  · intro s e
    by_cases h : IsStartPoint e
    · dsimp only; rw [at_point h]; intro i hi; exact absurd hi (Nat.not_lt_zero _)
    · have hc := resend_opens_nothing s e
      dsimp only at hc ⊢
      rw [other h]
      exact hc
  · intro s e f hf
    by_cases h : IsStartPoint e
    · rw [at_point h] at hf; exact absurd hf List.not_mem_nil
    · rw [other h] at hf ⊢; exact close_only_at_outcome s e f hf
  · intro s e f hf
    by_cases h : IsStartPoint e
    · rw [at_point h] at hf; exact absurd hf List.not_mem_nil
    · rw [other h] at hf ⊢; exact moot_only_at_withdrawal s e f hf
  · intro s e he
    by_cases h : IsStartPoint e
    · rw [at_point h]
      exact ⟨fun _ => rfl, fun f hf => absurd hf List.not_mem_nil⟩
    · rw [other h]
      exact work_point_closes_nothing s e he
  · intro s e he
    rw [hk s e (by rw [he]; decide)]; exact restart_changes_nothing s e he
  · intro s e he ha f hf
    rw [hk s e (by rw [he]; decide)] at ha hf
    rw [hk _ e (by rw [he]; decide)] at hf
    exact refused_again_opens_nothing s e he ha f hf
  · intro s e he f hf
    rw [hk s e (by rw [he]; decide)] at hf; exact settle_start_only_ends s e he f hf
  · intro s e he g hg hend hpos o ho
    rw [hk s e (by rw [he]; decide)] at hg ho
    exact settle_start_leaves_nothing_owed s e he g hg hend hpos o ho
  · intro s e he
    rw [hk s e (by rw [he]; decide)]; exact await_agent_opens_one_start s e he
  · intro s e he hw
    rw [hk s e (by rw [he]; decide)]; exact await_agent_held_changes_nothing s e he hw
  · intro s e he hId
    rw [hk s e (by rw [he]; decide), hk _ e (by rw [he]; decide)]
    exact await_agent_again_changes_nothing s e he hId
  · intro s e he
    rw [hk s e (by rw [he]; decide)]; exact settle_run_end_owes s e he
  · intro s e he
    rw [hk s e (by rw [he]; decide)]; exact await_agent_holds_start s e he
  · intro s e he
    rw [hk s e (by rw [he]; decide)]; exact delivered_closes s e he

/-- `start_point`'s statement, over a step function. -/
def StartPointRule (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventWorkPoint → e.point.kind = "start" →
    (s.lingers = true → stepFn s e = (s, [])) ∧
    (s.lingers = false → StartPass (some e.point) s.agentWaiters.length 0 { s, effects := [], «at» := e.«at» }
      { s := (stepFn s e).1, effects := (stepFn s e).2, «at» := e.«at» })

theorem copy_meets_rule : StartPointRule step := fun s e hk hp => start_point s e hk hp

/-- The case: in `C5Witness.freed`, task `a`'s held start (episode 1) is ready and named by its work point, and the
copy closes it `started` and owes `a`'s implementer. -/
theorem case_facts :
    C5Witness.freed.agentWaiters.length = 1 ∧ StartReady C5Witness.freed 0 ∧
    (step C5Witness.freed C5Witness.startPoint).2.map (·.kind) = [EffectClose, EffectOweTask, EffectOpen] := by
  decide +kernel

/-- `silentPoint` fails it: the starting pass must start the ready start the point names, and so emit its `close`. -/
theorem start_point_refutes : ¬ StartPointRule silentPoint := by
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
  have hout := (hF.2.2.2 (by decide +kernel) (by decide +kernel) (by decide +kernel)).2
  rw [← he] at hout
  simp at hout

/-! ## The axioms check -/

/-- info: 'AccCoreWf.AwaitSilentStartPoint.satisfies_all' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms satisfies_all
/-- info: 'AccCoreWf.AwaitSilentStartPoint.copy_meets_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_meets_rule
/-- info: 'AccCoreWf.AwaitSilentStartPoint.case_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms case_facts
/--
info: 'AccCoreWf.AwaitSilentStartPoint.start_point_refutes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms start_point_refutes

end AccCoreWf.AwaitSilentStartPoint
