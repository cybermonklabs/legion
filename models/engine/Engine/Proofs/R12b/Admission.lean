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
    · rw [ite_eq_left current] at committed
      cases checked : V3.grantAdmission x.row reservation.basis true with
      | none => simp [checked] at committed
      | some result =>
        unfold V3.grantAdmission at checked
        split at checked
        next correct => exact ⟨x, found, correct.2.1, correct.1, correct.2.2.1, current⟩
        next _ => cases checked
    · simp [current] at committed

#print axioms projectionAtAuthoritativeVerdict
#print axioms nativeReserveUsesCandidate
#print axioms nativeGrantChecksCurrentBasis

end Engine.V7.Proofs.R12b
