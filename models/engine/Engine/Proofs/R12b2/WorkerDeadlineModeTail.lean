import Engine.Proofs.R12b2.WorkerDeadlineModePrefix
import Engine.Proofs.R12b2.EmptyFleetServices
import Engine.Proofs.R12b2.ModeDutyFrame
import Engine.Proofs.R12b2.WorkInputs
import Engine.Proofs.R12b2.WorkerMeter
import Engine.Proofs.R12a.AttemptIdentity

namespace Engine.V7.Proofs.R12b2.WorkerDeadlineModeTail

open Engine.V6 Contracts TimedFleet FairContinuation
open Contracts.Proofs.R12b2
open WorkerDeadlineModePrefix (spentModeLegacyPrefix)

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def legacyRow : Issue := { row with stepless := false, modeEpoch := 3 }
private def slot : Admission.Reservation := ⟨3, key, ⟨1, 0⟩, .needsGrant⟩

private theorem noOpenObligation {f : TimedFleet.State}
    (obligations : (NativeDuties.world f).dispatch.obligations = put (fun _ => none) 9 (some ⟨key, 0, 1⟩))
    (decided : (NativeDuties.world f).dispatch.decided 9 = some WorkCommit.workRequest)
    (refusals : ∀ id, f.refusalDuties id = none)
    (parent : ∀ k, f.fleet.engine.owed k = none) (duty : NativeDuties.Duty) :
    ¬ NativeDuties.Open f key duty := by
  intro ready
  cases duty with
  | work id =>
    obtain ⟨d, found, _, unused⟩ := ready
    by_cases nine : id = 9
    · subst id; rw [decided] at unused; cases unused
    · rw [obligations, put, ite_eq_right nine] at found
      cases found
  | refusal id => obtain ⟨_, found, _, _⟩ := ready; rw [refusals] at found; cases found
  | parent k => obtain ⟨_, _, ⟨_, found⟩, _, _⟩ := ready; rw [parent] at found; cases found

private theorem idleAfterWork (merge : OpaqueMerge.State) (stage : Bool) :
    NativeChoice.idleScope ((WorkerLaunch.runningPrefix merge).state (if stage then 16 else 12)).fleet key := by
  cases stage <;>
    exact ⟨⟨row, rfl, rfl, Or.inl rfl⟩, ⟨slot, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩,
      (by intro _ _ absent; cases absent), (by intro _ _ absent; cases absent),
      noOpenObligation rfl rfl (fun _ => rfl) (fun _ => rfl)⟩

private theorem choiceOwedThroughWorkerReady (merge : OpaqueMerge.State) :
    ((WorkerLaunch.runningPrefix merge).state 16).native.choice.candidate key 0 := by
  let p := WorkerLaunch.runningPrefix merge
  have workCommit : (p.state 12).native.choice.candidate key 0 := by
    change ((p.state 11).native.choice.capture (p.state 11).fleet (p.state 12).fleet).candidate key 0
    refine Or.inr ⟨⟨idleAfterWork merge false, 3, rfl, rfl⟩, ?_, ?_, rfl⟩
    · intro ready
      exact ready.1.2.2.2.2 (.work 9) ⟨⟨key, 0, 1⟩, rfl, rfl, rfl⟩
    · intro _ earlier
      rcases earlier with ⟨_, idle⟩ | ⟨⟨idle, _⟩, _⟩ <;>
        exact idle.2.2.2.2 (.work 9) ⟨⟨key, 0, 1⟩, rfl, rfl, rfl⟩
  change ((p.state 12).native.choice.capture (p.state 15).fleet (p.state 16).fleet).candidate key 0
  exact Or.inl ⟨workCommit, idleAfterWork merge true⟩

