import Engine.Proofs.R12a2.DirectWorking

namespace Engine.V7.Contracts.Proofs.R12a2.AllReplyTransport
open Engine.V6 TimedFleet RuleRunner

private def merge : OpaqueMerge.State := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
private noncomputable abbrev base := turnPrefix merge false
private noncomputable abbrev sc := clearedTurn merge false
private abbrev req : RequestRef := .grant 9
private def expire : SenderState := { turnMail with expired := put turnMail.expired req (some ()) }
private def retried : SenderState := { turnMail with retryCount := fun i => if i = req then turnMail.retryCount i + 1 else turnMail.retryCount i }

private theorem recorded : RequestRecorded sc req := by intro h; cases h
private theorem nonWork (id : Nat) : req ≠ .work id := by intro h; cases h

private theorem silenceStep : SenderStep sc turnMail .daemon (.silence req) expire :=
  .silence turnMail req nonWork recorded rfl rfl

private theorem retryStep : SenderStep sc expire .daemon (.retry req) retried := by
  have empty : put expire.expired req none = turnMail.expired := by
    funext i
    change put (put turnMail.expired req (some ())) req none i = turnMail.expired i
    by_cases same : i = req
    · subst i; rfl
    · simp [put, same]
  have edge := SenderStep.retry (s := sc) expire req nonWork recorded rfl rfl
  change SenderStep sc expire .daemon (.retry req)
    { retried with expired := put expire.expired req none } at edge
  rwa [empty] at edge

private noncomputable def mail (n : Nat) : SenderState :=
  if n ≤ 15 then base.sender n else if n = 16 then expire else retried
private def label (n : Nat) : RuleRunner.Event := if n < 15 then turnEvent false n else
  if n = 15 then .sender (.silence req) else if n = 16 then .sender (.retry req) else .fleet .tick
private def wire (n : Nat) : Option SenderAction := if n < 15 then turnSenderEvent n else
  if n = 15 then some (.silence req) else if n = 16 then some (.retry req) else none
private def owner (n : Nat) : Part := if n < 15 then turnOwner n else .daemon
private noncomputable def sample (n : Nat) := if n < 15 then base.state n else sc

private noncomputable def «prefix» : FairContinuation.Prefix Original 17 where
  state := sample
  sender := mail
  owner := owner
  event := label
  senderEvent := wire
  valid n inside := by
    by_cases early : n < 15
    · have next (k : Nat) (h : k ≤ 15) : sample k = base.state k := by
        by_cases first : k < 15
        · simp [sample, first]
        · have : k = 15 := by omega
          subst k; rfl
      rw [next n (by omega), next (n + 1) (by omega)]
      have old : ComposedStep Original (base.state n) (base.sender n) (turnOwner n) (turnEvent false n)
          (turnSenderEvent n) (base.state (n + 1)) (base.sender (n + 1)) := base.valid n early
      simpa only [mail, show n ≤ 15 by omega, show n + 1 ≤ 15 by omega, ite_true,
        owner, label, wire, early] using old
    · have late : n = 15 ∨ n = 16 := by omega
      rcases late with rfl | rfl
      · exact ⟨rfl, ⟨rfl, silenceStep⟩, .inr (.inl trivial)⟩
      · exact ⟨rfl, ⟨rfl, retryStep⟩, .inr (.inl trivial)⟩

private theorem settled : SettledTail.Settled sc retried := by
  have h := turnSettled merge false
  exact { h with mailReceived := h.mailReceived, mailNotOffered := h.mailNotOffered, mailNotExpired := h.mailNotExpired }

private noncomputable abbrev tail := SettledTail.quietRun settled .original
noncomputable def run : Runner Original := «prefix».join tail rfl rfl rfl

private theorem carries : «prefix».ReleaseCarry := by
  intro n h episode active unused
  by_cases early : n < 15
  · have atBase : (fleet (base.state n)).release = .active episode := by
      simpa only [«prefix», sample, early, ite_true] using active
    have missing : (base.state n).native.releaseEnds episode = none := by
      simpa only [«prefix», sample, early, ite_true] using unused
    rcases turnCarry merge false n early episode atBase missing with ⟨m, later, inside, release, event⟩ | rest
    · change turnEvent false m = .releaseEndInput episode at event
      exact .inl ⟨m, later, by omega,
        by simpa only [«prefix», sample, inside, ite_true] using release,
        by simpa only [«prefix», label, inside, ite_true] using event⟩
    · exact .inr rest
  · have done : (fleet sc).release = .active episode := by
      simpa only [«prefix», sample, early, ite_false] using active
    cases done

