import Engine.Proofs.R12b.WorkerLaunch
import Engine.Proofs.R12b.SettledCoverage

namespace Engine.V7.Proofs.R12b.WorkerTrace

open Engine.V6 Contracts TimedFleet FairContinuation

private def key : EscalationKey := ⟨0, 0⟩
private def working : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def parked := working.withStop key (.person 0)
private def request : TerminalRequest := .stop key (.person 0) 0 3
private def stopReceipt : StopReceipt := ⟨key, .person 0, 1⟩
private def grant : Admission.Reservation := ⟨3, key, ⟨1, 0⟩, .needsGrant⟩
private def submit : TimedFleet.Event := .base (.terminal (.submit 4))
private def answer : TimedFleet.Event := .base (.terminal (.answer 4))
private def release : TimedFleet.Event := .base (.admission (.release 3))

private def runningCut (faulty : Bool) := (workerPrefix faulty).state 10

private def capture (s : RuleRunner.State) (e : TimedFleet.Event) (f : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := f, native := s.native.captureFleet s.fleet e f }

private def submitted (faulty : Bool) :=
  let s := runningCut faulty
  capture s submit { s.fleet with fleet := { (fleet s) with
    finalRequests := put (fleet s).finalRequests 4 (some request) } }

private noncomputable def stoppedWorld (faulty : Bool) : World :=
  (world (submitted faulty)).stopFamily key working (.person 0)

private noncomputable def stopped (faulty : Bool) :=
  let s := submitted faulty
  capture s answer { s.fleet with fleet := { (fleet s) with
    finalReplies := put (fleet s).finalReplies 4 (some .committed)
    engine := { (fleet s).engine with world := stoppedWorld faulty } } }

private noncomputable def buffered (faulty : Bool) : RuleRunner.State :=
  let s := stopped faulty
  { s with native := s.native.ingest s.fleet.now (.stopFeed stopReceipt) }

private noncomputable def retired (faulty : Bool) : RuleRunner.State :=
  let s := buffered faulty
  { s with fleet := NativeTiming.applyStop s.fleet stopReceipt, native := { s.native with pendingInput := none } }

noncomputable def settled (faulty : Bool) : RuleRunner.State :=
  let s := retired faulty
  let w := { (world s) with daemon := { (world s).daemon with slots := [] } }
  capture s release { s.fleet with fleet := { (fleet s) with
    engine := { (fleet s).engine with world := w }, occupied := [] } }

private theorem lift (faulty : Bool) {s : RuleRunner.State} {p e f} (edge : TimedFleet.Step s.fleet p e f)
    (mode : s.modeIssue = none) (gap : s.gap = none)
    (limits : s.native.limits = some {}) (ordinary : (workerRules faulty).parent.keeps e)
    (permit : (workerRules faulty).permitsFleetEvent s e)
    (native : (workerRules faulty).permitsNativeFleet s e f)
    (drain : s.native.drain.permitsFleet s.fleet e f .original) :
    RuleRunner.Step (workerRules faulty) s p (.fleet e) (capture s e f) := by
  have captureDrain : (workerRules faulty).permitsDrainFleet s e f := by
    simp only [RuleRunner.Rules.permitsDrainFleet, limits]
    cases faulty <;> exact drain
  exact .fleet _ (.native edge) (by intro _ attached; rw [mode] at attached; cases attached) gap permit ordinary native captureDrain

