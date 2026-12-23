import Engine.Proofs.R12b.RetryHistory
import Engine.Proofs.R12b.RootShutdown
import Engine.Proofs.R12a2.CloseMail
import Engine.Proofs.R12b.SettledCoverage
import Engine.Proofs.R12b.RetryCut

namespace Engine.V7.Proofs.R12b.RetryTrace

open Engine.V6 Contracts FairContinuation Contracts.Proofs.R12a2
open RuleRunner (RequestRef ReplyPayload SenderState SenderAction)

noncomputable section

private def grantRef : RequestRef := .grant 3
private def stopRef : RequestRef := .terminal 4
private def grantReply : ReplyPayload := .grant (.committed ⟨0, 2⟩)
private def stopReply : ReplyPayload := .terminal .committed
private def grantReceived := CloseMail.received {} grantRef grantReply
private def received := CloseMail.received grantReceived stopRef stopReply

private def state (s : RuleRunner.State) : Nat → RuleRunner.State
  | 0 => s
  | 1 => RootShutdown.submitted s
  | 2 => RootShutdown.stopped s
  | 3 => RootShutdown.buffered s
  | 4 => RootShutdown.retired s
  | _ => RootShutdown.released s

private def mail : Nat → SenderState
  | 6 => CloseMail.offered {} grantRef
  | 7 => CloseMail.arrived {} grantRef
  | 8 => grantReceived
  | 9 => CloseMail.offered grantReceived stopRef
  | 10 => CloseMail.arrived grantReceived stopRef
  | 11 => received
  | _ => {}

private def owner : Nat → Part
  | 0 | 9 | 10 => .agent
  | 1 | 5 | 8 => .dispatch
  | _ => .daemon

private def event : Nat → RuleRunner.Event
  | 0 => .fleet RootShutdown.submit
  | 1 => .fleet RootShutdown.answer
  | 2 => .ingress (.stopFeed RootShutdown.receipt)
  | 3 => .applyStop RootShutdown.receipt
  | 4 => .fleet RootShutdown.release
  | 5 => .sender (.offer grantRef)
  | 6 => .sender (.arrive grantRef)
  | 7 => .sender (.receive grantRef)
  | 8 => .sender (.offer stopRef)
  | 9 => .sender (.arrive stopRef)
  | 10 => .sender (.receive stopRef)
  | _ => .fleet .tick

private def signal : Nat → Option SenderAction
  | 5 => some (.offer grantRef)
  | 6 => some (.arrive grantRef)
  | 7 => some (.receive grantRef)
  | 8 => some (.offer stopRef)
  | 9 => some (.arrive stopRef)
  | 10 => some (.receive stopRef)
  | _ => none

structure Shutdown (rules : Rules) (s : RuleRunner.State) : Prop where
  context : RootShutdown.Context rules s
  held : RootShutdown.res ∈ (fleet (RootShutdown.retired s)).occupied
  grant : RuleRunner.DurableReply (RootShutdown.released s) grantRef = some grantReply
  owed : RuleRunner.DurableReply (RootShutdown.released s) stopRef = some stopReply
  grantRecorded : RuleRunner.RequestRecorded (RootShutdown.released s) grantRef
  stopRecorded : RuleRunner.RequestRecorded (RootShutdown.released s) stopRef
  normal : ∀ n < 5, n ≠ 3 → rules.allowsNormal (state s n).native
  consumesStop : RuleRunner.NativeUrgency.permits rules (state s 3) (event 3)

/-- The root shutdown and both ordinary mail receipts leave the typed work
cursor untouched. Both retry comparisons can use this same suffix. -/
def suffix {rules : Rules} {s : RuleRunner.State} (w : Shutdown rules s) : Prefix rules 11 where
  state := state s
  sender := mail
  owner := owner
  event := event
  senderEvent := signal
  valid n bound := by
    have grant := CloseMail.exchange (before := {}) (req := grantRef) (reply := grantReply)
      (rules := rules) (fun _ h => by cases h) w.grantRecorded w.grant
      (CloseMail.vacantEmpty grantRef) rfl
    have stop := CloseMail.exchange (before := grantReceived) (req := stopRef) (reply := stopReply)
      (rules := rules) (fun _ h => by cases h) w.stopRecorded w.owed
      (CloseMail.receivedKeepsVacant (req := grantRef) (reply := grantReply) (by decide)
        (CloseMail.vacantEmpty stopRef)) rfl
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later
    · exact CloseMail.normalLocalStep (RootShutdown.submitStop w.context) (w.normal 0 (by decide) (by decide))
    · exact CloseMail.normalLocalStep (RootShutdown.commitStop w.context) (w.normal 1 (by decide) (by decide))
    · exact CloseMail.normalLocalStep (RootShutdown.takeStop w.context) (w.normal 2 (by decide) (by decide))
    · exact ⟨RootShutdown.applyStop w.context, rfl, w.consumesStop⟩
    · exact CloseMail.normalLocalStep (RootShutdown.releasesObsoleteSlot w.context w.held)
        (w.normal 4 (by decide) (by decide))
    · exact grant.1
    · exact grant.2.1
    · exact grant.2.2
    · exact stop.1
    · exact stop.2.1
    · exact stop.2.2
    · omega

theorem suffixStarts {rules : Rules} {s : RuleRunner.State} (w : Shutdown rules s) :
    (suffix w).state 0 = s ∧ (suffix w).sender 0 = {} := ⟨rfl, rfl⟩

theorem suffixEnds {rules : Rules} {s : RuleRunner.State} (w : Shutdown rules s) :
    (suffix w).state 11 = RootShutdown.released s := rfl

#print axioms suffix
#print axioms suffixStarts
#print axioms suffixEnds

private theorem ordinarySuffix (merge : OpaqueMerge.State) (variant : RequestTransport.Variant) :
    Shutdown { request := variant } (recovered merge) := by
  constructor
  · constructor <;> first | rfl | exact (fun h => by cases h) | exact ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩
  · exact List.mem_cons_self ..
  · rfl
  · rfl
  · intro h; cases h
  · intro h; cases h
  · intro n before notApply
    rcases n with _ | _ | _ | _ | _ | later <;> first | exact (show True from trivial) | omega
  · exact Or.inr (Or.inr ⟨_, rfl, rfl⟩)

private def stranded (merge : OpaqueMerge.State) : RuleRunner.State :=
  (retryComparisonPrefix merge true).state 20

