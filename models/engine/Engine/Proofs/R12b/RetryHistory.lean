import Engine.Proofs.R12b.EarlyAnswerHistory
import Engine.Proofs.R12b.RetryCut

namespace Engine.V7.Proofs.R12b.RetryTrace

open Engine.V6 Contracts TimedFleet ReplayTrace

private def issue : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def workKey : V3.RequestKey := ⟨0, 1⟩
private def work : V3.WorkRequest := ⟨1, 9⟩
private def decision : AuthoredDecision := ⟨0, 3, key, 0, workKey, work⟩
private def debt : OwedRecord := ⟨key, 0, 1⟩
def duty : DispatchDuty := .commit 4 decision
private def stamp : OpaqueModeDrain.Effect := ⟨4, .workDecision, .a2, 0⟩

private def authorEvent : TimedFleet.Event := .base (.engine (.engine (.workDecided 4)))
def enqueueEvent : TimedFleet.Event := .base (.work (.enqueue 5 duty))
private def answerEvent : TimedFleet.Event := .base (.work (.answer 5))

private def withWorld (s : RuleRunner.State) (w : World) : TimedFleet.State :=
  { s.fleet with fleet := { (fleet s) with engine := { (fleet s).engine with world := w } } }

private def capture (s : RuleRunner.State) (e : TimedFleet.Event) (t : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := t, native := s.native.captureFleet s.fleet e t }

private def starting (merge : OpaqueMerge.State) : RuleRunner.State :=
  { EarlyAnswerTrace.early merge with request := some { id := 5 } }

private def authored (merge : OpaqueMerge.State) :=
  let s := starting merge
  capture s authorEvent (withWorld s { (world s) with agents := { (world s).agents with
    decisions := put (world s).agents.decisions 4 (some decision) } })

private def requestedFleet (merge : OpaqueMerge.State) : TimedFleet.State :=
  let s := authored merge
  { s.fleet with fleet := { (fleet s) with workRequests := put (fleet s).workRequests 5 (some duty) } }

def requested (merge : OpaqueMerge.State) := capture (authored merge) enqueueEvent (requestedFleet merge)

private def storedWork : V3.WorkRecord := put (fun _ => none) workKey (some work)

private def acceptedWorld (merge : OpaqueMerge.State) : World :=
  let s := requested merge
  { (world s) with dispatch := { (world s).dispatch with
    work := fun i => if i = 0 then storedWork else (world s).dispatch.work i
    decided := put (world s).dispatch.decided 4 (some work) } }

private def acceptedFleet (merge : OpaqueMerge.State) : TimedFleet.State :=
  let s := requested merge
  let t := withWorld s (acceptedWorld merge)
  { t with fleet := { t.fleet with workReplies := put t.fleet.workReplies 5 (some .committed) } }

def accepted (merge : OpaqueMerge.State) := capture (requested merge) answerEvent (acceptedFleet merge)

private def rules (v : RequestTransport.Variant) : Rules := { request := v }

