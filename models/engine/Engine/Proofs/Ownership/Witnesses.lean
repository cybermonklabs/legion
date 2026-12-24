import Engine.Proofs.Ownership.Train
import Engine.NativeDrainControls
import Engine.Proofs.Ownership.Authority

namespace Engine.V7.Contracts.Ownership

open Engine.V6 TimedFleet
open RuleRunner (SenderState)

private def consRun (s : RuleRunner.State) (p : Part) (e : RuleRunner.Event) (tail : Runner Original)
    (move : RuleRunner.Step Original s p e (tail.state 0))
    (urgent : RuleRunner.NativeUrgency.permits Original s e)
    (senderAtBoot : tail.sender 0 = {}) : Runner Original where
  state
    | 0 => s
    | n + 1 => tail.state n
  owner
    | 0 => p
    | n + 1 => tail.owner n
  event
    | 0 => e
    | n + 1 => tail.event n
  sender
    | 0 => {}
    | n + 1 => tail.sender n
  senderEvent
    | 0 => none
    | n + 1 => tail.senderEvent n
  valid n := by
    cases n with
    | zero => exact ⟨move, senderAtBoot, urgent⟩
    | succ n => simpa using tail.valid n

private def tick (s : RuleRunner.State) : RuleRunner.State :=
  let t := { s.fleet with now := s.fleet.now + 1 }
  { s with fleet := t, native := s.native.captureFleet s.fleet .tick t }

private theorem tickMove (s : RuleRunner.State) (ungapped : s.gap = none)
    (unbuffered : s.native.pendingInput = none) (mode : s.keepsMode s.fleet) :
    RuleRunner.Step Original s .daemon (.fleet .tick) (tick s) := by
  refine .fleet _ (.native (.tick _)) (RuleRunner.State.keepsModeAtOfKeepsMode mode)
    ungapped trivial (.inl rfl) ?_ ?_
  · cases configured : s.native.limits <;>
      simp [RuleRunner.Rules.permitsNativeFleet, RuleRunner.Rules.allowsNormal, configured, unbuffered]
  · unfold RuleRunner.Rules.permitsDrainFleet
    split
    · trivial
    · refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
      · rintro i ⟨kind, addr⟩ effect found
        cases kind <;> cases found
      · rintro i ⟨kind, addr⟩ found
        cases kind <;> cases found

private def ticks (s : RuleRunner.State) : Nat → RuleRunner.State
  | 0 => s
  | n + 1 => tick (ticks s n)

private theorem ticksKeep (s : RuleRunner.State) (n : Nat) (empty : s.native.pendingInput = none)
    (ungapped : s.gap = none) (mode : s.keepsMode s.fleet) :
    (ticks s n).native.pendingInput = none ∧ (ticks s n).gap = none ∧
    (ticks s n).keepsMode (ticks s n).fleet := by
  induction n with
  | zero => exact ⟨empty, ungapped, mode⟩
  | succ n ih => exact ⟨ih.1, ih.2.1, ih.2.2⟩

private def tickRun (s : RuleRunner.State) (empty : s.native.pendingInput = none)
    (ungapped : s.gap = none) (mode : s.keepsMode s.fleet) : Runner Original where
  state := ticks s
  sender _ := {}
  owner _ := .daemon
  event _ := .fleet .tick
  senderEvent _ := none
  valid n := by
    obtain ⟨available, untracked, stable⟩ := ticksKeep s n empty ungapped mode
    exact ⟨tickMove _ untracked available stable, rfl,
      .inr (.inl (by simp [RuleRunner.Rules.allowsNormal, available]))⟩

private def merge : OpaqueMerge.State := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
private def boot : RuleRunner.State :=
  { fleet := { fleet := { engine := { world := {} } } }, merge,
    mode := OpaqueModeDrain.initial .a2, native := { limits := some {} } }

private theorem bootKeeps (f : TimedFleet.State) : boot.keepsMode f := by
  intro i absent
  cases absent


private def bare (f : TimedFleet.State) (z : NativeFinalization.State) : RuleRunner.State :=
  { fleet := f, merge, mode := OpaqueModeDrain.initial .a2, native := { finalization := z } }

private theorem bareKeeps (f : TimedFleet.State) (z : NativeFinalization.State) (next : TimedFleet.State) :
    (bare f z).keepsMode next := by
  intro i absent
  cases absent

private def intakePrefix {s t f next} (e : NativeFinalization.Event)
    (move : NativeFinalization.Step s f e.inputOwner e t next)
    (raw : e.isInput) (tail : Runner Original) (starts : tail.state 0 = bare next t)
    (senderAtBoot : tail.sender 0 = {}) : Runner Original :=
  consRun (bare f s) e.inputOwner (.trainInput e) tail
    (starts.symm ▸ RuleRunner.Step.trainInput (bare f s) (.accept raw move) (bareKeeps f s next))
    (.inl rfl) senderAtBoot

private def approvalRun {s t f next key check}
    (approval : NativeFinalization.Step s f .dispatch (.approve key check) t next) : Runner Original :=
  consRun (bare f s) .dispatch (.finalization (.approve key check))
    (tickRun (bare next t) rfl rfl (bareKeeps next t next))
    (.finalization _ trivial approval (bareKeeps f s next)) (.inl rfl) rfl

/-- The approval uses the exact independent pass, not the implementer's pass;
the native input and approval steps are part of one composed run. -/
theorem independentPassWitness :
    ∃ r : Runner Original, ∃ input : InputTrace,
      (project r input).trainApproved 4 0 7 11 ∧
      (project r input).taskImplementer 0 7 11 3 4 ∧
      (project r input).taskPass 4 0 7 11 3 5 ∧
      ¬ (project r input).taskImplementer 0 7 11 3 5 := by
  obtain ⟨implementation, candidate, selfPass, _, verifier, approval, _, _⟩ :=
    NativeFinalization.independentPassControl
  let accept := approvalRun approval
  let passed := intakePrefix (.pass ⟨0, 7, 11⟩ 3 5) verifier trivial accept rfl rfl
  let selfPassed := intakePrefix (.pass ⟨0, 7, 11⟩ 3 4) selfPass trivial passed rfl rfl
  let declared := intakePrefix (.candidate ⟨0, 7, 11⟩ 13) candidate trivial selfPassed rfl rfl
  let r := intakePrefix (.implementation ⟨0, 7, 11⟩ 3 4) implementation trivial declared rfl rfl
  let input : InputTrace := ⟨fun _ => none, fun _ => none, {}⟩
  have approved : (project r input).trainApproved 4 0 7 11 :=
    (projectedTrainApproval r input 4 ⟨0, 7, 11⟩).mpr ⟨13, rfl, approval⟩
  have sealed := ((approval.approvalAt_iff _ _).mpr rfl).2
  refine ⟨r, input, approved, ⟨1, by change 4 ∈ ([4] : List Nat); decide⟩, rfl, ?_⟩
  intro author
  have atApproval := (implementerAtApproval r ⟨0, 7, 11⟩ 13 4 3 5 sealed).mp author
  change 5 ∈ ([4] : List Nat) at atApproval
  exact (by decide : 5 ∉ ([4] : List Nat)) atApproval

