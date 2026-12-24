import Engine.Proofs.R12_20.ReparentReturn

namespace Engine.V7.Proofs.R12_20.ReservationReopening

open Engine.V6 Contracts TimedFleet R12b.ParentTrace FairContinuation

def widenEngine (s : V7.State) : V7.State := { s with capacity := 2 }
def widenFleet (s : Fleet.State) : Fleet.State := { s with engine := widenEngine s.engine }
def widenTimed (s : TimedFleet.State) : TimedFleet.State := { s with fleet := widenFleet s.fleet }
def widen (s : RuleRunner.State) : RuleRunner.State := { s with fleet := widenTimed s.fleet }

private def widenAdmission (s : Admission.State) : Admission.State := { s with capacity := 2 }

private theorem widenEngineStep {s t : V7.State} {p e} (h : V7.Step s p e t)
    (allowed : Fleet.allowCore e) : V7.Step (widenEngine s) p e (widenEngine t) := by
  cases h
  case overdueChild =>
    expose_names
    exact .overdueChild _ key eligibleAt now limit deadline cause current queued unadmitted due episode new
  case reportRepeatedFailure =>
    expose_names
    exact .reportRepeatedFailure _ key now limit deadline r cause current recorded failed new
  all_goals first | exact (False.elim allowed) | (constructor <;> assumption)

private theorem widenAdmissionStep {s t : Admission.State} {p e} (h : Admission.Step s p e t)
    (small : s.capacity ≤ 2) : Admission.Step (widenAdmission s) p e (widenAdmission t) := by
  cases h
  case worldEvent =>
    expose_names
    cases act <;> exact .worldEvent _ _ after _ move allowed
  all_goals try solve | (constructor <;> assumption)
  all_goals expose_names
  case reserve => exact .reserve _ i id x route eligible (Nat.lt_of_lt_of_le free small) fresh rank

private inductive Ordinary : TimedFleet.Event → Prop where
  | engine (a : V7.Action) (notReboot : a ≠ .engine .reboot) : Ordinary (.base (.engine a))
  | admission (a : Admission.Action) : Ordinary (.base (.admission a))
  | start (k : EscalationKey) (id : Nat) : Ordinary (.start k id)
  | send (id : Nat) : Ordinary (.send id)
  | tick : Ordinary .tick

private theorem widenedEngineFleet {s t : Fleet.State} {p a} (step : Fleet.Step s p (.engine a) t) :
    Fleet.Step (widenFleet s) p (.engine a) (widenFleet t) := by
  cases step
  exact .engine _ _ _ _ (widenEngineStep (by assumption) (by assumption)) (by assumption) (by assumption)

private theorem widenedAdmissionFleet {s t : Fleet.State} {p a} (step : Fleet.Step s p (.admission a) t)
    (small : s.engine.capacity ≤ 2) : Fleet.Step (widenFleet s) p (.admission a) (widenFleet t) := by
  cases step
  expose_names
  exact .admission (widenFleet s) p a (widenAdmission next)
    (widenAdmissionStep (s := s.admission) (t := next) (p := p) (e := a) (by assumption) small)
    (by assumption) (by assumption)

private theorem widenTimedStep {s t : TimedFleet.State} {p e} (h : TimedFleet.Step s p e t)
    (ordinary : Ordinary e) (small : s.fleet.engine.capacity ≤ 2) :
    TimedFleet.Step (widenTimed s) p e (widenTimed t) := by
  cases h
  case base =>
    expose_names
    cases ordinary with
    | engine a notReboot =>
      rw [TimedFleet.afterBaseEngine _ _ _ notReboot]
      have edge := TimedFleet.Step.base (widenTimed s) _ _ _ (widenedEngineFleet move) allowed guard
      rw [TimedFleet.afterBaseEngine _ _ _ notReboot] at edge
      exact edge
    | admission a => exact .base _ _ _ _ (widenedAdmissionFleet move small) allowed guard
  case tick => exact .tick _
  case start => exact .start _ _ _ _ (widenedEngineFleet (by assumption)) (by assumption) (by assumption) (by assumption) (by assumption)
  case send => exact .send _ _ _ _ (by assumption) (widenedEngineFleet (by assumption))
  all_goals cases ordinary

