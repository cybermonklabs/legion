import Engine.Proofs.R12a.GrantTape
import Engine.Proofs.R12a.CounterexampleEffects
import Engine.Proofs.R9.R9C
import Engine.Proofs.FairContinuation.All

namespace Engine.V7.Contracts.Proofs.R12a

open Engine.V6 TimedFleet

private def root : EscalationKey := ⟨0, 0⟩
private def delivery : NativeFinalization.DeliveryKey := ⟨0, 7, 2⟩
private def rootRow : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def subject : CheckSubject := ⟨13, 2⟩
private def results : Table CheckSubject CheckState := put (fun _ => none) subject (some .holds)
private def checkedRow : Issue := { rootRow with closeBasis := { rootRow.closeBasis with results } }
private def verification : ApprovedVerification := ⟨2, [subject], .noRepository subject⟩
private def basis : CloseBasis := { issueRevision := 2, results, verification := some verification }
private def verifiedRow : Issue := { rootRow with closeBasis := basis }
private def request : TerminalRequest := .close root 0 0 3

private def authored := ({} : NativeFinalization.State).addImplementer delivery 3 4
private def candidate := { authored with candidates := put authored.candidates delivery (some 13) }
private def passed := candidate.setPass delivery 3 5 (some ())
private def approved := { passed with approvals := put passed.approvals delivery (some 13) }

private def tape (merge : OpaqueMerge.State) (train : NativeFinalization.State) : RuleRunner.State :=
  let start := architectRunning merge
  { start with native := { start.native with finalization := train } }
