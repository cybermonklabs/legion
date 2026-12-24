import Engine.Proofs.R12b.EarlyAnswerHistory
import Engine.Proofs.R12b.AdmissionOriginal
import Engine.Proofs.R12b.RootShutdown
import Engine.Proofs.R12b.Quiet
import Engine.Proofs.R12a2.CloseMail

namespace Engine.V7.Proofs.R12b.PrematureRelease

open Engine.V6 Contracts TimedFleet FairContinuation EarlyAnswerTrace
open Contracts.Proofs.R12a2
open RuleRunner (SenderState SenderAction RequestRef ReplyPayload DurableReply)

noncomputable section

private def merge : OpaqueMerge.State :=
  OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
private def stoppedAt (faulty : Bool) := RootShutdown.stopped (afterWaitFork merge faulty)
private def retired (faulty : Bool) := RootShutdown.retired (afterWaitFork merge faulty)
private def settled (faulty : Bool) :=
  if faulty then Settled.atClock (retired true) 1 else RootShutdown.released (afterWaitFork merge false)

private theorem stopContext (faulty : Bool) : RootShutdown.Context (releaseRule faulty) (afterWaitFork merge faulty) := by
  cases faulty <;> constructor <;> first
    | rfl
    | exact (fun h => by cases h)
    | exact ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩

private theorem originalCleanup : RuleRunner.Step Original (retired false) .daemon
    (.fleet RootShutdown.release) (settled false) :=
  RootShutdown.releasesObsoleteSlot (stopContext false) (List.mem_cons_self ..)

private theorem noLiveWorker (id : Nat) (key : EscalationKey) :
    (world (retired true)).daemon.attempts id ≠ some ⟨key, .worker, .running⟩ := by
  intro found
  by_cases same : id = 3
  · subst id; cases found
  · change (put (put (fun _ : SessionId => none) 3
      (some (⟨RootShutdown.key, .architect, .pending⟩ : Attempt))) 3
      (some (⟨RootShutdown.key, .architect, .running⟩ : Attempt)) id).map _ = some _ at found
    simp [put, same] at found

private theorem mutantClock : RuleRunner.Step prematureRules (retired true) .daemon
    (.fleet .tick) (settled true) :=
  settledClockStep (retired true) 0 rfl rfl rfl rfl noLiveWorker

private def grantRef : RequestRef := .grant 3
private def stopRef : RequestRef := .terminal 4
private def grantReply : ReplyPayload := .grant (.committed ⟨0, 2⟩)
private def stopReply : ReplyPayload := .terminal .committed
private def grantReceived := CloseMail.received {} grantRef grantReply
private def mailComplete := CloseMail.received grantReceived stopRef stopReply

private theorem grantMailbox (faulty : Bool) :
    let s := settled faulty
    let rules := releaseRule faulty
    ComposedStep rules s {} .dispatch (.sender (.offer grantRef)) (some (.offer grantRef)) s (CloseMail.offered {} grantRef) ∧
    ComposedStep rules s (CloseMail.offered {} grantRef) .daemon (.sender (.arrive grantRef))
      (some (.arrive grantRef)) s (CloseMail.arrived {} grantRef) ∧
    ComposedStep rules s (CloseMail.arrived {} grantRef) .daemon (.sender (.receive grantRef))
      (some (.receive grantRef)) s grantReceived :=
  CloseMail.exchange (rules := releaseRule faulty) (s := settled faulty)
    (before := {}) (req := grantRef) (reply := grantReply)
    (fun _ h => by cases h) (by cases faulty <;> intro h <;> cases h)
    (by cases faulty <;> rfl) (CloseMail.vacantEmpty grantRef) (by cases faulty <;> rfl)

private theorem stopMailbox (faulty : Bool) :
    let s := settled faulty
    let rules := releaseRule faulty
    ComposedStep rules s grantReceived .dispatch (.sender (.offer stopRef)) (some (.offer stopRef))
      s (CloseMail.offered grantReceived stopRef) ∧
    ComposedStep rules s (CloseMail.offered grantReceived stopRef) .agent (.sender (.arrive stopRef))
      (some (.arrive stopRef)) s (CloseMail.arrived grantReceived stopRef) ∧
    ComposedStep rules s (CloseMail.arrived grantReceived stopRef) .agent (.sender (.receive stopRef))
      (some (.receive stopRef)) s mailComplete :=
  CloseMail.exchange (rules := releaseRule faulty) (s := settled faulty)
    (before := grantReceived) (req := stopRef) (reply := stopReply)
    (fun _ h => by cases h) (by cases faulty <;> intro h <;> cases h)
    (by cases faulty <;> rfl)
    (CloseMail.receivedKeepsVacant (req := grantRef) (reply := grantReply) (by decide) (CloseMail.vacantEmpty stopRef))
    (by cases faulty <;> rfl)