private theorem typedAuthor (merge : OpaqueMerge.State) (v : RequestTransport.Variant) :
    RuleRunner.Step (rules v) (starting merge) .agent (.fleet authorEvent) (authored merge) := by
  let s := starting merge
  let t := (authored merge).fleet
  have permitted : (world s).decisionMayCommit decision issue := ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
  have author : TimedFleet.Step s.fleet .agent authorEvent t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.decideWork _ 4 debt issue decision
      rfl rfl rfl permitted rfl) rfl) trivial trivial) trivial trivial
  have drain : (rules v).permitsDrainFleet s authorEvent t := by
    refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect captured
      cases kind <;> try cases captured
      by_cases hi : i = 0 <;> by_cases hd : id = 4
      · subst i; subst id
        have eq : stamp = effect := Option.some.inj captured
        subst effect
        exact ⟨rfl, rfl, issue, rfl, (by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩
      all_goals
        change (if (decide (4 = id ∧ (none : Option AuthoredDecision) = none) &&
          ((put (fun _ => none) 4 (some decision) id).any (fun d => decide (d.key.issue = i))))
          then _ else none) = some effect at captured
        simp [hi, hd, Ne.symm, put, decision, key] at captured
    · rintro i ⟨kind, id⟩ fired
      cases kind <;> cases fired
  exact .fleet _ (.native author) (by intro _ impossible; cases impossible) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial⟩ drain

private theorem typedEnqueue (merge : OpaqueMerge.State) (v : RequestTransport.Variant) :
    RuleRunner.Step (rules v) (authored merge) .daemon (.fleet enqueueEvent) (requested merge) := by
  let s := authored merge
  have permit : (world s).workDecisionMayApply 4 decision issue :=
    ⟨rfl, rfl, rfl, rfl, Or.inl rfl, rfl, rfl, rfl, fun _ _ _ absent => by cases absent⟩
  have ready : duty.effect.ready (world s) :=
    ⟨debt, issue, storedWork, rfl, rfl, rfl, rfl, permit, rfl, rfl⟩
  have enqueue : TimedFleet.Step s.fleet .daemon enqueueEvent (requestedFleet merge) :=
    .base s.fleet .daemon (.work (.enqueue 5 duty)) (requestedFleet merge).fleet
      (.work s.fleet.fleet .daemon (.enqueue 5 duty) _
        (.enqueue (fleet s).work 5 duty ready rfl rfl (fun _ absent => by cases absent)) trivial) trivial trivial
  have drain : (rules v).permitsDrainFleet s enqueueEvent (requestedFleet merge) := by
    refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect captured
      cases kind <;> cases captured
    · rintro i ⟨kind, id⟩ fired
      cases kind <;> cases fired
  exact .fleet _ (.native enqueue) (by intro _ impossible; cases impossible) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial⟩ drain

private theorem typedAnswer (merge : OpaqueMerge.State) (v : RequestTransport.Variant) :
    RuleRunner.Step (rules v) (requested merge) .dispatch (.fleet answerEvent) (accepted merge) := by
  let s := requested merge
  let t := acceptedFleet merge
  have permit : (world s).workDecisionMayApply 4 decision issue :=
    ⟨rfl, rfl, rfl, rfl, Or.inl rfl, rfl, rfl, rfl, fun _ _ _ absent => by cases absent⟩
  have commit : Move (world s) .dispatch (.workCommitted 4 decision) (acceptedWorld merge) :=
    .commitWork _ 4 decision debt issue storedWork rfl rfl rfl rfl permit rfl rfl
  have answer : TimedFleet.Step s.fleet .dispatch answerEvent t :=
    .base s.fleet .dispatch (.work (.answer 5)) t.fleet
      (.work s.fleet.fleet .dispatch (.answer 5) _
        (.execute (fleet s).work 5 duty (acceptedWorld merge) rfl rfl commit) trivial) trivial trivial
  have drain : (rules v).permitsDrainFleet s answerEvent t := by
    refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect captured
      cases kind <;> cases captured
    · rintro i ⟨kind, id⟩ fired
      cases kind <;> try cases fired
      by_cases hd : id = 4
      · subst id
        have hi : i = 0 := by
          change decide (4 = 4 ∧ 0 = i ∧ some decision = some decision ∧
            (none : Option V3.WorkRequest) = none ∧ some work = some work) = true at fired
          simpa [eq_comm] using fired
        subst i
        refine ⟨?_, fun _ => rfl⟩
        intro effect found
        have same : stamp = effect := Option.some.inj found
        subst effect
        exact ⟨issue, rfl, Or.inl ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩, rfl, rfl, trivial⟩
      · have missing : (NativeDrain.world s.fleet).agents.decisions id = none := by
          change put (fun _ => none) 4 (some decision) id = none
          simp [put, hd]
        have linked : s.fleet.fleet.workRequests 5 = some duty := rfl
        simp [NativeDrain.captureCommit, answerEvent, linked, duty, Ne.symm hd, missing] at fired
  exact .fleet _ (.native answer) (by intro _ impossible; cases impossible) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial⟩ drain

private def onWire (merge : OpaqueMerge.State) : RuleRunner.State :=
  { accepted merge with request := some { id := 5, wire := some .committed } }

def lost (merge : OpaqueMerge.State) : RuleRunner.State :=
  { onWire merge with request := some { id := 5, timedOut := true, retained := some .committed } }

private def retried (merge : OpaqueMerge.State) : RuleRunner.State :=
  { lost merge with request := some { id := 5, retained := some .committed } }

private def resent (merge : OpaqueMerge.State) : RuleRunner.State :=
  { retried merge with request := some { id := 5, retained := some .committed, wire := some .committed } }

def recovered (merge : OpaqueMerge.State) : RuleRunner.State :=
  { resent merge with request := some { id := 5, receipt := some .committed } }

/-- The durable worker request and its captured receipt, not merely the
Dispatch work-table row, authorize the exact worker on the recovered run. -/
theorem recoveredWorkerAuthorization (merge : OpaqueMerge.State) :
    RuleRunner.currentWorkerAuthorization (recovered merge).native.drain (recovered merge).fleet key 9 :=
  ⟨workKey, work, rfl, rfl, rfl, issue, 4, decision, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

#print axioms recoveredWorkerAuthorization

/-- Dispatch commits the actual authored work request, sends its durable reply,
and then the wire drops it. Neither the commitment nor its operation changes
when either transport policy takes the same loss. -/
theorem authoredWorkLosesDurableReply (merge : OpaqueMerge.State) (v : RequestTransport.Variant) :
    ∃ first second wire,
      RuleRunner.Step (rules v) (starting merge) .agent (.fleet authorEvent) first ∧
      RuleRunner.Step (rules v) first .daemon (.fleet enqueueEvent) second ∧
      RuleRunner.Step (rules v) second .dispatch (.fleet answerEvent) (accepted merge) ∧
      RuleRunner.Step (rules v) (accepted merge) .dispatch (.request (.publish 5)) wire ∧
      RuleRunner.Step (rules v) wire .daemon (.request (.lose 5)) (lost merge) ∧
      (world (lost merge)).dispatch.work 0 workKey = some work ∧
      (fleet (lost merge)).workReplies 5 = some .committed := by
  exact ⟨_, _, onWire merge, typedAuthor merge v, typedEnqueue merge v, typedAnswer merge v,
    .request _ rfl (.publish _ duty .committed rfl rfl rfl rfl rfl),
    .request _ rfl (.lose _ .committed rfl rfl), rfl, rfl⟩

/-- The original retries the same ID, republishes the committed record, and
receives that record. It cannot obtain a fresh operation through a retry. -/
theorem receivesRetriedAuthoredReply (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (lost merge) .daemon (.request (.retry 5)) (retried merge) ∧
    RuleRunner.Step Original (retried merge) .dispatch (.request (.publish 5)) (resent merge) ∧
    RuleRunner.Step Original (resent merge) .daemon (.request (.receive 5)) (recovered merge) ∧
    (recovered merge).request = some { id := 5, receipt := some .committed } := by
  exact ⟨.request _ rfl (.retry _ 5 duty rfl (Or.inl ⟨⟨rfl, rfl, rfl⟩, by decide⟩)),
    .request _ rfl (.publish _ duty .committed rfl rfl rfl rfl rfl),
    .request _ rfl (.receive _ .committed rfl rfl), rfl⟩

private def mount (s : RuleRunner.State) : RuleRunner.State :=
  { s with request := some { id := 5 } }

private inductive BeforeWire : RuleRunner.Event → Prop where
  | fleet (e : TimedFleet.Event) : BeforeWire (.fleet e)
  | eligibility (q : RuleRunner.EligibilityVerdict) : BeforeWire (.eligibility q)
  | ingress (id : SessionId) : BeforeWire (.ingress (.ready id))
  | ready (id : SessionId) : BeforeWire (.acceptReady id)
  | answer (id owed : Nat) : BeforeWire (.duties (.answer id owed))

private theorem mountedStep (v : RequestTransport.Variant) {s t : RuleRunner.State} {p e}
    (kind : BeforeWire e) (edge : RuleRunner.Step Original s p e t) :
    RuleRunner.Step (rules v) (mount s) p e (mount t) := by
  cases kind with
  | fleet e =>
    cases edge with
    | fleet move mode gap permits parent native drain => exact .fleet _ move mode gap permits parent native drain
    | admission move mode gap permits parent native drain => exact .admission _ move mode gap permits parent native drain
    | parent move mode gap permits native drain => exact .parent _ move mode gap permits native drain
    | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault
  | eligibility q =>
    cases edge
    exact .eligibility _ _ (by assumption) (by assumption) (by assumption) (by assumption) (by assumption) (by assumption)
  | ingress id =>
    cases edge
    exact .ingress _ _ (by assumption)
  | ready id =>
    cases edge
    exact .acceptReady _ _ _ _ (by assumption) (by assumption) (by assumption) (by assumption)
      (by assumption) (by assumption) (by assumption) (by assumption)
  | answer id owed =>
    cases edge
    exact .duties _ trivial (by assumption) (by assumption)

private def sample (merge : OpaqueMerge.State) : Nat → RuleRunner.State
  | 0 => mount (RuleRunner.grantLaunchState merge 0)
  | 1 => mount (RuleRunner.grantLaunchState merge 1)
  | 2 => mount (RuleRunner.grantLaunchState merge 2)
  | 3 => mount (RuleRunner.grantLaunchState merge 3)
  | 4 => mount (RuleRunner.grantLaunchState merge 4)
  | 5 => mount (RuleRunner.grantLaunchState merge 5)
  | 6 => mount (RuleRunner.grantLaunchState merge 6)
  | 7 => mount (configuredReady merge)
  | 8 => mount (EarlyAnswerTrace.sample merge 0)
  | 9 => mount (EarlyAnswerTrace.sample merge 1)
  | 10 => mount (EarlyAnswerTrace.sample merge 2)
  | 11 => mount (EarlyAnswerTrace.sample merge 3)
  | 12 => starting merge
  | 13 => authored merge
  | 14 => requested merge
  | 15 => accepted merge
  | 16 => onWire merge
  | _ => lost merge

private def event : Nat → RuleRunner.Event
  | 0 => RuleRunner.grantLaunchEvent 0
  | 1 => RuleRunner.grantLaunchEvent 1
  | 2 => RuleRunner.grantLaunchEvent 2
  | 3 => RuleRunner.grantLaunchEvent 3
  | 4 => RuleRunner.grantLaunchEvent 4
  | 5 => RuleRunner.grantLaunchEvent 5
  | 6 => .ingress (.ready 3)
  | 7 => .acceptReady 3
  | 8 => EarlyAnswerTrace.event 0
  | 9 => EarlyAnswerTrace.event 1
  | 10 => EarlyAnswerTrace.event 2
  | 11 => EarlyAnswerTrace.event 3
  | 12 => .fleet authorEvent
  | 13 => .fleet enqueueEvent
  | 14 => .fleet answerEvent
  | 15 => .request (.publish 5)
  | _ => .request (.lose 5)

private def owner : Nat → Part
  | 0 | 1 | 3 | 9 | 11 | 14 | 15 => .dispatch
  | 8 | 10 | 12 => .agent
  | _ => .daemon

private theorem actual (merge : OpaqueMerge.State) (v : RequestTransport.Variant) (n : Nat)
    (within : n < 17) : RuleRunner.Step (rules v) (sample merge n) (owner n) (event n) (sample merge (n + 1)) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later
  · exact mountedStep v (.fleet _) (RuleRunner.grantLaunchStep merge 0 (by decide))
  · exact mountedStep v (.eligibility _) (RuleRunner.grantLaunchStep merge 1 (by decide))
  · exact mountedStep v (.fleet _) (RuleRunner.grantLaunchStep merge 2 (by decide))
  · exact mountedStep v (.fleet _) (RuleRunner.grantLaunchStep merge 3 (by decide))
  · exact mountedStep v (.fleet _) (RuleRunner.grantLaunchStep merge 4 (by decide))
  · exact mountedStep v (.fleet _) (RuleRunner.grantLaunchStep merge 5 (by decide))
  · exact mountedStep v (.ingress 3) (configuredArchitectStarts merge).1
  · exact mountedStep v (.ready 3) (configuredArchitectStarts merge).2
  · exact mountedStep v (.fleet _) (EarlyAnswerTrace.authoredAskStep merge false 0 (by decide))
  · exact mountedStep v (.fleet _) (EarlyAnswerTrace.authoredAskStep merge false 1 (by decide))
  · exact mountedStep v (.fleet _) (EarlyAnswerTrace.authoredAskStep merge false 2 (by decide))
  · exact mountedStep v (.answer 2 4) (EarlyAnswerTrace.authoredAskStep merge false 3 (by decide))
  · exact typedAuthor merge v
  · exact typedEnqueue merge v
  · exact typedAnswer merge v
  · exact .request _ rfl (.publish _ duty .committed rfl rfl rfl rfl rfl)
  · exact .request _ rfl (.lose _ .committed rfl rfl)
  · omega

/-- The request cursor is empty at configured boot, and the same finite
history reaches a lost, unreceived reply on each transport policy. -/
def lostPrefix (merge : OpaqueMerge.State) (v : RequestTransport.Variant) :
    FairContinuation.Prefix (rules v) 17 where
  state := sample merge
  sender _ := {}
  owner := owner
  event := event
  senderEvent _ := none
  valid n bound := by
    refine ⟨actual merge v n bound, rfl, ?_⟩
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later <;>
      first
      | exact Or.inr (Or.inl trivial)
      | exact Or.inr (Or.inr ⟨.ready 3, rfl, Or.inl rfl⟩)
      | omega

theorem lostPrefixSameTrace (merge : OpaqueMerge.State) :
    ∀ n, (lostPrefix merge .original).state n = (lostPrefix merge .dropsTimedOutRetry).state n ∧
      (lostPrefix merge .original).sender n = (lostPrefix merge .dropsTimedOutRetry).sender n ∧
      (lostPrefix merge .original).owner n = (lostPrefix merge .dropsTimedOutRetry).owner n ∧
      (lostPrefix merge .original).event n = (lostPrefix merge .dropsTimedOutRetry).event n := by
  intro n
  exact ⟨rfl, rfl, rfl, rfl⟩

def prefixEntries : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility RuleRunner.grantLaunchVerdict)
  | 6 => some (.ready 3)
  | 8 => (timedEvent (EarlyAnswerTrace.event 0)).map .agent
  | 10 => (timedEvent (EarlyAnswerTrace.event 2)).map .agent
  | 11 => some (.personAnswer 2 0)
  | 12 => some (.agent authorEvent)
  | 16 => some (.wireLoss 5)
  | _ => none

def prefixInput : InputTrace :=
  FairContinuation.sampleScript prefixEntries (fun _ => true) {}

theorem prefixMatches : MatchedArrivals prefixInput prefixInput 17 true :=
  FairContinuation.sampleScriptMatches (fun _ _ => rfl) (fun _ _ _ _ => rfl)

/-- The common script contains the actual source labels of this prefix;
neither arm can take a retained-reply replay from it. -/
theorem prefixNativeInputs (merge : OpaqueMerge.State) (v : RequestTransport.Variant) :
    (∀ n < 17, ∀ entry, nativeInputAt ((lostPrefix merge v).event n) = some entry →
      prefixInput.at n = some entry) ∧
    (∀ n < 17, ∀ entry, entry.isNativeIntake → prefixInput.at n = some entry →
      nativeInputAt ((lostPrefix merge v).event n) = some entry) ∧
    (∀ n id reply, prefixInput.at n ≠ some (.workReplyReplay id reply)) := by
  have atPrefix n : prefixInput.at n = prefixEntries n := by simp [prefixInput]
  refine ⟨?_, ?_, ?_⟩
  · intro n within entry taken
    rw [atPrefix]
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later <;>
      first | (cases taken <;> rfl) | omega
  · intro n within entry native arrived
    rw [atPrefix] at arrived
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later <;>
      first | (cases arrived <;> first | rfl | cases native) | omega
  · intro n id reply arrived
    rw [atPrefix] at arrived
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later <;> cases arrived

private def retryRules (faulty : Bool) : Rules :=
  rules (if faulty then .dropsTimedOutRetry else .original)

private def rebootLabel : TimedFleet.Event := .base (.engine (.engine .reboot))

private def rebootResult (s : RuleRunner.State) : TimedFleet.State :=
  s.fleet.afterBase (.engine (.engine .reboot)) s.fleet.fleet

private def reboots : Nat → RuleRunner.State → RuleRunner.State
  | 0, s => s
  | n + 1, s =>
    let before := reboots n s
    capture before rebootLabel (rebootResult before)

private theorem canReboot {s : RuleRunner.State} (attached : s.modeIssue = none)
    (ungapped : s.gap = none) (quiet : s.native.pendingInput = none) (config : s.native.limits = some {}) :
    RuleRunner.Step (retryRules true) s .daemon (.fleet rebootLabel) (capture s rebootLabel (rebootResult s)) := by
  have actual : TimedFleet.Step s.fleet .daemon rebootLabel (rebootResult s) :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.reboot _) rfl) trivial trivial) trivial trivial
  have native : (retryRules true).permitsNativeFleet s rebootLabel (rebootResult s) := by
    simp [RuleRunner.Rules.permitsNativeFleet, RuleRunner.Rules.allowsNormal, config, quiet, rebootLabel]
  have drain : (retryRules true).permitsDrainFleet s rebootLabel (rebootResult s) := by
    simp only [RuleRunner.Rules.permitsDrainFleet, config]
    refine ⟨fun _ x seen => ⟨x, seen, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ queued; cases kind <;> cases queued
    · rintro _ ⟨kind, _⟩ queued; cases kind <;> cases queued
  exact .fleet _ (.native actual) (by intro i h; rw [attached] at h; cases h)
    ungapped trivial (Or.inl rfl) native drain