private noncomputable def choiceOpened (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := (spentModeLegacyPrefix merge).state 29
  { s with
    fleet := NativeChoice.openOwed s.fleet key 31 0 1
    native := { s.native with choice := s.native.choice.openChoice key 31 } }

private theorem openLegacyChoice (merge : OpaqueMerge.State) :
    RuleRunner.Step Original ((spentModeLegacyPrefix merge).state 29) .dispatch (.openChoice key 31) (choiceOpened merge) := by
  let s := (spentModeLegacyPrefix merge).state 29
  have idle : NativeChoice.idleScope s.fleet key :=
    ⟨⟨legacyRow, rfl, rfl, Or.inl rfl⟩, ⟨slot, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩,
      (by intro _ _ absent; cases absent), (by intro _ _ absent; cases absent),
      noOpenObligation rfl rfl (fun _ => rfl) (fun _ => rfl)⟩
  exact .openChoice s key 31 0 {} rfl (choiceOwedThroughWorkerReady merge) idle ⟨rfl, rfl⟩ rfl

noncomputable def modeSettledPrefix (merge : OpaqueMerge.State) : Prefix Original 33 :=
  let p := appendNative (spentModeLegacyPrefix merge) .dispatch (.openChoice key 31)
    (choiceOpened merge) (openLegacyChoice merge) (by exact Or.inr (Or.inl True.intro))
  WorkStop.appendReceipt .original p (.grant 3) (.grant (.committed ⟨0, 2⟩))
    (by intro id h; cases h) (by intro h; cases h) rfl rfl rfl rfl rfl

private def clockView (s : RuleRunner.State) (sender : RuleRunner.SenderState) (n : Nat) : Cut :=
  ⟨{ s with fleet := { s.fleet with now := s.fleet.now + n } }, sender⟩

private noncomputable def view (merge : OpaqueMerge.State) (n : Nat) : Cut :=
  clockView ((modeSettledPrefix merge).state 33) ((modeSettledPrefix merge).sender 33) n

private theorem settledAttempts (merge : OpaqueMerge.State) (n id : Nat) :
    (world (view merge n).state).daemon.attempts id =
      if id = 3 then some ⟨key, .architect, .ended⟩ else if id = 7 then some ⟨key, .worker, .ended⟩ else none := by
  by_cases three : id = 3
  · subst id; rfl
  by_cases seven : id = 7
  · subst id; rfl
  let a : Attempt := ⟨key, .architect, .running⟩
  let w : Attempt := ⟨key, .worker, .running⟩
  let aMap := put (put (fun _ => none) 3 (some { a with phase := .pending })) 3 (some a)
  let wMap := put (put aMap 7 (some { w with phase := .pending })) 7 (some w)
  change put (put wMap 7 (some { w with phase := .ended })) 3 (some { a with phase := .ended }) id = _
  simp [put, aMap, wMap, three, seven]

private theorem allEnded (merge : OpaqueMerge.State) (n : Nat) : AttemptsEnded (view merge n).state.fleet := by
  intro id attempt found
  rw [settledAttempts] at found
  split at found
  · cases found; rfl
  · split at found
    · cases found; rfl
    · cases found

private theorem onlyLegacyIssue (merge : OpaqueMerge.State) (n i : Nat) (x : Issue)
    (found : (world (view merge n).state).dispatch.issues i = some x) : i = 0 ∧ x = legacyRow := by
  by_cases root : i = 0
  · subst i; exact ⟨rfl, (Option.some.inj found).symm⟩
  let todo : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
  let base := put (put (fun _ => none) 0 (some todo)) 0 (some row)
  let fence := put base 0 (some { row with modeEpoch := 1 })
  let abort := put fence 0 (some { row with modeEpoch := 2 })
  let second := put abort 0 (some { row with modeEpoch := 3 })
  change put second 0 (some legacyRow) i = some x at found
  simp [put, root, second, abort, fence, base] at found

private theorem noNativeDecider (merge : OpaqueMerge.State) (n : Nat) (k : EscalationKey) :
    ¬ RuleRunner.nativeDeciderOwns (view merge n).state.native.drain (view merge n).state.fleet k := by
  rintro ⟨x, found, _, stepless, _⟩
  obtain ⟨_, rfl⟩ := onlyLegacyIssue merge n _ x found
  cases stepless

private theorem noLaunch (merge : OpaqueMerge.State) (n : Nat) {event next}
    (step : RuleRunner.Step Original (view merge n).state .daemon (.fleet event) next)
    (launch : FleetLaunch event) : False := by
  cases event <;> try exact (show False from launch)
  case start k id =>
    have permit : Original.permitsNativeFleet (view merge n).state (.start k id) next.fleet := by
      cases step <;> assumption
    rcases permit.2.2.2.1 with native | foreign
    · exact noNativeDecider merge n k native
    · cases foreign
  case worker k id =>
    have permit : Original.permitsNativeFleet (view merge n).state (.worker k id) next.fleet := by
      cases step <;> assumption
    rcases permit.2.2.2.1 with native | foreign
    · exact noNativeDecider merge n k native
    · cases foreign

private theorem noChoice (merge : OpaqueMerge.State) (n : Nat) (k : EscalationKey) (since : Nat) :
    ¬ (view merge n).state.native.choice.candidate k since := by
  let p := WorkerLaunch.runningPrefix merge
  intro ⟨different, candidate⟩
  change ((p.state 12).native.choice.capture (p.state 15).fleet (p.state 16).fleet).candidate k since at candidate
  have idle : NativeChoice.idleScope (p.state 16).fleet k := by
    rcases candidate with ⟨_, idle⟩ | ⟨⟨idle, _⟩, _⟩ <;> exact idle
  obtain ⟨x, found, same, _⟩ := idle.1
  have root : k.issue = 0 := by
    by_cases atIssue : k.issue = 0
    · exact atIssue
    · change put (put (fun _ => none) 0 (some ({ row := ⟨.todo, true, ⟨1, 0⟩⟩ } : Issue))) 0 (some row)
        k.issue = some x at found
      simp [put, atIssue] at found
  have atRow : row = x := by
    change put (put (fun _ => none) 0 (some ({ row := ⟨.todo, true, ⟨1, 0⟩⟩ } : Issue))) 0 (some row)
        k.issue = some x at found
    rw [root] at found
    exact Option.some.inj found
  subst x
  exact different (same.trans (by rcases k; cases root; rfl))

private theorem noDrain (merge : OpaqueMerge.State) (n i : Nat) :
    let s := (view merge n).state
    let l := s.native.drain.ledger s.fleet i
    l.process ≠ .crashed ∧ ∀ old target, l.phase ≠ .draining old target := by
  dsimp only
  by_cases root : i = 0
  · subst i; exact ⟨(by intro h; cases h), (by intro _ _ h; cases h)⟩
  have noControl : (view merge n).state.native.drain.control i = none := by
    change put (put (put (put (fun _ => none) 0
      (some ({ phase := .draining .a2 .a1, epoch := 1 } : NativeDrain.Control))) 0
      (some { phase := .active .a2, epoch := 2 })) 0
      (some { phase := .draining .a2 .a1, epoch := 3 })) 0
      (some { phase := .active .a1, epoch := 3 }) i = none
    simp [put, root]
  unfold NativeDrain.State.ledger
  rw [noControl]
  generalize (NativeDrain.world (view merge n).state.fleet).dispatch.issues i = current
  cases current <;> exact ⟨(by intro h; cases h), (by intro _ _ h; cases h)⟩

private theorem noAuthoredOpen (merge : OpaqueMerge.State) (n id : Nat) (d : AuthoredDecision)
    (found : (world (view merge n).state).agents.decisions id = some d)
    (blank : (world (view merge n).state).dispatch.decided id = none) : False := by
  by_cases nine : id = 9
  · subst id; cases blank
  · let choice : AuthoredDecision := ⟨0, 3, key, 0, WorkCommit.workKey, WorkCommit.workRequest⟩
    change put (fun _ => none) 9 (some choice) id = some d at found
    simp [put, nine] at found

private theorem quietTables (merge : OpaqueMerge.State) (n : Nat) : NoQueuedNativeWork (view merge n).state := by
  let s := (view merge n).state
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, noChoice merge n, fun i => (noDrain merge n i).1, ?_⟩
  · constructor
    case attemptsEnded => exact allEnded merge n
    case noWorkOffer =>
      intro duty offer
      cases duty with
      | deliver id => obtain ⟨_, _, authored, _⟩ := offer; cases authored
      | commit id d =>
        obtain ⟨_, _, _, _, _, _, authored, _, blank, _⟩ := offer
        exact noAuthoredOpen merge n id d authored blank
    case noCandidate =>
      intro i x _ offer
      obtain ⟨rfl, _⟩ := onlyLegacyIssue merge n i x offer.1.1
      exact offer.2.2 slot (List.mem_cons_self ..) rfl
    case noFailedChild =>
      intro k _ _ parent
      have blank : (world s).dispatch.parents k.child.issue = none := by
        change put (fun _ => none) 0 none k.child.issue = none; simp [put]
      cases blank.symm.trans parent.1
    case noOverdue => intro _ _ absent; cases absent
    case pendingSettled => intro _ _ absent; cases absent
    case noRelease =>
      intro res present
      have same : res = slot := List.eq_of_mem_singleton present
      subst res
      rintro (⟨why, refusal⟩ | ⟨x, found, invalid⟩)
      · cases refusal
      · obtain ⟨_, rfl⟩ := onlyLegacyIssue merge n 0 x found
        rcases invalid with stale | done | backlog | icebox | triage
        · exact stale rfl
        · cases done
        · cases backlog
        · cases icebox
        · cases triage
    case grantsSettled =>
      intro id req sent blank
      by_cases hit : id = 3
      · subst id; cases blank
      · change put (fun _ => none) 3 (some slot) id = some req at sent
        simp [put, hit] at sent
    case workSettled =>
      intro id req sent blank
      by_cases hit : id = 11
      · subst id; cases blank
      · change put (fun _ => none) 11 (some WorkCommit.queuedDuty) id = some req at sent
        simp [put, hit] at sent
    case terminalSettled => intro _ _ sent; cases sent
    all_goals first | (unfold EmptyDialogue; intro _; rfl) | (intros; rfl)
  all_goals first | (intros; rfl) | (intro h; cases h)

private def nextTick (s : RuleRunner.State) : TimedFleet.State := { s.fleet with now := s.fleet.now + 1 }

private theorem tickDrain (s : RuleRunner.State) (configured : s.native.limits = some {}) :
    Original.permitsDrainFleet s .tick (nextTick s) := by
  unfold RuleRunner.Rules.permitsDrainFleet
  rw [configured]
  refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ h; cases kind <;> cases h
  · rintro _ ⟨kind, _⟩ h; cases kind <;> cases h

private theorem plainTick (s : RuleRunner.State) (configured : s.native.limits = some {})
    (unattached : s.modeIssue = none) (untracked : s.gap = none)
    (unbuffered : s.native.pendingInput = none) (idle : s.native.pendingRelease = none)
    (noLive : ∀ id key, (world s).daemon.attempts id ≠ some ⟨key, .worker, .running⟩) :
    ComposedStep Original s sender .daemon (.fleet .tick) none { s with fleet := nextTick s } sender := by
  have allowed : Original.allowsNormal s.native := by
    unfold RuleRunner.Rules.allowsNormal
    rw [unbuffered]
    trivial
  have native : Original.permitsNativeFleet s .tick (nextTick s) := by
    unfold RuleRunner.Rules.permitsNativeFleet
    rw [configured]
    exact ⟨allowed, trivial⟩
  have edge : RuleRunner.Step Original s .daemon (.fleet .tick)
      { s with fleet := nextTick s, native := s.native.captureFleet s.fleet .tick (nextTick s) } :=
    .fleet _ (.native (.tick _)) (by intro _ h; rw [unattached] at h; cases h)
      untracked trivial (Or.inl rfl) native (tickDrain s configured)
  have frame : s.native.captureFleet s.fleet .tick (nextTick s) = s.native :=
    clockNativeFrame s _ configured idle noLive
  rw [frame] at edge
  exact ⟨edge, rfl, Or.inr (Or.inl allowed)⟩

private theorem clockInputs (merge : OpaqueMerge.State) (n : Nat) :
    let s := (view merge n).state
    s.native.limits = some {} ∧ s.modeIssue = none ∧ s.gap = none ∧
      s.native.pendingInput = none ∧ s.native.pendingRelease = none :=
  ⟨rfl, rfl, rfl, rfl, rfl⟩

private theorem clockViewSuccessor (s : RuleRunner.State) (sender : RuleRunner.SenderState) (n : Nat) :
    (clockView s sender (n + 1)).state =
      { (clockView s sender n).state with fleet := nextTick (clockView s sender n).state } ∧
      (clockView s sender (n + 1)).sender = (clockView s sender n).sender := ⟨rfl, rfl⟩

private theorem clockSuccessor (merge : OpaqueMerge.State) (n : Nat) :
    (view merge (n + 1)).state = { (view merge n).state with fleet := nextTick (view merge n).state } ∧
      (view merge (n + 1)).sender = (view merge n).sender :=
  clockViewSuccessor ((modeSettledPrefix merge).state 33) ((modeSettledPrefix merge).sender 33) n

private theorem tick (merge : OpaqueMerge.State) (n : Nat) :
    ComposedStep Original (view merge n).state (view merge n).sender
      .daemon (.fleet .tick) none (view merge (n + 1)).state (view merge (n + 1)).sender := by
  obtain ⟨cfg, unattached, gap, input, release⟩ := clockInputs merge n
  obtain ⟨nextState, nextSender⟩ := clockSuccessor merge n
  rw [nextState, nextSender]
  exact plainTick _ cfg unattached gap input release
    (fun id _ running => by cases allEnded merge n id _ running)

private theorem modeTail (merge : OpaqueMerge.State) : SettledCuts Original (view merge) := by
  refine ⟨tick merge, (fun n => Nat.lt_succ_self _), ?_, ?_, ?_, ?_, ?_⟩
  · intro n _ _ need
    exact noNeededNativeStep _ (quietTables merge n) (noLaunch merge n) (fun _ => rfl) need _
  · intro n _ need
    exact noScopedHandlerOutsideDrain _ (fun i => (noDrain merge n i).2) (by intro _ _ h; cases h)
      (fun id d reject => noAuthoredOpen merge n id d reject.2.1 reject.2.2.1) need
  · intro _ _ _ _
    apply noSenderAfterSettlingNonWorkRequests
    · intro req
      change put (put (fun _ => none) (.grant 3) (some ())) (.grant 3) none req = none
      simp [put]
    · intro req nonWork sent blank
      cases req with
      | grant id =>
        by_cases hit : id = 3
        · subst id; cases blank
        · exact sent (by change put (fun _ => none) 3 (some slot) id = none; simp [put, hit])
      | terminal _ => exact sent rfl
      | parent _ => exact sent rfl
      | work id => exact nonWork id rfl
  · intro n
    exact noOfferingWithoutArchitect _ (fun _ id reader => by cases allEnded merge n id _ reader.2) _
  · intro _ _ h; cases h

private def grant : RuleRunner.RequestRef := .grant 3

private def event (n : Nat) : RuleRunner.Event :=
  if n < 16 then WorkTail.workEvent .heartbeat false n else
    match n with
    | 17 | 27 => .drain (.fence 0 .a1)
    | 18 => .drain (.complete 0 (.admissionGrant 0, 3))
    | 19 => .drain (.complete 0 (.start, 3))
    | 20 => .drain (.complete 0 (.executionGrant, 3))
    | 21 => .drain (.complete 0 (.workDecision, 9))
    | 22 => .drain (.complete 0 (.start, 7))
    | 23 => .drain (.complete 0 (.executionGrant, 7))
    | 24 => .drain (.abortSwitch 0 1)
    | 25 => .retireOlder 7
    | 26 => .retireOlder 3
    | 28 => .drain (.finishSwitch 0 3 .a1)
    | 29 => .openChoice key 31
    | 30 => .sender (.offer grant)
    | 31 => .sender (.arrive grant)
    | 32 => .sender (.receive grant)
    | _ => .fleet .tick

private def owner (n : Nat) : Part :=
  if n < 16 then WorkTail.workOwner .heartbeat n else
    if 17 ≤ n ∧ n ≤ 24 ∨ 27 ≤ n ∧ n ≤ 30 then .dispatch else .daemon

private def senderEvent : Nat → Option RuleRunner.SenderAction
  | 30 => some (.offer grant)
  | 31 => some (.arrive grant)
  | 32 => some (.receive grant)
  | _ => none

private def entries (n : Nat) : Option Input :=
  if n < 16 then (WorkTail.workScript .heartbeat).at n else
    if n = 31 then some (.senderAccepted grant) else none

private def script : InputTrace := sampleScript entries (fun _ => true) {}

local macro "split_mode_sample " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
    _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | rest)

