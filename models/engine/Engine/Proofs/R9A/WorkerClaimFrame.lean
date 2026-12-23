import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private abbrev ClaimTable (w : World) := w.dispatch.work

private def addClaim (before : World) (d : AuthoredDecision) : IssueId → V3.WorkRecord :=
  fun i => if i = d.key.issue then put (ClaimTable before i) d.request (some d.work) else ClaimTable before i

private def SameOrFreshClaim (before after : World) : Prop :=
  ClaimTable after = ClaimTable before ∨
    ∃ d : AuthoredDecision, before.canClaimWorker d ∧
      ClaimTable after = addClaim before d

private theorem coreClaim {s t : World} {p e} (move : Move s p e t) : SameOrFreshClaim s t := by
  cases move <;> try exact Or.inl rfl
  case commitWork =>
    expose_names
    have free : s.canClaimWorker d := authority.2.2.2.2.2.2
    have absent := free.1
    rw [← answers] at absent
    have recordIsInsert : record = put (s.dispatch.work owed.key.issue) d.request (some d.work) := by
      unfold V3.writeWork at check
      split at check
      · rw [absent] at check
        exact (Option.some.inj check).symm
      · cases check
    refine Or.inr ⟨d, free, ?_⟩
    unfold addClaim
    rw [← answers, recordIsInsert]
    funext i
    by_cases same : i = owed.key.issue <;> simp [ClaimTable, same]

private theorem fleetClaim {s t : Fleet.State} {p e} (step : Fleet.Step s p e t) :
    SameOrFreshClaim s.engine.world t.engine.world := by
  cases step <;> try exact Or.inl rfl
  case engine => exact coreClaim (Engine.V7.projectsWorldStep (by assumption))
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> try exact Or.inl rfl
    case answer =>
      simp only [Fleet.State.applyAdmission, Admission.State.answer]
      split <;> try exact Or.inl rfl
      split <;> try exact Or.inl rfl
      split <;> exact Or.inl rfl
    case worldEvent => exact coreClaim (by assumption)
    case external => contradiction
  case work =>
    cases ‹WorkStep _ _ _ _› <;> first
    | exact Or.inl rfl
    | contradiction
    | exact coreClaim (Engine.V7.projectsWorldStep (by assumption))
    | exact coreClaim (by assumption)
    | unfold WorkState.refuse; split <;> exact Or.inl rfl
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first
    | exact Or.inl rfl
    | contradiction
    | exact coreClaim (Engine.V7.projectsWorldStep (by assumption))
    | exact coreClaim (TerminalCommit.worldMove (by assumption))

private theorem timedClaim {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t) :
    SameOrFreshClaim (NativeDrain.world s) (NativeDrain.world t) := fleetClaim (TimedFleet.projectsFleet step)

private theorem observedClaim {s t : TimedFleet.State} {e} (step : AdmissionControls.DispatchObservation s e t) :
    SameOrFreshClaim (NativeDrain.world s) (NativeDrain.world t) := by
  cases step <;> exact Or.inl rfl

private theorem finalizationClaim {flag s t f next p e}
    (step : NativeFinalization.StepWith flag s f p e t next) :
    ClaimTable (NativeDrain.world next) = ClaimTable (NativeDrain.world f) := by
  cases step <;> try rfl
  · unfold NativeFinalization.observeOpenFleet
    split <;> rfl
  · unfold NativeFinalization.recordFleet
    split <;> rfl

