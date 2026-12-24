import Engine.Proofs.R12_20.TwoWakingLaunch

/-! Row 20 `twoWakingParents`, part 3: the target parent's own wake.

The target architect asks a person, the person answers, and the daemon
wakes the target parent at sample 32. The architect then asks again and
waits (unanswered), reads its owed answer duty, Dispatch creates the
target's child, the child becomes eligible and overdue, and the daemon
nudges the read answer duty. The prior grant and stop replies are then
exchanged with the sender. All of this is shared by both arms. -/

namespace Engine.V7.Proofs.R12_20.TwoWaking

open Engine.V6 Contracts TimedFleet FairContinuation
open Engine.V7.Contracts.Proofs.R12a2

noncomputable section

local macro "plainKept" : term =>
  `(keepsOrdinary _ _ (fun h => h) (fun h => h) (Or.inr trivial))

def pAsk : PersonAsk := ⟨pKey, 0, .issueProgress⟩
def childKey : EscalationKey := ⟨2, 0⟩
def childTodo : Issue := { row := todoRow }

def authorLabel (ask : Nat) : TimedFleet.Event := .base (.engine (.engine (.authorAsk ask 5)))
def commitLabel (ask : Nat) : TimedFleet.Event := .base (.engine (.engine (.commitAsk ask)))
def declareLabel (ask : Nat) : TimedFleet.Event := .base (.engine (.engine (.declarePersonWait 1 ask 5)))
def registerLabel : TimedFleet.Event := .base (.engine (.engine (.acceptPersonWait 1)))
def createChildLabel : TimedFleet.Event := .base (.engine (.engine (.create 2)))
def eligibleChildLabel : TimedFleet.Event := .base (.engine (.eligibleChild childKey))
def nudgeLabel : TimedFleet.Event := .base (.engine (.engine (.nudgeArchitect 7)))

/-! ### Generic edges of the target architect's person ask -/

def askAuthored (s : RuleRunner.State) (ask : Nat) : RuleRunner.State :=
  capture s (authorLabel ask) (withWorld s { (world s) with agents := { (world s).agents with
    personAskIntents := put (world s).agents.personAskIntents ask (some pAsk) } })

def askCommitted (s : RuleRunner.State) (ask : Nat) : RuleRunner.State :=
  capture s (commitLabel ask) (withWorld s { (world s) with dispatch := { (world s).dispatch with
    personAsks := put (world s).dispatch.personAsks ask (some pAsk) } })

def askDeclared (s : RuleRunner.State) (ask : Nat) : RuleRunner.State :=
  capture s (declareLabel ask) (withWorld s { (world s) with agents := { (world s).agents with
    personWaitIntents := put (world s).agents.personWaitIntents 1 (some ask) } })

def askAnswered (s : RuleRunner.State) : RuleRunner.State :=
  let t := NativeDuties.recordAnswer s.fleet 6 7 pAsk
  { s with fleet := t, native := { s.native with
    duties := s.native.duties.markSource (.answer 6) pKey 7
    choice := s.native.captureChoice s.fleet t } }

def waitRegistered (s : RuleRunner.State) (ask : Nat) : RuleRunner.State :=
  capture s registerLabel (withWorld s { (world s) with daemon := { (world s).daemon with
    personWaits := put (world s).daemon.personWaits 1 (some ask) } })

/-- The target parent is live: configured, unattached, its granted row and
slot are present, and attempt 5 is its current, natively stamped architect. -/
structure TargetLive (s : RuleRunner.State) : Prop where
  unattached : s.modeIssue = none
  ungapped : s.gap = none
  configured : s.native.limits = some {}
  unbuffered : s.native.pendingInput = none
  row : (world s).dispatch.issues 1 = some pWorking
  held : 1 ∈ (world s).daemon.slots
  slot : (fleet s).hasAdmittedSlot pKey
  architect : (world s).currentArchitect pKey 5
  stamped : s.nativeStampedArchitect pKey 5

theorem TargetLive.normal {s : RuleRunner.State} (live : TargetLive s) (rules : Rules) :
    rules.allowsNormal s.native := by
  simp [RuleRunner.Rules.allowsNormal, live.unbuffered]

theorem TargetLive.current {s : RuleRunner.State} (live : TargetLive s) : s.fleet.current pKey :=
  ⟨pWorking, live.row, rfl, Or.inl rfl⟩

theorem authorStep (v : ParentCapacityControls.Variant) {s : RuleRunner.State} (ask : Nat)
    (live : TargetLive s) (fresh : (world s).agents.personAskIntents ask = none)
    (vacant : (s.native.drain.rows 1).effects (.personAsk, ask) = none)
    (active : (s.native.drain.ledger s.fleet 1).activeAt pWorking ⟨ask, .personAsk, .a2, 0⟩) :
    RuleRunner.Step (rules v) s .agent (.fleet (authorLabel ask)) (askAuthored s ask) := by
  let t := (askAuthored s ask).fleet
  have edge : TimedFleet.Step s.fleet .agent (authorLabel ask) t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.authorAsk _ ask 0 5 pAsk pWorking live.row rfl rfl fresh live.architect live.held) rfl)
      trivial trivial) trivial trivial
  have intents : t.fleet.engine.world.agents.personAskIntents ask = some pAsk := by
    show put (world s).agents.personAskIntents ask (some pAsk) ask = some pAsk
    simp [put]
  have native : (rules v).permitsNativeFleet s (authorLabel ask) t := by
    rw [RuleRunner.Rules.permitsNativeFleet, live.configured]
    all_goals first
      | exact ⟨live.normal _, pAsk, intents, live.current, live.slot, live.architect, Or.inl live.stamped⟩
      | (intro _ h; cases h)
  apply liftNative v edge live.unattached live.ungapped plainKept trivial native
  rw [RuleRunner.Rules.permitsDrainFleet, live.configured]
  refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect queued
    cases kind <;> try cases queued
    change (if (decide (ask = id ∧ (world s).agents.personAskIntents id = none) &&
        ((put (world s).agents.personAskIntents ask (some pAsk) id).any (fun a => decide (a.key.issue = i))))
      then ((world s).dispatch.issues i).map
        (fun x => (⟨id, .personAsk, NativeDrain.issueMode x, x.modeEpoch⟩ : OpaqueModeDrain.Effect))
      else none) = some effect at queued
    by_cases hd : id = ask
    · subst id
      by_cases hi : i = 1
      · subst i
        simp [fresh, put, live.row, pAsk, pKey, pWorking, NativeDrain.issueMode] at queued
        subst queued
        exact ⟨rfl, vacant, pWorking, live.row, active⟩
      · simp [fresh, put, pAsk, pKey, Ne.symm hi] at queued
    · simp [Ne.symm hd] at queued
  · rintro i ⟨kind, id⟩ fired
    cases kind <;> cases fired

theorem commitStep (v : ParentCapacityControls.Variant) {s : RuleRunner.State} (ask : Nat)
    (live : TargetLive s) (authored : (world s).agents.personAskIntents ask = some pAsk)
    (fresh : (world s).dispatch.personAsks ask = none)
    (recorded : (s.native.drain.rows 1).effects (.personAsk, ask) = some ⟨ask, .personAsk, .a2, 0⟩)
    (active : (s.native.drain.ledger s.fleet 1).activeAt pWorking ⟨ask, .personAsk, .a2, 0⟩)
    (noReceipt : (s.native.drain.rows 1).receipts (.personAsk, ask) = none)
    (noDisposition : (s.native.drain.rows 1).dispositions (.personAsk, ask) = none) :
    RuleRunner.Step (rules v) s .dispatch (.fleet (commitLabel ask)) (askCommitted s ask) := by
  let t := (askCommitted s ask).fleet
  have edge : TimedFleet.Step s.fleet .dispatch (commitLabel ask) t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.commitAsk _ ask pAsk pWorking authored live.row rfl fresh) rfl) trivial trivial) trivial trivial
  have native : (rules v).permitsNativeFleet s (commitLabel ask) t := by
    rw [RuleRunner.Rules.permitsNativeFleet, live.configured]
    all_goals first
      | exact ⟨live.normal _, trivial⟩
      | (intro _ h; cases h)
  apply liftNative v edge live.unattached live.ungapped plainKept trivial native
  rw [RuleRunner.Rules.permitsDrainFleet, live.configured]
  refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ queued
    cases kind <;> cases queued
  · rintro i ⟨kind, id⟩ fired
    cases kind <;> try cases fired
    change (decide (ask = id ∧ (world s).dispatch.personAsks id = none) &&
      ((put (world s).dispatch.personAsks ask (some pAsk) id).any (fun a => decide (a.key.issue = i)))) = true at fired
    by_cases hd : id = ask
    · subst id
      by_cases hi : i = 1
      · subst i
        refine ⟨?_, fun absent => by rw [recorded] at absent; cases absent⟩
        intro effect stored
        rw [recorded] at stored
        cases stored
        exact ⟨pWorking, live.row, Or.inl active, noReceipt, noDisposition, trivial⟩
      · simp [fresh, put, pAsk, pKey, Ne.symm hi] at fired
    · simp [Ne.symm hd] at fired

theorem declareStep (v : ParentCapacityControls.Variant) {s : RuleRunner.State} (ask : Nat)
    (live : TargetLive s) (committed : (world s).dispatch.personAsks ask = some pAsk) :
    RuleRunner.Step (rules v) s .agent (.fleet (declareLabel ask)) (askDeclared s ask) := by
  let t := (askDeclared s ask).fleet
  have edge : TimedFleet.Step s.fleet .agent (declareLabel ask) t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.declarePersonWait _ ask 0 5 pAsk pWorking committed live.row rfl rfl live.architect live.held) rfl)
      trivial trivial) trivial trivial
  have native : (rules v).permitsNativeFleet s (declareLabel ask) t := by
    rw [RuleRunner.Rules.permitsNativeFleet, live.configured]
    all_goals first
      | exact ⟨live.normal _, pAsk, committed, rfl, live.current, live.slot, live.architect, Or.inl live.stamped⟩
      | (intro _ h; cases h)
  apply liftNative v edge live.unattached live.ungapped plainKept trivial native
  rw [RuleRunner.Rules.permitsDrainFleet, live.configured]
  refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ queued
    cases kind <;> cases queued
  · rintro _ ⟨kind, _⟩ fired
    cases kind <;> cases fired

theorem answerStep (v : ParentCapacityControls.Variant) {s : RuleRunner.State}
    (unattached : s.modeIssue = none) (committed : (world s).dispatch.personAsks 6 = some pAsk)
    (unanswered : (world s).dispatch.personAnswers 6 = none)
    (fresh : NativeDuties.FreshOwed s.native.duties s.fleet 7) :
    RuleRunner.Step (rules v) s .dispatch (.duties (.answer 6 7)) (askAnswered s) :=
  .duties _ trivial (.answer _ _ _ 6 7 pAsk committed unanswered fresh)
    (by intro _ h; rw [unattached] at h; cases h)

theorem registerStep (v : ParentCapacityControls.Variant) {s : RuleRunner.State} (ask : Nat)
    (live : TargetLive s) (intent : (world s).agents.personWaitIntents 1 = some ask)
    (unrecorded : (world s).daemon.personWaits 1 = none)
    (committed : (world s).dispatch.personAsks ask = some pAsk) :
    RuleRunner.Step (rules v) s .daemon (.fleet registerLabel) (waitRegistered s ask) := by
  let t := (waitRegistered s ask).fleet
  have edge : TimedFleet.Step s.fleet .daemon registerLabel t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.acceptPersonWait _ 1 ask intent unrecorded) rfl) trivial trivial) trivial trivial
  have waits : t.fleet.engine.world.daemon.personWaits 1 = some ask := by
    show put (world s).daemon.personWaits 1 (some ask) 1 = some ask
    simp [put]
  have native : (rules v).permitsNativeFleet s registerLabel t := by
    rw [RuleRunner.Rules.permitsNativeFleet, live.configured]
    all_goals first
      | exact ⟨live.normal _, ask, pAsk, intent, committed, rfl, waits, live.current, live.slot⟩
      | (intro _ h; cases h)
  apply liftNative v edge live.unattached live.ungapped plainKept trivial native
  rw [RuleRunner.Rules.permitsDrainFleet, live.configured]
  refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ queued
    cases kind <;> cases queued
  · rintro _ ⟨kind, _⟩ fired
    cases kind <;> cases fired

/-! ### The target's states -/

def pAskAuthored : RuleRunner.State := askAuthored pAwake 6
def pAskCommitted : RuleRunner.State := askCommitted pAskAuthored 6
def pAskDeclared : RuleRunner.State := askDeclared pAskCommitted 6
def pAnswered : RuleRunner.State := askAnswered pAskDeclared
def pWaiting : RuleRunner.State := waitRegistered pAnswered 6
def pWoken : RuleRunner.State := R12b.wakeResult pWaiting 1 false
def pReaskAuthored : RuleRunner.State := askAuthored pWoken 8
def pReaskCommitted : RuleRunner.State := askCommitted pReaskAuthored 8
def pReaskDeclared : RuleRunner.State := askDeclared pReaskCommitted 8
def pRewaiting : RuleRunner.State := waitRegistered pReaskDeclared 8

def workIntake : NativeDuties.State :=
  { pRewaiting.native.duties with
    reads := put pRewaiting.native.duties.reads (.work 7, 5) (some pKey) }

def pDelivered : RuleRunner.State :=
  let s := pRewaiting
  { s with
    fleet := NativeDuties.deliver s.fleet (.work 7) 5
    native := s.native.captureDutyInput workIntake s.native.finalization (.work 7) 5 s.fleet.now }

def childCreated : RuleRunner.State :=
  let s := pDelivered
  capture s createChildLabel (withWorld s { (world s) with
    dispatch := (world s).dispatch.createIssue 2 (some 1) todoRow })

def childEligible : RuleRunner.State :=
  let s := childCreated
  capture s eligibleChildLabel { s.fleet with fleet := { (fleet s) with engine := { (fleet s).engine with
    eligibleSince := put (fleet s).engine.eligibleSince childKey (some 0) } } }

def childDue : RuleRunner.State :=
  let s := childEligible
  capture s .tick { s.fleet with now := 1 }

def pNudged : RuleRunner.State :=
  let s := childDue
  capture s nudgeLabel (withWorld s { (world s) with daemon := { (world s).daemon with
    nudged := put (world s).daemon.nudged 7 (some 1) } })

/-! ### Concrete edges -/

macro "target_live" : tactic =>
  `(tactic| exact ⟨rfl, rfl, rfl, rfl, rfl, List.mem_cons_self .., ⟨pRes, List.mem_cons_self .., rfl,
    Or.inr ⟨⟨0, 2⟩, rfl⟩⟩, ⟨rfl, rfl⟩, ⟨⟨pWorking, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩⟩)

