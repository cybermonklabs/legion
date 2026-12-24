import Engine.Proofs.R9BDrain.PendingAtCutover
import Engine.Proofs.R9BSilent.AbortRetirement
import Engine.Proofs.R9.RunningArchitect
import Engine.Proofs.R9.WakePendingResult
import Engine.Proofs.Outbox.QueueEpoch
import Engine.Proofs.Outbox.DrainAlignment
import Engine.Proofs.R9A.AuthoredStart

namespace Engine.V7.Contracts.Proofs.R9BDrain

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

/-- A covered abort cannot install an old pending ticket. If a running
architect remains, its exact start predates the restored generation. -/
theorem actualAbortRestoresIdleOrStaleReader (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (limits : Limits) (config : ∀ j, (r.state j).native.limits = some limits)
    (m generation : Nat) (key : EscalationKey) (target : Mode)
    (abort : CutoverConclusion r m key.issue generation .a2 target true)
    (current : (timed (r.state m)).current key) (installedCurrent : (timed (r.state (m+1))).current key)
    (admitted : (fleet (r.state (m+1))).hasAdmittedSlot key)
    (notWaiting : ¬ (world (r.state (m+1))).openPersonWait key) :
    ArchitectOwed (r.state (m+1)) key ∨
      ∃ id stamp ticket, (world (r.state (m+1))).currentArchitect key id ∧
        (timed (r.state (m+1))).starts id = some ticket ∧ ticket.key = key ∧ ticket.role = .architect ∧
        ((r.state (m+1)).native.drain.rows key.issue).effects (.start, id) = some ⟨id, .start, .a2, stamp⟩ ∧
        stamp < generation+1 := by
  have owns := R9BSilent.actualAbortRestoresNativeOwnership r m generation key target limits (config m) current abort
  classical
  by_cases live : LiveOrReplacing (world (r.state (m+1))) key
  · obtain ⟨id, attempt, found, sameKey, role, phase⟩ := live
    obtain ⟨ticket, known, ticketKey, ticketRole⟩ := R9A.attemptTicketMatches r boot (m+1) id attempt found
    have exactKey := ticketKey.trans sameKey
    have architect := ticketRole.trans role
    rcases phase with running | pending
    · have exactRow : (world (r.state (m+1))).daemon.attempts id = some ⟨key, .architect, .running⟩ := by
        cases attempt
        simp_all
      have reader := R9.runningArchitectBearsAuthority r input boot limits (config 0) (m+1) id key exactRow
      obtain ⟨launch, before, written⟩ := R9A.startTicketOrigin r boot (m+1) id ticket known
      have submitted := R9A.writtenStartWasSubmitted r (project r input) limits (config 0) launch id ticket written
      have offered : OfferedStart r (project r input) launch ticket.key := by
        rcases submitted.2 with ⟨_, offer⟩ | ⟨worker, _⟩
        · exact offer
        · cases architect.symm.trans worker
      have earlier : launch < m := by
        apply Classical.byContradiction
        intro bad
        have exactLaunch : launch = m := by omega
        subst launch
        have noLaunch : timedEvent (r.event m) = none := by
          rcases abort.2.1 with label | ⟨_, label⟩ <;> rw [label] <;> rfl
        rcases R9A.startWrittenHasLabel r m id ticket written with event | event
        all_goals
          change timedEvent (r.event m) = some _ at event
          rw [noLaunch] at event
          cases event
      obtain ⟨row, saved, effect⟩ := Ownership.writtenStartHasStamp r launch id ticket (by rw [config]; rfl) written
        (R9A.startWrittenHasLabel r launch id ticket written)
      obtain ⟨now, native, _, stepless, _, _⟩ := offered.1.2.2
      have same := Option.some.inj (native.symm.trans saved)
      subst now
      have a2 : NativeDrain.issueMode row = .a2 := by simp [NativeDrain.issueMode, stepless]
      rw [a2, exactKey] at effect
      have atAbort := R9.queuedEffectPersists r (launch+1) key.issue (.start, id) _ effect m (by omega)
      obtain ⟨_, writer, foundWriter, older⟩ := Outbox.nativeQueueEpochBound r boot limits (config 0)
        m key.issue (.start, id) _ atAbort
      obtain ⟨record, visible, era⟩ := Outbox.drainingUsesDispatchEpoch r boot limits (config 0)
        m key.issue generation ⟨⟨.a2, target, abort.2.2.1⟩, abort.2.2.2.1⟩
      have stampBound : row.modeEpoch < generation+1 := by
        have same := Option.some.inj (foundWriter.symm.trans visible)
        subst writer
        change row.modeEpoch ≤ record.modeEpoch at older
        omega
      exact Or.inr ⟨id, row.modeEpoch, ticket, reader, known, exactKey, architect,
        R9.queuedEffectPersists r m key.issue (.start, id) _ atAbort (m+1) (Nat.le_succ _), stampBound⟩
    · have exactRow : (world (r.state (m+1))).daemon.attempts id = some ⟨key, .architect, .pending⟩ := by
        cases attempt
        simp_all
      obtain ⟨pendingTicket, pending, ticketKey, _⟩ :=
        R9.pendingAttemptHasTicket r boot (m+1) id key .architect exactRow
      exact (coveredSuccessorHasNoPendingStart r boot limits config m id generation pendingTicket .a2 target true pending
        (by rw [ticketKey]; exact abort)).elim
  · obtain ⟨row, found, same, active⟩ := installedCurrent
    obtain ⟨res, held, belongs, paid⟩ := admitted
    exact Or.inl ⟨⟨row, res, held, belongs, found, same.symm, active, notWaiting, paid⟩, live, owns⟩

#print axioms actualAbortRestoresIdleOrStaleReader

end Engine.V7.Contracts.Proofs.R9BDrain
