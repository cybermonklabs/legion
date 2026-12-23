import Engine.Contracts

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts

/-- An allocation under a false authoritative verdict contradicts the exact
admission property, even with an unchanged issue basis and a vacant slot. -/
theorem falseVerdictReservationRefutesAdmission {rules : Rules} {r : Runner rules}
    {b : Boundary} {n : Nat} {res : Admission.Reservation}
    (verdict : b.blockers n res.key.issue = some (res.basis.revision, false))
    (reservation : NewReservation r n res) : ¬ admission r b := by
  intro safe
  obtain ⟨_, _, _, candidate, _, _, basis, _⟩ := safe.1 n res reservation
  have claimed := candidate.1.2.2
  rw [basis, verdict] at claimed
  cases claimed

/-- A fresh reservation that bypasses a better eligible issue violates the
same admission conjunct, regardless of what the daemon has cached. -/
theorem bypassedWinnerRefutesAdmission {rules : Rules} {r : Runner rules} {b : Boundary}
    {n : Nat} {res : Admission.Reservation} {issue : IssueId} {row : Issue} {route : Admission.Route}
    (reservation : NewReservation r n res) (eligible : Candidate (r.state n) b n issue row route)
    (wrong : ¬ Wins (r.state n) b res.key.issue res.route issue route) : ¬ admission r b := by
  intro safe
  obtain ⟨_, _, _, _, _, _, _, wins⟩ := safe.1 n res reservation
  exact wrong (wins issue row route eligible)

#print axioms falseVerdictReservationRefutesAdmission
/-- The original records the authored payload. There is no special case in
the daemon for a blocker edit or a protected landing. -/
theorem originalVerdictWritesExactPayload {s t : RuleRunner.State} {p verdict}
    (step : RuleRunner.Step Original s p (.eligibility verdict) t) :
    (fleet t).eligibility verdict.issue = some verdict.eligibility := by
  cases step
  expose_names
  rcases applied with ⟨_, rfl⟩ | ⟨lost, _⟩
  · exact payload
  · have notLost : ¬ Original.losesVerdict verdict := by
      cases source : verdict.source <;> simp [RuleRunner.Rules.losesVerdict, source]
    exact (notLost lost).elim

/-- The bad execution applies the Dispatch edit, but leaves the daemon's
older verdict unchanged. The independent verdict ordinal still advances. -/
theorem staleBlockerEditKeepsDaemonView {s t : RuleRunner.State} {p verdict blocker}
    (source : verdict.source = .blockerEdit blocker)
    (step : RuleRunner.Step { admission := .usesStaleBlockerVerdict } s p (.eligibility verdict) t) :
    (fleet t).eligibility = (fleet s).eligibility ∧
    t.native.blockers verdict.issue = verdict.nextBlockers s ∧
    t.native.lastVerdict verdict.issue = some verdict.ordinal := by
  cases step
  expose_names
  rcases applied with ⟨notLost, _⟩ | ⟨_, rfl⟩
  · exact (notLost (by simp [RuleRunner.Rules.losesVerdict, source])).elim
  · exact ⟨rfl, by simp, by simp [put]⟩

#print axioms originalVerdictWritesExactPayload
#print axioms staleBlockerEditKeepsDaemonView
#print axioms bypassedWinnerRefutesAdmission

/-- At the authored verdict cut the boundary reads the input of that cut,
not the receiver's after-state or a verdict guessed from current status. -/
theorem projectionAtAuthoritativeVerdict {rules : Rules} (r : Runner rules) (input : InputTrace)
    (fits : FitsInputs r input) (n : Nat) (verdict : RuleRunner.EligibilityVerdict)
    (taken : r.event n = .eligibility verdict) :
    (project r input).blockers n verdict.issue =
      some (verdict.eligibility.basis.revision, verdict.eligibility.blockersHold) := by
  have arrived := (fittedEligibility r input fits n verdict).mpr taken
  let readAt := fun m => match input.at m with
    | some (.eligibility value) => if value.issue = verdict.issue then
        some ((value.eligibility.basis.revision, value.eligibility.blockersHold), value.source) else none
    | _ => none
  change ((readAt n).orElse _).map Prod.fst = _
  simp [readAt, arrived]

/-- The new reservation is the head inserted by this exact reserve edge.
All ordering and capacity evidence is read before the reserve. -/
theorem nativeReserveUsesCandidate {s t : Admission.State} {p id res}
    (step : Admission.Step s p (.reserve id) t)
    (new : res ∈ t.occupied) (fresh : res ∉ s.occupied) :
    s.occupied.length < s.capacity ∧ t.requests res.id = some res ∧
    ∃ x, s.candidate res.key.issue x res.route ∧ x.key res.key.issue = res.key ∧
      x.row.basis = res.basis ∧ ∀ j y other, s.candidate j y other →
        s.precedesOrTies res.key.issue res.route j other := by
  cases step
  expose_names
  rcases List.mem_cons.mp new with same | present
  · subst res
    exact ⟨free, by simp [put], x, eligible, rfl, rfl, rank⟩
  · exact (fresh present).elim

