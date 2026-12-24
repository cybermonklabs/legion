import Engine.Proofs.R12b.RetrySettlement
import Engine.Proofs.R12b.PrefixSplice

namespace Engine.V7.Proofs.R12b.RefusedRetryTrace

open Engine.V6 Contracts TimedFleet FairContinuation

noncomputable section

private def rules (v : RequestTransport.Variant) : Rules := { request := v }
private def grant : RuleRunner.RequestRef := .grant 3
private def terminal : RuleRunner.RequestRef := .terminal 4
private def grantReply : RuleRunner.ReplyPayload := .grant (.committed ⟨0, 2⟩)
private def stopReply : RuleRunner.ReplyPayload := .terminal .committed
private def parked (merge : OpaqueMerge.State) := RootShutdown.released (RetryTrace.requested merge)

private theorem stopQueued (merge : OpaqueMerge.State) (v : RequestTransport.Variant) :
    RetryTrace.Shutdown (rules v) (RetryTrace.requested merge) := by
  constructor
  · constructor <;> first | rfl | exact (fun h => by cases h) | exact ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩
  · exact List.mem_cons_self ..
  · show RuleRunner.DurableReply (parked merge) grant = some grantReply; rfl
  · show RuleRunner.DurableReply (parked merge) terminal = some stopReply; rfl
  · intro h; cases h
  · intro h; cases h
  · intro n before notApply
    rcases n with _ | _ | _ | _ | _ | later <;> first | exact (show True from trivial) | omega
  · exact Or.inr (Or.inr ⟨_, rfl, rfl⟩)

private def throughEnqueue (merge : OpaqueMerge.State) (v : RequestTransport.Variant) : Prefix (rules v) 14 :=
  let p := RetryTrace.lostPrefix merge v
  ⟨p.state, p.sender, p.owner, p.event, p.senderEvent, fun n before => p.valid n (by omega)⟩

private def throughStop (merge : OpaqueMerge.State) (v : RequestTransport.Variant) : Prefix (rules v) 25 :=
  appendPrefix (throughEnqueue merge v) (RetryTrace.suffix (stopQueued merge v)) rfl rfl

private def answerLabel : TimedFleet.Event := .base (.work (.answer 5))
private def rejectedFleet (merge : OpaqueMerge.State) : TimedFleet.State :=
  let s := parked merge
  s.fleet.afterBase (.work (.answer 5)) ((fleet s).applyWork ((fleet s).work.refuse 5 RetryTrace.duty))

