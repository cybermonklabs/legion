import Policy.Model

/-!
# Grant decision proofs

The promises requirement R3 of the grant decision names, each about `evaluate`, the copy the
comparison holds to Go's `Set.Evaluate`, over every set, name and requester:

* `restricted_denied`: a restricted member is denied every secret: `evaluate` answers an error,
  which grants nothing, or a `Deny` for the restricted-member reason, whatever the set holds.
* `private_project_denied`: a secret of a private project goes to no credential that does not
  name that project (its `projects`, the projects it names that its person may see).
* `missing_project_denied`: a secret tagged with a project Dispatch holds no project for goes to
  nobody.
* `service_secret_only_to_service`: a service's own secret goes only to that service: it is
  denied, or released at once to a requester whose service is the secret's owner, and never put
  to a person's approval.
* `unserved_denied`: a name the set does not serve is never released: an error, or a `Deny`.

`Axioms.lean` prints the axioms of every theorem here.
-/

namespace Policy

/-- Every `Decision` `evaluate` answers for a served secret before owner and tier is a `Deny`: a
restricted member, a requester its list does not name, a project rule's reason. So what owner
and tier decide is all that can release the secret. -/
theorem evaluate_served {s : PolicySet} {name : String} {r : Requester} {d : Decision}
    {secret : Secret} (hs : s.secrets.lookup name = some secret) (h : evaluate s name r = .ok d) :
    d.outcome = deny ∨
      (r.restricted = false ∧ projectRule secret.project r = .ok "" ∧ d = ownerAndTier s name r secret) := by
  unfold evaluate at h
  rw [hs] at h
  simp only at h
  split at h
  · cases h; exact Or.inl rfl
  · rename_i hr
    split at h
    · cases h; exact Or.inl rfl
    · split at h
      · cases h
      · rename_i reason hrule
        split at h
        · cases h; exact Or.inl rfl
        · rename_i hreason
          cases h
          have : reason = "" := by simpa [String.isEmpty_iff] using hreason
          subst this
          exact Or.inr ⟨by simpa using hr, hrule, rfl⟩

/-- A restricted member is denied every secret: `evaluate` answers an error, which grants
nothing, or a `Deny` for the restricted-member reason. -/
theorem restricted_denied {s : PolicySet} {name : String} {r : Requester} {d : Decision}
    (hr : r.restricted = true) (h : evaluate s name r = .ok d) :
    d.outcome = deny ∧ d.reason = reasonRestrictedMember := by
  unfold evaluate at h
  split at h
  · dsimp only at h
    split at h
    · cases h; exact ⟨rfl, rfl⟩
    · cases h
  · simp only [hr, ite_true] at h
    cases h
    exact ⟨rfl, rfl⟩

/-- A secret of a private project goes to no credential that does not name that project: every
`Decision` `evaluate` answers for it is a `Deny`. -/
theorem private_project_denied {s : PolicySet} {name : String} {r : Requester} {d : Decision}
    {secret : Secret} (hs : s.secrets.lookup name = some secret) (hp : secret.project ≠ "")
    (hstate : (r.projectStates.lookup secret.project).getD 0 = projectPrivate)
    (hn : secret.project ∉ r.projects) (h : evaluate s name r = .ok d) : d.outcome = deny := by
  rcases evaluate_served hs h with hd | ⟨-, hrule, -⟩
  · exact hd
  · have he : secret.project.isEmpty = false := by simpa [String.isEmpty_iff] using hp
    simp [projectRule, he, hstate, hn, projectPublic, projectPrivate, reasonProjectNotNamed] at hrule

/-- A secret of a project Dispatch holds no project for goes to nobody: every `Decision`
`evaluate` answers for it is a `Deny`. -/
theorem missing_project_denied {s : PolicySet} {name : String} {r : Requester} {d : Decision}
    {secret : Secret} (hs : s.secrets.lookup name = some secret) (hp : secret.project ≠ "")
    (hstate : (r.projectStates.lookup secret.project).getD 0 = projectMissing)
    (h : evaluate s name r = .ok d) : d.outcome = deny := by
  rcases evaluate_served hs h with hd | ⟨-, hrule, -⟩
  · exact hd
  · have he : secret.project.isEmpty = false := by simpa [String.isEmpty_iff] using hp
    simp [projectRule, he, hstate, projectPublic, projectPrivate, projectMissing, reasonProjectMissing] at hrule

/-- A service's own secret goes only to that service: every `Decision` `evaluate` answers for it
is a `Deny`, or an automatic release to a requester whose service is the secret's owner. No
person's approval can release it. -/
theorem service_secret_only_to_service {s : PolicySet} {name : String} {r : Requester}
    {d : Decision} {secret : Secret} (hs : s.secrets.lookup name = some secret)
    (ho : secret.ownership = ownerService) (h : evaluate s name r = .ok d) :
    d.outcome = deny ∨ (d.outcome = automatic ∧ r.service = secret.owner) := by
  rcases evaluate_served hs h with hd | ⟨-, -, rfl⟩
  · exact Or.inl hd
  · unfold ownerAndTier
    by_cases hpc : (!secret.projectChannels.isEmpty && secret.proxy.isEmpty && listsPrivate r) = true
    · simp only [hpc, ite_true]
      exact Or.inl rfl
    · simp only [hpc, Bool.false_eq_true, ite_false, ho, beq_self_eq_true, ite_true]
      by_cases hgo : (r.service == secret.owner && !withholds s r name) = true
      · simp only [hgo, ite_true]
        simp only [Bool.and_eq_true, beq_iff_eq] at hgo
        exact Or.inr ⟨trivial, hgo.1⟩
      · simp only [hgo, Bool.false_eq_true, ite_false]
        exact Or.inl trivial

/-- A name the set does not serve is never released: `evaluate` answers an error or a `Deny`. -/
theorem unserved_denied {s : PolicySet} {name : String} {r : Requester} {d : Decision}
    (hs : s.secrets.lookup name = none) (h : evaluate s name r = .ok d) : d.outcome = deny := by
  unfold evaluate at h
  rw [hs] at h
  simp only at h
  split at h
  · cases h; rfl
  · cases h

end Policy
