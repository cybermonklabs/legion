import Cores.Workflow.Proofs
import Cores.Acceptance.Workflow.Transport

/-!
# Two more moves that forget another task's held start: past the last place, and into a held retro

The same defect as `AwaitAcceptForgets`, at the two other outcomes of a move on that state no agent waits:
`AdvancesFrom`'s move past the last place (`Proofs.lean:705-707`) and `Entry`'s retro hold (`Proofs.lean:571-576`).
doc.go:109-110: "The runner keeps a core-owned await_agent until its Close or Moot".

In both, task `a` waits at reviewing for its reviewer, whom task `b` holds, under a held start, and `b`'s reviewer's
row approves the pull request's head; `b`'s reviewer's valid passing report moves `b` on as the copy does, and the
planted step then empties `agentWaiters`, emitting no moot. Each satisfies `ValidReportAdvances` and every statement
of `Transport.AllC5`; after the copy's step `a`'s held start starts at its work point, after the planted step it does
not.

1. `doneForgets`: `b`'s line is its reviewer's step alone, so the move makes `b` done.
2. `retroForgets`: `b`'s line is its reviewer's step then its retro, and an issue beneath the issue still has work
   (`Beneath`, the first hold on the issue's acceptance, `SIGNOFF_CHILD_IN_WORKFLOW`), so the move holds `b` before
   its retro, held for its children.
-/

namespace AccCoreWf.AwaitMoveForgets

open Workflow Workflow.Witness

def rb : Report := { reviewer with key := "Reviewer-b", task := "b" }
def e0 : Event := NewReport 300 rb

/-- The work point of `a`'s held start, after `b`'s report. -/
def startPointA : Event := NewWorkPoint 400 "start" "L-7/a/4/reviewer/agent-wait" 1

/-- `busy` after `a`'s tester's pass, with `b`'s reviewer's row approving the head. -/
def approvedAfter (busy : State) : State :=
  { (step busy (NewReport 200 (tester VerdictPass))).1 with
    rows := (step busy (NewReport 200 (tester VerdictPass))).1.rows ++
      [{ (default : Row) with task := "b", place := 1, role := Reviewer, decision := approved }] }

/-! ## 1. Past the last place -/

def sDone : State := approvedAfter busyReview

def doneForgets (s : State) (e : Event) : State × List Effect :=
  if s = sDone ∧ e = e0 then ({ (step s e).1 with agentWaiters := [] }, (step s e).2) else step s e

theorem done_other {s : State} {e : Event} (h : ¬ (s = sDone ∧ e = e0)) : doneForgets s e = step s e := by
  simp only [doneForgets, h, ↓reduceIte]

/-- The case: the report is valid and passes on a plan that does not attest and spends its key; `b` is done; the copy
keeps `a`'s held start. -/
theorem done_facts : Valid sDone rb ∧ Passing sDone 300 rb ∧ sDone.attests = false ∧
    (step sDone e0).1.applied ≠ sDone.applied ∧ sDone.agentWaiters.map (·.task) = ["a"] ∧
    (step sDone e0).1.agentWaiters = sDone.agentWaiters ∧ ((step sDone e0).1.tasks.getD 1 default).state = TaskDone ∧
    (step sDone e0).2.all (·.kind != EffectMoot) = true := by
  decide +kernel

theorem done_satisfies_report : ValidReportAdvances doneForgets := by
  intro s t r
  by_cases h : s = sDone ∧ NewReport t r = e0
  · obtain ⟨hs, he⟩ := h
    have ht : t = 300 := congrArg Event.at he
    have hr : r = rb := congrArg Event.report he
    subst hs ht hr
    have hc := valid_report_advances sDone 300 rb
    have hb : doneForgets sDone (NewReport 300 rb) =
        ({ (step sDone e0).1 with agentWaiters := [] }, (step sDone e0).2) := by
      simp only [doneForgets, e0, and_self, ↓reduceIte]
    unfold ValidReportAdvancesAt at hc ⊢
    rw [hb]
    obtain ⟨c1, c2, c3, c4, c5, c6, c7, c8, c9, c10, c11, c12, c13, c14, c15, c16, c17, c18, c19, c20, c21, c22,
      c23, c24, c25, c26, c27, c28, c29, c30, c31, c32, c33, c34, c35, c36⟩ := hc
    refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
      ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
    all_goals first
      | exact fun h => absurd h (by decide +kernel)
      | exact fun _ h => absurd h (by decide +kernel)
      | exact fun _ _ h => absurd h (by decide +kernel)
      | exact fun _ _ _ h => absurd h (by decide +kernel)
      | skip
    · intro hv hst
      refine ⟨fun ha => ?_, fun ha => absurd ha (by decide)⟩
      obtain ⟨hT, hA⟩ := (c13 hv hst).1 ha
      refine ⟨hT, ?_⟩
      unfold Advances AdvancesFrom at hA ⊢
      dsimp only at hA ⊢
      obtain ⟨a1, -, -⟩ := hA
      exact ⟨a1, fun h => (h (by decide +kernel)).elim, fun h => (h (by decide +kernel)).elim⟩
    · exact c23
  · have heq : doneForgets s (NewReport t r) = step s (NewReport t r) := done_other h
    have hc := valid_report_advances s t r
    unfold ValidReportAdvancesAt at hc ⊢
    rw [heq]
    exact hc

theorem done_satisfies_c5 : AccWf.Transport.AllC5 doneForgets := by
  refine AccWf.Transport.c5_of_report_state doneForgets (fun s e hk => done_other fun h => hk (by rw [h.2]; rfl))
    (fun s e => ?_) (fun s e => ?_) (fun s e ha => done_other fun h => ?_)
  · by_cases h : s = sDone ∧ e = e0
    · simp only [doneForgets, h, and_self, ↓reduceIte]
    · rw [done_other h]
  · by_cases h : s = sDone ∧ e = e0
    · simp only [doneForgets, h, and_self, ↓reduceIte]
    · rw [done_other h]
  · obtain ⟨rfl, rfl⟩ := h
    exact done_facts.2.2.2.1 ha

theorem done_held_start_lost :
    (step (step sDone e0).1 startPointA).2.any
      (fun f => f.kind == EffectClose && f.close.kind == "start" && f.close.outcome == Core.Started) = true ∧
    (step (step sDone e0).1 startPointA).2.any (fun f => f.kind == EffectOweTask) = true ∧
    step (doneForgets sDone e0).1 startPointA = ((doneForgets sDone e0).1, []) := by
  decide +kernel

/-! ## 2. Into a held retro -/

def busyRetro : State :=
  { at_ 3 with
    beneath := ["L-9"],
    tasks := (at_ 3).tasks ++
      [{ (default : Task) with
          id := "b", «at» := 1, state := TaskRunning,
          line := [stepOf Reviewing Reviewer "v", stepOf Retro Implementer "j"] }] }

def sRetro : State := approvedAfter busyRetro

def retroForgets (s : State) (e : Event) : State × List Effect :=
  if s = sRetro ∧ e = e0 then ({ (step s e).1 with agentWaiters := [] }, (step s e).2) else step s e

theorem retro_other {s : State} {e : Event} (h : ¬ (s = sRetro ∧ e = e0)) : retroForgets s e = step s e := by
  simp only [retroForgets, h, ↓reduceIte]

/-- The case: the report is valid and passes on a plan that does not attest and spends its key; `b` stands held for
its children at its retro (place 2); the copy keeps `a`'s held start. -/
theorem retro_facts : Valid sRetro rb ∧ Passing sRetro 300 rb ∧ sRetro.attests = false ∧
    (step sRetro e0).1.applied ≠ sRetro.applied ∧ sRetro.agentWaiters.map (·.task) = ["a"] ∧
    (step sRetro e0).1.agentWaiters = sRetro.agentWaiters ∧
    ((step sRetro e0).1.tasks.getD 1 default).state = TaskHeldForChildren ∧
    ((step sRetro e0).1.tasks.getD 1 default).«at» = 2 ∧
    (step sRetro e0).2.all (·.kind != EffectMoot) = true := by
  decide +kernel

theorem retro_satisfies_report : ValidReportAdvances retroForgets := by
  intro s t r
  by_cases h : s = sRetro ∧ NewReport t r = e0
  · obtain ⟨hs, he⟩ := h
    have ht : t = 300 := congrArg Event.at he
    have hr : r = rb := congrArg Event.report he
    subst hs ht hr
    have hc := valid_report_advances sRetro 300 rb
    have hb : retroForgets sRetro (NewReport 300 rb) =
        ({ (step sRetro e0).1 with agentWaiters := [] }, (step sRetro e0).2) := by
      simp only [retroForgets, e0, and_self, ↓reduceIte]
    unfold ValidReportAdvancesAt at hc ⊢
    rw [hb]
    obtain ⟨c1, c2, c3, c4, c5, c6, c7, c8, c9, c10, c11, c12, c13, c14, c15, c16, c17, c18, c19, c20, c21, c22,
      c23, c24, c25, c26, c27, c28, c29, c30, c31, c32, c33, c34, c35, c36⟩ := hc
    refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
      ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
    all_goals first
      | exact fun h => absurd h (by decide +kernel)
      | exact fun _ h => absurd h (by decide +kernel)
      | exact fun _ _ h => absurd h (by decide +kernel)
      | exact fun _ _ _ h => absurd h (by decide +kernel)
      | skip
    · intro hv hst
      refine ⟨fun ha => ?_, fun ha => absurd ha (by decide)⟩
      obtain ⟨hT, hA⟩ := (c13 hv hst).1 ha
      refine ⟨hT, ?_⟩
      unfold Advances AdvancesFrom EntersFrom Entry at hA ⊢
      dsimp only at hA ⊢
      obtain ⟨-, -, a3⟩ := hA
      refine ⟨fun h => absurd h (by decide +kernel), fun _ h => absurd h (by decide +kernel), fun hn hl => ?_⟩
      obtain ⟨e1, -, -, -, -, -, -⟩ := a3 hn hl
      exact ⟨e1, fun h => absurd h (by decide +kernel), fun h => absurd h (by decide +kernel),
        fun h => absurd h (by decide +kernel), fun h => absurd h (by decide +kernel),
        fun h => absurd h (by decide +kernel), fun h => absurd h (by decide +kernel)⟩
    · exact c23
  · have heq : retroForgets s (NewReport t r) = step s (NewReport t r) := retro_other h
    have hc := valid_report_advances s t r
    unfold ValidReportAdvancesAt at hc ⊢
    rw [heq]
    exact hc

theorem retro_satisfies_c5 : AccWf.Transport.AllC5 retroForgets := by
  refine AccWf.Transport.c5_of_report_state retroForgets (fun s e hk => retro_other fun h => hk (by rw [h.2]; rfl))
    (fun s e => ?_) (fun s e => ?_) (fun s e ha => retro_other fun h => ?_)
  · by_cases h : s = sRetro ∧ e = e0
    · simp only [retroForgets, h, and_self, ↓reduceIte]
    · rw [retro_other h]
  · by_cases h : s = sRetro ∧ e = e0
    · simp only [retroForgets, h, and_self, ↓reduceIte]
    · rw [retro_other h]
  · obtain ⟨rfl, rfl⟩ := h
    exact retro_facts.2.2.2.1 ha

theorem retro_held_start_lost :
    (step (step sRetro e0).1 startPointA).2.any
      (fun f => f.kind == EffectClose && f.close.kind == "start" && f.close.outcome == Core.Started) = true ∧
    (step (step sRetro e0).1 startPointA).2.any (fun f => f.kind == EffectOweTask) = true ∧
    step (retroForgets sRetro e0).1 startPointA = ((retroForgets sRetro e0).1, []) := by
  decide +kernel

/-! ## The axioms check -/

/-- info: 'AccCoreWf.AwaitMoveForgets.done_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms done_facts
/-- info: 'AccCoreWf.AwaitMoveForgets.done_satisfies_report' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms done_satisfies_report
/-- info: 'AccCoreWf.AwaitMoveForgets.done_satisfies_c5' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms done_satisfies_c5
/-- info: 'AccCoreWf.AwaitMoveForgets.done_held_start_lost' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms done_held_start_lost
/-- info: 'AccCoreWf.AwaitMoveForgets.retro_facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms retro_facts
/--
info: 'AccCoreWf.AwaitMoveForgets.retro_satisfies_report' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms retro_satisfies_report
/-- info: 'AccCoreWf.AwaitMoveForgets.retro_satisfies_c5' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms retro_satisfies_c5
/--
info: 'AccCoreWf.AwaitMoveForgets.retro_held_start_lost' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms retro_held_start_lost

end AccCoreWf.AwaitMoveForgets
