import Engine.Proofs.R9A.FreshNativeId

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

/-- Every committed request can name a worker, but a finite prefix writes
only finitely many such IDs, across all issues and request keys. -/
def FiniteWorkerClaims (s : World) : Prop :=
  ∃ ids : List SessionId, ∀ issue req work, s.dispatch.work issue req = some work → work.worker ∈ ids

private theorem writeWorkSupports {x : V3.IssueRow} {current actor : Nat} {req : V3.RequestKey}
    {work seen : V3.WorkRequest} {prior fresh : V3.WorkRecord} {j : V3.RequestKey}
    (write : V3.writeWork x current actor req work prior = some fresh) (found : fresh j = some seen) :
    seen = work ∨ prior j = some seen := by
  unfold V3.writeWork at write
  split at write
  · cases old : prior req with
    | none =>
      rw [old] at write
      have same : put prior req (some work) = fresh := Option.some.inj write
      subst fresh
      by_cases addressed : j = req
      · subst j
        exact Or.inl (Option.some.inj (by simpa [put] using found)).symm
      · exact Or.inr (by simpa [put, addressed] using found)
    | some present =>
      rw [old] at write
      split at write
      · cases Option.some.inj write
        exact Or.inr found
      · cases write
  · cases write

private theorem coreClaimSupport {s t : World} {p e} (step : Move s p e t)
    (finite : FiniteWorkerClaims s) : FiniteWorkerClaims t := by
  cases step <;> try exact finite
  case commitWork =>
    expose_names
    obtain ⟨ids, covered⟩ := finite
    refine ⟨d.work.worker :: ids, ?_⟩
    intro i req work found
    by_cases addressed : i = owed.key.issue
    · subst i
      have wrote : record req = some work := by simpa only [ite_eq_left rfl] using found
      rcases writeWorkSupports check wrote with same | prior
      · subst work
        exact List.mem_cons_self ..
      · exact List.mem_cons_of_mem _ (covered _ _ _ prior)
    · have prior : s.dispatch.work i req = some work := by simpa only [ite_eq_right addressed] using found
      exact List.mem_cons_of_mem _ (covered _ _ _ prior)

private theorem fleetClaimSupport {f g : Fleet.State} {p e} (step : Fleet.Step f p e g)
    (finite : FiniteWorkerClaims f.engine.world) : FiniteWorkerClaims g.engine.world := by
  cases step <;> try exact finite
  case engine => exact coreClaimSupport (Engine.V7.projectsWorldStep (by assumption)) finite
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> try exact finite
    case answer =>
      simp only [Fleet.State.applyAdmission, Admission.State.answer]
      split <;> try exact finite
      split <;> try exact finite
      split <;> exact finite
    case worldEvent => exact coreClaimSupport (by assumption) finite
    case external => contradiction
  case work =>
    cases ‹WorkStep _ _ _ _› <;> first
    | exact finite
    | contradiction
    | exact coreClaimSupport (Engine.V7.projectsWorldStep (by assumption)) finite
    | exact coreClaimSupport (by assumption) finite
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first
    | exact finite
    | contradiction
    | exact coreClaimSupport (Engine.V7.projectsWorldStep (by assumption)) finite
    | exact coreClaimSupport (TerminalCommit.worldMove (by assumption)) finite

private theorem timedClaimSupport {f g : TimedFleet.State} {p e} (step : TimedFleet.Step f p e g)
    (finite : FiniteWorkerClaims (NativeDrain.world f)) : FiniteWorkerClaims (NativeDrain.world g) :=
  fleetClaimSupport (TimedFleet.projectsFleet step) finite

private theorem observedClaimSupport {f g : TimedFleet.State} {e} (step : AdmissionControls.DispatchObservation f e g)
    (finite : FiniteWorkerClaims (NativeDrain.world f)) : FiniteWorkerClaims (NativeDrain.world g) := by
  cases step <;> exact finite

private theorem finalizationClaimSupport {flag s t f next p event} (step : NativeFinalization.StepWith flag s f p event t next)
    (finite : FiniteWorkerClaims (NativeDrain.world f)) : FiniteWorkerClaims (NativeDrain.world next) := by
  cases step <;> try exact finite
  · unfold NativeFinalization.observeOpenFleet
    split <;> exact finite
  · unfold NativeFinalization.recordFleet
    split <;> exact finite

