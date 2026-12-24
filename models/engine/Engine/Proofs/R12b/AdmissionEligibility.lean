import Engine.Proofs.R12b.Admission
import Engine.Proofs.R12b.IssueRows

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts TimedFleet

private def IsEligibility : TimedFleet.Event → Prop
  | .base (.admission (.eligibility _)) => True
  | _ => False

private theorem fleetCacheFrame {s t : Fleet.State} {p e} (step : Fleet.Step s p e t)
    (ordinary : ∀ i, e ≠ .admission (.eligibility i)) : t.eligibility = s.eligibility := by
  cases step <;> try rfl
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> first | rfl | exact (ordinary _ rfl).elim

private theorem timedCacheFrame {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t)
    (ordinary : ¬ IsEligibility e) : t.fleet.eligibility = s.fleet.eligibility := by
  apply fleetCacheFrame (TimedFleet.projectsFleet step)
  intro i projected
  cases e
  case base =>
    simp only [TimedFleet.Event.project] at projected
    subst_vars
    exact ordinary trivial
  all_goals cases projected

private theorem cacheTrain {allow s f p e next t}
    (step : NativeFinalization.StepWith allow s f p e next t) : t.fleet.eligibility = f.fleet.eligibility := by
  cases step <;> try rfl
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> rfl
  case record => unfold NativeFinalization.recordFleet; split <;> rfl

