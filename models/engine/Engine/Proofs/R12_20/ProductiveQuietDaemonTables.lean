import Engine.Proofs.R12_20.ProductiveDefs

namespace Engine.V7.Proofs.R12_20.Productive.DaemonTables

open Engine.V6 Contracts TimedFleet

theorem memberSlot {r : Admission.Reservation} (held : r ∈ [holderSlot, parentSlot]) :
    r = holderSlot ∨ r = parentSlot := by
  simpa only [List.mem_cons, List.not_mem_nil, or_false] using held

theorem heldPersonWait {faulty c p k} (held : k.issue ∈ (fleetAt faulty c p).fleet.engine.world.daemon.slots)
    {row : Issue} (found : (fleetAt faulty c p).fleet.engine.world.dispatch.issues k.issue = some row)
    (current : k = row.key k.issue) : (fleetAt faulty c p).fleet.engine.world.openPersonWait k := by
  change k.issue ∈ [2, 0] at held
  have ids : k.issue = 2 ∨ k.issue = 0 := by
    simpa only [List.mem_cons, List.not_mem_nil, or_false] using held
  change issuesTable k.issue = some row at found
  rcases ids with h | h
  · rw [h] at found current
    have rowEq : activeIssue = row := Option.some.inj found
    subst row
    change k = holderKey at current
    subst k
    exact ⟨5, holderAsk, rfl, rfl, rfl, rfl⟩
  · rw [h] at found current
    have rowEq : activeIssue = row := Option.some.inj found
    subst row
    change k = parentKey at current
    subst k
    exact ⟨2, parentAsk, rfl, rfl, rfl, rfl⟩

theorem onlyChildDuty {faulty c p k clock}
    (cause : k.cause = .childOverdue)
    (current : k.current (fleetAt faulty c p).fleet.engine.world)
    (episode : (fleetAt faulty c p).fleet.engine.firstOrRearmed k clock) : k = duty := by
  obtain ⟨link, parentRow, childRow, parentFound, childFound, parentCurrent, childCurrent, _, _⟩ := current
  change parentsTable k.child.issue = some k.parent.issue at link
  have childId : k.child.issue = 1 := by
    by_cases h : k.child.issue = 1
    · exact h
    · simp [parentsTable, h] at link
  rw [childId] at link
  have parentId : k.parent.issue = 0 := (Option.some.inj link).symm
  change issuesTable k.parent.issue = some parentRow at parentFound
  change issuesTable k.child.issue = some childRow at childFound
  rw [parentId] at parentFound parentCurrent
  rw [childId] at childFound childCurrent
  have hz : k.episode = 0 := by
    rcases episode with zero | ⟨_, _, _, previous, _⟩
    · exact zero
    · cases previous
  have hpar : activeIssue = parentRow := Option.some.inj parentFound
  have hchild : todoIssue = childRow := Option.some.inj childFound
  subst parentRow childRow
  rcases k with ⟨parent, child, why, ep⟩
  change parentKey = parent at parentCurrent
  change childKey = child at childCurrent
  change why = .childOverdue at cause
  change ep = 0 at hz
  subst parent child why ep
  rfl

theorem attemptShape {c p id a} (found : attemptsAt c p id = some a) :
    (id = 3 ∧ a = runningParent) ∨ (id = 4 ∧ a = runningHolder) ∨
    (a = endedWorker) ∨ (id = worker c ∧ 6 ≤ p ∧ p < 8 ∧ a = pendingWorker) := by
  have base (look : attemptsBase c id = some a) :
      (id = 3 ∧ a = runningParent) ∨ (id = 4 ∧ a = runningHolder) ∨ a = endedWorker := by
    unfold attemptsBase at look
    split at look
    · exact Or.inl ⟨by assumption, (Option.some.inj look).symm⟩
    · split at look
      · exact Or.inr (Or.inl ⟨by assumption, (Option.some.inj look).symm⟩)
      · split at look
        · exact Or.inr (Or.inr (Option.some.inj look).symm)
        · cases look
  have fromBase (look : attemptsBase c id = some a) :
      (id = 3 ∧ a = runningParent) ∨ (id = 4 ∧ a = runningHolder) ∨
      a = endedWorker ∨ (id = worker c ∧ 6 ≤ p ∧ p < 8 ∧ a = pendingWorker) := by
    rcases base look with h | h | h
    · exact Or.inl h
    · exact Or.inr (Or.inl h)
    · exact Or.inr (Or.inr (Or.inl h))
  by_cases eight : 8 ≤ p
  · by_cases same : id = worker c
    · exact Or.inr (Or.inr (Or.inl (Option.some.inj (by simpa [attemptsAt, eight, put, same] using found : some endedWorker = some a)).symm))
    · exact fromBase (by simpa [attemptsAt, eight, put, same] using found)
  · by_cases six : 6 ≤ p
    · by_cases same : id = worker c
      · have eq : some pendingWorker = some a := by simpa [attemptsAt, eight, six, put, same] using found
        exact Or.inr (Or.inr (Or.inr ⟨same, six, by omega, (Option.some.inj eq).symm⟩))
      · exact fromBase (by simpa [attemptsAt, eight, six, put, same] using found)
    · exact fromBase (by simpa [attemptsAt, eight, six] using found)