private def afterFork (merge : OpaqueMerge.State) (faulty : Bool) : Nat → RuleRunner.State
  | 17 => lost merge
  | 18 => if faulty then reboots 1 (lost merge) else retried merge
  | 19 => if faulty then reboots 2 (lost merge) else resent merge
  | _ => if faulty then reboots 3 (lost merge) else recovered merge

private def retryState (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) : RuleRunner.State :=
  if n < 17 then sample merge n else afterFork merge faulty n

private def retryEvent (faulty : Bool) (n : Nat) : RuleRunner.Event :=
  if n < 17 then event n else
    if faulty then .fleet rebootLabel else
      match n with
      | 17 => .request (.retry 5)
      | 18 => .request (.publish 5)
      | _ => .request (.receive 5)

private def retryOwner (faulty : Bool) (n : Nat) : Part :=
  if n < 17 then owner n else if faulty then .daemon else if n = 18 then .dispatch else .daemon

private theorem retryStateBefore (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) (early : n ≤ 17) :
    retryState merge faulty n = sample merge n := by
  by_cases pre : n < 17
  · simp only [retryState, ite_eq_left pre]
  · have same : n = 17 := by omega
    subst n
    rfl

private theorem retryHistoryValid (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) (inside : n < 20) :
    ComposedStep (retryRules faulty) (retryState merge faulty n) {} (retryOwner faulty n)
      (retryEvent faulty n) none (retryState merge faulty (n + 1)) {} := by
  by_cases early : n < 17
  · rw [retryStateBefore merge faulty n (by omega), retryStateBefore merge faulty (n + 1) (by omega)]
    simp only [retryEvent, retryOwner, ite_eq_left early]
    exact (lostPrefix merge (if faulty then .dropsTimedOutRetry else .original)).valid n early
  · have point : n = 17 ∨ n = 18 ∨ n = 19 := by omega
    rcases point with rfl | rfl | rfl
    · cases faulty
      · exact ⟨(receivesRetriedAuthoredReply merge).1, rfl, Or.inr (Or.inl trivial)⟩
      · exact ⟨canReboot rfl rfl rfl rfl, rfl, Or.inr (Or.inl trivial)⟩
    · cases faulty
      · exact ⟨(receivesRetriedAuthoredReply merge).2.1, rfl, Or.inr (Or.inl trivial)⟩
      · exact ⟨canReboot rfl rfl rfl rfl, rfl, Or.inr (Or.inl trivial)⟩
    · cases faulty
      · exact ⟨(receivesRetriedAuthoredReply merge).2.2.1, rfl, Or.inr (Or.inl trivial)⟩
      · exact ⟨canReboot rfl rfl rfl rfl, rfl, Or.inr (Or.inl trivial)⟩

