import Engine.Proofs.R9Wake.WakeBody

namespace Engine.V7.Contracts.Proofs.R9.WakeTimedQuiet

open Engine.V6 TimedFleet WakeBody WakeFirstDrain

abbrev DaemonTimed (e : TimedFleet.Event) : Prop := DaemonHandler e ∨
  (∃ key id, e = .start key id) ∨ ∃ id duty, e = .base (.work (.enqueue id duty))

abbrev DispatchTimed (e : TimedFleet.Event) : Prop := DispatchHandler e ∨
  ∃ id, e = .base (.engine (.engine (.commitAsk id)))

theorem missing {α : Type} {o : Option α} {a : α} (empty : o = none) (present : o = some a) : False := by
  rw [empty] at present
  cases present

theorem ended (merge : OpaqueMerge.State) (clock epoch id : Nat) (a : Attempt)
    (found : (NativeDrain.world (body merge clock epoch)).daemon.attempts id = some a) : a.phase = .ended := by
  change put (fun _ => none) 3 (some ⟨key, .architect, .ended⟩) id = some a at found
  by_cases same : id = 3
  · simp only [put, if_pos same, Option.some.injEq] at found
    rw [← found]
  · exact (missing (by simp [put, same]) found).elim

theorem noRunning (merge : OpaqueMerge.State) (clock epoch id : Nat) (esc : EscalationKey) (role : Role)
    (found : (NativeDrain.world (body merge clock epoch)).daemon.attempts id = some ⟨esc, role, .running⟩) : False := by
  have phase := ended merge clock epoch id _ found
  cases phase

theorem noPending (merge : OpaqueMerge.State) (clock epoch id : Nat) (ticket : StartClock)
    (pending : (body merge clock epoch).pending id ticket) : False := by
  obtain ⟨_, _, attempt⟩ := pending
  have phase := ended merge clock epoch id _ attempt
  cases phase

private theorem uniqueSlot {merge clock epoch} {res : Admission.Reservation}
    (held : res ∈ (body merge clock epoch).fleet.occupied) : res.key = key ∧ res.id = 3 := by
  have exactSlot := List.mem_singleton.mp held
  rw [exactSlot]
  exact ⟨rfl, rfl⟩

private theorem noOtherWait (merge : OpaqueMerge.State) (clock epoch i ask : Nat)
    (present : (NativeDrain.world (body merge clock epoch)).daemon.personWaits i = some ask) : i = 0 := by
  by_cases same : i = 0
  · exact same
  · change put (fun _ => none) 0 (some 2) i = some ask at present
    simp [put, same] at present

private theorem noWorkReady (merge : OpaqueMerge.State) (clock epoch : Nat) (duty : DispatchDuty) :
    ¬ duty.effect.ready (NativeDrain.world (body merge clock epoch)) := by
  intro ready
  cases duty with
  | deliver id => obtain ⟨_, _, found, _⟩ := ready; cases found
  | commit i req => obtain ⟨_, _, found, _⟩ := ready; cases found

private theorem daemonBase {merge clock epoch} {e : Fleet.Action} {t : Fleet.State}
    (move : Fleet.Step (body merge clock epoch).fleet .daemon e t) (service : DaemonTimed (.base e)) :
    e = .engine (.engine (.wakePersonWait 0)) := by
  cases e <;> simp only [DaemonTimed, DaemonHandler, RuleRunner.Event.capturedFleet,
    TimedFleet.Event.base.injEq, reduceCtorEq, false_or, exists_false, or_false] at service
  all_goals try contradiction
  case admission act =>
    cases act <;> try cases service
    case reserve =>
      cases move; cases ‹Admission.Step _ _ _ _›
      have free : 1 < 1 := by assumption
      omega
    case release =>
      cases move; cases ‹Admission.Step _ _ _ _›
      expose_names
      obtain ⟨esc, id⟩ := uniqueSlot (merge := merge) (clock := clock) (epoch := epoch) held
      rcases reason with ⟨why, error⟩ | ⟨x, found, reason⟩
      · change (body merge clock epoch).fleet.grantReplies r.id = _ at error
        rw [id] at error
        cases error
      · rw [esc] at found reason
        change (NativeDrain.world (body merge clock epoch)).dispatch.issues 0 = _ at found
        rw [bodyRow] at found
        cases found
        simp [rowAt, row, key] at reason
  case work act =>
    cases act <;> try simp [DaemonHandler] at service
    cases move
    cases ‹WorkStep _ _ _ _›
    exact (noWorkReady merge clock epoch _ (by assumption)).elim
  case engine act =>
    cases act <;> try cases service
    case enqueue =>
      cases move
      cases ‹V7.Step _ _ _ _› <;> first
      | obtain ⟨_, _, found⟩ : ∃ k dt, (body merge clock epoch).fleet.engine.eligibleSince k = some dt := ⟨_, _, by assumption⟩
        cases found
      | obtain ⟨_, _, found⟩ : ∃ k dt, (body merge clock epoch).fleet.engine.retries k = some dt := ⟨_, _, by assumption⟩
        cases found
    case engine act =>
      cases act <;> try cases service
      case nudgeArchitect =>
        cases move; cases ‹V7.Step _ _ _ _›; cases ‹Move _ _ _ _›
        exact (noRunning merge clock epoch _ _ .architect (by assumption)).elim
      case wakePersonWait issue =>
        cases move; cases ‹V7.Step _ _ _ _›; cases ‹Move _ _ _ _›
        rw [noOtherWait merge clock epoch issue _ (by assumption)]