#print axioms independentPassWitness
/-- The certified ownership premises hold together on one configured run. -/
theorem configuredBootWitness :
    ∃ (r : Runner Original) (input : InputTrace), Boots r ∧ CausalInputs r input := by
  let r := tickRun boot rfl rfl (bootKeeps _)
  let input : InputTrace := ⟨fun _ => none, fun _ => none, {}⟩
  refine ⟨r, input, ?_, ?_⟩
  · refine ⟨⟨_, _, _, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩
    all_goals intro _ found; cases found
  · simp [CausalInputs, FitsInputs, NativeInputsFit, nativeInputAt, r, tickRun, input, InputTrace.at,
      Seen, timedEvent, RuleRunner.Event.capturedFleet, boot, ticks]

section ConfiguredTrain

open NativeFinalization

private def delivery : DeliveryKey := ⟨0, 7, 11⟩
private def createdIssue : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
private def created : RuleRunner.State := RuleRunner.grantLaunchState merge 1
private def ticketAuthored : NativeFinalization.State :=
  ({} : NativeFinalization.State).addImplementer delivery 3 4
private def candidate : NativeFinalization.State :=
  { ticketAuthored with candidates := put ticketAuthored.candidates delivery (some 13) }
private def passed : NativeFinalization.State := candidate.setPass delivery 3 5 (some ())
private def approved : NativeFinalization.State :=
  { passed with approvals := put passed.approvals delivery (some 13) }
private def approvedFleet : TimedFleet.State :=
  approveFleet created.fleet delivery createdIssue 13
private def approvedIssue : Issue := { createdIssue with
  closeBasis := { createdIssue.closeBasis with
    results := put createdIssue.closeBasis.results ⟨13, 11⟩ (some .holds) } }
private def selected : NativeFinalization.State :=
  { approved with selected := put approved.selected (0, 7) (some 11) }
private def selectedFleet : TimedFleet.State := selectFleet approved approvedFleet delivery approvedIssue
private def selectedIssue : Issue := { approvedIssue with
  closeBasis := { approvedIssue.closeBasis with deliveryResults := put approvedIssue.closeBasis.deliveryResults 7 none } }
private def landed : NativeFinalization.State :=
  { selected with outcomes := put selected.outcomes delivery (some .landedProtected) }
private def recorded : NativeFinalization.State :=
  { landed with recorded := put landed.recorded delivery (some .landedProtected) }
private def published : NativeFinalization.State :=
  { recorded with published := put recorded.published delivery (some .landedProtected) }
private def recordedFleet : TimedFleet.State :=
  recordFleet landed selectedFleet delivery selectedIssue .landedProtected
private def owedFleet : TimedFleet.State := NativeDuties.openOwed recordedFleet ⟨0, 0⟩ 24
private def owed : NativeDuties.State :=
  ({} : NativeDuties.State).markSource (.finalized delivery .landedProtected) ⟨0, 0⟩ 24

private def frame (fleet : TimedFleet.State) (z : NativeFinalization.State)
    (duties : NativeDuties.State := {}) : RuleRunner.State :=
  { created with fleet, native := { created.native with finalization := z, duties } }

private theorem frameKeeps (f : TimedFleet.State) (z : NativeFinalization.State) (d : NativeDuties.State) (next : TimedFleet.State) :
    (frame f z d).keepsMode next := by
  intro i absent
  cases absent

private theorem exactEvidence : passed.independentEvidence delivery := by
  refine ⟨⟨3, 4, ?_⟩, ?_⟩
  · simp [passed, candidate, ticketAuthored, NativeFinalization.State.isImplementer,
      NativeFinalization.State.setPass, NativeFinalization.State.addImplementer, put, delivery]
  · intro task required
    by_cases same : task = 3
    · subst task
      exact ⟨5, rfl, by simp [passed, candidate, ticketAuthored, NativeFinalization.State.isImplementer,
        NativeFinalization.State.setPass, NativeFinalization.State.addImplementer, put, delivery]⟩
    · obtain ⟨author, found⟩ := required
      simp [passed, candidate, ticketAuthored, NativeFinalization.State.isImplementer,
        NativeFinalization.State.setPass, NativeFinalization.State.addImplementer, put, delivery, same] at found

private def trainPrefix {s t f g} (e : NativeFinalization.Event)
    (edge : NativeFinalization.Step s f e.inputOwner e t g) (raw : e.isInput)
    (tail : Runner Original) (begins : tail.state 0 = frame g t)
    (sender : tail.sender 0 = {}) : Runner Original :=
  consRun (frame f s) e.inputOwner (.trainInput e) tail
    (begins.symm ▸ RuleRunner.Step.trainInput _ (.accept raw edge) (frameKeeps _ _ _ _))
    (Or.inr (Or.inl trivial)) sender