private theorem lostSuffix (merge : OpaqueMerge.State) :
    Shutdown { request := .dropsTimedOutRetry } (stranded merge) := by
  constructor
  · constructor <;> first | rfl | exact (fun h => by cases h) | exact ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩
  · exact List.mem_cons_self ..
  · rfl
  · rfl
  · intro h; cases h
  · intro h; cases h
  · intro n before notApply
    rcases n with _ | _ | _ | _ | _ | later <;> first | exact (show True from trivial) | omega
  · exact Or.inr (Or.inr ⟨_, rfl, rfl⟩)

def recoveredShutdown (merge : OpaqueMerge.State) : Prefix Original 11 := suffix (ordinarySuffix merge .original)

def lostShutdown (merge : OpaqueMerge.State) : Prefix { request := .dropsTimedOutRetry } 11 :=
  suffix (lostSuffix merge)

theorem retryShutdownPreservesReceipts (merge : OpaqueMerge.State) :
    ((recoveredShutdown merge).state 11).request = (recovered merge).request ∧
    ((lostShutdown merge).state 11).request = (lost merge).request ∧
    (recoveredShutdown merge).sender 11 = (lostShutdown merge).sender 11 := ⟨rfl, rfl, rfl⟩

private def splice {α : Type} (first last : Nat → α) (n : Nat) : α :=
  if n < 20 then first n else last (n - 20)

private theorem spliceBefore {α : Type} {first last : Nat → α} {n : Nat}
    (earlier : n ≤ 20) (same : last 0 = first 20) : splice first last n = first n := by
  by_cases strict : n < 20
  · simp [splice, strict]
  · have atJoin : n = 20 := by omega
    subst n
    exact same

private def appendShutdown {rules : Rules} (p : Prefix rules 20) (q : Prefix rules 11)
    (states : q.state 0 = p.state 20) (mailboxes : q.sender 0 = p.sender 20) :
    Prefix rules 31 where
  state := splice p.state q.state
  sender := splice p.sender q.sender
  owner := splice p.owner q.owner
  event := splice p.event q.event
  senderEvent := splice p.senderEvent q.senderEvent
  valid n bound := by
    by_cases early : n < 20
    · have before : n ≤ 20 := by omega
      have after : n + 1 ≤ 20 := by omega
      rw [spliceBefore before states, spliceBefore before mailboxes,
        spliceBefore after states, spliceBefore after mailboxes]
      simpa only [splice, ite_eq_left early] using p.valid n early
    · have late : ¬ n + 1 < 20 := by omega
      have shift : n + 1 - 20 = n - 20 + 1 := by omega
      simpa only [splice, ite_eq_right early, ite_eq_right late, shift] using q.valid (n - 20) (by omega)

/-- Both histories go from configured boot through the lost reply, then
really stop the architect, release its slot, and accept both non-work receipts. -/
def recoveredRetryHistory (merge : OpaqueMerge.State) : Prefix Original 31 :=
  appendShutdown (retryComparisonPrefix merge false) (recoveredShutdown merge) rfl rfl

def strandedRetryHistory (merge : OpaqueMerge.State) : Prefix { request := .dropsTimedOutRetry } 31 :=
  appendShutdown (retryComparisonPrefix merge true) (lostShutdown merge) rfl rfl

def wrongIdRetryHistory (merge : OpaqueMerge.State) : Prefix { request := .removesRetryContract } 31 :=
  appendShutdown (wrongIdPrefix merge true) (suffix (ordinarySuffix merge .removesRetryContract)) rfl rfl

theorem wrongIdReceiptsMatch (merge : OpaqueMerge.State) :
    (wrongIdRetryHistory merge).state 31 = (recoveredRetryHistory merge).state 31 ∧
    (wrongIdRetryHistory merge).sender 31 = (recoveredRetryHistory merge).sender 31 := ⟨rfl, rfl⟩

#print axioms wrongIdRetryHistory
#print axioms wrongIdReceiptsMatch

#print axioms recoveredRetryHistory
#print axioms strandedRetryHistory

private def settled (merge : OpaqueMerge.State) (faulty : Bool) : RuleRunner.State :=
  if faulty then (strandedRetryHistory merge).state 31 else (recoveredRetryHistory merge).state 31

private theorem singletonFound {α : Type} {id atId : Nat} {value observed : α}
    (found : put (fun _ => (none : Option α)) atId (some value) id = some observed) : id = atId := by
  by_cases same : id = atId
  · exact same
  · simp [put, same] at found

private theorem noCandidate (merge : OpaqueMerge.State) (faulty : Bool) (i : IssueId) (row : Issue)
    (route : Admission.Route) : ¬ (fleet (settled merge faulty)).admission.candidate i row route := by
  intro candidate
  have atRoot : i = 0 := by
    have eligibility := candidate.1.2.2
    cases faulty <;> exact singletonFound eligibility
  subst i
  have parked : (world (settled merge faulty)).dispatch.issues 0 = some RootShutdown.parked := by
    cases faulty
    · exact RootShutdown.stoppedRow (recovered merge)
    · exact RootShutdown.stoppedRow (stranded merge)
  have rowIs := Option.some.inj (candidate.1.1.symm.trans parked)
  subst row
  have eligibility := candidate.1.2.2
  cases faulty <;> cases eligibility

private theorem endedAtSettlement (merge : OpaqueMerge.State) (faulty : Bool) (id : SessionId) (attempt : Attempt)
    (found : (world (settled merge faulty)).daemon.attempts id = some attempt) : attempt.phase = .ended := by
  by_cases same : id = 3
  · subst id
    have exactAttempt : some (⟨RootShutdown.key, .architect, .ended⟩ : Attempt) = some attempt := by
      cases faulty <;> exact found
    rw [← Option.some.inj exactAttempt]
  · cases faulty <;>
      change (put (put (fun _ : SessionId => none) 3
        (some (⟨RootShutdown.key, .architect, .pending⟩ : Attempt))) 3
        (some (⟨RootShutdown.key, .architect, .running⟩ : Attempt)) id).map _ = some attempt at found
    all_goals simp [put, same] at found