private def state (faulty : Bool) : Nat → RuleRunner.State
  | 14 => RootShutdown.submitted (afterWaitFork merge faulty)
  | 15 => stoppedAt faulty
  | 16 => RootShutdown.buffered (afterWaitFork merge faulty)
  | 17 => retired faulty
  | 18 | 19 | 20 | 21 | 22 | 23 | 24 => settled faulty
  | n => releaseSample merge faulty n

private def mail : Nat → SenderState
  | 19 => CloseMail.offered {} grantRef
  | 20 => CloseMail.arrived {} grantRef
  | 21 => grantReceived
  | 22 => CloseMail.offered grantReceived stopRef
  | 23 => CloseMail.arrived grantReceived stopRef
  | 24 => mailComplete
  | _ => {}

private def owner : Nat → Part
  | 8 | 10 | 13 | 22 | 23 => .agent
  | 0 | 1 | 3 | 9 | 14 | 18 | 21 => .dispatch
  | _ => .daemon

private def event (faulty : Bool) (n : Nat) : RuleRunner.Event :=
  match n with
  | 0 | 1 | 2 | 3 | 4 | 5 | 6 | 7 | 8 | 9 | 10 | 11 | 12 => releaseEvent faulty n
  | 13 => .fleet RootShutdown.submit
  | 14 => .fleet RootShutdown.answer
  | 15 => .ingress (.stopFeed RootShutdown.receipt)
  | 16 => .applyStop RootShutdown.receipt
  | 17 => .fleet (if faulty then .tick else RootShutdown.release)
  | 18 => .sender (.offer grantRef)
  | 19 => .sender (.arrive grantRef)
  | 20 => .sender (.receive grantRef)
  | 21 => .sender (.offer stopRef)
  | 22 => .sender (.arrive stopRef)
  | 23 => .sender (.receive stopRef)
  | _ => .fleet .tick

private def signal : Nat → Option SenderAction
  | 18 => some (.offer grantRef)
  | 19 => some (.arrive grantRef)
  | 20 => some (.receive grantRef)
  | 21 => some (.offer stopRef)
  | 22 => some (.arrive stopRef)
  | 23 => some (.receive stopRef)
  | _ => none

private def stoppedPrefix (faulty : Bool) : Prefix (releaseRule faulty) 24 where
  state := state faulty
  sender := mail
  owner := owner
  event := event faulty
  senderEvent := signal
  valid n within := by
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later
    · exact (registeredReleasePrefix merge faulty).valid 0 (by decide)
    · exact (registeredReleasePrefix merge faulty).valid 1 (by decide)
    · exact (registeredReleasePrefix merge faulty).valid 2 (by decide)
    · exact (registeredReleasePrefix merge faulty).valid 3 (by decide)
    · exact (registeredReleasePrefix merge faulty).valid 4 (by decide)
    · exact (registeredReleasePrefix merge faulty).valid 5 (by decide)
    · exact (registeredReleasePrefix merge faulty).valid 6 (by decide)
    · exact (registeredReleasePrefix merge faulty).valid 7 (by decide)
    · exact (registeredReleasePrefix merge faulty).valid 8 (by decide)
    · exact (registeredReleasePrefix merge faulty).valid 9 (by decide)
    · exact (registeredReleasePrefix merge faulty).valid 10 (by decide)
    · exact (registeredReleasePrefix merge faulty).valid 11 (by decide)
    · exact (registeredReleasePrefix merge faulty).valid 12 (by decide)
    · exact CloseMail.normalLocalStep (RootShutdown.submitStop (stopContext faulty))
        (by cases faulty <;> trivial)
    · exact CloseMail.normalLocalStep (RootShutdown.commitStop (stopContext faulty))
        (by cases faulty <;> trivial)
    · exact CloseMail.normalLocalStep (RootShutdown.takeStop (stopContext faulty))
        (by cases faulty <;> trivial)
    · exact ⟨RootShutdown.applyStop (stopContext faulty), rfl,
        by cases faulty <;> exact Or.inr (Or.inr ⟨_, rfl, rfl⟩)⟩
    · cases faulty
      · exact CloseMail.normalLocalStep originalCleanup trivial
      · exact CloseMail.normalLocalStep mutantClock trivial
    · exact (grantMailbox faulty).1
    · exact (grantMailbox faulty).2.1
    · exact (grantMailbox faulty).2.2
    · exact (stopMailbox faulty).1
    · exact (stopMailbox faulty).2.1
    · exact (stopMailbox faulty).2.2
    · omega

