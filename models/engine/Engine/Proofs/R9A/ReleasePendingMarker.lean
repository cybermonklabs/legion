import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private theorem capturePendingOnFinish {s : RuleRunner.State} {t : TimedFleet.State} {limits episode id ticket}
    (cfg : s.native.limits = some limits) (pending : PendingStart s id ticket) :
    (s.native.captureFleet s.fleet (.finishRelease episode) t).releasePending id = some (episode, ticket) := by
  obtain ⟨start, sent, result, attempt⟩ := pending
  simp only [RuleRunner.NativeState.captureFleet, cfg, Option.isSome_some, ite_true]
  change (match s.native.limits with
    | none => s.native.releasePending id
    | some _ =>
      match s.fleet.starts id, s.fleet.sent id, s.fleet.results id, s.fleet.fleet.engine.world.daemon.attempts id with
      | some actual, none, none, some ⟨key, role, .pending⟩ =>
        if key = actual.key ∧ role = actual.role then some (episode, actual) else none
      | _, _, _, _ => none) = some (episode, ticket)
  rw [cfg]
  simp [start, sent, result, attempt]

private theorem otherCaptureKeepsMark (s : RuleRunner.NativeState) (f t : TimedFleet.State)
    (e : TimedFleet.Event) (other : ∀ episode, e ≠ .finishRelease episode) :
    (s.captureFleet f e t).releasePending = s.releasePending := by
  cases s
  expose_names
  cases limits <;> cases e <;> first | rfl | exact (other _ rfl).elim

private theorem captureKeepsMark {s : RuleRunner.State} {t : TimedFleet.State} {e limits id ticket}
    (cfg : s.native.limits = some limits) (pending : PendingStart s id ticket)
    (marked : s.native.releasePending id ≠ none) :
    (s.native.captureFleet s.fleet e t).releasePending id ≠ none := by
  by_cases isFinish : ∃ episode, e = .finishRelease episode
  · obtain ⟨episode, rfl⟩ := isFinish
    rw [capturePendingOnFinish (t := t) (episode := episode) cfg pending]
    intro impossible
    cases impossible
  · rw [otherCaptureKeepsMark _ _ _ _ (fun episode label => isFinish ⟨episode, label⟩)]
    exact marked

private theorem gapCaptureKeepsMark {s : RuleRunner.State} {t : TimedFleet.State} {e limits id ticket}
    (cfg : s.native.limits = some limits) (pending : PendingStart s id ticket)
    (marked : s.native.releasePending id ≠ none) :
    (s.native.captureGap s.fleet e t).releasePending id ≠ none := by
  unfold RuleRunner.NativeState.captureGap
  rw [cfg]
  cases e <;> first | exact marked | exact captureKeepsMark cfg pending marked

private theorem nativeKeepsMark {s t : RuleRunner.State} {p e limits id ticket}
    (move : RuleRunner.Step Original s p e t) (cfg : s.native.limits = some limits)
    (pending : PendingStart s id ticket) (marked : s.native.releasePending id ≠ none) :
    t.native.releasePending id ≠ none := by
  cases move <;> first
  | exact marked
  | exact captureKeepsMark cfg pending marked
  | exact gapCaptureKeepsMark cfg pending marked
  | skip
  case ingress => cases ‹RuleRunner.Ingress› <;> exact marked
  case acceptReady =>
    expose_names
    exact captureKeepsMark (t := NativeTiming.acceptReady s.fleet id_1 ticket_1 next)
      (e := .connected id_1) cfg pending marked
  case recoverReady =>
    expose_names
    exact captureKeepsMark (t := NativeTiming.acceptReady s.fleet id_1 frame.ticket next)
      (e := .connected id_1) cfg pending marked
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact marked
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact captureKeepsMark (t := next) (e := verdict.event) cfg pending marked
    · exact captureKeepsMark (t := s.fleet) (e := verdict.event) cfg pending marked

private theorem finishLabel {e : RuleRunner.Event} {episode : Nat}
    (seen : timedEvent e = some (.finishRelease episode)) :
    e = .fleet (.finishRelease episode) ∨ e = .gap (.fleet (.finishRelease episode)) := by
  cases e <;> try contradiction
  case fleet e => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj seen))
  case gap e =>
    cases e <;> try contradiction
    exact Or.inr (congrArg (fun step => RuleRunner.Event.gap (.fleet step)) (Option.some.inj seen))
  case dutyInput duty attempt => cases duty <;> cases seen
  case duties e =>
    cases e with
    | delivery duty attempt => cases duty <;> cases seen
    | _ => cases seen
  case acceptReady => cases seen
  case recoverReady => cases seen
  case eligibility =>
    simp [timedEvent, RuleRunner.Event.capturedFleet, RuleRunner.EligibilityVerdict.event] at seen

private theorem timedFinishKeepsTicket {s t : TimedFleet.State} {p id episode ticket}
    (move : TimedFleet.Step s p (.finishRelease episode) t)
    (pending : t.starts id = some ticket ∧ t.sent id = none ∧ t.results id = none ∧
      t.fleet.engine.world.daemon.attempts id = some ⟨ticket.key, ticket.role, .pending⟩) :
    s.starts id = some ticket ∧ s.sent id = none ∧ s.results id = none ∧
      s.fleet.engine.world.daemon.attempts id = some ⟨ticket.key, ticket.role, .pending⟩ := by
  cases move
  cases ‹Fleet.Step _ _ _ _›
  exact pending

