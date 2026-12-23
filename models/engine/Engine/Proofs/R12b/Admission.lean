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

end Engine.V7.Proofs.R12b
