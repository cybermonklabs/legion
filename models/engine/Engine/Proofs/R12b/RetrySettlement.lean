import Engine.Proofs.R12b.RetryHistory
import Engine.Proofs.R12b.RootShutdown
import Engine.Proofs.R12a2.CloseMail
import Engine.Proofs.R12b.SettledCoverage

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

private structure Shutdown (rules : Rules) (s : RuleRunner.State) : Prop where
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
private def suffix {rules : Rules} {s : RuleRunner.State} (w : Shutdown rules s) : Prefix rules 11 where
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

private theorem ordinarySuffix (merge : OpaqueMerge.State) : Shutdown Original (recovered merge) := by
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

def recoveredShutdown (merge : OpaqueMerge.State) : Prefix Original 11 := suffix (ordinarySuffix merge)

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
    noAge := ?_, noRetry := ?_, noWake := ?_, askCommitted := ?_, noReport := ?_,
    decisionClosed := ?_, workAnswered := ?_, noParentPending := ?_, noParentOwed := ?_,
    noParentChoice := ?_, noParentDecision := ?_, noFailure := ?_, noWorkerDue := ?_, noSavedReady := ?_,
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
    subst id; cases faulty <;> intro absent <;> cases absent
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

#print axioms recoveredShutdown
#print axioms lostShutdown
#print axioms retryShutdownPreservesReceipts

end Engine.V7.Proofs.R12b.RetryTrace