private theorem emptySlots (faulty : Bool) : (fleet (settled faulty)).occupied = [] := by
  cases faulty <;> rfl

private theorem noCandidate (faulty : Bool) (i : IssueId) (row : Issue) (route : Admission.Route) :
    ¬ (fleet (settled faulty)).admission.candidate i row route := by
  intro candidate
  by_cases exactIssue : i = 0
  · subst i
    have found : (world (settled faulty)).dispatch.issues 0 = some RootShutdown.parked := by
      cases faulty <;> exact RootShutdown.stoppedRow (afterWaitFork merge _)
    have same := Option.some.inj (candidate.1.1.symm.trans found)
    subst row
    have eligible := candidate.1.2.2
    cases faulty <;> cases eligible
  · have eligible := candidate.1.2.2
    cases faulty <;>
      change put (fun _ : IssueId => (none : Option Admission.Eligibility)) 0
        (some _) i = some _ at eligible
    all_goals simp [put, exactIssue] at eligible

private theorem ended (faulty : Bool) (id : SessionId) (attempt : Attempt)
    (found : (world (settled faulty)).daemon.attempts id = some attempt) : attempt.phase = .ended := by
  by_cases same : id = 3
  · subst id
    have shape : some (⟨RootShutdown.key, .architect, .ended⟩ : Attempt) = some attempt := by
      cases faulty <;> exact found
    rw [← Option.some.inj shape]
  · cases faulty <;>
      change (put (put (fun _ : SessionId => none) 3
        (some (⟨RootShutdown.key, .architect, .pending⟩ : Attempt))) 3
        (some (⟨RootShutdown.key, .architect, .running⟩ : Attempt)) id).map _ = some attempt at found
    all_goals simp [put, same] at found

private theorem committedAsk (faulty : Bool) (id : Nat) (ask : PersonAsk)
    (authored : (world (settled faulty)).agents.personAskIntents id = some ask) :
    (world (settled faulty)).dispatch.personAsks id ≠ none := by
  by_cases same : id = 2
  · subst id; cases faulty <;> intro absent <;> cases absent
  · cases faulty <;>
      change put (fun _ : Nat => (none : Option PersonAsk)) 2 (some _) id = some ask at authored
    all_goals simp [put, same] at authored

private theorem answeredGrant (faulty : Bool) (id : Nat) (res : Admission.Reservation)
    (recorded : (fleet (settled faulty)).grants id = some res) : (fleet (settled faulty)).grantReplies id ≠ none := by
  by_cases same : id = 3
  · subst id; cases faulty <;> intro absent <;> cases absent
  · cases faulty <;> change put (fun _ : Nat => (none : Option Admission.Reservation)) 3
      (some RootShutdown.res) id = some res at recorded
    all_goals simp [put, same] at recorded

private theorem answeredStop (faulty : Bool) (id : Nat) (req : TerminalRequest)
    (recorded : (fleet (settled faulty)).finalRequests id = some req) :
    (fleet (settled faulty)).finalReplies id ≠ none := by
  by_cases same : id = 4
  · subst id; cases faulty <;> intro absent <;> cases absent
  · cases faulty <;> change put (fun _ : Nat => (none : Option TerminalRequest)) 4
      (some RootShutdown.request) id = some req at recorded
    all_goals simp [put, same] at recorded