theorem fair : Temporal run :=
  «prefix».temporalJoin tail rfl rfl rfl carries (SettledTail.quietRunTemporal settled .original)

private theorem before (n : Nat) (inside : n < 17) :
    run.owner n = owner n ∧ run.event n = label n ∧ run.senderEvent n = wire n :=
  («prefix».joinBefore tail rfl rfl rfl).2 n inside

@[local simp] private theorem labelAt (n : Nat) : run.event n = label n := by
  by_cases first : n < 17
  · exact (before n first).2.1
  · have later : n = 17 + (n - 17) := by omega
    have e : run.event (17 + (n - 17)) = .fleet .tick := «prefix».joinEventAtTail tail rfl rfl rfl _
    rw [← later] at e
    simpa [label, show ¬ n < 15 by omega, show n ≠ 15 by omega, show n ≠ 16 by omega] using e

@[local simp] private theorem wireAt (n : Nat) : run.senderEvent n = wire n := by
  by_cases first : n < 17
  · exact (before n first).2.2
  · have later : n = 17 + (n - 17) := by omega
    have e : run.senderEvent (17 + (n - 17)) = none := «prefix».joinSenderEventAtTail tail rfl rfl rfl _
    rw [← later] at e
    simpa [wire, show ¬ n < 15 by omega, show n ≠ 15 by omega, show n ≠ 16 by omega] using e

@[local simp] private theorem ownerAt (n : Nat) : run.owner n = owner n := by
  by_cases first : n < 17
  · exact (before n first).1
  · have later : n = 17 + (n - 17) := by omega
    have e : run.owner (17 + (n - 17)) = .daemon := «prefix».joinOwnerAtTail tail rfl rfl rfl _
    rw [← later] at e
    simpa [owner, show ¬ n < 15 by omega] using e

private def script (n : Nat) : Option Input := if n = 15 then some (.silence req) else turnCommands n
def input : InputTrace := FairContinuation.sampleScript script (fun _ => true) {}
@[local simp] private theorem inputAt (n : Nat) : input.at n = script n := by simp [input]

attribute [local simp] label wire owner script turnCommands turnEvent turnSenderEvent turnOwner directEvent reserveDirect
attribute [local simp] timedEvent RuleRunner.Event.capturedFleet NativeDuties.Event.timedEvent turnReleaseEvent turnRequest
attribute [local simp] nativeInputAt Input.isNativeIntake DispatchCommand Seen Nat.add_assoc
attribute [local simp] RuleRunner.EligibilityVerdict.event StopCleanup.submit StopCleanup.answer

@[local simp] private theorem pastEarly (n : Nat) : ¬ n + 17 < 15 := by omega
@[local simp] private theorem pastSilence (n : Nat) : n + 17 ≠ 15 := by omega
@[local simp] private theorem pastRetry (n : Nat) : n + 17 ≠ 16 := by omega

local macro "samples " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later <;> simp (disch := omega))

set_option maxHeartbeats 1200000 in
private theorem fits : FitsInputs run input := by
  unfold FitsInputs NativeInputsFit
  refine ⟨⟨?_, ?_⟩,
    ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    FairContinuation.sampleScriptDelivers (fun _ _ _ _ => rfl), FairContinuation.sampleScriptListed,
    FairContinuation.sampleScriptOrdered, rfl⟩
  · intro n e; samples n
  · intro n e; samples n <;> (intro _ h; cases h <;> simp_all)
  · intro n id; samples n
  · intro n stop; samples n
  · intro n id; samples n
    intro same; subst id
    exact ⟨6, by decide, rfl⟩
  · intro n ask; samples n
  · intro n episode; samples n
  · intro n episode; samples n
  · intro n id; samples n
  · intro n; samples n
  · intro n e; samples n
  · intro n ref; samples n
  · intro n ref; samples n
  · intro n ref; samples n
  · intro n e; samples n
  · intro n e; samples n <;> (intro same; cases same; trivial)

theorem causal : CausalInputs run input := by
  refine ⟨fits, ?_, ?_, ?_⟩
  · intro n id; samples n
    intro same; subst id
    exact ⟨5, by decide, _, rfl, rfl, rfl⟩
  · intro n stop; samples n
  · intro n ref; samples n
    intro same; subst ref
    exact ⟨13, Nat.le_refl _, by intro impossible; cases impossible⟩

theorem boots : Boots run :=
  ⟨⟨1, 1, 1, rfl⟩, ⟨.a2, rfl⟩, (by intro _ h; cases h), (by intro _ h; cases h), rfl, rfl⟩

