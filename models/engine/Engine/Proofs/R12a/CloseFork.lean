import Engine.Proofs.R12a.GrantTape
import Engine.Proofs.R12a.SenderReceipt
import Engine.Proofs.FairContinuation.All

namespace Engine.V7.Contracts.Proofs.R12a.ReadyClose

open Engine.V6 TimedFleet

def root : EscalationKey := ⟨0, 0⟩
def delivery : NativeFinalization.DeliveryKey := ⟨0, 7, 2⟩
private def rootRow : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def subject : CheckSubject := ⟨13, 2⟩
private def results : Table CheckSubject CheckState := put (fun _ => none) subject (some .holds)
private def checkedRow : Issue := { rootRow with closeBasis := { rootRow.closeBasis with results } }
private def verification : ApprovedVerification := ⟨2, [subject], .noRepository subject⟩
private def basis : CloseBasis := { issueRevision := 2, results, verification := some verification }
def verifiedRow : Issue := { rootRow with closeBasis := basis }
def request : TerminalRequest := .close root 0 0 3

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

def answered (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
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

def rules (bad : Bool) : Rules := (if bad then LaunchProfile.forcedClose else LaunchProfile.original).rules

private theorem closeOrdinary (bad : Bool) {s : RuleRunner.State} {event : RuleRunner.Event}
    (clear : s.native.pendingInput = none) : RuleRunner.NativeUrgency.permits (rules bad) s event := by
  cases bad <;> exact Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, clear]))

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

theorem isReady (merge : OpaqueMerge.State) : request.ready (world (readyCloseRequested merge)) :=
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

def closeTapePick {α : Type} (launch : Nat → α) (a b c d e f answer : α) (n : Nat) : α :=
  if n ≤ 8 then launch n else
    match n with
    | 9 => a
    | 10 => b
    | 11 => c
    | 12 => d
    | 13 => e
    | 14 => f
    | _ => answer

private theorem closeTapePickBeforeAnswer {α : Type} (launch : Nat → α) (a b c d e f good bad : α)
    (n : Nat) (before : n ≤ 14) :
    closeTapePick launch a b c d e f good n = closeTapePick launch a b c d e f bad n := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> first | rfl | omega

def closeTapeState (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) : RuleRunner.State :=
  closeTapePick (architectTapeState merge) (tape merge authored) (tape merge candidate) (tape merge passed)
    (checked merge) (basisRecorded merge) (readyCloseRequested merge) (answered merge bad) n

theorem closeTapeStateBeforeAnswer (merge : OpaqueMerge.State) (n : Nat) (before : n ≤ 14) :
    closeTapeState merge false n = closeTapeState merge true n :=
  closeTapePickBeforeAnswer _ _ _ _ _ _ _ _ _ n before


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
  | 16 => some (.senderAccepted (.grant 3))
  | 19 => some (.senderAccepted (.terminal 2))
  | 13 => some (.agent (.base (.terminal (.submit 2))))
  | _ => none

