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
  let before := (fleet s).admission
  let after : Admission.State := { before with
    world := { before.world with daemon := { before.world.daemon with slots := before.world.daemon.slots.filter (· != grant.key.issue) } }
    occupied := before.occupied.filter (fun res => res.key.issue != grant.key.issue) }
  capture s release (s.fleet.afterBase (.admission (.release 3)) ((fleet s).applyAdmission after))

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
          have different : request.key.issue ≠ i := Ne.symm atIssue
          simp [different] at captured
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
          have committed : f.fleet.finalReplies 4 = some .committed := rfl
          simp only [NativeDrain.captureCommit, answer, fresh, pending, committed, Option.any_some] at recorded
          simpa [request, TerminalRequest.key, key, eq_comm] using recorded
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
    exact .base s.fleet .daemon (.admission (.release 3)) f.fleet
      (.admission s.fleet.fleet .daemon (.release 3) _
        (.release s.fleet.fleet.admission grant held (Or.inr ⟨parked, stale, Or.inl obsolete⟩)) trivial trivial)
      trivial trivial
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

open RuleRunner (RequestRef ReplyPayload SenderState SenderStep SenderAction)

private def grantRef : RequestRef := .grant 3
private def terminalRef : RequestRef := .terminal 4
private def grantReply : ReplyPayload := .grant (.committed ⟨0, 2⟩)
private def terminalReply : ReplyPayload := .terminal .committed

private def offer (s : SenderState) (req : RequestRef) : SenderState :=
  { s with offered := put s.offered req (some ()) }

private def arrive (s : SenderState) (req : RequestRef) : SenderState :=
  { s with arrived := put s.arrived req (some ()) }

private def receive (s : SenderState) (req : RequestRef) (reply : ReplyPayload) : SenderState :=
  { s with
    reply := put s.reply req (some reply)
    offered := put s.offered req none
    arrived := put s.arrived req none
    expired := put s.expired req none }

private def grantOffered := offer {} grantRef
private def grantArrived := arrive grantOffered grantRef
private def grantReceived := receive grantArrived grantRef grantReply
private def terminalOffered := offer grantReceived terminalRef
private def terminalArrived := arrive terminalOffered terminalRef
def settledSender := receive terminalArrived terminalRef terminalReply

private theorem grantNotWork (id : Nat) : grantRef ≠ .work id := by
  change RequestRef.grant 3 ≠ .work id
  intro h
  cases h

private theorem terminalNotWork (id : Nat) : terminalRef ≠ .work id := by
  change RequestRef.terminal 4 ≠ .work id
  intro h
  cases h

private theorem grantOfferedAt (faulty : Bool) :
    SenderStep (settled faulty) {} .dispatch (.offer grantRef) grantOffered := by
  cases faulty <;> exact .offer _ _ grantNotWork (by intro h; cases h) (by intro h; cases h) rfl rfl

private theorem grantArrivedAt (faulty : Bool) :
    SenderStep (settled faulty) grantOffered .daemon (.arrive grantRef) grantArrived :=
  .arrive _ _ grantNotWork rfl rfl rfl

private theorem grantReceivedAt (faulty : Bool) :
    SenderStep (settled faulty) grantArrived .daemon (.receive grantRef) grantReceived := by
  cases faulty <;> exact .receive _ _ grantReply grantNotWork (by intro h; cases h) rfl rfl rfl rfl

private theorem terminalOfferedAt (faulty : Bool) :
    SenderStep (settled faulty) grantReceived .dispatch (.offer terminalRef) terminalOffered := by
  cases faulty <;> exact .offer _ _ terminalNotWork (by intro h; cases h) (by intro h; cases h) rfl rfl

private theorem terminalArrivedAt (faulty : Bool) :
    SenderStep (settled faulty) terminalOffered .agent (.arrive terminalRef) terminalArrived :=
  .arrive _ _ terminalNotWork rfl rfl rfl

private theorem terminalReceivedAt (faulty : Bool) :
    SenderStep (settled faulty) terminalArrived .agent (.receive terminalRef) settledSender := by
  cases faulty <;> exact .receive _ _ terminalReply terminalNotWork (by intro h; cases h) rfl rfl rfl rfl

private noncomputable def finalSample (faulty : Bool) : Nat → RuleRunner.State
  | 10 => runningCut faulty
  | 11 => submitted faulty
  | 12 => stopped faulty
  | 13 => buffered faulty
  | 14 => retired faulty
  | _ + 15 => settled faulty
  | n => (workerPrefix faulty).state n