private theorem senderComplete (faulty : Bool) (req : RequestRef)
    (durable : DurableReply (settled faulty) req ≠ none) : mailComplete.reply req ≠ none := by
  cases req with
  | grant id =>
    by_cases same : id = 3
    · subst id; intro absent; cases absent
    · have missing : DurableReply (settled faulty) (.grant id) = none := by
        cases faulty <;>
          change (put (fun _ : Nat => (none : Option Admission.Reply)) 3
            (some (.committed ⟨0, 2⟩)) id).map ReplyPayload.grant = none
        all_goals simp [put, same]
      exact (durable missing).elim
  | terminal id =>
    by_cases same : id = 4
    · subst id; intro absent; cases absent
    · have missing : DurableReply (settled faulty) (.terminal id) = none := by
        cases faulty <;>
          change (put (fun _ : Nat => (none : Option TerminalReply)) 4
            (some .committed) id).map ReplyPayload.terminal = none
        all_goals simp [put, same]
      exact (durable missing).elim
  | work id => cases faulty <;> exact (durable rfl).elim
  | parent duty => cases faulty <;> exact (durable rfl).elim

private theorem quiet (faulty : Bool) : Settled.CutQuiet (settled faulty) mailComplete := by
  have ledger (i : IssueId) :
      (∃ mode, ((settled faulty).native.drain.ledger (settled faulty).fleet i).phase = .active mode) ∧
        ((settled faulty).native.drain.ledger (settled faulty).fleet i).process = .running := by
    have noControl : (settled faulty).native.drain.control i = none := by cases faulty <;> rfl
    unfold NativeDrain.State.ledger
    rw [noControl]
    cases (NativeDrain.world (settled faulty).fleet).dispatch.issues i <;> exact ⟨⟨_, rfl⟩, rfl⟩
  refine {
    unattached := ?_, ungapped := ?_, unbuffered := ?_, unqueued := ?_,
    ready := ?_, noReleaseActor := ?_, ended := ended faulty,
    noCandidate := noCandidate faulty, noAdmitted := Settled.noAdmittedOfEmpty (emptySlots faulty),
    noAge := ?_, noRetry := ?_,
    reportClosed := (fun _ _ found => by cases faulty <;> cases found),
    decisionClosed := (fun _ _ found => by cases faulty <;> cases found),
    workAnswered := (fun _ _ found => by cases faulty <;> cases found),
    noWake := (fun _ _ _ answered => by cases faulty <;> cases answered),
    askCommitted := committedAsk faulty,
    noParentPending := ?_, noParentOwed := ?_, noParentChoice := ?_, noParentDecision := ?_,
    noFailure := ?_, noWorkerDue := ?_, noSavedReady := ?_,
    noWorkerCancellation := (fun _ => by cases faulty <;> rfl),
    outcomeRecorded := (fun _ _ h => by cases faulty <;> cases h),
    recordPublished := (fun _ _ h => by cases faulty <;> cases h),
    ledgerActive := fun i => (ledger i).1, ledgerRunning := fun i => (ledger i).2,
    grantAnswered := answeredGrant faulty, terminalAnswered := answeredStop faulty,
    mailReceived := fun req _ => senderComplete faulty req,
    notOffered := CloseMail.receivedClearsOffers (CloseMail.receivedClearsOffers (fun _ => rfl)),
    notExpired := CloseMail.receivedClearsExpirations (CloseMail.receivedClearsExpirations (fun _ => rfl)) }
  all_goals cases faulty <;> first | rfl | exact ⟨0, rfl⟩ | exact (fun _ => rfl) | exact (fun _ _ => rfl)

private def policy (faulty : Bool) : Policy (releaseRule faulty) Nat Unit := by
  cases faulty
  · exact Settled.policy (quiet false) .original (emptySlots false) rfl
  · exact Settled.policy (quiet true) .prematureRelease (emptySlots true) rfl

private def entries : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility RuleRunner.grantLaunchVerdict)
  | 6 => some (.ready 3)
  | 8 => some (.agent authorEvent)
  | 10 => some (.agent declareEvent)
  | 13 => some (.agent RootShutdown.submit)
  | 15 => some (.stopFeed RootShutdown.receipt)
  | 19 => some (.senderAccepted grantRef)
  | 22 => some (.senderAccepted stopRef)
  | _ => none

private def input : InputTrace := sampleScript entries (fun _ => true) {}

@[simp] private theorem inputAt (n : Nat) : input.at n = entries n := by simp [input]

local macro "wait_cases " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later)

attribute [local simp] entries event owner releaseEvent releaseOwner signal nativeInputAt Input.isNativeIntake
attribute [local simp] timedEvent RuleRunner.Event.capturedFleet DispatchCommand RuleRunner.EligibilityVerdict.event
attribute [local simp] authorEvent commitEvent declareEvent registerEvent releaseLabel
attribute [local simp] RootShutdown.submit RootShutdown.answer RootShutdown.release