private def checked (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := tape merge passed
  { s with fleet := NativeFinalization.approveFleet s.fleet delivery rootRow 13
           native := { s.native with finalization := approved } }
private def capture (s : RuleRunner.State) (e : Fleet.Action) (f : Fleet.State) : RuleRunner.State :=
  let next := s.fleet.afterBase e f
  { s with fleet := next, native := s.native.captureFleet s.fleet (.base e) next }
private def basisRecorded (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := checked merge
  let w := world s
  capture s (.engine (.engine (.basisRecorded 0))) { fleet s with engine := { (fleet s).engine with
    world := { w with dispatch := { w.dispatch with issues := put w.dispatch.issues 0 (some verifiedRow) } } } }

def readyCloseRequested (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := basisRecorded merge
  capture s (.terminal (.submit 2)) ((fleet s).applyTerminal
    { (fleet s).terminal with outbox := put (fleet s).finalRequests 2 (some request) })

private def closeWorld (w : World) : World :=
  { w with dispatch := { w.dispatch with issues := put w.dispatch.issues 0 (some { verifiedRow with
    row := verifiedRow.row.edit .done true, closed := some root }) } }

private def answered (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  let s := readyCloseRequested merge
  let f := fleet s
  capture s (.terminal (.answer 2)) (if bad then
    { f with finalReplies := put f.finalReplies 2 (some .refused), refusalActs := put f.refusalActs 2 (some 0) }
    else f.applyTerminal { f.terminal with
      engine := { f.engine with world := closeWorld (world s) }
      replies := put f.finalReplies 2 (some .committed) })

private theorem modesAfterRootWrite (s : RuleRunner.State) (row : Issue)
    (original : (world s).dispatch.issues 0 = some row)
    (updated : Issue) (mode : updated.modeEpoch = row.modeEpoch) (path : updated.stepless = row.stepless) :
    ∀ i x, (world s).dispatch.issues i = some x →
      ∃ y, put (world s).dispatch.issues 0 (some updated) i = some y ∧
        y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless := by
  intro i x found
  by_cases same : i = 0
  · subst i
    have sameRow := Option.some.inj (found.symm.trans original)
    subst x
    exact ⟨updated, by simp [put], mode, path⟩
  · exact ⟨x, by simpa [put, same] using found, rfl, rfl⟩

private theorem rootAuthored : authored.isImplementer delivery 3 4 := by
  change 4 ∈ [4]
  exact List.mem_cons_self ..

private theorem independent : passed.independentEvidence delivery := by
  refine ⟨⟨3, 4, rootAuthored⟩, ?_⟩
  intro task required
  have only : task = 3 := by
    by_cases same : task = 3
    · exact same
    · obtain ⟨who, implemented⟩ := required
      simp [NativeFinalization.State.isImplementer, passed, NativeFinalization.State.setPass, candidate,
        authored, NativeFinalization.State.addImplementer, put, NativeFinalization.TaskKey.mk.injEq, same] at implemented
  subst task
  refine ⟨5, rfl, ?_⟩
  change 5 ∉ [4]
  simp

private def rules (bad : Bool) : Rules := (if bad then LaunchProfile.forcedClose else LaunchProfile.original).rules

private theorem checkedPrefix (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (rules bad) (architectRunning merge) .dispatch (.trainInput (.implementation delivery 3 4)) (tape merge authored) ∧
    RuleRunner.Step (rules bad) (tape merge authored) .dispatch (.trainInput (.candidate delivery 13)) (tape merge candidate) ∧
    RuleRunner.Step (rules bad) (tape merge candidate) .dispatch (.trainInput (.pass delivery 3 5)) (tape merge passed) ∧
    RuleRunner.Step (rules bad) (tape merge passed) .dispatch (.finalization (.approve delivery 13)) (checked merge) ∧
    RuleRunner.Step (rules bad) (checked merge) .dispatch (.fleet (.base (.engine (.engine (.basisRecorded 0)))))
      (basisRecorded merge) := by
  let before := architectRunning merge
  let yes := checked merge
  let verified := basisRecorded merge
  let label : TimedFleet.Event := .base (.engine (.engine (.basisRecorded 0)))
  have modes : ∀ i x, (NativeDrain.world yes.fleet).dispatch.issues i = some x →
      ∃ y, (NativeDrain.world verified.fleet).dispatch.issues i = some y ∧ y.modeEpoch = x.modeEpoch ∧
        y.stepless = x.stepless := modesAfterRootWrite yes checkedRow rfl verifiedRow rfl rfl
  have drain : (rules bad).permitsDrainFleet yes label verified.fleet := by
    change yes.native.drain.permitsFleet yes.fleet label verified.fleet (rules bad).mode
    refine ⟨modes, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible
  have authority : (rules bad).permitsNativeFleet yes label verified.fleet := by
    refine ⟨trivial, ?_⟩
    intro x y found next
    have old := Option.some.inj found
    have wrote := Option.some.inj next
    subst x; subst y
    exact ⟨rfl, rfl⟩
  have evidence : yes = checked merge := rfl
  refine ⟨?_, ?_, ?_, ?_, ?_⟩
  · exact .trainInput before (.accept (e := .implementation delivery 3 4) trivial
      (.implementation _ _ delivery 3 4 rfl (by intro impossible; cases impossible)))
      (by intro _ missing; cases missing)
  · exact .trainInput (tape merge authored) (.accept (e := .candidate delivery 13) trivial
      (.candidate authored _ delivery 13 rfl)) (by intro _ missing; cases missing)
  · exact .trainInput (tape merge candidate) (.accept (e := .pass delivery 3 5) trivial
      (.pass candidate _ delivery 3 5 ⟨4, rootAuthored⟩ (by intro missing; cases missing)))
      (by intro _ missing; cases missing)
  · have permission : passed.approvalEvidence delivery (decide ((rules bad).fleet = .acceptsSelfPass)) := by
      cases bad <;> exact (NativeFinalization.State.originalApprovalEvidence _ _).mpr independent
    exact .finalization (tape merge passed) (event := .approve delivery 13) trivial
      (.approve passed before.fleet delivery 13 rootRow rfl rfl rfl rfl
        (by intro impossible; cases impossible) permission) (by intro _ missing; cases missing)
  · exact .fleet yes (.native (.base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.recordBasis _ 0 checkedRow basis rfl rfl) rfl) trivial trivial) trivial trivial))
      (by intro _ missing; cases missing) rfl trivial (Or.inl (by cases bad <;> rfl)) authority drain

private theorem basisHolds : basis.holds 2 := by
  refine ⟨rfl, verification, rfl, ?_, rfl, rfl, rfl⟩
  intro check agreed
  have same := List.mem_singleton.mp agreed
  subst check
  rfl

private theorem isReady (merge : OpaqueMerge.State) : request.ready (world (readyCloseRequested merge)) :=
  ⟨verifiedRow, rfl, rfl, Or.inl rfl, rfl, basisHolds, rfl, rfl, ⟨rfl, rfl⟩⟩

private theorem submitReady (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (rules bad) (basisRecorded merge) .agent (.fleet (.base (.terminal (.submit 2)))) (readyCloseRequested merge) := by
  let s := basisRecorded merge
  let t := readyCloseRequested merge
  have authorized : request.submittable (world s) := (TerminalRequest.readySubmittable (isReady merge))
  have move : Fleet.Step s.fleet.fleet .agent (.terminal (.submit 2)) t.fleet.fleet :=
    .terminal _ _ _ _ (.submit _ 2 request rfl authorized) trivial
  have drain : (rules bad).permitsDrainFleet s (.base (.terminal (.submit 2))) t.fleet := by
    change s.native.drain.permitsFleet s.fleet (.base (.terminal (.submit 2))) t.fleet (rules bad).mode
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect queued
      cases kind <;> try cases queued
      have authors : (decide (2 = id ∧ s.fleet.fleet.finalRequests id = none) &&
          (t.fleet.fleet.finalRequests id).any (fun req => decide (req.key.issue = i))) = true := by
        change (if (decide (2 = id ∧ s.fleet.fleet.finalRequests id = none) &&
          (t.fleet.fleet.finalRequests id).any (fun req => decide (req.key.issue = i))) then _ else none) =
          some effect at queued
        split at queued
        · assumption
        · cases queued
      have numbered : 2 = id := by
        by_cases same : 2 = id
        · exact same
        · simp [same] at authors
      subst id
      have atIssue : i = 0 := by
        change decide (0 = i) = true at authors
        exact (of_decide_eq_true authors).symm
      subst i
      have selected := Option.some.inj queued
      subst effect
      exact ⟨rfl, rfl, verifiedRow, rfl, ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩⟩
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible
  exact .fleet s (.native (.base _ _ _ _ move trivial trivial)) (by intro _ missing; cases missing)
    rfl trivial (Or.inl (by cases bad <;> rfl)) ⟨trivial, trivial⟩ drain

private theorem answerReady (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (rules bad) (readyCloseRequested merge) .dispatch
      (.fleet (.base (.terminal (.answer 2)))) (answered merge bad) := by
  let s := readyCloseRequested merge
  let t := answered merge bad
  have commit : TerminalCommit request (world s) (closeWorld (world s)) :=
    .close _ root 0 0 3 verifiedRow rfl rfl (Or.inl rfl) rfl basisHolds rfl rfl ⟨rfl, rfl⟩
  have effect : Audit.MoveWith (rules bad).fleet s.fleet .dispatch (.base (.terminal (.answer 2))) t.fleet := by
    cases bad
    · have terminal := TerminalStep.accept (fleet s).terminal 2 request (closeWorld (world s)) rfl rfl commit
      exact .native (.base _ _ _ _ (.terminal (fleet s) _ _ _ terminal trivial) trivial trivial)
    · exact .refusesReadyClose _ 2 request rfl rfl rfl (isReady merge)
  have drain : (rules bad).permitsDrainFleet s (.base (.terminal (.answer 2))) t.fleet := by
    cases bad
    · change s.native.drain.permitsFleet s.fleet (.base (.terminal (.answer 2))) t.fleet .original
      refine ⟨modesAfterRootWrite s verifiedRow rfl _ rfl rfl, ?_, ?_⟩
      · rintro _ ⟨kind, _⟩ _ impossible
        cases kind <;> cases impossible
      · rintro i ⟨kind, id⟩ taken
        cases kind <;> try cases taken
        have numbered : id = 2 := by
          by_cases different : id = 2
          · exact different
          · simp [NativeDrain.captureCommit, Ne.symm different] at taken
        subst id
        have atIssue : i = 0 := by
          change decide (0 = i) = true at taken
          exact (of_decide_eq_true taken).symm
        subst i
        refine ⟨?_, fun _ => rfl⟩
        intro stamp queued
        have exactStamp := Option.some.inj queued
        subst stamp
        exact ⟨verifiedRow, rfl, Or.inl ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩,
          rfl, rfl, trivial⟩
    · change s.native.drain.permitsFleet s.fleet (.base (.terminal (.answer 2))) t.fleet .original
      refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
      · rintro _ ⟨kind, _⟩ _ impossible
        cases kind <;> cases impossible
      · rintro i ⟨kind, id⟩ taken
        cases kind <;> try cases taken
        by_cases different : id = 2
        · subst id
          cases taken
        · simp [NativeDrain.captureCommit, Ne.symm different] at taken
  exact .fleet s effect (by intro _ missing; cases missing) rfl trivial (Or.inl (by cases bad <;> rfl))
    ⟨trivial, trivial⟩ drain

/-- Exact earlier steps author a fresh check, approve it with an independent
standing pass, and submit the identical authorized close in both profiles. -/
theorem configuredReadyCloseFork (merge : OpaqueMerge.State) :
    request.ready (world (readyCloseRequested merge)) ∧
    (fleet (readyCloseRequested merge)).finalRequests 2 = some request ∧
    (fleet (readyCloseRequested merge)).finalReplies 2 = none ∧
    RuleRunner.Step Original (readyCloseRequested merge) .dispatch (.fleet (.base (.terminal (.answer 2))))
      (answered merge false) ∧
    TerminalEffect request (world (answered merge false)) ∧
    RuleRunner.Step { fleet := .refusesReadyClose } (readyCloseRequested merge) .dispatch
      (.fleet (.base (.terminal (.answer 2)))) (answered merge true) ∧
    (fleet (answered merge true)).finalReplies 2 = some .refused := by
  refine ⟨isReady merge, rfl, rfl, answerReady merge false, ?_, answerReady merge true, rfl⟩
  exact ⟨{ verifiedRow with row := verifiedRow.row.edit .done true, closed := some root }, rfl, rfl, rfl⟩

def closeTapeState (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) : RuleRunner.State :=
  if n ≤ 8 then architectTapeState merge n else
    match n with
    | 9 => tape merge authored
    | 10 => tape merge candidate
    | 11 => tape merge passed
    | 12 => checked merge
    | 13 => basisRecorded merge
    | 14 => readyCloseRequested merge
    | _ => answered merge bad

def closeTapeEvent (n : Nat) : RuleRunner.Event :=
  if n < 8 then architectTapeEvent n else
    match n with
    | 8 => .trainInput (.implementation delivery 3 4)
    | 9 => .trainInput (.candidate delivery 13)
    | 10 => .trainInput (.pass delivery 3 5)
    | 11 => .finalization (.approve delivery 13)
    | 12 => .fleet (.base (.engine (.engine (.basisRecorded 0))))
    | 13 => .fleet (.base (.terminal (.submit 2)))
    | _ => .fleet (.base (.terminal (.answer 2)))

def closeTapeOwner (n : Nat) : Part :=
  if n < 8 then architectTapeOwner n else if n = 13 then .agent else .dispatch

def closeTapeInput : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility RuleRunner.grantLaunchVerdict)
  | 6 => some (.ready 3)
  | 8 => some (.implementation 0 7 2 3 4)
  | 9 => some (.trainCandidate 0 7 2 13)
  | 10 => some (.pass 0 7 2 3 5)
  | 12 => some (.dispatch (.base (.engine (.engine (.basisRecorded 0)))))
  | 13 => some (.agent (.base (.terminal (.submit 2))))
  | _ => none

theorem closeTapeStep (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (within : n < 15) :
    ComposedStep (rules bad) (closeTapeState merge bad n) {} (closeTapeOwner n) (closeTapeEvent n)
      none (closeTapeState merge bad (n + 1)) {} := by
  by_cases launch : n < 8
  · have start : n ≤ 8 := by omega
    have finish : n + 1 ≤ 8 := by omega
    simpa only [closeTapeState, closeTapeOwner, closeTapeEvent, start, finish, launch, ite_true, rules] using
      architectTapeStep merge (if bad then LaunchProfile.forcedClose else LaunchProfile.original) n launch
  · have index : n = 8 ∨ n = 9 ∨ n = 10 ∨ n = 11 ∨ n = 12 ∨ n = 13 ∨ n = 14 := by omega
    have evidence := checkedPrefix merge bad
    rcases index with same | same | same | same | same | same | same <;> subst n
    · exact ⟨evidence.1, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨evidence.2.1, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨evidence.2.2.1, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨evidence.2.2.2.1, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨evidence.2.2.2.2, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨submitReady merge bad, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨answerReady merge bad, rfl, Or.inr (Or.inl trivial)⟩

def closePrefix (merge : OpaqueMerge.State) (bad : Bool) : FairContinuation.Prefix (rules bad) 15 :=
  { state := closeTapeState merge bad
    sender := fun _ => {}
    owner := closeTapeOwner
    event := closeTapeEvent
    senderEvent := fun _ => none
    valid := closeTapeStep merge bad }

#print axioms closeTapeStep

/-- A handled refusal cannot satisfy R9C by pointing at a later reply
once the exact request's durable reply slot is already filled. -/
theorem forcedRefusalViolatesR9C {r : Runner { fleet := .refusesReadyClose }} {n : Nat}
    (submitted : (fleet (r.state n)).finalRequests 2 = some request)
    (unanswered : (fleet (r.state n)).finalReplies 2 = none)
    (ready : request.ready (world (r.state n)))
    (refused : (fleet (r.state (n + 1))).finalReplies 2 = some .refused)
    (durable : ∀ m > n, (fleet (r.state m)).finalReplies 2 ≠ none) :
    ¬ r9C r := by
  intro cert
  obtain ⟨m, after, _, _, stillPending, commits, _⟩ := cert.2 n 2 request submitted unanswered
  have same : m = n := by
    by_cases later : n < m
    · exact (durable m later stillPending).elim
    · omega
  subst m
  have conflict := refused.symm.trans (commits ready).1
  cases conflict

#print axioms forcedRefusalViolatesR9C

theorem originalForcedRefusalProperty : CertifiedOriginal Temporal (fun r _ => r9C r) := by
  intro r input boot causal fair
  exact R9.certifiedR9C r input boot causal ⟨fair.2.1, fair.2.2.1⟩

#print axioms configuredReadyCloseFork
#print axioms originalForcedRefusalProperty

end Engine.V7.Contracts.Proofs.R12a