private def finalSender : Nat → SenderState
  | 16 => grantOffered
  | 17 => grantArrived
  | 18 => grantReceived
  | 19 => terminalOffered
  | 20 => terminalArrived
  | _ + 21 => settledSender
  | _ => {}

private def finalSignal : Nat → Option SenderAction
  | 15 => some (.offer grantRef)
  | 16 => some (.arrive grantRef)
  | 17 => some (.receive grantRef)
  | 18 => some (.offer terminalRef)
  | 19 => some (.arrive terminalRef)
  | 20 => some (.receive terminalRef)
  | _ => none

private def finalOwner (faulty : Bool) : Nat → Part
  | 10 | 19 | 20 => .agent
  | 11 | 15 | 18 => .dispatch
  | 12 | 13 | 14 | 16 | 17 => .daemon
  | n => (workerPrefix faulty).owner n

private def finalEvent (faulty : Bool) : Nat → RuleRunner.Event
  | 10 => .fleet submit
  | 11 => .fleet answer
  | 12 => .ingress (.stopFeed stopReceipt)
  | 13 => .applyStop stopReceipt
  | 14 => .fleet release
  | n + 15 => ((finalSignal (n + 15)).map RuleRunner.Event.sender).getD (.fleet .tick)
  | n => (workerPrefix faulty).event n

private theorem legalFinal (faulty : Bool) (n : Nat) (bound : n < 21) :
    ComposedStep (workerRules faulty) (finalSample faulty n) (finalSender n) (finalOwner faulty n)
      (finalEvent faulty n) (finalSignal n) (finalSample faulty (n + 1)) (finalSender (n + 1)) := by
  have first (m : Nat) (early : m < 10) := (workerPrefix faulty).valid m early
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later
  · exact first 0 (by decide)
  · exact first 1 (by decide)
  · exact first 2 (by decide)
  · exact first 3 (by decide)
  · exact first 4 (by decide)
  · exact first 5 (by decide)
  · exact first 6 (by decide)
  · exact first 7 (by decide)
  · exact first 8 (by decide)
  · exact first 9 (by decide)
  · cases faulty <;> exact ⟨submitStop _, rfl, Or.inr (Or.inl trivial)⟩
  · cases faulty <;> exact ⟨answerStop _, rfl, Or.inr (Or.inl trivial)⟩
  · cases faulty <;> exact ⟨takeStop _, rfl, Or.inr (Or.inl trivial)⟩
  · cases faulty <;> exact ⟨applyStop _, rfl, Or.inr (Or.inr ⟨.stopFeed stopReceipt, rfl, rfl⟩)⟩
  · cases faulty <;> exact ⟨releaseSlot _, rfl, Or.inr (Or.inl trivial)⟩
  · cases faulty <;> exact ⟨rfl, ⟨rfl, grantOfferedAt _⟩, Or.inr (Or.inl trivial)⟩
  · cases faulty <;> exact ⟨rfl, ⟨rfl, grantArrivedAt _⟩, Or.inr (Or.inl trivial)⟩
  · cases faulty <;> exact ⟨rfl, ⟨rfl, grantReceivedAt _⟩, Or.inr (Or.inl trivial)⟩
  · cases faulty <;> exact ⟨rfl, ⟨rfl, terminalOfferedAt _⟩, Or.inr (Or.inl trivial)⟩
  · cases faulty <;> exact ⟨rfl, ⟨rfl, terminalArrivedAt _⟩, Or.inr (Or.inl trivial)⟩
  · cases faulty <;> exact ⟨rfl, ⟨rfl, terminalReceivedAt _⟩, Or.inr (Or.inl trivial)⟩
  · omega

/-- The concrete fair continuation begins only after both durable replies
have been offered, arrived, and received at their designated owners. -/
noncomputable def settledPrefix (faulty : Bool) : Prefix (workerRules faulty) 21 :=
  ⟨finalSample faulty, finalSender, finalOwner faulty, finalEvent faulty, finalSignal, legalFinal faulty⟩

#print axioms settledPrefix

