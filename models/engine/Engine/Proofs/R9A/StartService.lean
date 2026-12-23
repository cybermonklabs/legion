import Engine.Proofs.R9A.StartSettlement
import Engine.Proofs.R9A.ReleaseService
import Engine.Proofs.R9A.SendOrigin
import Engine.Proofs.FairContinuation.ClockFrame

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

/-- The local timer is serviced by exact attempt ID. Its guards use the
recorded pending ticket, not a runtime response or joint drain availability. -/
def TimerOpportunity (s : RuleRunner.State) (id : SessionId) (ticket : StartClock) : Prop :=
  (timed s).pending id ticket ∧ (timed s).sent id = some () ∧ ticket.dueAt ≤ (timed s).now ∧
  ¬ s.protectedReady id ∧ s.native.pendingInput = none ∧ s.keepsMode s.fleet ∧
  ∀ cursor, s.gap = some cursor → cursor.connected = true

private theorem timeoutEnabled (s : RuleRunner.State) (id : SessionId) (ticket : StartClock)
    (ready : TimerOpportunity s id ticket) :
    ∃ e t, timedEvent e = some (.timeout id) ∧ RuleRunner.Step Original s .daemon e t ∧
      RuleRunner.NativeUrgency.permits Original s e := by
  obtain ⟨pending, sent, due, unprotected, quiet, keep, online⟩ := ready
  let t : TimedFleet.State := { s.fleet with
    fleet := s.fleet.afterFailure id ticket .firstTurnTimedOut
    results := put s.fleet.results id (some (.timedOut s.fleet.now)) }
  have timeout : TimedFleet.Step s.fleet .daemon (.timeout id) t := .timeout _ _ _ pending due
  have keepMode : s.keepsMode t := keep
  have native : Original.permitsNativeFleet s (.timeout id) t := by
    unfold RuleRunner.Rules.permitsNativeFleet
    split
    · trivial
    · exact ⟨by simp [RuleRunner.Rules.allowsNormal, quiet], sent, unprotected⟩
  have drain : Original.permitsDrainFleet s (.timeout id) t := by
    unfold RuleRunner.Rules.permitsDrainFleet
    split
    · trivial
    · refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
      · rintro i ⟨kind, addr⟩ effect impossible
        cases kind <;> cases impossible
      · rintro i ⟨kind, addr⟩ impossible
        cases kind <;> cases impossible
  have urgency (e : RuleRunner.Event) : RuleRunner.NativeUrgency.permits Original s e :=
    Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))
  cases route : s.gap with
  | none =>
    exact ⟨.fleet _, _, rfl, .fleet s (.native timeout) keepMode route trivial (Or.inl rfl) native drain, urgency _⟩
  | some cursor =>
    let c := cursor.withFleet s.fleet
    have shape : GapControls.Step .original c .daemon (.fleet (.timeout id)) (c.afterFleet .daemon t) :=
      .native c timeout (Or.inr (online cursor route)) (Or.inl trivial)
    have ng : Original.permitsNativeGap s (.fleet (.timeout id)) t := by
      cases limits : s.native.limits <;> simp [RuleRunner.Rules.permitsNativeGap, limits, native]
    have dg : Original.permitsDrainGap s (.fleet (.timeout id)) t := by
      cases limits : s.native.limits <;> simp [RuleRunner.Rules.permitsDrainGap, limits, drain]
    exact ⟨.gap (.fleet _), _, rfl, .gap s route shape keepMode (Or.inl rfl) ng dg, urgency _⟩

/-- A sent ticket's recurring local timeout opportunities select its own
handler, including when its issue's drain stays crashed throughout. -/
theorem recurringSentTimerFires (r : Runner Original) (daemon : DaemonService r)
    (n id : Nat) (ticket : StartClock)
    (recurs : ∀ k ≥ n, ∃ m ≥ k, TimerOpportunity (r.state m) id ticket) :
    ∃ m ≥ n, Seen r m (.timeout id) := by
  obtain ⟨m, later, _, fired⟩ := daemon.1 (.timeout id) trivial n (by
    intro k after
    obtain ⟨sample, later, opportunity⟩ := recurs k after
    obtain ⟨e, t, label, step, urgent⟩ := timeoutEnabled _ id ticket opportunity
    have original : r.policy sample = Original := by simp [Runner.policy]
    exact ⟨sample, later, e, t, label, original.symm ▸ step, original.symm ▸ urgent⟩)
  exact ⟨m, later, fired⟩

private inductive FailureLabel : TimedFleet.Event → SessionId → FailureCause → Prop where
  | timeout (id : SessionId) : FailureLabel (.timeout id) id .firstTurnTimedOut
  | refused (id : SessionId) : FailureLabel (.runtimeRefused id) id .runtimeRefused

