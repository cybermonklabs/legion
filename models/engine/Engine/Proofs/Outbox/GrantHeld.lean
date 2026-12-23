import Engine.Proofs.Outbox.GrantCurrency
import Engine.Proofs.Outbox.GrantSlotFrame
import Engine.Proofs.Outbox.IssueBasis
import Engine.Proofs.Ownership.ReservationOrigin
import Engine.Proofs.R9.OutboxFrames

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet

private def UniqueSlots (slots : List Admission.Reservation) : Prop :=
  ∀ a ∈ slots, ∀ b ∈ slots, a.key.issue = b.key.issue → a = b

private theorem uniqueAfterSlotChange {s t : Fleet.State} (edge : SlotChange s t)
    (unique : UniqueSlots s.occupied) : UniqueSlots t.occupied := by
  cases edge with
  | unchanged held _ _ | answer _ _ _ _ _ held _ _ _ => rw [held]; exact unique
  | release _ _ _ changed _ _ =>
    rw [changed]
    intro a ha b hb same
    exact unique a (List.mem_filter.mp ha).1 b (List.mem_filter.mp hb).1 same
  | reserve res _ _ _ _ _ free _ held _ _ =>
    rw [held]
    intro a ha b hb same
    rcases List.mem_cons.mp ha with rfl | oldA
    · rcases List.mem_cons.mp hb with rfl | oldB
      · rfl
      · exact (free b oldB same.symm).elim
    · rcases List.mem_cons.mp hb with rfl | oldB
      · exact (free a oldA same).elim
      · exact unique a oldA b oldB same

private theorem bootedUniqueSlots (r : Runner Original) (boot : Boots r) (n : Nat) : UniqueSlots (fleet (r.state n)).occupied := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
    change UniqueSlots (r.state 0).fleet.fleet.occupied
    rw [empty]
    simp [UniqueSlots]
  | succ k ih => exact uniqueAfterSlotChange (slotChangeAt r k) ih

private theorem slotReplySticks {s t : Fleet.State} (edge : SlotChange s t) {id : Nat} {reply : Admission.Reply}
    (saved : s.grantReplies id = some reply) : t.grantReplies id = some reply := by
  cases edge with
  | unchanged _ _ eq | reserve _ _ _ _ _ _ _ _ _ _ eq | release _ _ _ _ _ eq => rwa [eq]
  | answer written _ _ _ _ _ _ fresh recorded =>
    rw [recorded]
    by_cases same : id = written
    · subst id
      rw [fresh] at saved
      cases saved
    · simpa only [put, ite_eq_right same] using saved

theorem grantReplyPersists (r : Runner Original) (n id : Nat) (reply : Admission.Reply)
    (saved : (fleet (r.state n)).grantReplies id = some reply) :
    ∀ m ≥ n, (fleet (r.state m)).grantReplies id = some reply := by
  intro m later
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => exact saved
  | succ k ih => exact slotReplySticks (slotChangeAt r (n+k)) ih

theorem unansweredGrantEarlier (r : Runner Original) {n m id : Nat} (before : m ≤ n)
    (unanswered : (fleet (r.state n)).grantReplies id = none) : (fleet (r.state m)).grantReplies id = none := by
  cases saved : (fleet (r.state m)).grantReplies id with
  | none => rfl
  | some reply => cases unanswered.symm.trans (grantReplyPersists r m id reply saved n before)

private theorem allocationOnWrite (r : Runner Original) (k id : Nat) (res : Admission.Reservation)
    (fresh : (fleet (r.state k)).grants id = none)
    (stored : (fleet (r.state (k+1))).grants id = some res) :
    res.id = id ∧ res ∈ (fleet (r.state (k+1))).occupied ∧
    ∃ row, (world (r.state k)).dispatch.issues res.key.issue = some row ∧ res.basis = row.row.basis ∧
      res.key = row.key res.key.issue ∧ Admission.Issue.route row res.route := by
  cases slotChangeAt r k with
  | unchanged _ unchanged _ | release _ _ _ _ unchanged _ | answer _ _ _ _ _ _ unchanged _ _ =>
    rw [unchanged, fresh] at stored
    cases stored
  | reserve written row current basis scope route free unused held table _ =>
    rw [table] at stored
    by_cases same : id = written.id
    · rw [put, ite_eq_left same] at stored
      have exactRes := Option.some.inj stored
      subst res
      exact ⟨same.symm, by rw [held]; exact List.mem_cons_self, row, current, basis, scope, route⟩
    · rw [put, ite_eq_right same, fresh] at stored
      cases stored