/-- A successful Dispatch reply checks the current full basis and status,
and does not convert mere receipt of a stale reservation into a grant. -/
theorem nativeGrantChecksCurrentBasis {s : Admission.State} {reservation : Admission.Reservation}
    {grant : V3.Grant} (committed : (s.answer reservation).1 = .committed grant) :
    ∃ x, s.world.dispatch.issues reservation.key.issue = some x ∧
      x.row.status = .todo ∧ x.row.basis = reservation.basis ∧
      x.row.managed = true ∧ s.eligibility reservation.key.issue = some ⟨x.row.basis, true⟩ := by
  unfold Admission.State.answer at committed
  generalize found : s.world.dispatch.issues reservation.key.issue = stored at committed
  cases stored with
  | none => cases committed
  | some x =>
    by_cases current : s.eligibility reservation.key.issue = some ⟨x.row.basis, true⟩
    · simp [current] at committed
      cases checked : V3.grantAdmission x.row reservation.basis true with
      | none => simp [checked] at committed
      | some result =>
        unfold V3.grantAdmission at checked
        split at checked
        next correct => exact ⟨x, rfl, correct.2.1, correct.1, correct.2.2.1, current⟩
        next _ => cases checked
    · simp [current] at committed

#print axioms projectionAtAuthoritativeVerdict
#print axioms nativeReserveUsesCandidate
#print axioms nativeGrantChecksCurrentBasis

/-- Reserving checks the old capacity, and releasing a slot never clears
the durable request that prevents a repeated reservation under that ID. -/
theorem nativeAdmissionKeepsHistory {s t : Admission.State} {p e}
    (step : Admission.Step s p e t)
    (capacity : s.occupied.length ≤ s.capacity)
    (heldRequests : ∀ res ∈ s.occupied, s.requests res.id = some res) :
    t.occupied.length ≤ t.capacity ∧
    (∀ res ∈ t.occupied, t.requests res.id = some res) ∧
    ∀ id res, s.requests id = some res → t.requests id = some res := by
  cases step <;> try exact ⟨capacity, heldRequests, fun _ _ present => present⟩
  case reserve =>
    expose_names
    have retains : ∀ req res, s.requests req = some res →
        put s.requests id (some ⟨id, x.key i, x.row.basis, route⟩) req = some res := by
      intro req res present
      by_cases same : req = id
      · subst req
        rw [fresh] at present
        cases present
      · simpa [put, same] using present
    refine ⟨Nat.succ_le_of_lt free, ?_, retains⟩
    intro res held
    rcases List.mem_cons.mp held with same | prior
    · subst res
      simp [put]
    · exact retains res.id res (heldRequests res prior)
  case release =>
    refine ⟨Nat.le_trans (List.length_filter_le ..) capacity, ?_, fun _ _ present => present⟩
    intro res held
    exact heldRequests res (List.mem_filter.mp held).1

#print axioms nativeAdmissionKeepsHistory

/-- Dispatch can still answer the recorded grant after the issue stops,
but this answer cannot grant work or write a new epoch. -/
theorem stoppedGrantRefused {s : Admission.State} {res : Admission.Reservation} {row : Issue}
    (found : s.world.dispatch.issues res.key.issue = some row) (stopped : row.row.status = .backlog) :
    ∃ reason, s.answer res = (.refused reason, s.world) := by
  unfold Admission.State.answer
  rw [found]
  by_cases eligibility : s.eligibility res.key.issue = some ⟨row.row.basis, true⟩
  · simp [eligibility, V3.grantAdmission, stopped]
  · simp [eligibility]

#print axioms stoppedGrantRefused

/-- The model's ranking and the property agree whenever both observed
creation ordinals are those stored by the authoritative Dispatch writes. -/
theorem reserveOrderProjectsWins (s : RuleRunner.State) (b : Boundary)
    (i j : IssueId) (route other : Admission.Route)
    (first : b.creationOrder i = (world s).dispatch.creationOrdinal i)
    (second : b.creationOrder j = (world s).dispatch.creationOrdinal j) :
    (fleet s).admission.precedesOrTies i route j other ↔ Wins s b i route j other := by
  simp only [Admission.State.precedesOrTies, Wins, first, second, Fleet.State.admission, world, fleet]

/-- The exact native consideration set uses the same candidate predicate
as the property once the cached blocker verdict has been related to its
authored, revision-matched input. -/
theorem nativeCandidateProjects (s : RuleRunner.State) (b : Boundary) (n : Nat)
    (i : IssueId) (row : Issue) (route : Admission.Route)
    (published : PublishedVerdict s i row ↔ b.blockers n i = some (row.row.basis.revision, true)) :
    (fleet s).admission.candidate i row route ↔ Candidate s b n i row route := by
  have verdict : (fleet s).eligibility i = some ⟨row.row.basis, true⟩ ↔
      b.blockers n i = some (row.row.basis.revision, true) := published
  simp only [Admission.State.candidate, Candidate, Admission.State.current, CurrentVerdict,
    Fleet.State.admission, world]
  exact and_congr (and_congr Iff.rfl (and_congr Iff.rfl verdict)) Iff.rfl

#print axioms reserveOrderProjectsWins
#print axioms nativeCandidateProjects

end Engine.V7.Proofs.R12b