private def rejected (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := parked merge
  let next := rejectedFleet merge
  { s with fleet := next, native := s.native.captureFleet s.fleet answerLabel next }

private theorem notReady (merge : OpaqueMerge.State) : ¬ RetryTrace.duty.effect.ready (world (parked merge)) := by
  rintro ⟨_, row, _, _, _, found, _, allowed, _, _⟩
  have exactRow : (world (parked merge)).dispatch.issues 0 = some RootShutdown.parked :=
    RootShutdown.stoppedRow (RetryTrace.requested merge)
  have same := Option.some.inj (found.symm.trans exactRow)
  subst row
  have incongruent := allowed.1
  cases incongruent

private theorem refuses (merge : OpaqueMerge.State) (v : RequestTransport.Variant) :
    RuleRunner.Step (rules v) (parked merge) .dispatch (.fleet answerLabel) (rejected merge) := by
  let s := parked merge
  let next := rejectedFleet merge
  have absent : ¬ RetryTrace.duty.effect.completed (world s) := by
    intro stored
    have decided := stored.2
    change none = some _ at decided
    cases decided
  have actual : TimedFleet.Step s.fleet .dispatch answerLabel next :=
    .base _ _ _ _ (.work s.fleet.fleet .dispatch (.answer 5) _
      (.refuse s.fleet.fleet.work 5 RetryTrace.duty rfl rfl (notReady merge) absent) trivial) trivial trivial
  have drains : (rules v).permitsDrainFleet s answerLabel next := by
    refine ⟨fun _ x row => ⟨x, row, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ captured
      cases kind <;> cases captured
    · rintro _ ⟨kind, _⟩ captured
      cases kind <;> try cases captured
      change decide (4 = _ ∧ _ ∧ _ ∧ _ ∧ (none : Option V3.WorkRequest) = some _) = true at captured
      obtain ⟨_, _, _, _, impossible⟩ := of_decide_eq_true captured
      cases impossible
  exact .fleet _ (.native actual) (by intro _ h; cases h) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial⟩ drains

private def wired (merge : OpaqueMerge.State) : RuleRunner.State :=
  { rejected merge with request := some { id := 5, wire := some .preconditionFailed } }

def refusalReceipt (merge : OpaqueMerge.State) : RuleRunner.State :=
  { rejected merge with request := some { id := 5, receipt := some .preconditionFailed } }

private def receiptSuffix (merge : OpaqueMerge.State) (v : RequestTransport.Variant) : Prefix (rules v) 3 where
  state
    | 0 => parked merge
    | 1 => rejected merge
    | 2 => wired merge
    | _ => refusalReceipt merge
  sender := fun _ => (throughStop merge v).sender 25
  owner
    | 0 | 1 => .dispatch
    | _ => .daemon
  event
    | 0 => .fleet answerLabel
    | 1 => .request (.publish 5)
    | _ => .request (.receive 5)
  senderEvent := fun _ => none
  valid n before := by
    rcases n with _ | _ | _ | more
    · exact ⟨refuses merge v, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨.request _ rfl (.publish _ RetryTrace.duty .preconditionFailed rfl rfl rfl rfl rfl),
        rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨.request _ rfl (.receive _ .preconditionFailed rfl rfl), rfl, Or.inr (Or.inl trivial)⟩
    · omega

def refusedReplyPrefix (merge : OpaqueMerge.State) (v : RequestTransport.Variant) : Prefix (rules v) 28 :=
  appendPrefix (throughStop merge v) (receiptSuffix merge v) rfl rfl

theorem refusedReplyPrefixEnds (merge : OpaqueMerge.State) (v : RequestTransport.Variant) :
    (refusedReplyPrefix merge v).state 28 = refusalReceipt merge :=
  (appendPrefixEnd (throughStop merge v) (receiptSuffix merge v) _ _).1

/-- The selected rule can keep retrying an already received real refusal.
The move is a state-preserving retry, not an unselected clock stutter. -/
theorem retriesRecordedRefusal (merge : OpaqueMerge.State) :
    RuleRunner.Step (rules .removesRetryContract) (refusalReceipt merge) .daemon
      (.request (.retry 5)) (refusalReceipt merge) :=
  .request _ rfl (.retry _ 5 RetryTrace.duty rfl (Or.inr ⟨rfl, Or.inl ⟨rfl, rfl⟩⟩))

private def finalMail (merge : OpaqueMerge.State) : RuleRunner.SenderState :=
  (refusedReplyPrefix merge .original).sender 28

private theorem onlyAt {α : Type} {id stored : Nat} {value observed : α}
    (found : put (fun _ => (none : Option α)) stored (some value) id = some observed) : id = stored := by
  by_cases same : id = stored
  · exact same
  · simp [put, same] at found

private theorem noCandidate (merge : OpaqueMerge.State) (i : IssueId) (row : Issue) (route : Admission.Route) :
    ¬ (fleet (refusalReceipt merge)).admission.candidate i row route := by
  intro candidate
  have atRoot : i = 0 := onlyAt candidate.1.2.2
  subst i
  have found : (world (refusalReceipt merge)).dispatch.issues 0 = some RootShutdown.parked :=
    RootShutdown.stoppedRow (RetryTrace.requested merge)
  have same := Option.some.inj (candidate.1.1.symm.trans found)
  subst row
  have stale := candidate.1.2.2
  cases stale

private theorem ended (merge : OpaqueMerge.State) (id : SessionId) (attempt : Attempt)
    (found : (world (refusalReceipt merge)).daemon.attempts id = some attempt) : attempt.phase = .ended := by
  by_cases same : id = 3
  · subst id
    have shape : some (⟨RootShutdown.key, .architect, .ended⟩ : Attempt) = some attempt := found
    rw [← Option.some.inj shape]
  · change (put (put (fun _ : SessionId => none) 3
        (some (⟨RootShutdown.key, .architect, .pending⟩ : Attempt))) 3
        (some (⟨RootShutdown.key, .architect, .running⟩ : Attempt)) id).map _ = some attempt at found
    simp [put, same] at found

private theorem nonWorkMail (merge : OpaqueMerge.State) (req : RuleRunner.RequestRef)
    (nonWork : ∀ id, req ≠ .work id) (durable : RuleRunner.DurableReply (refusalReceipt merge) req ≠ none) :
    (finalMail merge).reply req ≠ none := by
  cases req with
  | work id => exact (nonWork id rfl).elim
  | parent key => exact (durable rfl).elim
  | grant id =>
    by_cases same : id = 3
    · subst id; intro absent; cases absent
    · have missing : RuleRunner.DurableReply (refusalReceipt merge) (.grant id) = none := by
        change (put (fun _ : Nat => (none : Option Admission.Reply)) 3
          (some (.committed ⟨0, 2⟩)) id).map RuleRunner.ReplyPayload.grant = none
        simp [put, same]
      exact (durable missing).elim
  | terminal id =>
    by_cases same : id = 4
    · subst id; intro absent; cases absent
    · have missing : RuleRunner.DurableReply (refusalReceipt merge) (.terminal id) = none := by
        change (put (fun _ : Nat => (none : Option TerminalReply)) 4
          (some .committed) id).map RuleRunner.ReplyPayload.terminal = none
        simp [put, same]
      exact (durable missing).elim

private theorem quiet (merge : OpaqueMerge.State) : Settled.CutQuiet (refusalReceipt merge) (finalMail merge) := by
  let s := refusalReceipt merge
  have ledger (i : IssueId) :
      (∃ mode, (s.native.drain.ledger s.fleet i).phase = .active mode) ∧
      (s.native.drain.ledger s.fleet i).process = .running := by
    have absent : s.native.drain.control i = none := rfl
    unfold NativeDrain.State.ledger
    rw [absent]
    cases (NativeDrain.world s.fleet).dispatch.issues i <;> exact ⟨⟨_, rfl⟩, rfl⟩
  refine {
    unattached := rfl, ungapped := rfl, unbuffered := rfl, unqueued := rfl,
    ready := ⟨0, rfl⟩, noReleaseActor := rfl, ended := ended merge,
    noCandidate := noCandidate merge, noAdmitted := Settled.noAdmittedOfEmpty rfl,
    noAge := fun _ => rfl, noRetry := fun _ => rfl,
    noWake := (fun _ _ found => by cases found),
    askCommitted := ?_, reportClosed := (fun _ _ found => by cases found),
    decisionClosed := ?_, workAnswered := ?_, noParentPending := fun _ => rfl,
    noParentOwed := fun _ => rfl, noParentChoice := fun _ => rfl, noParentDecision := fun _ => rfl,
    noFailure := fun _ => rfl, noWorkerDue := fun _ _ => rfl, noSavedReady := fun _ => rfl,
    noWorkerCancellation := fun _ => rfl,
    outcomeRecorded := (fun _ _ found => by cases found), recordPublished := (fun _ _ found => by cases found),
    ledgerActive := fun i => (ledger i).1, ledgerRunning := fun i => (ledger i).2,
    grantAnswered := ?_, terminalAnswered := ?_, mailReceived := nonWorkMail merge,
    notOffered := Contracts.Proofs.R12a2.CloseMail.receivedClearsOffers
      (Contracts.Proofs.R12a2.CloseMail.receivedClearsOffers (fun _ => rfl)),
    notExpired := Contracts.Proofs.R12a2.CloseMail.receivedClearsExpirations
      (Contracts.Proofs.R12a2.CloseMail.receivedClearsExpirations (fun _ => rfl)) }
  · intro id ask found
    have same : id = 2 := onlyAt found
    subst id; intro absent; cases absent
  · intro id decision found
    have same : id = 4 := onlyAt found
    subst id; right; intro absent; cases absent
  · intro id request found
    have same : id = 5 := onlyAt found
    subst id; intro absent; cases absent
  · intro id res found
    have same : id = 3 := onlyAt found
    subst id; intro absent; cases absent
  · intro id req found
    have same : id = 4 := onlyAt found
    subst id; intro absent; cases absent

private def cursor : RequestTransport.Cursor := { id := 5, receipt := some .preconditionFailed }

private theorem fromCursor {rules : Rules} {s t : RuleRunner.State} {p e}
    (view : s.request = some cursor) (moved : RuleRunner.Step rules s p (.request e) t) :
    ∃ next, RequestTransport.Step rules.request s.fleet cursor p e next := by
  cases moved
  expose_names
  cases Option.some.inj (view.symm.trans tracked)
  exact ⟨_, move⟩

private theorem noPublish {s : RuleRunner.State} (current : s.request = some cursor)
    {rules id t} (moved : RuleRunner.Step rules s .dispatch (.request (.publish id)) t) :
    False := by
  obtain ⟨_, move⟩ := fromCursor current moved
  cases move
  have absent : (some WorkReply.preconditionFailed : Option WorkReply) = none := by assumption
  cases absent

private theorem noReceive {s : RuleRunner.State} (current : s.request = some cursor)
    {rules id t} (moved : RuleRunner.Step rules s .daemon (.request (.receive id)) t) :
    False := by
  obtain ⟨_, move⟩ := fromCursor current moved
  cases move
  obtain ⟨reply, impossible⟩ : ∃ r, (none : Option WorkReply) = some r := ⟨_, by assumption⟩
  cases impossible

private theorem noOriginalRetry {s : RuleRunner.State} (current : s.request = some cursor)
    {id t} (moved : RuleRunner.Step Original s .daemon (.request (.retry id)) t) :
    False := by
  obtain ⟨_, move⟩ := fromCursor current moved
  have valid := RequestTransport.originalRetryUsesUnansweredSameId move
  cases valid.1

private theorem onlyNativeRetry (merge : OpaqueMerge.State) (n id : Nat) (t : RuleRunner.State)
    (moved : RuleRunner.Step (rules .removesRetryContract) (Settled.atClock (refusalReceipt merge) n)
      .daemon (.request (.retry id)) t) : id = 5 := by
  obtain ⟨_, move⟩ := fromCursor rfl moved
  cases move
  expose_names
  rcases allowed with ⟨⟨absent, _, _⟩, _⟩ | ⟨_, refusal | timeout⟩
  · cases absent
  · exact refusal.2
  · cases timeout.1

private def rebootLabel : TimedFleet.Event := .base (.engine (.engine .reboot))

private def rebootedRefusal (merge : OpaqueMerge.State) :=
  Settled.afterSettledReboot (refusalReceipt merge)

private theorem originalRebootPulse (merge : OpaqueMerge.State) (n : Nat) :
    RuleRunner.Step Original (Settled.atClock (rebootedRefusal merge) n) .daemon (.fleet rebootLabel)
      (Settled.atClock (rebootedRefusal merge) n) :=
  Settled.settledReboot _ rfl rfl rfl rfl rfl rfl

private theorem rebootedRefusalQuiet (merge : OpaqueMerge.State) :
    Settled.CutQuiet (rebootedRefusal merge) (finalMail merge) := by
  obtain ⟨mode, gap, input, release, ready, actor, ended, candidates, admitted, age, retry, wake,
    asks, reports, decisions, work, parentPending, parentOwed, parentChoice, parentDecision, failure, workerDue,
    saved, cancelled, outcomes, published, active, running, grant, terminal, received, offered, expired⟩ := quiet merge
  exact ⟨mode, gap, input, release, ready, actor, ended, candidates, admitted, age, retry, wake,
    asks, reports, decisions, work, parentPending, parentOwed, parentChoice, parentDecision, failure, workerDue,
    saved, cancelled, outcomes, published, active, running, grant, terminal, received, offered, expired⟩

private def originalPolicy (merge : OpaqueMerge.State) : Policy Original Nat Bool :=
  Settled.policyWithRetryPulse (rebootedRefusalQuiet merge) .original
    (fun _ => Settled.emptyReleaseQuiet rfl _) (.fleet rebootLabel) (originalRebootPulse merge)
    (fun _ _ _ edge => noPublish rfl edge) (fun _ _ _ edge => noReceive rfl edge)
    (fun _ _ _ edge => (noOriginalRetry rfl edge).elim)

private def mutantPolicy (merge : OpaqueMerge.State) : Policy (rules .removesRetryContract) Nat Bool :=
  Settled.policyWithRetryPulse (quiet merge) .wrongRetry
    (fun _ => Settled.emptyReleaseQuiet rfl _) (.request (.retry 5))
    (fun _ => .request _ rfl (.retry _ 5 RetryTrace.duty rfl (Or.inr ⟨rfl, Or.inl ⟨rfl, rfl⟩⟩)))
    (fun _ _ _ edge => noPublish rfl edge) (fun _ _ _ edge => noReceive rfl edge)
    (fun n id t step => congrArg (fun id => RuleRunner.Event.request (.retry id)) (onlyNativeRetry merge n id t step).symm)

private def armVariant (faulty : Bool) : RequestTransport.Variant :=
  if faulty then .removesRetryContract else .original

private def pulse (faulty : Bool) : RuleRunner.Event :=
  if faulty then .request (.retry 5) else .fleet rebootLabel

private def pulsePrefix (merge : OpaqueMerge.State) (faulty : Bool) :
    Prefix (rules (armVariant faulty)) 1 where
  state n := if n = 0 ∨ faulty = true then refusalReceipt merge else rebootedRefusal merge
  sender _ := finalMail merge
  owner _ := .daemon
  event _ := pulse faulty
  senderEvent _ := none
  valid n before := by
    have first : n = 0 := by omega
    subst n
    cases faulty
    · exact ⟨Settled.settledRebootUpdatesSnapshot (refusalReceipt merge) rfl rfl rfl rfl rfl,
        rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨retriesRecordedRefusal merge, rfl, Or.inr (Or.inl trivial)⟩

private def refusalPrefix (merge : OpaqueMerge.State) (faulty : Bool) : Prefix (rules (armVariant faulty)) 29 :=
  appendPrefix (refusedReplyPrefix merge (armVariant faulty)) (pulsePrefix merge faulty) rfl (by cases faulty <;> rfl)

private def entries : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility RuleRunner.grantLaunchVerdict)
  | 6 => some (.ready 3)
  | 8 => some (.agent (.base (.engine (.engine (.authorAsk 2 3)))))
  | 10 => some (.agent (.base (.engine (.engine (.declarePersonWait 0 2 3)))))
  | 11 => some (.personAnswer 2 0)
  | 12 => some (.agent (.base (.engine (.engine (.workDecided 4)))))
  | 14 => some (.agent RootShutdown.submit)
  | 16 => some (.stopFeed RootShutdown.receipt)
  | 20 => some (.senderAccepted grant)
  | 23 => some (.senderAccepted terminal)
  | _ => none

