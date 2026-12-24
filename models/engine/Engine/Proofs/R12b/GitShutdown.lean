import Engine.NativeDrainControls
import Engine.Contracts

noncomputable section

namespace Engine.V7.Proofs.R12b.GitTrace

open Engine.V6 Contracts TimedFleet
open RuleRunner (grantLaunchState)
open RuleRunner (RequestRef ReplyPayload SenderState SenderStep)

def baseZero : OpaqueMerge.State := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
def baseMoved : OpaqueMerge.State := { baseZero with base := ⟨⟨1⟩, ⟨1⟩⟩ }
def sent : RuleRunner.State := grantLaunchState baseZero 6

def startKey : EscalationKey := ⟨0, 0⟩
def activeIssue : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
def stoppedIssue : Issue := activeIssue.withStop startKey (.person 0)
def stopRequest : TerminalRequest := .stop startKey (.person 0) 0 3
def stopReceipt : StopReceipt := ⟨startKey, .person 0, 1⟩

private def capture (s : RuleRunner.State) (event : TimedFleet.Event) (f : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := f, native := s.native.captureFleet s.fleet event f }

private def submitLabel : TimedFleet.Event := .base (.terminal (.submit 4))
private def answerLabel : TimedFleet.Event := .base (.terminal (.answer 4))
private def releaseLabel : TimedFleet.Event := .base (.admission (.release 3))

private def submittedFleet : TimedFleet.State :=
  { sent.fleet with fleet := { sent.fleet.fleet with
    finalRequests := put sent.fleet.fleet.finalRequests 4 (some stopRequest) } }

def submitted : RuleRunner.State := capture sent submitLabel submittedFleet

private def stoppedWorld : World := (world submitted).stopFamily startKey activeIssue (.person 0)
private def stoppedFleet : TimedFleet.State :=
  { submitted.fleet with fleet := { submitted.fleet.fleet with
    engine := { submitted.fleet.fleet.engine with world := stoppedWorld }
    finalReplies := put submitted.fleet.fleet.finalReplies 4 (some .committed) } }

def stopped : RuleRunner.State := capture submitted answerLabel stoppedFleet

def buffered : RuleRunner.State := { stopped with native := stopped.native.ingest stopped.fleet.now (.stopFeed stopReceipt) }

def retired : RuleRunner.State := { buffered with
  fleet := NativeTiming.applyStop buffered.fleet stopReceipt
  native := { buffered.native with pendingInput := none } }

private def releasedFleet : TimedFleet.State := { retired.fleet with fleet := { retired.fleet.fleet with
  engine := { retired.fleet.fleet.engine with world := {
    (world retired) with daemon := { (world retired).daemon with slots := [] } } }
  occupied := [] } }

def settled : RuleRunner.State := capture retired releaseLabel releasedFleet