private theorem settledAttempts (faulty : Bool) (id : SessionId) (a : Attempt)
    (found : (world (settled faulty)).daemon.attempts id = some a) : a.phase = .ended := by
  have atStop : (NativeTiming.applyStop (buffered faulty).fleet stopReceipt).fleet.engine.world.daemon.attempts id =
      some a := found
  by_cases architect : id = 3
  · subst id
    cases faulty <;> cases atStop <;> rfl
  · by_cases worker : id = workerId
    · subst id
      cases faulty <;> cases atStop <;> rfl
    · have absent : (world (buffered faulty)).daemon.attempts id = none :=
        absentOtherAttempt faulty id architect worker
      change ((world (buffered faulty)).daemon.attempts id).map _ = some a at atStop
      rw [absent] at atStop
      cases atStop

private theorem settledNoCandidate (faulty : Bool) (i : IssueId) (row : Issue) (route : Admission.Route) :
    ¬ (fleet (settled faulty)).admission.candidate i row route := by
  intro ready
  by_cases exactIssue : i = 0
  · subst i
    have current : (world (settled faulty)).dispatch.issues 0 = some parked := by cases faulty <;> rfl
    have same := Option.some.inj (ready.1.1.symm.trans current)
    subst row
    cases route
    · cases ready.2.1
    · rcases ready.2.1 with h | h | h | h | h <;> cases h
  · have published := ready.1.2.2
    cases faulty <;>
      change put (fun _ : IssueId => (none : Option Admission.Eligibility)) 0 (some _) i = some _ at published
    all_goals simp [put, exactIssue] at published

private theorem settledMailComplete (faulty : Bool) (req : RequestRef)
    (durable : RuleRunner.DurableReply (settled faulty) req ≠ none) : settledSender.reply req ≠ none := by
  cases req with
  | grant id =>
    by_cases exactId : id = 3
    · subst id; intro h; cases h
    · have absent : RuleRunner.DurableReply (settled faulty) (.grant id) = none := by
        cases faulty <;>
          change (put (fun _ : Nat => (none : Option Admission.Reply)) 3 (some _) id).map ReplyPayload.grant = none
        all_goals simp [put, exactId]
      exact (durable absent).elim
  | terminal id =>
    by_cases exactId : id = 4
    · subst id; intro h; cases h
    · have absent : RuleRunner.DurableReply (settled faulty) (.terminal id) = none := by
        cases faulty <;>
          change (put (fun _ : Nat => none) 4 (some _) id).map ReplyPayload.terminal = none
        all_goals simp [put, exactId]
      exact (durable absent).elim
  | work id => cases faulty <;> exact (durable rfl).elim
  | parent id => cases faulty <;> exact (durable rfl).elim

private theorem settledEmpty (faulty : Bool) : (fleet (settled faulty)).occupied = [] :=
  (workerShutdown faulty).2.1

theorem settledWorkerQuiet (faulty : Bool) : Settled.CutQuiet (settled faulty) settledSender := by
  have drainDefault (i : IssueId) : (settled faulty).native.drain.control i = none := by cases faulty <;> rfl
  have ledger (i : IssueId) :
      (∃ mode, ((settled faulty).native.drain.ledger (settled faulty).fleet i).phase = .active mode) ∧
      ((settled faulty).native.drain.ledger (settled faulty).fleet i).process = .running := by
    unfold NativeDrain.State.ledger
    rw [drainDefault]
    cases (NativeDrain.world (settled faulty).fleet).dispatch.issues i <;> exact ⟨⟨_, rfl⟩, rfl⟩
  refine {
    unattached := ?_, ungapped := ?_, unbuffered := ?_, unqueued := ?_,
    ready := ?_, noReleaseActor := ?_, ended := settledAttempts faulty, noCandidate := settledNoCandidate faulty,
    noAdmitted := Settled.noAdmittedOfEmpty (settledEmpty faulty),
    noAge := ?_, noRetry := ?_,
    reportClosed := (fun _ _ found => by cases faulty <;> cases found),
    decisionClosed := (fun _ _ found => by cases faulty <;> cases found),
    workAnswered := (fun _ _ found => by cases faulty <;> cases found),
    noWake := (fun _ _ waiting => by cases faulty <;> cases waiting),
    askCommitted := (fun _ _ intent => by cases faulty <;> cases intent),
    noParentPending := ?_, noParentOwed := ?_, noParentChoice := ?_, noParentDecision := ?_,
    noFailure := ?_, noWorkerDue := ?_, noSavedReady := ?_,
    noWorkerCancellation := (fun _ => by cases faulty <;> rfl),
    outcomeRecorded := (fun _ _ impossible => by cases faulty <;> cases impossible),
    recordPublished := (fun _ _ impossible => by cases faulty <;> cases impossible),
    ledgerActive := fun i => (ledger i).1, ledgerRunning := fun i => (ledger i).2, grantAnswered := ?_,
    terminalAnswered := ?_, mailReceived := fun req _ => settledMailComplete faulty req,
    notOffered := ?_, notExpired := ?_ }
  all_goals try (cases faulty <;> first | rfl | exact ⟨0, rfl⟩ | exact (fun _ => rfl) | exact (fun _ _ => rfl))
  · intro id grant present
    by_cases eq : id = 3
    · subst id; cases faulty <;> (intro h; cases h)
    · cases faulty <;> change put (fun _ : Nat => none) 3 (some _) id = some grant at present
      all_goals simp [put, eq] at present
  · intro id req present
    by_cases eq : id = 4
    · subst id; cases faulty <;> (intro h; cases h)
    · cases faulty <;> change put (fun _ : Nat => none) 4 (some _) id = some req at present
      all_goals simp [put, eq] at present
  · intro req
    by_cases g : req = grantRef <;> by_cases t : req = terminalRef <;>
      simp [settledSender, terminalArrived, terminalOffered, grantReceived, grantArrived, grantOffered,
        offer, arrive, receive, put, g, t]
  · intro req
    simp [settledSender, terminalArrived, terminalOffered, grantReceived, grantArrived, grantOffered,
      offer, arrive, receive, put]