theorem liveAwake : TargetLive pAwake := by target_live
theorem liveAskAuthored : TargetLive pAskAuthored := by target_live
theorem liveAskCommitted : TargetLive pAskCommitted := by target_live
theorem liveAskDeclared : TargetLive pAskDeclared := by target_live
theorem liveAnswered : TargetLive pAnswered := by target_live
theorem liveWoken : TargetLive pWoken := by target_live
theorem liveReaskAuthored : TargetLive pReaskAuthored := by target_live
theorem liveReaskCommitted : TargetLive pReaskCommitted := by target_live
theorem liveReaskDeclared : TargetLive pReaskDeclared := by target_live

theorem targetWakeEdge :
    RuleRunner.Step Original pWaiting .daemon (.fleet (wakeLabel 1)) pWoken ∧
    (world pWoken).daemon.personWaits 1 = none ∧ (fleet pWoken).hasAdmittedSlot pKey := by
  have edges := R12b.registeredWaitWakeResults pWaiting pKey 6
    ⟨pAsk, rfl, rfl, rfl, rfl, ⟨pWorking, rfl, rfl, Or.inl rfl⟩⟩ rfl
    ⟨pRes, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩ rfl rfl rfl ⟨pWorking, rfl, rfl, rfl, rfl, rfl⟩
  exact ⟨edges.1, edges.2.2.1, edges.2.2.2.1⟩