private theorem submitDrain : Original.permitsDrainFleet sent submitLabel submittedFleet := by
  refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect captured
    cases kind <;> try cases captured
    change (if decide (4 = id ∧ (fleet sent).finalRequests id = none) &&
        (submittedFleet.fleet.finalRequests id).any (fun req => decide (req.key.issue = i)) then
      _ else none) = some effect at captured
    by_cases atId : id = 4
    · subst id
      by_cases atIssue : i = 0
      · subst i
        have exactEffect : (⟨4, .terminalRequest, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect :=
          Option.some.inj captured
        subst effect
        exact ⟨rfl, rfl, activeIssue, rfl, ⟨by decide, rfl, rfl, rfl, rfl⟩⟩
      · change (if decide (0 = i) then _ else none) = some effect at captured
        simp [Ne.symm atIssue] at captured
    · simp [Ne.symm atId] at captured
  · rintro i ⟨kind, id⟩ committed
    cases kind <;> cases committed

private theorem worldStopModes (i : IssueId) (x : Issue)
    (found : (world submitted).dispatch.issues i = some x) :
    ∃ y, stoppedWorld.dispatch.issues i = some y ∧ y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless := by
  by_cases same : i = 0
  · subst i
    have issue : some activeIssue = some x := found
    cases Option.some.inj issue
    exact ⟨stoppedIssue, rfl, rfl, rfl⟩
  · change put (put (fun _ : IssueId => none) 0 (some _)) 0 (some activeIssue) i = some x at found
    simp [put, same] at found

private theorem answerDrain : Original.permitsDrainFleet submitted answerLabel stoppedFleet := by
  refine ⟨worldStopModes, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect captured
    cases kind <;> cases captured
  · rintro i ⟨kind, id⟩ recorded
    cases kind <;> try cases recorded
    by_cases atId : id = 4
    · subst id
      have same : i = 0 := by
        change decide (0 = i) = true at recorded
        simpa [eq_comm] using recorded
      subst i
      refine ⟨?_, fun _ => rfl⟩
      intro effect found
      have exactEffect : (⟨4, .terminalRequest, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect :=
        Option.some.inj found
      subst effect
      exact ⟨activeIssue, rfl, Or.inl ⟨by decide, rfl, rfl, rfl, rfl⟩, rfl, rfl, trivial⟩
    · simp [NativeDrain.captureCommit, answerLabel, Ne.symm atId] at recorded

private theorem releaseDrain : Original.permitsDrainFleet retired releaseLabel releasedFleet := by
  refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect captured
    cases kind <;> cases captured
  · rintro i ⟨kind, id⟩ recorded
    cases kind <;> cases recorded

private theorem lift {s : RuleRunner.State} {p e f}
    (edge : TimedFleet.Step s.fleet p e f) (gap : s.gap = none) (attachment : s.modeIssue = none)
    (allows : Original.permitsFleetEvent s e) (parent : Original.parent.keeps e)
    (native : Original.permitsNativeFleet s e f) (drain : Original.permitsDrainFleet s e f) :
    RuleRunner.Step Original s p (.fleet e) (capture s e f) :=
  .fleet _ (.native edge) (by intro i h; rw [attachment] at h; cases h) gap allows parent native drain

theorem submitStop : RuleRunner.Step Original sent .agent (.fleet submitLabel) submitted := by
  have authorized : stopRequest.submittable (world sent) :=
    ⟨activeIssue, rfl, rfl, rfl, rfl, (by intro _ h; cases h)⟩
  have edge : TimedFleet.Step sent.fleet .agent submitLabel submittedFleet :=
    .base sent.fleet .agent (.terminal (.submit 4)) _
      (.terminal sent.fleet.fleet .agent (.submit 4) _
        (.submit sent.fleet.fleet.terminal 4 stopRequest rfl authorized) trivial) trivial trivial
  exact lift edge rfl rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ submitDrain

theorem answerStop : RuleRunner.Step Original submitted .dispatch (.fleet answerLabel) stopped := by
  have accepted : TerminalCommit stopRequest (world submitted) stoppedWorld :=
    .stop _ startKey (.person 0) 0 3 activeIssue rfl rfl (Or.inl rfl) rfl rfl
      (by intro a impossible; cases impossible)
  have edge : TimedFleet.Step submitted.fleet .dispatch answerLabel stoppedFleet :=
    .base submitted.fleet .dispatch (.terminal (.answer 4)) _
      (.terminal submitted.fleet.fleet .dispatch (.answer 4) _
        (.accept submitted.fleet.fleet.terminal 4 stopRequest _ rfl rfl accepted) trivial) trivial trivial
  exact lift edge rfl rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ answerDrain

theorem intakeStop : RuleRunner.Step Original stopped .daemon (.ingress (.stopFeed stopReceipt)) buffered :=
  .ingress _ _ rfl

theorem applyStop : RuleRunner.Step Original buffered .daemon (.applyStop stopReceipt) retired :=
  .applyStop _ _ rfl

theorem releaseSlot : RuleRunner.Step Original retired .daemon (.fleet releaseLabel) settled := by
  let reservation : Admission.Reservation := ⟨3, startKey, ⟨1, 0⟩, .needsGrant⟩
  have edge : TimedFleet.Step retired.fleet .daemon releaseLabel releasedFleet :=
    .base _ _ _ _ (.admission _ _ _ _ (.release _ reservation (List.mem_cons_self ..)
      (Or.inr ⟨stoppedIssue, rfl, Or.inl (by decide)⟩)) trivial trivial) trivial trivial
  exact lift edge rfl rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ releaseDrain

theorem settledAttempt (id : SessionId) :
    (world settled).daemon.attempts id = if id = 3 then some ⟨startKey, .architect, .ended⟩ else none := by
  by_cases same : id = 3
  · subst id
    rfl
  · have absent : (world buffered).daemon.attempts id = none := by
      change put (fun _ : SessionId => none) 3 (some (⟨startKey, .architect, .pending⟩ : Attempt)) id = none
      simp [put, same]
    rw [ite_eq_right same]
    change ((world buffered).daemon.attempts id).map _ = none
    simp [absent]

theorem settledIssue (id : IssueId) :
    (world settled).dispatch.issues id = if id = 0 then some stoppedIssue else none := by
  by_cases same : id = 0
  · subst id
    rfl
  · have absent : (world submitted).dispatch.issues id = none := by
      change put (put (fun _ : IssueId => none) 0 (some _)) 0 (some activeIssue) id = none
      simp [put, same]
    change stoppedWorld.dispatch.issues id = _
    have noParent : (world submitted).dispatch.parents id = none := by
      change put (fun _ : IssueId => none) 0 none id = none
      simp [put]
    simp [stoppedWorld, World.stopFamily, World.stopDescendant, put, startKey, same, absent, noParent]

theorem settledDrainRunning (issue : IssueId) :
    (settled.native.drain.ledger settled.fleet issue).process = .running := by
  have noControl : settled.native.drain.control issue = none := rfl
  cases found : (NativeDrain.world settled.fleet).dispatch.issues issue <;>
    simp [NativeDrain.State.ledger, noControl, found]

#print axioms settledDrainRunning

def grantRef : RequestRef := .grant 3
def terminalRef : RequestRef := .terminal 4
private def grantPayload : ReplyPayload := .grant (.committed ⟨0, 2⟩)
private def terminalPayload : ReplyPayload := .terminal .committed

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

def grantOffered := offer {} grantRef
def grantArrived := arrive grantOffered grantRef
def grantReceived := receive grantArrived grantRef grantPayload
def terminalOffered := offer grantReceived terminalRef
def terminalArrived := arrive terminalOffered terminalRef
def settledSender := receive terminalArrived terminalRef terminalPayload

theorem grantOfferStep : SenderStep settled {} .dispatch (.offer grantRef) grantOffered :=
  .offer (s := settled) {} grantRef (by intro _ h; cases h) (by intro h; cases h) (by intro h; cases h) rfl rfl
theorem grantArriveStep : SenderStep settled grantOffered .daemon (.arrive grantRef) grantArrived :=
  .arrive (s := settled) grantOffered grantRef (by intro _ h; cases h) rfl rfl rfl
theorem grantReceiveStep : SenderStep settled grantArrived .daemon (.receive grantRef) grantReceived :=
  .receive (s := settled) grantArrived grantRef grantPayload
    (by intro _ h; cases h) (by intro h; cases h) rfl rfl rfl rfl
theorem terminalOfferStep : SenderStep settled grantReceived .dispatch (.offer terminalRef) terminalOffered :=
  .offer (s := settled) grantReceived terminalRef
    (by intro _ h; cases h) (by intro h; cases h) (by intro h; cases h) rfl rfl
theorem terminalArriveStep : SenderStep settled terminalOffered .agent (.arrive terminalRef) terminalArrived :=
  .arrive (s := settled) terminalOffered terminalRef (by intro _ h; cases h) rfl rfl rfl
theorem terminalReceiveStep : SenderStep settled terminalArrived .agent (.receive terminalRef) settledSender :=
  .receive (s := settled) terminalArrived terminalRef terminalPayload
    (by intro _ h; cases h) (by intro h; cases h) rfl rfl rfl rfl

#print axioms settledAttempt
#print axioms settledIssue
#print axioms submitStop
#print axioms answerStop
#print axioms intakeStop
#print axioms applyStop
#print axioms releaseSlot
#print axioms grantOfferStep
#print axioms grantArriveStep
#print axioms grantReceiveStep
#print axioms terminalOfferStep
#print axioms terminalArriveStep
#print axioms terminalReceiveStep

end Engine.V7.Proofs.R12b.GitTrace