private theorem fitted {merge : OpaqueMerge.State} (r : Runner Original)
    (states : ∀ n ≤ 33, r.state n = (modeSettledPrefix merge).state n)
    (events : ∀ n, r.event n = event n) (owners : ∀ n, r.owner n = owner n)
    (senders : ∀ n, r.senderEvent n = senderEvent n) : CausalInputs r script := by
  have config : (r.state 0).native.limits = some {} := by rw [states 0 (by decide)]; rfl
  have started : StartSent r 5 3 key := by
    unfold StartSent Seen; rw [events, states 6 (by decide)]
    exact ⟨rfl, rfl, rfl⟩
  have workerStarted : StartSent r 13 7 key := by
    unfold StartSent Seen; rw [events, states 14 (by decide)]
    exact ⟨rfl, rfl, rfl⟩
  have reply : RuleRunner.DurableReply (r.state 4) grant ≠ none := by
    rw [states 4 (by decide)]; intro h; cases h
  refine ⟨⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    sampleScriptDelivers (fun _ _ _ _ => rfl), sampleScriptListed, sampleScriptOrdered, config⟩, ?_, ?_, ?_⟩
  · constructor
    · intro n entry found; rw [events] at found
      split_mode_sample n <;> cases found <;> rfl
    · intro n entry typed found; rw [events]
      split_mode_sample n <;> cases found <;> first | rfl | cases typed
  · intro n id; rw [events]
    split_mode_sample n <;> constructor <;> intro h <;> cases h <;> rfl
  · intro n stop; rw [events]
    split_mode_sample n <;> constructor <;> intro h <;> cases h
  · intro n id seen; unfold Seen at seen; rw [events] at seen
    split_mode_sample n <;> cases seen <;>
      first | exact ⟨6, by decide, rfl⟩ | exact ⟨14, by decide, rfl⟩
  · intro n id seen; unfold Seen at seen; rw [events] at seen
    split_mode_sample n <;> cases seen
  · intro n ep seen; unfold Seen at seen; rw [events] at seen
    split_mode_sample n <;> cases seen
  · intro n ep; rw [events]
    split_mode_sample n <;> constructor <;> intro h <;> cases h
  · intro n id lost; rw [events] at lost
    split_mode_sample n <;> cases lost
  · intro n disconnected; rw [events] at disconnected
    split_mode_sample n <;> cases disconnected
  · intro n e sent who label; rw [senders] at sent; rw [owners] at who; rw [events] at label
    split_mode_sample n <;> try cases sent <;> try cases who <;> cases label <;> rfl
  · intro n req arrival; rw [senders] at arrival
    split_mode_sample n <;> cases arrival <;> rfl
  · intro n req lost; rw [senders] at lost; split_mode_sample n <;> cases lost
  · intro n req silent; rw [senders] at silent; split_mode_sample n <;> cases silent
  · intro n e controller _; rw [owners] at controller; split_mode_sample n <;> cases controller
  · intro n e dispatch seen command; unfold Seen at seen; rw [owners] at dispatch; rw [events] at seen
    split_mode_sample n <;> try cases dispatch <;> cases seen <;> first | rfl | cases command
  · intro n id inbound; rw [events] at inbound
    split_mode_sample n <;> cases inbound <;>
      first | exact ⟨5, by decide, _, started⟩ | exact ⟨13, by decide, _, workerStarted⟩
  · intro n stop inbound; rw [events] at inbound; split_mode_sample n <;> cases inbound
  · intro n req arrived; split_mode_sample n <;> cases arrived
    exact ⟨4, by decide, reply⟩

