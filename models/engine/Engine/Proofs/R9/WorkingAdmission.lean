import Engine.Proofs.R9.HeldWorkingSlot
import Engine.Proofs.R9.WakeRegistrationOrigin
import Engine.Proofs.R9.OutboxFrames

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private theorem reservationFirstAllocated (r : Runner Original) (boot : Boots r) (n : Nat)
    (res : Admission.Reservation) (stored : (fleet (r.state n)).grants res.id = some res) :
    ∃ k < n, ∃ row, (r.event k).capturedFleet = some (.base (.admission (.reserve res.id))) ∧
      (world (r.state k)).dispatch.issues res.key.issue = some row ∧
      res.key = row.key res.key.issue ∧ res.basis = row.row.basis ∧ Admission.Issue.route row res.route := by
  obtain ⟨k, earlier, _, label, missing, written, _⟩ := Ownership.reservationOrigin r boot n res.id res stored
  have impossible (same : (fleet (r.state (k + 1))).grants = (fleet (r.state k)).grants) : False := by
    rw [same, missing] at written
    cases written
  cases Outbox.slotChangeAt r k with
  | unchanged _ grants _ => exact (impossible grants).elim
  | release _ _ _ _ grants _ => exact (impossible grants).elim
  | answer _ _ _ _ _ _ grants _ _ => exact (impossible grants).elim
  | reserve new row found basis belongs route _ _ _ grants _ =>
    rw [grants, put] at written
    by_cases same : res.id = new.id
    · rw [ite_eq_left same] at written
      have agrees := Option.some.inj written
      subst new
      exact ⟨k, earlier, row, label, found, belongs, basis, route⟩
    · rw [ite_eq_right same, missing] at written
      cases written

private theorem committedReplyFirstWritten (r : Runner Original) (boot : Boots r) (n : Nat)
    (id : Nat) (grant : V3.Grant)
    (paid : (fleet (r.state n)).grantReplies id = some (.committed grant)) :
    ∃ k < n, ∃ res, (fleet (r.state k)).grants id = some res ∧
      (fleet (r.state k)).grantReplies id = none ∧
      (fleet (r.state (k + 1))).grantReplies id = some (.committed grant) := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
    change (r.state 0).fleet.fleet.grantReplies id = _ at paid
    rw [empty] at paid
    cases paid
  | succ k earlier =>
    have inherited (already : (fleet (r.state k)).grantReplies id = some (.committed grant)) :
        ∃ m < k + 1, ∃ res, (fleet (r.state m)).grants id = some res ∧
          (fleet (r.state m)).grantReplies id = none ∧
          (fleet (r.state (m + 1))).grantReplies id = some (.committed grant) := by
      obtain ⟨m, before, res, info⟩ := earlier already
      exact ⟨m, by omega, res, info⟩
    cases Outbox.slotChangeAt r k with
    | unchanged _ _ replies => exact inherited (by rwa [replies] at paid)
    | release _ _ _ _ _ replies => exact inherited (by rwa [replies] at paid)
    | reserve _ _ _ _ _ _ _ _ _ _ replies => exact inherited (by rwa [replies] at paid)
    | answer changed res _ asked _ _ _ fresh recorded =>
      by_cases same : id = changed
      · subst changed
        exact ⟨k, Nat.lt_succ_self _, res, asked, fresh, paid⟩
      · rw [recorded, put, ite_eq_right same] at paid
        exact inherited paid

private theorem grantAnswerInstallsActive (s : Admission.State) (res : Admission.Reservation) (grant : V3.Grant)
    (basis : res.key.epoch = res.basis.epoch) (success : (s.answer res).1 = .committed grant) :
    ∃ row, (s.answer res).2.dispatch.issues res.key.issue = some row ∧ res.key = row.key res.key.issue ∧ row.active := by
  obtain ⟨old, found, aligned, todo, managed⟩ := Outbox.committedGrantHasTodoBasis s res grant success
  by_cases eligible : s.eligibility res.key.issue = some ⟨old.row.basis, true⟩
  · have applied : V3.grantAdmission old.row res.basis true =
        some (old.row.edit .in_progress false, ⟨(old.row.edit .in_progress false).basis.epoch,
          (old.row.edit .in_progress false).basis.revision⟩) := by
      simp [V3.grantAdmission, aligned, todo, managed]
    simp only [Admission.State.answer, found, ite_eq_left eligible, applied]
    have writtenEpoch : res.key.epoch = (old.row.edit .in_progress false).basis.epoch := by
      simpa [V3.IssueRow.edit] using basis.trans (congrArg V3.Basis.epoch aligned.symm)
    have issue : res.key = ({ old with row := old.row.edit .in_progress false } : Issue).key res.key.issue :=
      congrArg (fun epoch => EscalationKey.mk res.key.issue epoch) writtenEpoch
    exact ⟨_, by simp [put], issue, Or.inl rfl⟩
  · simp [Admission.State.answer, found, eligible] at success