private def input : InputTrace := sampleScript entries (fun _ => true) {}

@[simp] private theorem inputAt (n : Nat) : input.at n = entries n := by simp [input]

private def owner : Nat → Part
  | 0 | 1 | 3 | 9 | 11 | 15 | 19 | 22 | 25 | 26 => .dispatch
  | 8 | 10 | 12 | 14 | 23 | 24 => .agent
  | _ => .daemon

private def event (faulty : Bool) (tail : Nat → Bool) : Nat → RuleRunner.Event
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
  | 13 => .fleet RetryTrace.enqueueEvent
  | 14 => .fleet RootShutdown.submit
  | 15 => .fleet RootShutdown.answer
  | 16 => .ingress (.stopFeed RootShutdown.receipt)
  | 17 => .applyStop RootShutdown.receipt
  | 18 => .fleet RootShutdown.release
  | 19 => .sender (.offer grant)
  | 20 => .sender (.arrive grant)
  | 21 => .sender (.receive grant)
  | 22 => .sender (.offer terminal)
  | 23 => .sender (.arrive terminal)
  | 24 => .sender (.receive terminal)
  | 25 => .fleet answerLabel
  | 26 => .request (.publish 5)
  | 27 => .request (.receive 5)
  | 28 => pulse faulty
  | n => if tail (n - 29) then pulse faulty else .fleet .tick