/-- The original consumes the same durable reply. The mutant keeps the
unanswered lost cursor and takes no replay or extra environmental input. -/
def retryComparisonPrefix (merge : OpaqueMerge.State) (faulty : Bool) : FairContinuation.Prefix (retryRules faulty) 20 :=
  ⟨retryState merge faulty, fun _ => {}, retryOwner faulty, retryEvent faulty, fun _ => none,
    retryHistoryValid merge faulty⟩

theorem retryComparisonPrefixWitness (merge : OpaqueMerge.State) :
    (∀ n ≤ 17, (retryComparisonPrefix merge false).state n = (retryComparisonPrefix merge true).state n) ∧
      (∀ n < 17, (retryComparisonPrefix merge false).event n = (retryComparisonPrefix merge true).event n) ∧
      ((retryComparisonPrefix merge false).state 20).request = some { id := 5, receipt := some .committed } ∧
      ((retryComparisonPrefix merge true).state 20).request = some { id := 5, timedOut := true, retained := some .committed } := by
  refine ⟨?_, ?_, rfl, rfl⟩
  · intro n early
    exact (retryStateBefore merge false n early).trans (retryStateBefore merge true n early).symm
  · intro n early
    change retryEvent false n = retryEvent true n
    simp only [retryEvent, ite_eq_left early]