private structure Witness (merge : OpaqueMerge.State) where
  run : Runner Original
  boot : Boots run
  inputs : CausalInputs run script
  fair : Temporal run
  states : ∀ n ≤ 33, run.state n = (modeSettledPrefix merge).state n
  events : ∀ n, run.event n = event n
  tail : ∀ n, run.state (33 + n) = (view merge n).state

private theorem releaseCarry (merge : OpaqueMerge.State) : (modeSettledPrefix merge).ReleaseCarry := by
  intro n early _ active _
  split_mode_sample n <;> first | omega | cases active

private theorem prefixLabels (merge : OpaqueMerge.State) (n : Nat) (early : n < 33) :
    let p := modeSettledPrefix merge
    p.event n = event n ∧ p.owner n = owner n ∧ p.senderEvent n = senderEvent n := by
  split_mode_sample n <;> first | omega | exact ⟨rfl, rfl, rfl⟩

private theorem prefixBoot (merge : OpaqueMerge.State) (r : Runner Original)
    (states : r.state 0 = (modeSettledPrefix merge).state 0)
    (sender : r.sender 0 = {}) : Boots r := by
  unfold Boots
  rw [states]
  exact ⟨⟨_, _, _, rfl⟩, ⟨.a2, rfl⟩, (by intro _ h; cases h), (by intro _ h; cases h), sender, rfl⟩