private theorem labels {faulty} (tail : Runner (releaseRule faulty)) (uniform initial sender)
    (ticks : ∀ n, tail.owner n = .daemon ∧ tail.event n = .fleet .tick ∧ tail.senderEvent n = none) :
    let r := (stoppedPrefix faulty).join tail uniform initial sender
    ∀ n, r.owner n = owner n ∧ r.event n = event faulty n ∧ r.senderEvent n = signal n := by
  intro r n
  let p := stoppedPrefix faulty
  by_cases before : n < 24
  · exact (p.joinBefore tail uniform initial sender).2 n before
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 24 ≤ n by omega)
    change (p.join tail uniform initial sender).owner (24 + k) = _ ∧
      (p.join tail uniform initial sender).event (24 + k) = _ ∧
      (p.join tail uniform initial sender).senderEvent (24 + k) = _
    rw [p.joinOwnerAtTail tail uniform initial sender k, p.joinEventAtTail tail uniform initial sender k,
      p.joinSenderEventAtTail tail uniform initial sender k, Nat.add_comm 24 k]
    exact ticks k

private theorem nativeFits {faulty} (r : Runner (releaseRule faulty)) (events : ∀ n, r.event n = event faulty n) :
    NativeInputsFit r input := by
  constructor
  · intro n entry; rw [events]; cases faulty <;> wait_cases n <;> simp
  · intro n entry native; rw [events]; cases faulty <;> wait_cases n <;> simp <;>
      (intro same; cases same <;> cases native)

private theorem sentAtFive {faulty} (tail : Runner (releaseRule faulty)) (uniform initial sender) :
    StartSent ((stoppedPrefix faulty).join tail uniform initial sender) 5 3 RootShutdown.key := by
  let p := stoppedPrefix faulty
  let r := p.join tail uniform initial sender
  refine ⟨?_, ?_, ?_⟩
  · change timedEvent (r.event 5) = _
    rw [(p.joinBefore tail uniform initial sender).2 5 (by decide) |>.2.1]
    rfl
  · change (timed (r.state 6)).sent 3 = _
    rw [(p.joinBefore tail uniform initial sender).1 6 (by decide) |>.1]
    rfl
  · change (world (r.state 6)).daemon.runtimeOutbox 3 = _
    rw [(p.joinBefore tail uniform initial sender).1 6 (by decide) |>.1]
    rfl

private theorem stoppedAtFourteen {faulty} (tail : Runner (releaseRule faulty)) (uniform initial sender) :
    NewStop ((stoppedPrefix faulty).join tail uniform initial sender) 14 RootShutdown.receipt := by
  let p := stoppedPrefix faulty
  let r := p.join tail uniform initial sender
  change r.owner 14 = _ ∧ _
  rw [(p.joinBefore tail uniform initial sender).2 14 (by decide) |>.1]
  refine ⟨rfl, RootShutdown.working, RootShutdown.parked, ?_, ?_, rfl, (by intro h; cases h), rfl, rfl⟩
  · rw [(p.joinBefore tail uniform initial sender).1 14 (by decide) |>.1]
    cases faulty <;> rfl
  · rw [(p.joinBefore tail uniform initial sender).1 15 (by decide) |>.1]
    exact RootShutdown.stoppedRow _

private theorem readyFits {faulty} (r : Runner (releaseRule faulty))
    (atEvent : ∀ n, r.event n = event faulty n) :
    (∀ n id, input.at n = some (.ready id) ↔ r.event n = .ingress (.ready id)) ∧
    (∀ n stop, input.at n = some (.stopFeed stop) ↔ r.event n = .ingress (.stopFeed stop)) ∧
    (∀ n id, Seen r n (.connected id) → ∃ k ≤ n, input.at k = some (.ready id)) := by
  refine ⟨?_, ?_, ?_⟩
  · intro n id; rw [atEvent]; cases faulty <;> wait_cases n <;> simp
  · intro n stop; rw [atEvent]; cases faulty <;> wait_cases n <;> simp
  · intro n id seen
    simp only [Seen, atEvent] at seen
    cases faulty <;> wait_cases n <;> simp at seen
    all_goals (cases seen; exact ⟨6, by decide, rfl⟩)