private def FrozenAllReplyTransport {rules : Rules} (r : Runner rules) (b : Boundary) : Prop :=
  (∀ n req reply, b.senderReceipt n req = some reply → DurableReply (r.state n) req = some reply) ∧
  (∀ n req, b.retrySent n req → ∃ expired < n, (b.lostReply expired req ∨ b.replySilence expired req) ∧
    ∀ m ≤ n, b.senderReceipt m req = none) ∧
  (∀ n req, b.lostReply n req ∨ b.replySilence n req → RequestRecorded (r.state n) req →
    (∀ m < n, b.senderReceipt m req = none) →
    ∃ k ≥ n, ∃ reply, b.senderReceipt k req = some reply ∧ DurableReply (r.state k) req = some reply)

private theorem grantNotReceived (n : Nat) : (project run input).senderReceipt n req = none := by
  have tagged : run.senderEvent n ≠ some (.receive req) := by samples n
  change (if run.senderEvent n = some (.receive req) then (run.sender (n + 1)).reply req else none) = _
  rw [ite_eq_right tagged]

/-- An already-working reservation has a durable request row but owes no reply.
An actual silence and retry cannot turn that reservation into a grant request. -/
theorem counterexample : Boots run ∧ CausalInputs run input ∧ Temporal run ∧
    ¬ FrozenAllReplyTransport run (project run input) := by
  refine ⟨boots, causal, fair, ?_⟩
  intro transport
  obtain ⟨k, _, reply, seen, _⟩ := transport.2.2 15 req (.inr (.inl rfl)) recorded
    (fun m _ => grantNotReceived m)
  rw [grantNotReceived] at seen
  cases seen

private theorem observedRetry (n : Nat) (ref : RequestRef) :
    (project run input).retrySent n ref → n = 16 ∧ ref = req := by
  change ((∃ id, ref = .work id ∧ run.event n = .request (.retry id)) ∨
    run.senderEvent n = some (.retry ref)) → _
  samples n <;> simp [req, eq_comm]

private theorem observedLoss (n : Nat) (ref : RequestRef) :
    (project run input).lostReply n ref ∨ (project run input).replySilence n ref →
    n = 15 ∧ ref = req := by
  change ((run.senderEvent n = some (.lose ref) ∨
    (∃ id, ref = .work id ∧ run.event n = .request (.lose id))) ∨
    (run.senderEvent n = some (.silence ref) ∨
      (∃ id, ref = .work id ∧ run.event n = .request (.silence id)))) → _
  samples n <;> simp [req, eq_comm]

private theorem workNeverReceived (n id : Nat) : ActualSenderReceipt run n (.work id) = none := by
  have event : ∀ got, run.event n ≠ .request (.receive got) := by
    intro got
    samples n
  cases label : run.event n <;> try rfl
  case request action =>
    cases action <;> try rfl
    case receive got => exact (event got label).elim

theorem originalRunMeetsCorrectedTransport :
    Boots run ∧ CausalInputs run input ∧ Temporal run ∧
      AllReplyTransport run (project run input) := by
  refine ⟨boots, causal, fair, ?_, ?_, ?_⟩
  · intro n ref reply receipt
    change ActualSenderReceipt run n ref = some reply at receipt
    cases ref with
    | work id =>
      rw [workNeverReceived] at receipt
      cases receipt
    | grant id =>
      exact ((actualNonWorkReceipt run n (.grant id) reply (by intro _ h; cases h)).mp receipt).2
    | terminal id =>
      exact ((actualNonWorkReceipt run n (.terminal id) reply (by intro _ h; cases h)).mp receipt).2
    | parent key =>
      exact ((actualNonWorkReceipt run n (.parent key) reply (by intro _ h; cases h)).mp receipt).2
  · intro n ref retry
    obtain ⟨rfl, rfl⟩ := observedRetry n ref retry
    exact ⟨15, by decide, .inr (.inl rfl), fun m _ => grantNotReceived m⟩
  · intro n ref lost _ _
    obtain ⟨rfl, rfl⟩ := observedLoss n ref lost
    exact ⟨15, Nat.le_refl _, .inr ⟨_, rfl, .inl rfl⟩⟩

private noncomputable abbrev liveCut := base.state 9
private def liveExpired : SenderState := { expired := put (fun _ => none) turnRequest (some ()) }

private theorem liveRecorded : RequestRecorded liveCut turnRequest := by intro h; cases h

private theorem noLiveWorker (id : SessionId) (key : EscalationKey) :
    (world liveCut).daemon.attempts id ≠ some ⟨key, .worker, .running⟩ := by
  by_cases same : id = 8
  · subst id
    intro h
    cases h
  · have empty : (world liveCut).daemon.attempts id = none := by
      change put _ 8 _ id = none
      simp only [put, ite_eq_right same]
      try rfl
      all_goals
        change put _ 8 _ id = none
        simp only [put, ite_eq_right same]
        try rfl
        all_goals
          change put _ 8 _ id = none
          simp only [put, ite_eq_right same]
    rw [empty]
    intro h
    cases h