private theorem widenObserved {s t : TimedFleet.State} {e} (h : AdmissionControls.DispatchObservation s e t) :
    AdmissionControls.DispatchObservation (widenTimed s) e (widenTimed t) := by
  cases h <;> constructor <;> assumption

private theorem widerNativeFleet {s t : RuleRunner.State} {p e} (h : RuleRunner.Step Original s p (.fleet e) t)
    (ordinary : Ordinary e) (small : (fleet s).engine.capacity ≤ 2) : RuleRunner.Step Original (widen s) p (.fleet e) (widen t) := by
  cases h
  case fleet =>
    expose_names
    exact .fleet _ (.native (widenTimedStep (Audit.originalStep move) ordinary small)) keepsMode untracked permits parent native drain
  case parent =>
    expose_names
    cases move with
    | native actual kept => exact .parent _ (.native (widenTimedStep actual ordinary small) kept) keepsMode untracked permits native drain
    | observed observed => exact .parent _ (.observed (widenObserved observed)) keepsMode untracked permits native drain
    | dropsOverdueChildDuty _ _ fault => cases fault
  case admission =>
    expose_names
    cases move with
    | native actual => exact .admission _ (.native (widenTimedStep actual ordinary small)) keepsMode untracked permits parent native drain
    | observed observed => exact .admission _ (.observed (widenObserved observed)) keepsMode untracked permits parent native drain
    | missesProtectedVerdict => cases (by assumption : Original.admission = .missesProtectedVerdict)
    | ignoresGrantRevision => cases (by assumption : Original.admission = .ignoresGrantRevision)
    | commitsStoppedGrant => cases (by assumption : Original.admission = .commitsStoppedGrant)
    | startsWithoutReservation => cases (by assumption : Original.admission = .startsWithoutReservation)
  case dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

private theorem widerEligibility {s t : RuleRunner.State} {p : Part} {v : RuleRunner.EligibilityVerdict}
    (h : RuleRunner.Step Original s p (.eligibility v) t) (small : (fleet s).engine.capacity ≤ 2) :
    RuleRunner.Step Original (widen s) p (.eligibility v) (widen t) := by
  cases h
  expose_names
  rcases applied with ⟨intact, rfl⟩ | ⟨fault, _⟩
  · exact .eligibility _ v authorized (.native (widenTimedStep (Audit.originalStep publish) (.admission _) small))
      payload (Or.inl ⟨intact, rfl⟩) keepsMode drain
  · cases source : v.source <;> simp [RuleRunner.Rules.losesVerdict, source] at fault

private theorem widerReady {s t : RuleRunner.State} {p : Part} {id : Nat}
    (h : RuleRunner.Step Original s p (.acceptReady id) t) : RuleRunner.Step Original (widen s) p (.acceptReady id) (widen t) := by
  cases h
  expose_names
  cases enough : ticket.role <;> exact .acceptReady _ _ ticket next buffered pending sent current timely receives keepsMode drain

private theorem widerParentDelivery {s t : RuleRunner.State} {k : ParentDutyKey} {id : Nat} {p : Part}
    (h : RuleRunner.Step Original s p (.dutyInput (.parent k) id) t) :
    RuleRunner.Step Original (widen s) p (.dutyInput (.parent k) id) (widen t) := by
  cases h
  expose_names
  cases move
  case deliver =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    exact .dutyInput _ (.deliver (.delivery _ _ _ _ _ _ (by assumption) (by assumption) (by assumption) (by assumption)))
      (by assumption) (by assumption)
  case ignore =>
    apply RuleRunner.Step.dutyInput _ (.ignore _ _ _ _ _ ?_) (by assumption) (by assumption)
    rintro ⟨_, _, _, h⟩
    cases h
    exact (by assumption : ¬ ∃ n t z, NativeDuties.Step _ _ _ _ _ n t z)
      ⟨_, _, _, .delivery s.native.duties s.fleet s.native.finalization (.parent k) id _
        (by assumption) (by assumption) (by assumption) (by assumption)⟩
  case drop => contradiction

private theorem widerSender {s : RuleRunner.State} {p action a b} (h : RuleRunner.SenderStep s a p action b) :
    RuleRunner.SenderStep (widen s) a p action b := by
  cases h <;> constructor <;> assumption

