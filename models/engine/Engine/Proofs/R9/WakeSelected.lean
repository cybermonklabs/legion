import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private abbrev wakeLabel (issue : IssueId) : TimedFleet.Event := .base (.engine (.engine (.wakePersonWait issue)))

private theorem wakeRouting {e : RuleRunner.Event} {issue : IssueId}
    (seen : timedEvent e = some (wakeLabel issue)) :
    e = .fleet (wakeLabel issue) ∨ e = .gap (.fleet (wakeLabel issue)) := by
  cases e <;> try contradiction
  case fleet e => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj seen))
  case gap e =>
    cases e <;> try contradiction
    exact Or.inr (congrArg (fun a => RuleRunner.Event.gap (.fleet a)) (Option.some.inj seen))
  case duties e =>
    cases e with
    | delivery duty id => cases duty <;> cases seen
    | _ => cases seen
  case dutyInput duty _ => cases duty <;> cases seen
  all_goals cases seen

private theorem wakeTimed {s t : RuleRunner.State} {p e issue}
    (step : RuleRunner.Step Original s p e t) (seen : timedEvent e = some (wakeLabel issue)) :
    TimedFleet.Step s.fleet p (wakeLabel issue) t.fleet := by
  rcases wakeRouting seen with rfl | rfl
  · cases step with
    | fleet => exact Audit.originalStep (by assumption)
    | admission =>
      cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first | assumption |
        (cases ‹AdmissionControls.DispatchObservation _ _ _›) | (expose_names; cases mutant)
    | parent =>
      rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, obs⟩
      · exact actual
      · cases obs
  · cases step
    cases ‹GapControls.Step _ _ _ _ _›
    assumption

private theorem wakeFleet {s t : Fleet.State} {p issue}
    (step : Fleet.Step s p (.engine (.engine (.wakePersonWait issue))) t) :
    p = .daemon ∧
    (∃ ask, s.engine.world.daemon.personWaits issue = some ask ∧
      s.engine.world.dispatch.personAnswers ask = some ()) ∧
    t.engine.world.daemon.personWaits issue = none ∧ t.occupied = s.occupied ∧ t.grantReplies = s.grantReplies := by
  cases step
  cases ‹V7.Step _ _ _ _›
  cases ‹Move _ _ _ _›
  exact ⟨rfl, ⟨_, by assumption, by assumption⟩, by simp [put], rfl, rfl⟩

/-- The selected real wake clears the actual same-ask registration and does
not change either the admitted slot table or the canonical grant replies. -/
theorem selectedWakeFrame (r : Runner Original) (n : Nat) (issue : IssueId) (ask : Nat)
    (seen : Seen r n (wakeLabel issue)) (registered : (world (r.state n)).daemon.personWaits issue = some ask) :
    r.owner n = .daemon ∧ (world (r.state n)).dispatch.personAnswers ask = some () ∧
    (world (r.state (n + 1))).daemon.personWaits issue = none ∧
    (fleet (r.state (n + 1))).occupied = (fleet (r.state n)).occupied ∧
    (fleet (r.state (n + 1))).grantReplies = (fleet (r.state n)).grantReplies := by
  change timedEvent (r.event n) = some (wakeLabel issue) at seen
  have actual := r.nativeStepAt n (r.event n) rfl (by intro a bad; rw [bad] at seen; cases seen)
  have pinned : r.policy n = Original := by simp [Runner.policy]
  rw [pinned] at actual
  obtain ⟨owner, ⟨sameAsk, waiting, answered⟩, cleared, held, replies⟩ :=
    wakeFleet (TimedFleet.projectsFleet (wakeTimed actual seen))
  have same := Option.some.inj (waiting.symm.trans registered)
  subst sameAsk
  exact ⟨owner, answered, cleared, held, replies⟩

#print axioms selectedWakeFrame

private theorem routedWakeGuard {s t : RuleRunner.State} {e : RuleRunner.Event} {issue : IssueId}
    (limits : Limits) (configured : s.native.limits = some limits)
    (move : RuleRunner.Step Original s .daemon e t) (seen : timedEvent e = some (wakeLabel issue)) :
    Original.permitsWake s issue ∧ (∀ cursor, s.gap = some cursor → cursor.connected = true) := by
  rcases wakeRouting seen with rfl | rfl
  · constructor
    · have guard : ∃ f, Original.permitsNativeFleet s (wakeLabel issue) f := by
        cases move <;> exact ⟨_, by assumption⟩
      obtain ⟨f, guard⟩ := guard
      unfold RuleRunner.Rules.permitsNativeFleet at guard
      rw [configured] at guard
      exact guard.2
    · intro cursor found
      have noGap : s.gap = none := by cases move <;> assumption
      rw [noGap] at found
      cases found
  · cases move
    expose_names
    have guard := native
    unfold RuleRunner.Rules.permitsNativeGap at guard
    rw [configured] at guard
    unfold RuleRunner.Rules.permitsNativeFleet at guard
    rw [configured] at guard
    refine ⟨guard.2, ?_⟩
    intro other found
    have same := Option.some.inj (tracked.symm.trans found)
    subst other
    cases move
    exact (show Part.daemon ≠ .daemon ∨ cursor.connected = true from by assumption).resolve_left (fun h => h rfl)