private theorem completedNonWorkMail (merge : OpaqueMerge.State) (faulty : Bool) (req : RequestRef)
    (nonWork : ∀ id, req ≠ .work id) (durable : RuleRunner.DurableReply (settled merge faulty) req ≠ none) :
    received.reply req ≠ none := by
  cases req with
  | work id => exact (nonWork id rfl).elim
  | parent id => cases faulty <;> exact (durable rfl).elim
  | grant id =>
    by_cases same : id = 3
    · subst id; intro h; cases h
    · have absent : RuleRunner.DurableReply (settled merge faulty) (.grant id) = none := by
        cases faulty <;> change (put (fun _ : Nat => (none : Option Admission.Reply)) 3
          (some (.committed ⟨0, 2⟩)) id).map ReplyPayload.grant = none
        all_goals simp [put, same]
      exact (durable absent).elim
  | terminal id =>
    by_cases same : id = 4
    · subst id; intro h; cases h
    · have absent : RuleRunner.DurableReply (settled merge faulty) (.terminal id) = none := by
        cases faulty <;> change (put (fun _ : Nat => (none : Option TerminalReply)) 4
          (some .committed) id).map ReplyPayload.terminal = none
        all_goals simp [put, same]
      exact (durable absent).elim

private theorem emptySlots (merge : OpaqueMerge.State) (faulty : Bool) :
    (fleet (settled merge faulty)).occupied = [] := by cases faulty <;> rfl

private theorem retryCutQuiet (merge : OpaqueMerge.State) (faulty : Bool) :
    Settled.CutQuiet (settled merge faulty) received := by
  have ledger (i : IssueId) :
      (∃ mode, ((settled merge faulty).native.drain.ledger (settled merge faulty).fleet i).phase = .active mode) ∧
        ((settled merge faulty).native.drain.ledger (settled merge faulty).fleet i).process = .running := by
    have absent : (settled merge faulty).native.drain.control i = none := by cases faulty <;> rfl
    unfold NativeDrain.State.ledger
    rw [absent]
    cases (NativeDrain.world (settled merge faulty).fleet).dispatch.issues i <;> exact ⟨⟨_, rfl⟩, rfl⟩
  refine {
    unattached := ?_, ungapped := ?_, unbuffered := ?_, unqueued := ?_,
    ready := ?_, noReleaseActor := ?_, ended := endedAtSettlement merge faulty,
    noCandidate := noCandidate merge faulty, noAdmitted := Settled.noAdmittedOfEmpty (emptySlots merge faulty),
    noAge := ?_, noRetry := ?_, noWake := ?_, askCommitted := ?_,
    reportClosed := (fun _ _ found => by cases faulty <;> cases found),
    decisionClosed := ?_, workAnswered := ?_, noParentPending := ?_, noParentOwed := ?_,
    noParentChoice := ?_, noParentDecision := ?_, noFailure := ?_, noWorkerDue := ?_, noSavedReady := ?_,
    noWorkerCancellation := (fun _ => by cases faulty <;> rfl),
    outcomeRecorded := (fun _ _ h => by cases faulty <;> cases h),
    recordPublished := (fun _ _ h => by cases faulty <;> cases h),
    ledgerActive := fun i => (ledger i).1, ledgerRunning := fun i => (ledger i).2,
    grantAnswered := ?_, terminalAnswered := ?_, mailReceived := completedNonWorkMail merge faulty,
    notOffered := CloseMail.receivedClearsOffers (CloseMail.receivedClearsOffers (fun _ => rfl)),
    notExpired := CloseMail.receivedClearsExpirations (CloseMail.receivedClearsExpirations (fun _ => rfl)) }
  all_goals try (cases faulty <;> first | rfl | exact ⟨0, rfl⟩ | exact (fun _ => rfl) | exact (fun _ _ => rfl))
  · intro i id found; cases faulty <;> cases found
  · intro id ask found
    have same : id = 2 := by cases faulty <;> exact singletonFound found
    subst id; cases faulty <;> intro absent <;> cases absent
  · intro id d found
    have same : id = 4 := by cases faulty <;> exact singletonFound found
    subst id
    apply Or.inl
    cases faulty <;> intro absent <;> cases absent
  · intro id duty found
    have same : id = 5 := by cases faulty <;> exact singletonFound found
    subst id; cases faulty <;> intro absent <;> cases absent
  · intro id res found
    have same : id = 3 := by cases faulty <;> exact singletonFound found
    subst id; cases faulty <;> intro absent <;> cases absent
  · intro id req found
    have same : id = 4 := by cases faulty <;> exact singletonFound found
    subst id; cases faulty <;> intro absent <;> cases absent

private def retryTailPolicy (merge : OpaqueMerge.State) (faulty : Bool) :
    Policy (if faulty then { request := .dropsTimedOutRetry } else Original) Nat Unit := by
  cases faulty
  · exact Settled.policyWithRelease (retryCutQuiet merge false) .original
      (fun _ => Settled.emptyReleaseQuiet (emptySlots merge false) _)
      (fun _ => committedCursorOffersExcluded (id := 5) rfl)
  · exact Settled.policyWithRelease (retryCutQuiet merge true) .missingRetry
      (fun _ => Settled.emptyReleaseQuiet (emptySlots merge true) _)
      (fun _ => strandedCursorOffersExcluded (c := { id := 5, timedOut := true, retained := some .committed }) rfl rfl rfl)

#print axioms retryTailPolicy
private def modelRules (faulty : Bool) : Rules :=
  if faulty then { request := .dropsTimedOutRetry } else Original

private def fullPrefix (merge : OpaqueMerge.State) (faulty : Bool) : Prefix (modelRules faulty) 31 :=
  match faulty with
  | false => recoveredRetryHistory merge
  | true => strandedRetryHistory merge

private def entries : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility RuleRunner.grantLaunchVerdict)
  | 6 => some (.ready 3)
  | 8 => some (.agent (.base (.engine (.engine (.authorAsk 2 3)))))
  | 10 => some (.agent (.base (.engine (.engine (.declarePersonWait 0 2 3)))))
  | 11 => some (.personAnswer 2 0)
  | 12 => some (.agent (.base (.engine (.engine (.workDecided 4)))))
  | 16 => some (.wireLoss 5)
  | 20 => some (.agent RootShutdown.submit)
  | 22 => some (.stopFeed RootShutdown.receipt)
  | 26 => some (.senderAccepted grantRef)
  | 29 => some (.senderAccepted stopRef)
  | _ => none

private def input : InputTrace := sampleScript entries (fun _ => true) {}

@[simp] private theorem inputAt (n : Nat) : input.at n = entries n := by simp [input]

private def traceOwner : Nat → Part
  | 0 | 1 | 3 | 9 | 11 | 14 | 15 | 21 | 25 | 28 => .dispatch
  | 8 | 10 | 12 | 20 | 29 | 30 => .agent
  | _ => .daemon

