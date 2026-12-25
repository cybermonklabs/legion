import Engine.Proofs.R12_20.ProductiveBootSteps

/-! # The booted two-admission prefix, samples 0–22

From the empty capacity-two boot: the parent architect (issue 0, attempt 3)
is admitted and running; the holder (issue 2) is created before the child
(issue 1), so its grant ranks first; the parent registers its wait on the
child; the child becomes eligible and, after one clock tick, overdue; the
holder architect (attempt 4) is started and running. Both current keys
differ: `parentKey = ⟨0, 0⟩` and `holderKey = ⟨2, 0⟩`. -/

namespace Engine.V7.Proofs.R12_20.Productive

open Engine.V6 Contracts TimedFleet

private theorem noAttempts (f : World) (key : EscalationKey) (empty : ∀ id, f.daemon.attempts id = none) :
    ¬ LiveOrReplacing f key := by
  rintro ⟨id, _, found, _⟩
  rw [empty id] at found
  cases found

private theorem parentRank (m : OpaqueMerge.State) :
    ∀ j y other, (fleet (bootPart m 2)).admission.candidate j y other →
      (fleet (bootPart m 2)).admission.precedesOrTies 0 .needsGrant j other := by
  intro j y other found
  have elig := found.1.2.2
  have identified := found.1.1
  by_cases same : j = 0
  · subst j
    have yIs : todoIssue = y := Option.some.inj identified
    subst y
    cases other with
    | needsGrant => exact Admission.State.precedesSelf _ _ _
    | alreadyWorking => rcases found.2.1 with h | h | h | h <;> cases h
  · change put (fun _ => none) 0 (some (verdict 0).eligibility) j = some _ at elig
    simp [put, same] at elig

private theorem holderRank (m : OpaqueMerge.State) :
    ∀ j y other, (fleet (bootPart m 10)).admission.candidate j y other →
      (fleet (bootPart m 10)).admission.precedesOrTies 2 .needsGrant j other := by
  intro j y other found
  have elig := found.1.2.2
  have identified := found.1.1
  by_cases same : j = 2
  · subst j
    have yIs : todoIssue = y := Option.some.inj identified
    subst y
    cases other with
    | needsGrant => exact Admission.State.precedesSelf _ _ _
    | alreadyWorking => rcases found.2.1 with h | h | h | h <;> cases h
  · by_cases zero : j = 0
    · subst j
      exact (found.2.2 parentSlot (List.mem_cons_self ..) rfl).elim
    · change put (put (fun _ => none) 0 (some (verdict 0).eligibility)) 2 (some (verdict 2).eligibility) j =
        some _ at elig
      simp [put, same, zero] at elig

private theorem holderUnique (m : OpaqueMerge.State) : ¬ LiveOrReplacing (world (bootPart m 18)) holderKey := by
  rintro ⟨id, a, found, same, _⟩
  by_cases parent : id = 3
  · subst id
    have exact : runningParent = a := Option.some.inj found
    subst a
    cases same
  · change put (put (fun _ => none) 3 (some ⟨parentKey, .architect, .pending⟩)) 3 (some runningParent) id =
      some a at found
    simp [put, parent] at found

