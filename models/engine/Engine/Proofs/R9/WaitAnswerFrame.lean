import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private def PlainAnswer (e : TimedFleet.Event) : Prop :=
  ∃ ask, e = .base (.engine (.engine (.answerAsk ask)))

private def SameAnswers (s t : TimedFleet.State) : Prop :=
  (NativeDuties.world t).dispatch.personAnswers = (NativeDuties.world s).dispatch.personAnswers

private theorem coreKeepsAnswers {s t : V7.State} {p e} (move : V7.Step s p e t)
    (notAnswer : ∀ ask, e ≠ .engine (.answerAsk ask)) :
    t.world.dispatch.personAnswers = s.world.dispatch.personAnswers := by
  cases move <;> try rfl
  case engine =>
    cases ‹Move _ _ _ _› <;> try rfl
    exact (notAnswer _ rfl).elim

private theorem fleetKeepsAnswers {s t : Fleet.State} {p e} (move : Fleet.Step s p e t)
    (notAnswer : ∀ ask, e ≠ .engine (.engine (.answerAsk ask))) :
    t.engine.world.dispatch.personAnswers = s.engine.world.dispatch.personAnswers := by
  cases move <;> try rfl
  case engine =>
    exact coreKeepsAnswers (by assumption) (fun _ h => notAnswer _ (congrArg Fleet.Action.engine h))
  case work =>
    cases ‹WorkStep _ _ _ _› <;> first | rfl | contradiction | skip
    expose_names
    cases duty <;> cases commit <;> rfl
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first | rfl | contradiction | skip
    cases ‹TerminalCommit _ _ _› <;> rfl
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> first | rfl | contradiction | skip
    expose_names
    change ((s.admission.answer r).2).dispatch.personAnswers = s.engine.world.dispatch.personAnswers
    unfold Admission.State.answer
    split
    · rfl
    · split
      · split <;> rfl
      · rfl

private theorem timedKeepsAnswers {s t : TimedFleet.State} {p e} (move : TimedFleet.Step s p e t)
    (notAnswer : ¬ PlainAnswer e) : SameAnswers s t := by
  apply fleetKeepsAnswers (TimedFleet.projectsFleet move)
  intro ask equal
  apply notAnswer
  cases e <;> first | exact ⟨ask, congrArg TimedFleet.Event.base equal⟩ | cases equal

private theorem plainAnswerForbidden {s : RuleRunner.State} {t : TimedFleet.State} {e : TimedFleet.Event}
    (limits : Limits) (config : s.native.limits = some limits)
    (native : Original.permitsNativeFleet s e t) : ¬ PlainAnswer e := by
  rintro ⟨ask, rfl⟩
  unfold RuleRunner.Rules.permitsNativeFleet at native
  rw [config] at native
  exact native.2

private theorem gapAnswerForbidden {s : RuleRunner.State} {t : TimedFleet.State} {e : TimedFleet.Event}
    (limits : Limits) (config : s.native.limits = some limits)
    (native : Original.permitsNativeGap s (.fleet e) t) : ¬ PlainAnswer e := by
  unfold RuleRunner.Rules.permitsNativeGap at native
  rw [config] at native
  exact plainAnswerForbidden limits config native

private theorem finalizedKeepsAnswers {allow} {s t : NativeFinalization.State} {a b p e}
    (step : NativeFinalization.StepWith allow s a p e t b) : SameAnswers a b := by
  cases step <;> try rfl
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> rfl
  case record => unfold NativeFinalization.recordFleet; split <;> rfl

private def AnswerFrame (s t : RuleRunner.State) (e : RuleRunner.Event) (ask : Nat) : Prop :=
  ((world s).dispatch.personAnswers ask = none → (world t).dispatch.personAnswers ask = some () →
    ∃ owed payload, e = .duties (.answer ask owed) ∧ (world s).dispatch.personAsks ask = some payload) ∧
  ((world s).dispatch.personAnswers ask = some () → (world t).dispatch.personAnswers ask = some ())

private theorem sameAnswerFrame {s t : RuleRunner.State} {e ask}
    (same : SameAnswers s.fleet t.fleet) : AnswerFrame s t e ask := by
  constructor
  · intro absent written
    have impossible := absent.symm.trans ((congrFun same ask).symm.trans written)
    cases impossible
  · intro present
    exact (congrFun same ask).trans present

