import Cores.Daemon.Faults.WorkflowStart

/-!
# Acceptance evidence (Sol's B3 class): `close_only_at_outcome` lets a held start end "started" while its agent is busy

The statements over the composed step read the core's answer through `answer`, which is the
copy's own `Workflow.step` (`WorkflowProofs.lean:66-110`). An entry leaves the table exactly when
the copy's core ends it (`WorkflowKept`, `EndedByCore`), so those statements tie the route to the
copy, not to R7: R7's "the obligation closes at one of its work outcomes" is stated for the
workflow kinds only by step-workflow's `Workflow.close_only_at_outcome` (`C5.lean:4012`,
`CloseOnlyAtOutcome`, `StartCloseOK`, `C5.lean:130-142`).

For a held start, workflow `doc.go:308-310` gives the outcome: "a held start's wait ended in
'started' when its agent became free and its entry was raised". `StartCloseOK` asks only that the
Close names an open start and comes at an agent-available fact of the state's generation, or at the
start's own work point. The agent-available event names no agent (`Types.lean:526-528`,
`NewAgentAvailable at generation`).

`closeAll` is the copy's core, except that at an agent-available fact of the state's generation it
also closes every held start "started", whether or not its agent is free. It satisfies
`CloseOnlyAtOutcome` (`closeAll_close_only_at_outcome`). On the busy run of
`Faults/WorkflowStart.lean` (task `a`'s testing start waits for `shared-tester`, which still runs
task `b`), the copy answers nothing at that fact and `closeAll` closes the start (`closeAll_control`);
through the table that Close ends the start's entry (`closeAll_ends_entry`) while the core still
holds the start and owes no task, so no obligation of `a`'s testing step remains and nobody is told.
No statement of step-daemon can reject `closeAll`, since each reads the copy's core. The
step-workflow statement that should is `Workflow.agent_available` (`Proofs.lean:8230-8234`), whose
`StartPass` passes over a held start whose agent is not free (`Proofs.lean:874-879`); this module
does not prove that rejection (a hypothesis from reading).
-/

namespace AccCore.StartCloseUntied

open Daemon Core Workflow Daemon.Faults.WorkflowStart

/-- The `started` Close of the held start `w` of `s`. -/
def closeOf (s : State) (w : AgentWaiter) : Effect :=
  { (default : Effect) with
    kind := EffectClose,
    close := { kind := "start", subject := startSubject s.issue w.task w.place w.role,
               episode := w.episode, outcome := Core.Started } }

def heldCloses (s : State) : List Effect :=
  s.agentWaiters.filterMap fun w => if w.episode ≠ 0 then some (closeOf s w) else none

/-- The copy's core, and at an agent-available fact of the state's generation a `started` Close of
every held start. -/
def closeAll (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventAgentAvailable ∧ e.agentGeneration = s.generation then
    ((Workflow.step s e).1, (Workflow.step s e).2 ++ heldCloses s)
  else Workflow.step s e

theorem mem_heldCloses {s : State} {f : Effect} (h : f ∈ heldCloses s) :
    ∃ w ∈ s.agentWaiters, w.episode ≠ 0 ∧ f = closeOf s w := by
  simp only [heldCloses, List.mem_filterMap] at h
  obtain ⟨w, hw, hf⟩ := h
  by_cases h0 : w.episode = 0
  · simp [h0] at hf
  · rw [if_pos h0] at hf
    exact ⟨w, hw, h0, (Option.some.inj hf).symm⟩

theorem closeAll_close_only_at_outcome : CloseOnlyAtOutcome closeAll := by
  intro s e f hf hk
  unfold closeAll at hf ⊢
  split
  · rename_i he
    simp only [he, and_self, ↓reduceIte] at hf
    rcases List.mem_append.mp hf with hf | hf
    · exact CloseOK.mono (fun g hg => List.mem_append_left _ hg) (close_only_at_outcome s e f hf hk)
    · obtain ⟨w, hw, h0, rfl⟩ := mem_heldCloses hf
      exact Or.inr ⟨rfl, rfl, w, ⟨h0, Or.inl hw, rfl, rfl⟩, Or.inl ⟨he.1, he.2⟩⟩
  · rename_i he
    simp only [he, ↓reduceIte] at hf
    exact close_only_at_outcome s e f hf hk

/-- The busy run's issue after `a`'s implementer report: the start of `a`'s testing step is held
for `shared-tester`, which still runs task `b`. -/
def busySt : State := ((stepWorkflow defaultLimits initial implemented).1.issues.headD default)

/-- An agent-available fact of the issue's generation. -/
def available : Event := NewAgentAvailable 5500 3

/-- Control: the start is held and its agent runs `b`; the copy answers nothing at the fact;
`closeAll` closes the start `started`. -/
theorem closeAll_control :
    busySt.agentWaiters.map (fun w => (w.episode, w.task, w.place, w.role)) = [(4, "a", 2, "tester")] ∧
    busySt.runningAgents.map (fun a => (a.task, a.claimAgent)) = [("b", "shared-tester")] ∧
    (Workflow.step busySt available).2 = [] ∧
    (closeAll busySt available).2.map (fun f => (f.kind, closeID f.close, f.close.outcome)) =
      [(EffectClose, ref, Core.Started)] := by
  decide +kernel

/-- Through the table, that Close ends the start's entry; the copy keeps it. -/
theorem closeAll_ends_entry :
    (find? ref (stepWorkflow defaultLimits initial implemented).1.table.entries).isSome = true ∧
    find? ref (stepTable defaultLimits (stepWorkflow defaultLimits initial implemented).1.table
      (closeEvent 5500 { kind := "start", subject := ref.subject, episode := 4,
                         outcome := Core.Started })).1.entries = none := by
  decide +kernel

/-- info: 'AccCore.StartCloseUntied.closeAll_close_only_at_outcome' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms closeAll_close_only_at_outcome
/-- info: 'AccCore.StartCloseUntied.closeAll_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms closeAll_control
/-- info: 'AccCore.StartCloseUntied.closeAll_ends_entry' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms closeAll_ends_entry

end AccCore.StartCloseUntied