private noncomputable def liveTail : Runner Original where
  state n := Engine.V7.Proofs.R12b.atClock liveCut (liveCut.fleet.now + (n - 1))
  sender
    | 0 => {}
    | _ + 1 => liveExpired
  owner
    | 0 => .agent
    | _ + 1 => .daemon
  event
    | 0 => .sender (.silence turnRequest)
    | _ + 1 => .fleet .tick
  senderEvent
    | 0 => some (.silence turnRequest)
    | _ + 1 => none
  valid n := by
    cases n with
    | zero =>
      have edge : SenderStep liveCut {} .agent (.silence turnRequest) liveExpired :=
        .silence _ _ (by intro _ h; cases h) liveRecorded rfl rfl
      exact ⟨rfl, ⟨rfl, edge⟩, .inr (.inl trivial)⟩
    | succ n =>
      have edge := Engine.V7.Proofs.R12b.settledClockStep (rules := Original)
        liveCut (liveCut.fleet.now + n) rfl rfl rfl rfl noLiveWorker
      simpa only [Nat.succ_sub_one, Nat.add_assoc] using
        (CloseMail.normalLocalStep (mail := liveExpired) edge
          (by change Original.allowsNormal liveCut.native; trivial))

private noncomputable def livePrefix : FairContinuation.Prefix Original 9 where
  state := base.state
  sender := base.sender
  owner := base.owner
  event := base.event
  senderEvent := base.senderEvent
  valid n early := base.valid n (by omega)

private noncomputable def liveRun : Runner Original := livePrefix.join liveTail rfl rfl rfl

/-- A legal silence on the same active terminal request cannot pass the
corrected predicate when the continuation only ticks. This negative control
does not assert fairness for the deliberately undelivered request. -/
theorem stillOwedSilenceFails : ¬ AllReplyTransport liveRun (project liveRun input) := by
  intro transport
  have noReceipt (m : Nat) : (project liveRun input).senderReceipt m turnRequest = none := by
    change (if liveRun.senderEvent m = some (.receive turnRequest) then
      (liveRun.sender (m + 1)).reply turnRequest else none) = none
    apply ite_eq_right
    by_cases early : m < 9
    · change (livePrefix.join liveTail rfl rfl rfl).senderEvent m ≠ _
      rw [(livePrefix.joinBefore liveTail rfl rfl rfl).2 m early |>.2.2]
      change turnSenderEvent m ≠ _
      samples m <;> omega
    · obtain ⟨j, rfl⟩ := Nat.exists_eq_add_of_le (Nat.le_of_not_gt early)
      change (livePrefix.join liveTail rfl rfl rfl).senderEvent (9 + j) ≠ _
      rw [livePrefix.joinSenderEventAtTail liveTail rfl rfl rfl]
      cases j <;> simp [liveTail]
  obtain ⟨m, later, done⟩ := transport.2.2 9 turnRequest
    (.inr (.inl rfl)) liveRecorded (fun m _ => noReceipt m)
  rcases done with ⟨reply, received, _⟩ | discharged
  · rw [noReceipt] at received
    cases received
  · obtain ⟨j, rfl⟩ := Nat.exists_eq_add_of_le later
    obtain ⟨request, found, replacement⟩ := discharged
    change (fleet liveCut).finalRequests 8 = some request at found
    have exactRequest : request = StopCleanup.request := by
      exact Option.some.inj (found.symm.trans rfl)
    subst request
    obtain ⟨row, atRow, closed | stopped | other⟩ := replacement
    all_goals
      change (world ((livePrefix.join liveTail rfl rfl rfl).state (9 + j))).dispatch.issues _ = _ at atRow
      rw [livePrefix.joinStateAtTail liveTail rfl rfl rfl] at atRow
      let initial : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
      let active : Issue := { initial with row := initial.row.edit .in_progress false }
      have same : row = active := Option.some.inj (atRow.symm.trans rfl)
      subst row
      first
      | cases closed
      | obtain ⟨_, stop, _⟩ := stopped; cases stop
      | exact other rfl

#print axioms run
#print axioms input
#print axioms boots
#print axioms causal
#print axioms fair
#print axioms counterexample
#print axioms FrozenAllReplyTransport
#print axioms originalRunMeetsCorrectedTransport
#print axioms stillOwedSilenceFails

end Engine.V7.Contracts.Proofs.R12a2.AllReplyTransport