theorem deliverWorkStep (v : ParentCapacityControls.Variant) :
    RuleRunner.Step (rules v) pRewaiting .daemon (.dutyInput (.work 7) 5) pDelivered := by
  let s := pRewaiting
  have edge : NativeDuties.Step s.native.duties s.fleet s.native.finalization .daemon
      (.delivery (.work 7) 5) workIntake (NativeDuties.deliver s.fleet (.work 7) 5) s.native.finalization :=
    .delivery _ _ _ _ _ pKey ⟨⟨pKey, 0, 1⟩, rfl, rfl, rfl⟩ ⟨pWorking, rfl, rfl, Or.inl rfl⟩
      ⟨rfl, rfl⟩ ⟨rfl, trivial⟩
  have reader : s.nativeDutyReader pKey (.work 7) 5 :=
    Or.inl ⟨⟨pWorking, rfl, rfl, rfl, rfl, rfl⟩, Or.inl rfl⟩
  exact RuleRunner.Step.dutyInput (rules := rules v) s (.deliver edge) (by intro _ h; cases h)
    (s.intakeOfReader _ _ _ reader)

theorem createChildStep (v : ParentCapacityControls.Variant) :
    RuleRunner.Step (rules v) pDelivered .dispatch (.fleet createChildLabel) childCreated := by
  let s := pDelivered
  let t := childCreated.fleet
  have create : TimedFleet.Step s.fleet .dispatch createChildLabel t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.create _ 2 (some 1) todoRow rfl rfl) rfl)
      trivial trivial) trivial trivial
  apply liftNative v create rfl rfl plainKept trivial ⟨trivial, trivial⟩
  refine ⟨?_, ?_, ?_⟩
  · intro i x found
    by_cases new : i = 2
    · subst i
      cases found
    · have unchanged : (NativeDrain.world t).dispatch.issues i = (world s).dispatch.issues i := by
        change put (world s).dispatch.issues 2 (some { row := todoRow }) i = _
        simp [put, new]
      exact ⟨x, unchanged.trans found, rfl, rfl⟩
  · rintro i ⟨kind, id⟩ effect wrote; cases kind <;> cases wrote
  · rintro i ⟨kind, id⟩ wrote; cases kind <;> cases wrote

