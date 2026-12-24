import Engine.NativeDrainControls
import Engine.Proofs.R12b.WorkerRequest
import Engine.Proofs.FairContinuation.All

noncomputable section

namespace Engine.V7.Proofs.R12b.WorkerTrace

open Engine.V6 Contracts TimedFleet

private def merge : OpaqueMerge.State := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
private def sent : RuleRunner.State := RuleRunner.grantLaunchState merge 6

private def startKey : EscalationKey := ⟨0, 0⟩
private def activeIssue : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }

def unsolicitedRules : Rules := { fleet := .startsUnrequestedWorker }

def workerId : SessionId := 9

def workerTicket : StartClock := ⟨startKey, .worker, 1⟩

private def reservation : Admission.Reservation := ⟨3, startKey, ⟨1, 0⟩, .needsGrant⟩

private theorem admitted : (fleet sent).hasAdmittedSlot startKey :=
  ⟨reservation, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩

private def staged : TimedFleet.State := {
  sent.fleet with
  starts := put sent.fleet.starts workerId (some workerTicket)
  fleet := { sent.fleet.fleet with engine := { sent.fleet.fleet.engine with world := {
    (world sent) with daemon := { (world sent).daemon with
      attempts := put (world sent).daemon.attempts workerId (some ⟨startKey, .worker, .pending⟩) } } } } }

private theorem workerMove : Audit.MoveWith .startsUnrequestedWorker
    sent.fleet .daemon (.worker startKey workerId) staged :=
  .startsUnrequestedWorker _ _ _ activeIssue rfl rfl rfl (Or.inl rfl) (List.mem_cons_self ..) admitted
    ⟨0, rfl⟩ rfl rfl rfl

private theorem noRequest (req : V3.RequestKey) : (world sent).dispatch.work startKey.issue req = none := rfl

