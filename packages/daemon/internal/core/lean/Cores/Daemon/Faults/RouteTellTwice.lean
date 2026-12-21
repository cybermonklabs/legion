import Cores.Daemon.WorkflowOnce

/-!
Planted fault: the route answers each `owner_notice` twice in the same step, so the owner is told
twice by one owner check (`table.go:23-25`: "tells its owner, once"). Every effect it answers is one
the copy answers, so it meets `workflow_owner_told_at_check`, whose clauses read whether a notice is
answered, not how often. `workflow_acts_once` refutes it by its per-step clause: at the implementer's
obligation's work point it answers two owner notices.
-/

namespace Daemon.Faults.RouteTellTwice

open Daemon Daemon.WorkflowWitness

def tellTwice (l : Limits) (s : WorkflowState) (e : WorkflowEvent) : WorkflowState × List WorkflowEffect :=
  ((stepWorkflow l s e).1, (stepWorkflow l s e).2.flatMap fun f =>
    if f.part = partTable ∧ f.table.kind = "owner_notice" then [f, f] else [f])

theorem mem_tellTwice {l : Limits} {s : WorkflowState} {e : WorkflowEvent} {f : WorkflowEffect} :
    f ∈ (tellTwice l s e).2 ↔ f ∈ (stepWorkflow l s e).2 := by
  simp only [tellTwice, List.mem_flatMap]
  constructor
  · rintro ⟨g, hg, hf⟩
    split at hf
    · simp only [List.mem_cons, List.not_mem_nil, or_false, or_self] at hf
      subst hf; exact hg
    · simp only [List.mem_singleton] at hf
      subst hf; exact hg
  · intro hf
    refine ⟨f, hf, ?_⟩
    split <;> simp

/-- `tellTwice` meets `workflow_owner_told_at_check`'s statement. -/
theorem tell_twice_owner_told : WorkflowOwnerTold tellTwice := by
  intro l s e hinv
  obtain ⟨o1, o2⟩ := workflow_owner_told_at_check l s e hinv
  refine ⟨fun x hp hk hpw hx hn hat hdue htold => ?_, fun f hf => o2 f (mem_tellTwice.mp hf)⟩
  rw [← o1 x hp hk hpw hx hn hat hdue htold]
  simp only [mem_tellTwice]

/-- Control: at the implementer's obligation's work point the copy answers one owner notice and
`tellTwice` two. -/
theorem tell_twice_control :
    ((stepWorkflow defaultLimits delivering workDue).2.filter (isAct "owner_notice")).length = 1 ∧
    ((tellTwice defaultLimits delivering workDue).2.filter (isAct "owner_notice")).length = 2 := by
  decide

theorem tell_twice_breaks_workflow_acts_once : ¬ WorkflowActsOnce tellTwice := by
  intro h
  have := h.1 defaultLimits delivering workDue "owner_notice" (Or.inl rfl)
  rw [tell_twice_control.2] at this
  exact absurd this (by decide)

/-- info: 'Daemon.Faults.RouteTellTwice.tell_twice_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms tell_twice_control
/--
info: 'Daemon.Faults.RouteTellTwice.tell_twice_breaks_workflow_acts_once' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms tell_twice_breaks_workflow_acts_once
/-- info: 'Daemon.Faults.RouteTellTwice.tell_twice_owner_told' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms tell_twice_owner_told

end Daemon.Faults.RouteTellTwice