theorem eligibleChildStep (v : ParentCapacityControls.Variant) :
    RuleRunner.Step (rules v) childCreated .daemon (.fleet eligibleChildLabel) childEligible := by
  have actual : TimedFleet.Step childCreated.fleet .daemon eligibleChildLabel childEligible.fleet :=
    .base _ _ _ _ (.engine _ _ _ _ (.eligibleChild _ childKey 0 childTodo rfl rfl rfl rfl rfl) trivial trivial)
      trivial trivial
  apply liftNative v actual rfl rfl plainKept trivial ⟨trivial, trivial⟩
  refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect captured; cases kind <;> cases captured
  · rintro i ⟨kind, id⟩ fired; cases kind <;> cases fired

theorem childTickStep (v : ParentCapacityControls.Variant) :
    RuleRunner.Step (rules v) childEligible .daemon (.fleet .tick) childDue := by
  apply liftNative v (.tick childEligible.fleet) rfl rfl plainKept trivial ⟨trivial, trivial⟩
  refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect captured; cases kind <;> cases captured
  · rintro i ⟨kind, id⟩ fired; cases kind <;> cases fired

theorem nudgeStep (v : ParentCapacityControls.Variant) :
    RuleRunner.Step (rules v) childDue .daemon (.fleet nudgeLabel) pNudged := by
  let s := childDue
  let t := pNudged.fleet
  have actual : TimedFleet.Step s.fleet .daemon nudgeLabel t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.nudgeArchitect _ 7 1 ⟨pKey, 0, 1⟩ 5 rfl rfl (Nat.le_refl 1) rfl rfl) rfl) trivial trivial) trivial trivial
  have noInherited : ¬ s.pendingInheritedWorkerNudge 7 := by
    rintro ⟨_, _, _, found, _⟩
    cases found
  have native : (rules v).permitsNativeFleet s nudgeLabel t :=
    ⟨trivial, ⟨⟨pKey, 0, 1⟩, 5, rfl, rfl, ⟨pWorking, rfl, rfl, Or.inl rfl⟩, ⟨rfl, rfl⟩,
      ⟨⟨pWorking, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩⟩, rfl, noInherited, trivial⟩
  apply liftNative v actual rfl rfl plainKept trivial native
  refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect captured; cases kind <;> cases captured
  · rintro i ⟨kind, id⟩ fired; cases kind <;> cases fired