private def ownerAt (faulty : Bool) (n : Nat) : Part :=
  if n = 18 ∧ faulty = false then .dispatch else traceOwner n

private def traceEvent (faulty : Bool) : Nat → RuleRunner.Event
  | 0 => .fleet (.base (.engine (.engine (.create 0))))
  | 1 => .eligibility RuleRunner.grantLaunchVerdict
  | 2 => .fleet (.base (.admission (.reserve 3)))
  | 3 => .fleet (.base (.admission (.reply 3)))
  | 4 => .fleet (.start ⟨0, 0⟩ 3)
  | 5 => .fleet (.send 3)
  | 6 => .ingress (.ready 3)
  | 7 => .acceptReady 3
  | 8 => .fleet (.base (.engine (.engine (.authorAsk 2 3))))
  | 9 => .fleet (.base (.engine (.engine (.commitAsk 2))))
  | 10 => .fleet (.base (.engine (.engine (.declarePersonWait 0 2 3))))
  | 11 => .duties (.answer 2 4)
  | 12 => .fleet (.base (.engine (.engine (.workDecided 4))))
  | 13 => .fleet enqueueEvent
  | 14 => .fleet (.base (.work (.answer 5)))
  | 15 => .request (.publish 5)
  | 16 => .request (.lose 5)
  | 17 => if faulty then .fleet (.base (.engine (.engine .reboot))) else .request (.retry 5)
  | 18 => if faulty then .fleet (.base (.engine (.engine .reboot))) else .request (.publish 5)
  | 19 => if faulty then .fleet (.base (.engine (.engine .reboot))) else .request (.receive 5)
  | 20 => .fleet RootShutdown.submit
  | 21 => .fleet RootShutdown.answer
  | 22 => .ingress (.stopFeed RootShutdown.receipt)
  | 23 => .applyStop RootShutdown.receipt
  | 24 => .fleet RootShutdown.release
  | 25 => .sender (.offer grantRef)
  | 26 => .sender (.arrive grantRef)
  | 27 => .sender (.receive grantRef)
  | 28 => .sender (.offer stopRef)
  | 29 => .sender (.arrive stopRef)
  | 30 => .sender (.receive stopRef)
  | _ => .fleet .tick

private def traceSignal : Nat → Option SenderAction
  | 25 => some (.offer grantRef)
  | 26 => some (.arrive grantRef)
  | 27 => some (.receive grantRef)
  | 28 => some (.offer stopRef)
  | 29 => some (.arrive stopRef)
  | 30 => some (.receive stopRef)
  | _ => none

local macro "retry_cases " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
    _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later)

private theorem fullLabels {merge faulty} (tail : Runner (modelRules faulty)) (uniform initial mailAt)
    (ticks : ∀ n, tail.owner n = .daemon ∧ tail.event n = .fleet .tick ∧ tail.senderEvent n = none) :
    let r := (fullPrefix merge faulty).join tail uniform initial mailAt
    ∀ n, r.owner n = ownerAt faulty n ∧ r.event n = traceEvent faulty n ∧ r.senderEvent n = traceSignal n := by
  intro r n
  let p := fullPrefix merge faulty
  by_cases before : n < 31
  · obtain ⟨owns, edge, sends⟩ := (p.joinBefore tail uniform initial mailAt).2 n before
    rw [owns, edge, sends]
    cases faulty <;> retry_cases n <;> first | exact ⟨rfl, rfl, rfl⟩ | omega
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 31 ≤ n by omega)
    change (p.join tail uniform initial mailAt).owner (31 + k) = _ ∧
      (p.join tail uniform initial mailAt).event (31 + k) = _ ∧
      (p.join tail uniform initial mailAt).senderEvent (31 + k) = _
    rw [p.joinOwnerAtTail tail uniform initial mailAt k, p.joinEventAtTail tail uniform initial mailAt k,
      p.joinSenderEventAtTail tail uniform initial mailAt k, Nat.add_comm 31 k]
    exact ticks k

attribute [local simp] entries prefixEntries traceEvent traceOwner ownerAt traceSignal
attribute [local simp] nativeInputAt Input.isNativeIntake DispatchCommand timedEvent RuleRunner.Event.capturedFleet
attribute [local simp] RuleRunner.EligibilityVerdict.event NativeDuties.Event.timedEvent
attribute [local simp] RootShutdown.submit RootShutdown.answer RootShutdown.release
attribute [local simp] enqueueEvent

private theorem nativeFits {faulty} (r : Runner (modelRules faulty))
    (atEvent : ∀ n, r.event n = traceEvent faulty n) : NativeInputsFit r input := by
  constructor
  · intro n entry; rw [atEvent]; cases faulty <;> retry_cases n <;> simp
  · intro n entry native arrived
    rw [atEvent]
    cases faulty <;> retry_cases n <;> simp at arrived ⊢
    all_goals first | (cases arrived; rfl) | (cases arrived; cases native)

private theorem runtimeFits {faulty} (r : Runner (modelRules faulty)) (atEvent : ∀ n, r.event n = traceEvent faulty n) :
    (∀ n id, input.at n = some (.ready id) ↔ r.event n = .ingress (.ready id)) ∧
    (∀ n stop, input.at n = some (.stopFeed stop) ↔ r.event n = .ingress (.stopFeed stop)) ∧
    (∀ n id, Seen r n (.connected id) → ∃ k ≤ n, input.at k = some (.ready id)) := by
  refine ⟨?_, ?_, ?_⟩
  · intro n id; rw [atEvent]; cases faulty <;> retry_cases n <;> simp
  · intro n stop; rw [atEvent]; cases faulty <;> retry_cases n <;> simp
  · intro n id seen
    simp only [Seen, atEvent] at seen
    cases faulty <;> retry_cases n <;> simp at seen
    all_goals (cases seen; exact ⟨6, by decide, rfl⟩)

set_option maxHeartbeats 650000 in
private theorem actorFits {faulty} (r : Runner (modelRules faulty))
    (labels : ∀ n, r.owner n = ownerAt faulty n ∧ r.event n = traceEvent faulty n ∧ r.senderEvent n = traceSignal n) :
    (∀ n e, r.senderEvent n = none → r.owner n = .agent → timedEvent (r.event n) = some e → input.at n = some (.agent e)) ∧
    (∀ n e, r.owner n = .controller → timedEvent (r.event n) = some e → input.at n = some (.controller e)) ∧
    (∀ n e, r.owner n = .dispatch → Seen r n e → DispatchCommand e → input.at n = some (.dispatch e)) := by
  refine ⟨?_, ?_, ?_⟩
  · intro n e; rw [(labels n).2.2, (labels n).1, (labels n).2.1]; cases faulty <;> retry_cases n <;> simp
  · intro n e; rw [(labels n).1, (labels n).2.1]; cases faulty <;> retry_cases n <;> simp
  · intro n e; simp only [Seen, (labels n).1, (labels n).2.1]
    cases faulty <;> retry_cases n <;> simp <;> first | (intro h; cases h; simp) | trivial