private def signal : Nat → Option RuleRunner.SenderAction
  | 19 => some (.offer grant)
  | 20 => some (.arrive grant)
  | 21 => some (.receive grant)
  | 22 => some (.offer terminal)
  | 23 => some (.arrive terminal)
  | 24 => some (.receive terminal)
  | _ => none

local macro "refusal_cases " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _
    | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later)

private theorem labels {merge faulty} (tail : Runner (rules (armVariant faulty))) (uniform start mail)
    (flags : Nat → Bool)
    (steps : ∀ n, tail.owner n = .daemon ∧ tail.event n = (if flags n then pulse faulty else .fleet .tick) ∧
      tail.senderEvent n = none) :
    let r := (refusalPrefix merge faulty).join tail uniform start mail
    ∀ n, r.owner n = owner n ∧ r.event n = event faulty flags n ∧ r.senderEvent n = signal n := by
  intro r n
  let p := refusalPrefix merge faulty
  by_cases earlier : n < 29
  · rw [(p.joinBefore tail uniform start mail).2 n earlier |>.1,
      (p.joinBefore tail uniform start mail).2 n earlier |>.2.1,
      (p.joinBefore tail uniform start mail).2 n earlier |>.2.2]
    cases faulty <;> refusal_cases n <;> first | exact ⟨rfl, rfl, rfl⟩ | omega
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 29 ≤ n by omega)
    change (p.join tail uniform start mail).owner (29 + k) = _ ∧
      (p.join tail uniform start mail).event (29 + k) = _ ∧ (p.join tail uniform start mail).senderEvent (29 + k) = _
    rw [p.joinOwnerAtTail, p.joinEventAtTail, p.joinSenderEventAtTail, Nat.add_comm 29 k]
    have lateEvent : event faulty flags (k + 29) = (if flags k then pulse faulty else .fleet .tick) := by
      change (if flags (k + 29 - 29) then pulse faulty else .fleet .tick) = _
      rw [Nat.add_sub_cancel]
    change tail.owner k = .daemon ∧ tail.event k = event faulty flags (k + 29) ∧ tail.senderEvent k = none
    rw [lateEvent]
    exact steps k