private theorem timedFailure {s t : TimedFleet.State} {p event id why}
    (label : FailureLabel event id why) (step : TimedFleet.Step s p event t) :
    ∃ ticket, s.pending id ticket ∧ t.fleet.engine.failures id = some why ∧
      t.fleet.engine.world.daemon.attempts id = some ⟨ticket.key, ticket.role, .ended⟩ ∧
      (event = .runtimeRefused id → s.sent id = some ()) := by
  cases label <;> cases step <;>
    refine ⟨_, by assumption, by simp [TimedFleet.State.afterFailure, put],
      by simp [TimedFleet.State.afterFailure, put], ?_⟩
  · intro impossible
    cases impossible
  · intro _
    assumption

private theorem failureRoute {s t : RuleRunner.State} {p event id why}
    (label : FailureLabel event id why) (edge : RuleRunner.Step Original s p (.fleet event) t) :
    ∃ ticket, s.fleet.pending id ticket ∧ t.fleet.fleet.engine.failures id = some why ∧
      (world t).daemon.attempts id = some ⟨ticket.key, ticket.role, .ended⟩ ∧
      (event = .runtimeRefused id → s.fleet.sent id = some ()) := by
  cases edge with
  | fleet => exact timedFailure label (Audit.originalStep (by assumption))
  | admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› with
    | native actual => exact timedFailure label actual
    | observed actual => cases label <;> cases actual
    | _ => contradiction
  | parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, obs⟩
    · exact timedFailure label actual
    · cases label <;> cases obs
  | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault

private theorem gapFailureRoute {s t : RuleRunner.State} {p event id why}
    (label : FailureLabel event id why) (edge : RuleRunner.Step Original s p (.gap (.fleet event)) t) :
    ∃ ticket, s.fleet.pending id ticket ∧ t.fleet.fleet.engine.failures id = some why ∧
      (world t).daemon.attempts id = some ⟨ticket.key, ticket.role, .ended⟩ ∧
      (event = .runtimeRefused id → s.fleet.sent id = some ()) := by
  cases edge
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› with
    | native => exact timedFailure label (by assumption)
  case gapDropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault

private theorem failureLabelRoute (e : RuleRunner.Event) {event : TimedFleet.Event} {id why}
    (failure : FailureLabel event id why) (seen : timedEvent e = some event) :
    e = .fleet event ∨ e = .gap (.fleet event) := by
  cases e <;> try contradiction
  case fleet event => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj seen))
  case gap event =>
    cases event <;> try contradiction
    exact Or.inr (congrArg (fun t => RuleRunner.Event.gap (.fleet t)) (Option.some.inj seen))
  case acceptReady => cases failure <;> cases seen
  case recoverReady => cases failure <;> cases seen
  case dutyInput duty attempt => cases duty <;> cases failure <;> cases seen
  case duties e =>
    cases e with
    | delivery duty attempt => cases duty <;> cases failure <;> cases seen
    | _ => cases failure <;> cases seen
  case eligibility =>
    cases failure <;> simp [timedEvent, RuleRunner.Event.capturedFleet, RuleRunner.EligibilityVerdict.event] at seen

private theorem failureAt (r : Runner Original) (n : Nat) {event id why}
    (failure : FailureLabel event id why) (seen : Seen r n event) :
    ∃ actual, (timed (r.state n)).pending id actual ∧
      (fleet (r.state (n + 1))).engine.failures id = some why ∧
      (world (r.state (n + 1))).daemon.attempts id = some ⟨actual.key, actual.role, .ended⟩ ∧
      (event = .runtimeRefused id → (timed (r.state n)).sent id = some ()) := by
  have policy : r.policy n = Original := by simp [Runner.policy]
  rcases failureLabelRoute (r.event n) failure seen with plain | gap
  · have step := r.nativeStepAt n _ plain (by intro a bad; cases bad)
    rw [policy] at step
    exact failureRoute failure step
  · have step := r.nativeStepAt n _ gap (by intro a bad; cases bad)
    rw [policy] at step
    exact gapFailureRoute failure step

/-- Inspect a real runtime failure without losing its exact pending ticket. -/
theorem observedStartFailureWritesOutcome (r : Runner Original) (n id : Nat) (ticket : StartClock)
    (known : (timed (r.state n)).starts id = some ticket)
    (seen : Seen r n (.timeout id) ∨ Seen r n (.runtimeRefused id)) :
    (world (r.state (n+1))).daemon.attempts id = some ⟨ticket.key, ticket.role, .ended⟩ ∧
    ((Seen r n (.timeout id) ∧ (fleet (r.state (n+1))).engine.failures id = some .firstTurnTimedOut) ∨
      (Seen r n (.runtimeRefused id) ∧ (fleet (r.state (n+1))).engine.failures id = some .runtimeRefused)) := by
  rcases seen with timedOut | refused
  · obtain ⟨actual, pending, failure, ended, _⟩ := failureAt r n (.timeout id) timedOut
    have same := Option.some.inj (pending.1.symm.trans known)
    subst actual
    exact ⟨ended, Or.inl ⟨timedOut, failure⟩⟩
  · obtain ⟨actual, pending, failure, ended, _⟩ := failureAt r n (.refused id) refused
    have same := Option.some.inj (pending.1.symm.trans known)
    subst actual
    exact ⟨ended, Or.inr ⟨refused, failure⟩⟩

