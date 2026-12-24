import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R12a

open Engine.V6
open TimedFleet

private def ReleaseAct : TimedFleet.Event → Prop
  | .finishRelease _ | .send _ | .start .. | .worker .. => True
  | _ => False

private theorem releaseMove {s t : RuleRunner.State} {p label e}
    (move : RuleRunner.Step Original s p label t) (seen : timedEvent label = some e)
    (relevant : ReleaseAct e) : TimedFleet.Step s.fleet p e t.fleet := by
  cases move <;> simp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent] at seen
  case fleet =>
    subst e
    exact TimedFleet.Audit.originalStep (by assumption)
  case admission =>
    subst e
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | assumption
    | contradiction
    | cases ‹AdmissionControls.DispatchObservation _ _ _› <;> contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> simp at seen
    subst e
    assumption
  case parent =>
    subst e
    rcases ParentCapacityControls.originalMoves (by assumption) with step | ⟨_, observation⟩
    · exact step
    · cases observation <;> contradiction
  case dropChildFailureDuty | gapDropChildFailureDuty =>
    cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault
  case acceptReady | recoverReady =>
    subst e
    exact relevant.elim
  case dutyInput =>
    cases ‹NativeDuties.Duty› <;> simp at seen
    subst e
    exact relevant.elim
  case duties =>
    cases ‹NativeDuties.Event› <;> first
    | exact False.elim (by assumption)
    | (try simp at seen) <;> subst e <;> exact relevant.elim
  case eligibility =>
    subst e
    exact relevant.elim

private theorem seenReleaseMove (r : Runner Original) (n : Nat) {e : TimedFleet.Event}
    (seen : Seen r n e) (relevant : ReleaseAct e) :
    TimedFleet.Step (timed (r.state n)) (r.owner n) e (timed (r.state (n + 1))) := by
  have valid := r.valid n
  cases tag : r.senderEvent n with
  | none =>
    rw [tag] at valid
    have original : r.policy n = Original := by simp [Runner.policy]
    have move : RuleRunner.Step (r.policy n) (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := valid.1
    rw [original] at move
    exact releaseMove move seen relevant
  | some action =>
    rw [tag] at valid
    unfold Seen at seen
    rw [valid.1] at seen
    cases seen

private theorem releaseFinish {s t : TimedFleet.State} {p ep}
    (move : TimedFleet.Step s p (.finishRelease ep) t) :
    s.fleet.release = .active ep ∧ (∃ actor, s.releaseActor = some actor) ∧ t.fleet.release = .ready ep := by
  cases move
  cases ‹Fleet.Step _ _ _ _›
  exact ⟨by assumption, ⟨_, by assumption⟩, rfl⟩

private theorem startNeedsOpen {s t : TimedFleet.State} {p key id}
    (move : TimedFleet.Step s p (.start key id) t) : s.fleet.startsOpen := by
  cases move
  cases ‹Fleet.Step _ _ _ _›
  exact (show s.fleet.engineGate (.retryArchitect key id) from by assumption).1

private theorem workerNeedsOpen {s t : TimedFleet.State} {p key id}
    (move : TimedFleet.Step s p (.worker key id) t) : s.fleet.startsOpen := by
  cases move
  cases ‹Fleet.Step _ _ _ _›
  exact (show s.fleet.engineGate (.workerIntent key id) from by assumption).1

private theorem sendNeedsOpen {s t : TimedFleet.State} {p id}
    (move : TimedFleet.Step s p (.send id) t) : s.fleet.startsOpen := by
  cases move
  cases ‹Fleet.Step _ _ _ _›
  exact (show s.fleet.engineGate (.engine (.sendStart id)) from by assumption)

theorem originalReleaseSafe (r : Runner Original) : ReleaseSafe r := by
  constructor
  · intro n ep seen
    exact releaseFinish (seenReleaseMove r n seen trivial)
  · intro n ep releasing
    have notOpen : ¬ (fleet (r.state n)).startsOpen := by
      rintro ⟨last, openRelease⟩
      have impossible := releasing.symm.trans openRelease
      cases impossible
    exact ⟨fun ⟨_, sent⟩ => notOpen (sendNeedsOpen (seenReleaseMove r n sent trivial)),
      fun ⟨_, _, begun⟩ => begun.elim
        (fun start => notOpen (startNeedsOpen (seenReleaseMove r n start trivial)))
        (fun worker => notOpen (workerNeedsOpen (seenReleaseMove r n worker trivial)))⟩

private abbrev queuedPauseFirst : Rules := { fleet := .skipsReleaseDrain }

private theorem queuedDisablesSend {s : RuleRunner.State} {t : TimedFleet.State}
    {limits : Limits} {episode id : Nat} {actor : ReleaseActor}
    (configured : s.native.limits = some limits)
    (queued : s.native.pendingRelease = some (episode, actor)) :
    ¬ queuedPauseFirst.permitsNativeFleet s (.send id) t := by
  intro allows
  unfold RuleRunner.Rules.permitsNativeFleet at allows
  rw [configured] at allows
  have empty : s.native.pendingRelease = none := allows.2.1
  cases queued.symm.trans empty

/-- The selected release guard disables an owed send while a new pause is
queued; the control does not rely on scheduling past an enabled send. -/
theorem queuedPauseFencesSend {s t : RuleRunner.State}
    {limits : Limits} {episode id : Nat} {actor : ReleaseActor} {p : Part}
    (configured : s.native.limits = some limits)
    (queued : s.native.pendingRelease = some (episode, actor)) :
    ¬ RuleRunner.Step queuedPauseFirst s p (.fleet (.send id)) t := by
  intro move
  cases move <;> exact queuedDisablesSend configured queued (by assumption)

theorem queuedPauseFencesGapSend {s t : RuleRunner.State}
    {limits : Limits} {episode id : Nat} {actor : ReleaseActor} {p : Part}
    (configured : s.native.limits = some limits)
    (queued : s.native.pendingRelease = some (episode, actor)) :
    ¬ RuleRunner.Step queuedPauseFirst s p (.gap (.fleet (.send id))) t := by
  intro move
  cases move
  have allowed := ‹queuedPauseFirst.permitsNativeGap s (.fleet (.send id)) _›
  exact queuedDisablesSend configured queued (by simpa [RuleRunner.Rules.permitsNativeGap, configured] using allowed)

theorem resumedTicketCannotExpire {rules : Rules} {s t : RuleRunner.State}
    {episode id : Nat} {p : Part} {ticket : StartClock}
    (saved : s.native.releasePending id = some (episode, ticket)) :
    ¬ RuleRunner.Step rules s p (.queueExpired id) t := by
  intro expire
  cases expire
  have outside := ‹s.native.releasePending id = none ∧ ¬ s.native.releaseDebt.issued id›
  cases saved.symm.trans outside.1

#print axioms queuedPauseFencesSend
#print axioms queuedPauseFencesGapSend
#print axioms resumedTicketCannotExpire

#print axioms originalReleaseSafe

end Engine.V7.Contracts.Proofs.R12a