theorem pendingWorkerOnly {faulty c p id ticket} (pending : (fleetAt faulty c p).pending id ticket) :
    id = worker c ∧ 6 ≤ p ∧ p < 8 ∧ ticket = workerTicket c := by
  have got : attemptsAt c p id = some ⟨ticket.key, ticket.role, .pending⟩ := pending.2.2
  rcases attemptShape got with ⟨_, same⟩ | ⟨_, same⟩ | same | ⟨rfl, six, before, _⟩
  · cases congrArg Attempt.phase same
  · cases congrArg Attempt.phase same
  · cases congrArg Attempt.phase same
  · have lookup : startsAt c p (worker c) = some ticket := pending.1
    exact ⟨rfl, six, before, (Option.some.inj (by simpa [startsAt, six, put] using lookup : some (workerTicket c) = some ticket)).symm⟩

theorem noPendingDue {faulty c p id ticket} (pending : (fleetAt faulty c p).pending id ticket)
    (due : ticket.dueAt ≤ (fleetAt faulty c p).now) : False := by
  obtain ⟨_, six, _, rfl⟩ := pendingWorkerOnly pending
  change c + 2 + 1 ≤ nowAt c p at due
  have four : 4 ≤ p := by omega
  simp [nowAt, four] at due

theorem currentWorkerLaunch {faulty c p key id} {t : V7.State}
    (edge : V7.Step (fleetAt faulty c p).fleet.engine .daemon (.workerIntent key id) t)
    (fresh : (fleetAt faulty c p).starts id = none) : 3 ≤ p ∧ p ≤ 5 ∧ key = holderKey ∧ id = worker c := by
  cases edge
  expose_names
  have older (prior : workBase c key.issue request = some work) : False := by
    unfold workBase at prior
    split at prior
    · rename_i bounds
      have same := Option.some.inj prior
      have lower := bounds.2.2.1
      have upper := bounds.2.2.2
      have sub : request.report - 1 < c := by omega
      have hid : (10 + (request.report - 1) : Nat) = (id : Nat) :=
        (congrArg V3.WorkRequest.worker same).trans attemptId
      have lo : (10 : Nat) ≤ id := hid ▸ Nat.le_add_right ..
      have hi : (id : Nat) < 10 + c := hid ▸ Nat.add_lt_add_left sub 10
      have old : priorWorker c id := ⟨lo, hi⟩
      have neCurrent : id ≠ worker c := Nat.ne_of_lt hi
      have neParent : id ≠ 3 := Nat.ne_of_gt (Nat.lt_of_lt_of_le (by decide : 3 < 10) lo)
      have neHolder : id ≠ 4 := Nat.ne_of_gt (Nat.lt_of_lt_of_le (by decide : 4 < 10) lo)
      change startsAt c p id = none at fresh
      by_cases six : 6 ≤ p <;> simp [startsAt, startsBase, six, put, old, neParent, neHolder, neCurrent] at fresh
    · cases prior
  change workAt c p key.issue request = some work at committed
  by_cases phase : 3 ≤ p
  · by_cases issue : key.issue = holderKey.issue
    · by_cases req : request = Productive.request c
      · have eq : some (Productive.work c) = some work := by
          simpa [workAt, holderWork, phase, issue, put, req] using committed
        have idEq : id = worker c := attemptId.symm.trans (congrArg V3.WorkRequest.worker (Option.some.inj eq)).symm
        have ceiling : p ≤ 5 := by
          by_cases six : 6 ≤ p
          · rw [idEq] at fresh
            change startsAt c p (worker c) = none at fresh
            simp [startsAt, six, put] at fresh
          · omega
        change issuesTable key.issue = some x at found
        have rowEq : activeIssue = x := by rw [issue] at found; exact Option.some.inj found
        subst x
        rw [issue] at current
        exact ⟨phase, ceiling, current, idEq⟩
      · have prior : workBase c key.issue request = some work := by
          simpa [workAt, holderWork, phase, issue, put, req] using committed
        exact (older prior).elim
    · have prior : workBase c key.issue request = some work := by
        simpa [workAt, holderWork, phase, issue] using committed
      exact (older prior).elim
  · exact (older (by simpa [workAt, phase] using committed)).elim