/-! ### The sender exchanges of the three earlier replies -/

def grant3 : RuleRunner.RequestRef := .grant 3
def stop4 : RuleRunner.RequestRef := .terminal 4
def grant5 : RuleRunner.RequestRef := .grant 5
def grantReply : RuleRunner.ReplyPayload := .grant (.committed ⟨0, 2⟩)
def stopReply : RuleRunner.ReplyPayload := .terminal .committed
def mail3 : RuleRunner.SenderState := CloseMail.received {} grant3 grantReply
def mail34 : RuleRunner.SenderState := CloseMail.received mail3 stop4 stopReply
def mailAll : RuleRunner.SenderState := CloseMail.received mail34 grant5 grantReply

theorem grant3Mail (v : ParentCapacityControls.Variant) :
    ComposedStep (rules v) pNudged {} .dispatch (.sender (.offer grant3)) (some (.offer grant3))
      pNudged (CloseMail.offered {} grant3) ∧
    ComposedStep (rules v) pNudged (CloseMail.offered {} grant3) .daemon (.sender (.arrive grant3))
      (some (.arrive grant3)) pNudged (CloseMail.arrived {} grant3) ∧
    ComposedStep (rules v) pNudged (CloseMail.arrived {} grant3) .daemon (.sender (.receive grant3))
      (some (.receive grant3)) pNudged mail3 :=
  CloseMail.exchange (rules := rules v) (s := pNudged) (before := {}) (req := grant3) (reply := grantReply)
    (fun _ h => by cases h) (by intro h; cases h) rfl (CloseMail.vacantEmpty grant3) rfl