private def wrongIdRules (faulty : Bool) : Rules :=
  rules (if faulty then .removesRetryContract else .original)

private def wrongIdEvent (faulty : Bool) (n : Nat) : RuleRunner.Event :=
  if faulty ∧ n = 17 then .request (.retry 6) else retryEvent false n

private theorem wrongIdValid (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) (inside : n < 20) :
    ComposedStep (wrongIdRules faulty) (retryState merge false n) {} (retryOwner false n)
      (wrongIdEvent faulty n) none (retryState merge false (n + 1)) {} := by
  by_cases early : n < 17
  · rw [retryStateBefore merge false n (by omega), retryStateBefore merge false (n + 1) (by omega)]
    have notFork : n ≠ 17 := by omega
    simp only [wrongIdEvent, notFork, and_false, ite_false, retryEvent, retryOwner, ite_eq_left early]
    exact (lostPrefix merge (if faulty then .removesRetryContract else .original)).valid n early
  · have index : n = 17 ∨ n = 18 ∨ n = 19 := by omega
    rcases index with rfl | rfl | rfl
    · cases faulty
      · exact ⟨(receivesRetriedAuthoredReply merge).1, rfl, Or.inr (Or.inl trivial)⟩
      · exact ⟨.request _ rfl (.retry _ 6 duty rfl (Or.inr ⟨rfl, Or.inr ⟨rfl, by decide⟩⟩)),
          rfl, Or.inr (Or.inl trivial)⟩
    · cases faulty <;> exact ⟨.request _ rfl (.publish _ duty .committed rfl rfl rfl rfl rfl),
        rfl, Or.inr (Or.inl trivial)⟩
    · cases faulty <;> exact ⟨.request _ rfl (.receive _ .committed rfl rfl),
        rfl, Or.inr (Or.inl trivial)⟩