theorem obligationRange {c p id d} (found : obligationsAt c p id = some d) :
    (20 ≤ id ∧ id ≤ owed c ∧ d = owedRecord (id - 20)) ∨
    (id = owed (c + 1) ∧ 9 ≤ p ∧ d = owedRecord (c + 1)) := by
  have base (look : obligationsBase c id = some d) : 20 ≤ id ∧ id ≤ owed c ∧ d = owedRecord (id - 20) := by
    unfold obligationsBase at look
    split at look
    · rename_i bounds
      exact ⟨bounds.1, bounds.2, (Option.some.inj look).symm⟩
    · cases look
  by_cases nine : 9 ≤ p
  · by_cases same : id = owed (c + 1)
    · have eq : some (owedRecord (c + 1)) = some d := by simpa [obligationsAt, nine, put, same] using found
      exact Or.inr ⟨same, nine, (Option.some.inj eq).symm⟩
    · exact Or.inl (base (by simpa [obligationsAt, nine, put, same] using found))
  · exact Or.inl (base (by simpa [obligationsAt, nine] using found))

theorem openObligation {c p id d} (found : obligationsAt c p id = some d) (openAct : decidedAt c p id = none) :
    (id = owed c ∧ p < 3 ∧ d = owedRecord c) ∨
    (id = owed (c + 1) ∧ 9 ≤ p ∧ d = owedRecord (c + 1)) := by
  rcases obligationRange found with ⟨lo, hi, rfl⟩ | next
  · have same : id = owed c := by
      by_cases equal : id = owed c
      · exact equal
      · have prior : id < 20 + c := by unfold owed at equal hi; omega
        by_cases three : 3 ≤ p <;> simp [decidedAt, decidedBase, three, put, equal, lo, prior] at openAct
    subst id
    have early : p < 3 := by
      by_cases three : 3 ≤ p
      · simp [decidedAt, three, put] at openAct
      · omega
    have sub : owed c - 20 = c := by unfold owed; omega
    exact Or.inl ⟨rfl, early, congrArg owedRecord sub⟩
  · exact Or.inr next

theorem noNudgeDue {c p id d} (found : obligationsAt c p id = some d)
    (openAct : decidedAt c p id = none) (due : d.deadline ≤ nowAt c p) : False := by
  rcases openObligation found openAct with ⟨_, early, rfl⟩ | ⟨_, late, rfl⟩
  · have four : ¬ 4 ≤ p := by omega
    change sinceOf c + 1 ≤ nowAt c p at due
    cases c <;> simp [nowAt, four, sinceOf] at due
  · have four : 4 ≤ p := by omega
    change sinceOf (c + 1) + 1 ≤ nowAt c p at due
    simp [nowAt, four, sinceOf] at due

theorem ledgerEpochZero {faulty c p n i row} (sh : NativeShape faulty c p n)
    (found : issuesTable i = some row) : (n.drain.ledger (fleetAt faulty c p) i).epoch = 0 := by
  have mode : row.modeEpoch = 0 := by
    unfold issuesTable at found
    split at found
    · cases found; rfl
    · split at found
      · cases found; rfl
      · cases found
  unfold NativeDrain.State.ledger
  rw [sh.uncontrolled i, show (NativeDrain.world (fleetAt faulty c p)).dispatch.issues i = some row from found]
  exact mode

#print axioms memberSlot
#print axioms heldPersonWait
#print axioms onlyChildDuty
#print axioms attemptShape
#print axioms pendingWorkerOnly
#print axioms noPendingDue
#print axioms currentWorkerLaunch
#print axioms obligationRange
#print axioms openObligation
#print axioms noNudgeDue
#print axioms ledgerEpochZero

end Engine.V7.Proofs.R12_20.Productive.DaemonTables