private theorem nativeClaim {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p e t) :
    SameOrFreshClaim (world s) (world t) := by
  cases step <;> try exact Or.inl rfl
  case fleet => exact timedClaim (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedClaim (by assumption)
    | exact observedClaim (by assumption)
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
    | exact Or.inl rfl
    | exact timedClaim (by assumption)
    | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
    · exact timedClaim actual
    · exact observedClaim observed
  case acceptReady =>
    cases ‹Move _ .daemon (.receiveRunning _) _›
    unfold NativeTiming.acceptReady
    split <;> exact Or.inl rfl
  case recoverReady =>
    cases ‹Move _ .daemon (.receiveRunning _) _›
    unfold NativeTiming.acceptReady
    split <;> exact Or.inl rfl
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;>
      simp only [RuleRunner.Rules.afterWorkerClock] <;> exact Or.inl rfl
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _› <;> exact Or.inl rfl
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first
    | exact Or.inl rfl
    | exact timedClaim (by assumption)
    | (expose_names; cases successor <;> exact Or.inl rfl)
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact Or.inl rfl
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact Or.inl rfl
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with happened | ⟨_, rfl⟩
    · exact Or.inl (finalizationClaim happened)
    · exact Or.inl rfl
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact Or.inl rfl
    case delivery => contradiction
    case finalized =>
      expose_names
      have frame := finalizationClaim recorded
      exact Or.inl frame
  case finalization => exact Or.inl (finalizationClaim (by assumption))
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedClaim (Audit.originalStep (by assumption))
    · exact Or.inl rfl
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *
  all_goals cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault

private theorem claimStepAt (r : Runner Original) (n : Nat) : SameOrFreshClaim (world (r.state n)) (world (r.state (n+1))) := by
  cases tag : r.senderEvent n with
  | some action => rw [((r.senderMoveAt n action).mp tag).2.1]; exact Or.inl rfl
  | none =>
    have valid := r.valid n
    rw [tag] at valid
    exact nativeClaim (by simpa only [Runner.policy, ite_self] using valid.1)

private theorem keepClaim {s t : World} (step : SameOrFreshClaim s t) {i req work}
    (found : s.dispatch.work i req = some work) : t.dispatch.work i req = some work := by
  change ClaimTable t i req = _
  rcases step with same | ⟨d, fresh, written⟩
  · rw [same]; exact found
  · rw [written]
    by_cases here : i = d.key.issue
    · subst i
      have different : req ≠ d.request := by
        intro same
        subst req
        cases fresh.1.symm.trans found
      simpa [addClaim, put, different] using found
    · simpa [addClaim, here] using found

private theorem readInsertedClaim {s t : World} {d : AuthoredDecision} {i req work}
    (write : ClaimTable t = addClaim s d) (find : ClaimTable t i req = some work) :
    (i = d.key.issue ∧ req = d.request ∧ work = d.work) ∨ ClaimTable s i req = some work := by
  rw [write] at find
  by_cases here : i = d.key.issue
  · subst i
    by_cases atReq : req = d.request
    · subst req
      exact Or.inl ⟨rfl, rfl, (Option.some.inj (by simpa [addClaim, put] using find)).symm⟩
    · exact Or.inr (by simpa [addClaim, put, atReq] using find)
  · exact Or.inr (by simpa [addClaim, here] using find)

private def UniqueClaims (w : World) : Prop :=
  ∀ i req work j other next, ClaimTable w i req = some work → ClaimTable w j other = some next →
    work.worker = next.worker → i = j ∧ req = other

private theorem stepKeepsUnique {s t : World} (move : SameOrFreshClaim s t) (unique : UniqueClaims s) :
    UniqueClaims t := by
  intro i req work j other next first second matching
  rcases move with same | ⟨d, free, added⟩
  · rw [same] at first second
    exact unique _ _ _ _ _ _ first second matching
  · rcases readInsertedClaim added first with ⟨rfl, rfl, rfl⟩ | prior <;>
      rcases readInsertedClaim added second with ⟨rfl, rfl, rfl⟩ | priorOther
    · exact ⟨rfl, rfl⟩
    · exact (free.2.2 j other next priorOther matching.symm).elim
    · exact (free.2.2 i req work prior matching).elim
    · exact unique _ _ _ _ _ _ prior priorOther matching

/-- Within the shared address space a committed worker ID identifies one
exact issue and request. This also covers distinct authored obligations
that chose the same payload and numeric worker ID. -/
theorem acceptedWorkerClaimUnique (r : Runner Original) (boot : Boots r) (n : Nat) :
    ∀ i req work j other next,
      (world (r.state n)).dispatch.work i req = some work →
      (world (r.state n)).dispatch.work j other = some next →
      work.worker = next.worker → i = j ∧ req = other := by
  change UniqueClaims (world (r.state n))
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, blank⟩, _⟩ := boot
    change UniqueClaims (r.state 0).fleet.fleet.engine.world
    rw [blank]
    intro _ _ _ _ _ _ no
    cases no
  | succ n old => exact stepKeepsUnique (claimStepAt r n) old

/-- At the first acceptance of this exact worker claim its address was
unoccupied and unclaimed. Replay cannot serve as an origin. -/
theorem acceptedWorkerClaimOrigin (r : Runner Original) (boot : Boots r) (n i : Nat)
    (req : V3.RequestKey) (work : V3.WorkRequest) (known : (world (r.state n)).dispatch.work i req = some work) :
    ∃ m < n, ∃ d : AuthoredDecision, d.key.issue = i ∧ d.request = req ∧ d.work = work ∧
      (world (r.state m)).canClaimWorker d ∧ (world (r.state (m + 1))).dispatch.work i req = some work := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, blank⟩, _⟩ := boot
    change (r.state 0).fleet.fleet.engine.world.dispatch.work i req = _ at known
    rw [blank] at known
    cases known
  | succ n prior =>
    have earlier (stored : ClaimTable (world (r.state n)) i req = some work) :
        ∃ m < n + 1, ∃ d : AuthoredDecision, d.key.issue = i ∧ d.request = req ∧ d.work = work ∧
          (world (r.state m)).canClaimWorker d ∧ (world (r.state (m + 1))).dispatch.work i req = some work := by
      obtain ⟨m, less, facts⟩ := prior stored
      exact ⟨m, Nat.lt_succ_of_lt less, facts⟩
    have found : ClaimTable (world (r.state (n+1))) i req = some work := known
    rcases claimStepAt r n with same | ⟨d, free, wrote⟩
    · exact earlier (by rwa [same] at found)
    · rcases readInsertedClaim wrote found with ⟨atIssue, atReq, exactWork⟩ | already
      · exact ⟨n, Nat.lt_succ_self _, d, atIssue.symm, atReq.symm, exactWork.symm, free, known⟩
      · exact earlier already

#print axioms acceptedWorkerClaimUnique
#print axioms acceptedWorkerClaimOrigin

/-- An accepted claim is immutable. A later work commit cannot overwrite
that exact request, even if the old worker has already ended. -/
theorem committedWorkerClaimPersists (r : Runner Original) (n i : Nat) (req : V3.RequestKey) (work : V3.WorkRequest)
    (known : (world (r.state n)).dispatch.work i req = some work) :
    ∀ m ≥ n, (world (r.state m)).dispatch.work i req = some work := by
  intro m later
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction d with
  | zero => exact known
  | succ d old => exact keepClaim (claimStepAt r (n + d)) old

/-- At a booted sample the complete set of accepted worker IDs is finite.
No search cut-off or external supply of IDs is assumed. -/
theorem acceptedWorkerIdsFinite (r : Runner Original) (boot : Boots r) (n : Nat) :
    ∃ ids : List SessionId, ∀ issue req work, (world (r.state n)).dispatch.work issue req = some work → work.worker ∈ ids := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, blank⟩, _⟩ := boot
    change ∃ ids : List SessionId, ∀ issue req work, (r.state 0).fleet.fleet.engine.world.dispatch.work issue req = some work → _
    rw [blank]
    exact ⟨[], fun _ _ _ no => by cases no⟩
  | succ n old =>
    obtain ⟨ids, covered⟩ := old
    rcases claimStepAt r n with same | ⟨d, _, written⟩
    · exact ⟨ids, fun i req work found => covered i req work ((congrFun (congrFun same i) req).symm.trans found)⟩
    · refine ⟨d.work.worker :: ids, ?_⟩
      intro i req work found
      change ClaimTable (world (r.state (n + 1))) i req = _ at found
      rcases readInsertedClaim written found with ⟨_, _, rfl⟩ | old
      · exact List.mem_cons_self ..
      · exact List.mem_cons_of_mem _ (covered _ _ _ old)

#print axioms committedWorkerClaimPersists
#print axioms acceptedWorkerIdsFinite

end Engine.V7.Contracts.Proofs.R9A