private theorem heldSlotStaysAtTodo {s t : Fleet.State} (delta : SlotChange s t) (unique : UniqueSlots s.occupied)
    (res : Admission.Reservation) (held : res ∈ s.occupied) (row : Issue)
    (current : s.engine.world.dispatch.issues res.key.issue = some row)
    (sameRun : row.key res.key.issue = res.key) (todo : row.row.status = .todo)
    (unanswered : s.grantReplies res.id = none) : res ∈ t.occupied := by
  cases delta with
  | unchanged same _ _ | answer _ _ _ _ _ same _ _ _ => rwa [same]
  | reserve _ _ _ _ _ _ _ _ added _ _ => rw [added]; exact List.mem_cons_of_mem _ held
  | release other heldOther allowed changed _ _ =>
    rw [changed]
    refine List.mem_filter.mpr ⟨held, ?_⟩
    have different : res.key.issue ≠ other.key.issue := by
      intro same
      have exactRes := unique res held other heldOther same
      subst other
      rcases allowed with ⟨why, already⟩ | ⟨currentRow, found, terminal⟩
      · rw [unanswered] at already
        cases already
      · have exactRow := Option.some.inj (found.symm.trans current)
        subst currentRow
        simp [sameRun, todo] at terminal
    simpa using different

/-- Before the first answer, any later canonically successful reservation
has held its exact original slot from allocation through that cut. The
admission basis cannot be restored by a later resume or another status edit. -/
theorem successfulPendingGrantHistory (r : Runner Original) (boot : Boots r)
    (n id : Nat) (res : Admission.Reservation) (grant : V3.Grant)
    (stored : (fleet (r.state n)).grants id = some res) (route : res.route = .needsGrant)
    (unanswered : (fleet (r.state n)).grantReplies id = none)
    (success : ((fleet (r.state n)).admission.answer res).1 = .committed grant) :
    ∃ source < n, ∃ first, (r.event source).capturedFleet = some (.base (.admission (.reserve id))) ∧
      (fleet (r.state source)).grants id = none ∧ (fleet (r.state (source+1))).grants id = some res ∧
      (world (r.state source)).dispatch.issues res.key.issue = some first ∧
      (∀ j, source+1 ≤ j → j ≤ n → NativeDrain.HeldPendingGrant (timed (r.state j)) res.key.issue id) ∧
      (∀ j, source ≤ j → j ≤ n → ∃ row, (world (r.state j)).dispatch.issues res.key.issue = some row ∧
        row.row.status = .todo) := by
  obtain ⟨source, earlier, _, label, fresh, allocated, _⟩ := Ownership.reservationOrigin r boot n id res stored
  obtain ⟨identity, held, first, initial, basis, scope, firstRoute⟩ := allocationOnWrite r source id res fresh allocated
  obtain ⟨last, seen, lastBasis, _, _⟩ := committedGrantHasTodoBasis (fleet (r.state n)).admission res grant success
  have firstTodo : first.row.status = .todo := by simpa only [route, Admission.Issue.route] using firstRoute
  have frozen (j : Nat) (lower : source ≤ j) (upper : j ≤ n) :
      ∃ row, (world (r.state j)).dispatch.issues res.key.issue = some row ∧
        row.key res.key.issue = res.key ∧ row.row.status = .todo := by
    have rev := congrArg V3.Basis.revision (lastBasis.trans basis)
    obtain ⟨row, visible, same⟩ := issueRowWasFrozen r initial seen rev lower upper
    have keyEq : row.key res.key.issue = first.key res.key.issue :=
      congrArg (fun v : V3.IssueRow => (⟨res.key.issue, v.basis.epoch⟩ : EscalationKey)) same
    exact ⟨row, visible, keyEq.trans scope.symm, (congrArg V3.IssueRow.status same).trans firstTodo⟩
  have kept (j : Nat) : source+1 ≤ j → j ≤ n → res ∈ (fleet (r.state j)).occupied := by
    induction j with
    | zero => intro impossible; omega
    | succ j ih =>
      intro lower upper
      by_cases firstCut : j+1 = source+1
      · simpa only [firstCut] using held
      · have after : source+1 ≤ j := by omega
        have before : j ≤ n := by omega
        obtain ⟨row, current, exactRun, todo⟩ := frozen j (by omega) before
        exact heldSlotStaysAtTodo (slotChangeAt r j) (bootedUniqueSlots r boot j) res (ih after before)
          row current exactRun todo (identity.symm ▸ unansweredGrantEarlier r before unanswered)
  refine ⟨source, earlier, first, label, fresh, allocated, initial, ?_, ?_⟩
  · intro j lower upper
    obtain ⟨row, current, sameRun, todo⟩ := frozen j (by omega) upper
    exact ⟨res, kept j lower upper, identity, rfl, route,
      (R9.canonicalRequestsPersist r (source+1)).1 id res allocated j lower,
      unansweredGrantEarlier r upper unanswered, row, current, sameRun, Or.inl todo⟩
  · intro j lower upper
    obtain ⟨row, current, _, todo⟩ := frozen j lower upper
    exact ⟨row, current, todo⟩