#print axioms settledWorkerQuiet

private def workerEntries : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility RuleRunner.grantLaunchVerdict)
  | 8 => some (.ready workerId)
  | 10 => some (.agent submit)
  | 12 => some (.stopFeed stopReceipt)
  | 16 => some (.senderAccepted grantRef)
  | 19 => some (.senderAccepted terminalRef)
  | _ => none

private def workerTakes (faulty : Bool) (i : Nat) : Bool := faulty || i != 8

def workerInput (faulty : Bool) : InputTrace :=
  sampleScript workerEntries (workerTakes faulty) {}

@[simp] private theorem workerInputAt (faulty : Bool) (n : Nat) :
    (workerInput faulty).at n = if workerTakes faulty n then workerEntries n else none := by simp [workerInput]

private theorem workerRequired (faulty : Bool) (n : Nat) (entry : Input)
    (listed : workerEntries n = some entry) (required : ¬ ResponseInput entry) : workerTakes faulty n = true := by
  by_cases optional : n = 8
  · subst n
    have known : Input.ready workerId = entry := Option.some.inj listed
    subst entry
    exact (required trivial).elim
  · cases faulty <;> simp [workerTakes, optional]

theorem workerArrivalsMatch : MatchedArrivals (workerInput false) (workerInput true) 6 false := by
  apply sampleScriptMatches
  · intro n early
    have notReady : n ≠ 8 := by omega
    simp [workerTakes, notReady]
  · intro n entry listed required
    exact (workerRequired false n entry listed required).trans (workerRequired true n entry listed required).symm

local macro "worker_samples " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later)

private theorem runLabels {faulty : Bool} (tail : Runner (workerRules faulty)) (uniform atCut mail)
    (tailLabels : ∀ n, tail.owner n = .daemon ∧ tail.event n = .fleet .tick ∧ tail.senderEvent n = none) :
    let r := (settledPrefix faulty).join tail uniform atCut mail
    ∀ n, r.owner n = finalOwner faulty n ∧ r.event n = finalEvent faulty n ∧ r.senderEvent n = finalSignal n := by
  intro r n
  let p := settledPrefix faulty
  by_cases early : n < 21
  · exact (p.joinBefore tail uniform atCut mail).2 n early
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (Nat.le_of_not_lt early)
    rw [p.joinOwnerAtTail tail uniform atCut mail k, p.joinEventAtTail tail uniform atCut mail k,
      p.joinSenderEventAtTail tail uniform atCut mail k]
    rw [Nat.add_comm 21 k]
    cases k <;> exact tailLabels _

attribute [local simp] workerEntries workerTakes finalOwner finalEvent finalSignal settledPrefix
attribute [local simp] nativeInputAt Input.isNativeIntake timedEvent RuleRunner.Event.capturedFleet DispatchCommand
attribute [local simp] RuleRunner.EligibilityVerdict.event grantRef terminalRef