theorem daemonTimedOnlyWake {merge clock epoch} {e : TimedFleet.Event} {t : TimedFleet.State}
    (move : TimedFleet.Step (body merge clock epoch) .daemon e t) (service : DaemonTimed e) :
    (e = .base (.engine (.engine (.wakePersonWait 0)))) ∨ ∃ id, e = .start key id := by
  cases move
  case base => exact Or.inl (congrArg TimedFleet.Event.base (daemonBase (by assumption) service))
  case start =>
    obtain ⟨res, found, matchesKey, _⟩ := (by assumption :
      (body merge clock epoch).fleet.startsOpen ∧ (body merge clock epoch).fleet.hasAdmittedSlot _).2
    have exactKey := (uniqueSlot (merge := merge) (clock := clock) (epoch := epoch) found).1
    rw [← matchesKey, exactKey]
    exact Or.inr ⟨_, rfl⟩
  case worker =>
    cases ‹Fleet.Step _ _ _ _›
    cases ‹V7.Step _ _ _ _›
    obtain ⟨_, _, _, found⟩ : ∃ i req w, (NativeDrain.world (body merge clock epoch)).dispatch.work i req = some w :=
      ⟨_, _, _, by assumption⟩
    cases found
  case send => exact (noPending merge clock epoch _ _ (by assumption)).elim
  case timeout => exact (noPending merge clock epoch _ _ (by assumption)).elim
  case retire => exact (noPending merge clock epoch _ _ (by assumption)).elim
  case finishRelease =>
    obtain ⟨_, found⟩ : ∃ actor, (body merge clock epoch).releaseActor = some actor := ⟨_, by assumption⟩
    cases found
  all_goals simp [DaemonHandler] at service

private theorem dispatchBase {merge clock epoch} {e : Fleet.Action} {t : Fleet.State}
    (move : Fleet.Step (body merge clock epoch).fleet .dispatch e t) (service : DispatchTimed (.base e)) : False := by
  cases e <;> simp only [DispatchTimed, DispatchHandler, TimedFleet.Event.base.injEq,
    reduceCtorEq, false_or, exists_false, or_false] at service
  all_goals try contradiction
  case admission act =>
    cases act <;> try cases service
    cases move; cases ‹Admission.Step _ _ _ _›
    expose_names
    by_cases same : id = 3
    · subst id; cases unanswered
    · change put (fun _ => none) 3 (some _) id = some r at sent
      simp [put, same] at sent
  case work act =>
    cases act <;> try cases service
    cases move; cases ‹WorkStep _ _ _ _› <;> expose_names <;> cases sent
  case terminal act =>
    cases act <;> try cases service
    cases move; cases ‹TerminalStep _ _ _ _› <;> expose_names <;> cases sent
  case engine act =>
    cases act <;> try cases service
    case engine act =>
      cases act <;> try cases service
      cases move; cases ‹V7.Step _ _ _ _›; cases ‹Move _ _ _ _›
      expose_names
      by_cases same : id = 2
      · subst id; cases fresh
      · change put (fun _ => none) 2 (some _) id = some ask at authored
        simp [put, same] at authored
    all_goals cases move; cases ‹V7.Step _ _ _ _›; expose_names
    case commitDuty => cases sent
    case refuseStaleDuty => cases sent
    case rearmDuty => cases sent
    case commitParentChoice => cases sent
    case cancelParentChoice => cases received
    case commitParentEffect => cases decided
    case stopForChild => cases sent

theorem noDispatchTimed {merge clock epoch} {e : TimedFleet.Event} {t : TimedFleet.State}
    (move : TimedFleet.Step (body merge clock epoch) .dispatch e t) (service : DispatchTimed e) : False := by
  cases move
  exact dispatchBase (by assumption) service

#print axioms missing
#print axioms ended
#print axioms noRunning
#print axioms noPending
#print axioms daemonTimedOnlyWake
#print axioms noDispatchTimed

end Engine.V7.Contracts.Proofs.R9.WakeTimedQuiet