theorem stop4Mail (v : ParentCapacityControls.Variant) :
    ComposedStep (rules v) pNudged mail3 .dispatch (.sender (.offer stop4)) (some (.offer stop4))
      pNudged (CloseMail.offered mail3 stop4) ∧
    ComposedStep (rules v) pNudged (CloseMail.offered mail3 stop4) .agent (.sender (.arrive stop4))
      (some (.arrive stop4)) pNudged (CloseMail.arrived mail3 stop4) ∧
    ComposedStep (rules v) pNudged (CloseMail.arrived mail3 stop4) .agent (.sender (.receive stop4))
      (some (.receive stop4)) pNudged mail34 :=
  CloseMail.exchange (rules := rules v) (s := pNudged) (before := mail3) (req := stop4) (reply := stopReply)
    (fun _ h => by cases h) (by intro h; cases h) rfl
    (CloseMail.receivedKeepsVacant (req := grant3) (reply := grantReply) (by decide) (CloseMail.vacantEmpty stop4)) rfl

theorem grant5Mail (v : ParentCapacityControls.Variant) :
    ComposedStep (rules v) pNudged mail34 .dispatch (.sender (.offer grant5)) (some (.offer grant5))
      pNudged (CloseMail.offered mail34 grant5) ∧
    ComposedStep (rules v) pNudged (CloseMail.offered mail34 grant5) .daemon (.sender (.arrive grant5))
      (some (.arrive grant5)) pNudged (CloseMail.arrived mail34 grant5) ∧
    ComposedStep (rules v) pNudged (CloseMail.arrived mail34 grant5) .daemon (.sender (.receive grant5))
      (some (.receive grant5)) pNudged mailAll :=
  CloseMail.exchange (rules := rules v) (s := pNudged) (before := mail34) (req := grant5) (reply := grantReply)
    (fun _ h => by cases h) (by intro h; cases h) rfl
    (CloseMail.receivedKeepsVacant (req := stop4) (reply := stopReply) (by decide)
      (CloseMail.receivedKeepsVacant (req := grant3) (reply := grantReply) (by decide)
        (CloseMail.vacantEmpty grant5))) rfl