private theorem clockViewBase (s : RuleRunner.State) (sender : RuleRunner.SenderState) :
    (clockView s sender 0).state = s ∧ (clockView s sender 0).sender = sender := ⟨rfl, rfl⟩

private theorem modeBase (merge : OpaqueMerge.State) :
    (view merge 0).state = (modeSettledPrefix merge).state 33 ∧
    (view merge 0).sender = (modeSettledPrefix merge).sender 33 :=
  clockViewBase ((modeSettledPrefix merge).state 33) ((modeSettledPrefix merge).sender 33)

set_option maxHeartbeats 1000000 in
private theorem witness (merge : OpaqueMerge.State) : Nonempty (Witness merge) := by
  let p := modeSettledPrefix merge
  have frame := releaseCarry merge
  obtain ⟨r, _, fair, _, _, _, states, cut, tail, final⟩ :=
    joinSettledPair (left := Original) (right := Original) (cut := 33)
      (lview := view merge) (rview := view merge) p p
    (modeTail merge) (modeTail merge) (modeBase merge) (modeBase merge) frame frame
  have labels (n : Nat) : r.event n = event n ∧ r.owner n = owner n ∧ r.senderEvent n = senderEvent n := by
    by_cases early : n < 33
    · have before := cut n early
      have localLabels := prefixLabels merge n early
      exact ⟨before.1.trans localLabels.1, before.2.2.1.trans localLabels.2.1,
        before.2.2.2.2.1.trans localLabels.2.2⟩
    · have idx : n = 33 + (n - 33) := by omega
      have quiet : event n = .fleet .tick ∧ owner n = .daemon ∧ senderEvent n = none := by
        split_mode_sample n <;> first | omega | exact ⟨rfl, rfl, rfl⟩
      rw [quiet.1, quiet.2.1, quiet.2.2]
      have after := tail (n - 33)
      simpa only [← idx] using And.intro after.1 (And.intro after.2.2.1 after.2.2.2.2.1)
  have boot := prefixBoot merge r (states 0 (by decide)).1 ((states 0 (by decide)).2.2.1.trans rfl)
  exact ⟨⟨r, boot, fitted r (fun n le => (states n le).1) (fun n => (labels n).1)
    (fun n => (labels n).2.1) (fun n => (labels n).2.2),
    fair, fun n le => (states n le).1, fun n => (labels n).1, fun n => (final n).1⟩⟩