private def configureTrainRun : Runner Original := by
  let waiting := frame selectedFleet landed
  let saved : RuleRunner.State := { frame owedFleet recorded owed with
    native := { (frame owedFleet recorded owed).native with choice := waiting.native.captureChoice waiting.fleet owedFleet } }
  let done : RuleRunner.State := { saved with native := { saved.native with finalization := published } }
  let tail := tickRun done rfl rfl (by intro _ impossible; cases impossible)
  have publishMove : NativeFinalization.Step recorded owedFleet .dispatch (.publish delivery .landedProtected)
      published owedFleet := .publish _ _ _ _ rfl rfl
  let publication := consRun saved .dispatch (.finalization (.publish delivery .landedProtected))
    tail (.finalization _ trivial publishMove (by intro _ impossible; cases impossible)) (Or.inr (Or.inl trivial)) rfl
  have saveMove : NativeFinalization.Step landed selectedFleet .dispatch (.record delivery .landedProtected)
      recorded recordedFleet := .record _ _ _ _ selectedIssue rfl rfl rfl
  have owns : NativeDuties.Step waiting.native.duties waiting.fleet waiting.native.finalization .dispatch
      (.finalized delivery .landedProtected 24) owed owedFleet recorded :=
    .finalized _ _ _ delivery .landedProtected 24 selectedIssue recordedFleet recorded
      rfl saveMove ⟨rfl, rfl⟩
  have recordingMove : RuleRunner.Step Original waiting .dispatch (.duties (.finalized delivery .landedProtected 24)) saved :=
    .duties _ trivial owns (frameKeeps _ _ _ _)
  let recording := consRun waiting .dispatch (.duties (.finalized delivery .landedProtected 24))
    publication recordingMove (Or.inr (Or.inl trivial)) rfl
  let result := trainPrefix (.outcome delivery .landedProtected) (.outcome _ _ _ _ rfl) trivial recording rfl rfl
  let selection := trainPrefix (.select delivery)
    (.select _ _ _ approvedIssue rfl (by intro bad; cases bad)) trivial result rfl rfl
  have approveMove : NativeFinalization.Step passed created.fleet .dispatch (.approve delivery 13) approved approvedFleet :=
    .approve _ _ _ _ createdIssue rfl rfl rfl rfl (by decide)
      ⟨exactEvidence.1, fun task required => by
        obtain ⟨who, pass, noAuthor⟩ := exactEvidence.2 task required
        exact ⟨who, pass, Or.inr noAuthor⟩⟩
  let approval := consRun (frame created.fleet passed) .dispatch (.finalization (.approve delivery 13))
    selection (.finalization _ trivial approveMove (frameKeeps _ _ _ _)) (Or.inr (Or.inl trivial)) rfl
  let verification := trainPrefix (.pass delivery 3 5)
    (.pass _ _ _ _ _ ⟨4, by simp [ticketAuthored, candidate, NativeFinalization.State.isImplementer,
      NativeFinalization.State.addImplementer, put, delivery]⟩ (by intro bad; cases bad))
    trivial approval rfl rfl
  let request := trainPrefix (.candidate delivery 13) (.candidate _ _ _ _ rfl) trivial verification rfl rfl
  let authored := trainPrefix (.implementation delivery 3 4)
    (.implementation _ _ _ _ _ rfl (by simp [NativeFinalization.State.isImplementer]))
    trivial request rfl rfl
  exact consRun (RuleRunner.grantLaunchState merge 0) .dispatch
    (.fleet (.base (.engine (.engine (.create 0))))) authored
    (RuleRunner.grantLaunchStep merge 0 (by decide)) (Or.inr (Or.inl trivial)) rfl

private def trainScript : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | n+1 => nativeInputAt (configureTrainRun.event (n+1))

private def configuredInput : InputTrace :=
  ⟨trainScript, fun n => (trainScript n).map (fun _ => n), {}⟩

private def trainEvent : Nat → RuleRunner.Event
  | 0 => .fleet (.base (.engine (.engine (.create 0))))
  | 1 => .trainInput (.implementation delivery 3 4)
  | 2 => .trainInput (.candidate delivery 13)
  | 3 => .trainInput (.pass delivery 3 5)
  | 4 => .finalization (.approve delivery 13)
  | 5 => .trainInput (.select delivery)
  | 6 => .trainInput (.outcome delivery .landedProtected)
  | 7 => .duties (.finalized delivery .landedProtected 24)
  | 8 => .finalization (.publish delivery .landedProtected)
  | _ => .fleet .tick

private theorem configuredTrainEvents : ∀ n, configureTrainRun.event n = trainEvent n
  | 0 | 1 | 2 | 3 | 4 | 5 | 6 | 7 | 8 | _+9 => rfl

private def trainOwner : Nat → Part
  | 0 | 1 | 2 | 3 | 4 | 5 | 7 | 8 => .dispatch
  | 6 => .agent
  | _ => .daemon

private theorem configuredTrainOwners : ∀ n, configureTrainRun.owner n = trainOwner n
  | 0 | 1 | 2 | 3 | 4 | 5 | 6 | 7 | 8 => rfl
  | _+9 => rfl

private theorem configuredTrainNoSender : ∀ n, configureTrainRun.senderEvent n = none
  | 0 | 1 | 2 | 3 | 4 | 5 | 6 | 7 | 8 | _+9 => rfl

private theorem configuredInputAt (n : Nat) : configuredInput.at n = trainScript n := by
  unfold configuredInput InputTrace.at
  cases found : trainScript n <;> simp [found]

private theorem configuredArrival (n index : Nat) :
    configuredInput.arrival n = some index ↔ trainScript n ≠ none ∧ n = index := by
  unfold configuredInput
  cases found : trainScript n <;> simp [found]

private theorem causalTrainInput : CausalInputs configureTrainRun configuredInput := by
  unfold CausalInputs FitsInputs NativeInputsFit
  refine ⟨⟨⟨?fromNative, ?toNative⟩, ?ready, ?stop, ?connection, ?answer, ?release, ?releaseEnd,
    ?wire, ?gap, ?agent, ?sender, ?loss, ?silence, ?controller, ?fromDispatch,
    ?entries, ?defined, ?order, rfl⟩, ?readyOrigin, ?stopOrigin, ?senderOrigin⟩
  case entries =>
    intro index item present _
    change trainScript index = some item at present
    exact ⟨index, (configuredArrival _ _).mpr ⟨by rw [present]; simp, rfl⟩⟩
  case defined =>
    intro n index present
    obtain ⟨defined, same⟩ := (configuredArrival _ _).mp present
    subst index
    exact defined
  case order =>
    intro n m i j earlier left right
    have first := ((configuredArrival _ _).mp left).2
    have second := ((configuredArrival _ _).mp right).2
    omega
  all_goals intro n
  all_goals
    match n with
    | 0 | 1 | 2 | 3 | 4 | 5 | 6 | 7 | 8 | n+9 =>
      simp [configuredTrainEvents, configuredTrainOwners, configuredTrainNoSender,
        configuredInputAt, trainEvent, trainOwner, trainScript, nativeInputAt, Input.isNativeIntake,
        Seen, timedEvent, DispatchCommand, NativeDuties.Event.timedEvent, RuleRunner.Event.capturedFleet] <;>
          (intro entry; cases entry <;> simp)