attribute [local simp] entries owner event pulse signal RetryTrace.enqueueEvent RootShutdown.submit
attribute [local simp] RootShutdown.answer RootShutdown.release RuleRunner.EligibilityVerdict.event
attribute [local simp] nativeInputAt Input.isNativeIntake DispatchCommand timedEvent RuleRunner.Event.capturedFleet
attribute [local simp] NativeDuties.Event.timedEvent answerLabel rebootLabel

@[local simp] private theorem nativeQuietPulse (flag faulty : Bool) :
    nativeInputAt (if flag then pulse faulty else .fleet .tick) = none := by
  cases flag <;> cases faulty <;> rfl

private theorem nativePulse (faulty : Bool) : nativeInputAt (pulse faulty) = none := by
  cases faulty <;> rfl

private theorem connectedPulse (flag faulty : Bool) (id : SessionId) :
    timedEvent (if flag then pulse faulty else .fleet .tick) ≠ some (.connected id) := by
  cases flag <;> cases faulty <;> intro impossible <;> cases impossible

private theorem connectedAtCut (faulty : Bool) (id : SessionId) :
    timedEvent (pulse faulty) ≠ some (.connected id) := by
  cases faulty <;> intro impossible <;> cases impossible

private theorem timedPulse (flag faulty : Bool) :
    timedEvent (if flag then pulse faulty else .fleet .tick) =
      (if flag then if faulty then none else some rebootLabel else some .tick) := by
  cases flag <;> cases faulty <;> rfl