private theorem nativeFinishMarks {s t : RuleRunner.State} {p e limits id episode ticket}
    (move : RuleRunner.Step Original s p e t) (cfg : s.native.limits = some limits)
    (seen : timedEvent e = some (.finishRelease episode)) (pending : PendingStart t id ticket) :
    t.native.releasePending id = some (episode, ticket) := by
  have mark {f : TimedFleet.State} {owner} (step : TimedFleet.Step s.fleet owner (.finishRelease episode) f)
      (after : f.starts id = some ticket ∧ f.sent id = none ∧ f.results id = none ∧
        f.fleet.engine.world.daemon.attempts id = some ⟨ticket.key, ticket.role, .pending⟩) :=
    capturePendingOnFinish (t := f) (episode := episode) cfg (timedFinishKeepsTicket step after)
  rcases finishLabel seen with rfl | rfl
  · cases move with
    | fleet => exact mark (Audit.originalStep (by assumption)) pending
    | admission =>
      cases ‹AdmissionControls.MoveWith _ _ _ _ _› with
      | native step => exact mark step pending
      | observed => cases ‹AdmissionControls.DispatchObservation _ _ _›
      | _ => contradiction
    | parent =>
      rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with step | ⟨_, step⟩
      · exact mark step pending
      · cases step
  · cases move
    case gap =>
      cases ‹GapControls.Step _ _ _ _ _›
      simpa only [RuleRunner.NativeState.captureGap, cfg] using mark (by assumption) pending

theorem finishReleaseReopens (r : Runner Original) (n episode : Nat)
    (seen : Seen r n (.finishRelease episode)) :
    (fleet (r.state n)).release = .active episode ∧ (fleet (r.state (n+1))).release = .ready episode := by
  have original := r.nativeStepAt n (r.event n) rfl (by
    intro action wrong
    change timedEvent (r.event n) = _ at seen
    rw [wrong] at seen
    cases seen)
  have move : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n+1)) :=
    by simpa only [Runner.policy, ite_self] using original
  have phases {s t : TimedFleet.State} {p} (finish : TimedFleet.Step s p (.finishRelease episode) t) :
      s.fleet.release = .active episode ∧ t.fleet.release = .ready episode := by
    cases finish
    cases ‹Fleet.Step _ _ _ _›
    exact ⟨by assumption, rfl⟩
  rcases finishLabel seen with direct | gap
  · rw [direct] at move
    cases move with
    | fleet => exact phases (Audit.originalStep (by assumption))
    | admission =>
      cases ‹AdmissionControls.MoveWith _ _ _ _ _› with
      | native step => exact phases step
      | observed => cases ‹AdmissionControls.DispatchObservation _ _ _›
      | _ => contradiction
    | parent =>
      rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with step | ⟨_, step⟩
      · exact phases step
      · cases step
  · rw [gap] at move
    cases move
    cases ‹GapControls.Step _ _ _ _ _›
    exact phases (by assumption)

#print axioms finishReleaseReopens

/-- The finish edge marks the exact ticket that remains unsent on reopening. -/
theorem reopenedPendingHasReleaseMark (r : Runner Original) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (n episode id : Nat) (ticket : StartClock)
    (finish : Seen r n (.finishRelease episode)) (pending : PendingStart (r.state (n+1)) id ticket) :
    (r.state (n+1)).native.releasePending id = some (episode, ticket) := by
  have actual := r.nativeStepAt n (r.event n) rfl (by
    intro action wrong
    change timedEvent (r.event n) = _ at finish
    rw [wrong] at finish
    cases finish)
  exact nativeFinishMarks (by simpa only [Runner.policy, ite_self] using actual)
    ((r.configurationIsImmutable n).trans cfg) finish pending

/-- A mark can be replaced by another finish edge, but not lost while the
same exact ticket remains unsent and pending. -/
theorem releaseMarkPersistsWhilePending (r : Runner Original) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (begin last id : Nat) (ticket : StartClock)
    (marked : (r.state begin).native.releasePending id ≠ none) (later : begin ≤ last)
    (pending : ∀ k, begin ≤ k → k < last → PendingStart (r.state k) id ticket) :
    (r.state last).native.releasePending id ≠ none := by
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le later
  have preserves (j : Nat) (within : j ≤ d) : (r.state (begin+j)).native.releasePending id ≠ none := by
    induction j with
    | zero => exact marked
    | succ j ih =>
      have was := ih (by omega)
      rw [← Nat.add_assoc]
      have valid := r.valid (begin+j)
      cases sender : r.senderEvent (begin+j) with
      | some action => rw [((r.senderMoveAt (begin+j) action).mp sender).2.1]; exact was
      | none =>
        rw [sender] at valid
        exact nativeKeepsMark (by simpa only [Runner.policy, ite_self] using valid.1)
          ((r.configurationIsImmutable _).trans cfg) (pending _ (by omega) (by omega)) was
  exact preserves d (Nat.le_refl _)

#print axioms reopenedPendingHasReleaseMark
#print axioms releaseMarkPersistsWhilePending

end Engine.V7.Contracts.Proofs.R9A