theorem successfulPendingGrantHeldThroughout (r : Runner Original) (boot : Boots r)
    (n id : Nat) (res : Admission.Reservation) (grant : V3.Grant)
    (stored : (fleet (r.state n)).grants id = some res) (route : res.route = .needsGrant)
    (unanswered : (fleet (r.state n)).grantReplies id = none)
    (success : ((fleet (r.state n)).admission.answer res).1 = .committed grant) :
    ∃ source < n, (r.event source).capturedFleet = some (.base (.admission (.reserve id))) ∧
      ∀ j, source+1 ≤ j → j ≤ n → NativeDrain.HeldPendingGrant (timed (r.state j)) res.key.issue id := by
  obtain ⟨source, earlier, _, label, _, _, _, held, _⟩ :=
    successfulPendingGrantHistory r boot n id res grant stored route unanswered success
  exact ⟨source, earlier, label, held⟩

theorem occupiedReservationsAgree (r : Runner Original) (boot : Boots r) (n : Nat)
    (a b : Admission.Reservation) (heldA : a ∈ (fleet (r.state n)).occupied)
    (heldB : b ∈ (fleet (r.state n)).occupied) (sameIssue : a.key.issue = b.key.issue) : a = b :=
  bootedUniqueSlots r boot n a heldA b heldB sameIssue

private def SlotCanonical (s : Fleet.State) : Prop :=
  ∀ res ∈ s.occupied, s.grants res.id = some res

private theorem slotCanonicalStep {s t : Fleet.State} (delta : SlotChange s t)
    (before : SlotCanonical s) : SlotCanonical t := by
  cases delta with
  | unchanged held grants _ | answer _ _ _ _ _ held grants _ _ =>
    rw [show SlotCanonical t = (∀ res ∈ t.occupied, t.grants res.id = some res) from rfl, held, grants]
    exact before
  | reserve new _ _ _ _ _ _ fresh added grants _ =>
    intro res held
    rw [added] at held
    rw [grants]
    rcases List.mem_cons.mp held with rfl | old
    · simp [put]
    · have found := before res old
      have different : res.id ≠ new.id := by
        intro same
        rw [same, fresh] at found
        cases found
      simpa only [put, ite_eq_right different] using found
  | release _ _ _ held grants _ =>
    intro res member
    rw [held] at member
    rw [grants]
    exact before res (List.mem_filter.mp member).1

private def RepliesHaveRoute (s : Fleet.State) : Prop :=
  ∀ id, s.grantReplies id ≠ none → ∃ res, s.grants id = some res ∧ res.route = .needsGrant

private theorem repliesHaveRouteStep {s t : Fleet.State} (delta : SlotChange s t)
    (before : RepliesHaveRoute s) : RepliesHaveRoute t := by
  cases delta with
  | unchanged _ grants replies | release _ _ _ _ grants replies =>
    intro id written
    rw [replies] at written
    rw [grants]
    exact before id written
  | reserve new _ _ _ _ _ _ fresh _ stored replies =>
    intro id written
    rw [replies] at written
    obtain ⟨res, known, needs⟩ := before id written
    by_cases same : id = new.id
    · rw [same, fresh] at known
      cases known
    · exact ⟨res, by rw [stored, put, ite_eq_right same]; exact known, needs⟩
  | answer written res _ asked route _ saved _ recorded =>
    intro id known
    rw [saved]
    by_cases same : id = written
    · subst id
      exact ⟨res, asked, route⟩
    · rw [recorded, put, ite_eq_right same] at known
      exact before id known

private theorem bootedGrantSlots (r : Runner Original) (boot : Boots r) (n : Nat) :
    SlotCanonical (fleet (r.state n)) ∧ RepliesHaveRoute (fleet (r.state n)) := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
    change SlotCanonical (r.state 0).fleet.fleet ∧ RepliesHaveRoute (r.state 0).fleet.fleet
    rw [empty]
    simp [SlotCanonical, RepliesHaveRoute]
  | succ k ih =>
    exact ⟨slotCanonicalStep (slotChangeAt r k) ih.1, repliesHaveRouteStep (slotChangeAt r k) ih.2⟩

theorem heldReservationHasCanonicalGrant (r : Runner Original) (boot : Boots r) (n : Nat)
    (res : Admission.Reservation) (held : res ∈ (fleet (r.state n)).occupied) :
    (fleet (r.state n)).grants res.id = some res :=
  (bootedGrantSlots r boot n).1 res held

#print axioms heldReservationHasCanonicalGrant

theorem alreadyWorkingSlotHasNoGrantReply (r : Runner Original) (boot : Boots r) (n : Nat)
    (res : Admission.Reservation) (held : res ∈ (fleet (r.state n)).occupied) (working : res.route = .alreadyWorking) :
    (fleet (r.state n)).grantReplies res.id = none := by
  apply Classical.byContradiction
  intro replied
  obtain ⟨canonical, routes⟩ := bootedGrantSlots r boot n
  obtain ⟨other, reserved, needs⟩ := routes res.id replied
  have equal := Option.some.inj (reserved.symm.trans (canonical res held))
  subst other
  rw [working] at needs
  cases needs

#print axioms occupiedReservationsAgree
#print axioms alreadyWorkingSlotHasNoGrantReply
#print axioms unansweredGrantEarlier
#print axioms grantReplyPersists
#print axioms successfulPendingGrantHeldThroughout

end Engine.V7.Contracts.Proofs.Outbox