/-- The same authored request, wire loss, and durable reply occur in both
arms; the faulty arm retries a different transport ID at the common fork. -/
def wrongIdPrefix (merge : OpaqueMerge.State) (faulty : Bool) :
    FairContinuation.Prefix (wrongIdRules faulty) 20 :=
  ⟨retryState merge false, fun _ => {}, retryOwner false, wrongIdEvent faulty, fun _ => none,
    wrongIdValid merge faulty⟩

theorem wrongIdPrefixWitness (merge : OpaqueMerge.State) :
    (∀ n, (wrongIdPrefix merge false).state n = (wrongIdPrefix merge true).state n) ∧
    (∀ n < 17, (wrongIdPrefix merge false).event n = (wrongIdPrefix merge true).event n) ∧
    (wrongIdPrefix merge false).event 17 = .request (.retry 5) ∧
    (wrongIdPrefix merge true).event 17 = .request (.retry 6) ∧
    ∀ faulty, ((wrongIdPrefix merge faulty).state 20).request = some { id := 5, receipt := some .committed } := by
  refine ⟨fun _ => rfl, ?_, rfl, rfl, fun _ => rfl⟩
  intro n early
  have notFork : n ≠ 17 := by omega
  simp [wrongIdPrefix, wrongIdEvent, notFork]