/-- A configured wake of this registration requires the current native
owner and a connected replay cursor, if replay is attached. These are
simultaneous requirements of the one actual edge. -/
theorem offeredWakeNeedsJointCut {s t : RuleRunner.State} {e : RuleRunner.Event}
    (limits : Limits) (configured : s.native.limits = some limits) (key : EscalationKey) (ask : Nat)
    (waiting : CurrentWait s key ask)
    (move : RuleRunner.Step Original s .daemon e t) (seen : timedEvent e = some (wakeLabel key.issue)) :
    RuleRunner.nativeDeciderOwns s.native.drain s.fleet key ∧
      (∀ cursor, s.gap = some cursor → cursor.connected = true) := by
  obtain ⟨guard, online⟩ := routedWakeGuard limits configured move seen
  obtain ⟨actual, payload, registered, found, _, _, _, authorized⟩ := guard
  obtain ⟨samePayload, stored, belongs, _, registration, _, _⟩ := waiting
  have same := Option.some.inj (registered.symm.trans registration)
  subst actual
  have payloadEq := Option.some.inj (found.symm.trans stored)
  subst payload
  exact ⟨belongs ▸ authorized.resolve_right (by decide), online⟩

#print axioms offeredWakeNeedsJointCut

private theorem wakeDispatchFrame {s t : Fleet.State} {p issue}
    (step : Fleet.Step s p (.engine (.engine (.wakePersonWait issue))) t) :
    t.engine.world.dispatch = s.engine.world.dispatch ∧ t.engine.world.agents = s.engine.world.agents ∧
      t.engine.world.daemon.attempts = s.engine.world.daemon.attempts ∧
      t.engine.world.daemon.architectAuthority = s.engine.world.daemon.architectAuthority := by
  cases step
  cases ‹V7.Step _ _ _ _›
  cases ‹Move _ _ _ _›
  exact ⟨rfl, rfl, rfl, rfl⟩

private theorem wakeSourceFrame {s t : RuleRunner.State} {p e issue}
    (step : RuleRunner.Step Original s p e t) (seen : timedEvent e = some (wakeLabel issue)) :
    t.native.duties.sources = s.native.duties.sources := by
  have ordinary (s : RuleRunner.State) (after : TimedFleet.State) :
      (s.native.captureFleet s.fleet (wakeLabel issue) after).duties.sources = s.native.duties.sources := by
    simp [RuleRunner.NativeState.captureFleet, NativeDuties.State.captureFleet, wakeLabel]
  rcases wakeRouting seen with rfl | rfl
  · cases step <;> exact ordinary _ _
  · cases step
    change (s.native.captureGap s.fleet (.fleet (wakeLabel issue)) _).duties.sources = s.native.duties.sources
    unfold RuleRunner.NativeState.captureGap
    split
    · rfl
    · exact ordinary _ _

/-- Clearing the registration is not consumption of its answer duty and
is not a reader transition. The actual wake changes neither source table,
Dispatch state, agent intent, nor the installed reader attempt. -/
theorem selectedWakeKeepsDebtAndReader (r : Runner Original) (n : Nat) (issue : IssueId)
    (seen : Seen r n (wakeLabel issue)) :
    (r.state (n + 1)).native.duties.sources = (r.state n).native.duties.sources ∧
    (world (r.state (n + 1))).dispatch = (world (r.state n)).dispatch ∧
    (world (r.state (n + 1))).agents = (world (r.state n)).agents ∧
    (world (r.state (n + 1))).daemon.attempts = (world (r.state n)).daemon.attempts ∧
    (world (r.state (n + 1))).daemon.architectAuthority = (world (r.state n)).daemon.architectAuthority := by
  change timedEvent (r.event n) = some (wakeLabel issue) at seen
  have actual := r.nativeStepAt n (r.event n) rfl (by intro a bad; rw [bad] at seen; cases seen)
  have pinned : r.policy n = Original := by simp [Runner.policy]
  rw [pinned] at actual
  exact ⟨wakeSourceFrame actual seen, wakeDispatchFrame (TimedFleet.projectsFleet (wakeTimed actual seen))⟩

#print axioms selectedWakeKeepsDebtAndReader

end Engine.V7.Contracts.Proofs.R9