@[simp] private theorem launchCreateLabel :
    RuleRunner.grantLaunchEvent 0 = .fleet (.base (.engine (.engine (.create 0)))) := rfl
@[simp] private theorem launchVerdictLabel :
    RuleRunner.grantLaunchEvent 1 = .eligibility RuleRunner.grantLaunchVerdict := rfl
@[simp] private theorem launchReserveLabel :
    RuleRunner.grantLaunchEvent 2 = .fleet (.base (.admission (.reserve 3))) := rfl
@[simp] private theorem launchGrantLabel :
    RuleRunner.grantLaunchEvent 3 = .fleet (.base (.admission (.reply 3))) := rfl
@[simp] private theorem launchStartLabel :
    RuleRunner.grantLaunchEvent 4 = .fleet (.start key 3) := rfl
@[simp] private theorem launchSendLabel :
    RuleRunner.grantLaunchEvent 5 = .fleet (.send 3) := rfl

attribute [local simp] rebootLabel workerPrefix labels owners submit answer release

set_option maxHeartbeats 1000000 in
theorem workerInputsFit {faulty : Bool} (tail : Runner (workerRules faulty)) (uniform atCut mail)
    (tailLabels : ∀ n, tail.owner n = .daemon ∧ tail.event n = .fleet .tick ∧ tail.senderEvent n = none) :
    CausalInputs ((settledPrefix faulty).join tail uniform atCut mail) (workerInput faulty) := by
  let p := settledPrefix faulty
  let r := p.join tail uniform atCut mail
  have states := (p.joinBefore tail uniform atCut mail).1
  have marks := runLabels tail uniform atCut mail tailLabels
  have owns (n : Nat) : r.owner n = finalOwner faulty n := (marks n).1
  have takes (n : Nat) : r.event n = finalEvent faulty n := (marks n).2.1
  have signals (n : Nat) : r.senderEvent n = finalSignal n := (marks n).2.2
  change CausalInputs r (workerInput faulty)
  unfold CausalInputs FitsInputs NativeInputsFit
  refine ⟨⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩,
    ?_, ?_, ?_⟩
  · intro n entry
    rw [takes]
    cases faulty <;> worker_samples n <;> simp
  · intro n entry intake
    rw [takes]
    cases faulty <;> worker_samples n <;> simp <;> (intro h; cases h <;> cases intake)
  · intro n id; rw [takes]
    cases faulty <;> worker_samples n <;> simp
  · intro n receipt; rw [takes]
    cases faulty <;> worker_samples n <;> simp
  · intro n id; simp only [Seen, takes]
    cases faulty <;> worker_samples n <;> simp
    intro equal
    subst id
    exact ⟨8, by decide, rfl⟩
  · intro n ask; simp only [Seen, takes]
    cases faulty <;> worker_samples n <;> simp
  · intro n episode; simp only [Seen, takes]
    cases faulty <;> worker_samples n <;> simp
  · intro n episode; rw [takes]; cases faulty <;> worker_samples n <;> simp
  · intro n id; rw [takes]; cases faulty <;> worker_samples n <;> simp
  · intro n; rw [takes]; cases faulty <;> worker_samples n <;> simp
  · intro n e; rw [takes, owns, signals]
    cases faulty <;> worker_samples n <;> simp <;> (intro equal; cases equal; rfl)
  · intro n req; rw [signals]; cases faulty <;> worker_samples n <;> simp
  · intro n req; rw [signals]; cases faulty <;> worker_samples n <;> simp
  · intro n req; rw [signals]; cases faulty <;> worker_samples n <;> simp
  · intro n e; rw [owns, takes]
    cases faulty <;> worker_samples n <;> simp
  · intro n e; simp only [Seen, takes, owns]
    cases faulty <;> worker_samples n <;> simp <;> first | (intro equal; cases equal; simp) | trivial
  · exact sampleScriptDelivers (workerRequired faulty)
  · exact sampleScriptListed
  · exact sampleScriptOrdered
  · exact ((states 0 (by decide)).1 ▸ (by cases faulty <;> rfl))
  · intro n id; rw [takes]
    cases faulty <;> worker_samples n <;> simp
    intro same
    subst id
    refine ⟨7, by decide, key, (congrArg timedEvent (takes 7)).trans rfl, ?_, ?_⟩
    · rw [(states 8 (by decide)).1]; rfl
    · rw [(states 8 (by decide)).1]; rfl
  · intro n receipt; rw [takes]
    cases faulty <;> worker_samples n <;> simp
    all_goals
      intro same
      subst receipt
      refine ⟨11, by decide, ?_⟩
      refine ⟨?_, working, parked, ?_, ?_, rfl, (by intro h; cases h), rfl, rfl⟩
      · rw [owns]; rfl
      · rw [(states 11 (by decide)).1]; rfl
      · rw [(states 12 (by decide)).1]; rfl
  · intro n req
    cases faulty <;> worker_samples n <;> simp
    all_goals
      intro same
      subst req
      first
      | (refine ⟨16, Nat.le_refl _, ?_⟩; rw [(states 16 (by decide)).1]; intro h; cases h)
      | (refine ⟨19, Nat.le_refl _, ?_⟩; rw [(states 19 (by decide)).1]; intro h; cases h)

