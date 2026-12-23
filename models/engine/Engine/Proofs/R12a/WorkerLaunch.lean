import Engine.Proofs.R12a.GrantTape

namespace Engine.V7.Contracts.Proofs.R12a

open Engine.V6 TimedFleet

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def request : V3.RequestKey := ⟨0, 0⟩
private def work : V3.WorkRequest := ⟨0, 4⟩
private def authored : AuthoredDecision := ⟨0, 3, key, 0, request, work⟩
private def choiceOwed : OwedRecord := ⟨key, 0, 1⟩
private def commitDuty : DispatchDuty := .commit 0 request

private def choiceOpened (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := architectRunning merge
  { s with fleet := NativeChoice.openOwed s.fleet key 4 0 1
           native := { s.native with choice := s.native.choice.openChoice key 4 } }

private def choiceTaken (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := choiceOpened merge
  let read := { s.native.duties with reads := put s.native.duties.reads (.work 4, 3) (some key) }
  { s with native := s.native.captureDutyInput read s.native.finalization (.work 4) 3 s.fleet.now }

private def capture (s : RuleRunner.State) (act : Fleet.Action) (f : Fleet.State) : RuleRunner.State :=
  let t := s.fleet.afterBase act f
  { s with fleet := t, native := s.native.captureFleet s.fleet (.base act) t }

private def workAuthored (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := choiceTaken merge
  let f := fleet s
  let w := world s
  capture s (.engine (.engine (.workDecided 4))) { f with engine := { f.engine with world :=
    { w with agents := { w.agents with decisions := put w.agents.decisions 4 (some authored) } } } }

private def sent (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := workAuthored merge
  let f := fleet s
  capture s (.work (.enqueue 6 commitDuty)) (f.applyWork
    { f.work with requests := put f.work.requests 6 (some commitDuty) })

private def processed (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := sent merge
  let f := fleet s
  let w := world s
  let updated : V3.WorkRecord := put (w.dispatch.work 0) request (some work)
  let next := { w with dispatch := { w.dispatch with
    work := fun i => if i = 0 then updated else w.dispatch.work i
    decided := put w.dispatch.decided 4 (some work) } }
  capture s (.work (.answer 6)) (f.applyWork
    { f.work with engine := { f.engine with world := next }, replies := put f.work.replies 6 (some .committed) })

private theorem readyAtConnected (merge : OpaqueMerge.State) :
    NativeChoice.ready (architectRunning merge).fleet key := by
  refine ⟨⟨⟨row, rfl, rfl, Or.inl rfl⟩, ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩,
    ?_, ?_, ?_⟩, ⟨3, (architectReadyFromSent merge).2.2⟩⟩
  · intro _ _ absent
    cases absent
  · intro _ _ absent
    cases absent
  · intro duty h
    cases duty with
    | work id => obtain ⟨owed, absent, _, _⟩ := h; cases absent
    | refusal id => obtain ⟨owed, absent, _, _⟩ := h; cases absent
    | parent id => obtain ⟨_, _, ⟨owed, absent⟩, _, _⟩ := h; cases absent

private theorem firstChoiceAndIntake (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (architectRunning merge) .dispatch (.openChoice key 4) (choiceOpened merge) ∧
    RuleRunner.Step Original (choiceOpened merge) .daemon (.dutyInput (.work 4) 3) (choiceTaken merge) := by
  let s := architectRunning merge
  let q := choiceOpened merge
  let t := choiceTaken merge
  have ready := readyAtConnected merge
  have candidate : s.native.choice.candidate key 0 := by
    refine Or.inr ⟨ready, ?_, ?_, rfl⟩
    · intro old
      obtain ⟨_, id, auth, _⟩ := old
      cases auth
    · intro first pending
      repeat' first
      | exact pending
      | rcases pending with ⟨pending, _⟩ | ⟨⟨_, id, absent, _⟩, _, _, _⟩ <;> try cases absent
  have delivered : NativeDuties.Step q.native.duties q.fleet q.native.finalization .daemon
      (.delivery (.work 4) 3) t.native.duties t.fleet t.native.finalization :=
    .delivery _ _ _ _ _ key ⟨choiceOwed, rfl, rfl, rfl⟩ ⟨row, rfl, rfl, Or.inl rfl⟩
      (architectReadyFromSent merge).2.2 ⟨rfl, trivial⟩
  have reader : q.nativeDutyReader key (.work 4) 3 :=
    Or.inl ⟨⟨row, rfl, rfl, rfl, rfl, rfl⟩, Or.inl rfl⟩
  exact ⟨.openChoice _ key 4 0 {} rfl candidate ready.1 ⟨rfl, rfl⟩ rfl,
    .dutyInput _ (.deliver delivered) (by intro _ h; cases h) (q.intakeOfReader _ _ _ reader)⟩

private theorem workDecision (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (choiceTaken merge) .agent
      (.fleet (.base (.engine (.engine (.workDecided 4))))) (workAuthored merge) := by
  let s := choiceTaken merge
  let t := workAuthored merge
  let act : Fleet.Action := .engine (.engine (.workDecided 4))
  have auth : (world s).decisionMayCommit authored row :=
    ⟨rfl, rfl, rfl, rfl, (architectReadyFromSent merge).2.2⟩
  have core : Move (world s) .agent (.workDecided 4) (world t) :=
    .decideWork _ 4 choiceOwed row authored rfl rfl rfl auth rfl
  have fstep : Fleet.Step s.fleet.fleet .agent act t.fleet.fleet :=
    .engine _ _ _ _ (.engine _ _ _ _ core rfl) trivial trivial
  have guard : Original.permitsDrainFleet s (.base act) t.fleet := by
    change s.native.drain.permitsFleet s.fleet (.base act) t.fleet .original
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ stamp captured
      cases kind <;> try cases captured
      have authoredHere : (decide (4 = id ∧ (world s).agents.decisions id = none) &&
          ((world t).agents.decisions id).any (fun d => decide (d.key.issue = i))) = true := by
        change (if (decide (4 = id ∧ (world s).agents.decisions id = none) &&
          ((world t).agents.decisions id).any (fun d => decide (d.key.issue = i))) then _ else none) =
          some stamp at captured
        split at captured
        · assumption
        · cases captured
      have numbered : 4 = id := by
        by_cases same : 4 = id
        · exact same
        · simp [same] at authoredHere
      subst id
      have here : i = 0 := by
        change decide (0 = i) = true at authoredHere
        exact (of_decide_eq_true authoredHere).symm
      subst i
      have exactStamp := Option.some.inj captured
      subst stamp
      exact ⟨rfl, rfl, row, rfl, ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩⟩
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible
  exact .fleet s (.native (.base _ _ _ _ fstep trivial trivial))
    (by intro _ impossible; cases impossible) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ guard

private theorem exactRequest (merge : OpaqueMerge.State) : commitDuty.effect.ready (world (workAuthored merge)) := by
  exact ⟨4, choiceOwed, row, authored, put (fun _ => none) request (some work),
    rfl, rfl, rfl, rfl, rfl, rfl, ⟨rfl, rfl, rfl, rfl, (architectReadyFromSent merge).2.2⟩, rfl, rfl⟩

private theorem queueWork (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (workAuthored merge) .daemon (.fleet (.base (.work (.enqueue 6 commitDuty)))) (sent merge) := by
  let s := workAuthored merge
  let t := sent merge
  let act : Fleet.Action := .work (.enqueue 6 commitDuty)
  have fstep : Fleet.Step s.fleet.fleet .daemon act t.fleet.fleet :=
    .work _ _ _ _ (.enqueue _ 6 commitDuty (exactRequest merge) rfl) trivial
  have permit : Original.permitsDrainFleet s (.base act) t.fleet := by
    change s.native.drain.permitsFleet s.fleet (.base act) t.fleet .original
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible
  exact .fleet s (.native (.base _ _ _ _ fstep trivial trivial))
    (by intro _ impossible; cases impossible) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ permit

theorem configuredFirstWorkRequest (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (architectRunning merge) .dispatch (.openChoice key 4) (choiceOpened merge) ∧
    RuleRunner.Step Original (choiceOpened merge) .daemon (.dutyInput (.work 4) 3) (choiceTaken merge) ∧
    RuleRunner.Step Original (choiceTaken merge) .agent
      (.fleet (.base (.engine (.engine (.workDecided 4))))) (workAuthored merge) ∧
    RuleRunner.Step Original (workAuthored merge) .daemon (.fleet (.base (.work (.enqueue 6 commitDuty)))) (sent merge) ∧
    commitDuty.effect.ready (world (sent merge)) :=
  ⟨(firstChoiceAndIntake merge).1, (firstChoiceAndIntake merge).2, workDecision merge, queueWork merge, exactRequest merge⟩

#print axioms configuredFirstWorkRequest

theorem configuredFirstWorkCommit (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (sent merge) .dispatch (.fleet (.base (.work (.answer 6)))) (processed merge) ∧
    (world (processed merge)).dispatch.work 0 request = some work := by
  let s := sent merge
  let t := processed merge
  let act : Fleet.Action := .work (.answer 6)
  let updated : V3.WorkRecord := put ((world s).dispatch.work 0) request (some work)
  have core : Move (world s) .dispatch (.workCommitted 0 request) (world t) :=
    .commitWork _ 4 authored choiceOwed row updated rfl rfl rfl rfl
      ⟨rfl, rfl, rfl, rfl, (architectReadyFromSent merge).2.2⟩ rfl rfl
  have fstep : Fleet.Step s.fleet.fleet .dispatch act t.fleet.fleet :=
    .work _ _ _ _ (.execute _ 6 commitDuty _ rfl rfl core) trivial
  have permit : Original.permitsDrainFleet s (.base act) t.fleet := by
    change s.native.drain.permitsFleet s.fleet (.base act) t.fleet .original
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro i ⟨kind, id⟩ taken
      cases kind <;> try cases taken
      by_cases numbered : id = 4
      · subst id
        have here : i = 0 := by
          change decide (0 = i ∧ 0 = i ∧ request = request ∧
            (world s).dispatch.decided 4 = none ∧ (world t).dispatch.decided 4 = some work) = true at taken
          exact (of_decide_eq_true taken).1.symm
        subst i
        refine ⟨?_, fun _ => rfl⟩
        intro stamp openRow
        have identified := Option.some.inj openRow
        subst stamp
        exact ⟨row, rfl, Or.inl ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩,
          rfl, rfl, trivial⟩
      · have absent : (world s).agents.decisions id = none := by
          change put (fun _ => none) 4 (some authored) id = none
          simp [put, numbered]
        have requestAt : s.fleet.fleet.workRequests 6 = some commitDuty := rfl
        simp [NativeDrain.captureCommit, NativeDrain.world, act, absent, requestAt, commitDuty] at taken
  exact ⟨.fleet s (.native (.base _ _ _ _ fstep trivial trivial))
    (by intro _ impossible; cases impossible) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ permit,
    rfl⟩

#print axioms configuredFirstWorkCommit

#print axioms firstChoiceAndIntake

def workerTapeState (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  if n ≤ 8 then architectTapeState merge n else
    match n with
    | 9 => choiceOpened merge
    | 10 => choiceTaken merge
    | 11 => workAuthored merge
    | 12 => sent merge
    | _ => processed merge

def workerTapeEvent (n : Nat) : RuleRunner.Event :=
  if n < 8 then architectTapeEvent n else
    match n with
    | 8 => .openChoice key 4
    | 9 => .dutyInput (.work 4) 3
    | 10 => .fleet (.base (.engine (.engine (.workDecided 4))))
    | 11 => .fleet (.base (.work (.enqueue 6 commitDuty)))
    | _ => .fleet (.base (.work (.answer 6)))

def workerTapeOwner (n : Nat) : Part :=
  if n < 8 then architectTapeOwner n else
    match n with
    | 9 | 11 => .daemon
    | 10 => .agent
    | _ => .dispatch

/-- The authorization receipt follows the architect's own decision and the
Dispatch handler for the matching work request. No worker start is seeded. -/
theorem workerTapeStep (merge : OpaqueMerge.State) (n : Nat) (before : n < 13) :
    ComposedStep Original (workerTapeState merge n) {} (workerTapeOwner n) (workerTapeEvent n)
      none (workerTapeState merge (n + 1)) {} := by
  by_cases launch : n < 8
  · have previous : n ≤ 8 := by omega
    have after : n + 1 ≤ 8 := by omega
    have original : LaunchProfile.original.rules = Original := rfl
    simpa only [workerTapeState, workerTapeOwner, workerTapeEvent, previous, after, launch, ite_true, original] using
      architectTapeStep merge .original n launch
  · have chosen : n = 8 ∨ n = 9 ∨ n = 10 ∨ n = 11 ∨ n = 12 := by omega
    rcases chosen with same | same | same | same | same <;> subst n
    · exact ⟨(configuredFirstWorkRequest merge).1, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨(configuredFirstWorkRequest merge).2.1, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨(configuredFirstWorkRequest merge).2.2.1, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨(configuredFirstWorkRequest merge).2.2.2.1, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨(configuredFirstWorkCommit merge).1, rfl, Or.inr (Or.inl trivial)⟩

theorem configuredWorkerAuthorization (merge : OpaqueMerge.State) :
    (world (workerTapeState merge 13)).dispatch.work 0 ⟨0, 0⟩ = some ⟨0, 4⟩ ∧
      ((workerTapeState merge 13).native.drain.rows 0).receipts (.workDecision, 4) = some 0 ∧
      (world (workerTapeState merge 13)).daemon.attempts 4 = none := ⟨rfl, rfl, rfl⟩

theorem workerTapeNativeAuthorization (merge : OpaqueMerge.State) :
    RuleRunner.currentWorkerAuthorization (workerTapeState merge 13).native.drain
      (workerTapeState merge 13).fleet ⟨0, 0⟩ 4 :=
  ⟨request, work, rfl, rfl, rfl, row, 4, authored, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

#print axioms workerTapeStep
#print axioms configuredWorkerAuthorization
#print axioms workerTapeNativeAuthorization

end Engine.V7.Contracts.Proofs.R12a