private theorem sendBeforeReady {merge faulty} (tail : Runner (modelRules faulty)) (uniform initial mailAt) :
    StartSent ((fullPrefix merge faulty).join tail uniform initial mailAt) 5 3 RootShutdown.key := by
  let p := fullPrefix merge faulty
  let r := p.join tail uniform initial mailAt
  refine ⟨?_, ?_, ?_⟩
  · change timedEvent (r.event 5) = _
    rw [(p.joinBefore tail uniform initial mailAt).2 5 (by decide) |>.2.1]
    cases faulty <;> rfl
  · change (timed (r.state 6)).sent 3 = _
    rw [(p.joinBefore tail uniform initial mailAt).1 6 (by decide) |>.1]
    cases faulty <;> rfl
  · change (world (r.state 6)).daemon.runtimeOutbox 3 = _
    rw [(p.joinBefore tail uniform initial mailAt).1 6 (by decide) |>.1]
    cases faulty <;> rfl

private theorem stopBeforeFeed {merge faulty} (tail : Runner (modelRules faulty)) (uniform initial mailAt) :
    NewStop ((fullPrefix merge faulty).join tail uniform initial mailAt) 21 RootShutdown.receipt := by
  let p := fullPrefix merge faulty
  let r := p.join tail uniform initial mailAt
  change r.owner 21 = _ ∧ _
  rw [(p.joinBefore tail uniform initial mailAt).2 21 (by decide) |>.1]
  refine ⟨(by cases faulty <;> rfl), RootShutdown.working, RootShutdown.parked,
    ?_, ?_, rfl, (by intro h; cases h), rfl, rfl⟩
  · rw [(p.joinBefore tail uniform initial mailAt).1 21 (by decide) |>.1]
    cases faulty <;> rfl
  · rw [(p.joinBefore tail uniform initial mailAt).1 22 (by decide) |>.1]
    cases faulty
    · exact RootShutdown.stoppedRow (recovered merge)
    · exact RootShutdown.stoppedRow (stranded merge)

set_option maxHeartbeats 800000 in
private theorem inputsFit {merge faulty} (tail : Runner (modelRules faulty)) (uniform initial mailAt)
    (ticks : ∀ n, tail.owner n = .daemon ∧ tail.event n = .fleet .tick ∧ tail.senderEvent n = none) :
    CausalInputs ((fullPrefix merge faulty).join tail uniform initial mailAt) input := by
  let p := fullPrefix merge faulty
  let r := p.join tail uniform initial mailAt
  have labels := fullLabels tail uniform initial mailAt ticks
  have atEvent (n : Nat) := (labels n).2.1
  have atSender (n : Nat) := (labels n).2.2
  obtain ⟨ready, stop, connected⟩ := runtimeFits r atEvent
  obtain ⟨agent, controller, dispatch⟩ := actorFits r labels
  refine ⟨⟨nativeFits r atEvent, ready, stop, connected, ?_, ?_, ?_, ?_, ?_, agent, ?_, ?_, ?_, controller, dispatch,
    sampleScriptDelivers (fun _ _ _ _ => rfl), sampleScriptListed, sampleScriptOrdered, ?_⟩, ?_, ?_, ?_⟩
  · intro n ask seen
    simp only [Seen, atEvent] at seen
    cases faulty <;> retry_cases n <;> simp at seen
    all_goals (cases seen; rw [(p.joinBefore tail uniform initial mailAt).1 11 (by decide) |>.1]; exact ⟨_, rfl, rfl⟩)
  · intro n episode; simp only [Seen, atEvent]; cases faulty <;> retry_cases n <;> simp
  · intro n episode; rw [atEvent]; cases faulty <;> retry_cases n <;> simp
  · intro n id; rw [atEvent]; cases faulty <;> retry_cases n <;> simp
  · intro n; rw [atEvent]; cases faulty <;> retry_cases n <;> simp
  · intro n req; rw [atSender]; retry_cases n <;> simp
  · intro n req; rw [atSender]; retry_cases n <;> simp
  · intro n req; rw [atSender]; retry_cases n <;> simp
  · rw [(p.joinBefore tail uniform initial mailAt).1 0 (by decide) |>.1]
    cases faulty <;> rfl
  · intro n id seen
    rw [atEvent] at seen
    have arrival : n = 6 ∧ id = 3 := by
      cases faulty <;> retry_cases n <;> simp at seen
      all_goals exact ⟨rfl, seen.symm⟩
    obtain ⟨rfl, rfl⟩ := arrival
    exact ⟨5, by decide, RootShutdown.key, sendBeforeReady tail uniform initial mailAt⟩
  · intro n stop seen
    rw [atEvent] at seen
    have arrival : n = 22 ∧ stop = RootShutdown.receipt := by
      cases faulty <;> retry_cases n <;> simp at seen
      all_goals exact ⟨rfl, seen.symm⟩
    obtain ⟨rfl, rfl⟩ := arrival
    exact ⟨21, by decide, stopBeforeFeed tail uniform initial mailAt⟩
  · intro n req seen
    have arrival : (n = 26 ∧ req = grantRef) ∨ (n = 29 ∧ req = stopRef) := by
      retry_cases n <;> simp at seen
      · exact .inl ⟨rfl, seen.symm⟩
      · exact .inr ⟨rfl, seen.symm⟩
    rcases arrival with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
    · refine ⟨26, Nat.le_refl 26, ?_⟩
      rw [(p.joinBefore tail uniform initial mailAt).1 26 (by decide) |>.1]
      cases faulty <;> intro h <;> cases h
    · refine ⟨29, Nat.le_refl 29, ?_⟩
      rw [(p.joinBefore tail uniform initial mailAt).1 29 (by decide) |>.1]
      cases faulty <;> intro h <;> cases h

