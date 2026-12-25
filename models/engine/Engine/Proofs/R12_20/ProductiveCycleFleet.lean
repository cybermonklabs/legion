import Engine.Proofs.R12_20.ProductiveDefs

namespace Engine.V7.Proofs.R12_20.Productive

open Engine.V6 Contracts TimedFleet

theorem priorWorkerNext (c id : Nat) :
    priorWorker (c + 1) id ↔ id = worker c ∨ priorWorker c id := by
  unfold priorWorker worker
  omega

theorem owedAtNext (c o : Nat) :
    (20 ≤ o ∧ o ≤ 20 + (c + 1)) ↔ o = owed (c + 1) ∨ (20 ≤ o ∧ o ≤ 20 + c) := by
  unfold owed
  omega

private theorem decidedAtNext (c o : Nat) :
    (20 ≤ o ∧ o < 20 + (c + 1)) ↔ o = owed c ∨ (20 ≤ o ∧ o < 20 + c) := by
  unfold owed
  omega

private theorem workAtNext (c : Nat) : workAt c 9 = workAt (c + 1) 0 := by
  funext i r
  by_cases hi : i = 2
  · subst i
    by_cases hr : r = request c
    · subst r
      simp [workAt, holderWork, holderKey, workBase, put, request]
    · have notLast : ¬ (r.runEpoch = 0 ∧ r.report = c + 1) := by
        rintro ⟨he, hn⟩
        apply hr
        cases r
        simp_all [request]
      have interval' : (r.runEpoch = 0 ∧ 1 ≤ r.report ∧ r.report ≤ c + 1) ↔
          (r.runEpoch = 0 ∧ 1 ≤ r.report ∧ r.report ≤ c) := by omega
      simp [workAt, holderWork, holderKey, workBase, put, hr, interval']
  · simp [workAt, holderWork, holderKey, workBase, hi]

private theorem obligationWrap (c : Nat) : obligationsAt c 9 = obligationsAt (c + 1) 0 := by
  funext o
  by_cases h : o = owed (c + 1)
  · subst o
    have sub : owed (c + 1) - 20 = c + 1 := by unfold owed; omega
    simp [obligationsAt, obligationsBase, owedAtNext, put, sub]
  · simp [obligationsAt, obligationsBase, owedAtNext, put, h]

private theorem decidedWrap (c : Nat) : decidedAt c 9 = decidedAt (c + 1) 0 := by
  funext o
  by_cases h : o = owed c
  · subst o
    have sub : owed c - 20 = c := by unfold owed; omega
    simp [decidedAt, decidedBase, decidedAtNext, put, sub]
  · simp [decidedAt, decidedBase, decidedAtNext, put, h]

private theorem decisionsWrap (c : Nat) : decisionsAt c 9 = decisionsAt (c + 1) 0 := by
  funext o
  by_cases h : o = owed c
  · subst o
    have sub : owed c - 20 = c := by unfold owed; omega
    simp [decisionsAt, decisionsBase, decidedAtNext, put, sub]
  · simp [decisionsAt, decisionsBase, decidedAtNext, put, h]

private theorem requestsWrap (c : Nat) : requestsAt c 9 = requestsAt (c + 1) 0 := by
  funext q
  have bound : q < c + 1 ↔ q = c ∨ q < c := by omega
  by_cases h : q = c <;> simp [requestsAt, requestsBase, transport, bound, put, h]

private theorem repliesWrap (c : Nat) : repliesAt c 9 = repliesAt (c + 1) 0 := by
  funext q
  have bound : q < c + 1 ↔ q = c ∨ q < c := by omega
  by_cases h : q = c <;> simp [repliesAt, repliesBase, transport, bound, put, h]

private theorem attemptsWrap (c : Nat) : attemptsAt c 9 = attemptsAt (c + 1) 0 := by
  funext id
  by_cases h : id = worker c
  · subst id
    have h3 : worker c ≠ 3 := by change (10 + c : Nat) ≠ 3; omega
    have h4 : worker c ≠ 4 := by change (10 + c : Nat) ≠ 4; omega
    simp [attemptsAt, attemptsBase, priorWorkerNext, put, h3, h4]
  · simp [attemptsAt, attemptsBase, priorWorkerNext, put, h]

private theorem ticketsWrap (c : Nat) : ticketsAt c 9 = ticketsAt (c + 1) 0 := by
  funext id
  by_cases h : id = worker c
  · subst id
    have sub : worker c - 10 = c := by change (10 + c : Nat) - 10 = c; omega
    simp [ticketsAt, ticketsBase, priorWorkerNext, put, sub]
  · simp [ticketsAt, ticketsBase, priorWorkerNext, put, h]

private theorem outboxWrap (c : Nat) : outboxAt c 9 = outboxAt (c + 1) 0 := by
  funext id
  by_cases h : id = worker c
  · subst id
    have h3 : worker c ≠ 3 := by change (10 + c : Nat) ≠ 3; omega
    simp [outboxAt, outboxBase, priorWorkerNext, put, h3]
  · simp [outboxAt, outboxBase, priorWorkerNext, put, h]

private theorem failuresWrap (c : Nat) : failuresAt c 9 = failuresAt (c + 1) 0 := by
  funext id
  by_cases h : id = worker c <;> simp [failuresAt, failuresBase, priorWorkerNext, put, h]

private theorem startsWrap (c : Nat) : startsAt c 9 = startsAt (c + 1) 0 := by
  funext id
  by_cases h : id = worker c
  · subst id
    have h3 : worker c ≠ 3 := by change (10 + c : Nat) ≠ 3; omega
    have h4 : worker c ≠ 4 := by change (10 + c : Nat) ≠ 4; omega
    have sub : worker c - 10 = c := by change (10 + c : Nat) - 10 = c; omega
    simp [startsAt, startsBase, priorWorkerNext, put, h3, h4, sub]
  · simp [startsAt, startsBase, priorWorkerNext, put, h]

private theorem sentWrap (c : Nat) : sentAt c 9 = sentAt (c + 1) 0 := by
  funext id
  by_cases h : id = worker c <;> simp [sentAt, sentBase, priorWorkerNext, put, h]

private theorem resultsWrap (c : Nat) : resultsAt c 9 = resultsAt (c + 1) 0 := by
  funext id
  by_cases h : id = worker c
  · subst id
    have h3 : worker c ≠ 3 := by change (10 + c : Nat) ≠ 3; omega
    have h4 : worker c ≠ 4 := by change (10 + c : Nat) ≠ 4; omega
    have sub : worker c - 10 = c := by change (10 + c : Nat) - 10 = c; omega
    simp [resultsAt, resultsBase, priorWorkerNext, put, h3, h4, sub]
  · simp [resultsAt, resultsBase, priorWorkerNext, put, h]

theorem fleetWrap (faulty : Bool) (c : Nat) : fleetAt faulty c 9 = fleetAt faulty (c + 1) 0 := by
  simp only [fleetAt, obligationWrap, workAtNext, decidedWrap, decisionsWrap, requestsWrap,
    repliesWrap, attemptsWrap, ticketsWrap, outboxWrap, failuresWrap, startsWrap, sentWrap, resultsWrap]
  rfl

#print axioms priorWorkerNext
#print axioms owedAtNext
#print axioms decidedAtNext
#print axioms workAtNext
#print axioms obligationWrap
#print axioms decidedWrap
#print axioms decisionsWrap
#print axioms requestsWrap
#print axioms repliesWrap
#print axioms attemptsWrap
#print axioms ticketsWrap
#print axioms outboxWrap
#print axioms failuresWrap
#print axioms startsWrap
#print axioms sentWrap
#print axioms resultsWrap
#print axioms fleetWrap

end Engine.V7.Proofs.R12_20.Productive
