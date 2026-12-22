import Cores.Workflow.C5

/-!
# MootAnyBy: a moot by a word whose cause the step does not emit

`step` here is the copy's `step` with one change: where an `AwaitAgent` hands over a start the state
already holds, so the copy changes nothing (`doc.go`, "AwaitAgent at time t"), this step withdraws
the state's owed tasks as entry superseded. `refutes` shows that `MootOnlyAtWithdrawal` does not hold
of it: the moot names an owed task, but the step emits no owe of that task's place and role, no join
of it, no take-merge and no merge into the issue base, and the event's `agentStart` enters no task.

Until `NoStop` (LEGION 81211bb4, the copy at `57f5eba3`) this fault was planted on the stop path: a
failed step with no step to return to stopped its task and mooted its owed tasks as entry superseded
rather than as task stopped. No step stops a task now, and `Core.TaskStopped` is no cause of any
moot, so the fault moved to a path that changes nothing at all, where no cause can be read into it.
-/

namespace Workflow.Faults.MootAnyBy

open C5Witness

/-- `waiting` (task `a`'s start held for agent `x`), owed task `a`'s implementer step by effect 9. -/
def heldAndOwed : State := owing waiting (owedAt 2 Implementer "i")

def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventAwaitAgent then
    let out := Workflow.step s e
    if out.2.isEmpty then
      let st := mootOwed { s, effects := [], «at» := e.«at» } (fun _ => true) Core.EntrySuperseded
      (st.s, st.effects)
    else out
  else Workflow.step s e

/-- The control: the copy changes nothing where the start is already held, and the fault moots. -/
theorem unchanged :
    Workflow.step heldAndOwed heldAgain = (heldAndOwed, []) ∧
    (step heldAndOwed heldAgain).2.map (·.kind) = [EffectMoot] ∧
    ((step heldAndOwed heldAgain).2.getD 0 default).moot.by_ = Core.EntrySuperseded ∧
    ((step heldAndOwed heldAgain).2.getD 0 default).moot.kind = ObligationStep := by
  decide +kernel

/-- The hand-off enters task `a` only at the place of the start it hands over, never at the place after the owed
task's: so no attestation wait answers for the moot. -/
theorem not_entered_after (o : Owed) (ho : o ∈ heldAndOwed.owed) :
    ¬ C5Frames.EnteredByEvent heldAndOwed heldAgain o.task (o.place + 1) := by
  have hl : heldAndOwed.owed = [owedAt 2 Implementer "i"] := by decide +kernel
  rw [hl, List.mem_singleton] at ho
  subst ho
  have hk : heldAgain.kind = EventAwaitAgent := by decide +kernel
  rintro (⟨h, -⟩ | ⟨h, -⟩ | ⟨h, -⟩ | ⟨-, -, hp, -⟩ | ⟨h, -⟩ | ⟨h, -⟩ | ⟨h, -⟩ | ⟨h, -⟩)
  · rw [hk] at h; exact absurd h (by decide)
  · rw [hk] at h; exact absurd h (by decide)
  · rcases h with h | ⟨h, -⟩ <;> rw [hk] at h <;> exact absurd h (by decide)
  · exact absurd hp (by decide +kernel)
  · rw [hk] at h; exact absurd h (by decide)
  · rw [hk] at h; exact absurd h (by decide)
  · rw [hk] at h; exact absurd h (by decide)
  · rw [hk] at h; exact absurd h (by decide)

theorem refutes : ¬ MootOnlyAtWithdrawal step := by
  intro h
  have hno : ∀ g ∈ (step heldAndOwed heldAgain).2,
      ¬ ((g.kind = EffectOweTask ∨ g.kind = EffectAwaitAgent) ∨ g.kind = EffectJoin ∨
         g.kind = EffectTakeMerge) := by decide +kernel
  have hline : ∀ t ∈ heldAndOwed.tasks, ∀ l ∈ t.line, l.together = false := by decide +kernel
  obtain ⟨-, ⟨o, hoo, -, ⟨-, hcause⟩ | ⟨hb, -⟩ | ⟨hb, -⟩⟩ | ⟨hs, -⟩⟩ :=
    h heldAndOwed heldAgain (by rintro (hk | hk) <;> exact absurd hk (by decide))
      ((step heldAndOwed heldAgain).2.getD 0 default) (by decide +kernel) (by decide +kernel)
  · rcases hcause with ⟨g, hg, hk⟩ | ⟨⟨⟨g, hg, hk, -, -, -⟩, -⟩, -⟩ | ⟨hbase, -⟩ | ⟨hen, -⟩ |
      ⟨g, hg, hk, -⟩ | ⟨t, ht, -, hg, -⟩
    · exact hno g hg ((hk.imp (fun h => h.1) (fun h => h.1)).imp id Or.inl)
    · exact hno g hg (Or.inr (Or.inr hk))
    · obtain ⟨t, ht, -, hps, -⟩ := hbase
      exact (by decide +kernel : ∀ t ∈ heldAndOwed.tasks, t.pullState ≠ PullRequestMerged) t ht hps
    · rcases hoo with hoo | ⟨g, hg, hk, -⟩
      · exact not_entered_after o hoo (C5Frames.entered_of_no_joins hline
          (hen (by unfold C5Frames.DistinctTasks; decide +kernel)))
      · have hks : ∀ g ∈ (step heldAndOwed heldAgain).2, g.kind = EffectMoot := by decide +kernel
        rcases hk with hk | hk <;> rw [hks g hg] at hk <;> exact absurd hk (by decide)
    · exact hno g hg (Or.inl (Or.inr hk))
    · exact Bool.false_ne_true ((grouped_no_joins (memberView t o.place) (hline t ht)).symm.trans hg)
  · exact absurd hb (by decide +kernel)
  · exact absurd hb (by decide +kernel)
  · exact absurd hs (by decide +kernel)

/-- info: 'Workflow.Faults.MootAnyBy.unchanged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unchanged
/-- info: 'Workflow.Faults.MootAnyBy.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.MootAnyBy
