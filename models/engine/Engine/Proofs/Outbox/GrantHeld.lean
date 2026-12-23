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
  | unchanged held _ _ | answer _ _ held _ _ _ => rw [held]; exact unique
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
  | answer written _ _ _ fresh recorded =>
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
  | unchanged _ unchanged _ | release _ _ _ _ unchanged _ | answer _ _ _ unchanged _ _ =>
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
  | unchanged same _ _ | answer _ _ same _ _ _ => rwa [same]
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
theorem successfulPendingGrantHeldThroughout (r : Runner Original) (boot : Boots r)
    (n id : Nat) (res : Admission.Reservation) (grant : V3.Grant)
    (stored : (fleet (r.state n)).grants id = some res) (route : res.route = .needsGrant)
    (unanswered : (fleet (r.state n)).grantReplies id = none)
    (success : ((fleet (r.state n)).admission.answer res).1 = .committed grant) :
    ∃ source < n, (r.event source).capturedFleet = some (.base (.admission (.reserve id))) ∧
      ∀ j, source+1 ≤ j → j ≤ n → NativeDrain.HeldPendingGrant (timed (r.state j)) res.key.issue id := by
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
  refine ⟨source, earlier, label, ?_⟩
  intro j lower upper
  obtain ⟨row, current, sameRun, todo⟩ := frozen j (by omega) upper
  exact ⟨res, kept j lower upper, identity, rfl, route,
    (R9.canonicalRequestsPersist r (source+1)).1 id res allocated j lower,
    unansweredGrantEarlier r upper unanswered, row, current, sameRun, Or.inl todo⟩

#print axioms unansweredGrantEarlier
#print axioms grantReplyPersists
#print axioms successfulPendingGrantHeldThroughout

end Engine.V7.Contracts.Proofs.Outbox
