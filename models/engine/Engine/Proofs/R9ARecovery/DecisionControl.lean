import Engine.DeparturePrefix

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private def key : EscalationKey := ⟨0, 0⟩
private def request : V3.RequestKey := ⟨0, 0⟩
private def decision (report : Nat) : AuthoredDecision := ⟨0, 3, key, 0, request, ⟨report, 5⟩⟩
private abbrev act : Fleet.Action := .engine (.engine (.workDecided 4))
private abbrev commitDuty : DispatchDuty := .commit 0 request

private def authored (s : RuleRunner.State) (report : Nat) : RuleRunner.State :=
  let w := world s
  let f := fleet s
  let t := s.fleet.afterBase act { f with engine := { f.engine with world :=
    { w with agents := { w.agents with decisions := put w.agents.decisions 4 (some (decision report)) } } } }
  { s with fleet := t, native := s.native.captureFleet s.fleet (.base act) t }

private theorem authors (merge : OpaqueMerge.State) (report : Nat) :
    RuleRunner.Step Original (R9.dutyDepartureState merge 10) .agent (.fleet (.base act))
      (authored (R9.dutyDepartureState merge 10) report) := by
  let s := R9.dutyDepartureState merge 10
  let t := authored s report
  have auth : (world s).decisionMayCommit (decision report) _ := ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
  have core : Move (world s) .agent (.workDecided 4) (world t) :=
    .decideWork _ 4 _ _ (decision report) rfl rfl rfl auth rfl
  have fstep : Fleet.Step s.fleet.fleet .agent act t.fleet.fleet :=
    .engine _ _ _ _ (.engine _ _ _ _ core rfl) trivial trivial
  have guard : Original.permitsDrainFleet s (.base act) t.fleet := by
    change s.native.drain.permitsFleet s.fleet (.base act) t.fleet .original
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ stamp captured
      cases kind <;> try cases captured
      have fromDecision : (decide (4 = id ∧ (world s).agents.decisions id = none) &&
          ((world t).agents.decisions id).any (fun d => decide (d.key.issue = i))) = true := by
        change (if (decide (4 = id ∧ (world s).agents.decisions id = none) &&
          ((world t).agents.decisions id).any (fun d => decide (d.key.issue = i))) then _ else none) =
          some stamp at captured
        split at captured
        · assumption
        · cases captured
      have idEq : 4 = id := by
        by_cases same : 4 = id
        · exact same
        · simp [same] at fromDecision
      subst id
      have issueEq : i = 0 := by
        change decide (0 = i) = true at fromDecision
        exact (of_decide_eq_true fromDecision).symm
      subst i
      have exactStamp := Option.some.inj captured
      subst stamp
      exact ⟨rfl, rfl, _, rfl, ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩⟩
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible
  exact .fleet s (.native (.base _ _ _ _ fstep trivial trivial))
    (by intro _ impossible; cases impossible) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ guard

private theorem reachesDecision (merge : OpaqueMerge.State) (report : Nat) :
    RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0)
      (authored (R9.dutyDepartureState merge 10) report) := by
  have path (n : Nat) (bound : n ≤ 10) :
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (R9.dutyDepartureState merge n) := by
    induction n with
    | zero => exact .initial
    | succ n ih =>
      exact .next (ih (by omega)) (R9.dutyDeparturePrefixEdge merge n (by omega)).1
  exact .next (path 10 (by decide)) (authors merge report)

private theorem cannotEnqueue (merge : OpaqueMerge.State) :
    ¬ commitDuty.effect.ready (world (authored (R9.dutyDepartureState merge 10) 1)) := by
  rintro ⟨id, owed, row, d, updated, _, _, found, stored, _, _, authority, _, wrote⟩
  have sameId : id = 4 := by
    by_contra h
    change put (fun _ => none) 4 (some (decision 1)) id = some d at stored
    simp [put, h] at stored
  subst id
  have sameDecision : decision 1 = d := Option.some.inj stored
  subst d
  have sameRow := Option.some.inj found
  subst row
  cases wrote

private theorem canEnqueue (merge : OpaqueMerge.State) :
    commitDuty.effect.ready (world (authored (R9.dutyDepartureState merge 10) 0)) := by
  exact ⟨4, _, _, decision 0, _, rfl, rfl, rfl, rfl, rfl, rfl,
    ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩, rfl, rfl⟩

/-- Changing only the report in the authored payload disables submission without
blocking authorship. The issue stays in its original run and no request exists
for the normal refusal handler to answer. -/
theorem authoredDecisionCanBlockItsOwnSubmission (merge : OpaqueMerge.State) :
    ∃ before good bad : RuleRunner.State,
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) before ∧
      RuleRunner.Step Original before .agent (.fleet (.base (.engine (.engine (.workDecided 4))))) good ∧
      RuleRunner.Step Original before .agent (.fleet (.base (.engine (.engine (.workDecided 4))))) bad ∧
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) bad ∧
      (∃ owed, (world bad).dispatch.obligations 4 = some owed ∧ owed.key = ⟨0, 0⟩) ∧
      bad.fleet.current ⟨0, 0⟩ ∧ (world bad).dispatch.decided 4 = none ∧
      (∃ d, (world bad).agents.decisions 4 = some d ∧ d.request.report ≠ d.work.report) ∧
      (DispatchDuty.commit 0 ⟨0, 0⟩).effect.ready (world good) ∧
      ¬ (DispatchDuty.commit 0 ⟨0, 0⟩).effect.ready (world bad) ∧
      ∀ id, (fleet bad).workRequests id = none := by
  exact ⟨_, _, _, by
    have path (n : Nat) (bound : n ≤ 10) :
        RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (R9.dutyDepartureState merge n) := by
      induction n with
      | zero => exact .initial
      | succ n ih => exact .next (ih (by omega)) (R9.dutyDeparturePrefixEdge merge n (by omega)).1
    exact path 10 (by decide), authors merge 0, authors merge 1, reachesDecision merge 1,
    ⟨_, rfl, rfl⟩, ⟨_, rfl, rfl, Or.inl rfl⟩, rfl, ⟨decision 1, rfl, by decide⟩,
    canEnqueue merge, cannotEnqueue merge, fun _ => rfl⟩

#print axioms authoredDecisionCanBlockItsOwnSubmission

end Engine.V7.Contracts.Proofs.R9ARecovery
