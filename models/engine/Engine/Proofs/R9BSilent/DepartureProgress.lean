import Engine.Proofs.R9BSilent.Continuation
import Engine.Proofs.R9BSilent.SilenceAlternatives
import Engine.Proofs.R9BSilent.ArchitectSlot
import Engine.Proofs.R9A.CurrentRunFrame
import Engine.Proofs.R9A.FreshStart
import Engine.Proofs.R9A.StartOrigin

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

/-- Use the shared architect service to settle a departure. Its submission
case must actually be an architect ticket, not a same-key worker launch. -/
theorem departureContinuesByExactArchitectService (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (daemon : DaemonService r)
    (cutovers : SilentFenceContinuation r)
    (advance : ∀ n key, ArchitectOwed (r.state n) key →
      JointLaunchAvailability r (project r input) (.architect key) →
      ∃ m ≥ n, (∃ id ticket, ticket.key = key ∧ ticket.role = .architect ∧ SubmittedStart r (project r input) m id ticket) ∨
        IssueReplaced r m key ∨
        (∃ ask, CurrentWait (r.state m) key ask ∧ (world (r.state m)).dispatch.personAnswers ask = none) ∨
        ∃ old, DutyFenceAt r key.issue old m)
    (m id : Nat) (owed : OwedRecord) (reader : SessionId)
    (reading : NativeSilentArchitect (r.state m) owed.key reader)
    (stored : (world (r.state m)).dispatch.obligations id = some owed)
    (after : ArchitectOwed (r.state (m+1)) owed.key ∨ PermittedSilentWait r (project r input) (m+1) owed.key id owed) :
    DepartureContinuation r input m id owed reader := by
  classical
  apply Classical.byContradiction
  intro absent
  have noReplacement (n : Nat) (later : m+1 ≤ n) : ¬ IssueReplaced r n owed.key := by
    intro invalid
    exact absent ⟨n, by omega, Or.inl invalid⟩
  have known (n : Nat) (later : m+1 ≤ n) := (R9.recordedWakeRowsPersist r m n (by omega)).2.2 id owed stored
  have noDecision (n : Nat) (later : m+1 ≤ n) : (world (r.state n)).dispatch.decided id = none :=
    Classical.byContradiction fun decided => absent ⟨n, by omega, Or.inr (Or.inl decided)⟩
  have initial := nativeSilentReaderHasCurrentRun r boot m reader owed.key reading
  have afterCurrent := R9.currentPersistsUnlessReplaced r m owed.key initial (noReplacement (m+1) (Nat.le_refl _))
  have current := R9A.noReplacementKeepsCurrent r (m+1) owed.key afterCurrent noReplacement
  have noWait (n : Nat) (later : m+1 ≤ n) : ¬ (world (r.state n)).openPersonWait owed.key := by
    intro wait
    have waiting := currentOpenWaitDischargesWorkSilence r input boot causal daemon n id owed
      (known n later) (noDecision n later) (current n later) wait
    exact absent ⟨n, by omega, Or.inr (Or.inr (Or.inl waiting))⟩
  have owes := after.resolve_right (fun wait => absent ⟨m+1, Nat.lt_succ_self _, Or.inr (Or.inr (Or.inl wait))⟩)
  have joint : JointLaunchAvailability r (project r input) (.architect owed.key) := by
    apply Classical.byContradiction
    intro unavailable
    exact absent ⟨m+1, Nat.lt_succ_self _, Or.inr (Or.inr (Or.inr (Or.inr (Or.inr fun supplied => (unavailable supplied).elim))))⟩
  obtain ⟨n, later, ⟨next, ticket, exactRun, role, submitted⟩ | replaced | ⟨ask, waiting, unanswered⟩ | ⟨epoch, fence⟩⟩ :=
    advance (m+1) owed.key owes joint
  · have distinct : next ≠ reader := by
      intro same
      subst next
      obtain ⟨earlier, present, _, _⟩ := R9A.attemptTicketMatches r boot m reader ⟨owed.key, .architect, .running⟩ reading.1.2
      have still := R9A.startTicketPersists r m reader earlier present n (by omega)
      rw [submitted.1.1] at still
      cases still
    exact absent ⟨n, by omega, Or.inr (Or.inr (Or.inr (Or.inr (Or.inr fun _ => ⟨next, ticket, distinct, role, exactRun, submitted⟩))))⟩
  · exact noReplacement n later replaced
  · have exactWait := registeredWaitPermitsWorkSilence r input boot causal daemon n id owed ask (known n later)
      (noDecision n later) (R9.CurrentWait.registered waiting) unanswered
    exact absent ⟨n, by omega, Or.inr (Or.inr (Or.inl exactWait))⟩
  · have firstHeld : (fleet (r.state (m+1))).hasAdmittedSlot owed.key := by
      obtain ⟨row, reservation, held, tied, _, _, _, _, granted⟩ := owes.1
      exact ⟨reservation, held, tied, granted⟩
    have slot (j : Nat) (after : m+1 ≤ j) : (fleet (r.state j)).hasAdmittedSlot owed.key := by
      obtain ⟨distance, rfl⟩ := Nat.exists_eq_add_of_le after
      clear after
      induction distance with
      | zero => exact firstHeld
      | succ distance prior => exact R9.currentAdmittedSlotStays r boot (m+1+distance) owed.key (current _ (by omega)) prior
    obtain ⟨phase, era, target, event⟩ := fence
    have actual : IssueFenceAt r owed.key.issue epoch n .a2 target := ⟨phase, era, event⟩
    have settles := cutovers n id owed epoch target actual (current n later) (slot n later) (known n later)
      (fun k after => ⟨noReplacement k (Nat.le_trans later after), noDecision k (Nat.le_trans later after), noWait k (Nat.le_trans later after)⟩)
    exact absent ⟨n, by omega, Or.inr (Or.inr (Or.inr (Or.inr (Or.inl settles))))⟩

#print axioms departureContinuesByExactArchitectService

end Engine.V7.Contracts.Proofs.R9BSilent
