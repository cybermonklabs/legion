import Engine.RuleRunner

namespace Engine.V7.RuleRunner

open Engine.V6

private def drainRunner (merge : OpaqueMerge.State) (drain : NativeDrain.State)
    (fleet : TimedFleet.State) : State :=
  { fleet, merge, mode := OpaqueModeDrain.initial .a2, native := { limits := some {}, drain } }

private theorem liftDrain (merge : OpaqueMerge.State) {s next : NativeDrain.State}
    {f t : TimedFleet.State} {p : Part} {event : NativeDrain.Event} {issue : IssueId}
    (scope : event.cutoverIssue = some issue) (move : NativeDrain.Step s f p event next t) :
    Step {} (drainRunner merge s f) p (.drain event) (drainRunner merge next t) :=
  .drain _ scope move (by simp [drainRunner, State.keepsMode])

/-- The first issue is still draining after the second switches. Both use the
same numeric wait address. The second issue's new obligation keeps deadline 42. -/
theorem twoIssueRunnerDrain (merge : OpaqueMerge.State) :
    ∃ first a b c last : State,
      Step {} first .dispatch (.drain (.fence 0 .a1)) a ∧
      Step {} a .dispatch (.drain (.fence 1 .a1)) b ∧
      Step {} b .dispatch (.drain (.transfer 1 (.wait 42, 7) 8)) c ∧
      Step {} c .dispatch (.drain (.finishSwitch 1 1 .a1)) last ∧
      (last.native.drain.ledger last.fleet 0).phase = .draining .a2 .a1 ∧
      (last.native.drain.rows 0).dispositions (.wait 42, 7) = none ∧
      (last.native.drain.rows 1).dispositions (.wait 42, 7) = some (.transferred (some 42)) ∧
      ∃ owed, last.fleet.fleet.engine.world.dispatch.obligations 8 = some owed ∧
        owed.key.issue = 1 ∧ owed.deadline = 42 := by
  obtain ⟨left, right, transfer, finish, phase, _, untouched, moved, obligation⟩ :=
    NativeDrain.twoIssueInterleave
  have a := liftDrain merge rfl left
  have b := liftDrain merge rfl right
  have c := liftDrain merge rfl transfer
  have d := liftDrain merge rfl finish
  exact ⟨_, _, _, _, _, a, b, c, d, phase, untouched, moved, _, obligation, rfl, rfl⟩

/-- Authorization alone does not end the attempt. The daemon's actual apply
edge terminates it without touching the other issue's running session. -/
theorem pendingRunnerCancellation (merge : OpaqueMerge.State) :
    ∃ first fenced authorized ended : State,
      Step {} first .dispatch (.drain (.fence 0 .a1)) fenced ∧
      Step {} fenced .dispatch (.drain (.authorizeStartCancellation 0 7)) authorized ∧
      Step {} authorized .daemon (.drain (.cancelStart 0 7)) ended ∧
      (∃ ticket, authorized.fleet.pending 7 ticket ∧ ticket.key.issue = 0 ∧
        ended.fleet.fleet.engine.world.daemon.attempts 7 = some ⟨ticket.key, ticket.role, .ended⟩) ∧
      ended.fleet.fleet.engine.world.daemon.attempts 8 = some ⟨⟨1, 0⟩, .architect, .running⟩ := by
  obtain ⟨fence, authorize, cancel, _, _, _, untouched⟩ := NativeDrain.pendingStartCancellationWitness
  obtain ⟨_, _, _, _, ⟨ticket, pending, issue, _, retired⟩, _, _⟩ := cancel.cancelledStartExactly
  exact ⟨_, _, _, _, liftDrain merge rfl fence, liftDrain merge rfl authorize,
    liftDrain merge rfl cancel, ⟨ticket, pending, issue, retired⟩, untouched⟩

end Engine.V7.RuleRunner