private theorem submitStop (faulty : Bool) :
    RuleRunner.Step (workerRules faulty) (runningCut faulty) .agent (.fleet submit) (submitted faulty) := by
  let s := runningCut faulty
  let f := (submitted faulty).fleet
  have allowed : request.submittable (world s) := by
    cases faulty <;> exact ⟨working, rfl, rfl, rfl, rfl, (by intro _ h; cases h)⟩
  have unused : (fleet s).finalRequests 4 = none := by cases faulty <;> rfl
  have actual : TimedFleet.Step s.fleet .agent submit f :=
    .base s.fleet .agent (.terminal (.submit 4)) _
      (.terminal s.fleet.fleet .agent (.submit 4) _ (.submit s.fleet.fleet.terminal 4 request unused allowed) trivial)
      trivial trivial
  have typed : s.native.drain.permitsFleet s.fleet submit f .original := by
    refine ⟨fun i row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect captured
      cases kind <;> try cases captured
      change (if decide (4 = id ∧ (fleet s).finalRequests id = none) &&
        (f.fleet.finalRequests id).any (fun req => decide (req.key.issue = i)) then _ else none) = some effect at captured
      by_cases atId : id = 4
      · subst id
        by_cases atIssue : i = 0
        · subst i
          cases faulty <;>
            have exactEffect : (⟨4, .terminalRequest, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj captured
          all_goals subst effect
          all_goals exact ⟨rfl, rfl, working, rfl, (by intro h; cases h), rfl, rfl, rfl, rfl⟩
        · have written : f.fleet.finalRequests 4 = some request := rfl
          rw [unused, written] at captured
          simp [request, key, Ne.symm atIssue] at captured
      · simp [Ne.symm atId] at captured
    · rintro i ⟨kind, id⟩ written; cases kind <;> cases written
  cases faulty <;> exact lift _ actual rfl rfl rfl (Or.inl rfl) trivial ⟨trivial, trivial⟩ typed

private theorem stoppedModes (faulty : Bool) (i : IssueId) (x : Issue)
    (found : (world (submitted faulty)).dispatch.issues i = some x) :
    ∃ y, (stoppedWorld faulty).dispatch.issues i = some y ∧ y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless := by
  cases faulty
  all_goals
    by_cases root : i = 0
    · subst i
      have exactRow : some working = some x := found
      have same := Option.some.inj exactRow
      subst x
      exact ⟨parked, rfl, rfl, rfl⟩
    · change put (put (fun _ : IssueId => none) 0 (some _)) 0 (some working) i = some x at found
      simp [put, root] at found

private theorem answerStop (faulty : Bool) :
    RuleRunner.Step (workerRules faulty) (submitted faulty) .dispatch (.fleet answer) (stopped faulty) := by
  let s := submitted faulty
  let f := (stopped faulty).fleet
  have accepted : TerminalCommit request (world s) (stoppedWorld faulty) := by
    cases faulty <;> exact .stop _ key (.person 0) 0 3 working rfl rfl (Or.inl rfl) rfl rfl
      (by intro a impossible; cases impossible)
  have pending : (fleet s).finalRequests 4 = some request := by cases faulty <;> rfl
  have fresh : (fleet s).finalReplies 4 = none := by cases faulty <;> rfl
  have actual : TimedFleet.Step s.fleet .dispatch answer f :=
    .base s.fleet .dispatch (.terminal (.answer 4)) _
      (.terminal s.fleet.fleet .dispatch (.answer 4) _ (.accept s.fleet.fleet.terminal 4 request _ pending fresh accepted) trivial)
      trivial trivial
  have typed : s.native.drain.permitsFleet s.fleet answer f .original := by
    refine ⟨stoppedModes faulty, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect captured; cases kind <;> cases captured
    · rintro i ⟨kind, id⟩ recorded
      cases kind <;> try cases recorded
      by_cases atId : id = 4
      · subst id
        have same : i = 0 := by
          change decide (0 = i) = true at recorded
          simpa [eq_comm] using recorded
        subst i
        refine ⟨?_, ?_⟩
        · intro effect found
          cases faulty <;>
            have exactEffect : (⟨4, .terminalRequest, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj found
          all_goals subst effect
          all_goals exact ⟨working, rfl, Or.inl ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩, rfl, rfl, trivial⟩
        · intro _; cases faulty <;> rfl
      · simp [NativeDrain.captureCommit, answer, Ne.symm atId] at recorded
  cases faulty <;> exact lift _ actual rfl rfl rfl (Or.inl rfl) trivial ⟨trivial, trivial⟩ typed

private theorem takeStop (faulty : Bool) :
    RuleRunner.Step (workerRules faulty) (stopped faulty) .daemon (.ingress (.stopFeed stopReceipt)) (buffered faulty) := by
  cases faulty <;> exact .ingress _ _ rfl

private theorem applyStop (faulty : Bool) :
    RuleRunner.Step (workerRules faulty) (buffered faulty) .daemon (.applyStop stopReceipt) (retired faulty) := by
  cases faulty <;> exact .applyStop _ _ rfl

private theorem releaseSlot (faulty : Bool) :
    RuleRunner.Step (workerRules faulty) (retired faulty) .daemon (.fleet release) (settled faulty) := by
  let s := retired faulty
  let f := (settled faulty).fleet
  have held : grant ∈ (fleet s).occupied := by cases faulty <;> exact List.mem_cons_self ..
  have stale : (world s).dispatch.issues 0 = some parked := by cases faulty <;> rfl
  have obsolete : parked.key 0 ≠ grant.key := by decide
  have actual : TimedFleet.Step s.fleet .daemon release f := by
    cases faulty <;> exact .base _ _ _ _ (.admission _ _ _ _ (.release _ grant held (Or.inr ⟨parked, stale, Or.inl obsolete⟩))
      trivial trivial) trivial trivial
  have typed : s.native.drain.permitsFleet s.fleet release f .original := by
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ captured; cases kind <;> cases captured
    · rintro _ ⟨kind, _⟩ captured; cases kind <;> cases captured
  cases faulty <;> exact lift _ actual rfl rfl rfl (Or.inl rfl) trivial ⟨trivial, trivial⟩ typed

/-- The same person-authorized stop finishes both attempts and returns the
single slot. Neither arm erases the durable grant or stop reply. -/
theorem workerShutdown (faulty : Bool) :
    RuleRunner.Path (workerRules faulty) (runningCut faulty) (settled faulty) ∧
      (fleet (settled faulty)).occupied = [] ∧
      (fleet (settled faulty)).grants 3 = some grant ∧
      (fleet (settled faulty)).grantReplies 3 = some (.committed ⟨0, 2⟩) ∧
      (fleet (settled faulty)).finalRequests 4 = some request ∧
      (fleet (settled faulty)).finalReplies 4 = some .committed := by
  refine ⟨.next (.next (.next (.next (.next .initial (submitStop faulty)) (answerStop faulty)) (takeStop faulty))
    (applyStop faulty)) (releaseSlot faulty), ?_, ?_, ?_, ?_, ?_⟩
  all_goals cases faulty <;> rfl

#print axioms workerShutdown

end Engine.V7.Proofs.R12b.WorkerTrace