private theorem joinedBoot {merge faulty} (tail : Runner (modelRules faulty)) (uniform initial mailAt) :
    Boots ((fullPrefix merge faulty).join tail uniform initial mailAt) := by
  have boot := ((fullPrefix merge faulty).joinBefore tail uniform initial mailAt).1 0 (by decide)
  unfold Boots
  rw [boot.1, boot.2]
  cases faulty <;> refine ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩ <;>
    (intro cursor absent; cases absent <;> rfl)

private theorem noReleaseCarry (merge : OpaqueMerge.State) (faulty : Bool) :
    (fullPrefix merge faulty).ReleaseCarry := by
  intro n earlier episode active _
  cases faulty <;> retry_cases n <;> first | cases active | omega

private theorem onlyMissingRetry : SingleFault { request := .dropsTimedOutRetry } := by
  unfold SingleFault
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inl ⟨by decide, ?_⟩
  intro q member
  simp at member
  exact member

private structure TailArm (merge : OpaqueMerge.State) (faulty : Bool) where
  run : Runner (modelRules faulty)
  uniform : run.originalUntil = 0
  starts : run.state 0 = (fullPrefix merge faulty).state 31
  mail : run.sender 0 = (fullPrefix merge faulty).sender 31
  ticks : ∀ n, run.owner n = .daemon ∧ run.event n = .fleet .tick ∧ run.senderEvent n = none
  fair : Temporal run

private theorem atOwnClock (s : RuleRunner.State) : Settled.atClock s s.fleet.now = s := by
  cases s
  cases ‹TimedFleet.State›
  rfl

private theorem tailStartsAtCut {s first : RuleRunner.State} {offset : Nat} (zero : offset = 0)
    (view : first = Settled.atClock s (s.fleet.now + offset)) : first = s := by
  have time : s.fleet.now + offset = s.fleet.now :=
    (congrArg (s.fleet.now + ·) zero).trans (Nat.add_zero _)
  exact view.trans ((congrArg (Settled.atClock s) time).trans (atOwnClock s))

set_option maxHeartbeats 650000 in
private theorem pairedRetryTails (merge : OpaqueMerge.State) :
    Nonempty (TailArm merge false × TailArm merge true) := by
  obtain ⟨a, b, scheduleStates, _, start, aRuns, bRuns, aFair, bFair⟩ :=
    Policy.pairedFairRun (retryTailPolicy merge false) (retryTailPolicy merge true) rfl 0
  have aStarts : a.state 0 = (fullPrefix merge false).state 31 :=
    tailStartsAtCut (s := settled merge false) (offset := scheduleStates 0) start (aRuns.2 0).1
  have bStarts : b.state 0 = (fullPrefix merge true).state 31 :=
    tailStartsAtCut (s := settled merge true) (offset := scheduleStates 0) start (bRuns.2 0).1
  have aMail : a.sender 0 = (fullPrefix merge false).sender 31 := (aRuns.2 0).2.1
  have bMail : b.sender 0 = (fullPrefix merge true).sender 31 := (bRuns.2 0).2.1
  have aTicks (n : Nat) : a.owner n = .daemon ∧ a.event n = .fleet .tick ∧ a.senderEvent n = none :=
    ⟨(aRuns.2 n).2.2.1, (aRuns.2 n).2.2.2.1, (aRuns.2 n).2.2.2.2.1⟩
  have bTicks (n : Nat) : b.owner n = .daemon ∧ b.event n = .fleet .tick ∧ b.senderEvent n = none :=
    ⟨(bRuns.2 n).2.2.1, (bRuns.2 n).2.2.2.1, (bRuns.2 n).2.2.2.2.1⟩
  exact ⟨⟨⟨a, aRuns.1, aStarts, aMail, aTicks, aFair⟩,
    ⟨b, bRuns.1, bStarts, bMail, bTicks, bFair⟩⟩⟩

set_option maxHeartbeats 650000 in
/-- The same fitted loss input is followed by recovery or by a permanently
off-wire cursor. Neither arm receives a retained-reply replay. -/
theorem missingRetryOfRequests (original : CertifiedOriginal Temporal Requests) :
    r12_15_lostAnswerNoRetry { request := .dropsTimedOutRetry } := by
  let merge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  obtain ⟨⟨⟨a, aUniform, aStarts, aMail, aTicks, aFair⟩,
    ⟨b, bUniform, bStarts, bMail, bTicks, bFair⟩⟩⟩ := pairedRetryTails merge
  let good := (fullPrefix merge false).join a aUniform aStarts aMail
  let bad := (fullPrefix merge true).join b bUniform bStarts bMail
  have aBoot := joinedBoot a aUniform aStarts aMail
  have bBoot := joinedBoot b bUniform bStarts bMail
  have aFit := inputsFit a aUniform aStarts aMail aTicks
  have bFit := inputsFit b bUniform bStarts bMail bTicks
  have aTemporal := (fullPrefix merge false).temporalJoin a aUniform aStarts aMail (noReleaseCarry merge false) aFair
  have bTemporal := (fullPrefix merge true).temporalJoin b bUniform bStarts bMail (noReleaseCarry merge true) bFair
  have aPrefix := (fullPrefix merge false).joinBefore a aUniform aStarts aMail
  have bPrefix := (fullPrefix merge true).joinBefore b bUniform bStarts bMail
  let cursor : RequestTransport.Cursor := { id := 5, timedOut := true, retained := some .committed }
  have badCursor : (bad.state 17).request = some cursor := by
    rw [(bPrefix.1 17 (by decide)).1]; rfl
  obtain ⟨duty, requested⟩ : ∃ duty, (fleet (bad.state 17)).workRequests 5 = some duty := by
    rw [(bPrefix.1 17 (by decide)).1]; exact ⟨_, rfl⟩
  have noReplay (n : Nat) (later : 17 ≤ n) (id : Nat) (reply : WorkReply) :
      input.at n ≠ some (.workReplyReplay id reply) := by
    retry_cases n <;> first | omega | (intro absent; cases absent)
  have fails := fittedLossWithoutReplayRefutesRequests bad input bFit.1 17 cursor duty badCursor rfl rfl rfl
    requested (by change 0 ≤ 17; decide) noReplay
  have sameScript : MatchedArrivals input input 17 true :=
    sampleScriptMatches (fun _ _ => rfl) (fun _ _ _ _ => rfl)
  have causes : CausalArrivals good bad input input := by
    and_intros <;> intros <;> rfl
  refine ⟨onlyMissingRetry, original, good, bad, input, input, 17, 5, aBoot, bBoot, aFit, bFit, rfl,
    sameScript, causes, ?_, ?_, aTemporal, bTemporal, ?_, ?_, ?_, fails.1,
    original good input aBoot aFit aTemporal, fails.2⟩
  · intro n before
    have aAt := aPrefix.1 n (by omega)
    have bAt := bPrefix.1 n (by omega)
    have same := (retryComparisonPrefixWitness merge).1 n before
    have states : (fullPrefix merge false).state n = (fullPrefix merge true).state n := by
      have early : n < 20 := by omega
      simpa only [fullPrefix, recoveredRetryHistory, strandedRetryHistory, appendShutdown, splice, ite_eq_left early] using same
    have mailboxes : (fullPrefix merge false).sender n = (fullPrefix merge true).sender n := by
      have early : n < 20 := by omega
      simp only [fullPrefix, recoveredRetryHistory, strandedRetryHistory, appendShutdown, splice, ite_eq_left early]
      rfl
    exact ⟨aAt.1.trans (states.trans bAt.1.symm), aAt.2.trans (mailboxes.trans bAt.2.symm)⟩
  · intro n early
    have aAt := aPrefix.2 n (by omega)
    have bAt := bPrefix.2 n (by omega)
    retry_cases n <;> first
      | exact ⟨aAt.1.trans bAt.1.symm, aAt.2.1.trans bAt.2.1.symm, aAt.2.2.trans bAt.2.2.symm⟩
      | omega
  · change LostReplyAt good 17 5
    refine ⟨⟨cursor, ?_, rfl, rfl, rfl⟩, 16, (by decide), (aPrefix.2 16 (by decide)).2.1, ?_⟩
    · rw [(aPrefix.1 17 (by decide)).1]; rfl
    · rw [(aPrefix.1 16 (by decide)).1]; intro h; cases h
  · change LostReplyAt bad 17 5
    refine ⟨⟨cursor, badCursor, rfl, rfl, rfl⟩, 16, (by decide), (bPrefix.2 16 (by decide)).2.1, ?_⟩
    rw [(bPrefix.1 16 (by decide)).1]; intro h; cases h
  · change RecoveredReply good 17 5
    refine ⟨17, Nat.le_refl 17, (aPrefix.2 17 (by decide)).2.1, 19, (by decide),
      { id := 5, receipt := some .committed }, .committed, ?_, rfl, rfl, ?_⟩
    · rw [(aPrefix.1 20 (by decide)).1]; rfl
    · rw [(aPrefix.1 19 (by decide)).1]; rfl