private theorem cacheDuty {s f z p e next t z'}
    (step : NativeDuties.Step s f z p e next t z') : t.fleet.eligibility = f.fleet.eligibility := by
  cases step <;> try rfl
  case delivery => cases ‹NativeDuties.Duty› <;> rfl
  case finalized =>
    have recorded := ‹NativeFinalization.Step _ _ _ _ _ _›
    have kept := cacheTrain recorded
    exact kept

private theorem observesWithoutPublishing {s t : TimedFleet.State} {e}
    (step : AdmissionControls.DispatchObservation s e t) (ordinary : ¬ IsEligibility e) :
    t.fleet.eligibility = s.fleet.eligibility := by
  cases step
  · rfl
  · exact (ordinary trivial).elim

private theorem configuredNoRawVerdict {s : RuleRunner.State} {e t limits}
    (configured : s.native.limits = some limits) (native : Original.permitsNativeFleet s e t) : ¬ IsEligibility e := by
  intro selected
  cases e <;> try cases selected
  case base act =>
    cases act <;> try cases selected
    case admission a =>
      cases a <;> try cases selected
      simp only [RuleRunner.Rules.permitsNativeFleet, configured] at native
      exact native.2

private theorem configuredGapCache {s : RuleRunner.State} {before after : GapControls.State} {p e limits}
    (configured : s.native.limits = some limits) (source : before.fleet = s.fleet)
    (step : GapControls.Step .original before p e after)
    (native : Original.permitsNativeGap s e after.fleet) :
    after.fleet.fleet.eligibility = (fleet s).eligibility := by
  cases step <;> try exact congrArg (fun f : TimedFleet.State => f.fleet.eligibility) source
  case native =>
    expose_names
    simp only [RuleRunner.Rules.permitsNativeGap, configured] at native
    exact (timedCacheFrame actual (configuredNoRawVerdict configured native)).trans
      (congrArg (fun f : TimedFleet.State => f.fleet.eligibility) source)
  case retire =>
    exact (timedCacheFrame (by assumption) (fun h => by cases h)).trans
      (congrArg (fun f : TimedFleet.State => f.fleet.eligibility) source)

private theorem configuredCacheFrame {s t : RuleRunner.State} {p e limits}
    (configured : s.native.limits = some limits) (step : RuleRunner.Step Original s p e t)
    (ordinary : ∀ verdict, e ≠ .eligibility verdict) : (fleet t).eligibility = (fleet s).eligibility := by
  cases step <;> try rfl
  case fleet =>
    exact timedCacheFrame (Audit.originalStep (by assumption)) (configuredNoRawVerdict configured (by assumption))
  case admission =>
    have allowed := configuredNoRawVerdict configured ‹Original.permitsNativeFleet _ _ _›
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact timedCacheFrame (by assumption) allowed
      | exact observesWithoutPublishing (by assumption) allowed
      | contradiction
  case parent =>
    have allowed := configuredNoRawVerdict configured ‹Original.permitsNativeFleet _ _ _›
    rcases ParentCapacityControls.originalMoves (by assumption) with actual | ⟨_, observed⟩
    · exact timedCacheFrame actual allowed
    · exact observesWithoutPublishing observed allowed
  case gap => exact configuredGapCache configured rfl (by assumption) (by assumption)
  case workerClock => cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> rfl
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; rfl
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try rfl
    case fleet => cases ‹(NativeDrain.Event.fleet _).cutoverIssue = some _›
    case cancelWorkerReservation => cases ‹Option Nat› <;> rfl
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> first
      | rfl
      | exact cacheDuty (by assumption)
  case trainInput =>
    cases ‹NativeFinalization.Intake _ _ _ _ _ _› <;> first
      | rfl
      | exact cacheTrain ‹NativeFinalization.Step _ _ _ _ _ _›
  case duties => exact cacheDuty (by assumption)
  case finalization => exact cacheTrain (by assumption)
  case eligibility => exact (ordinary _ rfl).elim
  case creditWrongDelivery =>
    have wrong := ‹Original.creditsWrongDelivery _ _ _›
    simp [RuleRunner.Rules.creditsWrongDelivery] at wrong

private theorem timedVerdictWrites {s t : TimedFleet.State} {p} {verdict : RuleRunner.EligibilityVerdict}
    (step : TimedFleet.Step s p verdict.event t) (payload : t.fleet.eligibility verdict.issue = some verdict.eligibility) :
    t.fleet.eligibility = put s.fleet.eligibility verdict.issue (some verdict.eligibility) := by
  have native := Fleet.stepProjectsAdmission (TimedFleet.projectsFleet step)
  change Admission.Step s.fleet.admission p (.eligibility verdict.issue) t.fleet.admission at native
  generalize src : s.fleet.admission = before at native
  generalize dst : t.fleet.admission = after at native
  have written := payload
  change t.fleet.admission.eligibility verdict.issue = some verdict.eligibility at written
  rw [dst] at written
  have result : after.eligibility = put before.eligibility verdict.issue (some verdict.eligibility) := by
    cases native
    expose_names
    have same : (⟨x.row.basis, blockersHold⟩ : Admission.Eligibility) = verdict.eligibility :=
      Option.some.inj (by simpa [put] using written)
    rw [same]
  exact (congrArg Admission.State.eligibility dst).trans
    (result.trans (congrArg (fun state : Admission.State => put state.eligibility verdict.issue (some verdict.eligibility)) src.symm))

private theorem exactWrittenVerdict {s t : RuleRunner.State} {p verdict}
    (edge : RuleRunner.Step Original s p (.eligibility verdict) t) :
    (fleet t).eligibility = put (fleet s).eligibility verdict.issue (some verdict.eligibility) := by
  cases edge
  expose_names
  rcases applied with ⟨_, rfl⟩ | ⟨lost, _⟩
  · exact timedVerdictWrites (Audit.originalStep publish) payload
  · have cannotLose : ¬ Original.losesVerdict verdict := by
      cases source : verdict.source <;> simp [RuleRunner.Rules.losesVerdict, source]
    exact (cannotLose lost).elim

private def replayVerdict (input : InputTrace) (issue : IssueId) (m : Nat) : Option Admission.Eligibility :=
  match input.at m with
  | some (.eligibility verdict) => if verdict.issue = issue then some verdict.eligibility else none
  | _ => none

private def lastPublished (input : InputTrace) (i : IssueId) : Nat → Option Admission.Eligibility
  | 0 => none
  | n + 1 => (replayVerdict input i n).orElse (fun _ => lastPublished input i n)

private theorem cacheAtStep (r : Runner Original) (input : InputTrace) (fits : FitsInputs r input) (n : Nat) (i : IssueId) :
    (fleet (r.state (n + 1))).eligibility i = (replayVerdict input i n).orElse (fun _ => (fleet (r.state n)).eligibility i) := by
  have limits : (r.state n).native.limits = some input.limits :=
    (r.configurationIsImmutable n).trans (by
      obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := fits
      exact configured)
  have composed := r.valid n
  cases sender : r.senderEvent n with
  | some act =>
    rw [sender] at composed
    have noInput : ∀ verdict, input.at n ≠ some (.eligibility verdict) := by
      intro verdict arrived
      have taken := (fittedEligibility r input fits n verdict).mp arrived
      rw [composed.1] at taken
      cases taken
    rw [composed.2.1.1]
    cases actual : input.at n with
    | none => simp [replayVerdict, actual]
    | some value => cases value <;> first | exact (noInput _ actual).elim | simp [replayVerdict, actual]
  | none =>
    rw [sender] at composed
    have rule : r.policy n = Original := by simp [Runner.policy]
    have edge : RuleRunner.Step (r.policy n) (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := composed.1
    rw [rule] at edge
    by_cases took : ∃ verdict, r.event n = .eligibility verdict
    · obtain ⟨verdict, taken⟩ := took
      rw [taken] at edge
      rw [exactWrittenVerdict edge]
      have arrived := (fittedEligibility r input fits n verdict).mpr taken
      by_cases same : i = verdict.issue <;> simp [replayVerdict, arrived, put, same, eq_comm]
    · rw [configuredCacheFrame limits edge (fun q tookQ => took ⟨q, tookQ⟩)]
      cases actual : input.at n with
      | none => simp [replayVerdict, actual]
      | some value =>
        cases value <;> try simp [replayVerdict, actual]
        exact (took ⟨_, (fittedEligibility r input fits n _).mp actual⟩).elim

/-- Before a sample, the daemon sees exactly the last typed eligibility
verdict already taken for the issue, not an inferred view of current status. -/
theorem originalEligibilityFromScript (r : Runner Original) (boot : Boots r) (input : InputTrace)
    (fits : FitsInputs r input) (n : Nat) (i : IssueId) :
    (fleet (r.state n)).eligibility i = lastPublished input i n := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
    change (r.state 0).fleet.fleet.eligibility i = _
    rw [empty]
    rfl
  | succ n prior =>
    rw [cacheAtStep r input fits n i, prior]
    rfl

private def blockerBit (entry : Admission.Eligibility) : Nat × Bool :=
  (entry.basis.revision, entry.blockersHold)

private theorem projectedHistoryFirst (r : Runner Original) (input : InputTrace) (i : IssueId) :
    (project r input).blockers 0 i = (replayVerdict input i 0).map blockerBit := by
  change ((match input.at 0 with
    | some (.eligibility q) =>
      if q.issue = i then some (blockerBit q.eligibility, q.source) else none
    | _ => none).orElse (fun _ => none)).map Prod.fst = _
  cases arrived : input.at 0 with
  | none => simp [replayVerdict, arrived]
  | some value =>
    cases value <;> simp [replayVerdict, arrived]

private theorem projectedHistoryNext (r : Runner Original) (input : InputTrace) (i n : Nat) :
    (project r input).blockers (n + 1) i =
      ((replayVerdict input i (n + 1)).map blockerBit).orElse (fun _ => (project r input).blockers n i) := by
  change ((match input.at (n + 1) with
    | some (.eligibility q) =>
      if q.issue = i then some (blockerBit q.eligibility, q.source) else none
    | _ => none).orElse (fun _ => _)).map Prod.fst = _
  cases arrived : input.at (n + 1) with
  | none => simp [replayVerdict, arrived] <;> rfl
  | some value =>
    cases value <;> try (simp [replayVerdict, arrived] <;> rfl)
    case eligibility q =>
      by_cases same : q.issue = i <;> simp [replayVerdict, arrived, same] <;> rfl

private theorem projectedHistory (r : Runner Original) (input : InputTrace) (i n : Nat) :
    (project r input).blockers n i = (lastPublished input i (n + 1)).map blockerBit := by
  induction n with
  | zero =>
    rw [projectedHistoryFirst]
    change (replayVerdict input i 0).map blockerBit = ((replayVerdict input i 0).orElse fun _ => none).map blockerBit
    cases replayVerdict input i 0 <;> rfl
  | succ n prior =>
    rw [projectedHistoryNext, prior]
    change ((replayVerdict input i (n + 1)).map blockerBit).orElse _ =
      ((replayVerdict input i (n + 1)).orElse (fun _ => lastPublished input i (n + 1))).map blockerBit
    cases replayVerdict input i (n + 1) <;> rfl

/-- At a step other than a typed eligibility publication, the authoritative
boundary and the daemon's old cache agree on the exact revision and bit. -/
theorem originalBlockerCacheBefore (r : Runner Original) (boot : Boots r) (input : InputTrace)
    (fits : FitsInputs r input) (n : Nat) (i : IssueId) (ordinary : ∀ q, r.event n ≠ .eligibility q) :
    (project r input).blockers n i = ((fleet (r.state n)).eligibility i).map blockerBit := by
  rw [projectedHistory, ← originalEligibilityFromScript r boot input fits (n + 1) i, cacheAtStep r input fits n i]
  cases arrived : input.at n with
  | none => simp [replayVerdict, arrived]
  | some value =>
    cases value <;> try simp [replayVerdict, arrived]
    case eligibility q => exact (ordinary q ((fittedEligibility r input fits n q).mp arrived)).elim

private theorem lastPublishedOrigin (input : InputTrace) (i n : Nat) (entry : Admission.Eligibility)
    (found : lastPublished input i n = some entry) :
    ∃ m < n, ∃ q, input.at m = some (.eligibility q) ∧ q.issue = i ∧ q.eligibility = entry := by
  induction n with
  | zero => cases found
  | succ n previous =>
    cases read : replayVerdict input i n with
    | none =>
      rw [lastPublished, read] at found
      obtain ⟨m, early, q, actual, issue, exactEntry⟩ := previous found
      exact ⟨m, Nat.lt_succ_of_lt early, q, actual, issue, exactEntry⟩
    | some recent =>
      rw [lastPublished, read] at found
      have equal : recent = entry := Option.some.inj found
      subst recent
      cases observed : input.at n with
      | none => simp [replayVerdict, observed] at read
      | some value =>
        cases value <;> try simp [replayVerdict, observed] at read
        case eligibility q =>
          by_cases exactIssue : q.issue = i
          · exact ⟨n, Nat.lt_succ_self _, q, observed, exactIssue,
              Option.some.inj (by simpa [replayVerdict, observed, exactIssue] using read)⟩
          · simp [exactIssue] at read

private theorem authorizedRow {rules : Rules} {s t : RuleRunner.State} {p q}
    (edge : RuleRunner.Step rules s p (.eligibility q) t) :
    ∃ row, (world s).dispatch.issues q.issue = some row ∧ row.row.basis = q.eligibility.basis := by
  cases edge
  obtain ⟨_, _, row, found, basis, _⟩ := ‹q.authorized _›
  exact ⟨row, found, basis⟩

private theorem authorizingVerdictRow (r : Runner Original) (n : Nat) (q : RuleRunner.EligibilityVerdict)
    (taken : r.event n = .eligibility q) :
    ∃ row, (world (r.state n)).dispatch.issues q.issue = some row ∧ row.row.basis = q.eligibility.basis :=
  authorizedRow (r.nativeStepAt n _ taken (by intro _ impossible; cases impossible))

/-- The boundary retains the revision and eligibility bit. If that
revision is current, provenance and monotone issue rows recover the matching
run epoch too, so no candidate is conjured from a different run. -/
theorem originalNativeCandidateIff (r : Runner Original) (boot : Boots r) (input : InputTrace)
    (fits : FitsInputs r input) (n i : Nat) (row : Issue) (route : Admission.Route)
    (known : (world (r.state n)).dispatch.issues i = some row)
    (ordinary : ∀ q, r.event n ≠ .eligibility q) :
    (fleet (r.state n)).admission.candidate i row route ↔ Candidate (r.state n) (project r input) n i row route := by
  apply nativeCandidateProjects
  have projected := originalBlockerCacheBefore r boot input fits n i ordinary
  constructor
  · intro published
    change (fleet (r.state n)).eligibility i = some ⟨row.row.basis, true⟩ at published
    rw [projected, published]
    rfl
  · intro authoritative
    cases stored : (fleet (r.state n)).eligibility i with
    | none => rw [stored, authoritative] at projected; cases projected
    | some cached =>
      have fields : blockerBit cached = (row.row.basis.revision, true) := by
        rw [stored, authoritative] at projected
        exact (Option.some.inj projected).symm
      have revision := congrArg Prod.fst fields
      have bit := congrArg Prod.snd fields
      have last : lastPublished input i n = some cached := (originalEligibilityFromScript r boot input fits n i).symm.trans stored
      obtain ⟨origin, early, q, arrived, issue, published⟩ := lastPublishedOrigin input i n cached last
      obtain ⟨old, seen, basis⟩ := authorizingVerdictRow r origin q ((fittedEligibility r input fits origin q).mp arrived)
      rw [issue] at seen
      obtain ⟨current, exactCurrent, advances⟩ :=
        IssueRows.originalIssueRowAdvances r (Nat.le_of_lt early) seen
      have sameRow := Option.some.inj (exactCurrent.symm.trans known)
      subst current
      have closed : old.row.basis = cached.basis := basis.trans (congrArg Admission.Eligibility.basis published)
      change cached.basis.revision = row.row.basis.revision at revision
      have epoch := advances.sameRevision ((congrArg V3.Basis.revision closed).trans revision)
      have sameBasis : cached.basis = row.row.basis := by
        have sameEpoch := (congrArg V3.Basis.epoch closed).symm.trans epoch
        cases oldBasis : cached.basis
        cases rowBasis : row.row.basis
        rw [oldBasis, rowBasis] at revision sameEpoch
        cases revision
        cases sameEpoch
        rfl
      change cached.blockersHold = true at bit
      change (fleet (r.state n)).eligibility i = some ⟨row.row.basis, true⟩
      rw [stored]
      cases cached
      cases sameBasis
      cases bit
      rfl

#print axioms originalNativeCandidateIff

#print axioms originalBlockerCacheBefore

#print axioms originalEligibilityFromScript

end Engine.V7.Proofs.R12b