private theorem capturesStage : unsolicitedRules.permitsDrainFleet sent (.worker startKey workerId) staged := by
  refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect captured
    cases kind <;> try cases captured
    change (if decide (9 = id ∧ 0 = i ∧ sent.fleet.starts id = none) &&
        (staged.starts id).any (fun ticket => decide (ticket.key = startKey)) then
      _ else none) = some effect at captured
    by_cases addressId : id = 9
    · subst id
      by_cases affectedIssue : i = 0
      · subst i
        have exactEffect : (⟨9, .start, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect :=
          Option.some.inj captured
        subst effect
        exact ⟨rfl, rfl, activeIssue, rfl, ⟨by decide, rfl, rfl, rfl, rfl⟩⟩
      · simp [Ne.symm affectedIssue] at captured
    · simp [Ne.symm addressId] at captured
  · rintro i ⟨kind, id⟩ committed
    cases kind <;> cases committed

def workerStaged : RuleRunner.State := {
  sent with
  fleet := staged
  native := sent.native.captureFleet sent.fleet (.worker startKey workerId) staged }

theorem unauthorizedNativeStage :
    RuleRunner.Step unsolicitedRules sent .daemon (.fleet (.worker startKey workerId)) workerStaged :=
  .fleet _ workerMove (by intro _ attached; cases attached) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial, unsolicitedRules.permitsEpochZero _ _ rfl,
      Or.inl ⟨activeIssue, rfl, rfl, rfl, rfl, rfl⟩, Or.inr rfl⟩ capturesStage

#print axioms unauthorizedNativeStage

private def workerSentWorld : World := {
  (world workerStaged) with
  daemon := { (world workerStaged).daemon with
    runtimeOutbox := put (world workerStaged).daemon.runtimeOutbox workerId (some startKey) } }

private def sentWorkerFleet : TimedFleet.State := {
  staged with
  sent := put staged.sent workerId (some ())
  fleet := { staged.fleet with engine := { staged.fleet.engine with world := workerSentWorld } } }

private theorem workerSend : TimedFleet.Step staged .daemon (.send workerId) sentWorkerFleet :=
  .send _ _ workerTicket _ ⟨rfl, rfl, rfl⟩ (.engine _ _ _ _ (.engine _ _ _ _
    (.sendStart _ workerId ⟨startKey, .worker, .pending⟩ activeIssue rfl rfl rfl rfl) rfl) trivial ⟨0, rfl⟩)

private theorem capturesSend : unsolicitedRules.permitsDrainFleet workerStaged (.send workerId) sentWorkerFleet := by
  refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect queued
    cases kind <;> try cases queued
    by_cases atId : id = 9
    · subst id
      by_cases atIssue : i = 0
      · subst i
        have exactEffect : (⟨9, .executionGrant, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect :=
          Option.some.inj queued
        subst effect
        exact ⟨rfl, rfl, activeIssue, rfl, ⟨by decide, rfl, rfl, rfl, rfl⟩⟩
      · have pending : (NativeDrain.world workerStaged.fleet).daemon.attempts 9 =
            some ⟨startKey, .worker, .pending⟩ := rfl
        simp only [NativeDrain.captureQueue, workerId, pending] at queued
        cases old : (workerStaged.native.drain.rows i).effects (.start, 9) <;>
          simp [old, startKey, Ne.symm atIssue] at queued
    · simp [NativeDrain.captureQueue, workerId, atId] at queued
  · rintro i ⟨kind, id⟩ recorded
    cases kind <;> try cases recorded
    have atId : id = 9 := by
      by_cases same : id = 9
      · exact same
      · simp [NativeDrain.captureCommit, workerId, Ne.symm same] at recorded
    subst id
    have atIssue : i = 0 := by
      change decide (0 = i ∧ some startKey = some startKey) = true at recorded
      simpa [eq_comm] using recorded
    subst i
    refine ⟨?_, fun _ => rfl⟩
    intro effect found
    have exactEffect : (⟨9, .start, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect :=
      Option.some.inj found
    subst effect
    exact ⟨activeIssue, rfl, Or.inl ⟨by decide, rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩

def workerSent : RuleRunner.State := {
  workerStaged with
  fleet := sentWorkerFleet
  native := workerStaged.native.captureFleet staged (.send workerId) sentWorkerFleet }

theorem unauthorizedNativeSend :
    RuleRunner.Step unsolicitedRules workerStaged .daemon (.fleet (.send workerId)) workerSent := by
  have authorized : unsolicitedRules.permitsNativeFleet workerStaged (.send workerId) sentWorkerFleet := by
    refine ⟨trivial, trivial, ?_⟩
    intro attempt found
    have same : (⟨startKey, .worker, .pending⟩ : Attempt) = attempt := Option.some.inj found
    subst attempt
    exact ⟨Or.inl ⟨activeIssue, rfl, rfl, Or.inl rfl⟩, unsolicitedRules.permitsEpochZero _ _ rfl⟩
  exact .fleet _ (.native workerSend) (by intro _ attached; cases attached) rfl (Or.inl rfl) (Or.inl rfl)
    authorized capturesSend

#print axioms unauthorizedNativeSend

def workerBuffered : RuleRunner.State := {
  workerSent with native := workerSent.native.ingest workerSent.fleet.now (.ready workerId) }

theorem unauthorizedNativeReady :
    RuleRunner.Step unsolicitedRules workerSent .daemon (.ingress (.ready workerId)) workerBuffered :=
  .ingress _ _ rfl

private def readyWorld : World := { workerSentWorld with
  daemon := { workerSentWorld.daemon with
    attempts := put workerSentWorld.daemon.attempts workerId (some ⟨startKey, .worker, .running⟩) } }

private def readyFleet := NativeTiming.acceptReady workerBuffered.fleet workerId workerTicket readyWorld

private theorem capturesReady :
    unsolicitedRules.permitsDrainFleet workerBuffered (.connected workerId) readyFleet := by
  refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect captured
    cases kind <;> cases captured
  · rintro i ⟨kind, id⟩ recorded
    cases kind <;> try cases recorded
    have atId : id = 9 := by
      by_cases same : id = 9
      · exact same
      · simp [NativeDrain.captureCommit, workerId, Ne.symm same] at recorded
    subst id
    have atIssue : i = 0 := by
      change decide (0 = i ∧ some (⟨startKey, .worker, .running⟩ : Attempt) =
        some ⟨startKey, .worker, .running⟩) = true at recorded
      simpa [eq_comm] using recorded
    subst i
    refine ⟨?_, fun _ => rfl⟩
    intro effect found
    have exactEffect : (⟨9, .executionGrant, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect :=
      Option.some.inj found
    subst effect
    exact ⟨activeIssue, rfl, Or.inl ⟨by decide, rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩

def workerRunning : RuleRunner.State := {
  workerBuffered with
  fleet := readyFleet
  native := { workerBuffered.native.captureFleet workerBuffered.fleet (.connected workerId) readyFleet with
    pendingInput := none } }

theorem unauthorizedNativeTurn :
    RuleRunner.Step unsolicitedRules workerBuffered .daemon (.acceptReady workerId) workerRunning ∧
      (world workerRunning).daemon.attempts workerId = some ⟨startKey, .worker, .running⟩ := by
  have current : unsolicitedRules.authorizesReady workerBuffered workerTicket :=
    ⟨Or.inl ⟨activeIssue, rfl, rfl, Or.inl rfl⟩, Or.inr (unsolicitedRules.permitsEpochZero _ _ rfl)⟩
  have receives : Move workerSentWorld .daemon (.receiveRunning workerId) readyWorld :=
    .receiveRunning _ _ ⟨startKey, .worker, .pending⟩ activeIssue rfl rfl rfl rfl rfl
  exact ⟨.acceptReady _ _ _ _ rfl ⟨rfl, rfl, rfl⟩ rfl current (by decide) receives
    (by intro _ attached; cases attached) capturesReady, rfl⟩

#print axioms unauthorizedNativeReady
#print axioms unauthorizedNativeTurn

/-- The unauthorized intent is a real pending worker and the ordinary send
transition addresses the same attempt. -/
theorem workerFaultReachesSend :
    ∃ t, TimedFleet.Step workerStaged.fleet .daemon (.send workerId) t ∧
      t.sent workerId = some () ∧ t.fleet.engine.world.daemon.runtimeOutbox workerId = some startKey :=
  ⟨sentWorkerFleet, workerSend, rfl, rfl⟩

#print axioms workerFaultReachesSend

/-- After a real admission grant, the fault alone can stage worker 9. The
original relation requires a committed request even though the slot is already
admitted. -/
theorem workerFaultFork :
    sent.native.limits.isSome = true ∧ sent.fleet.current startKey ∧
    (fleet sent).hasAdmittedSlot startKey ∧ (world sent).daemon.attempts workerId = none ∧
    (∀ req, (world sent).dispatch.work startKey.issue req = none) ∧
    (∀ t, ¬ TimedFleet.Step sent.fleet .daemon (.worker startKey workerId) t) ∧
    ∃ t, Audit.MoveWith .startsUnrequestedWorker sent.fleet .daemon (.worker startKey workerId) t ∧
      t.pending workerId workerTicket := by
  refine ⟨rfl, ⟨activeIssue, rfl, rfl, Or.inl rfl⟩, admitted, rfl, noRequest, ?_, staged, workerMove,
    rfl, rfl, rfl⟩
  intro t move
  obtain ⟨req, work, found, _, _⟩ := Audit.workerIntentUsesRequestedWork move
  rw [noRequest req] at found
  cases found

#print axioms workerFaultFork

def workerRules (faulty : Bool) : Rules := if faulty then unsolicitedRules else Original

private theorem preservesWorkerLaunchFleet {s t : RuleRunner.State} {p e}
    (original : RuleRunner.Step Original s p (.fleet e) t)
    (native : unsolicitedRules.permitsNativeFleet s e t.fleet) :
    RuleRunner.Step unsolicitedRules s p (.fleet e) t := by
  cases original with
  | fleet step mode gap permit parent _ drain =>
    exact .fleet _ (.native (Audit.originalStep step)) mode gap permit parent native drain
  | admission step mode gap permit parent _ drain =>
    exact .admission _ step mode gap permit parent native drain
  | parent step mode gap permit _ drain =>
    exact .parent _ step mode gap permit native drain
  | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

private theorem preservesWorkerLaunchVerdict {s t : RuleRunner.State} {p q}
    (original : RuleRunner.Step Original s p (.eligibility q) t) :
    RuleRunner.Step unsolicitedRules s p (.eligibility q) t := by
  cases original
  exact .eligibility _ _ (by assumption) (.native (Audit.originalStep (by assumption)))
    (by assumption) (by assumption) (by assumption) (by assumption)

private theorem mutantBoot (n : Nat) (bound : n < 6) :
    RuleRunner.Step unsolicitedRules (RuleRunner.grantLaunchState merge n) (RuleRunner.grantLaunchOwner n)
      (RuleRunner.grantLaunchEvent n) (RuleRunner.grantLaunchState merge (n + 1)) := by
  have actual := RuleRunner.grantLaunchStep merge n bound
  rcases n with _ | _ | _ | _ | _ | _ | later
  · exact preservesWorkerLaunchFleet actual ⟨trivial, trivial⟩
  · exact preservesWorkerLaunchVerdict actual
  · exact preservesWorkerLaunchFleet actual ⟨trivial, trivial⟩
  · exact preservesWorkerLaunchFleet actual ⟨trivial, trivial⟩
  · exact preservesWorkerLaunchFleet actual ⟨trivial, trivial, unsolicitedRules.permitsEpochZero _ _ rfl,
      Or.inl ⟨activeIssue, rfl, rfl, rfl, rfl, rfl⟩, fun _ _ _ absent => by cases absent⟩
  · apply preservesWorkerLaunchFleet actual
    refine ⟨trivial, trivial, ?_⟩
    intro a found
    have actual : (⟨startKey, .architect, .pending⟩ : Attempt) = a := Option.some.inj found
    subst a
    exact ⟨Or.inl ⟨activeIssue, rfl, rfl, Or.inl rfl⟩, unsolicitedRules.permitsEpochZero _ _ rfl⟩
  · omega

def rebootLabel : TimedFleet.Event := .base (.engine (.engine .reboot))
private def reboot (s : RuleRunner.State) : RuleRunner.State :=
  let f := s.fleet.afterBase (.engine (.engine .reboot)) s.fleet.fleet
  { s with fleet := f, native := s.native.captureFleet s.fleet rebootLabel f }

private theorem rebootStep (s : RuleRunner.State) (mode : s.modeIssue = none) (gap : s.gap = none)
    (quiet : s.native.pendingInput = none) (configured : s.native.limits = some {}) :
    RuleRunner.Step Original s .daemon (.fleet rebootLabel) (reboot s) := by
  let f := (reboot s).fleet
  have edge : TimedFleet.Step s.fleet .daemon rebootLabel f :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.reboot _) rfl) trivial trivial) trivial trivial
  have sampled : Original.permitsNativeFleet s rebootLabel f := by
    simp [RuleRunner.Rules.permitsNativeFleet, RuleRunner.Rules.allowsNormal, configured, quiet, rebootLabel]
  have drain : Original.permitsDrainFleet s rebootLabel f := by
    simp only [RuleRunner.Rules.permitsDrainFleet, configured]
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ captured; cases kind <;> cases captured
    · rintro _ ⟨kind, _⟩ captured; cases kind <;> cases captured
  exact .fleet _ (.native edge) (by intro _ h; rw [mode] at h; cases h) gap trivial (Or.inl rfl) sampled drain

private def quietHistory : Nat → RuleRunner.State
  | 0 => sent
  | n + 1 => reboot (quietHistory n)

private def samples (faulty : Bool) : Nat → RuleRunner.State
  | 0 => RuleRunner.grantLaunchState merge 0
  | 1 => RuleRunner.grantLaunchState merge 1
  | 2 => RuleRunner.grantLaunchState merge 2
  | 3 => RuleRunner.grantLaunchState merge 3
  | 4 => RuleRunner.grantLaunchState merge 4
  | 5 => RuleRunner.grantLaunchState merge 5
  | 6 => sent
  | 7 => if faulty then workerStaged else quietHistory 1
  | 8 => if faulty then workerSent else quietHistory 2
  | 9 => if faulty then workerBuffered else quietHistory 3
  | _ => if faulty then workerRunning else quietHistory 4

def labels (faulty : Bool) : Nat → RuleRunner.Event
  | 0 => RuleRunner.grantLaunchEvent 0
  | 1 => RuleRunner.grantLaunchEvent 1
  | 2 => RuleRunner.grantLaunchEvent 2
  | 3 => RuleRunner.grantLaunchEvent 3
  | 4 => RuleRunner.grantLaunchEvent 4
  | 5 => RuleRunner.grantLaunchEvent 5
  | 6 => if faulty then .fleet (.worker startKey workerId) else .fleet rebootLabel
  | 7 => if faulty then .fleet (.send workerId) else .fleet rebootLabel
  | 8 => if faulty then .ingress (.ready workerId) else .fleet rebootLabel
  | _ => if faulty then .acceptReady workerId else .fleet rebootLabel

def owners : Nat → Part
  | 0 | 1 | 3 => .dispatch
  | _ => .daemon

private theorem sampledStep (faulty : Bool) (n : Nat) (bound : n < 10) :
    RuleRunner.Step (workerRules faulty) (samples faulty n) (owners n) (labels faulty n) (samples faulty (n + 1)) := by
  have launch (i : Nat) (within : i < 6) :
      RuleRunner.Step (workerRules faulty) (RuleRunner.grantLaunchState merge i) (RuleRunner.grantLaunchOwner i)
        (RuleRunner.grantLaunchEvent i) (RuleRunner.grantLaunchState merge (i + 1)) := by
    cases faulty
    · exact RuleRunner.grantLaunchStep merge i within
    · exact mutantBoot i within
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later
  · exact launch 0 (by decide)
  · exact launch 1 (by decide)
  · exact launch 2 (by decide)
  · exact launch 3 (by decide)
  · exact launch 4 (by decide)
  · exact launch 5 (by decide)
  · cases faulty
    · exact rebootStep _ rfl rfl rfl rfl
    · exact unauthorizedNativeStage
  · cases faulty
    · exact rebootStep _ rfl rfl rfl rfl
    · exact unauthorizedNativeSend
  · cases faulty
    · exact rebootStep _ rfl rfl rfl rfl
    · exact unauthorizedNativeReady
  · cases faulty
    · exact rebootStep _ rfl rfl rfl rfl
    · exact unauthorizedNativeTurn.1
  · omega

/-- Both arms begin at configured empty boot. At sample 6 only the selected
fault can stage the unrequested worker. The same ID genuinely sends, samples
Ready, and enters its first running turn. -/
def workerPrefix (faulty : Bool) : FairContinuation.Prefix (workerRules faulty) 10 where
  state := samples faulty
  owner := owners
  event := labels faulty
  sender _ := {}
  senderEvent _ := none
  valid n bound := by
    have actual := sampledStep faulty n bound
    cases faulty <;> rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later <;> first
      | exact ⟨actual, rfl, Or.inr (Or.inl trivial)⟩
      | exact ⟨actual, rfl, Or.inr (Or.inr ⟨.ready workerId, rfl, Or.inl rfl⟩)⟩
      | omega

theorem sharedWorkerHistory (n : Nat) (before : n ≤ 6) :
    (workerPrefix false).state n = (workerPrefix true).state n ∧
      (workerPrefix false).sender n = (workerPrefix true).sender n := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | later <;> first | exact ⟨rfl, rfl⟩ | omega

#print axioms workerPrefix
#print axioms sharedWorkerHistory

theorem absentOtherAttempt (faulty : Bool) (id : SessionId) (architect : id ≠ 3) (worker : id ≠ workerId) :
    (world ((workerPrefix faulty).state 10)).daemon.attempts id = none := by
  cases faulty
  · change put (fun _ : SessionId => (none : Option Attempt)) 3
      (some ⟨startKey, .architect, .pending⟩) id = none
    simp [put, architect]
  · change put (put (put (fun _ : SessionId => (none : Option Attempt)) 3
      (some ⟨startKey, .architect, .pending⟩)) workerId (some ⟨startKey, .worker, .pending⟩))
        workerId (some ⟨startKey, .worker, .running⟩) id = none
    simp [put, architect, worker]

#print axioms absentOtherAttempt

end Engine.V7.Proofs.R12b.WorkerTrace
