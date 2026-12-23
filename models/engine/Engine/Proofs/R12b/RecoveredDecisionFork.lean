import Engine.Contracts

namespace Engine.V7.Proofs.R12b.RecoveredDecision

open Engine.V6 Contracts TimedFleet

private def answer (id : Nat) : TimedFleet.Event := .base (.work (.answer id))

/-- Use the canonical successful handler; neither refusal nor cached replay
can stand in for the decision/intent fork. -/
private theorem lawfulCommit (s : TimedFleet.State) (w : DecisionIntentProbe)
    (pending : Audit.PendingRecoveryDecision s.fleet w.transport w.obligation w.decision)
    (ready : (DispatchDuty.commit w.obligation w.decision).effect.ready s.fleet.engine.world) :
    ∃ t, TimedFleet.Step s .dispatch (answer w.transport) t ∧
      t.fleet.workReplies w.transport = some .committed ∧
      t.fleet.engine.world.dispatch.decided w.obligation = some w.decision.work ∧
      t.fleet.engine.world.dispatch.work w.decision.key.issue w.decision.request = some w.decision.work := by
  let d := w.decision
  let before := s.fleet.engine.world
  obtain ⟨owed, row, work, found, answers, current, authored, authority, undecided, writes⟩ := ready
  let applied := { before with dispatch := { before.dispatch with
    decided := put before.dispatch.decided w.obligation (some d.work)
    work := fun issue => if issue = owed.key.issue then work else before.dispatch.work issue } }
  have commit : Move before .dispatch (.workCommitted w.obligation d) applied :=
    .commitWork before w.obligation d owed row work found answers (by rwa [answers]) authored authority undecided
      (by rwa [answers])
  let response : WorkState := { s.fleet.work with
    engine := { s.fleet.engine with world := applied }
    replies := put s.fleet.workReplies w.transport (some .committed) }
  let t := s.afterBase (.work (.answer w.transport)) (s.fleet.applyWork response)
  have valid : TimedFleet.Step s .dispatch (answer w.transport) t :=
    .base _ _ _ _ (.work _ _ _ _ (.execute _ w.transport _ applied pending.queued pending.unanswered commit) trivial)
      trivial trivial
  have result : t.fleet = s.fleet.applyWork response := afterBaseFleet _ _ _
  refine ⟨t, valid, ?_, ?_, ?_⟩
  · rw [result]
    change put s.fleet.workReplies w.transport (some .committed) w.transport = _
    simp [put]
  · rw [result]
    change put before.dispatch.decided w.obligation (some d.work) w.obligation = some d.work
    simp [put]
  · rw [result]
    have atRow : before.dispatch.work d.key.issue d.request = none := pending.freshWork
    change (if d.key.issue = owed.key.issue then work else before.dispatch.work d.key.issue) d.request = some d.work
    rw [ite_eq_left (congrArg EscalationKey.issue answers.symm)]
    unfold V3.writeWork at writes
    rw [atRow] at writes
    split at writes
    · have stored := Option.some.inj writes
      subst work
      simp [put, d]
    · cases writes

/-- On the same authorized answer, one mutant omits the whole work decision;
the other keeps its committed reply and decision while omitting only the
worker intent. Both require the exact record selected by the earlier reboot. -/
theorem pairedDecisionFaultEdges (s : TimedFleet.State) (w : DecisionIntentProbe)
    (pending : Audit.PendingRecoveryDecision s.fleet w.transport w.obligation w.decision)
    (ready : (DispatchDuty.commit w.obligation w.decision).effect.ready s.fleet.engine.world)
    (snapshot : Fleet.State) (observed : s.recoverySnapshot = some snapshot)
    (atReboot : Audit.PendingRecoveryDecision snapshot w.transport w.obligation w.decision)
    (sameClock : snapshot.engine.world.dispatch.obligations w.obligation =
      s.fleet.engine.world.dispatch.obligations w.obligation) :
    ∃ original split,
      Audit.MoveWith .original s .dispatch (answer w.transport) original ∧
      Audit.MoveWith (.dropsRecoveredDecision w.transport) s .dispatch (answer w.transport) s ∧
      Audit.MoveWith (.splitsRecoveredDecision w.transport) s .dispatch (answer w.transport) split ∧
      original.fleet.workReplies w.transport = some .committed ∧
      split.fleet.workReplies w.transport = some .committed ∧
      original.fleet.engine.world.dispatch.decided w.obligation = some w.decision.work ∧
      split.fleet.engine.world.dispatch.decided w.obligation = some w.decision.work ∧
      original.fleet.engine.world.dispatch.work w.decision.key.issue w.decision.request = some w.decision.work ∧
      split.fleet.engine.world.dispatch.work w.decision.key.issue w.decision.request = none := by
  obtain ⟨t, actual, reply, decided, intent⟩ := lawfulCommit s w pending ready
  obtain ⟨sameReply, sameDecision, omitted, _⟩ := Audit.omitWorkIntentExact s t w.decision
  exact ⟨t, Audit.omitWorkIntent s t w.decision, .native actual,
    .dropsRecoveredDecision s t _ _ _ rfl snapshot observed atReboot pending sameClock actual reply decided,
    .splitsRecoveredDecision s t _ _ _ rfl snapshot observed atReboot pending sameClock actual reply decided intent,
    reply, (congrFun sameReply _).trans reply, decided, (congrFun sameDecision _).trans decided,
    intent, omitted.trans pending.freshWork⟩

/-- The receipt fault keeps the exact authorized terminal intent pending,
without claiming completion or substituting a refusal. -/
theorem pairedTerminalReceiptEdges (s : TimedFleet.State) (id : Nat) (req : TerminalRequest)
    (queued : s.fleet.finalRequests id = some req) (pending : s.fleet.finalReplies id = none)
    (ready : req.ready s.fleet.engine.world)
    (snapshot : Fleet.State) (observed : s.recoverySnapshot = some snapshot)
    (saved : snapshot.finalRequests id = some req) (noSaved : snapshot.finalReplies id = none) :
    ∃ t, Audit.MoveWith .original s .dispatch (.base (.terminal (.answer id))) t ∧
      Audit.MoveWith (.dropsRecoveredTerminalReceipt id) s .dispatch (.base (.terminal (.answer id))) s ∧
      t.fleet.finalReplies id = some .committed ∧
      NativeDuties.TerminalEffect req t.fleet.engine.world := by
  obtain ⟨after, commit⟩ := readyTerminalCommit req s.fleet.engine.world ready
  let response : TerminalState := { s.fleet.terminal with
    engine := { s.fleet.engine with world := after }
    replies := put s.fleet.finalReplies id (some .committed) }
  let t := s.afterBase (.terminal (.answer id)) (s.fleet.applyTerminal response)
  have actual : TimedFleet.Step s .dispatch (.base (.terminal (.answer id))) t :=
    .base _ _ _ _ (.terminal _ _ _ _
      (.accept _ id req after queued pending commit) trivial) trivial trivial
  have result : t.fleet = s.fleet.applyTerminal response := afterBaseFleet _ _ _
  have wrote : t.fleet.finalReplies id = some .committed := by
    rw [result]
    change put s.fleet.finalReplies id (some .committed) id = _
    simp [put]
  exact ⟨t, .native actual,
    .dropsRecoveredTerminalReceipt s t id req rfl snapshot observed saved noSaved queued pending actual wrote,
    wrote, by rw [result]; exact NativeDuties.terminalEffectOfCommit commit⟩

#print axioms pairedTerminalReceiptEdges

#print axioms pairedDecisionFaultEdges

end Engine.V7.Proofs.R12b.RecoveredDecision