#print axioms workerArrivalsMatch
#print axioms workerInputsFit

private theorem sameArrivalAwayFromReady (n : Nat) (h : n ≠ 8) :
    (workerInput false).at n = (workerInput true).at n := by simp [h]

private theorem noOriginalWorkerSend (tail : Runner Original) (uniform atCut mail)
    (n : Nat) (early : n < 8) (k : EscalationKey) :
    ¬ StartSent ((settledPrefix false).join tail uniform atCut mail) n workerId k := by
  intro sent
  have event := ((settledPrefix false).joinBefore tail uniform atCut mail).2 n (by omega)
  have wrong : timedEvent (finalEvent false n) = some (.send workerId) :=
    (congrArg timedEvent event.2.1).symm.trans sent.1
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | later <;> first | cases wrong | omega

private theorem workerCausalComparison (good : Runner Original) (bad : Runner unsolicitedRules)
    (gUniform gAt gMail bUniform bAt bMail) :
    CausalArrivals ((settledPrefix false).join good gUniform gAt gMail)
      ((settledPrefix true).join bad bUniform bAt bMail) (workerInput false) (workerInput true) := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  · intro n id input _
    by_cases ready : n = 8
    · subst n; cases input
    · exact (sameArrivalAwayFromReady n ready).symm
  · intro n id input cause
    by_cases ready : n = 8
    · subst n
      have same : workerId = id := by exact Input.ready.inj (Option.some.inj input)
      subst id
      obtain ⟨m, early, k, sent⟩ := cause
      exact (noOriginalWorkerSend good gUniform gAt gMail m early k sent).elim
    · exact sameArrivalAwayFromReady n ready
  · intro n req input _
    by_cases ready : n = 8
    · subst n; cases input
    · exact (sameArrivalAwayFromReady n ready).symm
  · intro n req input _
    by_cases ready : n = 8
    · subst n; cases input
    · exact sameArrivalAwayFromReady n ready
  · intro n stop input _
    by_cases ready : n = 8
    · subst n; cases input
    · exact (sameArrivalAwayFromReady n ready).symm
  · intro n stop input _
    by_cases ready : n = 8
    · subst n; cases input
    · exact sameArrivalAwayFromReady n ready
  · intro n duty id input _
    by_cases ready : n = 8
    · subst n; cases input
    · exact (sameArrivalAwayFromReady n ready).symm
  · intro n duty id input _
    by_cases ready : n = 8
    · subst n; cases input
    · exact sameArrivalAwayFromReady n ready

private noncomputable def workerPolicy (faulty : Bool) : Policy (workerRules faulty) Nat Unit := by
  cases faulty
  · exact Settled.policy (settledWorkerQuiet false) .original (settledEmpty false) rfl
  · exact Settled.policy (settledWorkerQuiet true) .unsolicited (settledEmpty true) rfl

private theorem workerReleaseCarry (faulty : Bool) : (settledPrefix faulty).ReleaseCarry := by
  intro n early episode active _
  cases faulty <;> worker_samples n <;> first | cases active | omega

private theorem workerBoots {faulty : Bool} (tail : Runner (workerRules faulty)) (uniform atCut mail) :
    Boots ((settledPrefix faulty).join tail uniform atCut mail) := by
  have entry := ((settledPrefix faulty).joinBefore tail uniform atCut mail).1 0 (by decide)
  unfold Boots
  rw [entry.1, entry.2]
  cases faulty <;> refine ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩ <;>
    (intro _ impossible; cases impossible)

