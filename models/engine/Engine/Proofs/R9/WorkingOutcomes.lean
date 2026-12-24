import Engine.Proofs.R9.WakeLedgerFrame
import Engine.Proofs.R9.WakePendingResult
import Engine.Proofs.R9A.ReleasePhase
import Engine.Proofs.R9A.SentPendingProgress
import Engine.Proofs.R9.WakeTicketSettlement
import Engine.Proofs.R9.RunningArchitect

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- The open person wait that stops the daemon from starting a replacement
is the accepted registration, irrespective of the latest intent pointer. -/
theorem unansweredOpenWaitClassifies (r : Runner Original) (boot : Boots r) (n : Nat) (key : EscalationKey)
    (current : (timed (r.state n)).current key) (waiting : (world (r.state n)).openPersonWait key) :
    ∃ ask, RegisteredWait (r.state n) key ask ∧ (world (r.state n)).dispatch.personAnswers ask = none := by
  obtain ⟨id, payload, accepted, committed, belongs, unanswered⟩ := waiting
  exact ⟨id, ⟨payload, committed, belongs, committedAskIsAuthored r boot n id payload committed, accepted, current⟩,
    unanswered⟩

/-- A recorded active release explains exactly those duties it actually
pauses. The actor and continuous active interval come from the real begin. -/
theorem activeReleaseClassifies (r : Runner Original) (boot : Boots r) (n episode : Nat) (key : EscalationKey)
    (active : (fleet (r.state n)).release = .active episode)
    (duty : ArchitectOwed (r.state n) key ∨ (∃ id, WorkerOwed (r.state n) key id) ∨
      ∃ id ticket, ticket.key = key ∧ PendingStart (r.state n) id ticket) : LiveRelease r n key := by
  obtain ⟨m, before, actor, begin, owner, kept⟩ := R9A.activeReleaseHasBegin r boot n episode active
  exact ⟨duty, m, before, episode, actor, begin, active, owner, kept⟩

/-- A raw pending attempt belongs to the same executable ticket used by
settlement service. This bridge introduces no different attempt or due clock. -/
theorem pendingAttemptClassifies (r : Runner Original) (boot : Boots r) (input : InputTrace)
    (n id : Nat) (key : EscalationKey) (role : Role)
    (pending : (world (r.state n)).daemon.attempts id = some ⟨key, role, .pending⟩)
    (settle : ∀ ticket, (timed (r.state n)).pending id ticket → SettlementDue r (project r input) n id ticket →
      ∃ m ≥ n, StartSettled r (project r input) m id ticket) : ExecutableDuty r (project r input) n key := by
  obtain ⟨ticket, exactPending, belongs, exactRole⟩ := pendingAttemptHasTicket r boot n id key role pending
  exact Or.inr (Or.inr (Or.inl ⟨id, ticket, exactPending.1, belongs, exactPending.2.1,
    (by simpa only [belongs] using exactPending.2.2), settle ticket exactPending⟩))

theorem sentPendingAttemptClassifies (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (temporal : Temporal r) (n id : Nat) (key : EscalationKey) (role : Role)
    (pending : (world (r.state n)).daemon.attempts id = some ⟨key, role, .pending⟩)
    (sent : (timed (r.state n)).sent id = some ()) : ExecutableDuty r (project r input) n key := by
  have config : (r.state 0).native.limits = some input.limits := by
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, exactConfig⟩ := causal.1
    exact exactConfig
  apply pendingAttemptClassifies r boot input n id key role pending
  intro ticket still _
  obtain ⟨k, after, _, outcome⟩ :=
    R9A.sentPendingSettlesAtExactCut r input boot causal temporal config n id ticket still sent
  exact ⟨k, after, outcome⟩

theorem exactPendingAttemptClassifies (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (temporal : Temporal r) (n id : Nat) (key : EscalationKey) (role : Role)
    (pending : (world (r.state n)).daemon.attempts id = some ⟨key, role, .pending⟩) :
    ExecutableDuty r (project r input) n key := by
  have config : (r.state 0).native.limits = some input.limits := by
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, exactConfig⟩ := causal.1
    exact exactConfig
  apply pendingAttemptClassifies r boot input n id key role pending
  intro ticket still due
  obtain ⟨k, after, _, outcome⟩ := settlementDueHasExactCut r input boot causal temporal config n id ticket still due
  exact ⟨k, after, outcome⟩

/-- At a current, admitted native cut, the daemon either owes an architect,
has a precisely identified running or pending architect, or is waiting on
the actual accepted unanswered ask. -/
theorem nativeAdmittedArchitectCases (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (temporal : Temporal r) (n : Nat) (key : EscalationKey)
    (current : (timed (r.state n)).current key) (admitted : (fleet (r.state n)).hasAdmittedSlot key)
    (owns : RuleRunner.nativeDeciderOwns (r.state n).native.drain (timed (r.state n)) key) :
    (∃ ask, RegisteredWait (r.state n) key ask ∧ (world (r.state n)).dispatch.personAnswers ask = none) ∨
    ArchitectOwed (r.state n) key ∨ ExecutableDuty r (project r input) n key ∨
      ∃ reader, (world (r.state n)).currentArchitect key reader := by
  by_cases waiting : (world (r.state n)).openPersonWait key
  · exact Or.inl (unansweredOpenWaitClassifies r boot n key current waiting)
  by_cases live : LiveOrReplacing (world (r.state n)) key
  · obtain ⟨id, attempt, found, belongs, role, phase | phase⟩ := live
    · have same : attempt = ⟨key, .architect, .running⟩ := by cases attempt; simp_all
      subst attempt
      have config : (r.state 0).native.limits = some input.limits := by
        obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, exactConfig⟩ := causal.1
        exact exactConfig
      exact Or.inr (Or.inr (Or.inr ⟨id,
        runningArchitectBearsAuthority r input boot input.limits config n id key found⟩))
    · have same : attempt = ⟨key, .architect, .pending⟩ := by cases attempt; simp_all
      subst attempt
      exact Or.inr (Or.inr (Or.inl (exactPendingAttemptClassifies r input boot causal temporal n id key .architect found)))
  · obtain ⟨row, known, same, active⟩ := current
    obtain ⟨res, occupied, belongs, grant⟩ := admitted
    exact Or.inr (Or.inl ⟨⟨row, res, occupied, belongs, known, same.symm, active, waiting, grant⟩, live, owns⟩)

#print axioms nativeAdmittedArchitectCases

#print axioms exactPendingAttemptClassifies
#print axioms sentPendingAttemptClassifies
#print axioms unansweredOpenWaitClassifies
#print axioms activeReleaseClassifies
#print axioms pendingAttemptClassifies

end Engine.V7.Contracts.Proofs.R9
