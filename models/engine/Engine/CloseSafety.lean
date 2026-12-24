import Engine.Authority

namespace Engine.V6

private def statusAt (rows : Table IssueId Issue) (i : IssueId) : Option IssueStatus :=
  (rows i).map (·.row.status)

private theorem changedToDoneAt {rows : Table IssueId Issue} {i j : IssueId} {x : Issue}
    (before : statusAt rows i ≠ some .done)
    (after : statusAt (put rows j (some x)) i = some .done) :
    i = j ∧ x.row.status = .done := by
  by_cases same : i = j
  · exact ⟨same, by simpa [statusAt, put, same] using after⟩
  · exact (before (by simpa [statusAt, put, same] using after)).elim

theorem onlyAuthorizedCloseWritesDone {s t : World} {p : Part} {e : Event} (i : IssueId)
    (step : Move s p e t) (before : statusAt s.dispatch.issues i ≠ some .done)
    (after : statusAt t.dispatch.issues i = some .done) :
    ∃ x, p = .dispatch ∧ e = .close i ∧ s.dispatch.issues i = some x ∧
      x.closeBasis.holds x.row.basis.revision ∧
      (t.dispatch.issues i).map (·.closed) = some (some (x.key i)) := by
  cases step <;> try exact (before after).elim
  case create j _ row _ todo =>
    have bad := (changedToDoneAt before after).2
    change row.status = .done at bad
    rw [todo] at bad
    cases bad
  case admit j x read found _ row grant commit =>
    have bad := (changedToDoneAt before after).2
    have good := V3.grantPrecedesFirstTurn commit
    obtain ⟨_, _, active, _⟩ := good
    change row.status = .done at bad
    rw [active] at bad
    cases bad
  case resume =>
    have bad := (changedToDoneAt before (by simpa only [World.resume] using after)).2
    cases bad
  case reparent =>
    obtain ⟨same, done⟩ := changedToDoneAt before after
    subst i
    exact (before (by simp_all [statusAt, V3.IssueRow.edit])).elim
  case recordBasis j x _ found _ =>
    obtain ⟨same, done⟩ := changedToDoneAt before after
    subst j
    exact (before (by simpa [statusAt, found] using done)).elim
  case fenceMode j x _ found =>
    obtain ⟨same, done⟩ := changedToDoneAt before after
    subst j
    exact (before (by simpa [statusAt, found] using done)).elim
  case close j x _ key found epoch _ _ complete =>
    have same := (changedToDoneAt before after).1
    subst j
    exact ⟨x, rfl, rfl, found, complete, by simp [put, epoch]⟩
  case stop j row actor key _ _ _ _ =>
    by_cases self : i = key.issue
    · simp [World.stopFamily, statusAt, put, self, Issue.withStop, V3.IssueRow.edit] at after
    · by_cases child : s.stopDescendant key.issue i = true
      · cases found : s.dispatch.issues i with
        | none => simp [World.stopFamily, statusAt, put, self, child, found] at after
        | some childRow =>
          by_cases done : childRow.row.status = .done
          · exact (before (by simp [statusAt, found, done])).elim
          · simp [World.stopFamily, statusAt, put, self, child, found, done,
              Issue.withStop, V3.IssueRow.edit] at after
      · exact (before (by simpa [World.stopFamily, statusAt, put, self, child] using after)).elim
  case stopByParent j _ row _ _ key _ _ _ _ _ _ =>
    by_cases self : i = key.issue
    · simp [World.stopFamily, statusAt, put, self, Issue.withStop, V3.IssueRow.edit] at after
    · by_cases child : s.stopDescendant key.issue i = true
      · cases found : s.dispatch.issues i with
        | none => simp [World.stopFamily, statusAt, put, self, child, found] at after
        | some childRow =>
          by_cases done : childRow.row.status = .done
          · exact (before (by simp [statusAt, found, done])).elim
          · simp [World.stopFamily, statusAt, put, self, child, found, done,
              Issue.withStop, V3.IssueRow.edit] at after
      · exact (before (by simpa [World.stopFamily, statusAt, put, self, child] using after)).elim