private theorem nativeFits {faulty} (r : Runner (rules (armVariant faulty))) (flags : Nat → Bool)
    (atEvent : ∀ n, r.event n = event faulty flags n) : NativeInputsFit r input := by
  constructor
  · intro n e; rw [atEvent]; refusal_cases n <;> simp only [event, nativeQuietPulse, nativePulse] <;> simp
  · intro n e native arrived; rw [atEvent]
    cases faulty <;> refusal_cases n <;> simp at arrived ⊢
    all_goals first | (cases arrived; rfl) | (cases arrived; cases native)

private theorem runtimeFits {faulty} (r : Runner (rules (armVariant faulty))) (flags : Nat → Bool)
    (atEvent : ∀ n, r.event n = event faulty flags n) :
    (∀ n id, input.at n = some (.ready id) ↔ r.event n = .ingress (.ready id)) ∧
    (∀ n stop, input.at n = some (.stopFeed stop) ↔ r.event n = .ingress (.stopFeed stop)) ∧
    (∀ n id, Seen r n (.connected id) → ∃ k ≤ n, input.at k = some (.ready id)) := by
  refine ⟨?_, ?_, ?_⟩
  · intro n id; rw [atEvent]; cases faulty <;> refusal_cases n <;> simp <;> split <;> simp
  · intro n stop; rw [atEvent]; cases faulty <;> refusal_cases n <;> simp <;> split <;> simp
  · intro n id seen
    simp only [Seen, atEvent] at seen
    refusal_cases n <;> simp only [event, connectedPulse, connectedAtCut] at seen <;> simp at seen
    cases seen
    exact ⟨6, by decide, rfl⟩

set_option maxHeartbeats 800000 in
private theorem actorFits {faulty} (r : Runner (rules (armVariant faulty))) (flags : Nat → Bool)
    (labels : ∀ n, r.owner n = owner n ∧ r.event n = event faulty flags n ∧ r.senderEvent n = signal n) :
    (∀ n e, r.senderEvent n = none → r.owner n = .agent → timedEvent (r.event n) = some e →
      input.at n = some (.agent e)) ∧
    (∀ n e, r.owner n = .controller → timedEvent (r.event n) = some e →
      input.at n = some (.controller e)) ∧
    (∀ n e, r.owner n = .dispatch → Seen r n e → DispatchCommand e → input.at n = some (.dispatch e)) := by
  refine ⟨?_, ?_, ?_⟩
  · intro n e; rw [(labels n).2.2, (labels n).1, (labels n).2.1]; cases faulty <;> refusal_cases n <;> simp
  · intro n e; rw [(labels n).1, (labels n).2.1]; cases faulty <;> refusal_cases n <;> simp
  · intro n e; simp only [Seen, (labels n).1, (labels n).2.1]
    cases faulty <;> refusal_cases n <;> simp <;> first | (intro h; cases h; simp) | trivial

private theorem sentBeforeReady {merge faulty} (tail : Runner (rules (armVariant faulty))) (uniform start mail) :
    StartSent ((refusalPrefix merge faulty).join tail uniform start mail) 5 3 RootShutdown.key := by
  let p := refusalPrefix merge faulty
  have at6 := ((p.joinBefore tail uniform start mail).1 6 (by decide)).1
  refine ⟨?_, ?_, ?_⟩
  · unfold Seen
    rw [((p.joinBefore tail uniform start mail).2 5 (by decide)).2.1]
    cases faulty <;> rfl
  · rw [at6]; cases faulty <;> rfl
  · rw [at6]; cases faulty <;> rfl

private theorem stoppedBeforeFeed {merge faulty} (tail : Runner (rules (armVariant faulty))) (uniform start mail) :
    NewStop ((refusalPrefix merge faulty).join tail uniform start mail) 15 RootShutdown.receipt := by
  let p := refusalPrefix merge faulty
  let r := p.join tail uniform start mail
  change r.owner 15 = _ ∧ _
  rw [((p.joinBefore tail uniform start mail).2 15 (by decide)).1]
  refine ⟨(by cases faulty <;> rfl), RootShutdown.working, RootShutdown.parked, ?_, ?_, rfl,
    (by intro h; cases h), rfl, rfl⟩
  · rw [((p.joinBefore tail uniform start mail).1 15 (by decide)).1]
    cases faulty <;> rfl
  · rw [((p.joinBefore tail uniform start mail).1 16 (by decide)).1]
    cases faulty <;> exact RootShutdown.stoppedRow (RetryTrace.requested merge)

