import Policy.Model

namespace Policy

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

theorem private_project_denied {s : PolicySet} {name : String} {r : Requester} {d : Decision}
    {secret : Secret} (hs : s.secrets.lookup name = some secret) (hp : secret.project ≠ "")
    (hstate : (r.projectStates.lookup secret.project).getD 0 = projectPrivate)
    (hn : secret.project ∉ r.projects) (h : evaluate s name r = .ok d) : d.outcome = deny := by
  rcases evaluate_served hs h with hd | ⟨-, hrule, -⟩
  · exact hd
  · have he : secret.project.isEmpty = false := by simpa [String.isEmpty_iff] using hp
    simp [projectRule, he, hstate, hn, projectPublic, projectPrivate, reasonProjectNotNamed] at hrule

theorem missing_project_denied {s : PolicySet} {name : String} {r : Requester} {d : Decision}
    {secret : Secret} (hs : s.secrets.lookup name = some secret) (hp : secret.project ≠ "")
    (hstate : (r.projectStates.lookup secret.project).getD 0 = projectMissing)
    (h : evaluate s name r = .ok d) : d.outcome = deny := by
  rcases evaluate_served hs h with hd | ⟨-, hrule, -⟩
  · exact hd
  · have he : secret.project.isEmpty = false := by simpa [String.isEmpty_iff] using hp
    simp [projectRule, he, hstate, projectPublic, projectPrivate, projectMissing, reasonProjectMissing] at hrule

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

theorem unserved_denied {s : PolicySet} {name : String} {r : Requester} {d : Decision}
    (hs : s.secrets.lookup name = none) (h : evaluate s name r = .ok d) : d.outcome = deny := by
  unfold evaluate at h
  rw [hs] at h
  simp only at h
  split at h
  · cases h; rfl
  · cases h

end Policy