private theorem actualGrantCommitsActive {s t : Fleet.State} {p id}
    (res : Admission.Reservation) (grant : V3.Grant)
    (move : Fleet.Step s p (.admission (.reply id)) t)
    (stored : s.grants id = some res) (basis : res.key.epoch = res.basis.epoch)
    (committed : t.grantReplies id = some (.committed grant)) :
    ∃ row, t.engine.world.dispatch.issues res.key.issue = some row ∧ res.key = row.key res.key.issue ∧ row.active := by
  cases move
  cases ‹Admission.Step _ _ _ _›
  expose_names
  have actual : (s.admission.requests id) = some res := stored
  have same := Option.some.inj (sent.symm.trans actual)
  subst res
  have success : (s.admission.answer r).1 = .committed grant := by
    change put s.grantReplies id (some (s.admission.answer r).1) id = _ at committed
    exact Option.some.inj (by simpa [put] using committed)
  exact grantAnswerInstallsActive s.admission r grant basis success

/-- An admitted reservation was attached to an already active row at
allocation, or the exact successful grant handler made its run active.
The cut belongs to this reservation, not a later same-issue grant. -/
theorem admittedReservationActiveOrigin (r : Runner Original) (boot : Boots r) (n : Nat)
    (res : Admission.Reservation) (occupied : res ∈ (fleet (r.state n)).occupied)
    (payment : res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state n)).grantReplies res.id = some (.committed grant)) :
    (res.route = .alreadyWorking ∧ ∃ k < n, ∃ row,
      (r.event k).capturedFleet = some (.base (.admission (.reserve res.id))) ∧
      (world (r.state k)).dispatch.issues res.key.issue = some row ∧
      res.key = row.key res.key.issue ∧ res.basis = row.row.basis ∧ row.active) ∨
    ∃ m < n, ∃ grant,
      Seen r m (.base (.admission (.reply res.id))) ∧ (fleet (r.state m)).grants res.id = some res ∧
      (fleet (r.state m)).grantReplies res.id = none ∧
      (fleet (r.state (m + 1))).grantReplies res.id = some (.committed grant) ∧
      (timed (r.state (m + 1))).current res.key := by
  have saved := Outbox.heldReservationHasCanonicalGrant r boot n res occupied
  obtain ⟨alloc, before, first, allocation, allocated, run, basis, route⟩ := reservationFirstAllocated r boot n res saved
  rcases payment with working | ⟨grant, paid⟩
  · have active : first.active := by simpa only [working, Admission.Issue.route] using route
    exact Or.inl ⟨working, alloc, before, first, allocation, allocated, run, basis, active⟩
  · obtain ⟨m, earlier, canonical, original, unanswered, reply⟩ := committedReplyFirstWritten r boot n res.id grant paid
    have still := (canonicalRequestsPersist r m).1 res.id canonical original n (Nat.le_of_lt earlier)
    have sameReservation := Option.some.inj (still.symm.trans saved)
    subst canonical
    have label := (grantReplyHasExactHandler r m res.id res original unanswered (by rw [reply]; intro bad; cases bad)).1
    have move := TimedFleet.projectsFleet (selectedGrantReplyTimed r m res.id label)
    have epoch : res.key.epoch = res.basis.epoch :=
      (congrArg EscalationKey.epoch run).trans (congrArg V3.Basis.epoch basis.symm)
    exact Or.inr ⟨m, earlier, grant, label, original, unanswered, reply,
      actualGrantCommitsActive res grant move original epoch reply⟩

#print axioms admittedReservationActiveOrigin

/-- If a current-key row still holds an admitted reservation, that same run
started active and never left it. In-flight grants are a separate case. -/
theorem admittedWorkingIsCurrent (r : Runner Original) (boot : Boots r) (n : Nat) (key : EscalationKey) (row : Issue)
    (held : (fleet (r.state n)).hasAdmittedSlot key)
    (known : (world (r.state n)).dispatch.issues key.issue = some row) (same : row.key key.issue = key) :
    (timed (r.state n)).current key := by
  obtain ⟨res, occupied, belongs, payment⟩ := held
  have activeOrigin : ∃ k ≤ n, (timed (r.state k)).current res.key := by
    rcases admittedReservationActiveOrigin r boot n res occupied payment with
      ⟨_, m, earlier, row, _, found, same, _, active⟩ | ⟨m, earlier, _, _, _, _, _, active⟩
    · exact ⟨m, Nat.le_of_lt earlier, row, found, same, active⟩
    · exact ⟨m + 1, earlier, active⟩
  obtain ⟨k, before, active⟩ := activeOrigin
  rw [belongs] at active
  exact currentAcrossSameRun r k n key active row known same.symm n before (Nat.le_refl _)

#print axioms admittedWorkingIsCurrent

end Engine.V7.Contracts.Proofs.R9