private def finalTrainState : RuleRunner.State :=
  let start := frame selectedFleet landed
  let done := frame owedFleet published owed
  { done with native := { done.native with choice := start.native.captureChoice start.fleet owedFleet } }

private def trainIdle (n : Nat) := ticks finalTrainState n

private theorem tickFleet (s : RuleRunner.State) (n : Nat) :
    (ticks s n).fleet = { s.fleet with now := s.fleet.now + n } := by
  induction n with
  | zero => cases s; rfl
  | succ n ih => simp only [ticks, tick, ih, Nat.add_assoc]

private theorem tickDrain (s : RuleRunner.State) (n : Nat) :
    (ticks s n).native.drain = s.native.drain := by
  induction n with
  | zero => rfl
  | succ n ih =>
    change ((ticks s n).native.captureFleet _ .tick _).drain = _
    unfold RuleRunner.NativeState.captureFleet
    split
    · exact (NativeDrain.afterFleetUnchanged (by rintro _ ⟨kind, _⟩; cases kind <;> exact ⟨rfl, rfl⟩)).trans ih
    · exact ih

private def DispatchTimed (e : TimedFleet.Event) : Prop :=
  DispatchHandler e ∨ (∃ id, e = .base (.engine (.engine (.commitAsk id))))

attribute [local simp] DispatchTimed DispatchHandler timedEvent RuleRunner.Event.capturedFleet
  NativeDuties.Event.timedEvent RuleRunner.EligibilityVerdict.event

private theorem trainIdleBase {n : Nat} {action : Fleet.Action} {next : Fleet.State}
    (move : Fleet.Step (fleet (trainIdle n)) .dispatch action next) (selected : DispatchTimed (.base action)) :
    False := by
  cases action <;> try simp at selected
  case admission action =>
    cases action <;> try simp at selected
    cases move
    cases ‹Admission.Step _ _ _ _›
    obtain ⟨_, _, h⟩ : ∃ id res, (fleet (trainIdle n)).grants id = some res := ⟨_, _, by assumption⟩
    rw [fleet, trainIdle, tickFleet] at h
    cases h
  case work action =>
    cases action <;> try simp at selected
    cases move
    cases ‹WorkStep _ _ _ _› <;>
      (obtain ⟨_, _, h⟩ : ∃ id duty, (fleet (trainIdle n)).workRequests id = some duty := ⟨_, _, by assumption⟩
       rw [fleet, trainIdle, tickFleet] at h
       cases h)
  case terminal action =>
    cases action <;> try simp at selected
    cases move
    cases ‹TerminalStep _ _ _ _› <;>
      (obtain ⟨_, _, h⟩ : ∃ id request, (fleet (trainIdle n)).finalRequests id = some request := ⟨_, _, by assumption⟩
       rw [fleet, trainIdle, tickFleet] at h
       cases h)
  case engine action =>
    cases action <;> try simp at selected
    case engine event =>
      cases event <;> try simp at selected
      cases move
      cases ‹V7.Step _ _ _ _›
      cases ‹Move _ _ _ _›
      obtain ⟨_, _, h⟩ : ∃ id request, (world (trainIdle n)).agents.personAskIntents id = some request :=
        ⟨_, _, by assumption⟩
      unfold world trainIdle at h
      rw [tickFleet] at h
      cases h
    all_goals
      cases move
      cases ‹V7.Step _ _ _ _› <;> expose_names
      all_goals
        first | have impossible := sent | have impossible := decided | have impossible := received
        unfold fleet trainIdle at impossible
        rw [tickFleet] at impossible
        cases impossible

private theorem trainIdleTimed {n : Nat} {event : TimedFleet.Event} {next : TimedFleet.State}
    (move : TimedFleet.Step (trainIdle n).fleet .dispatch event next) (selected : DispatchTimed event) :
    False := by
  cases move <;> first | exact trainIdleBase (by assumption) selected | simp at selected

private def TrainDispatchHandler (event : RuleRunner.Event) : Prop :=
  (∃ e, timedEvent event = some e ∧ DispatchTimed e) ∨
  (match event with
  | .duties (.session ..) | .duties (.finalized ..) | .workerDueSource (.commit ..)
  | .finalization (.publish ..) | .openChoice .. | .mode .boot
  | .drain (.boot _) | .drain (.finishSwitch ..) | .drain (.abortSwitch ..)
  | .drain (.authorizeStartCancellation ..) | .drain (.cancel ..) | .drain (.cancelWorkerReservation ..)
  | .drain (.complete ..) | .drain (.transfer ..) | .mode (.dispose ..) | .dutyDrain .. => True
  | _ => False)

private theorem idleFields (n : Nat) :
    (trainIdle n).modeIssue = none ∧ (trainIdle n).gap = none ∧ (trainIdle n).request = none ∧
    (trainIdle n).native.finalization = published ∧ (trainIdle n).native.workers = {} ∧
    (trainIdle n).native.duties.failures = (fun _ => none) := by
  induction n with
  | zero => exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
  | succ n ih =>
    obtain ⟨a, b, c, finalization, workers, failures⟩ := ih
    refine ⟨a, b, c, ?_, ?workerFrame, ?_⟩
    case workerFrame =>
      change (trainIdle n).native.captureWorkerEnd (trainIdle n).fleet (trainIdle (n+1)).fleet .tick = {}
      rw [RuleRunner.NativeState.captureWorkerEndTick]
      exact workers
    all_goals
      unfold trainIdle at *
      simp only [ticks, tick, RuleRunner.NativeState.captureFleet, RuleRunner.NativeState.afterFleet]
      first | assumption | (split <;> assumption)