def ControlTrigger {rules : Rules} (r : Runner rules) : Prop :=
  (timed (r.state 6)).current key ∧ (fleet (r.state 6)).hasAdmittedSlot key ∧
    (world (r.state 6)).daemon.attempts workerId = none ∧
    ∀ req work, req.runEpoch = key.epoch →
      (world (r.state 6)).dispatch.work key.issue req = some work → work.worker ≠ workerId

private theorem workerTrigger {faulty : Bool} (tail : Runner (workerRules faulty)) (uniform atCut mail) :
    ControlTrigger ((settledPrefix faulty).join tail uniform atCut mail) := by
  unfold ControlTrigger
  rw [((settledPrefix faulty).joinBefore tail uniform atCut mail).1 6 (by decide) |>.1]
  cases faulty <;> exact ⟨⟨working, rfl, rfl, Or.inl rfl⟩,
    ⟨grant, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩, rfl,
    (fun _ _ _ missing => by cases missing)⟩

private theorem workerOutcomes (good : Runner Original) (bad : Runner unsolicitedRules)
    (gUniform gAt gMail bUniform bAt bMail) :
    let g := (settledPrefix false).join good gUniform gAt gMail
    let b := (settledPrefix true).join bad bUniform bAt bMail
    ¬ Seen g 6 (.worker key workerId) ∧
    Seen b 6 (.worker key workerId) ∧
    (world (b.state 10)).daemon.attempts workerId = some ⟨key, .worker, .running⟩ ∧
    ¬ WorkerRequested b := by
  intro g b
  have eGood := ((settledPrefix false).joinBefore good gUniform gAt gMail).2 6 (by decide)
  have eBad := ((settledPrefix true).joinBefore bad bUniform bAt bMail).2 6 (by decide)
  have xBad := ((settledPrefix true).joinBefore bad bUniform bAt bMail).1 10 (by decide)
  have seen : Seen b 6 (.worker key workerId) := (congrArg timedEvent eBad.2.1).trans rfl
  refine ⟨?_, seen, ?_, ?_⟩
  · unfold Seen
    rw [eGood.2.1]
    intro impossible
    cases impossible
  · rw [xBad.1]
    rfl
  · intro property
    obtain ⟨req, work, found, _, _⟩ := property 6 key workerId (Or.inl seen)
    rw [((settledPrefix true).joinBefore bad bUniform bAt bMail).1 6 (by decide) |>.1] at found
    cases found

private theorem clockAtOwnTime (s : RuleRunner.State) : Settled.atClock s s.fleet.now = s := by
  cases s
  expose_names
  cases fleet
  rfl

private theorem workerViewStarts (faulty : Bool) :
    ((workerPolicy faulty).view 0).state = (settledPrefix faulty).state 21 := by
  have stable := clockAtOwnTime (settled faulty)
  cases faulty <;> exact stable

private theorem workerTailStarts {faulty : Bool} {tail : Runner (workerRules faulty)} {states : Nat → Nat}
    {choices : Nat → Unit} (start : states 0 = 0) (follows : (workerPolicy faulty).Follows tail states choices) :
    tail.state 0 = (settledPrefix faulty).state 21 := by
  exact (follows.2 0).1.trans
    ((congrArg (fun n => ((workerPolicy faulty).view n).state) start).trans (workerViewStarts faulty))

private theorem workerTailLabels {faulty : Bool} {tail : Runner (workerRules faulty)}
    {states : Nat → Nat} {choices : Nat → Unit} (follows : (workerPolicy faulty).Follows tail states choices) :
    ∀ n, tail.owner n = .daemon ∧ tail.event n = .fleet .tick ∧ tail.senderEvent n = none := by
  intro n
  obtain ⟨_, _, actor, event, mail, _⟩ := follows.2 n
  cases faulty <;> exact ⟨actor, event, mail⟩

private theorem joinedWorkerStates (a : Runner Original) (b : Runner unsolicitedRules)
    (aUniform aAt aMail bUniform bAt bMail) :
    let good := (settledPrefix false).join a aUniform aAt aMail
    let bad := (settledPrefix true).join b bUniform bAt bMail
    ∀ m ≤ 6, good.state m = bad.state m ∧ good.sender m = bad.sender m := by
  intro good bad m early
  have ga := ((settledPrefix false).joinBefore a aUniform aAt aMail).1 m (by omega)
  have ba := ((settledPrefix true).joinBefore b bUniform bAt bMail).1 m (by omega)
  rcases m with _ | _ | _ | _ | _ | _ | _ | later <;>
    first | exact ⟨ga.1.trans ba.1.symm, ga.2.trans ba.2.symm⟩ | omega