private theorem Witness.atState {merge : OpaqueMerge.State} (w : Witness merge)
    (n : Nat) (late : 33 ≤ n) : w.run.state n = (view merge (n - 33)).state := by
  have idx : 33 + (n - 33) = n := by omega
  simpa only [idx] using w.tail (n - 33)

private theorem neverReplaced {merge : OpaqueMerge.State} (w : Witness merge) (m : Nat) (late : 25 ≤ m) :
    ¬ IssueReplaced w.run m key := by
  have rowShape : ∃ (legacyEnabled : Bool) (epoch : Nat), (world (w.run.state m)).dispatch.issues 0 =
      some { row with stepless := legacyEnabled, modeEpoch := epoch } := by
    by_cases early : m < 33
    · rw [w.states m (Nat.le_of_lt early)]
      split_mode_sample m <;> first | omega | exact ⟨_, _, rfl⟩
    · rw [w.atState m (by omega)]
      exact ⟨false, 3, rfl⟩
  obtain ⟨_, _, known⟩ := rowShape
  rintro ⟨x, found, changed⟩
  change (world (w.run.state m)).dispatch.issues 0 = some x at found
  cases Option.some.inj (known.symm.trans found)
  rcases changed with closed | ⟨stop, stored, _⟩ | newer
  · cases closed
  · cases stored
  · exact newer rfl