private theorem idleDrainPhase (n : Nat) (issue : Nat) :
    ∃ mode, ((trainIdle n).native.drain.ledger (trainIdle n).fleet issue).phase = .active mode := by
  rw [trainIdle, tickDrain, tickFleet]
  unfold NativeDrain.State.ledger
  let control := fun x : Issue => (⟨.active (NativeDrain.issueMode x), x.modeEpoch, .running⟩ : NativeDrain.Control)
  change ∃ mode, ((Option.map control ((NativeDrain.world finalTrainState.fleet).dispatch.issues issue)).getD {}).phase =
    .active mode
  cases (NativeDrain.world finalTrainState.fleet).dispatch.issues issue <;> exact ⟨_, rfl⟩

private theorem idleCannotDrain (n : Nat) {i old target}
    (draining : ((trainIdle n).native.drain.ledger (trainIdle n).fleet i).phase = .draining old target) :
    False := by
  obtain ⟨_, active⟩ := idleDrainPhase n i
  rw [active] at draining
  cases draining

private theorem idleDrainProcess (n : Nat) (issue : Nat) :
    ((trainIdle n).native.drain.ledger (trainIdle n).fleet issue).process = .running := by
  rw [trainIdle, tickDrain, tickFleet]
  unfold NativeDrain.State.ledger
  let control := fun x : Issue => (⟨.active (NativeDrain.issueMode x), x.modeEpoch, .running⟩ : NativeDrain.Control)
  change ((Option.map control ((NativeDrain.world finalTrainState.fleet).dispatch.issues issue)).getD {}).process = .running
  cases (NativeDrain.world finalTrainState.fleet).dispatch.issues issue <;> rfl

private theorem idleNoSlot (n : Nat) (key : EscalationKey) :
    ¬ (trainIdle n).fleet.fleet.hasAdmittedSlot key := by
  rintro ⟨res, member, _⟩
  change res ∈ (trainIdle n).fleet.fleet.occupied at member
  rw [trainIdle, tickFleet] at member
  change res ∈ ([] : List Admission.Reservation) at member
  cases member

private theorem trainNoDispatch {n : Nat} {event : RuleRunner.Event} {next : RuleRunner.State}
    (step : RuleRunner.Step Original (trainIdle n) .dispatch event next)
    (selected : TrainDispatchHandler event) : False := by
  have fields := idleFields n
  cases step <;> simp [TrainDispatchHandler] at selected
  case fleet => exact trainIdleTimed (Audit.originalStep (by assumption)) selected
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _›
    · exact trainIdleTimed (by assumption) selected
    · cases ‹AdmissionControls.DispatchObservation _ _ _› <;> simp at selected
    all_goals contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with actual | ⟨_, observed⟩
    · exact trainIdleTimed actual selected
    · cases observed <;> simp at selected
  case gap =>
    have h : ∃ cursor, (trainIdle n).gap = some cursor := ⟨_, by assumption⟩
    obtain ⟨_, h⟩ := h
    rw [fields.2.1] at h
    cases h
  case mode =>
    have h : ∃ issue, (trainIdle n).modeIssue = some issue := ⟨_, by assumption⟩
    obtain ⟨_, h⟩ := h
    rw [fields.1] at h
    cases h
  case workerDueSource =>
    cases ‹WorkerDueSource.Step _ _ _ .dispatch _ _ _›
    have h : ∃ id since key, (trainIdle n).native.workers.due (id,since) = some key :=
      ⟨_, _, _, by assumption⟩
    obtain ⟨_, _, _, h⟩ := h
    rw [fields.2.2.2.2.1] at h
    cases h
  case dutyInput => cases ‹NativeDuties.Duty› <;> simp at selected
  case duties =>
    cases ‹NativeDuties.Step _ _ _ .dispatch _ _ _ _› <;> simp at selected
    case session =>
      obtain ⟨_, _, h⟩ : ∃ id entry, (trainIdle n).native.duties.failures id = some entry := ⟨_, _, by assumption⟩
      rw [fields.2.2.2.2.2] at h
      cases h
    case finalized =>
      expose_names
      have found := recorded.recordEffects.2.1
      have missing := (recorded.recordedAt_iff _ _).mpr rfl |>.1
      rw [fields.2.2.2.1] at found missing
      change put (fun _ => none) delivery (some Result.landedProtected) key = some result at found
      change put (fun _ => none) delivery (some Result.landedProtected) key = none at missing
      rw [missing] at found
      cases found
  case finalization =>
    expose_names
    cases event <;> simp at selected
    cases move
    expose_names
    have found : (trainIdle n).native.finalization.recorded key = some result := by assumption
    have missing : (trainIdle n).native.finalization.published key = none := by assumption
    rw [fields.2.2.2.1] at found missing
    change put (fun _ => none) delivery (some Result.landedProtected) _ = some _ at found
    change put (fun _ => none) delivery (some Result.landedProtected) _ = none at missing
    rw [missing] at found
    cases found
  case drain =>
    cases ‹NativeDrain.Event› <;> simp at selected
    case boot =>
      cases ‹NativeDrain.Step _ _ .dispatch _ _ _›
      expose_names
      rw [idleDrainProcess] at down
      cases down
    case finishSwitch =>
      cases ‹NativeDrain.Step _ _ .dispatch _ _ _›
      expose_names
      exact idleCannotDrain n draining
    case abortSwitch =>
      cases ‹NativeDrain.Step _ _ .dispatch _ _ _›
      expose_names
      exact idleCannotDrain n draining
    case cancelWorkerReservation =>
      cases ‹NativeDrain.Step _ _ .dispatch _ _ _›
      expose_names
      obtain ⟨_, _, phase⟩ := allowed.1.2
      exact idleCannotDrain n phase
    all_goals
      cases ‹NativeDrain.Step _ _ .dispatch _ _ _›
      expose_names
      obtain ⟨_, _, phase⟩ := draining.2
      exact idleCannotDrain n phase
  case dutyDrain =>
    obtain ⟨_, _, _, _, _, phase, _⟩ := ‹RuleRunner.State.dutyDrainMayRecord _ _ _ _ _›
    exact idleCannotDrain n phase
  case openChoice => exact idleNoSlot n _ (‹NativeChoice.idleScope _ _›).2.1
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault
  case dropFinalization => contradiction