private theorem joinedWorkerLabels (a : Runner Original) (b : Runner unsolicitedRules)
    (aUniform aAt aMail bUniform bAt bMail) :
    let good := (settledPrefix false).join a aUniform aAt aMail
    let bad := (settledPrefix true).join b bUniform bAt bMail
    ∀ m < 6, good.owner m = bad.owner m ∧ good.event m = bad.event m ∧ good.senderEvent m = bad.senderEvent m := by
  intro good bad m early
  have ga := ((settledPrefix false).joinBefore a aUniform aAt aMail).2 m (by omega)
  have ba := ((settledPrefix true).joinBefore b bUniform bAt bMail).2 m (by omega)
  rcases m with _ | _ | _ | _ | _ | _ | later <;>
    first | exact ⟨ga.1.trans ba.1.symm, ga.2.1.trans ba.2.1.symm, ga.2.2.trans ba.2.2.symm⟩ | omega

/-- The matched counterexample has a real first turn, but no authored
request. The unchanged original progress theorem is a separate dependency. -/
theorem workerMatchedRuns :
    ∃ (good : Runner Original) (bad : Runner unsolicitedRules),
      Boots good ∧ Boots bad ∧ CausalInputs good (workerInput false) ∧ CausalInputs bad (workerInput true) ∧
      bad.originalUntil = 0 ∧ MatchedArrivals (workerInput false) (workerInput true) 6 false ∧
      CausalArrivals good bad (workerInput false) (workerInput true) ∧
      (∀ m ≤ 6, good.state m = bad.state m ∧ good.sender m = bad.sender m) ∧
      (∀ m < 6, good.owner m = bad.owner m ∧ good.event m = bad.event m ∧ good.senderEvent m = bad.senderEvent m) ∧
      Temporal good ∧ Temporal bad ∧ ControlTrigger good ∧ ControlTrigger bad ∧
      ¬ Seen good 6 (.worker key workerId) ∧ Seen bad 6 (.worker key workerId) ∧
      (world (bad.state 10)).daemon.attempts workerId = some ⟨key, .worker, .running⟩ ∧ ¬ WorkerRequested bad := by
  obtain ⟨a, b, _, _, start, aRuns, bRuns, aFair, bFair⟩ :=
    Policy.pairedFairRun (workerPolicy false) (workerPolicy true) rfl 0
  have aAt := workerTailStarts start aRuns
  have bAt := workerTailStarts start bRuns
  have aMail : a.sender 0 = (settledPrefix false).sender 21 := (aRuns.2 0).2.1
  have bMail : b.sender 0 = (settledPrefix true).sender 21 := (bRuns.2 0).2.1
  have aMoves := workerTailLabels aRuns
  have bMoves := workerTailLabels bRuns
  let good := (settledPrefix false).join a aRuns.1 aAt aMail
  let bad := (settledPrefix true).join b bRuns.1 bAt bMail
  refine ⟨good, bad, workerBoots a aRuns.1 aAt aMail, workerBoots b bRuns.1 bAt bMail,
    workerInputsFit a aRuns.1 aAt aMail aMoves, workerInputsFit b bRuns.1 bAt bMail bMoves,
    rfl, workerArrivalsMatch, workerCausalComparison a b aRuns.1 aAt aMail bRuns.1 bAt bMail,
    joinedWorkerStates a b aRuns.1 aAt aMail bRuns.1 bAt bMail,
    joinedWorkerLabels a b aRuns.1 aAt aMail bRuns.1 bAt bMail,
    (settledPrefix false).temporalJoin a aRuns.1 aAt aMail (workerReleaseCarry false) aFair,
    (settledPrefix true).temporalJoin b bRuns.1 bAt bMail (workerReleaseCarry true) bFair,
    workerTrigger a aRuns.1 aAt aMail, workerTrigger b bRuns.1 bAt bMail,
    workerOutcomes a b aRuns.1 aAt aMail bRuns.1 bAt bMail⟩

#print axioms workerMatchedRuns

#print axioms workerShutdown

end Engine.V7.Proofs.R12b.WorkerTrace