#print axioms wrongIdPrefix
#print axioms wrongIdPrefixWitness

#print axioms retryComparisonPrefix
#print axioms retryComparisonPrefixWitness

#print axioms prefixMatches
#print axioms prefixNativeInputs

#print axioms lostPrefixSameTrace
#print axioms lostPrefix

#print axioms authoredWorkLosesDurableReply
#print axioms receivesRetriedAuthoredReply

private def reportFault : Rules := { fleet := .dropsReportObligation }

private theorem reportHistoryFleet {s t : RuleRunner.State} {p e}
    (move : RuleRunner.Step Original s p (.fleet e) t)
    (native : reportFault.permitsNativeFleet s e t.fleet) :
    RuleRunner.Step reportFault s p (.fleet e) t := by
  cases move with
  | fleet move mode gap allowed parent _ drain =>
    exact .fleet _ (.native (Audit.originalStep move)) mode gap allowed parent native drain
  | admission move mode gap allowed parent _ drain =>
    exact .admission _ move mode gap allowed parent native drain
  | parent move mode gap allowed _ drain =>
    exact .parent _ move mode gap allowed native drain
  | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

private theorem reportHistoryEligibility {s t : RuleRunner.State} {v : RuleRunner.EligibilityVerdict}
    (move : RuleRunner.Step Original s .dispatch (.eligibility v) t) :
    RuleRunner.Step reportFault s .dispatch (.eligibility v) t := by
  cases move
  exact .eligibility _ _ (by assumption) (.native (Audit.originalStep (by assumption)))
    (by assumption) (by assumption) (by assumption) (by assumption)

private theorem reportHistoryReady {s t : RuleRunner.State} {p id}
    (move : RuleRunner.Step Original s p (.acceptReady id) t) :
    RuleRunner.Step reportFault s p (.acceptReady id) t := by
  cases move
  expose_names
  have legal := ‹Original.authorizesReady _ _›
  have kept : reportFault.authorizesReady s ticket :=
    ⟨Or.inl (legal.1.resolve_right (fun fault => by cases fault.1)), legal.2⟩
  exact .acceptReady _ _ _ _ (by assumption) (by assumption) (by assumption) kept
    (by assumption) (by assumption) (by assumption) (by assumption)