private theorem everyTrainSelectorQuiet {select : RuleRunner.State → RuleRunner.Event → Prop}
    (covered : ∀ {s event}, select s event → TrainDispatchHandler event) :
    ServicesAt configureTrainRun .dispatch select := by
  intro n infinitely
  obtain ⟨m, after, event, next, selected, step, _⟩ := infinitely (n+9) (by omega)
  have h : 9 ≤ m := by omega
  obtain ⟨k, rfl⟩ : ∃ k, m = k+9 := ⟨m-9, by omega⟩
  have original : configureTrainRun.policy (k+9) = Original := by simp [Runner.policy]
  rw [original] at step
  exact (trainNoDispatch (n := k) step (covered selected)).elim

private theorem everyPlainTrainSelectorQuiet {select : RuleRunner.Event → Prop}
    (covered : ∀ {event}, select event → TrainDispatchHandler event) :
    Services configureTrainRun .dispatch select :=
  everyTrainSelectorQuiet (select := fun _ event => select event) covered

private theorem configuredTrainDispatch : DispatchService configureTrainRun := by
  unfold DispatchService DrainConclusionService DrainDispositionService
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ⟨?_, ?_, ?_⟩, ?_⟩
  · intro event handler
    exact everyPlainTrainSelectorQuiet (fun selected => Or.inl ⟨_, selected, Or.inl handler⟩)
  · intro id
    exact everyPlainTrainSelectorQuiet (fun selected => Or.inl ⟨_, selected, Or.inr ⟨id, rfl⟩⟩)
  · intro _ _
    apply everyPlainTrainSelectorQuiet
    rintro _ ⟨_, rfl⟩
    exact Or.inr trivial
  · intro _ _
    apply everyPlainTrainSelectorQuiet
    rintro _ ⟨_, rfl⟩
    exact Or.inr trivial
  · intro _ _
    apply everyPlainTrainSelectorQuiet
    rintro _ ⟨_, rfl⟩
    exact Or.inr trivial
  · intro _ _
    exact everyPlainTrainSelectorQuiet (by rintro _ rfl; exact Or.inr trivial)
  · intro _
    exact everyPlainTrainSelectorQuiet (by rintro _ rfl; exact Or.inr trivial)
  · intro _ impossible
    cases impossible
  · intro _
    apply everyPlainTrainSelectorQuiet
    rintro _ ⟨_, rfl⟩
    exact Or.inr trivial
  · intro _ _
    exact everyPlainTrainSelectorQuiet (by rintro _ rfl; exact Or.inr trivial)
  · intro _ _
    apply everyPlainTrainSelectorQuiet
    rintro _ (⟨_, rfl⟩ | rfl | ⟨impossible, _⟩)
    · exact Or.inr trivial
    · exact Or.inr trivial
    · cases impossible
  · intro _ _ _ _
    apply everyTrainSelectorQuiet
    rintro _ _ ⟨_, _, _, _, rfl | rfl | ⟨_, rfl⟩⟩ <;> exact Or.inr trivial
  · intro _ _ _
    apply everyTrainSelectorQuiet
    rintro _ _ ⟨_, _, _, _, _, _, rfl⟩
    exact Or.inr trivial
  · constructor
    · intro _ _ _
      apply everyTrainSelectorQuiet
      rintro _ _ ⟨_, rfl, _⟩
      exact Or.inr trivial
    · intro _ _ _
      apply everyTrainSelectorQuiet
      rintro _ _ ⟨_, rfl, _⟩
      exact Or.inr trivial

  · intro obligation decision n recurring
    obtain ⟨m, after, _, _, selected, _, _⟩ := recurring (n+9) (by omega)
    have bound : 9 ≤ m := by omega
    obtain ⟨k, rfl⟩ : ∃ k, m = k+9 := ⟨m-9, by omega⟩
    have signed := selected.1.2.1
    change (trainIdle k).fleet.fleet.engine.world.agents.decisions obligation = some decision at signed
    rw [trainIdle, tickFleet] at signed
    cases signed

theorem configuredTrainServiceWitness :
    ∃ r : Runner Original, ∃ input : InputTrace, Boots r ∧ CausalInputs r input ∧ DispatchService r ∧
      TrainAvailable (project r input) ∧ (project r input).trainApproved 4 0 7 11 ∧
      (project r input).finalizedPublished 8 0 7 11 .landedProtected := by
  refine ⟨configureTrainRun, configuredInput, ?_, causalTrainInput, configuredTrainDispatch,
    ?_, ⟨13, rfl, rfl, rfl⟩, ⟨rfl, rfl, rfl⟩⟩
  · refine ⟨⟨_, _, _, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩
    all_goals intro _ found; cases found
  · intro n issue pr rev approved
    obtain ⟨_, label, _⟩ :=
      (projectedTrainApproval configureTrainRun configuredInput n ⟨issue, pr, rev⟩).mp approved
    rw [configuredTrainEvents] at label
    match n with
    | 0 | 1 | 2 | 3 | 5 | 6 | 7 | 8 | _+9 => cases label
    | 4 =>
      have eq : delivery = (⟨issue, pr, rev⟩ : DeliveryKey) :=
        (NativeFinalization.Event.approve.inj (RuleRunner.Event.finalization.inj label)).1
      have hi : 0 = issue := congrArg DeliveryKey.issue eq
      have hp : 7 = pr := congrArg DeliveryKey.pr eq
      have hr : 11 = rev := congrArg DeliveryKey.revision eq
      subst issue; subst pr; subst rev
      exact ⟨6, by decide, .landedProtected, rfl⟩

#print axioms configuredTrainServiceWitness

