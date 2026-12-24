import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private def KeepsNudges (s t : World) : Prop :=
  ∀ id stamp, s.daemon.nudged id = some stamp → t.daemon.nudged id = some stamp

private theorem sameNudges {s t : World} (same : t.daemon.nudged = s.daemon.nudged) : KeepsNudges s t := by
  intro id stamp prior
  rw [same]
  exact prior

private theorem moveKeepsNudges {s t : World} {p e} (step : Move s p e t) : KeepsNudges s t := by
  cases step <;> try exact sameNudges rfl
  case nudgeArchitect id now owed attempt stored debtOpen due once running =>
    intro query stamp prior
    by_cases same : query = id
    · subst query
      rw [once] at prior
      cases prior
    · simpa only [put, ite_eq_right same] using prior

private theorem fleetKeepsNudges {s t : Fleet.State} {p e} (step : Fleet.Step s p e t) :
    KeepsNudges s.engine.world t.engine.world := by
  cases step <;> try exact sameNudges rfl
  case engine => exact moveKeepsNudges (V7.projectsWorldStep (by assumption))
  case work =>
    cases ‹WorkStep _ _ _ _› <;> first | exact sameNudges rfl | contradiction | exact moveKeepsNudges (by assumption)
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first | exact sameNudges rfl | contradiction |
      exact moveKeepsNudges (TerminalCommit.worldMove (by assumption))
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> first | exact sameNudges rfl | contradiction | skip
    case answer =>
      unfold Admission.State.answer
      split <;> try exact sameNudges rfl
      split <;> try exact sameNudges rfl
      split <;> exact sameNudges rfl

private theorem timedKeepsNudges {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t) :
    KeepsNudges (NativeDuties.world s) (NativeDuties.world t) := fleetKeepsNudges (TimedFleet.projectsFleet step)

private theorem finalizationKeepsNudges {allow} {s t : NativeFinalization.State} {a b p e}
    (step : NativeFinalization.StepWith allow s a p e t b) :
    KeepsNudges (NativeDuties.world a) (NativeDuties.world b) := by
  cases step <;> try exact sameNudges rfl
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> exact sameNudges rfl
  case record => unfold NativeFinalization.recordFleet; split <;> exact sameNudges rfl

private theorem dutyKeepsNudges {s t : NativeDuties.State} {a b za zb p e}
    (step : NativeDuties.Step s a za p e t b zb) : KeepsNudges (NativeDuties.world a) (NativeDuties.world b) := by
  cases step <;> try exact sameNudges rfl
  case delivery => expose_names; cases duty <;> exact sameNudges rfl
  case finalized =>
    expose_names
    have frame := finalizationKeepsNudges recorded
    exact frame

private theorem observedKeepsNudges {s t : TimedFleet.State} {e}
    (step : AdmissionControls.DispatchObservation s e t) : KeepsNudges (NativeDuties.world s) (NativeDuties.world t) := by
  cases step <;> exact sameNudges rfl