private theorem retiredForever {merge : OpaqueMerge.State} (w : Witness merge) (m : Nat) (late : 25 < m) :
    (world (w.run.state m)).daemon.attempts 7 = some ⟨key, .worker, .ended⟩ := by
  by_cases early : m < 33
  · rw [w.states m (Nat.le_of_lt early)]
    split_mode_sample m <;> first | omega | rfl
  · rw [w.atState m (by omega)]; rfl

private theorem Witness.refutesSpentBudget {merge : OpaqueMerge.State} (w : Witness merge) :
    ¬ SpentBudgetProgress w.run (project w.run script) := by
  have before := w.states 25 (by decide)
  have running : (world (w.run.state 25)).daemon.attempts 7 = some ⟨key, .worker, .running⟩ := by rw [before]; rfl
  have reached : (project w.run script).workerBudget key.issue ≤ (project w.run script).workerSpent 25 7 := by
    change w.run.limits.workerBudget 0 ≤ (w.run.state 25).native.spent 7
    unfold Runner.limits
    rw [w.states 0 (by decide), before]
    exact Nat.le_refl 1
  have edge : w.run.event 25 = .retireOlder 7 := by rw [w.events]; rfl
  exact spentModeRetirementMissesBudget w.run script running reached edge (neverReplaced w) (retiredForever w)