private theorem nativeAnswerFrame {s t : RuleRunner.State} {p e}
    (move : RuleRunner.Step Original s p e t) (limits : Limits) (config : s.native.limits = some limits)
    (ask : Nat) : AnswerFrame s t e ask := by
  cases move <;> try exact sameAnswerFrame rfl
  case fleet => exact sameAnswerFrame (timedKeepsAnswers (Audit.originalStep (by assumption))
    (plainAnswerForbidden limits config (by assumption)))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact sameAnswerFrame (timedKeepsAnswers (by assumption) (plainAnswerForbidden limits config (by assumption)))
      | (cases ‹AdmissionControls.DispatchObservation _ _ _› <;> exact sameAnswerFrame rfl)
      | (expose_names; cases mutant)
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with actual | ⟨_, observation⟩
    · exact sameAnswerFrame (timedKeepsAnswers actual (plainAnswerForbidden limits config (by assumption)))
    · cases observation <;> exact sameAnswerFrame rfl
  case gap =>
    expose_names
    cases move <;> first
      | exact sameAnswerFrame rfl
      | exact sameAnswerFrame (timedKeepsAnswers (by assumption) (gapAnswerForbidden limits config (by assumption)))
      | exact sameAnswerFrame (timedKeepsAnswers (by assumption) (by rintro ⟨_, bad⟩; cases bad))
  case acceptReady | recoverReady =>
    expose_names
    cases receives
    apply sameAnswerFrame
    unfold SameAnswers NativeDuties.world NativeTiming.acceptReady
    split <;> rfl
  case workerClock => expose_names; cases move <;> exact sameAnswerFrame rfl
  case workerDueSource => expose_names; cases move <;> exact sameAnswerFrame rfl
  case drain =>
    expose_names
    cases move <;> first | exact sameAnswerFrame rfl | contradiction | skip
    case cancelWorkerReservation =>
      unfold NativeDrain.writeWorkerRedecision
      split <;> exact sameAnswerFrame rfl
  case dutyInput =>
    expose_names
    cases move <;> try exact sameAnswerFrame rfl
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    expose_names
    cases duty <;> exact sameAnswerFrame rfl
  case trainInput => expose_names; cases move <;> first | exact sameAnswerFrame rfl |
    exact sameAnswerFrame (finalizedKeepsAnswers (by assumption))
  case finalization => exact sameAnswerFrame (finalizedKeepsAnswers (by assumption))
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact sameAnswerFrame (timedKeepsAnswers (Audit.originalStep publish) (by rintro ⟨_, bad⟩; cases bad))
    · exact sameAnswerFrame rfl
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact sameAnswerFrame rfl
    case delivery => expose_names; cases duty <;> exact sameAnswerFrame rfl
    case finalized =>
      expose_names
      have frame := finalizedKeepsAnswers recorded
      exact sameAnswerFrame (show SameAnswers _ _ from frame)
    case answer actual obligation payload openAsk _ _ _ _ =>
      constructor
      · intro absent written
        by_cases same : ask = actual
        · subst actual
          exact ⟨obligation, payload, rfl, openAsk⟩
        · change put (world s).dispatch.personAnswers actual (some ()) ask = some () at written
          rw [put, ite_eq_right same, absent] at written
          cases written
      · intro prior
        change put (world s).dispatch.personAnswers actual (some ()) ask = some ()
        by_cases same : ask = actual <;> simp [put, same, prior]

/-- In a configured composed run, the matching typed answer is the only
edge that changes any unanswered person ask to answered. -/
theorem configuredAnswerOrigin (r : Runner Original) (n ask : Nat) (limits : Limits)
    (config : (r.state n).native.limits = some limits)
    (absent : (world (r.state n)).dispatch.personAnswers ask = none)
    (written : (world (r.state (n + 1))).dispatch.personAnswers ask = some ()) :
    ∃ owed payload, r.event n = .duties (.answer ask owed) ∧
      (world (r.state n)).dispatch.personAsks ask = some payload := by
  cases tag : r.senderEvent n with
  | none =>
    have valid := r.valid n
    rw [tag] at valid
    have native : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := by
      simpa only [Runner.policy, ite_self] using (valid.1 : RuleRunner.Step (r.policy n) _ _ _ _)
    exact (nativeAnswerFrame native limits config ask).1 absent written
  | some action =>
    rw [((r.senderMoveAt n action).mp tag).2.1, absent] at written
    cases written

/-- Once Dispatch records the exact person's answer, neither a newer ask
nor a mode change can erase it. -/
theorem configuredAnswerPersists (r : Runner Original) (n ask : Nat) (limits : Limits)
    (configured : ∀ m, (r.state m).native.limits = some limits)
    (present : (world (r.state n)).dispatch.personAnswers ask = some ()) :
    ∀ m ≥ n, (world (r.state m)).dispatch.personAnswers ask = some () := by
  intro m later
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => exact present
  | succ k ih =>
    cases tag : r.senderEvent (n + k) with
    | none =>
      have valid := r.valid (n + k)
      rw [tag] at valid
      have step : RuleRunner.Step Original (r.state (n + k)) (r.owner (n + k)) (r.event (n + k))
          (r.state (n + k + 1)) := by
        simpa only [Runner.policy, ite_self] using (valid.1 : RuleRunner.Step (r.policy (n + k)) _ _ _ _)
      exact (nativeAnswerFrame step limits (configured (n + k)) ask).2 ih
    | some action =>
      change (world (r.state (n + k + 1))).dispatch.personAnswers ask = some ()
      rw [((r.senderMoveAt (n + k) action).mp tag).2.1]
      exact ih

#print axioms configuredAnswerPersists
#print axioms configuredAnswerOrigin

end Engine.V7.Contracts.Proofs.R9
