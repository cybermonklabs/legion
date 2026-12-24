import Engine.Proofs.R12b.RecoveredDecisionFork
import Engine.Proofs.R12b.ReportWorker
import Engine.Proofs.R12b.RootShutdown
import Engine.Proofs.R12b.AttemptEnd
import Engine.Proofs.R12a2.CloseMail
import Engine.Proofs.R12b.PulseTail
import Engine.Proofs.R12b.SettledCoverage

namespace Engine.V7.Proofs.R12b.RecoveredDecision

open Engine.V6 Contracts TimedFleet FairContinuation
open ReportTrace RetryTrace
open Engine.V7.Contracts.Proofs.R12a2

abbrev terminalRules (faulty : Bool) : Rules :=
  if faulty then { fleet := .dropsRecoveredTerminalReceipt 4 } else Original

private theorem normalTerminal (s : RuleRunner.NativeState) :
    Original.allowsNormal s ↔ (terminalRules true).allowsNormal s := by
  cases h : s.pendingInput with
  | none => simp [RuleRunner.Rules.allowsNormal, h]
  | some input => cases input <;> simp [RuleRunner.Rules.allowsNormal, h, terminalRules]

private theorem nativeTerminal (s : RuleRunner.State) (t : TimedFleet.State) (event : TimedFleet.Event)
    (prior : Original.permitsNativeFleet s event t) : (terminalRules true).permitsNativeFleet s event t := by
  cases h : s.native.limits with
  | none =>
    simp only [RuleRunner.Rules.permitsNativeFleet, h]
    split <;> first | contradiction | trivial
  | some limits =>
    simp only [RuleRunner.Rules.permitsNativeFleet, h] at prior ⊢
    refine ⟨(normalTerminal s.native).mp prior.1, ?_⟩
    have gate := prior.2
    cases event <;> try exact gate
    case worker key id => exact ⟨gate.1, gate.2.1, gate.2.2.1,
      Or.inl (gate.2.2.2.resolve_right (fun impossible => by cases impossible))⟩
    case send =>
      refine ⟨trivial, fun attempt found => ?_⟩
      obtain ⟨allowed, epoch⟩ := gate.2 attempt found
      exact ⟨Or.inl (allowed.resolve_right (fun impossible => by cases impossible.1)), epoch⟩
    case beginRelease =>
      rcases gate with ⟨empty, _⟩ | queued
      · exact Or.inl ⟨empty, Or.inl (by decide)⟩
      · exact Or.inr queued
    case base action =>
      cases action <;> try exact gate
      case work action => cases action <;> exact gate
      case admission action => cases action <;> exact gate
      case engine action =>
        cases action <;> try exact gate
        case engine event => cases event <;> exact gate

private theorem liftTerminalFleet {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p (.fleet e) t) :
    RuleRunner.Step (terminalRules true) s p (.fleet e) t := by
  cases step with
  | fleet move mode gap route parent native drain =>
    exact .fleet _ (.native (Audit.originalStep move)) mode gap route parent (nativeTerminal _ _ _ native) drain
  | admission move mode gap route parent native drain =>
    exact .admission _ move mode gap route parent (nativeTerminal _ _ _ native) drain
  | parent move mode gap route native drain =>
    exact .parent _ move mode gap route (nativeTerminal _ _ _ native) drain
  | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

private theorem liftTerminalEligibility {s t : RuleRunner.State} {v : RuleRunner.EligibilityVerdict}
    (step : RuleRunner.Step Original s .dispatch (.eligibility v) t) :
    RuleRunner.Step (terminalRules true) s .dispatch (.eligibility v) t := by
  cases step
  exact .eligibility _ _ (by assumption) (.native (Audit.originalStep (by assumption)))
    (by assumption) (by assumption) (by assumption) (by assumption)

private theorem liftTerminalReady {s t : RuleRunner.State} {p id}
    (step : RuleRunner.Step Original s p (.acceptReady id) t) :
    RuleRunner.Step (terminalRules true) s p (.acceptReady id) t := by
  cases step
  expose_names
  have legal := ‹Original.authorizesReady _ _›
  have kept : (terminalRules true).authorizesReady s ticket :=
    ⟨Or.inl (legal.1.resolve_right (fun impossible => by cases impossible.1)), legal.2⟩
  exact .acceptReady _ _ _ _ (by assumption) (by assumption) (by assumption) kept
    (by assumption) (by assumption) (by assumption) (by assumption)

private theorem liftTerminalRequest {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p (.request e) t) :
    RuleRunner.Step (terminalRules true) s p (.request e) t := by
  cases step
  exact .request _ (by assumption) (by assumption)

private def workerUp (merge : OpaqueMerge.State) : Prefix Original 4 :=
  let p := reportSourcePrefix merge false
  { state := p.state, owner := p.owner, event := p.event, sender := p.sender, senderEvent := p.senderEvent
    valid n before := p.valid n (by omega) }

private def terminalBootTape (merge : OpaqueMerge.State) : Prefix Original 24 :=
  appendPrefix (reportWorkPrefix merge false) (workerUp merge) (reportWorkPrefixEnds merge false).symm rfl

private theorem terminalTapeNoSender (merge : OpaqueMerge.State) (n : Nat) (earlier : n < 24) :
    (terminalBootTape merge).senderEvent n = none := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later <;>
    first | rfl | omega

private theorem terminalBootStep (merge : OpaqueMerge.State) (n : Nat) (earlier : n < 24) :
    let p := terminalBootTape merge
    RuleRunner.Step (terminalRules true) (p.state n) (p.owner n) (p.event n) (p.state (n + 1)) := by
  let p := terminalBootTape merge
  have composed := p.valid n earlier
  change ComposedStep Original (p.state n) (p.sender n) (p.owner n) (p.event n) (p.senderEvent n)
    (p.state (n + 1)) (p.sender (n + 1)) at composed
  have tag : p.senderEvent n = none := terminalTapeNoSender merge n earlier
  rw [tag] at composed
  have step := composed.1
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later
  all_goals first
    | exact liftTerminalFleet step
    | exact liftTerminalEligibility step
    | exact liftTerminalReady step
    | exact liftTerminalRequest step
    | (cases step; exact .ingress _ _ (by assumption))
    | (cases step; exact .duties _ trivial (by assumption) (by assumption))
    | omega

private def terminalBoot (merge : OpaqueMerge.State) (faulty : Bool) : Prefix (terminalRules faulty) 24 := by
  cases faulty
  · exact terminalBootTape merge
  · let p := terminalBootTape merge
    refine {
      state := p.state, owner := p.owner, event := p.event, sender := p.sender, senderEvent := p.senderEvent
      valid := ?_ }
    intro n earlier
    have composed := p.valid n earlier
    change ComposedStep Original (p.state n) (p.sender n) (p.owner n) (p.event n) (p.senderEvent n)
      (p.state (n + 1)) (p.sender (n + 1)) at composed
    have tag : p.senderEvent n = none := terminalTapeNoSender merge n earlier
    rw [tag] at composed
    have urgent := composed.2.2
    change ComposedStep (terminalRules true) (p.state n) (p.sender n) (p.owner n) (p.event n)
      (p.senderEvent n) (p.state (n + 1)) (p.sender (n + 1))
    rw [tag]
    refine ⟨terminalBootStep merge n earlier, composed.2.1, ?_⟩
    cases pending : (p.state n).native.pendingInput with
    | none => exact Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, pending]))
    | some input =>
      cases input <;> simpa [RuleRunner.NativeUrgency.permits, RuleRunner.Rules.allowsNormal,
        terminalRules, Original, pending] using urgent

private def stoppedWorker (merge : OpaqueMerge.State) : RuleRunner.State :=
  AttemptEnd.state (runningWorker merge) 9 ⟨RootShutdown.key, .worker, .running⟩

private def terminalWorkerEnds (merge : OpaqueMerge.State) (faulty : Bool) : Prefix (terminalRules faulty) 1 where
  state n := if n = 0 then runningWorker merge else stoppedWorker merge
  sender _ := {}
  owner _ := .daemon
  event _ := .fleet (AttemptEnd.label 9)
  senderEvent _ := none
  valid n before := by
    have first : n = 0 := by omega
    subst n
    cases faulty <;> exact ⟨AttemptEnd.step rfl rfl rfl rfl rfl (Or.inl rfl), rfl, Or.inr (Or.inl trivial)⟩

private theorem terminalContext (merge : OpaqueMerge.State) (faulty : Bool) :
    RootShutdown.Context (terminalRules faulty) (stoppedWorker merge) := by
  cases faulty <;> constructor <;> first
    | rfl
    | exact (fun h => by cases h)
    | exact ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩

private def terminalSubmitted (merge : OpaqueMerge.State) (faulty : Bool) : Prefix (terminalRules faulty) 1 where
  state n := if n = 0 then stoppedWorker merge else RootShutdown.submitted (stoppedWorker merge)
  sender _ := {}
  owner _ := .agent
  event _ := .fleet RootShutdown.submit
  senderEvent _ := none
  valid n before := by
    have first : n = 0 := by omega
    subst n
    cases faulty <;> exact ⟨RootShutdown.submitStop (terminalContext merge _), rfl, Or.inr (Or.inl trivial)⟩

private theorem terminalBootEnds (merge : OpaqueMerge.State) (faulty : Bool) :
    (terminalBoot merge faulty).state 24 = runningWorker merge ∧ (terminalBoot merge faulty).sender 24 = {} := by
  have atEnd := appendPrefixEnd (reportWorkPrefix merge false) (workerUp merge)
    (reportWorkPrefixEnds merge false).symm rfl
  cases faulty <;>
    change (terminalBootTape merge).state 24 = runningWorker merge ∧ (terminalBootTape merge).sender 24 = {}
  all_goals exact ⟨atEnd.1.trans rfl, atEnd.2.trans rfl⟩

private def beforeTerminalSubmit (merge : OpaqueMerge.State) (faulty : Bool) : Prefix (terminalRules faulty) 25 :=
  appendPrefix (terminalBoot merge faulty) (terminalWorkerEnds merge faulty)
    (terminalBootEnds merge faulty).1.symm (terminalBootEnds merge faulty).2.symm

def queuedTerminalPrefix (merge : OpaqueMerge.State) (faulty : Bool) : Prefix (terminalRules faulty) 26 :=
  appendPrefix (beforeTerminalSubmit merge faulty) (terminalSubmitted merge faulty) rfl rfl

private def terminalRebootLabel : TimedFleet.Event := .base (.engine (.engine .reboot))
private def queuedStop (merge : OpaqueMerge.State) := RootShutdown.submitted (stoppedWorker merge)

private def armTerminalFleet (merge : OpaqueMerge.State) : TimedFleet.State :=
  let s := (queuedStop merge).fleet
  s.afterBase (.engine (.engine .reboot)) s.fleet

private theorem rebootNativeFrame (s : RuleRunner.State) (cfg : s.native.limits = some {})
    (pending : s.native.pendingRelease = none) :
    let t := s.fleet.afterBase (.engine (.engine .reboot)) s.fleet.fleet
    s.native.captureFleet s.fleet terminalRebootLabel t = s.native := by
  let t := s.fleet.afterBase (.engine (.engine .reboot)) s.fleet.fleet
  have drain : s.native.drain.afterFleet s.fleet terminalRebootLabel t = s.native.drain := by
    apply NativeDrain.afterFleetUnchanged
    rintro i ⟨kind, id⟩
    cases kind <;> exact ⟨rfl, rfl⟩
  have spend : NativeTiming.meters s.fleet s.native.spent t.now = s.native.spent := by
    change NativeTiming.meters s.fleet s.native.spent s.fleet.now = s.native.spent
    funext id
    unfold NativeTiming.meters
    split <;> simp
  change s.native.drain.afterFleet s.fleet (.base (.engine (.engine .reboot))) t = s.native.drain at drain
  change s.native.captureFleet s.fleet terminalRebootLabel t = s.native
  simp only [RuleRunner.NativeState.captureFleet, RuleRunner.NativeState.afterFleet, cfg, Option.isSome,
    ite_true, spend, drain, pending, terminalRebootLabel, NativeChoice.observesFleet, Bool.and_false,
    Bool.false_eq_true, ite_false, NativeDuties.State.captureFleet]
  generalize s.native = previous at cfg pending ⊢
  cases previous
  cases cfg
  cases pending
  rfl

private theorem submittedSnapshot (s : RuleRunner.State) (snapshot : Option Fleet.State) :
    RootShutdown.submitted { s with fleet := { s.fleet with recoverySnapshot := snapshot } } =
      { RootShutdown.submitted s with fleet := { (RootShutdown.submitted s).fleet with recoverySnapshot := snapshot } } :=
  rfl

