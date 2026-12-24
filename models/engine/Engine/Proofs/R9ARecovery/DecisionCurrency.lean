import Engine.Proofs.R9A.EndedFrame
import Engine.Proofs.R9A.WorkerClaimFrame
import Engine.Proofs.R9ARecovery.ActionHistory
import Engine.Proofs.R9ARecovery.DecisionAuthority
import Engine.Proofs.R9ARecovery.IssueFootprint

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

/-- Losing the first claim guard is irreversible: neither the request row,
a competing worker reservation nor an allocated attempt ID is freed for
reuse. This is independent of an actor receiving new authority. -/
theorem workerClaimConflictPersists (r : Runner Original) (n m : Nat) (later : n ≤ m)
    (decision : AuthoredDecision) (blocked : ¬ (world (r.state n)).canClaimWorker decision) :
    ¬ (world (r.state m)).canClaimWorker decision := by
  intro allowed
  apply blocked
  refine ⟨?_, ?_, ?_⟩
  · cases prior : (world (r.state n)).dispatch.work decision.key.issue decision.request with
    | none => rfl
    | some work =>
      have kept := R9A.committedWorkerClaimPersists r n decision.key.issue decision.request work prior m later
      rw [allowed.1] at kept
      cases kept
  · cases prior : (world (r.state n)).daemon.attempts decision.work.worker with
    | none => rfl
    | some attempt =>
      obtain ⟨_, kept, _⟩ := R9A.attemptIdentityPersists r n decision.work.worker attempt prior m later
      rw [allowed.2.1] at kept
      cases kept
  · intro issue request work known
    exact allowed.2.2 issue request work (R9A.committedWorkerClaimPersists r n issue request work known m later)

private def AuthorityWrite (s t : World) : Prop :=
  t.daemon.architectAuthority = s.daemon.architectAuthority ∨
    ∃ id a, a.role = .architect ∧ s.daemon.attempts id = some a ∧ a.phase = .pending ∧
      t.daemon.architectAuthority = put s.daemon.architectAuthority a.key (some id)

private theorem worldAuthorityWrite {s t : World} {part event} (move : Move s part event t) :
    AuthorityWrite s t := by
  cases move <;> try exact Or.inl rfl
  case receiveRunning =>
    expose_names
    by_cases architect : a.role = .architect
    · exact Or.inr ⟨id, a, architect, intent, pending, by simp [architect]⟩
    · exact Or.inl (by simp [architect])

private theorem engineAuthorityWrite {s t : Engine.V7.State} {part event} (move : Engine.V7.Step s part event t) :
    AuthorityWrite s.world t.world := by
  cases move <;> first | exact Or.inl rfl | exact worldAuthorityWrite (by assumption)

private theorem fleetAuthorityWrite {s t : Fleet.State} {part event} (move : Fleet.Step s part event t) :
    AuthorityWrite s.engine.world t.engine.world := by
  cases move <;> try exact Or.inl rfl
  case engine => exact engineAuthorityWrite (by assumption)
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> try exact Or.inl rfl
    case answer =>
      simp only [Fleet.State.applyAdmission, Admission.State.answer]
      split <;> try exact Or.inl rfl
      split <;> try exact Or.inl rfl
      split <;> exact Or.inl rfl
    case worldEvent => exact worldAuthorityWrite (by assumption)
    case external => contradiction
  case work =>
    cases ‹WorkStep _ _ _ _› <;> first
    | exact Or.inl rfl
    | contradiction
    | exact engineAuthorityWrite (by assumption)
    | exact worldAuthorityWrite (by assumption)
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first
    | exact Or.inl rfl
    | contradiction
    | exact engineAuthorityWrite (by assumption)
    | exact worldAuthorityWrite (TerminalCommit.worldMove (by assumption))

private theorem timedAuthorityWrite {s t : TimedFleet.State} {part event} (move : TimedFleet.Step s part event t) :
    AuthorityWrite (NativeDrain.world s) (NativeDrain.world t) :=
  fleetAuthorityWrite (projectsFleet move)

private theorem observedAuthorityWrite {s t : TimedFleet.State} {event}
    (move : AdmissionControls.DispatchObservation s event t) : AuthorityWrite (NativeDrain.world s) (NativeDrain.world t) := by
  cases move <;> exact Or.inl rfl

private theorem readyAuthorityWrite {s : TimedFleet.State} {t : World} {id ticket}
    (move : Move (NativeDrain.world s) .daemon (.receiveRunning id) t) :
    AuthorityWrite (NativeDrain.world s) (NativeDrain.world (NativeTiming.acceptReady s id ticket t)) := by
  have write := worldAuthorityWrite move
  unfold NativeTiming.acceptReady
  split <;> exact write

private theorem finalAuthorityWrite {flag s t f g p event} (move : NativeFinalization.StepWith flag s f p event t g) :
    AuthorityWrite (NativeDrain.world f) (NativeDrain.world g) := by
  cases move <;> try exact Or.inl rfl
  · unfold NativeFinalization.observeOpenFleet
    split <;> exact Or.inl rfl
  · unfold NativeFinalization.recordFleet
    split <;> exact Or.inl rfl

private theorem dutyAuthorityWrite {s t f g z z' p event} (move : NativeDuties.Step s f z p event t g z') :
    AuthorityWrite (NativeDrain.world f) (NativeDrain.world g) := by
  cases move <;> try exact Or.inl rfl
  case delivery => cases ‹NativeDuties.Duty› <;> exact Or.inl rfl
  case finalized =>
    have frame := finalAuthorityWrite (‹NativeFinalization.Step _ _ _ _ _ _›)
    exact frame