theorem closeTapeStep (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (within : n < 15) :
    ComposedStep (rules bad) (closeTapeState merge bad n) {} (closeTapeOwner n) (closeTapeEvent n)
      none (closeTapeState merge bad (n + 1)) {} := by
  by_cases launch : n < 8
  · have start : n ≤ 8 := by omega
    have finish : n + 1 ≤ 8 := by omega
    simpa only [closeTapeState, closeTapePick, closeTapeOwner, closeTapeEvent, start, finish, launch, ite_true, rules] using
      architectTapeStep merge (if bad then LaunchProfile.forcedClose else LaunchProfile.original) n launch
  · have index : n = 8 ∨ n = 9 ∨ n = 10 ∨ n = 11 ∨ n = 12 ∨ n = 13 ∨ n = 14 := by omega
    have evidence := checkedPrefix merge bad
    rcases index with same | same | same | same | same | same | same <;> subst n
    · exact ⟨evidence.1, rfl, closeOrdinary bad rfl⟩
    · exact ⟨evidence.2.1, rfl, closeOrdinary bad rfl⟩
    · exact ⟨evidence.2.2.1, rfl, closeOrdinary bad rfl⟩
    · exact ⟨evidence.2.2.2.1, rfl, closeOrdinary bad rfl⟩
    · exact ⟨evidence.2.2.2.2, rfl, closeOrdinary bad rfl⟩
    · exact ⟨submitReady merge bad, rfl, closeOrdinary bad rfl⟩
    · exact ⟨answerReady merge bad, rfl, closeOrdinary bad rfl⟩

def closePrefix (merge : OpaqueMerge.State) (bad : Bool) : FairContinuation.Prefix (rules bad) 15 :=
  { state := closeTapeState merge bad
    sender := fun _ => {}
    owner := closeTapeOwner
    event := closeTapeEvent
    senderEvent := fun _ => none
    valid := closeTapeStep merge bad }

private def grantReceipt : RuleRunner.ReplyPayload := .grant (.committed ⟨0, 2⟩)
private def answerReceipt (bad : Bool) : RuleRunner.ReplyPayload :=
  .terminal (if bad then .refused else .committed)

def grantSettled : RuleRunner.SenderState := replySettled {} (.grant 3) grantReceipt

def settledSender (bad : Bool) : Nat → RuleRunner.SenderState
  | 16 => replyOffered {} (.grant 3)
  | 17 => replyArrived {} (.grant 3)
  | 18 => grantSettled
  | 19 => replyOffered grantSettled (.terminal 2)
  | 20 => replyArrived grantSettled (.terminal 2)
  | n => if n ≤ 15 then {} else replySettled grantSettled (.terminal 2) (answerReceipt bad)

theorem settledSenderBeforeReply (bad : Bool) (n : Nat) (before : n ≤ 15) :
    settledSender bad n = {} := by
  unfold settledSender
  split <;> first | omega | exact ite_eq_left before


def settledSenderEvent : Nat → Option RuleRunner.SenderAction
  | 15 => some (.offer (.grant 3))
  | 16 => some (.arrive (.grant 3))
  | 17 => some (.receive (.grant 3))
  | 18 => some (.offer (.terminal 2))
  | 19 => some (.arrive (.terminal 2))
  | 20 => some (.receive (.terminal 2))
  | _ => none

def settledOwner (n : Nat) : Part :=
  match settledSenderEvent n with
  | some (.offer _) => .dispatch
  | some (.arrive req) | some (.receive req) => RuleRunner.SenderOwner req
  | _ => closeTapeOwner n

def settledEvent (n : Nat) : RuleRunner.Event :=
  (settledSenderEvent n).elim (closeTapeEvent n) .sender

private theorem settledStep (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (within : n < 21) :
    ComposedStep (rules bad) (closeTapeState merge bad n) (settledSender bad n) (settledOwner n)
      (settledEvent n) (settledSenderEvent n) (closeTapeState merge bad (n + 1)) (settledSender bad (n + 1)) := by
  by_cases earlier : n < 15
  · have quiet (i : Nat) (early : i ≤ 15) : settledSender bad i = {} := by
      rcases i with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | i <;> first | rfl | omega
    have noTag : settledSenderEvent n = none := by
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> first | rfl | omega
    rw [quiet n (by omega), quiet (n + 1) (by omega)]
    simpa [settledOwner, settledEvent, noTag] using closeTapeStep merge bad n earlier
  · let s := answered merge bad
    have unbuffered : s.native.pendingInput = none := by cases bad <;> rfl
    have grantRecorded : RuleRunner.RequestRecorded s (.grant 3) := by
      cases bad <;> intro absent <;> cases absent
    have terminalRecorded : RuleRunner.RequestRecorded s (.terminal 2) := by
      cases bad <;> intro absent <;> cases absent
    have grantDurable : RuleRunner.DurableReply s (.grant 3) = some grantReceipt := by cases bad <;> rfl
    have terminalDurable : RuleRunner.DurableReply s (.terminal 2) = some (answerReceipt bad) := by cases bad <;> rfl
    obtain ⟨offerGrant, arriveGrant, receiveGrant⟩ := settleNativeReplyEdges (rules bad) s {} (.grant 3) grantReceipt
      unbuffered (by intro id h; cases h) grantRecorded grantDurable rfl rfl rfl
    obtain ⟨offerClose, arriveClose, receiveClose⟩ :=
      settleNativeReplyEdges (rules bad) s grantSettled (.terminal 2) (answerReceipt bad) unbuffered
        (by intro id h; cases h) terminalRecorded terminalDurable rfl rfl rfl
    have index : n = 15 ∨ n = 16 ∨ n = 17 ∨ n = 18 ∨ n = 19 ∨ n = 20 := by omega
    rcases index with same | same | same | same | same | same <;> subst n
    · exact offerGrant
    · exact arriveGrant
    · exact receiveGrant
    · exact offerClose
    · exact arriveClose
    · exact receiveClose

/-- Both answers leave their exact durable payload in the sending lane.
The same raw reply-arrival inputs are authored at samples 16 and 19. -/
def settledClosePrefix (merge : OpaqueMerge.State) (bad : Bool) : FairContinuation.Prefix (rules bad) 21 :=
  { state := closeTapeState merge bad
    sender := settledSender bad
    owner := settledOwner
    event := settledEvent
    senderEvent := settledSenderEvent
    valid := settledStep merge bad }

#print axioms settledClosePrefix

def settledCloseReservation : Admission.Reservation := ⟨3, root, ⟨1, 0⟩, .needsGrant⟩
private def releasedFleet (s : RuleRunner.State) : Fleet.State :=
  let f := fleet s
  let a := f.admission
  f.applyAdmission { a with
    world := { a.world with daemon := { a.world.daemon with slots := a.world.daemon.slots.filter (· != 0) } }
    occupied := a.occupied.filter (fun r => r.key.issue != 0) }

def closeRelease (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := answered merge false
  capture s (.admission (.release 3)) (releasedFleet s)

private def refusalRead (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := answered merge true
  let after := { s.native.duties with reads := put s.native.duties.reads (.refusal (.terminal 2), 3) (some root) }
  { s with native := s.native.captureDutyInput after s.native.finalization (.refusal (.terminal 2)) 3 s.fleet.now }

def closeAfterService (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  if bad then refusalRead merge else closeRelease merge

def closeServiceEvent (bad : Bool) : RuleRunner.Event :=
  if bad then .dutyInput (.refusal (.terminal 2)) 3 else .fleet (.base (.admission (.release 3)))

private theorem closeReleaseStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (answered merge false) .daemon (closeServiceEvent false) (closeRelease merge) := by
  let s := answered merge false
  let t := closeRelease merge
  let e : TimedFleet.Event := .base (.admission (.release 3))
  let row : Issue := { verifiedRow with row := verifiedRow.row.edit .done true, closed := some root }
  have released : Fleet.Step (fleet s) .daemon (.admission (.release 3)) (releasedFleet s) :=
    .admission _ _ _ _ (.release _ settledCloseReservation (List.mem_cons_self ..)
      (Or.inr ⟨row, rfl, Or.inr (Or.inl rfl)⟩)) trivial trivial
  have drain : Original.permitsDrainFleet s e t.fleet := by
    change s.native.drain.permitsFleet s.fleet e t.fleet .original
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible
  exact .fleet s (.native (.base _ _ _ _ released trivial trivial)) (by intro _ missing; cases missing)
    rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private theorem refusalReadStep (merge : OpaqueMerge.State) :
    RuleRunner.Step { fleet := .refusesReadyClose } (answered merge true) .daemon
      (closeServiceEvent true) (refusalRead merge) := by
  let s := answered merge true
  have active : s.fleet.current root :=
    ⟨verifiedRow, rfl, rfl, Or.inl rfl⟩
  have live : (world s).currentArchitect root 3 := (architectReadyFromSent merge).2.2
  have refusal : NativeDuties.Open s.fleet root (.refusal (.terminal 2)) := ⟨_, rfl, rfl, rfl⟩
  have reader : s.nativeDutyReader root (.refusal (.terminal 2)) 3 :=
    Or.inl ⟨⟨verifiedRow, rfl, rfl, rfl, rfl, rfl⟩, Or.inl rfl⟩
  exact .dutyInput s (.deliver (.delivery _ _ _ (.refusal (.terminal 2)) 3 root refusal active live ⟨rfl, trivial⟩))
    (by intro _ missing; cases missing) (s.intakeOfReader _ _ _ reader)

theorem closeAfterServiceStep (merge : OpaqueMerge.State) (bad : Bool) :
    ComposedStep (rules bad) (closeTapeState merge bad 21) (settledSender bad 21) .daemon
      (closeServiceEvent bad) none (closeAfterService merge bad) (settledSender bad 21) := by
  cases bad
  · exact ⟨closeReleaseStep merge, rfl, Or.inr (Or.inl trivial)⟩
  · exact ⟨refusalReadStep merge, rfl, Or.inr (Or.inl trivial)⟩

#print axioms closeAfterServiceStep

def closeServiceScript (n : Nat) : Option Input :=
  if n < 22 then
    if n = 21 then some (.dutyTaken (.refusal (.terminal 2)) 3) else closeTapeInput n
  else none

def closeTakes (bad : Bool) (n : Nat) : Bool := if n = 21 then bad else true

private def closeRetired (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := closeRelease merge
  { s with fleet := NativeTiming.retireOlder s.fleet 3 ⟨root, .architect, .running⟩ }

def quietStart (bad : Bool) : Nat := if bad then 1 else 0

def closeQuiet (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) : RuleRunner.State :=
  let s := if bad then refusalRead merge else closeRetired merge
  { s with fleet := { s.fleet with now := n } }

theorem closeAttempts (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (id : SessionId) :
    (world (closeQuiet merge bad n)).daemon.attempts id =
      if id = 3 then some ⟨root, .architect, if bad then .running else .ended⟩ else none := by
  cases bad
  · change (if id = 3 then some (⟨root, .architect, .ended⟩ : Attempt) else
      if id = 3 then some (⟨root, .architect, .running⟩ : Attempt) else
      if id = 3 then some (⟨root, .architect, .pending⟩ : Attempt) else none) = _
    by_cases same : id = 3 <;> simp [same]
  · change (if id = 3 then some (⟨root, .architect, .running⟩ : Attempt) else
      if id = 3 then some (⟨root, .architect, .pending⟩ : Attempt) else none) = _
    by_cases same : id = 3 <;> simp [same]

private theorem nativeDrainTick (d : NativeDrain.State) (f t : TimedFleet.State) :
    d.afterFleet f .tick t = d := by
  have noQueue (i) (a : NativeDrain.Addr) : NativeDrain.captureQueue d f t .tick i a = none := by
    rcases a with ⟨kind, id⟩
    cases kind <;> rfl
  have noCommit (i) (a : NativeDrain.Addr) : NativeDrain.captureCommit f t .tick i a = false := by
    rcases a with ⟨kind, id⟩
    cases kind <;> rfl
  have keepsRows : (d.afterFleet f .tick t).rows = d.rows := by
    funext i
    have effects : (fun a => (NativeDrain.captureQueue d f t .tick i a).orElse
        fun _ => (d.rows i).effects a) = (d.rows i).effects := by
      funext a
      rw [noQueue]
      rfl
    have receipts : (fun a => if NativeDrain.captureCommit f t .tick i a then
        ((d.rows i).effects a).map OpaqueModeDrain.Effect.epoch else (d.rows i).receipts a) =
        (d.rows i).receipts := by
      funext a
      simp [noCommit]
    change { d.rows i with
      effects := fun a => (NativeDrain.captureQueue d f t .tick i a).orElse fun _ => (d.rows i).effects a
      receipts := fun a => if NativeDrain.captureCommit f t .tick i a then
        ((d.rows i).effects a).map OpaqueModeDrain.Effect.epoch else (d.rows i).receipts a } = d.rows i
    rw [effects, receipts] <;> cases d.rows i <;> rfl
  cases d with
  | mk control rows => exact congrArg (NativeDrain.State.mk control) keepsRows

theorem nativeTick (s : RuleRunner.NativeState) (f t : TimedFleet.State)
    (configured : s.limits.isSome = true) (queued : s.pendingRelease = none)
    (spent : NativeTiming.meters f s.spent t.now = s.spent) :
    s.captureFleet f .tick t = s := by
  simp [RuleRunner.NativeState.captureFleet, RuleRunner.NativeState.afterFleet, configured, queued, spent,
    nativeDrainTick, NativeDuties.State.captureFleet, NativeChoice.observesFleet] <;> cases s <;> simp_all

theorem closeQuietTick (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    ComposedStep (rules bad) (closeQuiet merge bad n) (settledSender bad 21) .daemon (.fleet .tick)
      none (closeQuiet merge bad (n + 1)) (settledSender bad 21) := by
  let s := closeQuiet merge bad n
  let t := closeQuiet merge bad (n + 1)
  have native : (rules bad).permitsNativeFleet s .tick t.fleet := by cases bad <;> exact ⟨trivial, trivial⟩
  have drain : (rules bad).permitsDrainFleet s .tick t.fleet := by
    have cfg : s.native.limits = some {} := by cases bad <;> rfl
    simp only [RuleRunner.Rules.permitsDrainFleet, cfg]
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible
  have edge : RuleRunner.Step (rules bad) s .daemon (.fleet .tick)
      { s with fleet := t.fleet, native := s.native.captureFleet s.fleet .tick t.fleet } :=
    .fleet s (.native (.tick _)) (by intro _ missing; cases bad <;> cases missing)
      (by cases bad <;> rfl) trivial (Or.inl (by cases bad <;> rfl))
      native drain
  have spent : NativeTiming.meters s.fleet s.native.spent t.fleet.now = s.native.spent := by
    funext id
    unfold NativeTiming.meters
    rw [closeAttempts merge bad n]
    by_cases same : id = 3 <;> cases bad <;> simp [same]
  have configured : s.native.limits.isSome = true := by cases bad <;> rfl
  have queued : s.native.pendingRelease = none := by cases bad <;> rfl
  have same : s.native.captureFleet s.fleet .tick t.fleet = t.native :=
    nativeTick _ _ _ configured queued spent
  rw [same] at edge
  exact ⟨edge, rfl, closeOrdinary bad (by cases bad <;> rfl)⟩

def closeLastEvent (bad : Bool) : RuleRunner.Event :=
  if bad then .fleet .tick else .retireOlder 3

private theorem closeLastStep (merge : OpaqueMerge.State) (bad : Bool) :
    ComposedStep (rules bad) (closeAfterService merge bad) (settledSender bad 21) .daemon
      (closeLastEvent bad) none (closeQuiet merge bad (quietStart bad)) (settledSender bad 21) := by
  cases bad
  · have retire : RuleRunner.Step Original (closeRelease merge) .daemon (.retireOlder 3) (closeRetired merge) :=
      .retireOlder _ 3 ⟨root, .architect, .running⟩
        { verifiedRow with row := verifiedRow.row.edit .done true, closed := some root }
        rfl rfl (Or.inl (by decide)) (by decide)
    exact ⟨retire, rfl, Or.inr (Or.inl trivial)⟩
  · exact closeQuietTick merge true 0

def closeWireOwner (n : Nat) : Part := if n < 21 then settledOwner n else .daemon

def closeWireEvent (bad : Bool) (n : Nat) : RuleRunner.Event :=
  if n < 21 then settledEvent n else if n = 21 then closeServiceEvent bad else closeLastEvent bad

def closeWireSenderEvent (n : Nat) : Option RuleRunner.SenderAction :=
  if n < 21 then settledSenderEvent n else none

def closeServicePrefix (merge : OpaqueMerge.State) (bad : Bool) : FairContinuation.Prefix (rules bad) 23 where
  state n := if n ≤ 21 then closeTapeState merge bad n
    else if n = 22 then closeAfterService merge bad else closeQuiet merge bad (quietStart bad)
  sender n := if n ≤ 21 then settledSender bad n else settledSender bad 21
  owner := closeWireOwner
  event := closeWireEvent bad
  senderEvent := closeWireSenderEvent
  valid n within := by
    by_cases earlier : n < 21
    · have s : n ≤ 21 := by omega
      have t : n + 1 ≤ 21 := by omega
      simpa only [closeWireOwner, closeWireEvent, closeWireSenderEvent, s, t, earlier, ite_true] using
        settledStep merge bad n earlier
    · have index : n = 21 ∨ n = 22 := by omega
      rcases index with same | same <;> subst n
      · exact closeAfterServiceStep merge bad
      · exact closeLastStep merge bad

#print axioms closeServicePrefix
#print axioms closeQuietTick

def closeTail (merge : OpaqueMerge.State) (bad : Bool) : Runner (rules bad) where
  state n := closeQuiet merge bad (quietStart bad + n)
  sender _ := settledSender bad 21
  owner _ := .daemon
  event _ := .fleet .tick
  senderEvent _ := none
  valid n := by
    simpa only [Nat.not_lt_zero, ite_false, Nat.add_assoc] using closeQuietTick merge bad (quietStart bad + n)

def closeRun (merge : OpaqueMerge.State) (bad : Bool) : Runner (rules bad) :=
  (closeServicePrefix merge bad).join (closeTail merge bad) rfl (by cases bad <;> rfl) rfl

def closeInput (bad : Bool) : InputTrace :=
  FairContinuation.sampleScript closeServiceScript (closeTakes bad) {}

theorem closeAt (n : Nat) (bad : Bool) :
    (closeInput bad).at n = if closeTakes bad n then closeServiceScript n else none :=
  FairContinuation.atSampleScript _ _ _ _

theorem closeBoot (merge : OpaqueMerge.State) (bad : Bool) : Boots (closeRun merge bad) := by
  refine ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩
  · intro _ impossible; cases impossible
  · intro _ impossible; cases impossible

theorem closePrefixRead (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (before : n ≤ 23) :
    (closeRun merge bad).state n = (closeServicePrefix merge bad).state n ∧
      (closeRun merge bad).sender n = (closeServicePrefix merge bad).sender n :=
  ((closeServicePrefix merge bad).joinBefore (closeTail merge bad) rfl (by cases bad <;> rfl) rfl).1 n before

theorem closePrefixLabel (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (before : n < 23) :
    (closeRun merge bad).owner n = (closeServicePrefix merge bad).owner n ∧
      (closeRun merge bad).event n = (closeServicePrefix merge bad).event n ∧
      (closeRun merge bad).senderEvent n = (closeServicePrefix merge bad).senderEvent n :=
  ((closeServicePrefix merge bad).joinBefore (closeTail merge bad) rfl (by cases bad <;> rfl) rfl).2 n before

theorem closeSuffixLabel (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (later : 23 ≤ n) :
    (closeRun merge bad).owner n = .daemon ∧ (closeRun merge bad).event n = .fleet .tick ∧
      (closeRun merge bad).senderEvent n = none := by
  have index : n = 23 + (n - 23) := by omega
  rw [index]
  simp [closeRun, closeTail]

#print axioms closeRun

#print axioms closeTapeStep

end Engine.V7.Contracts.Proofs.R12a.ReadyClose