private theorem nativeKeepsNudges {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p e t) : KeepsNudges (world s) (world t) := by
  cases step <;> try exact sameNudges rfl
  case fleet => exact timedKeepsNudges (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact timedKeepsNudges (by assumption)
      | exact observedKeepsNudges (by assumption)
      | (expose_names; cases mutant)
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with native | ⟨_, observed⟩
    · exact timedKeepsNudges native
    · exact observedKeepsNudges observed
  case gap => expose_names; cases move <;> first | exact sameNudges rfl | exact timedKeepsNudges (by assumption)
  case acceptReady | recoverReady =>
    expose_names
    cases receives
    apply sameNudges
    change (NativeDuties.world (NativeTiming.acceptReady s.fleet _ _ _)).daemon.nudged =
      (NativeDuties.world s.fleet).daemon.nudged
    unfold NativeDuties.world NativeTiming.acceptReady
    split <;> rfl
  case workerClock => expose_names; cases move <;> exact sameNudges rfl
  case workerDueSource => expose_names; cases move <;> exact sameNudges rfl
  case drain =>
    expose_names
    cases move <;> first | exact sameNudges rfl | contradiction | skip
    case cancelWorkerReservation =>
      unfold NativeDrain.writeWorkerRedecision
      split <;> exact sameNudges rfl
  case applyCarriedWorkerNudge attempt owed stamp allowed =>
    obtain ⟨record, _, _, _, _, _, _, _, fresh, _⟩ := allowed
    intro query old prior
    by_cases same : query = owed
    · subst query
      change (NativeDrain.world s.fleet).daemon.nudged owed = some old at prior
      cases fresh.symm.trans prior
    · change put (world s).daemon.nudged owed (some stamp) query = _
      rw [put, ite_eq_right same]
      exact prior
  case dutyInput => expose_names; cases move <;> first | exact sameNudges rfl | exact dutyKeepsNudges (by assumption)
  case trainInput => expose_names; cases move <;> first | exact sameNudges rfl | exact finalizationKeepsNudges (by assumption)
  case duties => exact dutyKeepsNudges (by assumption)
  case finalization => exact finalizationKeepsNudges (by assumption)
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedKeepsNudges (Audit.originalStep publish)
    · exact sameNudges rfl
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault

/-- The durable nudge cannot be cleared by replay, a retention, or a
mode cutover. -/
theorem recordedNudgePersists (r : Runner Original) (n id stamp : Nat)
    (prior : (world (r.state n)).daemon.nudged id = some stamp) :
    ∀ m ≥ n, (world (r.state m)).daemon.nudged id = some stamp := by
  intro m later
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => exact prior
  | succ k ih =>
    cases sender : r.senderEvent (n + k) with
    | none =>
      have actual := r.valid (n + k)
      rw [sender] at actual
      have step : RuleRunner.Step Original (r.state (n + k)) (r.owner (n + k)) (r.event (n + k))
          (r.state (n + k + 1)) := by
        simpa only [Runner.policy, ite_self] using (actual.1 : RuleRunner.Step (r.policy (n + k)) _ _ _ _)
      exact nativeKeepsNudges step id stamp ih
    | some a =>
      change (world (r.state (n + k + 1))).daemon.nudged id = some stamp
      rw [((r.senderMoveAt (n + k) a).mp sender).2.1]
      exact ih

private abbrev nudgeLabel (id : Nat) : TimedFleet.Event := .base (.engine (.engine (.nudgeArchitect id)))

private theorem nudgeRouting {e : RuleRunner.Event} {id : Nat} (label : timedEvent e = some (nudgeLabel id)) :
    e = .fleet (nudgeLabel id) ∨ e = .gap (.fleet (nudgeLabel id)) := by
  cases e <;> try contradiction
  case fleet e => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj label))
  case gap e =>
    cases e <;> try contradiction
    exact Or.inr (congrArg (fun a => RuleRunner.Event.gap (.fleet a)) (Option.some.inj label))
  case duties e =>
    cases e with
    | delivery duty id => cases duty <;> cases label
    | _ => cases label
  case dutyInput duty _ => cases duty <;> cases label
  all_goals cases label

private theorem nudgeTimed {s t : RuleRunner.State} {p e id}
    (step : RuleRunner.Step Original s p e t) (label : timedEvent e = some (nudgeLabel id)) :
    TimedFleet.Step s.fleet p (nudgeLabel id) t.fleet := by
  rcases nudgeRouting label with rfl | rfl
  · cases step with
    | fleet => exact Audit.originalStep (by assumption)
    | admission =>
      cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first | assumption |
        (cases ‹AdmissionControls.DispatchObservation _ _ _›) | (expose_names; cases mutant)
    | parent =>
      rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
      · exact actual
      · cases observed
  · cases step
    cases ‹GapControls.Step _ _ _ _ _›
    assumption

private theorem nudgeWrites {s t : Fleet.State} {p id}
    (step : Fleet.Step s p (.engine (.engine (.nudgeArchitect id))) t) :
    s.engine.world.daemon.nudged id = none ∧ ∃ stamp, t.engine.world.daemon.nudged id = some stamp := by
  cases step
  cases ‹V7.Step _ _ _ _›
  cases ‹Move _ _ _ _›
  expose_names
  exact ⟨by assumption, now, by simp [put]⟩

private theorem nudgeAt (r : Runner Original) (n id : Nat) (nudge : Nudged r n id) :
    (world (r.state n)).daemon.nudged id = none ∧ ∃ stamp, (world (r.state (n + 1))).daemon.nudged id = some stamp := by
  change timedEvent (r.event n) = some (nudgeLabel id) at nudge
  have actual := r.nativeStepAt n (r.event n) rfl (by intro a bad; rw [bad] at nudge; cases nudge)
  have pinned : r.policy n = Original := by simp [Runner.policy]
  rw [pinned] at actual
  exact nudgeWrites (TimedFleet.projectsFleet (nudgeTimed actual nudge))

/-- A daemon cannot nudge the same obligation twice, even if its reader
retires or it moves through another mode generation. -/
theorem obligationNudgedOnce (r : Runner Original) {n m id : Nat}
    (first : Nudged r n id) (second : Nudged r m id) : n = m := by
  obtain ⟨emptyFirst, stamp, storedFirst⟩ := nudgeAt r n id first
  obtain ⟨emptySecond, laterStamp, storedSecond⟩ := nudgeAt r m id second
  rcases Nat.lt_trichotomy n m with before | same | after
  · have stored := recordedNudgePersists r (n + 1) id stamp storedFirst m (by omega)
    rw [emptySecond] at stored
    cases stored
  · exact same
  · have stored := recordedNudgePersists r (m + 1) id laterStamp storedSecond n (by omega)
    rw [emptyFirst] at stored
    cases stored

#print axioms recordedNudgePersists
#print axioms obligationNudgedOnce

end Engine.V7.Contracts.Proofs.R9