/-- Each of the 22 boot edges, for either comparison rule. -/
theorem twoAdmittedPath (m : OpaqueMerge.State) (faulty : Bool) :
    ∀ n < 22, RuleRunner.Step (rulesOf faulty) (bootPart m n) (prefixOwner faulty n) (prefixEvent faulty n)
      (bootPart m (n + 1)) := by
  intro n within
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later
  · exact liftFleetStep faulty (createStep (bootPart m 0) rfl rfl rfl rfl 0 none rfl) (fun h => h)
  · exact liftEligibility faulty (publishStep (bootPart m 1) rfl rfl rfl 0 rfl rfl rfl)
  · exact liftFleetStep faulty (reserveStep (bootPart m 2) rfl rfl rfl rfl 0 3 rfl
      ⟨⟨rfl, rfl, rfl⟩, rfl, fun _ h => by cases h⟩ (by decide) rfl (parentRank m) rfl rfl rfl) (fun h => h)
  · exact liftFleetStep faulty (grantStep (bootPart m 3) rfl rfl rfl rfl 0 3 rfl rfl rfl rfl rfl rfl rfl rfl)
      (fun h => h)
  · exact liftFleetStep faulty (startStep (bootPart m 4) rfl rfl rfl rfl parentKey 3 activeIssue rfl rfl
      (Or.inl rfl) rfl rfl rfl (List.mem_cons_self ..) rfl (fun ⟨_, _, h, _⟩ => by cases h) rfl rfl
      ⟨parentSlot, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩
      (noAttempts _ _ (fun _ => rfl)) rfl rfl (fun _ _ _ h => by cases h) rfl rfl) (fun h => h)
  · exact liftFleetStep faulty (sendStep (bootPart m 5) rfl rfl rfl rfl parentKey 3 activeIssue parentTicket
      rfl rfl (Or.inl rfl) rfl rfl rfl ⟨rfl, rfl, rfl⟩ rfl rfl rfl rfl rfl rfl rfl) (fun h => h)
  · exact .ingress _ (.ready 3) rfl
  · exact liftAcceptReady faulty (acceptReadyStep (bootPart m 7) rfl parentKey 3 1 activeIssue rfl rfl
      ⟨rfl, rfl, rfl⟩ rfl (by decide) rfl rfl (Or.inl rfl) rfl rfl rfl rfl rfl rfl rfl rfl rfl)
  · exact liftFleetStep faulty (createStep (bootPart m 8) rfl rfl rfl rfl 2 none rfl) (fun h => h)
  · exact liftEligibility faulty (publishStep (bootPart m 9) rfl rfl rfl 2 rfl rfl rfl)
  · exact liftFleetStep faulty (reserveStep (bootPart m 10) rfl rfl rfl rfl 2 4 rfl
      ⟨⟨rfl, rfl, rfl⟩, rfl, fun r h => by
        simp only [List.mem_singleton] at h; subst r; decide⟩ (by decide) rfl (holderRank m) rfl rfl rfl)
      (fun h => h)
  · exact liftFleetStep faulty (grantStep (bootPart m 11) rfl rfl rfl rfl 2 4 rfl rfl rfl rfl rfl rfl rfl rfl)
      (fun h => h)
  · exact liftFleetStep faulty (createStep (bootPart m 12) rfl rfl rfl rfl 1 (some 0) rfl) (fun h => h)
  · exact liftEligibility faulty (publishStep (bootPart m 13) rfl rfl rfl 1 rfl rfl rfl)
  · exact liftFleetStep faulty (declareStep (bootPart m 14) rfl rfl rfl rfl activeIssue rfl rfl rfl rfl rfl rfl rfl)
      (fun h => h)
  · exact liftFleetStep faulty (acceptWaitStep (bootPart m 15) rfl rfl rfl rfl activeIssue rfl rfl rfl rfl rfl
      rfl rfl rfl rfl rfl) (fun h => h)
  · exact liftFleetStep faulty (eligibleStep (bootPart m 16) rfl rfl rfl rfl rfl rfl) (fun h => h)
  · exact liftFleetStep faulty (tickStep (bootPart m 17) rfl rfl rfl rfl) (fun h => h)
  · exact liftFleetStep faulty (startStep (bootPart m 18) rfl rfl rfl rfl holderKey 4 activeIssue rfl rfl
      (Or.inl rfl) rfl rfl rfl (List.mem_cons_self ..) rfl (fun ⟨_, _, h, _⟩ => by cases h) rfl rfl
      ⟨holderSlot, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩
      (holderUnique m) rfl rfl (fun _ _ _ h => by cases h) rfl rfl) (fun h => h)
  · exact liftFleetStep faulty (sendStep (bootPart m 19) rfl rfl rfl rfl holderKey 4 activeIssue holderTicket
      rfl rfl (Or.inl rfl) rfl rfl rfl ⟨rfl, rfl, rfl⟩ rfl rfl rfl rfl rfl rfl rfl) (fun h => h)
  · exact .ingress _ (.ready 4) rfl
  · exact liftAcceptReady faulty (acceptReadyStep (bootPart m 21) rfl holderKey 4 2 activeIssue rfl rfl
      ⟨rfl, rfl, rfl⟩ rfl (by decide) rfl rfl (Or.inl rfl) rfl rfl rfl rfl rfl rfl rfl rfl rfl)
  · omega

#print axioms twoAdmittedPath

end Engine.V7.Proofs.R12_20.Productive