set_option maxHeartbeats 900000 in
private theorem inputFits {merge faulty} (tail : Runner (rules (armVariant faulty))) (uniform start mail)
    (flags : Nat → Bool)
    (steps : ∀ n, tail.owner n = .daemon ∧ tail.event n = (if flags n then pulse faulty else .fleet .tick) ∧
      tail.senderEvent n = none) :
    CausalInputs ((refusalPrefix merge faulty).join tail uniform start mail) input := by
  let p := refusalPrefix merge faulty
  let r := p.join tail uniform start mail
  have allLabels := labels tail uniform start mail flags steps
  have atEvent (n : Nat) := (allLabels n).2.1
  have atSender (n : Nat) := (allLabels n).2.2
  obtain ⟨ready, stop, connected⟩ := runtimeFits r flags atEvent
  obtain ⟨agent, controller, dispatch⟩ := actorFits r flags allLabels
  refine ⟨⟨nativeFits r flags atEvent, ready, stop, connected, ?_, ?_, ?_, ?_, ?_, agent, ?_, ?_, ?_,
    controller, dispatch, sampleScriptDelivers (fun _ _ _ _ => rfl), sampleScriptListed, sampleScriptOrdered, ?_⟩, ?_, ?_, ?_⟩
  · intro n ask seen
    simp only [Seen, atEvent] at seen
    cases faulty <;> refusal_cases n <;> simp only [event, timedPulse] at seen <;> simp at seen
    all_goals first
      | (cases seen; rw [((p.joinBefore tail uniform start mail).1 11 (by decide)).1]; exact ⟨_, rfl, rfl⟩)
      | (split at seen <;> cases seen)
  · intro n episode
    simp only [Seen, atEvent]
    cases faulty <;> refusal_cases n <;> simp only [event, timedPulse] <;> simp <;> split <;> simp
  · intro n episode; rw [atEvent]; cases faulty <;> refusal_cases n <;> simp <;> split <;> simp
  · intro n id; rw [atEvent]; cases faulty <;> refusal_cases n <;> simp <;> split <;> simp
  · intro n; rw [atEvent]; cases faulty <;> refusal_cases n <;> simp <;> split <;> simp
  · intro n req; rw [atSender]; refusal_cases n <;> simp
  · intro n req; rw [atSender]; refusal_cases n <;> simp
  · intro n req; rw [atSender]; refusal_cases n <;> simp
  · rw [((p.joinBefore tail uniform start mail).1 0 (by decide)).1]
    cases faulty <;> rfl
  · intro n id seen
    rw [atEvent] at seen
    have arrival : n = 6 ∧ id = 3 := by
      cases faulty <;> refusal_cases n <;> simp at seen
      all_goals first | exact ⟨rfl, seen.symm⟩ | (split at seen <;> simp at seen)
    obtain ⟨rfl, rfl⟩ := arrival
    exact ⟨5, by decide, RootShutdown.key, sentBeforeReady tail uniform start mail⟩
  · intro n stop seen
    rw [atEvent] at seen
    have arrival : n = 16 ∧ stop = RootShutdown.receipt := by
      cases faulty <;> refusal_cases n <;> simp at seen
      all_goals first | exact ⟨rfl, seen.symm⟩ | (split at seen <;> simp at seen)
    obtain ⟨rfl, rfl⟩ := arrival
    exact ⟨15, by decide, stoppedBeforeFeed tail uniform start mail⟩
  · intro n req seen
    have arrival : (n = 20 ∧ req = grant) ∨ (n = 23 ∧ req = terminal) := by
      refusal_cases n <;> simp at seen
      · exact .inl ⟨rfl, seen.symm⟩
      · exact .inr ⟨rfl, seen.symm⟩
    rcases arrival with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
    · refine ⟨20, Nat.le_refl _, ?_⟩
      rw [((p.joinBefore tail uniform start mail).1 20 (by decide)).1]
      cases faulty <;> intro absent <;> cases absent
    · refine ⟨23, Nat.le_refl _, ?_⟩
      rw [((p.joinBefore tail uniform start mail).1 23 (by decide)).1]
      cases faulty <;> intro absent <;> cases absent

private theorem startsAtBoot {merge faulty} (tail : Runner (rules (armVariant faulty))) (uniform start mail) :
    Boots ((refusalPrefix merge faulty).join tail uniform start mail) := by
  have step := ((refusalPrefix merge faulty).joinBefore tail uniform start mail).1 0 (by decide)
  unfold Boots
  rw [step.1, step.2]
  cases faulty <;> refine ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩ <;>
    (intro c absent; cases absent <;> rfl)

private theorem noCarry (merge : OpaqueMerge.State) (faulty : Bool) : (refusalPrefix merge faulty).ReleaseCarry := by
  intro n before episode active _
  cases faulty <;> refusal_cases n <;> first | cases active | omega

private theorem onlyRetryFault : SingleFault (rules .removesRetryContract) := by
  unfold SingleFault
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inr ⟨fun h => h rfl, ?_⟩
  refine Or.inl ⟨by decide, ?_⟩
  intro q member
  simp [rules] at member
  exact member

private theorem startClock (s : RuleRunner.State) {offset : Nat} (zero : offset = 0) :
    Settled.atClock s (s.fleet.now + offset) = s := by
  rw [zero, Nat.add_zero]
  cases s
  cases ‹TimedFleet.State›
  rfl