private def mergeCheck : CheckSubject := ⟨0, 12⟩
private def oldCheck : CheckSubject := ⟨0, 11⟩
private def delivery : DeliveryRequest := ⟨4, true, some mergeCheck⟩
private def checked (record : DeliveryResult) (results : Table CheckSubject CheckState) : CloseBasis := {
  issueRevision := 2
  verification := some ⟨1, [mergeCheck], .repository [delivery]⟩
  results
  deliveryResults := put (fun _ => none) 4 (some record)
}
private def marks (subject : CheckSubject) : Table CheckSubject CheckState :=
  put (fun _ => none) subject (some .holds)
private def activeIssue (basis : CloseBasis) : Issue := {
  row := ⟨.in_progress, true, ⟨2, 0⟩⟩
  closeBasis := basis
}
private def world (basis : CloseBasis) : World := {
  dispatch := { issues := put (fun _ => none) 0 (some (activeIssue basis)) }
}

private theorem goodBasis : (checked .mergedIntoProtectedBase (marks mergeCheck)).holds 2 := by
  refine ⟨rfl, _, rfl, ?_, ?_, rfl, rfl⟩
  · intro c member
    have eq : c = mergeCheck := by simpa using member
    subst c
    rfl
  · refine ⟨(fun h => by cases h), ?_⟩
    intro pr member
    have eq : pr = delivery := by simpa using member
    subst pr
    exact ⟨rfl, fun _ => ⟨mergeCheck, rfl, rfl⟩⟩

theorem completeDeliveryCanClose : ∃ t,
    Move (world (checked .mergedIntoProtectedBase (marks mergeCheck))) .dispatch (.close 0) t ∧
    statusAt t.dispatch.issues 0 = some .done := by
  let basis := checked .mergedIntoProtectedBase (marks mergeCheck)
  exact ⟨_, .close (world basis) 0 (activeIssue basis) 0 ⟨0, 0⟩ rfl rfl rfl (Or.inl rfl) goodBasis, rfl⟩

private theorem badBasisCannotWriteDone (basis : CloseBasis) (bad : ¬ basis.holds 2)
    {t : World} {p : Part} {e : Event} (step : Move (world basis) p e t) :
    statusAt t.dispatch.issues 0 ≠ some .done := by
  intro after
  obtain ⟨x, _, _, found, complete, _⟩ := onlyAuthorizedCloseWritesDone 0 step
    (by decide : some IssueStatus.in_progress ≠ some .done) after
  have matchIssue : activeIssue basis = x := Option.some.inj found
  subst x
  exact bad complete

theorem staleOrMissingCheckCannotClose (results : Table CheckSubject CheckState)
    (missing : results mergeCheck ≠ some .holds) {t : World} {p : Part} {e : Event}
    (step : Move (world (checked .mergedIntoProtectedBase results)) p e t) :
    statusAt t.dispatch.issues 0 ≠ some .done := by
  apply badBasisCannotWriteDone _ ?_ step
  intro good
  obtain ⟨_, v, eq, agreed, _⟩ := good
  have exactV : ⟨1, [mergeCheck], .repository [delivery]⟩ = v := Option.some.inj eq
  subst v
  exact missing (agreed mergeCheck (by simp))

theorem openOrIntermediateDeliveryCannotClose (result : DeliveryResult)
    (wrong : result ≠ .mergedIntoProtectedBase) {t : World} {p : Part} {e : Event}
    (step : Move (world (checked result (marks mergeCheck))) p e t) :
    statusAt t.dispatch.issues 0 ≠ some .done := by
  apply badBasisCannotWriteDone _ ?_ step
  intro good
  obtain ⟨_, v, eq, _, delivered, _⟩ := good
  have exactV : ⟨1, [mergeCheck], .repository [delivery]⟩ = v := Option.some.inj eq
  subst v
  exact wrong (Option.some.inj (delivered.2 delivery (by simp)).1)

-- Instantiates the stale-subject control separately from a missing result.
theorem staleSubjectCannotClose {t : World} {p : Part} {e : Event}
    (step : Move (world (checked .mergedIntoProtectedBase (marks oldCheck))) p e t) :
    statusAt t.dispatch.issues 0 ≠ some .done :=
  staleOrMissingCheckCannotClose (marks oldCheck) (by decide : none ≠ some CheckState.holds) step

theorem missingSubjectCannotClose {t : World} {p : Part} {e : Event}
    (step : Move (world (checked .mergedIntoProtectedBase (fun _ => none))) p e t) :
    statusAt t.dispatch.issues 0 ≠ some .done :=
  staleOrMissingCheckCannotClose (fun _ => none) (by decide : none ≠ some CheckState.holds) step

end Engine.V6