/-- A genuine same-run mode retirement can win the race with the spent
budget handler and end its exact worker without an exhaustion record. -/
theorem modeRetirementRefutesSpentBudget (merge : OpaqueMerge.State) :
    ∃ r : Runner Original, Boots r ∧ CausalInputs r script ∧ Temporal r ∧
      ¬ SpentBudgetProgress r (project r script) := by
  obtain ⟨w⟩ := witness merge
  exact ⟨w.run, w.boot, w.inputs, w.fair, w.refutesSpentBudget⟩

private theorem runningBeforeRetirement {merge : OpaqueMerge.State} (w : Witness merge)
    (n id : Nat) (k : EscalationKey)
    (running : (world (w.run.state n)).daemon.attempts id = some ⟨k, .worker, .running⟩) :
    id = 7 ∧ k = key ∧ n ≤ 25 := by
  have early : n ≤ 33 := by
    by_cases h : n ≤ 33
    · exact h
    · rw [w.atState n (by omega)] at running
      cases allEnded merge (n - 33) id _ running
  obtain ⟨_, later⟩ := Contracts.Proofs.R12a.originalAttemptIdentity w.run early running
  have final : w.run.state 33 = (view merge 0).state := w.tail 0
  rw [final, settledAttempts] at later
  have who : id = 7 ∧ k = key := by
    split at later
    · cases later
    · split at later
      · exact ⟨by assumption, congrArg Attempt.key (Option.some.inj later).symm⟩
      · cases later
  obtain ⟨rfl, rfl⟩ := who
  refine ⟨rfl, rfl, ?_⟩
  apply Classical.byContradiction
  intro late
  have ended := retiredForever w n (Nat.lt_of_not_ge late)
  cases running.symm.trans ended

private theorem exactRetirement {merge : OpaqueMerge.State} (w : Witness merge) :
    StaleWorkerRetirement w.run 25 7 key := by
  apply staleRetirementOfEdge
  · rw [w.events]; rfl
  · rw [w.states 25 (by decide)]; rfl

/-- The same fair run fails the prior budget conjunct and meets the new
deadline and budget clauses at its exact retirement edge. -/
theorem modeRetirementMeetsWorkerDeadline (merge : OpaqueMerge.State) :
    ∃ r : Runner Original, Boots r ∧ CausalInputs r script ∧ Temporal r ∧
      ¬ CombinedWorkerDeadline r (project r script) ∧
      WorkerDeadlineWithRetirement r (project r script) := by
  obtain ⟨w⟩ := witness merge
  refine ⟨w.run, w.boot, w.inputs, w.fair, fun old => w.refutesSpentBudget old.2.1, ?_, ?_, ?_⟩
  · intro n id k _ running _ _
    obtain ⟨rfl, rfl, before⟩ := runningBeforeRetirement w n id k running
    exact Or.inl ⟨25, before, Or.inr (Or.inr (Or.inr (Or.inr (exactRetirement w))))⟩
  · intro n id k running _
    obtain ⟨rfl, rfl, before⟩ := runningBeforeRetirement w n id k running
    exact ⟨25, before, Or.inr (Or.inr (exactRetirement w))⟩
  · intro n id _ _
    exact ⟨workerSpentNondecreasing w.run n id, originalWorkerStillWorkingNoActivity w.run script n id⟩

#print axioms modeRetirementMeetsWorkerDeadline

#print axioms modeRetirementRefutesSpentBudget

#print axioms modeTail

#print axioms modeSettledPrefix

end Engine.V7.Proofs.R12b2.WorkerDeadlineModeTail