private theorem actorFits {faulty} (r : Runner (releaseRule faulty))
    (exactLabels : ∀ n, r.owner n = owner n ∧ r.event n = event faulty n ∧ r.senderEvent n = signal n) :
    (∀ n e, r.senderEvent n = none → r.owner n = .agent → timedEvent (r.event n) = some e →
      input.at n = some (.agent e)) ∧
    (∀ n e, r.owner n = .controller → timedEvent (r.event n) = some e →
      input.at n = some (.controller e)) ∧
    (∀ n e, r.owner n = .dispatch → Seen r n e → DispatchCommand e → input.at n = some (.dispatch e)) := by
  refine ⟨?_, ?_, ?_⟩
  · intro n e; rw [(exactLabels n).2.2, (exactLabels n).1, (exactLabels n).2.1]; cases faulty <;> wait_cases n <;> simp
  · intro n e; rw [(exactLabels n).1, (exactLabels n).2.1]; cases faulty <;> wait_cases n <;> simp
  · intro n e; simp only [Seen, (exactLabels n).1, (exactLabels n).2.1]
    cases faulty <;> wait_cases n <;> simp <;> first | (intro h; cases h; simp) | trivial

set_option maxHeartbeats 800000 in
private theorem inputsFit {faulty} (tail : Runner (releaseRule faulty)) (uniform initial sender)
    (ticks : ∀ n, tail.owner n = .daemon ∧ tail.event n = .fleet .tick ∧ tail.senderEvent n = none) :
    CausalInputs ((stoppedPrefix faulty).join tail uniform initial sender) input := by
  let p := stoppedPrefix faulty
  let r := p.join tail uniform initial sender
  have exactLabels := labels tail uniform initial sender ticks
  have atEvent (n : Nat) := (exactLabels n).2.1
  have atSender (n : Nat) := (exactLabels n).2.2
  obtain ⟨ready, stop, connected⟩ := readyFits r atEvent
  obtain ⟨agent, controller, dispatch⟩ := actorFits r exactLabels
  refine ⟨⟨nativeFits r atEvent, ready, stop, connected, ?_, ?_, ?_, ?_, ?_, agent, ?_, ?_, ?_, controller, dispatch,
    sampleScriptDelivers (fun _ _ _ _ => rfl), sampleScriptListed, sampleScriptOrdered, ?_⟩, ?_, ?_, ?_⟩
  · intro n ask; simp only [Seen, atEvent]; cases faulty <;> wait_cases n <;> simp
  · intro n episode; simp only [Seen, atEvent]; cases faulty <;> wait_cases n <;> simp
  · intro n episode; rw [atEvent]; cases faulty <;> wait_cases n <;> simp
  · intro n id; rw [atEvent]; cases faulty <;> wait_cases n <;> simp
  · intro n; rw [atEvent]; cases faulty <;> wait_cases n <;> simp
  · intro n req; rw [atSender]; wait_cases n <;> simp
  · intro n req; rw [atSender]; wait_cases n <;> simp
  · intro n req; rw [atSender]; wait_cases n <;> simp
  · exact ((p.joinBefore tail uniform initial sender).1 0 (by decide)).1 ▸ rfl
  · intro n id seen
    rw [atEvent] at seen
    have arrived : n = 6 ∧ id = 3 := by
      cases faulty <;> wait_cases n <;> simp at seen
      all_goals exact ⟨rfl, seen.symm⟩
    obtain ⟨rfl, rfl⟩ := arrived
    exact ⟨5, by decide, RootShutdown.key, sentAtFive tail uniform initial sender⟩
  · intro n stop seen
    rw [atEvent] at seen
    have arrived : n = 15 ∧ stop = RootShutdown.receipt := by
      cases faulty <;> wait_cases n <;> simp at seen
      all_goals exact ⟨rfl, seen.symm⟩
    obtain ⟨rfl, rfl⟩ := arrived
    exact ⟨14, by decide, stoppedAtFourteen tail uniform initial sender⟩
  · intro n req seen
    have arrived : (n = 19 ∧ req = grantRef) ∨ (n = 22 ∧ req = stopRef) := by
      wait_cases n <;> simp at seen
      · exact .inl ⟨rfl, seen.symm⟩
      · exact .inr ⟨rfl, seen.symm⟩
    rcases arrived with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
    · refine ⟨19, Nat.le_refl 19, ?_⟩
      rw [(p.joinBefore tail uniform initial sender).1 19 (by decide) |>.1]
      cases faulty <;> intro h <;> cases h
    · refine ⟨22, Nat.le_refl 22, ?_⟩
      rw [(p.joinBefore tail uniform initial sender).1 22 (by decide) |>.1]
      cases faulty <;> intro h <;> cases h