private theorem stepAuthorityWrite {s t : RuleRunner.State} {part event} (move : RuleRunner.Step Original s part event t) :
    AuthorityWrite (world s) (world t) := by
  cases move <;> try exact Or.inl rfl
  case fleet => exact timedAuthorityWrite (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedAuthorityWrite (by assumption)
    | exact observedAuthorityWrite (by assumption)
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first | exact Or.inl rfl | exact timedAuthorityWrite (by assumption) | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
    · exact timedAuthorityWrite actual
    · exact observedAuthorityWrite observed
  case acceptReady => exact readyAuthorityWrite (by assumption)
  case recoverReady => exact readyAuthorityWrite (by assumption)
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> simp only [RuleRunner.Rules.afterWorkerClock] <;> exact Or.inl rfl
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact Or.inl rfl
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first
    | exact Or.inl rfl
    | exact timedAuthorityWrite (by assumption)
    | (cases ‹Option Nat› <;> exact Or.inl rfl)
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> first | exact Or.inl rfl | exact dutyAuthorityWrite (by assumption)
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨_, same⟩
    · exact finalAuthorityWrite actual
    · rw [same]; exact Or.inl rfl
  case duties => exact dutyAuthorityWrite (by assumption)
  case finalization => exact finalAuthorityWrite (by assumption)
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedAuthorityWrite (Audit.originalStep (by assumption))
    · exact Or.inl rfl
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *

private theorem authorityWritesAt (r : Runner Original) (n : Nat) :
    AuthorityWrite (world (r.state n)) (world (r.state (n+1))) := by
  cases sender : r.senderEvent n with
  | some action => rw [((r.senderMoveAt n action).mp sender).2.1]; exact Or.inl rfl
  | none =>
    have valid := r.valid n
    rw [sender] at valid
    exact stepAuthorityWrite (by simpa [Runner.policy] using valid.1)

/-- Once a later architect supersedes the author, the author's already
running or ended attempt cannot take a second pending-to-ready edge. -/
theorem supersededAuthorityCannotReturn (r : Runner Original) (n m : Nat) (later : n ≤ m)
    (key : EscalationKey) (id : SessionId) (attempt : Attempt)
    (known : (world (r.state n)).daemon.attempts id = some attempt) (nonpending : attempt.phase ≠ .pending)
    (superseded : (world (r.state n)).daemon.architectAuthority key ≠ some id) :
    (world (r.state m)).daemon.architectAuthority key ≠ some id := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => exact superseded
  | succ k previous =>
    intro returned
    rcases authorityWritesAt r (n+k) with unchanged | ⟨other, a, _, pendingRow, pending, written⟩
    · exact previous ((congrFun unchanged key).symm.trans returned)
    · rw [← Nat.add_assoc, written] at returned
      by_cases sameKey : key = a.key
      · have sameId : other = id := Option.some.inj (by simpa [put, sameKey] using returned)
        subst other
        obtain ⟨current, seen, never⟩ := R9A.nonpendingAttemptNeverPending r n id attempt known nonpending (n+k) (by omega)
        have same := Option.some.inj (seen.symm.trans pendingRow)
        subst a
        exact never pending
      · exact previous (by simpa [put, sameKey] using returned)

#print axioms supersededAuthorityCannotReturn

/-- Within an unchanged mode window, every concrete reason to reject a
durable authored decision stays true. A rejected candidate cannot become
newly ready merely because polling reaches another cut. -/
theorem activeDecisionInvalidityPersists (r : Runner Original) (boot : Boots r)
    (n m id : Nat) (later : n ≤ m) (d : AuthoredDecision) (before after : Issue)
    (authored : (world (r.state n)).agents.decisions id = some d)
    (known : (world (r.state n)).dispatch.issues d.key.issue = some before) (active : before.active)
    (afterKnown : (world (r.state m)).dispatch.issues d.key.issue = some after)
    (mode : after.modeEpoch = before.modeEpoch)
    (invalid : (world (r.state n)).workDecisionInvalid d before) :
    (world (r.state m)).workDecisionInvalid d after := by
  rcases invalid with report | request | actor | epoch | authority | blocked
  · exact Or.inl report
  · exact Or.inr (Or.inl request)
  · obtain ⟨row, found, custody⟩ := currentIssueCustodyPersists r n m d.key.issue later before known active
    have same := Option.some.inj (found.symm.trans afterKnown)
    subst row
    exact Or.inr (Or.inr (Or.inl (by simpa only [custody] using actor)))
  · exact Or.inr (Or.inr (Or.inr (Or.inl (by simpa only [mode] using epoch))))
  · obtain ⟨old, stored, wrong⟩ := authority
    have veto : (world (r.state n)).daemon.architectAuthority d.key ≠ some d.architectAttempt :=
      fun returned => wrong (Option.some.inj (stored.symm.trans returned))
    obtain ⟨origin, born, _, _, _, _, _, _, author⟩ :=
      storedDecisionHasExactAuthoredDebt r boot n id d authored
    obtain ⟨attempt, live, nonpending⟩ :=
      R9A.nonpendingAttemptNeverPending r origin d.architectAttempt ⟨d.key, .architect, .running⟩
        author.2.2.2.2.2.2 (by intro impossible; cases impossible) n (Nat.le_of_lt born)
    have excludes := supersededAuthorityCannotReturn r n m later d.key d.architectAttempt attempt live nonpending veto
    have remembered := authoredDecisionPersists r n m id later d authored
    obtain ⟨stamp, saved⟩ := storedDecisionHasDurableAuthority r boot m id d remembered
    exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨stamp, saved, fun same => excludes (same ▸ saved)⟩))))
  · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (workerClaimConflictPersists r n m later d blocked)))))

#print axioms activeDecisionInvalidityPersists

#print axioms workerClaimConflictPersists

end Engine.V7.Contracts.Proofs.R9ARecovery