#print axioms observedStartFailureWritesOutcome

theorem runtimeRefusalWasSent (r : Runner Original) (n id : Nat) (seen : Seen r n (.runtimeRefused id)) :
    (timed (r.state n)).sent id = some () := by
  obtain ⟨_, _, _, _, sent⟩ := failureAt r n (.refused id) seen
  exact sent rfl

#print axioms runtimeRefusalWasSent

/-- A local timeout records the exact sent ticket's conclusive failure,
without inventing a successful runtime receipt. -/
theorem timeoutSettlesExactTicket (r : Runner Original) (input : InputTrace) (n id : Nat)
    (ticket : StartClock) (stored : (timed (r.state n)).starts id = some ticket)
    (sent : (timed (r.state n)).sent id = some ())
    (noPriorFailure : (fleet (r.state n)).engine.failures id = none)
    (seen : Seen r n (.timeout id)) : StartSettled r (project r input) n id ticket := by
  obtain ⟨actual, pending, recorded, ended, _⟩ := failureAt r n (.timeout id) seen
  have same := Option.some.inj (pending.1.symm.trans stored)
  subst actual
  exact Or.inr (Or.inr ⟨noPriorFailure, ended, Or.inl ⟨seen, sent, recorded⟩⟩)

/-- Runtime refusal is a separate exact outcome, not a first-turn timeout. -/
theorem refusalSettlesExactTicket (r : Runner Original) (input : InputTrace) (n id : Nat)
    (ticket : StartClock) (stored : (timed (r.state n)).starts id = some ticket)
    (sent : (timed (r.state n)).sent id = some ())
    (noPriorFailure : (fleet (r.state n)).engine.failures id = none)
    (seen : Seen r n (.runtimeRefused id)) : StartSettled r (project r input) n id ticket := by
  obtain ⟨actual, pending, recorded, ended, _⟩ := failureAt r n (.refused id) seen
  have same := Option.some.inj (pending.1.symm.trans stored)
  subst actual
  exact Or.inr (Or.inr ⟨noPriorFailure, ended, Or.inr ⟨seen, sent, recorded⟩⟩)

/-- A sent and unprotected pending ticket cannot remain pending forever.
Time, reconnect and exact timeout service suffice; drain boot is irrelevant. -/
theorem sentUnprotectedCannotRemainPending (r : Runner Original) (boot : Boots r) (service : Temporal r)
    {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    (n id : Nat) (ticket : StartClock) (sent : (timed (r.state n)).sent id = some ())
    (unprotected : ∀ j ≥ n, ¬ (r.state j).protectedReady id) :
    ∃ j ≥ n, ¬ (timed (r.state j)).pending id ticket := by
  apply Classical.byContradiction
  intro never
  have stays (j : Nat) (later : n ≤ j) : (timed (r.state j)).pending id ticket :=
    Classical.byContradiction fun lost => never ⟨j, later, lost⟩
  have keeps (j : Nat) (later : n ≤ j) : (r.state j).keepsMode (timed (r.state j)) :=
    sentKeepsMode r boot j id (sentBitPersists r n id sent j later)
  have monotone (a b : Nat) (later : a ≤ b) : (timed (r.state a)).now ≤ (timed (r.state b)).now := by
    obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le later
    clear later
    induction offset with
    | zero => exact Nat.le_refl _
    | succ d prior => exact Nat.le_trans prior (FairContinuation.composedClockMonotone (r.valid (a + d)))
  obtain ⟨m, after, fired⟩ := recurringSentTimerFires r service.1 n id ticket (by
    intro k fromStart
    obtain ⟨ready, afterK, elapsed⟩ := service.2.2.2.1 k ticket.dueAt
    have afterN := Nat.le_trans fromStart afterK
    obtain ⟨j, afterReady, quiet, connected⟩ := quietConnectedSample r limits service.2.2.1
      (fun j => (r.configurationIsImmutable j).trans configured) ready
      (fun j later => keeps j (Nat.le_trans afterN later))
    have later := Nat.le_trans afterN afterReady
    exact ⟨j, Nat.le_trans afterK afterReady, stays j later, sentBitPersists r n id sent j later,
      Nat.le_trans elapsed (monotone ready j afterReady), unprotected j later, quiet, keeps j later, connected⟩)
  obtain ⟨actual, old, _, ended, _⟩ := failureAt r m (.timeout id) fired
  have same : actual = ticket := Option.some.inj (old.1.symm.trans (stays m after).1)
  subst actual
  have distinct := Option.some.inj (ended.symm.trans (stays (m + 1) (by omega)).2.2)
  cases distinct

#print axioms sentUnprotectedCannotRemainPending
#print axioms refusalSettlesExactTicket
#print axioms timeoutSettlesExactTicket
#print axioms TimerOpportunity
#print axioms recurringSentTimerFires

end Engine.V7.Contracts.Proofs.R9A