set_option maxHeartbeats 900000 in
theorem replayedRefusalOfRequests (original : CertifiedOriginal Temporal Requests) : r12_15_replayedRefusal := by
  let merge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  let p := refusalPrefix merge false
  let q := refusalPrefix merge true
  obtain ⟨a, b, nodes, flags, zero, aRuns, bRuns, aFair, bFair⟩ :=
    Policy.pairedFairRun (originalPolicy merge) (mutantPolicy merge) rfl 0
  have aStart : a.state 0 = p.state 29 :=
    (aRuns.2 0).1.trans (startClock (rebootedRefusal merge) (offset := nodes 0) zero)
  have bStart : b.state 0 = q.state 29 :=
    (bRuns.2 0).1.trans (startClock (refusalReceipt merge) (offset := nodes 0) zero)
  have aMail : a.sender 0 = p.sender 29 := (aRuns.2 0).2.1
  have bMail : b.sender 0 = q.sender 29 := (bRuns.2 0).2.1
  have aLabels (n : Nat) : a.owner n = .daemon ∧ a.event n = (if flags n then pulse false else .fleet .tick) ∧
      a.senderEvent n = none := ⟨(aRuns.2 n).2.2.1, (aRuns.2 n).2.2.2.1, (aRuns.2 n).2.2.2.2.1⟩
  have bLabels (n : Nat) : b.owner n = .daemon ∧ b.event n = (if flags n then pulse true else .fleet .tick) ∧
      b.senderEvent n = none := ⟨(bRuns.2 n).2.2.1, (bRuns.2 n).2.2.2.1, (bRuns.2 n).2.2.2.2.1⟩
  let good := p.join a aRuns.1 aStart aMail
  let bad := q.join b bRuns.1 bStart bMail
  have aBoot : Boots good := startsAtBoot (faulty := false) a aRuns.1 aStart aMail
  have bBoot : Boots bad := startsAtBoot (faulty := true) b bRuns.1 bStart bMail
  have aFit : CausalInputs good input := inputFits (faulty := false) a aRuns.1 aStart aMail flags aLabels
  have bFit : CausalInputs bad input := inputFits (faulty := true) b bRuns.1 bStart bMail flags bLabels
  have aTemporal := p.temporalJoin a aRuns.1 aStart aMail (noCarry merge false) aFair
  have bTemporal := q.temporalJoin b bRuns.1 bStart bMail (noCarry merge true) bFair
  have aBefore := p.joinBefore a aRuns.1 aStart aMail
  have bBefore := q.joinBefore b bRuns.1 bStart bMail
  have aCursor : (good.state 28).request = some cursor := by rw [(aBefore.1 28 (by decide)).1]; rfl
  have bCursor : (bad.state 28).request = some cursor := by rw [(bBefore.1 28 (by decide)).1]; rfl
  have badRetry : bad.event 28 = .request (.retry 5) := (bBefore.2 28 (by decide)).2.1
  have matchScript : MatchedArrivals input input 28 true := sampleScriptMatches (fun _ _ => rfl) (fun _ _ _ _ => rfl)
  have sameArrivals : CausalArrivals good bad input input := by and_intros <;> intros <;> rfl
  refine ⟨onlyRetryFault, original, good, bad, input, input, 28, 5, aBoot, bBoot, aFit, bFit, rfl,
    matchScript, sameArrivals, ?_, ?_, aTemporal, bTemporal, ⟨cursor, aCursor, rfl, rfl⟩,
    ⟨cursor, bCursor, rfl, rfl⟩, ?_, badRetry, original good input aBoot aFit aTemporal, ?_⟩
  · intro n earlier
    have g := aBefore.1 n (by omega)
    have b := bBefore.1 n (by omega)
    refusal_cases n <;> first | exact ⟨g.1.trans b.1.symm, g.2.trans b.2.symm⟩ | omega
  · intro n earlier
    have g := aBefore.2 n (by omega)
    have b := bBefore.2 n (by omega)
    refusal_cases n <;> first | exact ⟨g.1.trans b.1.symm, g.2.1.trans b.2.1.symm, g.2.2.trans b.2.2.symm⟩ | omega
  · intro m later same
    rw [(labels (faulty := false) a aRuns.1 aStart aMail flags aLabels m).2.1] at same
    refusal_cases m <;> try omega
    all_goals simp only [event, pulse] at same
    all_goals first | cases same | (split at same <;> cases same)
  · intro requestSafe
    obtain ⟨c, found, _, absent, _⟩ := requestSafe.2.2.1 28 5 badRetry
    have same := Option.some.inj (bCursor.symm.trans found)
    subst c
    cases absent

#print axioms replayedRefusalOfRequests

#print axioms labels
#print axioms nativeFits
#print axioms runtimeFits
#print axioms actorFits

#print axioms originalPolicy
#print axioms mutantPolicy

#print axioms refusedReplyPrefix
#print axioms refusedReplyPrefixEnds
#print axioms retriesRecordedRefusal

end

end Engine.V7.Proofs.R12b.RefusedRetryTrace
