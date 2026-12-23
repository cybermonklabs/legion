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
    rcases stored with ⟨decided, _⟩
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
      simp [NativeDrain.captureCommit, answerLabel, RetryTrace.duty] at captured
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

private theorem noPublish (merge : OpaqueMerge.State) (rules : Rules) (n id : Nat) (t : RuleRunner.State)
    (moved : RuleRunner.Step rules (Settled.atClock (refusalReceipt merge) n) .dispatch (.request (.publish id)) t) :
    False := by
  obtain ⟨_, move⟩ := fromCursor rfl moved
  cases move
  have absent : (some WorkReply.preconditionFailed : Option WorkReply) = none := by assumption
  cases absent

private theorem noReceive (merge : OpaqueMerge.State) (rules : Rules) (n id : Nat) (t : RuleRunner.State)
    (moved : RuleRunner.Step rules (Settled.atClock (refusalReceipt merge) n) .daemon (.request (.receive id)) t) :
    False := by
  obtain ⟨_, move⟩ := fromCursor rfl moved
  cases move
  obtain ⟨reply, impossible⟩ : ∃ r, (none : Option WorkReply) = some r := ⟨_, by assumption⟩
  cases impossible

private theorem noOriginalRetry (merge : OpaqueMerge.State) (n id : Nat) (t : RuleRunner.State)
    (moved : RuleRunner.Step Original (Settled.atClock (refusalReceipt merge) n) .daemon (.request (.retry id)) t) :
    False := by
  obtain ⟨_, move⟩ := fromCursor rfl moved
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

private theorem originalRebootPulse (merge : OpaqueMerge.State) (n : Nat) :
    RuleRunner.Step Original (Settled.atClock (refusalReceipt merge) n) .daemon (.fleet rebootLabel)
      (Settled.atClock (refusalReceipt merge) n) := by
  let s := Settled.atClock (refusalReceipt merge) n
  have actual : TimedFleet.Step s.fleet .daemon rebootLabel s.fleet :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.reboot _) rfl) trivial trivial) trivial trivial
  have drain : Original.permitsDrainFleet s rebootLabel s.fleet := by
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ captured; cases kind <;> cases captured
    · rintro _ ⟨kind, _⟩ captured; cases kind <;> cases captured
  have moved := RuleRunner.Step.fleet (rules := Original) s (.native actual)
    (by intro _ h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain
  exact moved

private def originalPolicy (merge : OpaqueMerge.State) : Policy Original Nat Bool :=
  Settled.policyWithRetryPulse (quiet merge) .original
    (fun _ => Settled.emptyReleaseQuiet rfl _) (.fleet rebootLabel) (originalRebootPulse merge)
    (noPublish merge Original) (noReceive merge Original) (fun n id t step => (noOriginalRetry merge n id t step).elim)

private def mutantPolicy (merge : OpaqueMerge.State) : Policy (rules .removesRetryContract) Nat Bool :=
  Settled.policyWithRetryPulse (quiet merge) .wrongRetry
    (fun _ => Settled.emptyReleaseQuiet rfl _) (.request (.retry 5))
    (fun n => .request _ rfl (.retry _ 5 RetryTrace.duty rfl (Or.inr ⟨rfl, Or.inl ⟨rfl, rfl⟩⟩)))
    (noPublish merge _) (noReceive merge _)
    (fun n id t step => congrArg (fun id => RuleRunner.Event.request (.retry id)) (onlyNativeRetry merge n id t step).symm)

#print axioms originalPolicy
#print axioms mutantPolicy

#print axioms refusedReplyPrefix
#print axioms refusedReplyPrefixEnds
#print axioms retriesRecordedRefusal

end

end Engine.V7.Proofs.R12b.RefusedRetryTrace