private theorem widerUrgency {s : RuleRunner.State} {e : RuleRunner.Event} (h : RuleRunner.NativeUrgency.permits Original s e) :
    RuleRunner.NativeUrgency.permits Original (widen s) e := h

private def Replayable (e : RuleRunner.Event) (action : Option RuleRunner.SenderAction) : Prop :=
  match action, e with
  | some _, _ => True
  | none, .fleet e => Ordinary e
  | none, .eligibility _ | none, .acceptReady _ | none, .ingress _ | none, .dutyInput (.parent _) _ => True
  | none, _ => False

private theorem widerComposed {s t : RuleRunner.State} {a b : RuleRunner.SenderState}
    {p : Part} {e : RuleRunner.Event} {action : Option RuleRunner.SenderAction}
    (h : ComposedStep Original s a p e action t b) (small : (fleet s).engine.capacity ≤ 2)
    (replayable : Replayable e action) :
    ComposedStep Original (widen s) a p e action (widen t) b := by
  cases action with
  | some action =>
    change e = .sender action ∧ RuleRunner.SenderMove s a p action t b ∧
      RuleRunner.NativeUrgency.permits Original s e at h
    exact ⟨h.1, ⟨congrArg widen h.2.1.1, widerSender h.2.1.2⟩, widerUrgency h.2.2⟩
  | none =>
    change RuleRunner.Step Original s p e t ∧ b = a ∧ RuleRunner.NativeUrgency.permits Original s e at h
    refine ⟨?_, h.2.1, widerUrgency h.2.2⟩
    have step := h.1
    cases e <;> try exact (False.elim replayable)
    case fleet e => exact widerNativeFleet step replayable small
    case eligibility v => exact widerEligibility step small
    case acceptReady id => exact widerReady step
    case ingress e => cases step; exact .ingress _ _ (by assumption)
    case dutyInput d id =>
      cases d <;> try exact (False.elim replayable)
      exact widerParentDelivery step

private def source (m : OpaqueMerge.State) := parentMatchedPrefix m false

private theorem wideValid (m : OpaqueMerge.State) (n : Nat) (before : n < 27) :
    ComposedStep Original (widen ((source m).state n)) ((source m).sender n) ((source m).owner n)
      ((source m).event n) ((source m).senderEvent n) (widen ((source m).state (n+1))) ((source m).sender (n+1)) := by
  have valid := (source m).valid n before
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later
  all_goals try omega
  all_goals
    apply widerComposed valid
    · change 1 ≤ 2
      decide
    · first
      | exact True.intro
      | exact Ordinary.engine _ (by intro h; cases h)
      | exact Ordinary.admission _
      | exact Ordinary.start _ _
      | exact Ordinary.send _
      | exact Ordinary.tick

/-- Replay the established boot and decision-duty history with a second
available slot. Every early observation and accepted input is unchanged. -/
def capacityTwoPrefix (m : OpaqueMerge.State) : Prefix Original 27 where
  state n := widen ((source m).state n)
  sender := (source m).sender
  owner := (source m).owner
  event := (source m).event
  senderEvent := (source m).senderEvent
  valid := wideValid m

#print axioms capacityTwoPrefix

theorem chooseInTwoSlots (m : OpaqueMerge.State) :
    ComposedStep Original (widen ((returnSegment m).state 0)) (parentTailMail false) .agent
      (.fleet (.base (.engine (.decide duty)))) none (widen ((returnSegment m).state 1)) (parentTailMail false) ∧
    ComposedStep Original (widen ((returnSegment m).state 1)) (parentTailMail false) .dispatch
      (.fleet (.base (.engine (.commitParentChoice duty)))) none (widen ((returnSegment m).state 2)) (parentTailMail false) := by
  have a := (returnSegment m).valid 0 (by decide)
  have b := (returnSegment m).valid 1 (by decide)
  constructor
  · apply widerComposed a
    · change 1 ≤ 2
      decide
    · exact Ordinary.engine (.decide duty) (by intro h; cases h)
  · apply widerComposed b
    · change 1 ≤ 2
      decide
    · exact Ordinary.engine (.commitParentChoice duty) (by intro h; cases h)

#print axioms chooseInTwoSlots

end Engine.V7.Proofs.R12_20.ReservationReopening