private theorem initialReportHistoryStep (merge : OpaqueMerge.State) (n : Nat) (early : n < 17) :
    RuleRunner.Step reportFault (sample merge n) (owner n) (event n) (sample merge (n + 1)) := by
  have atStep := actual merge .original n early
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later
  · exact reportHistoryFleet atStep ⟨trivial, trivial⟩
  · exact reportHistoryEligibility atStep
  · exact reportHistoryFleet atStep ⟨trivial, trivial⟩
  · exact reportHistoryFleet atStep ⟨trivial, trivial⟩
  · exact reportHistoryFleet atStep ⟨trivial, trivial, reportFault.permitsEpochZero _ _ rfl,
      Or.inl ⟨issue, rfl, rfl, rfl, rfl, rfl⟩, fun _ _ _ absent => by cases absent⟩
  · apply reportHistoryFleet atStep
    refine ⟨trivial, trivial, ?_⟩
    intro a found
    have same : (⟨key, .architect, .pending⟩ : Attempt) = a := Option.some.inj found
    subst a
    exact ⟨Or.inl ⟨issue, rfl, rfl, Or.inl rfl⟩, reportFault.permitsEpochZero _ _ rfl⟩
  · exact .ingress _ _ rfl
  · exact reportHistoryReady atStep
  · apply reportHistoryFleet atStep
    exact ⟨trivial, _, rfl, ⟨issue, rfl, rfl, Or.inl rfl⟩,
      ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩, ⟨rfl, rfl⟩,
      Or.inl ⟨⟨issue, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩⟩
  · exact reportHistoryFleet atStep ⟨trivial, trivial⟩
  · apply reportHistoryFleet atStep
    exact ⟨trivial, _, rfl, rfl, ⟨issue, rfl, rfl, Or.inl rfl⟩,
      ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩, ⟨rfl, rfl⟩,
      Or.inl ⟨⟨issue, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩⟩
  · cases atStep
    exact .duties _ trivial (by assumption) (by assumption)
  · exact reportHistoryFleet atStep ⟨trivial, trivial⟩
  · exact reportHistoryFleet atStep ⟨trivial, trivial⟩
  · exact reportHistoryFleet atStep ⟨trivial, trivial⟩
  · exact .request _ rfl (.publish _ duty .committed rfl rfl rfl rfl rfl)
  · exact .request _ rfl (.lose _ .committed rfl rfl)
  · omega

private theorem reportHistoryValid (merge : OpaqueMerge.State) (n : Nat) (within : n < 20) :
    ComposedStep reportFault (retryState merge false n) {} (retryOwner false n)
      (retryEvent false n) none (retryState merge false (n + 1)) {} := by
  by_cases early : n < 17
  · have original := (lostPrefix merge .original).valid n early
    rw [retryStateBefore merge false n (by omega), retryStateBefore merge false (n + 1) (by omega)]
    simp only [retryEvent, retryOwner, ite_eq_left early]
    have allowed := original.2.2
    change RuleRunner.NativeUrgency.permits Original (sample merge n) (event n) at allowed
    refine ⟨initialReportHistoryStep merge n early, original.2.1, ?_⟩
    cases pending : (sample merge n).native.pendingInput with
    | none => exact Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, pending]))
    | some incoming =>
      cases incoming <;> simpa [RuleRunner.NativeUrgency.permits, RuleRunner.Rules.allowsNormal,
        reportFault, Original, pending] using allowed
  · have index : n = 17 ∨ n = 18 ∨ n = 19 := by omega
    rcases index with rfl | rfl | rfl
    · exact ⟨.request _ rfl (.retry _ 5 duty rfl (Or.inl ⟨⟨rfl, rfl, rfl⟩, by decide⟩)),
        rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨.request _ rfl (.publish _ duty .committed rfl rfl rfl rfl rfl), rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨.request _ rfl (.receive _ .committed rfl rfl), rfl, Or.inr (Or.inl trivial)⟩

/-- Both report variants reach the same previously committed work from actual
configured boot, before any report has been offered. -/
def reportWorkPrefix (merge : OpaqueMerge.State) (faulty : Bool) :
    FairContinuation.Prefix (if faulty then reportFault else Original) 20 :=
  match faulty with
  | false => retryComparisonPrefix merge false
  | true => ⟨retryState merge false, fun _ => {}, retryOwner false, retryEvent false, fun _ => none,
      reportHistoryValid merge⟩

theorem reportWorkPrefixEnds (merge : OpaqueMerge.State) (faulty : Bool) :
    (reportWorkPrefix merge faulty).state 20 = recovered merge := by cases faulty <;> rfl

#print axioms reportWorkPrefix
#print axioms reportWorkPrefixEnds

end Engine.V7.Proofs.R12b.RetryTrace