private theorem nativeClaimSupport {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p e t)
    (finite : FiniteWorkerClaims (world s)) : FiniteWorkerClaims (world t) := by
  cases step <;> try exact finite
  case fleet => exact timedClaimSupport (Audit.originalStep (by assumption)) finite
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedClaimSupport (by assumption) finite
    | exact observedClaimSupport (by assumption) finite
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
    | exact finite
    | exact timedClaimSupport (by assumption) finite
    | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
    · exact timedClaimSupport actual finite
    · exact observedClaimSupport observed finite
  case acceptReady =>
    cases ‹Move _ .daemon (.receiveRunning _) _›
    unfold NativeTiming.acceptReady
    split <;> exact finite
  case recoverReady =>
    cases ‹Move _ .daemon (.receiveRunning _) _›
    unfold NativeTiming.acceptReady
    split <;> exact finite
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> simp only [RuleRunner.Rules.afterWorkerClock] <;> exact finite
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact finite
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first | exact finite | exact timedClaimSupport (by assumption) finite
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact finite
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact finite
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with accepted | ⟨_, rfl⟩
    · exact finalizationClaimSupport accepted finite
    · exact finite
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact finite
    case delivery => contradiction
    case finalized =>
      expose_names
      exact finalizationClaimSupport recorded finite
  case finalization => exact finalizationClaimSupport (by assumption) finite
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedClaimSupport (Audit.originalStep (by assumption)) finite
    · exact finite
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *

theorem bootedWorkerClaimsFinite (r : Runner Original) (boot : Boots r) (n : Nat) :
    FiniteWorkerClaims (world (r.state n)) := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
    change FiniteWorkerClaims (r.state 0).fleet.fleet.engine.world
    rw [empty]
    exact ⟨[], fun _ _ _ impossible => by cases impossible⟩
  | succ n old =>
    cases tag : r.senderEvent n with
    | some action => rwa [((r.senderMoveAt n action).mp tag).2.1]
    | none =>
      have valid := r.valid n
      rw [tag] at valid
      exact nativeClaimSupport (by simpa only [Runner.policy, ite_self] using valid.1) old

private theorem boundsIDs (ids : List SessionId) : ∃ bound, ∀ id ∈ ids, id < bound := by
  induction ids with
  | nil => exact ⟨0, fun _ absent => by cases absent⟩
  | cons id ids old =>
    obtain ⟨bound, all⟩ := old
    refine ⟨max (id + 1) bound, fun got member => ?_⟩
    rcases List.mem_cons.mp member with rfl | previous
    · exact Nat.lt_of_lt_of_le (Nat.lt_succ_self id) (Nat.le_max_left _ _)
    · exact Nat.lt_of_lt_of_le (all got previous) (Nat.le_max_right _ _)

/-- Choosing outside all finite supports supplies an architect ID that is
not used by any committed worker request, including other issues' requests. -/
theorem freshArchitectIdOutsideWork (r : Runner Original) (boot : Boots r) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (n issue : Nat) : ∃ id,
    (timed (r.state n)).starts id = none ∧ (timed (r.state n)).sent id = none ∧
    (world (r.state n)).daemon.attempts id = none ∧ (timed (r.state n)).results id = none ∧
    (∀ kind, ((r.state n).native.drain.rows issue).effects (kind, id) = none) ∧
    (∀ i req work, (world (r.state n)).dispatch.work i req = some work → work.worker ≠ id) := by
  obtain ⟨ids, covered⟩ := bootedWorkerClaimsFinite r boot n
  obtain ⟨bound, under⟩ := boundsIDs ids
  obtain ⟨tickets, noTicket⟩ := startTicketsBounded r boot n
  obtain ⟨effects, recorded⟩ := Proofs.Outbox.bootedFiniteNativeQueue r boot limits cfg n issue
  obtain ⟨addresses, elements⟩ := boundsIDs (effects.map Prod.snd)
  let id := max bound (max tickets addresses)
  have unused := noTicket id (Nat.le_trans (Nat.le_max_left _ _) (Nat.le_max_right _ _))
  obtain ⟨notAttempt, noResult⟩ := unusedTicketHasNoAttemptOrResult r boot n id unused
  refine ⟨id, unused, unusedTicketNeverSent r boot n id unused, notAttempt, noResult, ?_, ?_⟩
  · intro kind
    cases effect : ((r.state n).native.drain.rows issue).effects (kind, id) with
    | none => rfl
    | some row =>
      have entry := recorded (kind, id) row effect
      have small : id < addresses := elements id (List.mem_map.mpr ⟨(kind, id), entry, rfl⟩)
      exact (Nat.not_lt_of_ge (Nat.le_trans (Nat.le_max_right _ _) (Nat.le_max_right _ _)) small).elim
  · intro i req work found same
    have small := under work.worker (covered i req work found)
    rw [same] at small
    exact (Nat.not_lt_of_ge (Nat.le_max_left _ _) small)

#print axioms FiniteWorkerClaims
#print axioms bootedWorkerClaimsFinite
#print axioms freshArchitectIdOutsideWork

end Engine.V7.Contracts.Proofs.R9A