#print axioms missingRetryOfRequests

private def OnlyRetryIdDiffers (e f : RuleRunner.Event) : Prop :=
  e = f ∨ ∃ left right, e = .request (.retry left) ∧ f = .request (.retry right)

private theorem inputsIgnoreRetryId {left right : Rules} {a : Runner left} {b : Runner right}
    {i : InputTrace} (fit : CausalInputs a i)
    (state : ∀ n, a.state n = b.state n) (owner : ∀ n, a.owner n = b.owner n)
    (sender : ∀ n, a.senderEvent n = b.senderEvent n)
    (event : ∀ n, OnlyRetryIdDiffers (a.event n) (b.event n)) : CausalInputs b i := by
  have native (n : Nat) : nativeInputAt (a.event n) = nativeInputAt (b.event n) := by
    rcases event n with same | ⟨_, _, h, k⟩
    · rw [same]
    · rw [h, k]; rfl
  have timed (n : Nat) : timedEvent (a.event n) = timedEvent (b.event n) := by
    rcases event n with same | ⟨_, _, h, k⟩
    · rw [same]
    · rw [h, k]; rfl
  have inbound (n : Nat) (e : RuleRunner.Ingress) :
      (a.event n = .ingress e) = (b.event n = .ingress e) := by
    rcases event n with same | ⟨_, _, h, k⟩ <;> simp_all
  have endRelease (n ep : Nat) :
      (a.event n = .releaseEndInput ep) = (b.event n = .releaseEndInput ep) := by
    rcases event n with same | ⟨_, _, h, k⟩ <;> simp_all
  have loses (n id : Nat) :
      (a.event n = .request (.lose id)) = (b.event n = .request (.lose id)) := by
    rcases event n with same | ⟨_, _, h, k⟩ <;> simp_all
  have disconnects (n : Nat) :
      (a.event n = .gap .disconnect) = (b.event n = .gap .disconnect) := by
    rcases event n with same | ⟨_, _, h, k⟩ <;> simp_all
  simpa only [CausalInputs, FitsInputs, NativeInputsFit, Seen, StartSent, NewStop,
    state, owner, sender, native, timed, inbound, endRelease, loses, disconnects] using fit

private def wrongPolicy (merge : OpaqueMerge.State) :
    Policy { request := .removesRetryContract } Nat Unit :=
  Settled.policyWithRelease (retryCutQuiet merge false) .wrongRetry
    (fun _ => Settled.emptyReleaseQuiet (emptySlots merge false) _)
    (fun _ => committedCursorOffersExcluded (id := 5) rfl)

private theorem wrongCarry (merge : OpaqueMerge.State) : (wrongIdRetryHistory merge).ReleaseCarry := by
  intro n earlier episode active _
  retry_cases n <;> first | cases active | omega

private theorem onlyWrongRetry : SingleFault { request := .removesRetryContract } := by
  unfold SingleFault
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inl ⟨by decide, ?_⟩
  intro q member
  simp at member
  exact member