/-! ### The prefix from the target's first ready to the fork cut -/

def askSample : Nat → RuleRunner.State
  | 0 => pAwake
  | 1 => pAskAuthored
  | 2 => pAskCommitted
  | 3 => pAskDeclared
  | 4 => pAnswered
  | 5 => pWaiting
  | 6 => pWoken
  | 7 => pReaskAuthored
  | 8 => pReaskCommitted
  | 9 => pReaskDeclared
  | 10 => pRewaiting
  | 11 => pDelivered
  | 12 => childCreated
  | 13 => childEligible
  | 14 => childDue
  | _ => pNudged

def askOwner : Nat → Part
  | 0 | 2 | 6 | 8 | 19 | 20 => .agent
  | 1 | 3 | 7 | 11 | 15 | 18 | 21 => .dispatch
  | _ => .daemon

def askEvent : Nat → RuleRunner.Event
  | 0 => .fleet (authorLabel 6)
  | 1 => .fleet (commitLabel 6)
  | 2 => .fleet (declareLabel 6)
  | 3 => .duties (.answer 6 7)
  | 4 => .fleet registerLabel
  | 5 => .fleet (wakeLabel 1)
  | 6 => .fleet (authorLabel 8)
  | 7 => .fleet (commitLabel 8)
  | 8 => .fleet (declareLabel 8)
  | 9 => .fleet registerLabel
  | 10 => .dutyInput (.work 7) 5
  | 11 => .fleet createChildLabel
  | 12 => .fleet eligibleChildLabel
  | 13 => .fleet .tick
  | 14 => .fleet nudgeLabel
  | 15 => .sender (.offer grant3)
  | 16 => .sender (.arrive grant3)
  | 17 => .sender (.receive grant3)
  | 18 => .sender (.offer stop4)
  | 19 => .sender (.arrive stop4)
  | 20 => .sender (.receive stop4)
  | 21 => .sender (.offer grant5)
  | 22 => .sender (.arrive grant5)
  | _ => .sender (.receive grant5)

def askSenderEvent : Nat → Option RuleRunner.SenderAction
  | 15 => some (.offer grant3)
  | 16 => some (.arrive grant3)
  | 17 => some (.receive grant3)
  | 18 => some (.offer stop4)
  | 19 => some (.arrive stop4)
  | 20 => some (.receive stop4)
  | 21 => some (.offer grant5)
  | 22 => some (.arrive grant5)
  | 23 => some (.receive grant5)
  | _ => none

def askMail : Nat → RuleRunner.SenderState
  | 16 => CloseMail.offered {} grant3
  | 17 => CloseMail.arrived {} grant3
  | 18 => mail3
  | 19 => CloseMail.offered mail3 stop4
  | 20 => CloseMail.arrived mail3 stop4
  | 21 => mail34
  | 22 => CloseMail.offered mail34 grant5
  | 23 => CloseMail.arrived mail34 grant5
  | 24 => mailAll
  | _ => {}

theorem askStep (v : ParentCapacityControls.Variant) (n : Nat) (within : n < 15) :
    RuleRunner.Step (rules v) (askSample n) (askOwner n) (askEvent n) (askSample (n + 1)) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later
  · exact authorStep v (s := pAwake) 6 liveAwake rfl rfl ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩
  · exact commitStep v (s := pAskAuthored) 6 liveAskAuthored rfl rfl rfl
      ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩ rfl rfl
  · exact declareStep v (s := pAskCommitted) 6 liveAskCommitted rfl
  · exact answerStep v (s := pAskDeclared) rfl rfl rfl ⟨rfl, rfl⟩
  · exact registerStep v (s := pAnswered) 6 liveAnswered rfl rfl rfl
  · exact liftFleet v targetWakeEdge.1 plainKept
  · exact authorStep v (s := pWoken) 8 liveWoken rfl rfl ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩
  · exact commitStep v (s := pReaskAuthored) 8 liveReaskAuthored rfl rfl rfl
      ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩ rfl rfl
  · exact declareStep v (s := pReaskCommitted) 8 liveReaskCommitted rfl
  · exact registerStep v (s := pReaskDeclared) 8 liveReaskDeclared rfl rfl rfl
  · exact deliverWorkStep v
  · exact createChildStep v
  · exact eligibleChildStep v
  · exact childTickStep v
  · exact nudgeStep v
  · omega