/-- A protected result enters via the external train, is atomically recorded
with its obligation, and is published by a later Dispatch step. -/
theorem configuredTrainWitness :
    ∃ r : Runner Original, ∃ input : InputTrace, Boots r ∧ CausalInputs r input ∧ TrainAvailable (project r input) ∧
      (project r input).trainApproved 4 0 7 11 ∧
      (project r input).trainOutcome 6 0 7 11 = some .landedProtected ∧
      (project r input).finalizedRecorded 7 0 7 11 .landedProtected ∧
      (project r input).finalizedPublished 8 0 7 11 .landedProtected ∧
      (∃ x, (world (r.state 8)).dispatch.issues 0 = some x ∧
        x.closeBasis.deliveryResults 7 = some .mergedIntoProtectedBase) := by
  refine ⟨configureTrainRun, configuredInput, ?_, causalTrainInput, ?_, ?_, ?_, ?_, ?_, ?_⟩
  · refine ⟨⟨_, _, _, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩
    all_goals intro _ found; cases found
  · intro n issue pr rev approved
    obtain ⟨check, label, _⟩ :=
      (projectedTrainApproval configureTrainRun configuredInput n ⟨issue, pr, rev⟩).mp approved
    rw [configuredTrainEvents] at label
    match n with
    | 0 | 1 | 2 | 3 | 5 | 6 | 7 | 8 | n+9 => cases label
    | 4 =>
      have eq : delivery = (⟨issue, pr, rev⟩ : DeliveryKey) := by
        exact (NativeFinalization.Event.approve.inj (RuleRunner.Event.finalization.inj label)).1
      have hi : 0 = issue := congrArg DeliveryKey.issue eq
      have hp : 7 = pr := congrArg DeliveryKey.pr eq
      have hr : 11 = rev := congrArg DeliveryKey.revision eq
      subst issue; subst pr; subst rev
      exact ⟨6, by decide, .landedProtected, rfl⟩
  · exact ⟨13, rfl, rfl, rfl⟩
  · rfl
  · exact ⟨24, rfl, rfl, rfl⟩
  · exact ⟨rfl, rfl, rfl⟩
  · exact ⟨_, rfl, rfl⟩

#print axioms configuredTrainWitness

end ConfiguredTrain

section ConfiguredAuthority

private def grantLaunchRun : Runner Original := by
  let tail := tickRun (RuleRunner.grantLaunchState merge 6) rfl rfl (by intro i impossible; cases impossible)
  let prepend (n : Nat) (within : n < 6) (rest : Runner Original)
      (first : rest.state 0 = RuleRunner.grantLaunchState merge (n+1)) (sender : rest.sender 0 = {}) :=
    consRun (RuleRunner.grantLaunchState merge n) (RuleRunner.grantLaunchOwner n)
      (RuleRunner.grantLaunchEvent n) rest (first.symm ▸ RuleRunner.grantLaunchStep merge n within)
      (.inr (.inl (by
        rcases n with _ | _ | _ | _ | _ | _ | n
        all_goals trivial))) sender
  let r5 := prepend 5 (by decide) tail rfl rfl
  let r4 := prepend 4 (by decide) r5 rfl rfl
  let r3 := prepend 3 (by decide) r4 rfl rfl
  let r2 := prepend 2 (by decide) r3 rfl rfl
  let r1 := prepend 1 (by decide) r2 rfl rfl
  exact prepend 0 (by decide) r1 rfl rfl

private def grantLaunchScript : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => nativeInputAt (RuleRunner.grantLaunchEvent 1)
  | _ => none

private def grantLaunchInput : InputTrace :=
  ⟨grantLaunchScript, fun n => (grantLaunchScript n).map (fun _ => n), {}⟩

private theorem grantInputAt (n : Nat) : grantLaunchInput.at n = grantLaunchScript n := by
  unfold grantLaunchInput InputTrace.at
  cases found : grantLaunchScript n <;> simp [found]

private theorem grantArrival (n index : Nat) :
    grantLaunchInput.arrival n = some index ↔ grantLaunchScript n ≠ none ∧ n = index := by
  unfold grantLaunchInput
  cases found : grantLaunchScript n <;> simp [found]

private def launchEvent : Nat → RuleRunner.Event
  | 0 => .fleet (.base (.engine (.engine (.create 0))))
  | 1 => .eligibility RuleRunner.grantLaunchVerdict
  | 2 => .fleet (.base (.admission (.reserve 3)))
  | 3 => .fleet (.base (.admission (.reply 3)))
  | 4 => .fleet (.start ⟨0, 0⟩ 3)
  | 5 => .fleet (.send 3)
  | _ => .fleet .tick

private theorem grantRunEvents : ∀ n, grantLaunchRun.event n = launchEvent n
  | 0 | 1 | 2 | 3 | 4 | 5 | _+6 => rfl

private def launchOwner (n : Nat) : Part :=
  match n with
  | 0 | 1 | 3 => .dispatch
  | _ => .daemon

private theorem grantRunOwners : ∀ n, grantLaunchRun.owner n = launchOwner n
  | 0 | 1 | 2 | 3 | 4 | 5 | _+6 => rfl

private theorem grantRunNoSender : ∀ n, grantLaunchRun.senderEvent n = none
  | 0 | 1 | 2 | 3 | 4 | 5 | _+6 => rfl

private theorem grantLaunchCausal : CausalInputs grantLaunchRun grantLaunchInput := by
  unfold CausalInputs FitsInputs NativeInputsFit
  refine ⟨⟨⟨?fromNative, ?toNative⟩, ?ready, ?stop, ?connection, ?answer, ?release, ?releaseEnd,
    ?wire, ?gap, ?agent, ?sender, ?loss, ?silence, ?controller, ?fromDispatch,
    ?entries, ?defined, ?order, rfl⟩, ?readyOrigin, ?stopOrigin, ?senderOrigin⟩
  case entries =>
    intro index item present _
    change grantLaunchScript index = some item at present
    exact ⟨index, (grantArrival _ _).mpr ⟨by rw [present]; simp, rfl⟩⟩
  case defined =>
    intro n index present
    obtain ⟨defined, same⟩ := (grantArrival _ _).mp present
    subst index
    exact defined
  case order =>
    intro n m i j earlier left right
    have first := ((grantArrival _ _).mp left).2
    have second := ((grantArrival _ _).mp right).2
    omega
  all_goals intro n
  all_goals
    match n with
    | 0 | 1 | 2 | 3 | 4 | 5 | n+6 =>
      simp [grantInputAt, grantRunEvents, grantRunOwners, grantRunNoSender, launchEvent, launchOwner,
        RuleRunner.grantLaunchEvent, RuleRunner.EligibilityVerdict.event,
        grantLaunchScript, nativeInputAt, Input.isNativeIntake, Seen, timedEvent,
        DispatchCommand, RuleRunner.Event.capturedFleet] <;>
          (intro entry; cases entry <;> simp)

private theorem grantLaunchBoot : Boots grantLaunchRun := by
  refine ⟨⟨_, _, _, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩
  all_goals intro _ found; cases found