def terminalRecovered (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := queuedStop merge
  let t := armTerminalFleet merge
  { s with fleet := t, native := s.native.captureFleet s.fleet terminalRebootLabel t }

private theorem terminalReboots (merge : OpaqueMerge.State) (faulty : Bool) :
    RuleRunner.Step (terminalRules faulty) (queuedStop merge) .daemon (.fleet terminalRebootLabel)
      (terminalRecovered merge) := by
  let s := queuedStop merge
  have raw : Fleet.Step s.fleet.fleet .daemon (.engine (.engine .reboot)) s.fleet.fleet :=
    .engine _ _ _ _ (.engine _ _ _ _ (.reboot _) rfl) trivial trivial
  have edge := (Audit.sharedRecoveryReboot (terminalRules faulty).fleet s.fleet s.fleet.fleet raw).2.1
  have drain : (terminalRules faulty).permitsDrainFleet s terminalRebootLabel (armTerminalFleet merge) := by
    cases faulty <;> refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    all_goals first
      | (rintro _ ⟨kind, _⟩ _ queued; cases kind <;> cases queued)
      | (rintro _ ⟨kind, _⟩ committed; cases kind <;> cases committed)
  cases faulty <;> exact .fleet _ edge (by intro _ impossible; cases impossible) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial⟩ drain

private def stoppedWorkerWithSnapshot (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := stoppedWorker merge
  { s with fleet := { s.fleet with recoverySnapshot := some (queuedStop merge).fleet.fleet } }

noncomputable def terminalRecoveryAnswer (merge : OpaqueMerge.State) (faulty : Bool) : RuleRunner.State :=
  if faulty then
    let s := terminalRecovered merge
    { s with native := s.native.captureFleet s.fleet RootShutdown.answer s.fleet }
  else RootShutdown.stopped (stoppedWorkerWithSnapshot merge)

set_option maxHeartbeats 4000000 in
theorem terminalRecoveryAnswers (merge : OpaqueMerge.State) (faulty : Bool) :
    RuleRunner.Step (terminalRules faulty) (terminalRecovered merge) .dispatch
      (.fleet RootShutdown.answer) (terminalRecoveryAnswer merge faulty) := by
  cases faulty
  · have context : RootShutdown.Context Original (stoppedWorkerWithSnapshot merge) :=
      by constructor <;> first
        | rfl
        | exact (fun h => by cases h)
        | exact ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩
    have before : terminalRecovered merge = RootShutdown.submitted (stoppedWorkerWithSnapshot merge) := by
      unfold terminalRecovered stoppedWorkerWithSnapshot
      rw [submittedSnapshot]
      have frame := rebootNativeFrame (queuedStop merge) rfl rfl
      change (queuedStop merge).native.captureFleet (queuedStop merge).fleet terminalRebootLabel
        (armTerminalFleet merge) = (queuedStop merge).native at frame
      change { queuedStop merge with
        fleet := armTerminalFleet merge
        native := (queuedStop merge).native.captureFleet (queuedStop merge).fleet terminalRebootLabel
          (armTerminalFleet merge) } = _
      rw [frame] <;> rfl
    rw [before]
    exact RootShutdown.commitStop context
  · let s := terminalRecovered merge
    have ready : RootShutdown.request.ready (world s) :=
      ⟨RootShutdown.working, rfl, rfl, Or.inl rfl, rfl, rfl, fun _ bad => by cases bad⟩
    obtain ⟨_, _, dropped, _, _⟩ :=
      pairedTerminalReceiptEdges s.fleet 4 RootShutdown.request rfl rfl ready _ rfl rfl rfl
    have drain : (terminalRules true).permitsDrainFleet s RootShutdown.answer s.fleet := by
      refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
      · rintro _ ⟨kind, _⟩ _ wrote; cases kind <;> cases wrote
      · rintro i ⟨kind, id⟩ wrote
        cases kind <;> try cases wrote
        change (decide (4 = id ∧ s.fleet.fleet.finalReplies id = none ∧
          s.fleet.fleet.finalReplies id = some .committed) && _) = true at wrote
        have bits := of_decide_eq_true (Bool.and_eq_true_iff.mp wrote).1
        have impossible := bits.2.1.symm.trans bits.2.2
        cases impossible
    exact .fleet _ dropped (by intro _ impossible; cases impossible) rfl trivial (Or.inl rfl)
      ⟨trivial, trivial⟩ drain

private noncomputable def terminalRebootAndAnswer (merge : OpaqueMerge.State) (faulty : Bool) : Prefix (terminalRules faulty) 2 where
  state
    | 0 => queuedStop merge
    | 1 => terminalRecovered merge
    | _ => terminalRecoveryAnswer merge faulty
  sender _ := {}
  owner
    | 0 => .daemon
    | _ => .dispatch
  event
    | 0 => .fleet terminalRebootLabel
    | _ => .fleet RootShutdown.answer
  senderEvent _ := none
  valid n before := by
    rcases n with _ | _ | later
    · cases faulty <;> exact ⟨terminalReboots merge _, rfl, Or.inr (Or.inl trivial)⟩
    · cases faulty <;> exact ⟨terminalRecoveryAnswers merge _, rfl, Or.inr (Or.inl trivial)⟩
    · omega

noncomputable def terminalRecoveryPrefix (merge : OpaqueMerge.State) (faulty : Bool) : Prefix (terminalRules faulty) 28 :=
  appendPrefix (queuedTerminalPrefix merge faulty) (terminalRebootAndAnswer merge faulty) rfl rfl

theorem terminalRecoveryPrefixEnds (merge : OpaqueMerge.State) (faulty : Bool) :
    (terminalRecoveryPrefix merge faulty).state 28 = terminalRecoveryAnswer merge faulty ∧
      (terminalRecoveryPrefix merge faulty).sender 28 = {} :=
  appendPrefixEnd (queuedTerminalPrefix merge faulty) (terminalRebootAndAnswer merge faulty) rfl rfl

#print axioms terminalRecovered
#print axioms terminalRecoveryAnswer
#print axioms terminalRecoveryAnswers
#print axioms terminalRecoveryPrefix
#print axioms terminalRecoveryPrefixEnds

#print axioms terminalRules
#print axioms queuedTerminalPrefix

private def terminalDroppedAt (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  let s := terminalRecovered merge
  { s with fleet := { s.fleet with now := n } }

private theorem pendingStopBlocksIdle (merge : OpaqueMerge.State) (n : Nat) (key : EscalationKey) :
    ¬ NativeChoice.idleScope (terminalDroppedAt merge n).fleet key := by
  intro idle
  obtain ⟨res, present, belongs, _⟩ := idle.2.1
  change res ∈ [RootShutdown.res] at present
  have same := List.mem_singleton.mp present
  subst res
  have root : key = RootShutdown.key := belongs.symm
  subst key
  exact idle.2.2.2.1 4 RootShutdown.request rfl rfl rfl

private theorem noTerminalCandidate (merge : OpaqueMerge.State) (n : Nat) (k : EscalationKey) (stamp : Nat) :
    ¬ (terminalDroppedAt merge n).native.choice.candidate k stamp := by
  have blocked := pendingStopBlocksIdle merge n k
  intro candidate
  change (_ ∧ NativeChoice.idleScope (queuedStop merge).fleet k) ∨
    (NativeChoice.ready (queuedStop merge).fleet k ∧ _) at candidate
  rcases candidate with ⟨_, scope⟩ | ⟨ready, _⟩
  · exact blocked scope
  · exact blocked ready.1

private theorem terminalChoiceQuiet (merge : OpaqueMerge.State) (n : Nat) :
    let s := terminalDroppedAt merge n
    s.native.choice.capture s.fleet s.fleet = s.native.choice := by
  let s := terminalDroppedAt merge n
  let choice := s.native.choice
  have candidates : (choice.capture s.fleet s.fleet).candidate = choice.candidate := by
    funext k stamp
    apply propext
    constructor
    · rintro (⟨_, scope⟩ | ⟨ready, _⟩)
      · exact (pendingStopBlocksIdle merge n k scope).elim
      · exact (pendingStopBlocksIdle merge n k ready.1).elim
    · intro candidate
      exact (noTerminalCandidate merge n k stamp candidate).elim
  have superseded : (choice.capture s.fleet s.fleet).superseded = choice.superseded := by
    funext k stamp
    apply propext
    constructor
    · rintro (prior | ⟨candidate, _⟩)
      · exact prior
      · exact (noTerminalCandidate merge n k stamp candidate).elim
    · exact Or.inl
  have frame : ({ choice with
      candidate := (choice.capture s.fleet s.fleet).candidate
      superseded := (choice.capture s.fleet s.fleet).superseded } : NativeChoice.State) = choice := by
    rw [candidates, superseded]
  exact frame

private theorem noTerminalCommit (merge : OpaqueMerge.State) (n i : Nat) (addr : NativeDrain.Addr) :
    NativeDrain.captureCommit (terminalDroppedAt merge n).fleet (terminalDroppedAt merge n).fleet
      RootShutdown.answer i addr = false := by
  obtain ⟨kind, id⟩ := addr
  cases kind <;> try rfl
  simp [NativeDrain.captureCommit, RootShutdown.answer, show
    (terminalDroppedAt merge n).fleet.fleet.finalReplies id = none from rfl]

set_option maxHeartbeats 1400000 in
/-- Repeated Dispatch service in the receipt control is a real selected
terminal-answer edge. It never records a reply to the immutable intent. -/
theorem terminalRecoveryStutters (merge : OpaqueMerge.State) (n : Nat) :
    let s := terminalDroppedAt merge n
    RuleRunner.Step (terminalRules true) s .dispatch (.fleet RootShutdown.answer) s ∧
      s.native.captureFleet s.fleet RootShutdown.answer s.fleet = s.native := by
  let s := terminalDroppedAt merge n
  have ready : RootShutdown.request.ready (world s) :=
    ⟨RootShutdown.working, rfl, rfl, Or.inl rfl, rfl, rfl, fun _ bad => by cases bad⟩
  obtain ⟨_, _, dropped, _, _⟩ :=
    pairedTerminalReceiptEdges s.fleet 4 RootShutdown.request rfl rfl ready _ rfl rfl rfl
  have queues (i) (addr : NativeDrain.Addr) :
      NativeDrain.captureQueue s.native.drain s.fleet s.fleet RootShutdown.answer i addr = none := by
    obtain ⟨kind, id⟩ := addr
    cases kind <;> rfl
  have drain : (terminalRules true).permitsDrainFleet s RootShutdown.answer s.fleet := by
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · intro i addr value captured; rw [queues] at captured; cases captured
    · intro i addr captured; rw [noTerminalCommit merge n] at captured; cases captured
  have drainFrame : s.native.drain.afterFleet s.fleet RootShutdown.answer s.fleet = s.native.drain :=
    NativeDrain.afterFleetUnchanged (fun i addr => ⟨queues i addr, noTerminalCommit merge n i addr⟩)
  have meter : NativeTiming.meters s.fleet s.native.spent s.fleet.now = s.native.spent := by
    funext id
    unfold NativeTiming.meters
    split <;> simp
  have cfg : s.native.limits = some {} := rfl
  have pending : s.native.pendingRelease = none := rfl
  have frame : s.native.captureFleet s.fleet RootShutdown.answer s.fleet = s.native := by
    have choice : s.native.choice.capture s.fleet s.fleet = s.native.choice := terminalChoiceQuiet merge n
    have observes : NativeChoice.observesFleet RootShutdown.answer = true := rfl
    have duties : s.native.duties.captureFleet s.fleet s.fleet RootShutdown.answer = s.native.duties := rfl
    simp only [RuleRunner.NativeState.captureFleet, RuleRunner.NativeState.afterFleet, cfg, Option.isSome,
      ite_true, meter, drainFrame, pending, observes, Bool.and_true, duties, choice, Option.bind]
    generalize s.native = previous at cfg pending ⊢
    cases previous
    cases cfg
    cases pending
    rfl
  have move := RuleRunner.Step.fleet (rules := terminalRules true) s dropped
    (by intro _ h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain
  change RuleRunner.Step (terminalRules true) s .dispatch (.fleet RootShutdown.answer)
    { s with native := s.native.captureFleet s.fleet RootShutdown.answer s.fleet } at move
  rw [frame] at move
  exact ⟨move, frame⟩

#print axioms terminalRecoveryStutters

private def receiptGrant : RuleRunner.RequestRef := .grant 3
private def receiptStop : RuleRunner.RequestRef := .terminal 4
private def grantReply : RuleRunner.ReplyPayload := .grant (.committed ⟨0, 2⟩)
private def stopReply : RuleRunner.ReplyPayload := .terminal .committed
private def grantReceived := CloseMail.received {} receiptGrant grantReply

def terminalRecoveredMail (faulty : Bool) : RuleRunner.SenderState :=
  if faulty then grantReceived else CloseMail.received grantReceived receiptStop stopReply

noncomputable def terminalRecoveredEnd (merge : OpaqueMerge.State) (faulty : Bool) : RuleRunner.State :=
  if faulty then terminalDroppedAt merge 0 else RootShutdown.released (stoppedWorkerWithSnapshot merge)

private theorem terminalOriginalContext (merge : OpaqueMerge.State) :
    RootShutdown.Context Original (stoppedWorkerWithSnapshot merge) := by
  constructor <;> first
    | rfl
    | exact (fun h => by cases h)
    | exact ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩

private noncomputable def terminalDispositions (merge : OpaqueMerge.State) (faulty : Bool) :
    Prefix (terminalRules faulty) 9 where
  state n := if faulty then terminalDroppedAt merge 0 else
    match n with
    | 0 => terminalRecoveryAnswer merge false
    | 1 => RootShutdown.buffered (stoppedWorkerWithSnapshot merge)
    | 2 => RootShutdown.retired (stoppedWorkerWithSnapshot merge)
    | _ => terminalRecoveredEnd merge false
  sender
    | 0 | 1 | 2 | 3 => {}
    | 4 => CloseMail.offered {} receiptGrant
    | 5 => CloseMail.arrived {} receiptGrant
    | 6 => grantReceived
    | 7 => if faulty then grantReceived else CloseMail.offered grantReceived receiptStop
    | 8 => if faulty then grantReceived else CloseMail.arrived grantReceived receiptStop
    | _ => terminalRecoveredMail faulty
  owner
    | 3 => .dispatch
    | 4 | 5 => .daemon
    | 6 => .dispatch
    | 7 | 8 => if faulty then .dispatch else .agent
    | _ => if faulty then .dispatch else .daemon
  event n :=
    match n with
    | 3 => .sender (.offer receiptGrant)
    | 4 => .sender (.arrive receiptGrant)
    | 5 => .sender (.receive receiptGrant)
    | _ => if faulty then .fleet RootShutdown.answer else
      match n with
      | 0 => .ingress (.stopFeed RootShutdown.receipt)
      | 1 => .applyStop RootShutdown.receipt
      | 2 => .fleet RootShutdown.release
      | 6 => .sender (.offer receiptStop)
      | 7 => .sender (.arrive receiptStop)
      | _ => .sender (.receive receiptStop)
  senderEvent n :=
    match n with
    | 3 => some (.offer receiptGrant)
    | 4 => some (.arrive receiptGrant)
    | 5 => some (.receive receiptGrant)
    | _ => if faulty then none else
      match n with
      | 6 => some (.offer receiptStop)
      | 7 => some (.arrive receiptStop)
      | 8 => some (.receive receiptStop)
      | _ => none
  valid n earlier := by
    have grant : RuleRunner.DurableReply (terminalRecoveredEnd merge faulty) receiptGrant = some grantReply := by
      cases faulty <;> rfl
    have sent : RuleRunner.RequestRecorded (terminalRecoveredEnd merge faulty) receiptGrant := by
      cases faulty <;> intro h <;> cases h
    have quiet : (terminalRecoveredEnd merge faulty).native.pendingInput = none := by cases faulty <;> rfl
    obtain ⟨offer, arrive, receive⟩ := CloseMail.exchange (rules := terminalRules faulty)
      (fun _ h => by cases h) sent grant (CloseMail.vacantEmpty receiptGrant) quiet
    cases faulty
    · have vacant : CloseMail.vacant grantReceived receiptStop :=
        CloseMail.receivedKeepsVacant (by intro h; cases h) (CloseMail.vacantEmpty _)
      obtain ⟨stopOffer, stopArrive, stopReceive⟩ := CloseMail.exchange (rules := Original)
        (s := terminalRecoveredEnd merge false) (reply := stopReply) (fun _ h => by cases h)
        (by intro h; cases h) rfl vacant rfl
      let context := terminalOriginalContext merge
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | later
      · exact CloseMail.normalLocalStep (RootShutdown.takeStop context) trivial
      · exact ⟨RootShutdown.applyStop context, rfl, Or.inr (Or.inr ⟨_, rfl, rfl⟩)⟩
      · exact CloseMail.normalLocalStep (RootShutdown.releasesObsoleteSlot context (List.mem_cons_self ..)) trivial
      · exact offer
      · exact arrive
      · exact receive
      · exact stopOffer
      · exact stopArrive
      · exact stopReceive
      · omega
    · have stutters := (terminalRecoveryStutters merge 0).1
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | later
      · exact CloseMail.normalLocalStep stutters trivial
      · exact CloseMail.normalLocalStep stutters trivial
      · exact CloseMail.normalLocalStep stutters trivial
      · exact offer
      · exact arrive
      · exact receive
      · exact CloseMail.normalLocalStep stutters trivial
      · exact CloseMail.normalLocalStep stutters trivial
      · exact CloseMail.normalLocalStep stutters trivial
      · omega

private theorem terminalDispositionsStarts (merge : OpaqueMerge.State) (faulty : Bool) :
    (terminalDispositions merge faulty).state 0 = (terminalRecoveryPrefix merge faulty).state 28 := by
  cases faulty
  · exact (terminalRecoveryPrefixEnds merge false).1.symm
  · rw [(terminalRecoveryPrefixEnds merge true).1]
    let atCut := terminalDroppedAt merge 0
    change atCut = { atCut with native := atCut.native.captureFleet atCut.fleet RootShutdown.answer atCut.fleet }
    rw [(terminalRecoveryStutters merge 0).2]

noncomputable def terminalMatchedPrefix (merge : OpaqueMerge.State) (faulty : Bool) : Prefix (terminalRules faulty) 37 :=
  appendPrefix (terminalRecoveryPrefix merge faulty) (terminalDispositions merge faulty)
    (terminalDispositionsStarts merge faulty)
    (by cases faulty <;> exact (terminalRecoveryPrefixEnds merge _).2.symm)

#print axioms terminalRecoveredMail
#print axioms terminalRecoveredEnd
#print axioms terminalMatchedPrefix

theorem terminalMatchedPrefixEnds (merge : OpaqueMerge.State) (faulty : Bool) :
    (terminalMatchedPrefix merge faulty).state 37 = terminalRecoveredEnd merge faulty ∧
      (terminalMatchedPrefix merge faulty).sender 37 = terminalRecoveredMail faulty := by
  have cut := appendPrefixEnd (terminalRecoveryPrefix merge faulty) (terminalDispositions merge faulty)
    (terminalDispositionsStarts merge faulty)
    (by cases faulty <;> exact (terminalRecoveryPrefixEnds merge _).2.symm)
  cases faulty <;> exact cut

private theorem terminalEndNoWorker (merge : OpaqueMerge.State) (faulty : Bool) (id : Nat) (key : EscalationKey) :
    (world (terminalRecoveredEnd merge faulty)).daemon.attempts id ≠ some ⟨key, .worker, .running⟩ := by
  intro found
  by_cases worker : id = 9
  · subst id; cases faulty <;> cases found
  · by_cases architect : id = 3
    · subst id; cases faulty <;> cases found
    · let attempts := (world (runningWorker merge)).daemon.attempts
      have noneAt : attempts id = none := by
        change put (put (put (put (fun _ : Nat => (none : Option Attempt))
          3 (some ⟨RootShutdown.key, .architect, .pending⟩)) 3 (some ⟨RootShutdown.key, .architect, .running⟩))
          9 (some ⟨RootShutdown.key, .worker, .pending⟩)) 9 (some ⟨RootShutdown.key, .worker, .running⟩) id = none
        simp [put, worker, architect]
      cases faulty
      · change (put attempts 9 (some ⟨RootShutdown.key, .worker, .ended⟩) id).map _ = some _ at found
        simp [put, worker, noneAt] at found
      · change put attempts 9 (some ⟨RootShutdown.key, .worker, .ended⟩) id = some _ at found
        simp [put, worker, noneAt] at found

private theorem terminalDropClock (merge : OpaqueMerge.State) (n : Nat) :
    atClock (terminalRecoveredEnd merge true) n = terminalDroppedAt merge n := by
  unfold terminalRecoveredEnd terminalDroppedAt atClock
  rfl

noncomputable def terminalUnansweredRunTail (merge : OpaqueMerge.State) : Runner (terminalRules true) :=
  pulseTailWithOwner (terminalRecoveredEnd merge true) (terminalRecoveredMail true)
    0 .dispatch (.fleet RootShutdown.answer)
    (fun n => by
      simpa only [Nat.zero_add, terminalDropClock] using
        CloseMail.normalLocalStep (terminalRecoveryStutters merge n).1 trivial)
    (fun n => by
      simpa only [Nat.zero_add] using CloseMail.normalLocalStep (settledClockStep (rules := terminalRules true)
        (terminalRecoveredEnd merge true) n rfl rfl rfl rfl (terminalEndNoWorker merge true)) trivial)

noncomputable def terminalAnsweredRunTail (merge : OpaqueMerge.State) : Runner Original where
  state := atClock (terminalRecoveredEnd merge false)
  sender _ := terminalRecoveredMail false
  owner _ := .daemon
  event _ := .fleet .tick
  senderEvent _ := none
  valid n := by
    simp only [Nat.not_lt_zero, ite_false]
    exact CloseMail.normalLocalStep (settledClockStep (rules := Original)
      (terminalRecoveredEnd merge false) n rfl rfl rfl rfl (terminalEndNoWorker merge false)) trivial

theorem terminalUnansweredTailKeepsRequest (merge : OpaqueMerge.State) (n : Nat) :
    (fleet ((terminalUnansweredRunTail merge).state n)).finalRequests 4 = some RootShutdown.request ∧
    (fleet ((terminalUnansweredRunTail merge).state n)).finalReplies 4 = none ∧
    (world ((terminalUnansweredRunTail merge).state n)).dispatch.issues 0 = some RootShutdown.working :=
  ⟨rfl, rfl, rfl⟩

theorem terminalUnansweredTailServicesExactReply (merge : OpaqueMerge.State) :
    ∀ n, ∃ m ≥ n,
      (terminalUnansweredRunTail merge).owner m = .dispatch ∧
      (terminalUnansweredRunTail merge).event m = .fleet RootShutdown.answer :=
  pulseTailWithOwnerScheduled _ _ 0 .dispatch _
    (fun n => by
      simpa only [Nat.zero_add, terminalDropClock] using
        CloseMail.normalLocalStep (terminalRecoveryStutters merge n).1 trivial)
    (fun n => by
      simpa only [Nat.zero_add] using CloseMail.normalLocalStep (settledClockStep (rules := terminalRules true)
        (terminalRecoveredEnd merge true) n rfl rfl rfl rfl (terminalEndNoWorker merge true)) trivial)

#print axioms terminalMatchedPrefixEnds
#print axioms terminalUnansweredRunTail
#print axioms terminalAnsweredRunTail
#print axioms terminalUnansweredTailKeepsRequest
#print axioms terminalUnansweredTailServicesExactReply

private theorem onlyTerminalRow {α : Type} {id stored : Nat} {expected actual : α}
    (found : put (fun _ => (none : Option α)) stored (some expected) id = some actual) : id = stored := by
  by_cases same : id = stored
  · exact same
  · simp [put, same] at found

private theorem terminalGoodNoCandidate (merge : OpaqueMerge.State) (i : IssueId) (row : Issue)
    (route : Admission.Route) : ¬ (fleet (terminalRecoveredEnd merge false)).admission.candidate i row route := by
  intro candidate
  have atRoot : i = 0 := onlyTerminalRow candidate.1.2.2
  subst i
  have parked : (world (terminalRecoveredEnd merge false)).dispatch.issues 0 = some RootShutdown.parked :=
    RootShutdown.stoppedRow (stoppedWorkerWithSnapshot merge)
  have same := Option.some.inj (candidate.1.1.symm.trans parked)
  subst row
  cases candidate.1.2.2

private theorem terminalGoodAttemptsEnded (merge : OpaqueMerge.State) (id : Nat) (attempt : Attempt)
    (found : (world (terminalRecoveredEnd merge false)).daemon.attempts id = some attempt) :
    attempt.phase = .ended := by
  by_cases architect : id = 3
  · subst id
    have shape : some (⟨RootShutdown.key, .architect, .ended⟩ : Attempt) = some attempt := found
    rw [← Option.some.inj shape]
  · by_cases worker : id = 9
    · subst id
      have shape : some (⟨RootShutdown.key, .worker, .ended⟩ : Attempt) = some attempt := found
      rw [← Option.some.inj shape]
    · let actual := (world (runningWorker merge)).daemon.attempts
      have absent : actual id = none := by
        change put (put (put (put (fun _ : Nat => (none : Option Attempt))
          3 (some ⟨RootShutdown.key, .architect, .pending⟩)) 3 (some ⟨RootShutdown.key, .architect, .running⟩))
          9 (some ⟨RootShutdown.key, .worker, .pending⟩)) 9 (some ⟨RootShutdown.key, .worker, .running⟩) id = none
        simp [put, worker, architect]
      change (put actual 9 (some ⟨RootShutdown.key, .worker, .ended⟩) id).map _ = some attempt at found
      simp [put, worker, absent] at found

private theorem terminalGoodMail (merge : OpaqueMerge.State) (req : RuleRunner.RequestRef)
    (nonWork : ∀ id, req ≠ .work id) (durable : RuleRunner.DurableReply (terminalRecoveredEnd merge false) req ≠ none) :
    (terminalRecoveredMail false).reply req ≠ none := by
  cases req with
  | work id => exact (nonWork id rfl).elim
  | parent key => exact (durable rfl).elim
  | grant id =>
    by_cases same : id = 3
    · subst id; intro absent; cases absent
    · apply False.elim
      apply durable
      change (put (fun _ : Nat => (none : Option Admission.Reply)) 3
          (some (.committed ⟨0, 2⟩)) id).map RuleRunner.ReplyPayload.grant = none
      simp [put, same]
  | terminal id =>
    by_cases same : id = 4
    · subst id; intro absent; cases absent
    · apply False.elim
      apply durable
      change (put (fun _ : Nat => (none : Option TerminalReply)) 4
          (some .committed) id).map RuleRunner.ReplyPayload.terminal = none
      simp [put, same]

set_option maxHeartbeats 1800000 in
private theorem terminalGoodCutQuiet (merge : OpaqueMerge.State) :
    Settled.CutQuiet (terminalRecoveredEnd merge false) (terminalRecoveredMail false) := by
  let s := terminalRecoveredEnd merge false
  have ledger (i : IssueId) :
      (∃ mode, (s.native.drain.ledger s.fleet i).phase = .active mode) ∧
      (s.native.drain.ledger s.fleet i).process = .running := by
    have untracked : s.native.drain.control i = none := rfl
    unfold NativeDrain.State.ledger
    rw [untracked]
    cases (NativeDrain.world s.fleet).dispatch.issues i <;> exact ⟨⟨_, rfl⟩, rfl⟩
  refine {
    unattached := ?_, ungapped := ?_, unbuffered := ?_, unqueued := ?_,
    ready := ?_, noReleaseActor := ?_, ended := terminalGoodAttemptsEnded merge,
    noCandidate := terminalGoodNoCandidate merge, noAdmitted := Settled.noAdmittedOfEmpty rfl,
    noAge := ?_, noRetry := ?_, noWake := (fun _ _ found => by cases found),
    askCommitted := ?_, reportClosed := (fun _ _ found => by cases found), decisionClosed := ?_, workAnswered := ?_,
    noParentPending := ?_, noParentOwed := ?_, noParentChoice := ?_, noParentDecision := ?_,
    noFailure := ?_, noWorkerDue := ?_, noSavedReady := ?_, noWorkerCancellation := ?_,
    outcomeRecorded := (fun _ _ found => by cases found), recordPublished := (fun _ _ found => by cases found),
    ledgerActive := fun i => (ledger i).1, ledgerRunning := fun i => (ledger i).2,
    grantAnswered := ?_, terminalAnswered := ?_, mailReceived := terminalGoodMail merge,
    notOffered := CloseMail.receivedClearsOffers (CloseMail.receivedClearsOffers (fun _ => rfl)),
    notExpired := CloseMail.receivedClearsExpirations (CloseMail.receivedClearsExpirations (fun _ => rfl)) }
  all_goals try (first | rfl | exact ⟨0, rfl⟩ | exact (fun _ => rfl) | exact (fun _ _ => rfl))
  · intro id ask found
    have same : id = 2 := onlyTerminalRow found
    subst id; intro absent; cases absent
  · intro id decision found
    have same : id = 4 := onlyTerminalRow found
    subst id; left; intro absent; cases absent
  · intro id duty found
    have same : id = 5 := onlyTerminalRow found
    subst id; intro absent; cases absent
  · intro id res found
    have same : id = 3 := onlyTerminalRow found
    subst id; intro absent; cases absent
  · intro id request found
    have same : id = 4 := onlyTerminalRow found
    subst id; intro absent; cases absent

theorem terminalAnsweredTailTemporal (merge : OpaqueMerge.State) : Temporal (terminalAnsweredRunTail merge) := by
  apply Settled.temporalAtSettledClock (profile := .original) (terminalGoodCutQuiet merge)
  · intro n
    change atClock (terminalRecoveredEnd merge false) n = atClock (terminalRecoveredEnd merge false) (0 + n)
    rw [Nat.zero_add]
  · intro n; rfl
  · intro n; rfl
  · intro n; exact Settled.emptyReleaseQuiet (s := Settled.atClock (terminalRecoveredEnd merge false) n) rfl Original
  · intro n; exact RetryTrace.committedCursorOffersExcluded (id := 5) rfl

#print axioms terminalAnsweredTailTemporal

private def terminalPulse (p : Part) (event : RuleRunner.Event) : Prop :=
  p = .dispatch ∧ event = .fleet RootShutdown.answer

private theorem terminalDroppedNoDuty (merge : OpaqueMerge.State) (n : Nat)
    (key : EscalationKey) (duty : NativeDuties.Duty) : ¬ NativeDuties.Open (terminalDroppedAt merge n).fleet key duty := by
  cases duty with
  | work id =>
    rintro ⟨_, found, _, undecided⟩
    have exactId := onlyTerminalRow found
    subst id
    cases undecided
  | refusal id => rintro ⟨_, found, _⟩; cases found
  | parent id => rintro ⟨_, _, ⟨_, found⟩, _, _⟩; cases found

private theorem terminalDroppedLedger (merge : OpaqueMerge.State) (n issue : Nat) :
    let s := terminalDroppedAt merge n
    (∃ mode, (s.native.drain.ledger s.fleet issue).phase = .active mode) ∧
    (s.native.drain.ledger s.fleet issue).process = .running := by
  let s := terminalDroppedAt merge n
  change (∃ mode, (s.native.drain.ledger s.fleet issue).phase = .active mode) ∧
    (s.native.drain.ledger s.fleet issue).process = .running
  have untracked : s.native.drain.control issue = none := rfl
  unfold NativeDrain.State.ledger
  rw [untracked]
  cases (NativeDrain.world s.fleet).dispatch.issues issue <;> exact ⟨⟨_, rfl⟩, rfl⟩

private theorem terminalDroppedNotDraining {merge n issue old target}
    (draining : ((terminalDroppedAt merge n).native.drain.ledger
      (terminalDroppedAt merge n).fleet issue).phase = .draining old target) : False := by
  obtain ⟨_, active⟩ := (terminalDroppedLedger merge n issue).1
  cases active.symm.trans draining

private theorem terminalDroppedScoped (merge : OpaqueMerge.State) (n : Nat) (event : RuleRunner.Event) :
    ¬ scopedDispatchSelected (terminalDroppedAt merge n) event := by
  rintro (⟨i, epoch, address, source, ⟨old, target, phase⟩, _⟩ |
    ⟨i, epoch, source, attached, _⟩ | ⟨i, epoch, duty, disp, _, record⟩ |
    ⟨id, decision, rejected, _⟩ | ⟨i, attempt, source, successor, _, cancellation⟩)
  · exact terminalDroppedNotDraining phase
  · cases attached
  · obtain ⟨_, _, _, _, target, phase, _⟩ := record
    exact terminalDroppedNotDraining phase
  · obtain ⟨_, found, undecided, _⟩ := rejected
    have exactId := onlyTerminalRow found
    subst id
    cases undecided
  · obtain ⟨_, ⟨old, target, phase⟩⟩ := cancellation.1
    exact terminalDroppedNotDraining phase

private theorem terminalDroppedMail (merge : OpaqueMerge.State) (n : Nat)
    {part action next}
    (step : RuleRunner.SenderStep (terminalDroppedAt merge n) (terminalRecoveredMail true) part action next) :
    ¬ senderSelected action := by
  intro selected
  cases step <;> try cases selected
  case offer =>
    expose_names
    cases req with
    | work id => exact nonWork id rfl
    | parent key => exact durable rfl
    | terminal id => exact durable rfl
    | grant id =>
      by_cases same : id = 3
      · subst id; cases fresh
      · apply False.elim
        apply durable
        change (put (fun _ : Nat => (none : Option Admission.Reply)) 3
          (some (.committed ⟨0, 2⟩)) id).map RuleRunner.ReplyPayload.grant = none
        simp [put, same]
  case arrive =>
    expose_names
    have none : (terminalRecoveredMail true).offered req = none :=
      CloseMail.receivedClearsOffers (fun _ => rfl) req
    cases none.symm.trans offered
  case receive =>
    expose_names
    have none : (terminalRecoveredMail true).offered req = none :=
      CloseMail.receivedClearsOffers (fun _ => rfl) req
    cases none.symm.trans offered
  case retry =>
    expose_names
    have none : (terminalRecoveredMail true).expired req = none :=
      CloseMail.receivedClearsExpirations (fun _ => rfl) req
    cases none.symm.trans expired

#print axioms terminalDroppedNoDuty
#print axioms terminalDroppedScoped
#print axioms terminalDroppedMail

private theorem terminalOnlyAttempt {merge n id a}
    (found : (world (terminalDroppedAt merge n)).daemon.attempts id = some a) :
    (id = 3 ∧ a = ⟨RootShutdown.key, .architect, .running⟩) ∨
      (id = 9 ∧ a = ⟨RootShutdown.key, .worker, .ended⟩) := by
  by_cases architect : id = 3
  · subst id; exact Or.inl ⟨rfl, (Option.some.inj found).symm⟩
  · by_cases worker : id = 9
    · subst id; exact Or.inr ⟨rfl, (Option.some.inj found).symm⟩
    · change put (put (put (put (put (fun _ : Nat => (none : Option Attempt))
        3 (some ⟨RootShutdown.key, .architect, .pending⟩)) 3 (some ⟨RootShutdown.key, .architect, .running⟩))
        9 (some ⟨RootShutdown.key, .worker, .pending⟩)) 9 (some ⟨RootShutdown.key, .worker, .running⟩))
        9 (some ⟨RootShutdown.key, .worker, .ended⟩) id = some a at found
      simp [put, worker, architect] at found

private theorem terminalNoPending {merge n id ticket} (pending : (terminalDroppedAt merge n).fleet.pending id ticket) :
    False := by
  rcases terminalOnlyAttempt (merge := merge) (n := n) pending.2.2 with ⟨_, shape⟩ | ⟨_, shape⟩ <;>
    cases congrArg Attempt.phase shape

private theorem terminalSlotKey {merge n key}
    (held : (fleet (terminalDroppedAt merge n)).hasAdmittedSlot key) : key = RootShutdown.key := by
  obtain ⟨res, member, same, _⟩ := held
  have only : res ∈ [RootShutdown.res] := member
  have sameRes := List.mem_singleton.mp only
  subst res
  exact same.symm

private theorem terminalNoRelease {merge n res}
    (held : res ∈ (fleet (terminalDroppedAt merge n)).occupied)
    (reason : (∃ why, (fleet (terminalDroppedAt merge n)).grantReplies res.id = some (.refused why)) ∨
      ∃ row, (world (terminalDroppedAt merge n)).dispatch.issues res.key.issue = some row ∧
        (row.key res.key.issue ≠ res.key ∨ row.row.status = .done ∨ row.row.status = .backlog ∨
          row.row.status = .icebox ∨ row.row.status = .triage)) : False := by
  have only : res ∈ [RootShutdown.res] := held
  have sameRes := List.mem_singleton.mp only
  subst res
  rcases reason with ⟨why, refused⟩ | ⟨row, found, obsolete⟩
  · cases refused
  · have same : RootShutdown.working = row := Option.some.inj found
    subst row
    rcases obsolete with changed | done | backlog | icebox | triage
    · exact changed rfl
    · cases done
    · cases backlog
    · cases icebox
    · cases triage

private theorem terminalNoFreshWorker {merge n} {key : EscalationKey} {req : V3.RequestKey} {payload : V3.WorkRequest}
    {id : Nat} (committed : (world (terminalDroppedAt merge n)).dispatch.work key.issue req = some payload)
    (chosen : payload.worker = id) (fresh : (world (terminalDroppedAt merge n)).daemon.attempts id = none) : False := by
  change (if key.issue = 0 then put (fun _ => (none : Option V3.WorkRequest)) ⟨0, 1⟩ (some ⟨1, 9⟩)
    else fun _ => none) req = some payload at committed
  by_cases same : key.issue = 0
  · rw [ite_eq_left same] at committed
    have request : req = ⟨0, 1⟩ := by
      by_cases exactKey : req = ⟨0, 1⟩
      · exact exactKey
      · simp [put, exactKey] at committed
    subst req
    have row : some (⟨1, 9⟩ : V3.WorkRequest) = some payload := by simpa [put] using committed
    have shape := Option.some.inj row
    subst payload
    change 9 = id at chosen
    subst id
    cases fresh
  · simp [same] at committed

set_option maxHeartbeats 1500000 in
private theorem terminalDaemonBase {merge n action next}
    (step : Fleet.Step (fleet (terminalDroppedAt merge n)) .daemon action next)
    (guard : (terminalDroppedAt merge n).fleet.baseGuard action)
    (selected : DaemonHandler (.base action) ∨ ∃ id duty, action = .work (.enqueue id duty)) : False := by
  rcases selected with handler | ⟨_, _, rfl⟩
  · cases action <;> try cases handler
    case admission event =>
      cases event <;> try cases handler
      case reserve =>
        cases step
        cases ‹Admission.Step _ _ _ _›
        exact Nat.lt_irrefl 1 (by assumption)
      case release =>
        cases step
        cases ‹Admission.Step _ _ _ _›
        exact terminalNoRelease (merge := merge) (n := n) (by assumption) (by assumption)
    case engine action =>
      cases action <;> try cases handler
      case enqueue =>
        cases step
        cases ‹V7.Step _ _ _ _› <;> expose_names
        · obtain ⟨linked, _, _, _, _, _, _, _, _⟩ := current
          change put (fun _ : IssueId => (none : Option IssueId)) 0 none _ = some _ at linked
          simp [put] at linked
        · cases recorded
      case engine event =>
        cases event <;> try cases handler
        case wakePersonWait issue =>
          obtain ⟨id, ask, row, registration, _⟩ := guard
          cases registration
        case nudgeArchitect =>
          cases step
          cases ‹V7.Step _ _ _ _›
          cases ‹Move _ _ _ _›
          expose_names
          exact terminalDroppedNoDuty merge n _ (.work _) ⟨_, recorded, rfl, openAct⟩
  · cases step
    cases ‹WorkStep _ _ _ _›
    expose_names
    cases ‹DispatchDuty› with
    | deliver id => obtain ⟨_, _, found, _⟩ := ready; cases found
    | commit id decision =>
      obtain ⟨clock, _, _, recorded, keyEq, _, _, _, fresh, _⟩ := ready
      exact terminalDroppedNoDuty merge n _ (.work id) ⟨clock, recorded, keyEq, fresh⟩

private def terminalDaemonTimed : TimedFleet.Event → Prop
  | .start .. => True
  | .base action => DaemonHandler (.base action) ∨ ∃ id duty, action = .work (.enqueue id duty)
  | event => DaemonHandler event

private theorem terminalDaemonTimedQuiet {merge n e t}
    (step : TimedFleet.Step (terminalDroppedAt merge n).fleet .daemon e t)
    (selected : terminalDaemonTimed e) : False := by
  cases step
  case base => exact terminalDaemonBase (by assumption) (by assumption) selected
  case start =>
    cases ‹Fleet.Step _ _ _ _›
    expose_names
    have held := (‹_ ∧ (fleet (terminalDroppedAt merge n)).hasAdmittedSlot _›).2
    have same := terminalSlotKey held
    subst_vars
    exact unique ⟨3, ⟨RootShutdown.key, .architect, .running⟩, rfl, rfl, rfl, Or.inl rfl⟩
  case worker =>
    expose_names
    cases ‹Fleet.Step _ _ _ _›
    cases ‹V7.Step _ _ _ _›
    exact terminalNoFreshWorker (merge := merge) (n := n) (by assumption) (by assumption) (by assumption)
  case send => exact terminalNoPending (by assumption)
  case timeout => exact terminalNoPending (by assumption)
  case retire => exact terminalNoPending (by assumption)
  case finishRelease =>
    obtain ⟨_, actor⟩ : ∃ who, (terminalDroppedAt merge n).fleet.releaseActor = some who := ⟨_, by assumption⟩
    cases actor
  all_goals cases selected

private theorem terminalDaemonTimedOffer {merge n e t event}
    (step : RuleRunner.Step (terminalRules true) (terminalDroppedAt merge n) .daemon e t)
    (label : timedEvent e = some event) (selected : terminalDaemonTimed event) : False := by
  cases step <;> try dsimp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent] at label <;>
    try contradiction
  case fleet =>
    cases label
    cases ‹Audit.MoveWith _ _ _ _ _› <;> first
      | exact terminalDaemonTimedQuiet (by assumption) selected
      | contradiction
  case admission =>
    cases label
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact terminalDaemonTimedQuiet (by assumption) selected
      | contradiction
  case parent =>
    cases label
    cases ‹ParentCapacityControls.MoveWith _ _ _ _ _› <;> first
      | exact terminalDaemonTimedQuiet (by assumption) selected
      | contradiction
  case acceptReady => cases label; exact selected
  case recoverReady => cases label; exact selected
  case dutyInput =>
    cases ‹NativeDuties.Duty› <;> cases label
    exact selected
  case duties =>
    cases ‹NativeDuties.Event› <;> try dsimp [timedEvent, NativeDuties.Event.timedEvent] at label
    all_goals try (cases ‹NativeDuties.Duty› <;> dsimp [timedEvent, NativeDuties.Event.timedEvent] at label)
    all_goals cases label
    all_goals first | exact selected | exact selected.elim (fun h => h) (by rintro ⟨_, _, h⟩; cases h)

private theorem terminalNoRetirement {merge n id a issue}
    (found : (world (terminalDroppedAt merge n)).daemon.attempts id = some a)
    (row : (world (terminalDroppedAt merge n)).dispatch.issues a.key.issue = some issue)
    (stale : a.key.epoch < issue.row.basis.epoch ∨ (terminalDroppedAt merge n).staleNativeIncumbent id a) :
    False := by
  rcases terminalOnlyAttempt (merge := merge) (n := n) found with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
  all_goals have same : RootShutdown.working = issue := Option.some.inj row
  all_goals subst issue
  all_goals rcases stale with old | stale
  all_goals try exact Nat.lt_irrefl 0 old
  · obtain ⟨_, _, _, ticket, epoch, _, _, _, stamp, below⟩ := stale
    have exactEpoch : epoch = 0 := congrArg OpaqueModeDrain.Effect.epoch (Option.some.inj stamp).symm
    subst epoch
    exact Nat.lt_irrefl 0 below
  · cases stale.2.1

private theorem terminalDroppedDaemon {merge n e t}
    (step : RuleRunner.Step (terminalRules true) (terminalDroppedAt merge n) .daemon e t)
    (selected : daemonSelected e) : False := by
  rcases selected with ⟨event, label, handler⟩ | ⟨k, id, label⟩ | ⟨id, duty, label⟩ | localEvent
  · exact terminalDaemonTimedOffer step label (by cases event <;> first | exact handler | exact Or.inl handler | trivial)
  · exact terminalDaemonTimedOffer step label trivial
  · exact terminalDaemonTimedOffer step label (Or.inr ⟨id, duty, rfl⟩)
  cases e <;> try (change False at localEvent; contradiction)
  case gap event =>
    cases event <;> try (change False at localEvent; contradiction)
    all_goals cases step
    all_goals obtain ⟨_, tracked⟩ : ∃ cursor, (terminalDroppedAt merge n).gap = some cursor := ⟨_, by assumption⟩
    all_goals cases tracked
  case request event =>
    have settled := RetryTrace.committedCursorOffersExcluded (rules := terminalRules true)
      (s := terminalDroppedAt merge n) (id := 5) rfl
    cases event <;> try (change False at localEvent; contradiction)
    all_goals first | exact settled.2.1 _ _ step | exact settled.2.2 _ _ step
  case queueExpired => cases step; exact terminalNoPending (merge := merge) (n := n) (by assumption)
  case workerClock event =>
    cases event <;> try (change False at localEvent; contradiction)
    all_goals cases step
    all_goals cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _›
    all_goals exact terminalEndNoWorker merge true _ _ (by assumption)
  case replaceSilent =>
    cases step
    expose_names
    exact terminalDroppedNoDuty merge n _ (.work _) ⟨_, duty, rfl, openDuty⟩
  case drain event =>
    cases event <;> try (change False at localEvent; contradiction)
    cases step
    cases ‹NativeDrain.Step _ _ _ _ _ _›
    obtain ⟨_, old, target, phase⟩ := (‹NativeDrain.InDrain _ _ _›)
    exact terminalDroppedNotDraining (merge := merge) (n := n) phase
  case retireOlder =>
    cases step
    exact terminalNoRetirement (merge := merge) (n := n) (by assumption) (by assumption) (by assumption)
  case recoverReady =>
    cases step
    obtain ⟨id, frame, found⟩ : ∃ id frame, (terminalDroppedAt merge n).native.savedReady id = some frame :=
      ⟨_, _, by assumption⟩
    cases found
  case retireReady =>
    cases step
    obtain ⟨id, frame, found⟩ : ∃ id frame, (terminalDroppedAt merge n).native.savedReady id = some frame :=
      ⟨_, _, by assumption⟩
    cases found
  case applyCarriedWorkerNudge =>
    cases step
    obtain ⟨attempt, owed, stamp, enabled⟩ : ∃ attempt owed stamp,
      (terminalDroppedAt merge n).carriedWorkerNudgeEnabled attempt owed stamp := ⟨_, _, _, by assumption⟩
    obtain ⟨_, tracked, _⟩ := enabled
    cases tracked

private def terminalDispatchTimed : TimedFleet.Event → Prop
  | .base action => DispatchHandler (.base action) ∨ ∃ id, action = .engine (.engine (.commitAsk id))
  | event => DispatchHandler event

set_option maxHeartbeats 1500000 in
private theorem terminalDispatchBase {merge n action next}
    (step : Fleet.Step (fleet (terminalDroppedAt merge n)) .dispatch action next)
    (selected : terminalDispatchTimed (.base action)) :
    terminalPulse .dispatch (.fleet (.base action)) := by
  rcases selected with handler | ⟨id, rfl⟩
  · cases action <;> try cases handler
    case admission event =>
      cases event <;> try cases handler
      cases step
      cases ‹Admission.Step _ _ _ _›
      expose_names
      have exactId := onlyTerminalRow sent
      subst_vars
      have missing : (fleet (terminalDroppedAt merge n)).grantReplies 3 = none := by assumption
      cases missing
    case work event =>
      cases event <;> try cases handler
      cases step
      cases ‹WorkStep _ _ _ _› <;> expose_names
      all_goals have exactId := onlyTerminalRow sent
      all_goals subst_vars
      all_goals contradiction
    case terminal event =>
      cases event <;> try cases handler
      cases step
      cases ‹TerminalStep _ _ _ _› <;> expose_names
      all_goals have exactId := onlyTerminalRow sent
      all_goals subst_vars
      all_goals exact ⟨rfl, rfl⟩
    case engine event =>
      cases event <;> try cases handler
      all_goals cases step
      all_goals cases ‹V7.Step _ _ _ _›
      all_goals expose_names
      all_goals first | cases sent | cases refused | cases decided |
        (obtain ⟨key, present⟩ : ∃ key, ((fleet (terminalDroppedAt merge n)).engine.owed key).isSome = true :=
          ⟨_, by assumption⟩
         cases present)
  · cases step
    cases ‹V7.Step _ _ _ _›
    cases ‹Move _ _ _ _›
    expose_names
    have exactId := onlyTerminalRow authored
    subst id
    cases fresh

private theorem terminalDispatchFromTimed {merge n e t}
    (edge : TimedFleet.Step (terminalDroppedAt merge n).fleet .dispatch e t)
    (selected : terminalDispatchTimed e) : terminalPulse .dispatch (.fleet e) := by
  cases edge
  exact terminalDispatchBase (merge := merge) (n := n) (by assumption) selected

set_option maxHeartbeats 1800000 in
private theorem terminalDispatchTimedOffer {merge n e t event}
    (edge : RuleRunner.Step (terminalRules true) (terminalDroppedAt merge n) .dispatch e t)
    (label : timedEvent e = some event) (selected : terminalDispatchTimed event) :
    terminalPulse .dispatch e := by
  cases edge <;> try dsimp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent] at label <;>
    try contradiction
  case fleet =>
    cases label
    cases ‹Audit.MoveWith _ _ _ _ _› <;> first
      | exact terminalDispatchFromTimed (merge := merge) (n := n) (by assumption) selected
      | exact ⟨rfl, rfl⟩
      | contradiction
  case admission =>
    cases label
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact terminalDispatchFromTimed (merge := merge) (n := n) (by assumption) selected
      | (cases ‹AdmissionControls.DispatchObservation _ _ _› <;>
         exact False.elim (selected.elim (fun h => h) (by rintro ⟨_, h⟩; cases h)))
      | contradiction
  case parent =>
    cases label
    cases ‹ParentCapacityControls.MoveWith _ _ _ _ _› <;> first
      | exact terminalDispatchFromTimed (merge := merge) (n := n) (by assumption) selected
      | (cases ‹AdmissionControls.DispatchObservation _ _ _› <;>
         exact False.elim (selected.elim (fun h => h) (by rintro ⟨_, h⟩; cases h)))
      | contradiction
  case eligibility =>
    cases label
    exact False.elim (selected.elim (fun h => h) (by rintro ⟨_, h⟩; cases h))
  case duties =>
    cases ‹NativeDuties.Event› <;> try dsimp [timedEvent, NativeDuties.Event.timedEvent] at label
    all_goals try (cases ‹NativeDuties.Duty› <;> dsimp [timedEvent, NativeDuties.Event.timedEvent] at label)
    all_goals cases label
    all_goals first | exact False.elim selected |
      exact False.elim (selected.elim (fun h => h) (by rintro ⟨_, h⟩; cases h))

private theorem terminalDroppedDispatch {merge n e t}
    (edge : RuleRunner.Step (terminalRules true) (terminalDroppedAt merge n) .dispatch e t)
    (selected : dispatchSelected e) : terminalPulse .dispatch e := by
  rcases selected with ⟨event, label, handler⟩ | ⟨id, label⟩ | localEvent
  · exact terminalDispatchTimedOffer edge label (by cases event <;> first | exact handler | exact Or.inl handler)
  · exact terminalDispatchTimedOffer edge label (Or.inr ⟨id, rfl⟩)
  cases e <;> try (change False at localEvent; contradiction)
  case request event =>
    have settled := RetryTrace.committedCursorOffersExcluded (rules := terminalRules true)
      (s := terminalDroppedAt merge n) (id := 5) rfl
    cases event <;> try (change False at localEvent; contradiction)
    exact (settled.1 _ _ edge).elim
  case duties event =>
    cases event <;> try (change False at localEvent; contradiction)
    case session =>
      cases edge
      cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
      obtain ⟨attempt, failure, found⟩ : ∃ attempt failure,
        (terminalDroppedAt merge n).native.duties.failures attempt = some failure := ⟨_, _, by assumption⟩
      cases found
    case finalized =>
      cases edge
      · cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
        cases ‹NativeFinalization.Step _ _ _ _ _ _›
        obtain ⟨_, found⟩ : ∃ outcome, (terminalDroppedAt merge n).native.finalization.outcomes _ = some outcome :=
          ⟨_, by assumption⟩
        cases found
      · expose_names
        simp [terminalRules, RuleRunner.Rules.creditsWrongDelivery] at fault
      · contradiction
  case finalization event =>
    cases event <;> try (change False at localEvent; contradiction)
    cases edge
    cases ‹NativeFinalization.StepWith _ _ _ _ _ _ _›
    obtain ⟨_, found⟩ : ∃ outcome, (terminalDroppedAt merge n).native.finalization.recorded _ = some outcome :=
      ⟨_, by assumption⟩
    cases found
  case workerDueSource event =>
    cases event <;> try (change False at localEvent; contradiction)
    cases edge
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›
    obtain ⟨attempt, since, due, found⟩ : ∃ attempt since due,
      (terminalDroppedAt merge n).native.workers.due (attempt, since) = some due := ⟨_, _, _, by assumption⟩
    cases found
  case openChoice => cases edge; exact (pendingStopBlocksIdle merge n _ (by assumption)).elim
  case drain event =>
    cases event <;> try (change False at localEvent; contradiction)
    all_goals cases edge
    all_goals cases ‹NativeDrain.Step _ _ _ _ _ _›
    all_goals expose_names
    case boot => cases (terminalDroppedLedger merge n _).2.symm.trans down
    all_goals first
      | exact (terminalDroppedNotDraining (merge := merge) (n := n) draining).elim
      | (obtain ⟨_, old, target, phase⟩ := (‹NativeDrain.InDrain _ _ _›)
         exact (terminalDroppedNotDraining (merge := merge) (n := n) phase).elim)

private theorem terminalDroppedQuiet (merge : OpaqueMerge.State) (n : Nat) :
    QuietAtWith (terminalRules true) (terminalDroppedAt merge n) (terminalRecoveredMail true) terminalPulse where
  daemon _ _ edge selected := (terminalDroppedDaemon edge selected).elim
  dispatch _ _ edge selected := terminalDroppedDispatch edge selected
  transport _ _ _ edge := terminalDroppedMail merge n edge
  duty d attempt _ _ _ := by
    intro edge
    obtain ⟨_, _, key, openDuty, _⟩ := edge.deliveryExactly
    exact terminalDroppedNoDuty merge n key d openDuty
  scopedOffers e _ _ := terminalDroppedScoped merge n e

theorem terminalUnansweredTailTemporal (merge : OpaqueMerge.State) :
    Temporal (terminalUnansweredRunTail merge) := by
  apply temporalFromScheduledTail (finish := 0) (pulse := terminalPulse)
  · intro n _
    change QuietAtWith (terminalRules true) (atClock (terminalRecoveredEnd merge true) (0 + n / 2))
      (terminalRecoveredMail true) terminalPulse
    rw [terminalDropClock, Nat.zero_add]
    exact terminalDroppedQuiet merge (n / 2)
  · rintro p e ⟨rfl, rfl⟩
    exact terminalUnansweredTailServicesExactReply merge
  · intro n deadline
    refine ⟨2 * (deadline + n), by omega, ?_⟩
    change deadline ≤ 0 + 2 * (deadline + n) / 2
    omega
  · intro n episode active
    cases active
  · rfl

#print axioms terminalUnansweredTailTemporal

#print axioms terminalDroppedDaemon

#print axioms terminalDaemonTimedQuiet

end Engine.V7.Proofs.R12b.RecoveredDecision