private theorem boot {faulty} (tail : Runner (releaseRule faulty)) (uniform initial sender) :
    Boots ((stoppedPrefix faulty).join tail uniform initial sender) := by
  have states := ((stoppedPrefix faulty).joinBefore tail uniform initial sender).1 0 (by decide)
  unfold Boots
  rw [states.1, states.2]
  refine ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩
  · intro cursor h; cases h
  · intro cursor h; cases h

private theorem noCarry (faulty : Bool) : (stoppedPrefix faulty).ReleaseCarry := by
  intro n before episode active _
  cases faulty <;> wait_cases n <;> first | cases active | omega

private theorem onlyPremature : SingleFault prematureRules := by
  unfold SingleFault
  refine Or.inl ⟨by decide, ?_⟩
  intro q member
  simp [prematureRules] at member
  exact member

private theorem registeredFacts :
    CurrentWait (registeredUnanswered merge) RootShutdown.key 2 ∧
    (fleet (registeredUnanswered merge)).hasAdmittedSlot RootShutdown.key ∧
    (world (registeredUnanswered merge)).dispatch.personAnswers 2 = none ∧
    RootShutdown.res ∈ (fleet (registeredUnanswered merge)).occupied ∧
    ∀ reason, (fleet (registeredUnanswered merge)).grantReplies RootShutdown.res.id ≠ some (.refused reason) := by
  refine ⟨?_, ?_, rfl, List.mem_cons_self .., ?_⟩
  · exact ⟨⟨RootShutdown.key, 0, .issueProgress⟩, rfl, rfl, rfl, rfl, rfl,
      RootShutdown.working, rfl, rfl, Or.inl rfl⟩
  · exact ⟨RootShutdown.res, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩
  · intro _ h; cases h