theorem configuredFencePremises :
    ∃ (r : Runner Original) (input : InputTrace) (limits : Limits),
      Boots r ∧ (r.state 0).native.limits = some limits ∧ CausalInputs r input ∧
      AppliedFleetEffect r 5 0 3 .start := by
  exact ⟨grantLaunchRun, grantLaunchInput, _, grantLaunchBoot, rfl, grantLaunchCausal,
    Or.inl ⟨rfl, _, rfl, rfl, rfl⟩⟩

#print axioms configuredFencePremises

/-- The same configured run observes a Dispatch grant receipt, a daemon
reservation, and the daemon's different same-numbered outbox send. -/
theorem configuredOwnershipWitness :
    ∃ r : Runner Original, ∃ input : InputTrace, Boots r ∧ CausalInputs r input ∧ singleOwnership r ∧
      r.owner 2 = .daemon ∧ (fleet (r.state 2)).grants 3 = none ∧
      (∃ grant, (fleet (r.state 3)).grants 3 = some grant) ∧
      r.owner 3 = .dispatch ∧ (fleet (r.state 3)).grantReplies 3 = none ∧
      (∃ receipt, (fleet (r.state 4)).grantReplies 3 = some (.committed receipt)) ∧
      r.owner 5 = .daemon ∧ StartSent r 5 3 ⟨0, 0⟩ := by
  exact ⟨grantLaunchRun, grantLaunchInput, grantLaunchBoot, grantLaunchCausal, singleOwner _, rfl, rfl, ⟨_, rfl⟩,
    rfl, rfl, ⟨_, rfl⟩, rfl, ⟨rfl, rfl, rfl⟩⟩

#print axioms configuredOwnershipWitness

end ConfiguredAuthority

section ConfiguredCascade

private def waitingRoot : Issue := { row := ⟨.todo, true, ⟨11, 2⟩⟩ }
private def stoppedMiddle (closed : Bool) : Issue :=
  { row := ⟨if closed then .done else .in_progress, true, ⟨23, 5⟩⟩ }
private def workingLeaf : Issue := { row := ⟨.in_progress, true, ⟨41, 7⟩⟩ }
private def untouched : Issue := { row := ⟨.in_progress, true, ⟨67, 13⟩⟩ }

private def cascadeWorld (closed : Bool) : World :=
  { dispatch := {
    issues := fun
      | 0 => some waitingRoot
      | 1 => some (stoppedMiddle closed)
      | 2 => some workingLeaf
      | 3 => some untouched
      | _ => none
    parents := fun
      | 1 => some 0
      | 2 => some 1
      | _ => none } }

private def queuedStop : TimedFleet.Event := .base (.admission (.stopWaiting 0))

private theorem queuedStopKeepsStamp (closed : Bool) :
    ∀ i x, (cascadeWorld closed).dispatch.issues i = some x →
      ∃ y, ((cascadeWorld closed).stopFamily ⟨0, 2⟩ waitingRoot .controller).dispatch.issues i = some y ∧
        y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless := by
  intro i x found
  by_cases root : i = 0
  · subst i
    cases Option.some.inj found
    exact ⟨_, rfl, rfl, rfl⟩
  · simp only [World.stopFamily, put, ite_eq_right root]
    split
    · rw [found, Option.map_some]
      split <;> exact ⟨_, rfl, rfl, rfl⟩
    · exact ⟨_, found, rfl, rfl⟩

/-- One actual Dispatch step at a queued root reaches the open grandchild,
including when the middle row is closed. The issue-mode stamp is unchanged. -/
theorem parentStopWitness (closed : Bool) :
    ∃ r : Runner Original, Seen r 0 queuedStop ∧ r.owner 0 = .dispatch ∧
      (world (r.state 0)).dispatch = (cascadeWorld closed).dispatch ∧
      (world (r.state 1)).dispatch.issues 0 = some (waitingRoot.withStop ⟨0, 2⟩ .controller) ∧
      (world (r.state 1)).dispatch.issues 1 =
        some (if closed then stoppedMiddle true else (stoppedMiddle false).withStop ⟨1, 5⟩ .controller) ∧
      (world (r.state 1)).dispatch.issues 2 = some (workingLeaf.withStop ⟨2, 7⟩ .controller) ∧
      (world (r.state 1)).dispatch.issues 3 = some untouched := by
  let w := cascadeWorld closed
  let old : TimedFleet.State := { fleet := { engine := { world := w } } }
  let s : RuleRunner.State := { boot with fleet := old }
  have admitted : Admission.Step old.fleet.admission .dispatch (.stopWaiting 0)
      { old.fleet.admission with world := w.stopFamily ⟨0, 2⟩ waitingRoot .controller } :=
    .stopWaiting _ _ _ .controller rfl rfl trivial
  let stopped : TimedFleet.State := { old with fleet := { old.fleet with engine := { old.fleet.engine with
    world := w.stopFamily ⟨0, 2⟩ waitingRoot .controller } } }
  have move : TimedFleet.Step old .dispatch queuedStop stopped :=
    .base _ _ _ _ (.admission _ _ _ _ admitted trivial trivial) trivial trivial
  have drain : Original.permitsDrainFleet s queuedStop stopped := by
    change ({} : NativeDrain.State).permitsFleet old queuedStop stopped .original
    apply NativeDrain.State.permitsUntracked (fun _ => rfl) (fun _ _ => rfl)
    · rintro _ ⟨kind, _⟩
      cases kind <;> rfl
    · exact queuedStopKeepsStamp closed
  let next : RuleRunner.State := { s with fleet := stopped, native := s.native.captureFleet old queuedStop stopped }
  have edge : RuleRunner.Step Original s .dispatch (.fleet queuedStop) next :=
    .fleet s (.native move) (by intro _ impossible; cases impossible)
      rfl trivial (.inl rfl) ⟨trivial, trivial⟩ drain
  let tail := tickRun next rfl rfl (by intro _ impossible; cases impossible)
  let r := consRun s .dispatch (.fleet queuedStop) tail edge (.inr (.inl trivial)) rfl
  refine ⟨r, rfl, rfl, rfl, rfl, ?_, ?_, rfl⟩
  · cases closed <;> rfl
  · exact w.stopFamilyCommitsDescendant _ _ _ _ 2 (by decide)
      (.through (p := 1) rfl (.child rfl)) rfl (by decide)

#print axioms parentStopWitness

end ConfiguredCascade

#print axioms configuredBootWitness

end Engine.V7.Contracts.Ownership