/-- The target's own wake at relative sample 5, its unanswered second wait,
its read and nudged answer duty, the overdue child, and the mail exchange. -/
def askPrefix (v : ParentCapacityControls.Variant) : Prefix (rules v) 24 where
  state := askSample
  sender := askMail
  owner := askOwner
  event := askEvent
  senderEvent := askSenderEvent
  valid n within := by
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
      _ | _ | _ | _ | _ | _ | _ | _ | _ | later
    · exact CloseMail.normalLocalStep (askStep v 0 (by decide)) trivial
    · exact CloseMail.normalLocalStep (askStep v 1 (by decide)) trivial
    · exact CloseMail.normalLocalStep (askStep v 2 (by decide)) trivial
    · exact CloseMail.normalLocalStep (askStep v 3 (by decide)) trivial
    · exact CloseMail.normalLocalStep (askStep v 4 (by decide)) trivial
    · exact CloseMail.normalLocalStep (askStep v 5 (by decide)) trivial
    · exact CloseMail.normalLocalStep (askStep v 6 (by decide)) trivial
    · exact CloseMail.normalLocalStep (askStep v 7 (by decide)) trivial
    · exact CloseMail.normalLocalStep (askStep v 8 (by decide)) trivial
    · exact CloseMail.normalLocalStep (askStep v 9 (by decide)) trivial
    · exact CloseMail.normalLocalStep (askStep v 10 (by decide)) trivial
    · exact CloseMail.normalLocalStep (askStep v 11 (by decide)) trivial
    · exact CloseMail.normalLocalStep (askStep v 12 (by decide)) trivial
    · exact CloseMail.normalLocalStep (askStep v 13 (by decide)) trivial
    · exact CloseMail.normalLocalStep (askStep v 14 (by decide)) trivial
    · exact (grant3Mail v).1
    · exact (grant3Mail v).2.1
    · exact (grant3Mail v).2.2
    · exact (stop4Mail v).1
    · exact (stop4Mail v).2.1
    · exact (stop4Mail v).2.2
    · exact (grant5Mail v).1
    · exact (grant5Mail v).2.1
    · exact (grant5Mail v).2.2
    · omega

theorem askPrefixEnds (v : ParentCapacityControls.Variant) :
    (askPrefix v).state 0 = pAwake ∧ (askPrefix v).sender 0 = {} ∧
    (askPrefix v).state 24 = pNudged ∧ (askPrefix v).sender 24 = mailAll := ⟨rfl, rfl, rfl, rfl⟩

/-- The target parent's real wake: its registered wait at relative sample 5,
the wake label, the cleared wait and the held slot. -/
theorem targetWakeFacts :
    (world (askSample 5)).daemon.personWaits 1 = some 6 ∧
    (world (askSample 6)).daemon.personWaits 1 = none ∧
    (fleet (askSample 6)).hasAdmittedSlot pKey :=
  ⟨rfl, targetWakeEdge.2.1, targetWakeEdge.2.2⟩

#print axioms TargetLive.normal
#print axioms TargetLive.current
#print axioms authorStep
#print axioms commitStep
#print axioms declareStep
#print axioms answerStep
#print axioms registerStep
#print axioms liveAwake
#print axioms targetWakeEdge
#print axioms deliverWorkStep
#print axioms createChildStep
#print axioms eligibleChildStep
#print axioms childTickStep
#print axioms nudgeStep
#print axioms grant3Mail
#print axioms stop4Mail
#print axioms grant5Mail
#print axioms askStep
#print axioms askPrefix
#print axioms askPrefixEnds
#print axioms targetWakeFacts

end

end Engine.V7.Proofs.R12_20.TwoWaking