theorem certifiedPrematureSlotRelease : r12_16_prematureSlotRelease prematureRules := by
  obtain ⟨a, b, _, _, start, aRuns, bRuns, aFair, bFair⟩ :=
    Policy.pairedFairRun (policy false) (policy true) rfl 0
  have aStarts : a.state 0 = (stoppedPrefix false).state 24 := by
    have cut := (aRuns.2 0).1
    rw [start] at cut
    exact cut
  have bStarts : b.state 0 = (stoppedPrefix true).state 24 := by
    have cut := (bRuns.2 0).1
    rw [start] at cut
    exact cut
  have aMail : a.sender 0 = (stoppedPrefix false).sender 24 := (aRuns.2 0).2.1
  have bMail : b.sender 0 = (stoppedPrefix true).sender 24 := (bRuns.2 0).2.1
  have aTicks (n : Nat) : a.owner n = .daemon ∧ a.event n = .fleet .tick ∧ a.senderEvent n = none :=
    ⟨(aRuns.2 n).2.2.1, (aRuns.2 n).2.2.2.1, (aRuns.2 n).2.2.2.2.1⟩
  have bTicks (n : Nat) : b.owner n = .daemon ∧ b.event n = .fleet .tick ∧ b.senderEvent n = none :=
    ⟨(bRuns.2 n).2.2.1, (bRuns.2 n).2.2.2.1, (bRuns.2 n).2.2.2.2.1⟩
  let good := (stoppedPrefix false).join a aRuns.1 aStarts aMail
  let bad := (stoppedPrefix true).join b bRuns.1 bStarts bMail
  have aBoot := boot a aRuns.1 aStarts aMail
  have bBoot := boot b bRuns.1 bStarts bMail
  have aFit := inputsFit a aRuns.1 aStarts aMail aTicks
  have bFit := inputsFit b bRuns.1 bStarts bMail bTicks
  have aT := (stoppedPrefix false).temporalJoin a aRuns.1 aStarts aMail (noCarry false) aFair
  have bT := (stoppedPrefix true).temporalJoin b bRuns.1 bStarts bMail (noCarry true) bFair
  have aState := ((stoppedPrefix false).joinBefore a aRuns.1 aStarts aMail).1
  have bState := ((stoppedPrefix true).joinBefore b bRuns.1 bStarts bMail).1
  have a12 : good.state 12 = registeredUnanswered merge := (aState 12 (by decide)).1
  have b12 : bad.state 12 = registeredUnanswered merge := (bState 12 (by decide)).1
  have a13 : good.state 13 = afterWaitFork merge false := (aState 13 (by decide)).1
  have b13 : bad.state 13 = afterWaitFork merge true := (bState 13 (by decide)).1
  have removed : RootShutdown.res ∉ (fleet (bad.state 13)).occupied := by
    rw [b13]
    intro impossible
    cases impossible
  have stillCurrent : (timed (bad.state 13)).current RootShutdown.key := by
    rw [b13]
    exact ⟨RootShutdown.working, rfl, rfl, Or.inl rfl⟩
  have sameScript : MatchedArrivals input input 12 false :=
    sampleScriptMatches (fun _ _ => rfl) (fun _ _ _ _ => rfl)
  have sameInput : CausalArrivals good bad input input :=
    ⟨fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl,
      fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ _ => rfl, fun _ _ _ _ _ => rfl⟩
  refine ⟨onlyPremature, certifiedAdmission, good, bad, input, input, 12, (RootShutdown.res, 2),
    aBoot, bBoot, aFit, bFit, rfl, sameScript, sameInput, ?_, ?_, aT, bT, ?_, ?_, ?_,
    ⟨stillCurrent, removed⟩, certifiedAdmission good _ aBoot aFit aT, ?_⟩
  · intro n earlier
    have left := aState n (by omega)
    have right := bState n (by omega)
    have same : state false n = state true n := by
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | excess <;> first | rfl | omega
    exact ⟨left.1.trans (same.trans right.1.symm), left.2.trans right.2.symm⟩
  · intro n earlier
    have left := ((stoppedPrefix false).joinBefore a aRuns.1 aStarts aMail).2 n (by omega)
    have right := ((stoppedPrefix true).joinBefore b bRuns.1 bStarts bMail).2 n (by omega)
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | excess <;> first
      | exact ⟨left.1.trans right.1.symm, left.2.1.trans right.2.1.symm, left.2.2.trans right.2.2.symm⟩
      | omega
  · change (CurrentWait (good.state 12) RootShutdown.key 2 ∧
      (fleet (good.state 12)).hasAdmittedSlot RootShutdown.key ∧
      (world (good.state 12)).dispatch.personAnswers 2 = none) ∧
      RootShutdown.res ∈ (fleet (good.state 12)).occupied ∧
      ∀ reason, (fleet (good.state 12)).grantReplies RootShutdown.res.id ≠ some (.refused reason)
    rw [a12]
    exact ⟨⟨registeredFacts.1, registeredFacts.2.1, registeredFacts.2.2.1⟩, registeredFacts.2.2.2⟩
  · change (CurrentWait (bad.state 12) RootShutdown.key 2 ∧
      (fleet (bad.state 12)).hasAdmittedSlot RootShutdown.key ∧
      (world (bad.state 12)).dispatch.personAnswers 2 = none) ∧
      RootShutdown.res ∈ (fleet (bad.state 12)).occupied ∧
      ∀ reason, (fleet (bad.state 12)).grantReplies RootShutdown.res.id ≠ some (.refused reason)
    rw [b12]
    exact ⟨⟨registeredFacts.1, registeredFacts.2.1, registeredFacts.2.2.1⟩, registeredFacts.2.2.2⟩
  · change RootShutdown.res ∈ (fleet (good.state 13)).occupied
    rw [a13]; exact List.mem_cons_self ..
  · intro admitted
    have holding : RootShutdown.res ∈ (fleet (bad.state 12)).occupied := by
      rw [b12]; exact registeredFacts.2.2.2.1
    rcases admitted.2.2.2.1 12 RootShutdown.res holding removed with ⟨reason, refused⟩ | changed
    · rw [b12] at refused
      exact registeredFacts.2.2.2.2 reason refused
    · obtain ⟨row, found, replaced⟩ := changed
      change (world (bad.state 12)).dispatch.issues 0 = some row at found
      rw [b12] at found
      have same : RootShutdown.working = row := Option.some.inj found
      subst row
      rcases replaced with closed | ⟨stop, seen, _⟩ | wrong
      · cases closed
      · cases seen
      · exact wrong rfl

#print axioms certifiedPrematureSlotRelease

#print axioms inputsFit

#print axioms quiet

#print axioms stoppedPrefix

end

end Engine.V7.Proofs.R12b.PrematureRelease