set_option maxHeartbeats 900000 in
/-- The wrong retry ID does not alter an outside arrival. Both arms still
record the same reply and follow the same fair schedule. -/
theorem wrongRetryOfRequests (original : CertifiedOriginal Temporal Requests) :
    r12_15_lostAnswerWrongId := by
  let merge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  let p := recoveredRetryHistory merge
  let q := wrongIdRetryHistory merge
  obtain ⟨a, b, nodes, _, start, aRuns, bRuns, aFair, bFair⟩ :=
    Policy.pairedFairRun (retryTailPolicy merge false) (wrongPolicy merge) rfl 0
  have aStarts : a.state 0 = p.state 31 :=
    tailStartsAtCut (s := settled merge false) (offset := nodes 0) start (aRuns.2 0).1
  have bStarts : b.state 0 = q.state 31 :=
    (tailStartsAtCut (s := settled merge false) (offset := nodes 0) start (bRuns.2 0).1).trans
      (wrongIdReceiptsMatch merge).1.symm
  have aMail : a.sender 0 = p.sender 31 := (aRuns.2 0).2.1
  have bMail : b.sender 0 = q.sender 31 := ((bRuns.2 0).2.1).trans (wrongIdReceiptsMatch merge).2.symm
  let good := p.join a aRuns.1 aStarts aMail
  let bad := q.join b bRuns.1 bStarts bMail
  have aPrefix := p.joinBefore a aRuns.1 aStarts aMail
  have bPrefix := q.joinBefore b bRuns.1 bStarts bMail
  have matchedStates (n : Nat) : good.state n = bad.state n ∧ good.sender n = bad.sender n := by
    by_cases before : n < 31
    · have sample : p.state n = q.state n ∧ p.sender n = q.sender n := by
        retry_cases n <;> first | exact ⟨rfl, rfl⟩ | omega
      exact ⟨(aPrefix.1 n (by omega)).1.trans (sample.1.trans (bPrefix.1 n (by omega)).1.symm),
        (aPrefix.1 n (by omega)).2.trans (sample.2.trans (bPrefix.1 n (by omega)).2.symm)⟩
    · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 31 ≤ n by omega)
      constructor
      · rw [p.joinStateAtTail, q.joinStateAtTail]
        exact ((aRuns.2 k).1).trans (bRuns.2 k).1.symm
      · rw [p.joinSenderAtTail, q.joinSenderAtTail]
        exact ((aRuns.2 k).2.1).trans (bRuns.2 k).2.1.symm
  have matchedLabels (n : Nat) : good.owner n = bad.owner n ∧ good.senderEvent n = bad.senderEvent n ∧
      OnlyRetryIdDiffers (good.event n) (bad.event n) := by
    by_cases before : n < 31
    · obtain ⟨oa, ea, sa⟩ := aPrefix.2 n before
      obtain ⟨ob, eb, sb⟩ := bPrefix.2 n before
      rw [oa, ea, sa, ob, eb, sb]
      retry_cases n <;> first | exact ⟨rfl, rfl, .inl rfl⟩ | exact ⟨rfl, rfl, .inr ⟨5, 6, rfl, rfl⟩⟩ | omega
    · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 31 ≤ n by omega)
      rw [p.joinOwnerAtTail, q.joinOwnerAtTail, p.joinSenderEventAtTail, q.joinSenderEventAtTail,
        p.joinEventAtTail, q.joinEventAtTail]
      have ga := (aRuns.2 k).2.2
      have gb := (bRuns.2 k).2.2
      exact ⟨ga.1.trans gb.1.symm, ga.2.2.1.trans gb.2.2.1.symm, .inl (ga.2.1.trans gb.2.1.symm)⟩
  have aTicks (n : Nat) : a.owner n = .daemon ∧ a.event n = .fleet .tick ∧ a.senderEvent n = none :=
    ⟨(aRuns.2 n).2.2.1, (aRuns.2 n).2.2.2.1, (aRuns.2 n).2.2.2.2.1⟩
  have aBoot : Boots good := joinedBoot a aRuns.1 aStarts aMail
  have bBoot : Boots bad := by
    simpa only [Boots, (matchedStates 0).1, (matchedStates 0).2] using aBoot
  have aFit : CausalInputs good input := inputsFit a aRuns.1 aStarts aMail aTicks
  have bFit : CausalInputs bad input := inputsIgnoreRetryId aFit
    (fun n => (matchedStates n).1) (fun n => (matchedLabels n).1)
    (fun n => (matchedLabels n).2.1) (fun n => (matchedLabels n).2.2)
  have aTemporal := p.temporalJoin a aRuns.1 aStarts aMail (noReleaseCarry merge false) aFair
  have bTemporal := q.temporalJoin b bRuns.1 bStarts bMail (wrongCarry merge) bFair
  have sameScript : MatchedArrivals input input 17 true :=
    sampleScriptMatches (fun _ _ => rfl) (fun _ _ _ _ => rfl)
  have causes : CausalArrivals good bad input input := by
    and_intros <;> intros <;> rfl
  refine ⟨onlyWrongRetry, original, good, bad, input, input, 17, 5, aBoot, bBoot, aFit, bFit, rfl,
    sameScript, causes, fun n _ => matchedStates n, ?_, aTemporal, bTemporal, ?_, ?_, ?_, ?_,
    original good input aBoot aFit aTemporal, ?_⟩
  · intro n early
    have g := aPrefix.2 n (by omega)
    have b := bPrefix.2 n (by omega)
    retry_cases n <;> first
      | exact ⟨g.1.trans b.1.symm, g.2.1.trans b.2.1.symm, g.2.2.trans b.2.2.symm⟩
      | omega
  · refine ⟨⟨{ id := 5, timedOut := true, retained := some .committed }, ?_, rfl, rfl, rfl⟩,
      16, (by decide), (aPrefix.2 16 (by decide)).2.1, ?_⟩
    · rw [(aPrefix.1 17 (by decide)).1]; rfl
    · rw [(aPrefix.1 16 (by decide)).1]; intro h; cases h
  · refine ⟨⟨{ id := 5, timedOut := true, retained := some .committed }, ?_, rfl, rfl, rfl⟩,
      16, (by decide), (bPrefix.2 16 (by decide)).2.1, ?_⟩
    · rw [(bPrefix.1 17 (by decide)).1]; rfl
    · rw [(bPrefix.1 16 (by decide)).1]; intro h; cases h
  · refine ⟨17, Nat.le_refl 17, (aPrefix.2 17 (by decide)).2.1, 19, (by decide),
      { id := 5, receipt := some .committed }, .committed, ?_, rfl, rfl, ?_⟩
    · rw [(aPrefix.1 20 (by decide)).1]; rfl
    · rw [(aPrefix.1 19 (by decide)).1]; rfl
  · exact ⟨6, (by decide), (bPrefix.2 17 (by decide)).2.1⟩
  · intro holds
    obtain ⟨c, found, equal, _, _⟩ := holds.2.2.1 17 6 (bPrefix.2 17 (by decide)).2.1
    rw [(bPrefix.1 17 (by decide)).1] at found
    have same : ({ id := 5, timedOut := true, retained := some .committed } :
        RequestTransport.Cursor) = c := Option.some.inj found
    subst c
    cases equal

#print axioms wrongRetryOfRequests

#print axioms inputsFit

#print axioms fullLabels
#print axioms nativeFits
#print axioms runtimeFits
#print axioms actorFits


#print axioms recoveredShutdown
#print axioms lostShutdown
#print axioms retryShutdownPreservesReceipts

end

end Engine.V7.Proofs.R12b.RetryTrace
